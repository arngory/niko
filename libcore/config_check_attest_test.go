package libcore

import (
	"context"
	"os"
	"testing"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/option"
)

// The golden config the app builds with the core fork's own fields of app-attest-v1 (naive's attest, the enforced
// apps' niko_app_set, the QUIC refusal before their rule) parses as the core reads it.
func TestConfigCheckGoldenAttest(t *testing.T) {
	content, err := os.ReadFile("../shared/golden/config/attest-naive/android.json")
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
