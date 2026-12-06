package nikoresolvers

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The forms the engines take, as libcore/nikoconf checks them (config_parts.go's dnsttResolver and masterDNSResolver,
// slipstream.go's slipResolver; they are not exported, so they are written out here).
var (
	nikoconfDNSTT      = regexp.MustCompile(`^(https://[^\s]+|(tls|tcp|udp)://[^\s]+|[^\s/:]+(:[0-9]+)?|\[[0-9a-fA-F:]+\](:[0-9]+)?)$`)
	nikoconfMasterDNS  = regexp.MustCompile(`^([0-9.]+(/[0-9]+)?(:[0-9]+)?|\[[0-9a-fA-F:]+\](:[0-9]+)?|[0-9a-fA-F:]+(/[0-9]+)?)$`)
	nikoconfSlipstream = regexp.MustCompile(`^([0-9]{1,3}(\.[0-9]{1,3}){3}(:[0-9]{1,5})?|\[[0-9a-fA-F:]+\](:[0-9]{1,5})?|[0-9a-fA-F:]*:[0-9a-fA-F:]+)$`)
)

func decode(t testing.TB, v any) *List {
	t.Helper()
	list, err := DecodeList(canonical(v))
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func resolvers(c []Candidate) []string {
	out := []string{}
	for _, c := range c {
		out = append(out, c.Resolver)
	}
	return out
}

func entries(c []Candidate) []string {
	var out []string
	for _, c := range c {
		if len(out) == 0 || out[len(out)-1] != c.Entry {
			out = append(out, c.Entry)
		}
	}
	return out
}

// a list of entries made for a test: each is country/id with the endpoints and measurements given
type spec struct {
	country, id, filtering string
	endpoints              []any
	measurements           []any
}

func build(specs ...spec) map[string]any {
	var list []any
	for _, s := range specs {
		if s.filtering == "" {
			s.filtering = "none"
		}
		if s.endpoints == nil {
			s.endpoints = []any{ep("192.0.2." + fmt.Sprint(len(list)+1))}
		}
		if s.measurements == nil {
			s.measurements = []any{}
		}
		list = append(list, map[string]any{"asn": []any{}, "country": s.country, "id": s.id, "operator": s.id, "filtering": s.filtering,
			"endpoints": s.endpoints, "measurements": s.measurements})
	}
	return map[string]any{"v": 1, "also": map[string]any{}, "resolvers": list}
}

func ep(v4 string, port ...int) map[string]any {
	p := 53
	if len(port) > 0 {
		p = port[0]
	}
	return map[string]any{"transport": "udp", "port": p, "v4": []any{v4}, "v6": []any{}}
}

// m is a measurement from a vantage of a country and kind, with fields as key and value pairs
func m(country, kind string, fields ...any) map[string]any {
	out := map[string]any{"date": "2026-12-05", "vantage": map[string]any{"country": country, "kind": kind}}
	for i := 0; i+1 < len(fields); i += 2 {
		out[fields[i].(string)] = fields[i+1]
	}
	return out
}

func TestPickOrderOfTheSampleList(t *testing.T) {
	list := decode(t, sampleList())
	got := list.Pick("ru", KindDNSTT, false)
	want := []string{
		// ru: yandex-basic (none, 20 not throttled) before msk-ix (none, 5 throttled) before nsdi (blocklist-state, whatever
		// its rate); family-dns and rewriter left out; then the global list
		"udp://77.88.8.1:53", "udp://77.88.8.8:53", "udp://[2a02:6b8::feed:ff]:53",
		"udp://198.51.100.2:53",
		"udp://198.51.100.3:53",
		"udp://9.9.9.9:53", "udp://[2620:fe::fe]:53",
	}
	if !reflect.DeepEqual(resolvers(got), want) {
		t.Fatalf("%q", resolvers(got))
	}
	groups := map[string]Group{}
	for _, c := range got {
		groups[c.Entry] = c.Group
	}
	if groups["ru/yandex-basic"] != GroupCountry || groups["global/quad9"] != GroupGlobal || len(groups) != 4 {
		t.Fatalf("%v", groups)
	}
	if got[0].Operator != "YANDEX-BASIC" || got[0].Filtering != FilteringNone || got[0].Transport != "udp" {
		t.Fatalf("%+v", got[0])
	}
	// kz has nothing of its own: the entries its "also" names, ranked like the others (yandex-basic's measured rate
	// puts it before quad9, which names none), and the global list's entry quad9 is there already, once
	kz := list.Pick("kz", KindMasterDNS, true)
	if want := []string{"ru/yandex-basic", "global/quad9"}; !reflect.DeepEqual(entries(kz), want) {
		t.Fatalf("%q", entries(kz))
	}
	if kz[0].Group != GroupAlso || kz[len(kz)-1].Group != GroupAlso {
		t.Fatalf("%+v", kz)
	}
	if want := []string{"77.88.8.1", "77.88.8.8", "2a02:6b8::feed:ff", "9.9.9.9", "2620:fe::fe"}; !reflect.DeepEqual(resolvers(kz), want) {
		t.Fatalf("%q", resolvers(kz))
	}
	// what ranks alike stays in the order "also" gives
	tie := build(spec{country: "ru", id: "a"}, spec{country: "ru", id: "b"}, spec{country: "ru", id: "c"}, spec{country: "global", id: "g"})
	tie["also"] = map[string]any{"kz": []any{"ru/c", "ru/a", "ru/missing", "ru/b", "ru/a"}}
	if got, want := entries(decode(t, tie).Pick("kz", KindDNSTT, false)), []string{"ru/c", "ru/a", "ru/b", "global/g"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	// no country, a country in the wrong form, a country of no list: the global list alone
	for _, country := range []string{"", "RU", "rus", "r", "global", "zz", " ru"} {
		if got := entries(list.Pick(country, KindDNSTT, false)); !reflect.DeepEqual(got, []string{"global/quad9"}) {
			t.Errorf("%q: %q", country, got)
		}
	}
	// the list is not changed by it
	if again := list.Pick("ru", KindDNSTT, false); !reflect.DeepEqual(resolvers(again), want) {
		t.Fatal("not repeatable")
	}
}

func TestPickExclusions(t *testing.T) {
	list := decode(t, build(
		spec{country: "ru", id: "a", filtering: "family"},
		spec{country: "ru", id: "b", filtering: "rewrites"},
		spec{country: "ru", id: "c", filtering: "ads"},
		spec{country: "ru", id: "d", filtering: "something-new"},
		spec{country: "ru", id: "e", filtering: "malware"},
		spec{country: "global", id: "f", filtering: "family"},
		spec{country: "global", id: "g"},
	))
	for _, kind := range []Kind{KindDNSTT, KindMasterDNS, KindSlipstream} {
		got := list.Pick("ru", kind, false)
		// the unknown filtering is "unknown" and ranks lower than the ones that are fine
		if want := []string{"ru/c", "ru/e", "ru/d", "global/g"}; !reflect.DeepEqual(entries(got), want) {
			t.Errorf("%s: %q", kind, entries(got))
		}
		for _, c := range got {
			if c.Filtering == FilteringFamily || c.Filtering == FilteringRewrites {
				t.Errorf("%s: %+v", kind, c)
			}
		}
	}
	// blocklist-state is usable, ranked lower
	l := decode(t, build(spec{country: "ru", id: "a", filtering: "blocklist-state"}, spec{country: "ru", id: "b"}))
	if got := entries(l.Pick("ru", KindDNSTT, false)); !reflect.DeepEqual(got, []string{"ru/b", "ru/a"}) {
		t.Errorf("%q", got)
	}
	if got := l.Pick("ru", "someengine", false); got != nil {
		t.Errorf("an unknown engine: %v", got)
	}
	if got := (*List)(nil).Pick("ru", KindDNSTT, false); got != nil {
		t.Errorf("no list: %v", got)
	}
}

func TestPickRanksByTheMeasurements(t *testing.T) {
	list := decode(t, build(
		// a session of dnstt worked from a hosting vantage of the country
		spec{country: "ru", id: "hosting", measurements: []any{m("ru", "hosting", "dnstt", true)}},
		// from a mobile one
		spec{country: "ru", id: "mobile", measurements: []any{m("ru", "mobile", "dnstt", true)}},
		// from a wired one
		spec{country: "ru", id: "wired", measurements: []any{m("ru", "wired", "dnstt", true)}},
		// from another country
		spec{country: "ru", id: "abroad", measurements: []any{m("de", "mobile", "dnstt", true)}},
		// no session of dnstt, a small probe came back
		spec{country: "ru", id: "probe", measurements: []any{m("ru", "mobile", "probe_small", true)}},
		// nothing measured that says anything
		spec{country: "ru", id: "nothing"},
		// a session of dnstt failed
		spec{country: "ru", id: "failed", measurements: []any{m("ru", "mobile", "dnstt", false)}},
		// a small probe sent and none came back
		spec{country: "ru", id: "silent", measurements: []any{m("ru", "mobile", "probe_small", false)}},
	))
	// a mobile network: the country's mobile summary weighs most, then the country, then abroad; below the ones where
	// the engine worked: a carrying resolver, no evidence, then the ones that failed
	if got, want := entries(list.Pick("ru", KindDNSTT, true)), []string{"ru/mobile", "ru/hosting", "ru/wired", "ru/abroad", "ru/probe", "ru/nothing", "ru/failed", "ru/silent"}; !reflect.DeepEqual(got, want) {
		t.Errorf("mobile: %q", got)
	}
	// not a mobile network: the wired one first
	if got, want := entries(list.Pick("ru", KindDNSTT, false)), []string{"ru/wired", "ru/hosting", "ru/mobile", "ru/abroad", "ru/probe", "ru/nothing", "ru/failed", "ru/silent"}; !reflect.DeepEqual(got, want) {
		t.Errorf("wired: %q", got)
	}
	// with no country the tiers are the same for everything, and the file's order stands
	if got := entries(list.Pick("", KindDNSTT, true)); len(got) != 0 {
		t.Errorf("no country: %q", got)
	}

	// the tunnel booleans are the engine's own: a session of another engine is evidence of a carrying resolver
	engines := decode(t, build(
		spec{country: "ru", id: "dnstt-only", measurements: []any{m("ru", "hosting", "dnstt", true, "masterdns", false, "slipstream", false)}},
		spec{country: "ru", id: "master-only", measurements: []any{m("ru", "hosting", "dnstt", false, "masterdns", true)}},
		spec{country: "ru", id: "slip-only", measurements: []any{m("ru", "hosting", "slipstream", true)}},
	))
	for kind, want := range map[Kind][]string{
		KindDNSTT:      {"ru/dnstt-only", "ru/slip-only", "ru/master-only"},
		KindMasterDNS:  {"ru/master-only", "ru/slip-only", "ru/dnstt-only"},
		KindSlipstream: {"ru/slip-only", "ru/master-only", "ru/dnstt-only"},
	} {
		if got := entries(engines.Pick("ru", kind, false)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}

	// the nearest evidence decides, not a pooled count: a failure on this kind of network beats a success elsewhere
	near := decode(t, build(
		spec{country: "ru", id: "works-abroad", measurements: []any{m("de", "mobile", "dnstt", true)}},
		spec{country: "ru", id: "fails-here", measurements: []any{m("ru", "mobile", "dnstt", false), m("ru", "hosting", "dnstt", true)}},
		spec{country: "ru", id: "works-here", measurements: []any{m("ru", "mobile", "dnstt", true), m("ru", "hosting", "dnstt", false)}},
	))
	if got, want := entries(near.Pick("ru", KindDNSTT, true)), []string{"ru/works-here", "ru/works-abroad", "ru/fails-here"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	// and the newest of equally near ones (the file has them newest first)
	newest := decode(t, build(
		spec{country: "ru", id: "recovered", measurements: []any{m("ru", "mobile", "dnstt", true), m("ru", "mobile", "dnstt", false)}},
		spec{country: "ru", id: "broke", measurements: []any{m("ru", "mobile", "dnstt", false), m("ru", "mobile", "dnstt", true)}},
	))
	if got, want := entries(newest.Pick("ru", KindDNSTT, true)), []string{"ru/recovered", "ru/broke"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

func TestPickRanksByTheRate(t *testing.T) {
	list := decode(t, build(
		spec{country: "ru", id: "throttled-30", measurements: []any{m("ru", "hosting", "dnstt", true, "rate_qps", 30, "throttled", true)}},
		spec{country: "ru", id: "clear-30", measurements: []any{m("ru", "hosting", "dnstt", true, "rate_qps", 30, "throttled", false)}},
		spec{country: "ru", id: "throttled-5", measurements: []any{m("ru", "hosting", "dnstt", true, "rate_qps", 5, "throttled", true)}},
		spec{country: "ru", id: "clear-50", measurements: []any{m("ru", "hosting", "dnstt", true, "rate_qps", 50, "throttled", false)}},
		spec{country: "ru", id: "no-rate", measurements: []any{m("ru", "hosting", "dnstt", true)}},
		spec{country: "ru", id: "clear-3", measurements: []any{m("ru", "hosting", "dnstt", true, "rate_qps", 3, "throttled", false)}},
	))
	// a higher throttling point, or "not reached" at a higher rate, first; at one rate, not throttled first; none known last
	want := []string{"ru/clear-50", "ru/clear-30", "ru/throttled-30", "ru/throttled-5", "ru/clear-3", "ru/no-rate"}
	if got := entries(list.Pick("ru", KindDNSTT, false)); !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	// the rate is of the nearest measurement that has one
	both := decode(t, build(
		spec{country: "ru", id: "a", measurements: []any{m("ru", "hosting", "dnstt", true, "rate_qps", 50, "throttled", false), m("ru", "mobile", "dnstt", true, "rate_qps", 2, "throttled", true)}},
		spec{country: "ru", id: "b", measurements: []any{m("ru", "mobile", "dnstt", true, "rate_qps", 10, "throttled", true)}},
	))
	if got, want := entries(both.Pick("ru", KindDNSTT, true)), []string{"ru/b", "ru/a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

func TestPickSlipstream(t *testing.T) {
	list := decode(t, build(
		spec{country: "ru", id: "small", endpoints: []any{ep("192.0.2.10")}, measurements: []any{m("ru", "hosting", "slipstream", true, "edns", 512)}},
		spec{country: "ru", id: "limit", endpoints: []any{ep("192.0.2.11")}, measurements: []any{m("ru", "hosting", "edns", 1206)}},
		spec{country: "ru", id: "below", endpoints: []any{ep("192.0.2.12")}, measurements: []any{m("ru", "hosting", "edns", 1205)}},
		spec{country: "ru", id: "unmeasured", endpoints: []any{ep("192.0.2.13")}},
		spec{country: "ru", id: "large", endpoints: []any{ep("192.0.2.14")}, measurements: []any{m("ru", "hosting", "edns", 4096)}},
		// any measurement below 1206 leaves the entry out, from whichever vantage
		spec{country: "ru", id: "mixed", endpoints: []any{ep("192.0.2.15")}, measurements: []any{m("ru", "hosting", "edns", 4096), m("de", "wired", "edns", 1000)}},
		// a measurement of a vantage kind this reader does not know was skipped when decoding, and does not count
		spec{country: "ru", id: "satellite", endpoints: []any{ep("192.0.2.16")}, measurements: []any{m("ru", "satellite", "edns", 100)}},
		// only the udp endpoints
		spec{country: "ru", id: "dot-only", endpoints: []any{map[string]any{"transport": "dot", "port": 853, "host": "dns.example", "v4": []any{"192.0.2.17"}, "v6": []any{}}}},
	))
	got := list.Pick("ru", KindSlipstream, false)
	// the ones measured at 1206 or more first (an EDNS size that is known to be enough), then the unmeasured, in file order
	if want := []string{"ru/limit", "ru/large", "ru/unmeasured", "ru/satellite"}; !reflect.DeepEqual(entries(got), want) {
		t.Errorf("%q", entries(got))
	}
	// the same list for dnstt keeps the small ones, and the dot-only entry
	if got := entries(list.Pick("ru", KindDNSTT, false)); len(got) != 8 {
		t.Errorf("%q", got)
	}
	// the pool slipstream takes: 4 at most, each once, in order
	pool := Resolvers(got, MaxSlipstreamResolvers)
	if want := []string{"192.0.2.11", "192.0.2.14", "192.0.2.13", "192.0.2.16"}; !reflect.DeepEqual(pool, want) {
		t.Errorf("%q", pool)
	}
	if all := Resolvers(got, 0); len(all) != 4 {
		t.Errorf("%q", all)
	}
	if two := Resolvers(got, 2); len(two) != 2 {
		t.Errorf("%q", two)
	}
}

func TestPickFormsOfTheEngines(t *testing.T) {
	endpoints := []any{
		map[string]any{"transport": "doh", "url": "https://dns.example/dns-query", "host": "dns.example", "v4": []any{"192.0.2.4"}, "v6": []any{"2001:db8::4"}},
		map[string]any{"transport": "dot", "port": 853, "host": "dns.example", "v4": []any{"192.0.2.2"}, "v6": []any{"2001:db8::2"}},
		map[string]any{"transport": "dot", "port": 8853, "host": "named.example", "v4": []any{}, "v6": []any{}},
		map[string]any{"transport": "dot", "port": 853, "v4": []any{"192.0.2.3"}, "v6": []any{}},
		map[string]any{"transport": "doh", "url": "https://192.0.2.5/dns-query", "v4": []any{}, "v6": []any{}},
		map[string]any{"transport": "tcp", "port": 53, "v4": []any{"192.0.2.1"}, "v6": []any{}},
		map[string]any{"transport": "udp", "port": 53, "v4": []any{"192.0.2.1", "192.0.2.9"}, "v6": []any{"2001:db8::1"}},
		map[string]any{"transport": "udp", "port": 5353, "v4": []any{"192.0.2.1"}, "v6": []any{"2001:db8::1"}},
	}
	list := decode(t, build(spec{country: "ru", id: "all", endpoints: endpoints}))
	dnstt := list.Pick("ru", KindDNSTT, false)
	// udp, tcp, dot, doh; v4 before v6
	want := []string{
		"udp://192.0.2.1:53", "udp://192.0.2.9:53", "udp://[2001:db8::1]:53", "udp://192.0.2.1:5353", "udp://[2001:db8::1]:5353",
		"tcp://192.0.2.1:53",
		"tls://192.0.2.2:853", "tls://[2001:db8::2]:853", "tls://named.example:8853", "tls://192.0.2.3:853",
		"https://dns.example/dns-query", "https://192.0.2.5/dns-query",
	}
	if !reflect.DeepEqual(resolvers(dnstt), want) {
		t.Fatalf("%q", resolvers(dnstt))
	}
	for _, c := range dnstt {
		if !nikoconfDNSTT.MatchString(c.Resolver) {
			t.Errorf("dnstt does not take %q", c.Resolver)
		}
		// a DoT address by its bootstrap address carries the name to check the certificate against
		switch c.Resolver {
		case "tls://192.0.2.2:853", "tls://[2001:db8::2]:853":
			if c.ServerName != "dns.example" || c.Transport != "dot" {
				t.Errorf("%+v", c)
			}
		case "tls://named.example:8853", "tls://192.0.2.3:853", "udp://192.0.2.1:53":
			if c.ServerName != "" {
				t.Errorf("%+v", c)
			}
		case "https://dns.example/dns-query":
			if !reflect.DeepEqual(c.Bootstrap, []string{"192.0.2.4", "2001:db8::4"}) || c.Transport != "doh" {
				t.Errorf("%+v", c)
			}
		case "https://192.0.2.5/dns-query":
			if len(c.Bootstrap) != 0 {
				t.Errorf("%+v", c)
			}
		}
	}
	// MasterDnsVPN and slipstream: the addresses of the udp endpoints, the port left out when it is 53, an IPv6 address
	// bare then and in brackets with a port otherwise
	wantUDP := []string{"192.0.2.1", "192.0.2.9", "2001:db8::1", "192.0.2.1:5353", "[2001:db8::1]:5353"}
	for kind, re := range map[Kind]*regexp.Regexp{KindMasterDNS: nikoconfMasterDNS, KindSlipstream: nikoconfSlipstream} {
		got := list.Pick("ru", kind, false)
		if !reflect.DeepEqual(resolvers(got), wantUDP) {
			t.Errorf("%s: %q", kind, resolvers(got))
		}
		for _, c := range got {
			if !re.MatchString(c.Resolver) || c.Transport != "udp" || c.ServerName != "" || c.Bootstrap != nil {
				t.Errorf("%s does not take %+v", kind, c)
			}
		}
	}
	// the same address of two entries is one resolver, of the first
	twin := decode(t, build(
		spec{country: "ru", id: "a", endpoints: []any{ep("192.0.2.1")}},
		spec{country: "ru", id: "b", endpoints: []any{ep("192.0.2.1"), ep("192.0.2.2")}},
	))
	if got := twin.Pick("ru", KindMasterDNS, false); !reflect.DeepEqual(resolvers(got), []string{"192.0.2.1", "192.0.2.2"}) || got[0].Entry != "ru/a" || got[1].Entry != "ru/b" {
		t.Errorf("%+v", got)
	}
	// an entry with a dot or a doh endpoint alone has no candidates for the engines that take udp only
	for _, endpoint := range []map[string]any{endpoints[1].(map[string]any), endpoints[0].(map[string]any), endpoints[5].(map[string]any)} {
		l := decode(t, build(spec{country: "ru", id: "x", endpoints: []any{endpoint}}))
		if got := l.Pick("ru", KindMasterDNS, false); len(got) != 0 {
			t.Errorf("%v: %v", endpoint["transport"], got)
		}
		if got := l.Pick("ru", KindSlipstream, false); len(got) != 0 {
			t.Errorf("%v: %v", endpoint["transport"], got)
		}
		if got := l.Pick("ru", KindDNSTT, false); len(got) == 0 {
			t.Errorf("%v: dnstt takes it", endpoint["transport"])
		}
	}
}

func TestPickOfEveryCandidateTheEnginesTake(t *testing.T) {
	// whatever the sample list gives, the engines take: every form against their own check
	list := decode(t, sampleList())
	for _, country := range []string{"ru", "kz", "", "zz"} {
		for _, mobile := range []bool{false, true} {
			for kind, re := range map[Kind]*regexp.Regexp{KindDNSTT: nikoconfDNSTT, KindMasterDNS: nikoconfMasterDNS, KindSlipstream: nikoconfSlipstream} {
				for _, c := range list.Pick(country, kind, mobile) {
					if !re.MatchString(c.Resolver) || strings.ContainsAny(c.Resolver, " \t\n") {
						t.Errorf("%s %q: %q", kind, country, c.Resolver)
					}
				}
			}
		}
	}
}
