package nikoconf

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"libcore/nikofmt"
)

// Local forwards, a computer's own (the setting forwards): a listener on the loopback's PORT, TCP, UDP or both, whose
// connections and datagrams go to one fixed HOST:PORT through the connected profile. What a program that speaks
// neither SOCKS nor HTTP needs to reach a server through the profile, and what a measurement needs to send a DNS,
// NTP, STUN or WireGuard datagram through it with the system's own tools and no privileges.
//
// A line each, as nikoctl forward takes them:
//
//	tcp:2222=host.example:22
//	udp:5353=1.1.1.1:53
//	both:5354=[2001:db8::53]:53
//	udp:5355=192.0.2.1:3478 any-local-user
//
// A forward is a direct inbound of the core with the destination overridden, on the loopback alone whatever
// allowAccess says: on 127.0.0.1 and on ::1, an inbound each (forward-tcp-2222 and forward-tcp6-2222), so that the
// port is the forward's by both names of localhost and no other user's program can stand on the one a forward left
// free, to be taken for the forward by whoever connects to localhost. Where the computer has no ::1 (IPv6 off:
// Input.NoLoopback6, which the daemon finds out before each connect) there is the 127.0.0.1 one alone, and the core
// starts. A forward of both networks is a TCP pair and a UDP pair. Its traffic is routed as the local proxy's is:
// the same rules, the profile's outbound where none takes it, a name resolved where the local proxy's is. Two things
// of the local proxy's are not a forward's:
//
//   - the DNS hijack (port 53, the dns protocol): a forward to a DNS server reaches that server through the profile
//     and is not answered by the core's own DNS, which is the point of such a forward;
//   - sniffing: the destination is the one the user wrote, and no protocol or name read from the first bytes changes
//     where it goes.
//
// The target is a server beyond the profile, never this computer: a loopback address, localhost and a name under
// it, the unspecified address are no targets (forwardHost). With LAN direct such a target would be this computer's
// own port and not the node's, and one that is a listener of the core's own (a forward, the local proxy) would
// connect to itself until the descriptors ran out; without it, it would be the node's own loopback, which no server
// should give. One meaning, and no loop, is to refuse them all. A name that only resolves to the loopback is
// refused when the route has resolved it (forwardRules: the reject rule).
//
// Who may use a forward. It has no login: nothing in a forwarded connection could carry one. It listens on the
// loopback alone, so nothing outside the computer reaches it. Among the computer's users TCP and UDP differ:
//
//   - TCP, on Linux: a forward is its owner's alone, the user the config is built for (Input.OwnerUID: who asked the
//     daemon to connect). The forward's inbounds ask the kernel whose socket an accepted connection came out of
//     (the core's owner_user_id: the socket diagnostics, by the connection's own four addresses and ports) and
//     close the connection of anyone else, and one whose socket is not found. So also one of the owner's whose
//     program sent and closed at once (echo x > /dev/tcp/127.0.0.1/PORT, nc -q0): by the time of the lookup the
//     socket is nobody's. A client keeps its connection open until it is answered;
//   - TCP, elsewhere (Windows), or the owner not known: nothing tells the users apart, and a forward is every local
//     user's, as a UDP one is;
//   - UDP, everywhere: a UDP forward can be used by any program of any user of this computer. A datagram carries
//     nothing of its sender but a source address and port, and any local user can send one with any local source
//     (the port held on another loopback address, the address chosen with IP_PKTINFO), so no lookup of the
//     source's socket proves whose it is; the core refuses owner_user_id on an inbound with UDP, and no config
//     here pretends otherwise.
//
// Where it matters that a forward is every local user's, the forward has to say so itself: beside a password of the
// local proxy's (the user asked for a local proxy that is theirs alone) and in a daemon that serves other users
// than its own (Input.SharedDaemon: a system service, root's) such a forward is built only with the word
// any-local-user after it (nikoctl forward add --any-local-user), and refused without it (ErrForwardAnyUser). The
// word opens nothing: on a line of TCP alone where TCP is the owner's it is refused, and on a line of both it is the
// UDP half's, the TCP half the owner's still.
//
// The build refuses, and the service refuses to set the one beside the other (ForwardGuard).
//
// UDP: each source address and port is a flow of its own, forgotten after 5 minutes without a datagram (the core's
// UDP timeout); to ports 53, 123 and 3478 after 10 seconds and to 443 after 30 (the core's timeouts of DNS, NTP,
// STUN and QUIC by the port). The inbound reads datagrams of up to 16 KiB, and what passes further is the profile's
// protocol's to say (forward_test.go, docs/design/desktop-stage3.md).

