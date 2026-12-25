package io.niko.fmt

import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.Key
import io.niko.database.ProxyEntity
import io.niko.database.ProxyGroup
import io.niko.database.RuleEntity
import io.niko.fmt.hysteria.HysteriaBean
import io.niko.fmt.hysteria.buildHysteria1Config
import io.niko.fmt.hysteria.buildSingBoxOutboundHysteriaBean
import io.niko.fmt.naive.parseNaive
import io.niko.fmt.shadowsocks.ShadowsocksBean
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * The build on a [ConfigInput] alone, in the JVM: no database, no settings store, no raycontrol, no phone. What the
 * golden configs of desktop-stage3.md (section 5) take as their input.
 */
class ConfigInputTest {

    /** ports from 20000 on, the clock stopped, the warnings kept */
    private class Device : ConfigDevice {
        private var next = 20000
        val warnings = mutableListOf<ConfigWarning>()
        private var secrets = 0
        override fun port() = next++
        override fun secret() = "start-secret-${++secrets}"
        override fun uid(packageName: String): Int? = null
        override fun strictPrivateDnsHost(): String? = null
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

    private fun ss(id: Long, name: String, group: Long = 1, order: Long = id) =
        ProxyEntity(id = id, groupId = group, userOrder = order).putBean(ShadowsocksBean().apply {
            serverAddress = "198.51.100.$id"
            serverPort = 8388
            method = "2022-blake3-aes-128-gcm"
            password = "fake-pass"
            this.name = name
            initializeDefaultValues()
        })

    private fun build(
        proxy: ProxyEntity,
        settings: ConfigSettings = ConfigSettings(),
        profiles: List<ProxyEntity> = listOf(proxy),
        groups: List<ProxyGroup> = listOf(ProxyGroup(id = 1)),
        rules: List<RuleEntity> = emptyList(),
        device: Device = Device(),
    ): JsonObject {
        val input = ConfigInput(proxy, settings, ConfigStore.Of(profiles, groups, rules), ConfigRay.None, device)
        return JsonParser.parseString(buildConfig(input, notes = false).config).asJsonObject
    }

    private fun JsonObject.tagged(list: String, tag: String) =
        getAsJsonArray(list).map { it.asJsonObject }.firstOrNull { it.get("tag")?.asString == tag }

    @Test
    fun profileAlone() {
        val config = build(ss(1, "a"))
        val proxy = config.tagged("outbounds", TAG_PROXY)!!
        assertEquals("shadowsocks", proxy.get("type").asString)
        assertEquals("198.51.100.1", proxy.get("server").asString)
        assertEquals(TAG_PROXY, config.getAsJsonObject("route").get("final").asString)
        // the VPN mode of the defaults: a TUN, no local proxy without a login set
        val tun = config.tagged("inbounds", "tun-in")!!
        assertEquals(9000, tun.get("mtu").asInt)
        assertNull(config.tagged("inbounds", TAG_MIXED))
        assertNull(config.get("experimental")?.asJsonObject?.get("clash_api"))
    }

    private fun hy2(id: Long) = ProxyEntity(id = id, groupId = 1, userOrder = id).putBean(HysteriaBean().apply {
        protocolVersion = 2
        serverAddress = "198.51.100.$id"
        serverPorts = "443"
        authPayload = "fake-pass"
        uploadMbps = 50
        downloadMbps = 100
        name = "hy2"
        initializeDefaultValues()
    })

