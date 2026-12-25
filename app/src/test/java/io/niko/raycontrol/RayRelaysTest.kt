package io.niko.raycontrol

import io.niko.fmt.RelayWay
import com.google.gson.JsonParser
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class RayRelaysTest {

    private val relaySpa = RaySpaParams(
        nodeId = "b0b1b2b3b4b5b6b7b8b9babbbcbdbebf", epochLenS = 600, slotLenS = 30,
        portKey = "00".repeat(32), portBase = 20000, portRange = 1000, lenMin = 96, lenMax = 160,
    )
    private val relay = RayRelay("r1", "198.51.100.20", relaySpa)

    @Test
    fun viaLinkSwapsTheHost() {
        // REALITY: the relay's host, the node's names, keys and port
        assertEquals(
            "vless://uuid@198.51.100.20:443?security=reality&sni=github.com&pbk=key#r",
            RayRelays.viaLink("vless://uuid@203.0.113.2:443?security=reality&sni=github.com&pbk=key#r", relay)
        )
        // Hysteria2: UDP 443 at the relay, no hopping
        assertEquals(
            "hysteria2://pw@198.51.100.20:443?obfs=salamander#h",
            RayRelays.viaLink("hysteria2://pw@203.0.113.2:8443?obfs=salamander&mport=20000-30000#h", relay)
        )
        assertNull(RayRelays.viaLink("not a link", relay))
    }

    @Test
    fun keys() {
        val key = RayRelays.viaKey("3#2", "r1")
        assertEquals("3#2#via-r1", key)
        // the service id stays in front: hints, probes and rates take the row as their service's
        assertEquals("3", key.substringBefore('#'))
        assertEquals("r1", RayRelays.relayOfKey(key))
        assertNull(RayRelays.relayOfKey("3#2"))
    }

    @Test
    fun relaysAndVia() {
        val payload = JsonParser.parseString(
            """{"relays":[{"id":"r1","host":"198.51.100.20","spa":${relaySpa.toJson()}},{"id":"","host":"x","spa":{}}],
               "profiles":[{"svc":3,"name":"reality","link":"vless://a@b:443","via":["r1","r1",""]}]}"""
        ).asJsonObject
        assertEquals(listOf(relay), RayRelay.listFromJson(payload.getAsJsonArray("relays")))
        assertEquals(listOf("r1"), RaySubscription.viaOf(payload.getAsJsonArray("profiles")[0].asJsonObject))
    }

    @Test
    fun viaLinksOf() {
        val o = JsonParser.parseString("""{"via_links":{"r1":"vless://a@b:443","r2":"","r3":5,"r4":{}}}""").asJsonObject
        assertEquals(mapOf("r1" to "vless://a@b:443"), RaySubscription.viaLinksOf(o))
        assertEquals(emptyMap<String, String>(), RaySubscription.viaLinksOf(null))
    }
}

/** relays[].local (relay-entry-v1 §13) */
class RayRelayEntryTest {

    /** a throwaway self-signed certificate, base64url DER, made for the test */
    private fun certificate(name: String): String {
        val dir = java.nio.file.Files.createTempDirectory("relay-entry").toFile()
        try {
            val store = java.io.File(dir, "store")
            val out = java.io.File(dir, "der")
            val access = listOf("-keystore", store.path, "-storepass", "throwaway", "-alias", name)
            val keytool = java.io.File(System.getProperty("java.home"), "bin/keytool").path
            fun run(vararg args: String) = assertEquals(
                0, ProcessBuilder(listOf(keytool) + args + access).redirectErrorStream(true)
                    .redirectOutput(java.io.File(dir, "log")).start().waitFor()
            )
            run("-genkeypair", "-keyalg", "EC", "-groupname", "secp256r1", "-dname", "CN=$name")
            run("-exportcert", "-file", out.path)
            return java.util.Base64.getUrlEncoder().withoutPadding().encodeToString(out.readBytes())
        } finally {
            dir.deleteRecursively()
        }
    }

    private fun entry(change: com.google.gson.JsonObject.() -> Unit = {}) = RayRelayEntry.fromJson(json(change))

    private val certs = listOf(certificate("current"), certificate("spare"))

