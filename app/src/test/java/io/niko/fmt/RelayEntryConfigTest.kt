package io.niko.fmt

import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.Key
import io.niko.database.ProxyEntity
import io.niko.database.ProxyGroup
import io.niko.fmt.shadowsocks.ShadowsocksBean
import io.niko.raycontrol.RayAttest
import io.niko.raycontrol.RayAttestKeys
import io.niko.raycontrol.RayNode
import io.niko.raycontrol.RayRelay
import io.niko.raycontrol.RayRelayEntry
import io.niko.raycontrol.RaySpaParams
import io.niko.raycontrol.knockOptions
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** The enforced `relay` rules over a relay's own entry (relay-entry-v1 §14): what the config gives its checked apps. */
class RelayEntryConfigTest {

    private class Ray(private val node: RayNode) : ConfigRay by ConfigRay.None {
        override fun nodes() = listOf(node)
        override fun ownerOf(profileId: Long) = if (profileId == 1L) node to "1" else null
        override fun prepareKnock(node: RayNode, relay: RayRelay?) = node.knockOptions(relay)
    }

    private class Device : ConfigDevice {
        private var next = 20000
        override fun port() = next++
        override fun uid(packageName: String) = mapOf("org.example.bank" to 10150, "org.example.tax" to 10151)[packageName]
        override fun strictPrivateDnsHost(): String? = null
        override fun pluginBundled(id: String) = false
        override fun pluginExternal(id: String) = false
        override fun protectPathReady() = false
        override fun yggdrasilKey() = "a one-time key"
        override fun yggKeyRunning(seed: String) = false
        override fun now() = 1_800_000_000L
        override fun warn(warning: ConfigWarning) {}
    }

    private fun spa(id: String) = RaySpaParams(
        nodeId = id.repeat(16), epochLenS = 600, slotLenS = 30,
        portKey = "00".repeat(32), portBase = 20000, portRange = 1000, lenMin = 96, lenMax = 160,
    )

    // bytes that need the other base64 alphabet: the core takes the standard one
    private val certs = listOf("-_-_", "AAEC")
    private val entry = RayRelayEntry(20443, true, 1042, certs, "niko", "now", "then", 1_800_000_050)
    private val relay = RayRelay("r1", "192.0.2.7", spa("b0"), country = "ru", entry = entry)
    private val attest = RayAttest("on", rkpOnly = false, unattestedDeny = false, until = 0, level = null, rkp = null)
    private val node = RayNode("198.51.100.1", spa("a0"), "device", "", emptyList(), relays = listOf(relay), attest = attest)

    // raycontrol v0.38.0: an entry that takes a device without a proof; the phone has one here
    private val openNode = node.copy(
        relays = listOf(relay.copy(entry = entry.copy(unattestedAllowed = true))),
        attest = attest.copy(until = 1_800_000_100), attestKeys = RayAttestKeys(key = "niko-attest-v1/a0/1"),
    )
    // nothing to prove itself with: never registered, refused by the node, or the registration is over by the node's clock
    private val unproven = listOf(
        openNode.copy(attestKeys = null), openNode.copy(attest = attest), openNode.copy(clockSkew = 100),
    )

    private fun rule(
        fallback: String, relay: String? = "r1", set: String = "ru-inside-only", app: String = "org.example.bank", adaptive: Boolean = false,
        inside: Boolean = true,
    ) = EnforcePlan.Rule(fallback, "rules:$set", "/rules/sets/$set.srs", 3, listOf(app), relay, adaptive, inside)

