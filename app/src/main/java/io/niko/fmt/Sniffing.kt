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
 * What the build knows for [narrowSniff].
 *
 * @param inbounds those of the config's sniff rule ([sniffInbounds])
 * @param deferring those of them that open the app's connection only once the core says the destination is reached:
 *   the TUN on the gVisor stack (sing-tun answers the SYN from the dial's outcome; the system and mixed stacks have
 *   the kernel accept it at once) and the local proxy (a SOCKS request is answered after the dial; an HTTP CONNECT
 *   is answered before it, and no rule tells the two apart)
 * @param namesByFakeDns the VPN's DNS answers apps with FakeDNS addresses, which name their connections: FakeDNS is
 *   on, no strict Private DNS takes every app's DNS past it (to the provider, by DoT), and the user's JSON leaves the
 *   DNS rules as built ([changesDnsAnswers])
 * @param dnsRouting «DNS routing»: a rule's domains have a DNS rule of their own, to the direct resolver for a rule
 *   that goes direct, so those reach the app as real addresses
 */
class SniffNarrowing(
    val inbounds: List<String>,
    val deferring: List<String>,
    val namesByFakeDns: Boolean,
    val dnsRouting: Boolean,
)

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
 * [rule] (or one inside it) is by a set of a rule the subscription enforces (its tag under [ENFORCED_TAG_PREFIX]). Such
 * a rule needs every connection sniffed whatever FakeDNS gives: an app that took its address from a resolver of its
 * own (its DoH, a strict Private DNS) comes by the address, and the name in its first bytes is all that tells the
 * set's rule it is the set's.
 */
private fun usesEnforcedSet(rule: Map<*, *>): Boolean =
    strings(rule["rule_set"]).any { it.startsWith(ENFORCED_TAG_PREFIX) } || innerRules(rule).any(::usesEnforcedSet)

/**
 * [rule] needs every TCP connection sniffed to match as it did: it matches by a sniffed protocol or client, or by a
 * name the connection would otherwise come without. A connection through the VPN comes with its name when the app
 * got a FakeDNS address for it; it comes by a real address, the name known from the sniff alone, when FakeDNS does
 * not answer the apps ([SniffNarrowing.namesByFakeDns]), and with «DNS routing» for the names of a rule that goes
 * direct (their DNS rule answers from the direct resolver).
 */
private fun needsEverySniff(rule: Map<*, *>, narrowing: SniffNarrowing): Boolean {
    if (matchesBySniffedStream(rule) || usesEnforcedSet(rule)) return true
    if (!matchesByName(rule)) return false
    return !narrowing.namesByFakeDns || narrowing.dnsRouting && rule["outbound"] == TAG_BYPASS
}

/**
 * Honest connect: the config's sniff rule, of every connection, becomes one of UDP and one of TCP on
 * [SNIFFED_WEB_PORTS] alone, in the finished config ([config], the settings' and the profile's own JSON merged in).
 *
 * A sniff reads a connection's first bytes, so the core has to take a TCP connection from the app before it dials
 * anything: the VPN's stack answers the SYN itself (the local proxy, its request). The app then sees a port open
 * whatever is there, and one that connects and closes at once (`nc -z`, a port knock) never has the destination
 * told from a dead one. Honest connect (the core's await_dial) is there to open the app's connection only once the
 * destination is reached, so with it TCP on any other port is not read: a refusal or a dead host is the app's own
 * connect error. UDP has no handshake to answer and is sniffed as before (the QUIC refusal and the DNS hijack go by
 * its protocol).
 *
 * Only for the inbounds that defer the app's connection ([SniffNarrowing.deferring]); the others keep the sniff of
 * everything, which costs them nothing. And not at all where a rule of the finished config would stop matching
 * ([needsEverySniff]), or where the sniff rule is no longer as the build wrote it (the user's JSON changed it): the
 * config then stays as without honest connect.
 *
 * What the narrower sniff leaves out: the name of a TLS or HTTP connection to another port that one app resolved
 * past the VPN's DNS (its own DoH); and DNS over TCP on a port other than 53, which is not hijacked.
 */
fun narrowSniff(config: MutableMap<String, Any?>, narrowing: SniffNarrowing) {
    val route = config["route"] as? Map<*, *> ?: return
    @Suppress("UNCHECKED_CAST")
    val rules = route["rules"] as? MutableList<Any?> ?: return
    val everything = mapOf("inbound" to narrowing.inbounds, "action" to "sniff")
    val at = rules.indexOfFirst { it == everything }
    if (at < 0 || narrowing.deferring.isEmpty()) return
    if (rules.any { it is Map<*, *> && needsEverySniff(it, narrowing) }) return
    val eager = narrowing.inbounds - narrowing.deferring.toSet()
    rules.removeAt(at)
    rules.addAll(
        at,
        listOfNotNull(
            if (eager.isEmpty()) null else mapOf("inbound" to eager, "action" to "sniff"),
            mapOf("inbound" to narrowing.deferring, "network" to listOf("udp"), "action" to "sniff"),
            mapOf(
                "inbound" to narrowing.deferring, "network" to listOf("tcp"), "port" to SNIFFED_WEB_PORTS,
                "action" to "sniff",
            ),
        ),
    )
}
