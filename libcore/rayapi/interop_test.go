package rayapi

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sagernet/sing-box/protocol/knock"
	"libcore/probe"
	"libcore/rayprobe"
	"libcore/raysub"
)

// TestRaycontrolInterop registers through a real rayd (arngory/raycontrol), run by
// .github/workflows/raycontrol-interop.yml: RAYCONTROL_INVITE_FILE holds an admin
// invite from `rayctl device invite USER NAME -role admin -o FILE`.
func TestRaycontrolInterop(t *testing.T) {
	path := os.Getenv("RAYCONTROL_INVITE_FILE")
	if path == "" {
		t.Skip("RAYCONTROL_INVITE_FILE not set (raycontrol-interop.yml sets it)")
	}
	invite := readInvite(t, path)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// the client key made before the first try and kept, as the app does per invite (RayApi.pendingIdentity)
	kept, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	invite.Identity = &kept
	registered, err := Register(ctx, invite, nil)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !strings.HasPrefix(registered.Bundle, "rcdev1:") || registered.Role != "admin" {
		t.Fatalf("Register answered %q, role %q", registered.Bundle[:min(len(registered.Bundle), 12)], registered.Role)
	}
	if registered.Identity != kept {
		t.Fatal("Register did not use the client key it was given")
	}
	t.Logf("registered device %s as %s", registered.DeviceID, registered.Role)
	// the answer lost, or the package not kept: the same invite with the same key again gets the same device
	// (api-v1 §4.1, raycontrol v0.24.0), as often as it asks within the node's 15 minutes
	retry := os.Getenv("RAYCONTROL_REGISTER_RETRY") != ""
	if retry {
		for try := 2; try <= 3; try++ {
			again, err := Register(ctx, invite, nil)
			if err != nil {
				t.Fatalf("Register, try %d with the same key: %v", try, err)
			}
			if again.DeviceID != registered.DeviceID || again.Role != registered.Role ||
				parseBundle(t, again.Bundle).DeviceKey != parseBundle(t, registered.Bundle).DeviceKey {
				t.Fatalf("Register, try %d: device %s as %s, want the first one (%s as %s) with its SPA key",
					try, again.DeviceID, again.Role, registered.DeviceID, registered.Role)
			}
		}
		t.Logf("Register again with the same key: the same device %s, twice", registered.DeviceID)
	}

	// the device's own package: its SPA key and the api endpoint
	bundle, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(registered.Bundle, "rcdev1:"))
	if err != nil {
		t.Fatal(err)
	}
	var device struct {
		Host      string `json:"host"`
		DeviceKey string `json:"device_key"`
		API       struct {
			Port int    `json:"port"`
			Pin  string `json:"pin"`
		} `json:"api"`
		Sub struct {
			Port int    `json:"port"`
			Pin  string `json:"pin"`
		} `json:"sub"`
	}
	if err = json.Unmarshal(bundle, &device); err != nil || device.API.Port == 0 {
		t.Fatalf("package without api: %v", err)
	}
	endpoint := Endpoint{Host: device.Host, Port: device.API.Port, Pin: device.API.Pin, Identity: registered.Identity, SPA: invite.SPA}
	endpoint.SPA.DeviceKey = device.DeviceKey

	self, err := Call(ctx, endpoint, DeviceService+"GetSelf", nil)
	if err != nil {
		t.Fatalf("GetSelf: %v", err)
	}
	if !strings.Contains(string(self), `"admin"`) {
		t.Fatalf("GetSelf: %s", self)
	}
	status, err := Call(ctx, endpoint, NodeService+"GetStatus", nil)
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	t.Logf("GetStatus: %s", status)
	users, err := Call(ctx, endpoint, NodeService+"ListUsers", nil)
	if err != nil || !strings.Contains(string(users), `"interop"`) {
		t.Fatalf("ListUsers: %s, %v", users, err)
	}
	// what the admin mode sends: int64 as strings, lower camel case
	invited, err := Call(ctx, endpoint, NodeService+"CreateInvite",
		[]byte(`{"user":"interop","name":"second","role":"user","ttlSeconds":"3600"}`))
	if err != nil || !strings.Contains(string(invited), `"inviteCode":"rcinv1:`) {
		t.Fatalf("CreateInvite: %s, %v", invited, err)
	}

	// the channel probe (probe-v1) on the subscription endpoint, directly: down with the server's Probe-Result,
	// up with the server's count, the UDP echo with its session count, link
	if device.Sub.Port == 0 {
		t.Fatal("package without sub")
	}
	deviceKey, err := hex.DecodeString(device.DeviceKey)
	if err != nil {
		t.Fatal(err)
	}
	serverName := device.Host
	if net.ParseIP(serverName) != nil {
		serverName = ""
	}
	pc := rayprobe.NewClient(&rayprobe.Endpoint{
		Address: net.JoinHostPort(device.Host, strconv.Itoa(device.Sub.Port)), Pin: device.Sub.Pin, ServerName: serverName,
		DeviceID: registered.DeviceID, DeviceKey: deviceKey, Dial: (&net.Dialer{}).DialContext,
	})
	defer pc.Close()
	down := pc.Down(ctx, 1<<20, probe.Options{WindowMs: 20000})
	if !down.OK || down.Bytes != 1<<20 || down.Server["bytes"] != int64(1<<20) {
		t.Fatalf("probe down: %+v", down)
	}
	t.Logf("probe down: %d kbit/s, server %v", down.Kbps, down.Server)
	up := pc.Up(ctx, 512<<10, 20*time.Second)
	if !up.OK || up.Bytes != 512<<10 {
		t.Fatalf("probe up: %+v", up)
	}
	t.Logf("probe up: %d kbit/s (server), tcp %v", up.Kbps, up.TCP)
	echo := pc.Echo(ctx, 20, 1200, 20*time.Millisecond)
	if !echo.OK || !echo.Counted || echo.LostUp != 0 {
		t.Fatalf("probe echo: %+v", echo)
	}
	t.Logf("probe echo: %s", echo)
	// the path's MTU by echo sizes (loopback carries them all)
	largest, steps := pc.PathMTU(ctx, []int{1452, 1200, 576}, 3, 10*time.Second)
	if largest != 1452 || len(steps) != 3 || steps[2].Received == 0 {
		t.Fatalf("probe path MTU: %d %+v", largest, steps)
	}
	t.Logf("probe path MTU: %d %+v", largest, steps)
	// link is the server's view of the device's address; from the node's own address (here loopback, as through a
	// tunnel) the answer is 409 (probe-v1.md §4.1)
	link, err := pc.Link(ctx)
	if ip := net.ParseIP(device.Host); ip != nil && ip.IsLoopback() {
		if status, ok := err.(*rayprobe.StatusError); !ok || status.Status != 409 {
			t.Fatalf("probe link from loopback: %s, %v, want 409", link, err)
		}
		t.Logf("probe link from loopback: 409, as through a tunnel")
	} else if err != nil {
		t.Fatalf("probe link: %v", err)
	} else {
		t.Logf("probe link: %s", link)
	}

	// the anonymous summary (probe-v1.md §6.1): about the network it comes from, so from loopback (as through a
	// tunnel) 409; from the runner's own address 404 while the node takes none, 204, then 429 for the day
	svc, own := checkReport(ctx, t, endpoint, pc, net.ParseIP(device.Host).IsLoopback(), &rayprobe.Endpoint{
		Address: net.JoinHostPort(device.Host, strconv.Itoa(device.Sub.Port)), Pin: device.Sub.Pin, ServerName: serverName,
		DeviceID: registered.DeviceID, DeviceKey: deviceKey, Dial: (&net.Dialer{}).DialContext,
	}, device.Sub.Port)
	// with a test AS database on the node (RAYCONTROL_HINTS, raycontrol v0.5.1): k = 10 reports give the hint
	if os.Getenv("RAYCONTROL_HINTS") != "" {
		checkHints(ctx, t, endpoint, registered, svc, own)
	}
	if _, err = Call(ctx, endpoint, NodeService+"SetSummary", []byte(`{"enabled":"off"}`)); err != nil {
		t.Fatalf("SetSummary off: %v", err)
	}

	// the invite is spent: a second Register with another key is refused
	again := invite
	again.Identity = nil
	if _, err = Register(ctx, again, nil); !isCode(err, "not_found") {
		t.Fatalf("second Register: %v, want not_found", err)
	}
	if name := os.Getenv("RAYCONTROL_ROTATE_SERVICE"); name != "" {
		checkRotateInGrace(ctx, t, endpoint, name)
	}
	// raycontrol v0.27.0: what the admin mode reads of a revocation, RenewUser, the ports, the last ssh service
	if os.Getenv("RAYCONTROL_V027") != "" {
		checkV027(ctx, t, endpoint)
	}
	// raycontrol v0.28.0: the relays' updates in GetUpdateStatus, as the admin mode reads them
	if relay := os.Getenv("RAYCONTROL_RELAY_UPDATE"); relay != "" {
		checkRelayUpdates(ctx, t, endpoint, relay)
	}

	// a new client key; the old one stops working at once
	next, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if err = RotateCertificate(ctx, endpoint, next); err != nil {
		t.Fatalf("RotateCertificate: %v", err)
	}
	if _, err = Call(ctx, endpoint, DeviceService+"GetSelf", nil); !isCode(err, "unauthenticated") && !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("old key after rotation: %v", err)
	}
	endpoint.Identity = next
	if _, err = Call(ctx, endpoint, DeviceService+"GetSelf", nil); err != nil {
		t.Fatalf("new key: %v", err)
	}
	// the key of the first try is no longer the device's: the invite is used for it too
	if retry {
		if _, err = Register(ctx, invite, nil); !isCode(err, "not_found") {
			t.Fatalf("Register with the key before RotateCertificate: %v, want not_found", err)
		}
	}
}