// Forward is a local forward: the loopback's port Listen, Network of it, to Host:Port.
type Forward struct {
	// tcp, udp or both
	Network string
	Listen  int
	// an address or a domain name
	Host string
	Port int
	// AnyLocalUser: the user's word, after the line, that the forward may be used by any program of any user of this
	// computer; what a forward nothing keeps to its owner (a UDP one; a TCP one where the core cannot tell the
	// users apart) needs beside the local proxy's password or in a shared daemon
	AnyLocalUser bool
}

const (
	ForwardTCP  = "tcp"
	ForwardUDP  = "udp"
	ForwardBoth = "both"

	// a forward's listener is the user's own port: not one of those the system keeps for its services
	forwardMinPort = 1024
	maxForwards    = 64
	forwardTag     = "forward-"
	// forwardAnyUser is the word after a forward's line (Forward.AnyLocalUser)
	forwardAnyUser = "any-local-user"
	// localhost6 is the loopback's other address, which a forward holds beside 127.0.0.1
	localhost6 = "::1"
)

// ErrForwardAnyUser: a forward that every local user can use does not say so, where it has to.
var ErrForwardAnyUser = errors.New("can be used by any program of any user of this computer")

// ErrForwardWord: any-local-user on a TCP forward that is its owner's alone.
var ErrForwardWord = errors.New(forwardAnyUser + " is not for a TCP forward here: it is its owner's alone, and the " +
	"word does not open it to other users; add it without the word")

// ForwardsOwned reports whether a config for the platform can keep a TCP forward to one user: where the core tells
// whose socket a local connection came out of, on Linux.
func ForwardsOwned(platform string) bool { return platform == PlatformLinux }

// ForwardGuard is what a forward is held against before it is built or set: what makes a forward that every local
// user can reach a thing to refuse.
type ForwardGuard struct {
	// Password: the local proxy asks for one
	Password bool
	// Shared: the daemon serves other users than the one who runs it (Input.SharedDaemon)
	Shared bool
	// Owned: the core keeps a TCP forward to its owner (ForwardsOwned, and the owner known)
	Owned bool
}

// Check refuses a forward that every local user can use (a UDP one; a TCP one nothing keeps to its owner) beside a
// password or in a shared daemon, unless its line says any-local-user (ErrForwardAnyUser); and that word on a
// forward of TCP alone that is kept to its owner (ErrForwardWord), which it must not seem to open. In words that say
// what to do.
func (g ForwardGuard) Check(f Forward) error {
	if f.AnyLocalUser {
		if g.Owned && !f.takes(ForwardUDP) {
			return fmt.Errorf("%s: %w", f, ErrForwardWord)
		}
		return nil
	}
	what, remedy := "a UDP forward", "add it with --any-local-user if that is what you want (the word "+
		forwardAnyUser+" after the line)"
	switch {
	case g.Owned && !f.takes(ForwardUDP):
		// the owner's alone
		return nil
	case g.Owned:
		remedy += ", or forward TCP alone"
	case !f.takes(ForwardUDP):
		what = "a TCP forward on this system"
	case f.takes(ForwardTCP):
		what = "a forward, TCP as UDP on this system,"
	}
	switch {
	case g.Password:
		return fmt.Errorf("%s: %s %w, and the local proxy has a password: %s", f, what, ErrForwardAnyUser, remedy)
	case g.Shared:
		return fmt.Errorf("%s: %s %w, and this daemon serves every user of the computer: %s", f, what, ErrForwardAnyUser, remedy)
	}
	return nil
}

