package nikoservice

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"path/filepath"
	"sync"
	"syscall"

	"libcore/raynames"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// What the daemon fetches for a user who does not own it (docs/design/desktop-stage3.md, "Запросы демона за другого
// пользователя"). A subscription's update and a node's registration and subscription are the daemon's connections,
// root's or SYSTEM's, to a host and port the user wrote (a link, an invite), and their answers come back to that
// user. For the daemon's owner they are the owner's own: the core runs the owner's config with the same rights. For
// any other user they follow the TCP ping's policy (tests.go): to addresses out there alone (outThere), never around
// the owner's TUN (no bypass), and none while the owner's core runs (their sockets would go into the owner's TUN and
// through the owner's proxy). Each socket is asked (net.Dialer.Control), with the address it connects to: a
// redirect's, and each address of a name, whatever its lookup answers the second time. Who owns the daemon is asked
// for each socket too: a request of 90 or 120 s goes on as another user's once someone else connects meanwhile.

var (
	// errOthersCore: another user's request while the owner's core runs
	errOthersCore = errors.New("the service's VPN is another user's: update after it stops")
	// errOthersAddress: another user's request to an address that is not out there
	errOthersAddress = errors.New("not fetched for another user than the service's owner: a local address")
)

// othersError is a refusal of another user's request as its status; nil for another error.
func othersError(err error) error {
	switch {
	case errors.Is(err, errOthersCore):
		return status.Error(codes.FailedPrecondition, errOthersCore.Error())
	case errors.Is(err, errOthersAddress):
		return status.Error(codes.PermissionDenied, errOthersAddress.Error())
	}
	return nil
}

// owns: the store is the daemon's owner's (ownsDaemon's owner, by the store: a task goes on without its caller, and
// a timed update has none).
func (s *server) owns(u *user) bool {
	owner := s.daemonOwner
	if owner == nil {
		owner = s.ownerOfDaemon
	}
	who := owner()
	return who != "" && filepath.Base(s.users.home(who)) == u.keySpace
}

// interfaceAddrs are this computer's own addresses (a test's own).
var interfaceAddrs = net.InterfaceAddrs

// ownAddress: an address of one of this computer's interfaces. A global one too: the daemon's connection to it stays
// within the computer, past a firewall's rules for what comes from outside.
func ownAddress(a netip.Addr) bool {
	addrs, err := interfaceAddrs()
	if err != nil {
		// not known: none is taken for another's
		return true
	}
	a = a.Unmap().WithZone("")
	for _, own := range addrs {
		var ip net.IP
		switch own := own.(type) {
		case *net.IPNet:
			ip = own.IP
		case *net.IPAddr:
			ip = own.IP
		}
		if other, ok := netip.AddrFromSlice(ip); ok && other.Unmap() == a {
			return true
		}
	}
	return false
}

// outThere: an address the daemon may connect to for another user than its owner: what such a user may have pinged
// (pingable: global unicast, none of this computer's networks, none reserved), and no address of this computer's own.
func outThere(a netip.Addr) bool {
	return pingable(a) && !ownAddress(a)
}

// othersSocket: a socket for another user than the daemon's owner may connect to address now.
func (s *server) othersSocket(address string) error {
	if s.coreRuns() {
		return errOthersCore
	}
	if to, err := netip.ParseAddrPort(address); err != nil || !outThere(to.Addr()) {
		return errOthersAddress
	}
	return nil
}

// subscriptionControl is asked of each socket of a user's subscription's update: the owner's goes as the system
// routes it (subscriptionOptions), another user's as othersSocket lets it.
func (s *server) subscriptionControl(u *user) func(network, address string, conn syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		if s.owns(u) {
			return nil
		}
		return s.othersSocket(address)
	}
}

// nodeDial is how the daemon's requests to a user's node go: the owner's around the TUN while the core runs
// (bypass), another user's by the system's own route and resolver, as othersSocket lets each socket. What it refused
// first is kept: a node's request tells a socket's error as "the node did not answer". So are the sockets it let
// through: a request that went out by another address of the node is the node's to answer or to fail.
type nodeDial struct {
	control func(network, address string, conn syscall.RawConn) error
	lookup  raynames.Lookup

	mu      sync.Mutex
	refused error
	sent    int
}

func (d *nodeDial) refuse(err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refused == nil {
		d.refused = err
	}
	return err
}

// refusal is the status of what the dial refused another user, nil for nothing: while no socket of the request went
// out. Once one did (a node of an address in this network and one out there), the request's end is the node's own,
// counted and retried as any: told as a refusal it would count no failure, plan no retry and stop no schedule, and
// the node would be knocked at again by every timed round.
func (d *nodeDial) refusal() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sent > 0 {
		return nil
	}
	return othersError(d.refused)
}

func (s *server) nodeDial(u *user) *nodeDial {
	around, lookup := s.bypass()
	d := &nodeDial{}
	// before any lookup and any wait for a knock that is not sent
	if !s.owns(u) && s.coreRuns() {
		d.refused = errOthersCore
	}
	d.control = func(network, address string, conn syscall.RawConn) error {
		if s.owns(u) {
			if err := around(network, address, conn); err != nil {
				return err
			}
		} else if err := s.othersSocket(address); err != nil {
			return d.refuse(err)
		}
		d.mu.Lock()
		d.sent++
		d.mu.Unlock()
		return nil
	}
	d.lookup = func(ctx context.Context, name string) ([]netip.Addr, error) {
		if s.owns(u) {
			return lookup(ctx, name)
		}
		// under the owner's TUN the system's resolver answers FakeIP
		if s.coreRuns() {
			return nil, d.refuse(errOthersCore)
		}
		return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	}
	return d
}
