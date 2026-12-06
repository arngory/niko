package resolverlists

import (
	"strconv"
	"strings"

	"libcore/nikoresolvers"
)

// Choice is a resolver of a list in the form its engine's setting takes, and the transport it is reached over for the
// diagnostics ("udp", "tcp", "dot" or "doh": never an address).
type Choice struct {
	Transport string
	Resolver  string
}

const (
	// MaxDNSTT is how many candidates a list gives dnstt after the network's own resolvers: dnsprobe-v1 tries each, one
	// after another, so a long list is a long probe. The first ones are the best by the order of spec §7.
	MaxDNSTT = 12
	// MaxMasterDNS is how many resolvers a list gives MasterDnsVPN's pool.
	MaxMasterDNS = 8
)

// Engines as the apps name them (RayDnsResolvers.tunnelKind).
const (
	EngineDNSTT      = "dnstt"
	EngineMasterDNS  = "masterdns"
	EngineSlipstream = "slipstream"
)

// HasCountry says whether the list has entries of its own for the country: "the client keeps its hardcoded map for a
// country until a release has entries for that country" (spec §7). A country that is not known (empty, "C", "POSIX",
// anything but two letters: the device told none) has nothing: the global list's resolvers are not given in place of the
// hardcoded map, which for a country under whitelists may hold the only ones that work.
func HasCountry(l *nikoresolvers.List, country string) bool {
	country = strings.ToLower(strings.TrimSpace(country))
	if l == nil || len(country) != 2 || country[0] < 'a' || country[0] > 'z' || country[1] < 'a' || country[1] > 'z' {
		return false
	}
	for i := range l.Entries {
		if l.Entries[i].Country == country {
			return true
		}
	}
	return false
}

// ChoicesOf are the resolvers of the list for an engine in the order of spec §7, in the engine's form: nothing when the
// engine is not known, the list is nil or has no entries of the country (HasCountry), and so the caller's hardcoded
// map stays. v4 and v6 say which families the network has; neither is taken as both (no information is not "no
// network"). mobile says the network is a mobile one.
//
// dnstt takes a DoT entry by its name and a DoH one by its URL: both are resolved by the core's own dial, as the default
// resolver's is. The bootstrap addresses of a DoH entry, and the server name of a DoT one set with its address, are not
// used: the profile's dnstt tunnel carries one resolver string, and no TLS server name of its own. (The core's options
// have both, but a profile does not reach them, and a core change is not this one's.)
func ChoicesOf(l *nikoresolvers.List, engine, country string, mobile, v4, v6 bool) []Choice {
	if !HasCountry(l, country) {
		return nil
	}
	if !v4 && !v6 {
		v4, v6 = true, true
	}
	var kind nikoresolvers.Kind
	switch engine {
	case EngineDNSTT:
		kind = nikoresolvers.KindDNSTT
	case EngineMasterDNS, "masterdnsvpn":
		kind = nikoresolvers.KindMasterDNS
	case EngineSlipstream:
		kind = nikoresolvers.KindSlipstream
	default:
		return nil
	}
	picked := nikoresolvers.WithFamilies(l.Pick(strings.ToLower(strings.TrimSpace(country)), kind, mobile), v4, v6)
	var out []Choice
	switch kind {
	case nikoresolvers.KindDNSTT:
		seen := map[string]bool{}
		for _, c := range picked {
			resolver := byName(c)
			if seen[resolver] {
				continue
			}
			seen[resolver] = true
			out = append(out, Choice{Transport: c.Transport, Resolver: resolver})
			if len(out) == MaxDNSTT {
				break
			}
		}
	default:
		max := MaxMasterDNS
		if kind == nikoresolvers.KindSlipstream {
			max = nikoresolvers.MaxSlipstreamResolvers
		}
		for _, r := range nikoresolvers.Resolvers(picked, max) {
			out = append(out, Choice{Transport: nikoresolvers.TransportUDP, Resolver: r})
		}
	}
	return out
}

// byName is the candidate's resolver as dnstt's setting takes it where the endpoint has a name: "tls://host:port" for a
// DoT entry whose address came with a server name; the others as they are.
func byName(c nikoresolvers.Candidate) string {
	if c.ServerName == "" {
		return c.Resolver
	}
	if i := strings.LastIndexByte(c.Resolver, ':'); i > 0 {
		if _, err := strconv.Atoi(c.Resolver[i+1:]); err == nil {
			return "tls://" + c.ServerName + c.Resolver[i:]
		}
	}
	return "tls://" + c.ServerName
}
