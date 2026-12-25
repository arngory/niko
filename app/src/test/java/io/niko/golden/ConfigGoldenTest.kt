package io.niko.golden

import com.google.gson.JsonElement
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.RuleSetFiles
import io.niko.database.ProxyEntity
import io.niko.database.ProxyGroup
import io.niko.database.RuleEntity
import io.niko.fmt.ConfigBuildResult
import io.niko.fmt.ConfigDevice
import io.niko.fmt.ConfigInput
import io.niko.fmt.ConfigRay
import io.niko.fmt.ConfigSettings
import io.niko.fmt.ConfigStore
import io.niko.fmt.ConfigWarning
import io.niko.fmt.DnsTunnel
import io.niko.fmt.EnforcePlan
import io.niko.fmt.buildConfig
import io.niko.fmt.internal.ChainBean
import io.niko.ktx.applyDefaultValues
import io.niko.proxy.shadowtls.ShadowTLSBean
import io.niko.raycontrol.BrutalRates
import io.niko.raycontrol.RayLan
import io.niko.raycontrol.RayLanNet
import io.niko.raycontrol.RayNaiveWindow
import io.niko.raycontrol.RayNode
import io.niko.raycontrol.RayNodes
import io.niko.raycontrol.RayRelay
import io.niko.raycontrol.RayRelays
import io.niko.raycontrol.knockOptions
import io.niko.utils.JavaUtil
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.nio.file.Files

/**
 * The golden configs (shared/golden/config/<case>, docs/design/desktop-stage3.md §5): `input.json` is a ConfigInput
 * written by hand, `android.json` the config the app builds of it (buildConfig), `warnings.json` what the build told
 * the user, `error.txt` the build's exception where it throws, `slipstream.json` the slipstream clients it gives to
 * run beside the config (ConfigBuildResult.slipstream: each one's `args`, the names of its environment variables as
 * `env`, never their values, and its `local_port`). libcore/nikoconf builds the same from the same input.
 * Written and checked as LinksGoldenTest does, NIKO_GOLDEN_UPDATE=1 included; a case without its outputs gets them.
 *
 * input.json:
 * - `profile`: the id of the profile built;
 * - `profiles`: `{id, group, order, link}` with `link` a golden link's name (shared/golden/links/<link>.txt, parsed
 *   as LinksGoldenTest does), and `patch`, fields set on the bean after (the app's names, as the bean's JSON); or
 *   `{id, group, order, type, bean}` for the types no link makes: `chain` and `shadowtls`, `bean` its fields;
 * - `groups`: `{id, order, name, type, isSelector, autoSelect, frontProxy, landingProxy}` (ProxyGroup's names);
 * - `rules`: RuleEntity's fields;
 * - `settings`: ConfigSettings' fields over its defaults, `secrets` among them;
 * - `apps`: package name → uid (ConfigDevice.uid); `private_dns`: the strict Private DNS host;
 * - `for_test`, `for_export`: buildConfig's flags;
 * - `platform`: `windows` or `linux` for a computer's case, which this test skips: its config is libcore/nikoconf's
 *   alone (`linux.json`, `windows.json`; Go writes a `windows.json` of some of the app's cases too);
 * - `phone_only`: true for a case nikoconf does not build: it has no relay's entry (relay-entry-v1), which takes only
 *   a proven phone. libcore still reads its config (config_check_attest_test.go);
 * - `rule_sets`: the rule-sets downloaded (RuleSetFiles), item → what CheckRuleSet found in it (RuleSetFiles.HAS_DOMAIN,
 *   HAS_IP, NOT_FOR_DNS): each a file in the test's directory with its `.kinds` beside it, none for a case without; the
 *   config's paths name that directory as [RULE_SETS];
 * - `enforce`: the plan of the rules a subscription enforces, as libcore/nikorules gives it (EnforcePlan; its files
 *   are named as they are, under /golden/rules, and none is read); none for a case without;
 * - `nodes`: raycontrol nodes as RayNode.toJson writes them (`device_key_wrapped` any text: no key is read), their
 *   rows by `profile_ids`; the build sees them as the app's ConfigRay.App with no data of the network ([StaticRay]);
 * - `resolvers`: a computer's own DNS servers (nikoconf's Input.Resolvers), for its DNS tunnels whose resolvers are
 *   "auto"; a computer's case only.
 *
 * The rest of ConfigDevice is fixed: ports from 20000 on, the clock at 1800000000, no plugin, libcore's protect server
 * not up, the one-time mesh key "golden-one-time-key". Without nodes, ConfigRay.None. dnsauth's key for a slipstream
 * client is a fixed text, not a key: it goes into the client's environment, of which the fixtures keep the names.
 */
