package nikostore

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"libcore/nikoconf"
)

func TestHomeNetworks(t *testing.T) {
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	home, office := HomeNetwork{"g1:a", "Home"}, HomeNetwork{"g1:b", "Office"}
	for _, n := range []HomeNetwork{home, office, {"g1:a", "  My home "}} {
		if err := s.TrustNetwork(n); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []HomeNetwork{{"", "x"}, {"g1:c", " "}, {"g1:c", "a\nb"}, {"g1:c", strings.Repeat("я", 65)}} {
		if err := s.TrustNetwork(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// a change of the settings keeps them, as the disk does
	if _, err := s.UpdateSettings(nikoconf.Settings{LanDirect: true}, []string{"lanDirect"}); err != nil {
		t.Fatal(err)
	}
	s = open()
	if got := s.HomeNetworks(); !slices.Equal(got, []HomeNetwork{{"g1:a", "My home"}, office}) {
		t.Fatalf("%+v", got)
	}
	if set, err := s.Settings(); err != nil || !set.LanDirect {
		t.Fatal("the setting is lost: ", err)
	}
	if err := s.ForgetNetwork("g1:c"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if err := s.ForgetNetwork("g1:a"); err != nil {
		t.Fatal(err)
	}
	if got := open().HomeNetworks(); !slices.Equal(got, []HomeNetwork{office}) {
		t.Fatalf("%+v", got)
	}
}
