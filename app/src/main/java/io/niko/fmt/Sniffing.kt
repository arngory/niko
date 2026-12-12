package io.niko.fmt

import io.niko.isIPRuleSetName
import io.niko.raycontrol.RayLanNet
import io.niko.utils.JavaUtil.gson

/**
 * What the core's sniff action can read off a TCP connection's first bytes (route.Router's stream sniffers); a
 * rule's other protocols (quic, stun, dtls, ntp) are UDP's.
 */
private val STREAM_PROTOCOLS = setOf("tls", "http", "dns", "bittorrent", "ssh", "rdp")

/** The TCP ports sniffed with honest connect: HTTP's and TLS's, where the client speaks first and names the site. */
val SNIFFED_WEB_PORTS: List<Long> = listOf(80L, 443L)

/** The inbounds of the config's sniff rule. */
fun sniffInbounds(isVPN: Boolean): List<String> = if (isVPN) listOf("tun-in", TAG_MIXED) else listOf(TAG_MIXED)

/**
 * Why honest connect does not hold in a running config: the switch's sub-line says it (decisions 2026-12-05, variants
 * A and D). Null where it holds.
 */
enum class HonestOff {
    /** no outbound of the profile waits for the node's answer to its dial: no niko-ack in its link */
    NODE,

    /** the VPN's stack answers an app's SYN at once (system, mixed): only gVisor's waits for the dial */
    STACK,

    /** the local proxy alone: a name the proxy is asked for by address is told by the sniff alone */
    PROXY_MODE,

    /** FakeDNS is off: the apps' connections come by real addresses, and only the sniff names them */
    FAKE_DNS_OFF,

    /** strict Private DNS takes the apps' DNS past the VPN's: no FakeDNS address names their connections */
    PRIVATE_DNS,

    /** the user's JSON (the settings' or the profile's) changes the DNS answers or the sniff */
    CUSTOM_JSON,

    /** a rule matches by what only a sniff of every connection tells: a protocol or a client */
    PROTOCOL_RULE,
}

/**
 * What the build knows for [narrowSniff].
 *
 * @param inbounds those of the config's sniff rule ([sniffInbounds])
 * @param deferring those of them that open the app's connection only once the core says the destination is reached:
 *   the TUN on the gVisor stack (sing-tun answers the SYN from the dial's outcome; the system and mixed stacks have
 *   the kernel accept it at once) and the local proxy (a SOCKS request is answered after the dial; an HTTP CONNECT
 *   is answered before it, and no rule tells the two apart)
 * @param isVPN the config is the VPN's (its TUN among the inbounds)
 * @param awaitsDial an outbound of the profile waits for the node's answer to its dial (await_dial): without one there
 *   is nothing to be honest about
 * @param namesOff why the apps' connections do not come with their names, or null where they do: the VPN's DNS answers
 *   apps with FakeDNS addresses, which name their connections (FakeDNS is on, no strict Private DNS takes every app's
 *   DNS past it, to the provider by DoT, and the user's JSON leaves the DNS rules as built, [changesDnsAnswers]); with
 *   «DNS routing» the names of the rules that go direct get them too ([honestDirectNames])
 * @param enforcedNamesOff the same for the sets of the rules a subscription enforces ([enforcedNamesOff]): their names
 *   get FakeDNS addresses in VPN mode whatever the user's FakeDNS switch and JSON say
 */
class SniffNarrowing(
    val inbounds: List<String>,
    val deferring: List<String>,
    val isVPN: Boolean,
    val awaitsDial: Boolean,
    val namesOff: HonestOff?,
    val enforcedNamesOff: HonestOff?,
)

/**
 * Why the apps' connections through the VPN do not come with their names ([SniffNarrowing.namesOff]), or null where
 * FakeDNS gives them: the same reasons in the same order on the phone and the computer.
 */
fun namesOff(isVPN: Boolean, useFakeDns: Boolean, privateDns: Boolean, customDns: Boolean): HonestOff? = when {
    !isVPN -> HonestOff.PROXY_MODE
    !useFakeDns -> HonestOff.FAKE_DNS_OFF
    privateDns -> HonestOff.PRIVATE_DNS
    customDns -> HonestOff.CUSTOM_JSON
    else -> null
}

/**
 * Why the apps' connections to the names of the sets a subscription enforces do not come with those names, or null
 * where they do: the sets' names get FakeDNS addresses in VPN mode with the user's FakeDNS off too ([enforcedRules]),
 * and the user's JSON cannot take their DNS rules out ([reinsertEnforced]); only the local proxy, which has no
 * FakeDNS, a strict Private DNS, which takes the apps' DNS past the VPN's, and a JSON with a server of its own under
 * FakeDNS's tag ([replacesFakeDns]) leave them without.
 */
