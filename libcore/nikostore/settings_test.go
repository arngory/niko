package nikostore

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"libcore/nikoconf"
)

// The computer's settings: a computer's defaults at first; what is set kept across an opening, and only that on the
// disk; the others as they were; each change told.
func TestSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	var changes []Change
	s := open(t, dir, NoSealer{}, &changes)
	got, err := s.Settings()
	if err != nil || !reflect.DeepEqual(got, nikoconf.DesktopSettings()) {
		t.Fatalf("a new store's settings: %+v %v", got, err)
	}
	if got.ServiceMode != nikoconf.ModeProxy || got.MixedPort != 2080 || got.SystemProxy != nil {
		t.Fatalf("not a computer's defaults: %+v", got)
	}
	if _, err = os.Stat(filepath.Join(dir, settingsFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a settings file before any setting: %v", err)
	}

	// only the settings named change: the others of from, its zero values, are not read
	from := nikoconf.Settings{MixedPort: 2081, ServiceMode: nikoconf.ModeVPN, MTU: 1500, RemoteDNS: "tls://1.1.1.1",
		Secrets: nikoconf.Secrets{MixedPassword: "aaaa1111"}}
	got, err = s.UpdateSettings(from, []string{"mixedPort", "serviceMode", "mixedPassword"})
	if err != nil {
		t.Fatal(err)
	}
	want := nikoconf.DesktopSettings()
	want.MixedPort, want.ServiceMode, want.Secrets.MixedPassword = 2081, nikoconf.ModeVPN, "aaaa1111"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("updated: %+v\nwant %+v", got, want)
	}
	if !reflect.DeepEqual(changes, []Change{{Kind: KindSettings}}) {
		t.Fatalf("changes %+v", changes)
	}
	on := true
	got, err = s.UpdateSettings(nikoconf.Settings{SystemProxy: &on, MTU: 1500}, []string{"systemProxy", "mtu"})
	if err != nil || got.SystemProxy == nil || !*got.SystemProxy || got.MTU != 1500 || got.MixedPort != 2081 {
		t.Fatalf("a second change: %+v %v", got, err)
	}
	want.SystemProxy, want.MTU = &on, 1500
	// the programs through Niko (D-RULES-06): the list as it is, empty lines and all
	list := "firefox.exe\r\nC:\\Program Files\\App\tx\\app.exe\n\n"
	got, err = s.UpdateSettings(nikoconf.Settings{ProgramsMode: nikoconf.ProgramsOnly, Programs: list},
		[]string{"programsMode", "programs"})
	if err != nil || got.ProgramsMode != nikoconf.ProgramsOnly || got.Programs != list {
		t.Fatalf("the programs: %+v %v", got, err)
	}
	want.ProgramsMode, want.Programs = nikoconf.ProgramsOnly, list

	again := open(t, dir, NoSealer{}, nil)
	if got, err = again.Settings(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("opened again: %+v %v", got, err)
	}
	// the disk has what was set, no default of this build's
	var doc settingsDocument
	data, _ := os.ReadFile(filepath.Join(dir, settingsFile))
	if err = json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Schema != 1 || len(doc.Settings) != 6 || string(doc.Settings["mixedPort"]) != "2081" ||
		string(doc.Secrets["mixedPassword"]) != `"aaaa1111"` || doc.Sealed != "" {
		t.Fatalf("settings.json: %s", data)
	}

	// a password set empty is none: none on the disk
	if got, err = again.UpdateSettings(nikoconf.Settings{}, []string{"mixedPassword"}); err != nil ||
		got.Secrets.MixedPassword != "" {
		t.Fatalf("%+v %v", got, err)
	}
	data, _ = os.ReadFile(filepath.Join(dir, settingsFile))
	if bytes.Contains(data, []byte("mixedPassword")) || bytes.Contains(data, []byte("aaaa1111")) {
		t.Fatalf("an empty password kept: %s", data)
	}
	// nothing named: nothing written, nothing told
	changes = nil
	s = open(t, dir, NoSealer{}, &changes)
	if _, err = s.UpdateSettings(nikoconf.Settings{}, nil); err != nil || changes != nil {
		t.Fatalf("%v %v", changes, err)
	}
}

