package io.niko.fmt

import io.niko.utils.JavaUtil.gson
import org.junit.Assert.assertEquals
import org.junit.Test

/** libcore/nikoconf's TestNarrowSniff: the same cases. */
class SniffingTest {

    private val both = listOf("tun-in", "mixed-in")

    private fun narrow(vararg inbound: String) = listOf(
        mapOf("inbound" to inbound.toList(), "network" to listOf("udp"), "action" to "sniff"),
        mapOf(
            "inbound" to inbound.toList(), "network" to listOf("tcp"), "port" to listOf(80L, 443L),
            "ip_cidr" to listOf("0.0.0.0/0", "::/0"), "action" to "sniff",
        ),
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
        deferring: List<String> = both, namesOff: HonestOff? = null, awaitsDial: Boolean = true,
        inbounds: List<String> = both,
    ) = SniffNarrowing(
        inbounds, deferring, isVPN = true, awaitsDial = awaitsDial, namesOff = namesOff,
        enforcedNamesOff = if (namesOff == HonestOff.PRIVATE_DNS) namesOff else null,
    )

    /** [narrowed]: what the sniff rule becomes; null: it stays. [off]: the reason honest connect does not hold */
    private fun check(
        name: String, narrowing: SniffNarrowing, rule: Map<String, Any?>?, narrowed: List<Any?>?, off: HonestOff? = null,
    ) {
        val user = listOfNotNull(rule)
        val config = mutableMapOf<String, Any?>("route" to mutableMapOf<String, Any?>("rules" to builtIn(narrowing.inbounds, user)))
        assertEquals("$name: the reason", off, narrowSniff(config, narrowing))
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
        // a direct rule's names get FakeDNS addresses too where honest connect holds (variant A, honestDirectNames)
        val direct = mapOf("domain_suffix" to listOf("example.org"), "outbound" to "bypass")
        check("by a name, direct", vpn(), direct, narrow("tun-in", "mixed-in"))
        check(
            "by a rule-set of names, direct", vpn(), mapOf("rule_set" to listOf("geosite:ru"), "outbound" to "bypass"),
            narrow("tun-in", "mixed-in"),
        )
        check(
            "by a keyword, direct", vpn(), mapOf("domain_keyword" to listOf("cdn"), "outbound" to "bypass"),
            narrow("tun-in", "mixed-in"),
        )
        check(
            "by a name in a logical rule, direct", vpn(),
            parse(
                """{"type": "logical", "mode": "and", "outbound": "bypass",
                    "rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}]}""",
            ),
            narrow("tun-in", "mixed-in"),
        )
        // a rule a subscription enforces: FakeDNS gives its names whatever the user's FakeDNS and JSON say; an app with
        // a resolver of its own is told by the sniff of 80 and 443 (the owner, 2026-12-11: the hole on other ports is
        // taken)
        val enforced = mapOf("rule_set" to listOf("rules:ru-inside-only"), "action" to "reject")
        check("by an enforced set, refused", vpn(), enforced, narrow("tun-in", "mixed-in"))
        check(
            "by an enforced set in a logical rule", vpn(),
            parse("""{"type": "logical", "mode": "and", "outbound": "proxy", "rules": [{"port": [443]}, {"rule_set": ["rules:own:acme"]}]}"""),
            narrow("tun-in", "mixed-in"),
        )
        for (off in listOf(HonestOff.FAKE_DNS_OFF, HonestOff.CUSTOM_JSON)) {
            check("by an enforced set, $off", vpn(namesOff = off), enforced, narrow("tun-in", "mixed-in"))
        }
        check("by an enforced set, strict Private DNS", vpn(namesOff = HonestOff.PRIVATE_DNS), enforced, null, HonestOff.PRIVATE_DNS)
        check(
            "by a set of the user's, to the proxy", vpn(), mapOf("rule_set" to listOf("srs:acme"), "outbound" to "proxy"),
            narrow("tun-in", "mixed-in"),
        )
        // no FakeDNS: every connection comes by a real address, and a rule by a name needs the sniff of them all
        for (off in listOf(HonestOff.FAKE_DNS_OFF, HonestOff.PRIVATE_DNS, HonestOff.CUSTOM_JSON)) {
            check("by a name, to the proxy, $off", vpn(namesOff = off), toProxy, null, off)
            check("by a name, direct, $off", vpn(namesOff = off), direct, null, off)
            check("by an address, $off", vpn(namesOff = off), byAddress, narrow("tun-in", "mixed-in"))
        }
    }

    @Test
    fun whatOnlyASniffOfTcpTells() {
        val off = HonestOff.PROTOCOL_RULE
        check("by tls", vpn(), mapOf("protocol" to listOf("tls"), "outbound" to "proxy"), null, off)
        check(
            "by bittorrent among UDP's", vpn(), mapOf("protocol" to listOf("quic", "bittorrent"), "action" to "reject"),
            null, off,
        )
        check("by a protocol as one string", vpn(), parse("""{"protocol": "ssh", "outbound": "proxy"}"""), null, off)
        check("by a client", vpn(), parse("""{"client": ["OpenSSH"], "action": "reject"}"""), null, off)
        check(
            "by a protocol in a logical rule", vpn(),
            parse("""{"type": "logical", "mode": "or", "action": "reject", "rules": [{"port": [22]}, {"protocol": ["rdp"]}]}"""),
            null, off,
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
            listOf(mapOf("inbound" to listOf("tun-in"), "action" to "sniff")) + narrow("mixed-in"), HonestOff.STACK,
        )
        val proxyMode = SniffNarrowing(
            listOf("mixed-in"), listOf("mixed-in"), isVPN = false, awaitsDial = true, namesOff = HonestOff.PROXY_MODE,
            enforcedNamesOff = HonestOff.PROXY_MODE,
        )
        check("the local proxy alone", proxyMode, null, narrow("mixed-in"))
        check(
            "the local proxy alone, a rule by a name", proxyMode,
            mapOf("domain_suffix" to listOf("example.org"), "outbound" to "proxy"), null, HonestOff.PROXY_MODE,
        )
        // no outbound waits for the node's answer to its dial: nothing to be honest about, every connection sniffed
        check("no niko-ack", vpn(awaitsDial = false), null, null, HonestOff.NODE)
    }

