package nikoresolvers

import (
	"fmt"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The forms the engines take, as libcore/nikoconf checks them (config_parts.go's dnsttResolver and masterDNSResolver,
// slipstream.go's slipResolver; they are not exported, so they are written out here).
const javaSpace = ` \t\n\x0B\f\r`

var (
	nikoconfDNSTT      = regexp.MustCompile(`^(https://[^` + javaSpace + `]+|(tls|tcp|udp)://[^` + javaSpace + `]+|[^` + javaSpace + `/:]+(:[0-9]+)?|\[[0-9a-fA-F:]+\](:[0-9]+)?)$`)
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
	tier                   string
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
			// a session of every engine worked, from a hosting vantage of the country
			s.measurements = []any{m("ru", "hosting", "dnstt", true, "masterdns", true, "slipstream", true)}
		}
		entry := map[string]any{"asn": []any{}, "country": s.country, "id": s.id, "operator": s.id, "filtering": s.filtering,
			"endpoints": s.endpoints, "measurements": s.measurements}
		if s.tier != "" {
			entry["tier"] = s.tier
		}
		list = append(list, entry)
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

// md is m of a day
func md(date, country, kind string, fields ...any) map[string]any {
	out := m(country, kind, fields...)
	out["date"] = date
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
	kz := list.Pick("kz", KindDNSTT, true)
	if want := []string{"ru/yandex-basic", "global/quad9"}; !reflect.DeepEqual(entries(kz), want) {
		t.Fatalf("%q", entries(kz))
	}
	if kz[0].Group != GroupAlso || kz[len(kz)-1].Group != GroupAlso {
		t.Fatalf("%+v", kz)
	}
	if want := []string{"udp://77.88.8.1:53", "udp://77.88.8.8:53", "udp://[2a02:6b8::feed:ff]:53", "udp://9.9.9.9:53", "udp://[2620:fe::fe]:53"}; !reflect.DeepEqual(resolvers(kz), want) {
		t.Fatalf("%q", resolvers(kz))
	}
	// the sample list has sessions of dnstt only: another engine's candidates are all unmeasured for it, and stay in the
	// order the other keys give (the rate and the filtering of the nearest summary of any engine)
	if got, want := entries(list.Pick("ru", KindMasterDNS, false)), []string{"ru/yandex-basic", "ru/msk-ix", "ru/nsdi", "global/quad9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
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

func TestPickKeepsTheEntriesWhoseEngineWorked(t *testing.T) {
	list := decode(t, build(
		spec{country: "ru", id: "hosting", measurements: []any{m("ru", "hosting", "dnstt", true)}},
		spec{country: "ru", id: "mobile", measurements: []any{m("ru", "mobile", "dnstt", true)}},
		spec{country: "ru", id: "wired", measurements: []any{m("ru", "wired", "dnstt", true)}},
		spec{country: "ru", id: "abroad", measurements: []any{m("de", "mobile", "dnstt", true)}},
		// a carrying resolver by a small probe, or by another engine, is no session of this one
		spec{country: "ru", id: "probe", measurements: []any{m("ru", "mobile", "probe_small", true)}},
		spec{country: "ru", id: "other-engine", measurements: []any{m("ru", "mobile", "masterdns", true)}},
		spec{country: "ru", id: "nothing", measurements: []any{}},
		spec{country: "ru", id: "failed", measurements: []any{m("ru", "mobile", "dnstt", false)}},
		spec{country: "ru", id: "silent", measurements: []any{m("ru", "mobile", "probe_small", false)}},
		spec{country: "ru", id: "satellite", measurements: []any{m("ru", "satellite", "dnstt", true)}},
	))
	// the entries where a session of the engine worked first, then those no summary says anything of for it (a probe, or
	// another engine's session, is nothing of this one; "failed" is out); a mobile network weighs the country's mobile
	// summary most
	if got, want := entries(list.Pick("ru", KindDNSTT, true)), []string{"ru/mobile", "ru/hosting", "ru/wired", "ru/abroad", "ru/probe", "ru/other-engine", "ru/silent", "ru/nothing", "ru/satellite"}; !reflect.DeepEqual(got, want) {
		t.Errorf("mobile: %q", got)
	}
	// not a mobile network: the wired one first
	if got, want := entries(list.Pick("ru", KindDNSTT, false)), []string{"ru/wired", "ru/hosting", "ru/mobile", "ru/abroad", "ru/probe", "ru/other-engine", "ru/silent", "ru/nothing", "ru/satellite"}; !reflect.DeepEqual(got, want) {
		t.Errorf("wired: %q", got)
	}
	// with no country, only the kind of network is a match
	if got := entries(list.Pick("", KindDNSTT, true)); len(got) != 0 {
		t.Errorf("no country: %q", got)
	}

	// the tunnel results are the engine's own
	engines := decode(t, build(
		spec{country: "ru", id: "dnstt-only", measurements: []any{m("ru", "hosting", "dnstt", true, "masterdns", false, "slipstream", false)}},
		spec{country: "ru", id: "master-only", measurements: []any{m("ru", "hosting", "dnstt", false, "masterdns", true)}},
		spec{country: "ru", id: "slip-only", measurements: []any{m("ru", "hosting", "slipstream", true)}},
	))
	for kind, want := range map[Kind][]string{
		// the engine's own flag first; an entry unmeasured for it after; one whose flag is false out
		KindDNSTT:      {"ru/dnstt-only", "ru/slip-only"},
		KindMasterDNS:  {"ru/master-only", "ru/slip-only"},
		KindSlipstream: {"ru/slip-only", "ru/master-only"},
	} {
		if got := entries(engines.Pick("ru", kind, false)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}

	// the nearest result decides, not a pooled count: a failure on this kind of network in the country leaves the
	// entry out though it worked elsewhere
	near := decode(t, build(
		spec{country: "ru", id: "works-abroad", measurements: []any{m("de", "mobile", "dnstt", true)}},
		spec{country: "ru", id: "fails-here", measurements: []any{m("ru", "mobile", "dnstt", false), m("ru", "hosting", "dnstt", true)}},
		spec{country: "ru", id: "works-here", measurements: []any{m("ru", "mobile", "dnstt", true), m("ru", "hosting", "dnstt", false)}},
	))
	if got, want := entries(near.Pick("ru", KindDNSTT, true)), []string{"ru/works-here", "ru/works-abroad"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	// and the newest of equally near ones (the file has them newest first)
	newest := decode(t, build(
		spec{country: "ru", id: "recovered", measurements: []any{m("ru", "mobile", "dnstt", true), m("ru", "mobile", "dnstt", false)}},
		spec{country: "ru", id: "broke", measurements: []any{m("ru", "mobile", "dnstt", false), m("ru", "mobile", "dnstt", true)}},
	))
	if got, want := entries(newest.Pick("ru", KindDNSTT, true)), []string{"ru/recovered"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

// each step of the ranking, alone: the others equal
func TestPickRankingSteps(t *testing.T) {
	works := func(country, kind string) []any { return []any{m(country, kind, "dnstt", true)} }
	order := func(l map[string]any, mobile bool) []string {
		return entries(decode(t, l).Pick("ru", KindDNSTT, mobile))
	}

	// the entry's tier: isp, national, global, then none and what is not known, which are one tier (the file's order)
	if got, want := order(build(
		spec{country: "ru", id: "none"},
		spec{country: "ru", id: "future", tier: "regional"},
		spec{country: "ru", id: "global", tier: "global"},
		spec{country: "ru", id: "national", tier: "national"},
		spec{country: "ru", id: "isp", tier: "isp"},
		spec{country: "ru", id: "future-too", tier: ""},
	), false), []string{"ru/isp", "ru/national", "ru/global", "ru/none", "ru/future", "ru/future-too"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tier: %q", got)
	}
	// the vantage: the country first, then the kind of network
	match := build(
		spec{country: "ru", id: "neither", measurements: works("de", "hosting")},
		spec{country: "ru", id: "kind-only", measurements: works("de", "mobile")},
		spec{country: "ru", id: "country-only", measurements: works("ru", "hosting")},
		spec{country: "ru", id: "both", measurements: works("ru", "mobile")},
	)
	if got, want := order(match, true), []string{"ru/both", "ru/country-only", "ru/kind-only", "ru/neither"}; !reflect.DeepEqual(got, want) {
		t.Errorf("vantage: %q", got)
	}
	// a wired network: the same country and kind is wired
	if got := order(build(spec{country: "ru", id: "a", measurements: works("ru", "mobile")}, spec{country: "ru", id: "b", measurements: works("ru", "wired")}), false); !reflect.DeepEqual(got, []string{"ru/b", "ru/a"}) {
		t.Errorf("a wired network: %q", got)
	}
	// the filtering: none, malware and ads alike, then unknown, then blocklist-state
	if got, want := order(build(
		spec{country: "ru", id: "blocklist", filtering: "blocklist-state"},
		spec{country: "ru", id: "unknown", filtering: "unknown"},
		spec{country: "ru", id: "future", filtering: "something-new"},
		spec{country: "ru", id: "ads", filtering: "ads"},
		spec{country: "ru", id: "malware", filtering: "malware"},
		spec{country: "ru", id: "none", filtering: "none"},
	), false), []string{"ru/ads", "ru/malware", "ru/none", "ru/unknown", "ru/future", "ru/blocklist"}; !reflect.DeepEqual(got, want) {
		t.Errorf("filtering: %q", got)
	}
	// the rate has its own test; an entry with none is after those that have
	// and each step decides before the next: the tier beats the vantage, the vantage the filtering, the filtering the rate
	rated := func(country, kind string, qps int) []any {
		return []any{m(country, kind, "dnstt", true, "rate_qps", qps, "throttled", false)}
	}
	if got, want := order(build(
		spec{country: "ru", id: "near", measurements: works("ru", "mobile")},
		spec{country: "ru", id: "far-isp", tier: "isp", measurements: works("de", "hosting")},
	), true), []string{"ru/far-isp", "ru/near"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tier before the vantage: %q", got)
	}
	if got, want := order(build(
		spec{country: "ru", id: "clean-far", measurements: works("de", "hosting")},
		spec{country: "ru", id: "blocklisted-near", filtering: "blocklist-state", measurements: works("ru", "mobile")},
	), true), []string{"ru/blocklisted-near", "ru/clean-far"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the vantage before the filtering: %q", got)
	}
	if got, want := order(build(
		spec{country: "ru", id: "fast-blocklisted", filtering: "blocklist-state", measurements: rated("ru", "mobile", 50)},
		spec{country: "ru", id: "slow-clean", measurements: rated("ru", "mobile", 3)},
	), true), []string{"ru/slow-clean", "ru/fast-blocklisted"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the filtering before the rate: %q", got)
	}
	// groups come before ranks: a global entry of the isp tier is after a country entry of none
	if got, want := entries(decode(t, build(
		spec{country: "global", id: "g", tier: "isp"}, spec{country: "ru", id: "r"},
	)).Pick("ru", KindDNSTT, false)), []string{"ru/r", "global/g"}; !reflect.DeepEqual(got, want) {
		t.Errorf("groups: %q", got)
	}
	// "tier" is an optional string: of another type it refuses the file
	for _, tier := range []string{"null", "1", "[]", "true"} {
		if _, err := DecodeList(listText(entry("tier", tier))); err == nil {
			t.Errorf("a tier of %s", tier)
		}
	}
	list, err := DecodeList(listText(entry("tier", `"national"`) + "," + entry("id", `"two"`, "tier", `"far-future"`) + "," + entry("id", `"three"`)))
	if err != nil || list.Entries[0].Tier != TierNational || list.Entries[1].Tier != TierUnknown || list.Entries[2].Tier != TierUnknown {
		t.Errorf("%+v %v", list, err)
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
	slip := func(country string, edns int) map[string]any {
		return m(country, "hosting", "slipstream", true, "edns", edns)
	}
	day := func(date, country string, edns int) map[string]any {
		return md(date, country, "hosting", "slipstream", true, "edns", edns)
	}
	list := decode(t, build(
		spec{country: "ru", id: "small", endpoints: []any{ep("192.0.2.10")}, measurements: []any{slip("ru", 512)}},
		spec{country: "ru", id: "limit", endpoints: []any{ep("192.0.2.11")}, measurements: []any{slip("ru", 1206)}},
		spec{country: "ru", id: "below", endpoints: []any{ep("192.0.2.12")}, measurements: []any{slip("ru", 1205)}},
		spec{country: "ru", id: "unmeasured", endpoints: []any{ep("192.0.2.13")}, measurements: []any{m("ru", "hosting", "slipstream", true)}},
		spec{country: "ru", id: "large", endpoints: []any{ep("192.0.2.14")}, measurements: []any{slip("ru", 4096)}},
		// a foreign low reading does not veto an in-country one, whichever is newer
		spec{country: "ru", id: "foreign-older-low", endpoints: []any{ep("192.0.2.15")}, measurements: []any{day("2026-12-05", "ru", 4096), day("2026-11-01", "de", 1000)}},
		spec{country: "ru", id: "foreign-newer-low", endpoints: []any{ep("192.0.2.16")}, measurements: []any{day("2026-12-05", "de", 1000), day("2026-11-01", "ru", 4096)}},
		// the newest in-country reading decides, not an older one
		spec{country: "ru", id: "local-newer-high", endpoints: []any{ep("192.0.2.17")}, measurements: []any{day("2026-12-05", "ru", 4096), day("2026-11-01", "ru", 512)}},
		spec{country: "ru", id: "local-newer-low", endpoints: []any{ep("192.0.2.18")}, measurements: []any{day("2026-12-05", "ru", 512), day("2026-11-01", "ru", 4096)}},
		// the file's order does not stand for the date's
		spec{country: "ru", id: "local-listed-old-first", endpoints: []any{ep("192.0.2.19")}, measurements: []any{day("2026-11-01", "ru", 512), day("2026-12-05", "ru", 4096)}},
		// with none in the country, the newest of any vantage
		spec{country: "ru", id: "abroad-only-low", endpoints: []any{ep("192.0.2.20")}, measurements: []any{day("2026-12-05", "de", 1000), day("2026-11-01", "us", 4096)}},
		spec{country: "ru", id: "abroad-only-high", endpoints: []any{ep("192.0.2.21")}, measurements: []any{day("2026-12-05", "de", 4096), day("2026-11-01", "us", 1000)}},
		// a measurement of a vantage kind this reader does not know was skipped when decoding, and does not count
		spec{country: "ru", id: "satellite", endpoints: []any{ep("192.0.2.22")}, measurements: []any{m("ru", "satellite", "edns", 100), m("ru", "hosting", "slipstream", true)}},
		// only the udp endpoints
		spec{country: "ru", id: "dot-only", endpoints: []any{map[string]any{"transport": "dot", "port": 853, "host": "dns.example", "v4": []any{"192.0.2.23"}, "v6": []any{}}}},
		// no flag of slipstream in its summary: it stays, unmeasured, but for its EDNS size
		spec{country: "ru", id: "dnstt-only", endpoints: []any{ep("192.0.2.24")}, measurements: []any{m("ru", "hosting", "dnstt", true, "edns", 4096)}},
	))
	got := list.Pick("ru", KindSlipstream, false)
	want := []string{"ru/limit", "ru/unmeasured", "ru/large", "ru/foreign-older-low", "ru/foreign-newer-low", "ru/local-newer-high",
		"ru/local-listed-old-first", "ru/satellite", "ru/abroad-only-high",
		// no session of slipstream: unmeasured for it, after the measured ones
		"ru/dnstt-only"}
	if !reflect.DeepEqual(entries(got), want) {
		t.Errorf("%q", entries(got))
	}
	// the same list for dnstt: the entries with a session of dnstt first, then the rest unmeasured for it, whatever
	// their EDNS (the nearer summaries first)
	if got := entries(list.Pick("ru", KindDNSTT, false)); !reflect.DeepEqual(got, []string{"ru/dot-only", "ru/dnstt-only",
		"ru/small", "ru/limit", "ru/below", "ru/unmeasured", "ru/large", "ru/foreign-older-low", "ru/foreign-newer-low",
		"ru/local-newer-high", "ru/local-newer-low", "ru/local-listed-old-first", "ru/satellite", "ru/abroad-only-low",
		"ru/abroad-only-high"}) {
		t.Errorf("%q", got)
	}
	// the country is the user's: the same entry, read from Germany and from Russia
	global := decode(t, build(spec{country: "global", id: "g", endpoints: []any{ep("192.0.2.30")},
		measurements: []any{day("2026-12-05", "ru", 4096), day("2026-11-01", "de", 1000)}}))
	if got := entries(global.Pick("ru", KindSlipstream, false)); len(got) != 1 {
		t.Errorf("ru: %q", got)
	}
	if got := entries(global.Pick("de", KindSlipstream, false)); len(got) != 0 {
		t.Errorf("de: %q", got)
	}
	// with no country the newest of any vantage
	if got := entries(global.Pick("", KindSlipstream, false)); len(got) != 1 {
		t.Errorf("none: %q", got)
	}
	// the pool slipstream takes: 4 at most, each once, in order
	pool := Resolvers(got, MaxSlipstreamResolvers)
	if want := []string{"192.0.2.11", "192.0.2.13", "192.0.2.14", "192.0.2.15"}; !reflect.DeepEqual(pool, want) {
		t.Errorf("%q", pool)
	}
	if all := Resolvers(got, 0); len(all) != len(want) {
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

// dnstt reads a resolver as dnstt.ParseResolver does (net/url): what it dials is the endpoint's address or name, never
// what the text of a URL can be made to say
func dialedBy(t *testing.T, c Candidate) (host, port string) {
	t.Helper()
	u, err := url.Parse(c.Resolver)
	if err != nil || u.User != nil || u.Fragment != "" || u.Hostname() == "" {
		t.Fatalf("dnstt reads %q as %+v: %v", c.Resolver, u, err)
	}
	return u.Hostname(), u.Port()
}

func TestPickOfEveryCandidateTheEnginesTake(t *testing.T) {
	endpoints := []any{
		map[string]any{"transport": "doh", "url": "https://dns.example:8443/dns-query?x=1", "host": "dns.example", "v4": []any{"192.0.2.4"}, "v6": []any{"2001:db8::4"}},
		map[string]any{"transport": "doh", "url": "https://[2001:db8::5]/dns-query", "v4": []any{}, "v6": []any{}},
		map[string]any{"transport": "dot", "port": 853, "host": "dns.example", "v4": []any{"192.0.2.2"}, "v6": []any{"2001:db8::2"}},
		map[string]any{"transport": "dot", "port": 8853, "host": "named-1.example", "v4": []any{}, "v6": []any{}},
		map[string]any{"transport": "dot", "port": 853, "host": "192.0.2.6", "v4": []any{}, "v6": []any{}},
		map[string]any{"transport": "dot", "port": 853, "host": "2001:db8::6", "v4": []any{}, "v6": []any{}},
		map[string]any{"transport": "dot", "port": 853, "v4": []any{"192.0.2.3"}, "v6": []any{"2001:db8::3"}},
		map[string]any{"transport": "tcp", "port": 53, "v4": []any{"192.0.2.1"}, "v6": []any{"2001:db8::1"}},
		map[string]any{"transport": "udp", "port": 53, "v4": []any{"192.0.2.1", "192.0.2.9"}, "v6": []any{"2001:db8::1"}},
		map[string]any{"transport": "udp", "port": 5353, "v4": []any{"192.0.2.1"}, "v6": []any{"2001:db8::1"}},
	}
	lists := map[string]*List{
		"the sample": decode(t, sampleList()),
		"the forms":  decode(t, build(spec{country: "ru", id: "all", endpoints: endpoints})),
	}
	for name, list := range lists {
		for _, country := range []string{"ru", "kz", "", "zz"} {
			for _, mobile := range []bool{false, true} {
				for kind, re := range map[Kind]*regexp.Regexp{KindDNSTT: nikoconfDNSTT, KindMasterDNS: nikoconfMasterDNS, KindSlipstream: nikoconfSlipstream} {
					for _, c := range list.Pick(country, kind, mobile) {
						if !re.MatchString(c.Resolver) || strings.ContainsAny(c.Resolver, " \t\n\x0B\f\r") {
							t.Errorf("%s, %s %q: %q", name, kind, country, c.Resolver)
						}
						if kind != KindDNSTT {
							continue
						}
						// what dnstt dials, by net/url as dnstt.ParseResolver reads it
						if strings.HasPrefix(c.Resolver, "https://") {
							continue
						}
						host, port := dialedBy(t, c)
						if port == "" {
							t.Errorf("%q has no port", c.Resolver)
						}
						if addr, err := netip.ParseAddr(host); err != nil || c.Family != map[bool]int{true: 4, false: 6}[addr.Is4()] {
							// a name: a DoT host, which is a name of RFC 1123's grammar and what the entry says
							if c.Family != 0 || c.Transport != "dot" || !isHostname(host) {
								t.Errorf("%q: family %d, host %q", c.Resolver, c.Family, host)
							}
						}
					}
				}
			}
		}
	}
	// every DoT address and name of the forms list is what the entry says
	var got []string
	for _, c := range lists["the forms"].Pick("ru", KindDNSTT, false) {
		if c.Transport == "dot" {
			got = append(got, c.Resolver+"|"+c.ServerName)
		}
	}
	want := []string{"tls://192.0.2.2:853|dns.example", "tls://[2001:db8::2]:853|dns.example", "tls://named-1.example:8853|", "tls://192.0.2.6:853|",
		"tls://[2001:db8::6]:853|", "tls://192.0.2.3:853|", "tls://[2001:db8::3]:853|"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

func TestFamiliesAndTheSpreadOfAPool(t *testing.T) {
	v6 := func(a string, port ...int) map[string]any {
		p := 53
		if len(port) > 0 {
			p = port[0]
		}
		return map[string]any{"transport": "udp", "port": p, "v4": []any{}, "v6": []any{a}}
	}
	multi := func(v4 []any, v6 []any) map[string]any {
		return map[string]any{"transport": "udp", "port": 53, "v4": v4, "v6": v6}
	}
	list := decode(t, build(
		spec{country: "ru", id: "a", endpoints: []any{multi([]any{"192.0.2.1", "192.0.2.2"}, []any{"2001:db8::1"})}},
		spec{country: "ru", id: "b", endpoints: []any{multi([]any{"192.0.2.3"}, []any{"2001:db8::3"})}},
		spec{country: "ru", id: "c", endpoints: []any{ep("192.0.2.4")}},
		spec{country: "ru", id: "d", endpoints: []any{v6("2001:db8::5")}},
	))
	all := list.Pick("ru", KindSlipstream, false)
	families := map[string]int{}
	for _, c := range all {
		families[c.Resolver] = c.Family
	}
	if len(all) != 7 || families["192.0.2.1"] != 4 || families["2001:db8::1"] != 6 || families["2001:db8::5"] != 6 {
		t.Fatalf("%+v", all)
	}
	// a pool of the four slipstream takes: no entry gets three, the IPv4 addresses first, an entry after another
	if got, want := Resolvers(all, MaxSlipstreamResolvers), []string{"192.0.2.1", "192.0.2.3", "192.0.2.4", "192.0.2.2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	// then, when there are fewer IPv4 addresses than room, the IPv6 ones, in the same way
	if got, want := Resolvers(all, 0), []string{"192.0.2.1", "192.0.2.3", "192.0.2.4", "192.0.2.2", "2001:db8::1", "2001:db8::3", "2001:db8::5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	if got, want := Resolvers(all, 5), []string{"192.0.2.1", "192.0.2.3", "192.0.2.4", "192.0.2.2", "2001:db8::1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	// the same address of two entries is one, whichever comes first
	twin := decode(t, build(spec{country: "ru", id: "a", endpoints: []any{ep("192.0.2.1")}}, spec{country: "ru", id: "b", endpoints: []any{ep("192.0.2.1"), ep("192.0.2.2")}}))
	if got := Resolvers(twin.Pick("ru", KindMasterDNS, false), 0); !reflect.DeepEqual(got, []string{"192.0.2.1", "192.0.2.2"}) {
		t.Errorf("%q", got)
	}
	if Resolvers(nil, 4) != nil && len(Resolvers(nil, 4)) != 0 {
		t.Error("no candidates")
	}
	// a network with IPv4 only: the filter leaves the IPv4 candidates; with IPv6 only, the others; with both, all
	v4only := WithFamilies(all, true, false)
	for _, c := range v4only {
		if c.Family != 4 {
			t.Errorf("%+v", c)
		}
	}
	if got, want := Resolvers(v4only, MaxSlipstreamResolvers), []string{"192.0.2.1", "192.0.2.3", "192.0.2.4", "192.0.2.2"}; !reflect.DeepEqual(got, want) || len(v4only) != 4 {
		t.Errorf("%q", got)
	}
	if got := WithFamilies(all, false, true); len(got) != 3 || got[0].Resolver != "2001:db8::1" {
		t.Errorf("%+v", got)
	}
	if got := WithFamilies(all, true, true); len(got) != len(all) {
		t.Errorf("%+v", got)
	}
	if got := WithFamilies(all, false, false); len(got) != 0 {
		t.Errorf("%+v", got)
	}
	// a candidate that names a host has no family and stays whichever the network has
	forms := decode(t, build(spec{country: "ru", id: "all", endpoints: []any{
		map[string]any{"transport": "doh", "url": "https://dns.example/q", "v4": []any{"192.0.2.4"}, "v6": []any{}},
		map[string]any{"transport": "dot", "port": 853, "host": "dns.example", "v4": []any{}, "v6": []any{}},
		ep("192.0.2.1"), v6("2001:db8::1"),
	}}))
	dnstt := forms.Pick("ru", KindDNSTT, false)
	if got := WithFamilies(dnstt, true, false); len(got) != 3 || got[1].Family != 0 || got[2].Family != 0 {
		t.Errorf("%+v", got)
	}
	if got := WithFamilies(dnstt, false, true); len(got) != 3 {
		t.Errorf("%+v", got)
	}
	for _, c := range dnstt {
		if c.Family != 0 && c.Family != 4 && c.Family != 6 {
			t.Errorf("%+v", c)
		}
	}
}

// An entry no summary carries the engine's flag of is kept and ranks after those whose nearest flag is true, in the
// same tier; a tier still comes first; an explicit false drops the entry; among the unmeasured the other keys decide.
func TestPickKeepsTheUnmeasuredAfterTheMeasured(t *testing.T) {
	list := decode(t, build(
		spec{country: "ru", id: "unmeasured-isp", tier: "isp", measurements: []any{m("ru", "mobile", "masterdns", true)}},
		spec{country: "ru", id: "measured-national", tier: "national", measurements: []any{m("ru", "hosting", "dnstt", true)}},
		spec{country: "ru", id: "unmeasured-national", tier: "national", measurements: []any{m("ru", "mobile", "masterdns", true)}},
		spec{country: "ru", id: "measured-far", tier: "national", measurements: []any{m("de", "hosting", "dnstt", true)}},
		spec{country: "ru", id: "failed", tier: "isp", measurements: []any{m("ru", "mobile", "dnstt", false)}},
		spec{country: "ru", id: "no-summary", tier: "national", measurements: []any{}},
	))
	want := []string{
		// the tier first, whatever the flag
		"ru/unmeasured-isp",
		// within a tier the flag true before not measured, whatever the vantage's match
		"ru/measured-national", "ru/measured-far", "ru/unmeasured-national", "ru/no-summary",
	}
	if got := entries(list.Pick("ru", KindDNSTT, false)); !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}
