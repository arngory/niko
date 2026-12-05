package nikosub

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// A subscription's request tells the device to the provider by headers (x-hwid, x-device-os, x-device-model, and on
// the phone x-ver-os). Go copies a request's own headers to each redirect it follows, to any host: a provider's
// redirect (or the one of whoever sits on its path, over http) would take the device's id to a host the user never
// gave it. They go with the redirect only where it stays on the origin of the request: the same scheme, host and port.
// (libcore's http.go does the same for the app's requests, with its own copy of these lines.)

// deviceHeader is a header that tells the device.
func deviceHeader(name string) bool {
	name = strings.ToLower(name)
	return name == "x-hwid" || name == "x-ver-os" || strings.HasPrefix(name, "x-device-")
}

func originPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// sameOrigin: the same scheme, host and port (the default port of the scheme where a URL names none).
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) &&
		originPort(a) == originPort(b)
}

// checkRedirect is http.Client.CheckRedirect: Go's own limit of ten redirects, and the device's headers taken off a
// request that leaves the origin of the first one.
func checkRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if !sameOrigin(request.URL, via[0].URL) {
		for name := range request.Header {
			if deviceHeader(name) {
				delete(request.Header, name)
			}
		}
	}
	return nil
}