    @Test
    fun whyNamesDoNotComeByFakeDns() {
        assertEquals(null, namesOff(isVPN = true, useFakeDns = true, privateDns = false, customDns = false))
        assertEquals(HonestOff.PROXY_MODE, namesOff(isVPN = false, useFakeDns = false, privateDns = true, customDns = true))
        assertEquals(HonestOff.FAKE_DNS_OFF, namesOff(isVPN = true, useFakeDns = false, privateDns = true, customDns = true))
        assertEquals(HonestOff.PRIVATE_DNS, namesOff(isVPN = true, useFakeDns = true, privateDns = true, customDns = true))
        assertEquals(HonestOff.CUSTOM_JSON, namesOff(isVPN = true, useFakeDns = true, privateDns = false, customDns = true))
    }

    @Test
    fun aSniffRuleNotTheBuildsIsLeft() {
        val changed = mutableListOf<Any?>(mapOf("inbound" to both, "action" to "sniff", "timeout" to "100ms"))
        val config = mutableMapOf<String, Any?>("route" to mutableMapOf<String, Any?>("rules" to changed))
        assertEquals(HonestOff.CUSTOM_JSON, narrowSniff(config, vpn()))
        assertEquals(1, changed.size)
        assertEquals(HonestOff.CUSTOM_JSON, narrowSniff(mutableMapOf(), vpn()))
    }

    @Test
    fun directNamesResolvedBeforeTheirRule() {
        val sniff = mapOf("inbound" to both, "action" to "sniff")
        // a blocked list by names and addresses to the proxy (a set of addresses by any name: the user's srs: by its
        // URL), then addresses refused, then the direct rules
        val blocked = mapOf(
            "domain_suffix" to listOf("blocked.example"), "rule_set" to listOf("srs:https://lists.example/blocked.srs"),
            "outbound" to "proxy",
        )
        val refused = mapOf("ip_cidr" to listOf("198.51.100.0/24"), "action" to "reject")
        val resolveAll = mapOf("inbound" to both, "action" to "resolve", "strategy" to "prefer_ipv4")
        val direct = mapOf(
            "domain_suffix" to listOf("example.ru"), "rule_set" to listOf("geoip-ru"), "outbound" to "bypass",
            "tcp_desync" to mapOf("split" to listOf("1")),
        )
        val directByAddress = mapOf("ip_cidr" to listOf("192.0.2.0/24"), "outbound" to "bypass")
        val inverted = mapOf("domain" to listOf("a.example"), "invert" to true, "outbound" to "bypass")
        val logical = parse(
            """{"type": "logical", "mode": "and", "outbound": "bypass", "rules": [{"port": [993]}, {"domain": ["m.example"]}]}""",
        )
        val second = mapOf("domain" to listOf("b.example"), "outbound" to "bypass")
        val rules = mutableListOf<Any?>(sniff, blocked, refused, resolveAll, direct, directByAddress, inverted, logical, second)
        honestDirectNames(mutableMapOf("route" to mutableMapOf("rules" to rules)), "ipv4_only")
        val resolveDirect = mapOf(
            "domain_suffix" to listOf("example.ru"), "rule_set" to listOf("geoip-ru"), "action" to "resolve",
            "server" to "dns-direct", "strategy" to "ipv4_only",
        )
        val resolveSecond = mapOf("domain" to listOf("b.example"), "action" to "resolve", "server" to "dns-direct", "strategy" to "ipv4_only")
        assertEquals(
            listOf(
                sniff, blocked, refused, resolveAll,
                // the copies: the rules above that route by an address, the resolve and the sniff left out
                resolveDirect, blocked, refused, direct,
                directByAddress, inverted, logical,
                resolveSecond, blocked, refused, direct, directByAddress, second,
            ),
            rules,
        )
        // the direct DNS's own strategy where it has none of its own
        val one = mutableListOf<Any?>(second)
        honestDirectNames(mutableMapOf("route" to mutableMapOf("rules" to one)), null)
        assertEquals(listOf(resolveSecond - "strategy", second), one)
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

    @Test
    fun fakeDnsOfTheUsersJson() {
        for ((text, replaces) in listOf(
            "" to false,
            """{"dns": {"rules": []}}""" to false,
            """{"dns": {"servers+": [{"tag": "dns-my", "type": "local"}]}}""" to false,
            """{"dns": {"servers": [{"tag": "dns-fake", "type": "local"}]}}""" to true,
            """{"dns": {"+servers": [{"tag": "dns-fake", "type": "fakeip", "inet4_range": "10.0.0.0/8"}]}}""" to true,
        )) assertEquals(text, replaces, replacesFakeDns(text))
    }
}
