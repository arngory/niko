package nikoservice

import (
	"testing"

	"libcore/nikoray"
	"libcore/nikorules"
)

// A running core is built anew when what its config took of a relay's entry changes, and for nothing else of it.
func TestHeldTextOfARelayRule(t *testing.T) {
	entry := nikoray.RelayEntry{V: 1, Port: 20443, UDP: true, Lists: 1, Certs: []string{"a", "b"}, User: "niko", Password: "now",
		Unattested: "allow"}
	plan := func(adaptive bool) nikorules.Plan {
		return nikorules.Plan{Rules: []nikorules.PlanRule{{Set: "ru-inside-only", Action: nikorules.ActionRelay, Relay: "r1",
			Adaptive: adaptive, State: nikorules.StateOK, Do: nikorules.DoReject, Tag: "rules:ru-inside-only", Path: "/x.srs", Kinds: 1}}}
	}
	knock := nikoray.SPAParams{NodeID: "bb", PortKey: "00", PortBase: 20000}
	text := func(p nikorules.Plan, change func(e *nikoray.RelayEntry)) string {
		e := entry
		if change != nil {
			change(&e)
		}
		node := nikoray.Node{SPA: nikoray.SPAParams{NodeID: "aa"}, Relays: []nikoray.Relay{{ID: "r1", Host: "192.0.2.7",
			SPA: knock, Local: &nikoray.RelayLocal{RelayEntry: &e}}}}
		return heldText(p, &node, []nikoray.Node{node})
	}
	was := text(plan(false), nil)
	if same := text(plan(false), func(e *nikoray.RelayEntry) { e.Lists, e.Certs = 2, []string{"b", "a"} }); same != was {
		t.Error("the lists' version or the certificates' order")
	}
	fallback := text(plan(false), func(e *nikoray.RelayEntry) { e.Unattested = "" })
	if fallback != "reject\trules:ru-inside-only\t/x.srs\t1" {
		t.Errorf("without the entry: %q", fallback)
	}
	seen := map[string]string{was: "as it was", fallback: "no entry", text(plan(true), nil): "adaptive"}
	for what, change := range map[string]func(e *nikoray.RelayEntry){
		"the password":      func(e *nikoray.RelayEntry) { e.Password = "then" },
		"the next password": func(e *nikoray.RelayEntry) { e.Next = &nikoray.RelayEntryNext{Password: "next", From: 1} },
		"a certificate":     func(e *nikoray.RelayEntry) { e.Certs = []string{"a"} },
		"the port":          func(e *nikoray.RelayEntry) { e.Port = 443 },
		"UDP":               func(e *nikoray.RelayEntry) { e.UDP = false },
	} {
		got := text(plan(false), change)
		if other, loaded := seen[got]; loaded {
			t.Errorf("%s: the same as %s", what, other)
		}
		seen[got] = what
	}
	// the relay's knock is in the config beside its entry
	knock.PortBase = 30000
	if other, loaded := seen[text(plan(false), nil)]; loaded {
		t.Errorf("the relay's ports: the same as %s", other)
	}
}

// The window hears whether a rule leads to its relay from this computer, and why not.
func TestRelayWayOfARule(t *testing.T) {
	entry := &nikoray.RelayEntry{V: 1, Port: 20443, Certs: []string{"a"}, User: "niko", Password: "now", Unattested: "allow"}
	node := func(host string, entry *nikoray.RelayEntry) *nikoray.Node {
		return &nikoray.Node{SPA: nikoray.SPAParams{NodeID: "aa"}, Relays: []nikoray.Relay{{ID: "r1", Host: host,
			SPA: nikoray.SPAParams{NodeID: "bb"}, Local: &nikoray.RelayLocal{RelayEntry: entry, Country: "ru"}}}}
	}
	proven := *entry
	proven.Unattested = ""
	other := nikoray.Node{SPA: nikoray.SPAParams{NodeID: "BB"}}
	for _, test := range []struct {
		what         string
		node         *nikoray.Node
		relay        string
		nodes        []nikoray.Node
		way, country string
	}{
		{"an entry", node("192.0.2.7", entry), "r1", nil, "entry", "ru"},
		{"for proven phones", node("192.0.2.7", &proven), "r1", nil, "proof", "ru"},
		{"no entry", node("192.0.2.7", nil), "r1", nil, "none", "ru"},
		{"by name", node("relay.example", entry), "r1", nil, "none", "ru"},
		{"another relay", node("192.0.2.7", entry), "r2", nil, "none", ""},
		{"a node of ours", node("192.0.2.7", entry), "r1", []nikoray.Node{other}, "none", "ru"},
	} {
		rules := rulesProto([]nikorules.PlanRule{{Action: nikorules.ActionRelay, Relay: test.relay}, {Action: nikorules.ActionBlock}},
			test.node, test.nodes)
		if rules[0].RelayWay != test.way || rules[0].RelayCountry != test.country || rules[1].RelayWay != "" {
			t.Errorf("%s: %q %q", test.what, rules[0].RelayWay, rules[0].RelayCountry)
		}
	}
}