// checkV027 is the admin API of raycontrol v0.27.0 as the admin mode calls it (api-v1 §5a, node.proto):
//   - RevokeDevice says what it did: an unused invite withdrawn (invite), a device revoked before (already), or whose
//     device it was and how many of the user's credentials are new;
//   - RenewUser gives a user new credentials and says how many; an unknown user is not_found;
//   - GetPorts lists the node's ports, the knock's, the subscription's and the API's among them;
//   - GetUpdateStatus may carry latestPatch;
//   - the last enabled ssh service is neither disabled nor deleted without force (failed_precondition), and is with it.
func checkV027(ctx context.Context, t *testing.T, admin Endpoint) {
	t.Helper()
	type revocation struct {
		Invite      bool   `json:"invite"`
		Already     bool   `json:"already"`
		User        string `json:"user"`
		Device      string `json:"device"`
		Credentials int    `json:"credentials"`
	}
	revoke := func(id string) revocation {
		t.Helper()
		raw, err := Call(ctx, admin, NodeService+"RevokeDevice", []byte(`{"id":"`+id+`"}`))
		if err != nil {
			t.Fatalf("RevokeDevice %s: %v", id, err)
		}
		var r revocation
		if err = json.Unmarshal(raw, &r); err != nil {
			t.Fatalf("RevokeDevice %s: %s: %v", id, raw, err)
		}
		return r
	}
	raw, err := Call(ctx, admin, NodeService+"CreateInvite",
		[]byte(`{"user":"interop","name":"unused","role":"user","ttlSeconds":"3600"}`))
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	var created struct {
		Invite struct {
			ID string `json:"id"`
		} `json:"invite"`
	}
	if err = json.Unmarshal(raw, &created); err != nil || created.Invite.ID == "" {
		t.Fatalf("CreateInvite: no invite id in %s (%v)", raw, err)
	}
	if r := revoke(created.Invite.ID); !r.Invite || r.Already || r.User != "" || r.Credentials != 0 {
		t.Fatalf("RevokeDevice of an unused invite: %+v, want the invite withdrawn and nothing else", r)
	}
	device, _ := newDevice(ctx, t, admin, "interop", "revoked")
	r := revoke(device.DeviceID)
	if r.Invite || r.Already || r.User != "interop" || r.Device != "revoked" || r.Credentials < 1 {
		t.Fatalf("RevokeDevice of a device: %+v, want interop/revoked with its user's credentials new", r)
	}
	t.Logf("RevokeDevice: %s/%s, %d credentials new", r.User, r.Device, r.Credentials)
	if again := revoke(device.DeviceID); !again.Already {
		t.Fatalf("RevokeDevice again: %+v, want already", again)
	}

	raw, err = Call(ctx, admin, NodeService+"RenewUser", []byte(`{"name":"interop"}`))
	var renewed struct {
		Name        string `json:"name"`
		Credentials int    `json:"credentials"`
	}
	if err != nil || json.Unmarshal(raw, &renewed) != nil || renewed.Name != "interop" || renewed.Credentials < 1 {
		t.Fatalf("RenewUser: %s, %v", raw, err)
	}
	if _, err = Call(ctx, admin, NodeService+"RenewUser", []byte(`{"name":"nobody"}`)); !isCode(err, "not_found") {
		t.Fatalf("RenewUser of an unknown user: %v, want not_found", err)
	}
	t.Logf("RenewUser: %d credentials new", renewed.Credentials)

	raw, err = Call(ctx, admin, NodeService+"GetPorts", nil)
	if err != nil {
		t.Fatalf("GetPorts: %v", err)
	}
	var ports struct {
		Ports []struct {
			Name   string   `json:"name"`
			Protos []string `json:"protos"`
			From   int      `json:"from"`
			To     int      `json:"to"`
			Source string   `json:"source"`
			Access string   `json:"access"`
		} `json:"ports"`
	}
	if err = json.Unmarshal(raw, &ports); err != nil {
		t.Fatalf("GetPorts: %s: %v", raw, err)
	}
	named := map[string]bool{}
	for _, p := range ports.Ports {
		if len(p.Protos) == 0 || p.From == 0 || p.Access == "" {
			t.Fatalf("GetPorts: a port without its protocols, number or access: %+v", p)
		}
		named[p.Name] = true
	}
	for _, name := range []string{"spa", "sub", "api"} {
		if !named[name] {
			t.Fatalf("GetPorts: no %q among %s", name, raw)
		}
	}
	t.Logf("GetPorts: %d ports", len(ports.Ports))
	raw, err = Call(ctx, admin, NodeService+"GetUpdateStatus", nil)
	var update struct {
		LatestPatch string `json:"latestPatch"`
	}
	if err != nil || json.Unmarshal(raw, &update) != nil {
		t.Fatalf("GetUpdateStatus: %s, %v", raw, err)
	}
	t.Logf("GetUpdateStatus: latestPatch %q", update.LatestPatch)

	// the node's only ssh service: out only with force
	if _, err = Call(ctx, admin, NodeService+"CreateService", []byte(`{"kind":"ssh","name":"ssh"}`)); err != nil {
		t.Fatalf("CreateService ssh: %v", err)
	}
	lastRefused := func(what string, err error) {
		t.Helper()
		if !isCode(err, "failed_precondition") || !strings.Contains(err.Error(), "last enabled ssh service") {
			t.Fatalf("%s of the last ssh service without force: %v, want failed_precondition naming it", what, err)
		}
	}
	_, err = Call(ctx, admin, NodeService+"SetServiceEnabled", []byte(`{"name":"ssh","enabled":false}`))
	lastRefused("SetServiceEnabled", err)
	if _, err = Call(ctx, admin, NodeService+"SetServiceEnabled", []byte(`{"name":"ssh","enabled":false,"force":true}`)); err != nil {
		t.Fatalf("SetServiceEnabled with force: %v", err)
	}
	if _, err = Call(ctx, admin, NodeService+"SetServiceEnabled", []byte(`{"name":"ssh","enabled":true}`)); err != nil {
		t.Fatalf("SetServiceEnabled ssh on again: %v", err)
	}
	_, err = Call(ctx, admin, NodeService+"DeleteService", []byte(`{"name":"ssh"}`))
	lastRefused("DeleteService", err)
	if _, err = Call(ctx, admin, NodeService+"DeleteService", []byte(`{"name":"ssh","force":true}`)); err != nil {
		t.Fatalf("DeleteService with force: %v", err)
	}
	t.Log("the last ssh service: disabled and deleted with force only")
}

