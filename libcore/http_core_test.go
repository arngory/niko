package libcore

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// counted is a server that counts what it was asked, by path.
type counted struct {
	mu   sync.Mutex
	hits map[string]int
}

func (c *counted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.hits[r.URL.Path]++
	c.mu.Unlock()
	w.Write([]byte("SRS\x01list"))
}

func (c *counted) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits[path]
}

// The app's rule-set downloads through the running core (ThroughCore): by its route rules — a host a rule sends
// directly is asked directly, any other through the proxy (here a SOCKS outbound to the core's own inbound, which
// stands for the proxy's server and connects to far) — and never otherwise: a core not started yet, or stopped, fails
// the request with nothing asked, where a plain dial would have gone around it.
func TestThroughCore(t *testing.T) {
	here := &counted{hits: map[string]int{}}
	far := &counted{hits: map[string]int{}}
	hereWeb := httptest.NewTLSServer(here)
	defer hereWeb.Close()
	farWeb := httptest.NewTLSServer(far)
	defer farWeb.Close()
	port := hereWeb.Listener.Addr().(*net.TCPAddr).Port
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	socks := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	instance := startTestBox(t, fmt.Sprintf(`{
		"log": {"level": "error"},
		"inbounds": [{"type": "mixed", "tag": "far-in", "listen": "127.0.0.1", "listen_port": %d}],
		"outbounds": [
			{"type": "socks", "tag": "proxy", "server": "127.0.0.1", "server_port": %d},
			{"type": "direct", "tag": "bypass"}
		],
		"route": {
			"rules": [
				{"inbound": ["far-in"], "action": "route", "outbound": "bypass",
					"override_address": "127.0.0.1", "override_port": %d},
				{"ip_cidr": ["127.0.0.0/8"], "outbound": "bypass"}
			],
			"final": "proxy"
		}
	}`, socks, socks, farWeb.Listener.Addr().(*net.TCPAddr).Port))
	get := func(url string) error {
		t.Helper()
		client := NewHttpClient()
		if err := ThroughCore(client, instance); err != nil {
			t.Fatal(err)
		}
		request := client.NewRequest()
		request.AllowInsecure()
		if err := request.SetURL(url); err != nil {
			t.Fatal(err)
		}
		response, err := request.Execute()
		if err == nil {
			_, err = response.GetContent()
		}
		return err
	}

	// not started yet (the service connecting): nothing asked
	if err := get(fmt.Sprintf("https://127.0.0.1:%d/early.srs", port)); err == nil || here.count("/early.srs") != 0 {
		t.Fatalf("before the start: %v, asked %d times", err, here.count("/early.srs"))
	}
	instance.access.Lock()
	instance.state = 1
	instance.access.Unlock()
	if err := get(fmt.Sprintf("https://example.com:%d/proxied.srs", port)); err != nil {
		t.Fatal(err)
	}
	if err := get(fmt.Sprintf("https://127.0.0.1:%d/direct.srs", port)); err != nil {
		t.Fatal(err)
	}
	if got := [4]int{here.count("/proxied.srs"), far.count("/proxied.srs"), here.count("/direct.srs"),
		far.count("/direct.srs")}; got != [4]int{0, 1, 1, 0} {
		t.Fatalf("proxied here %d, behind the proxy %d; direct here %d, behind the proxy %d", got[0], got[1], got[2],
			got[3])
	}
	// stopped: nothing asked
	instance.Close()
	err = get(fmt.Sprintf("https://127.0.0.1:%d/late.srs", port))
	if err == nil || here.count("/late.srs") != 0 || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("after the stop: %v, asked %d times", err, here.count("/late.srs"))
	}
}
