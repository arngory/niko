package io.niko.fmt

import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.Key
import io.niko.RuleSetFiles
import io.niko.database.ProxyEntity
import io.niko.database.ProxyGroup
import io.niko.database.RuleEntity
import io.niko.fmt.shadowsocks.ShadowsocksBean
import io.niko.fmt.v2ray.VMessBean
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * The rules a subscription enforces in the config ([enforcedRules], rules-v1 §6): where they stand among the build's
 * own rules and the user's, what keeps the node's own address out of their reach, and what a plan's rule gives. The
 * configs themselves are the golden cases rules-enforce-* (ConfigGoldenTest), which libcore/nikoconf builds too.
 */
class EnforceRulesTest {

    private class Device(private val apps: Map<String, Int> = emptyMap(), private val privateDns: String? = null) : ConfigDevice {
        private var next = 20000
        val warnings = mutableListOf<ConfigWarning>()
        override fun port() = next++
        override fun uid(packageName: String): Int? = apps[packageName]
        override fun strictPrivateDnsHost(): String? = privateDns
        override fun pluginBundled(id: String) = false
        override fun pluginExternal(id: String) = false
        override fun protectPathReady() = false
        override fun yggdrasilKey() = "a one-time key"
        override fun yggKeyRunning(seed: String) = false
        override fun now() = 1_800_000_000L
        override fun warn(warning: ConfigWarning) {
            warnings += warning
        }
    }

    /** a profile whose server has a name: the node's */
    private fun ss(server: String = "node.example") = ProxyEntity(id = 1, groupId = 1, userOrder = 1).putBean(ShadowsocksBean().apply {
        serverAddress = server
        serverPort = 8388
        method = "2022-blake3-aes-128-gcm"
        password = "fake-pass"
        name = "node"
        initializeDefaultValues()
    })

    /** VLESS over TCP: UDP inside its stream, so QUIC can be refused */
    private fun vless() = ProxyEntity(id = 1, groupId = 1, userOrder = 1).putBean(VMessBean().apply {
        alterId = -1
        serverAddress = "node.example"
        serverPort = 443
        uuid = "00000000-0000-4000-8000-000000000001"
        name = "node"
        initializeDefaultValues()
    })

    private fun rule(action: String, set: String, kinds: Int = 3, packages: List<String> = emptyList()) =
        EnforcePlan.Rule(action, "rules:$set", "/rules/sets/$set.srs", kinds, packages)

    private fun build(
        plan: EnforcePlan?,
        settings: ConfigSettings = ConfigSettings(),
        rules: List<RuleEntity> = emptyList(),
        device: Device = Device(),
        proxy: ProxyEntity = ss(),
        forTest: Boolean = false,
        forExport: Boolean = false,
    ): String {
        val input = ConfigInput(proxy, settings, ConfigStore.Of(listOf(proxy), listOf(ProxyGroup(id = 1)), rules), ConfigRay.None, device, plan)
        return buildConfig(input, forTest, forExport, notes = false).config
    }

    private fun String.config(): JsonObject = JsonParser.parseString(this).asJsonObject
    private fun JsonObject.routeRules() = getAsJsonObject("route").getAsJsonArray("rules").map { it.asJsonObject }
    private fun JsonObject.dnsRules() = getAsJsonObject("dns").getAsJsonArray("rules").map { it.asJsonObject }
    private fun JsonObject.ruleSetTags() = getAsJsonObject("route").getAsJsonArray("rule_set").map { it.asJsonObject.get("tag").asString }
    private fun JsonObject.strings(name: String) = getAsJsonArray(name)?.map { it.asString }.orEmpty()
    private fun JsonObject.sets() = strings("rule_set")
    private fun JsonObject.text(name: String) = get(name)?.asString

    /** the first rule the test finds, and that it is there */
    private fun List<JsonObject>.at(what: String, test: (JsonObject) -> Boolean): Int =
        indexOfFirst(test).also { assertTrue("no rule: $what", it >= 0) }

    private val userRules = listOf(
        RuleEntity(id = 1, name = "sites direct", enabled = true, userOrder = 1, domains = "full:direct.example", outbound = -1),
        RuleEntity(id = 2, name = "an app", enabled = true, userOrder = 2, packages = setOf("org.example.browser"), outbound = 0),
    )

