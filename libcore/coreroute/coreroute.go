// Package coreroute makes a program's own connections through its running sing-box core (the rule-sets' downloads:
// the desktop service's, libcore/nikoservice's rules.go, and the app's, RuleSetFiles through libcore's ThroughCore).
// Each is handed to the core's router as an inbound hands it a connection, so the route rules decide it as they
// decide an app's connection to the same host and port — a direct rule's host directly, a rejected one refused, any
// other through the proxy (route.final) — in proxy mode and in VPN mode alike. Not the core's default outbound alone
// (boxapi.DialContext, which the core's own remote rule-sets take): that is route.final for every host, past the
// rules. Not the local proxy's port: in VPN mode it opens only where the user set it up, and another program may
// listen on it then. Never a plain dial, which goes around the core while a VPN is not up. The connection comes by
// the inbound the caller names, of no listener: a rule by that tag takes it, one by another inbound (the sniff of
// tun-in and mixed-in) or by program does not; it names its host, which the rules match by name, and the outbound
// they chose resolves it as an app's would be.
package coreroute

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

// ErrCoreClosed: the core closed a connection it was handed before it said why.
var ErrCoreClosed = errors.New("the core closed the connection")

// ErrCoreStopped: the core stopped while it was connecting.
var ErrCoreStopped = errors.New("the core stopped")

// coreConn is the core's end of a connection handed to its router. The router tells it that the outbound the rules
// chose has connected (HandshakeSuccess) or why it did not (HandshakeFailure; a rejection, a failed dial), as an
// inbound's client is answered.
type coreConn struct {
	net.Conn
	once   sync.Once
	result chan error
}

func (c *coreConn) report(err error) {
	c.once.Do(func() { c.result <- err })
}

func (c *coreConn) HandshakeSuccess() error {
	c.report(nil)
	return nil
}

func (c *coreConn) HandshakeFailure(err error) error {
	c.report(err)
	return nil
}

// endsWithCore is our end of a connection through a core: closed when the core stops, which does not wait
// for a download to end; its close ends the core's part (cancel).
type endsWithCore struct {
	net.Conn
	stop   func() bool
	cancel context.CancelFunc
}

func (c *endsWithCore) Close() error {
	c.stop()
	err := c.Conn.Close()
	c.cancel()
	return err
}

// Dial connects to address through the running core whose context is core: the connection goes to the core's
// router as one coming in by inbound, which matches the route rules and dials the outbound they chose. Our end once
// that outbound has connected; the error it failed with, a rejection's too. A dial ended by ctx ends the core's dial
// as well.
func Dial(ctx, core context.Context, inbound, network, address string) (net.Conn, error) {
	if !strings.HasPrefix(network, "tcp") {
		return nil, errors.New("through the core: TCP alone")
	}
	if core.Err() != nil {
		return nil, ErrCoreStopped
	}
	router := service.FromContext[adapter.Router](core)
	if router == nil {
		return nil, errors.New("the core has no router")
	}
	destination := M.ParseSocksaddr(address)
	if !destination.IsValid() || destination.Port == 0 {
		return nil, errors.New("through the core: not a host and port")
	}
	ours, theirs := net.Pipe()
	conn := &coreConn{Conn: theirs, result: make(chan error, 1)}
	routeCtx, cancel := context.WithCancel(log.ContextWithNewID(core))
	metadata := adapter.InboundContext{Inbound: inbound, Network: N.NetworkTCP, Destination: destination}
	go router.RouteConnectionEx(routeCtx, conn, metadata, func(err error) {
		if err == nil {
			err = ErrCoreClosed
		}
		conn.report(err)
	})
	var err error
	select {
	case err = <-conn.result:
	case <-ctx.Done():
		err = ctx.Err()
	case <-core.Done():
		err = ErrCoreStopped
	}
	if err != nil {
		cancel()
		ours.Close()
		theirs.Close()
		return nil, err
	}
	// routeCtx stays for the connection's life: until its close, or the core's stop
	stop := context.AfterFunc(core, func() { ours.Close() })
	return &endsWithCore{Conn: ours, stop: stop, cancel: cancel}, nil
}
