package io.niko.ui.switcher

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectVerticalDragGestures
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import androidx.compose.ui.zIndex
import io.niko.R
import io.niko.ui.compose.Niko
import io.niko.ui.compose.NikoSize
import io.niko.ui.compose.NikoSpace
import io.niko.ui.compose.NikoType
import io.niko.ui.home.Icon
import io.niko.ui.home.ListRow
import io.niko.ui.home.Sheet
import io.niko.ui.home.Sub
import io.niko.ui.home.Text
import io.niko.ui.settings.IconButton

/**
 * A button of the strip: [action], and for one that needs it ([QuickAction.target]) the profile or the group it is
 * for. Stored by [key]: the action's name, a colon and the target after it.
 */
data class StripEntry(val action: QuickAction, val target: Long = 0) {

    val key: String get() = if (action.target) "${action.key}:$target" else action.key

    companion object {
        /** the strip's room (P-SwitchActions) */
        const val MAX = 6

        val DEFAULT = listOf(QuickAction.FASTEST, QuickAction.TEST_ALL, QuickAction.PREVIOUS, QuickAction.UPDATE_SUBS).map { StripEntry(it) }
        val DEFAULT_KEYS = format(DEFAULT)

        /** The strip as stored: what does not read, comes twice or does not fit, left out. */
        fun parse(text: String): List<StripEntry> = text.split(',').mapNotNull { part ->
            val name = part.substringBefore(':')
            val action = QuickAction.entries.firstOrNull { it.key == name } ?: return@mapNotNull null
            if (!action.target) return@mapNotNull StripEntry(action)
            val target = part.substringAfter(':', "").toLongOrNull()?.takeIf { it > 0 } ?: return@mapNotNull null
            StripEntry(action, target)
        }.distinct().take(MAX)

        fun format(entries: List<StripEntry>) = entries.joinToString(",") { it.key }
    }
}

/** The strip's button's words: its action, and its profile's or group's name from [names] (by key). */
@Composable
internal fun stripLabel(entry: StripEntry, names: Map<String, String>, previous: String?): String {
    val name = names[entry.key].orEmpty()
    return when (entry.action) {
        QuickAction.FASTEST -> stringResource(R.string.switch_fastest)
        QuickAction.TEST_ALL -> stringResource(R.string.switch_test_all)
        QuickAction.PREVIOUS -> previous?.let { stringResource(R.string.switch_previous, it) } ?: stringResource(R.string.switch_previous_none)
        QuickAction.UPDATE_SUBS -> stringResource(R.string.subs_update_all)
        QuickAction.MODE -> stringResource(R.string.switch_mode)
        QuickAction.GO -> stringResource(R.string.switch_go, name)
        QuickAction.FASTEST_IN -> stringResource(R.string.switch_fastest_in, name)
    }
}

/**
 * P-SwitchActions: the strip's buttons in their order (a drag of the grip moves one, ✕ takes it off), then what may
 * be put on it while there is room: the actions not on it, a profile to go to, the fastest of a group.
 */
