package io.niko.ui.switcher

import androidx.activity.compose.BackHandler
import androidx.annotation.DrawableRes
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import io.niko.R
import io.niko.ui.compose.Niko
import io.niko.ui.compose.NikoSize
import io.niko.ui.compose.NikoSpace
import io.niko.ui.compose.NikoType
import io.niko.ui.home.ConfigGroup
import io.niko.ui.home.ConfigRowView
import io.niko.ui.home.ConfigsLoader
import io.niko.ui.home.ConfigsTest
import io.niko.ui.home.GroupHead
import io.niko.ui.home.ListGroup
import io.niko.ui.home.PlainIconButton
import io.niko.ui.home.SearchField
import io.niko.ui.home.SubRow
import io.niko.ui.home.SubsActions
import io.niko.ui.home.SubsList
import io.niko.ui.home.Tab
import io.niko.ui.home.Text
import io.niko.ui.node.NodeFormat
import io.niko.ui.settings.IconButton
import io.niko.ui.settings.Segmented

/**
 * What a button of the quick actions' strip does (P-Switch, P-SwitchActions); [key] its name as stored, [target] one
 * for a profile or a group, picked when it is put on the strip.
 */
enum class QuickAction(@DrawableRes val icon: Int, val key: String, val target: Boolean = false) {
    /** the profile with the lowest ping of those tested */
    FASTEST(R.drawable.ic_l_activity, "fastest"),
    /** every group tested, as one test */
    TEST_ALL(R.drawable.ic_l_zap, "test_all"),
    /** back to the profile used before this one */
    PREVIOUS(R.drawable.ic_l_undo_2, "previous"),
    /** every subscription and node fetched anew */
    UPDATE_SUBS(R.drawable.ic_l_refresh_cw, "update_subs"),
    /** VPN or proxy: the other mode (a running service stops, as the main screen's choice does) */
    MODE(R.drawable.ic_l_shield, "mode"),
    /** a profile picked once, used at a tap */
    GO(R.drawable.ic_l_redo_2, "go", target = true),
    /** the fastest of a group's tested profiles */
    FASTEST_IN(R.drawable.ic_l_activity, "fastest_in", target = true),
}

/**
 * Переключить (P-Switch, P-SwitchSubs): the profiles in their [groups] (null: not read yet), in the group's order or
 * by their delay ([byDelay]), the search and its [query]; the tests running ([testing], their [results] over the rows
 * read, [testTotal] the profiles they take); [previous] the profile used before this one and its name; on the second
 * tab the [subs].
 */
data class SwitchState(
    val groups: List<ConfigGroup>? = null,
    val subs: List<SubRow>? = null,
    val subsTab: Boolean = false,
    val searching: Boolean = false,
    val query: String = "",
    val byDelay: Boolean = false,
    val testing: Set<Long> = emptySet(),
    val results: Map<Long, ConfigsTest.Result> = emptyMap(),
    val testTotal: Int = 0,
    val previous: Pair<Long, String>? = null,
    /** the strip's buttons, those whose profile or group is gone left out */
    val strip: List<StripEntry> = StripEntry.DEFAULT,
    /** the names of the strip's profiles and groups, by the entry's key */
    val names: Map<String, String> = emptyMap(),
    /** its settings open (P-SwitchActions) */
    val editingStrip: Boolean = false,
) {
    /** The groups as the list shows them: the tests' results over them, those the search leaves, in the order chosen. */
    val shown: List<ConfigGroup>?
        get() = groups?.let { ConfigsLoader.filter(ConfigsLoader.withResults(it, results), query) }?.let { list ->
            if (!byDelay) list else list.map { g -> g.copy(profiles = byDelay(g.profiles)) }
        }

    /** The profile answering fastest in the last test of all those listed, none when none answered. */
    val fastest: Long? get() = fastest(null)

    /** The fastest of [groupId]'s profiles, or of all with none. */
    fun fastest(groupId: Long?): Long? = groups?.let { ConfigsLoader.withResults(it, results) }
        ?.filter { groupId == null || it.id == groupId }?.flatMap { it.profiles }
        ?.filter { it.pingMs != null && !it.unreachable }?.minByOrNull { it.pingMs!! }?.id

    /** Whether the strip's [entry] can do anything now. */
    fun can(entry: StripEntry): Boolean = when (entry.action) {
        QuickAction.FASTEST -> fastest != null
        QuickAction.TEST_ALL -> testing.isEmpty() && !groups.isNullOrEmpty()
        QuickAction.PREVIOUS -> previous != null
        QuickAction.UPDATE_SUBS, QuickAction.MODE -> true
        QuickAction.GO -> groups?.any { g -> g.profiles.any { it.id == entry.target && !it.selected } } == true
        QuickAction.FASTEST_IN -> fastest(entry.target) != null
    }

    companion object {
        /** By the last ping, the fastest first; those not tested, then those that did not answer, last. */
        fun byDelay(rows: List<io.niko.ui.home.ConfigRow>) = rows.sortedWith(
            compareBy({ if (it.unreachable) 2 else if (it.pingMs == null) 1 else 0 }, { it.pingMs ?: 0 }),
        )
    }
}

