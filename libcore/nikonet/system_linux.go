//go:build !android

package nikonet

import (
	"net"
	"net/netip"

	"github.com/sagernet/netlink"
)

// gatewaysOf and hardwareOf are the core's systemGateways and systemNeighborHardwareAddresses (its
// route/network_environment_linux.go), which it keeps to itself.

func gatewaysOf(index int) []netip.Addr {
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{LinkIndex: index},
		netlink.RT_FILTER_OIF|netlink.RT_FILTER_DST)
	if err != nil {
		return nil
	}
	var gateways []netip.Addr
	for _, route := range routes {
		if gateway, ok := netip.AddrFromSlice(route.Gw); ok {
			gateways = append(gateways, gateway.Unmap())
		}
	}
	return gateways
}

func hardwareOf(index int, gateway netip.Addr) net.HardwareAddr {
	neighbours, err := netlink.NeighList(index, netlink.FAMILY_V4)
	if err != nil {
		return nil
	}
	for _, n := range neighbours {
		if at, ok := netip.AddrFromSlice(n.IP); ok && at.Unmap() == gateway &&
			n.State&(netlink.NUD_INCOMPLETE|netlink.NUD_FAILED) == 0 {
			return n.HardwareAddr
		}
	}
	return nil
}
