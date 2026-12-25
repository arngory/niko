package libcore

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikoconf"
	"libcore/nikofmt"
	"libcore/nikoray"
	"libcore/raysub"

	"github.com/sagernet/sing-box/boxapi"
)

// TestRaycontrolXHTTPInterop is XHTTP form A (xhttp-a-v1) against a node under rayd serve -supervise with a service
// xhttp-reality beside its REALITY, run by raycontrol-interop.yml's job xhttp on a node of 512 MiB: its streams before
// their UUID under a ceiling of 39 a process, a source's share 9 (xhttp-a-v1 §19). The subscription as the app takes
// it (the word xhttp in X-Raycontrol-Features) has form A's line after the REALITY of its site, in the node's form
// (§12.1, §12.2); its profile is built as the app builds it (nikoray.ParseRow, nikoconf.Build) and carries streams to
// the node's probe name. Then, each in a core of its own, so that no stream has a ticket of VLESS encryption yet:
//
//   - RAYCONTROL_XHTTP_BURST streams at once (the workflow puts a delay on the path, so that each waits for its UUID
//     a round trip and more): over the source's share the node answers 429, the core asks again on the same
//     connection, and every stream gets through;
//   - RAYCONTROL_XHTTP_STREAMS streams, 8 at a time, past the 1024 keys the node takes of one 0-RTT session (§18 item
//     8): the node refuses the ticket, the core takes the stream over to 1-RTT on a new connection by itself, and
//     every stream gets through, none with "new handshake needed". They start 25 a second at most: the node's Xray
//     gives a user 30 dials a second after a burst of 600 (conn-limit-v1 §5, render.XrayConnLimits), and a dial over
//     it is closed at once, which is the user's limit, not form A's.
//
// A stream is a TLS handshake with the subscription endpoint at the probe name, its key pinned: the node's answer came
// back through it. The 429 answers are the client's HTTP/2 as it decodes them (GODEBUG=http2debug=2, which the
// workflow sets: Go's HTTP/2 logs each header field it reads through the standard logger, which the test counts);
// the 1-RTT takeovers are the core's debug log's lines.
func TestRaycontrolXHTTPInterop(t *testing.T) {
	b, node, request := interopDevice(t)
	appJSON, err := RaycontrolFetchSubscription(string(request))
	if err != nil {
		t.Fatalf("subscription: %v", err)
	}
	var result raysub.Result
	if err = json.Unmarshal([]byte(appJSON), &result); err != nil {
		t.Fatalf("subscription JSON: %v", err)
	}
	if raysub.Features != "names,xhttp,xhttp-cdn" {
		t.Fatalf("the app says %q", raysub.Features)
	}
	// form A's line, after the REALITY of its site (one site here: after every REALITY)
	formA, lastReality := -1, -1
	for i, p := range result.Payload.Profiles {
		u, err := url.Parse(p.Link)
		if err != nil || u.Scheme != "vless" || u.Query().Get("security") != "reality" {
			continue
		}
		if u.Query().Get("type") == "xhttp" {
			if formA >= 0 {
				t.Fatalf("two lines of form A: %d, %d", formA, i)
			}
			formA = i
		} else {
			lastReality = i
		}
	}
	if formA < 0 || lastReality < 0 || lastReality > formA {
		t.Fatalf("form A at %d, the last REALITY at %d: want form A after it (%d profiles)", formA, lastReality,
			len(result.Payload.Profiles))
	}
	profile := result.Payload.Profiles[formA]
	if problems := formALineProblems(profile.Link); len(problems) > 0 {
		t.Fatalf("form A's line: %s\n%s", strings.Join(problems, "; "), profile.Link)
	}
	if profile.Next != nil {
		if problems := formALineProblems(profile.Next.Link); len(problems) > 0 {
			t.Fatalf("form A's next: %s", strings.Join(problems, "; "))
		}
	}
	probeInfo := result.Payload.Probe
	if probeInfo == nil || probeInfo.Tunnel == "" || !slices.Contains(probeInfo.TunnelSvc, profile.Svc) {
		t.Fatalf("form A (svc %d) not among the probe's tunnels: %+v", profile.Svc, probeInfo)
	}
	t.Logf("form A: svc %d %q after REALITY's profile %d; next %v", profile.Svc, profile.Name, lastReality, profile.Next != nil)
	target := net.JoinHostPort(probeInfo.Tunnel, "443")

	// the statuses the client's HTTP/2 reads (GODEBUG=http2debug=2), from here on
	statuses := &h2Statuses{}
	log.SetOutput(statuses)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if !strings.Contains(os.Getenv("GODEBUG"), "http2debug=2") {
		t.Log("GODEBUG without http2debug=2: the 429 answers are not counted")
	}
	burst := envInt(t, "RAYCONTROL_XHTTP_BURST")
	streams := envInt(t, "RAYCONTROL_XHTTP_STREAMS")
	if burst == 0 && streams == 0 {
		// the line alone: one stream through it
		instance, _ := startFormA(t, profile.Link, b, node)
		if r := formAStreams(t, instance, target, b.Sub.Pin, 1, 1, 0); r.failed > 0 {
			t.Fatalf("no stream through form A: %s", r.firstError)
		}
		t.Log("one stream through form A")
	}
	if burst > 0 {
		instance, _ := startFormA(t, profile.Link, b, node)
		before := statuses.snapshot()
		r := formAStreams(t, instance, target, b.Sub.Pin, burst, burst, 0)
		got := statuses.snapshot().minus(before)
		t.Logf("burst: %d streams at once, %d through, %d failed; responses 200 %d, 429 %d; %s", burst, r.ok, r.failed,
			got.ok, got.tooMany, r.elapsed)
		if r.failed > 0 {
			t.Fatalf("burst: %d of %d streams failed: %v", r.failed, burst, r.errors)
		}
		if got.tooMany == 0 && strings.Contains(os.Getenv("GODEBUG"), "http2debug=2") {
			t.Fatal("burst: no 429 at all: the stand does not reach the source's share")
		}
	}
	if streams > 0 {
		instance, logPath := startFormA(t, profile.Link, b, node)
		before := statuses.snapshot()
		r := formAStreams(t, instance, target, b.Sub.Pin, streams, 8, time.Second/25)
		got := statuses.snapshot().minus(before)
		instance.Close()
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		coreLog := string(raw)
		redials := strings.Count(coreLog, "the server refused the 0-RTT ticket, 1-RTT on a new connection")
		handshakeNeeded := strings.Count(coreLog, "new handshake needed")
		t.Logf("one ticket: %d streams, %d through, %d failed; 1-RTT takeovers %d; \"new handshake needed\" %d; "+
			"responses 200 %d, 429 %d; %s", streams, r.ok, r.failed, redials, handshakeNeeded, got.ok, got.tooMany, r.elapsed)
		if r.failed > 0 || handshakeNeeded > 0 {
			var errorLines []string
			for _, line := range strings.Split(coreLog, "\n") {
				if strings.Contains(line, "ERROR") || strings.Contains(line, "WARN") {
					errorLines = append(errorLines, line)
				}
			}
			t.Logf("the core's errors and warnings, the last of %d:\n%s", len(errorLines),
				strings.Join(errorLines[max(0, len(errorLines)-30):], "\n"))
			t.Fatalf("one ticket: %d of %d streams failed: %v", r.failed, streams, r.errors)
		}
		if streams > 1024 && redials == 0 {
			t.Fatalf("one ticket: %d streams and no ticket refused: the node takes more than 1024 keys of a session", streams)
		}
	}
}