/** What the switch page asks of its activity. */
interface SwitchActions {
    fun back()
    fun tab(subs: Boolean)
    fun search(on: Boolean)
    fun query(text: String)
    fun order(byDelay: Boolean)
    /** the profile to use: the service, when running, takes it, and the page closes */
    fun select(id: Long)
    fun test(groupId: Long)
    fun stopTest()
    fun quick(entry: StripEntry)
    fun editStrip(open: Boolean)
    fun strip(entries: List<StripEntry>)
    /** a profile, then a group, to put on the strip: picked on their own screens */
    fun pickProfile()
    fun pickGroup()
    /** a subscription's row: its node's page, or its settings */
    fun open(row: SubRow)
}

/**
 * The page: its tabs (the search on the configs', the update of all on the subscriptions'); on the configs' tab the
 * order and the quick actions, then the groups, each tested from its head, a row's radio the profile in use.
 */
@Composable
fun SwitchScreen(state: SwitchState, format: NodeFormat, now: Long, actions: SwitchActions) {
    val c = Niko.colors
    BackHandler(enabled = state.searching) { actions.search(false) }
    Box(Modifier.fillMaxSize()) {
        Page(state, format, now, actions)
        if (state.editingStrip) StripSheet(
            state.strip, state.names, state.previous?.second, actions::strip, actions::pickProfile, actions::pickGroup,
        ) { actions.editStrip(false) }
    }
}