class ConfigGoldenTest {

    private val links: File = GoldenLinks.dir("links")
    private val dir: File = File(links.parentFile, "config")
    private val update = System.getenv("NIKO_GOLDEN_UPDATE") == "1"
    private val gson = JavaUtil.gson

    private companion object {
        /** where the fixtures' rule-sets are (libcore/nikoconf.GoldenRuleSetDir) */
        const val RULE_SETS = "/golden/rule-sets"
    }

    /**
     * the case's downloaded rule-sets, the only files in [dir]: each a binary one's head, its kinds after it, as this
     * version's check keeps them (RuleSetFiles.DNS_CHECKED: the fixture says all there is to say)
     */
    private fun downloadRuleSets(input: JsonObject, dir: File) {
        dir.listFiles()?.forEach { it.delete() }
        for ((item, kinds) in input.getAsJsonObject("rule_sets")?.entrySet().orEmpty()) {
            val file = RuleSetFiles.file(item)
            file.writeBytes(byteArrayOf('S'.code.toByte(), 'R'.code.toByte(), 'S'.code.toByte(), 1))
            File(dir, file.name + ".kinds").apply {
                writeText((kinds.asInt or RuleSetFiles.DNS_CHECKED).toString())
                setLastModified(file.lastModified())
            }
        }
    }

    /**
     * The nodes of a case as ConfigRay.App gives them on a network it has no data of: the knock without the key set
     * (the core is not in the test), no Brutal rates, naive's default window of a network that is not mobile, no public mesh peers, no direct link of a LAN, a DNS tunnel as its
     * profile has it; the names a node serves of its rows in the case and its links (RayNodes.names, the past names
     * aside). libcore/nikoconf's ray.go is this, the static part of a node.
     */
    private class StaticRay(
        private val nodes: List<RayNode>, private val store: ConfigStore, private val rates: BrutalRates? = null,
    ) : ConfigRay {
        override fun retainCoreKeys() {}
        override fun nodes() = nodes
        override fun node(nodeId: String) = nodes.firstOrNull { it.spa.nodeId == nodeId }
        override fun forHost(address: String?) = if (address.isNullOrBlank()) null else nodes.firstOrNull { it.matchesHost(address) }
        override fun ownerOf(profileId: Long): Pair<RayNode, String>? {
            if (profileId <= 0) return null
            for (node in nodes) {
                val key = node.profileIds?.entries?.firstOrNull { it.value == profileId && !it.key.startsWith("stale:") }?.key
                if (key != null) return node to key
            }
            return null
        }

        override fun forRelayHost(address: String?): Pair<RayNode, RayRelay>? =
            if (address.isNullOrBlank()) null else nodes.firstNotNullOfOrNull { node -> node.relayAt(address)?.let { node to it } }

        override fun relayOfRow(profileId: Long): Pair<RayNode, RayRelay>? = ownerOf(profileId)?.let { (node, key) ->
            node.relays.firstOrNull { it.id == RayRelays.relayOfKey(key) }?.let { node to it }
        }

        override fun names(node: RayNode): Set<String> {
            val names = mutableSetOf(node.host.lowercase())
            node.dnsName?.let { names += it }
            node.doh?.let { runCatching { java.net.URI(it).host }.getOrNull() }?.let { names += it.lowercase() }
            for (id in node.profileIds.orEmpty().values) store.profile(id)?.requireBean()?.let { names += RayNodes.servedNames(it) }
            return names + RayNodes.linkNames(node.links)
        }

        override fun prepareKnock(node: RayNode, relay: RayRelay?) = node.knockOptions(relay)
        override fun prepareDeviceKey(node: RayNode) {}
        override fun dnsAuthKeyHex(node: RayNode, serviceId: Int) = "golden-dnsauth-key"
        override fun brutalRates(node: RayNode, key: String): BrutalRates? = rates
        override fun noteBrutal(node: RayNode, key: String, rates: BrutalRates?) {}
        override fun clearBrutalNotes() {}
        override fun naiveWindow(node: RayNode?) = RayNaiveWindow.DEFAULT
        override fun yggViaActive(nodeId: String) = false
        override fun yggViaPeers(nodeId: String): List<String>? = null
        override fun noteYggVia(nodeId: String, on: Boolean) {}
        override fun clearDnsRunning() {}
        override fun dnsTunnel(tunnel: DnsTunnel, owner: RayNode?, notes: Boolean) = tunnel
        override fun lanOf(node: RayNode): RayLan? = RayLanNet.of(node)
        override fun lanNeighbours(node: RayNode, now: Long) = RayLanNet.neighbours(node, now)
        override fun lanRow(node: RayNode): ProxyEntity? = RayLanNet.of(node)?.let { lan ->
            node.profileIds.orEmpty().filterKeys { it.substringBefore('#') == lan.svc.toString() }.values
                .mapNotNull { store.profile(it) }
                .firstOrNull { !it.requireBean().yggPeer.isNullOrBlank() && !it.requireBean().yggKey.isNullOrBlank() }
        }
        override fun lanNames(nodes: List<RayNode>, now: Long) = RayLanNet.names(nodes, now)
        override fun lanDirectPassword(node: RayNode, now: Long): String? = null
        override fun noteLan(endpoints: Boolean, nodes: List<RayNode>, now: Long, direct: Boolean, nextSwitch: Long?) {}
    }

