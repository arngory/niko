package io.niko.ui.node

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.ui.Modifier
import app.cash.paparazzi.DeviceConfig
import app.cash.paparazzi.Paparazzi
import com.android.resources.Density
import com.android.resources.NightMode
import io.niko.raycontrol.NodeRule
import io.niko.raycontrol.RulesAlarm
import io.niko.raycontrol.RulesStatus
import io.niko.ui.compose.Niko
import io.niko.ui.compose.NikoSpace
import io.niko.ui.compose.NikoTheme
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.junit.runners.Parameterized
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.TimeZone

/**
 * The node's rules as images, light and dark, in Russian on the canvas's artboard: the node page's section
 * (P-NodeRules), a rule's sheet (P-NodeRule) and the lists' page (P-RulesLists).
 */
@RunWith(Parameterized::class)
class NodeRulesSnapshotTest(private val mode: String) {

    companion object {
        @JvmStatic
        @Parameterized.Parameters(name = "{0}")
        fun modes(): List<String> = listOf("light", "dark")

        private const val NOW = 1_800_000_000L // unix s
        private const val DAY = 86_400L
    }

    @get:Rule
    val paparazzi = Paparazzi(
        deviceConfig = DeviceConfig.PIXEL_5.copy(
            screenWidth = 412 * 3,
            screenHeight = 915 * 3,
            xdpi = 480,
            ydpi = 480,
            density = Density.XXHIGH,
            locale = "ru",
            nightMode = if (mode == "dark") NightMode.NIGHT else NightMode.NOTNIGHT,
        ),
    )

    private fun utc(pattern: String) = SimpleDateFormat(pattern, Locale("ru")).apply { timeZone = TimeZone.getTimeZone("UTC") }

    private val format = NodeFormat(
        day = { utc("d MMMM").format(Date(it * 1000)) },
        time = { utc("d MMMM, HH:mm").format(Date(it * 1000)) },
        bytes = { it.toString() },
    )

    private fun rule(set: String, action: String, state: String = NodeRule.STATE_OK, reason: String = "", kind: String = "",
                     country: String = "", names: List<String> = emptyList(), relay: String = "", fallback: String = "",
                     adaptive: Boolean = false) =
        NodeRule(set, action, relay, fallback, adaptive, state, reason, kind, country, names)

    private val insideOnly = rule(
        "ru-inside-only", NodeRule.ACTION_RELAY, NodeRule.STATE_WAITING, kind = NodeRule.KIND_INSIDE_ONLY, country = "ru",
        relay = "r1", fallback = NodeRule.FALLBACK_NODE, adaptive = true,
    )

    private val rules = NodeRulesState(
        rules = listOf(
            rule("ads", NodeRule.ACTION_BLOCK, kind = NodeRule.KIND_ADS),
            rule("ru-blocked", NodeRule.ACTION_NODE, kind = NodeRule.KIND_BLOCKED, country = "ru"),
            insideOnly,
            rule("own:office", NodeRule.ACTION_DIRECT).copy(coverage = io.niko.raycontrol.OwnCoverage(3, 2, 512.0, 0.0)),
            rule("ru.gosuslugi", NodeRule.ACTION_DIRECT, NodeRule.STATE_WAITING, NodeRule.REASON_DIRECT_WAITS,
                kind = NodeRule.KIND_INSIDE_ONLY, country = "ru", names = listOf("Госуслуги")),
            rule("cdn-cloudflare", NodeRule.ACTION_NODE, NodeRule.STATE_DROPPED, NodeRule.REASON_CDN, kind = NodeRule.KIND_CDN),
        ),
        relayCountries = mapOf("r1" to "ru"),
        lists = RulesListsLine(1042, RulesStatus.SOURCE_NODE, RulesStatus.FRESH_CONFIRMED, NOW + 10 * DAY),
    )

    private fun shot(content: @androidx.compose.runtime.Composable () -> Unit) = paparazzi.snapshot {
        NikoTheme(dark = mode == "dark") { content() }
    }

    @Test
    fun nodeRules() = shot {
        Column(
            Modifier.fillMaxSize().background(Niko.colors.surface0).padding(NikoSpace.s5),
            verticalArrangement = Arrangement.spacedBy(NikoSpace.s6),
        ) {
            NodeRulesSection(rules, format, onRule = {}, onLists = {})
        }
    }

