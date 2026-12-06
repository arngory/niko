package nikoconf

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// slipTunnel is the tunnel of the app's SlipstreamTunnelTest: three resolvers, dnsauth-v2 of a node's service.
func slipTunnel() dnsTunnel {
	return dnsTunnel{engine: dnsTunnelSlipstream, resolver: "192.0.2.1\n198.51.100.8:5353\n[2001:db8::1]:53",
		domain: "s.example.com", key: strings.Repeat("A", 42) + "Q", method: 2,
		auth: "v2;" + strings.Repeat("44", 16) + ";9", tls: "k3x9q2p7m1;cdn.example.net"}
}

// The client's arguments as the app gives them (DnsTunnelTest.kt's theClientsArguments): no secret among them,
// dnsauth with the node's clock; and its resolvers as host and port.
func TestSlipstreamArgs(t *testing.T) {
	tunnel := slipTunnel()
	if reason := tunnel.validate(); reason != "" {
		t.Fatalf("refused: %s", reason)
	}
	want := []string{"--quiet", "--tcp-listen-host=127.0.0.1", "--tcp-listen-port=7001",
		"--resolver=127.0.0.1:7100", "--resolver=127.0.0.1:7101", "--dnsauth", "--clock-offset=-95"}
	got := tunnel.slipstreamArgs(7001, []string{"127.0.0.1:7100", "127.0.0.1:7101"}, -95)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the arguments: %q", got)
	}
	// the node's values are in the client's environment, in none of its arguments (/proc/<pid>/cmdline)
	env := tunnel.slipstreamEnv()
	wantEnv := map[string]string{SlipstreamDomainEnv: "s.example.com", SlipstreamPinEnv: tunnel.key,
		SlipstreamALPNEnv: "k3x9q2p7m1", SlipstreamSNIEnv: "cdn.example.net"}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Errorf("the environment: %q", env)
	}
	for _, arg := range got {
		for _, value := range env {
			if strings.Contains(arg, value) {
				t.Errorf("the argument %q holds %q", arg, value)
			}
		}
	}
	open := tunnel
	open.auth = ""
	for _, arg := range open.slipstreamArgs(7001, []string{"127.0.0.1:7100"}, 0) {
		if strings.HasPrefix(arg, "--dnsauth") || strings.HasPrefix(arg, "--clock-offset") {
			t.Errorf("unsigned, and %s", arg)
		}
	}
	resolvers := []slipResolverAddress{{"192.0.2.1", 53}, {"198.51.100.8", 5353}, {"2001:db8::1", 53}}
	if got := tunnel.slipResolvers(); !reflect.DeepEqual(got, resolvers) {
		t.Errorf("the resolvers: %v", got)
	}
	// an IPv6 address bare, and one in brackets with no port (which the lines' reading strips)
	tunnel.resolver = "2001:db8::2\n[2001:db8::3]\n192.0.2.1:x"
	resolvers = []slipResolverAddress{{"2001:db8::2", 53}, {"2001:db8::3", 53}, {"192.0.2.1", 53}}
	if got := tunnel.slipResolvers(); !reflect.DeepEqual(got, resolvers) {
		t.Errorf("the resolvers: %v", got)
	}
}

