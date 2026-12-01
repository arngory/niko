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
// hy2-obfs service, RAYCONTROL_APPLY_COMMAND runs rayctl apply on the node (docker exec), RAYCONTROL_APPLY_KIND is the
// kind of the service the test adds (one with a unit of its own).
//
//   - CreateService answers with service.awaitsApply and a warning that names the service; ListServices and GetStatus
//     say the same; the user given the service gets no line of it in the subscription, the others' lines as before;
//   - SetServiceEnabled off and on again: the enable warns again;
//   - rayctl apply on the node installs its unit: awaitsApply goes false once the front carries it (the next render,
//     within a minute of rayd's own; rayd restarted by apply, at once), the warning leaves GetStatus and the line comes
//     to the subscription.
func TestRaycontrolAwaitsApply(t *testing.T) {
	path := os.Getenv("RAYCONTROL_APPLY_INVITE")
	if path == "" {
		t.Skip("RAYCONTROL_APPLY_INVITE not set (raycontrol-interop.yml sets it)")
	}
	apply := strings.Fields(os.Getenv("RAYCONTROL_APPLY_COMMAND"))
	kind := os.Getenv("RAYCONTROL_APPLY_KIND")
	if len(apply) == 0 || kind == "" {
		t.Fatal("RAYCONTROL_APPLY_COMMAND or RAYCONTROL_APPLY_KIND not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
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
	admin := Endpoint{Host: b.Host, Port: api.API.Port, Pin: api.API.Pin, Identity: registered.Identity, SPA: b.SPA}
	self := registeredUser(ctx, t, admin)
	request := raysub.Request{
		Host: b.Host, Port: b.Sub.Port, Pin: b.Sub.Pin, DeviceID: registered.DeviceID, NodeID: b.SPA.NodeID,
		Ed25519: b.NodeKeys.Ed25519, MLDSA65: b.NodeKeys.MLDSA65, SPA: b.SPA,
	}
	before := subscriptionServices(ctx, t, request)
	if len(before) == 0 {
		t.Fatal("the subscription has no profile before the new service (the user's hy2-obfs)")
	}
	t.Logf("the subscription before: services %v", before)

	// the new service, as the admin mode adds it
	name := "await1"
	raw, err = Call(ctx, admin, NodeService+"CreateService", []byte(`{"kind":"`+kind+`","name":"`+name+`"}`))
	if err != nil {
		t.Fatalf("CreateService: %v", err)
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
	services := append(userServices(ctx, t, admin, self), name)
	body, _ := json.Marshal(map[string]any{"name": self, "services": services})
	if _, err = Call(ctx, admin, NodeService+"SetUserServices", body); err != nil {
		t.Fatalf("SetUserServices: %v", err)
	}
	if !listedAwaits(ctx, t, admin, name) {
		t.Fatal("ListServices: the new service does not wait for rayctl apply")
	}
	if !waitsWarning(statusWarnings(ctx, t, admin), name) {
		t.Fatal("GetStatus: no warning about the new service")
	}
	if got := subscriptionServices(ctx, t, request); slices.Contains(got, uint16(svc)) || !sameServices(got, before) {
		t.Fatalf("the subscription while %s waits: services %v, want %v as before", name, got, before)
	}

	// off and on again, as the admin mode's switch does: the enable warns, the disable does not
	raw, err = Call(ctx, admin, NodeService+"SetServiceEnabled", []byte(`{"name":"`+name+`","enabled":false}`))
	if err != nil || strings.Contains(string(raw), "warnings") {
		t.Fatalf("SetServiceEnabled off: %s, %v", raw, err)
	}
	raw, err = Call(ctx, admin, NodeService+"SetServiceEnabled", []byte(`{"name":"`+name+`","enabled":true}`))
	if err != nil {
		t.Fatalf("SetServiceEnabled on: %v", err)
	}
	var enabled struct {
		Warnings []string `json:"warnings"`
	}
	if err = json.Unmarshal(raw, &enabled); err != nil || !waitsWarning(enabled.Warnings, name) {
		t.Fatalf("SetServiceEnabled on answered %s: want a warning about %s", raw, name)
	}

	// rayctl apply on the node, as root there would
	out, err := exec.CommandContext(ctx, apply[0], append(apply[1:], "apply")...).CombinedOutput()
	if err != nil {
		t.Fatalf("rayctl apply: %v\n%s", err, out)
	}
	t.Logf("rayctl apply:\n%s", out)
	// awaitsApply goes false once the front carries the service: within rayd's minute (the client's own wait, as
	// the admin mode polls after its Apply button)
	deadline := time.Now().Add(2 * time.Minute)
	for listedAwaits(ctx, t, admin, name) {
		if time.Now().After(deadline) {
			t.Fatal("ListServices: the service still waits two minutes after rayctl apply")
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("ListServices: %s no longer waits", name)
	if waitsWarning(statusWarnings(ctx, t, admin), name) {
		t.Fatal("GetStatus: the warning stays after rayctl apply")
	}
	// awaitsApply false is the front carrying it: the line is there from now on
	got := subscriptionServices(ctx, t, request)
	if !slices.Contains(got, uint16(svc)) {
		t.Fatalf("the subscription after rayctl apply: services %v, want %d among them", got, svc)
	}
	t.Logf("the subscription after rayctl apply: services %v", got)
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
