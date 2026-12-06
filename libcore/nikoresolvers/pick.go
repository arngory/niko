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
	// Bootstrap are the addresses of a DoH endpoint to connect to, as "IP" strings, when the file gives any. dnstt's
	// DoH dial resolves the URL's host itself today (spec §6), so these are for the client work that uses them.
	Bootstrap []string
}

// Pick is the candidates for an engine from a country, in the order to try them (spec §7):
//
//   - that country's entries, then those its "also" names, then the global list's; each entry once. A country that is
//     empty or not two lower-case letters has the global list alone;
//   - entries of filtering family and rewrites left out (§2.5), always;
//   - inside each of the three groups, the entries ranked by their measurements: first by what the tunnel did
//     (a session of this engine that worked, then any evidence of a carrying resolver, then none, then one that
//     failed), where the evidence is the nearest measurement: of the country, and of the kind of network (mobile for
//     a mobile network, wired otherwise) before another of the country, before one of another country, the newest
//     first; then the entry's tier of that evidence; then the filtering (none, malware and ads before blocklist-state
//     and unknown, which "rank lower"); for slipstream an EDNS size measured at 1206 or more before none measured;
//     then the rate (a higher throttling point, or "not reached" at a higher rate, first; at one rate, not
//     throttled first; none known last); the file's order breaks the rest;
//   - for slipstream, entries with a measured EDNS below 1206 left out, whichever vantage measured it: its packets
//     do not come back whole through them and it has no TCP to fall back to;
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
	var countryEntries, alsoEntries, globalEntries []*Entry
	taken := map[*Entry]bool{}
	take := func(e *Entry, into *[]*Entry) {
		if e == nil || taken[e] || !usable(e, kind) {
			return
		}
		taken[e] = true
		*into = append(*into, e)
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
		name    Group
		entries []*Entry
	}{{GroupCountry, countryEntries}, {GroupAlso, alsoEntries}, {GroupGlobal, globalEntries}} {
		ranked := make([]rank, len(group.entries))
		for i, e := range group.entries {
			ranked[i] = rankOf(e, kind, country, mobile)
		}
		slices.SortStableFunc(ranked, func(a, b rank) int { return a.compare(b) })
		for _, r := range ranked {
			out = append(out, candidates(r.entry, kind, group.name)...)
		}
	}
	return dedupe(out)
}

