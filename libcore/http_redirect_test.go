package libcore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/sagernet/sing/protocol/socks/socks5"
)

// The device's headers of a subscription request (RawUpdater: x-hwid, x-device-os, x-ver-os, x-device-model) go with
// a redirect that stays on the request's origin and not with one that leaves it, through the app's http client.
func TestDeviceHeadersStayOnTheOrigin(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]http.Header{}
	record := func(name string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen[name] = r.Header.Clone()
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("other", r)
		_, _ = w.Write([]byte("ok"))
	}))
	defer other.Close()
	otherURL, _ := url.Parse(other.URL)
	var mine *httptest.Server
	mine = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, mine.URL+"/end", http.StatusFound)
		case "/port":
			http.Redirect(w, r, other.URL+"/end", http.StatusFound)
		case "/host":
			http.Redirect(w, r, "http://localhost:"+otherURL.Port()+"/end", http.StatusFound)
		default:
			record("mine", r)
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer mine.Close()
	for _, c := range []struct {
		path, at string
		keeps    bool
	}{
		{"/same", "mine", true},
		{"/port", "other", false},
		{"/host", "other", false},
	} {
		request := NewHttpClient().NewRequest()
		if err := request.SetURL(mine.URL + c.path); err != nil {
			t.Fatal(err)
		}
		request.SetUserAgent("test")
		request.SetHeader("x-hwid", "0123")
		request.SetHeader("x-device-os", "Android")
		request.SetHeader("x-ver-os", "15")
		request.SetHeader("x-device-model", "Pixel")
		if _, err := request.Execute(); err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		mu.Lock()
		got := seen[c.at]
		mu.Unlock()
		for _, name := range []string{"X-Hwid", "X-Device-Os", "X-Ver-Os", "X-Device-Model"} {
			if (got.Get(name) != "") != c.keeps {
				t.Errorf("%s: %s is %q, kept: %v", c.path, name, got.Get(name), c.keeps)
			}
		}
		if got.Get("User-Agent") != "test" {
			t.Errorf("%s: User-Agent %q", c.path, got.Get("User-Agent"))
		}
	}
}

// clearListener is a plain HTTP server's listener that keeps what came to it, as anyone on the path would see it: the
// connections and their bytes.
type clearListener struct {
	net.Listener
	mu    sync.Mutex
	conns int
	read  bytes.Buffer
}

func (l *clearListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.conns++
	l.mu.Unlock()
	return &clearConn{Conn: conn, l: l}, nil
}

// seen: the connections and the bytes so far
func (l *clearListener) seen() (int, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conns, l.read.String()
}

type clearConn struct {
	net.Conn
	l *clearListener
}

func (c *clearConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.l.mu.Lock()
	c.l.read.Write(p[:n])
	c.l.mu.Unlock()
	return n, err
}

// socksProxy is the app's local proxy for a test: SOCKS5 with a user and a password, the names it is asked for
// resolved by names (host:port to a listener's address).
func socksProxy(t *testing.T, names map[string]string) int32 {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				auth, err := socks5.ReadAuthRequest(reader)
				if err != nil || !bytes.Contains(auth.Methods, []byte{socks5.AuthTypeUsernamePassword}) {
					return
				}
				if socks5.WriteAuthResponse(conn, socks5.AuthResponse{Method: socks5.AuthTypeUsernamePassword}) != nil {
					return
				}
				if _, err = socks5.ReadUsernamePasswordAuthRequest(reader); err != nil {
					return
				}
				if socks5.WriteUsernamePasswordAuthResponse(conn, socks5.UsernamePasswordAuthResponse{
					Status: socks5.UsernamePasswordStatusSuccess}) != nil {
					return
				}
				request, err := socks5.ReadRequest(reader)
				if err != nil || request.Command != socks5.CommandConnect {
					return
				}
				address, ok := names[request.Destination.String()]
				if !ok {
					_ = socks5.WriteResponse(conn, socks5.Response{ReplyCode: socks5.ReplyCodeHostUnreachable})
					return
				}
				upstream, err := net.Dial("tcp", address)
				if err != nil {
					_ = socks5.WriteResponse(conn, socks5.Response{ReplyCode: socks5.ReplyCodeConnectionRefused})
					return
				}
				defer upstream.Close()
				if socks5.WriteResponse(conn, socks5.Response{ReplyCode: socks5.ReplyCodeSuccess}) != nil {
					return
				}
				go func() {
					_, _ = io.Copy(upstream, reader)
					upstream.Close()
				}()
				_, _ = io.Copy(conn, upstream)
			}()
		}
	}()
	return int32(listener.Addr().(*net.TCPAddr).Port)
}