    @Test
    fun noPlanOrOneThatDoesNothingChangesNothing() {
        val without = build(null, rules = userRules)
        assertEquals(without, build(EnforcePlan(emptyList()), rules = userRules))
        // rules that do nothing now and one a later libcore may bring, with nothing to name them by either: not a word
        val idle = EnforcePlan(listOf(
            rule(EnforcePlan.NONE, "waiting"),
            rule("relay", "later"),
            EnforcePlan.Rule(EnforcePlan.NONE, "../x", "", 3, emptyList()),
        ))
        val device = Device()
        assertEquals(without, build(idle, rules = userRules, device = device))
        assertTrue(device.warnings.isEmpty())
    }

    /**
     * The build trusts the plan no further than it must: a set is named under "rules:" whatever the plan calls it, so
     * no tag of the plan's takes the place of a set of the user's; a rule it cannot name is left out, the config
     * builds without it, and the build says so.
     */
    @Test
    fun hostileTagsAndRulesLeftOut() {
        val tags = mapOf(
            "rules:ru-inside-only" to "rules:ru-inside-only",
            "own:acme" to "rules:own:acme",
            "ads" to "rules:ads",
            "geosite:ru" to "rules:geosite:ru",
            "srs:x" to "rules:srs:x",
            "rule-set:x" to "rules:rule-set:x",
            "geoip:private" to "rules:geoip:private",
            "proxy" to "rules:proxy",
            "rules:rules:x" to "rules:rules:x",
            "a".repeat(64) to "rules:" + "a".repeat(64),
            "" to null,
            " " to null,
            "rules:" to null,
            "../x" to null,
            "rules:../x" to null,
            "srs:https://lists.example.com/sites.srs" to null,
            "Ads" to null,
            "own:acme " to null,
            "own:acme\n" to null,
            "ru_inside" to null,
            "список" to null,
            "a".repeat(65) to null,
        )
        for ((tag, want) in tags) assertEquals("the tag «$tag»", want, enforcedTag(tag))

        // the user's own set by the app's geo assets, and plan rules that would name theirs as it, or as nothing
        val user = listOf(RuleEntity(id = 1, name = "ru direct", enabled = true, userOrder = 1, domains = "geosite:ru", outbound = -1))
        val plan = EnforcePlan(listOf(
            EnforcePlan.Rule(EnforcePlan.REJECT, "geosite:ru", "/rules/sets/hostile.srs", 3, emptyList()),
            EnforcePlan.Rule(EnforcePlan.REJECT, "srs:x", "/rules/sets/x.srs", 3, emptyList()),
            EnforcePlan.Rule(EnforcePlan.REJECT, "../x", "/rules/sets/x.srs", 3, emptyList()),
            EnforcePlan.Rule(EnforcePlan.NONE, "../x", "/rules/sets/x.srs", 3, emptyList()),
            EnforcePlan.Rule(EnforcePlan.PROXY, "", "/rules/sets/untagged.srs", 3, emptyList()),
            EnforcePlan.Rule(EnforcePlan.DIRECT, "rules:no-file", " ", 3, emptyList()),
            EnforcePlan.Rule("relay", "../x", "", 3, emptyList()),
            rule(EnforcePlan.REJECT, "ads"),
        ))
        val device = Device()
        val text = build(plan, rules = user, device = device)
        assertEquals(
            listOf(
                ConfigWarning.EnforcedRuleLeftOut(3, EnforcePlan.REJECT, "bad tag"),
                ConfigWarning.EnforcedRuleLeftOut(5, EnforcePlan.PROXY, "no tag"),
                ConfigWarning.EnforcedRuleLeftOut(6, EnforcePlan.DIRECT, "no file"),
            ),
            device.warnings,
        )
        assertEquals("enforced rule left out: 3 (reject): bad tag", device.warnings[0].toString())
        val config = text.config()
        val sets = config.getAsJsonObject("route").getAsJsonArray("rule_set").map { it.asJsonObject }
            .map { it.text("tag") + " " + it.text("path") }
        assertEquals(
            listOf(
                "rules:geosite:ru /rules/sets/hostile.srs", "rules:srs:x /rules/sets/x.srs", "rules:ads /rules/sets/ads.srs",
                "geosite:ru geosite:ru",
            ),
            sets,
        )
        // the user's rule keeps its own set, below the enforced ones; the neighbours of the rules left out stay
        val route = config.routeRules()
        val first = route.at("an enforced rule") { r -> r.sets().any { it.startsWith("rules:") } }
        assertEquals(
            listOf(listOf("rules:geosite:ru"), listOf("rules:srs:x"), listOf("rules:ads"), listOf("geosite:ru")),
            route.subList(first, first + 4).map { it.sets() },
        )
        assertEquals(listOf("reject", "reject", "reject", null), route.subList(first, first + 4).map { it.text("action") })
        assertEquals(TAG_BYPASS, route[first + 3].text("outbound"))
        assertEquals(build(null, rules = user).config().routeRules()[first], route[first + 3])
        for (gone in listOf("../x", "untagged", "no-file")) assertFalse(gone, text.contains(gone))
    }

