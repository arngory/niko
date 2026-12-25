package nikonet

import (
	"net"
	"net/netip"
	"testing"
)

func TestKeyOf(t *testing.T) {
	router, other := net.HardwareAddr{2, 0, 0, 0, 0, 1}, net.HardwareAddr{2, 0, 0, 0, 0, 2}
	home := netip.MustParseAddr("192.168.1.1")
	key := keyOf(home, router)
	if len(key) != len("g1:")+32 || key != keyOf(home, router) {
		t.Fatal(key)
	}
	if key == keyOf(home, other) || key == keyOf(netip.MustParseAddr("192.168.0.1"), router) {
		t.Error("another router's network has the same key")
	}
	for _, unknown := range []string{keyOf(home, nil), keyOf(home, make(net.HardwareAddr, 6)), keyOf(netip.MustParseAddr("fe80::1"), router),
		keyOf(netip.Addr{}, router)} {
		if unknown != "" {
			t.Error("a key of a network that cannot be told from another: ", unknown)
		}
	}
	// IPv6's router and a route of no address are none of it
	n := networkAt("eth0", []netip.Addr{netip.MustParseAddr("fe80::1"), netip.MustParseAddr("0.0.0.0"), home},
		func(netip.Addr) net.HardwareAddr { return router })
	if n != (Network{Interface: "eth0", Gateway: home, Key: key}) {
		t.Errorf("%+v", n)
	}
}