// A request begun on https does not follow a redirect to http, through each way the app's client goes (direct, the
// local proxy of RuleSetFiles and the subscriptions, the H3/ECH fallback of a subscription with the service off): the
// list or the subscription on http could be anyone's, and Go would send the URL's user info (basic authentication)
// along in the clear, the host being the same. The http server gets no connection; the error names the schemes and
// the host, not the user info nor the query. From http to https, and within http, a redirect is followed.
func TestRedirectStaysOnHTTPS(t *testing.T) {
	const host = "lists.example.com"
	var mu sync.Mutex
	var authorization string
	plain := httptest.NewUnstartedServer(nil)
	onPath := &clearListener{Listener: plain.Listener}
	plain.Listener = onPath
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/down.srs":
			mu.Lock()
			authorization = r.Header.Get("Authorization")
			mu.Unlock()
			http.Redirect(w, r, "http://"+host+"/x.srs?key=secret", http.StatusMovedPermanently)
		case "/down-ip.srs":
			// the H3/ECH fallback dials the URL's own address: the same host, 127.0.0.1, on the http server's port
			http.Redirect(w, r, "http://"+plain.Listener.Addr().String()+"/x.srs?key=secret", http.StatusMovedPermanently)
		case "/hop.srs":
			http.Redirect(w, r, "https://"+host+"/down.srs", http.StatusFound)
		default:
			_, _ = w.Write([]byte("SRS secure"))
		}
	}))
	defer secure.Close()
	plain.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/up.srs":
			http.Redirect(w, r, "https://"+host+"/x.srs", http.StatusFound)
		case "/up-ip.srs":
			http.Redirect(w, r, secure.URL+"/x.srs", http.StatusFound)
		case "/a.srs":
			http.Redirect(w, r, "/x.srs", http.StatusFound)
		default:
			_, _ = w.Write([]byte("SRS plain"))
		}
	})
	plain.Start()
	defer plain.Close()
	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())
	// the same host name on both: https on 443, http on 80
	names := map[string]string{host + ":443": secure.Listener.Addr().String(), host + ":80": plain.Listener.Addr().String()}
	// the fallback's ECH asks the phone's resolver for the host's keys: one that has none to give (an Android before
	// 10 answers only A and AAAA)
	saved := gLocalDNSTransport
	gLocalDNSTransport = &platformLocalDNSTransport{}
	defer func() { gLocalDNSTransport = saved }()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := int32(closed.Addr().(*net.TCPAddr).Port)
	closed.Close()
	ways := []struct {
		name string
		// base: the address the paths are of, https and http
		https, http string
		client      func() *httpClient
	}{
		{"direct", "https://user:tok@" + host, "http://user:tok@" + host, func() *httpClient {
			c := NewHttpClient().(*httpClient)
			c.h1h2Transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if to, ok := names[address]; ok {
					address = to
				}
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}
			return c
		}},
		{"the local proxy", "https://user:tok@" + host, "http://user:tok@" + host, func() *httpClient {
			// RuleSetFiles.download's client
			c := NewHttpClient().(*httpClient)
			c.ModernTLS()
			c.KeepAlive()
			c.TrySocks5(socksProxy(t, names), "proxy", "secret")
			c.RequireSocks5()
			c.SetTimeout(10_000)
			return c
		}},
		{"the H3/ECH fallback", "https://user:tok@" + secure.Listener.Addr().String(),
			"http://user:tok@" + plain.Listener.Addr().String(), func() *httpClient {
				// RawUpdater.request's client with the service off: its local proxy does not answer
				c := NewHttpClient().(*httpClient)
				c.TrySocks5(closedPort, "proxy", "secret")
				c.TryH3Direct()
				// the H3 attempt finds no server: it gives up within this
				c.SetTimeout(3_000)
				return c
			}},
	}
	for _, way := range ways {
		get := func(link string) (HTTPResponse, error) {
			c := way.client()
			c.tls.RootCAs = roots
			request := c.NewRequest()
			if err := request.SetURL(link); err != nil {
				t.Fatal(err)
			}
			return request.Execute()
		}
		down := "/down.srs"
		if strings.HasPrefix(way.name, "the H3") {
			down = "/down-ip.srs"
		}
		for _, path := range []string{down, "/hop.srs"} {
			if path == "/hop.srs" && strings.HasPrefix(way.name, "the H3") {
				continue
			}
			mu.Lock()
			authorization = ""
			mu.Unlock()
			conns, read := onPath.seen()
			_, err := get(way.https + path)
			if err == nil {
				t.Errorf("%s %s: followed to http", way.name, path)
			} else {
				message := err.Error()
				t.Logf("%s %s: %s", way.name, path, message)
				if !strings.Contains(message, "a redirect from https to http refused") {
					t.Errorf("%s %s: %q does not say why", way.name, path, message)
				}
				for _, secret := range []string{"tok", "secret", "key="} {
					if strings.Contains(message, secret) {
						t.Errorf("%s %s: %q names %q", way.name, path, message, secret)
					}
				}
				if strings.Contains(message, "user") && !strings.HasPrefix(way.name, "the H3") {
					// (the H3 attempt's own failure names the URL as Go does, its password hidden)
					t.Errorf("%s %s: %q names the user", way.name, path, message)
				}
			}
			if path == "/down.srs" {
				mu.Lock()
				got := authorization
				mu.Unlock()
				if !strings.HasPrefix(got, "Basic ") {
					t.Errorf("%s: the https request had no basic authentication: %q", way.name, got)
				}
			}
			nowConns, nowRead := onPath.seen()
			if nowConns != conns {
				t.Errorf("%s %s: the http server got %d connections", way.name, path, nowConns-conns)
			}
			if sent := nowRead[len(read):]; sent != "" {
				t.Errorf("%s %s: in the clear:\n%s", way.name, path, sent)
			}
		}
		// up from http, and within it: followed
		up, within := "/up.srs", "/a.srs"
		if strings.HasPrefix(way.name, "the H3") {
			up = "/up-ip.srs"
		}
		for path, want := range map[string]string{up: "SRS secure", within: "SRS plain"} {
			response, err := get(way.http + path)
			if err != nil {
				t.Errorf("%s %s: %v", way.name, path, err)
				continue
			}
			body, err := response.GetContentString()
			if err != nil || body.Value != want {
				t.Errorf("%s %s: %v %v", way.name, path, body, err)
			}
		}
	}
}

// The rule itself: a chain that has been on https does not go to http, whatever its first hop; one on http may go to
// https; the error names the schemes and the host alone.
func TestCheckRedirectScheme(t *testing.T) {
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
		{[]string{"HTTPS://p.example/a", "http://p.example/a"}, true},
		{[]string{"https://p.example/a", "https://q.example/a"}, false},
		{[]string{"http://p.example/a", "https://p.example/a"}, false},
		{[]string{"http://p.example/a", "http://q.example/b"}, false},
	} {
		via := chain(c.links...)
		next := via[len(via)-1]
		err := checkRedirect(next, via[:len(via)-1])
		if (err != nil) != c.refused {
			t.Errorf("%v: %v", c.links, err)
		}
	}
	via := chain("https://user:tok@p.example/a?key=secret", "http://user:tok@p.example:8080/b?key=secret")
	err := checkRedirect(via[1], via[:1])
	if err == nil || err.Error() != "a redirect from https to http refused (p.example:8080)" {
		t.Errorf("the error: %v", err)
	}
}
