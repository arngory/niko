package nikoconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The rules a subscription enforces in the config (config_enforce.go; the app's EnforceRulesTest.kt): where they
// stand among the build's own rules and the user's, what keeps the node's own address out of their reach, and what
// a plan's rule gives. The configs themselves are the golden cases rules-enforce-*, the app's and Go's the same.

// enforceInput is a golden-style input: a profile of a golden link, with the rest of the input's JSON.
func enforceInput(t *testing.T, link, rest string) Input {
	t.Helper()
	raw := `{"profile":1,"profiles":[{"id":1,"group":1,"order":1,"link":"` + link + `"}],
		"groups":[{"id":1,"order":1,"name":"main"}]`
	if rest != "" {
		raw += "," + rest
	}
	return goldenInput(t, []byte(raw+"}"))
}

func enforceRule(do, set string, kinds int, packages ...string) EnforceRule {
	return EnforceRule{Do: do, Tag: "rules:" + set, Path: "/rules/sets/" + set + ".srs", Kinds: kinds, Packages: packages}
}

// builtRules are a build's route rules, DNS rules and rule-sets.
type builtRules struct {
	config []byte
	route  []map[string]any
	dns    []map[string]any
	sets   []map[string]any
	final  string
}

func buildRules(t *testing.T, in Input) builtRules {
	t.Helper()
	result, err := Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	var config struct {
		Route struct {
			Rules   []map[string]any `json:"rules"`
			RuleSet []map[string]any `json:"rule_set"`
			Final   string           `json:"final"`
		} `json:"route"`
		DNS struct {
			Rules []map[string]any `json:"rules"`
		} `json:"dns"`
	}
	if err := json.Unmarshal(result.Config, &config); err != nil {
		t.Fatal(err)
	}
	return builtRules{config: result.Config, route: config.Route.Rules, dns: config.DNS.Rules, sets: config.Route.RuleSet,
		final: config.Route.Final}
}

func stringsOf(rule map[string]any, key string) []string {
	list, _ := rule[key].([]any)
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// enforced: the rule names a set of the plan's.
func enforced(rule map[string]any) bool {
	return slices.ContainsFunc(stringsOf(rule, "rule_set"), func(tag string) bool { return strings.HasPrefix(tag, "rules:") })
}

func ruleAt(t *testing.T, rules []map[string]any, what string, test func(map[string]any) bool) int {
	t.Helper()
	i := slices.IndexFunc(rules, test)
	if i < 0 {
		t.Fatalf("no rule: %s", what)
	}
	return i
}

func ofSet(set string) func(map[string]any) bool {
	return func(r map[string]any) bool {
		return reflect.DeepEqual(stringsOf(r, "rule_set"), []string{"rules:" + set})
	}
}

// Without a plan, with an empty one and with one whose rules do nothing now, every golden case's config is the same
// to the byte, and its warnings: the plan's place in the build is inert.
func TestEnforceNothingWithoutAPlan(t *testing.T) {
	idle := &EnforcePlan{Rules: []EnforceRule{
		enforceRule(EnforceNone, "waiting", 3),
		// what a later libcore may say
		enforceRule("relay", "later", 3),
		// nothing to name it by, and nothing to do: not a word
		{Do: EnforceNone, Tag: "../x", Path: "", Kinds: 3},
	}}
	entries, err := os.ReadDir(goldenConfigs)
	if err != nil {
		t.Fatal(err)
	}
	cases := 0
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, e.Name(), "input.json"))
		if err != nil {
			continue
		}
		in := goldenInput(t, raw)
		if in.Enforce != nil {
			continue
		}
		cases++
		without, errWithout := Build(in)
		for name, plan := range map[string]*EnforcePlan{"empty": {}, "idle": idle} {
			in.Enforce = plan
			with, errWith := Build(in)
			if (errWithout == nil) != (errWith == nil) || !bytes.Equal(without.Config, with.Config) ||
				!reflect.DeepEqual(without.Warnings, with.Warnings) {
				t.Errorf("%s: an %s plan changes the build", e.Name(), name)
			}
		}
	}
	if cases == 0 {
		t.Fatal("no cases")
	}
}

