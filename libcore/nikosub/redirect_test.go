package nikosub

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// what a server of a test saw of the device's headers
type seen struct {
	mu   sync.Mutex
	last http.Header
}

func (s *seen) handler(redirect func(r *http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to := redirect(r); to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		s.mu.Lock()
		s.last = r.Header.Clone()
		s.mu.Unlock()
		_, _ = w.Write([]byte("ss://YWVzLTEyOC1nY206cGFzcw@192.0.2.1:8388#a"))
	})
}

func (s *seen) device() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for name := range s.last {
		if deviceHeader(name) {
			names = append(names, name)
		}
	}
	return names
}

// The device's headers go with a redirect that stays on the request's origin and not with one that leaves it: another
// port, another host name, and the same host under another scheme.
func TestDeviceHeadersStayOnTheOrigin(t *testing.T) {
	var home, other seen
	target := httptest.NewServer(other.handler(func(*http.Request) string { return "" }))
	defer target.Close()
	targetURL, _ := url.Parse(target.URL)
	var mine *httptest.Server
	mine = httptest.NewServer(home.handler(func(r *http.Request) string {
		switch r.URL.Path {
		case "/same":
			return mine.URL + "/end"
		case "/port":
			return target.URL + "/end"
		case "/host":
			return "http://localhost:" + targetURL.Port() + "/end"
		case "/back":
			// away and back: the second hop is of the request's origin again
			return "http://localhost:" + targetURL.Port() + "/to-mine"
		}
		return ""
	}))
	defer mine.Close()
	// "/to-mine" of the other server goes back to the first one's /end
	target.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/to-mine" {
			http.Redirect(w, r, mine.URL+"/end", http.StatusFound)
			return
		}
		other.handler(func(*http.Request) string { return "" }).ServeHTTP(w, r)
	})
	client := &Client{UserAgent: "test", InstallSecret: "secret"}
	sub := &Subscription{SendHwid: true, Link: mine.URL}
	want := []string{"X-Device-Model", "X-Device-Os", "X-Hwid"}
	for _, c := range []struct {
		path     string
		got      *seen
		wantDev  bool
		describe string
	}{
		{"/same", &home, true, "the same host and port"},
		{"/port", &other, false, "another port"},
		{"/host", &other, false, "another host name"},
		{"/back", &home, true, "away and back to the origin"},
	} {
		c.got.mu.Lock()
		c.got.last = nil
		c.got.mu.Unlock()
		if _, err := client.Fetch(context.Background(), sub, mine.URL+c.path); err != nil {
			t.Fatalf("%s: %v", c.describe, err)
		}
		names := c.got.device()
		if c.wantDev && len(names) != len(want) {
			t.Errorf("%s: the device's headers %v, want %v", c.describe, names, want)
		}
		if !c.wantDev && len(names) != 0 {
			t.Errorf("%s: the device's headers went along: %v", c.describe, names)
		}
		// whatever else the request carried goes on
		c.got.mu.Lock()
		ua := c.got.last.Get("User-Agent")
		c.got.mu.Unlock()
		if ua != "test" {
			t.Errorf("%s: User-Agent %q", c.describe, ua)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"https://p.example/a", "https://p.example/b?x=1", true},
		{"https://p.example/a", "https://P.EXAMPLE:443/b", true},
		{"http://p.example/a", "http://p.example:80/b", true},
		{"https://p.example/a", "http://p.example/a", false},
		{"https://p.example/a", "https://p.example:8443/a", false},
		{"https://p.example/a", "https://q.example/a", false},
		{"https://p.example/a", "https://sub.p.example/a", false},
		{"http://p.example:443/a", "https://p.example/a", false},
	} {
		a, _ := url.Parse(c.a)
		b, _ := url.Parse(c.b)
		if sameOrigin(a, b) != c.same {
			t.Errorf("%s and %s: %v", c.a, c.b, !c.same)
		}
	}
	for name, want := range map[string]bool{"x-hwid": true, "X-Hwid": true, "X-Device-Os": true, "x-device-model": true,
		"X-Ver-Os": true, "X-Hwid-Limit": false, "User-Agent": false, "Authorization": false} {
		if deviceHeader(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
	// ten redirects are the limit, as Go's own
	via := make([]*http.Request, 10)
	if err := checkRedirect(&http.Request{}, via); err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Errorf("the limit: %v", err)
	}
}

// onPath is a plain server's listener that keeps what came to it, as anyone on the path would see it.
type onPath struct {
	net.Listener
	mu    sync.Mutex
	conns int
	read  bytes.Buffer
}

