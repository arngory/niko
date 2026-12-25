package io.niko.ui.node

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import io.niko.R
import io.niko.raycontrol.NodeRule
import io.niko.raycontrol.RulesStatus
import io.niko.ui.compose.Niko
import io.niko.fmt.RelayWay
import io.niko.ui.compose.NikoSpace
import io.niko.ui.compose.NikoType
import io.niko.ui.home.Icon
import io.niko.ui.home.ListGroup
import io.niko.ui.home.ListRow
import io.niko.ui.home.Sheet
import io.niko.ui.home.Text
import io.niko.ui.home.Trail
import java.util.Locale

/**
 * What the node page shows of the rules its subscription enforces (D-RULES-08, rules-v1): the rules in the plan's
 * order, the relays' countries by id, and the line of the lists they come from; null where the node sets none.
 */
data class NodeRulesState(
    val rules: List<NodeRule>,
    /** the node's relays' countries by relay id, ISO 3166-1 alpha-2 in lower case */
    val relayCountries: Map<String, String>,
    val lists: RulesListsLine,
    /** whether the rules on each relay lead to it from this device, by relay id */
    val relayWays: Map<String, RelayWay> = emptyMap(),
) {
    fun way(rule: NodeRule): RelayWay = relayWays[rule.relay] ?: RelayWay.NO_ENTRY

    /**
     * Whether [rule]'s adaptive mode is off though it is set: a set of what answers only inside a country is not on this
     * device, and what it names cannot be told from the rest (enforcedRules). With the node for its fallback the rule
     * does without the mode, but for the UDP of the apps.
     */
    fun adaptiveOff(rule: NodeRule): Boolean {
        if (!rule.adaptive) return false
        val (here, away) = rules.filter { it.setKind == NodeRule.KIND_INSIDE_ONLY }.partition { it.state == NodeRule.STATE_OK }
        return away.any { r -> here.none { it.set == r.set } }
    }
}

/** The lists' line on the node page: the version in use (0 none), where it came from, its freshness and until when. */
data class RulesListsLine(val version: Long, val source: String, val freshness: String, val expires: Long)

/** A country by its code in the screen's language; the code itself where the platform names none. */
@Composable
internal fun countryName(code: String): String {
    val locale = LocalConfiguration.current.locales[0] ?: Locale.getDefault()
    return Locale("", code.uppercase(Locale.ROOT)).getDisplayCountry(locale).ifBlank { code.uppercase(Locale.ROOT) }
}

/**
 * A rule's set as a person reads it: an app's set by its records' names, a set of the lists by its kind and country,
 * the node's own set by its name; the tag where nothing names it.
 */
@Composable
internal fun ruleTitle(rule: NodeRule): String {
    if (rule.own) return rule.set.removePrefix(NodeRule.OWN_PREFIX)
    if (rule.setNames.isNotEmpty()) return rule.setNames.joinToString(", ")
    val country = rule.setCountry.takeIf { it.isNotEmpty() }?.let { countryName(it) }
    return when (rule.setKind) {
        NodeRule.KIND_ADS -> if (country != null) stringResource(R.string.rule_title_ads_in, country) else stringResource(R.string.rule_title_ads)
        NodeRule.KIND_BLOCKED -> country?.let { stringResource(R.string.rule_title_blocked, it) }
        NodeRule.KIND_INSIDE_ONLY -> country?.let { stringResource(R.string.rule_title_inside_only, it) }
        NodeRule.KIND_COUNTRY -> country?.let { stringResource(R.string.rule_title_country, it) }
        NodeRule.KIND_CDN -> stringResource(R.string.rule_title_cdn, rule.set.removePrefix("cdn-"))
        else -> null
    } ?: rule.set
}

/**
 * What is done with the rule's set, short: the tag on its row and the path in its sheet; a relay rule that does not
 * lead to its relay from here ([way]), what it does instead.
 */
@Composable
internal fun ruleDoes(rule: NodeRule, relayCountries: Map<String, String>, way: RelayWay): String = when (rule.action) {
    NodeRule.ACTION_BLOCK -> stringResource(R.string.rule_do_block)
    NodeRule.ACTION_NODE -> stringResource(R.string.rule_do_node)
    NodeRule.ACTION_DIRECT -> stringResource(R.string.rule_do_direct)
    NodeRule.ACTION_RELAY -> if (!way.dialled) relayNow(rule)
    else relayCountries[rule.relay]?.let { stringResource(R.string.rule_do_relay, it.uppercase(Locale.ROOT)) }
        ?: stringResource(R.string.rule_do_relay_unknown)
    else -> rule.action
}

