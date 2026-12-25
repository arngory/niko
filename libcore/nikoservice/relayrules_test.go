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
	text := func(p nikorules.Plan, change func(e *nikoray.RelayEntry)) string {
		e := entry
		if change != nil {
			change(&e)
		}
		node := nikoray.Node{SPA: nikoray.SPAParams{NodeID: "aa"}, Relays: []nikoray.Relay{{ID: "r1", Host: "192.0.2.7",
			SPA: nikoray.SPAParams{NodeID: "bb"}, Local: &nikoray.RelayLocal{RelayEntry: &e}}}}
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
}
