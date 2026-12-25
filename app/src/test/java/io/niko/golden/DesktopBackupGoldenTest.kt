package io.niko.golden

import com.google.gson.JsonParser
import io.niko.GroupType
import io.niko.Key
import io.niko.database.ProxyEntity
import io.niko.database.ProxyGroup
import io.niko.database.RuleEntity
import io.niko.database.SubscriptionBean
import io.niko.database.preference.KeyValuePair
import io.niko.fmt.TypeMap
import io.niko.fmt.internal.ChainBean
import io.niko.ktx.applyDefaultValues
import io.niko.proxy.shadowtls.ShadowTLSBean
import io.niko.ui.backup.DesktopBackup
import io.niko.utils.JavaUtil
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.time.Instant

/**
 * The backup the app writes for a computer (DesktopBackup), as shared/golden/backup/desktop.json holds it: a profile of
 * every type that has a golden link, which libcore/nikofmt must read (backup_test.go), the groups, the rules and the
 * settings. Written and checked as LinksGoldenTest does, NIKO_GOLDEN_UPDATE=1 included.
 */
class DesktopBackupGoldenTest {

    private val groups = listOf(
        ProxyGroup(id = 1, ungrouped = true, name = null),
        ProxyGroup(id = 5, name = "Мои", autoSelect = true),
        ProxyGroup(id = 6, name = "Подписка", type = GroupType.SUBSCRIPTION, subscription = SubscriptionBean().applyDefaultValues().apply {
            link = "https://sub.example.org/list"
            autoUpdate = true
            autoUpdateDelay = 360
        }),
        ProxyGroup(id = 7, name = "Файл", type = GroupType.SUBSCRIPTION, subscription = SubscriptionBean().applyDefaultValues().apply {
            link = "content://downloads/1"
        }),
        ProxyGroup(id = 8, name = "Узел"),
        // through a hop, which is in the file
        ProxyGroup(id = 9, name = "Через первый", frontProxy = 100),
        ProxyGroup(id = 10, name = "Подписка через первый", type = GroupType.SUBSCRIPTION, landingProxy = 100,
            subscription = SubscriptionBean().applyDefaultValues().apply { link = "https://sub.example.org/hop" }),
        // the hop is deleted: the group is as any other
        ProxyGroup(id = 11, name = "Без первого", frontProxy = 999),
        // the hops are a node's and a subscription's, which are not: no group without them, nor what goes through it
        ProxyGroup(id = 12, name = "Через узел", landingProxy = 302),
        ProxyGroup(id = 13, name = "Подписка через подписку", type = GroupType.SUBSCRIPTION, frontProxy = 301,
            subscription = SubscriptionBean().applyDefaultValues().apply { link = "https://sub.example.org/lost" }),
    )

    // the first golden link of each type
    private val profiles: List<ProxyEntity> = GoldenLinks.dir("links").listFiles { f -> f.name.endsWith(".txt") }.orEmpty()
        .sortedBy { it.name }
        .mapNotNull { GoldenLinks.parse(it.readText().trim()) }
        .map { ProxyEntity().putBean(it) }
        .distinctBy { it.type }
        .mapIndexed { i, profile -> profile.apply { id = 100L + i; groupId = if (i == 0) 1 else 5; userOrder = i.toLong() } }

    private fun other(id: Long, group: Long) = ProxyEntity(id = id, groupId = group, userOrder = id)

