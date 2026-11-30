package nikoservice

import (
	"bufio"
	"bytes"
	"net/netip"
	"os"
	"strings"
)

// The computer's own DNS servers (nikoconf.Input.Resolvers): on Windows those a masterdns tunnel whose link leaves its
// resolvers to the client goes through, as the phone's config takes its network's from LinkProperties
// (RayDnsResolvers); on Linux those no masterdns resolver may be, since its route leaves the TUN (clientResolvers). Linux: resolv.conf's nameservers, or systemd-resolved's upstream ones where resolv.conf names its
// stub only (resolvers_unix.go); Windows: those of each adapter up with a gateway, the TUN's not (resolvers_windows.go).
// The build leaves out what its tunnel cannot use (loopback, link-local, the TUN's own); a loopback resolver present
// on Linux (a local cache whose upstream is not listed here) has it refuse masterdns in VPN mode.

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

// resolvConfResolvers are the nameservers of the resolv.conf at path; where it names only loopback ones
// (systemd-resolved's stub 127.0.0.53, a local cache) those of uplink (resolved's own list of its upstream servers,
// /run/systemd/resolve/resolv.conf) where it has any: a query from the tunnel's own socket to the stub would be
// forwarded by resolved, through the TUN in VPN mode.
func resolvConfResolvers(path, uplink string) []string {
	data, _ := os.ReadFile(path)
	servers := nameservers(data)
	for _, s := range servers {
		if addr, err := netip.ParseAddr(s); err != nil || !addr.IsLoopback() {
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