/** What a node's own set holds, in words: its names, its subnets and the share of the addresses they cover. */
@Composable
internal fun ownHolds(o: io.niko.raycontrol.OwnCoverage, short: Boolean = false): String {
    val parts = mutableListOf<String>()
    if (o.names > 0) parts += pluralStringResource(R.plurals.rule_own_names, o.names, o.names)
    // on a row, the share of the addresses says more than the number of subnets, and fits
    if (o.subnets > 0 && !(short && (o.ipv4 > 0 || o.ipv6 > 0))) parts += pluralStringResource(R.plurals.rule_own_subnets, o.subnets, o.subnets)
    val locale = androidx.compose.ui.platform.LocalConfiguration.current.locales[0]
    if (o.ipv4 > 0) parts += stringResource(R.string.rule_own_share, share(o.ipv4Share, locale), "IPv4")
    if (o.ipv6 > 0) parts += stringResource(R.string.rule_own_share, share(o.ipv6Share, locale), "IPv6")
    return parts.joinToString(" · ").ifEmpty { stringResource(R.string.rule_own_empty) }
}

/** A share as a percentage: whole from 10 %, else two significant figures, and «< 0.01 %» below. */
private fun share(x: Double, locale: Locale): String {
    val pct = x * 100
    return when {
        pct >= 99.995 -> "100 %"
        pct >= 10 -> String.format(locale, "%.0f %%", pct)
        pct >= 0.01 -> java.math.BigDecimal(pct).round(java.math.MathContext(2)).stripTrailingZeros().toPlainString()
            .replace('.', java.text.DecimalFormatSymbols.getInstance(locale).decimalSeparator) + " %"
        else -> "< " + String.format(locale, "%.2f", 0.01) + " %"
    }
}

/** A relay rule that does not lead to its relay: its fallback, through the node or blocked. */
@Composable
private fun relayNow(rule: NodeRule): String =
    stringResource(if (rule.fallback == NodeRule.FALLBACK_NODE) R.string.rule_do_node else R.string.rule_do_block)

/** The rule's state in words: in force, waiting, or not applied and why. */
@Composable
internal fun ruleState(rule: NodeRule): String = when (rule.state) {
    NodeRule.STATE_OK -> stringResource(R.string.rule_state_ok)
    NodeRule.STATE_WAITING -> stringResource(
        if (rule.reason == NodeRule.REASON_DIRECT_WAITS) R.string.rule_state_direct_waits else R.string.rule_state_waiting,
    )
    NodeRule.STATE_NOT_FOUND -> stringResource(R.string.rule_state_not_found)
    else -> stringResource(
        when (rule.reason) {
            NodeRule.REASON_CDN -> R.string.rule_state_cdn
            NodeRule.REASON_RELAY_NOT_INSIDE_ONLY -> R.string.rule_state_relay_not_inside_only
            NodeRule.REASON_RELAY_OWN -> R.string.rule_state_relay_own
            NodeRule.REASON_RELAY_OTHER_COUNTRY -> R.string.rule_state_relay_other_country
            NodeRule.REASON_OWN_TAG -> R.string.rule_state_own_tag
            NodeRule.REASON_UNKNOWN_ACTION -> R.string.rule_state_unknown_action
            else -> R.string.rule_state_dropped
        },
    )
}

/** m-locked: the lock and «Set by the subscription». */
@Composable
internal fun Locked() {
    val c = Niko.colors
    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(NikoSpace.s1)) {
        Icon(R.drawable.ic_l_lock, c.ink2, NikoSpace.s4)
        Text(stringResource(R.string.node_rules_locked), NikoType.label, c.ink2, maxLines = 1)
    }
}

/**
 * The node page's «Node rules» (P-NodeRules): each rule with its state and what is done with its set, a press
 * opening its sheet; why they cannot be changed; and the lists' line, a press opening the lists' page.
 */
