package nikostore

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"
)

// testdata/store-schema1.json is a store of schema 1 as this package wrote it: a group of the user's, a profile in
// each, a deleted one's id not to be given again.
const fixtureSchema1 = "testdata/store-schema1.json"

func copyFixture(t *testing.T, dir string) []byte {
	t.Helper()
	data, err := os.ReadFile(fixtureSchema1)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, storeFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

// The fixture of schema 1 opens as it is, while that is the schema.
func TestSchema1(t *testing.T) {
	if Schema() != 1 {
		t.Skip("schema 1 is migrated now: its migration's test holds it")
	}
	dir := t.TempDir()
	copyFixture(t, dir)
	s := open(t, dir, NoSealer{}, nil)
	rows, err := s.Profiles(0)
	if err != nil || len(rows) != 2 || rows[0].Name != "SOCKS5" || rows[1].Group != 2 || rows[1].Address != "203.0.113.7:443" {
		t.Fatalf("%+v %v", rows, err)
	}
	if added, err := s.AddProfiles(0, beans(t, ssLink)); err != nil || added[0].ID != 4 {
		t.Fatalf("%+v %v", added, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, backupDir)); len(entries) != 0 {
		t.Fatalf("a backup without a migration: %v", entries)
	}
}

// A migration of the test's own, 1 to 2 (it names the ungrouped group): the file of schema 1 copied into backup/
// first, then migrated and written as schema 2; three copies kept; a failing migration leaves the file as it was.
func TestMigration(t *testing.T) {
	saved := migrations
	defer func() { migrations = saved }()
	migrations = []migration{func(document map[string]json.RawMessage) error {
		var groups []map[string]any
		if err := json.Unmarshal(document["groups"], &groups); err != nil {
			return err
		}
		for _, g := range groups {
			if g["ungrouped"] == true {
				g["name"] = "migrated"
			}
		}
		data, err := json.Marshal(groups)
		document["groups"] = data
		return err
	}}
	dir := t.TempDir()
	original := copyFixture(t, dir)
	at := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	s, err := Open(dir, Options{Sealer: NoSealer{}, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	if g := s.Groups(); g[0].Name != "migrated" {
		t.Fatalf("groups: %+v", g)
	}
	if rows, _ := s.Profiles(0); len(rows) != 2 {
		t.Fatalf("profiles: %+v", rows)
	}
	copied, err := os.ReadFile(filepath.Join(dir, backupDir, "1-20261121-100000", storeFile))
	if err != nil || !bytes.Equal(copied, original) {
		t.Fatalf("the backup: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, storeFile))
	if schema, _ := schemaOf(data); schema != 2 {
		t.Fatalf("written as schema %d", schema)
	}
	// opened again: no migration, no backup
	if _, err = Open(dir, Options{Sealer: NoSealer{}}); err != nil {
		t.Fatal(err)
	}
	// three more migrations of schema 1, a minute apart: the first copy goes
	for i := 1; i <= 3; i++ {
		copyFixture(t, dir)
		when := at.Add(time.Duration(i) * time.Minute)
		if _, err = Open(dir, Options{Sealer: NoSealer{}, Now: func() time.Time { return when }}); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(dir, backupDir))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) != 3 || names[0] != "1-20261121-100100" || names[2] != "1-20261121-100300" {
		t.Fatalf("backups: %v", names)
	}

	// a migration that fails: the file as it was
	migrations = []migration{func(map[string]json.RawMessage) error { return errors.New("no") }}
	failing := t.TempDir()
	copyFixture(t, failing)
	if _, err = Open(failing, Options{Sealer: NoSealer{}}); err == nil {
		t.Fatal("opened")
	}
	if data, _ = os.ReadFile(filepath.Join(failing, storeFile)); !bytes.Equal(data, original) {
		t.Fatal("written over")
	}
}

// A store of a newer Niko: not opened, not written over, no backup.
func TestNewerSchema(t *testing.T) {
	dir := t.TempDir()
	newer := []byte(`{"schema": 99, "groups": [], "what": "a newer Niko's"}`)
	if err := os.WriteFile(filepath.Join(dir, storeFile), newer, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, Options{Sealer: NoSealer{}}); !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("opened: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, storeFile)); !bytes.Equal(data, newer) {
		t.Fatal("written over")
	}
	if _, err := os.Stat(filepath.Join(dir, backupDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a backup: %v", err)
	}
}

// testdata/store-schema4.json is a store of schema 4 as this package wrote it: schema 3's fixture opened, three TUIC
// profiles added, their links' congestion control cubic (the default of every bean and link until 1.69.3), new_reno
// and bbr.
const fixtureSchema4 = "testdata/store-schema4.json"

// Schema 4 to 5, the real migration: the fixture copied into backup/, its TUIC cubic made bbr and nothing else of it
// changed; cubic picked again stays, the store opened again migrates nothing.
func TestMigration4to5(t *testing.T) {
	dir := t.TempDir()
	original, err := os.ReadFile(fixtureSchema4)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, storeFile), original, 0o600)
	at := time.Date(2026, 12, 5, 19, 0, 0, 0, time.UTC)
	s, err := Open(dir, Options{Sealer: NoSealer{}, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(filepath.Join(dir, backupDir, "4-20261205-190000", storeFile))
	if err != nil || !bytes.Equal(copied, original) {
		t.Fatalf("the backup: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, storeFile))
	if schema, _ := schemaOf(data); schema != 5 {
		t.Fatalf("written as schema %d", schema)
	}
	var before struct {
		Profiles []diskProfile `json:"profiles"`
	}
	if err := json.Unmarshal(original, &before); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"TUIC cubic": "bbr", "TUIC new_reno": "new_reno", "TUIC bbr": "bbr"}
	for _, old := range before.Profiles {
		p, err := s.Profile(old.ID)
		if err != nil {
			t.Fatal(err)
		}
		var was, is map[string]any
		json.Unmarshal(old.Bean, &was)
		json.Unmarshal(p.Bean, &is)
		if old.Type == "tuic" {
			if got := is["congestionController"]; got != want[p.Name] {
				t.Errorf("%s: %v, want %s", p.Name, got, want[p.Name])
			}
			was["congestionController"] = is["congestionController"]
		}
		if !reflect.DeepEqual(was, is) {
			t.Errorf("%s: the bean changed beyond its congestion control\n%v\n%v", p.Name, was, is)
		}
	}

	// cubic picked again: kept, through the store opened again (no migration, no second backup)
	cubic, _ := s.Profile(4)
	var bean map[string]any
	json.Unmarshal(cubic.Bean, &bean)
	bean["congestionController"] = "cubic"
	if cubic.Bean, err = json.Marshal(bean); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveProfile(cubic); err != nil {
		t.Fatal(err)
	}
	later := at.Add(time.Hour)
	again, err := Open(dir, Options{Sealer: NoSealer{}, Now: func() time.Time { return later }})
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := again.Profile(4)
	bean = nil
	json.Unmarshal(kept.Bean, &bean)
	if bean["congestionController"] != "cubic" {
		t.Errorf("cubic picked again: %s", kept.Bean)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, backupDir)); len(entries) != 1 {
		t.Errorf("backups: %v", entries)
	}
}

// A store with a group that goes through another profile, or with a chain, says it is newer than one without: Niko for
// computers 0.1.0 would drop the hop with its first write and connect past it. It says so only while it has one, and
// opens here either way with no migration.
func TestNewestSchema(t *testing.T) {
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(dir, Options{Sealer: NoSealer{}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	written := func(want int) {
		t.Helper()
		data, _ := os.ReadFile(filepath.Join(dir, storeFile))
		if schema, _ := schemaOf(data); schema != want {
			t.Fatalf("written as schema %d, want %d", schema, want)
		}
	}
	s := open()
	hop, err := s.SaveProfile(Profile{Type: "socks", Bean: json.RawMessage(`{"serverAddress":"192.0.2.1","serverPort":1080}`)})
	if err != nil {
		t.Fatal(err)
	}
	written(Schema())
	group, err := s.SaveGroup(Group{Name: "hopped", FrontProxy: hop.ID})
	if err != nil {
		t.Fatal(err)
	}
	written(newestSchema())
	s = open()
	if g := s.Groups(); g[len(g)-1].FrontProxy != hop.ID {
		t.Fatal("the hop: ", g)
	}
	if _, err = os.Stat(filepath.Join(dir, backupDir)); !os.IsNotExist(err) {
		t.Error("a backup with nothing migrated: ", err)
	}
	group.FrontProxy = 0
	if _, err = s.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	written(Schema())
}
