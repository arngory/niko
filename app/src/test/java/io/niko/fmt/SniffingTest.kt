package io.niko.fmt

import io.niko.utils.JavaUtil.gson
import org.junit.Assert.assertEquals
import org.junit.Test

/** libcore/nikoconf's TestNarrowSniff: the same cases. */
class SniffingTest {

    private val both = listOf("tun-in", "mixed-in")

    private fun narrow(vararg inbound: String) = listOf(
        mapOf("inbound" to inbound.toList(), "network" to listOf("udp"), "action" to "sniff"),
        mapOf("inbound" to inbound.toList(), "network" to listOf("tcp"), "port" to listOf(80L, 443L), "action" to "sniff"),
    )

    /** the build's own rules around the user's: the LAN zone refused, the sniff, the DNS hijacks */
    private fun builtIn(inbounds: List<String>, user: List<Map<String, Any?>>): MutableList<Any?> = (
        listOf(
            mapOf("domain_suffix" to listOf("niko.internal"), "action" to "reject"),
            mapOf("inbound" to inbounds, "action" to "sniff"),
            mapOf("port" to listOf(53L), "action" to "hijack-dns"),
            mapOf("protocol" to listOf("dns"), "action" to "hijack-dns"),
        ) + user
        ).toMutableList()

    @Suppress("UNCHECKED_CAST")
    private fun parse(json: String): Map<String, Any?> = gson.fromJson(json, Map::class.java) as Map<String, Any?>

    private fun vpn(
        deferring: List<String> = both, namesByFakeDns: Boolean = true, dnsRouting: Boolean = true,
        inbounds: List<String> = both,
    ) = SniffNarrowing(inbounds, deferring, namesByFakeDns, dnsRouting)

    /** [narrowed]: what the sniff rule becomes; null: it stays */
    private fun check(name: String, narrowing: SniffNarrowing, rule: Map<String, Any?>?, narrowed: List<Any?>?) {
        val user = listOfNotNull(rule)
        val config = mutableMapOf<String, Any?>("route" to mutableMapOf<String, Any?>("rules" to builtIn(narrowing.inbounds, user)))
        narrowSniff(config, narrowing)
        val before = builtIn(narrowing.inbounds, user)
        val want = if (narrowed == null) before else before.take(1) + narrowed + before.drop(2)
        assertEquals(name, want, (config["route"] as Map<*, *>)["rules"])
    }

    @Test
    fun namesAndAddresses() {
        check("no rules of the user's", vpn(), null, narrow("tun-in", "mixed-in"))
        val byAddress = mapOf("ip_cidr" to listOf("203.0.113.0/24"), "outbound" to "bypass")
        check("by an address, direct", vpn(), byAddress, narrow("tun-in", "mixed-in"))
        check(
            "by an IP rule-set, direct", vpn(),
            mapOf("rule_set" to listOf("geoip:ru", "rule-set:https://lists.example/geoip-ru.srs"), "outbound" to "bypass"),
            narrow("tun-in", "mixed-in"),
        )
        // a FakeDNS address names the connection: a name rule to the proxy, a block, another profile
        val toProxy = mapOf("domain_suffix" to listOf("example.org"), "outbound" to "proxy")
        check("by a name, to the proxy", vpn(), toProxy, narrow("tun-in", "mixed-in"))
        check(
            "by a name, refused", vpn(), mapOf("domain" to listOf("ads.example"), "action" to "reject"),
            narrow("tun-in", "mixed-in"),
        )
        // the direct resolver answers a direct rule's names with real addresses: only the sniff names those
        val direct = mapOf("domain_suffix" to listOf("example.org"), "outbound" to "bypass")
        check("by a name, direct", vpn(), direct, null)
        check("by a rule-set of names, direct", vpn(), mapOf("rule_set" to listOf("geosite:ru"), "outbound" to "bypass"), null)
        check("by a keyword, direct", vpn(), mapOf("domain_keyword" to listOf("cdn"), "outbound" to "bypass"), null)
        check(
            "by a name in a logical rule, direct", vpn(),
            parse(
                """{"type": "logical", "mode": "and", "outbound": "bypass",
                    "rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}]}""",
            ),
            null,
        )
        check("by a name, direct, DNS routing off", vpn(dnsRouting = false), direct, narrow("tun-in", "mixed-in"))
        // a rule a subscription enforces: FakeDNS gives the names, and an app with a resolver of its own still needs the sniff
        check("by an enforced set, refused", vpn(), mapOf("rule_set" to listOf("rules:ru-inside-only"), "action" to "reject"), null)
        check(
            "by an enforced set in a logical rule", vpn(),
            parse("""{"type": "logical", "mode": "and", "outbound": "proxy", "rules": [{"port": [443]}, {"rule_set": ["rules:own:acme"]}]}"""),
            null,
        )
        check(
            "by a set of the user's, to the proxy", vpn(), mapOf("rule_set" to listOf("srs:acme"), "outbound" to "proxy"),
            narrow("tun-in", "mixed-in"),
        )
        // no FakeDNS: every connection comes by a real address
        check("by a name, to the proxy, no FakeDNS", vpn(namesByFakeDns = false), toProxy, null)
        check("by an address, no FakeDNS", vpn(namesByFakeDns = false), byAddress, narrow("tun-in", "mixed-in"))
    }

