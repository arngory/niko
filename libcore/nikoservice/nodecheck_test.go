package nikoservice

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/probe"

	"google.golang.org/grpc/codes"
)

// checked reads a whole check of a node.
func checked(client nikopb.NikoServiceClient, ctx context.Context, id string) (ways []*nikopb.NodeWay, channels []*nikopb.NodeChannel, err error) {
	stream, err := client.CheckNode(ctx, &nikopb.NodeId{Id: id})
	if err != nil {
		return nil, nil, err
	}
	for {
		step, err := stream.Recv()
		if err == io.EOF {
			return ways, channels, nil
		}
		if err != nil {
			return ways, channels, err
		}
		if way := step.GetWay(); way != nil {
			ways = append(ways, way)
		} else {
			channels = append(channels, step.GetChannel())
		}
	}
}

// The way to the node, then each of its rows through a core of its own: one that works, one whose server is not there,
// one measured at the node.
func TestCheckNode(t *testing.T) {
	w := newWatched(t)
	alice := asUser("1000")
	const size = 256 << 10
	asked := 0
	outside := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		asked++
		_, _ = rw.Write(make([]byte, size/2))
		_ = http.NewResponseController(rw).Flush()
		time.Sleep(50 * time.Millisecond)
		_, _ = rw.Write(make([]byte, size/2))
	}))
	defer outside.Close()
	w.s.outsideProbe = &probe.Options{TCPURL: outside.URL, TCPBytes: size, WindowMs: 2000}
	socks, carried := socksServer(t)
	stream, err := w.client.Import(alice, &nikopb.ImportRequest{GroupId: 1, Input: &nikopb.ImportInput{Text: localSocks(socks, "works") + "\n" +
		localSocks(closedPort(t), "dead") + "\n" + localSocks(closedPort(t), "at the node")}})
	ids := lastOf(t, stream, err).Ids
	if len(ids) != 3 {
		t.Fatal(ids)
	}
	set := func(p *nikoray.Probe) {
		t.Helper()
		if _, err := w.u.store.UpdateNode(w.id, func(n *nikoray.Node) bool {
			n.ProfileIDs = map[string]int64{"1": ids[0], "2#1": ids[1], "5": ids[2]}
			n.Host, n.DNSName, n.Addrs, n.SubAddrs, n.Subscription.Port = "127.0.0.1", "", nil, nil, closedPort(t)
			n.Probe = p
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	set(&nikoray.Probe{V: 1, UDP: true, Tunnel: "probe.example", TunnelSvc: []int{5}})
	ways, channels, err := checked(w.client, alice, w.id)
	if err != nil || len(ways) != 1 || len(channels) != 3 {
		t.Fatal(ways, channels, err)
	}
	if way := ways[0]; way.Carrier != "" || !way.Udp || way.UdpMiss != nikopb.NodeWay_NOT_OPENED || way.UdpMtu != 0 {
		t.Error("a node that does not answer: ", way)
	}
	if works := channels[0]; works.ProfileId != ids[0] || !works.TcpOk || works.Kbps <= 0 || works.AtNode || works.StalledAt != -1 || works.Udp {
		t.Error(works)
	}
	if carried.Load() != 1 || asked != 1 {
		t.Error("not through the profile: ", carried.Load(), asked)
	}
	if dead := channels[1]; dead.ProfileId != ids[1] || dead.TcpOk || dead.Error == "" || dead.Skipped != nikopb.NodeChannel_NOT_SKIPPED {
		t.Error(dead)
	}
	if node := channels[2]; node.ProfileId != ids[2] || !node.AtNode || node.TcpOk || node.Error == "" || !node.Udp || node.UdpOk || asked != 1 {
		t.Error(node, asked)
	}

	// a node that answers no probes: its rows alone
	set(nil)
	if ways, channels, err = checked(w.client, alice, w.id); err != nil || len(ways) != 0 || len(channels) != 3 || channels[2].AtNode {
		t.Fatal(ways, channels, err)
	}
	cores := w.s.testCores.Load()

	if _, _, err = checked(w.client, alice, "none"); code(err) != codes.NotFound {
		t.Error(err)
	}
	w.u.testing.Store(true)
	if _, _, err = checked(w.client, alice, w.id); code(err) != codes.Aborted {
		t.Error("beside a test: ", err)
	}
	w.u.testing.Store(false)
	// it makes cores with the daemon's rights: the owner's alone
	if _, _, err = checked(w.client, asUser("1001"), w.id); code(err) != codes.PermissionDenied {
		t.Error("another user: ", err)
	}
	if w.s.testCores.Load() != cores {
		t.Error("cores made for a check that was refused")
	}
	// the window that is gone ends it
	gone, leave := context.WithCancel(alice)
	leave()
	if _, _, err = checked(w.client, gone, w.id); code(err) != codes.Canceled {
		t.Error(err)
	}
	rulesBy(t, "the check is over", func() bool { return !w.u.testing.Load() })
}

// What the check says of a stall, of a node that refuses to measure and of one that was not asked at all; and no
// address in what it says.
func TestCheckNodeReasons(t *testing.T) {
	w := newWatched(t)
	alice := asUser("1000")
	outside := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write(make([]byte, 20<<10))
		_ = http.NewResponseController(rw).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer outside.Close()
	w.s.outsideProbe = &probe.Options{TCPURL: outside.URL, TCPBytes: 1 << 20, WindowMs: 6000}
	socks, _ := socksServer(t)
	stream, err := w.client.Import(alice, &nikopb.ImportRequest{GroupId: 1, Input: &nikopb.ImportInput{
		Text: localSocks(socks, "stalls") + "\n" + localSocks(closedPort(t), "dead")}})
	ids := lastOf(t, stream, err).Ids
	set := func(host string, port int, pin string, p *nikoray.Probe) *nikoray.Node {
		t.Helper()
		if _, err := w.u.store.UpdateNode(w.id, func(n *nikoray.Node) bool {
			n.ProfileIDs = map[string]int64{"1": ids[0], "2": ids[1]}
			n.Host, n.DNSName, n.Addrs, n.SubAddrs, n.Subscription.Port, n.Subscription.Pin = host, "", nil, nil, port, pin
			n.Probe = p
			return true
		}); err != nil {
			t.Fatal(err)
		}
		node, err := w.u.store.Node(w.id)
		if err != nil {
			t.Fatal(err)
		}
		return node
	}
	set("127.0.0.1", closedPort(t), "", nil)
	_, channels, err := checked(w.client, alice, w.id)
	if err != nil || len(channels) != 2 {
		t.Fatal(channels, err)
	}
	if stalls := channels[0]; stalls.TcpOk || stalls.StalledAt != 20<<10 {
		t.Error("a download that stops: ", stalls)
	}
	if dead := channels[1]; !strings.Contains(dead.Error, "refused") || strings.Contains(dead.Error, "127.0.0.1") {
		t.Error("a profile whose server is not there: ", dead.Error)
	}

	probes := &nikoray.Probe{V: 1, UDP: true}
	for after, want := range map[string]nikopb.NodeWay_UdpMiss{"20": nikopb.NodeWay_BUSY, "40000": nikopb.NodeWay_SPENT} {
		node := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Retry-After", after)
			rw.WriteHeader(http.StatusTooManyRequests)
		}))
		node.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
		node.StartTLS()
		sum := sha256.Sum256(node.Certificate().RawSubjectPublicKeyInfo)
		way := w.s.nodeWay(context.Background(), w.u, set("127.0.0.1", node.Listener.Addr().(*net.TCPAddr).Port,
			base64.RawURLEncoding.EncodeToString(sum[:]), probes))
		node.Close()
		if way.Carrier != "udp" || way.UdpMiss != want || way.Error != "" {
			t.Errorf("429, Retry-After %s: %v", after, way)
		}
	}
	if way := w.s.nodeWay(context.Background(), w.u, set("node.invalid", closedPort(t), "", probes)); way.Carrier != "" ||
		way.Error != "the node's name was not found" {
		t.Error("a name that is not found: ", way)
	}
	if way := w.s.nodeWay(context.Background(), w.u, set("127.0.0.1", closedPort(t), "", probes)); way.Carrier != "" || way.Error != "" {
		t.Error("a node that is silent: ", way)
	}
}