// formAPath is form A's path (xhttp-a-v1 §12.2).
var formAPath = regexp.MustCompile(`^/[A-Za-z0-9_-]{22}$`)

// formALineProblems is what xhttp-a-v1 §12.1–§12.2 promise of form A's line that it breaks.
func formALineProblems(link string) []string {
	u, err := url.Parse(link)
	if err != nil {
		return []string{err.Error()}
	}
	q := u.Query()
	var out []string
	for key, want := range map[string]string{"type": "xhttp", "security": "reality", "mode": "stream-one",
		"flow": "xtls-rprx-vision", "fp": "chrome"} {
		if q.Get(key) != want || len(q[key]) != 1 {
			out = append(out, key+"="+q.Get(key))
		}
	}
	if !formAPath.MatchString(q.Get("path")) {
		out = append(out, "path "+q.Get("path"))
	}
	for _, key := range []string{"pbk", "pqv", "sid", "sni", "niko-node", "niko-svc"} {
		if q.Get(key) == "" {
			out = append(out, "no "+key)
		}
	}
	for _, key := range []string{"host", "alpn", "packetEncoding"} {
		if q.Has(key) {
			out = append(out, "has "+key)
		}
	}
	if !strings.HasPrefix(q.Get("encryption"), "mlkem768x25519plus.native.0rtt.") {
		out = append(out, "encryption "+q.Get("encryption"))
	}
	var extra struct {
		XPaddingBytes json.RawMessage            `json:"xPaddingBytes"`
		XMUX          map[string]json.RawMessage `json:"xmux"`
	}
	if err := json.Unmarshal([]byte(q.Get("extra")), &extra); err != nil || string(extra.XPaddingBytes) != `"100-1000"` ||
		len(extra.XMUX) != 6 {
		out = append(out, "extra "+q.Get("extra"))
	}
	return out
}

