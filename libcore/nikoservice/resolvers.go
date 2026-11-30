package nikoservice

import (
	"bufio"
	"bytes"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// The computer's own DNS servers (nikoconf.Input.Resolvers), which a masterdns tunnel whose link leaves its resolvers
// to the client goes through, as the phone's config takes its network's from LinkProperties (RayDnsResolvers).
// Linux: resolv.conf's nameservers, or systemd-resolved's upstream ones where resolv.conf names its stub alone
// (resolvers_unix.go); Windows: those of each adapter up with a gateway, the TUN's not (resolvers_windows.go). The
// build leaves out what its tunnel cannot use (loopback, link-local, the TUN's own).

// nameservers are the addresses of a resolv.conf's nameserver lines, in their order; a comment (# or ;) is none.
func nameservers(data []byte) []string {
	var out []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == "nameserver" {
			out = append(out, fields[1])
		}
	}
	return out
}

// resolvConfResolvers are the nameservers of the resolv.conf at path; where it names systemd-resolved's stub alone
// (127.0.0.53, 127.0.0.54) those of uplink (resolved's own list of its upstream servers,
// /run/systemd/resolve/resolv.conf) where it has any: a query from the tunnel's own socket to the stub would be
// forwarded by resolved. Another loopback resolver (unbound, dnsmasq on 127.0.0.1 or 127.0.1.1) is a cache of its
// own, whose upstream resolved's file does not name: it stays as it is.
func resolvConfResolvers(path, uplink string) []string {
	data, _ := os.ReadFile(path)
	servers := nameservers(data)
	if len(servers) == 0 {
		return nil
	}
	for _, s := range servers {
		if addr, err := netip.ParseAddr(s); err != nil || !slices.Contains(resolvedStub, addr) {
			return servers
		}
	}
	if data, err := os.ReadFile(uplink); err == nil {
		if upstream := nameservers(data); len(upstream) > 0 {
			return upstream
		}
	}
	return servers
}

// resolvedStub are systemd-resolved's stub listeners.
var resolvedStub = []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 53}), netip.AddrFrom4([4]byte{127, 0, 0, 54})}