    /** The Hysteria2 probes (Hy2Probe): one change over the profile's own, the connection log at debug, none exported. */
    @Test
    fun hy2Probes() {
        val plain = build(hy2(1)).tagged("outbounds", TAG_PROXY)!!
        assertEquals(50, plain.get("up_mbps").asInt)
        assertNull(plain.get("log_connections"))
        assertNull(plain.get("initial_packet_size"))

        fun proxyWith(probe: String, log: Boolean = false) =
            build(hy2(1), ConfigSettings(hy2Probe = probe, hy2LogConnections = log)).tagged("outbounds", TAG_PROXY)!!
        proxyWith(Hy2Probe.BBR).let {
            assertEquals(0, it.get("up_mbps").asInt)
            assertEquals(0, it.get("down_mbps").asInt)
        }
        proxyWith(Hy2Probe.RATE_10).let {
            assertEquals(10, it.get("up_mbps").asInt)
            assertEquals(10, it.get("down_mbps").asInt)
        }
        proxyWith(Hy2Probe.PACKET_1200).let {
            assertEquals(1200, it.get("initial_packet_size").asInt)
            assertTrue(it.get("disable_path_mtu_discovery").asBoolean)
        }
        assertTrue(proxyWith(Hy2Probe.NO_PARROT).get("disable_chrome_parrot").asBoolean)
        proxyWith(Hy2Probe.OFF, log = true).let {
            assertTrue(it.get("log_connections").asBoolean)
            assertTrue(it.get("brutal_debug").asBoolean)
            assertEquals(50, it.get("up_mbps").asInt)
        }
        val logged = build(hy2(1), ConfigSettings(hy2LogConnections = true))
        assertEquals("debug", logged.getAsJsonObject("log").get("level").asString)

        val input = ConfigInput(
            hy2(1), ConfigSettings(hy2Probe = Hy2Probe.RATE_10, hy2LogConnections = true),
            ConfigStore.Of(listOf(hy2(1)), listOf(ProxyGroup(id = 1)), emptyList()), ConfigRay.None, Device(),
        )
        val exported = JsonParser.parseString(buildConfig(input, forExport = true, notes = false).config).asJsonObject
            .tagged("outbounds", TAG_PROXY)!!
        assertEquals(50, exported.get("up_mbps").asInt)
        assertNull(exported.get("log_connections"))
        assertFalse(Hy2Probe.keepsServicePort(Hy2Probe.OFF))
        assertTrue(Hy2Probe.keepsServicePort(Hy2Probe.PORT_443))
    }

    private fun naive(link: String, custom: String = "") = ProxyEntity(id = 1, groupId = 1, userOrder = 1)
        .putBean(parseNaive(link).apply {
            customOutboundJson = custom
            initializeDefaultValues()
        })

    /**
     * naive's QUIC under BBR v1 (NAIVE_QUIC_CONGESTION_CONTROL): its own QUIC and the one of its UDP datagrams, an
     * export's too (sing-box's own field); none over HTTP/2 alone; the profile's own JSON over it.
     */
    @Test
    fun naiveQuicCongestionControl() {
        fun cc(proxy: ProxyEntity, forExport: Boolean = false): String? {
            val store = ConfigStore.Of(listOf(proxy), listOf(ProxyGroup(id = 1)), emptyList())
            val input = ConfigInput(proxy, ConfigSettings(), store, ConfigRay.None, Device())
            return JsonParser.parseString(buildConfig(input, forExport = forExport, notes = false).config).asJsonObject
                .tagged("outbounds", TAG_PROXY)!!.get("quic_congestion_control")?.asString
        }
        val quic = "naive+quic://u:p@203.0.113.7:443?sni=naive.example#n"
        assertEquals("bbr", NAIVE_QUIC_CONGESTION_CONTROL)
        assertEquals("bbr", cc(naive(quic)))
        assertEquals("bbr", cc(naive(quic), forExport = true))
        assertNull(cc(naive("naive+https://u:p@203.0.113.7:443?sni=naive.example#n")))
        // UDP as HTTP/3 datagrams: a second engine over QUIC, which takes the outbound's congestion control
        val datagrams = naive("naive+https://u:p@203.0.113.7:443?sni=naive.example&uot=2&udp=1#n")
        assertEquals("bbr", cc(datagrams))
        // an export carries no datagrams, so no QUIC
        assertNull(cc(datagrams, forExport = true))
        // the profile's own JSON decides, even to Chromium's default
        assertEquals("cubic", cc(naive(quic, """{"quic_congestion_control": "cubic"}""")))
        assertEquals("bbr2", cc(naive(quic, """{"quic_congestion_control": "bbr2"}""")))
        assertEquals("", cc(naive(quic, """{"quic_congestion_control": ""}""")))
        assertEquals("bbr", cc(naive(quic, """{"insecure_concurrency": 3}""")))
    }

    @Test
    fun sameInputSameConfig() {
        val proxy = ss(1, "a")
        assertEquals(build(proxy), build(proxy))
    }

    @Test
    fun settingsAreTheInput() {
        val settings = ConfigSettings(
            serviceMode = Key.MODE_PROXY,
            mixedPort = 3080,
            mixedUsername = "me",
            remoteDns = "tls://1.1.1.1",
            secrets = ConfigSecrets(localProxyPassword = "app-pass", mixedPassword = "my-pass"),
        )
        val config = build(ss(1, "a"), settings)
        assertNull(config.tagged("inbounds", "tun-in"))
        val mixed = config.tagged("inbounds", TAG_MIXED)!!
        assertEquals(3080, mixed.get("listen_port").asInt)
        val users = mixed.getAsJsonArray("users").map { it.asJsonObject.get("username").asString }
        assertEquals(listOf(LOCAL_PROXY_USER, "me"), users)
        val remote = config.getAsJsonObject("dns").tagged("servers", "dns-remote")!!
        assertEquals("tls", remote.get("type").asString)
        assertEquals("1.1.1.1", remote.get("server").asString)
    }

