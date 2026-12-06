package nikostore

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"libcore/nikoconf"
	"libcore/nikofmt"
	"libcore/nikosub"
)

// many are n profiles of their own names.
func many(t *testing.T, n int) []nikofmt.Bean {
	t.Helper()
	out := make([]nikofmt.Bean, 0, n)
	for i := range n {
		bean, err := nikofmt.ParseLink(vlessLink+strconv.Itoa(i), nikofmt.DefaultSettings)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, bean)
	}
	return out
}

// A store takes MaxProfiles profiles and no more, by any way in (an import, one profile saved, a subscription's
// update): the change that would grow it past the ceiling is refused whole and nothing of it is written. What does
// not grow the store goes on, and after a deletion there is room again.
func TestMaxProfiles(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, nil, nil)
	if s.max != (ceilings{MaxProfiles, MaxGroups, MaxBytes}) || MaxProfiles != 20000 || MaxGroups != 500 || MaxBytes != 64<<20 {
		t.Fatalf("the ceilings of a store opened: %v", s.max)
	}
	// the test's own ceiling: a store of 20000 profiles is written whole at each change
	const most = 300
	s.max.profiles = most
	added, err := s.AddProfiles(0, many(t, most))
	if err != nil || len(added) != most {
		t.Fatalf("%d profiles: %d, %v", most, len(added), err)
	}
	// a subscription's group, for an update that adds
	g, err := s.SaveSubscriptionGroup(0, "sub", SubscriptionSettings{Link: "https://sub.example/s"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, storeFile))
	if err != nil {
		t.Fatal(err)
	}
	one := many(t, 1)
	if _, err = s.AddProfiles(0, one); !errors.Is(err, ErrFull) || err.Error() != "the store is full: over 300 profiles" {
		t.Fatalf("one more: %v", err)
	}
	p, err := s.Profile(added[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh := p
	fresh.ID = 0
	if _, err = s.SaveProfile(fresh); !errors.Is(err, ErrFull) {
		t.Fatalf("one more saved: %v", err)
	}
	update := nikosub.Update{Name: g.Name, Subscription: *g.Subscription, FromName: g.Name, From: *g.Subscription,
		Plan: nikosub.Plan{Profiles: []nikosub.Planned{{Order: 1, Bean: one[0]}}, Changed: 1, Added: []string{"one"}}}
	if _, err = s.ApplyUpdate(g.ID, update); !errors.Is(err, ErrFull) {
		t.Fatalf("a subscription's update: %v", err)
	}
	if rows, _ := s.Profiles(0); len(rows) != most {
		t.Fatalf("%d profiles after the refusals", len(rows))
	}
	if after, _ := os.ReadFile(filepath.Join(dir, storeFile)); string(after) != string(before) {
		t.Fatal("a refused change was written")
	}
	if err = s.DeleteGroup(g.ID); err != nil {
		t.Fatal(err)
	}
	// a full store is still changed where it does not grow, and has room after a deletion
	if _, err = s.SaveProfile(p); err != nil {
		t.Fatalf("a profile saved again: %v", err)
	}
	if err = s.MoveProfiles([]int64{added[1].ID}, s.DefaultGroup(), added[0].ID); err != nil {
		t.Fatalf("a move: %v", err)
	}
	if _, err = s.DeleteProfiles([]int64{added[2].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddProfiles(0, one); err != nil {
		t.Fatalf("one after a deletion: %v", err)
	}
	if _, err = s.AddProfiles(0, one); !errors.Is(err, ErrFull) {
		t.Fatalf("full again: %v", err)
	}
	// opened again with a lower ceiling (a store of a build before it): as it is, not grown, cleaned
	again := open(t, dir, nil, nil)
	again.max.profiles = most / 2
	if len(again.state.profiles) != most {
		t.Fatalf("opened again: %d", len(again.state.profiles))
	}
	if _, err = again.AddProfiles(0, one); !errors.Is(err, ErrFull) {
		t.Fatalf("a store over its ceiling grown: %v", err)
	}
	if _, err = again.DeleteProfiles([]int64{added[3].ID}); err != nil {
		t.Fatalf("a deletion in a store over its ceiling: %v", err)
	}
}

// A store takes MaxGroups groups and no more, a subscription's and a basic one alike.
func TestMaxGroups(t *testing.T) {
	s := open(t, t.TempDir(), nil, nil)
	const most = 20
	s.max.groups = most
	var last Group
	var err error
	for len(s.Groups()) < most {
		if last, err = s.SaveGroup(Group{Name: "g"}); err != nil {
			t.Fatalf("group %d: %v", len(s.Groups()), err)
		}
	}
	if _, err = s.SaveGroup(Group{Name: "one more"}); !errors.Is(err, ErrFull) || err.Error() != "the store is full: over 20 groups" {
		t.Fatalf("one more: %v", err)
	}
	if _, err = s.SaveSubscriptionGroup(0, "sub", SubscriptionSettings{Link: "https://sub.example/s"}); !errors.Is(err, ErrFull) {
		t.Fatalf("a subscription's: %v", err)
	}
	if len(s.Groups()) != most {
		t.Fatalf("%d groups after the refusals", len(s.Groups()))
	}
	last.Name = "renamed"
	if _, err = s.SaveGroup(last); err != nil {
		t.Fatalf("a rename in a full store: %v", err)
	}
	if err = s.DeleteGroup(last.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveSubscriptionGroup(0, "sub", SubscriptionSettings{Link: "https://sub.example/s"}); err != nil {
		t.Fatalf("one after a deletion: %v", err)
	}
}

// store.json grows to its ceiling and no further, whatever fills it (here profiles' names); a store over the ceiling
// (one of a build before it) opens, is changed where the change does not grow it, and shrinks.
func TestMaxBytes(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, nil, nil)
	big := func(n int) []nikofmt.Bean {
		bean, err := nikofmt.ParseLink(vlessLink+strings.Repeat("n", n), nikofmt.DefaultSettings)
		if err != nil {
			t.Fatal(err)
		}
		return []nikofmt.Bean{bean}
	}
	s.max.bytes = 64 << 10
	first, err := s.AddProfiles(0, big(40<<10))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddProfiles(0, big(40<<10)); !errors.Is(err, ErrFull) || err.Error() != "the store is full: over 64 MiB" {
		t.Fatalf("past the ceiling: %v", err)
	}
	if _, err = s.SaveRule(nikoconf.Rule{Name: "r", Domains: strings.Repeat("d.example\n", 4<<10)}); !errors.Is(err, ErrFull) {
		t.Fatalf("a rule past the ceiling: %v", err)
	}
	if info, _ := os.Stat(filepath.Join(dir, storeFile)); info == nil || info.Size() > 64<<10 || int(info.Size()) != s.size {
		t.Fatalf("store.json: %v, the store's size %d", info, s.size)
	}
	if _, err = s.AddProfiles(0, big(1<<10)); err != nil {
		t.Fatalf("within the ceiling: %v", err)
	}
	// over the ceiling as it is: opened, read, changed without growing, shrunk; not grown
	again := open(t, dir, nil, nil)
	again.max.bytes = 16 << 10
	if rows, err := again.Profiles(0); err != nil || len(rows) != 2 {
		t.Fatalf("a store over its ceiling: %v %v", len(rows), err)
	}
	if _, err = again.AddProfiles(0, big(10)); !errors.Is(err, ErrFull) {
		t.Fatalf("a store over its ceiling grown: %v", err)
	}
	if err = again.Select(first[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err = again.DeleteProfiles([]int64{first[0].ID}); err != nil {
		t.Fatalf("a deletion in a store over its ceiling: %v", err)
	}
	if _, err = again.AddProfiles(0, big(1<<10)); err != nil {
		t.Fatalf("room after the deletion: %v", err)
	}
}
