package nikoresolvers

import (
	"cmp"
	"net/netip"
	"slices"
	"strconv"
)

// Kind is a DNS tunnel's engine, which takes resolvers in its own forms (spec §6).
type Kind string

const (
	KindDNSTT      Kind = "dnstt"
	KindMasterDNS  Kind = "masterdns"
	KindSlipstream Kind = "slipstream"
)

// Group is where in the order of spec §7 a candidate stands.
type Group string

const (
	// GroupCountry: an entry of the country's own list.
	GroupCountry Group = "country"
	// GroupAlso: an entry of another list that the country's "also" names.
	GroupAlso Group = "also"
	// GroupGlobal: an entry of the global list.
	GroupGlobal Group = "global"
)

// Candidate is a resolver to try, in the form its engine takes.
type Candidate struct {
	// Entry is the list entry it is of, <country>/<id>; Operator its name for display; Filtering what it does with
	// names it does not know.
	Entry, Operator string
	Filtering       Filtering
	Group           Group
	// Transport is the endpoint's: udp, tcp, dot or doh.
	Transport string
	// Resolver is the resolver as the engine's setting takes it (nikoconf's dnsttResolver, masterDNSResolver and
	// slipResolver): for dnstt "udp://IP:port", "tcp://IP:port", "tls://host-or-IP:port" or the DoH URL, IPv6 in
	// brackets; for MasterDnsVPN and slipstream the address of a udp endpoint, "IPv4[:port]", "[IPv6]:port" or a
	// bare IPv6 address, the port left out when it is 53.
	Resolver string
	// ServerName is the TLS server name to set for dnstt when Resolver is a DoT address and the endpoint has a name
	// (spec §6: "tls://<IP> with the server name set to host"); empty otherwise, when the host of Resolver is the
	// name already or the certificate is checked against the address.
	ServerName string
	// Family is the IP family of the address Resolver names, 4 or 6; 0 when it names a host (a DoT name, a DoH URL),
	// which the network's own resolution reaches over whichever family it has.
	Family int
	// Bootstrap are the addresses of a DoH endpoint to connect to, as "IP" strings, when the file gives any. dnstt's
	// DoH dial resolves the URL's host itself today (spec §6), so these are for the client work that uses them.
	Bootstrap []string
}

