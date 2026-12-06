package nikoconf

import (
	"encoding/json"
	"testing"

	"libcore/nikofmt"
)

// The ICMP port of a naive outbound (the core's option icmp) for a link that says icmp=1: on the phone with the
// setting; on a computer in proxy mode always (no TUN there whose pings it would change, and NikoService's Ping goes
// by it), in VPN mode with the setting. Never for a link without icmp=1, in a profile's test or in an export.
func TestDesktopICMPPort(t *testing.T) {
	const withICMP = "naive+https://niko:examplepass0000000000000@203.0.113.7:443?sni=naive.example.com&icmp=1#naive"
	const without = "naive+https://niko:examplepass0000000000000@203.0.113.7:443?sni=naive.example.com#naive"
	build := func(link, platform, mode string, edit func(in *Input)) any {
		t.Helper()
		bean, err := nikofmt.ParseLink(link, nikofmt.DefaultSettings)
		if err != nil {
			t.Fatal(err)
		}
		in := Input{Profile: 1, Profiles: []Profile{{ID: 1, Group: 1, Order: 1, Bean: bean}},
			Groups: []Group{{ID: 1, FrontProxy: -1, LandingProxy: -1}}, Settings: DefaultSettings(), Platform: platform}
		in.Settings.ServiceMode = mode
		if edit != nil {
			edit(&in)
		}
		result, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Outbounds []map[string]any `json:"outbounds"`
		}
		if err = json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		if len(config.Outbounds) == 0 || config.Outbounds[0]["type"] != "naive" || config.Outbounds[0]["tag"] != tagProxy {
			t.Fatalf("the outbounds: %v", config.Outbounds)
		}
		return config.Outbounds[0]["icmp"]
	}
	setting := func(in *Input) { in.Settings.IcmpThroughNode = true }
	for _, c := range []struct {
		name, link, platform, mode string
		edit                       func(in *Input)
		want                       any
	}{
		{"the phone, the setting off", withICMP, PlatformAndroid, ModeVPN, nil, nil},
		{"the phone, the setting on", withICMP, PlatformAndroid, ModeVPN, setting, true},
		{"the phone in proxy mode", withICMP, PlatformAndroid, ModeProxy, nil, nil},
		{"a computer in proxy mode", withICMP, PlatformLinux, ModeProxy, nil, true},
		{"Windows in proxy mode", withICMP, PlatformWindows, ModeProxy, nil, true},
		{"a computer in VPN mode", withICMP, PlatformLinux, ModeVPN, nil, nil},
		{"a computer in VPN mode, the setting on", withICMP, PlatformLinux, ModeVPN, setting, true},
		{"a link without icmp=1", without, PlatformLinux, ModeProxy, setting, nil},
		{"a profile's test", withICMP, PlatformLinux, ModeProxy, func(in *Input) { in.ForTest = true }, nil},
		{"an export", withICMP, PlatformLinux, ModeProxy, func(in *Input) { in.ForExport = true }, nil},
	} {
		if got := build(c.link, c.platform, c.mode, c.edit); got != c.want {
			t.Errorf("%s: icmp %v, want %v", c.name, got, c.want)
		}
	}
}