    private fun hy1(id: Long, protocol: Int) = ProxyEntity(id = id, groupId = 1, userOrder = id).putBean(HysteriaBean().apply {
        protocolVersion = 1
        this.protocol = protocol
        serverAddress = "198.51.100.$id"
        serverPorts = "443"
        authPayloadType = HysteriaBean.TYPE_STRING
        authPayload = "fake-pass"
        name = "hy1"
        initializeDefaultValues()
    })

    /** The windows of Hysteria 1 by the names the core does not take one for the other (outbound_test.go has the same). */
    @Test
    fun hysteriaWindows() {
        val bean = hy1(1, HysteriaBean.PROTOCOL_UDP).hysteriaBean!!.apply {
            streamReceiveWindow = 1048576
            connectionReceiveWindow = 4194304
        }
        val out = buildSingBoxOutboundHysteriaBean(bean).asMap()
        assertEquals(1048576L, (out["stream_receive_window"] as Number).toLong())
        assertEquals(4194304L, (out["connection_receive_window"] as Number).toLong())
        assertTrue(out.keys.none { it.startsWith("recv_window") })
    }

    /**
     * Hysteria 1 over faketcp or wechat-video runs in its plugin, a SOCKS on 127.0.0.1 the core dials. The port asks
     * for a login of this start: the same one in the core's outbound and in the plugin's config, another one each
     * start, a placeholder in an export.
     */
    @Test
    fun hysteriaPluginPortAsksForALogin() {
        val device = Device()
        for (protocol in listOf(HysteriaBean.PROTOCOL_FAKETCP, HysteriaBean.PROTOCOL_WECHAT_VIDEO)) {
            val proxy = hy1(1, protocol)
            assertTrue(proxy.needExternal())
            val input = ConfigInput(proxy, ConfigSettings(), ConfigStore.Of(listOf(proxy), listOf(ProxyGroup(id = 1)), emptyList()), ConfigRay.None, device)
            val first = buildConfig(input, notes = false)
            val (port, entity) = first.externalIndex.single().chain.entries.single()
            assertEquals(proxy.id, entity.id)
            val password = first.pluginPasswords.getValue(port)
            assertTrue(password.startsWith("start-secret-"))

            val outbound = JsonParser.parseString(first.config).asJsonObject.tagged("outbounds", TAG_PROXY)!!
            assertEquals("socks", outbound.get("type").asString)
            assertEquals("127.0.0.1", outbound.get("server").asString)
            assertEquals(port, outbound.get("server_port").asInt)
            assertEquals(PLUGIN_SOCKS_USER, outbound.get("username").asString)
            assertEquals(password, outbound.get("password").asString)

            val bean = proxy.requireBean() as HysteriaBean
            val socks = org.json.JSONObject(bean.buildHysteria1Config(port, password, null)).getJSONObject("socks5")
            assertEquals("127.0.0.1:$port", socks.getString("listen"))
            assertEquals(PLUGIN_SOCKS_USER, socks.getString("user"))
            assertEquals(password, socks.getString("password"))
            // the node's own password is not the port's
            assertFalse(password == bean.authPayload)

            // another start, another login
            val second = buildConfig(input, notes = false)
            assertFalse(second.pluginPasswords.values.single() == password)

            // an export names no secret, in the core's config and in the plugin's alike
            val exported = buildConfig(input, forExport = true)
            val exportedPort = exported.externalIndex.single().chain.keys.single()
            assertEquals(EXPORT_SECRET_PLACEHOLDER, exported.pluginPasswords.getValue(exportedPort))
            assertEquals(
                EXPORT_SECRET_PLACEHOLDER,
                JsonParser.parseString(exported.config).asJsonObject.tagged("outbounds", TAG_PROXY)!!.get("password").asString,
            )
        }
        // Hysteria 1 over UDP is the core's own: no plugin, no port
        val udp = hy1(2, HysteriaBean.PROTOCOL_UDP)
        assertFalse(udp.needExternal())
        val built = buildConfig(
            ConfigInput(udp, ConfigSettings(), ConfigStore.Of(listOf(udp), listOf(ProxyGroup(id = 1)), emptyList()), ConfigRay.None, device),
            notes = false,
        )
        assertTrue(built.pluginPasswords.isEmpty())
        // a config without a password (none given) leaves the port as it was
        val bean = hy1(3, HysteriaBean.PROTOCOL_FAKETCP).requireBean() as HysteriaBean
        assertFalse(org.json.JSONObject(bean.buildHysteria1Config(20000, null, null)).getJSONObject("socks5").has("user"))
    }