// Pick is the candidates for an engine from a country, in the order to try them (spec §7):
//
//   - that country's entries, then those its "also" names, then the global list's; each entry once. A country that is
//     empty or not two lower-case letters has the global list alone;
//   - entries of filtering family and rewrites left out (§2.5), always;
//   - an entry whose nearest summary that carries this engine's flag says false is left out (a session of the engine
//     through it failed); the nearest is the one of the highest vantage match, the newest of equals. An entry no
//     summary carries the flag of stays, unmeasured for this engine, and ranks after those whose flag is true (key 2
//     below): dnsprobe-v1 decides on the network;
//   - for slipstream, entries whose EDNS size is measured below 1206 left out: its packets do not come back whole
//     through them and it has no TCP to fall back to. The size is the newest measurement's of a vantage in the
//     user's country that has one, or when there is none, the newest of any vantage: an older or a foreign low
//     reading does not veto a newer in-country one;
//   - inside each of the three groups, the entries ranked, a first key deciding before the next:
//     1. the entry's Tier: isp, then national, then global; an entry with none, or one this reader does not know, after
//     them all, all alike;
//     2. whether the engine's flag is true (nearest summary carrying it) before an entry unmeasured for the engine;
//     3. how near the deciding measurement's vantage is to the user: of the same country, then of the same kind of
//     network (mobile for a mobile network, wired otherwise); so same country and kind, same country, same kind,
//     neither (for an unmeasured entry, the nearest summary of any kind);
//     4. the filtering: none, malware and ads alike, then unknown, then blocklist-state;
//     5. the rate (a higher throttling point, or "not reached" at a higher rate, first; at one rate, not throttled
//     first; none known last), of the nearest measurement that has one;
//     and the file's order (the "also" order in its group) breaks the rest. The nearest measurement is the one of the
//     highest match under key 3, the newest of equals (the file has them newest first);
//   - only the endpoint forms the engine takes (§6): dnstt takes udp, tcp, dot and doh endpoints, one resolver per
//     candidate (an entry gives several, one per address, v4 first, in the order udp, tcp, dot, doh); MasterDnsVPN and
//     slipstream take the addresses of udp endpoints, a candidate each. Whether a resolver carries the tunnel on this
//     network is dnsprobe-v1's to decide, not the list's.
//
// mobile says whether the network is a mobile one. The measurements of vantage kinds this reader does not know were
// skipped when the list was decoded. A nil list, or an engine this reader does not know, has no candidates.
func (l *List) Pick(country string, kind Kind, mobile bool) []Candidate {
	if l == nil || (kind != KindDNSTT && kind != KindMasterDNS && kind != KindSlipstream) {
		return nil
	}
	if !isCountry(country) {
		country = ""
	}
	byName := make(map[string]*Entry, len(l.Entries))
	for i := range l.Entries {
		byName[l.Entries[i].Name()] = &l.Entries[i]
	}
	var countryEntries, alsoEntries, globalEntries []*rank
	taken := map[*Entry]bool{}
	take := func(e *Entry, into *[]*rank) {
		if e == nil || taken[e] {
			return
		}
		taken[e] = true
		if r, ok := rankOf(e, kind, country, mobile); ok {
			*into = append(*into, &r)
		}
	}
	if country != "" {
		for i := range l.Entries {
			if l.Entries[i].Country == country {
				take(&l.Entries[i], &countryEntries)
			}
		}
		for _, name := range l.Also[country] {
			take(byName[name], &alsoEntries)
		}
	}
	for i := range l.Entries {
		if l.Entries[i].Country == GlobalList {
			take(&l.Entries[i], &globalEntries)
		}
	}
	var out []Candidate
	for _, group := range []struct {
		name   Group
		ranked []*rank
	}{{GroupCountry, countryEntries}, {GroupAlso, alsoEntries}, {GroupGlobal, globalEntries}} {
		slices.SortStableFunc(group.ranked, func(a, b *rank) int { return a.compare(*b) })
		for _, r := range group.ranked {
			out = append(out, candidates(r.entry, kind, group.name)...)
		}
	}
	return dedupe(out)
}

// takes says whether the engine takes the endpoint's form (spec §6): dnstt every form, MasterDnsVPN and slipstream the
// addresses of udp endpoints.
func takes(kind Kind, endpoint Endpoint) bool {
	switch kind {
	case KindDNSTT:
		return true
	case KindMasterDNS, KindSlipstream:
		return endpoint.Transport == TransportUDP
	}
	return false
}

// rank is what an entry is ranked by, a bigger match and a smaller filtering being first: see Pick.
type rank struct {
	entry     *Entry
	tier      int // 3 isp, 2 national, 1 global, 0 none or unknown
	measured  int // 1 the nearest summary with this engine's flag says true, 0 no summary carries it
	match     int // 3 the user's country and kind of network, 2 the country, 1 the kind, 0 neither
	filtering int // 0 best
	rate      int64
	notThrott bool
}

func (a rank) compare(b rank) int {
	if c := cmp.Compare(b.tier, a.tier); c != 0 {
		return c
	}
	if c := cmp.Compare(b.measured, a.measured); c != 0 {
		return c
	}
	if c := cmp.Compare(b.match, a.match); c != 0 {
		return c
	}
	if c := cmp.Compare(a.filtering, b.filtering); c != 0 {
		return c
	}
	if c := cmp.Compare(b.rate, a.rate); c != 0 {
		return c
	}
	if a.notThrott != b.notThrott {
		if a.notThrott {
			return -1
		}
		return 1
	}
	return 0
}

func tierRank(t Tier) int {
	switch t {
	case TierISP:
		return 3
	case TierNational:
		return 2
	case TierGlobal:
		return 1
	}
	return 0
}

// matchOf is how near a measurement is to the user: first by the country, then by the kind of network.
func matchOf(m Measurement, country string, mobile bool) int {
	n := 0
	if country != "" && m.Vantage.Country == country {
		n += 2
	}
	if m.Vantage.Kind == networkKind(mobile) {
		n++
	}
	return n
}

func networkKind(mobile bool) string {
	if mobile {
		return VantageMobile
	}
	return VantageWired
}

