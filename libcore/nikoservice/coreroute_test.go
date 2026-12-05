package nikoservice

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"libcore/nikopb"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"

	"google.golang.org/grpc/codes"
)

// freePort is a TCP port of the loopback no one listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// routedCore is a real core whose route rules send a host by its address directly (bypass), reject one by its name,
// and give any other host to the proxy: a SOCKS outbound to the core's own inbound "far-in", which stands for the
// proxy's server and connects what it carries to the port far, so the test sees what went through the proxy. Its
// context, and its stop: the cancel of that context, as the daemon's stop cancels the running core's first.
func routedCore(t *testing.T, far int) (context.Context, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	t.Cleanup(cancel)
	socks := freePort(t)
	var options option.Options
	err := options.UnmarshalJSONContext(ctx, []byte(fmt.Sprintf(`{
		"log": {"level": "error"},
		"inbounds": [{"type": "mixed", "tag": "far-in", "listen": "127.0.0.1", "listen_port": %d}],
		"outbounds": [
			{"type": "socks", "tag": "proxy", "server": "127.0.0.1", "server_port": %d},
			{"type": "direct", "tag": "bypass"}
		],
		"route": {
			"rules": [
				{"inbound": ["far-in"], "action": "route", "outbound": "bypass",
					"override_address": "127.0.0.1", "override_port": %d},
				{"domain": ["blocked.example.com"], "action": "reject"},
				{"ip_cidr": ["127.0.0.0/8"], "outbound": "bypass"}
			],
			"final": "proxy"
		}
	}`, socks, socks, far)))
	if err != nil {
		t.Fatal(err)
	}
	instance, err := box.New(box.Options{Context: ctx, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	if err = instance.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { instance.Close() })
	return ctx, cancel
}

// The daemon's lists through a real core's router: a host a rule sends directly is asked directly, a host no rule
// names goes through the proxy (the server behind the proxy is asked, the one the address names is not), a rejected
// one fails with nothing asked. A connection through the core ends when the core stops.
func TestRuleSetsThroughTheRoute(t *testing.T) {
	here := &lists{answers: map[string][]byte{}, hits: map[string]int{}}
	far := &lists{answers: map[string][]byte{}, hits: map[string]int{}}
	// httptest's certificate names example.com and 127.0.0.1: the proxy's way to example.com ends at far's server
	web := httptest.NewTLSServer(here)
	defer web.Close()
	farWeb := httptest.NewTLSServer(far)
	defer farWeb.Close()
	webURL, _ := url.Parse(web.URL)
	port := webURL.Port()
	core, stopCore := routedCore(t, farWeb.Listener.Addr().(*net.TCPAddr).Port)

	s := storeServer(t.TempDir())
	s.core = func() (context.Context, func()) { return core, func() {} }
	s.daemonOwner = func() string { return "local" }
	s.ruleSetRoots = web.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	client := serve(t, s)
	ctx := context.Background()

	direct := "srs:https://127.0.0.1:" + port + "/direct.srs"
	proxied := "rule-set:https://example.com:" + port + "/proxied.srs"
	blocked := "srs:https://blocked.example.com:" + port + "/blocked.srs"
	if _, err := client.SaveRule(ctx, &nikopb.Rule{Name: "lists", Enabled: true,
		Domains: direct + "\n" + proxied + "\n" + blocked, Outbound: -1}); err != nil {
		t.Fatal(err)
	}
	set := ruleSetOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}})
	for _, l := range []*lists{here, far} {
		for _, path := range []string{"/direct.srs", "/proxied.srs", "/blocked.srs"} {
			l.set(path, set)
		}
	}
	result := runRuleSets(t, client, &nikopb.RuleSetRequest{})
	if codes.Code(result.Code) != codes.Unavailable || !strings.Contains(result.Line, "2 fetched, 1 failed") {
		t.Fatalf("%v", result)
	}
	if !ruleSetStatus(t, client, direct).Downloaded || !ruleSetStatus(t, client, proxied).Downloaded {
		t.Fatal("not downloaded")
	}
	if got := ruleSetStatus(t, client, blocked); got.Downloaded || got.Error == "" {
		t.Fatalf("the rejected one: %v", got)
	}
	for path, want := range map[string][2]int{"/direct.srs": {1, 0}, "/proxied.srs": {0, 1}} {
		if got := [2]int{here.count(path), far.count(path)}; got != want {
			t.Fatalf("%s asked %d times here, %d behind the proxy", path, got[0], got[1])
		}
	}
	if here.count("/blocked.srs") != 0 || far.count("/blocked.srs") != 0 {
		t.Fatal("the rejected one asked")
	}

	// a connection through the core ends as the core stops; none is made through a stopped one
	conn, err := dialThroughCore(ctx, core, "tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	read := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(conn)
		read <- err
	}()
	stopped, stop := context.WithCancel(core)
	stop()
	if _, err = dialThroughCore(ctx, stopped, "tcp", "127.0.0.1:"+port); err == nil {
		t.Fatal("a connection through a stopped core")
	}
	select {
	case <-read:
		t.Fatal("ended before the core stopped")
	case <-time.After(100 * time.Millisecond):
	}
	stopCore()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection outlived the core")
	}
}