@Composable
internal fun NodeRulesSection(state: NodeRulesState, format: NodeFormat, onRule: (Int) -> Unit, onLists: () -> Unit) {
    val c = Niko.colors
    Column(verticalArrangement = Arrangement.spacedBy(NikoSpace.s2)) {
        Row(Modifier.fillMaxWidth().padding(start = NikoSpace.s4), verticalAlignment = Alignment.CenterVertically) {
            Text(
                stringResource(R.string.node_rules).uppercase(), NikoType.label, c.ink2,
                Modifier.weight(1f).semantics { heading() }, maxLines = 1,
            )
            Locked()
        }
        ListGroup {
            state.rules.forEachIndexed { i, rule ->
                val dropped = rule.state == NodeRule.STATE_DROPPED || rule.state == NodeRule.STATE_NOT_FOUND
                val words = ruleState(rule)
                ListRow(
                    ruleTitle(rule),
                    divider = i > 0,
                    titleLines = 2,
                    sub = {
                        var line = if (rule.own) stringResource(R.string.rule_own_sub, words.replaceFirstChar { it.lowercase() }) else words
                        // what the node's own set holds, on its row: a set of all addresses does not read as a small one
                        rule.coverage?.let { line += "\n" + ownHolds(it, short = true) }
                        Text(line, NikoType.bodySm, if (dropped) c.danger else c.ink2, Modifier.weight(1f, fill = false), maxLines = 2)
                    },
                    trail = {
                        RuleTag(if (dropped) stringResource(R.string.rule_do_dropped) else ruleDoes(rule, state.relayCountries, state.way(rule)), danger = dropped)
                        Icon(R.drawable.ic_l_chevron_right, c.ink2)
                    },
                    onClick = { onRule(i) },
                )
            }
        }
        Text(stringResource(R.string.node_rules_note), NikoType.caption, c.ink2, Modifier.padding(horizontal = NikoSpace.s4))
    }
    ListGroup {
        ListRow(
            stringResource(R.string.node_rules_lists),
            sub = { Text(listsLine(state.lists, format), NikoType.bodySm, c.ink2, maxLines = 2) },
            trail = { Trail(null) },
            onClick = onLists,
        )
    }
}

/** The lists' line: version, where from, freshness; «no lists yet» before any. */
@Composable
internal fun listsLine(lists: RulesListsLine, format: NodeFormat): String {
    if (lists.version == 0L) return stringResource(R.string.node_rules_lists_none)
    val source = sourceName(lists.source)
    val fresh = when (lists.freshness) {
        RulesStatus.FRESH_CONFIRMED -> stringResource(R.string.rules_fresh_until, format.day(lists.expires))
        RulesStatus.FRESH_EXPIRED -> stringResource(R.string.rules_fresh_expired)
        else -> stringResource(R.string.rules_fresh_unconfirmed)
    }
    return stringResource(R.string.node_rules_lists_sub, lists.version.toString(), source, fresh)
}

@Composable
internal fun sourceName(source: String): String = when (source) {
    RulesStatus.SOURCE_NODE -> stringResource(R.string.rules_source_node)
    RulesStatus.SOURCE_GITHUB -> stringResource(R.string.rules_source_github)
    RulesStatus.SOURCE_SNAPSHOT -> stringResource(R.string.rules_source_snapshot)
    else -> source
}

