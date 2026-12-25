package nikoconf

import (
	"encoding/base64"
	"slices"
	"strconv"
	"strings"

	"libcore/nikofmt"
	"libcore/nikoray"
)

// The enforced relay rules over a relay's own entry (relay-entry-v1 §14; the app's ConfigBuilder.kt, relayEntryOutbound
// and what builds it). Only an entry that takes a device without a proof is used here: a computer has no key to prove
// itself with, and the build of a phone that proves itself is the app's own (its golden cases are phone_only).

// relayOutbound is the tag of the outbound to the relay's entry with this fallback (EnforceReject, EnforceProxy), made
// at its first use; "" where the entry is not used. adaptive: what the entry's policy refuses goes to the proxy.
func (b *builder) relayOutbound(id, fallback string, adaptive bool) (string, error) {
	node, _ := b.ownerOf(b.proxy.ID)
	if node == nil {
		return "", nil
	}
	relay := node.OpenEntry(id, b.in.Nodes)
	if relay == nil {
		return "", nil
	}
	at := slices.Index(b.relayEntries, id)
	if at < 0 {
		at = len(b.relayEntries)
		b.relayEntries = append(b.relayEntries, id)
	}
	name := "relay-entry-" + strconv.Itoa(at+1)
	entry, knock := name+"-open", name+"-knock"
	if !b.hasRelayOutbound(entry) {
		out, err := b.relayEntryOutbound(entry, knock, node, relay)
		if err != nil {
			return "", err
		}
		b.addRelayOutbound(out)
		dial := newOption(object{"type": "knock", "tag": knock})
		for k, v := range node.KnockOptions(relay) {
			dial.hack[k] = v
		}
		b.addRelayOutbound(dial)
	}
	tag := entry + "-only"
	switch {
	case fallback == EnforceProxy:
		tag = entry + "-or-node"
	case adaptive:
		tag = entry + "-adaptive"
	}
	if b.hasRelayOutbound(tag) {
		return tag, nil
	}
	out := newOption(object{"type": "niko-relay", "tag": tag})
	out.hack["outbound"] = entry
	switch {
	case fallback == EnforceProxy:
		out.hack["fallback"] = tagProxy
	case adaptive:
		out.hack["adaptive"] = tagProxy
	}
	b.addRelayOutbound(out)
	return tag, nil
}

// relayEntryOutbound is the naive outbound to the relay's entry, dialled through the knock at the relay.
func (b *builder) relayEntryOutbound(tag, knock string, node *nikoray.Node, relay *nikoray.Relay) (*option, error) {
	entry := relay.Entry()
	certs := []any{}
	for _, cert := range entry.Certs {
		der, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(cert, "="))
		if err != nil {
			return nil, err
		}
		// Go's []byte in JSON: the standard alphabet
		certs = append(certs, base64.StdEncoding.EncodeToString(der))
	}
	out := newOption(object{"type": "naive", "tag": tag})
	for k, v := range (object{
		"server":      strings.Trim(relay.Host, "[]"),
		"server_port": int64(entry.Port),
		"username":    entry.User,
		// the moment of the next password is the node's time
		"password":           entry.PasswordAt(b.dev.Now() + node.ClockSkew),
		"tls":                object{"enabled": true},
		"exact_certificates": certs,
		// the destination's refusal comes as the dial's error, apart from the entry's own
		"await_dial": true,
		"detour":     knock,
	}) {
		out.hack[k] = v
	}
	// the entry takes UDP as HTTP/3 datagrams alone (§7.5); without it the core refuses the UDP
	if entry.UDP {
		out.hack["udp_datagram"] = true
	}
	for k, v := range naiveWindowOptions(naiveWindowDefault, false) {
		out.hack[k] = v
	}
	return out, nil
}

func (b *builder) hasRelayOutbound(tag string) bool {
	return slices.ContainsFunc(b.relayOutbounds, func(o *option) bool { return o.base["tag"] == tag })
}

func (b *builder) addRelayOutbound(o *option) {
	b.relayOutbounds = append(b.relayOutbounds, o)
	b.outbounds = append(b.outbounds, o)
}

// insideSets are the plan's sets of what answers only inside a country, by their tags in the config: what a relay's
// refusal never sends abroad, whatever the mode (relay-entry-v1 §14). all is false where one of them is not in the config,
// its file still to come: what it names cannot be told from the rest, and there is no adaptive mode until it is.
func (b *builder) insideSets() (tags []string, all bool) {
	var away []string
	for _, rule := range b.in.Enforce.Rules {
		if !rule.inside() {
			continue
		}
		tag, ok := enforcedTag(rule.Tag)
		if !ok || rule.Do != EnforceReject && rule.Do != EnforceProxy && rule.Do != EnforceDirect || nikofmt.KtIsBlank(rule.Path) {
			away = append(away, tag)
		} else if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}
	// the same set by another rule of the plan is there
	all = !slices.ContainsFunc(away, func(tag string) bool { return !slices.Contains(tags, tag) })
	return tags, all
}

// hasWireGuard: an outbound of the config may be a WireGuard, which takes UDP to an address alone.
func (b *builder) hasWireGuard() bool {
	return slices.ContainsFunc(b.endpoints, func(e *option) bool { return e.wireGuard })
}

// exceptRelayed leaves what goes to a relay out of the resolve actions above the enforced rules (exceptRelayed of the
// app): the relay looks its names up in its own country.
func (b *builder) exceptRelayed() {
	if len(b.relaySets) == 0 {
		return
	}
	for _, o := range b.routeRules {
		// not the one that follows them, for the UDP of their apps that goes to the node (relayApps)
		if o.base["action"] != "resolve" || o.base["inbound"] == nil {
			continue
		}
		match := object{"inbound": o.base["inbound"]}
		if network, ok := o.base["network"]; ok {
			// the UDP alone, for a WireGuard
			match["network"] = network
			delete(o.base, "network")
		}
		rules := []any{match}
		if len(b.relayUIDs) > 0 {
			rules = append(rules, object{"user_id": slices.Clone(b.relayUIDs), "invert": true})
		}
		rules = append(rules, object{"rule_set": strings2any(b.relaySets), "invert": true})
		delete(o.base, "inbound")
		o.hack["type"], o.hack["mode"], o.hack["rules"] = "logical", "and", rules
	}
}
