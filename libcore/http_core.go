package libcore

import (
	"context"
	"errors"
	"net"

	"libcore/coreroute"
	"libcore/nikoconf"
)

// ThroughCore sends every request of client through the router of i, the running core, as a connection coming in
// (libcore/coreroute, by nikoconf.RuleSetsInbound): by the route rules, as an app's connection through the core to the
// same host goes, in proxy mode and in VPN mode alike; a LAN address with «Local network directly» in VPN mode
// directly, above the rules (the build's rule for RuleSetsInbound), as an app's goes around the VPN's routes to it.
// Never by the local proxy's port, which in VPN mode is closed unless the user opened it (another app may listen there
// then), nor by a plain dial, which goes around the core while the VPN is not up: a core not started, or stopped, fails
// the request. For the app's rule-set downloads (RuleSetFiles).
func ThroughCore(client HTTPClient, i *BoxInstance) error {
	c, ok := client.(*httpClient)
	if !ok {
		return errors.New("not a client of NewHttpClient")
	}
	if i == nil {
		return errors.New("no instance")
	}
	c.h1h2Transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		// held while the router takes the connection: a Close meanwhile cancels the core's context, the dial ends,
		// and only then is the core closed (BoxInstance.hold)
		release, held := i.hold()
		if !held {
			return nil, errors.New("the core is not running")
		}
		defer release()
		return coreroute.Dial(ctx, i.ctx, nikoconf.RuleSetsInbound, network, addr)
	}
	// through the core alone: neither the local SOCKS port nor a direct HTTP/3
	c.trySocks5 = false
	c.requireSocks5 = false
	c.tryH3Direct = false
	return nil
}