// The build trusts the plan no further than it must: a set is named under "rules:" whatever the plan calls it, so
// no tag of the plan's takes the place of a set of the user's; a rule it cannot name is left out, the config builds
// without it, and the build says so.
func TestEnforceHostileTagsAndRulesLeftOut(t *testing.T) {
	for tag, want := range map[string]string{
		"rules:ru-inside-only":              "rules:ru-inside-only",
		"own:acme":                          "rules:own:acme",
		"ads":                               "rules:ads",
		"geosite:ru":                        "rules:geosite:ru",
		"srs:x":                             "rules:srs:x",
		"rule-set:x":                        "rules:rule-set:x",
		"geoip:private":                     "rules:geoip:private",
		"proxy":                             "rules:proxy",
		"rules:rules:x":                     "rules:rules:x",
		"ru.signal":                         "rules:ru.signal",
		"rules:ru.signal":                   "rules:ru.signal",
		"rules:" + strings.Repeat("a", 128): "rules:" + strings.Repeat("a", 128),
		"":                                  "",
		" ":                                 "",
		"rules:":                            "",
		"../x":                              "",
		"rules:../x":                        "",
		"srs:https://lists.example.com/sites.srs": "",
		"Ads":                    "",
		"own:acme ":              "",
		"own:acme\n":             "",
		"ru_inside":              "",
		"список":                 "",
		strings.Repeat("a", 129): "",
		"ru..signal":             "",
		".signal":                "",
		"ru.signal.":             "",
		"ru.sig/nal":             "",
	} {
		got, ok := enforcedTag(tag)
		if got != want || ok != (want != "") {
			t.Errorf("enforcedTag(%q) = %q, %v, want %q", tag, got, ok, want)
		}
	}

	// the user's own set by the app's geo assets, and plan rules that would name theirs as it, or as nothing
	in := enforceInput(t, "ss-sip002", `"rules":[{"id":1,"name":"ru direct","enabled":true,"userOrder":1,
		"domains":"geosite:ru","outbound":-1}]`)
	without := buildRules(t, in)
	in.Enforce = &EnforcePlan{Rules: []EnforceRule{
		{Do: EnforceReject, Tag: "geosite:ru", Path: "/rules/sets/hostile.srs", Kinds: 3},
		{Do: EnforceReject, Tag: "srs:x", Path: "/rules/sets/x.srs", Kinds: 3},
		{Do: EnforceReject, Tag: "../x", Path: "/rules/sets/x.srs", Kinds: 3},
		{Do: EnforceNone, Tag: "../x", Path: "/rules/sets/x.srs", Kinds: 3},
		{Do: EnforceProxy, Tag: "", Path: "/rules/sets/untagged.srs", Kinds: 3},
		{Do: EnforceDirect, Tag: "rules:no-file", Path: " ", Kinds: 3},
		{Do: "relay", Tag: "../x", Path: "", Kinds: 3},
		enforceRule(EnforceReject, "ads", 3),
	}}
	result, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	wantWarnings := []string{"enforced rule left out: 3 (reject): bad tag", "enforced rule left out: 5 (proxy): no tag",
		"enforced rule left out: 6 (direct): no file"}
	if !reflect.DeepEqual(result.Warnings, wantWarnings) {
		t.Errorf("warnings %q, want %q", result.Warnings, wantWarnings)
	}
	b := buildRules(t, in)
	var sets []string
	for _, s := range b.sets {
		sets = append(sets, s["tag"].(string)+" "+s["path"].(string))
	}
	wantSets := []string{"rules:geosite:ru /rules/sets/hostile.srs", "rules:srs:x /rules/sets/x.srs",
		"rules:ads /rules/sets/ads.srs", "geosite:ru geosite:ru"}
	if !reflect.DeepEqual(sets, wantSets) {
		t.Errorf("rule-sets %q, want %q", sets, wantSets)
	}
	// the user's rule keeps its own set, below the enforced ones; the neighbours of the rules left out stay
	user := ruleAt(t, b.route, "the user's", func(r map[string]any) bool {
		return reflect.DeepEqual(stringsOf(r, "rule_set"), []string{"geosite:ru"})
	})
	if b.route[user]["outbound"] != tagBypass || !reflect.DeepEqual(b.route[user], without.route[user-3]) {
		t.Errorf("the user's rule: %v, without a plan %v", b.route[user], without.route[user-3])
	}
	first := ruleAt(t, b.route, "an enforced rule", enforced)
	for i, set := range []string{"geosite:ru", "srs:x", "ads"} {
		if !ofSet(set)(b.route[first+i]) || b.route[first+i]["action"] != "reject" {
			t.Errorf("enforced rule %d: %v", i, b.route[first+i])
		}
	}
	if user != first+3 {
		t.Errorf("the user's rule at %d, the enforced ones from %d", user, first)
	}
	if bytes.Contains(b.config, []byte("../x")) || bytes.Contains(b.config, []byte("untagged")) ||
		bytes.Contains(b.config, []byte("no-file")) {
		t.Error("a rule left out is in the config")
	}
}

func TestEnforceAboveTheUsersRules(t *testing.T) {
	in := enforceInput(t, "ss-sip002", `"apps":{"org.example.browser":10123},
		"settings":{"proxyApps":true,"resolveDestination":true,"bypassLanInCore":true,"yggdrasilEnabled":true,
			"secrets":{"yggdrasilKey":"abababababababababababababababababababababababababababababababab"}},
		"rules":[{"id":1,"name":"sites direct","enabled":true,"userOrder":1,"domains":"full:direct.example","outbound":-1},
			{"id":2,"name":"an app","enabled":true,"userOrder":2,"packages":["org.example.browser"],"outbound":0}]`)
	in.Enforce = &EnforcePlan{Rules: []EnforceRule{
		enforceRule(EnforceReject, "ads", RuleSetHasDomain),
		enforceRule(EnforceNone, "waiting", 3),
		enforceRule(EnforceProxy, "ru-blocked", 3),
		enforceRule(EnforceDirect, "office", RuleSetHasIP),
	}}
	b := buildRules(t, in)

	ads := ruleAt(t, b.route, "ads", ofSet("ads"))
	blocked := ruleAt(t, b.route, "ru-blocked", ofSet("ru-blocked"))
	office := ruleAt(t, b.route, "office", ofSet("office"))
	if b.route[ads]["action"] != "reject" || b.route[ads]["outbound"] != nil ||
		b.route[blocked]["outbound"] != tagProxy || b.route[office]["outbound"] != tagBypass {
		t.Errorf("the rules: %v, %v, %v", b.route[ads], b.route[blocked], b.route[office])
	}
	// in the plan's order, next to each other, the idle rule giving nothing
	if blocked != ads+1 || office != ads+2 {
		t.Errorf("order: ads %d, ru-blocked %d, office %d", ads, blocked, office)
	}
	if slices.ContainsFunc(b.route, ofSet("waiting")) {
		t.Error("a rule that does nothing is in the config")
	}
	// below what the tunnel stands on, and nothing else above them
	above := []int{
		ruleAt(t, b.route, "niko.internal", func(r map[string]any) bool {
			return reflect.DeepEqual(stringsOf(r, "domain_suffix"), []string{lanZone}) && r["action"] == "reject"
		}),
		ruleAt(t, b.route, "sniff", func(r map[string]any) bool { return r["action"] == "sniff" }),
		ruleAt(t, b.route, "hijack by port", func(r map[string]any) bool { return r["action"] == "hijack-dns" && r["port"] != nil }),
		ruleAt(t, b.route, "hijack by protocol", func(r map[string]any) bool {
			return r["action"] == "hijack-dns" && r["protocol"] != nil
		}),
		ruleAt(t, b.route, "outside-VPN guard", func(r map[string]any) bool {
			return reflect.DeepEqual(stringsOf(r, "package_name"), []string{outsideVPNPackage})
		}),
		ruleAt(t, b.route, "resolve", func(r map[string]any) bool { return r["action"] == "resolve" }),
		ruleAt(t, b.route, "the mesh", func(r map[string]any) bool { return r["outbound"] == tagYggdrasil }),
		ruleAt(t, b.route, "the mesh's inbound", func(r map[string]any) bool {
			return reflect.DeepEqual(stringsOf(r, "inbound"), []string{tagYggdrasil})
		}),
	}
	for _, i := range above {
		if i >= ads {
			t.Errorf("rule %d of the build's own is not above the enforced ones (%d)", i, ads)
		}
	}
	if len(above) != ads {
		t.Errorf("%d rules above the enforced ones, want the build's own %d", ads, len(above))
	}
	// above the user's rules, the LAN bypass and the rest
	below := []int{
		ruleAt(t, b.route, "the user's sites", func(r map[string]any) bool {
			return reflect.DeepEqual(stringsOf(r, "domain"), []string{"direct.example"})
		}),
		ruleAt(t, b.route, "the user's app", func(r map[string]any) bool { return r["user_id"] != nil }),
		ruleAt(t, b.route, "LAN", func(r map[string]any) bool { return r["ip_is_private"] == true }),
		ruleAt(t, b.route, "multicast", func(r map[string]any) bool {
			return slices.Contains(stringsOf(r, "ip_cidr"), "224.0.0.0/3")
		}),
	}
	if !reflect.DeepEqual(below, []int{office + 1, office + 2, office + 3, office + 4}) {
		t.Errorf("below the enforced rules (the last at %d): %v", office, below)
	}
	if b.final != tagProxy {
		t.Errorf("final %q", b.final)
	}

	// DNS: the same path, ahead of the user's rules; a set of addresses alone has no DNS rule
	adsDNS := ruleAt(t, b.dns, "ads", ofSet("ads"))
	if b.dns[adsDNS]["action"] != "predefined" || b.dns[adsDNS]["rcode"] != "NOERROR" {
		t.Errorf("a refused set's names: %v", b.dns[adsDNS])
	}
	fake, remote := b.dns[adsDNS+1], b.dns[adsDNS+2]
	if fake["server"] != "dns-fake" || !ofSet("ru-blocked")(fake) || !reflect.DeepEqual(stringsOf(fake, "inbound"), []string{tagTun}) ||
		remote["server"] != "dns-remote" || !ofSet("ru-blocked")(remote) {
		t.Errorf("a set through the proxy: %v, %v", fake, remote)
	}
	if slices.ContainsFunc(b.dns, ofSet("office")) {
		t.Error("a set of addresses alone in a DNS rule")
	}
	if !reflect.DeepEqual(stringsOf(b.dns[adsDNS+3], "domain"), []string{"direct.example"}) {
		t.Errorf("the user's DNS rule is not next: %v", b.dns[adsDNS+3])
	}

	// their rule-sets: local binary files, as the plan names them
	var tags []string
	for _, s := range b.sets {
		tags = append(tags, s["tag"].(string))
	}
	if !reflect.DeepEqual(tags, []string{"rules:ads", "rules:ru-blocked", "rules:office"}) {
		t.Errorf("rule-sets %q", tags)
	}
	want := map[string]any{"type": "local", "tag": "rules:ads", "format": "binary", "path": "/rules/sets/ads.srs"}
	if !reflect.DeepEqual(b.sets[0], want) {
		t.Errorf("rule-set %v", b.sets[0])
	}
}