    private fun build(
        vararg rules: EnforcePlan.Rule, node: RayNode = this.node, settings: ConfigSettings = ConfigSettings(),
        forTest: Boolean = false, forExport: Boolean = false, json: String = "",
    ): ConfigBuildResult {
        val proxy = ProxyEntity(id = 1, groupId = 1, userOrder = 1).putBean(ShadowsocksBean().apply {
            serverAddress = "node.example"
            serverPort = 8388
            method = "2022-blake3-aes-128-gcm"
            password = "fake-pass"
            name = "node"
            initializeDefaultValues()
            customConfigJson = json
        })
        val store = ConfigStore.Of(listOf(proxy), listOf(ProxyGroup(id = 1)), emptyList())
        return buildConfig(
            ConfigInput(proxy, settings, store, Ray(node), Device(), EnforcePlan(rules.toList(), manifest = 7)), forTest, forExport, notes = false,
        )
    }

    private fun ConfigBuildResult.json(): JsonObject = JsonParser.parseString(config).asJsonObject
    private fun JsonObject.outbound(tag: String) =
        getAsJsonArray("outbounds").map { it.asJsonObject }.singleOrNull { it.get("tag").asString == tag }
    private fun JsonObject.enforcedRules(of: String) = getAsJsonObject(of).getAsJsonArray("rules").map { it.asJsonObject }
        .filter { it.has("user_id") || it.has("rule_set") }.map { it.toString() }

    @Test
    fun theAppsGoToTheEntryWhole() {
        val result = build(rule(EnforcePlan.REJECT))
        val config = result.json()
        assertEquals(
            listOf(
                """{"user_id":[10150],"ip_cidr":["224.0.0.0/3","ff00::/8"],"action":"reject"}""",
                """{"user_id":[10150],"network":["tcp","udp"],"outbound":"relay-entry-1-only","niko_app_set":"ru-inside-only"}""",
                """{"user_id":[10150],"action":"reject"}""",
                """{"rule_set":["rules:ru-inside-only"],"action":"reject"}""",
            ).map(::sorted),
            config.enforcedRules("route").map(::sorted),
        )
        // the names of the apps and of the set have addresses, whatever the FakeDNS switch says
        assertEquals(
            listOf(
                """{"user_id":[10150],"server":"dns-fake","inbound":["tun-in"],"strategy":"ipv4_only"}""",
                """{"user_id":[10150],"server":"dns-remote","strategy":"ipv4_only"}""",
                """{"rule_set":["rules:ru-inside-only"],"server":"dns-fake","inbound":["tun-in"],"strategy":"ipv4_only"}""",
                """{"rule_set":["rules:ru-inside-only"],"action":"predefined","rcode":"NOERROR"}""",
            ).map(::sorted),
            config.enforcedRules("dns").map(::sorted),
        )
        assertTrue(config.getAsJsonObject("dns").getAsJsonArray("servers").any { it.asJsonObject.get("tag").asString == "dns-fake" })
        assertEquals(
            sorted("""{"type":"niko-relay","tag":"relay-entry-1-only","outbound":"relay-entry-1"}"""),
            sorted(config.outbound("relay-entry-1-only").toString()),
        )
        val naive = config.outbound("relay-entry-1")!!
        assertEquals("192.0.2.7", naive.get("server").asString)
        assertEquals(20443, naive.get("server_port").asInt)
        assertEquals("now", naive.get("password").asString)
        assertEquals(sorted("""{"enabled":true}"""), sorted(naive.get("tls").toString()))
        assertEquals("""["+/+/","AAEC"]""", naive.get("exact_certificates").toString())
        assertEquals(sorted("""{"node_id":"${"b0".repeat(16)}","lists_version":7,"unattested_deny":true}"""), sorted(naive.get("attest").toString()))
        assertTrue(naive.get("await_dial").asBoolean)
        assertTrue(naive.get("udp_datagram").asBoolean)
        assertFalse(naive.has("udp_over_tcp") || naive.has("icmp"))
        val knock = config.outbound(naive.get("detour").asString)!!
        assertEquals("b0".repeat(16), knock.getAsJsonObject("spa_v2").get("node_id").asString)
        assertEquals("a0".repeat(16), knock.getAsJsonObject("spa_v2").getAsJsonObject("relay").get("exit_node_id").asString)
        // the core may tag these apps alone, and the phone proves to the relay with the node's key
        assertEquals(mapOf("ru-inside-only" to listOf(10150)), result.appSets)
        assertEquals("a0".repeat(16), result.attestTags["relay-entry-1"])
        assertEquals(mapOf("b0".repeat(16) to "a0".repeat(16)), result.attestRelays)
        assertEquals(listOf("relay-entry-1-only"), result.relayTags)
    }