// What a slipstream row may not be (DnsTunnelTest.kt's whatItRefuses), each with the app's words.
func TestSlipstreamRefuses(t *testing.T) {
	good := slipTunnel()
	change := func(f func(*dnsTunnel)) dnsTunnel {
		tunnel := good
		f(&tunnel)
		return tunnel
	}
	for _, c := range []struct {
		name   string
		tunnel dnsTunnel
		want   string
	}{
		{"a zone past 134 characters", change(func(t *dnsTunnel) {
			t.domain = strings.Repeat("a", 62) + "." + strings.Repeat("b", 53) + ".slipstream.example"
		}), "DNS tunnel: slipstream's zone is 134 characters at most (a query must hold a packet)"},
		{"two zones", change(func(t *dnsTunnel) { t.domain = "s.example.com,t.example.com" }),
			"DNS tunnel: slipstream takes one zone"},
		{"a spare zone", change(func(t *dnsTunnel) { t.spare = "t.example.com" }),
			"DNS tunnel: slipstream has no spare zones"},
		{"no resolver", change(func(t *dnsTunnel) { t.resolver = "# none" }),
			"DNS tunnel: no resolvers, one IP per line"},
		{"a range for a resolver", change(func(t *dnsTunnel) { t.resolver = "192.0.2.0/30" }),
			"DNS tunnel: slipstream resolvers are IP addresses, with an optional :port"},
		{"a name for a resolver", change(func(t *dnsTunnel) { t.resolver = "dns.example.com" }),
			"DNS tunnel: slipstream resolvers are IP addresses, with an optional :port"},
		{"five resolvers", change(func(t *dnsTunnel) { t.resolver = "192.0.2.1\n192.0.2.2\n192.0.2.3\n192.0.2.4\n192.0.2.5" }),
			"DNS tunnel: slipstream takes 4 resolvers at most"},
		{"a short pin", change(func(t *dnsTunnel) { t.key = "abc" }),
			"DNS tunnel: slipstream's pin is the SHA-256 of the server's key in base64url"},
		{"no ALPN", change(func(t *dnsTunnel) { t.tls = ";cdn.example.net" }), "DNS tunnel: slipstream's ALPN is missing"},
		{"no SNI", change(func(t *dnsTunnel) { t.tls = "k3x9q2p7m1;" }),
			"DNS tunnel: slipstream's server name is a name, like cdn.example.net"},
		{"an address for the SNI", change(func(t *dnsTunnel) { t.tls = "k3x9q2p7m1;192.0.2" }),
			"DNS tunnel: slipstream's server name is a name, like cdn.example.net"},
		{"dnsauth-v1", change(func(t *dnsTunnel) { t.auth = "v1;" + strings.Repeat("44", 16) + ";9" }),
			"DNS tunnel: slipstream signs by dnsauth-v2 only"},
	} {
		if got := c.tunnel.validate(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// 134 characters with dnsauth-v2, 148 without: the longest the client fits a packet of 64 bytes under
	zone134 := strings.Repeat("a", 62) + "." + strings.Repeat("b", 52) + ".slipstream.example"
	if reason := change(func(t *dnsTunnel) { t.domain = zone134 }).validate(); len(zone134) != 134 || reason != "" {
		t.Errorf("a zone of %d characters: %q", len(zone134), reason)
	}
	zone148 := strings.Repeat("a", 62) + "." + strings.Repeat("b", 62) + ".ccc.slipstream.example"
	open := change(func(t *dnsTunnel) { t.auth, t.domain = "", zone148 })
	if reason := open.validate(); len(zone148) != 148 || reason != "" {
		t.Errorf("an unsigned zone of %d characters: %q", len(zone148), reason)
	}
	open.domain = "d" + zone148
	if open.validate() == "" {
		t.Error("an unsigned zone of 149 characters taken")
	}
}

// Where the build gives no slipstream client: under Windows, which has none (the reason said), and in an export, as
// the app; a row whose node is not imported has no key to sign with.
func TestSlipstreamNotBuilt(t *testing.T) {
	input := func(name string) Input {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, name, "input.json"))
		if err != nil {
			t.Fatal(err)
		}
		return goldenInput(t, raw)
	}
	in := input("desktop-linux-slipstream")
	if result, err := Build(in); err != nil || len(result.Slipstream) != 1 {
		t.Fatalf("Linux: %v, %d clients", err, len(result.Slipstream))
	}
	in.Platform = PlatformWindows
	result, err := Build(in)
	if want := "DNS tunnel (slip): slipstream is not supported here: its client is not built for Windows"; err == nil ||
		err.Error() != want {
		t.Errorf("Windows: %v, want %q", err, want)
	}
	if len(result.Slipstream) != 0 {
		t.Errorf("Windows: %d clients beside the error", len(result.Slipstream))
	}
	in = input("dns-tunnel-slipstream")
	in.ForExport = true
	if _, err = Build(in); err == nil ||
		err.Error() != "DNS tunnel (slip): slipstream runs a client of its own, not in an exported config" {
		t.Errorf("an export: %v", err)
	}
	in = input("dns-tunnel-slipstream")
	in.Nodes = nil
	if _, err = Build(in); err == nil ||
		err.Error() != "DNS tunnel (slip): the raycontrol node of this tunnel is not imported (dnsauth)" {
		t.Errorf("without its node: %v", err)
	}
	// no free port: said, not a client told to listen on port 0
	in = input("dns-tunnel-slipstream-noauth")
	in.Device = noPorts{in.Device}
	if _, err = Build(in); err == nil || !strings.Contains(err.Error(), "no free local port for slipstream") {
		t.Errorf("without a port: %v", err)
	}
}