func (l *onPath) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.conns++
	l.mu.Unlock()
	return &onPathConn{Conn: conn, l: l}, nil
}

func (l *onPath) seen() (int, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conns, l.read.String()
}

type onPathConn struct {
	net.Conn
	l *onPath
}

func (c *onPathConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.l.mu.Lock()
	c.l.read.Write(p[:n])
	c.l.mu.Unlock()
	return n, err
}

// A subscription begun on https does not follow a redirect to http on the same host name: the http server gets no
// connection (Go would send the user info's basic authentication and the device's headers in the clear), and the
// error names the schemes and the host, not the user info nor the query. From http to https, and within http, a
// redirect is followed (arngory/niko#251).
func TestRedirectStaysOnHTTPS(t *testing.T) {
	const host = "sub.example.com"
	const body = "ss://YWVzLTEyOC1nY206cGFzcw@192.0.2.1:8388#a"
	plain := httptest.NewUnstartedServer(nil)
	path := &onPath{Listener: plain.Listener}
	plain.Listener = path
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/down":
			http.Redirect(w, r, "http://"+host+"/sub?key=secret", http.StatusMovedPermanently)
		case "/hop":
			http.Redirect(w, r, "https://"+host+"/down", http.StatusFound)
		default:
			_, _ = w.Write([]byte(body))
		}
	}))
	defer secure.Close()
	plain.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/up":
			http.Redirect(w, r, "https://"+host+"/sub", http.StatusFound)
		case "/within":
			http.Redirect(w, r, "/sub", http.StatusFound)
		default:
			_, _ = w.Write([]byte(body))
		}
	})
	plain.Start()
	defer plain.Close()
	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())
	// the same host name on both: https on 443, http on 80
	names := map[string]string{host + ":443": secure.Listener.Addr().String(), host + ":80": plain.Listener.Addr().String()}
	client := &Client{UserAgent: "test", InstallSecret: "secret", Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if to, ok := names[address]; ok {
				address = to
			}
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		DisableKeepAlives: true,
	}}
	sub := &Subscription{SendHwid: true, Link: "https://" + host + "/sub"}
	for _, down := range []string{"/down", "/hop"} {
		conns, read := path.seen()
		_, err := client.Fetch(context.Background(), sub, "https://user:tok@"+host+down)
		if err == nil {
			t.Errorf("%s: followed to http", down)
		} else if message := err.Error(); message != "a redirect from https to http refused ("+host+")" {
			t.Errorf("%s: %q", down, message)
		}
		nowConns, nowRead := path.seen()
		if nowConns != conns {
			t.Errorf("%s: the http server got %d connections", down, nowConns-conns)
		}
		if sent := nowRead[len(read):]; sent != "" {
			t.Errorf("%s: in the clear:\n%s", down, sent)
		}
	}
	for _, up := range []string{"/up", "/within"} {
		response, err := client.Fetch(context.Background(), sub, "http://user:tok@"+host+up)
		if err != nil {
			t.Errorf("%s: %v", up, err)
		} else if response.Body != body {
			t.Errorf("%s: %q", up, response.Body)
		}
	}
}

// The rule itself: a chain that has been on https does not go to http, whatever its first hop; one on http may go to
// https; the error names the schemes and the host alone.
func TestLeavesHTTPS(t *testing.T) {
	chain := func(links ...string) []*http.Request {
		var via []*http.Request
		for _, link := range links {
			u, _ := url.Parse(link)
			via = append(via, &http.Request{URL: u, Header: http.Header{}})
		}
		return via
	}
	for _, c := range []struct {
		links   []string
		refused bool
	}{
		{[]string{"https://p.example/a", "http://p.example/a"}, true},
		{[]string{"https://p.example/a", "http://q.example/a"}, true},
		{[]string{"https://p.example/a", "https://p.example/b", "http://p.example/c"}, true},
		{[]string{"http://p.example/a", "https://p.example/b", "http://p.example/c"}, true},
		{[]string{"https://p.example/a", "https://q.example/a"}, false},
		{[]string{"http://p.example/a", "https://p.example/a"}, false},
		{[]string{"http://p.example/a", "http://q.example/b"}, false},
	} {
		via := chain(c.links...)
		if err := checkRedirect(via[len(via)-1], via[:len(via)-1]); (err != nil) != c.refused {
			t.Errorf("%v: %v", c.links, err)
		}
	}
	via := chain("https://user:tok@p.example/a?key=secret", "http://user:tok@p.example:8080/b?key=secret")
	if err := checkRedirect(via[1], via[:1]); err == nil || err.Error() != "a redirect from https to http refused (p.example:8080)" {
		t.Errorf("the error: %v", err)
	}
}
