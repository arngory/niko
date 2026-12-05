package nikoconf

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// What a running config left out, for the daemon to fetch and start the core again with (the app's
// missingInConfig): each list not here once, in the rules' order; the preset's direct rule, which waits, says none of
// its own. A remote list over https not here is said too: it is in the config (the core's own download), but in no
// DNS rule till its file is here; one over http never is. An export leaves out none of the app's lists.
func TestMissingRuleSets(t *testing.T) {
	build := func(name string, export bool) Result {
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, name, "input.json"))
		if err != nil {
			t.Fatal(err)
		}
		in := goldenInput(t, raw)
		in.ForExport = export
		result, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	const lists = "srs:https://raw.githubusercontent.com/runetfreedom/russia-v2ray-rules-dat/release/sing-box/"
	if got, want := build("rules-russia-waits", false).MissingRuleSets, []string{
		lists + "rule-set-geosite/geosite-ru-blocked.srs", lists + "rule-set-geoip/geoip-ru-blocked.srs",
		"rule-set:https://lists.example.com/geosite-example.srs", "rule-set:https://lists.example.com/geoip-example.srs?v=1",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("waits: %q", got)
	}
	if got, want := build("rules-remote-rule-sets", false).MissingRuleSets, []string{
		"rule-set:https://lists.example.com/geosite-later.srs",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("remote: %q", got)
	}
	if got, want := build("rules-russia-downloaded", false).MissingRuleSets, []string{
		"srs:http://lists.example.com/plain.srs", "srs:https://lists.example.com/absent.srs",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("downloaded: %q", got)
	}
	for _, name := range []string{"rules-russia-waits", "rules-remote-rule-sets"} {
		if got := build(name, true).MissingRuleSets; got != nil {
			t.Errorf("an export of %s: %q", name, got)
		}
	}
}

// The items of rules, as RuleSetFiles.itemsOf: the downloadable ones of the domains and IPs, "srs:" and "rule-set:"
// over https, each once.
func TestRuleSetItems(t *testing.T) {
	rules := []Rule{
		{Domains: "srs:https://a.example/x.srs\ngeosite:ads,rule-set:https://a.example/r.srs", IP: "srs:https://a.example/ip.srs"},
		{Domains: "srs:https://a.example/x.srs\nrule-set:http://a.example/plain.srs", IP: "203.0.113.0/24"},
	}
	want := []string{"srs:https://a.example/x.srs", "rule-set:https://a.example/r.srs", "srs:https://a.example/ip.srs"}
	if got := RuleSetItems(rules); !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	// a remote item is the app's like an "srs:" one, under its URL's name: the same file for both of one URL
	if !IsRuleSetItem("rule-set:https://a.example/r.srs") || IsRuleSetItem("rule-set:http://a.example/plain.srs") {
		t.Fatal("a remote item over https is the app's to fetch, one over http is not")
	}
	if RuleSetURL("rule-set: https://a.example/r.srs?token=t ") != "https://a.example/r.srs?token=t" {
		t.Fatalf("%q", RuleSetURL("rule-set: https://a.example/r.srs?token=t "))
	}
	if RuleSetFileName("rule-set:https://a.example/r.srs?token=t") != RuleSetFileName("srs:https://a.example/r.srs?token=t") {
		t.Fatal("one URL named apart by its item's kind")
	}
	if name := RuleSetFileName("rule-set:https://a.example/r.srs?token=t"); strings.Contains(name, "token") ||
		strings.Contains(name, "a.example") || filepath.Ext(name) != ".srs" || len(name) != 36 {
		t.Fatalf("%s", name)
	}
	// the format is of the URL without its query; the name of the URL trimmed, as RuleSetFiles.url
	if RuleSetFileName("srs: https://a.example/list.json?v=1 ") != RuleSetFileName("srs:https://a.example/list.json?v=1") {
		t.Fatal("a URL with blanks around it named apart")
	}
	if got := RuleSetFileName("srs:https://a.example/list.json?v=1"); filepath.Ext(got) != ".json" || len(got) != 37 {
		t.Fatalf("%s", got)
	}
}