    @Test
    fun adaptiveOffWhileAnInsideOnlySetIsAway() {
        val here = insideOnly.copy(state = NodeRule.STATE_OK)
        val bank = here.copy(set = "ru.bank", state = NodeRule.STATE_WAITING)
        fun off(rule: NodeRule, vararg all: NodeRule) = rules.copy(rules = all.toList()).adaptiveOff(rule)
        org.junit.Assert.assertFalse(off(here, here))
        org.junit.Assert.assertTrue(off(here, here, bank))
        // the same set by another rule of the plan is on the device
        org.junit.Assert.assertFalse(off(here, here, bank, bank.copy(state = NodeRule.STATE_OK, action = NodeRule.ACTION_DIRECT)))
        org.junit.Assert.assertFalse(off(here.copy(adaptive = false), here, bank))
    }

    @Test
    fun nodeRuleRelayAdaptiveOff() = shot {
        Box(Modifier.fillMaxSize().background(Niko.colors.surface0)) {
            NodeRuleSheet(insideOnly.copy(state = NodeRule.STATE_OK), rules.relayCountries, io.niko.fmt.RelayWay.OPEN, adaptiveOff = true) {}
        }
    }

    @Test
    fun nodeRule() = shot {
        Box(Modifier.fillMaxSize().background(Niko.colors.surface0)) {
            NodeRuleSheet(insideOnly, rules.relayCountries, io.niko.fmt.RelayWay.ATTEST_OFF) {}
        }
    }

    /** The rule leads to the relay's entry: its country, what is done without it, what the apps lose. */
    @Test
    fun nodeRuleRelay() = shot {
        Box(Modifier.fillMaxSize().background(Niko.colors.surface0)) {
            NodeRuleSheet(insideOnly.copy(state = NodeRule.STATE_OK), rules.relayCountries, io.niko.fmt.RelayWay.ENTRY) {}
        }
    }

    /** The entry takes a device without a proof: what goes to the relay then, and what does not. */
    @Test
    fun nodeRuleRelayOpen() = shot {
        Box(Modifier.fillMaxSize().background(Niko.colors.surface0)) {
            NodeRuleSheet(insideOnly.copy(state = NodeRule.STATE_OK), rules.relayCountries, io.niko.fmt.RelayWay.OPEN) {}
        }
    }

    @Test
    fun nodeRuleRelayBoth() = shot {
        Box(Modifier.fillMaxSize().background(Niko.colors.surface0)) {
            NodeRuleSheet(insideOnly.copy(state = NodeRule.STATE_OK), rules.relayCountries, io.niko.fmt.RelayWay.BOTH) {}
        }
    }

    @Test
    fun nodeRuleOwn() = shot {
        Box(Modifier.fillMaxSize().background(Niko.colors.surface0)) {
            // a node's own set of every address: its sheet says so
            NodeRuleSheet(
                rule("own:all", NodeRule.ACTION_DIRECT).copy(coverage = io.niko.raycontrol.OwnCoverage(0, 2, 4294967296.0, 18446744073709551616.0)),
                rules.relayCountries, io.niko.fmt.RelayWay.NO_ENTRY,
            ) {}
        }
    }

    @Test
    fun nodeRuleDropped() = shot {
        Box(Modifier.fillMaxSize().background(Niko.colors.surface0)) {
            NodeRuleSheet(rules.rules.last(), rules.relayCountries, io.niko.fmt.RelayWay.NO_ENTRY) {}
        }
    }

    private val status = RulesStatus(
        active = true, version = 1042, issued = NOW - 2 * DAY, source = RulesStatus.SOURCE_NODE,
        freshness = RulesStatus.FRESH_CONFIRMED, expires = NOW + 10 * DAY, reference = true,
        lastOk = NOW - 9 * DAY, lastTry = NOW - 3_600, failures = 2,
        alarms = listOf(RulesAlarm(RulesAlarm.COULD_NOT_VERIFY, ""), RulesAlarm(RulesAlarm.NODE_SERVES_OLD_LISTS, "n1")),
        nodes = emptyMap(),
    )

    @Test
    fun rulesLists() = shot {
        RulesListsScreen(RulesListsState(status, mapOf("n1" to "arngory"), connected = true), format, {}, {})
    }

    @Test
    fun rulesListsOffline() = shot {
        RulesListsScreen(
            RulesListsState(status.copy(alarms = emptyList(), failures = 0, reference = false, source = RulesStatus.SOURCE_SNAPSHOT,
                freshness = RulesStatus.FRESH_UNCONFIRMED), connected = false),
            format, {}, {},
        )
    }
}