/** m-tag m-tag--strong (m-tag--danger for a rule not applied): what is done with the set, as written. */
@Composable
private fun RuleTag(text: String, danger: Boolean) {
    val c = Niko.colors
    Box(
        Modifier.background(if (danger) c.dangerSoft else c.surface2, androidx.compose.foundation.shape.CircleShape)
            .padding(horizontal = NikoSpace.s2, vertical = 2.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(text, NikoType.label, if (danger) c.danger else c.ink, maxLines = 1)
    }
}

/**
 * One rule's sheet (P-NodeRule): its set's name and lock, the path, for a relay what happens without it and to the
 * app's other traffic, the state, the tag; then what the state waits for and what the path costs.
 */
@Composable
internal fun NodeRuleSheet(rule: NodeRule, relayCountries: Map<String, String>, way: RelayWay, adaptiveOff: Boolean = false, onDismiss: () -> Unit) {
    val c = Niko.colors
    val dialled = way.dialled
    BackHandler(onBack = onDismiss)
    Box(
        Modifier.fillMaxSize().background(c.scrim)
            .clickable(remember { MutableInteractionSource() }, indication = null, onClick = onDismiss),
        contentAlignment = Alignment.BottomCenter,
    ) {
        Sheet(Modifier.clickable(remember { MutableInteractionSource() }, indication = null) { }.navigationBarsPadding()) {
            Row(
                Modifier.fillMaxWidth().padding(start = NikoSpace.s5, end = NikoSpace.s5, bottom = NikoSpace.s2),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(NikoSpace.s3),
            ) {
                Text(ruleTitle(rule), NikoType.headline, c.ink, Modifier.weight(1f).semantics { heading() }, maxLines = 2)
                Locked()
            }
            ListGroup(flush = true) {
                Value(stringResource(R.string.rule_path), ruleDoes(rule, relayCountries, way).let { path ->
                    // the row's tag is short; the sheet names the country in full
                    relayCountries[rule.relay]?.takeIf { rule.action == NodeRule.ACTION_RELAY && dialled }
                        ?.let { stringResource(R.string.rule_do_relay, countryName(it)) } ?: path
                }, divider = false)
                // the relay the node asks for and this device does not go to: apart from what the rule does here
                if (rule.action == NodeRule.ACTION_RELAY && !dialled) Value(
                    stringResource(R.string.rule_relay_asked),
                    relayCountries[rule.relay]?.let { stringResource(R.string.rule_do_relay, countryName(it)) }
                        ?: stringResource(R.string.rule_do_relay_unknown),
                )
                if (rule.action == NodeRule.ACTION_RELAY && dialled) {
                    Value(
                        stringResource(R.string.rule_fallback),
                        stringResource(if (rule.fallback == NodeRule.FALLBACK_NODE) R.string.rule_do_node else R.string.rule_fallback_none),
                    )
                    // the rest of the app: only where the set names apps (an app's set, its tag with a dot). A proven
                    // phone's app goes whole, in the adaptive mode too
                    if (rule.set.contains('.') && way != RelayWay.OPEN) Value(stringResource(R.string.rule_app), stringResource(R.string.rule_app_whole))
                }
                Value(stringResource(R.string.rule_state), ruleState(rule).substringBefore(':'),
                    danger = rule.state == NodeRule.STATE_DROPPED || rule.state == NodeRule.STATE_NOT_FOUND)
                Value(stringResource(R.string.rule_set), rule.set, mono = true)
                // under its title: the line is longer than a value beside it
                rule.coverage?.let { Value(stringResource(R.string.rule_own_holds), "", sub = ownHolds(it)) }
            }
            val notes = buildList {
                when (rule.state) {
                    NodeRule.STATE_WAITING -> add(
                        stringResource(if (rule.reason == NodeRule.REASON_DIRECT_WAITS) R.string.rule_note_direct_waits else R.string.rule_note_waiting),
                    )
                    NodeRule.STATE_NOT_FOUND -> add(stringResource(R.string.rule_note_not_found))
                    NodeRule.STATE_DROPPED -> {
                        add(ruleState(rule).substringAfter(": ", "").replaceFirstChar { it.uppercase() }.let { if (it.isEmpty()) it else "$it." })
                        add(stringResource(R.string.rule_note_dropped))
                    }
                }
                if (rule.state != NodeRule.STATE_DROPPED) when (rule.action) {
                    NodeRule.ACTION_RELAY -> when (way) {
                        RelayWay.ENTRY -> {
                            add(stringResource(R.string.rule_note_relay_apps))
                            add(stringResource(R.string.rule_note_relay))
                        }
                        RelayWay.BOTH -> {
                            add(stringResource(R.string.rule_note_relay_both))
                            add(stringResource(R.string.rule_note_relay))
                        }
                        RelayWay.OPEN -> {
                            add(stringResource(if (rule.adaptive && !adaptiveOff) R.string.rule_note_relay_open_adaptive else R.string.rule_note_relay_open))
                            add(stringResource(R.string.rule_note_relay))
                        }
                        RelayWay.NO_ENTRY -> add(stringResource(R.string.rule_note_relay_no_entry))
                        RelayWay.NODE_WITHOUT_ATTEST -> add(stringResource(R.string.rule_note_relay_no_attest))
                        RelayWay.PROXY_MODE -> add(stringResource(R.string.rule_note_relay_proxy))
                        RelayWay.ATTEST_OFF -> add(stringResource(R.string.rule_note_relay_attest_off))
                    }
                    NodeRule.ACTION_DIRECT -> add(stringResource(R.string.rule_note_direct))
                }
                if (rule.state == NodeRule.STATE_OK && dialled && adaptiveOff) add(stringResource(R.string.rule_note_adaptive_off))
            }.filter { it.isNotEmpty() }
            Column(
                Modifier.fillMaxWidth().padding(start = NikoSpace.s5, end = NikoSpace.s5, top = NikoSpace.s3, bottom = NikoSpace.s6),
                verticalArrangement = Arrangement.spacedBy(NikoSpace.s2),
            ) {
                notes.forEach { Text(it, NikoType.caption, c.ink2) }
            }
        }
    }
}

/** A row of a title and its value, not pressed. */
@Composable
private fun Value(title: String, value: String, divider: Boolean = true, sub: String? = null, mono: Boolean = false, danger: Boolean = false) {
    val c = Niko.colors
    ListRow(
        title,
        divider = divider,
        side = NikoSpace.s5,
        titleLines = 2,
        sub = sub?.let { { Text(it, NikoType.bodySm, c.ink2, maxLines = 2) } },
        trail = { Text(value, if (mono) NikoType.code else NikoType.bodySm, if (danger) c.danger else c.ink, maxLines = 2) },
    )
}
