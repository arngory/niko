package io.niko.ui.node

import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Bundle
import androidx.activity.compose.setContent
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import io.niko.Action
import io.niko.R
import io.niko.database.DataStore
import io.niko.raycontrol.RayNodes
import io.niko.raycontrol.RayRules
import io.niko.raycontrol.RulesAlarm
import io.niko.raycontrol.RulesStatus
import io.niko.ui.ThemedActivity
import io.niko.ui.about.TonalButton
import io.niko.ui.compose.Niko
import io.niko.ui.compose.NikoSpace
import io.niko.ui.compose.NikoTheme
import io.niko.ui.compose.NikoType
import io.niko.ui.home.Icon
import io.niko.ui.home.ListGroup
import io.niko.ui.home.ListRow
import io.niko.ui.home.Section
import io.niko.ui.home.Text
import io.niko.ui.settings.ListPage
import io.niko.ktx.broadcastReceiver
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.text.DateFormat
import java.util.Date

/**
 * The lists' page (P-RulesLists): what needs attention and what to do about it, the version in use, where it came
 * from and how fresh it is, and the check against GitHub with «Check now».
 */
data class RulesListsState(
    val status: RulesStatus? = null,
    /** the nodes' names by id, for the alarms about one */
    val names: Map<String, String> = emptyMap(),
    /** the core runs: the check can go through it */
    val connected: Boolean = false,
    /** «Check now» asked and not answered yet */
    val checking: Boolean = false,
)

@Composable
fun RulesListsScreen(state: RulesListsState, format: NodeFormat, onBack: () -> Unit, onCheck: () -> Unit) {
    val c = Niko.colors
    ListPage(stringResource(R.string.rules_lists_title), stringResource(R.string.screen_back), onBack) {
        val s = state.status ?: return@ListPage
        if (s.alarms.isNotEmpty()) Column(verticalArrangement = Arrangement.spacedBy(NikoSpace.s2)) {
            Section(stringResource(R.string.rules_attention)) {
                s.alarms.forEachIndexed { i, alarm ->
                    val (title, sub) = alarmText(alarm, state.names)
                    val danger = alarm.code == RulesAlarm.COULD_NOT_VERIFY || alarm.code == RulesAlarm.MANIFEST_REFUSED ||
                        alarm.code == RulesAlarm.FILE_REFUSED || alarm.code == RulesAlarm.EXPIRED
                    ListRow(
                        title, divider = i > 0, titleLines = 2,
                        lead = { Icon(R.drawable.ic_l_triangle_alert, if (danger) c.danger else c.ink2) },
                        sub = { Text(sub, NikoType.bodySm, c.ink2) },
                    )
                }
            }
            Text(stringResource(R.string.rules_attention_note), NikoType.caption, c.ink2, Modifier.padding(horizontal = NikoSpace.s4))
        }
        ListGroup {
            Value(
                stringResource(R.string.rules_version),
                if (s.version == 0L) stringResource(R.string.rules_version_none) else s.version.toString(),
                sub = s.issued.takeIf { s.version != 0L && it > 0 }?.let { stringResource(R.string.rules_version_built, format.day(it)) },
                divider = false,
            )
            if (s.version != 0L) {
                Value(stringResource(R.string.rules_source), sourceName(s.source))
                Value(
                    stringResource(R.string.rules_freshness),
                    when (s.freshness) {
                        RulesStatus.FRESH_CONFIRMED -> stringResource(R.string.rules_fresh_until_value, format.day(s.expires))
                        RulesStatus.FRESH_EXPIRED -> stringResource(R.string.rules_fresh_expired)
                        else -> stringResource(R.string.rules_fresh_unconfirmed)
                    },
                    sub = when {
                        !s.reference -> stringResource(R.string.rules_fresh_since_restart)
                        s.freshness == RulesStatus.FRESH_CONFIRMED -> stringResource(R.string.rules_fresh_confirmed)
                        else -> null
                    },
                    danger = s.freshness == RulesStatus.FRESH_EXPIRED,
                )
            }
        }
        Column(verticalArrangement = Arrangement.spacedBy(NikoSpace.s2)) {
            Section(stringResource(R.string.rules_github)) {
                val never = stringResource(R.string.rules_never)
                Value(stringResource(R.string.rules_last_ok), s.lastOk.takeIf { it > 0 }?.let(format.time) ?: never, divider = false)
                Value(stringResource(R.string.rules_last_try), s.lastTry.takeIf { it > 0 }?.let(format.time) ?: never)
                Value(stringResource(R.string.rules_failures), s.failures.toString(), danger = s.failures > 0)
            }
            Row(Modifier.padding(horizontal = NikoSpace.s4), verticalAlignment = Alignment.CenterVertically) {
                TonalButton(
                    stringResource(if (state.checking) R.string.rules_checking else R.string.rules_check_now),
                    enabled = state.connected && !state.checking, onClick = onCheck,
                )
            }
            if (!state.connected) {
                Text(stringResource(R.string.rules_check_offline), NikoType.caption, c.ink2, Modifier.padding(horizontal = NikoSpace.s4))
            }
        }
    }
}

