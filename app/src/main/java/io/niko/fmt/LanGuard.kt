package io.niko.fmt

/**
 * The fields of a route rule that say what it matches: the core's option.RawDefaultRule, and a logical rule's own.
 * Every other field is its action's (libcore/nikoconf: ruleMatchFields, checked against the core there).
 */
internal val RULE_MATCH_FIELDS = setOf(
    "type", "mode", "rules", "invert",
    "inbound", "ip_version", "network", "auth_user", "protocol", "client", "domain", "domain_suffix",
    "domain_keyword", "domain_regex", "geosite", "source_geoip", "geoip", "source_ip_cidr", "source_ip_is_private",
    "ip_cidr", "ip_is_private", "source_port", "source_port_range", "port", "port_range", "process_name",
    "process_path", "process_path_regex", "package_name", "package_name_regex", "user", "user_id", "clash_mode",
    "network_type", "network_is_expensive", "network_is_constrained", "wifi_ssid", "wifi_bssid",
    "interface_address", "network_interface_address", "default_interface_address", "source_mac_address",
    "source_hostname", "preferred_by", "rule_set", "rule_set_ip_cidr_match_source", "rule_set_ipcidr_match_source",
)

/**
 * «Доступ из локальной сети»: what another device sends through the local proxy never reaches this device itself
 * (127.0.0.0/8, ::1, the unspecified address, which a dial takes for the local host, the same written as IPv4 in
 * IPv6, and localhost's names): the Clash API, the plugins' ports, other apps' services on 127.0.0.1. The app's own
 * requests and the device's apps come from 127.0.0.1 and pass, as before.
 */
fun lanLoopbackGuard(): Map<String, Any> = lanRule(
    mapOf("action" to "reject"),
    mapOf(
        "inbound" to listOf(TAG_MIXED),
        "ip_cidr" to listOf("127.0.0.0/8", "::1/128", "0.0.0.0/32", "::/128", "::ffff:127.0.0.0/104", "::ffff:0.0.0.0/128"),
        "domain" to listOf("localhost"),
        "domain_suffix" to listOf(".localhost"),
    ),
)

/** [action] for what matches every one of [rules] and does not come from this device */
private fun lanRule(action: Map<String, Any>, vararg rules: Map<*, *>): Map<String, Any> =
    mapOf("type" to "logical", "mode" to "and") + action + mapOf(
        "rules" to rules.filter { it.isNotEmpty() } +
            mapOf("source_ip_cidr" to listOf("127.0.0.0/8", "::1/128"), "invert" to true),
    )

/**
 * Keeps another device's connections through the local proxy off this device itself in the finished config, the
 * user's JSON merged: the guard above every rule, for an address and for localhost's names, and for a name that only
 * resolves to this device (one of the other device's own choosing may) where the name gets its addresses:
 * - after each resolve;
 * - before each rule that sends directly (and at the end, where the rest goes directly): what the rule matches is
 *   resolved first, by the resolver a direct connection uses, refused if it is this device, and dialled at the
 *   addresses checked. A UDP association is then one connected socket: its later packets cannot go elsewhere.
 *
 * What goes to the proxy keeps its name: the node resolves it, not this device.
 */
fun guardLanDirect(config: MutableMap<String, Any?>) {
    @Suppress("UNCHECKED_CAST")
    val route = config["route"] as? MutableMap<String, Any?> ?: return
    // what a direct outbound does with a name: the default resolver
    val resolve = mutableMapOf<String, Any>("action" to "resolve")
    when (val resolver = route["default_domain_resolver"]) {
        is String -> resolve["server"] = resolver
        is Map<*, *> -> for (name in listOf("server", "strategy")) resolver[name]?.let { resolve[name] = it }
    }
    val mixed = mapOf("inbound" to listOf(TAG_MIXED))
    val udp = mapOf("inbound" to listOf(TAG_MIXED), "network" to listOf("udp"))
    val connected = mapOf("action" to "route-options", "udp_connect" to true)
    val outbounds = config["outbounds"] as? List<*> ?: emptyList<Any?>()
    val direct = directOutbounds(outbounds)
    val guarded = mutableListOf<Any?>(lanLoopbackGuard())
    for (r in route["rules"] as? List<*> ?: emptyList<Any?>()) {
        val rule = r as? Map<*, *>
        val action = rule?.get("action") as? String
        if (rule != null && rule["outbound"] in direct && (action.isNullOrEmpty() || action == "route" || action == "bypass") &&
            seesLocalProxy(rule)
        ) {
            val match = rule.filterKeys { it in RULE_MATCH_FIELDS }
            guarded += lanRule(resolve, match, mixed)
            guarded += lanLoopbackGuard()
            guarded += lanRule(connected, match, udp)
        }
        guarded += r
        if (action == "resolve") guarded += lanLoopbackGuard()
    }
    val final = (route["final"] as? String)?.takeIf { it.isNotEmpty() } ?: (outbounds.firstOrNull() as? Map<*, *>)?.get("tag")
    if (final in direct) {
        guarded += lanRule(resolve, mixed)
        guarded += lanLoopbackGuard()
        guarded += lanRule(connected, udp)
    }
    route["rules"] = guarded
}

/** the tags of the outbounds that dial from this device: the direct ones, and a group with one */
private fun directOutbounds(outbounds: List<*>): Set<Any?> {
    val direct = mutableSetOf<Any?>()
    do {
        val found = outbounds.filterIsInstance<Map<*, *>>().filter { outbound ->
            outbound["tag"] is String && outbound["tag"] !in direct &&
                (outbound["type"] == "direct" || (outbound["outbounds"] as? List<*>).orEmpty().any { it is String && it in direct })
        }.map { it["tag"] }
        direct.addAll(found)
    } while (found.isNotEmpty())
    return direct
}

/** the rule is not one of other inbounds alone */
private fun seesLocalProxy(rule: Map<*, *>): Boolean {
    if (rule["invert"] == true) return true
    return when (val inbound = rule["inbound"]) {
        is String -> inbound == TAG_MIXED
        is List<*> -> TAG_MIXED in inbound
        else -> true
    }
}