func envInt(t *testing.T, name string) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		t.Fatalf("%s=%q", name, v)
	}
	return n
}

// startFormA runs a core with form A's profile as the app builds it (nikoray.ParseRow, nikoconf.Build: a computer in
// proxy mode, the row owned by the node), its debug log into a file of the test's. The stand has no perimeter and no
// DNS for the node's names: the knock in front of the profile is left out, and the profile dials the first of the
// node's addresses (niko-ip), its name kept as the TLS name, as the app does when the name does not resolve.
func startFormA(t *testing.T, link string, b interopBundle, node string) (*BoxInstance, string) {
	t.Helper()
	return startNodeProfile(t, link, "xhttp-reality", b, node)
}

// startNodeProfile is startFormA for a node's row of the service kind kind: xhttp-reality (form A, over XHTTP) or
// reality (over RAW).
func startNodeProfile(t *testing.T, link, kind string, b interopBundle, node string) (*BoxInstance, string) {
	t.Helper()
	bean, err := nikoray.ParseRow(link, nikofmt.DefaultSettings)
	if err != nil {
		t.Fatalf("the row is refused: %v", err)
	}
	bean.InitializeDefaultValues()
	u, _ := url.Parse(link)
	svc, _ := strconv.Atoi(u.Query().Get("niko-svc"))
	const profileID = 1
	in := nikoconf.Input{
		Platform: nikoconf.PlatformLinux,
		Profile:  profileID,
		Profiles: []nikoconf.Profile{{ID: profileID, Group: 1, Order: 1, Bean: bean}},
		Groups:   []nikoconf.Group{{ID: 1, UserOrder: 1, FrontProxy: -1, LandingProxy: -1}},
		Settings: nikoconf.DesktopSettings(),
		Nodes: []nikoray.Node{{
			Host:       node,
			SPA:        nikoray.SPAParams{NodeID: b.SPA.NodeID},
			DeviceID:   b.DeviceID,
			Services:   []nikoray.Service{{ID: svc, Kind: kind, Name: u.Fragment}},
			GroupID:    1,
			ProfileIDs: map[string]int64{strconv.Itoa(svc): profileID},
		}},
	}
	built, err := nikoconf.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err = json.Unmarshal(built.Config, &config); err != nil {
		t.Fatal(err)
	}
	var outbound map[string]any
	for _, o := range config.Outbounds {
		if o["tag"] == "proxy" {
			outbound = o
		}
	}
	if outbound == nil || outbound["type"] != "vless" || (kind == "xhttp-reality") != (outbound["transport"] != nil) {
		t.Fatalf("no VLESS outbound of the %s profile in %s", kind, built.Config)
	}
	if outbound["detour"] == nil {
		t.Error("the node's row has no knock: is it the node's?")
	}
	delete(outbound, "detour")
	server := linkServer(t, u)
	outbound["server"] = server
	logPath := t.TempDir() + "/core.log"
	c := map[string]any{
		"log":       map[string]any{"level": "debug", "output": logPath},
		"outbounds": []any{outbound},
		"route":     map[string]any{"final": "proxy"},
	}
	raw, _ := json.Marshal(c)
	transport, _ := json.Marshal(outbound["transport"])
	t.Logf("the %s outbound to %s (%v): %s", kind, server, outbound["tls"].(map[string]any)["server_name"], transport)
	return startTestBox(t, string(raw)), logPath
}