// What guards the node's own address: its connection passes no route rule (the outbound dials it), and in DNS its
// name, the remote DNS's and the strict Private DNS host's are answered above any enforced rule, whatever the sets
// hold.
func TestEnforceTheNodesAddressIsOutOfReach(t *testing.T) {
	// vless-xhttp-tls: a server with a name, cdn.example.com
	in := enforceInput(t, "vless-xhttp-tls", `"private_dns":"Private.DNS.example."`)
	in.Enforce = &EnforcePlan{Rules: []EnforceRule{
		enforceRule(EnforceReject, "holds-the-node", 3),
		enforceRule(EnforceProxy, "holds-it-too", 3),
		enforceRule(EnforceDirect, "and-this", 3),
	}}
	b := buildRules(t, in)
	first := ruleAt(t, b.dns, "an enforced rule", enforced)
	// always first: the server's name and the remote DNS's on the direct DNS
	names := stringsOf(b.dns[0], "domain")
	if b.dns[0]["server"] != "dns-direct" || !slices.Contains(names, "cdn.example.com") ||
		!slices.Contains(names, "cloudflare-dns.com") || !slices.Contains(names, "dns.quad9.net") {
		t.Errorf("the first DNS rule: %v", b.dns[0])
	}
	privateDNS := ruleAt(t, b.dns, "strict Private DNS", func(r map[string]any) bool {
		return reflect.DeepEqual(stringsOf(r, "domain"), []string{"private.dns.example"})
	})
	internal := ruleAt(t, b.dns, "niko.internal", func(r map[string]any) bool {
		return reflect.DeepEqual(stringsOf(r, "domain_suffix"), []string{lanZone})
	})
	if privateDNS != 1 || internal != 2 || first != 3 {
		t.Errorf("strict Private DNS at %d, niko.internal at %d, the first enforced rule at %d", privateDNS, internal, first)
	}
	// no route rule ahead of the enforced ones but the build's own, none of which names an address of the node's
	firstRoute := ruleAt(t, b.route, "an enforced rule", enforced)
	var actions []any
	for _, r := range b.route[:firstRoute] {
		actions = append(actions, r["action"])
	}
	if !reflect.DeepEqual(actions, []any{"reject", "sniff", "hijack-dns", "hijack-dns"}) {
		t.Errorf("above the enforced rules: %v", b.route[:firstRoute])
	}
	// the outbound to the node resolves its server by the direct DNS itself, and the remote DNS goes by its detour
	var config struct {
		Route struct {
			Resolver struct {
				Server string `json:"server"`
			} `json:"default_domain_resolver"`
		} `json:"route"`
		DNS struct {
			Servers []map[string]any `json:"servers"`
		} `json:"dns"`
	}
	if err := json.Unmarshal(b.config, &config); err != nil {
		t.Fatal(err)
	}
	if config.Route.Resolver.Server != "dns-direct" {
		t.Errorf("the servers' names are resolved by %q", config.Route.Resolver.Server)
	}
	remotes := 0
	for _, s := range config.DNS.Servers {
		if tag, _ := s["tag"].(string); strings.HasPrefix(tag, "dns-remote-") {
			remotes++
			if s["detour"] != tagProxy {
				t.Errorf("%s: detour %v", tag, s["detour"])
			}
		}
	}
	if remotes == 0 {
		t.Error("no remote DNS server")
	}
}

func TestEnforceNoneInATestConfigNorInAnExport(t *testing.T) {
	plan := &EnforcePlan{Rules: []EnforceRule{enforceRule(EnforceReject, "ads", 3), enforceRule(EnforceDirect, "office", 3)}}
	for _, flag := range []string{`"for_test":true`, `"for_export":true`} {
		in := enforceInput(t, "ss-sip002", flag)
		without, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		in.Enforce = plan
		with, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(without.Config, with.Config) || bytes.Contains(with.Config, []byte("rules:")) {
			t.Errorf("%s: the plan is in the config", flag)
		}
	}
	in := enforceInput(t, "ss-sip002", "")
	in.Enforce = plan
	if running, err := Build(in); err != nil || !bytes.Contains(running.Config, []byte("/rules/sets/ads.srs")) {
		t.Errorf("a running config without the plan's rules: %v", err)
	}
}

