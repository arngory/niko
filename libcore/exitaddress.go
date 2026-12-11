package libcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"libcore/exitlookup"

	"github.com/sagernet/sing-box/boxapi"
)

// ExitAddress asks the lookup service [provider] (cloudflare, ipinfo, ipwho, ipapi-co) which address and country the
// connection comes from, through the running core [i]'s final outbound, as the URL test goes: the profile's exit,
// whatever the rules say of the service's host. The service learns the node's address and when it was asked, so the
// app asks only when the user does, after saying so. The answer is JSON (exitlookup.Answer).
func ExitAddress(i *BoxInstance, provider string, timeoutMs int32) (string, error) {
	if i == nil {
		return "", errors.New("the core does not run")
	}
	if !exitlookup.Known(provider) {
		return "", fmt.Errorf("no lookup service %q", provider)
	}
	if timeoutMs <= 0 {
		timeoutMs = 10000
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond
	ctx, cancel := context.WithTimeout(i.ctx, timeout)
	defer cancel()
	// the URL test's dialer (the final outbound), not its client: its 3 s for the TLS handshake and for the answer's
	// headers are too short for a slow profile (a DNS tunnel), the whole timeout is the bound here
	// a redirect away from https is refused (checkRedirect): the answer is the service's
	client := &http.Client{CheckRedirect: checkRedirect, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return boxapi.DialContext(ctx, i.Box, nil, network, address)
		},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		ForceAttemptHTTP2:     true,
	}}
	defer client.CloseIdleConnections()
	answer, err := exitlookup.Lookup(ctx, client, provider)
	if err != nil {
		return "", plainError(err)
	}
	raw, err := json.Marshal(answer)
	return string(raw), err
}
