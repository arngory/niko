package nikoconf

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"libcore/nikofmt"
)

// slipstream (raycontrol slipstream-v1): QUIC over DNS by a client that is a process of its own, as the app builds
// it (DnsTunnel.kt's slipstream parts, ConfigBuilder.kt's slipstream branch of the chain). The hop dials the client's
// listener on 127.0.0.1; the client's queries go to the core's mapping ports, a direct inbound per resolver, and leave
// through the core's own sockets: outside the VPN on a phone, by the uplink and not into the TUN on a computer. The
// build gives the clients to run beside the config (Result.Slipstream); who starts the core starts them
// (libcore/nikoservice's slipstream.go, the app's BoxInstance).

const (
	// a query's name under the zone must hold the dnsauth field and a QUIC packet of 64 bytes, the least the server
	// takes: 134 characters with the field, 148 without (DnsTunnel.SLIPSTREAM_MAX_ZONE, SLIPSTREAM_MAX_ZONE_OPEN)
	slipstreamMaxZone     = 134
	slipstreamMaxZoneOpen = 148
	// a path each: the client's multipath adds them up (DnsTunnel.MAX_SLIP_RESOLVERS)
	maxSlipResolvers = 4
	// SlipstreamKeyEnv is the client's environment variable of dnsauth's key (64 hex digits): the only way the key
	// reaches the client, never an argument, which every user of the machine may read
	SlipstreamKeyEnv = "SLIPSTREAM_DNSAUTH_KEY"
	// the client's environment variables of the node's identifying values (arngory/slipstream from 4907355, branch niko):
	// the zone, the pin of the server's key, the ALPN and the server name. They are not arguments either: every user
	// of the machine reads a process's arguments (/proc/<pid>/cmdline, ps)
	SlipstreamDomainEnv = "SLIPSTREAM_DOMAIN"
	SlipstreamPinEnv    = "SLIPSTREAM_PIN"
	SlipstreamALPNEnv   = "SLIPSTREAM_ALPN"
	SlipstreamSNIEnv    = "SLIPSTREAM_SNI"
)

// SlipstreamNodeEnv are the names of the node's values in a client's environment (the four above): the only
// variables a launch's Env may hold.
var SlipstreamNodeEnv = []string{SlipstreamDomainEnv, SlipstreamPinEnv, SlipstreamALPNEnv, SlipstreamSNIEnv}

var (
	slipPin  = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	slipALPN = regexp.MustCompile(`^[!-~]{1,255}$`)
	// a name, its last label starting with a letter (an SNI is never an address)
	slipSNI = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	// a resolver the client reaches through the core: an IPv4 or bracketed IPv6 address, a port if not 53
	slipResolver = regexp.MustCompile(`^([0-9]{1,3}(\.[0-9]{1,3}){3}(:[0-9]{1,5})?|\[[0-9a-fA-F:]+\](:[0-9]{1,5})?|[0-9a-fA-F:]*:[0-9a-fA-F:]+)$`)
)

// SlipstreamLaunch is a slipstream client to run with the config (ConfigBuildResult.SlipstreamLaunch): its arguments,
// none of the node's values among them (they are in Env), and the port it listens on, 127.0.0.1's. The app's launch
// carries dnsauth's key in its environment; here the launch names whose key it is (DNSAuth), and who runs the client
// derives it and puts it into the client's environment (SlipstreamKeyEnv): the build holds no key, and a launch kept
// on the disk holds none.
type SlipstreamLaunch struct {
	Args      []string `json:"args"`
	LocalPort int      `json:"local_port"`
	// Env: the node's values for the client's environment (SlipstreamNodeEnv), name to value, not its arguments: a
	// client before arngory/slipstream 4907355 (branch niko) reads them as arguments only
	Env map[string]string `json:"env,omitempty"`
	// DNSAuth: the client signs its queries by dnsauth-v2 (its --dnsauth) with the key of this node's device for
	// this service; nil: unsigned
	DNSAuth *SlipstreamAuth `json:"dnsauth,omitempty"`
}

// SlipstreamAuth names dnsauth's key (dnsauth-v1 §2): the device's key at the node, for the service.
type SlipstreamAuth struct {
	NodeID    string `json:"node_id"`
	ServiceID int    `json:"service_id"`
}

// EnvNames are the names of the environment variables the client gets beside its arguments, as the app's
// SlipstreamLaunch.env has them; never their values.
func (l SlipstreamLaunch) EnvNames() []string {
	names := []string{}
	for name := range l.Env {
		names = append(names, name)
	}
	if l.DNSAuth != nil {
		names = append(names, SlipstreamKeyEnv)
	}
	slices.Sort(names)
	return names
}

// slipNodeOptions are the client's options whose values name the node or its zone: the zone, the pin of the server's
// key, and the ALPN and the server name, which the node draws for its service (slipstream-v1: no other service has
// the pair). -d is --domain's short form. The build gives none of them as arguments any more (slipstreamEnv); the
// log's redaction stays for a launch kept by an older build, and for any that still appears.
var slipNodeOptions = []string{"--domain", "-d", "--pin", "--alpn", "--sni"}