// The apps of a set go whole on the phone in VPN mode alone; a computer's build reads no packages in any mode.
func TestEnforceApps(t *testing.T) {
	const apps = `"apps":{"ru.example.bank":10150,"ru.example.bank.business":10150,"ru.example.pay":10140,"org.example.system":999}`
	plan := &EnforcePlan{Rules: []EnforceRule{enforceRule(EnforceReject, "inside", 3, "ru.example.bank",
		"ru.example.absent", "ru.example.bank.business", "org.example.system", "ru.example.pay")}}
	userIDs := func(rules []map[string]any) [][]any {
		var out [][]any
		for _, r := range rules {
			if ids, ok := r["user_id"].([]any); ok {
				out = append(out, ids)
			}
		}
		return out
	}
	// the phone in VPN mode: the apps' rule, then the set's; the uids each once, in order, none of the system's
	in := enforceInput(t, "ss-sip002", apps)
	in.Enforce = plan
	b := buildRules(t, in)
	want := [][]any{{float64(10140), float64(10150)}}
	if got := userIDs(b.route); !reflect.DeepEqual(got, want) {
		t.Errorf("route rules by app: %v", got)
	}
	if got := userIDs(b.dns); !reflect.DeepEqual(got, want) {
		t.Errorf("DNS rules by app: %v", got)
	}
	byApp := ruleAt(t, b.route, "the apps", func(r map[string]any) bool { return r["user_id"] != nil })
	if bySet := ruleAt(t, b.route, "the set", ofSet("inside")); bySet != byApp+1 || b.route[byApp]["action"] != "reject" {
		t.Errorf("the apps' rule at %d (%v), the set's at %d", byApp, b.route[byApp], bySet)
	}
	// the set alone: the phone's proxy mode, and a computer in VPN mode and in proxy mode
	for name, rest := range map[string]string{
		"proxy mode":            apps + `,"settings":{"serviceMode":"proxy"}`,
		"a computer":            apps + `,"platform":"windows"`,
		"a computer's proxy":    apps + `,"platform":"linux","settings":{"serviceMode":"proxy"}`,
		"a computer's programs": apps + `,"platform":"windows","settings":{"programsMode":2,"programs":"game.exe"}`,
	} {
		in := enforceInput(t, "ss-sip002", rest)
		in.Enforce = plan
		b := buildRules(t, in)
		if bytes.Contains(b.config, []byte("user_id")) || len(userIDs(b.dns)) > 0 {
			t.Errorf("%s: a rule by app", name)
		}
		set := ruleAt(t, b.route, name+": the set", ofSet("inside"))
		ruleAt(t, b.dns, name+": the set's names", ofSet("inside"))
		// a computer's choice of programs is the first of the user's rules: below the enforced ones
		if i := slices.IndexFunc(b.route, func(r map[string]any) bool { return r["process_name"] != nil }); i >= 0 && i < set {
			t.Errorf("%s: the programs' rule at %d, above the enforced one at %d", name, i, set)
		} else if name == "a computer's programs" && i < 0 {
			t.Errorf("%s: no rule of the programs", name)
		}
	}
}

func TestEnforceQuicRefusedAheadOfARuleToTheProxy(t *testing.T) {
	plan := &EnforcePlan{Rules: []EnforceRule{enforceRule(EnforceProxy, "video", 3), enforceRule(EnforceDirect, "office", 3),
		enforceRule(EnforceReject, "ads", 3)}}
	count := func(link, set string) (int, builtRules) {
		in := enforceInput(t, link, `"settings":{"refuseQuicOverStreams":true}`)
		in.Enforce = plan
		b := buildRules(t, in)
		n := 0
		for _, r := range b.route {
			if ofSet(set)(r) {
				n++
			}
		}
		return n, b
	}
	// trojan carries UDP inside its stream
	n, b := count("trojan-ws-tls", "video")
	if n != 2 {
		t.Fatalf("%d rules of the set through the proxy, want its QUIC refusal and itself", n)
	}
	refusal := ruleAt(t, b.route, "video", ofSet("video"))
	if r := b.route[refusal]; r["action"] != "reject" || r["no_drop"] != true ||
		!reflect.DeepEqual(stringsOf(r, "protocol"), []string{"quic"}) || b.route[refusal+1]["outbound"] != tagProxy {
		t.Errorf("the refusal and its rule: %v, %v", r, b.route[refusal+1])
	}
	for _, set := range []string{"office", "ads"} {
		if n, _ := count("trojan-ws-tls", set); n != 1 {
			t.Errorf("%s: %d rules", set, n)
		}
	}
	// Shadowsocks carries UDP as datagrams: no refusal
	if n, _ := count("ss-sip002", "video"); n != 1 {
		t.Errorf("a profile with datagrams: %d rules of the set", n)
	}
}

// built is what the tests of the user's switches read of a build.
type builtSwitches struct {
	builtRules
	servers  []string
	sniff    []string // the sniff rule's inbounds, nil without one
	storesIP bool
	warnings []string
}

func buildSwitches(t *testing.T, in Input) builtSwitches {
	t.Helper()
	out := builtSwitches{builtRules: buildRules(t, in)}
	result, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	out.warnings = result.Warnings
	var config struct {
		DNS struct {
			Servers []struct {
				Tag string `json:"tag"`
			} `json:"servers"`
		} `json:"dns"`
		Experimental struct {
			CacheFile struct {
				StoreFakeIP bool `json:"store_fakeip"`
			} `json:"cache_file"`
		} `json:"experimental"`
	}
	if err := json.Unmarshal(result.Config, &config); err != nil {
		t.Fatal(err)
	}
	for _, server := range config.DNS.Servers {
		out.servers = append(out.servers, server.Tag)
	}
	out.storesIP = config.Experimental.CacheFile.StoreFakeIP
	for _, r := range out.route {
		if r["action"] == "sniff" {
			out.sniff = stringsOf(r, "inbound")
			break
		}
	}
	return out
}

