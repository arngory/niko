package raysub

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sagernet/sing-box/protocol/knock"
)

// What a node's answer other than its subscription means to Fetch: busy (429) and an answer that broke off inside the
// pinned TLS, told from a port that stayed closed.

// dials counts what a request dials: the subscription's port (a GET's connection) and the rest (the knocks).
type dials struct {
	port         string
	gets, knocks atomic.Int32
}

// countDials counts the dials of n's request from now on (its socket control sees each).
func countDials(n *node) *dials {
	d := &dials{port: strconv.Itoa(n.request.Port)}
	n.request.Control = func(_, address string, _ syscall.RawConn) error {
		if _, port, _ := net.SplitHostPort(address); port == d.port {
			d.gets.Add(1)
		} else {
			d.knocks.Add(1)
		}
		return nil
	}
	return d
}

const second = "127.0.0.2"

// twoAddresses gives n's request the node's name with two addresses, both the answer of its lookup, and the knock
// that a v2 may follow (spa-v3 §6 p. 3): every way Fetch has to ask again.
func twoAddresses(t *testing.T, n *node) {
	t.Helper()
	n.request.Host, n.request.Addrs = "n3kq7p.example.com", []string{"127.0.0.1", second}
	n.request.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr(second)}, nil
	}
	n.request.SPA.Versions = []int{2, 3}
	if !knock.KnocksV3(n.request.SPA, "127.0.0.1") {
		t.Fatal("the test's knock is not v3: no v2 would follow it")
	}
}

// listenSecond is the node's port at its second address; the test is skipped where the system has none such.
func listenSecond(t *testing.T, port int) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(second, strconv.Itoa(port)))
	if err != nil {
		t.Skipf("no %s to listen at: %v", second, err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// serveSecond: n's server at its second address too.
func serveSecond(t *testing.T, n *node) {
	t.Helper()
	l := listenSecond(t, n.request.Port)
	go n.server.Config.Serve(tls.NewListener(l, n.server.TLS))
}

// closesAfterTLS puts in n's place, at each of hosts, a listener that completes the TLS with the node's key and ends
// the connection there; the counts are of the handshakes completed, by host.
func closesAfterTLS(t *testing.T, n *node, hosts ...string) []*atomic.Int32 {
	t.Helper()
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Close() })
	n.request.Port = first.Addr().(*net.TCPAddr).Port
	var counts []*atomic.Int32
	for _, host := range hosts {
		l := first
		if host != "127.0.0.1" {
			l = listenSecond(t, n.request.Port)
		}
		count := &atomic.Int32{}
		counts = append(counts, count)
		go func() {
			for {
				raw, err := l.Accept()
				if err != nil {
					return
				}
				conn := tls.Server(raw, n.server.TLS)
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				if conn.Handshake() == nil {
					count.Add(1)
				}
				conn.Close()
			}
		}()
	}
	return counts
}

func http2Node(n *node) { n.server.EnableHTTP2 = true }

// 429 is the node's answer: one knock and one request in all, with every carrier, a second address and the v2 round
// there to ask again; the node's Retry-After in the error, 30 s for none or one that is not whole seconds. The app
// reads the wait from the error's text.
func TestNekoSubscriptionBusy(t *testing.T) {
	for name, setup := range map[string][]func(*node){"HTTP/1.1": nil, "HTTP/2": {http2Node}} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, setup...)
			serveSecond(t, n)
			twoAddresses(t, n)
			var retryAfter atomic.Value
			retryAfter.Store("7")
			var proto atomic.Int32
			n.sub = func(w http.ResponseWriter, r *http.Request) {
				proto.Store(int32(r.ProtoMajor))
				if header := retryAfter.Load().(string); header != "" {
					w.Header().Set("Retry-After", header)
				}
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "busy: retry later", http.StatusTooManyRequests)
			}
			dialed := countDials(n)
			result, err := Fetch(context.Background(), n.request)
			var busy *BusyError
			if result != nil || !errors.As(err, &busy) || busy.RetryAfter != 7*time.Second {
				t.Fatalf("%v %v, want busy for 7 s", result, err)
			}
			if errors.Is(err, ErrNoAnswer) || errors.Is(err, ErrBroken) {
				t.Fatalf("busy is neither a closed port nor a broken answer: %v", err)
			}
			if err.Error() != "raycontrol subscription: the node is busy, retry after 7 s" {
				t.Fatalf("the app reads the wait from %q", err)
			}
			if n.requests.Load() != 1 || dialed.knocks.Load() != 1 || dialed.gets.Load() != 1 {
				t.Fatalf("%d requests, %d knocks, %d connections, want one of each", n.requests.Load(),
					dialed.knocks.Load(), dialed.gets.Load())
			}
			if (proto.Load() == 2) != (name == "HTTP/2") {
				t.Fatalf("asked over HTTP/%d", proto.Load())
			}
			for header, want := range map[string]time.Duration{
				"":                              30 * time.Second,
				"Fri, 05 Dec 2026 10:00:00 GMT": 30 * time.Second,
				"soon":                          30 * time.Second,
				"0":                             30 * time.Second,
				"-5":                            30 * time.Second,
				" 12 ":                          12 * time.Second,
				"99999999999999":                24 * time.Hour,
			} {
				retryAfter.Store(header)
				if _, err = Fetch(context.Background(), n.request); !errors.As(err, &busy) || busy.RetryAfter != want {
					t.Fatalf("Retry-After %q: %v, want busy for %v", header, err, want)
				}
			}
		})
	}
}