func filteringRank(f Filtering) int {
	switch f {
	case FilteringNone, FilteringMalware, FilteringAds:
		// "fine as a rule: a tunnel's zone is on no such list unless reported" (spec §2.5)
		return 0
	case FilteringBlocklistState:
		// usable, but the state sees the queries and can block the zone: "rank it lower"
		return 2
	}
	return 1
}

// engineResult is what a measurement says of the engine: true or false when a session of it was run, nil when not.
func engineResult(m Measurement, kind Kind) *bool {
	switch kind {
	case KindDNSTT:
		return m.DNSTT
	case KindMasterDNS:
		return m.MasterDNS
	}
	return m.Slipstream
}

// slipstreamEDNSTooSmall says whether the entry's EDNS size, as measured, is below what slipstream needs: the newest
// measurement of a vantage in the user's country that has one, or else the newest of any vantage.
func slipstreamEDNSTooSmall(e *Entry, country string) bool {
	var newest *Measurement
	for _, local := range []bool{true, false} {
		if local && country == "" {
			continue
		}
		for i := range e.Measurements {
			m := &e.Measurements[i]
			if m.EDNS == nil || local && m.Vantage.Country != country {
				continue
			}
			// the dates are YYYY-MM-DD, which order as text; the file's order breaks a tie
			if newest == nil || m.Date > newest.Date {
				newest = m
			}
		}
		if newest != nil {
			break
		}
	}
	return newest != nil && *newest.EDNS < MinSlipstreamEDNS
}

// rankOf is the entry's place for the engine, and whether it is a candidate at all: not of a filtering that ends a
// tunnel, with an endpoint the engine takes, for slipstream with an EDNS size that is enough, and whose nearest summary
// carrying the engine's flag does not say false. An entry no summary carries the flag of stays, after those whose
// nearest flag is true (dnsprobe-v1 decides on the network).
func rankOf(e *Entry, kind Kind, country string, mobile bool) (rank, bool) {
	if e.Filtering == FilteringFamily || e.Filtering == FilteringRewrites {
		return rank{}, false
	}
	usable := false
	for _, endpoint := range e.Endpoints {
		usable = usable || takes(kind, endpoint)
	}
	if !usable || kind == KindSlipstream && slipstreamEDNSTooSmall(e, country) {
		return rank{}, false
	}
	r := rank{entry: e, tier: tierRank(e.Tier), rate: -1, filtering: filteringRank(e.Filtering)}
	// the nearest first, the newest first among as near (the file has them newest first)
	order := make([]int, len(e.Measurements))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(matchOf(e.Measurements[b], country, mobile), matchOf(e.Measurements[a], country, mobile))
	})
	decided, rated := false, false
	for _, i := range order {
		m := e.Measurements[i]
		if !decided {
			if result := engineResult(m, kind); result != nil {
				if !*result {
					return rank{}, false
				}
				r.match, decided = matchOf(m, country, mobile), true
			}
		}
		if !rated && m.RateQPS != nil {
			r.rate, r.notThrott, rated = int64(*m.RateQPS), m.Throttled != nil && !*m.Throttled, true
		}
	}
	if decided {
		r.measured = 1
	} else if len(order) > 0 {
		// not measured for this engine: the vantage match is the nearest summary's of any kind
		r.match = matchOf(e.Measurements[order[0]], country, mobile)
	}
	return r, true
}