// checkRelayUpdates reads GetUpdateStatus's relays (relay-update-remote-v1 §8) with the admin mode's names: the relay
// the workflow added and never connected is there, unknown, not heard, no version, no target; the node offers it
// nothing, having had no update by request.
func checkRelayUpdates(ctx context.Context, t *testing.T, admin Endpoint, name string) {
	t.Helper()
	raw, err := Call(ctx, admin, NodeService+"GetUpdateStatus", nil)
	if err != nil {
		t.Fatalf("GetUpdateStatus: %v", err)
	}
	var update struct {
		Relays []struct {
			Name      string `json:"name"`
			Version   string `json:"version"`
			State     string `json:"state"`
			Target    string `json:"target"`
			UpdateID  string `json:"updateId"`
			Reason    string `json:"reason"`
			Error     string `json:"error"`
			ChangedAt string `json:"changedAt"`
			SeenAt    string `json:"seenAt"`
			Remote    bool   `json:"remote"`
		} `json:"relays"`
	}
	if err = json.Unmarshal(raw, &update); err != nil {
		t.Fatalf("GetUpdateStatus: %s: %v", raw, err)
	}
	for _, r := range update.Relays {
		if r.Name != name {
			continue
		}
		if r.State != "unknown" || r.Version != "" || r.Target != "" || r.SeenAt != "" || r.Remote {
			t.Fatalf("a relay never connected: %+v, want unknown with nothing heard", r)
		}
		t.Logf("GetUpdateStatus: relay %s %s", r.Name, r.State)
		return
	}
	t.Fatalf("GetUpdateStatus: no relay %s among %s", name, raw)
}

