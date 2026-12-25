package nikoconf

import (
	"slices"

	"libcore/nikofmt"
	"libcore/nikoray"
)

// The user's other devices on a node's Yggdrasil (raycontrol docs/spec/lan-v1.md), where this device shows itself, as the
// app's build takes them (ConfigBuilder.kt): the mesh node of the node's Yggdrasil row runs for them also when another
// profile is selected, the neighbours' addresses and names go through it, and only the neighbours come in, to the ports
// the user opened, on 127.0.0.1. The direct link in a trusted network is not in the config: the daemon turns it on and off in
// the running core (nikoservice's lan_direct.go), so that another network, or the node's next password, starts nothing again.

const tagDNSLan = "dns-lan"

// lanWay is a mesh node a LAN runs on: its tag and the neighbours' addresses.
type lanWay struct {
	tag        string
	neighbours []string
}

// lanConfig is what the build takes of the nodes' LANs.
type lanConfig struct {
	ways []*lanWay
	// nodes that have a way, in their order, and the way's tag by the node's id
	nodes []*nikoray.Node
	tagOf map[string]string
	// names the config answers: those over every shown LAN of a neighbour it carries
	names []nikoray.LANName
	now   int64
}

func (l *lanConfig) way(tag string) *lanWay {
	for _, w := range l.ways {
		if w.tag == tag {
			return w
		}
	}
	w := &lanWay{tag: tag}
	l.ways = append(l.ways, w)
	return w
}

func (l *lanConfig) tags() []any {
	var tags []any
	for _, w := range l.ways {
		tags = append(tags, w.tag)
	}
	return tags
}

// addLAN builds the mesh nodes the LANs run on and lets their neighbours in. Not in a test, nor in an export: the
// devices' names and addresses are the user's.
func (b *builder) addLAN() {
	b.lan.now, b.lan.tagOf = b.dev.Now(), map[string]string{}
	if !b.forTest && !b.forExport {
		for i := range b.in.Nodes {
			b.addNodeLAN(&b.in.Nodes[i])
		}
	}
	carried := map[string]bool{}
	for _, node := range b.lan.nodes {
		for _, addr := range node.LANNeighbours(b.lan.now) {
			carried[addr] = true
		}
	}
	if len(carried) > 0 {
		for _, name := range nikoray.LANNames(b.in.Nodes, b.lan.now) {
			if carried[name.Addr] {
				b.lan.names = append(b.lan.names, name)
			}
		}
	}
	// the mesh nodes of Yggdrasil profiles: no answers about their peers; only the neighbours' flows come in, the rest are
	// dropped before a handshake (none at all without a LAN)
	for _, e := range b.endpoints {
		if !b.isYggProfileTag(e.base["tag"]) {
			continue
		}
		e.hack["debug_privacy"] = true
		// a flag of its own: the core's parser drops an empty list, which would let every flow in
		e.hack["inbound_listed"] = true
		for _, w := range b.lan.ways {
			if w.tag == e.base["tag"] {
				e.hack["inbound_sources"] = hostPrefixes(w.neighbours)
			}
		}
	}
	// the programs reach the devices' addresses over IPv6, also with IPv6 off: the TUN carries it then, and what is not a
	// device's is refused (lanRules)
	if b.meshOverTun() && b.tun != nil {
		address, _ := b.tun["address"].([]any)
		b.tun["address"] = append(slices.Clone(address), privateVLAN6Client+"/126")
	}
}

// meshOverTun: with IPv6 off the TUN carries it for the mesh's addresses alone: the devices' on the LANs, and on a
// computer those of the experimental mesh node (the phone's VPN has no address of the family for it). Not where the
// system lets no interface have an address of IPv6: the local proxy leads to the mesh there.
func (b *builder) meshOverTun() bool {
	return b.ipv6Mode == ipv6Disable && !b.forTest && !b.in.NoTUN6 && (len(b.lan.ways) > 0 || b.desktop && b.yggdrasilEndpoint != nil)
}

