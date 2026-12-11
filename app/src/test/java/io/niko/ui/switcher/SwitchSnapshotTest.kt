package io.niko.ui.switcher

import app.cash.paparazzi.DeviceConfig
import app.cash.paparazzi.Paparazzi
import com.android.resources.NightMode
import io.niko.ui.compose.NikoTheme
import io.niko.ui.home.ConfigGroup
import io.niko.ui.home.ConfigRow
import io.niko.ui.home.SubKind
import io.niko.ui.home.SubRow
import io.niko.ui.node.NodeFormat
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.junit.runners.Parameterized

/** Переключить (P-Switch, P-SwitchSubs) as images, light and dark; and its order and its fastest, by themselves. */
@RunWith(Parameterized::class)
class SwitchSnapshotTest(private val mode: String) {

    companion object {
        @JvmStatic
        @Parameterized.Parameters(name = "{0}")
        fun modes(): List<String> = listOf("light", "dark")

        private const val NOW = 1_800_000_000L
        private const val DAY = 86_400L
    }

    @get:Rule
    val paparazzi = Paparazzi(
        deviceConfig = DeviceConfig.PIXEL_5.copy(nightMode = if (mode == "dark") NightMode.NIGHT else NightMode.NOTNIGHT),
    )

    private val format = NodeFormat(
        day = { java.text.SimpleDateFormat("d MMM", java.util.Locale.ENGLISH).apply { timeZone = java.util.TimeZone.getTimeZone("UTC") }.format(java.util.Date(it * 1000)) },
        time = { java.text.SimpleDateFormat("HH:mm", java.util.Locale.ENGLISH).apply { timeZone = java.util.TimeZone.getTimeZone("UTC") }.format(java.util.Date(it * 1000)) },
        bytes = { "%.0f GB".format(java.util.Locale.ENGLISH, it / 1e9) },
    )

    // as the mockup: a node's group with naive in use, a provider's; Hysteria2 to go back to
    private val groups = listOf(
        ConfigGroup(
            1, "arngory", subscription = true,
            listOf(
                ConfigRow(11, "dnstt", listOf("DNS"), null, unreachable = false, selected = false),
                ConfigRow(12, "Hysteria2", listOf("QUIC"), 41, unreachable = false, selected = false),
                ConfigRow(13, "naive", listOf("HTTPS", "UDP"), 38, unreachable = false, selected = true),
            ),
        ),
        ConfigGroup(
            2, "provider.net", subscription = true,
            listOf(
                ConfigRow(21, "Германия · Франкфурт", listOf("Trojan", "WS"), 70, unreachable = false, selected = false),
                ConfigRow(22, "Нидерланды · Амстердам", listOf("VLESS", "REALITY"), 63, unreachable = false, selected = false),
                ConfigRow(23, "США · Даллас", listOf("VMess"), null, unreachable = true, selected = false),
            ),
        ),
    )

    private val subs = listOf(
        SubRow(
            1, "arngory", SubKind.NODE, profiles = 3, expire = NOW + 20 * DAY, updatedAt = NOW - 3600,
            used = 38_000_000_000, total = 100_000_000_000, canUpdate = true, nodeId = "n1",
        ),
        SubRow(2, "provider.net", SubKind.SUBSCRIPTION, profiles = 3, expire = NOW + 31 * DAY, updatedAt = NOW - 600, used = 12_000_000_000, total = 50_000_000_000, canUpdate = true),
        SubRow(3, "old.example", SubKind.SUBSCRIPTION, profiles = 5, expire = NOW - 13 * DAY, updatedAt = NOW - 15 * DAY, canUpdate = true),
        SubRow(4, "Свои", SubKind.OWN, profiles = 1),
    )

    private val state = SwitchState(groups = groups, subs = subs, byDelay = true, previous = 12L to "Hysteria2")

    private val none = object : SwitchActions {
        override fun back() {}
        override fun tab(subs: Boolean) {}
        override fun search(on: Boolean) {}
        override fun query(text: String) {}
        override fun order(byDelay: Boolean) {}
        override fun select(id: Long) {}
        override fun test(groupId: Long) {}
        override fun stopTest() {}
        override fun quick(action: QuickAction) {}
        override fun open(row: SubRow) {}
    }

    private fun shot(state: SwitchState) = paparazzi.snapshot {
        NikoTheme(dark = mode == "dark") { SwitchScreen(state, format, NOW, none) }
    }

    /** P-Switch: by delay, the fastest first, the unanswered last; the strip over the groups. */
    @Test
    fun configs() = shot(state)

    /** P-SwitchSubs: the subscriptions to browse, a chevron each. */
    @Test
    fun subs() = shot(state.copy(subsTab = true))

    @Test
    fun orderAndFastest() {
        val shown = state.shown!!
        assertEquals(listOf(13L, 12L, 11L), shown[0].profiles.map { it.id })
        assertEquals(listOf(22L, 21L, 23L), shown[1].profiles.map { it.id })
        assertEquals(listOf(21L, 22L, 23L), state.copy(byDelay = false).shown!![1].profiles.map { it.id })
        assertEquals(13L, state.fastest)
    }
}