@Composable
internal fun StripSheet(
    entries: List<StripEntry>,
    names: Map<String, String>,
    previous: String?,
    onChange: (List<StripEntry>) -> Unit,
    onPickProfile: () -> Unit,
    onPickGroup: () -> Unit,
    onClose: () -> Unit,
) {
    val c = Niko.colors
    BackHandler(onBack = onClose)
    val current by rememberUpdatedState(entries)
    var dragging by remember { mutableStateOf<String?>(null) }
    var dragY by remember { mutableFloatStateOf(0f) }
    val heights = remember { mutableStateMapOf<String, Int>() }
    val upName = stringResource(R.string.pe_move_up)
    val downName = stringResource(R.string.pe_move_down)
    fun move(from: Int, to: Int) {
        val list = current.toMutableList()
        if (from !in list.indices || to !in list.indices) return
        list.add(to, list.removeAt(from))
        onChange(list)
    }
    val room = entries.size < StripEntry.MAX
    Box(
        Modifier.fillMaxSize().background(c.scrim).statusBarsPadding()
            .clickable(remember { MutableInteractionSource() }, indication = null, onClick = onClose),
        contentAlignment = Alignment.BottomCenter,
    ) {
        Sheet(Modifier.clickable(remember { MutableInteractionSource() }, indication = null) { }.navigationBarsPadding()) {
            Column(Modifier.padding(start = NikoSpace.s5, end = NikoSpace.s5, bottom = NikoSpace.s2), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(stringResource(R.string.switch_quick), NikoType.headline, c.ink)
                Text(stringResource(R.string.switch_quick_sub, StripEntry.MAX), NikoType.bodySm, c.ink2)
            }
            Column(Modifier.verticalScroll(rememberScrollState()).padding(bottom = NikoSpace.s6)) {
                Head(stringResource(R.string.switch_quick_on, entries.size, StripEntry.MAX))
                entries.forEachIndexed { i, entry ->
                    key(entry.key) {
                        val label = stripLabel(entry, names, previous)
                        val dragged = dragging == entry.key
                        Box(
                            Modifier.zIndex(if (dragged) 1f else 0f).graphicsLayer { translationY = if (dragged) dragY else 0f }
                                .onSizeChanged { heights[entry.key] = it.height },
                        ) {
                            val grip = Modifier.pointerInput(entry.key) {
                                detectVerticalDragGestures(
                                    onDragStart = { dragging = entry.key; dragY = 0f },
                                    onDragEnd = { dragging = null; dragY = 0f },
                                    onDragCancel = { dragging = null; dragY = 0f },
                                ) { change, dy ->
                                    change.consume()
                                    dragY += dy
                                    val list = current.map { it.key }
                                    val at = list.indexOf(entry.key)
                                    if (at < 0) return@detectVerticalDragGestures
                                    if (dragY > 0 && at < list.lastIndex) {
                                        val next = heights[list[at + 1]] ?: return@detectVerticalDragGestures
                                        if (dragY > next / 2f) {
                                            move(at, at + 1)
                                            dragY -= next
                                        }
                                    } else if (dragY < 0 && at > 0) {
                                        val before = heights[list[at - 1]] ?: return@detectVerticalDragGestures
                                        if (-dragY > before / 2f) {
                                            move(at, at - 1)
                                            dragY += before
                                        }
                                    }
                                }
                            }.semantics {
                                customActions = listOfNotNull(
                                    CustomAccessibilityAction(upName) { move(i, i - 1); true }.takeIf { i > 0 },
                                    CustomAccessibilityAction(downName) { move(i, i + 1); true }.takeIf { i < entries.lastIndex },
                                )
                            }
                            ListRow(
                                label,
                                Modifier.background(if (dragged) c.surface2 else Color.Transparent),
                                side = NikoSpace.s5,
                                divider = i > 0 && !dragged,
                                lead = {
                                    val drag = stringResource(R.string.pe_drag, label)
                                    Box(grip.size(NikoSize.icon, NikoSize.tap).semantics { contentDescription = drag }, contentAlignment = Alignment.Center) {
                                        Icon(R.drawable.ic_l_menu, c.ink2)
                                    }
                                    Icon(entry.action.icon, c.ink)
                                },
                                trail = {
                                    IconButton(R.drawable.ic_l_x, stringResource(R.string.switch_quick_remove, label), muted = true, small = true) {
                                        onChange(entries.filterIndexed { at, _ -> at != i })
                                    }
                                },
                            )
                        }
                    }
                }
                Head(stringResource(R.string.switch_quick_more))
                val more = QuickAction.entries.filter { !it.target && entries.none { e -> e.action == it } }
                more.forEachIndexed { i, action ->
                    Addable(stripLabel(StripEntry(action), names, previous), null, action, i > 0, room) {
                        onChange(entries + StripEntry(action))
                    }
                }
                Addable(stringResource(R.string.switch_go_pick), stringResource(R.string.switch_go_pick_sub), QuickAction.GO, more.isNotEmpty(), room, onPickProfile)
                Addable(stringResource(R.string.switch_fastest_in_pick), stringResource(R.string.switch_fastest_in_pick_sub), QuickAction.FASTEST_IN, true, room, onPickGroup)
            }
        }
    }
}

/** A row of «Из набора»: its icon, its name, the + that puts it on the strip while there is [room]. */
@Composable
private fun Addable(title: String, sub: String?, action: QuickAction, divider: Boolean, room: Boolean, onAdd: () -> Unit) {
    val c = Niko.colors
    ListRow(
        title, side = NikoSpace.s5, divider = divider,
        lead = { Icon(action.icon, c.ink2) },
        sub = sub?.let { { Sub(it) } },
        trail = {
            Box(Modifier.alpha(if (room) 1f else 0.4f)) {
                io.niko.ui.home.TonalIconButton(R.drawable.ic_l_plus, stringResource(R.string.switch_quick_add, title)) { if (room) onAdd() }
            }
        },
    )
}

@Composable
private fun Head(text: String) = Text(
    text.uppercase(), NikoType.label, Niko.colors.ink2,
    Modifier.padding(start = NikoSpace.s5, end = NikoSpace.s5, top = NikoSpace.s3, bottom = NikoSpace.s1),
)