// enforcedDNS names the enforced DNS rules: the set, then the server (with the inbounds of a FakeDNS rule) or the
// answer.
func (b builtSwitches) enforcedDNS() []string {
	var out []string
	for _, r := range b.dns {
		if !enforced(r) {
			continue
		}
		what, _ := r["server"].(string)
		if what == "" {
			what = fmt.Sprint(r["action"], " ", r["rcode"])
		}
		if _, ok := r["inbound"]; ok {
			what += " " + fmt.Sprint(stringsOf(r, "inbound"))
		}
		out = append(out, strings.TrimPrefix(stringsOf(r, "rule_set")[0], "rules:")+": "+what)
	}
	return out
}

func enforcedByNamePlan() *EnforcePlan {
	return &EnforcePlan{Rules: []EnforceRule{
		enforceRule(EnforceReject, "ads", RuleSetHasDomain),
		enforceRule(EnforceProxy, "video", RuleSetHasDomain),
		enforceRule(EnforceDirect, "office", RuleSetHasDomain|RuleSetHasIP),
		enforceRule(EnforceDirect, "nets", RuleSetHasIP),
	}}
}

const enforceUserRules = `"rules":[{"id":1,"name":"sites direct","enabled":true,"userOrder":1,"domains":"full:direct.example","outbound":-1}]`

// The spec's owner, 2026-12-05: an enforced rule does not depend on a switch of the user's. In each of the eight
// settings of «DNS routing», FakeDNS and sniffing the rules' DNS rules are the same and in their place, the names of
// the sets through the proxy and direct get FakeDNS addresses, and every connection is sniffed. The switches still do
// what they did for the user's own: their DNS rules and the FakeDNS of every other name.
func TestEnforceNoSwitchOfTheUsersTakesThemOut(t *testing.T) {
	for _, dnsRouting := range []bool{false, true} {
		for _, fakeDNS := range []bool{false, true} {
			for _, sniffing := range []int{0, 1} {
				at := fmt.Sprintf("DNS routing %v, FakeDNS %v, sniffing %d", dnsRouting, fakeDNS, sniffing)
				for _, platform := range []string{PlatformAndroid, PlatformWindows} {
					in := enforceInput(t, "ss-sip002", fmt.Sprintf(
						`"settings":{"enableDnsRouting":%v,"enableFakeDns":%v,"trafficSniffing":%d},`+enforceUserRules,
						dnsRouting, fakeDNS, sniffing))
					in.Platform = platform
					in.Enforce = enforcedByNamePlan()
					b := buildSwitches(t, in)
					want := []string{"ads: predefined NOERROR", "video: dns-fake [tun-in]", "video: dns-remote",
						"office: dns-fake [tun-in]", "office: dns-direct"}
					if got := b.enforcedDNS(); !reflect.DeepEqual(got, want) {
						t.Errorf("%s, %s: DNS rules %v", at, platform, got)
					}
					if !slices.Contains(b.servers, "dns-fake") || !b.storesIP {
						t.Errorf("%s, %s: servers %v, FakeDNS addresses kept: %v", at, platform, b.servers, b.storesIP)
					}
					if !reflect.DeepEqual(b.sniff, []string{tagTun, tagMixed}) {
						t.Errorf("%s, %s: sniff %v", at, platform, b.sniff)
					}
					routes := 0
					for _, r := range b.route {
						if enforced(r) {
							routes++
						}
					}
					if routes != 4 {
						t.Errorf("%s, %s: %d route rules", at, platform, routes)
					}
					// the user's own: their DNS rule by «DNS routing», every other name's FakeDNS by the FakeDNS switch
					users := slices.ContainsFunc(b.dns, func(r map[string]any) bool {
						return slices.Contains(stringsOf(r, "domain"), "direct.example")
					})
					everyName := slices.ContainsFunc(b.dns, func(r map[string]any) bool {
						_, byDomain := r["domain"]
						return r["server"] == "dns-fake" && !enforced(r) && !byDomain
					})
					if users != dnsRouting || everyName != fakeDNS {
						t.Errorf("%s, %s: the user's DNS rule %v, FakeDNS of every name %v", at, platform, users, everyName)
					}
					// below the names the tunnel stands on, above the user's
					first := ruleAt(t, b.dns, "the first enforced", ofSet("ads"))
					internal := ruleAt(t, b.dns, "niko.internal", func(r map[string]any) bool {
						return slices.Contains(stringsOf(r, "domain_suffix"), lanZone)
					})
					if internal > first {
						t.Errorf("%s, %s: niko.internal at %d, the enforced from %d", at, platform, internal, first)
					}
					if dnsRouting {
						own := ruleAt(t, b.dns, "the user's", func(r map[string]any) bool {
							return slices.Contains(stringsOf(r, "domain"), "direct.example")
						})
						if own < first {
							t.Errorf("%s, %s: the user's at %d, the enforced from %d", at, platform, own, first)
						}
					}
				}
			}
		}
	}
}

func TestEnforceInProxyModeTheRequestCarriesTheName(t *testing.T) {
	in := enforceInput(t, "ss-sip002",
		`"settings":{"serviceMode":"proxy","enableDnsRouting":false,"enableFakeDns":false,"trafficSniffing":0},`+enforceUserRules)
	in.Enforce = enforcedByNamePlan()
	b := buildSwitches(t, in)
	// no TUN: no FakeDNS, the rules of the real resolvers alone (a resolve action's)
	want := []string{"ads: predefined NOERROR", "video: dns-remote", "office: dns-direct"}
	if got := b.enforcedDNS(); !reflect.DeepEqual(got, want) {
		t.Errorf("DNS rules %v", got)
	}
	if slices.Contains(b.servers, "dns-fake") || b.storesIP {
		t.Errorf("servers %v, FakeDNS addresses kept: %v", b.servers, b.storesIP)
	}
	// a client of the local proxy that resolved the name itself: by the sniff
	if !reflect.DeepEqual(b.sniff, []string{tagMixed}) {
		t.Errorf("sniff %v", b.sniff)
	}
}