    /** «Доступ из локальной сети»: the port open to the LAN always asks for a login, on 127.0.0.1 alone as before. */
    @Test
    fun lanAccessAlwaysAsksForALogin() {
        fun users(settings: ConfigSettings) = localProxyUsers(settings.isVPN, settings)?.map { it.username }
        val app = ConfigSecrets(localProxyPassword = "app-pass")
        val own = ConfigSecrets(localProxyPassword = "app-pass", mixedPassword = "my-pass")
        // on 127.0.0.1 alone: no login in proxy mode, or in VPN mode with «Без пароля в VPN»
        assertNull(users(ConfigSettings(serviceMode = Key.MODE_PROXY, secrets = app)))
        assertNull(users(ConfigSettings(localProxyNoAuthInVpn = true, secrets = app)))
        // open to the LAN with no password set: the app's own login alone, which no other device knows
        assertEquals(listOf(LOCAL_PROXY_USER), users(ConfigSettings(serviceMode = Key.MODE_PROXY, allowAccess = true, secrets = app)))
        assertEquals(listOf(LOCAL_PROXY_USER), users(ConfigSettings(allowAccess = true, localProxyNoAuthInVpn = true, secrets = app)))
        // with the user's password: both
        assertEquals(listOf(LOCAL_PROXY_USER, "user"), users(ConfigSettings(serviceMode = Key.MODE_PROXY, allowAccess = true, secrets = own)))
        assertEquals(listOf(LOCAL_PROXY_USER, "user"), users(ConfigSettings(allowAccess = true, secrets = own)))

        val mixed = build(ss(1, "a"), ConfigSettings(serviceMode = Key.MODE_PROXY, allowAccess = true, secrets = app)).tagged("inbounds", TAG_MIXED)!!
        assertEquals("0.0.0.0", mixed.get("listen").asString)
        assertEquals(listOf(LOCAL_PROXY_USER), mixed.getAsJsonArray("users").map { it.asJsonObject.get("username").asString })
    }

    /**
     * «Доступ из локальной сети»: what another device sends to this device itself through the local proxy is refused
     * above every rule, and again wherever a name gets its addresses: after the resolve, and before each rule that
     * sends directly (the LAN bypass and the user's), which resolves what it matches first. Without the access, or
     * without the port, there are no such rules.
     */
    @Test
    fun lanAccessKeepsOffThisDevice() {
        fun rules(settings: ConfigSettings, rules: List<RuleEntity> = emptyList()) =
            build(ss(1, "a"), settings, rules = rules).getAsJsonObject("route").getAsJsonArray("rules").map { it.asJsonObject }
        fun JsonObject.isLogical() = get("type")?.asString == "logical"
        val guard = com.google.gson.Gson().toJsonTree(lanLoopbackGuard())
        val direct = listOf(RuleEntity(id = 1, name = "ru", enabled = true, domains = "domain:example.ru", outbound = -1L))
        val lan = ConfigSettings(
            serviceMode = Key.MODE_PROXY, allowAccess = true, resolveDestination = true, bypassLanInCore = true,
        )
        val routed = rules(lan, direct)
        assertEquals(guard, routed[0])
        val resolve = routed.indexOfFirst { it.get("action")?.asString == "resolve" && !it.isLogical() }
        assertEquals(guard, routed[resolve + 1])
        val sent = routed.withIndex().filter { it.value.get("outbound")?.asString == TAG_BYPASS }
        assertEquals(2, sent.size)
        assertTrue(sent.any { it.value.get("ip_is_private")?.asBoolean == true })
        assertTrue(sent.any { it.value.has("domain_suffix") })
        for ((at, rule) in sent) {
            val match = rule.deepCopy().apply { remove("outbound") }
            val (resolved, refused, connected) = routed.subList(at - 3, at)
            assertEquals("resolve", resolved.get("action").asString)
            // as a direct connection resolves the name
            assertEquals("dns-direct", resolved.get("server").asString)
            assertEquals(guard, refused)
            assertEquals("route-options", connected.get("action").asString)
            assertTrue(connected.get("udp_connect").asBoolean)
            for (above in listOf(resolved, connected)) {
                assertEquals("and", above.get("mode").asString)
                val (what, through, from) = above.getAsJsonArray("rules").map { it.asJsonObject }
                assertEquals(match, what)
                assertEquals(listOf(TAG_MIXED), through.getAsJsonArray("inbound").map { it.asString })
                // what comes from this device itself passes
                assertEquals(listOf("127.0.0.0/8", "::1/128"), from.getAsJsonArray("source_ip_cidr").map { it.asString })
                assertTrue(from.get("invert").asBoolean)
            }
        }

        assertTrue(rules(lan.copy(allowAccess = false), direct).none { it.isLogical() })
        // VPN mode: with the port (a password set), and without it
        val own = ConfigSecrets(mixedPassword = "my-pass")
        assertEquals(guard, rules(ConfigSettings(allowAccess = true, secrets = own))[0])
        assertTrue(rules(ConfigSettings(allowAccess = true)).none { it.isLogical() })
    }

