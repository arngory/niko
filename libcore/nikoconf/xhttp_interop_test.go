package nikoconf

import (
	"encoding/json"
	"os"
	"testing"

	"libcore/nikofmt"
	"libcore/nikoray"
)

// TestXHTTPInteropOutbound is the client side of .github/workflows/xhttp-interop.yml's form A (xhttp-a-v1 §12.1:
// XHTTP stream-one over REALITY, Vision, VLESS encryption, pqv, the extra's XMUX): the link the workflow makes as the
// node does, through the app's path. The row of a node's subscription (nikoray.ParseRow, RayRows), the profile of
// that node in the config a computer builds (Build in proxy mode, the row owned by the node: its TLS tweaks), and that
// profile's outbound written to XHTTP_INTEROP_OUTBOUND for the core the workflow runs. Only the knock in front of it
// (detour) is left out: the workflow's Xray has no SPA. Skipped without XHTTP_INTEROP_LINK.
func TestXHTTPInteropOutbound(t *testing.T) {
	link := os.Getenv("XHTTP_INTEROP_LINK")
	if link == "" {
		t.Skip("XHTTP_INTEROP_LINK not set (xhttp-interop.yml sets it)")
	}
	bean, err := nikoray.ParseRow(link, nikofmt.DefaultSettings)
	if err != nil {
		t.Fatalf("the row is refused: %v", err)
	}
	bean.InitializeDefaultValues()
	const profile = 1
	in := Input{
		Platform: PlatformLinux,
		Profile:  profile,
		Profiles: []Profile{{ID: profile, Group: 1, Order: 1, Bean: bean}},
		Groups:   []Group{{ID: 1, UserOrder: 1, FrontProxy: -1, LandingProxy: -1}},
		Settings: DesktopSettings(),
		Nodes: []nikoray.Node{{
			Host:       *nikofmt.Base(bean).ServerAddress,
			SPA:        nikoray.SPAParams{NodeID: "11111111111111111111111111111111"},
			DeviceID:   "3333333333333333",
			Services:   []nikoray.Service{{ID: 10, Kind: "xhttp-reality", Name: "xhttp-reality"}},
			GroupID:    1,
			ProfileIDs: map[string]int64{"10": profile},
		}},
	}
	result, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(result.Config, &config); err != nil {
		t.Fatal(err)
	}
	var outbound map[string]any
	for _, o := range config.Outbounds {
		if o["tag"] == "proxy" {
			outbound = o
		}
	}
	if outbound == nil || outbound["type"] != "vless" {
		t.Fatalf("no VLESS outbound of the profile in %s", result.Config)
	}
	if outbound["detour"] == nil {
		t.Error("the node's row has no knock: is it the node's?")
	}
	delete(outbound, "detour")
	out, err := json.MarshalIndent(outbound, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the app's outbound:\n%s", out)
	if path := os.Getenv("XHTTP_INTEROP_OUTBOUND"); path != "" {
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