func TestEnforceOnlyAPlanWithARuleOnNamesForcesAnything(t *testing.T) {
	off := `"settings":{"enableDnsRouting":false,"enableFakeDns":false,"trafficSniffing":0},` + enforceUserRules
	if b := buildSwitches(t, enforceInput(t, "ss-sip002", off)); b.sniff != nil {
		t.Fatalf("no plan: sniff %v", b.sniff)
	}
	// sets of addresses alone, a rule that does nothing now, a rule left out: matched without a name, or not there
	in := enforceInput(t, "ss-sip002", off)
	in.Enforce = &EnforcePlan{Rules: []EnforceRule{
		enforceRule(EnforceReject, "nets", RuleSetHasIP),
		enforceRule(EnforceNone, "waiting", RuleSetHasDomain),
		{Do: EnforceReject, Tag: "../x", Path: "/rules/sets/x.srs", Kinds: RuleSetHasDomain},
		{Do: EnforceProxy, Tag: "rules:no-file", Kinds: RuleSetHasDomain},
	}}
	b := buildSwitches(t, in)
	if b.sniff != nil || slices.Contains(b.servers, "dns-fake") || b.storesIP || len(b.enforcedDNS()) != 0 {
		t.Errorf("sniff %v, servers %v, FakeDNS addresses kept %v, DNS rules %v", b.sniff, b.servers, b.storesIP, b.enforcedDNS())
	}
	if len(b.warnings) != 2 {
		t.Errorf("warnings %v", b.warnings)
	}
	// an export has no enforced rule, so nothing of theirs: the user's switch stands
	in = enforceInput(t, "ss-sip002", off)
	in.Enforce, in.ForExport = enforcedByNamePlan(), true
	if b := buildSwitches(t, in); b.sniff != nil {
		t.Errorf("an export: sniff %v", b.sniff)
	}
}

func TestEnforceTheAppsRuleNeedsNoNameSoNoFakeDNSOfItsOwn(t *testing.T) {
	build := func(settings string) builtSwitches {
		in := enforceInput(t, "ss-sip002",
			`"apps":{"org.example.video":10161,"ru.example.bank":10150},"settings":`+settings)
		in.Enforce = &EnforcePlan{Rules: []EnforceRule{
			enforceRule(EnforceProxy, "video", RuleSetHasIP, "org.example.video"),
			enforceRule(EnforceDirect, "bank", RuleSetHasIP, "ru.example.bank"),
		}}
		return buildSwitches(t, in)
	}
	servers := func(b builtSwitches) []any {
		var out []any
		for _, r := range b.dns {
			if _, ok := r["user_id"]; ok {
				out = append(out, r["server"])
			}
		}
		return out
	}
	// every name the app asks: as everything else through the proxy is answered; for the app that goes direct, direct
	if got := servers(build(`{"enableFakeDns":true}`)); !reflect.DeepEqual(got, []any{"dns-fake", "dns-remote", "dns-direct"}) {
		t.Errorf("with FakeDNS: %v", got)
	}
	if got := servers(build(`{"enableFakeDns":false}`)); !reflect.DeepEqual(got, []any{"dns-remote", "dns-direct"}) {
		t.Errorf("without FakeDNS: %v", got)
	}
	// and with FakeDNS off nothing brings the server in: the route goes by the app, sniffing stays the user's
	if b := build(`{"enableFakeDns":false,"trafficSniffing":0}`); slices.Contains(b.servers, "dns-fake") || b.sniff != nil {
		t.Errorf("servers %v, sniff %v", b.servers, b.sniff)
	}
}

// A set of the plan's is a set of names to whatever reads the config by its tags (the sniff narrowing of honest
// connect, arngory/niko#237, takes a rule-set named as an IP one for one without names): under the prefix no tag reads
// as an IP set's, whatever the plan calls it.
func TestEnforceNoTagReadsAsAnIPSets(t *testing.T) {
	for _, plan := range []string{"geoip-ru", "ip-office", "ipcidr", "rules:geoip-ru", "own:ip-nets"} {
		if tag, ok := enforcedTag(plan); !ok || isIPRuleSetName(tag) {
			t.Errorf("%s: %q, taken %v", plan, tag, ok)
		}
	}
}

// Strict Private DNS: the system sends every app's DNS to the provider, whose host must keep a real address. With the
// sets' FakeDNS in the config that host is kept from it as it is from the user's FakeDNS, also where the host is one
// of a set's names.
func TestEnforceTheStrictPrivateDNSHostKeepsItsRealAddress(t *testing.T) {
	build := func(plan *EnforcePlan) builtSwitches {
		in := enforceInput(t, "ss-sip002", `"settings":{"enableFakeDns":false},"private_dns":"dns.example"`)
		in.Enforce = plan
		return buildSwitches(t, in)
	}
	isHost := func(r map[string]any) bool { return reflect.DeepEqual(stringsOf(r, "domain"), []string{"dns.example"}) }
	b := build(enforcedByNamePlan())
	host := ruleAt(t, b.dns, "the Private DNS host", isHost)
	if b.dns[host]["server"] != "dns-remote" || host > ruleAt(t, b.dns, "the first enforced", ofSet("ads")) {
		t.Errorf("the host's rule %v at %d", b.dns[host], host)
	}
	// without a plan and without FakeDNS: as before, no such rule
	if slices.ContainsFunc(build(nil).dns, isHost) {
		t.Error("no plan, no FakeDNS: the host has a rule")
	}
}

// The plan's JSON as libcore/nikorules writes it: the build's own types read their fields of it.
func TestEnforcePlanJSON(t *testing.T) {
	in := enforceInput(t, "ss-sip002", `"enforce":{"v":1,"node":"aaaaaaaabbbbbbbbccccccccdddddddd","manifest":1042,"rules":[
		{"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"none","adaptive":false,"state":"ok","reason":"",
		 "do":"reject","tag":"rules:ru-inside-only","path":"/rules/sets/ru-inside-only.srs","kinds":3,
		 "packages":["ru.example.bank"]},
		{"set":"ghost","action":"block","state":"not-found"}]}`)
	want := &EnforcePlan{Manifest: 1042, Rules: []EnforceRule{
		{Do: EnforceReject, Tag: "rules:ru-inside-only", Path: "/rules/sets/ru-inside-only.srs", Kinds: 3,
			Packages: []string{"ru.example.bank"}, Action: "relay", Relay: "r1", State: "ok"},
		{Action: "block", State: "not-found"},
	}}
	if !reflect.DeepEqual(in.Enforce, want) {
		t.Errorf("the plan read: %+v", in.Enforce)
	}
	// a rule without its do does nothing
	b := buildRules(t, in)
	if len(b.sets) != 1 || !slices.ContainsFunc(b.route, ofSet("ru-inside-only")) {
		t.Errorf("rule-sets %v", b.sets)
	}
	if none := enforceInput(t, "ss-sip002", ""); none.Enforce != nil {
		t.Error("a plan in an input without one")
	}
}

