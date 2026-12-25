package nikoconf

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"libcore/nikofmt"
	"libcore/nikoray"
)

// The whole config of a profile (ConfigBuilder.kt buildConfig), with no raycontrol node imported: every ConfigRay
// lookup gives nothing (ConfigRay.None), so the branches of a node (its knock and SPA, Brutal rates, keepalive,
// prewarm, the node's DoH, its relays, LAN and public mesh peers) are dead and left out; a DNS tunnel stays as its
// profile has it. The build's notes (notes = false) change nothing in the config.

// The build's tags and fixed values.
const (
	tagProxy       = "proxy"
	tagDirect      = "direct"
	tagBypass      = "bypass"
	tagBlock       = "block"
	tagYggdrasil   = "yggdrasil"
	tagMixed       = "mixed-in"
	tagSystemProxy = "system-proxy-in"
	tagTun         = "tun-in"
	localhost      = "127.0.0.1"
	yggdrasilRange = "200::/7"
	lanZone        = "niko.internal"

	localProxyUser          = "nekobox-app"
	exportSecretPlaceholder = "<a secret of the app, not exported>"
	outsideVPNPackage       = "niko:outside-vpn"
	privateVLAN4Client      = "172.19.0.1"
	privateVLAN6Client      = "fdfe:dcba:9876::1"
)

// RuleSetsInbound is the inbound the desktop service's rule-set downloads come in by (nikoservice's dialThroughCore):
// no inbound of the config, a tag a route rule matches. They go by the rules, and where only the programs chosen go
// through Niko, one no rule takes goes through the proxy, not direct as the rest (a list's host from the computer's
// own address).
const RuleSetsInbound = "rule-sets-in"

var (
	tlsFragmentTypes = setOf("vmess", "vless", "trojan", "http", "anytls", "shadowtls")
	tlsPinTypes      = setOf("vmess", "vless", "trojan", "http", "anytls", "shadowtls", "hysteria", "hysteria2", "tuic",
		"naive")
	udpDesyncTypes = setOf("hysteria2", "tuic")
)

// Build is buildConfig(input, forTest, forExport, notes = false) of the app: the same config of the same input, its
// quirks included, and the same warnings. On an error, Result holds the warnings told before it.
func Build(in Input) (Result, error) {
	b := &builder{in: in, s: &in.Settings, dev: in.Device, forTest: in.ForTest, forExport: in.ForExport}
	if b.dev == nil {
		b.dev = NewFixedDevice(in.Apps, in.PrivateDNS)
	}
	b.ruleSetFiles = in.RuleSets
	if b.ruleSetFiles == nil {
		b.ruleSetFiles = noRuleSets{}
		if len(in.RuleSetFiles) > 0 {
			b.ruleSetFiles = FixedRuleSets{Dir: GoldenRuleSetDir, Files: in.RuleSetFiles}
		}
	}
	switch in.Platform {
	case "", PlatformAndroid:
	case PlatformWindows, PlatformLinux:
		b.desktop = true
	default:
		return Result{}, fmt.Errorf("unknown platform %q", in.Platform)
	}
	config, err := b.build()
	if err != nil {
		return Result{Warnings: b.warnings}, err
	}
	b.result.Config, b.result.Warnings = config, b.warnings
	return b.result, nil
}

// option is a SingBoxOption on its way to the config: its own map (the builder's, as Outbound gives it, or the typed
// fields), _hack_config_map merged over it and _hack_custom_config merged last (mergeJSON), as the app's Gson adapter
// writes it.
type option struct {
	base   object
	hack   object
	custom string
	// wireGuard: an Endpoint_WireGuardOptions
	wireGuard bool
}

func newOption(base object) *option { return &option{base: base, hack: object{}} }

// knocksSPA2 reports whether a knock outbound of the build knocks with SPA v2 (a raycontrol node's).
func (b *builder) knocksSPA2() bool {
	for _, o := range b.outbounds {
		if _, spa2 := o.hack["spa_v2"]; spa2 && o.base["type"] == "knock" {
			return true
		}
	}
	return false
}

// asMap is SingBoxOption.asMap: what the config gets of it.
func (o *option) asMap() (object, error) {
	m := deepCopy(o.base).(object)
	mergeMap(m, deepCopy(o.hack).(object))
	if err := mergeJSON(m, o.custom); err != nil {
		return nil, err
	}
	if err := asMap(m); err != nil {
		return nil, err
	}
	return m, nil
}

// builder is one build: buildConfig's state.
type builder struct {
	in           Input
	s            *Settings
	dev          Device
	ruleSetFiles RuleSets
	forTest      bool
	forExport    bool
	// desktop: the config of a computer's (Windows or Linux), not the phone's (desktop.go)
	desktop bool
	// result: what the build gives beside the config (its system proxy)
	result   Result
	warnings []string

	all      []*Profile
	byID     map[int64]*Profile
	groups   map[int64]*Group
	proxy    *Profile
	group    *Group
	isVPN    bool
	ipv6Mode int

	buildAuto, buildSelector bool
	useFakeDNS, needSniff    bool
	// honest connect: an outbound waits for its dial (set where it is built), why the apps' connections through the VPN
	// do not come with their names (namesOff), and whether the names of the rules that go direct get FakeDNS
	// addresses (variant A, honestDirectNames)
	awaitsDial     bool
	chainAwaits    bool            // the chain buildChain built last has an outbound that waits for its dial
	awaitingTags   map[string]bool // the outbounds that wait for their dial: a chain that reuses one waits as it does
	honestNamesOff HonestOff
	honestDirect   bool

	tagMap          javaLongMap
	globalOutbounds map[int64]string
	selectorNames   []string
	// domainListDNSDirectForce in its order: a HashSet of it goes into the DNS rule
	directForce []string
	// bypassDNSBeans: the entry hops' beans, a HashSet (addBypassDNSBean)
	bypassDNSBeans []nikofmt.Bean
	userDNSRules   []object
	// the DNS rules of the rules the subscription enforces: above the user's, and with «DNS routing» off too; with a
	// FakeDNS rule among them the server is there for them with the user's FakeDNS off (enforceRules)
	enforcedDNSRules  []object
	enforcesByFakeDNS bool
	// the enforced rules' route rules and rule-sets, to put back where the user's JSON takes them (reinsertEnforced)
	enforcedRoute []*option
	enforcedSets  []object
	// the outbounds to the relays' own entries the enforced rules lead to, the relays by their ids, and what goes there:
	// the apps and the sets' tags (config_relay.go)
	relayOutbounds []*option
	relayEntries   []string
	relayUIDs      []any
	relaySets      []string
	// the build's DNS rules before the first enforced one (reinsertEnforced)
	dnsBeforeEnforced []object

	inbounds   []object
	outbounds  []*option
	endpoints  []*option
	routeRules []*option
	ruleSets   []object
	// remoteRuleSetDetour: the outbound the core's own downloads of remote rule-sets go through where the route's final
	// is not the proxy (programsOnly); "" for the final's (the core's default)
	remoteRuleSetDetour string

	// tun is VPN mode's inbound
	tun object
	// systemInbound: a computer's local proxy with no login for the system proxy alone, beside the one open to the LAN
	// (addSystemProxyInbound)
	systemInbound bool

	yggdrasil         bool
	yggdrasilEndpoint *option
	// the proxy reaches its server through the mesh: then the mesh cannot reach its peers through the proxy
	proxyThroughYggdrasil bool
	tunnelledHop          bool
	buildingProxy         bool
	// the mesh nodes of Yggdrasil profiles (niko-ygg), one per device key: key → tag and peer, in their order
	yggProfileKeys []string
	yggProfileTags map[string][2]string
	// nodeDoH: the raycontrol node whose DoH is the remote DNS, through its knock nodeDoHKnock (ray.go)
	nodeDoH      *nikoray.Node
	nodeDoHKnock string
	// lan: the user's other devices on the nodes' LANs (config_lan.go)
	lan lanConfig
	// slipstreamRules: the rules of the slipstream clients' mapping ports (slipstream.go)
	slipstreamRules []object
}