    @Test
    fun groupFromTheStore() {
        val a = ss(1, "a")
        val b = ss(2, "b")
        val config = build(a, profiles = listOf(b, a), groups = listOf(ProxyGroup(id = 1, isSelector = true)))
        val selector = config.tagged("outbounds", TAG_PROXY)!!
        assertEquals("selector", selector.get("type").asString)
        assertEquals(listOf("a", "b"), selector.getAsJsonArray("outbounds").map { it.asString })
        assertEquals("a", selector.get("default").asString)
    }

    @Test
    fun rulesFromTheStoreWarn() {
        val device = Device()
        val rules = listOf(
            RuleEntity(id = 1, name = "apps", enabled = true, packages = setOf("org.example"), outbound = -1L),
            RuleEntity(id = 2, name = "gone", enabled = true, domains = "example.com", outbound = 99L, userOrder = 1),
            RuleEntity(id = 3, name = "off", enabled = false, domains = "example.org", outbound = -1L),
        )
        val config = build(ss(1, "a"), ConfigSettings(serviceMode = Key.MODE_PROXY), rules = rules, device = device)
        assertEquals(
            listOf(ConfigWarning.RuleNeedsVpn("apps"), ConfigWarning.NoSuchOutbound("gone")),
            device.warnings,
        )
        val routed = config.getAsJsonObject("route").getAsJsonArray("rules").map { it.toString() }
        assertFalse(routed.any { "example.org" in it })
    }

    /**
     * With «Local network directly» the VPN's routes leave the LAN out, and an app's connection to a LAN address goes
     * around the VPN: the app's rule-set downloads, which come in by rule-sets-in (Libcore.throughCore), go to a LAN
     * address directly, above the user's rules (the final, the proxy, can not reach it). Not in proxy mode (the app's
     * request went through the local proxy, by the rules, before), not without the setting, not in an export.
     */
    @Test
    fun ruleSetDownloadsToTheLanDirectlyWithBypassLan() {
        fun lanRules(settings: ConfigSettings, forExport: Boolean = false): List<JsonObject> {
            val proxy = ss(1, "a")
            val rules = listOf(RuleEntity(id = 1, name = "lan", enabled = true, ip = "192.168.1.0/24", outbound = 0L))
            val input = ConfigInput(proxy, settings, ConfigStore.Of(listOf(proxy), listOf(ProxyGroup(id = 1)), rules),
                ConfigRay.None, Device())
            val routed = JsonParser.parseString(buildConfig(input, forExport = forExport, notes = false).config)
                .asJsonObject.getAsJsonObject("route").getAsJsonArray("rules").map { it.asJsonObject }
            val users = routed.indexOfFirst { it.get("ip_cidr")?.toString()?.contains("192.168.1.0/24") == true }
            return routed.filterIndexed { at, rule ->
                (rule.getAsJsonArray("inbound")?.any { it.asString == TAG_RULE_SETS_IN } == true).also {
                    if (it) assertTrue("above the user's rule", at < users)
                }
            }
        }
        val rule = lanRules(ConfigSettings(bypassLan = true)).single()
        assertEquals(true, rule.get("ip_is_private").asBoolean)
        assertEquals(TAG_BYPASS, rule.get("outbound").asString)
        assertTrue(lanRules(ConfigSettings(bypassLan = true, serviceMode = Key.MODE_PROXY)).isEmpty())
        assertTrue(lanRules(ConfigSettings()).isEmpty())
        assertTrue(lanRules(ConfigSettings(bypassLan = true), forExport = true).isEmpty())
    }

    @Test
    fun secretsStayOutOfLogs() {
        val settings = ConfigSettings(secrets = ConfigSecrets(clashApi = "s1", localProxyPassword = "s2", yggdrasilKey = "s3"))
        assertTrue(listOf("s1", "s2", "s3").none { it in settings.toString() })
    }
}
