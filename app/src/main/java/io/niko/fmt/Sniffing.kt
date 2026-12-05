package io.niko.fmt

import io.niko.SingBoxOptions.Rule
import io.niko.SingBoxOptions.Rule_DefaultOptions

/**
 * What the core's sniff action can read off a TCP connection's first bytes (route.Router's stream sniffers); a
 * rule's other protocols (quic, stun, dtls, ntp) are UDP's.
 */
private val STREAM_PROTOCOLS = setOf("tls", "http", "dns", "bittorrent", "ssh", "rdp")

/** The TCP ports sniffed with honest connect: HTTP's and TLS's, where the client speaks first and names the site. */
val SNIFFED_WEB_PORTS: List<Int> = listOf(80, 443)

/**
 * [rule], as it goes to the core (its JSON of its own included), matches by a protocol sniffed off TCP; a logical
 * rule does where any rule in it does.
 */
fun matchesByStreamProtocol(rule: Rule): Boolean = matchesByStreamProtocol(rule.asMap())

private fun matchesByStreamProtocol(rule: Map<*, *>): Boolean {
    val protocols = when (val protocol = rule["protocol"]) {
        null -> emptyList()
        is List<*> -> protocol.map { it.toString() }
        else -> listOf(protocol.toString())
    }
    if (protocols.any { it in STREAM_PROTOCOLS }) return true
    return (rule["rules"] as? List<*>).orEmpty().any { it is Map<*, *> && matchesByStreamProtocol(it) }
}

/**
 * The sniff actions for what comes in by [inbounds], to go ahead of every rule that matches by protocol.
 *
 * A sniff reads a connection's first bytes, so the core has to take a TCP connection from the app before it dials
 * anything: the VPN's stack answers the SYN itself (the local proxy, its request). The app then sees a port open
 * whatever is there, and one that connects and closes at once (`nc -z`, a port knock) never has the destination
 * told from a dead one. Honest connect ([honestConnect], with the core's await_dial) is there to open the app's
 * connection only once the destination is reached, so with it TCP is sniffed only on [SNIFFED_WEB_PORTS]: a refusal
 * or a dead host on any other port is the app's own connect error. UDP has no handshake to answer and is sniffed
 * as before (the QUIC refusal and the DNS hijack go by its protocol).
 *
 * What the narrower sniff leaves out: the name of a TLS or HTTP connection to another port that came by an address
 * (FakeDNS off, a strict Private DNS, an app's own DoH), so a domain rule does not take it; and DNS over TCP on a
 * port other than 53, which is not hijacked. A rule of the user's that matches by a protocol sniffed off TCP
 * ([userRules]) would stop matching on those ports, so with one every TCP connection is sniffed as without honest
 * connect.
 */
fun sniffRules(inbounds: List<String>, honestConnect: Boolean, userRules: List<Rule>): List<Rule_DefaultOptions> {
    fun sniff(network: String? = null, ports: List<Int>? = null) = Rule_DefaultOptions().apply {
        inbound = inbounds
        if (network != null) this.network = listOf(network)
        if (ports != null) port = ports
        action = "sniff"
    }
    if (!honestConnect || userRules.any(::matchesByStreamProtocol)) return listOf(sniff())
    return listOf(sniff("udp"), sniff("tcp", SNIFFED_WEB_PORTS))
}
