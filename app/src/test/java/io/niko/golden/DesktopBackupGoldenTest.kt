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
        // through a hop of the group's own: a computer would go without it
        ProxyGroup(id = 9, name = "Через первый", frontProxy = 100),
        ProxyGroup(id = 10, name = "Подписка через первый", type = GroupType.SUBSCRIPTION, landingProxy = 100,
            subscription = SubscriptionBean().applyDefaultValues().apply { link = "https://sub.example.org/hop" }),
        // the hop is deleted: the group is as any other
        ProxyGroup(id = 11, name = "Без первого", frontProxy = 999),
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
        val chain = other(300, 5).putBean(ChainBean().applyDefaultValues())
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
        return DesktopBackup.build(groups, profiles + chain + fetched + nodes + hopped + fetchedHopped, rules, settings, { it == 8L }, Instant.parse("2026-12-25T00:00:00Z"))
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
        assertEquals("a subscription from a file, a chain, a rule of apps, a rule to the chain; of the groups with a hop a profile, a " +
            "rule to it and a subscription", 7, written.other)
        val json = JsonParser.parseString(written.text).asJsonObject
        assertEquals(listOf("", "Мои", "Подписка", "Без первого"), json.getAsJsonArray("groups").map { it.asJsonObject.get("name").asString })
        // every type the computer has a form for is in the file
        val types = json.getAsJsonArray("profiles").map { it.asJsonObject.get("type").asString }
        assertEquals((TypeMap.keys - "neko").sorted(), types.sorted())
        assertEquals(1, json.getAsJsonArray("rules")[2].asJsonObject.get("outboundProfileIndex").asInt)
        assertEquals(setOf("ipv6Mode", "remoteDns", "enableFakeDns", "honestConnect"), json.getAsJsonObject("settings").keySet())
        assertTrue("a bean in one line", json.getAsJsonArray("profiles").none { '\n' in it.asJsonObject.get("beanJson").asString })
        assertTrue(JavaUtil.gson.toJson(json).none { it == '\u0000' })
    }
}