fun enforcedNamesOff(isVPN: Boolean, privateDns: Boolean, replacesFakeDns: Boolean): HonestOff? =
    namesOff(isVPN, useFakeDns = true, privateDns = privateDns, customDns = replacesFakeDns)

/**
 * The user's JSON ([text]) has a DNS server of its own under FakeDNS's tag: [reinsertEnforced] keeps a server the
 * JSON names, so the enforced sets' names would get its answers, not FakeDNS addresses.
 */
fun replacesFakeDns(text: String): Boolean {
    if (text.isBlank()) return false
    val dns = gson.fromJson(text, Map::class.java)?.get("dns") as? Map<*, *> ?: return false
    return listOf("servers", "+servers", "servers+").any { key ->
        (dns[key] as? List<*>).orEmpty().filterIsInstance<Map<*, *>>().any { it["tag"] == "dns-fake" }
    }
}

private fun strings(value: Any?): List<String> = when (value) {
    null -> emptyList()
    is List<*> -> value.filterNotNull().map { it.toString() }
    else -> listOf(value.toString())
}

/**
 * The user's JSON ([text]: the settings' or the profile's, which the build has merged) has a say in which names
 * FakeDNS answers: it replaces the build's DNS rules, or puts among them one that answers from another server or
 * with answers of its own. A rule that refuses, or sends to FakeDNS, gives no app a real address.
 */
fun changesDnsAnswers(text: String): Boolean {
    if (text.isBlank()) return false
    val dns = gson.fromJson(text, Map::class.java)?.get("dns") as? Map<*, *> ?: return false
    if ("rules" in dns) return true
    return listOf("+rules", "rules+").any { added ->
        (dns[added] as? List<*>).orEmpty().filterIsInstance<Map<*, *>>().any { rule ->
            rule["action"] == "predefined" || rule["server"].let { it != null && it != "dns-fake" }
        }
    }
}

private fun innerRules(rule: Map<*, *>): List<Map<*, *>> = (rule["rules"] as? List<*>).orEmpty().filterIsInstance<Map<*, *>>()

/**
 * [rule], as the core reads it, matches by what only a sniff of TCP tells: a protocol read off a stream, or a client
 * (an SSH client's is; a QUIC client's is UDP's, and counts all the same). A logical rule does where a rule in it
 * does. A DNS hijack by protocol does not count: on port 53 it is hijacked by the port.
 */
fun matchesBySniffedStream(rule: Map<*, *>): Boolean {
    if (rule["action"] == "hijack-dns") return false
    if (strings(rule["protocol"]).any { it in STREAM_PROTOCOLS } || strings(rule["client"]).isNotEmpty()) return true
    return innerRules(rule).any(::matchesBySniffedStream)
}

private fun underLanZone(name: String) = name == RayLanNet.ZONE || name.endsWith("." + RayLanNet.ZONE)

/**
 * [rule] matches by a name: a domain, or a rule-set that may hold domains (one not named as an IP one,
 * [isIPRuleSetName]). Names under niko.internal do not count: the devices' addresses have rules of their own.
 */
fun matchesByName(rule: Map<*, *>): Boolean {
    if ((strings(rule["domain"]) + strings(rule["domain_suffix"])).any { !underLanZone(it) }) return true
    if (listOf("domain_keyword", "domain_regex", "geosite").any { strings(rule[it]).isNotEmpty() }) return true
    if (strings(rule["rule_set"]).any { !isIPRuleSetName(it) }) return true
    return innerRules(rule).any(::matchesByName)
}

/**
 * [rule] (or one inside it) is by a set of a rule the subscription enforces (its tag under [ENFORCED_TAG_PREFIX]). Its
 * names come by FakeDNS addresses where [SniffNarrowing.enforcedNamesOff] is null, as a name rule of the user's does
 * with FakeDNS on; an app with a resolver of its own (its DoH) comes by the address, and the sniff of ports 80 and 443
 * still tells the set's rule (narrowSniff): the rule misses such an app only on another port.
 */
private fun usesEnforcedSet(rule: Map<*, *>): Boolean =
    strings(rule["rule_set"]).any { it.startsWith(ENFORCED_TAG_PREFIX) } || innerRules(rule).any(::usesEnforcedSet)

/**
 * Why [rule] needs every TCP connection sniffed to match as it did, or null where it does not: it matches by a sniffed
 * protocol or client, by a set the subscription enforces, or by a name the connection would otherwise come without.
 * A connection through the VPN comes with its name when the app got a FakeDNS address for it, the names of the rules
 * that go direct among them ([honestDirectNames]); it comes by a real address, the name known from the sniff alone,
 * when FakeDNS does not answer the apps ([SniffNarrowing.namesOff]).
 */