// graceUntil is the time in the node's refusal of a switch with a grace, as the app's RayApi.graceUntil reads it.
var graceUntil = regexp.MustCompile(`still accepted until (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z)`)

// checkRotateInGrace rotates the key of a dnstt or masterdns service as the admin mode does (raycontrol v0.24.0): the
// first switch leaves the previous key its grace; a second one with a grace is failed_precondition with that time in
// its message and changes nothing; with force it switches.
func checkRotateInGrace(ctx context.Context, t *testing.T, admin Endpoint, name string) {
	t.Helper()
	rotate := func(body string) (int64, error) {
		raw, err := Call(ctx, admin, NodeService+"RotateService", []byte(body))
		if err != nil {
			return 0, err
		}
		var answer struct {
			PrevUntil string `json:"prevUntil"`
		}
		if err = json.Unmarshal(raw, &answer); err != nil {
			t.Fatalf("RotateService: %s: %v", raw, err)
		}
		until, _ := strconv.ParseInt(answer.PrevUntil, 10, 64)
		return until, nil
	}
	// what the admin mode sends: no force unless asked
	until, err := rotate(`{"name":"` + name + `","now":false}`)
	if err != nil || until <= time.Now().Unix() {
		t.Fatalf("RotateService %s: previous key until %d, %v", name, until, err)
	}
	_, err = rotate(`{"name":"` + name + `","now":false}`)
	var refused *Error
	if !errors.As(err, &refused) || refused.Code != "failed_precondition" {
		t.Fatalf("RotateService %s again in the grace: %v, want failed_precondition", name, err)
	}
	m := graceUntil.FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("RotateService %s again: no time the app reads in %q", name, err)
	}
	if at, perr := time.Parse(time.RFC3339, m[1]); perr != nil || at.Unix() != until {
		t.Fatalf("RotateService %s again: %q in the message, the first answer said %d", name, m[1], until)
	}
	forced, err := rotate(`{"name":"` + name + `","now":false,"force":true}`)
	if err != nil || forced < until {
		t.Fatalf("RotateService %s with force: previous key until %d, %v", name, forced, err)
	}
	t.Logf("RotateService %s: a grace until %s, a second switch refused with that time, switched with force", name, m[1])
}

