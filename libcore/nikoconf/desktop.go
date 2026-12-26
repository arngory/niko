package nikoconf

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"libcore/nikofmt"
)

// A computer's parts of the config (Input.Platform windows or linux), which the app has no branch for: it builds
// Android's alone, where VpnService makes the TUN, routes it and keeps the app's own sockets out of it. On a computer
// the core does that itself (docs/design/desktop-stage3.md §5): the TUN with its routes, the system proxy of proxy
// mode, rules by program. The rest of the config is the phone's.

// The TUN's name: on Windows its network adapter's, as the system lists it; on Linux a tunN-like one (15 bytes at
// most).
const (
	tunNameWindows = "Niko"
	tunNameLinux   = "niko0"
)

// desktopTun is what a computer's TUN has beside the phone's fields. Its addresses stay the phone's: private ones of
// Niko's own (172.19.0.1/28, fdfe:dcba:9876::1/126), its DNS the next one, 172.19.0.2, which dns_mode hijack (the
// default with auto_route) gives the system as the TUN's resolver. No package or uid lists: those are Android's.
func (b *builder) desktopTun(tun object) {
	name := tunNameLinux
	if b.in.Platform == PlatformWindows {
		name = tunNameWindows
	}
	tun["interface_name"] = name
	// the system's default routes into the TUN; the core's own connections leave by the physical interface, as
	// route.auto_detect_interface (every config has it) binds its dialer there
	tun["auto_route"] = true
	// a family the TUN does not carry (IPv6 with IPv6 off) unreachable rather than past the TUN; on Windows also DNS
	// by another interface blocked, which the system's multihomed resolution would leak (the core's own process is
	// let through); on Linux ICMP into the TUN too, which otherwise passes it
	tun["strict_route"] = true
}

// A DNS tunnel's resolvers left to the client: a node's link names none (niko-dns=dnstt;;zone;key,
// masterdns;;zone;method), which the parsers read as "auto" (nikofmt.DefaultSettings).
const dnsTunnelAuto = "auto"

// dnsttDefaultResolver is dnstt's "auto" where no resolver is picked for the network: RayDnsResolvers.DNSTT_DEFAULT,
// the app's default before any pick. A computer picks none.
const dnsttDefaultResolver = "https://common.dot.dns.yandex.net/dns-query"

// yandexResolvers are masterdns's fallback (RayDnsResolvers.YANDEX): its "auto" where the network has no resolver of
// its own to give.
var yandexResolvers = []string{"77.88.8.8", "77.88.8.1"}

// The TUN's own networks (privateVLAN4Client/28, privateVLAN6Client/126): its DNS, 172.19.0.2, is the core's hijack,
// which a system that took it for its resolver while the core ran would list.
var tunNetworks = []netip.Prefix{netip.MustParsePrefix("172.19.0.0/28"), netip.MustParsePrefix("fdfe:dcba:9876::/126")}

// desktopFakeTTL is how long, in seconds, a program may keep an address of FakeDNS (config.go).
const desktopFakeTTL = 10

// maxSystemResolvers caps the computer's own resolvers a tunnel takes: three, as many as resolv.conf's (glibc reads no
// more), a Windows adapter's list cut the same.
const maxSystemResolvers = 3

// maxPublicResolvers caps the lists' resolvers a masterdns tunnel takes after the computer's own (the daemon asks the
// lists for as many).
const maxPublicResolvers = 8