    private fun json(change: com.google.gson.JsonObject.() -> Unit = {}) = JsonParser.parseString(
        """{"v":1,"svc":65534,"port":20443,"udp":true,"country":"ru","lists":1042,"certs":["${certs[0]}","${certs[1]}"],
            "user":"niko","password":"now","next":{"password":"then","from":1767268800}}"""
    ).asJsonObject.apply(change)

    private val spa = RaySpaParams(
        nodeId = "b0b1b2b3b4b5b6b7b8b9babbbcbdbebf", epochLenS = 600, slotLenS = 30,
        portKey = "00".repeat(32), portBase = 20000, portRange = 1000, lenMin = 96, lenMax = 160,
    )

    /** A running core is built anew for another password or certificate, not for new lists or the certificates' order. */
    @Test
    fun marksWhatAConfigTakes() {
        val entry = entry()!!
        val relay = RayRelay("r1", "192.0.2.7", spa, entry = entry)
        val mark = entry.mark(relay, 1767268799)
        assertEquals(64, mark.length)
        assertEquals(mark, entry.copy(lists = 2000, certs = certs.reversed()).mark(relay, 0))
        val others = listOf(
            entry.mark(relay, 1767268800), entry.mark(relay.copy(host = "192.0.2.8"), 0), entry.copy(port = 443).mark(relay, 0),
            entry.copy(certs = certs.take(1)).mark(relay, 0), entry.copy(unattestedAllowed = true).mark(relay, 0),
            entry.copy(udp = !entry.udp).mark(relay, 0), entry.mark(relay.copy(spa = spa.copy(portBase = 30000)), 0),
        )
        assertEquals(8, (others + mark).toSet().size)

        fun plan(vararg apps: String) = io.niko.fmt.EnforcePlan(listOf(io.niko.fmt.EnforcePlan.Rule("reject", "rules:x", "/x", 3, apps.toList(), "r1")))
        val plan = plan("org.example.bank")
        val none = RayRules.held(plan)
        assertEquals(none, RayRules.held(plan) { null })
        assertEquals(none + "\t" + mark, RayRules.held(plan) { rule -> mark.takeIf { rule.relay == "r1" } })

        fun node(entry: RayRelayEntry) = RayNode("198.51.100.1", spa.copy(nodeId = "a0".repeat(16)), "device", "", emptyList(),
            relays = listOf(relay.copy(entry = entry)), attest = RayAttest("on", false, false, 0, null, null))
        val rule = plan.rules.single()
        val open = entry.copy(unattestedAllowed = true)
        assertEquals(null, RayRules.entryMark(node(entry), plan().rules.single(), RelayWay.ENTRY))
        // with none of the set's apps on the phone nothing goes by its proof; without one the set alone goes
        val marks = listOf(
            RayRules.entryMark(node(entry), rule, RelayWay.ENTRY), RayRules.entryMark(node(open), rule, RelayWay.BOTH),
            RayRules.entryMark(node(open), rule, RelayWay.OPEN), RayRules.entryMark(node(open), plan().rules.single(), RelayWay.OPEN),
            RayRules.entryMark(node(open), io.niko.fmt.EnforcePlan.Rule("reject", "rules:x", "/x", 3, emptyList(), "r1", adaptive = true), RelayWay.OPEN),
        )
        assertEquals(marks[2], marks[3])
        assertEquals(4, marks.filterNotNull().toSet().size)
        assertEquals(null, RayRules.entryMark(node(entry), rule, RelayWay.PROXY_MODE))
    }

    /** The subscription is fetched anew at the entry's next password, as at a profile's. */
    @Test
    fun theNextPasswordIsAFetch() {
        fun payload(from: Long) = com.google.gson.JsonObject().apply {
            addProperty("issued", 1000)
            addProperty("expires", 1000 + 4 * 72_000)
            add("relays", com.google.gson.JsonArray().apply {
                add(RayRelay("r1", "192.0.2.7", spa, entry = entry()!!.copy(nextFrom = from)).toJson())
            })
        }
        assertEquals(50_000, RaySubscription.nextRefresh(payload(50_000), 1000))
        assertEquals(1000 + 3 * 72_000L, RaySubscription.nextRefresh(payload(900), 1000))
    }

    @Test
    fun readsTheEntry() {
        val entry = entry()!!
        assertEquals(RayRelayEntry(20443, true, 1042, certs, "niko", "now", "then", 1767268800, false, 65534), entry)
        assertEquals("now", entry.passwordAt(1767268799))
        assertEquals("then", entry.passwordAt(1767268800))
        assertEquals("now", entry { remove("next") }!!.passwordAt(Long.MAX_VALUE))
    }

