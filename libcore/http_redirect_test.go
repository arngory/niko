package libcore

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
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