// noPorts is a device that gives no local port.
type noPorts struct{ Device }

func (noPorts) Port() int { return 0 }

// The mesh never reaches the app's own listeners (S7): the slipstream clients' ports and their mapping ports are
// among them.
func TestSlipstreamOwnListenPorts(t *testing.T) {
	b := &builder{inbounds: []object{{"type": "mixed", "listen_port": int64(2080)},
		{"type": "direct", "listen_port": int64(20000)}}}
	b.result.Slipstream = []SlipstreamLaunch{{LocalPort: 20001}}
	if got, want := b.ownListenPorts(object{"clash_api": object{}}), []any{int64(2080), int64(20000), int64(20001),
		int64(9090)}; !reflect.DeepEqual(got, want) {
		t.Errorf("the ports: %v", got)
	}
}

// The client's arguments in a log name neither the node nor its zone (matrix 1.69.3: nikoctl log showed --pin,
// --sni and --domain in clear): their values are <secret> in every form the client reads, the rest as it is; and the
// values are those a log of the client's own output hides.
func TestSlipstreamArgsForLog(t *testing.T) {
	tunnel := slipTunnel()
	// the arguments as a build before the environment (1.69.3) gave them: the build gives the node's values in the
	// client's environment now (slipstreamEnv), and the redaction holds for what still appears
	args := []string{"--quiet", "--tcp-listen-host=127.0.0.1", "--tcp-listen-port=7001", "--domain=" + tunnel.domains()[0],
		"--resolver=127.0.0.1:7100", "--resolver=127.0.0.1:7101", "--pin=" + tunnel.key, "--alpn=" + tunnel.alpn(),
		"--sni=" + tunnel.sni(), "--dnsauth", "--clock-offset=-95"}
	want := []string{"--quiet", "--tcp-listen-host=127.0.0.1", "--tcp-listen-port=7001", "--domain=<secret>",
		"--resolver=127.0.0.1:7100", "--resolver=127.0.0.1:7101", "--pin=<secret>", "--alpn=<secret>", "--sni=<secret>",
		"--dnsauth", "--clock-offset=-95"}
	got := SlipstreamArgsForLog(args)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the arguments for a log: %q", got)
	}
	values := []string{"s.example.com", tunnel.key, "k3x9q2p7m1", "cdn.example.net"}
	for _, value := range values {
		if strings.Contains(strings.Join(got, " "), value) {
			t.Errorf("%q in the log's arguments", value)
		}
	}
	if found := SlipstreamNodeValues(args); !reflect.DeepEqual(found, values) {
		t.Errorf("the node's values: %q", found)
	}
	// the other forms: a value as a word of its own, the zone's short option
	others := []string{"--domain", "z.example.org", "--pin", "-starts-with-a-dash", "-dz.example.net", "-d", "y.example.net",
		"-d=x.example.net", "--sni", "--resolver", "192.0.2.1", "--domain-ish=kept", "-l", "7001"}
	want = []string{"--domain", "<secret>", "--pin", "<secret>", "-d<secret>", "-d", "<secret>", "-d=<secret>", "--sni",
		"<secret>", "192.0.2.1", "--domain-ish=kept", "-l", "7001"}
	if got = SlipstreamArgsForLog(others); !reflect.DeepEqual(got, want) {
		t.Errorf("the other forms: %q", got)
	}
	if found, want := SlipstreamNodeValues(others), []string{"z.example.org", "-starts-with-a-dash", "z.example.net",
		"y.example.net", "x.example.net", "--resolver"}; !reflect.DeepEqual(found, want) {
		t.Errorf("the other forms' values: %q", found)
	}
	if got := SlipstreamArgsForLog(nil); len(got) != 0 {
		t.Errorf("no arguments: %q", got)
	}
}