    @Test
    fun unattested() {
        // only a relay that says allow takes a device that is not proven
        assertEquals(false, entry()!!.unattestedAllowed)
        assertEquals(false, entry { addProperty("unattested", "deny") }!!.unattestedAllowed)
        assertEquals(false, entry { addProperty("unattested", "maybe") }!!.unattestedAllowed)
        assertEquals(true, entry { addProperty("unattested", "allow") }!!.unattestedAllowed)
    }

    @Test
    fun refusesWhatItCannotUse() {
        assertNull(entry { addProperty("v", 2) })
        assertNull(entry { remove("v") })
        assertNull(entry { addProperty("port", 0) })
        assertNull(entry { addProperty("port", 65536) })
        assertNull(entry { addProperty("user", "") })
        assertNull(entry { remove("password") })
        assertNull(entry { getAsJsonObject("next").addProperty("password", "") })
        assertNull(entry { remove("certs") })
        assertNull(entry { add("certs", com.google.gson.JsonArray()) })
        // one that does not read spoils the set: the proof is bound to all of them
        assertNull(entry { getAsJsonArray("certs").add("AAAA") })
        assertNull(entry { getAsJsonArray("certs").add("not base64!") })
        assertNull(entry { repeat(7) { getAsJsonArray("certs").add(certs[0]) } })
    }

    @Test
    fun relayKeepsItAndItsCountry() {
        val payload = com.google.gson.JsonObject().apply {
            addProperty("id", "r1")
            addProperty("host", "198.51.100.20")
            add("spa", spa.toJson())
            add("local", json())
        }
        val relay = RayRelay.fromJson(payload)!!
        assertEquals("ru", relay.country)
        assertEquals(entry(), relay.entry)
        // the node's record, written and read again
        assertEquals(relay, RayRelay.fromJson(JsonParser.parseString(relay.toJson().toString()).asJsonObject))
        // an entry of a later version is none, and the rules still learn the country
        payload.getAsJsonObject("local").addProperty("v", 2)
        val later = RayRelay.fromJson(payload)!!
        assertNull(later.entry)
        assertEquals("ru", later.country)
        assertEquals(later, RayRelay.fromJson(later.toJson()))
    }

    @Test
    fun saysNoPassword() {
        val said = RayRelay("r1", "198.51.100.20", spa, country = "ru", entry = entry()).toString()
        assertEquals(false, "now" in said || "then" in said)
    }
}

class RayRelayProbeTest {

    @Test
    fun probeOfARelay() {
        val spa = RaySpaParams("b0".repeat(16), 600, 30, "00".repeat(32), 20000, 1000, 96, 160)
        val o = JsonParser.parseString(
            """{"id":"r1","host":"198.51.100.20","spa":${spa.toJson()},
               "probe":{"v":1,"port":8443,"pin":"pin","udp":true,"report":true,"svc":12},"future":1}"""
        ).asJsonObject
        val relay = RayRelay.fromJson(o)!!
        assertEquals(RayRelayProbe(1, 8443, "pin", udp = true, report = true, svc = 12), relay.probe)
        assertEquals(relay, RayRelay.fromJson(relay.toJson()))
        // another version or no pin: no probe, the relay still forwards
        o.getAsJsonObject("probe").addProperty("v", 2)
        assertNull(RayRelay.fromJson(o)!!.probe)
    }

    @Test
    fun orderForTheNetwork() {
        val keys = listOf("3", "3#via-r1", "4", "4#via-r1")
        assertEquals(listOf("3", "4", "3#via-r1", "4#via-r1"), RayRelays.order(keys, viaFirst = false))
        assertEquals(listOf("3#via-r1", "4#via-r1", "3", "4"), RayRelays.order(keys, viaFirst = true))
    }

    @Test
    fun viaRelayHint() {
        val h = RayHints.fromJson(JsonParser.parseString("""{"order":[3],"via_relay":true,"devices":5,"days":2}""").asJsonObject, 1)!!
        assertEquals(true, h.viaRelay)
        assertEquals(true, RayHints.fromJson(h.toJson(), 1)!!.viaRelay)
    }
}