// The user's JSON replaces the build's lists whole (route.rules, dns.rules, dns.servers): the rules the plan enforces
// are put back on top (reinsertEnforced), with their rule-sets and the DNS servers their rules name. Without a plan
// the JSON is the config's, as it was. The app's EnforceRulesTest.customJson... says the same.
func TestEnforceTheUsersJsonCannotDropThem(t *testing.T) {
	custom := `,"globalCustomConfig":"{\"route\":{\"rules\":[{\"domain\":[\"mine.example\"],\"outbound\":\"direct\"}],\"rule_set\":[]},` +
		`\"dns\":{\"rules\":[{\"domain\":[\"mine.example\"],\"server\":\"dns-local\"}],\"servers\":[]}}"`
	input := func(rest string) Input {
		return enforceInput(t, "ss-sip002", `"apps":{"org.example.browser":10123},"settings":{"enableDnsRouting":true,"enableFakeDns":true`+rest+`}`)
	}
	plan := &EnforcePlan{Rules: []EnforceRule{
		enforceRule(EnforceReject, "ads", RuleSetHasDomain),
		enforceRule(EnforceProxy, "ru-blocked", RuleSetHasDomain|RuleSetHasIP, "org.example.browser"),
	}}

	// a plan: the JSON's own rules, below the enforced ones, which are the first of all
	in := input(custom)
	in.Enforce = plan
	b := buildRules(t, in)
	if len(b.route) < 4 {
		t.Fatalf("route rules: %v", b.route)
	}
	// in the plan's order: the refusal of ads, the apps' rule, the set's
	if !enforced(b.route[0]) || b.route[0]["action"] != "reject" || b.route[1]["user_id"] == nil || !enforced(b.route[2]) ||
		stringsOf(b.route[3], "domain")[0] != "mine.example" {
		t.Errorf("route rules: %v", b.route)
	}
	if len(b.route) != 4 {
		t.Errorf("only the JSON's own and the enforced ones: %v", b.route)
	}
	if !slices.ContainsFunc(b.sets, func(s map[string]any) bool { return s["tag"] == "rules:ads" }) ||
		!slices.ContainsFunc(b.sets, func(s map[string]any) bool { return s["tag"] == "rules:ru-blocked" }) {
		t.Errorf("rule-sets: %v", b.sets)
	}
	// the DNS rules first, and the servers they name there for them
	if len(b.dns) == 0 || !(enforced(b.dns[0]) || b.dns[0]["user_id"] != nil) || b.dns[len(b.dns)-1]["server"] != "dns-local" {
		t.Errorf("DNS rules: %v", b.dns)
	}
	var config struct {
		DNS struct {
			Servers []map[string]any `json:"servers"`
		} `json:"dns"`
	}
	if err := json.Unmarshal(b.config, &config); err != nil {
		t.Fatal(err)
	}
	has := func(tag string) bool {
		return slices.ContainsFunc(config.DNS.Servers, func(s map[string]any) bool { return s["tag"] == tag })
	}
	for _, rule := range b.dns {
		if server, _ := rule["server"].(string); server != "" && server != "dns-local" && !has(server) {
			t.Errorf("no DNS server %q for %v among %v", server, rule, config.DNS.Servers)
		}
	}

	// the JSON that leaves the lists alone: the config of the plan, as it was
	plain := input(`,"globalCustomConfig":"{\"log\":{\"level\":\"warn\"}}"`)
	plain.Enforce = plan
	base := input("")
	base.Enforce = plan
	pb, bb := buildRules(t, plain), buildRules(t, base)
	if !reflect.DeepEqual(pb.route, bb.route) || !reflect.DeepEqual(pb.dns, bb.dns) || !reflect.DeepEqual(pb.sets, bb.sets) {
		t.Error("a JSON that leaves the rules alone changed them")
	}

	// no plan: the JSON's rules alone, as before
	none := buildRules(t, input(custom))
	if len(none.route) != 1 || len(none.dns) != 1 || len(none.sets) != 0 || slices.ContainsFunc(none.route, enforced) {
		t.Errorf("without a plan: route %v, DNS %v, sets %v", none.route, none.dns, none.sets)
	}
	// an empty plan and one whose rules do nothing: the same
	idle := input(custom)
	idle.Enforce = &EnforcePlan{Rules: []EnforceRule{enforceRule(EnforceNone, "waiting", 3)}}
	ib := buildRules(t, idle)
	if !reflect.DeepEqual(ib.route, none.route) || !reflect.DeepEqual(ib.dns, none.dns) || !reflect.DeepEqual(ib.sets, none.sets) {
		t.Errorf("a plan with nothing to do changed the JSON's lists: %v", ib.route)
	}
}