private fun everySniffNeeded(rule: Map<*, *>, narrowing: SniffNarrowing): HonestOff? = when {
    matchesBySniffedStream(rule) -> HonestOff.PROTOCOL_RULE
    usesEnforcedSet(rule) -> narrowing.enforcedNamesOff
    matchesByName(rule) -> narrowing.namesOff
    else -> null
}

/** A connection by address, not by a name: what the sniff of [SNIFFED_WEB_PORTS] is for (variant D). */
private val ANY_ADDRESS = listOf("0.0.0.0/0", "::/0")

/**
 * Honest connect: the config's sniff rule, of every connection, becomes one of UDP and one of TCP on
 * [SNIFFED_WEB_PORTS] alone, to an address (variant D), in the finished config ([config], the settings' and the
 * profile's own JSON merged in). The reason it does not hold, or null where it does: the switch's sub-line.
 *
 * A sniff reads a connection's first bytes, so the core has to take a TCP connection from the app before it dials
 * anything: the VPN's stack answers the SYN itself (the local proxy, its request). The app then sees a port open
 * whatever is there, and one that connects and closes at once (`nc -z`, a port knock) never has the destination
 * told from a dead one. Honest connect (the core's await_dial) is there to open the app's connection only once the
 * destination is reached, so with it TCP on any other port is not read: a refusal or a dead host is the app's own
 * connect error. UDP has no handshake to answer and is sniffed as before (the QUIC refusal and the DNS hijack go by
 * its protocol).
 *
 * A connection that came by a name (a FakeDNS address, a proxy request by name) is not read: its name is known, and
 * the app's connection waits for the dial on every port. One by address is read on [SNIFFED_WEB_PORTS] alone, where
 * the name in its first bytes is all that tells the rules by name it is theirs.
 *
 * Only for the inbounds that defer the app's connection ([SniffNarrowing.deferring]); the others keep the sniff of
 * everything, which costs them nothing. And not at all where no outbound waits for its dial, where a rule of the
 * finished config would stop matching ([everySniffNeeded]), or where the sniff rule is no longer as the build wrote
 * it (the user's JSON changed it): the config then stays as without honest connect.
 *
 * What the narrower sniff leaves out: the name of a TLS or HTTP connection to another port that one app resolved
 * past the VPN's DNS (its own DoH), for the user's rules and for those a subscription enforces alike; and DNS over
 * TCP on a port other than 53, which is not hijacked.
 */
fun narrowSniff(config: MutableMap<String, Any?>, narrowing: SniffNarrowing): HonestOff? {
    if (!narrowing.awaitsDial) return HonestOff.NODE
    val route = config["route"] as? Map<*, *> ?: return HonestOff.CUSTOM_JSON
    @Suppress("UNCHECKED_CAST")
    val rules = route["rules"] as? MutableList<Any?> ?: return HonestOff.CUSTOM_JSON
    val everything = mapOf("inbound" to narrowing.inbounds, "action" to "sniff")
    val at = rules.indexOfFirst { it == everything }
    if (at < 0) return HonestOff.CUSTOM_JSON
    if (narrowing.deferring.isEmpty()) return HonestOff.STACK
    rules.firstNotNullOfOrNull { rule -> (rule as? Map<*, *>)?.let { everySniffNeeded(it, narrowing) } }?.let { return it }
    val eager = narrowing.inbounds - narrowing.deferring.toSet()
    rules.removeAt(at)
    rules.addAll(
        at,
        listOfNotNull(
            if (eager.isEmpty()) null else mapOf("inbound" to eager, "action" to "sniff"),
            mapOf("inbound" to narrowing.deferring, "network" to listOf("udp"), "action" to "sniff"),
            mapOf(
                "inbound" to narrowing.deferring, "network" to listOf("tcp"), "port" to SNIFFED_WEB_PORTS,
                "ip_cidr" to ANY_ADDRESS, "action" to "sniff",
            ),
        ),
    )
    // the TUN's apps are honest only on gVisor's stack; the local proxy's are on any
    return if (narrowing.isVPN && "tun-in" !in narrowing.deferring) HonestOff.STACK else null
}

/** The keys of a rule's action (the core's option/rule_action.go, the fork's among them), not of what it matches. */
private val ACTION_KEYS = setOf(
    "action", "outbound", "answer", "client_subnet", "disable_cache", "disable_optimistic_cache", "extra",
    "fallback_delay", "method", "network_strategy", "no_drop", "ns", "override_address", "override_port", "race",
    "rcode", "remove_client_subnet", "rewrite_ttl", "server", "sniffer", "speculative", "strategy", "tag",
    "tcp_desync", "timeout", "tls_fragment", "tls_fragment_fallback_delay", "tls_record_fragment", "tls_spoof",
    "tls_spoof_method", "udp_connect", "udp_disable_domain_unmapping", "udp_timeout",
)

