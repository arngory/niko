package nikoconf

// ruleMatchFields are the fields of a route rule that say what it matches: the core's option.RawDefaultRule, and a
// logical rule's own. Every other field is its action's (TestRuleMatchFieldsAreTheCores).
var ruleMatchFields = func() map[string]bool {
	fields := map[string]bool{}
	for _, name := range []string{
		"type", "mode", "rules", "invert",
		"inbound", "ip_version", "network", "auth_user", "protocol", "client", "domain", "domain_suffix",
		"domain_keyword", "domain_regex", "geosite", "source_geoip", "geoip", "source_ip_cidr", "source_ip_is_private",
		"ip_cidr", "ip_is_private", "source_port", "source_port_range", "port", "port_range", "process_name",
		"process_path", "process_path_regex", "package_name", "package_name_regex", "user", "user_id", "clash_mode",
		"network_type", "network_is_expensive", "network_is_constrained", "wifi_ssid", "wifi_bssid",
		"interface_address", "network_interface_address", "default_interface_address", "source_mac_address",
		"source_hostname", "preferred_by", "rule_set", "rule_set_ip_cidr_match_source", "rule_set_ipcidr_match_source",
	} {
		fields[name] = true
	}
	return fields
}()

// lanLoopbackGuard: with access from the LAN, what another device sends through the local proxy never reaches this
// device itself (127.0.0.0/8, ::1, the unspecified address, which a dial takes for the local host, the same written
// as IPv4 in IPv6, and localhost's names). What comes from 127.0.0.1 (the app's own requests, the device's programs)
// passes, as before.
func lanLoopbackGuard() object {
	return lanRule(object{"action": "reject"}, object{"inbound": []any{tagMixed},
		"ip_cidr":       []any{"127.0.0.0/8", "::1/128", "0.0.0.0/32", "::/128", "::ffff:127.0.0.0/104", "::ffff:0.0.0.0/128"},
		"domain":        []any{"localhost"},
		"domain_suffix": []any{".localhost"}})
}

// lanRule is action for what matches every one of rules and does not come from this device.
func lanRule(action object, rules ...object) object {
	rule := object{"type": "logical", "mode": "and"}
	for name, value := range action {
		rule[name] = value
	}
	all := []any{}
	for _, r := range rules {
		if len(r) > 0 {
			all = append(all, r)
		}
	}
	rule["rules"] = append(all, object{"source_ip_cidr": []any{"127.0.0.0/8", "::1/128"}, "invert": true})
	return rule
}

// guardLanDirect keeps another device's connections through the local proxy off this device itself in the finished
// config, the user's JSON merged: the guard above every rule, for an address and for localhost's names, and for a
// name that only resolves to this device (one of the other device's own choosing may) where the name gets its
// addresses:
//   - after each resolve;
//   - before each rule that sends directly (and at the end, where the rest goes directly): what the rule matches is
//     resolved first, by the resolver a direct connection uses, refused if it is this device, and dialled at the
//     addresses checked. A UDP association is then one connected socket: its later packets cannot go elsewhere.
//
// What goes to the proxy keeps its name: the node resolves it, not this device.
func guardLanDirect(config object) {
	route, _ := config["route"].(object)
	if route == nil {
		return
	}
	// what a direct outbound does with a name: the default resolver
	resolve := object{"action": "resolve"}
	switch resolver := route["default_domain_resolver"].(type) {
	case string:
		resolve["server"] = resolver
	case object:
		for _, name := range []string{"server", "strategy"} {
			if value, set := resolver[name]; set {
				resolve[name] = value
			}
		}
	}
	mixed := object{"inbound": []any{tagMixed}}
	udp := object{"inbound": []any{tagMixed}, "network": []any{"udp"}}
	connected := object{"action": "route-options", "udp_connect": true}
	direct := directOutbounds(config)
	rules, _ := route["rules"].([]any)
	guarded := []any{lanLoopbackGuard()}
	for _, r := range rules {
		rule, _ := r.(object)
		action, _ := rule["action"].(string)
		outbound, _ := rule["outbound"].(string)
		if direct[outbound] && (action == "" || action == "route" || action == "bypass") && seesLocalProxy(rule) {
			match := object{}
			for name, value := range rule {
				if ruleMatchFields[name] {
					match[name] = value
				}
			}
			guarded = append(guarded, lanRule(resolve, match, mixed), lanLoopbackGuard(), lanRule(connected, match, udp))
		}
		guarded = append(guarded, r)
		if action == "resolve" {
			guarded = append(guarded, lanLoopbackGuard())
		}
	}
	final, _ := route["final"].(string)
	if outbounds, _ := config["outbounds"].([]any); final == "" && len(outbounds) > 0 {
		first, _ := outbounds[0].(object)
		final, _ = first["tag"].(string)
	}
	if direct[final] {
		guarded = append(guarded, lanRule(resolve, mixed), lanLoopbackGuard(), lanRule(connected, udp))
	}
	route["rules"] = guarded
}

// directOutbounds are the tags of the outbounds that dial from this device: the direct ones, and a group with one.
func directOutbounds(config object) map[string]bool {
	direct := map[string]bool{}
	outbounds, _ := config["outbounds"].([]any)
	for found := true; found; {
		found = false
		for _, o := range outbounds {
			outbound, _ := o.(object)
			tag, _ := outbound["tag"].(string)
			if direct[tag] {
				continue
			}
			is := outbound["type"] == "direct"
			members, _ := outbound["outbounds"].([]any)
			for _, member := range members {
				name, _ := member.(string)
				is = is || direct[name]
			}
			if is {
				direct[tag], found = true, true
			}
		}
	}
	return direct
}

// seesLocalProxy: the rule is not one of other inbounds alone.
func seesLocalProxy(rule object) bool {
	if rule["invert"] == true {
		return true
	}
	switch inbound := rule["inbound"].(type) {
	case nil:
		return true
	case string:
		return inbound == tagMixed
	case []any:
		for _, tag := range inbound {
			if tag == tagMixed {
				return true
			}
		}
		return false
	}
	return true
}
