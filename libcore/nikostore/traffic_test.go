package nikostore

import (
	"errors"
	"testing"
)

func TestTraffic(t *testing.T) {
	dir := t.TempDir()
	openStore := func(t *testing.T, dir string) *Store { return open(t, dir, nil, nil) }
	s := openStore(t, dir)
	added, err := s.AddProfiles(1, beans(t, "socks5://192.0.2.1:1080#one", "socks5://192.0.2.2:1080#two"))
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{added[0].ID, added[1].ID}
	traffic := func(s *Store, id int64) Traffic {
		t.Helper()
		p, err := s.Profile(id)
		if err != nil {
			t.Fatal(err)
		}
		return p.Traffic
	}
	if err := s.AddTraffic(map[int64]Traffic{ids[0]: {Up: 1, Down: 2}, 999: {Up: 5}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTraffic(map[int64]Traffic{ids[0]: {Up: 10, Down: 20}, ids[1]: {Down: 7}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Select(ids[1]); err != nil {
		t.Fatal(err)
	}
	again := openStore(t, dir)
	if got := traffic(again, ids[0]); got != (Traffic{Up: 11, Down: 22}) || traffic(again, ids[1]) != (Traffic{Down: 7}) {
		t.Fatal("read again: ", got)
	}
	if len(again.traffic) != 2 || again.Selected() != ids[1] {
		t.Fatal(again.traffic, again.Selected())
	}
	if err := again.ClearTraffic(77); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := again.DeleteProfiles([]int64{ids[1]}); err != nil {
		t.Fatal(err)
	}
	if len(again.traffic) != 1 {
		t.Fatal("a deleted profile's stays: ", again.traffic)
	}
	if err := again.ClearTraffic(1); err != nil || traffic(again, ids[0]) != (Traffic{}) || traffic(openStore(t, dir), ids[0]) != (Traffic{}) {
		t.Fatal(err)
	}
}