    private val multicast = """{"user_id":[10150],"ip_cidr":["224.0.0.0/3","ff00::/8"],"action":"reject"}"""
    private val set = """"rule_set":["rules:ru-inside-only"]"""
    private val refused = """{$set,"action":"reject"}"""

    /** Without a proof the set leads to the entry, whoever asks, and its apps' TCP; the entry drops their other UDP. */
    @Test
    fun aPhoneWithoutAProof() {
        for (phone in unproven + openNode.copy(attest = null) + openNode.copy(attestOff = true)) {
            val result = build(rule(EnforcePlan.REJECT), node = phone)
            val config = result.json()
            assertEquals(
                listOf(
                    """{$set,"network":["tcp","udp"],"outbound":"relay-entry-1-open-only"}""", multicast,
                    """{"user_id":[10150],"network":["tcp"],"outbound":"relay-entry-1-open-only"}""",
                    """{"user_id":[10150],"action":"reject"}""", refused,
                ).map(::sorted),
                config.enforcedRules("route").map(::sorted),
            )
            assertEquals(null, config.outbound("relay-entry-1"))
            val naive = config.outbound("relay-entry-1-open")!!
            assertFalse(naive.has("attest"))
            assertEquals("relay-entry-1-knock", naive.get("detour").asString)
            assertTrue(result.appSets.isEmpty() && result.attestTags.isEmpty() && result.attestRelays.isEmpty())
            assertEquals(listOf("relay-entry-1-open-only"), result.relayTags)
        }
    }

    /** A proven phone's apps go whole, and the rest of the set in a connection without the proof, over one knock. */
    @Test
    fun theSetBesideTheProof() {
        val result = build(rule(EnforcePlan.REJECT), node = openNode)
        val config = result.json()
        assertEquals(
            listOf(
                multicast,
                """{"user_id":[10150],"network":["tcp","udp"],"outbound":"relay-entry-1-only","niko_app_set":"ru-inside-only"}""",
                """{"user_id":[10150],"action":"reject"}""",
                """{$set,"network":["tcp","udp"],"outbound":"relay-entry-1-open-only"}""", refused,
            ).map(::sorted),
            config.enforcedRules("route").map(::sorted),
        )
        assertFalse(config.outbound("relay-entry-1")!!.getAsJsonObject("attest").has("unattested_deny"))
        assertFalse(config.outbound("relay-entry-1-open")!!.has("attest"))
        assertEquals(1, config.getAsJsonArray("outbounds").count { it.asJsonObject.get("tag").asString == "relay-entry-1-knock" })
        assertEquals(setOf("relay-entry-1"), result.attestTags.keys)
    }

