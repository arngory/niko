//go:build !windows

package nikoservice

// systemResolvers are the computer's DNS servers: resolv.conf's, or systemd-resolved's upstream ones behind its stub.
func systemResolvers() []string {
	return resolvConfResolvers("/etc/resolv.conf", "/run/systemd/resolve/resolv.conf")
}