// String is the forward as a line of the setting has it.
func (f Forward) String() string {
	line := f.Network + ":" + strconv.Itoa(f.Listen) + "=" + net.JoinHostPort(f.Host, strconv.Itoa(f.Port))
	if f.AnyLocalUser {
		line += " " + forwardAnyUser
	}
	return line
}

// Tag is the tag of the forward's inbound of the network, tcp or udp, on 127.0.0.1: forward-udp-5353.
func (f Forward) Tag(network string) string {
	return forwardTag + network + "-" + strconv.Itoa(f.Listen)
}

// Tag6 is the tag of the forward's inbound of the network on ::1: forward-udp6-5353.
func (f Forward) Tag6(network string) string {
	return forwardTag + network + "6-" + strconv.Itoa(f.Listen)
}

// networks are the networks the forward listens on, an inbound each.
func (f Forward) networks() []string {
	if f.Network == ForwardBoth {
		return []string{ForwardTCP, ForwardUDP}
	}
	return []string{f.Network}
}

// takes reports whether the forward listens on the network, tcp or udp.
func (f Forward) takes(network string) bool { return f.Network == ForwardBoth || f.Network == network }

// ParseForward reads a forward: tcp|udp|both:PORT=HOST:PORT, the listener's port from 1024, the host an address (an
// IPv6 one in brackets) or a domain name, neither this computer's own; after it the word any-local-user may stand
// (where it may not, ForwardGuard says: that depends on the computer).
func ParseForward(text string) (Forward, error) {
	words := strings.Fields(text)
	if len(words) == 0 {
		return Forward{}, errors.New("not tcp|udp|both:PORT=HOST:PORT")
	}
	f, err := parseForward(words[0])
	if err != nil {
		return Forward{}, err
	}
	switch {
	case len(words) == 1:
	case len(words) > 2 || !strings.EqualFold(words[1], forwardAnyUser):
		return Forward{}, fmt.Errorf("after %s: only the word %s may stand", words[0], forwardAnyUser)
	default:
		f.AnyLocalUser = true
	}
	return f, nil
}

func parseForward(text string) (Forward, error) {
	listen, target, found := strings.Cut(text, "=")
	if !found {
		return Forward{}, errors.New("not tcp|udp|both:PORT=HOST:PORT")
	}
	network, port, found := strings.Cut(listen, ":")
	if !found {
		return Forward{}, errors.New("not tcp|udp|both:PORT=HOST:PORT")
	}
	f := Forward{Network: strings.ToLower(network)}
	if f.Network != ForwardTCP && f.Network != ForwardUDP && f.Network != ForwardBoth {
		return Forward{}, fmt.Errorf("network %q: tcp, udp or both", network)
	}
	var err error
	if f.Listen, err = forwardPort(port, forwardMinPort); err != nil {
		if strings.Contains(port, ":") || strings.Contains(port, ".") {
			return Forward{}, fmt.Errorf("listener %q: a forward listens on 127.0.0.1 and ::1 alone, give its port", port)
		}
		return Forward{}, fmt.Errorf("the listener's port: %w", err)
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return Forward{}, fmt.Errorf("target %q: HOST:PORT, an IPv6 address in brackets", target)
	}
	if f.Port, err = forwardPort(port, 1); err != nil {
		return Forward{}, fmt.Errorf("the target's port: %w", err)
	}
	if f.Host, err = forwardHost(host); err != nil {
		return Forward{}, err
	}
	return f, nil
}

func forwardPort(text string, low int) (int, error) {
	port, err := strconv.Atoi(text)
	if err != nil || strconv.Itoa(port) != text {
		return 0, fmt.Errorf("%q is no port", text)
	}
	if port < low || port > 65535 {
		return 0, fmt.Errorf("%d is not from %d to 65535", port, low)
	}
	return port, nil
}

// errForwardSelf: a target that is this computer.
const errForwardSelf = "target %q: this computer itself; a forward's target is a server reached through the profile"

