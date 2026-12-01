package libcore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"libcore/nikofmt"
	"libcore/nikoray"
	"libcore/rayprobe"
	"libcore/raysub"
)

// TestRaycontrolSpeed (speed-v1, raycontrol v0.37.2), run by raycontrol-interop.yml on its node: off by default, the
// subscription has no speed and probe.report no mbps_1g; after rayctl speed adapt on the payload carries speed of
// version 1 as the client reads it (nikoray, RaySpeed's twin): each element of hy2 a Hysteria2 service of the
// user's profiles, once, a ceiling never 0 (left out where not known), probe as the payload's own probe; probe.report
// lists mbps_1g, and the node takes a summary with a bucket over 100 Mbit/s (204, or 429 where this device and
// network sent one today). Off again takes both away.
//
// RAYCONTROL_RAYCTL runs rayctl on the node; RAYCONTROL_BUNDLE (a device of its own: the summary is once a day per
// device and network), RAYCONTROL_ADDRESS and RAYCONTROL_CA as for TestRaycontrolTunnelInterop; with
// RAYCONTROL_SPEED_SERVICE and RAYCONTROL_SPEED_CEILINGS ("<up_mbps>/<down_mbps>" the step set on that Hysteria2
// service) its element carries them as client_down_max and client_up_max.
func TestRaycontrolSpeed(t *testing.T) {
	rayctlCommand := strings.Fields(os.Getenv("RAYCONTROL_RAYCTL"))
	if len(rayctlCommand) == 0 {
		t.Skip("RAYCONTROL_RAYCTL not set (raycontrol-interop.yml sets it)")
	}
	b, node, request := interopDevice(t)
	raw, err := os.ReadFile(os.Getenv("RAYCONTROL_BUNDLE"))
	if err != nil {
		t.Fatal(err)
	}
	device, err := nikoray.ParseDevice(nikofmt.KtTrim(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[int]string{}
	for _, s := range device.Services {
		kinds[s.ID] = s.Kind
	}
	rayctlRun := func(args ...string) ([]byte, error) {
		return exec.Command(rayctlCommand[0], append(slices.Clone(rayctlCommand[1:]), args...)...).CombinedOutput()
	}
	rayctl := func(args ...string) {
		t.Helper()
		out, err := rayctlRun(args...)
		if err != nil {
			t.Fatalf("rayctl %s: %v: %s", strings.Join(args, " "), err, out)
		}
		t.Logf("rayctl %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	// the node as the other steps had it, whatever happens here
	t.Cleanup(func() {
		if out, err := rayctlRun("speed", "adapt", "off"); err != nil {
			t.Logf("rayctl speed adapt off: %v: %s", err, out)
		}
	})

	type fetched struct {
		payload []byte
		result  raysub.Result
		speed   json.RawMessage
	}
	// the subscription as the app reads it (RaycontrolFetchSubscription's JSON), until ok or the time is up
	subscription := func(what string, ok func(fetched) bool) fetched {
		t.Helper()
		var f fetched
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(3 * time.Second) {
			appJSON, err := RaycontrolFetchSubscription(string(request))
			if err == nil {
				var app struct {
					Payload json.RawMessage `json:"payload"`
				}
				var fields struct {
					Speed json.RawMessage `json:"speed"`
				}
				f = fetched{}
				if json.Unmarshal([]byte(appJSON), &app) == nil && json.Unmarshal([]byte(appJSON), &f.result) == nil &&
					json.Unmarshal(app.Payload, &fields) == nil {
					f.payload, f.speed = app.Payload, fields.Speed
					if ok(f) {
						t.Logf("%s: %d profiles, speed %s", what, len(f.result.Payload.Profiles), f.speed)
						return f
					}
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: not in a minute (speed %s, %v)", what, f.speed, err)
			}
		}
	}
	report := func(p *raysub.ProbeInfo) []string {
		if p == nil {
			return nil
		}
		return p.Report
	}

	rayctl("speed", "adapt", "off")
	subscription("adapt off", func(f fetched) bool {
		return f.speed == nil && !slices.Contains(report(f.result.Payload.Probe), "mbps_1g") && len(f.result.Payload.Profiles) > 0
	})

	rayctl("speed", "adapt", "on")
	f := subscription("adapt on", func(f fetched) bool { return f.speed != nil })
	// no ceiling is ever 0: a value the node does not know is left out
	var plain struct {
		Hy2 []map[string]any `json:"hy2"`
	}
	if err = json.Unmarshal(f.speed, &plain); err != nil {
		t.Fatalf("speed %s: %v", f.speed, err)
	}
	for _, h := range plain.Hy2 {
		for _, k := range []string{"client_down_max", "client_up_max"} {
			if v, ok := h[k]; ok && v == float64(0) {
				t.Errorf("speed: %s of 0 sent: %s", k, f.speed)
			}
		}
	}
	parsed, err := nikoray.Parse(f.payload, kinds, f.result.Payload.Time, nikofmt.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	s := parsed.Speed
	if s == nil || s.V != 1 {
		t.Fatalf("speed not read as v1: %s", f.speed)
	}
	if s.Probe != (f.result.Payload.Probe != nil) {
		t.Errorf("speed.probe %v, the payload's probe %v", s.Probe, f.result.Payload.Probe != nil)
	}
	if s.LinkMbps != 0 && s.LinkMbps < 1000 {
		t.Errorf("link_mbps %d: only from 1 Gbit/s", s.LinkMbps)
	}
	hy2 := map[int]bool{}
	for _, p := range f.result.Payload.Profiles {
		if strings.HasPrefix(kinds[int(p.Svc)], "hy2-") {
			hy2[int(p.Svc)] = true
		}
	}
	seen := map[int]bool{}
	for _, h := range s.Hy2 {
		if !hy2[h.Svc] {
			t.Errorf("speed.hy2 names service %d, not a Hysteria2 service of this user's profiles (%v)", h.Svc, hy2)
		}
		if seen[h.Svc] {
			t.Errorf("speed.hy2 names service %d twice", h.Svc)
		}
		seen[h.Svc] = true
	}
	if len(plain.Hy2) != len(s.Hy2) {
		t.Errorf("speed.hy2: %d elements, %d read", len(plain.Hy2), len(s.Hy2))
	}
	t.Logf("speed read: link %d, probe %v, hy2 %+v", s.LinkMbps, s.Probe, s.Hy2)
	// the ceilings the step set on a service (RAYCONTROL_SPEED_SERVICE, its name; RAYCONTROL_SPEED_CEILINGS
	// "<up_mbps>/<down_mbps>"): the node's sending is the client's down, its taking the client's up
	if name, ceilings := os.Getenv("RAYCONTROL_SPEED_SERVICE"), os.Getenv("RAYCONTROL_SPEED_CEILINGS"); name != "" {
		upMbps, downMbps, _ := strings.Cut(ceilings, "/")
		svc := -1
		for _, sv := range device.Services {
			if sv.Name == name {
				svc = sv.ID
			}
		}
		i := slices.IndexFunc(s.Hy2, func(h nikoray.SpeedHy2) bool { return h.Svc == svc })
		if i < 0 {
			t.Fatalf("speed.hy2 has no element for %s (svc %d): %s", name, svc, f.speed)
		}
		if got := strconv.FormatInt(s.Hy2[i].ClientDownMax, 10) + "/" + strconv.FormatInt(s.Hy2[i].ClientUpMax, 10); got != upMbps+"/"+downMbps {
			t.Errorf("%s: client_down_max/client_up_max %s, want %s/%s (up_mbps/down_mbps)", name, got, upMbps, downMbps)
		}
	}

	// probe-v1 §6.1 with speed-v1 §3.4: mbps_1g listed, a bucket over 100 Mbit/s taken
	if p := f.result.Payload.Probe; p != nil {
		if !slices.Contains(p.Report, "mbps_1g") {
			t.Fatalf("adapt on: probe.report %v without mbps_1g", p.Report)
		}
		deviceKey, _ := hex.DecodeString(b.DeviceKey)
		rc := rayprobe.NewClient(&rayprobe.Endpoint{
			Address: net.JoinHostPort(node, strconv.Itoa(b.Sub.Port)), Pin: b.Sub.Pin,
			DeviceID: b.DeviceID, DeviceKey: deviceKey, Dial: (&net.Dialer{}).DialContext,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		summary := `{"v":1,"net":"wifi","obs":[{"svc":` + strconv.Itoa(int(f.result.Payload.Profiles[0].Svc)) +
			`,"result":"works","mbps":"300-1000"}]}`
		err = rc.Report(ctx, []byte(summary))
		cancel()
		rc.Close()
		var status *rayprobe.StatusError
		if err != nil && !(errors.As(err, &status) && status.Status == 429) {
			t.Fatalf("a summary with mbps 300-1000: %v", err)
		}
		t.Logf("a summary with mbps 300-1000: %v", err)
	}

	rayctl("speed", "adapt", "off")
	subscription("adapt off again", func(f fetched) bool {
		return f.speed == nil && !slices.Contains(report(f.result.Payload.Probe), "mbps_1g")
	})
}