// clientResolvers is ConfigRay.dnsTunnel's resolver for a computer (the app's RayDnsResolvers.resolverFor, the phone's
// alone): a tunnel whose resolver its link left to the client ("auto") gets one here, as the phone's config does;
// one set in the profile stays. The settings' own come first (DnsttResolver, MasterDNSResolvers). dnstt: the app's default (no resolver is picked here by network). masterdns and
// slipstream: the computer's own (Input.Resolvers, masterDNSResolvers), for every profile, as the phone's network's
// for each. Without it the build gave dnstt the resolver "auto", a host of that name, and refused masterdns
// ("resolvers are IPs").
//
// In VPN mode masterdns's queries leave by the physical interface as the core's own connections do: its client's
// sockets are its own, not the core's dialer's, and the core gives them the dialer's binding to the uplink
// (route.auto_detect_interface's default interface; the core fork's embed.Options.Control). No route leaves the TUN
// for them, so no other program's traffic to a resolver passes the TUN, on Windows or Linux, and masterdns runs in
// VPN mode on both, the system's own resolvers too, behind a local cache or not. Until the core did that, its
// resolvers left the TUN's routes (route_exclude_address, every program's DNS to them past the TUN on Linux) and Linux
// refused masterdns in VPN mode.
func (b *builder) clientResolvers(t dnsTunnel) dnsTunnel {
	if !b.desktop || !t.enabled() || nikofmt.KtTrim(t.resolver) != dnsTunnelAuto {
		return t
	}
	settings := &b.in.Settings
	switch t.engine {
	case dnsTunnelDNSTT:
		t.resolver = dnsttDefaultResolver
		if own := nikofmt.KtTrim(settings.DnsttResolver); own != "" && own != dnsTunnelAuto {
			t.resolver = own
		}
	case dnsTunnelMasterDNS:
		if own := settings.ownResolvers(false, math.MaxInt); len(own) > 0 {
			t.resolver = strings.Join(own, "\n")
			break
		}
		t.resolver = strings.Join(masterDNSResolvers(b.in.Resolvers, b.in.PublicResolvers[dnsTunnelMasterDNS]), "\n")
	case dnsTunnelSlipstream:
		if own := settings.ownResolvers(true, maxSlipResolvers); len(own) > 0 {
			t.resolver = strings.Join(own, "\n")
			break
		}
		// masterdns's list, a path each (RayDnsResolvers.slipResolvers: addresses only, maxSlipResolvers at most,
		// which the computer's own three or Yandex's two never pass); its queries leave by the uplink as well, from
		// the core's mapping ports. The phone leaves out the resolvers it measured to pass too little EDNS for the
		// server's packets (dnsprobe-v1); a computer measures none yet
		// the lists' own pick for slipstream (EDNS of 1206 or more) comes after the computer's, cut to what it takes
		t.resolver = strings.Join(slipstreamResolvers(b.in.Resolvers, b.in.PublicResolvers[dnsTunnelSlipstream]), "\n")
	}
	return t
}

// slipstreamResolvers are masterDNSResolvers' list cut to the maxSlipResolvers slipstream takes, a path each.
func slipstreamResolvers(system, public []string) []string {
	list := masterDNSResolvers(system, public)
	if len(list) > maxSlipResolvers {
		list = list[:maxSlipResolvers]
	}
	return list
}

// masterDNSResolvers is RayDnsResolvers.masterdnsResolvers for a computer: its own resolvers over UDP 53 (the
// network's, as the phone's LinkProperties give them), exact addresses only (no prefix, no port), each once, bare,
// the first maxSystemResolvers of them; then the public resolvers of the signed lists (public, the daemon's pick for
// the computer's country: exact addresses, a port where it is not 53, each once), the same filter over them; Yandex's
// only where there is none of either (and never among the lists', as on the phone: they are the fallback alone). Not
// one the queries cannot reach from the tunnel's own sockets, which leave by the physical interface: a loopback
// resolver (systemd-resolved's stub, a local cache: it would resolve the tunnel's queries through the TUN, back into
// the tunnel), a link-local one (the config carries no interface), the TUN's own.
func masterDNSResolvers(system, public []string) []string {
	var out []string
	// add takes a line as an address the tunnel can use, and where ports is set, with a port
	add := func(line string, limit int, ports bool) {
		if len(out) >= limit {
			return
		}
		line = nikofmt.KtTrim(line)
		var port uint16
		addr, err := netip.ParseAddr(strings.Trim(line, "[]"))
		if err != nil && ports {
			var ap netip.AddrPort
			if ap, err = netip.ParseAddrPort(line); err == nil {
				addr, port = ap.Addr(), ap.Port()
			}
		}
		if err != nil {
			return
		}
		addr = addr.Unmap()
		if addr.Zone() != "" || addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() ||
			addr.IsMulticast() || slices.ContainsFunc(tunNetworks, func(p netip.Prefix) bool { return p.Contains(addr) }) {
			return
		}
		text := addr.String()
		if port != 0 && port != 53 {
			text = netip.AddrPortFrom(addr, port).String()
		}
		if !slices.Contains(out, text) && !slices.Contains(yandexResolvers, addr.String()) {
			out = append(out, text)
		}
	}
	for _, line := range system {
		add(line, maxSystemResolvers, false)
	}
	taken := len(out)
	for _, line := range public {
		add(line, taken+maxPublicResolvers, true)
	}
	if len(out) == 0 {
		return slices.Clone(yandexResolvers)
	}
	return out
}

