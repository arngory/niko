package nikoservice

import (
	"context"
	"net"

	"libcore/coreroute"
	"libcore/nikoconf"
)

// The daemon's own connections through its running core (slice 11, for the rule-sets' downloads of rules.go):
// libcore/coreroute, by an inbound of their own (nikoconf.RuleSetsInbound), which a rule of the build sends through
// the proxy where only the programs chosen go through Niko and the rest goes direct.

// errCoreStopped: the core stopped while it was connecting.
var errCoreStopped = coreroute.ErrCoreStopped

// dialThroughCore connects to address through the running core whose context is core (coreroute.Dial).
func dialThroughCore(ctx, core context.Context, network, address string) (net.Conn, error) {
	return coreroute.Dial(ctx, core, nikoconf.RuleSetsInbound, network, address)
}