// checkReport sends a summary for the user's hy2-obfs service, the admin turning the node's summaries on in between.
// A service with a profile in the subscription: the node gives hints only for those (internal/sub, R4-21); hy2-obfs
// needs no domain (its certificate is its own).
// It returns the service reported on and the runner's own address, the summaries left on.
func checkReport(ctx context.Context, t *testing.T, admin Endpoint, nodeClient *rayprobe.Client, nodeLoopback bool, e *rayprobe.Endpoint, port int) (int64, string) {
	t.Helper()
	services, err := Call(ctx, admin, NodeService+"ListServices", []byte(`{}`))
	if err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	var listed struct {
		Services []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"services"`
	}
	if err = json.Unmarshal(services, &listed); err != nil {
		t.Fatalf("ListServices: %s: %v", services, err)
	}
	svc := int64(0)
	for _, s := range listed.Services {
		if s.Name == "hy2-obfs" {
			svc = s.ID
		}
	}
	if svc == 0 {
		t.Fatalf("no hy2-obfs service in %s", services)
	}
	// the node takes observations of the user's own services only
	if _, err = Call(ctx, admin, NodeService+"SetUserServices", []byte(`{"name":"interop","services":["api","hy2-obfs"]}`)); err != nil {
		t.Fatalf("SetUserServices: %v", err)
	}
	// udp_mtu: an optional field the node lists in probe.report (raycontrol v0.8), checked with the hint
	report := []byte(`{"v":1,"net":"wifi","udp_mtu":"1350-1472","obs":[{"svc":` + strconv.FormatInt(svc, 10) + `,"result":"works","udp":"0-1","mbps":"5-20"}]}`)
	status := func(err error) int {
		if s, ok := err.(*rayprobe.StatusError); ok {
			return s.Status
		}
		if err != nil {
			t.Fatalf("report: %v", err)
		}
		return 204
	}
	// to the node's address on loopback the request comes from loopback too, as through a tunnel
	if nodeLoopback {
		if got := status(nodeClient.Report(ctx, report)); got != 409 {
			t.Fatalf("report from loopback: %d, want 409", got)
		}
	}
	// the runner's own address: not loopback, a private one (the node counts it under AS 0)
	var own string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() {
			own = ip.IP.String()
			break
		}
	}
	if own == "" {
		t.Fatal("no address of the runner besides loopback")
	}
	direct := *e
	direct.Address = net.JoinHostPort(own, strconv.Itoa(port))
	direct.ServerName = ""
	c := rayprobe.NewClient(&direct)
	defer c.Close()
	if got := status(c.Report(ctx, report)); got != 404 {
		t.Fatalf("report while the node takes none: %d, want 404", got)
	}
	if _, err = Call(ctx, admin, NodeService+"SetSummary", []byte(`{"enabled":"on"}`)); err != nil {
		t.Fatalf("SetSummary on: %v", err)
	}
	if got := status(c.Report(ctx, report)); got != 204 {
		t.Fatalf("report: %d, want 204", got)
	}
	err = c.Report(ctx, report)
	if s, ok := err.(*rayprobe.StatusError); !ok || s.Status != 429 || s.RetryAfter <= 0 {
		t.Fatalf("second report of the day: %v, want 429 with Retry-After", err)
	}
	// a service the user does not have: 400, and the day's report stays the one taken
	bad := []byte(`{"v":1,"net":"wifi","obs":[{"svc":` + strconv.FormatInt(svc+1000, 10) + `,"result":"fails"}]}`)
	if got := status(c.Report(ctx, bad)); got != 400 {
		t.Fatalf("report of another service: %d, want 400", got)
	}
	summary, err := Call(ctx, admin, NodeService+"GetSummary", []byte(`{}`))
	if err != nil || !strings.Contains(string(summary), `"otherReports":"1"`) {
		t.Fatalf("GetSummary: %s, %v", summary, err)
	}
	t.Logf("report from %s: 404 while off, 204, 429 (Retry-After), 400 for another service; GetSummary %s", own, summary)
	return svc, own
}

// bundle is what a test needs of an rcdev1 package.
type bundle struct {
	Host      string             `json:"host"`
	DeviceKey string             `json:"device_key"`
	SPA       knock.SPAv2Options `json:"spa"`
	Sub       struct {
		Port int    `json:"port"`
		Pin  string `json:"pin"`
	} `json:"sub"`
	NodeKeys struct {
		Ed25519 string `json:"ed25519"`
		MLDSA65 string `json:"mldsa65"`
	} `json:"node_keys"`
}

func parseBundle(t *testing.T, code string) bundle {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(code, "rcdev1:"))
	if err != nil {
		t.Fatal(err)
	}
	var b bundle
	if err = json.Unmarshal(raw, &b); err != nil || b.Sub.Port == 0 {
		t.Fatalf("package: %v", err)
	}
	b.SPA.DeviceKey = b.DeviceKey
	return b
}

// newDevice invites a device of the user and registers it.
func newDevice(ctx context.Context, t *testing.T, admin Endpoint, user, name string) (*Registered, bundle) {
	t.Helper()
	raw, err := Call(ctx, admin, NodeService+"CreateInvite",
		[]byte(`{"user":"`+user+`","name":"`+name+`","role":"user","ttlSeconds":"3600"}`))
	if err != nil {
		t.Fatalf("CreateInvite %s: %v", name, err)
	}
	var created struct {
		InviteCode string `json:"inviteCode"`
	}
	if err = json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}
	body, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(created.InviteCode, "rcinv1:"))
	if err != nil {
		t.Fatal(err)
	}
	var invite Invite
	var key struct {
		DeviceKey string `json:"device_key"`
	}
	if err = json.Unmarshal(body, &invite); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(body, &key); err != nil {
		t.Fatal(err)
	}
	invite.SPA.DeviceKey = key.DeviceKey
	registered, err := Register(ctx, invite, nil)
	if err != nil {
		t.Fatalf("Register %s: %v", name, err)
	}
	return registered, parseBundle(t, registered.Bundle)
}

// checkHints: nine more users report from the runner's address, which the node's test AS database puts in an AS, a
// device each; with the first device's report (the user interop's) that is k = 10, and the subscription asked from
// that address carries the hint (probe-v1.md §6.2). Asked from the node's own address it carries none. A user has one
// report a network a day, from whichever device (raycontrol v0.37.3, probe-v1.md §6.1): a second device of interop
// is refused with 429.
func checkHints(ctx context.Context, t *testing.T, admin Endpoint, first *Registered, svc int64, own string) {
	t.Helper()
	report := []byte(`{"v":1,"net":"cellular","udp_mtu":"1350-1472","obs":[{"svc":` + strconv.FormatInt(svc, 10) + `,"result":"works","udp":"none","mbps":"1-5"}]}`)
	send := func(user, name string) error {
		registered, b := newDevice(ctx, t, admin, user, name)
		key, err := hex.DecodeString(b.DeviceKey)
		if err != nil {
			t.Fatal(err)
		}
		c := rayprobe.NewClient(&rayprobe.Endpoint{
			Address: net.JoinHostPort(own, strconv.Itoa(b.Sub.Port)), Pin: b.Sub.Pin,
			DeviceID: registered.DeviceID, DeviceKey: key, Dial: (&net.Dialer{}).DialContext,
		})
		defer c.Close()
		return c.Report(ctx, report)
	}
	if err := send("interop", "hint-again"); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("a second device of the same user reported from the same network the same day: %v, want HTTP 429", err)
	}
	// the users of the hint have the services of interop, whose service the report names
	var listed struct {
		Users []struct {
			Name     string   `json:"name"`
			Services []string `json:"services"`
		} `json:"users"`
	}
	raw, err := Call(ctx, admin, NodeService+"ListUsers", nil)
	if err == nil {
		err = json.Unmarshal(raw, &listed)
	}
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	var services []string
	for _, u := range listed.Users {
		if u.Name == "interop" {
			services = u.Services
		}
	}
	servicesJSON, _ := json.Marshal(services)
	for i := 2; i <= 10; i++ {
		user := "hint-" + strconv.Itoa(i)
		if _, err = Call(ctx, admin, NodeService+"CreateUser", []byte(`{"name":"`+user+`","expiresAt":"0","trafficLimitBytes":"0","note":"","services":`+string(servicesJSON)+`}`)); err != nil {
			t.Fatalf("CreateUser %s: %v", user, err)
		}
		t.Cleanup(func() { Call(context.Background(), admin, NodeService+"DeleteUser", []byte(`{"name":"`+user+`"}`)) })
		if err = send(user, user); err != nil {
			t.Fatalf("report of user %s: %v", user, err)
		}
	}
	b := parseBundle(t, first.Bundle)
	request := raysub.Request{
		Host: own, Port: b.Sub.Port, Pin: b.Sub.Pin, DeviceID: first.DeviceID, NodeID: b.SPA.NodeID,
		Ed25519: b.NodeKeys.Ed25519, MLDSA65: b.NodeKeys.MLDSA65, SPA: b.SPA,
	}
	result, err := raysub.Fetch(ctx, request)
	if err != nil {
		t.Fatalf("subscription from %s: %v", own, err)
	}
	h := result.Payload.Hints
	// nine of the ten said UDP does not pass: over the 60 % majority; all ten carried the same UDP MTU bucket
	if h == nil || h.Devices < 10 || !slices.Contains(h.Order, uint16(svc)) || !h.UDPBlocked || h.UDPMTU != "1350-1472" {
		t.Fatalf("subscription from %s: hints %+v, want order with %d, udp_blocked and udp_mtu over 10 reports", own, h, svc)
	}
	// the node lists the optional field the client may send
	if p := result.Payload.Probe; p == nil || !slices.Contains(p.Report, "udp_mtu") {
		t.Fatalf("subscription's probe without report [udp_mtu]: %+v", p)
	}
	t.Logf("hints from %s after 10 reports: %+v", own, *h)
	// from the node's own address (as through a tunnel): no hint
	request.Host = b.Host
	if result, err = raysub.Fetch(ctx, request); err != nil {
		t.Fatalf("subscription from %s: %v", b.Host, err)
	}
	if net.ParseIP(b.Host).IsLoopback() && result.Payload.Hints != nil {
		t.Fatalf("subscription from the node's own address carries hints: %+v", *result.Payload.Hints)
	}
}

// readInvite reads an invite file of rayctl device invite -o: rcinv1, or the short RCINV2: (api-v1 §3a), read into the
// same fields as the app's Rcinv2 reads it.
func readInvite(t *testing.T, path string) Invite {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	code := strings.TrimSpace(string(raw))
	var body []byte
	if rest, ok := strings.CutPrefix(code, "RCINV2:"); ok {
		if body, err = rcinv2JSON(rest); err != nil {
			t.Fatalf("rcinv2 invite: %v", err)
		}
	} else if body, err = base64.RawURLEncoding.DecodeString(strings.TrimPrefix(code, "rcinv1:")); err != nil {
		t.Fatalf("invite: %v", err)
	}
	var invite Invite
	var fields struct {
		DeviceKey string `json:"device_key"`
		Expires   int64  `json:"expires"`
	}
	if err = json.Unmarshal(body, &invite); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	// rcinv1 keeps the key next to spa, as rcdev1 does (spa-v2.md §8)
	invite.SPA.DeviceKey = fields.DeviceKey
	if invite.API.Port == 0 || invite.API.Pin == "" || fields.Expires < time.Now().Unix() {
		t.Fatalf("invite without api or expired: %+v", invite.API)
	}
	return invite
}

// rcinv2JSON is the rcinv1 body of a short invite (api-v1 §3a), field by field as the app's Rcinv2 reads it: version
// 2, flags (bit 0 PIN, bits 1-2 the host's kind), the host, the SPA parameters, the device, the API service and port,
// the API's pin, the expiry.
func rcinv2JSON(encoded string) ([]byte, error) {
	b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(encoded))
	if err != nil {
		return nil, err
	}
	take := func(n int) ([]byte, error) {
		if len(b) < n {
			return nil, errors.New("cut short")
		}
		v := b[:n]
		b = b[n:]
		return v, nil
	}
	head, err := take(2)
	if err != nil || head[0] != 2 || head[1]&^0x07 != 0 {
		return nil, fmt.Errorf("version or flags % x", head)
	}
	var host string
	switch (head[1] >> 1) & 0x03 {
	case 0, 1:
		size := 4
		if (head[1]>>1)&0x03 == 1 {
			size = 16
		}
		addr, err := take(size)
		if err != nil {
			return nil, err
		}
		host = net.IP(addr).String()
	case 2:
		n, err := take(1)
		if err != nil {
			return nil, err
		}
		name, err := take(int(n[0]))
		if err != nil {
			return nil, err
		}
		host = string(name)
	default:
		return nil, errors.New("unknown kind of host")
	}
	var fixed struct {
		NodeID                              [16]byte
		Epoch, Slot                         uint32
		PortKey                             [32]byte
		PortBase, PortRange, LenMin, LenMax uint16
		DeviceID                            [8]byte
		DeviceKey                           [32]byte
		ServiceID, APIPort                  uint16
		APIPin                              [32]byte
		Expires                             uint32
	}
	if err = binary.Read(bytes.NewReader(b), binary.BigEndian, &fixed); err != nil {
		return nil, err
	}
	if len(b) != binary.Size(fixed) {
		return nil, fmt.Errorf("%d bytes past its end", len(b)-binary.Size(fixed))
	}
	invite := map[string]any{
		"v": 1, "host": host,
		"spa": map[string]any{
			"node_id": hex.EncodeToString(fixed.NodeID[:]), "epoch_len_s": fixed.Epoch, "slot_len_s": fixed.Slot,
			"port_key": hex.EncodeToString(fixed.PortKey[:]), "port_base": fixed.PortBase, "port_range": fixed.PortRange,
			"len_min": fixed.LenMin, "len_max": fixed.LenMax,
		},
		"device_id": hex.EncodeToString(fixed.DeviceID[:]), "device_key": hex.EncodeToString(fixed.DeviceKey[:]),
		"services": []map[string]any{{"id": fixed.ServiceID, "kind": "api", "name": "api"}},
		"api":      map[string]any{"port": fixed.APIPort, "pin": base64.RawURLEncoding.EncodeToString(fixed.APIPin[:])},
		"expires":  fixed.Expires,
	}
	if head[1]&0x01 != 0 {
		invite["pin"] = true
	}
	return json.Marshal(invite)
}

// pinOf is the PIN and its tries in rayctl device invite -pin's output ("PIN 123 456: ... 5 wrong tries withdraw it").
func pinOf(t *testing.T, path string) (string, int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`PIN (\d{3}) (\d{3}):.*?(\d+) wrong tries`).FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatalf("no PIN in %s: %s", path, raw)
	}
	tries, _ := strconv.Atoi(m[3])
	return m[1] + m[2], tries
}

// TestRaycontrolInteropPin registers by invites with a PIN (api-v1 §4) through a real rayd, run by
// .github/workflows/raycontrol-interop.yml: RAYCONTROL_PIN_DIR holds invites of rayctl device invite -pin -o (rcinv1,
// pin.invite; rcinv2, v2.invite; one to withdraw, gone.invite) and rayctl's output with each PIN (*.out).
func TestRaycontrolInteropPin(t *testing.T) {
	dir := os.Getenv("RAYCONTROL_PIN_DIR")
	if dir == "" {
		t.Skip("RAYCONTROL_PIN_DIR not set (raycontrol-interop.yml sets it)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	register := func(invite Invite, pin string) (*Registered, *Error) {
		invite.PinCode = pin
		registered, err := Register(ctx, invite, nil)
		if err == nil {
			return registered, nil
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("Register: %v", err)
		}
		return nil, apiErr
	}
	wrong := func(pin string) string {
		return pin[:5] + string('0'+(pin[5]-'0'+1)%10)
	}

	// rcinv1 with a PIN: none (no try lost), a wrong one (a try lost), the right one
	invite := readInvite(t, dir+"/pin.invite")
	pin, tries := pinOf(t, dir+"/pin.out")
	if _, e := register(invite, ""); e == nil || e.Code != "permission_denied" {
		t.Fatalf("no PIN: %+v", e)
	}
	if _, e := register(invite, wrong(pin)); e == nil || e.Code != "permission_denied" || e.PinLeft == nil || *e.PinLeft != tries-1 {
		t.Fatalf("a wrong PIN: %+v (want %d tries left)", e, tries-1)
	}
	kept, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	invite.Identity = &kept
	registered, e := register(invite, pin)
	if e != nil || !strings.HasPrefix(registered.Bundle, "rcdev1:") {
		t.Fatalf("the right PIN: %+v", e)
	}
	t.Logf("rcinv1 with a PIN: registered %s after a wrong try (%d of %d left)", registered.DeviceID, tries-1, tries)
	// again with the same key (api-v1 §4.1): the PIN is asked again; a wrong or missing one is not_found and takes no
	// try, the right one gets the same device
	if os.Getenv("RAYCONTROL_REGISTER_RETRY") != "" {
		for _, bad := range []string{wrong(pin), ""} {
			if _, e = register(invite, bad); e == nil || e.Code != "not_found" || e.PinLeft != nil {
				t.Fatalf("Register again with PIN %q: %+v, want not_found without tries", bad, e)
			}
		}
		again, e := register(invite, pin)
		if e != nil || again.DeviceID != registered.DeviceID {
			t.Fatalf("Register again with the right PIN: %+v, want device %s", e, registered.DeviceID)
		}
		t.Logf("rcinv1 with a PIN, again with the same key: the same device; a wrong PIN refused, no try taken")
	}

	// rcinv2, the short form, with a PIN
	invite = readInvite(t, dir+"/v2.invite")
	pin, _ = pinOf(t, dir+"/v2.out")
	if registered, e = register(invite, pin); e != nil || !strings.HasPrefix(registered.Bundle, "rcdev1:") {
		t.Fatalf("rcinv2: %+v", e)
	}
	t.Logf("rcinv2 with a PIN: registered %s", registered.DeviceID)

	// every try wrong: the last says none is left, and the invite is gone then, the right PIN too
	invite = readInvite(t, dir+"/gone.invite")
	pin, tries = pinOf(t, dir+"/gone.out")
	for left := tries - 1; left >= 0; left-- {
		if _, e = register(invite, wrong(pin)); e == nil || e.PinLeft == nil || *e.PinLeft != left {
			t.Fatalf("wrong try, %d to be left: %+v", left, e)
		}
	}
	if _, e = register(invite, pin); e == nil || e.Code != "not_found" {
		t.Fatalf("a withdrawn invite: %+v", e)
	}
	t.Logf("withdrawn after %d wrong tries", tries)
}