@Composable
private fun Page(state: SwitchState, format: NodeFormat, now: Long, actions: SwitchActions) {
    val c = Niko.colors
    Column(Modifier.fillMaxSize().background(c.surface0).statusBarsPadding()) {
        Row(
            Modifier.fillMaxWidth().height(NikoSize.bar).padding(horizontal = NikoSpace.s1),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(NikoSpace.s1),
        ) {
            IconButton(R.drawable.ic_l_arrow_left, stringResource(R.string.screen_back), onClick = actions::back)
            Text(stringResource(R.string.action_switch), NikoType.headline, c.ink, Modifier.weight(1f).padding(horizontal = NikoSpace.s2), maxLines = 1)
        }
        Row(
            Modifier.fillMaxWidth().padding(start = NikoSpace.s5, end = NikoSpace.s3),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Row(Modifier.weight(1f), horizontalArrangement = Arrangement.spacedBy(NikoSpace.s6)) {
                Tab(stringResource(R.string.home_profiles), state.groups?.sumOf { it.profiles.size } ?: 0, active = !state.subsTab) { actions.tab(false) }
                Tab(stringResource(R.string.home_subscriptions), state.subs?.size ?: 0, active = state.subsTab) { actions.tab(true) }
            }
            if (state.subsTab) {
                PlainIconButton(R.drawable.ic_l_refresh_cw, stringResource(R.string.subs_update_all), background = c.surface0) {
                    actions.quick(StripEntry(QuickAction.UPDATE_SUBS))
                }
            } else {
                PlainIconButton(R.drawable.ic_l_search, stringResource(R.string.home_search), background = c.surface0) {
                    actions.search(!state.searching)
                }
            }
        }
        if (state.subsTab) {
            SubsList(
                state.subs, format, now, browseOnly(actions), Modifier.weight(1f).navigationBarsPadding().padding(top = NikoSpace.s2),
                browse = true,
            ) { actions.open(it) }
            return@Column
        }
        if (state.searching) SearchField(state.query, actions::query)
        val shown = state.shown
        LazyColumn(Modifier.fillMaxWidth().weight(1f).navigationBarsPadding(), rememberLazyListState()) {
            if (!state.searching) item(key = "top") { Top(state, actions) }
            when {
                shown == null -> Unit
                shown.isEmpty() -> item(key = "none") {
                    Text(
                        stringResource(if (state.query.isBlank()) R.string.home_no_profile else R.string.home_search_none),
                        NikoType.bodySm, c.ink2, Modifier.padding(NikoSpace.s5),
                    )
                }
                else -> for (group in shown) {
                    item(key = "g${group.id}") {
                        val running = group.id in state.testing
                        val progress = if (running) ConfigsLoader.testProgress(state.results, state.testTotal) else null
                        GroupHead(group, running, progress, onMenu = null, background = c.surface0) {
                            if (running) actions.stopTest() else actions.test(group.id)
                        }
                    }
                    items(group.profiles, key = { it.id }) { row ->
                        ConfigRowView(
                            row, divider = row !== group.profiles.first(), onSelect = actions::select, bytes = null,
                            onMenu = null, onError = {},
                        )
                    }
                    item(key = "s${group.id}") { Spacer(Modifier.height(NikoSpace.s4)) }
                }
            }
        }
    }
}

/** Over the groups: the order, then the strip of quick actions. */
@Composable
private fun Top(state: SwitchState, actions: SwitchActions) {
    val c = Niko.colors
    ListGroup(Modifier.padding(start = NikoSpace.s4, end = NikoSpace.s4, top = NikoSpace.s4, bottom = NikoSpace.s4)) {
        val order = stringResource(R.string.switch_order)
        Row(
            Modifier.fillMaxWidth().heightIn(min = 56.dp).padding(horizontal = NikoSpace.s4, vertical = NikoSpace.s2),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(order, NikoType.body, c.ink, Modifier.weight(1f), maxLines = 1)
            Segmented(
                null, listOf(false to stringResource(R.string.switch_order_group), true to stringResource(R.string.switch_order_delay)),
                state.byDelay, name = order, onPick = actions::order,
            )
        }
        val strip = stringResource(R.string.switch_quick)
        Row(
            Modifier.fillMaxWidth().padding(horizontal = NikoSpace.s2, vertical = NikoSpace.s1).semantics { contentDescription = strip },
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            for (entry in state.strip) {
                PlainIconButton(entry.action.icon, stripLabel(entry, state.names, state.previous?.second), enabled = state.can(entry)) {
                    actions.quick(entry)
                }
            }
            if (state.strip.size < StripEntry.MAX) Spacer(Modifier.weight(1f))
            IconButton(R.drawable.ic_l_pencil, stringResource(R.string.switch_quick_edit), muted = true) { actions.editStrip(true) }
        }
    }
}

/** The subscriptions' list to browse: a row opens its page; the rest of the tab's actions are not on this page. */
private fun browseOnly(actions: SwitchActions) = object : SubsActions {
    override fun open(row: SubRow) = actions.open(row)
    override fun update(row: SubRow) {}
    override fun updateAll() = actions.quick(StripEntry(QuickAction.UPDATE_SUBS))
    override fun add() {}
    override fun move(row: SubRow, other: SubRow) {}
    override fun action(row: SubRow, action: io.niko.ui.home.SubAction) {}
}
