package nikosub

import (
	"context"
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
