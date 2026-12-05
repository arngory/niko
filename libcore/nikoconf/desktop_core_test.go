//go:build with_gvisor

// The core's option parser on the desktop snapshots: built with the core fork's checkout, as desktop.yml's tests
// have it (its TAGS, with_gvisor among them); ci.yml's golden job has none, and leaves the check out.

package nikoconf

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/log"
	O "github.com/sagernet/sing-box/option"
	R "github.com/sagernet/sing-box/route/rule"
	M "github.com/sagernet/sing/common/metadata"
)

func init() { coreReads = coreReadsConfig }

// coreReadsConfig: the core takes the config, its options parsed as the daemon parses a config it starts (boxdd's context,
// include.Context: every protocol of the build's tags registered, a stub for each one left out). The parser refuses
// a field it does not know, so a misspelt one fails here.
func coreReadsConfig(t *testing.T, config []byte) {
	t.Helper()
	var options O.Options
	if err := options.UnmarshalJSONContext(include.Context(context.Background()), config); err != nil {
		t.Errorf("the core does not read it: %v", err)
	}
}

// The core's parser refuses what it does not know, or coreReads checks nothing.
func TestCoreReadsRefuses(t *testing.T) {
	var options O.Options
	bad := `{"inbounds":[{"type":"mixed","tag":"mixed-in","set_system_proxi":true}]}`
	if options.UnmarshalJSONContext(include.Context(context.Background()), []byte(bad)) == nil {
		t.Fatal("an unknown field read")
	}
}

// The guard of access from the LAN (lanLoopbackGuard) as the core's router matches it: another device's connection to
// this device itself is its match (refused), the same from 127.0.0.1 and everything to elsewhere are not.
func TestLanLoopbackGuardInTheCore(t *testing.T) {
	ctx := include.Context(context.Background())
	raw, err := json.Marshal(lanLoopbackGuard())
	if err != nil {
		t.Fatal(err)
	}
	var options O.Rule
	if err := options.UnmarshalJSONContext(ctx, raw); err != nil {
		t.Fatal(err)
	}
	guard, err := R.NewRule(ctx, log.NewNOPFactory().NewLogger("test"), options, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := guard.Action().Type(); got != "reject" {
		t.Fatalf("the action %q, want reject", got)
	}
	for _, c := range []struct {
		inbound, source, destination string
		want                         bool
	}{
		{tagMixed, "192.0.2.7:40000", "127.0.0.1:9090", true},
		{tagMixed, "192.0.2.7:40000", "127.8.9.10:80", true},
		{tagMixed, "192.0.2.7:40000", "[::1]:9090", true},
		{tagMixed, "192.0.2.7:40000", "0.0.0.0:9090", true},
		{tagMixed, "192.0.2.7:40000", "[::]:9090", true},
		// as the SOCKS and HTTP inbounds read an address: 4in6 unwrapped
		{tagMixed, "192.0.2.7:40000", "[::ffff:127.0.0.1]:9090", true},
		{tagMixed, "192.0.2.7:40000", "localhost:9090", true},
		{tagMixed, "192.0.2.7:40000", "panel.localhost:9090", true},
		{tagMixed, "[2001:db8::7]:40000", "127.0.0.1:9090", true},
		// elsewhere, the LAN included: the rules below decide
		{tagMixed, "192.0.2.7:40000", "192.0.2.1:80", false},
		{tagMixed, "192.0.2.7:40000", "example.test:443", false},
		{tagMixed, "192.0.2.7:40000", "notlocalhost:80", false},
		// this device's own: the app's requests and its programs
		{tagMixed, "127.0.0.1:40000", "127.0.0.1:9090", false},
		{tagMixed, "127.0.0.1:40000", "localhost:9090", false},
		{tagMixed, "[::1]:40000", "[::1]:9090", false},
		// the VPN's apps are not the local proxy's
		{tagTun, "172.19.0.1:40000", "127.0.0.1:9090", false},
	} {
		metadata := &adapter.InboundContext{Inbound: c.inbound, Source: M.ParseSocksaddr(c.source).Unwrap(),
			Destination: M.ParseSocksaddr(c.destination).Unwrap()}
		if got := guard.Match(metadata); got != c.want {
			t.Errorf("%s: %s to %s: refused %v, want %v", c.inbound, c.source, c.destination, got, c.want)
		}
	}
}
