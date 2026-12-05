package io.niko.fmt

import io.niko.SingBoxOptions.Rule_DefaultOptions
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class SniffingTest {

    private val inbounds = listOf("tun-in", "mixed-in")

    private fun rule(configure: Rule_DefaultOptions.() -> Unit) = Rule_DefaultOptions().apply(configure)

    @Test
    fun everythingWithoutHonestConnect() {
        val rules = sniffRules(inbounds, honestConnect = false, userRules = emptyList())
        assertEquals(1, rules.size)
        val sniff = rules.single().asMap()
        assertEquals(mapOf("inbound" to inbounds, "action" to "sniff"), sniff)
    }

    @Test
    fun honestConnectSniffsTcpOnTheWebPortsOnly() {
        val byDomain = rule { domain_suffix = listOf("example.org"); outbound = "bypass" }
        val rules = sniffRules(inbounds, honestConnect = true, userRules = listOf(byDomain))
        assertEquals(
            listOf(
                mapOf("inbound" to inbounds, "network" to listOf("udp"), "action" to "sniff"),
                mapOf(
                    "inbound" to inbounds, "network" to listOf("tcp"), "port" to listOf(80L, 443L), "action" to "sniff",
                ),
            ),
            rules.map { it.asMap() },
        )
        // a TCP connection to any other port matches neither: nothing reads it before the dial
        assertTrue(rules.all { it.network != null })
        assertNull(rules.first { it.network == listOf("udp") }.port)
    }

    @Test
    fun aRuleByAProtocolOfTcpKeepsEveryConnectionSniffed() {
        for (protocol in listOf("tls", "http", "bittorrent", "ssh", "rdp", "dns")) {
            val byProtocol = rule { this.protocol = listOf(protocol); port = listOf(6881); action = "reject" }
            assertTrue(protocol, matchesByStreamProtocol(byProtocol))
            assertEquals(protocol, 1, sniffRules(inbounds, true, listOf(byProtocol)).size)
        }
        // UDP's protocols are sniffed either way
        for (protocol in listOf("quic", "stun", "dtls", "ntp")) {
            val byProtocol = rule { this.protocol = listOf(protocol); action = "reject" }
            assertFalse(protocol, matchesByStreamProtocol(byProtocol))
            assertEquals(protocol, 2, sniffRules(inbounds, true, listOf(byProtocol)).size)
        }
        // a rule's own JSON counts as the core reads it: its protocol, and a logical rule's rules
        fun own(json: String) = rule { outbound = "proxy"; _hack_custom_config = json }
        assertTrue(matchesByStreamProtocol(own("""{"protocol": "tls"}""")))
        assertTrue(
            matchesByStreamProtocol(
                own("""{"type": "logical", "mode": "or", "rules": [{"port": 22}, {"protocol": ["ssh"]}]}"""),
            ),
        )
        assertFalse(matchesByStreamProtocol(own("""{"rules": [{"protocol": ["quic"]}]}""")))
    }
}