// systemProxy: in proxy mode the local proxy is the system's while the core runs (D-NAV-02), where the settings say
// so (SystemProxyOn). The build does not have the core set it (the mixed inbound's set_system_proxy sets it for the
// user the core runs as, which in the service is SYSTEM or root, and on Linux root with no SUDO_USER refuses it and
// the inbound does not start): it gives it beside the config (Result.SystemProxy), and the daemon has its platform set
// it for its owner (the fork's Host.StartService), as a TUN's platform.http_proxy; ManagedService.SetSystemProxyEnabled
// turns it off and on.
func (b *builder) systemProxy() bool {
	return b.s.SystemProxyOn(b.in.Platform)
}

// SystemProxyOn: the system proxy of proxy mode, for a computer of the platform: the setting, else on Windows on, as
// a desktop client's proxy mode is there, off elsewhere.
func (s *Settings) SystemProxyOn(platform string) bool {
	if s.SystemProxy != nil {
		return *s.SystemProxy
	}
	return platform == PlatformWindows
}

// programMatch is how the core matches a rule's programs (D-RULES-02), each once, in their order: names by
// process_name, which the core holds against the path's last element; full paths, those with a separator, by
// process_path; a rule of both by process_path_regex, as each item of a core rule must match and only within one
// item's list is it either. Nil for none. The core compares them as they are, case included.
//
// Windows knows a program by its name in any case, and people call one without its ".exe": the core sees neither in a
// regular expression, and "chrome" would match nothing with not a word said.
func programMatch(programs []string, windows bool) object {
	var names, paths, either []any
	seen := map[string]bool{}
	anyCase := ""
	if windows {
		anyCase = "(?i)"
		full := make([]string, 0, len(programs))
		for _, p := range programs {
			p = nikofmt.KtTrim(p)
			if p != "" && !strings.ContainsAny(p, `/\.`) {
				p += ".exe"
			}
			full = append(full, p)
		}
		programs = full
	}
	for _, p := range programs {
		if p = nikofmt.KtTrim(p); p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if strings.ContainsAny(p, `/\`) {
			paths = append(paths, p)
			either = append(either, anyCase+"^"+regexp.QuoteMeta(p)+"$")
		} else {
			names = append(names, p)
			either = append(either, anyCase+`(^|[/\\])`+regexp.QuoteMeta(p)+"$")
		}
	}
	switch {
	case len(either) == 0:
		return nil
	case len(paths) == 0:
		return object{"process_name": names}
	case len(names) == 0:
		return object{"process_path": paths}
	}
	return object{"process_path_regex": either}
}

// programsRule is the rule of the programs chosen to go through Niko or not (D-RULES-06), the first of the rules, as
// the phone's per-app proxy is ahead of them all: those of Programs through the proxy where only they go through it
// (ProgramsOnly, and the rest direct: programsOnly), else direct (ProgramsExcept). Nil for all programs, or for none
// chosen.
func (b *builder) programsRule() *Rule {
	if !b.desktop || b.s.ProgramsMode == ProgramsAll {
		return nil
	}
	programs := strings.Split(b.s.Programs, "\n")
	if programMatch(programs, false) == nil {
		return nil
	}
	rule := &Rule{Name: "programs", Enabled: true, Programs: programs, Outbound: -1}
	if b.s.ProgramsMode == ProgramsOnly {
		rule.Outbound = 0
	}
	return rule
}

// programsOnly: only the programs chosen go through Niko, everything else direct, its DNS too.
func (b *builder) programsOnly() bool {
	return !b.forTest && b.programsRule() != nil && b.s.ProgramsMode == ProgramsOnly
}

// putPrograms puts a rule's programs (programMatch) into a route or DNS rule.
func putPrograms(r object, match object) {
	for k, v := range match {
		r[k] = append([]any(nil), v.([]any)...)
	}
}

// icmpThroughNode: a naive outbound of a node that pings for its clients (icmp=1 in the link, raycontrol icmp-v1) gets
// its ICMP port (the core's option icmp). The phone's setting (icmpThroughNode, off by default): with the port the
// TUN's echo requests go to the node, where the TUN would answer them itself. A computer's proxy mode has no TUN to
// change the pings of, and the port is the only way a ping goes through the profile there (NikoService's Ping, with
// no privileges): always there, and idle until asked. In a computer's VPN mode the setting decides, as on the phone.
func (b *builder) icmpThroughNode() bool {
	return b.s.IcmpThroughNode || (b.desktop && !b.isVPN && !b.forTest)
}

// DesktopSettings are a computer's defaults (nikostore's settings.json holds what the user changed over them): the
// app's, but in proxy mode, which needs no privileges of the daemon's. The system's proxy is the platform's default
// (SystemProxyOn).
func DesktopSettings() Settings {
	s := DefaultSettings()
	s.ServiceMode = ModeProxy
	s.DnsttResolver, s.MasterDNSResolvers = dnsTunnelAuto, dnsTunnelAuto
	s.AutoSwitch, s.ProfileTraffic = true, true
	return s
}

// CheckDnsttResolver and CheckMasterDNSResolvers are the errors the build would give for the settings of the DNS
// tunnels' resolvers; nil for "auto" and for what it takes.
func CheckDnsttResolver(text string) error {
	if text == dnsTunnelAuto {
		return nil
	}
	// what the core reads of it (its transport/dnstt, ParseResolver): a host, and a port that is one
	raw := text
	if !strings.Contains(raw, "://") {
		raw = "udp://" + raw
	}
	u, err := url.Parse(raw)
	if !dnsttResolver.MatchString(text) || err != nil || u.Hostname() == "" || u.Port() != "" && !isPort(u.Port()) {
		return errors.New("auto, https://…, tls://host, tcp://host or udp://host")
	}
	return nil
}

func isPort(text string) bool {
	port, err := strconv.ParseUint(text, 10, 16)
	return err == nil && port > 0
}

// checkMasterDNSResolver: whether the core takes a line of MasterDnsVPN's resolvers. It leaves out one that it does not
// (its internal/config, LoadClientResolvers), and with none left the tunnel does not start.
func checkMasterDNSResolver(line string) bool {
	if !masterDNSResolver.MatchString(line) {
		return false
	}
	host := line
	if _, err := netip.ParseAddr(line); err != nil {
		if i := strings.LastIndexByte(line, ':'); i >= 0 && (line[0] == '[' || strings.Count(line, ":") == 1) {
			if !isPort(line[i+1:]) {
				return false
			}
			host = strings.TrimSuffix(strings.TrimPrefix(line[:i], "["), "]")
		}
	}
	if !strings.Contains(host, "/") {
		_, err := netip.ParseAddr(host)
		return err == nil
	}
	network, err := netip.ParsePrefix(host)
	return err == nil && network.Addr().BitLen()-network.Bits() <= 16 // 65536 addresses at most
}

func CheckMasterDNSResolvers(text string) error {
	if nikofmt.KtTrim(text) == dnsTunnelAuto {
		return nil
	}
	list := dnsTunnel{resolver: text}.resolvers()
	if len(list) == 0 {
		return errors.New("auto, or an address a line")
	}
	for _, line := range list {
		if !checkMasterDNSResolver(line) {
			return fmt.Errorf("%q is not an address", line)
		}
	}
	return nil
}

// ownResolvers are the user's for MasterDnsVPN and slipstream (exact: the latter's, which takes no networks), at most
// limit of them; none where they are left to the build.
func (s *Settings) ownResolvers(exact bool, limit int) []string {
	if text := nikofmt.KtTrim(s.MasterDNSResolvers); text == "" || text == dnsTunnelAuto {
		return nil
	}
	var out []string
	for _, line := range (dnsTunnel{resolver: s.MasterDNSResolvers}).resolvers() {
		if len(out) < limit && (!exact || slipResolver.MatchString(line)) {
			out = append(out, line)
		}
	}
	return out
}

// CheckDNS is the error the build would give for a DNS setting (remoteDns, directDns): its servers a line each, "#" a
// comment, each read as the build reads the one it takes; nil where it takes them.
func CheckDNS(text string) error {
	lines := dnsLines(text)
	if len(lines) == 0 {
		return errors.New("no DNS server")
	}
	for _, line := range lines {
		if _, err := dnsServerFromAddress(line, "dns", nil, nil); err != nil {
			return err
		}
	}
	return nil
}