    private class Device(private val apps: Map<String, Int>, private val privateDns: String?) : ConfigDevice {
        private var next = 20000
        val warnings = mutableListOf<String>()
        override fun port() = next++
        override fun uid(packageName: String) = apps[packageName]
        override fun strictPrivateDnsHost() = privateDns
        override fun pluginBundled(id: String) = false
        override fun pluginExternal(id: String) = false
        override fun protectPathReady() = false
        override fun yggdrasilKey() = "golden-one-time-key"
        override fun yggKeyRunning(seed: String) = false
        override fun now() = 1_800_000_000L
        override fun warn(warning: ConfigWarning) {
            warnings += when (warning) {
                is ConfigWarning.RuleNeedsVpn -> "rule needs VPN: ${warning.rule}"
                is ConfigWarning.NoSuchOutbound -> "no such outbound: ${warning.rule}"
                is ConfigWarning.EnforcedRuleLeftOut -> warning.toString()
            }
        }
    }

    /** a JSON object over another: its members replace the other's, objects member by member */
    private fun overlay(base: JsonObject, over: JsonObject): JsonObject {
        for ((k, v) in over.entrySet()) {
            val b = base.get(k)
            base.add(k, if (b is JsonObject && v is JsonObject) overlay(b, v) else v)
        }
        return base
    }

    private fun profile(o: JsonObject): ProxyEntity {
        val bean = when (val type = o.get("type")?.asString) {
            null -> o.get("link").asString.let { name ->
                GoldenLinks.parse(File(links, "$name.txt").readText().trim()) ?: error("$name: the app makes no profile of it")
            }
            "chain" -> gson.fromJson(o.getAsJsonObject("bean"), ChainBean::class.java).applyDefaultValues()
            "shadowtls" -> gson.fromJson(o.getAsJsonObject("bean"), ShadowTLSBean::class.java).applyDefaultValues()
            else -> error("no type $type here")
        }
        val patched = o.getAsJsonObject("patch")?.let {
            gson.fromJson(overlay(gson.toJsonTree(bean).asJsonObject, it), bean.javaClass)
        } ?: bean
        return ProxyEntity(
            id = o.get("id").asLong, groupId = o.get("group").asLong, userOrder = o.get("order")?.asLong ?: 0,
        ).putBean(patched)
    }

    /** What a case's build gave: its config, what it told the user, its error, the slipstream clients to run. */
    private data class Built(
        val config: String, val warnings: List<String>, val error: String?,
        val slipstream: List<ConfigBuildResult.SlipstreamLaunch> = emptyList(),
    )