    /** The adaptive mode: what the entry's policy refuses goes to the node, but for what an inside-only set names. */
    @Test
    fun theAdaptiveMode() {
        // an app's own set is as much of the country's as the big one, and a blocked site's is not
        val rules = arrayOf(
            rule(EnforcePlan.REJECT, set = "ru.bank", adaptive = true), rule(EnforcePlan.REJECT, relay = null, set = "ru.tax", app = "org.example.tax"),
            rule(EnforcePlan.PROXY, relay = null, set = "ru-blocked", app = "org.example.video", inside = false),
        )
        val sets = """"rule_set":["rules:ru.bank","rules:ru.tax"]"""
        fun routes(node: RayNode, rules: Array<EnforcePlan.Rule>) = build(*rules, node = node).json().enforcedRules("route").map(::sorted).filter { "10150" in it && "ip_cidr" !in it }
        assertEquals(
            listOf(
                """{"user_id":[10150],$sets,"network":["tcp","udp"],"outbound":"relay-entry-1-open-only"}""",
                """{"user_id":[10150],"network":["tcp"],"outbound":"relay-entry-1-open-adaptive"}""",
                """{"user_id":[10150],"network":["udp"],"outbound":"proxy"}""",
                """{"user_id":[10150],"action":"reject"}""",
            ).map(::sorted),
            routes(openNode.copy(attest = null), rules),
        )
        assertEquals(
            listOf(
                """{"user_id":[10150],$sets,"network":["tcp","udp"],"outbound":"relay-entry-1-only","niko_app_set":"ru.bank"}""",
                """{"user_id":[10150],"network":["tcp","udp"],"outbound":"relay-entry-1-adaptive","niko_app_set":"ru.bank"}""",
                """{"user_id":[10150],"action":"reject"}""",
            ).map(::sorted),
            routes(node, rules),
        )
        // the file of one of them is not here yet: nothing goes elsewhere, as nothing tells what the set names
        val waiting = rules + EnforcePlan.Rule(EnforcePlan.NONE, "rules:ru.post", "", 0, emptyList(), inside = true)
        assertEquals(
            listOf("""{"user_id":[10150],"network":["tcp"],"outbound":"relay-entry-1-open-only"}""", """{"user_id":[10150],"action":"reject"}""").map(::sorted),
            routes(openNode.copy(attest = null), waiting),
        )
        assertEquals(
            listOf(
                """{"user_id":[10150],"network":["tcp","udp"],"outbound":"relay-entry-1-only","niko_app_set":"ru.bank"}""",
                """{"user_id":[10150],"action":"reject"}""",
            ).map(::sorted),
            routes(node, waiting),
        )
        assertEquals(
            sorted("""{"type":"niko-relay","tag":"relay-entry-1-adaptive","outbound":"relay-entry-1","adaptive":"proxy"}"""),
            sorted(build(*rules).json().outbound("relay-entry-1-adaptive").toString()),
        )
        // with the node for its fallback, whatever the entry refuses goes there anyway; the UDP to what a set names is the
        // entry's first
        val fallsBack = arrayOf(rule(EnforcePlan.PROXY, set = "ru.bank", adaptive = true), rules[1])
        assertEquals(null, build(*fallsBack).json().outbound("relay-entry-1-adaptive"))
        assertEquals(
            listOf(
                """{"user_id":[10150],$sets,"network":["tcp","udp"],"outbound":"relay-entry-1-open-or-node"}""",
                """{"user_id":[10150],"network":["tcp"],"outbound":"relay-entry-1-open-or-node"}""",
                """{"user_id":[10150],"network":["udp"],"outbound":"proxy"}""",
                """{"user_id":[10150],"action":"reject"}""",
            ).map(::sorted),
            routes(openNode.copy(attest = null), fallsBack),
        )
    }

    /** The local proxy names no app, and a set needs none. */
    @Test
    fun theSetInProxyMode() {
        val settings = ConfigSettings(serviceMode = Key.MODE_PROXY, resolveDestination = true)
        for (phone in listOf(openNode, openNode.copy(attest = null))) {
            val config = build(rule(EnforcePlan.REJECT), node = phone, settings = settings).json()
            assertEquals(
                listOf("""{$set,"network":["tcp","udp"],"outbound":"relay-entry-1-open-only"}""", refused).map(::sorted),
                config.enforcedRules("route").map(::sorted),
            )
            assertEquals(null, config.outbound("relay-entry-1"))
            assertEquals(
                """[{"inbound":["mixed-in"]},{"rule_set":["rules:ru-inside-only"],"invert":true}]""",
                config.getAsJsonObject("route").getAsJsonArray("rules").map { it.asJsonObject }
                    .single { it.get("action")?.asString == "resolve" }.get("rules").toString(),
            )
        }
    }