// SlipstreamArgsForLog are a client's arguments as a log shows them: the value of each option that names the node
// or its zone (slipNodeOptions) is <secret>, as rubench writes what could tell the node, in each form the client
// reads ("--domain=v", "--domain v", "-dv"); the rest (the listener, the resolvers, which are the core's mapping
// ports on 127.0.0.1, dnsauth's switch and the clock's offset) as they are.
func SlipstreamArgsForLog(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, _, valued := strings.Cut(arg, "=")
		switch {
		case !slices.Contains(slipNodeOptions, name):
			if strings.HasPrefix(arg, "-d") && !strings.HasPrefix(arg, "--") {
				arg = "-d<secret>"
			}
		case valued:
			arg = name + "=<secret>"
		case i+1 < len(args):
			out = append(out, arg)
			i++
			arg = "<secret>"
		}
		out = append(out, arg)
	}
	return out
}

// SlipstreamNodeValues are the values of a client's arguments that name the node or its zone (slipNodeOptions), for
// whoever shows the client's own output to hide them there as well.
func SlipstreamNodeValues(args []string) []string {
	var values []string
	for i := 0; i < len(args); i++ {
		name, value, valued := strings.Cut(args[i], "=")
		switch {
		case slices.Contains(slipNodeOptions, name) && valued:
		case slices.Contains(slipNodeOptions, name) && i+1 < len(args):
			i++
			value = args[i]
		case strings.HasPrefix(args[i], "-d") && !strings.HasPrefix(args[i], "--"):
			value = args[i][2:]
		default:
			continue
		}
		if value != "" {
			values = append(values, value)
		}
	}
	return values
}

func (t dnsTunnel) alpn() string { return substringBefore(t.tls, ";") }
func (t dnsTunnel) sni() string  { return substringAfterOr(t.tls, ";", "") }

// authVersion is dnsauth's version, 2 for "v2;…", else 1 (where authNode is on).
func (t dnsTunnel) authVersion() int {
	if strings.HasPrefix(t.auth, "v2;") {
		return 2
	}
	return 1
}

// maxSlipstreamZone is the longest slipstream zone: the dnsauth field takes room in every query name.
func (t dnsTunnel) maxSlipstreamZone() int {
	if _, auth := t.authNode(); auth {
		return slipstreamMaxZone
	}
	return slipstreamMaxZoneOpen
}

// validateSlipstream is validate's slipstream branch, the zones' names checked before it.
func (t dnsTunnel) validateSlipstream() string {
	domains, resolvers := t.domains(), t.resolvers()
	badResolver := false
	for _, r := range resolvers {
		badResolver = badResolver || !slipResolver.MatchString(r)
	}
	_, auth := t.authNode()
	switch {
	case len(domains) != 1:
		return "DNS tunnel: slipstream takes one zone"
	case len(t.spareZones()) > 0:
		return "DNS tunnel: slipstream has no spare zones"
	case len(domains[0]) > t.maxSlipstreamZone():
		return fmt.Sprintf("DNS tunnel: slipstream's zone is %d characters at most (a query must hold a packet)",
			t.maxSlipstreamZone())
	case len(resolvers) == 0:
		return "DNS tunnel: no resolvers, one IP per line"
	case len(resolvers) > maxSlipResolvers:
		return fmt.Sprintf("DNS tunnel: slipstream takes %d resolvers at most", maxSlipResolvers)
	case badResolver:
		return "DNS tunnel: slipstream resolvers are IP addresses, with an optional :port"
	case !slipPin.MatchString(t.key):
		return "DNS tunnel: slipstream's pin is the SHA-256 of the server's key in base64url"
	case !slipALPN.MatchString(t.alpn()):
		return "DNS tunnel: slipstream's ALPN is missing"
	case !slipSNI.MatchString(t.sni()):
		return "DNS tunnel: slipstream's server name is a name, like cdn.example.net"
	// the node's front takes dnsauth-v2 only (slipstream-v1 §2)
	case auth && t.authVersion() != 2:
		return "DNS tunnel: slipstream signs by dnsauth-v2 only"
	}
	return ""
}

// slipResolverAddress is a resolver of slipstream's as host and port.
type slipResolverAddress struct {
	host string
	port int
}

// slipResolvers are slipstream's resolvers as host and port (DnsTunnel.slipResolvers): an IPv6 address bare, 53 when
// no port is given.
func (t dnsTunnel) slipResolvers() []slipResolverAddress {
	port := func(text string) int {
		if n, ok := nikofmt.KtToIntOrNull(text); ok {
			return n
		}
		return 53
	}
	var out []slipResolverAddress
	for _, line := range t.resolvers() {
		switch {
		case strings.HasPrefix(line, "["):
			out = append(out, slipResolverAddress{substringBefore(substringAfter(line, "["), "]"),
				port(substringAfterOr(line, "]:", ""))})
		case strings.Count(line, ":") > 1:
			out = append(out, slipResolverAddress{line, 53})
		case strings.Contains(line, ":"):
			out = append(out, slipResolverAddress{substringBefore(line, ":"), port(substringAfter(line, ":"))})
		default:
			out = append(out, slipResolverAddress{line, 53})
		}
	}
	return out
}

