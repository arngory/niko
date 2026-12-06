package libcore

import (
	"context"
	"strings"
	"testing"

	"libcore/gittags/gittagstest"
	"libcore/resolverlists"
	"libcore/resolverlists/resolverstest"
)

func TestResolverListsOpenEmptyAndPickNothing(t *testing.T) {
	r, err := OpenResolverLists(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// no snapshot in this tree and nothing stored: the app's hardcoded map answers
	if got := r.Pick("dnstt", "ru", false, true, true); got != "" || r.Describe() != "none" || r.Notes() != "" || r.Adopt() {
		t.Fatalf("%q %q %q", got, r.Describe(), r.Notes())
	}
	if !r.CheckDue() {
		t.Fatal("never checked")
	}
}

// A check goes through the core or not at all: no core, a core that is not started, and none asks the server.
func TestResolverListsAreCheckedThroughTheCoreAlone(t *testing.T) {
	s := gittagstest.New(t)
	resolverstest.Release(1, []byte(`{"also":{},"resolvers":[],"v":1}`)).Publish(s)
	r, err := OpenResolverLists(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, core := range map[string]*BoxInstance{
		"nil":         nil,
		"not started": {ctx: cancelled()},
	} {
		if out, err := r.Check(core, true); err == nil || out != "" {
			t.Errorf("%s: %q %v", name, out, err)
		}
	}
	if v2, v0, raw := s.Hits(); v2+v0+raw != 0 {
		t.Fatal("a server was asked with no core")
	}
	// and the record says no check was made: the next one is due at once
	if !r.CheckDue() {
		t.Fatal("a check that was not made is recorded")
	}
	// the client of a core that is not running refuses every dial: the router is the only way out
	client, err := resolversClient(nil)
	if client != nil || err == nil {
		t.Fatal("a client with no core")
	}
}

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestResolverListsInstallAndPick(t *testing.T) {
	s := gittagstest.New(t)
	list := `{"also":{},"resolvers":[{"asn":[1],"country":"ru","id":"a","operator":"A","filtering":"none","tier":"isp",` +
		`"endpoints":[{"transport":"udp","port":53,"v4":["198.51.100.1"],"v6":[]}],` +
		`"measurements":[{"date":"2026-12-05","dnstt":true,"masterdns":true,"vantage":{"country":"ru","kind":"mobile"}}]}],"v":1}`
	resolverstest.Release(1, []byte(list)).Publish(s)
	dir := t.TempDir()
	m := resolverlists.New(dir, resolverstest.Keys, nil)
	m.Point(s.Repository, s.URL, s.URL)
	lists := &ResolverLists{m: m}
	if got := lists.Pick("masterdns", "ru", true, true, true); got != "" {
		t.Fatalf("held before a check: %q", got)
	}
	out, err := lists.check(context.Background(), s.Client(), false)
	if err != nil || out != "installed r1.1" {
		t.Fatalf("%q %v", out, err)
	}
	// the config that runs keeps what it was built from; the next one takes the release
	if got := lists.Pick("masterdns", "ru", true, true, true); got != "" || lists.CheckDue() {
		t.Fatalf("%q", got)
	}
	if !lists.Adopt() {
		t.Fatal("a release waits")
	}
	if got := lists.Pick("masterdns", "ru", true, true, true); got != "udp\t198.51.100.1\n" {
		t.Fatalf("%q", got)
	}
	if got := lists.Pick("dnstt", "ru", true, true, true); got != "udp\tudp://198.51.100.1:53\n" {
		t.Fatalf("%q", got)
	}
	if !strings.HasPrefix(lists.Describe(), "r1.1, built ") {
		t.Fatal(lists.Describe())
	}
	out, err = lists.check(context.Background(), s.Client(), false)
	if err != nil || out != "skipped" {
		t.Fatalf("%q %v", out, err)
	}
}