func (b *builder) addNodeLAN(node *nikoray.Node) {
	neighbours := node.LANNeighbours(b.lan.now)
	if len(neighbours) == 0 {
		return
	}
	row := b.profile(node.LANRow(func(id int64) bool {
		p := b.profile(id)
		if p == nil {
			return false
		}
		base := nikofmt.Base(p.Bean)
		return !blank(base.YggPeer) && !blank(base.YggKey)
	}))
	if row == nil {
		return
	}
	seed := str(nikofmt.Base(row.Bean).YggKey)
	if _, ok := b.yggProfileTags[seed]; !ok {
		// a row that does not build leaves the config without this LAN, not without a connection
		_, _ = b.buildChain(row.ID, row)
	}
	known, ok := b.yggProfileTags[seed]
	if !ok {
		return
	}
	way := b.lan.way(known[0])
	for _, addr := range neighbours {
		if !slices.Contains(way.neighbours, addr) {
			way.neighbours = append(way.neighbours, addr)
		}
	}
	b.lan.nodes = append(b.lan.nodes, node)
	b.lan.tagOf[node.ID()] = known[0]
	b.result.LANTags = b.lan.tagOf
}

func hostPrefixes(addrs []string) []any {
	var prefixes []any
	for _, addr := range addrs {
		prefixes = append(prefixes, addr+"/128")
	}
	return prefixes
}

// lanDNS answers the devices' names from the list; nothing under niko.internal ever goes out, with a LAN or without one
// (an unknown name: NXDOMAIN). server is nil without a LAN.
func (b *builder) lanDNS() (server, rule object) {
	if len(b.lan.names) == 0 {
		return nil, object{"domain_suffix": []any{lanZone}, "action": "predefined", "rcode": "NXDOMAIN"}
	}
	names := object{}
	for _, name := range b.lan.names {
		names[name.Name] = []any{name.Addr}
	}
	return object{"type": "hosts", "tag": tagDNSLan, "predefined": names},
		object{"domain_suffix": []any{lanZone}, "server": tagDNSLan}
}

// lanRules lead to the user's other devices by address and by name (a proxy client's domain; the mesh node looks it up in
// lanDNS). Any other name under niko.internal goes nowhere, never to the proxy.
func (b *builder) lanRules() []object {
	var rules []object
	for _, w := range b.lan.ways {
		rules = append(rules, object{"ip_cidr": hostPrefixes(w.neighbours), "outbound": w.tag})
	}
	for _, node := range b.lan.nodes {
		neighbours := node.LANNeighbours(b.lan.now)
		var suffixes []any
		for _, name := range b.lan.names {
			if suffix := substringAfter(name.Name, "."); slices.Contains(neighbours, name.Addr) &&
				!slices.Contains(suffixes, any(suffix)) {
				suffixes = append(suffixes, suffix)
			}
		}
		if len(suffixes) > 0 {
			rules = append(rules, object{"domain_suffix": suffixes, "outbound": b.lan.tagOf[node.ID()]})
		}
	}
	rules = append(rules, object{"domain_suffix": []any{lanZone}, "action": "reject"})
	// IPv6 off: the TUN carries all of IPv6 for the devices' addresses, and what is not a device's goes nowhere, as
	// before. The experimental mesh node keeps 200::/7
	if b.isVPN && b.meshOverTun() {
		if b.yggdrasilEndpoint != nil {
			rules = append(rules, object{"ip_cidr": []any{yggdrasilRange}, "outbound": tagYggdrasil})
		}
		rules = append(rules, object{"inbound": []any{tagTun}, "ip_version": int64(6), "action": "reject"})
	}
	return rules
}

// meshInboundRules: nothing reaches the device through the mesh node of a Yggdrasil profile, but on a LAN the user's other
// devices (the only ones the mesh node lets in) reach the ports the user opened, on 127.0.0.1, never this app's own
// listeners.
func (b *builder) meshInboundRules(experimental object) []object {
	if len(b.yggProfileKeys) == 0 {
		return nil
	}
	var rules []object
	if open := parseMeshPorts(b.s.LanInboundPorts); len(b.lan.ways) > 0 && open != nil {
		if own := b.ownListenPorts(experimental); len(own) > 0 {
			rules = append(rules, object{"inbound": b.lan.tags(), "port": own, "action": "reject"})
		}
		rule := object{"inbound": b.lan.tags(), "outbound": tagDirect}
		open.put(rule)
		rules = append(rules, rule)
	}
	var tags []any
	for _, key := range b.yggProfileKeys {
		tags = append(tags, b.yggProfileTags[key][0])
	}
	return append(rules, object{"inbound": tags, "action": "reject"})
}