    /** An entry without UDP has none in the config: the core refuses the apps' then. */
    @Test
    fun anEntryWithoutUdp() {
        val tcpOnly = node.copy(relays = listOf(relay.copy(entry = entry.copy(udp = false))))
        assertFalse(build(rule(EnforcePlan.REJECT), node = tcpOnly).json().outbound("relay-entry-1")!!.has("udp_datagram"))
    }

    @Test
    fun theFallbackAndASharedEntry() {
        val config = build(rule(EnforcePlan.PROXY), rule(EnforcePlan.REJECT, set = "ru-tax", app = "org.example.tax")).json()
        assertEquals("proxy", config.outbound("relay-entry-1-or-node")!!.get("fallback").asString)
        assertFalse(config.outbound("relay-entry-1-only")!!.has("fallback"))
        val types = config.getAsJsonArray("outbounds").map { it.asJsonObject.get("type").asString }
        assertEquals(1, types.count { it == "naive" })
        assertEquals(2, types.count { it == "niko-relay" })
        // the next password by the node's clock
        assertEquals("then", build(rule(EnforcePlan.PROXY), node = node.copy(clockSkew = 50)).json().outbound("relay-entry-1")!!.get("password").asString)
    }

    /** The user's JSON with outbounds of its own takes the build's list whole: what the rules name comes back. */
    @Test
    fun customOutboundsKeepTheEntry() {
        val rules = arrayOf(rule(EnforcePlan.PROXY))
        val plain = build(*rules).json()
        val ours = listOf("relay-entry-1", "relay-entry-1-knock", "relay-entry-1-or-node")
        val config = build(*rules, json = """{"outbounds":[{"type":"direct","tag":"proxy"},{"type":"block","tag":"relay-entry-1"}]}""").json()
        assertEquals(listOf("proxy") + ours, config.getAsJsonArray("outbounds").map { it.asJsonObject.get("tag").asString })
        for (tag in ours) assertEquals(plain.outbound(tag), config.outbound(tag))
    }

    /** The relay looks its apps' names up: a resolve ahead of the rules is for everything else. */
    @Test
    fun theNamesGoToTheRelay() {
        fun resolve(relay: String?) = build(rule(EnforcePlan.REJECT, relay = relay), settings = ConfigSettings(resolveDestination = true)).json()
            .getAsJsonObject("route").getAsJsonArray("rules").map { it.asJsonObject }.single { it.get("action")?.asString == "resolve" }
        assertEquals("""["tun-in","mixed-in"]""", resolve(null).get("inbound").toString())
        val rule = resolve("r1")
        assertFalse(rule.has("inbound"))
        assertEquals("logical and", rule.get("type").asString + " " + rule.get("mode").asString)
        assertEquals(
            """[{"inbound":["tun-in","mixed-in"]},{"user_id":[10150],"invert":true}]""", rule.get("rules").toString(),
        )
    }

    /** Where the entry cannot be used the config is the fallback's, to the letter. */
    @Test
    fun noEntryIsTheFallback() {
        for (fallback in listOf(EnforcePlan.REJECT, EnforcePlan.PROXY)) {
            val want = build(rule(fallback, relay = null)).config
            for ((what, other) in mapOf(
                "no entry" to node.copy(relays = listOf(relay.copy(entry = null))),
                "another relay" to node.copy(relays = listOf(relay.copy(id = "r2"))),
                "no app-attest" to node.copy(attest = null),
                "app-attest off here" to node.copy(attestOff = true),
                "a relay with the node's id" to node.copy(relays = listOf(relay.copy(spa = spa("a0")))),
                "a relay by name" to node.copy(relays = listOf(relay.copy(host = "relay.example"))),
            )) assertEquals(what, want, build(rule(fallback), node = other).config)
            assertEquals("proxy mode", build(rule(fallback, relay = null), settings = ConfigSettings(serviceMode = Key.MODE_PROXY)).config,
                build(rule(fallback), settings = ConfigSettings(serviceMode = Key.MODE_PROXY)).config)
            assertFalse(build(rule(fallback), forTest = true).config.contains("relay-entry"))
            assertFalse(build(rule(fallback), forExport = true).config.contains("relay-entry"))
        }
    }