    /**
     * The case's config; [rates]: the Brutal rates the nodes' rows are measured at (none in the golden cases); [notes]:
     * as the config of the service's start.
     */
    private fun build(
        input: JsonObject, ruleSets: File, rates: BrutalRates? = null, notes: Boolean = false,
    ): Built {
        downloadRuleSets(input, ruleSets)
        val profiles = input.getAsJsonArray("profiles").map { profile(it.asJsonObject) }
        val groups = input.getAsJsonArray("groups")?.map {
            gson.fromJson(overlay(gson.toJsonTree(ProxyGroup()).asJsonObject, it.asJsonObject), ProxyGroup::class.java)
        }.orEmpty()
        val rules = input.getAsJsonArray("rules")?.map {
            overlay(gson.toJsonTree(RuleEntity()).asJsonObject, it.asJsonObject).let { r -> gson.fromJson(r, RuleEntity::class.java) }
        }.orEmpty()
        val settings = gson.fromJson(
            overlay(gson.toJsonTree(ConfigSettings()).asJsonObject, input.getAsJsonObject("settings") ?: JsonObject()),
            ConfigSettings::class.java,
        )
        val apps = input.getAsJsonObject("apps")?.entrySet()?.associate { it.key to it.value.asInt }.orEmpty()
        val device = Device(apps, input.get("private_dns")?.asString)
        val id = input.get("profile").asLong
        val proxy = profiles.first { it.id == id }
        val forTest = input.get("for_test")?.asBoolean == true
        val forExport = input.get("for_export")?.asBoolean == true
        val store = ConfigStore.Of(profiles, groups, rules)
        val nodes = input.getAsJsonArray("nodes")?.map { RayNode.fromJson(it.asJsonObject) }.orEmpty()
        val ray = if (nodes.isEmpty()) ConfigRay.None else StaticRay(nodes, store, rates)
        val enforce = input.getAsJsonObject("enforce")?.let { EnforcePlan.of(it) }
        val built = ConfigInput(proxy, settings, store, ray, device, enforce)
        return try {
            val result = buildConfig(built, forTest, forExport, notes)
            Built(result.config.replace(ruleSets.absolutePath, RULE_SETS), device.warnings, null, result.slipstream)
        } catch (e: Exception) {
            Built("", device.warnings, e.message ?: e.toString())
        }
    }

    @Test
    fun configs() {
        // the rule-sets downloaded: a directory of the test's, each case's files in it
        val ruleSets = Files.createTempDirectory("rule-sets").toFile()
        RuleSetFiles.dir = { ruleSets }
        val cases = dir.listFiles { f -> File(f, "input.json").isFile }.orEmpty().sortedBy { it.name }
        assertTrue("no cases in $dir", cases.isNotEmpty())
        val problems = mutableListOf<String>()
        val recorded = mutableListOf<String>()
        fun check(file: File, actual: String?, json: Boolean) {
            val name = "${file.parentFile.name}/${file.name}"
            when {
                actual == null -> if (file.exists()) {
                    if (update) file.delete() else problems += "$name: the build has none now"
                }

                update -> file.writeText(actual + "\n")
                !file.exists() -> {
                    file.writeText(actual + "\n")
                    recorded += name
                }

                json && JsonParser.parseString(file.readText()) != JsonParser.parseString(actual) ->
                    problems += "$name: ${differences(JsonParser.parseString(file.readText()), JsonParser.parseString(actual))}"

                !json && file.readText().trim() != actual.trim() -> problems += "$name: expected ${file.readText().trim()}, got $actual"
            }
        }
        for (case in cases) {
            val input = try {
                JsonParser.parseString(File(case, "input.json").readText()).asJsonObject
            } catch (e: Exception) {
                problems += "${case.name}/input.json: $e"
                continue
            }
            if (input.get("platform")?.asString.let { it != null && it != "android" }) continue
            val (config, warnings, error, slipstream) = try {
                build(input, ruleSets)
            } catch (e: Exception) {
                problems += "${case.name}/input.json: $e"
                continue
            }
            check(File(case, "android.json"), config.takeIf { error == null }, json = true)
            check(File(case, "warnings.json"), warnings.takeIf { it.isNotEmpty() }?.let { gson.toJson(it) }, json = true)
            check(File(case, "error.txt"), error, json = false)
            // the clients' arguments and ports, and the names of what goes into their environment: no value of it
            val launches = slipstream.takeIf { it.isNotEmpty() }?.map {
                mapOf("args" to it.args, "env" to it.env.keys.sorted(), "local_port" to it.localPort)
            }
            check(File(case, "slipstream.json"), launches?.let { gson.toJson(it) }, json = true)
        }
        if (recorded.isNotEmpty()) problems += "written, check and commit: ${recorded.joinToString()} (in $dir)"
        assertTrue(problems.joinToString("\n"), problems.isEmpty())
    }