func (b *builder) warn(format string, rule *Rule) {
	b.warnings = append(b.warnings, fmt.Sprintf(format, rule.displayName()))
}

// The store (ConfigStore.Of): the profiles, groups and rules in the database's orders.

func (b *builder) profile(id int64) *Profile { return b.byID[id] }

// profilesByIDs is ConfigStore.profiles: those of the ids, by id.
func (b *builder) profilesByIDs(ids map[int64]bool) []*Profile {
	sorted := append([]*Profile(nil), b.all...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	var out []*Profile
	for _, p := range sorted {
		if ids[p.ID] {
			out = append(out, p)
		}
	}
	return out
}

// profilesOf is a group's profiles in their order.
func (b *builder) profilesOf(groupID int64) []*Profile {
	var out []*Profile
	for _, p := range b.all {
		if p.Group == groupID {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Order < out[j].Order })
	return out
}

// enabledRules are the enabled rules in their order.
func (b *builder) enabledRules() []*Rule {
	var out []*Rule
	for i := range b.in.Rules {
		if b.in.Rules[i].Enabled {
			out = append(out, &b.in.Rules[i])
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UserOrder < out[j].UserOrder })
	return out
}

func (b *builder) build() ([]byte, error) {
	in := b.in
	s := b.s
	b.byID = map[int64]*Profile{}
	for i := range in.Profiles {
		p := &in.Profiles[i]
		if p.Bean == nil {
			return nil, fmt.Errorf("profile %d has no bean", p.ID)
		}
		b.all = append(b.all, p)
		b.byID[p.ID] = p
	}
	b.groups = map[int64]*Group{}
	for i := range in.Groups {
		b.groups[in.Groups[i].ID] = &in.Groups[i]
	}
	for _, p := range b.all {
		if p.ID == in.Profile {
			b.proxy = p
			break
		}
	}
	if b.proxy == nil {
		return nil, fmt.Errorf("%w: %d", errNoProfile, in.Profile)
	}

	// a custom config (ConfigBean of type 0) is the config, as it is
	if c, ok := b.proxy.Bean.(*nikofmt.ConfigBean); ok && c.Type != nil && *c.Type == 0 {
		if b.s.HonestConnect && !b.forTest && !b.forExport {
			b.result.HonestOff = HonestCustomJSON
		}
		return []byte(str(c.Config)), nil
	}

	b.globalOutbounds = map[int64]string{}
	b.group = b.groups[b.proxy.Group]
	var extraRules []*Rule
	extraProxies := []*Profile{}
	if !b.forTest {
		extraRules = b.enabledRules()
		// a computer's programs through Niko or not ahead of the rules (D-RULES-06)
		if rule := b.programsRule(); rule != nil {
			extraRules = append([]*Rule{rule}, extraRules...)
		}
		ids := map[int64]bool{}
		for _, r := range extraRules {
			if r.Outbound > 0 && r.Outbound != b.proxy.ID {
				ids[r.Outbound] = true
			}
		}
		extraProxies = b.profilesByIDs(ids)
	}
	// auto select (urltest) takes precedence over the manual selector
	b.buildAuto = !b.forTest && b.group != nil && b.group.AutoSelect && !b.forExport
	b.buildSelector = !b.forTest && b.group != nil && b.group.IsSelector && !b.forExport && !b.buildAuto
	b.isVPN = s.isVPN()
	bind := localhost
	// an exported config is run elsewhere, and its login is written in this file: no proxy for a whole network
	if !b.forTest && !b.forExport && s.AllowAccess {
		bind = "0.0.0.0"
	}
	remoteDNS := dnsLines(s.RemoteDNS)
	directDNS := dnsLines(s.DirectDNS)
	b.useFakeDNS = s.EnableFakeDNS && !b.forTest
	// a plan with a rule on a set of names has every connection sniffed, whatever the switch says (enforcedByName)
	b.needSniff = s.TrafficSniffing > 0 || b.enforcedByName()
	// asked of the device only where honest connect is on in a running config, as before
	if s.HonestConnect && !b.forTest && !b.forExport {
		_, privateDNS := b.dev.StrictPrivateDNSHost()
		b.honestNamesOff = namesOff(b.isVPN, b.useFakeDNS, privateDNS,
			changesDNSAnswers(s.GlobalCustomConfig) || changesDNSAnswers(str(nikofmt.Base(b.proxy.Bean).CustomConfigJson)))
	}
	b.ipv6Mode = s.IPv6Mode
	if b.forTest {
		b.ipv6Mode = ipv6Enable
	}

	// an exported config is shared: it carries no secret of this install
	var experimental object
	if !b.forTest && !b.forExport && s.EnableClashAPI {
		experimental = object{"clash_api": object{"external_controller": "127.0.0.1:9090",
			"external_ui": "../files/yacd", "secret": s.Secrets.ClashAPI}}
	}
	// a test core's log level, set while a test run goes, is never set here (testLogLevel null)
	logLevel := map[int]string{0: "panic", 1: "warn", 2: "info", 3: "debug", 4: "trace"}[s.LogLevel]
	if logLevel == "" {
		logLevel = "info"
	}
	dns := object{}
	// answer from an expired cache entry at once and refresh it in the background
	if !b.forTest && s.DNSOptimisticCache {
		dns["optimistic"] = true
	}

	if !b.forTest {
		if err := b.addInbounds(bind); err != nil {
			return nil, err
		}
	}
	if err := b.addForwards(); err != nil {
		return nil, err
	}

	route := object{"auto_detect_interface": true, "default_domain_resolver": "dns-direct"}

	if !b.forTest {
		// quirk kept: the local proxy's tag is there also where its inbound is not (VPN mode without it)
		inboundTags := b.mixedTags()
		if b.isVPN {
			inboundTags = append([]any{tagTun}, inboundTags...)
		}
		if s.ResolveDestination {
			b.addRule(object{"inbound": inboundTags, "action": "resolve", "strategy": b.genDomainStrategy()})
		}
	}

	// Yggdrasil (experimental): the mesh endpoint, 200::/7 through it ahead of user rules
	b.yggdrasil = s.YggdrasilEnabled
	var yggdrasilInboundRule object
	if b.yggdrasil && !b.forTest {
		key := s.Secrets.YggdrasilKey
		if b.forExport {
			key = exportSecretPlaceholder
		}
		b.addYggdrasilEndpoint(key)
		yggdrasilInboundRule = object{"inbound": []any{tagYggdrasil}}
		// a computer opens the ports named and never every one: its programs listen on 127.0.0.1 as if nobody else came
		// there, and the public mesh is anybody
		if s.YggdrasilAllowInbound && !b.desktop || b.desktop && parseMeshPorts(s.YggdrasilInboundPorts) != nil {
			yggdrasilInboundRule["outbound"] = tagDirect
		} else {
			yggdrasilInboundRule["action"] = "reject"
		}
		b.addRule(object{"ip_cidr": []any{yggdrasilRange}, "outbound": tagYggdrasil})
	}

	// build outbounds
	b.buildingProxy = true
	var final string
	switch {
	case b.buildSelector:
		// honest where every profile the group may switch to waits for its dial
		profiles := b.profilesOf(b.group.ID)
		all := len(profiles) > 0
		for _, p := range profiles {
			tag, err := b.buildChain(p.ID, p)
			if err != nil {
				return nil, err
			}
			b.tagMap.put(p.ID, tag)
			all = all && b.chainAwaits
		}
		b.awaitsDial = all
		selector := object{"type": "selector", "tag": tagProxy, "outbounds": strings2any(b.tagMap.values())}
		if tag, ok := b.tagMap.get(b.proxy.ID); ok {
			selector["default"] = tag
		}
		b.outbounds = append([]*option{newOption(selector)}, b.outbounds...)
		final = tagProxy
	case b.buildAuto:
		profiles := b.profilesOf(b.group.ID)
		all := len(profiles) > 0
		// on a computer, no naive profile of a node that refuses unproven devices among the choice: it would fall
		// on a profile whose every flow is refused. Built still, for the rules that name it; all of them such: the
		// group as it is, the node says why
		var members, refused []string
		for _, p := range profiles {
			tag, err := b.buildChain(p.ID, p)
			if err != nil {
				return nil, err
			}
			b.tagMap.put(p.ID, tag)
			all = all && b.chainAwaits
			if b.attestRefuses(p) {
				refused = append(refused, tag)
			} else {
				members = append(members, tag)
			}
		}
		if len(members) == 0 {
			members = refused
		}
		b.awaitsDial = all
		urltest := object{"type": "urltest", "tag": tagProxy, "outbounds": strings2any(members),
			"url": s.ConnectionTestURL, "interval": "3m", "tolerance": int64(50)}
		b.outbounds = append([]*option{newOption(urltest)}, b.outbounds...)
		final = tagProxy
	default:
		tag, err := b.buildChain(0, b.proxy)
		if err != nil {
			return nil, err
		}
		final = tag
		b.awaitsDial = b.chainAwaits
	}
	// only the programs chosen go through Niko: the rest direct, but the service's downloads (RuleSetsInbound) and the
	// core's own of remote rule-sets (generateRuleSet)
	proxyFinal := final
	if b.programsOnly() {
		final = tagBypass
		b.remoteRuleSetDetour = proxyFinal
	}
	route["final"] = final
	// a single profile that carries UDP inside a stream: QUIC refused, so browsers go to TCP at once
	refuseQuic := !b.forTest && !b.buildSelector && !b.buildAuto && s.RefuseQuicOverStreams &&
		udpRidesAStream(b.resolveChain(b.proxy))
	b.buildingProxy = false
	// Yggdrasil peers through the proxy, unless the proxy itself needs the mesh
	if b.yggdrasil && !b.forTest && s.YggdrasilPeersViaProxy && !b.proxyThroughYggdrasil && b.yggdrasilEndpoint != nil {
		b.yggdrasilEndpoint.hack["detour"] = tagProxy
	}
	// the rules' profiles
	for _, p := range extraProxies {
		// built already as one of the group's: a second one of a chain, or of a profile with hops, would have the same tags
		if _, ok := b.tagMap.get(p.ID); ok {
			continue
		}
		tag, err := b.buildChain(p.ID, p)
		if err != nil {
			return nil, err
		}
		b.tagMap.put(p.ID, tag)
	}

	// the user's other devices on the nodes' LANs, and what the Yggdrasil profiles' mesh nodes let in (config_lan.go)
	b.addLAN()

	// WireGuard requires a real destination for UDP, FakeDNS addresses included: resolved before routing
	if !b.forTest && !s.ResolveDestination && b.hasWireGuard() {
		inbound := b.mixedTags()
		if b.isVPN {
			inbound = append([]any{tagTun}, inbound...)
		}
		b.addRule(object{"inbound": inbound, "network": []any{"udp"}, "action": "resolve",
			"strategy": b.genDomainStrategy()})
	}

	// the rules the subscription enforces, above every rule of the user's (config_enforce.go)
	if err := b.enforceRules(refuseQuic); err != nil {
		return nil, err
	}
	// honest connect, variant A: with «DNS routing», the names of the rules that go direct get FakeDNS addresses where
	// the TUN's apps can be honest; their resolve by the direct DNS comes before the rule (honestDirectNames)
	// with rules the subscription enforces too: theirs stand above the user's, in the DNS as in the route
	b.honestDirect = !b.forTest && !b.forExport && s.HonestConnect && b.needSniff && s.EnableDNSRouting &&
		b.awaitsDial && b.honestNamesOff == "" && s.TunImplementation == tunGVisor
	if err := b.userRules(extraRules, refuseQuic); err != nil {
		return nil, err
	}
	b.ruleSets = distinctByTag(b.ruleSets)

	// remote rule-sets and FakeDNS's addresses live in the cache file across restarts, and an SPA v2 knock outbound's
	// carrier that opened its node on the network (knock_carrier)
	hasRemote := false
	for _, r := range b.ruleSets {
		hasRemote = hasRemote || r["type"] == "remote"
	}
	if !b.forTest && (b.useFakeDNS || b.enforcesByFakeDNS || hasRemote || b.knocksSPA2()) {
		if experimental == nil {
			experimental = object{}
		}
		cache := object{"enabled": true, "path": "cache.db"}
		if b.useFakeDNS || b.enforcesByFakeDNS {
			cache["store_fakeip"] = true
		}
		experimental["cache_file"] = cache
	}

	for _, freedom := range []string{tagDirect, tagBypass} {
		b.outbounds = append(b.outbounds, newOption(object{"tag": freedom, "type": "direct"}))
	}

	// Bypass Lookup for the first profile
	for _, bean := range b.bypassDNSBeans {
		serverAddr := str(nikofmt.Base(bean).ServerAddress)
		if c, ok := bean.(*nikofmt.ConfigBean); ok {
			config, err := nikofmt.GsonMap(str(c.Config))
			if err != nil {
				return nil, fmt.Errorf("%s: custom config: %w", nikofmt.DisplayName(bean), err)
			}
			if config == nil {
				// a null read into a map Kotlin holds as not null
				return nil, errors.New("fromJson(...) must not be null")
			}
			if server, ok := config["server"]; ok && server != nil {
				serverAddr = javaToString(server)
			}
		}
		if !nikofmt.IsIPAddress(serverAddr) {
			b.directForce = append(b.directForce, "full:"+serverAddr)
		}
	}
	for _, address := range remoteDNS {
		if strings.Contains(address, "://") {
			address = substringAfter(address, "://")
		}
		if host, ok := nikofmt.OkHTTPHost("https://" + address); ok && !nikofmt.IsIPAddress(host) {
			b.directForce = append(b.directForce, "full:"+host)
		}
	}

	dnsServers, err := b.dnsServers(remoteDNS, directDNS)
	if err != nil {
		return nil, err
	}

	// server address lookups go straight to a transport, so they need the direct strategy
	if strategy, ok := b.autoDNSDomainStrategy(s.domainStrategy("dns-direct")); ok {
		for _, server := range dnsServers {
			if resolver, ok := server["domain_resolver"]; ok {
				server["domain_resolver"] = object{"server": resolver, "strategy": strategy}
			}
		}
		route["default_domain_resolver"] = object{"server": "dns-direct", "strategy": strategy}
	}

	// an echo no outbound carries is refused instead of answered by the TUN (a field of the core fork's)
	if !b.forTest && !b.forExport && s.IcmpNoLocalReply {
		route["icmp_no_local_reply"] = true
	}

	dnsFinal := "dns-remote"
	if b.forTest || b.programsOnly() {
		dnsFinal = "dns-direct"
	}
	dns["final"] = dnsFinal

	// the enforced rules' DNS rules, whatever «DNS routing» says, then the user's own
	var dnsRules []object
	dnsRules = append(dnsRules, b.enforcedDNSRules...)
	if s.EnableDNSRouting {
		for _, r := range b.userDNSRules {
			if !dnsRuleEmpty(r) {
				dnsRules = append(dnsRules, r)
			}
		}
	}

	// the devices' names on a LAN; nothing else under niko.internal ever goes out
	if !b.forTest {
		server, rule := b.lanDNS()
		if server != nil {
			dnsServers = append(dnsServers, server)
		}
		dnsRules = append([]object{rule}, dnsRules...)
	}

	if b.forTest {
		dnsRules = nil
	} else {
		// per-app proxy: an app left out of the VPN, bound to tun0, refused (below the DNS hijack); the phone's
		// VpnService alone leaves apps out, a computer's programs go by their rules. A hotspot's devices let through
		// the VPN look the same (no owner): allowTethering drops the guard
		if b.isVPN && s.ProxyApps && !s.AllowTethering && !b.desktop {
			b.prependRules(outsideVPNGuard())
		}
		// built-in DNS rules
		b.prependRules(object{"protocol": []any{"dns"}, "action": "hijack-dns"})
		b.prependRules(object{"port": []any{int64(53)}, "action": "hijack-dns"})
		// sniff must run before protocol matching
		if b.needSniff {
			b.prependRules(object{"inbound": b.sniffInbounds(), "action": "sniff"})
		}
		if yggdrasilInboundRule != nil {
			var meshRules []object
			if yggdrasilInboundRule["outbound"] == tagDirect {
				if own := b.ownListenPorts(experimental); len(own) > 0 {
					meshRules = append(meshRules, object{"inbound": []any{tagYggdrasil}, "port": own,
						"action": "reject"})
				}
				// the ports the user opened, or every other one
				if open := parseMeshPorts(s.YggdrasilInboundPorts); open != nil {
					rule := object{"inbound": []any{tagYggdrasil}, "outbound": tagDirect}
					open.put(rule)
					meshRules = append(meshRules, rule, object{"inbound": []any{tagYggdrasil}, "action": "reject"})
				} else {
					meshRules = append(meshRules, yggdrasilInboundRule)
				}
			} else {
				meshRules = append(meshRules, yggdrasilInboundRule)
			}
			b.prependRules(meshRules...)
		}
		// LAN direct (D-SET-16) on a computer is this rule: auto_route leaves the networks the computer is on to
		// their own routes (more specific than the TUN's on Windows, the main table's first on Linux), and what of a
		// private network reaches the core (one behind a router, a request to the local proxy) goes direct by it.
		// The phone's other way, the VPN's routes without the LAN (bypassLan), is VpnService's; the app's rule-set
		// downloads (ThroughCore, by RuleSetsInbound) to a LAN address go directly then, above every rule, as an app's
		// connection to it goes around the VPN, not by the final, the proxy, which can not reach it
		if b.isVPN && s.BypassLan && !b.forExport && !b.desktop {
			b.prependRules(object{"inbound": []any{RuleSetsInbound}, "ip_is_private": true, "outbound": tagBypass})
		}
		if s.BypassLanInCore {
			b.addRule(object{"outbound": tagBypass, "ip_is_private": true})
		}
		// block mcast
		b.addRule(object{"ip_cidr": []any{"224.0.0.0/3", "ff00::/8"}, "source_ip_cidr": []any{"224.0.0.0/3",
			"ff00::/8"}, "action": "reject"})
		// QUIC that would reach the final outbound, the proxy, refused
		if refuseQuic {
			b.addRule(quicRefusal(b.needSniff))
		}
		if b.useFakeDNS || b.enforcesByFakeDNS {
			dnsServers = append(dnsServers, object{"type": "fakeip", "tag": "dns-fake",
				"inet4_range": "198.18.0.0/15", "inet6_range": "fc00::/18"})
			// every other name of the TUN's programs: only with the user's FakeDNS
			if b.useFakeDNS {
				dnsRules = append(dnsRules, object{"inbound": []any{tagTun}, "server": "dns-fake",
					"disable_cache": true})
			}
			// the host of strict Private DNS resolved for real, above every rule that would give it a fake address;
			// not in an exported config
			if !b.forExport {
				if host, ok := b.dev.StrictPrivateDNSHost(); ok {
					if host = strings.TrimRight(nikofmt.KtLowercase(host), "."); host != "" {
						dnsRules = append([]object{{"domain": []any{host}, "server": "dns-remote"}}, dnsRules...)
					}
				}
			}
		}
		// force bypass (always top DNS rule)
		if len(b.directForce) > 0 {
			rule := object{"server": "dns-direct"}
			b.makeDNSRule(rule, javaHashSetOrder(b.directForce, javaStringHash))
			dnsRules = append([]object{rule}, dnsRules...)
		}
	}
	// to the user's other devices, and nothing else of niko.internal; then what comes in through the mesh nodes
	if !b.forTest {
		b.prependRules(b.lanRules()...)
	}
	b.prependRules(b.meshInboundRules(experimental)...)
	// slipstream's queries from its mapping ports go out as they are, above the DNS hijack (port 53)
	b.prependRules(b.slipstreamRules...)

	if strategy, ok := b.autoDNSDomainStrategy(s.domainStrategy(dnsFinal)); ok {
		dns["strategy"] = strategy
	}
	for _, rule := range dnsRules {
		delete(rule, "strategy")
		switch server := rule["server"]; server {
		case "dns-direct", "dns-remote":
			if strategy, ok := b.autoDNSDomainStrategy(s.domainStrategy(server.(string))); ok {
				rule["strategy"] = strategy
			}
		case "dns-fake":
			rule["strategy"] = "ipv4_only"
			// a computer's browsers outlive the VPN: an address of FakeDNS kept for the core's ten minutes led nowhere
			// once it was off, and pages hung on it. Asked again soon, the core gives the same one while it runs
			if b.desktop {
				rule["rewrite_ttl"] = int64(desktopFakeTTL)
			}
		case tagDNSLan:
			rule["strategy"] = "ipv6_only"
		}
	}

	// the service's rule-set downloads that no rule took: through the proxy, where the rest goes direct
	if b.programsOnly() {
		b.addRule(object{"inbound": []any{RuleSetsInbound}, "outbound": proxyFinal})
	}

	// the config: each option as it writes itself, then the settings' custom config, then the profile's
	dns["servers"] = objects2any(dnsServers)
	dns["rules"] = objects2any(dnsRules)
	b.dnsBeforeEnforced = rulesBefore(dnsRules, b.enforcedDNSRules)
	b.forwardRules()
	routeRules, err := optionMaps(b.routeRules)
	if err != nil {
		return nil, err
	}
	route["rules"] = routeRules
	route["rule_set"] = objects2any(b.ruleSets)
	outbounds, err := optionMaps(b.outbounds)
	if err != nil {
		return nil, err
	}
	endpoints, err := optionMaps(b.endpoints)
	if err != nil {
		return nil, err
	}
	config := object{"log": object{"level": logLevel}, "dns": dns, "inbounds": objects2any(b.inbounds),
		"outbounds": outbounds, "endpoints": endpoints, "route": route}
	if experimental != nil {
		config["experimental"] = experimental
	}
	if !b.forTest {
		if err := mergeJSON(config, s.GlobalCustomConfig); err != nil {
			return nil, err
		}
	}
	if err := asMap(config); err != nil {
		return nil, err
	}
	if err := mergeJSON(config, str(nikofmt.Base(b.proxy.Bean).CustomConfigJson)); err != nil {
		return nil, err
	}
	if err := asMap(config); err != nil {
		return nil, err
	}
	// the user's JSON cannot drop or get round the rules the subscription enforces: where it replaced the lists they
	// stood in or put a rule above them, they are put back on top, below what the build put ahead of them (no plan: nothing)
	enforcedRoute, routePrefix := b.enforcedRouteMaps(routeRules)
	relayOutbounds, err := optionMaps(b.relayOutbounds)
	if err != nil {
		return nil, err
	}
	reinsertOutbounds(config, relayOutbounds)
	reinsertEnforced(config, b.enforcedSets, enforcedRoute, routePrefix, b.enforcedDNSRules, b.dnsBeforeEnforced, dnsServers)
	// honest connect: TCP is sniffed on ports 80 and 443 alone, where the app's connection waits for the dial and no
	// rule of the finished config needs more (narrowSniff). A field of the core fork's makes it honest (await_dial),
	// so not in an export
	if b.needSniff && !b.forTest && !b.forExport && s.HonestConnect {
		deferring := b.mixedTags()
		if b.isVPN && s.TunImplementation == tunGVisor {
			deferring = append([]any{tagTun}, deferring...)
		}
		_, privateDNS := b.dev.StrictPrivateDNSHost()
		enforcedOff := enforcedNamesOff(b.isVPN, privateDNS, replacesFakeDNS(s.GlobalCustomConfig) ||
			replacesFakeDNS(str(nikofmt.Base(b.proxy.Bean).CustomConfigJson)))
		// a plan by addresses alone matches without a sniff: only a set of names is the system DNS's to hide
		if b.desktop && b.enforcedByName() {
			enforcedOff = desktopEnforcedNamesOff(enforcedOff)
		}
		b.result.HonestOff = narrowSniff(config, sniffNarrowing{inbounds: b.sniffInbounds(), deferring: deferring,
			isVPN: b.isVPN, awaitsDial: b.awaitsDial, namesOff: b.honestNamesOff, enforcedNamesOff: enforcedOff})
	} else if !b.forTest && !b.forExport && s.HonestConnect {
		// nothing sniffed: every connection waits for its dial where an outbound waits and the stack lets it
		switch {
		case !b.awaitsDial:
			b.result.HonestOff = HonestNode
		case b.isVPN && s.TunImplementation != tunGVisor:
			b.result.HonestOff = HonestStack
		}
	}
	// variant A once honest connect holds; where the finished config keeps it off (a rule by protocol, the user's
	// JSON), the direct rules' names are the direct DNS's again
	if b.honestDirect {
		if b.result.HonestOff == "" {
			strategy, _ := b.autoDNSDomainStrategy(s.domainStrategy("dns-direct"))
			honestDirectNames(config, strategy)
		} else {
			dropHonestDirectNames(config)
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// access from the LAN: the finished rules keep other devices off this device itself
	if bind != localhost && localProxyWanted(b.isVPN, s) {
		guardLanDirect(config)
	}
	if err := enc.Encode(config); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// addInbounds are the TUN (VPN mode) and the local proxy, where it opens.
func (b *builder) addInbounds(bind string) error {
	s := b.s
	if b.isVPN {
		stack := "mixed"
		switch s.TunImplementation {
		case tunGVisor:
			stack = "gvisor"
		case tunSystem:
			stack = "system"
		}
		address := []any{privateVLAN4Client + "/28", privateVLAN6Client + "/126"}
		switch b.ipv6Mode {
		case ipv6Disable:
			address = []any{privateVLAN4Client + "/28"}
		case ipv6Only:
			address = []any{privateVLAN6Client + "/126"}
		}
		b.tun = object{"type": "tun", "tag": tagTun, "stack": stack, "mtu": int64(s.MTU), "address": address}
		if b.desktop {
			b.desktopTun(b.tun)
		}
		b.inbounds = append(b.inbounds, b.tun)
	}
	// in VPN mode the port only serves what the user set it up for
	if localProxyWanted(b.isVPN, s) {
		mixed := object{"type": "mixed", "tag": tagMixed, "listen": bind, "listen_port": int64(s.MixedPort)}
		systemProxy := b.desktop && !b.isVPN && !b.forTest && !b.forExport && b.systemProxy()
		users := localProxyUsers(b.isVPN, s)
		if systemProxy {
			b.result.SystemProxy = &SystemProxy{Server: localhost, Port: s.MixedPort}
		}
		if users != nil {
			list := []any{}
			for _, u := range users {
				if b.forExport {
					u["password"] = exportSecretPlaceholder
				}
				list = append(list, u)
			}
			mixed["users"] = list
		}
		b.inbounds = append(b.inbounds, mixed)
		// the port asks for the app's own login alone, which nothing of the computer knows, and the system proxy
		// carries no login: it gets a port of its own
		if systemProxy && users != nil && nikofmt.KtIsBlank(s.Secrets.MixedPassword) {
			return b.addSystemProxyInbound()
		}
	}
	return nil
}

// addSystemProxyInbound is the system proxy's own local proxy, for a computer in proxy mode with access from the LAN
// and no password of the user's, where the local proxy asks for the app's own login alone (localProxyUsers) and the
// system, which sends none, could use none of it: a mixed inbound of 127.0.0.1 alone with no login, on a free port the
// device gives (Device.Port, from the system in the daemon), which the system proxy is. That is the local proxy as it
// is without access from the LAN. With a password of the user's there is none: the one local proxy is the system's,
// and the browser asks for the user's login. A device on the LAN never reaches it, so the guard of lan_guard.go needs
// none for it; and an export or a test has no system proxy and so none of this.
func (b *builder) addSystemProxyInbound() error {
	port, err := b.systemProxyPort()
	if err != nil {
		return err
	}
	b.inbounds = append(b.inbounds, object{"type": "mixed", "tag": tagSystemProxy, "listen": localhost,
		"listen_port": int64(port)})
	b.systemInbound = true
	b.result.SystemProxy = &SystemProxy{Server: localhost, Port: port}
	return nil
}

// systemProxyPort is a free local port of the device's that no other port of this config takes (the local proxy's, the
// Clash API's, a forward's). With none the build fails: the system proxy never points at a port that asks for a login
// nothing of the computer has.
func (b *builder) systemProxyPort() (int, error) {
	taken := map[int]bool{b.s.MixedPort: true}
	if b.s.EnableClashAPI {
		taken[9090] = true
	}
	// the forwards are checked as a whole later (addForwards): here their ports alone
	forwards, _ := ParseForwards(b.s.Forwards)
	for _, f := range forwards {
		taken[f.Listen] = true
	}
	for range 8 {
		port := b.dev.Port()
		if port <= 0 {
			break
		}
		if !taken[port] {
			return port, nil
		}
	}
	return 0, errors.New("no free local port for the system proxy: turn the system proxy off, or the access from " +
		"the LAN, or give the local proxy a password")
}

// mixedTags are the tags of the inbounds that are the local proxy: the rules that name it (the sniffing, the resolve
// of the destination) name the system proxy's own too, the same proxy of the same traffic.
func (b *builder) mixedTags() []any {
	if b.systemInbound {
		return []any{tagMixed, tagSystemProxy}
	}
	return []any{tagMixed}
}

// dnsServers are the local, direct and (but in a test) remote DNS servers of the settings.
func (b *builder) dnsServers(remoteDNS, directDNS []string) ([]object, error) {
	var dnsServers []object
	local, err := dnsServerFromAddress("local", "dns-local", nil, nil)
	if err != nil {
		return nil, err
	}
	dnsServers = append(dnsServers, local)
	if len(directDNS) == 0 {
		return nil, errors.New("No direct DNS, check your settings!")
	}
	direct, err := dnsServerFromAddress(directDNS[0], "dns-direct", nil, ptrTo("dns-local"))
	if err != nil {
		return nil, err
	}
	dnsServers = append(dnsServers, direct)
	if !b.forTest && b.nodeDoH != nil {
		server, err := nodeDoHServer(b.nodeDoH, b.nodeDoHKnock)
		if err != nil {
			return nil, err
		}
		dnsServers = append(dnsServers, server)
	} else if !b.forTest {
		if len(remoteDNS) == 0 {
			return nil, errors.New("No remote DNS, check your settings!")
		}
		// a line each: one is dns-remote itself; more are dns-remote-1..N, asked in order by dns-remote, a fallback
		// server of the core fork's that moves on when one fails or keeps silent. Not in an export: a core of
		// sing-box's own has no fallback, an export keeps the first line. A line after the first is a server only
		// where the proxy carries it: local or dhcp:// is the system's resolver, which goes around the proxy
		// whatever its detour, and a line the build cannot read is left out too (the app says so in its log): the
		// build took the first line alone before, the rest never fails it
		lines := remoteDNS
		if b.forExport {
			lines = lines[:1]
		}
		first, err := b.remoteDNSServer(lines[0], "dns-remote")
		if err != nil {
			return nil, err
		}
		members := []object{first}
		for _, line := range lines[1:] {
			member, err := b.remoteDNSServer(line, "dns-remote")
			if err != nil || member["type"] == "local" {
				continue
			}
			members = append(members, member)
		}
		if len(members) == 1 {
			dnsServers = append(dnsServers, first)
		} else {
			tags := make([]any, 0, len(members))
			for i, member := range members {
				tag := "dns-remote-" + strconv.Itoa(i+1)
				member["tag"] = tag
				tags = append(tags, tag)
			}
			fallback := object{"type": "fallback", "tag": "dns-remote", "servers": tags}
			// a DNS tunnel's first query (the name, the dial, TLS, all through the tunnel) takes longer than the
			// core's 4 s: cut short, the connection half made would be thrown away
			if b.tunnelledHop {
				fallback["timeout"] = "8s"
			}
			dnsServers = append(dnsServers, fallback)
			dnsServers = append(dnsServers, members...)
		}
	}
	return dnsServers, nil
}

// remoteDNSServer is a line of the remote DNS as a server of its own: through the proxy, its name by dns-direct.
func (b *builder) remoteDNSServer(address, tag string) (object, error) {
	remote, err := dnsServerFromAddress(address, tag, ptrTo(tagProxy), ptrTo("dns-direct"))
	if err != nil {
		return nil, err
	}
	// the same resolver over a TCP transport: UDP, DoQ and DoH3 cannot pass a DNS tunnel
	if b.tunnelledHop {
		switch remote["type"] {
		case "udp":
			remote["type"] = "tcp"
		case "quic":
			remote["type"] = "tls"
			delete(remote, "server_port")
		case "h3":
			remote["type"] = "https"
			delete(remote, "server_port")
		}
	}
	return remote, nil
}

// addRule and prependRules add route rules at the end, and at the start in their order.
func (b *builder) addRule(rule object) { b.routeRules = append(b.routeRules, newOption(rule)) }

func (b *builder) prependRules(rules ...object) {
	head := make([]*option, len(rules))
	for i, r := range rules {
		head[i] = newOption(r)
	}
	b.routeRules = append(head, b.routeRules...)
}

// genDomainStrategy is genDomainStrategy(true): the strategy of the resolve actions.
func (b *builder) genDomainStrategy() string {
	switch b.ipv6Mode {
	case ipv6Disable:
		return "ipv4_only"
	case ipv6Prefer:
		return "prefer_ipv6"
	case ipv6Only:
		return "ipv6_only"
	}
	return "prefer_ipv4"
}

// autoDNSDomainStrategy is autoDnsDomainStrategy: the user's strategy, else the IPv6 mode's; none for a mode the app
// does not know.
func (b *builder) autoDNSDomainStrategy(s string) (string, bool) {
	if s != "" {
		return s, true
	}
	switch b.ipv6Mode {
	case ipv6Disable:
		return "ipv4_only", true
	case ipv6Enable:
		return "prefer_ipv4", true
	case ipv6Prefer:
		return "prefer_ipv6", true
	case ipv6Only:
		return "ipv6_only", true
	}
	return "", false
}

// CheckMeshPeers: every line of text is empty, a # comment or a peer the core takes (its protocol/yggdrasil, parsePeer),
// of the schemes the app names: one bad line would keep the whole core from starting.
func CheckMeshPeers(text string) error {
	for i, line := range nikofmt.KtLines(text) {
		peer := nikofmt.KtTrim(line)
		if peer == "" || strings.HasPrefix(peer, "#") {
			continue
		}
		u, err := url.Parse(peer)
		if err != nil || !slices.Contains([]string{"tls", "quic", "tcp", "ws", "wss"}, u.Scheme) || u.Hostname() == "" || !isPort(u.Port()) {
			return fmt.Errorf("line %d: tls://host:port, or quic, tcp, ws, wss", i+1)
		}
		for _, key := range u.Query()["key"] {
			if raw, err := hex.DecodeString(key); err != nil || len(raw) != 32 {
				return fmt.Errorf("line %d: its key is not 64 hex digits", i+1)
			}
		}
		// as yggdrasil-go's links.add, which refuses the rest
		if priority := u.Query().Get("priority"); priority != "" {
			if _, err := strconv.ParseUint(priority, 10, 8); err != nil {
				return fmt.Errorf("line %d: its priority is not 0 to 255", i+1)
			}
		}
		if len(u.Query().Get("password")) > 64 {
			return fmt.Errorf("line %d: its password is over 64 bytes", i+1)
		}
		if most := u.Query().Get("maxbackoff"); most != "" {
			if wait, err := time.ParseDuration(most); err != nil || wait < 5*time.Second {
				return fmt.Errorf("line %d: its maxbackoff is not a time of 5s or more", i+1)
			}
		}
	}
	return nil
}

// addYggdrasilEndpoint is the experimental mesh endpoint, once.
func (b *builder) addYggdrasilEndpoint(privateKey string) {
	if b.yggdrasilEndpoint != nil {
		return
	}
	peers := []any{}
	for _, line := range nikofmt.KtLines(b.s.YggdrasilPeers) {
		peer := nikofmt.KtTrim(line)
		if peer == "" || strings.HasPrefix(peer, "#") {
			continue
		}
		// the core resolves a quic:// name with the system resolver, and outside a VPN that is the network's DNS:
		// in proxy mode such a peer goes, an address stays
		name := substringAfter(peer, "://")
		name = substringBefore(substringBefore(name, "/"), "?")
		if i := strings.LastIndex(name, ":"); i >= 0 {
			name = name[:i]
		}
		name = strings.Trim(name, "[]")
		if !b.isVPN && startsWithIgnoreCase(peer, "quic://") && !nikofmt.IsIPAddress(name) {
			continue
		}
		peers = append(peers, peer)
	}
	e := newOption(object{"type": "yggdrasil", "tag": tagYggdrasil})
	e.hack["private_key"] = privateKey
	e.hack["peers"] = peers
	e.hack["node_info_privacy"] = true
	// hybrid post-quantum sessions with the nodes that offer them, classic with the rest (as the app)
	e.hack["pq"] = "on"
	// a Chrome ClientHello on tls:// links unless turned off (core default: chrome)
	if !b.s.YggdrasilTLSChrome {
		e.hack["tls_fingerprint"] = "go"
	}
	b.yggdrasilEndpoint = e
	b.endpoints = append(b.endpoints, e)
}

// ownListenPorts are this app's own listeners: the local proxy, the slipstream clients' mapping ports and their own
// listeners, the Clash API (no plugin here).
func (b *builder) ownListenPorts(experimental object) []any {
	var ports []any
	seen := map[int64]bool{}
	add := func(p int64) {
		if !seen[p] {
			seen[p] = true
			ports = append(ports, p)
		}
	}
	for _, in := range b.inbounds {
		if in["type"] == "mixed" || in["type"] == "direct" {
			if p, ok := in["listen_port"].(int64); ok {
				add(p)
			}
		}
	}
	for _, launch := range b.result.Slipstream {
		add(int64(launch.LocalPort))
	}
	if experimental != nil && experimental["clash_api"] != nil {
		add(9090)
	}
	return ports
}

func (b *builder) isYggProfileTag(tag any) bool {
	for _, key := range b.yggProfileKeys {
		if b.yggProfileTags[key][0] == tag {
			return true
		}
	}
	return false
}

// selectorName is a selector member's tag: the profile's name, numbered where taken.
func (b *builder) selectorName(name string) string {
	taken := func(n string) bool {
		for _, s := range b.selectorNames {
			if s == n {
				return true
			}
		}
		return false
	}
	result := name
	for count := 1; taken(result); count++ {
		result = name + "-" + strconv.Itoa(count)
	}
	b.selectorNames = append(b.selectorNames, result)
	return result
}

// resolveChain is ProxyEntity.resolveChain: the profile, its group's front proxy after it and landing proxy before
// it. A profile that is one of the two itself does not go through itself.
func (b *builder) resolveChain(p *Profile) []*Profile {
	list := b.resolveChainInternal(p, nil)
	if g := b.groups[p.Group]; g != nil {
		if front := b.profile(g.FrontProxy); front != nil && (len(list) == 0 || list[len(list)-1].ID != front.ID) {
			list = append(list, front)
		}
		if landing := b.profile(g.LandingProxy); landing != nil && (len(list) == 0 || list[0].ID != landing.ID) {
			list = append([]*Profile{landing}, list...)
		}
	}
	return list
}

// resolveChainInternal is ProxyEntity.resolveChainInternal: a chain's profiles, the last one (where the traffic leaves)
// first; quirk kept: a chain inside another comes the other way round. One that has itself inside has nothing there.
func (b *builder) resolveChainInternal(p *Profile, above []int64) []*Profile {
	chain, ok := p.Bean.(*nikofmt.ChainBean)
	if !ok {
		return []*Profile{p}
	}
	if slices.Contains(above, p.ID) {
		return nil
	}
	above = append(slices.Clone(above), p.ID)
	var list []*Profile
	for _, id := range chain.Proxies {
		if hop := b.profile(id); hop != nil {
			list = append(list, b.resolveChainInternal(hop, above)...)
		}
	}
	slices.Reverse(list)
	return list
}

// localProxyUsers is the local mixed inbound's users: the app's own, and the user's; none where it needs no login.
func localProxyUsers(isVPN bool, s *Settings) []object {
	var custom object
	if !nikofmt.KtIsBlank(s.Secrets.MixedPassword) {
		username := s.MixedUsername
		if nikofmt.KtIsBlank(username) {
			username = "user"
		}
		custom = object{"username": username, "password": s.Secrets.MixedPassword}
	}
	// on 127.0.0.1 alone a port may go without a login; open to the LAN it always asks for one: the user's, or with
	// none set the app's own alone, which no other device knows
	if custom == nil && !s.AllowAccess && (!isVPN || s.LocalProxyNoAuthInVpn) {
		return nil
	}
	users := []object{{"username": localProxyUser, "password": s.Secrets.LocalProxyPassword}}
	if custom != nil {
		users = append(users, custom)
	}
	return users
}

// localProxyWanted: the local proxy port opens always in proxy mode; in VPN mode when the user set it up.
func localProxyWanted(isVPN bool, s *Settings) bool {
	return !isVPN || !nikofmt.KtIsBlank(s.Secrets.MixedPassword) || s.LocalProxyNoAuthInVpn
}

// outsideVPNGuard refuses an app left out of the VPN that binds to tun0 (TCP alone, where the owner is known).
func outsideVPNGuard() object {
	return object{"inbound": []any{tagTun}, "network": []any{"tcp"}, "package_name": []any{outsideVPNPackage},
		"action": "reject"}
}

// dnsLines are the DNS servers of a setting: a line each, "#" a comment.
func dnsLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = nikofmt.KtTrim(line); !nikofmt.KtIsBlank(line) && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

func optionMaps(options []*option) ([]any, error) {
	out := []any{}
	for _, o := range options {
		m, err := o.asMap()
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func objects2any(list []object) []any {
	out := []any{}
	for _, o := range list {
		out = append(out, o)
	}
	return out
}

func ptrTo[T any](v T) *T { return &v }

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