// streamsResult is what a run of streams through form A gave.
type streamsResult struct {
	ok, failed int
	firstError string
	errors     map[string]int // the failures by their error
	elapsed    time.Duration
}

// h2Statuses counts the response statuses Go's HTTP/2 logs as it decodes them (GODEBUG=http2debug=2: "http2: decoded
// hpack field header field \":status\" = \"429\""), the standard logger's output.
type h2Statuses struct {
	mu          sync.Mutex
	ok, tooMany int
	rest        []byte
}

func (h *h2Statuses) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rest = append(h.rest, p...)
	for {
		i := bytes.IndexByte(h.rest, '\n')
		if i < 0 {
			break
		}
		line := h.rest[:i]
		switch {
		case bytes.Contains(line, []byte(`":status" = "429"`)):
			h.tooMany++
		case bytes.Contains(line, []byte(`":status" = "200"`)):
			h.ok++
		}
		h.rest = h.rest[i+1:]
	}
	return len(p), nil
}

type statusCounts struct{ ok, tooMany int }

func (h *h2Statuses) snapshot() statusCounts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return statusCounts{h.ok, h.tooMany}
}

func (c statusCounts) minus(o statusCounts) statusCounts {
	return statusCounts{c.ok - o.ok, c.tooMany - o.tooMany}
}

// formAStreams opens n streams through instance to target, parallel at a time and one every pace at most (0: as fast
// as they go): each a TLS handshake with the node's subscription endpoint, its key pinned.
func formAStreams(t *testing.T, instance *BoxInstance, target, pin string, n, parallel int, pace time.Duration) streamsResult {
	t.Helper()
	host, _, _ := net.SplitHostPort(target)
	var (
		mu      sync.Mutex
		r       streamsResult
		next    atomic.Int64
		wg      sync.WaitGroup
		started = time.Now()
	)
	one := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		err := func() error {
			conn, err := boxapi.DialContext(ctx, instance.Box, nil, "tcp", target)
			if err != nil {
				return err
			}
			defer conn.Close()
			// the endpoint's own TLS, its certificate checked by the key pin, as the channel probe does
			tc := tls.Client(conn, raysub.TLSConfig(host, pin))
			_ = tc.SetDeadline(time.Now().Add(45 * time.Second))
			return tc.HandshakeContext(ctx)
		}()
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			r.failed++
			if r.firstError == "" {
				r.firstError = err.Error()
			}
			if r.errors == nil {
				r.errors = map[string]int{}
			}
			r.errors[err.Error()]++
			return
		}
		r.ok++
	}
	for range parallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := next.Add(1); i <= int64(n); i = next.Add(1) {
				if pace > 0 {
					time.Sleep(time.Until(started.Add(time.Duration(i-1) * pace)))
				}
				one()
			}
		}()
	}
	wg.Wait()
	r.elapsed = time.Since(started).Round(time.Millisecond)
	return r
}