    @Test
    fun aboveTheUsersRulesBelowWhatTheTunnelStandsOn() {
        val plan = EnforcePlan(listOf(
            rule(EnforcePlan.REJECT, "ads", kinds = RuleSetFiles.HAS_DOMAIN),
            rule(EnforcePlan.NONE, "waiting"),
            rule(EnforcePlan.PROXY, "ru-blocked"),
            rule(EnforcePlan.DIRECT, "office", kinds = RuleSetFiles.HAS_IP),
        ))
        val settings = ConfigSettings(
            proxyApps = true, resolveDestination = true, bypassLanInCore = true,
            yggdrasilEnabled = true, secrets = ConfigSecrets(yggdrasilKey = "ab".repeat(32)),
        )
        val device = Device(mapOf("org.example.browser" to 10123))
        val config = build(plan, settings, userRules, device).config()

        val route = config.routeRules()
        val ads = route.at("ads") { it.sets() == listOf("rules:ads") }
        val blocked = route.at("ru-blocked") { it.sets() == listOf("rules:ru-blocked") }
        val office = route.at("office") { it.sets() == listOf("rules:office") }
        assertEquals("reject", route[ads].text("action"))
        assertNull(route[ads].get("outbound"))
        assertEquals(TAG_PROXY, route[blocked].text("outbound"))
        assertEquals(TAG_BYPASS, route[office].text("outbound"))
        // in the plan's order, next to each other, the idle rule giving nothing
        assertEquals(listOf(ads + 1, ads + 2), listOf(blocked, office))
        assertTrue(route.none { "rules:waiting" in it.sets() })
        // below what the tunnel stands on
        val above = listOf(
            route.at("niko.internal") { it.strings("domain_suffix") == listOf("niko.internal") && it.text("action") == "reject" },
            route.at("sniff") { it.text("action") == "sniff" },
            route.at("hijack by port") { it.text("action") == "hijack-dns" && it.has("port") },
            route.at("hijack by protocol") { it.text("action") == "hijack-dns" && it.has("protocol") },
            route.at("outside-VPN guard") { it.strings("package_name") == listOf(OUTSIDE_VPN_PACKAGE) },
            route.at("resolve") { it.text("action") == "resolve" },
            route.at("the mesh") { it.text("outbound") == TAG_YGGDRASIL },
            route.at("the mesh's inbound") { it.strings("inbound") == listOf(TAG_YGGDRASIL) },
        )
        assertTrue("$above before $ads", above.all { it < ads })
        assertEquals("nothing else above them", above.size, ads)
        // above the user's rules, the LAN bypass and the rest
        val below = listOf(
            route.at("the user's sites") { it.strings("domain") == listOf("direct.example") },
            route.at("the user's app") { it.has("user_id") },
            route.at("LAN") { it.get("ip_is_private")?.asBoolean == true },
            route.at("multicast") { it.strings("ip_cidr").contains("224.0.0.0/3") },
        )
        assertEquals(listOf(office + 1, office + 2, office + 3, office + 4), below)
        assertEquals(TAG_PROXY, config.getAsJsonObject("route").text("final"))

        // DNS: the same path, ahead of the user's rules; a set of addresses alone has no DNS rule
        val dns = config.dnsRules()
        val adsDns = dns.at("ads") { it.sets() == listOf("rules:ads") }
        assertEquals("predefined", dns[adsDns].text("action"))
        assertEquals("NOERROR", dns[adsDns].text("rcode"))
        assertEquals("dns-fake", dns[adsDns + 1].text("server"))
        assertEquals(listOf("rules:ru-blocked"), dns[adsDns + 1].sets())
        assertEquals(listOf("tun-in"), dns[adsDns + 1].strings("inbound"))
        assertEquals("dns-remote", dns[adsDns + 2].text("server"))
        assertEquals(listOf("rules:ru-blocked"), dns[adsDns + 2].sets())
        assertTrue(dns.none { "rules:office" in it.sets() })
        assertEquals(listOf("direct.example"), dns[adsDns + 3].strings("domain"))
        assertTrue(dns.at("FakeDNS for the rest") { it.text("server") == "dns-fake" && !it.has("rule_set") && !it.has("user_id") } > adsDns + 3)

        // their rule-sets: local binary files, as the plan names them
        assertEquals(listOf("rules:ads", "rules:ru-blocked", "rules:office"), config.ruleSetTags())
        val set = config.getAsJsonObject("route").getAsJsonArray("rule_set")[0].asJsonObject
        assertEquals(listOf("local", "binary", "/rules/sets/ads.srs"), listOf(set.text("type"), set.text("format"), set.text("path")))
    }