// A connection that completed the pinned TLS and ended before the answer's start: the node is there, so one knock
// and one request at each address and no more (no other carrier, no v2 round), and the error is ErrBroken.
func TestNekoSubscriptionBrokenBeforeTheAnswer(t *testing.T) {
	n := newNode(t)
	handshakes := closesAfterTLS(t, n, "127.0.0.1", second)
	twoAddresses(t, n)
	dialed := countDials(n)
	_, err := Fetch(context.Background(), n.request)
	if !errors.Is(err, ErrBroken) || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("got %v, want ErrBroken", err)
	}
	if handshakes[0].Load() != 1 || handshakes[1].Load() != 1 || dialed.knocks.Load() != 2 || dialed.gets.Load() != 2 {
		t.Fatalf("%d and %d connections, %d knocks, want one at each address", handshakes[0].Load(),
			handshakes[1].Load(), dialed.knocks.Load())
	}
}

// The broken answer of one address is what Fetch tells when the next address stays closed (every carrier tried
// there): the node is there, and the clock hint of a closed port would mislead.
func TestNekoSubscriptionBrokenThenClosed(t *testing.T) {
	n := newNode(t)
	handshakes := closesAfterTLS(t, n, "127.0.0.1")
	twoAddresses(t, n)
	// v2 alone: one round at the closed address is enough here
	n.request.SPA.Versions = nil
	dialed := countDials(n)
	_, err := Fetch(context.Background(), n.request)
	if !errors.Is(err, ErrBroken) || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("got %v, want ErrBroken", err)
	}
	// the closed address: each of its carriers, as before
	carriers := int32(len(n.request.SPA.FetchCarriers()))
	if handshakes[0].Load() != 1 || dialed.knocks.Load() != 1+carriers || dialed.gets.Load() != 1+carriers {
		t.Fatalf("%d connections at the first address, %d knocks and %d requests in all, want 1 and %d of each",
			handshakes[0].Load(), dialed.knocks.Load(), dialed.gets.Load(), 1+carriers)
	}
}

// An answer cut short after its headers, and an HTTP/2 stream the node reset: ErrBroken, one request at each address.
func TestNekoSubscriptionBrokenAnswer(t *testing.T) {
	cut := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"payload":"`))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	reset := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	for name, c := range map[string]struct {
		setup []func(*node)
		sub   http.HandlerFunc
		proto int32
	}{
		"a body cut short, HTTP/1.1": {nil, cut, 1},
		"a body cut short, HTTP/2":   {[]func(*node){http2Node}, cut, 2},
		"no answer's start":          {nil, reset, 1},
		"a stream reset":             {[]func(*node){http2Node}, reset, 2},
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, c.setup...)
			serveSecond(t, n)
			twoAddresses(t, n)
			var proto atomic.Int32
			n.sub = func(w http.ResponseWriter, r *http.Request) {
				proto.Store(int32(r.ProtoMajor))
				c.sub(w, r)
			}
			dialed := countDials(n)
			_, err := Fetch(context.Background(), n.request)
			if !errors.Is(err, ErrBroken) || errors.Is(err, ErrNoAnswer) {
				t.Fatalf("got %v, want ErrBroken", err)
			}
			if proto.Load() != c.proto {
				t.Fatalf("asked over HTTP/%d", proto.Load())
			}
			if n.requests.Load() != 2 || dialed.knocks.Load() != 2 || dialed.gets.Load() != 2 {
				t.Fatalf("%d requests, %d knocks, %d connections, want one at each address", n.requests.Load(),
					dialed.knocks.Load(), dialed.gets.Load())
			}
		})
	}
}

// A key that is not the pinned one stays its own case: the TLS did not complete, so it is not a broken answer, and
// no other carrier is knocked with (as before).
func TestNekoSubscriptionPinIsNotBroken(t *testing.T) {
	n := newNode(t)
	n.request.Pin = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	dialed := countDials(n)
	_, err := Fetch(context.Background(), n.request)
	if !errors.Is(err, errPin) || errors.Is(err, ErrBroken) || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("got %v, want the pin's error", err)
	}
	if n.requests.Load() != 0 || dialed.knocks.Load() != 1 || dialed.gets.Load() != 1 {
		t.Fatalf("%d requests, %d knocks, %d connections", n.requests.Load(), dialed.knocks.Load(), dialed.gets.Load())
	}
}

// The caller that gives up while the answer is awaited gets its own error, not a word about the node.
func TestNekoSubscriptionCallerGivesUp(t *testing.T) {
	n := newNode(t)
	ctx, cancel := context.WithCancel(context.Background())
	n.sub = func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}
	_, err := Fetch(ctx, n.request)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrBroken) || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("got %v, want the caller's own", err)
	}
}