// TestRaycontrolXrayRestartInterop is a node's Xray restarted under a client that holds a ticket of VLESS
// encryption's 0-RTT (mlkem768x25519plus.native.0rtt), run by raycontrol-interop.yml's job xhttp: the profile
// RAYCONTROL_RESTART_PROFILE of the subscription (REALITY over RAW, or form A), built as the app builds it, carries two
// streams (the first makes the 1-RTT handshake and gets the ticket, the second goes by it); RAYCONTROL_RESTART_CMD
// then restarts that service's Xray at the node, which forgets its tickets; and the next stream of the same core must
// go through: the node answers the ticket with noise, and the core takes the stream over to 1-RTT on a new connection
// by itself (protocol/vless/encryption/lx_redial.go). Its debug log says so, and never "new handshake needed".
func TestRaycontrolXrayRestartInterop(t *testing.T) {
	name, restart := os.Getenv("RAYCONTROL_RESTART_PROFILE"), os.Getenv("RAYCONTROL_RESTART_CMD")
	if name == "" || restart == "" {
		t.Skip("RAYCONTROL_RESTART_PROFILE and RAYCONTROL_RESTART_CMD not set (raycontrol-interop.yml sets them)")
	}
	b, node, request := interopDevice(t)
	appJSON, err := RaycontrolFetchSubscription(string(request))
	if err != nil {
		t.Fatalf("subscription: %v", err)
	}
	var result raysub.Result
	if err = json.Unmarshal([]byte(appJSON), &result); err != nil {
		t.Fatalf("subscription JSON: %v", err)
	}
	var link string
	for _, p := range result.Payload.Profiles {
		if p.Name == name {
			link = p.Link
		}
	}
	u, err := url.Parse(link)
	if link == "" || err != nil || u.Query().Get("security") != "reality" ||
		!strings.HasPrefix(u.Query().Get("encryption"), "mlkem768x25519plus.native.0rtt.") {
		t.Fatalf("no profile %s over REALITY with 0-RTT encryption in the subscription: %q", name, link)
	}
	kind := "reality"
	if u.Query().Get("type") == "xhttp" {
		kind = "xhttp-reality"
	}
	probeInfo := result.Payload.Probe
	if probeInfo == nil || probeInfo.Tunnel == "" {
		t.Fatalf("subscription without probe: %+v", result.Payload)
	}
	target := net.JoinHostPort(probeInfo.Tunnel, "443")
	instance, logPath := startNodeProfile(t, link, kind, b, node)
	if r := formAStreams(t, instance, target, b.Sub.Pin, 2, 1, 0); r.failed > 0 {
		t.Fatalf("%s before the restart: %v", name, r.errors)
	}
	before := xrayRestartLog(t, logPath)
	out, err := exec.Command("sh", "-c", restart).CombinedOutput()
	if err != nil {
		t.Fatalf("the restart: %v\n%s", err, out)
	}
	t.Logf("the node's Xray of %s restarted:\n%s", name, strings.TrimSpace(string(out)))
	started := time.Now()
	r := formAStreams(t, instance, target, b.Sub.Pin, 1, 1, 0)
	took := time.Since(started).Round(time.Millisecond)
	instance.Close()
	after := xrayRestartLog(t, logPath)
	redials := after.redials - before.redials
	t.Logf("%s (%s): the first stream after the restart %s in %s; 1-RTT takeovers %d; \"new handshake needed\" %d",
		name, kind, map[bool]string{true: "went through", false: "failed"}[r.failed == 0], took, redials,
		after.handshakeNeeded)
	for _, line := range after.lines {
		t.Logf("  %s", line)
	}
	if r.failed > 0 || after.handshakeNeeded > 0 {
		t.Fatalf("%s: the first stream after the restart failed: %v", name, r.errors)
	}
	if redials == 0 {
		t.Fatalf("%s: no 1-RTT takeover after the restart: the node took the ticket it had before?", name)
	}
}

// xrayRestartCounts are the core's log lines of VLESS encryption's 0-RTT: the takeovers to 1-RTT, the failures that
// leave it to the application, and the takeovers' lines themselves.
type xrayRestartCounts struct {
	redials, handshakeNeeded int
	lines                    []string
}

func xrayRestartLog(t *testing.T, path string) xrayRestartCounts {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c xrayRestartCounts
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.Contains(line, "the server refused the 0-RTT ticket, 1-RTT on a new connection"):
			c.redials++
			c.lines = append(c.lines, line)
		case strings.Contains(line, "new handshake needed"):
			c.handshakeNeeded++
			c.lines = append(c.lines, line)
		}
	}
	return c
}
