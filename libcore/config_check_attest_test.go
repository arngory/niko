package libcore

import (
	"context"
	"os"
	"testing"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/option"
)

// The golden configs the app builds with the core fork's own fields of app-attest-v1 (naive's attest, the enforced
// apps' niko_app_set, the QUIC refusal before their rule), of a relay's entry (niko-relay, exact_certificates) and of a
// node's entry for a CDN (XHTTP's niko_cdn) parse as the core reads them.
func TestConfigCheckGoldenAttest(t *testing.T) {
	for _, name := range []string{"attest-naive", "rules-enforce-relay-entry", "node-xhttp-cdn"} {
		t.Run(name, func(t *testing.T) { checkGoldenAttest(t, name) })
	}
	// niko-relay is built, not only read
	if err := checkConfig([]byte(`{"outbounds":[{"type":"direct","tag":"entry"},{"type":"block","tag":"node"},
		{"type":"niko-relay","tag":"only","outbound":"entry"},
		{"type":"niko-relay","tag":"or-node","outbound":"entry","fallback":"node"}]}`)); err != nil {
		t.Fatal(err)
	}
	// and so is XHTTP through a CDN, which takes packet-up alone
	for mode, taken := range map[string]bool{"packet-up": true, "stream-one": false} {
		err := checkConfig([]byte(`{"outbounds":[{"type":"vless","server":"cdn.example.com","server_port":8443,
			"uuid":"00000000-0000-4000-8000-00000000000b","tls":{"enabled":true,"server_name":"cdn.example.com","alpn":["h2"],
			"utls":{"enabled":true,"fingerprint":"chrome"}},
			"transport":{"type":"xhttp","mode":"` + mode + `","path":"/token","niko_cdn":true}}]}`))
		if (err == nil) != taken {
			t.Fatal(mode, ": ", err)
		}
	}
}

func checkGoldenAttest(t *testing.T, name string) {
	content, err := os.ReadFile("../shared/golden/config/" + name + "/android.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outbounds := nekoboxAndroidOutboundRegistry()
	registerNaiveOptions(outbounds)
	ctx = box.Context(ctx,
		nekoboxAndroidInboundRegistry(), outbounds, nekoboxAndroidEndpointRegistry(),
		nekoboxAndroidDNSTransportRegistry(nil), nekoboxAndroidServiceRegistry(), certificate.NewRegistry(),
	)
	var options option.Options
	if err = options.UnmarshalJSONContext(ctx, content); err != nil {
		t.Fatal(err)
	}
}