// candidates are the resolvers of one entry for the engine, each form once: udp, tcp, dot, doh endpoints in that order
// for dnstt, the udp endpoints for the others.
func candidates(e *Entry, kind Kind, group Group) []Candidate {
	var out []Candidate
	add := func(endpoint Endpoint, resolver, serverName string, family int, bootstrap []string) {
		out = append(out, Candidate{
			Entry: e.Name(), Operator: e.Operator, Filtering: e.Filtering, Group: group, Transport: endpoint.Transport,
			Resolver: resolver, ServerName: serverName, Family: family, Bootstrap: bootstrap,
		})
	}
	familyOf := func(addr netip.Addr) int {
		if addr.Is4() {
			return 4
		}
		return 6
	}
	for _, transport := range []string{TransportUDP, TransportTCP, TransportDoT, TransportDoH} {
		for _, endpoint := range e.Endpoints {
			if endpoint.Transport != transport || !takes(kind, endpoint) {
				continue
			}
			addrs := slices.Concat(endpoint.V4, endpoint.V6)
			switch {
			case kind != KindDNSTT:
				for _, addr := range addrs {
					add(endpoint, bareAddress(addr, endpoint.Port), "", familyOf(addr), nil)
				}
			case transport == TransportUDP || transport == TransportTCP:
				for _, addr := range addrs {
					add(endpoint, transport+"://"+hostPort(addr, endpoint.Port), "", familyOf(addr), nil)
				}
			case transport == TransportDoT:
				host := endpoint.Host
				if addr, err := netip.ParseAddr(host); err == nil {
					// an address as the server name: the certificate is checked against the address
					addrs, host = []netip.Addr{addr}, ""
				}
				switch {
				case host != "" && len(addrs) > 0:
					// by the bootstrap address, with the server name the certificate is checked against
					for _, addr := range addrs {
						add(endpoint, "tls://"+hostPort(addr, endpoint.Port), host, familyOf(addr), nil)
					}
				case host != "":
					add(endpoint, "tls://"+host+":"+strconv.Itoa(int(endpoint.Port)), "", 0, nil)
				default:
					for _, addr := range addrs {
						add(endpoint, "tls://"+hostPort(addr, endpoint.Port), "", familyOf(addr), nil)
					}
				}
			case transport == TransportDoH:
				var bootstrap []string
				for _, addr := range addrs {
					bootstrap = append(bootstrap, addr.String())
				}
				add(endpoint, endpoint.URL, "", 0, bootstrap)
			}
		}
	}
	return out
}

// hostPort is an address and port with the port always written, an IPv6 address in brackets.
func hostPort(addr netip.Addr, port uint16) string {
	return netip.AddrPortFrom(addr, port).String()
}

// bareAddress is an address in the form of MasterDnsVPN's and slipstream's settings: IPv4[:port], [IPv6]:port or a bare
// IPv6, the port left out when it is 53.
func bareAddress(addr netip.Addr, port uint16) string {
	if port == 53 {
		return addr.String()
	}
	return hostPort(addr, port)
}

// dedupe keeps the first of each resolver of the same text, whichever entry gave it.
func dedupe(in []Candidate) []Candidate {
	seen := map[string]bool{}
	out := in[:0:0]
	for _, c := range in {
		key := c.Resolver + "\x00" + c.ServerName
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}

// WithFamilies is the candidates whose address is of a family the network has: v4 keeps those of IPv4, v6 those of
// IPv6; a candidate that names a host (Family 0) is kept either way. A v4-only network takes WithFamilies(c, true,
// false) before it takes a pool.
func WithFamilies(candidates []Candidate, v4, v6 bool) []Candidate {
	var out []Candidate
	for _, c := range candidates {
		if c.Family == 0 || c.Family == 4 && v4 || c.Family == 6 && v6 {
			out = append(out, c)
		}
	}
	return out
}

// Resolvers are the first max distinct resolvers of the candidates, as the engine's setting takes them: what
// MasterDnsVPN takes (max 0: all) and what slipstream takes (MaxSlipstreamResolvers). They are taken across the
// entries, so that one entry with three addresses cannot fill a pool of four: the IPv4 addresses first (and what
// names a host), one entry after another in the order Pick gave them, a round at a time, then the IPv6 ones the same
// way.
func Resolvers(candidates []Candidate, max int) []string {
	var entries []string
	queues := map[string][2][]string{}
	for _, c := range candidates {
		queue, seen := queues[c.Entry]
		if !seen {
			entries = append(entries, c.Entry)
		}
		phase := 0
		if c.Family == 6 {
			phase = 1
		}
		queue[phase] = append(queue[phase], c.Resolver)
		queues[c.Entry] = queue
	}
	var out []string
	taken := map[string]bool{}
	for phase := 0; phase < 2; phase++ {
		for round := 0; ; round++ {
			any := false
			for _, entry := range entries {
				queue := queues[entry][phase]
				if round >= len(queue) {
					continue
				}
				any = true
				if r := queue[round]; !taken[r] && (max <= 0 || len(out) < max) {
					taken[r] = true
					out = append(out, r)
				}
			}
			if !any {
				break
			}
		}
	}
	return out
}
