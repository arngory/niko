package nikoray

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"libcore/nikofmt"
)

// The user's devices on a node's LAN (raycontrol docs/spec/lan-v1.md): the subscription's lan as the app reads it
// (RayLan.kt), and what a config takes of it (RayLanNet): the neighbours' addresses, their names, the row it runs on.
// As JSON the app's names, one record in both. The multicast password is a secret (nikostore seals lan whole).

// LANZone is the zone of the devices' names: .internal is for private use and never delegated (lan-v1 §1.3).
const LANZone = "niko.internal"

const (
	// lanPreviousFor is how long the others still take an address a device rotated away from (§5), in seconds
	lanPreviousFor = 2 * 86400
	// lanRefreshAtMost: with the LAN shown the subscription is asked at least this often: a revoked device leaves the
	// list then (§4.2)
	lanRefreshAtMost = 6 * 3600
	// an "on" the node gave no password for yet is asked again this soon (§5), for this long after the switch
	lanRetryOn    = 60
	lanRetryOnFor = 10 * 60
	// lanDefaultRelay is niko-server's default ceiling (§4.4), Mbit/s
	lanDefaultRelay = 20
	lanMaxDevices   = 256
)

// LANDevice is a device of the user on the node's LAN (lan-v1 §1.2): its name for display, its DNS label (the node
// computes it, §1.3) and its Yggdrasil address, the next one valid from its From (the node's clock).
type LANDevice struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Label string         `json:"label"`
	Addr  string         `json:"addr"`
	Next  *LANDeviceNext `json:"next,omitempty"`
}

type LANDeviceNext struct {
	Addr string `json:"addr"`
	From int64  `json:"from"`
}

// AddressAt is where the device is at nodeNow: its next address from its From on.
func (d *LANDevice) AddressAt(nodeNow int64) string {
	if d.Next != nil && d.Next.From >= 1 && d.Next.From <= nodeNow {
		return d.Next.Addr
	}
	return d.Addr
}

// LANPrevious is an address a device rotated away from: taken from it until Until (this device's clock).
type LANPrevious struct {
	ID    string `json:"id"`
	Addr  string `json:"addr"`
	Until int64  `json:"until"`
}

// LAN is the subscription's lan: the Yggdrasil service it runs on, the ceiling of what goes through the node (Mbit/s
// for the user, 0: only directly in one network), the node's DNS label and, once this device has shown itself, the
// multicast password and the user's devices, this one among them.
type LAN struct {
	V        int         `json:"v"`
	Svc      int         `json:"svc"`
	Relay    int         `json:"relay"`
	Label    string      `json:"label"`
	Password string      `json:"password,omitempty"`
	Next     *LANNext    `json:"next,omitempty"`
	Devices  []LANDevice `json:"devices,omitempty"`
}

type LANNext struct {
	Password string `json:"password"`
	From     int64  `json:"from"`
}

// Shown: the node sent the password and the list, so this device is shown to the others (§1.1).
func (l *LAN) Shown() bool { return l != nil && l.Password != "" }

// PasswordAt is the multicast password at nodeNow, the node's clock (§3): the next one from its moment on.
func (l *LAN) PasswordAt(nodeNow int64) string {
	if l.Next != nil && l.Next.From >= 1 && l.Next.From <= nodeNow {
		return l.Next.Password
	}
	return l.Password
}

// Others are the user's other devices: deviceID is this one's.
func (l *LAN) Others(deviceID string) []LANDevice {
	var others []LANDevice
	for _, d := range l.Devices {
		if d.ID != nikofmt.KtLowercase(deviceID) {
			others = append(others, d)
		}
	}
	return others
}

var (
	lanDeviceID = regexp.MustCompile(`^[0-9a-f]{16}$`)
	// a DNS label as the node computes them (§1.3)
	lanLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	lanPassword = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
)

// lanOf is RayLan.fromJson of the payload's lan: nil for none, and for a version this client does not know (§1.2).
func lanOf(o map[string]any) *LAN {
	if v, ok := asInt(o["v"]); !ok || v != 1 {
		return nil
	}
	svc, ok := lanNumber(o, "svc")
	if !ok || svc < 1 || svc > math.MaxInt32 {
		return nil
	}
	label, _ := primitiveString(o, "label")
	if !lanLabel.MatchString(label) {
		return nil
	}
	lan := &LAN{V: 1, Svc: int(svc), Relay: lanDefaultRelay, Label: label}
	if relay, ok := lanNumber(o, "relay"); ok {
		lan.Relay = int(min(max(relay, 0), 100_000))
	}
	if password, _ := primitiveString(o, "password"); lanPassword.MatchString(password) {
		lan.Password = password
	}
	if next := object(o, "next"); next != nil {
		if password, _ := primitiveString(next, "password"); lanPassword.MatchString(password) {
			from, _ := lanNumber(next, "from")
			lan.Next = &LANNext{Password: password, From: from}
		}
	}
	list, _ := array(o, "devices")
	seen := map[string]bool{}
	for _, v := range list {
		if len(lan.Devices) == lanMaxDevices {
			break
		}
		if d, ok := v.(map[string]any); ok {
			if device := lanDeviceOf(d); device != nil && !seen[device.ID] {
				seen[device.ID] = true
				lan.Devices = append(lan.Devices, *device)
			}
		}
	}
	return lan
}

