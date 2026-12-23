package nikoservice

import (
	"testing"

	"libcore/nikopb"

	"google.golang.org/grpc/codes"
)

// A daemon without a service says so, connects in proxy mode, and refuses VPN mode, asked or the settings', before the
// running core is touched.
func TestPrivateDaemonHasNoVPN(t *testing.T) {
	s, f, client := connectedServer(t, t.TempDir())
	s.private = true
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#A"}})
	id := lastOf(t, stream, err).Ids[0]
	if info, err := client.GetInfo(alice, &nikopb.GetInfoRequest{}); err != nil || !info.Private {
		t.Fatalf("%v %v", info, err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id}); err != nil {
		t.Fatal(err)
	}
	runs := f.runs()
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id, Mode: nikopb.ConnectRequest_VPN.Enum()}); code(err) != codes.FailedPrecondition || f.runs() != runs {
		t.Fatalf("VPN asked: %v", err)
	}
	if _, err = client.UpdateSettings(alice, &nikopb.SettingsUpdate{
		Settings: &nikopb.Settings{ServiceMode: "vpn"}, Fields: []string{"service_mode"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id}); code(err) != codes.FailedPrecondition || f.runs() != runs {
		t.Fatalf("VPN of the settings: %v", err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id, Mode: nikopb.ConnectRequest_PROXY.Enum()}); err != nil {
		t.Fatal(err)
	}
}