// slipstreamEnv are the node's values for the client's environment (DnsTunnel.slipstreamEnv): the zone, the pin, the
// ALPN and the server name, which the client reads from SLIPSTREAM_DOMAIN, _PIN, _ALPN and _SNI.
func (t dnsTunnel) slipstreamEnv() map[string]string {
	return map[string]string{SlipstreamDomainEnv: t.domains()[0], SlipstreamPinEnv: t.key,
		SlipstreamALPNEnv: t.alpn(), SlipstreamSNIEnv: t.sni()}
}

// slipstreamArgs are the slipstream client's arguments (DnsTunnel.slipstreamArgs): it listens on 127.0.0.1:localPort
// (the hop dials it there), its queries go to resolvers (the core's mapping ports), and clockOffset is how far the
// node's clock is ahead of this one, for dnsauth's epoch. dnsauth's key goes in the environment (SlipstreamKeyEnv),
// never among the arguments, and neither are the node's values (slipstreamEnv). The offset with "=": it is negative
// when the node's clock is behind, which the client would take for options as a word of its own.
func (t dnsTunnel) slipstreamArgs(localPort int, resolvers []string, clockOffset int64) []string {
	args := []string{"--quiet", "--tcp-listen-host=" + localhost, "--tcp-listen-port=" + strconv.Itoa(localPort)}
	for _, r := range resolvers {
		args = append(args, "--resolver="+r)
	}
	if _, auth := t.authNode(); auth {
		args = append(args, "--dnsauth", "--clock-offset="+strconv.FormatInt(clockOffset, 10))
	}
	return args
}

// slipstreamHop is the chain's slipstream branch for the entry hop current of a profile (base): the core's mapping
// ports for the client's queries, the client to run (Result.Slipstream), and the hop pointed at the client's listener.
// The client is built for Android and Linux: a computer under Windows has none (its sources are POSIX's: pthreads,
// poll, BSD sockets; the fork has no Windows build), and the build says so there.
func (b *builder) slipstreamHop(prefix, tagOut string, t dnsTunnel, current *option, base *nikofmt.AbstractBean) error {
	if b.forExport {
		return errors.New(prefix + ": slipstream runs a client of its own, not in an exported config")
	}
	if b.in.Platform == PlatformWindows {
		return errors.New(prefix + ": slipstream is not supported here: its client is not built for Windows")
	}
	// the client's queries leave through the core's own sockets, a mapping port per resolver (a path each): out of
	// the VPN as the plugins' traffic is on a phone, by the uplink on a computer, whose TUN they would else enter
	var mapped []string
	for i, resolver := range t.slipResolvers() {
		mappingPort := b.dev.Port()
		if mappingPort <= 0 {
			return errors.New(prefix + ": no free local port for slipstream")
		}
		mappingTag := fmt.Sprintf("%s-slipstream-%d", tagOut, i)
		b.inbounds = append(b.inbounds, object{"type": "direct", "listen": localhost, "listen_port": int64(mappingPort),
			"tag": mappingTag, "network": "udp", "override_address": resolver.host,
			"override_port": int64(resolver.port)})
		b.slipstreamRules = append(b.slipstreamRules, object{"inbound": []any{mappingTag}, "outbound": tagDirect})
		mapped = append(mapped, localhost+":"+strconv.Itoa(mappingPort))
	}
	// dnsauth-v2: the key of the device for the service, which who runs the client puts into its environment
	var auth *SlipstreamAuth
	var clockOffset int64
	if named, ok := t.authNode(); ok {
		node := b.rayNode(named[0])
		if node == nil {
			return errors.New(prefix + ": the raycontrol node of this tunnel is not imported (dnsauth)")
		}
		serviceID, _ := nikofmt.KtToIntOrNull(named[1])
		auth = &SlipstreamAuth{NodeID: named[0], ServiceID: serviceID}
		clockOffset = node.ClockSkew
	}
	localPort := b.dev.Port()
	if localPort <= 0 {
		return errors.New(prefix + ": no free local port for slipstream")
	}
	b.result.Slipstream = append(b.result.Slipstream, SlipstreamLaunch{
		Args: t.slipstreamArgs(localPort, mapped, clockOffset), LocalPort: localPort, Env: t.slipstreamEnv(),
		DNSAuth: auth})
	// the hop dials the client; the server forwards each stream to its one upstream. A TLS hop that names no server
	// took the server's name, 127.0.0.1 from here: the name goes in
	if tls, ok := current.base["tls"].(object); ok && tls["enabled"] == true {
		name, _ := tls["server_name"].(string)
		if address := str(base.ServerAddress); nikofmt.KtIsBlank(name) && !nikofmt.IsIPAddress(address) {
			tls["server_name"] = address
		}
	}
	delete(current.hack, "domain_resolver")
	current.hack["server"] = localhost
	current.hack["server_port"] = int64(localPort)
	return nil
}