    /** Why a rule does not lead to its relay, for the node's page. */
    @Test
    fun theWayOfARelay() {
        val nodes = listOf(node)
        val now = 1_800_000_000L
        assertEquals(RelayWay.ENTRY, node.relayWay("r1", nodes, now))
        assertEquals(RelayWay.NO_ENTRY, node.relayWay("r2", nodes, now))
        assertEquals(RelayWay.NO_ENTRY, node.copy(relays = listOf(relay.copy(entry = null)), attest = null).relayWay("r1", nodes, now))
        assertEquals(RelayWay.NODE_WITHOUT_ATTEST, node.copy(attest = null, attestOff = true).relayWay("r1", nodes, now))
        assertEquals(RelayWay.ATTEST_OFF, node.copy(attestOff = true).relayWay("r1", nodes, now))
        assertEquals(RelayWay.BOTH, openNode.relayWay("r1", nodes, now))
        assertEquals(RelayWay.OPEN, openNode.copy(attestOff = true).relayWay("r1", nodes, now))
        assertEquals(RelayWay.OPEN, openNode.copy(attest = null).relayWay("r1", nodes, now))
        for (phone in unproven) assertEquals(RelayWay.OPEN, phone.relayWay("r1", nodes, now))
        // an entry for proven phones alone: the way there stays, and the phone registers
        assertEquals(RelayWay.ENTRY, node.copy(attestKeys = null).relayWay("r1", nodes, now))
    }

    /** A relay of one node with the id of another imported one would take over that one's proofs. */
    @Test
    fun aRelayIsNoImportedNode() {
        val other = RayNode("198.51.100.2", spa("b0"), "device", "", emptyList())
        assertEquals(relay, node.usableEntry("r1", listOf(node), RelayUse.PROVEN, 1_800_000_000))
        assertEquals(null, node.usableEntry("r1", listOf(node, other), RelayUse.PROVEN, 1_800_000_000))
        val registration = io.niko.raycontrol.RayAttestRegistration
        registration.relays = mapOf("relay" to "exit")
        try {
            assertEquals("exit", registration.keyNode("relay") { false })
            assertEquals("relay", registration.keyNode("relay") { true })
            assertEquals("node", registration.keyNode("node") { false })
        } finally {
            registration.relays = emptyMap()
        }
        assertEquals(
            listOf("[2001:db8::7]", "2001:db8::7", "now", "then", "192.0.2.8"),
            io.niko.raycontrol.RayNodes.relaySecrets(listOf(relay.copy(host = "[2001:db8::7]"), relay.copy(host = "192.0.2.8", entry = null))),
        )
    }

    @Test
    fun thePlanNamesARelayOnlyInForce() {
        fun relay(action: String, state: String) = EnforcePlan.parse(
            """{"rules":[{"action":"$action","relay":"r1","state":"$state","do":"reject","tag":"rules:x","path":"/x","kinds":3,"packages":[]}]}"""
        )!!.rules.single().relay
        assertEquals("r1", relay("relay", "ok"))
        assertEquals(null, relay("relay", "dropped"))
        assertEquals(null, relay("block", "ok"))
        fun adaptive(action: String) = EnforcePlan.parse(
            """{"rules":[{"action":"$action","relay":"r1","adaptive":true,"state":"ok","do":"reject","tag":"rules:x","path":"/x","kinds":3,"packages":[]}]}"""
        )!!.rules.single().adaptive
        assertTrue(adaptive("relay"))
        assertFalse(adaptive("block"))
    }

    private fun sorted(json: String): String {
        val o = JsonParser.parseString(json).asJsonObject
        return o.entrySet().sortedBy { it.key }.joinToString { it.key + "=" + if (it.value.isJsonObject) sorted(it.value.toString()) else it.value.toString() }
    }
}