func lanNumber(o map[string]any, name string) (int64, bool) {
	v, has := o[name]
	if !has || !isPrimitive(v) {
		return 0, false
	}
	return asLong(v)
}

// lanDeviceOf is a device as the node lists it, nil where its id or its address is not one: the rest of the list stays.
func lanDeviceOf(o map[string]any) *LANDevice {
	id, _ := primitiveString(o, "id")
	addr, _ := primitiveString(o, "addr")
	d := &LANDevice{ID: nikofmt.KtLowercase(id), Addr: YggAddress(addr)}
	if !lanDeviceID.MatchString(d.ID) || d.Addr == "" {
		return nil
	}
	// shown only: the node's names are [a-z0-9._-], anything else is cut away
	name, _ := primitiveString(o, "name")
	if runes := []rune(name); len(runes) > 64 {
		name = string(runes[:64])
	}
	d.Name = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._- ", r) {
			return r
		}
		return -1
	}, name)
	if nikofmt.KtIsBlank(d.Name) {
		d.Name = d.ID
	}
	// a label that is not one is replaced as the node would for an empty one
	if d.Label, _ = primitiveString(o, "label"); !lanLabel.MatchString(d.Label) {
		d.Label = "d-" + d.ID[:8]
	}
	if next := object(o, "next"); next != nil {
		addr, _ := primitiveString(next, "addr")
		if addr = YggAddress(addr); addr != "" {
			from, _ := lanNumber(next, "from")
			d.Next = &LANDeviceNext{Addr: addr, From: from}
		}
	}
	return d
}

// yggdrasilRange is the Yggdrasil address space.
var yggdrasilRange = netip.MustParsePrefix("200::/7")

// YggAddress is a Yggdrasil address in its canonical form (yggAddress), "" for anything else.
func YggAddress(s string) string {
	s = nikofmt.KtTrim(s)
	if strings.ContainsAny(s, "%.") {
		return ""
	}
	addr, err := netip.ParseAddr(s)
	if err != nil || !yggdrasilRange.Contains(addr) {
		return ""
	}
	return addr.String()
}

// ActiveLAN is the device's LAN on the node as a config carries it (RayLanNet.of): shown by the user, the node's list in
// hand. Nil otherwise: nothing of the LAN goes into a config.
func (n *Node) ActiveLAN() *LAN {
	if n.LANShow == nil || !*n.LANShow || !n.LAN.Shown() || n.Subscription == nil {
		return nil
	}
	return n.LAN
}

// LANNeighbours are the addresses this device takes connections from and routes to on the node's LAN: every other listed
// device's current and next one, and those they had until two days ago.
func (n *Node) LANNeighbours(now int64) []string {
	lan := n.ActiveLAN()
	if lan == nil {
		return nil
	}
	var addrs []string
	listed := map[string]bool{}
	for _, d := range lan.Others(n.DeviceID) {
		listed[d.ID] = true
		addrs = append(addrs, d.Addr)
		if d.Next != nil {
			addrs = append(addrs, d.Next.Addr)
		}
	}
	for _, p := range n.LANPrevious {
		if listed[p.ID] && p.Until > now {
			addrs = append(addrs, p.Addr)
		}
	}
	return distinct(addrs)
}

// LANName is a name of a device of the user's and where it is now.
type LANName struct{ Name, Addr string }

// LANNames are the names of the user's other devices over every shown LAN of nodes: <device>.<node>.niko.internal. Of two
// nodes with one label, the one with the larger node id takes -<node_id[:4]> (§1.3).
func LANNames(nodes []Node, now int64) []LANName {
	var names []LANName
	seen := map[string]bool{}
	for i := range nodes {
		n := &nodes[i]
		lan := n.ActiveLAN()
		if lan == nil {
			continue
		}
		label := lan.Label
		for j := range nodes {
			if other := nodes[j].ActiveLAN(); j != i && other != nil && other.Label == lan.Label &&
				nodes[j].SPA.NodeID < n.SPA.NodeID {
				label = lan.Label[:min(len(lan.Label), 58)] + "-" + nikofmt.KtLowercase(n.SPA.NodeID[:min(len(n.SPA.NodeID), 4)])
				break
			}
		}
		for _, d := range lan.Others(n.DeviceID) {
			name := d.Label + "." + label + "." + LANZone
			if !seen[name] {
				seen[name] = true
				names = append(names, LANName{name, d.AddressAt(now + n.ClockSkew)})
			}
		}
	}
	return names
}