// forwardHost: an address without a zone, as the core's override_address takes it, or a domain name of letters,
// digits, hyphens and underscores. Not this computer: no loopback address (127.0.0.0/8, ::1, an IPv4 one written
// as IPv6), not the unspecified one, not localhost or a name under it.
func forwardHost(host string) (string, error) {
	if address, err := netip.ParseAddr(host); err == nil {
		if address.Zone() != "" {
			return "", fmt.Errorf("target %q: an address without a zone", host)
		}
		address = address.Unmap()
		if address.IsUnspecified() {
			return "", fmt.Errorf("target %q: no address to send to", host)
		}
		if address.IsLoopback() {
			return "", fmt.Errorf(errForwardSelf, host)
		}
		return address.String(), nil
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if name == "" || len(name) > 253 || strings.Contains(name, ":") {
		return "", fmt.Errorf("target %q: an address or a domain name", host)
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return "", fmt.Errorf("target %q: an address or a domain name", host)
		}
	}
	// digits and dots alone would be an address, and a wrong one
	if strings.Trim(name, "0123456789.") == "" {
		return "", fmt.Errorf("target %q: no IPv4 address", host)
	}
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return "", fmt.Errorf(errForwardSelf, host)
	}
	return name, nil
}

// ParseForwards reads the setting: a forward a line, empty lines none. No port is listened on twice by a network.
func ParseForwards(text string) ([]Forward, error) {
	var forwards []Forward
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f, err := ParseForward(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		for _, other := range forwards {
			if other.Listen == f.Listen && (other.takes(ForwardTCP) && f.takes(ForwardTCP) ||
				other.takes(ForwardUDP) && f.takes(ForwardUDP)) {
				return nil, fmt.Errorf("line %d: port %d is already forwarded (%s)", i+1, f.Listen, other)
			}
		}
		if len(forwards) == maxForwards {
			return nil, fmt.Errorf("over %d forwards", maxForwards)
		}
		forwards = append(forwards, f)
	}
	return forwards, nil
}

// CheckForwards: the setting read, and none of its listeners on the local proxy's port (TCP or UDP: one port, one
// thing behind it).
func CheckForwards(text string, mixedPort int) error {
	forwards, err := ParseForwards(text)
	if err != nil {
		return err
	}
	for _, f := range forwards {
		if f.Listen == mixedPort {
			return fmt.Errorf("%s: port %d is the local proxy's", f, mixedPort)
		}
	}
	return nil
}

// addForwards adds the forwards' inbounds, after the TUN and the local proxy: never in a profile's test, nor in an
// exported config (they are this computer's). Each network's on 127.0.0.1 and, unless the computer has none, on ::1.
// A listener on a port another listener of the config has (the local proxy, the Clash API) fails the build: the core
// would fail to start on it.
func (b *builder) addForwards() error {
	if b.forTest || b.forExport || strings.TrimSpace(b.s.Forwards) == "" {
		return nil
	}
	forwards, err := ParseForwards(b.s.Forwards)
	if err != nil {
		return fmt.Errorf("the forwards: %w", err)
	}
	if len(forwards) == 0 {
		return nil
	}
	owner, owned := b.forwardOwner()
	guard := ForwardGuard{Password: !nikofmt.KtIsBlank(b.s.Secrets.MixedPassword), Shared: b.in.SharedDaemon, Owned: owned}
	taken := map[int64]string{}
	for _, in := range b.inbounds {
		if port, ok := in["listen_port"].(int64); ok {
			taken[port] = "the inbound " + fmt.Sprint(in["tag"])
			if in["tag"] == tagMixed {
				taken[port] = "the local proxy"
			}
			if in["tag"] == tagSystemProxy {
				taken[port] = "the system proxy"
			}
		}
	}
	if b.s.EnableClashAPI {
		taken[9090] = "the Clash API"
	}
	for _, f := range forwards {
		if err = guard.Check(f); err != nil {
			return fmt.Errorf("the forward %w", err)
		}
		if what, clash := taken[int64(f.Listen)]; clash {
			return fmt.Errorf("the forward %s: port %d is %s's", f, f.Listen, what)
		}
		for _, network := range f.networks() {
			listeners := []struct{ tag, listen string }{{f.Tag(network), localhost}, {f.Tag6(network), localhost6}}
			if b.in.NoLoopback6 {
				listeners = listeners[:1]
			}
			for _, l := range listeners {
				in := object{"type": "direct", "tag": l.tag, "listen": l.listen, "listen_port": int64(f.Listen),
					"network": network, "override_address": f.Host, "override_port": int64(f.Port)}
				// a TCP forward is its owner's, on both addresses; a UDP one is every local user's, and says
				// nothing else
				if network == ForwardTCP && owned {
					in["owner_user_id"] = []any{owner}
				}
				b.inbounds = append(b.inbounds, in)
			}
		}
	}
	return nil
}

