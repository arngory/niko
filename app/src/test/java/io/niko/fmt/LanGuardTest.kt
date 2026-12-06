package io.niko.fmt

import com.google.gson.Gson
import org.junit.Assert.assertEquals
import org.junit.Test

/** [guardLanDirect] on a finished config (libcore/nikoconf: TestGuardLanDirect, the same cases). */
class LanGuardTest {

    @Suppress("UNCHECKED_CAST")
    private fun parse(text: String) = Gson().fromJson(text, MutableMap::class.java) as MutableMap<String, Any?>

    private fun rules(config: Map<String, Any?>) = (config["route"] as Map<*, *>)["rules"]

    private val from = """{"source_ip_cidr": ["127.0.0.0/8", "::1/128"], "invert": true}"""
    private val guard = """{"type": "logical", "mode": "and", "action": "reject", "rules": [{"inbound": ["mixed-in"],
        "ip_cidr": ["127.0.0.0/8", "::1/128", "0.0.0.0/32", "::/128", "::ffff:127.0.0.0/104", "::ffff:0.0.0.0/128"],
        "domain": ["localhost"], "domain_suffix": [".localhost"]}, $from]}"""

    /** what stands above a rule that sends directly: its match resolved, the guard, its UDP kept to one destination */
    private fun triple(match: String) =
        """{"type": "logical", "mode": "and", "action": "resolve", "server": "dns-direct", "strategy": "ipv4_only",
        "rules": [$match{"inbound": ["mixed-in"]}, $from]}, $guard,
        {"type": "logical", "mode": "and", "action": "route-options", "udp_connect": true,
        "rules": [$match{"inbound": ["mixed-in"], "network": ["udp"]}, $from]}"""

    @Test
    fun rulesThatSendDirectly() {
        val mail = """{"type": "logical", "mode": "or", "rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}]"""
        val config = parse(
            """{
            "outbounds": [
                {"type": "selector", "tag": "proxy", "outbounds": ["a", "b"]},
                {"type": "vless", "tag": "a"}, {"type": "vless", "tag": "b"},
                {"type": "direct", "tag": "direct"}, {"type": "direct", "tag": "bypass"},
                {"type": "selector", "tag": "either", "outbounds": ["a", "bypass"]},
                {"type": "urltest", "tag": "nested", "outbounds": ["either"]}
            ],
            "route": {
                "default_domain_resolver": {"server": "dns-direct", "strategy": "ipv4_only"},
                "rules": [
                    {"inbound": ["mixed-in"], "action": "sniff"},
                    {"inbound": "mixed-in", "network": ["udp"], "action": "resolve", "strategy": "prefer_ipv4"},
                    {"domain_suffix": [".example.org"], "outbound": "a"},
                    {"domain_suffix": [".example.ru"], "outbound": "bypass", "tls_fragment": true, "udp_timeout": "1m"},
                    {"inbound": ["tun-in"], "ip_is_private": true, "outbound": "bypass"},
                    {"inbound": ["tun-in"], "invert": true, "port": [22], "action": "route", "outbound": "direct"},
                    $mail, "outbound": "nested", "override_port": 993},
                    {"domain": ["blocked.example"], "action": "reject"},
                    {"domain": ["options.example"], "action": "route-options", "outbound": "bypass"}
                ],
                "final": "either"
            }
        }""",
        )
        guardLanDirect(config)
        val want = parse(
            """{"route": {"rules": [$guard,
            {"inbound": ["mixed-in"], "action": "sniff"},
            {"inbound": "mixed-in", "network": ["udp"], "action": "resolve", "strategy": "prefer_ipv4"}, $guard,
            {"domain_suffix": [".example.org"], "outbound": "a"},
            ${triple("""{"domain_suffix": [".example.ru"]}, """)},
            {"domain_suffix": [".example.ru"], "outbound": "bypass", "tls_fragment": true, "udp_timeout": "1m"},
            {"inbound": ["tun-in"], "ip_is_private": true, "outbound": "bypass"},
            ${triple("""{"inbound": ["tun-in"], "invert": true, "port": [22]}, """)},
            {"inbound": ["tun-in"], "invert": true, "port": [22], "action": "route", "outbound": "direct"},
            ${triple("$mail}, ")},
            $mail, "outbound": "nested", "override_port": 993},
            {"domain": ["blocked.example"], "action": "reject"},
            {"domain": ["options.example"], "action": "route-options", "outbound": "bypass"},
            ${triple("")}]}}""",
        )
        assertEquals(rules(want), rules(config))
    }

    /** to the proxy alone: the guard above the rules and nothing more; the first outbound is the final one */
    @Test
    fun toTheProxyAlone() {
        val config = parse(
            """{"outbounds": [{"type": "vless", "tag": "proxy"}, {"type": "direct", "tag": "bypass"}],
            "route": {"rules": [{"domain": ["example.org"], "outbound": "proxy"}]}}""",
        )
        guardLanDirect(config)
        assertEquals(rules(parse("""{"route": {"rules": [$guard, {"domain": ["example.org"], "outbound": "proxy"}]}}""")), rules(config))

        val direct = parse("""{"outbounds": [{"type": "direct", "tag": "only"}], "route": {}}""")
        guardLanDirect(direct)
        assertEquals(4, (rules(direct) as List<*>).size)
    }
}
