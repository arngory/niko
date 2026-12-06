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

// A request begun on https stays on it. Go follows a redirect from https to http, and with it the request's own
// headers where the host is the same (it compares the host names, not the schemes): the basic authentication of a
// URL's user info would go in the clear, and the subscription could be anyone's on the way. A redirect from http to
// https, or within http, is followed: a subscription on http stays usable (arngory/niko#251). (libcore's
// http_redirect.go has its own copy of these lines.)

// redirectRefused is a redirect that leaves https. It names the schemes and the host, not the address: its path and
// query, and a user info, may hold a token.
type redirectRefused struct {
	scheme, host string
}

func (e *redirectRefused) Error() string {
	return "a redirect from https to " + e.scheme + " refused (" + e.host + ")"
}

// Is: a refusal is ErrRedirectFromHTTPS, as callers and the fetch's policy name it.
func (e *redirectRefused) Is(target error) bool { return target == ErrRedirectFromHTTPS }

// leavesHTTPS refuses a redirect to next where a request of the chain was on https.
func leavesHTTPS(next *url.URL, via []*http.Request) error {
	if strings.EqualFold(next.Scheme, "https") {
		return nil
	}
	for _, request := range via {
		if strings.EqualFold(request.URL.Scheme, "https") {
			return &redirectRefused{scheme: strings.ToLower(next.Scheme), host: next.Host}
		}
	}
	return nil
}

// plainError is err without the url.Error Go puts around a redirect refused, which names the redirect's whole address.
func plainError(err error) error {
	var refused *redirectRefused
	if errors.As(err, &refused) {
		return refused
	}
	return err
}

// checkRedirect is http.Client.CheckRedirect: Go's own limit of ten redirects, none away from https, and the device's
// headers taken off a request that leaves the origin of the first one.
func checkRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if err := leavesHTTPS(request.URL, via); err != nil {
		return err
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