// forwardOwner is the user the TCP forwards are kept to, where the config can keep them to one.
func (b *builder) forwardOwner() (int64, bool) {
	if !ForwardsOwned(b.in.Platform) || b.in.OwnerUID == nil || *b.in.OwnerUID < 0 {
		return 0, false
	}
	return int64(*b.in.OwnerUID), true
}

// forwardTags are the tags of the forwards' inbounds.
func (b *builder) forwardTags() []any {
	var tags []any
	for _, in := range b.inbounds {
		if tag, ok := in["tag"].(string); ok && in["type"] == "direct" && strings.HasPrefix(tag, forwardTag) {
			tags = append(tags, tag)
		}
	}
	return tags
}

// forwardRules makes the route rules, once they are all there, treat a forward's traffic as the local proxy's but for
// the DNS hijack: the resolve actions of the local proxy's inbound take the forwards' too (a forward to a name is
// resolved where the local proxy's connection to it is), and each hijack-dns rule takes anything but a forward:
//
//	{"type": "logical", "mode": "and", "rules": [{"inbound": [forwards], "invert": true}, {"port": [53]}],
//	 "action": "hijack-dns"}
//
// The sniff rule names its inbounds and is left as it is: a forward is not sniffed. Whose a forward is, is its
// TCP inbound's to say (addForwards), not a rule's.
//
// And a rule of the forwards' own, after the last resolve action that takes them (the first rule where none does):
// a forward's connection to this computer itself is rejected,
//
//	{"inbound": [forwards], "ip_cidr": ["127.0.0.0/8", "::1/128", ...], "action": "reject"}
//
// which a target written so never is (forwardHost), and a name is when the route has resolved it to such an address:
// one that an answer of its DNS turns to the loopback would else reach this computer's own ports where the route
// sends it direct, the forward's own among them, in a loop. A name the route does not resolve is the outbound's
// to resolve, the node's where it goes to the profile. Without forwards the rules are untouched.
func (b *builder) forwardRules() {
	tags := b.forwardTags()
	if len(tags) == 0 {
		return
	}
	resolved := 0
	for i, o := range b.routeRules {
		if o.base["action"] == "resolve" {
			if inbound, ok := o.base["inbound"].([]any); ok && slices.Contains(inbound, any(tagMixed)) {
				resolved = i + 1
			}
		}
	}
	self := newOption(object{"inbound": slices.Clone(tags), "ip_cidr": forwardSelf(), "action": "reject"})
	b.routeRules = slices.Insert(b.routeRules, resolved, self)
	for _, o := range b.routeRules {
		rule := o.base
		switch rule["action"] {
		case "hijack-dns":
			match := object{}
			for key, value := range rule {
				if key != "action" {
					match[key] = value
					delete(rule, key)
				}
			}
			rule["type"], rule["mode"] = "logical", "and"
			rule["rules"] = []any{object{"inbound": slices.Clone(tags), "invert": true}, match}
		case "resolve":
			if inbound, ok := rule["inbound"].([]any); ok && slices.Contains(inbound, any(tagMixed)) {
				rule["inbound"] = append(slices.Clone(inbound), tags...)
			}
		}
	}
}

// forwardSelf are the addresses that are this computer whoever asks: the loopback and the unspecified ones, the
// IPv4 ones as IPv6 has them too.
func forwardSelf() []any {
	return []any{"127.0.0.0/8", "0.0.0.0/32", "::1/128", "::/128", "::ffff:127.0.0.0/104", "::ffff:0.0.0.0/128"}
}