    /**
     * The service's build says which downloaded rule-sets its DNS rules have (RuleSetFiles.dnsInConfig: a newer version
     * they can not take waits for a restart, any other replaces its file), `srs:` and `rule-set:` ones alike (the app
     * stores both); another build (a test, an export) leaves it.
     */
    @Test
    fun dnsInConfigIsTheDnsRulesSets() {
        for ((case, prefix) in listOf("rules-rule-sets-dns-layout" to "srs:", "rules-remote-rule-sets" to "rule-set:")) {
            val ruleSets = Files.createTempDirectory("rule-sets").toFile()
            RuleSetFiles.dir = { ruleSets }
            val input = JsonParser.parseString(File(dir, "$case/input.json").readText()).asJsonObject
            RuleSetFiles.dnsInConfig = setOf("srs:https://example.com/before.srs")
            val (config, _, error) = build(input, ruleSets)
            assertTrue("$case: $error", error == null)
            assertEquals(setOf("srs:https://example.com/before.srs"), RuleSetFiles.dnsInConfig)
            build(input, ruleSets, notes = true)
            val inDns = JsonParser.parseString(config).asJsonObject.getAsJsonObject("dns").getAsJsonArray("rules")
                .flatMap { it.asJsonObject.getAsJsonArray("rule_set")?.map { tag -> tag.asString }.orEmpty() }
                .filter(RuleSetFiles::isStored).toSet()
            assertTrue("$case: no downloaded $prefix set in its DNS rules", inDns.any { it.startsWith(prefix) })
            assertEquals(case, inDns, RuleSetFiles.dnsInConfig)
            RuleSetFiles.dnsInConfig = null
        }
    }

    /**
     * The cache file without FakeDNS and remote rule-sets: an SPA v2 knock (a raycontrol node's) keeps its carrier
     * there (knock_carrier), a profile's own knock sequence keeps none. libcore/nikoconf's TestCacheFileForSPA2Knock.
     */
    @Test
    fun cacheFileForSpa2Knock() {
        val ruleSets = Files.createTempDirectory("rule-sets").toFile()
        RuleSetFiles.dir = { ruleSets }
        fun experimental(case: String): JsonObject? {
            val input = JsonParser.parseString(File(dir, "$case/input.json").readText()).asJsonObject
            val (config, _, error) = build(input, ruleSets)
            assertTrue("$case: $error", error == null)
            return JsonParser.parseString(config).asJsonObject.getAsJsonObject("experimental")
        }
        val cache = experimental("node-reality-no-fakedns")?.getAsJsonObject("cache_file")
        assertTrue("SPA v2 knock: no cache_file", cache != null)
        assertTrue(cache!!.get("enabled").asBoolean)
        assertTrue(cache.get("path").asString == "cache.db")
        assertTrue("store_fakeip without FakeDNS", !cache.has("store_fakeip"))
        assertTrue("a knock sequence: cache_file", experimental("trojan-knock-no-fakedns")?.has("cache_file") != true)
    }

