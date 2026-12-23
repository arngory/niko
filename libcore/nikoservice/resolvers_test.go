package nikoservice

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/experimental/boxdd"
)

// resolv.conf's nameservers in their order; behind systemd-resolved's stub alone, resolved's upstream ones; a stub
// without that file, the stub, and another loopback resolver (a cache of its own) as it is (the build leaves both out).
func TestResolvConfResolvers(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// ru's: a plain file, three IPv4 nameservers without a port, no systemd-resolved
	plain := write("plain", "# by the hoster\nnameserver 192.0.2.1\nnameserver 192.0.2.2\n; old\nnameserver 198.51.100.3\noptions edns0\n")
	stub := write("stub", "nameserver 127.0.0.53\noptions edns0 trust-ad\nsearch .\n")
	cache := write("cache", "nameserver 127.0.0.1\n")
	uplink := write("uplink", "nameserver 203.0.113.53\nnameserver 2001:db8::53\nsearch example.net\n")
	missing := filepath.Join(dir, "missing")
	for name, c := range map[string]struct {
		path, uplink string
		want         []string
	}{
		"plain":           {plain, uplink, []string{"192.0.2.1", "192.0.2.2", "198.51.100.3"}},
		"stub":            {stub, uplink, []string{"203.0.113.53", "2001:db8::53"}},
		"stub, no uplink": {stub, missing, []string{"127.0.0.53"}},
		// unbound or dnsmasq beside a running resolved: its own cache, not resolved's stub
		"a local cache":    {cache, uplink, []string{"127.0.0.1"}},
		"no resolv.conf":   {missing, uplink, nil},
		"nothing anywhere": {missing, missing, nil},
	} {
		if got := resolvConfResolvers(c.path, c.uplink); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A node's masterdns and dnstt rows whose link leaves the resolvers to the client (niko-dns=masterdns;;zone;method,
// as raycontrol's subscription gives them): Connect in proxy mode builds them for this computer (with ru's resolv.conf
// masterdns was refused: "MasterDnsVPN resolvers are IPs"), masterdns through the computer's own resolvers, dnstt
// through the app's default rather than a host named "auto"; the core makes both. VPN mode the same, on Linux too: the
// core binds masterdns's sockets to the uplink, no resolver leaves the TUN's routes.
func TestConnectDNSTunnelAuto(t *testing.T) {
	node := &fakeNode{payload: tunnelPayload(t)}
	s, client := nodeServer(t, node)
	s.resolvers = func() []string { return []string{"192.0.2.1", "192.0.2.2", "198.51.100.3"} }
	var config string
	s.start = func(_ context.Context, c string, _ *boxdd.SystemProxy, _ func() error) error {
		config = c
		return nil
	}
	ctx := context.Background()
	r := importWith(t, client, golden(t, "invites/rcdev1-user.txt"), "")
	if r.Code != 0 {
		t.Fatalf("the import: %v", r)
	}
	rows, err := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{GroupId: r.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]any{
		"masterdns": {"type": "masterdnsvpn", "resolvers": []any{"192.0.2.1", "192.0.2.2", "198.51.100.3"}},
		"dnstt":     {"type": "dnstt", "resolver": "https://common.dot.dns.yandex.net/dns-query"},
	}
	proxy := nikopb.ConnectRequest_PROXY
	for _, row := range rows.Profiles {
		w := want[row.Name]
		if w == nil {
			continue
		}
		delete(want, row.Name)
		if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: row.Id, Mode: &proxy}); err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		var tunnel map[string]any
		for _, out := range parseConfig(t, config).Outbounds {
			if out["type"] == w["type"] {
				tunnel = out
			}
		}
		for k, v := range w {
			if tunnel == nil || !reflect.DeepEqual(tunnel[k], v) {
				t.Fatalf("%s: %s %v, want %v\n%s", row.Name, k, tunnel[k], v, config)
			}
		}
		if auth, _ := tunnel["auth"].(map[string]any); auth == nil || auth["device_key_ref"] == nil {
			t.Fatalf("%s: no dnsauth: %v", row.Name, tunnel)
		}
		coreMakes(t, config, w["type"].(string))
		// VPN mode: as in proxy mode, the TUN's routes whole
		vpn := nikopb.ConnectRequest_VPN
		if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: row.Id, Mode: &vpn}); err != nil {
			t.Fatalf("%s in VPN mode: %v", row.Name, err)
		}
		built := parseConfig(t, config)
		tunnel = nil
		for _, out := range built.Outbounds {
			if out["type"] == w["type"] {
				tunnel = out
			}
		}
		for k, v := range w {
			if tunnel == nil || !reflect.DeepEqual(tunnel[k], v) {
				t.Fatalf("%s in VPN mode: %s %v, want %v\n%s", row.Name, k, tunnel[k], v, config)
			}
		}
		tuns := 0
		for _, in := range built.Inbounds {
			if in["type"] == "tun" {
				tuns++
				if in["route_exclude_address"] != nil {
					t.Fatalf("%s in VPN mode: the TUN's route_exclude_address %v", row.Name, in["route_exclude_address"])
				}
			}
		}
		if tuns != 1 {
			t.Fatalf("%s in VPN mode: %d TUNs", row.Name, tuns)
		}
	}
	if len(want) > 0 {
		t.Fatalf("no rows %v", want)
	}
	// a resolver set in the row (SaveProfile, as the interop test does) stays
	for _, listed := range rows.Profiles {
		row, err := client.GetProfile(ctx, &nikopb.ProfileId{Id: listed.Id})
		if err != nil {
			t.Fatal(err)
		}
		var bean map[string]any
		if err = json.Unmarshal([]byte(row.BeanJson), &bean); err != nil {
			t.Fatal(err)
		}
		bean["dnsTunnelResolver"] = map[string]string{"masterdns": "203.0.113.53", "dnstt": "udp://203.0.113.53:53"}[row.Name]
		data, _ := json.Marshal(bean)
		row.BeanJson = string(data)
		if _, err = client.SaveProfile(ctx, row); err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: row.Id, Mode: &proxy}); err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		if !strings.Contains(config, `"203.0.113.53"`) && !strings.Contains(config, `"udp://203.0.113.53:53"`) {
			t.Fatalf("%s: the row's resolver: %s", row.Name, config)
		}
	}
}

// tunnelPayload is the every-kind subscription with two rows of DNS tunnels under dnsauth whose links leave the
// resolvers to the client, as raycontrol's sub.go writes them (niko-dns=dnstt;;zone;key, masterdns;;zone;method).
func tunnelPayload(t *testing.T) string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(golden(t, "payloads/every-kind/payload.json")), &payload); err != nil {
		t.Fatal(err)
	}
	const vless = "vless://00000000-0000-4000-8000-00000000000%d@inner:1?type=raw&encryption=mlkem768x25519plus.native." +
		"0rtt.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&niko-node=11111111111111111111111111111111&niko-svc=%d&niko-dnsauth=v1&"
	payload["profiles"] = []any{
		map[string]any{"svc": 8, "name": "dnstt", "link": fmt.Sprintf(vless, 3, 8) +
			"niko-dns=dnstt%3B%3Bt.node.example.com%3B" + strings.Repeat("ab", 32) + "#dnstt"},
		map[string]any{"svc": 10, "name": "masterdns", "link": fmt.Sprintf(vless, 4, 10) +
			"niko-dns=masterdns%3B%3Bm.node.example.com%3B5&niko-dnskey=" + strings.Repeat("ef", 16) + "#mdns"},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