    /**
     * What guards the node's own address: its connection passes no route rule (the outbound dials it), and in DNS its
     * name, the remote DNS's and the strict Private DNS host's are answered above any enforced rule, whatever the
     * sets hold.
     */
    @Test
    fun theNodesAddressIsOutOfTheirReach() {
        val plan = EnforcePlan(listOf(
            rule(EnforcePlan.REJECT, "holds-the-node"),
            rule(EnforcePlan.PROXY, "holds-it-too"),
            rule(EnforcePlan.DIRECT, "and-this"),
        ))
        val config = build(plan, device = Device(privateDns = "Private.DNS.example.")).config()
        val dns = config.dnsRules()
        val firstEnforced = dns.at("an enforced rule") { r -> r.sets().any { it.startsWith("rules:") } }
        // always first: the server's name and the remote DNS's on the direct DNS
        assertEquals("dns-direct", dns[0].text("server"))
        assertTrue(dns[0].strings("domain").containsAll(listOf("node.example", "cloudflare-dns.com", "dns.quad9.net")))
        val privateDns = dns.at("strict Private DNS") { it.strings("domain") == listOf("private.dns.example") }
        val internal = dns.at("niko.internal") { it.strings("domain_suffix") == listOf("niko.internal") }
        assertEquals(listOf(0, 1, 2), listOf(0, privateDns, internal))
        assertEquals(3, firstEnforced)
        // the outbound to the node resolves its server by the direct DNS itself, and no route rule names it or
        // its outbound ahead of the enforced ones: only the build's own rules are there
        assertEquals("dns-direct", config.getAsJsonObject("route").getAsJsonObject("default_domain_resolver").text("server"))
        val route = config.routeRules()
        val first = route.at("an enforced rule") { r -> r.sets().any { it.startsWith("rules:") } }
        assertEquals(
            listOf("reject", "sniff", "hijack-dns", "hijack-dns"),
            route.take(first).map { it.text("action") },
        )
        // the DNS servers go by their detour or the direct resolver, never by a route rule
        val remote = config.getAsJsonObject("dns").getAsJsonArray("servers").map { it.asJsonObject }
            .filter { it.text("tag")?.startsWith("dns-remote-") == true }
        assertTrue(remote.isNotEmpty() && remote.all { it.text("detour") == TAG_PROXY })
    }

    @Test
    fun noneInATestConfigNorInAnExport() {
        val plan = EnforcePlan(listOf(rule(EnforcePlan.REJECT, "ads"), rule(EnforcePlan.DIRECT, "office")))
        assertEquals(build(null, forTest = true), build(plan, forTest = true))
        assertEquals(build(null, forExport = true), build(plan, forExport = true))
        assertFalse(build(plan, forTest = true).contains("rules:"))
        assertFalse(build(plan, forExport = true).contains("/rules/sets/"))
        assertTrue(build(plan).contains("/rules/sets/ads.srs"))
    }

    @Test
    fun theAppsOfASetGoWholeInVpnMode() {
        val apps = mapOf("ru.example.bank" to 10150, "ru.example.bank.business" to 10150, "ru.example.pay" to 10140, "org.example.system" to 999)
        val packages = listOf("ru.example.bank", "ru.example.absent", "ru.example.bank.business", "org.example.system", "ru.example.pay")
        fun rules(isVPN: Boolean) = enforcedRules(
            EnforcePlan(listOf(rule(EnforcePlan.REJECT, "inside", packages = packages))),
            isVPN = isVPN, useFakeDns = true, refuseQuic = false, sniffed = true, uid = apps::get,
        )
        val vpn = rules(true)
        // the apps' rule, then the set's: installed apps by uid, each once, in order, none of the system's
        assertEquals(listOf(listOf(10140, 10150), null), vpn.route.map { it.user_id })
        assertEquals(listOf(null, listOf("rules:inside")), vpn.route.map { it.rule_set })
        assertTrue(vpn.route.all { it.action == "reject" && it.outbound == null })
        assertEquals(listOf(listOf(10140, 10150), null), vpn.dns.map { it.user_id })
        assertTrue(vpn.dns.all { it.action == "predefined" && it.rcode == "NOERROR" })
        // proxy mode names no app: the set alone
        val proxy = rules(false)
        assertEquals(listOf<List<Int>?>(null), proxy.route.map { it.user_id })
        assertEquals(listOf(listOf("rules:inside")), proxy.route.map { it.rule_set })
        assertEquals(1, proxy.dns.size)
        // and in a whole config of proxy mode
        val config = build(
            EnforcePlan(listOf(rule(EnforcePlan.REJECT, "inside", packages = packages))),
            ConfigSettings(serviceMode = Key.MODE_PROXY), device = Device(apps),
        )
        assertFalse(config.contains("user_id"))
        assertTrue(config.contains("rules:inside"))
    }