/** An alarm's title and what to do about it. */
@Composable
private fun alarmText(alarm: RulesAlarm, names: Map<String, String>): Pair<String, String> = when (alarm.code) {
    RulesAlarm.NODE_SERVES_OLD_LISTS ->
        stringResource(R.string.rules_alarm_old, names[alarm.node] ?: alarm.node) to stringResource(R.string.rules_alarm_old_sub)
    RulesAlarm.COULD_NOT_VERIFY -> stringResource(R.string.rules_alarm_verify) to stringResource(R.string.rules_alarm_verify_sub)
    RulesAlarm.LISTS_CI -> stringResource(R.string.rules_alarm_ci) to stringResource(R.string.rules_alarm_ci_sub)
    RulesAlarm.EXPIRED -> stringResource(R.string.rules_alarm_expired) to stringResource(R.string.rules_alarm_expired_sub)
    RulesAlarm.SNAPSHOT_IN_USE -> stringResource(R.string.rules_alarm_snapshot) to stringResource(R.string.rules_alarm_snapshot_sub)
    RulesAlarm.MANIFEST_REFUSED -> stringResource(R.string.rules_alarm_manifest) to stringResource(R.string.rules_alarm_manifest_sub)
    RulesAlarm.FILE_REFUSED -> stringResource(R.string.rules_alarm_file) to stringResource(R.string.rules_alarm_file_sub)
    else -> alarm.code to ""
}

@Composable
private fun Value(title: String, value: String, sub: String? = null, divider: Boolean = true, danger: Boolean = false) {
    val c = Niko.colors
    ListRow(
        title, divider = divider, titleLines = 2,
        sub = sub?.let { { Text(it, NikoType.bodySm, c.ink2, maxLines = 2) } },
        trail = { Text(value, NikoType.bodySm, if (danger) c.danger else c.ink, maxLines = 1) },
    )
}

class RulesListsActivity : ThemedActivity() {

    companion object {
        fun intent(context: Context) = Intent(context, RulesListsActivity::class.java)

        /** the check in Go's own limit and a minute more */
        private const val CHECK_WAIT = 6 * 60_000L
    }

    private var state by mutableStateOf(RulesListsState())

    // the service's answer to «Check now»: the store on disk has what it found
    private val checked = broadcastReceiver { _, _ ->
        waiting?.cancel()
        state = state.copy(checking = false)
        read()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val format = NodeFormat(
            day = { DateFormat.getDateInstance(DateFormat.LONG).format(Date(it * 1000)) },
            time = { DateFormat.getDateTimeInstance(DateFormat.MEDIUM, DateFormat.SHORT).format(Date(it * 1000)) },
            bytes = { it.toString() },
        )
        setContent { NikoTheme { RulesListsScreen(state, format, ::finish, ::check) } }
        ContextCompat.registerReceiver(
            this, checked, IntentFilter(Action.RULES_CHECKED), "$packageName.SERVICE", null, ContextCompat.RECEIVER_NOT_EXPORTED,
        )
    }

    override fun onDestroy() {
        unregisterReceiver(checked)
        super.onDestroy()
    }

    override fun onResume() {
        super.onResume()
        read()
    }

    private var waiting: Job? = null

    /**
     * «Check now»: the service as it is now, not as the page last read it (stopped meanwhile, its receiver is gone and
     * no answer would come); the answer waited for no longer than the check in Go may take (5 minutes), the service's
     * process killed meanwhile too.
     */
    private fun check() {
        if (!DataStore.serviceState.connected) {
            state = state.copy(connected = false, checking = false)
            return
        }
        state = state.copy(checking = true)
        sendBroadcast(Intent(Action.RULES_CHECK).setPackage(packageName), "$packageName.SERVICE")
        waiting?.cancel()
        waiting = lifecycleScope.launch {
            delay(CHECK_WAIT)
            state = state.copy(checking = false)
            read()
        }
    }

    private fun read() {
        lifecycleScope.launch(Dispatchers.Default) {
            val status = RulesStatus.parse(RayRules.status())
            val names = RayNodes.list().associate { it.spa.nodeId to (it.name ?: it.host) }
            val connected = DataStore.serviceState.connected
            withContext(Dispatchers.Main) {
                // stopped while it checked: no answer comes
                state = state.copy(status = status, names = names, connected = connected, checking = state.checking && connected)
            }
        }
    }
}
