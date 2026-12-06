//go:build !windows

package nikoservice

// systemResolvers are the computer's DNS servers: resolv.conf's, or systemd-resolved's upstream ones behind its stub.
func systemResolvers() []string {
	return resolvConfResolvers("/etc/resolv.conf", "/run/systemd/resolve/resolv.conf")
}

// systemCountry is the country of the daemon's locale (LC_ALL, LC_MESSAGES, LANG), "" where none says one: a service
// started with no locale has none, and the lists' global entries are what it gets.
func systemCountry() string { return envCountry() }