    @Test
    fun aRuleToTheProxyHasItsQuicRefusedAhead() {
        val plan = EnforcePlan(listOf(rule(EnforcePlan.PROXY, "video"), rule(EnforcePlan.DIRECT, "office"), rule(EnforcePlan.REJECT, "ads")))
        val route = build(plan, ConfigSettings(refuseQuicOverStreams = true), proxy = vless()).config().routeRules()
        val video = route.filter { it.sets() == listOf("rules:video") }
        assertEquals(2, video.size)
        assertEquals(listOf("reject", null), video.map { it.text("action") })
        assertEquals(listOf("quic"), video[0].strings("protocol"))
        assertEquals(true, video[0].get("no_drop").asBoolean)
        assertEquals(TAG_PROXY, video[1].text("outbound"))
        // the others take none into the proxy
        assertEquals(1, route.count { it.sets() == listOf("rules:office") })
        assertEquals(1, route.count { it.sets() == listOf("rules:ads") })
        // a profile that carries UDP as datagrams: no refusal
        val plain = build(plan, ConfigSettings(refuseQuicOverStreams = true)).config().routeRules()
        assertEquals(1, plain.count { it.sets() == listOf("rules:video") })
    }

    @Test
    fun dnsAsTheUsersRulesHaveIt() {
        val plan = EnforcePlan(listOf(rule(EnforcePlan.PROXY, "video"), rule(EnforcePlan.DIRECT, "office")))
        // without FakeDNS a set through the proxy asks the remote DNS alone
        val noFake = build(plan, ConfigSettings(enableFakeDns = false)).config().dnsRules().filter { r -> r.sets().any { it.startsWith("rules:") } }
        assertEquals(listOf("dns-remote", "dns-direct"), noFake.map { it.text("server") })
        // DNS routing off: no DNS rule of theirs either, the route rules stay
        val off = build(plan, ConfigSettings(enableDnsRouting = false)).config()
        assertTrue(off.dnsRules().none { r -> r.sets().any { it.startsWith("rules:") } })
        assertEquals(2, off.routeRules().count { r -> r.sets().any { it.startsWith("rules:") } })
    }

    @Test
    fun thePlanOfItsJson() {
        val plan = EnforcePlan.parse(
            """{"v":1,"node":"aaaaaaaabbbbbbbbccccccccdddddddd","manifest":1042,"rules":[
             {"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"none","adaptive":false,"state":"ok","reason":"",
              "do":"reject","tag":"rules:ru-inside-only","path":"/rules/sets/ru-inside-only.srs","kinds":3,
              "packages":["ru.example.bank"]},
             {"set":"ghost","action":"block","state":"not-found"}]}"""
        )!!
        assertEquals(2, plan.rules.size)
        plan.rules[0].let {
            assertEquals(EnforcePlan.REJECT, it.action)
            assertEquals("rules:ru-inside-only", it.tag)
            assertEquals("/rules/sets/ru-inside-only.srs", it.path)
            assertEquals(3, it.kinds)
            assertEquals(listOf("ru.example.bank"), it.packages)
        }
        plan.rules[1].let {
            assertEquals(EnforcePlan.NONE, it.action)
            assertEquals(listOf("", "", "0", "[]"), listOf(it.tag, it.path, it.kinds.toString(), it.packages.toString()))
        }
        assertNull(EnforcePlan.parse(null))
        assertNull(EnforcePlan.parse("  "))
        assertTrue(EnforcePlan.parse("""{"v":1}""")!!.rules.isEmpty())
        // not a plan: not «no rules»
        assertThrows(Exception::class.java) { EnforcePlan.parse("not a plan") }
    }
}