/**
 * [rule] may match by a destination address: an IP range, the private ranges, a country's addresses, or any rule-set,
 * whatever its name says: a set of addresses may be named as anything (a user's srs: by its URL, an enforced set by
 * its tag). A copy of a rule that matches by names alone is harmless: the name it missed, it misses again. A logical
 * rule does where a rule in it does.
 */
fun matchesByAddress(rule: Map<*, *>): Boolean {
    if (strings(rule["ip_cidr"]).isNotEmpty() || strings(rule["geoip"]).isNotEmpty() || rule["ip_is_private"] == true) {
        return true
    }
    if (strings(rule["rule_set"]).isNotEmpty()) return true
    return innerRules(rule).any(::matchesByAddress)
}

/** [rule] decides where a connection goes (an outbound, a reject), not one that only reads or resolves it. */
private fun routes(rule: Map<*, *>): Boolean = rule["outbound"] != null || rule["action"] == "reject"

/**
 * Honest connect, variant A (decisions 2026-12-05): with «DNS routing», the names of the rules that go direct get
 * FakeDNS addresses while honest connect holds (their DNS rule, in the build), so their connections come by name, and
 * wait for the dial, as the proxy's do. Their addresses are then the direct DNS's only in the core. So before each rule
 * of the finished [config] that goes direct by a name: a resolve of its names by the direct DNS ([strategy]: the
 * direct one's), then copies of the rules above it that match by address. Those missed the connection, which came by
 * a FakeDNS address, and would have matched it by its real one: a blocked address that a name of the rule's has still
 * goes through the proxy. A rule by address that matched it already matches its copy the same, which is never reached.
 * Not before an inverted or a logical rule, whose resolve would take other names than its own to the direct DNS.
 */
fun honestDirectNames(config: MutableMap<String, Any?>, strategy: String?) {
    val route = config["route"] as? Map<*, *> ?: return
    @Suppress("UNCHECKED_CAST")
    val rules = route["rules"] as? MutableList<Any?> ?: return
    val original = rules.toList()
    var added = 0
    original.forEachIndexed { at, rule ->
        if (rule !is Map<*, *> || rule["outbound"] != TAG_BYPASS || !matchesByName(rule)) return@forEachIndexed
        // an inverted or logical rule's resolve would resolve other names than its own by the direct DNS, the
        // proxy's among them: its connections stay as they came
        if (rule["invert"] == true || (rule["type"] ?: "default") != "default") return@forEachIndexed
        val resolve = rule.filterKeys { it !in ACTION_KEYS }.toMutableMap<Any?, Any?>().apply {
            this["action"] = "resolve"
            this["server"] = "dns-direct"
            if (!strategy.isNullOrEmpty()) this["strategy"] = strategy
        }
        val copies = original.subList(0, at).filter { it is Map<*, *> && routes(it) && matchesByAddress(it) }
        rules.addAll(at + added, listOf(resolve) + copies)
        added += 1 + copies.size
    }
}

/**
 * Undoes variant A's DNS rules where honest connect does not hold in the finished config (a rule by protocol, the
 * user's JSON): the FakeDNS rule of the TUN put before each direct rule's own (the build's rule of outbound -1) goes,
 * so the direct rules' names are the direct DNS's again, as without honest connect.
 */
fun dropHonestDirectNames(config: MutableMap<String, Any?>) {
    val dns = config["dns"] as? Map<*, *> ?: return
    @Suppress("UNCHECKED_CAST")
    val rules = dns["rules"] as? MutableList<Any?> ?: return
    val kept = rules.filterIndexed { at, rule -> at + 1 >= rules.size || !honestFakeOf(rule, rules[at + 1]) }
    rules.clear()
    rules.addAll(kept)
}

/**
 * [rule] is the TUN's FakeDNS rule variant A put before [next], a direct rule of the same names. Not the pair of a
 * direct rule a subscription enforces ([enforcedRules] writes the same shape): its FakeDNS stays whatever honest
 * connect does.
 */
private fun honestFakeOf(rule: Any?, next: Any?): Boolean {
    if (rule !is Map<*, *> || next !is Map<*, *>) return false
    if (usesEnforcedSet(rule)) return false
    if (rule["server"] != "dns-fake" || next["server"] != "dns-direct" || "inbound" in next) return false
    if (strings(rule["inbound"]) != listOf("tun-in")) return false
    // the same names: what they match, not their actions (each server's strategy, FakeDNS's cache)
    return rule.filterKeys { it !in ACTION_KEYS && it != "inbound" } == next.filterKeys { it !in ACTION_KEYS }
}