// NextLANPrevious are the addresses kept after a subscription with lan (RayLanNet.previous): those the stored list had of
// devices still listed that lan no longer names, until two days after the switch (§5), and the earlier ones that still
// hold. A device gone from the list (hidden, revoked) takes its addresses with it.
func (n *Node) NextLANPrevious(lan *LAN, now int64) []LANPrevious {
	if lan == nil {
		return nil
	}
	listed := map[string][]string{}
	for _, d := range lan.Devices {
		listed[d.ID] = []string{d.Addr}
		if d.Next != nil {
			listed[d.ID] = append(listed[d.ID], d.Next.Addr)
		}
	}
	var kept []LANPrevious
	seen := map[string]bool{}
	keep := func(p LANPrevious) {
		if !seen[p.Addr] {
			seen[p.Addr] = true
			kept = append(kept, p)
		}
	}
	if n.LAN != nil {
		for _, old := range n.LAN.Devices {
			current, ok := listed[old.ID]
			if !ok {
				continue
			}
			until, addrs := now+lanPreviousFor, []string{old.Addr}
			if old.Next != nil {
				addrs = append(addrs, old.Next.Addr)
				if old.Next.From > 0 {
					// two days after the switch the old address held until, not after this fetch
					until = old.Next.From - n.ClockSkew + lanPreviousFor
				}
			}
			for _, addr := range addrs {
				if !slices.Contains(current, addr) {
					keep(LANPrevious{ID: old.ID, Addr: addr, Until: until})
				}
			}
		}
	}
	for _, p := range n.LANPrevious {
		if _, ok := listed[p.ID]; ok && p.Until > now {
			keep(p)
		}
	}
	return kept
}

// LANAsks: the user has just shown this computer and the node, which takes one such change a minute, has not answered
// with the list yet (§5).
func (n *Node) LANAsks(now int64) bool {
	return n.LANShow != nil && *n.LANShow && n.LAN != nil && !n.LAN.Shown() && now-n.LANShowAt < lanRetryOnFor
}

// LANRefreshBy is when to ask the subscription again for its LAN at the latest (RayLanNet.refreshBy); the largest number
// where the LAN asks for nothing.
func (n *Node) LANRefreshBy(now int64) int64 {
	if n.LANShow == nil || !*n.LANShow || n.LAN == nil {
		return math.MaxInt64
	}
	if n.LANAsks(now) {
		return now + lanRetryOn
	}
	by := now + lanRefreshAtMost
	for _, at := range n.lanMoments() {
		if at > now {
			by = min(by, at)
		}
	}
	return by
}

// lanMoments are when the LAN of a config changes with no new subscription, by this device's clock: a device's next
// address from its From (the names change then), a kept address that expires.
func (n *Node) lanMoments() []int64 {
	var at []int64
	if n.LAN != nil {
		for _, d := range n.LAN.Devices {
			if d.Next != nil && d.Next.From > 0 {
				at = append(at, d.Next.From-n.ClockSkew)
			}
		}
	}
	for _, p := range n.LANPrevious {
		at = append(at, p.Until)
	}
	return at
}

// LANRow is the profile of the node's subscription its LAN runs on: a row of the service lan.svc (RayLanNet.row, which
// also asks of the row to be a Yggdrasil one: usable), 0 for none.
func (n *Node) LANRow(usable func(profile int64) bool) int64 {
	if n.LAN == nil {
		return 0
	}
	svc := strconv.Itoa(n.LAN.Svc)
	var keys []string
	for key := range n.ProfileIDs {
		if head, _, _ := strings.Cut(key, "#"); head == svc {
			keys = append(keys, key)
		}
	}
	// the direct row before the ones through a relay
	sort.Strings(keys)
	for _, key := range keys {
		if usable(n.ProfileIDs[key]) {
			return n.ProfileIDs[key]
		}
	}
	return 0
}

// LANSignature is what a config takes from the nodes' LANs at now (RayLanNet.signature): the neighbours, the names and
// the rows they run on, as a hash (the addresses and names are the user's). A running core with another one is built anew;
// "" where there is none.
func LANSignature(nodes []Node, now int64) string {
	var lines []string
	for i := range nodes {
		n := &nodes[i]
		lan := n.ActiveLAN()
		if lan == nil {
			continue
		}
		var rows []string
		for key, id := range n.ProfileIDs {
			if head, _, _ := strings.Cut(key, "#"); head == strconv.Itoa(lan.Svc) {
				rows = append(rows, key+"="+strconv.FormatInt(id, 10))
			}
		}
		sort.Strings(rows)
		neighbours := n.LANNeighbours(now)
		sort.Strings(neighbours)
		lines = append(lines, n.SPA.NodeID+" "+strings.Join(rows, ",")+" "+strings.Join(neighbours, ","))
	}
	if len(lines) == 0 {
		return ""
	}
	for _, name := range LANNames(nodes, now) {
		lines = append(lines, name.Name+"="+name.Addr)
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:8])
}
