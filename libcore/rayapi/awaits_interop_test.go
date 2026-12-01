package rayapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"libcore/raysub"
)

// TestRaycontrolAwaitsApply is a service added through the remote API on a node that rayctl apply deployed under
// systemd (raycontrol v0.37.2, api-v1 §5 "the service waits for rayctl apply"), as the admin mode sees it, run by
// raycontrol-interop.yml's job apply: RAYCONTROL_APPLY_INVITE holds an admin invite of a user who has the node's
// hy2-obfs service, RAYCONTROL_APPLY_COMMAND runs rayctl on the node as root (docker exec), RAYCONTROL_APPLY_KIND is
// the kind of the services the test adds (one with a unit of its own).
//
//   - CreateService answers with service.awaitsApply and a warning that names the service; ListServices and GetStatus
//     say the same; the user given the service gets no line of it in the subscription, the others' lines as before;
//   - SetServiceEnabled off and on again: the enable warns again;
//   - rayctl apply on the node installs its unit: awaitsApply goes false once the front carries it (the next render,
//     within a minute of rayd's own; rayd restarted by apply, at once), the warning leaves GetStatus and the line comes
//     to the subscription.
//
// With RAYCONTROL_APPLY_REMOTE (remote-apply-v1), the same applied from here, as the admin mode's Apply button does:
// root's option off (remoteApply "off"), StartApply refused with failed_precondition and what to run on the node;
// rayctl apply remote on there; a second service added, StartApply requested, GetApplyStatus asked until done
// (through rayd's restart), then ListServices until it no longer waits, and its line in the subscription.
func TestRaycontrolAwaitsApply(t *testing.T) {
	path := os.Getenv("RAYCONTROL_APPLY_INVITE")
	if path == "" {
		t.Skip("RAYCONTROL_APPLY_INVITE not set (raycontrol-interop.yml sets it)")
	}
	rayctl := strings.Fields(os.Getenv("RAYCONTROL_APPLY_COMMAND"))
	kind := os.Getenv("RAYCONTROL_APPLY_KIND")
	if len(rayctl) == 0 || kind == "" {
		t.Fatal("RAYCONTROL_APPLY_COMMAND or RAYCONTROL_APPLY_KIND not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	invite := readInvite(t, path)
	kept, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	invite.Identity = &kept
	registered, err := Register(ctx, invite, nil)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	b := parseBundle(t, registered.Bundle)
	var api struct {
		API struct {
			Port int    `json:"port"`
			Pin  string `json:"pin"`
		} `json:"api"`
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(registered.Bundle, "rcdev1:"))
	if err != nil || json.Unmarshal(raw, &api) != nil || api.API.Port == 0 {
		t.Fatalf("package without api: %v", err)
	}
	n := &awaitsNode{
		t: t, admin: Endpoint{Host: b.Host, Port: api.API.Port, Pin: api.API.Pin, Identity: registered.Identity, SPA: b.SPA},
		request: raysub.Request{
			Host: b.Host, Port: b.Sub.Port, Pin: b.Sub.Pin, DeviceID: registered.DeviceID, NodeID: b.SPA.NodeID,
			Ed25519: b.NodeKeys.Ed25519, MLDSA65: b.NodeKeys.MLDSA65, SPA: b.SPA,
		},
	}
	n.user = registeredUser(ctx, t, n.admin)
	if len(n.subscription(ctx)) == 0 {
		t.Fatal("the subscription has no profile before the new service (the user's hy2-obfs)")
	}

	// by hand: rayctl apply on the node, as root there would
	name := "await1"
	svc := n.addWaiting(ctx, kind, name)
	// off and on again, as the admin mode's switch does: the enable warns, the disable does not
	raw, err = Call(ctx, n.admin, NodeService+"SetServiceEnabled", []byte(`{"name":"`+name+`","enabled":false}`))
	if err != nil || strings.Contains(string(raw), "warnings") {
		t.Fatalf("SetServiceEnabled off: %s, %v", raw, err)
	}
	raw, err = Call(ctx, n.admin, NodeService+"SetServiceEnabled", []byte(`{"name":"`+name+`","enabled":true}`))
	if err != nil {
		t.Fatalf("SetServiceEnabled on: %v", err)
	}
	var enabled struct {
		Warnings []string `json:"warnings"`
	}
	if err = json.Unmarshal(raw, &enabled); err != nil || !waitsWarning(enabled.Warnings, name) {
		t.Fatalf("SetServiceEnabled on answered %s: want a warning about %s", raw, name)
	}
	t.Logf("rayctl apply:\n%s", runRayctl(ctx, t, rayctl, "apply"))
	n.applied(ctx, name, svc)

	if os.Getenv("RAYCONTROL_APPLY_REMOTE") == "" {
		return
	}
	// from here: root's option off by default, the admin told what to run on the node
	if on := n.remoteApply(ctx); on != "off" {
		t.Fatalf("ListServices: remoteApply %q before rayctl apply remote on, want off", on)
	}
	if _, err = Call(ctx, n.admin, NodeService+"StartApply", nil); !isCode(err, "failed_precondition") ||
		!strings.Contains(err.Error(), "rayctl apply") {
		t.Fatalf("StartApply with the option off: %v, want failed_precondition saying rayctl apply", err)
	}
	t.Logf("StartApply off: %v", err)
	runRayctl(ctx, t, rayctl, "apply", "remote", "on")
	if on := n.remoteApply(ctx); on != "on" {
		t.Fatalf("ListServices: remoteApply %q after rayctl apply remote on", on)
	}
	name = "await2"
	svc = n.addWaiting(ctx, kind, name)
	id := n.startApply(ctx)
	status := n.applyOutcome(ctx, id)
	if status.State != "done" {
		t.Fatalf("the remote apply %s ended %s: %s (%s)", id, status.State, status.Error, status.Reason)
	}
	t.Logf("the remote apply %s: done by %s, warnings %q", id, status.By, status.Warnings)
	n.applied(ctx, name, svc)
}

// awaitsNode is the node of TestRaycontrolAwaitsApply as its admin and its user's device reach it.
type awaitsNode struct {
	t       *testing.T
	admin   Endpoint
	request raysub.Request
	user    string
}

// addWaiting adds the service through the API and gives it to the user: it waits for rayctl apply, says so in
// CreateService, ListServices and GetStatus, and has no line in the subscription. Its ID (the profiles' svc).
func (n *awaitsNode) addWaiting(ctx context.Context, kind, name string) int64 {
	t := n.t
	t.Helper()
	before := n.subscription(ctx)
	raw, err := Call(ctx, n.admin, NodeService+"CreateService", []byte(`{"kind":"`+kind+`","name":"`+name+`"}`))
	if err != nil {
		t.Fatalf("CreateService %s: %v", name, err)
	}
	var created struct {
		Service  apiService `json:"service"`
		Warnings []string   `json:"warnings"`
	}
	if err = json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("CreateService: %v: %s", err, raw)
	}
	if !created.Service.AwaitsApply || !waitsWarning(created.Warnings, name) {
		t.Fatalf("CreateService answered %s: want service.awaitsApply and a warning about %s", raw, name)
	}
	svc, err := strconv.ParseInt(created.Service.ID.String(), 10, 64)
	if err != nil {
		t.Fatalf("CreateService: id %q", created.Service.ID)
	}
	t.Logf("CreateService: %s", raw)
	// the user gets it beside what they had
	body, _ := json.Marshal(map[string]any{"name": n.user, "services": append(userServices(ctx, t, n.admin, n.user), name)})
	if _, err = Call(ctx, n.admin, NodeService+"SetUserServices", body); err != nil {
		t.Fatalf("SetUserServices: %v", err)
	}
	if !listedAwaits(ctx, t, n.admin, name) {
		t.Fatalf("ListServices: %s does not wait for rayctl apply", name)
	}
	if !waitsWarning(statusWarnings(ctx, t, n.admin), name) {
		t.Fatalf("GetStatus: no warning about %s", name)
	}
	if got := n.subscription(ctx); slices.Contains(got, uint16(svc)) || !sameServices(got, before) {
		t.Fatalf("the subscription while %s waits: services %v, want %v as before", name, got, before)
	}
	return svc
}

// applied: after an apply, awaitsApply goes false once the front carries the service, within rayd's minute (the
// client's own wait, as the admin mode polls after its Apply button); then no warning, and its line is there.
func (n *awaitsNode) applied(ctx context.Context, name string, svc int64) {
	t := n.t
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for listedAwaits(ctx, t, n.admin, name) {
		if time.Now().After(deadline) {
			t.Fatalf("ListServices: %s still waits two minutes after the apply", name)
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("ListServices: %s no longer waits", name)
	if waitsWarning(statusWarnings(ctx, t, n.admin), name) {
		t.Fatalf("GetStatus: the warning about %s stays after the apply", name)
	}
	got := n.subscription(ctx)
	if !slices.Contains(got, uint16(svc)) {
		t.Fatalf("the subscription after the apply: services %v, want %d among them", got, svc)
	}
	t.Logf("the subscription after the apply: services %v", got)
}

func (n *awaitsNode) subscription(ctx context.Context) []uint16 {
	n.t.Helper()
	return subscriptionServices(ctx, n.t, n.request)
}

// remoteApply is ListServicesResponse.remote_apply: root's option.
func (n *awaitsNode) remoteApply(ctx context.Context) string {
	n.t.Helper()
	raw, err := Call(ctx, n.admin, NodeService+"ListServices", nil)
	if err != nil {
		n.t.Fatalf("ListServices: %v", err)
	}
	var list struct {
		RemoteApply string `json:"remoteApply"`
	}
	if err = json.Unmarshal(raw, &list); err != nil {
		n.t.Fatalf("ListServices: %v", err)
	}
	return list.RemoteApply
}

// applyStatus is ApplyStatus (remote-apply-v1 §4).
type applyStatus struct {
	ID        string   `json:"id"`
	State     string   `json:"state"`
	By        string   `json:"by"`
	Error     string   `json:"error"`
	Reason    string   `json:"reason"`
	Warnings  []string `json:"warnings"`
	Untouched bool     `json:"untouched"`
}

// startApply asks for the remote apply (StartApply): requested, with its ID. The node's minute since the manual apply
// (resource_exhausted) is waited out once, by GetApplyStatus.next_at, as the admin mode would.
func (n *awaitsNode) startApply(ctx context.Context) string {
	t := n.t
	t.Helper()
	raw, err := Call(ctx, n.admin, NodeService+"StartApply", nil)
	if isCode(err, "resource_exhausted") {
		var st struct {
			NextAt json.Number `json:"nextAt"`
		}
		got, serr := Call(ctx, n.admin, NodeService+"GetApplyStatus", nil)
		if serr != nil || json.Unmarshal(got, &st) != nil {
			t.Fatalf("GetApplyStatus: %s, %v", got, serr)
		}
		at, _ := st.NextAt.Int64()
		t.Logf("StartApply: %v; again at %d", err, at)
		time.Sleep(time.Until(time.Unix(at, 0)) + time.Second)
		raw, err = Call(ctx, n.admin, NodeService+"StartApply", nil)
	}
	if err != nil {
		t.Fatalf("StartApply: %v", err)
	}
	var started struct {
		Status applyStatus `json:"status"`
	}
	if err = json.Unmarshal(raw, &started); err != nil || started.Status.ID == "" || started.Status.State != "requested" {
		t.Fatalf("StartApply answered %s: want a status requested with its id", raw)
	}
	t.Logf("StartApply: %s", raw)
	return started.Status.ID
}

// applyOutcome asks GetApplyStatus every 3 s until the apply id is done or failed: the node does not answer while
// rayd restarts in it, which is asked through, as the admin mode does.
func (n *awaitsNode) applyOutcome(ctx context.Context, id string) applyStatus {
	t := n.t
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	seen := ""
	for {
		raw, err := Call(ctx, n.admin, NodeService+"GetApplyStatus", nil)
		var got struct {
			Status    applyStatus `json:"status"`
			Remote    string      `json:"remote"`
			Available bool        `json:"available"`
		}
		switch {
		case err != nil:
			t.Logf("GetApplyStatus: %v (rayd restarting?)", err)
		case json.Unmarshal(raw, &got) != nil:
			t.Fatalf("GetApplyStatus: %s", raw)
		case got.Remote != "on":
			t.Fatalf("GetApplyStatus: remote %q with the option on", got.Remote)
		case got.Status.ID == id:
			if got.Status.State != seen {
				seen = got.Status.State
				t.Logf("GetApplyStatus: %s", raw)
			}
			if got.Status.State == "done" || got.Status.State == "failed" {
				return got.Status
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the remote apply %s: no outcome in five minutes (last %q)", id, seen)
		}
		time.Sleep(3 * time.Second)
	}
}

// runRayctl runs rayctl on the node as root (the command in RAYCONTROL_APPLY_COMMAND) with args; its output.
func runRayctl(ctx context.Context, t *testing.T, rayctl []string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(ctx, rayctl[0], append(slices.Clone(rayctl[1:]), args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("rayctl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

type apiService struct {
	ID          json.Number `json:"id"` // a number (uint32 in node.proto); a string from an int64 would do too
	Name        string      `json:"name"`
	Kind        string      `json:"kind"`
	Enabled     bool        `json:"enabled"`
	AwaitsApply bool        `json:"awaitsApply"`
}

// waitsWarning: one of the lines is the node's warning about service name waiting for rayctl apply.
func waitsWarning(lines []string, name string) bool {
	return slices.ContainsFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, "service "+name+" (") && strings.Contains(line, "waits for rayctl apply")
	})
}

func listedAwaits(ctx context.Context, t *testing.T, admin Endpoint, name string) bool {
	t.Helper()
	raw, err := Call(ctx, admin, NodeService+"ListServices", nil)
	if err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	var list struct {
		Services []apiService `json:"services"`
	}
	if err = json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	for _, s := range list.Services {
		if s.Name == name {
			return s.AwaitsApply
		}
	}
	t.Fatalf("ListServices: no %s in %s", name, raw)
	return false
}

func statusWarnings(ctx context.Context, t *testing.T, admin Endpoint) []string {
	t.Helper()
	raw, err := Call(ctx, admin, NodeService+"GetStatus", nil)
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	var status struct {
		Warnings []string `json:"warnings"`
	}
	if err = json.Unmarshal(raw, &status); err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	return status.Warnings
}

// registeredUser is the user of the admin's own device (GetSelf).
func registeredUser(ctx context.Context, t *testing.T, admin Endpoint) string {
	t.Helper()
	raw, err := Call(ctx, admin, DeviceService+"GetSelf", nil)
	if err != nil {
		t.Fatalf("GetSelf: %v", err)
	}
	var self struct {
		User string `json:"user"`
	}
	if err = json.Unmarshal(raw, &self); err != nil || self.User == "" {
		t.Fatalf("GetSelf: %s, %v", raw, err)
	}
	return self.User
}

// userServices are the services the user has (ListUsers).
func userServices(ctx context.Context, t *testing.T, admin Endpoint, user string) []string {
	t.Helper()
	raw, err := Call(ctx, admin, NodeService+"ListUsers", nil)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	var list struct {
		Users []struct {
			Name     string   `json:"name"`
			Services []string `json:"services"`
		} `json:"users"`
	}
	if err = json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	for _, u := range list.Users {
		if u.Name == user {
			return u.Services
		}
	}
	t.Fatalf("ListUsers: no %s in %s", user, raw)
	return nil
}

// subscriptionServices: the services of the profiles in the device's subscription, in their order.
func subscriptionServices(ctx context.Context, t *testing.T, request raysub.Request) []uint16 {
	t.Helper()
	result, err := raysub.Fetch(ctx, request)
	if err != nil {
		t.Fatalf("subscription: %v", err)
	}
	var svcs []uint16
	for _, p := range result.Payload.Profiles {
		svcs = append(svcs, p.Svc)
	}
	return svcs
}

func sameServices(a, b []uint16) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}