    @Test
    fun whatOnlyASniffOfTcpTells() {
        check("by tls", vpn(), mapOf("protocol" to listOf("tls"), "outbound" to "proxy"), null)
        check(
            "by bittorrent among UDP's", vpn(), mapOf("protocol" to listOf("quic", "bittorrent"), "action" to "reject"), null,
        )
        check("by a protocol as one string", vpn(), parse("""{"protocol": "ssh", "outbound": "proxy"}"""), null)
        check("by a client", vpn(), parse("""{"client": ["OpenSSH"], "action": "reject"}"""), null)
        check(
            "by a protocol in a logical rule", vpn(),
            parse("""{"type": "logical", "mode": "or", "action": "reject", "rules": [{"port": [22]}, {"protocol": ["rdp"]}]}"""),
            null,
        )
        // UDP's protocols are sniffed either way
        check(
            "by UDP's protocols", vpn(), mapOf("protocol" to listOf("quic", "stun", "dtls", "ntp"), "action" to "reject"),
            narrow("tun-in", "mixed-in"),
        )
    }

    @Test
    fun onlyWhereTheAppsConnectionWaits() {
        // the system and mixed stacks accept the app's SYN at once: nothing to gain there
        check(
            "a TUN that does not wait", vpn(deferring = listOf("mixed-in")), null,
            listOf(mapOf("inbound" to listOf("tun-in"), "action" to "sniff")) + narrow("mixed-in"),
        )
        val proxyMode = SniffNarrowing(listOf("mixed-in"), listOf("mixed-in"), namesByFakeDns = false, dnsRouting = false)
        check("the local proxy alone", proxyMode, null, narrow("mixed-in"))
    }

    @Test
    fun aSniffRuleNotTheBuildsIsLeft() {
        val changed = mutableListOf<Any?>(mapOf("inbound" to both, "action" to "sniff", "timeout" to "100ms"))
        val config = mutableMapOf<String, Any?>("route" to mutableMapOf<String, Any?>("rules" to changed))
        narrowSniff(config, vpn())
        assertEquals(1, changed.size)
        narrowSniff(mutableMapOf(), vpn())
    }

    @Test
    fun dnsRulesOfTheUsersJson() {
        for ((text, changes) in listOf(
            "" to false,
            """{"route": {"rules+": [{"domain": ["example.org"], "outbound": "bypass"}]}}""" to false,
            """{"dns": {"independent_cache": true}}""" to false,
            // refused, or answered by FakeDNS: no real address for a name
            """{"dns": {"+rules": [{"domain_suffix": ["ads.example"], "action": "reject"}]}}""" to false,
            """{"dns": {"rules+": [{"domain_suffix": ["example.org"], "server": "dns-fake"}]}}""" to false,
            """{"dns": {"+rules": [{"domain_suffix": ["example.org"], "server": "dns-direct"}]}}""" to true,
            """{"dns": {"rules+": [{"domain": ["a.example"], "action": "reject"}, {"domain": ["b.example"], "server": "dns-remote"}]}}""" to true,
            """{"dns": {"+rules": [{"domain": ["example.org"], "action": "predefined", "answer": ["example.org. IN A 192.0.2.1"]}]}}""" to true,
            // the build's rules replaced: what answers a name is the user's to say
            """{"dns": {"rules": []}}""" to true,
        )) assertEquals(text, changes, changesDnsAnswers(text))
    }
}