    /**
     * Brutal goes to the running profile's own Hysteria2 row alone (RayBrutal.hopKey), the one the watchdog follows to
     * another network: another member of its group, a row through a relay and a profile that is not a row of the node
     * keep BBR, whatever the network measured.
     */
    @Test
    fun brutalOnlyOnTheRunningRow() {
        val ruleSets = Files.createTempDirectory("rule-sets").toFile()
        RuleSetFiles.dir = { ruleSets }
        val rates = BrutalRates(1, 80_000, 20_000)
        fun brutal(change: (JsonObject) -> Unit): Map<String, String> {
            val input = JsonParser.parseString(File(dir, "node-hy2-rotation/input.json").readText()).asJsonObject
            change(input)
            val (config, _, error) = build(input, ruleSets, rates)
            assertTrue("$error", error == null)
            val outbounds = JsonParser.parseString(config).asJsonObject.getAsJsonArray("outbounds").map { it.asJsonObject }
            val byTag = outbounds.associateBy { it.get("tag").asString }
            return outbounds.filter { it.get("type").asString == "hysteria2" }
                .associate { o ->
                    // 0 or none: BBR
                    fun mbps(name: String) = o.get(name)?.asInt?.takeIf { it > 0 }?.toString() ?: "-"
                    // through another hop of the chain: a detour past the node's knock
                    val knock = o.get("detour")?.asString?.let { byTag[it] }?.takeIf { it.get("type").asString == "knock" }
                    val via = if (knock != null) knock.has("detour") else o.has("detour")
                    o.get("tag").asString to "${mbps("down_mbps")}/${mbps("up_mbps")}" + if (via) " via" else ""
                }
        }
        fun rows(input: JsonObject) = input.getAsJsonArray("nodes")[0].asJsonObject.getAsJsonObject("profile_ids")
        // profile 1 (row 4) runs: its outbound declares the rates, row 4#2 of the same group keeps BBR
        assertEquals(mapOf("hy2o" to "80/20", "hy2o-1" to "-/-"), brutal {})
        // profile 2 runs: the other way round
        assertEquals(mapOf("hy2o" to "-/-", "hy2o-1" to "80/20"), brutal { it.addProperty("profile", 2) })
        // a row through a relay: its path is not the measured one
        assertEquals(mapOf("hy2o" to "-/-", "hy2o-1" to "-/-"), brutal { input ->
            rows(input).remove("4")
            rows(input).addProperty("4#via-r1", 1)
        })
        // a profile to the node's address that is not a row of its subscription
        assertEquals(mapOf("hy2o" to "-/-", "hy2o-1" to "-/-"), brutal { input -> rows(input).remove("4") })
        // the group's front proxy (WARP, a SOCKS here) before it: the row goes through it, not as measured
        assertEquals(mapOf("hy2o" to "-/- via", "hy2o-1" to "-/- via"), brutal { input ->
            input.getAsJsonArray("profiles").add(JsonParser.parseString("""{"id":3,"group":2,"order":1,"link":"socks5-auth"}"""))
            input.getAsJsonArray("groups").add(JsonParser.parseString("""{"id":2,"order":2,"name":"front"}"""))
            input.getAsJsonArray("groups")[0].asJsonObject.addProperty("frontProxy", 3)
        })
        // a routing rule names the running row: it keeps that outbound when the selector moves on without a new config
        assertEquals(mapOf("hy2o" to "-/-", "hy2o-1" to "-/-"), brutal { input ->
            input.add("rules", JsonParser.parseString("""[{"id":1,"enabled":true,"userOrder":1,"domains":"a.example","outbound":1}]"""))
        })
        // a rule naming another profile leaves the running row its rates
        assertEquals(mapOf("hy2o" to "80/20", "hy2o-1" to "-/-"), brutal { input ->
            input.add("rules", JsonParser.parseString("""[{"id":1,"enabled":true,"userOrder":1,"domains":"a.example","outbound":2}]"""))
        })
    }

    /** the paths where two JSON values differ, the first few */
    private fun differences(expected: JsonElement, got: JsonElement, path: String = "", out: MutableList<String> = mutableListOf()): String {
        if (out.size >= 8) return out.joinToString("; ")
        when {
            expected is JsonObject && got is JsonObject -> for (k in (expected.keySet() + got.keySet()).sorted()) {
                val e = expected.get(k)
                val g = got.get(k)
                if (e != g) {
                    if (e == null || g == null) out += "$path.$k: expected $e, got $g" else differences(e, g, "$path.$k", out)
                }
            }

            expected.isJsonArray && got.isJsonArray && expected.asJsonArray.size() == got.asJsonArray.size() ->
                expected.asJsonArray.zip(got.asJsonArray).forEachIndexed { i, (e, g) ->
                    if (e != g) differences(e, g, "$path[$i]", out)
                }

            else -> out += "$path: expected $expected, got $got"
        }
        return out.joinToString("; ")
    }
}