// usable says whether an entry may be a candidate of the engine at all: not of a filtering that ends a tunnel, with an
// endpoint the engine takes, and for slipstream with no measured EDNS below 1206.
func usable(e *Entry, kind Kind) bool {
	if e.Filtering == FilteringFamily || e.Filtering == FilteringRewrites {
		return false
	}
	if kind == KindSlipstream {
		for _, m := range e.Measurements {
			if m.EDNS != nil && *m.EDNS < MinSlipstreamEDNS {
				return false
			}
		}
	}
	for _, endpoint := range e.Endpoints {
		if takes(kind, endpoint) {
			return true
		}
	}
	return false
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

// rank is what an entry is ranked by, a bigger one is first: see Pick.
type rank struct {
	entry     *Entry
	class     int // what the tunnel did: 3 a session of the engine worked, 2 a carrying resolver, 1 no evidence, 0 failed
	tier      int // 3 the country's own kind of network, 2 the country, 1 elsewhere, 0 no evidence
	filtering int // 0 best
	edns      bool
	rate      int64 // -1 none known
	notThrott bool
}

func (a rank) compare(b rank) int {
	if c := cmp.Compare(b.class, a.class); c != 0 {
		return c
	}
	if c := cmp.Compare(b.tier, a.tier); c != 0 {
		return c
	}
	if c := cmp.Compare(a.filtering, b.filtering); c != 0 {
		return c
	}
	if a.edns != b.edns {
		if a.edns {
			return -1
		}
		return 1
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

// tierOf is how near a measurement is to the user: from the same country and the kind of network the user is on, from
// the same country, from elsewhere.
func tierOf(m Measurement, country string, mobile bool) int {
	switch {
	case country != "" && m.Vantage.Country == country && m.Vantage.Kind == networkKind(mobile):
		return 3
	case country != "" && m.Vantage.Country == country:
		return 2
	}
	return 1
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
	}
	// blocklist-state and unknown: usable, "rank it lower"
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

func isTrue(b *bool) bool { return b != nil && *b }

// carries says whether a measurement shows the resolver carrying a tunnel's queries: "probe_small is true, or a
// session of any engine worked" (spec §4.1).
func carries(m Measurement) bool {
	return isTrue(m.ProbeSmall) || isTrue(m.DNSTT) || isTrue(m.MasterDNS) || isTrue(m.Slipstream)
}

func rankOf(e *Entry, kind Kind, country string, mobile bool) rank {
	r := rank{entry: e, class: 1, rate: -1, filtering: filteringRank(e.Filtering)}
	// the nearest first, the newest first among as near (the file has them newest first)
	order := make([]int, len(e.Measurements))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(tierOf(e.Measurements[b], country, mobile), tierOf(e.Measurements[a], country, mobile))
	})
	decided, rated := false, false
	for _, i := range order {
		m := e.Measurements[i]
		if !decided {
			switch result := engineResult(m, kind); {
			case isTrue(result):
				r.class, r.tier, decided = 3, tierOf(m, country, mobile), true
			case result != nil:
				r.class, r.tier, decided = 0, tierOf(m, country, mobile), true
			case carries(m):
				r.class, r.tier, decided = 2, tierOf(m, country, mobile), true
			case m.ProbeSmall != nil:
				r.class, r.tier, decided = 0, tierOf(m, country, mobile), true
			}
		}
		if !rated && m.RateQPS != nil {
			r.rate, r.notThrott, rated = int64(*m.RateQPS), m.Throttled != nil && !*m.Throttled, true
		}
		if kind == KindSlipstream && m.EDNS != nil && *m.EDNS >= MinSlipstreamEDNS {
			r.edns = true
		}
	}
	return r
}

// candidates are the resolvers of one entry for the engine, each form once: udp, tcp, dot, doh endpoints in that order
// for dnstt, the udp endpoints for the others.
func candidates(e *Entry, kind Kind, group Group) []Candidate {
	var out []Candidate
	add := func(endpoint Endpoint, resolver, serverName string, bootstrap []string) {
		out = append(out, Candidate{
			Entry: e.Name(), Operator: e.Operator, Filtering: e.Filtering, Group: group, Transport: endpoint.Transport,
			Resolver: resolver, ServerName: serverName, Bootstrap: bootstrap,
		})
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
					add(endpoint, bareAddress(addr, endpoint.Port), "", nil)
				}
			case transport == TransportUDP || transport == TransportTCP:
				for _, addr := range addrs {
					add(endpoint, transport+"://"+hostPort(addr, endpoint.Port), "", nil)
				}
			case transport == TransportDoT:
				switch {
				case endpoint.Host != "" && len(addrs) > 0:
					// by the bootstrap address, with the server name the certificate is checked against
					for _, addr := range addrs {
						add(endpoint, "tls://"+hostPort(addr, endpoint.Port), endpoint.Host, nil)
					}
				case endpoint.Host != "":
					add(endpoint, "tls://"+endpoint.Host+":"+strconv.Itoa(int(endpoint.Port)), "", nil)
				default:
					for _, addr := range addrs {
						add(endpoint, "tls://"+hostPort(addr, endpoint.Port), "", nil)
					}
				}
			case transport == TransportDoH:
				var bootstrap []string
				for _, addr := range addrs {
					bootstrap = append(bootstrap, addr.String())
				}
				add(endpoint, endpoint.URL, "", bootstrap)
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

// Resolvers are the first max distinct resolvers of the candidates, as the engine's setting takes them: what
// MasterDnsVPN takes (max 0: all) and what slipstream takes (MaxSlipstreamResolvers). Candidates are in the order Pick
// gave them.
func Resolvers(candidates []Candidate, max int) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range candidates {
		if seen[c.Resolver] || max > 0 && len(out) >= max {
			continue
		}
		seen[c.Resolver] = true
		out = append(out, c.Resolver)
	}
	return out
}