// What a setting may be: a value out of its range, a name no computer has or one given twice are refused, and nothing
// is written.
func TestSettingsRefused(t *testing.T) {
	dir := t.TempDir()
	var changes []Change
	s := open(t, dir, NoSealer{}, &changes)
	if _, err := s.UpdateSettings(nikoconf.Settings{MixedPort: 3000}, []string{"mixedPort"}); err != nil {
		t.Fatal(err)
	}
	changes = nil
	before, _ := os.ReadFile(filepath.Join(dir, settingsFile))
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		name string
		from nikoconf.Settings
	}{
		{"mixedPort", nikoconf.Settings{MixedPort: 0}},
		{"mixedPort", nikoconf.Settings{MixedPort: 65536}},
		{"mtu", nikoconf.Settings{MTU: 999}},
		{"mtu", nikoconf.Settings{MTU: 10001}},
		{"serviceMode", nikoconf.Settings{ServiceMode: ""}},
		{"serviceMode", nikoconf.Settings{ServiceMode: "tproxy"}},
		{"tunImplementation", nikoconf.Settings{TunImplementation: 3}},
		{"ipv6Mode", nikoconf.Settings{IPv6Mode: -1}},
		{"logLevel", nikoconf.Settings{LogLevel: 5}},
		{"trafficSniffing", nikoconf.Settings{TrafficSniffing: 2}},
		{"remoteDns", nikoconf.Settings{RemoteDNS: ""}},
		{"remoteDns", nikoconf.Settings{RemoteDNS: "# only a comment"}},
		{"remoteDns", nikoconf.Settings{RemoteDNS: "https://dns.google/dns-query\nftp://dns.example"}},
		{"directDns", nikoconf.Settings{DirectDNS: "tls://dns.example/path"}},
		{"directDns", nikoconf.Settings{DirectDNS: "udp://1.1.1.1:70000"}},
		{"domainStrategyForRemote", nikoconf.Settings{DomainStrategyForRemote: str("AsIs")}},
		{"mixedUsername", nikoconf.Settings{MixedUsername: "a:b"}},
		{"mixedUsername", nikoconf.Settings{MixedUsername: strings.Repeat("a", 256)}},
		{"mixedPassword", nikoconf.Settings{Secrets: nikoconf.Secrets{MixedPassword: "aaaa\n1111"}}},
		{"programsMode", nikoconf.Settings{ProgramsMode: 3}},
		{"programsMode", nikoconf.Settings{ProgramsMode: -1}},
		{"programs", nikoconf.Settings{Programs: "curl\x00.exe"}},
		{"programs", nikoconf.Settings{Programs: "a\n" + strings.Repeat("a", 32<<10+1)}},
		{"programs", nikoconf.Settings{Programs: strings.Repeat("a\n", 32<<10+1)}},
		{"connectionTestURL", nikoconf.Settings{}},
		{"connectionTestURL", nikoconf.Settings{ConnectionTestURL: "cp.cloudflare.com"}},
		{"connectionTestURL", nikoconf.Settings{ConnectionTestURL: "file:///etc/passwd"}},
		{"connectionTestURL", nikoconf.Settings{ConnectionTestURL: "https://:443/"}},
		{"raycontrolDnsttResolver", nikoconf.Settings{}},
		{"raycontrolDnsttResolver", nikoconf.Settings{DnsttResolver: "ftp://192.0.2.1"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "\n"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "192.0.2.1\ndns.example"}},
		{"raycontrolDnsttResolver", nikoconf.Settings{DnsttResolver: "https://:443"}},
		{"raycontrolDnsttResolver", nikoconf.Settings{DnsttResolver: "tls://[::1"}},
		{"raycontrolDnsttResolver", nikoconf.Settings{DnsttResolver: "udp://192.0.2.1:70000"}},
		{"raycontrolDnsttResolver", nikoconf.Settings{DnsttResolver: "192.0.2.1:0"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "8.8.8"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "abc"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "192.0.2.1/33"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "192.0.2.1:99999"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "10.0.0.0/8"}},
		{"raycontrolMasterDnsResolvers", nikoconf.Settings{MasterDNSResolvers: "2001:db8::/64"}},
		{"yggdrasilAllowInbound", nikoconf.Settings{YggdrasilAllowInbound: true}},
		{"yggdrasilKey", nikoconf.Settings{Secrets: nikoconf.Secrets{YggdrasilKey: "00"}}},
		{"yggdrasilPeers", nikoconf.Settings{YggdrasilPeers: "192.0.2.1:443"}},
		{"yggdrasilPeers", nikoconf.Settings{YggdrasilPeers: "tls://192.0.2.1"}},
		{"yggdrasilPeers", nikoconf.Settings{YggdrasilPeers: "tls://192.0.2.1:443\nunix:///run/x.sock"}},
		{"yggdrasilPeers", nikoconf.Settings{YggdrasilPeers: "tls://192.0.2.1:443?key=00"}},
		{"yggdrasilInboundPorts", nikoconf.Settings{YggdrasilInboundPorts: "22, ssh"}},
		{"enableClashAPI", nikoconf.Settings{EnableClashAPI: true}},
		{"secrets", nikoconf.Settings{}},
		{"", nikoconf.Settings{}},
	} {
		if _, err := s.UpdateSettings(c.from, []string{c.name}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s %+v: %v", c.name, c.from, err)
		}
	}
	// twice, or a good one beside a bad one: neither
	if _, err := s.UpdateSettings(nikoconf.Settings{MTU: 1500}, []string{"mtu", "mtu"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("twice: %v", err)
	}
	if _, err := s.UpdateSettings(nikoconf.Settings{MTU: 1500}, []string{"mtu", "mixedPort"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("with a bad one: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, settingsFile))
	if !bytes.Equal(before, after) || changes != nil {
		t.Fatalf("written: %s, told %v", after, changes)
	}
	if got, _ := s.Settings(); got.MTU != 9000 || got.MixedPort != 3000 {
		t.Fatalf("changed: %+v", got)
	}

	// what a computer may have: every DNS transport of the build, a domain strategy reset to none
	own := nikoconf.Settings{ConnectionTestURL: "https://test.example/204", DnsttResolver: "udp://192.0.2.1",
		MasterDNSResolvers: "# mine\n192.0.2.1:5353\n[2001:db8::1]:53\n198.51.100.0/30", HonestConnect: true}
	for _, good := range []string{"https://dns.example/dns-query", "tls://dns.example:853", "dns.example", "192.0.2.1:5353", "[2001:db8::1]:53"} {
		if err := dnsttResolver(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, good := range []string{"192.0.2.1", "[2001:db8::1]", "10.0.0.0/16", "192.0.2.0/24:5353", "2001:db8::1", "2001:db8::/112", "auto"} {
		if err := masterDNSResolvers(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	names := []string{"connectionTestURL", "raycontrolDnsttResolver", "raycontrolMasterDnsResolvers", "honestConnect"}
	if got, err := s.UpdateSettings(own, names); err != nil || got.ConnectionTestURL != own.ConnectionTestURL ||
		got.DnsttResolver != own.DnsttResolver || got.MasterDNSResolvers != own.MasterDNSResolvers || !got.HonestConnect {
		t.Fatalf("%+v %v", got, err)
	}
	str2 := str("prefer_ipv6")
	good := nikoconf.Settings{RemoteDNS: "# mine\nquic://dns.adguard-dns.com\nhttps://1.1.1.1/dns-query",
		DirectDNS: "local", DomainStrategyForDirect: str2, MixedUsername: "niko user", MTU: 1000}
	got, err := s.UpdateSettings(good, []string{"remoteDns", "directDns", "domainStrategyForDirect", "mixedUsername", "mtu"})
	if err != nil || got.DomainStrategyForDirect == nil || *got.DomainStrategyForDirect != "prefer_ipv6" {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err = s.UpdateSettings(nikoconf.Settings{}, []string{"domainStrategyForDirect"}); err != nil ||
		got.DomainStrategyForDirect != nil {
		t.Fatalf("reset: %+v %v", got, err)
	}
}

// The secret settings on the disk: sealed where the store seals, never in the open there; plain ones of a file the
// platform did not seal are sealed at the opening; those of another machine are refused until set again.
func TestSettingsSealed(t *testing.T) {
	dir := t.TempDir()
	sealer := testSealer{"test"}
	s := open(t, dir, sealer, nil)
	from := nikoconf.Settings{MixedUsername: "niko", Secrets: nikoconf.Secrets{MixedPassword: "aaaa1111"}}
	if _, err := s.UpdateSettings(from, []string{"mixedUsername", "mixedPassword"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, settingsFile))
	if bytes.Contains(data, []byte("aaaa1111")) || !bytes.Contains(data, []byte(`"sealed": "test:`)) ||
		bytes.Contains(data, []byte("mixedPassword")) {
		t.Fatalf("settings.json: %s", data)
	}
	if got, err := open(t, dir, sealer, nil).Settings(); err != nil || got.Secrets.MixedPassword != "aaaa1111" {
		t.Fatalf("opened again: %+v %v", got, err)
	}

	// a file of a platform that seals nothing, opened where it seals: sealed then
	plain := t.TempDir()
	if _, err := open(t, plain, NoSealer{}, nil).UpdateSettings(from, []string{"mixedPassword"}); err != nil {
		t.Fatal(err)
	}
	if got, err := open(t, plain, sealer, nil).Settings(); err != nil || got.Secrets.MixedPassword != "aaaa1111" {
		t.Fatalf("%+v %v", got, err)
	}
	if data, _ = os.ReadFile(filepath.Join(plain, settingsFile)); bytes.Contains(data, []byte("aaaa1111")) {
		t.Fatalf("not sealed at the opening: %s", data)
	}

	// another machine's: refused, kept as it is, until the password is set again
	sealed, _ := os.ReadFile(filepath.Join(dir, settingsFile))
	other := open(t, dir, testSealer{"other"}, nil)
	if _, err := other.Settings(); !errors.Is(err, ErrRefused) {
		t.Fatalf("another machine's secrets: %v", err)
	}
	if _, err := other.UpdateSettings(nikoconf.Settings{MixedPort: 3000}, []string{"mixedPort"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("a change beside them: %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, settingsFile)); !bytes.Equal(after, sealed) {
		t.Fatalf("their seal changed: %s", after)
	}
	got, err := other.UpdateSettings(nikoconf.Settings{Secrets: nikoconf.Secrets{MixedPassword: "bbbb2222"}},
		[]string{"mixedPassword"})
	if err != nil || got.Secrets.MixedPassword != "bbbb2222" || got.MixedUsername != "niko" {
		t.Fatalf("set again: %+v %v", got, err)
	}
	if data, _ = os.ReadFile(filepath.Join(dir, settingsFile)); !bytes.Contains(data, []byte(`"sealed": "other:`)) {
		t.Fatalf("sealed again: %s", data)
	}
}

// The mesh node's key is made when the node is first turned on, stays, and is sealed; no change brings another.
func TestMeshKey(t *testing.T) {
	dir := t.TempDir()
	sealer := testSealer{"test"}
	s := open(t, dir, sealer, nil)
	if got, err := s.UpdateSettings(nikoconf.Settings{MTU: 1500}, []string{"mtu"}); err != nil || got.Secrets.YggdrasilKey != "" {
		t.Fatalf("a key before the node is on: %v", err)
	}
	turn := func(s *Store, on bool) string {
		t.Helper()
		got, err := s.UpdateSettings(nikoconf.Settings{YggdrasilEnabled: on, Secrets: nikoconf.Secrets{YggdrasilKey: "00"}}, []string{"yggdrasilEnabled"})
		if err != nil {
			t.Fatal(err)
		}
		return got.Secrets.YggdrasilKey
	}
	key := turn(s, true)
	if len(key) != 128 {
		t.Fatalf("no key of 128 digits: %d", len(key))
	}
	if turn(s, false) != key || turn(open(t, dir, sealer, nil), true) != key {
		t.Fatal("another key")
	}
	if data, _ := os.ReadFile(filepath.Join(dir, settingsFile)); bytes.Contains(data, []byte(key)) {
		t.Fatal("the key is not sealed")
	}

	// another machine: a new key, and the settings stay to be had; the login's password is still refused by itself
	moved := testSealer{"other"}
	got, err := open(t, dir, moved, nil).Settings()
	if err != nil || len(got.Secrets.YggdrasilKey) != 128 || got.Secrets.YggdrasilKey == key {
		t.Fatalf("on another machine: %v", err)
	}
	if again, err := open(t, dir, moved, nil).Settings(); err != nil || again.Secrets.YggdrasilKey != got.Secrets.YggdrasilKey {
		t.Fatalf("a new key each time: %v", err)
	}
	password := nikoconf.Settings{Secrets: nikoconf.Secrets{MixedPassword: "aaaa1111"}}
	if _, err = open(t, dir, moved, nil).UpdateSettings(password, []string{"mixedPassword"}); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, sealer, nil)
	if _, err = s.Settings(); !errors.Is(err, ErrRefused) {
		t.Fatalf("another machine's password: %v", err)
	}
	if got, err = s.UpdateSettings(password, []string{"mixedPassword"}); err != nil || len(got.Secrets.YggdrasilKey) != 128 {
		t.Fatalf("the password set again: %v", err)
	}
	if again, err := open(t, dir, sealer, nil).Settings(); err != nil || again.Secrets != got.Secrets {
		t.Fatalf("after it: %v", err)
	}
}

// A peer's options the core does not take would keep it from starting: refused as they are set.
func TestMeshPeers(t *testing.T) {
	for peer, takes := range map[string]bool{
		"tls://192.0.2.1:443?priority=255&maxbackoff=5s&password=" + strings.Repeat("a", 64): true,
		"tls://192.0.2.1:443?sni=example.com":                                                true,
		"tls://192.0.2.1:443?priority=256":                                                   false,
		"tls://192.0.2.1:443?priority=-1":                                                    false,
		"tls://192.0.2.1:443?maxbackoff=1s":                                                  false,
		"tls://192.0.2.1:443?maxbackoff=x":                                                   false,
		"tls://192.0.2.1:443?password=" + strings.Repeat("a", 65):                            false,
	} {
		if err := nikoconf.CheckMeshPeers(peer); (err == nil) != takes {
			t.Errorf("%s: %v", peer, err)
		}
	}
}

// UpdateSettingsIf: the check is given the settings as the change would leave them, those that do not change as the
// store has them, after each setting's own check; its error is the answer and nothing is written. It is not asked
// where the store refuses by itself, as it does a change beside secrets another machine sealed: there is no
// "could not read, so let it pass".
func TestSettingsIf(t *testing.T) {
	dir := t.TempDir()
	sealer := testSealer{"test"}
	s := open(t, dir, sealer, nil)
	if _, err := s.UpdateSettings(nikoconf.Settings{MixedPort: 3000, Secrets: nikoconf.Secrets{MixedPassword: "aaaa1111"}},
		[]string{"mixedPort", "mixedPassword"}); err != nil {
		t.Fatal(err)
	}
	const forward = "tcp:2222=host.example:22"
	var seen nikoconf.Settings
	got, err := s.UpdateSettingsIf(nikoconf.Settings{Forwards: forward, MixedPort: 1}, []string{"forwards"}, func(next nikoconf.Settings) error {
		seen = next
		return nil
	})
	if err != nil || got.Forwards != forward || seen.Forwards != forward || seen.MixedPort != 3000 || seen.Secrets.MixedPassword != "aaaa1111" {
		t.Fatalf("%+v, the check saw %+v, %v", got, seen, err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, settingsFile))
	no := errors.New("not beside the other")
	if _, err = s.UpdateSettingsIf(nikoconf.Settings{MixedPort: 3001}, []string{"mixedPort"}, func(next nikoconf.Settings) error {
		if next.MixedPort != 3001 || next.Forwards != forward {
			t.Errorf("the check saw %+v", next)
		}
		return no
	}); !errors.Is(err, no) {
		t.Fatalf("a refused change: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, settingsFile))
	if now, err := s.Settings(); err != nil || now.MixedPort != 3000 || !bytes.Equal(after, before) {
		t.Fatalf("a refused change was written: %+v %v", now, err)
	}
	asked := func(nikoconf.Settings) error { t.Error("the check was asked"); return nil }
	// a value the setting may not have, a name that is none, no names
	if _, err = s.UpdateSettingsIf(nikoconf.Settings{Forwards: "tcp:2222"}, []string{"forwards"}, asked); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no forward: %v", err)
	}
	if _, err = s.UpdateSettingsIf(nikoconf.Settings{}, []string{"nothing"}, asked); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no setting: %v", err)
	}
	if _, err = s.UpdateSettingsIf(nikoconf.Settings{}, nil, asked); err != nil {
		t.Fatal(err)
	}
	// secrets another machine sealed: the forwards are not set beside a password nobody can read
	other := open(t, dir, testSealer{"other"}, nil)
	if _, err = other.UpdateSettingsIf(nikoconf.Settings{Forwards: "udp:5353=192.0.2.53:53"}, []string{"forwards"}, asked); !errors.Is(err, ErrRefused) {
		t.Fatalf("beside secrets sealed elsewhere: %v", err)
	}
	if after, _ = os.ReadFile(filepath.Join(dir, settingsFile)); !bytes.Equal(after, before) {
		t.Fatalf("written beside secrets sealed elsewhere: %s", after)
	}
}

// settings.json of a newer Niko, or one broken: the store does not open, nor write over it; names of a newer build of
// the same schema are kept and not read.
func TestSettingsFile(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, NoSealer{}, nil)
	path := filepath.Join(dir, settingsFile)
	newer := []byte(`{"schema": 2, "settings": {}}`)
	if err := os.WriteFile(path, newer, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, Options{Sealer: NoSealer{}}); !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("a newer one: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"schema": 1, "settings": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, Options{Sealer: NoSealer{}}); err == nil {
		t.Fatal("a broken one opened")
	}
	if err := os.WriteFile(path, []byte(`{"schema": 1, "settings": {"mixedPort": 2090, "enableClashAPI": true,
		"fromLater": "x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := open(t, dir, NoSealer{}, nil)
	if got, err := s.Settings(); err != nil || got.MixedPort != 2090 || got.EnableClashAPI {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.UpdateSettings(nikoconf.Settings{MTU: 1500}, []string{"mtu"}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); !bytes.Contains(data, []byte(`"fromLater": "x"`)) {
		t.Fatalf("a newer build's setting lost: %s", data)
	}
}

// settingsNow are the store's settings, or the test fails.
func (s *Store) settingsNow(t *testing.T) nikoconf.Settings {
	t.Helper()
	got, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	return got
}