// Where the enforced rules stand when the user's JSON touches the lists (reinsertEnforced): above the user's own
// rules, below what the build puts ahead of them (a sniff, a hijack of DNS, a resolve), so a rule of the JSON's
// above them cannot win, and a rule that reads names is not left under them. The app's EnforceRulesTest says the same.
func TestEnforceStandsAboveTheUsersJsonBelowTheBuildsOwn(t *testing.T) {
	sniff := object{"inbound": []any{"tun-in"}, "action": "sniff"}
	hijack := object{"port": []any{float64(53)}, "action": "hijack-dns"}
	ygg := object{"ip_cidr": []any{"200::/7"}, "outbound": "proxy"}
	ads := object{"rule_set": []any{"rules:ads"}, "action": "reject"}
	blocked := object{"rule_set": []any{"rules:blocked"}, "outbound": "proxy"}
	user := object{"domain_suffix": []any{"blocked.example"}, "outbound": "direct"}
	enforcedRules := []object{ads, blocked}
	prefix := []object{sniff, hijack, ygg}
	run := func(list ...object) []any {
		config := object{"route": object{"rules": objects2any(list)}}
		reinsertEnforced(config, nil, enforcedRules, prefix, nil, nil, nil)
		return config["route"].(object)["rules"].([]any)
	}
	want := func(list ...object) []any { return objects2any(list) }

	// the build's own list: not touched, though the plan has rules
	if got := run(sniff, hijack, ygg, ads, blocked, user); !reflect.DeepEqual(got, want(sniff, hijack, ygg, ads, blocked, user)) {
		t.Errorf("the build's own list: %v", got)
	}
	// the JSON kept them and put a rule of its own above: they move above it
	if got := run(user, ads, blocked); !reflect.DeepEqual(got, want(ads, blocked, user)) {
		t.Errorf("a rule above them: %v", got)
	}
	if got := run(sniff, hijack, ygg, user, ads, blocked); !reflect.DeepEqual(got, want(sniff, hijack, ygg, ads, blocked, user)) {
		t.Errorf("a rule above them, the prefix kept: %v", got)
	}
	// in another order than the plan's
	if got := run(sniff, blocked, ads); !reflect.DeepEqual(got, want(sniff, ads, blocked)) {
		t.Errorf("their order: %v", got)
	}
	// the JSON replaced the list
	if got := run(sniff, user); !reflect.DeepEqual(got, want(sniff, ads, blocked, user)) {
		t.Errorf("a sniff and a rule: %v", got)
	}
	if got := run(user); !reflect.DeepEqual(got, want(ads, blocked, user)) {
		t.Errorf("a rule: %v", got)
	}
	// a hijack of DNS the JSON wrote itself (not the build's), and a resolve: above them too
	own := object{"protocol": []any{"dns"}, "action": "hijack-dns"}
	resolve := object{"action": "resolve", "strategy": "ipv4_only"}
	if got := run(own, resolve, user); !reflect.DeepEqual(got, want(own, resolve, ads, blocked, user)) {
		t.Errorf("a hijack and a resolve: %v", got)
	}
	// after a rule that routes, the rest is below them: a sniff there stays where it is, under them
	if got := run(user, sniff); !reflect.DeepEqual(got, want(ads, blocked, user, sniff)) {
		t.Errorf("a sniff under a rule: %v", got)
	}
	// copies of them below are dropped
	if got := run(user, ads, blocked, user); !reflect.DeepEqual(got, want(ads, blocked, user, user)) {
		t.Errorf("copies: %v", got)
	}

	// DNS rules: route-options above, and the build's own rules (the prefix)
	lan := object{"domain_suffix": []any{lanZone}, "action": "predefined", "rcode": "NXDOMAIN"}
	dnsAds := object{"rule_set": []any{"rules:ads"}, "action": "predefined", "rcode": "NOERROR"}
	dnsUser := object{"domain": []any{"mine.example"}, "server": "dns-local"}
	dnsRun := func(list ...object) []any {
		config := object{"dns": object{"rules": objects2any(list)}}
		reinsertEnforced(config, nil, nil, nil, []object{dnsAds}, []object{lan}, nil)
		return config["dns"].(object)["rules"].([]any)
	}
	if got := dnsRun(lan, dnsAds, dnsUser); !reflect.DeepEqual(got, want(lan, dnsAds, dnsUser)) {
		t.Errorf("the build's DNS list: %v", got)
	}
	if got := dnsRun(dnsUser, dnsAds); !reflect.DeepEqual(got, want(dnsAds, dnsUser)) {
		t.Errorf("a DNS rule above: %v", got)
	}
	if got := dnsRun(lan, dnsUser); !reflect.DeepEqual(got, want(lan, dnsAds, dnsUser)) {
		t.Errorf("the LAN rule kept: %v", got)
	}
	// no rules, no change
	config := object{"route": object{"rules": []any{user}}}
	reinsertEnforced(config, nil, nil, nil, nil, nil, nil)
	if !reflect.DeepEqual(config["route"].(object)["rules"], []any{user}) {
		t.Error("no plan changed the list")
	}
}

// With the plan and no JSON of the user's the build's own output stands as it is (sniff, hijack of DNS and the rest
// of the build's rules ahead of the enforced ones), and with the JSON that prepends a rule of its own, the build's
// own rules stay above the enforced ones and the user's rule goes below them.
func TestEnforceBuildWithoutJsonIsUntouched(t *testing.T) {
	plan := &EnforcePlan{Rules: []EnforceRule{
		enforceRule(EnforceReject, "ads", RuleSetHasDomain),
		enforceRule(EnforceProxy, "ru-blocked", RuleSetHasDomain|RuleSetHasIP),
	}}
	build := func(rest string) builtRules {
		in := enforceInput(t, "ss-sip002", `"settings":{"enableDnsRouting":true,"enableFakeDns":true,"yggdrasilEnabled":true,
			"secrets":{"yggdrasilKey":"abababababababababababababababababababababababababababababababab"}`+rest+`}`)
		in.Enforce = plan
		return buildRules(t, in)
	}
	plain := build("")
	enforcedAt := ruleAt(t, plain.route, "ads", ofSet("ads"))
	if enforcedAt < 3 {
		t.Fatalf("no build's rules ahead of the enforced: %v", plain.route[:enforcedAt])
	}
	prefix := plain.route[:enforcedAt]
	if !slices.ContainsFunc(prefix, func(r map[string]any) bool { return r["action"] == "sniff" }) ||
		!slices.ContainsFunc(prefix, func(r map[string]any) bool { return r["action"] == "hijack-dns" }) {
		t.Errorf("the prefix: %v", prefix)
	}
	// the JSON keeps the build's list and puts a rule of its own above the enforced ones (below the build's own)
	user := map[string]any{"domain_suffix": []any{"blocked.example"}, "outbound": "direct"}
	mine := slices.Concat(slices.Clone(prefix), []map[string]any{user}, plain.route[enforcedAt:])
	listed, _ := json.Marshal(mine)
	custom, _ := json.Marshal(`{"route":{"rules":` + string(listed) + `}}`)
	b := build(`,"globalCustomConfig":` + string(custom))
	if !reflect.DeepEqual(b.route, plain.route) {
		// the user's rule is not in the plain build: it comes below the enforced ones, the rest as it was
		got := slices.DeleteFunc(slices.Clone(b.route), func(r map[string]any) bool {
			return reflect.DeepEqual(stringsOf(r, "domain_suffix"), []string{"blocked.example"})
		})
		if !reflect.DeepEqual(got, plain.route) {
			t.Errorf("the build's own rules moved: %v", b.route)
		}
	}
	userAt := ruleAt(t, b.route, "user rule", func(r map[string]any) bool {
		return reflect.DeepEqual(stringsOf(r, "domain_suffix"), []string{"blocked.example"})
	})
	if ads := ruleAt(t, b.route, "ads", ofSet("ads")); ads != enforcedAt || userAt < ads {
		t.Errorf("the enforced rules at %d (were at %d), the user's rule at %d", ads, enforcedAt, userAt)
	}
}
