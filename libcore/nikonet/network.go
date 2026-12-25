// Package nikonet knows the network a computer is in: the interface its default route goes by and the router there, by
// which the user trusts a home network for the direct link of their devices (raycontrol docs/spec/lan-v1.md §3).
package nikonet

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/netip"
	"slices"
)

// Network is where the computer's own traffic goes out, under any VPN of Niko's; the zero one is none.
type Network struct {
	// Interface is the default route's, by the name the system gives it
	Interface string
	// Gateway is its IPv4 router
	Gateway netip.Addr
	// Key is what a trusted network is known by (keyOf); "" where it cannot be told from another: no IPv4 router, or
	// one without a hardware address (another VPN, a modem) or whose address the system does not know yet
	Key string
}

// keyOf names a network by its router: the address, which half the homes share, with the hardware address, which none
// do. A hash, as the list is kept: the phone's (RayLanDirect.fingerprintOf) has no hardware address to take, and its DNS
// servers would say less here.
func keyOf(gateway netip.Addr, hardware net.HardwareAddr) string {
	if !gateway.Is4() || len(hardware) == 0 || !slices.ContainsFunc(hardware, func(b byte) bool { return b != 0 }) {
		return ""
	}
	sum := sha256.Sum256([]byte(gateway.String() + " " + hardware.String()))
	return "g1:" + hex.EncodeToString(sum[:16])
}

// networkAt is the network of an interface with these gateways, in the system's order.
func networkAt(name string, gateways []netip.Addr, hardware func(netip.Addr) net.HardwareAddr) Network {
	n := Network{Interface: name}
	for _, gateway := range gateways {
		if gateway.Is4() && !gateway.IsUnspecified() {
			n.Gateway = gateway
			n.Key = keyOf(gateway, hardware(gateway))
			break
		}
	}
	return n
}
