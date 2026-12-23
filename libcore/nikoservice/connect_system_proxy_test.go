package nikoservice

import (
	"context"
	"net"
	"strconv"
	"testing"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/experimental/boxdd"
)

// With access from the LAN and no password of the user's the local proxy asks for the app's own login alone, which no
// program of the computer has: Connect gives the build a free port of the computer's for the system proxy's own
// inbound (127.0.0.1, no login), and the daemon sets the system's proxy to that port, not to the user's. With a
// password the system proxy stays the one local proxy, and no inbound is without a login.
func TestConnectSystemProxyOwnPort(t *testing.T) {
	var started []string
	var proxies []*boxdd.SystemProxy
	s := storeServer(t.TempDir())
	s.start = func(_ context.Context, config string, systemProxy *boxdd.SystemProxy, _ func() error) error {
		started = append(started, config)
		proxies = append(proxies, systemProxy)
		return nil
	}
	client := serve(t, s)
	ctx := context.Background()
	if ids := runImport(t, client, socksLink, 0).Ids; len(ids) != 1 {
		t.Fatalf("imported %v", ids)
	}
	if _, err := client.Select(ctx, &nikopb.ProfileId{Id: 1}); err != nil {
		t.Fatal(err)
	}
	update := func(values *nikopb.Settings, fields ...string) {
		t.Helper()
		if _, err := client.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: values, Fields: fields}); err != nil {
			t.Fatal(err)
		}
	}
	connect := func() (builtConfig, *boxdd.SystemProxy) {
		t.Helper()
		if _, err := client.Connect(ctx, &nikopb.ConnectRequest{Mode: nikopb.ConnectRequest_PROXY.Enum()}); err != nil {
			t.Fatal(err)
		}
		coreReads(t, started[len(started)-1])
		return parseConfig(t, started[len(started)-1]), proxies[len(proxies)-1]
	}
	update(&nikopb.Settings{MixedPort: 2081, AllowAccess: true, SystemProxy: true}, "mixed_port", "allow_access",
		"system_proxy")

	// access from the LAN, no password: two inbounds, the system's proxy on the one with no login
	config, proxy := connect()
	if len(config.Inbounds) != 2 {
		t.Fatalf("the inbounds: %v", config.Inbounds)
	}
	lan, own := config.Inbounds[0], config.Inbounds[1]
	if lan["tag"] != "mixed-in" || lan["listen"] != "0.0.0.0" || lan["listen_port"] != 2081.0 || lan["users"] == nil {
		t.Fatalf("the user's port: %v", lan)
	}
	if own["tag"] != "system-proxy-in" || own["type"] != "mixed" || own["listen"] != "127.0.0.1" || own["users"] != nil {
		t.Fatalf("the system proxy's inbound: %v", own)
	}
	port := int(own["listen_port"].(float64))
	if port == 2081 || port <= 0 {
		t.Fatalf("the system proxy's port %d", port)
	}
	if proxy == nil || proxy.Server != "127.0.0.1" || int(proxy.Port) != port {
		t.Fatalf("the system proxy set: %+v, want 127.0.0.1:%d", proxy, port)
	}
	// the port is one the computer had free: nothing here holds it, so it can be taken now, as the core will
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Logf("the port is taken since (another program of the machine): %v", err)
	} else {
		listener.Close()
	}

	// a password: the one local proxy, which asks for it, is the system's; no port without a login
	update(&nikopb.Settings{MixedPassword: "my-local-pass"}, "mixed_password")
	config, proxy = connect()
	if len(config.Inbounds) != 1 || config.Inbounds[0]["tag"] != "mixed-in" || config.Inbounds[0]["users"] == nil {
		t.Fatalf("the inbounds with a password: %v", config.Inbounds)
	}
	if proxy == nil || proxy.Server != "127.0.0.1" || proxy.Port != 2081 {
		t.Fatalf("the system proxy with a password: %+v", proxy)
	}

	// no LAN access, no password: the local proxy itself, with no login, is the system's
	update(&nikopb.Settings{MixedPassword: "", AllowAccess: false}, "mixed_password", "allow_access")
	config, proxy = connect()
	if len(config.Inbounds) != 1 || config.Inbounds[0]["users"] != nil || proxy == nil || proxy.Port != 2081 {
		t.Fatalf("no login: %v, the system proxy %+v", config.Inbounds, proxy)
	}
}