    private fun build(): DesktopBackup.Written {
        fun chain(id: Long, name: String, vararg hops: Long) = other(id, 5).putBean(ChainBean().applyDefaultValues().apply {
            this.name = name
            proxies = hops.toList()
        })
        val shadowTls = other(299, 5).putBean(ShadowTLSBean().applyDefaultValues().apply {
            name = "Маска"; serverAddress = "192.0.2.99"; serverPort = 443; password = "test-password"; sni = "example.com"
        })
        // one inside another, before it in the file
        val chains = listOf(chain(300, "Цепочка", 305, 100), chain(305, "Внутри", 299, 101), chain(306, "Через узел", 100, 302),
            chain(307, "Через потерянную", 306, 101), chain(309, "Без удалённого", 100, 999))
        val lost = other(308, 12).putBean(profiles[0].requireBean())
        val fetched = other(301, 6).putBean(profiles[0].requireBean())
        val nodes = other(302, 8).putBean(profiles[0].requireBean())
        val hopped = other(303, 9).putBean(profiles[0].requireBean())
        val fetchedHopped = other(304, 10).putBean(profiles[0].requireBean())
        val rules = listOf(
            RuleEntity(id = 1, name = "Реклама", enabled = true, domains = "geosite:category-ads", outbound = -2),
            RuleEntity(id = 2, name = "Напрямую", enabled = true, domains = "domain:ru", ip = "geoip:ru", outbound = -1, dpiBypass = true),
            RuleEntity(id = 3, name = "Через профиль", port = "22", network = "tcp", outbound = 101),
            RuleEntity(id = 4, name = "Приложения", enabled = true, packages = setOf("org.example.app"), outbound = -1),
            RuleEntity(id = 5, name = "В цепочку", enabled = true, ip = "203.0.113.0/24", outbound = 300),
            RuleEntity(id = 6, name = "Через группу с первым", enabled = true, ip = "198.51.100.0/24", outbound = 303),
            RuleEntity(id = 7, name = "Через потерянную", enabled = true, ip = "192.0.2.0/24", outbound = 306),
        )
        val settings = listOf(
            KeyValuePair(Key.IPV6_MODE).put("1"),
            KeyValuePair(Key.REMOTE_DNS).put("https://dns.example.org/dns-query"),
            KeyValuePair(Key.DIRECT_DNS).put("local"), // the default, written by the settings' screen
            KeyValuePair(Key.ENABLE_FAKEDNS).put(false),
            KeyValuePair(Key.HONEST_CONNECT).put(true),
            KeyValuePair(Key.MTU).put("1400"), // the phone's own
            KeyValuePair(Key.MIXED_PORT).put("2081"),
        )
        return DesktopBackup.build(groups, profiles + shadowTls + chains + fetched + nodes + hopped + fetchedHopped + lost, rules, settings, { it == 8L }, Instant.parse("2026-12-25T00:00:00Z"))
    }

    @Test
    fun backup() {
        val file = File(GoldenLinks.dir("backup"), "desktop.json")
        val written = build()
        val update = System.getenv("NIKO_GOLDEN_UPDATE") == "1"
        if (update || !file.exists()) {
            file.writeText(written.text + "\n")
            assertTrue("written, check and commit: $file", update)
        }
        assertEquals(JsonParser.parseString(file.readText()), JsonParser.parseString(written.text))
    }

    @Test
    fun leftOut() {
        val written = build()
        assertEquals(1, written.nodes)
        assertEquals("a subscription from a file and one through another's profile, three chains, the profile of a group through a " +
            "node, a rule of apps and one to a chain left out", 8, written.other)
        val json = JsonParser.parseString(written.text).asJsonObject
        assertEquals(listOf("", "Мои", "Подписка", "Через первый", "Подписка через первый", "Без первого"), json.getAsJsonArray("groups").map { it.asJsonObject.get("name").asString })
        // every type the computer has a form for is in the file
        val types = json.getAsJsonArray("profiles").map { it.asJsonObject.get("type").asString }
        assertEquals((TypeMap.keys - "neko" + "shadowtls" + "chain").sorted(), types.distinct().sorted())
        val names = json.getAsJsonArray("profiles").map { JsonParser.parseString(it.asJsonObject.get("beanJson").asString).asJsonObject.get("name").asString }
        fun hops(name: String) = json.getAsJsonArray("profiles")[names.indexOf(name)].asJsonObject.getAsJsonArray("hops").map { it.asInt }
        assertEquals(listOf(names.indexOf("Внутри"), 0), hops("Цепочка"))
        assertEquals(listOf(names.indexOf("Маска"), 1), hops("Внутри"))
        assertTrue("no ids of the phone's", "proxies" !in written.text)
        assertEquals("one that a computer before 1.73.0 refuses", 2, json.get("version").asInt)
        assertEquals(listOf(null, null, null, 0, null, null), json.getAsJsonArray("groups").map { it.asJsonObject.get("frontProfileIndex")?.asInt })
        assertEquals(0, json.getAsJsonArray("groups")[4].asJsonObject.get("landingProfileIndex").asInt)
        assertEquals(1, json.getAsJsonArray("rules")[2].asJsonObject.get("outboundProfileIndex").asInt)
        assertEquals(setOf("ipv6Mode", "remoteDns", "enableFakeDns", "honestConnect"), json.getAsJsonObject("settings").keySet())
        assertTrue("a bean in one line", json.getAsJsonArray("profiles").none { '\n' in it.asJsonObject.get("beanJson").asString })
        assertTrue(JavaUtil.gson.toJson(json).none { it == '\u0000' })
    }
}
