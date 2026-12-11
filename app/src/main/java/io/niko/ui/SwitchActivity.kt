package io.niko.ui

import android.content.Intent
import android.os.Bundle
import android.text.format.Formatter
import android.widget.Toast
import androidx.activity.compose.setContent
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import io.niko.GroupType
import io.niko.R
import io.niko.SagerNet
import io.niko.aidl.ISagerNetService
import io.niko.bg.BaseService
import io.niko.bg.SagerConnection
import io.niko.database.DataStore
import io.niko.database.GroupManager
import io.niko.database.ProfileManager
import io.niko.database.ProxyGroup
import io.niko.database.SagerDatabase
import io.niko.group.GroupUpdater
import io.niko.ktx.Logs
import io.niko.ktx.app
import io.niko.ktx.onMainDispatcher
import io.niko.ktx.runOnDefaultDispatcher
import io.niko.raycontrol.RayNodes
import io.niko.ui.compose.NikoDialog
import io.niko.ui.compose.NikoTheme
import io.niko.ui.home.ConfigsLoader
import io.niko.ui.home.ConfigsTest
import io.niko.ui.home.SubRow
import io.niko.ui.home.SubKind
import io.niko.ui.home.SubsLoader
import io.niko.ui.node.NodeFormat
import io.niko.ui.switcher.QuickAction
import io.niko.ui.switcher.SwitchActions
import io.niko.ui.switcher.SwitchScreen
import io.niko.ui.switcher.SwitchState
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.launch
import java.text.DateFormat
import java.util.Date

/**
 * Переключить (P-Switch, P-SwitchSubs): «Сменить» of the service's notification. The profiles in their groups, the
 * one tapped the one to use (the service reloaded with it, the page closed); each group tested from its head; the
 * order and the quick actions over them; the subscriptions on the second tab, each opening its page.
 */
class SwitchActivity : ThemedActivity(), SagerConnection.Callback {

    private companion object {
        const val SUBS_TAB = "subsTab"
        const val SEARCHING = "searching"
        const val QUERY = "query"
    }

    private var state by mutableStateOf(SwitchState())
    // the tests run in the service's process while it is up, as the main screen's do
    private val connection = SagerConnection(SagerConnection.CONNECTION_ID_SHORTCUT)

    private val groupsListener = object : GroupManager.Listener {
        override suspend fun groupAdd(group: ProxyGroup) = load()
        override suspend fun groupUpdated(group: ProxyGroup) = load()
        override suspend fun groupRemoved(groupId: Long) = load()
        override suspend fun groupUpdated(groupId: Long) = load()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        state = SwitchState(
            subsTab = savedInstanceState?.getBoolean(SUBS_TAB) ?: false,
            searching = savedInstanceState?.getBoolean(SEARCHING) ?: false,
            query = savedInstanceState?.getString(QUERY).orEmpty(),
            byDelay = DataStore.switchByDelay,
        )
        val format = format()
        setContent {
            NikoTheme { SwitchScreen(state, format, System.currentTimeMillis() / 1000, actions) }
        }
        connection.connect(this, this)
        GroupManager.addListener(groupsListener)
        lifecycleScope.launch {
            repeatOnLifecycle(Lifecycle.State.STARTED) {
                launch {
                    combine(ConfigsTest.testing, ConfigsTest.results, ConfigsTest.total) { testing, results, total ->
                        Triple(testing, results, total)
                    }.collect { (testing, results, total) ->
                        state = state.copy(testing = testing, results = results, testTotal = total)
                    }
                }
                // a test stored: its results are in the database, read with the rows
                launch { ConfigsTest.stored.collect { runOnDefaultDispatcher { load() } } }
            }
        }
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putBoolean(SUBS_TAB, state.subsTab)
        outState.putBoolean(SEARCHING, state.searching)
        outState.putString(QUERY, state.query)
    }

    override fun onDestroy() {
        GroupManager.removeListener(groupsListener)
        connection.disconnect(this)
        // the results shown here stand over nothing once the page is gone
        ConfigsTest.forget()
        super.onDestroy()
    }

    /** The groups, the subscriptions and the profile used before this one, read again (off the main thread). */
    private suspend fun load() {
        val loaded = try {
            Triple(ConfigsLoader.load(), SubsLoader.load(), previous())
        } catch (e: Exception) {
            Logs.w(e)
            return
        }
        onMainDispatcher {
            state = state.copy(
                groups = loaded.first, subs = loaded.second, previous = loaded.third,
                // what the database has now is newer than the test's results over it
                results = if (state.testing.isEmpty()) emptyMap() else state.results,
            )
        }
    }

    private fun previous(): Pair<Long, String>? {
        val id = DataStore.previousProxy.takeIf { it > 0 && it != DataStore.selectedProxy } ?: return null
        val profile = ProfileManager.getProfile(id) ?: return null
        return id to profile.displayName()
    }

    override fun onStart() {
        super.onStart()
        runOnDefaultDispatcher { load() }
    }

    private fun format(): NodeFormat {
        val day = DateFormat.getDateInstance(DateFormat.MEDIUM)
        val time = DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT)
        return NodeFormat(
            day = { day.format(Date(it * 1000)) },
            time = { time.format(Date(it * 1000)) },
            bytes = { Formatter.formatShortFileSize(this, it) },
        )
    }

    /** [id] to use: the one used so far kept for «Вернуть», the service reloaded with it, the page closed. */
    private fun use(id: Long) {
        val old = DataStore.selectedProxy
        if (old != id) {
            DataStore.previousProxy = old
            DataStore.selectedProxy = id
            runOnDefaultDispatcher {
                ProfileManager.postUpdate(old, true)
                ProfileManager.postUpdate(id, true)
            }
            if (DataStore.serviceState.canStop) SagerNet.reloadService()
        }
        finish()
    }

    /** Every provider's subscription and every node that serves one fetched anew, after the question. */
    private fun updateAll() {
        NikoDialog(this).title(R.string.confirm)
            .message(R.string.update_all_subscription)
            .ghost(R.string.no)
            .primary(R.string.yes) { _, _ ->
                runOnDefaultDispatcher {
                    val subscriptions = SagerDatabase.groupDao.allGroups().filter { it.type == GroupType.SUBSCRIPTION }
                    val nodes = RayNodes.list().filter { it.subscription != null && it.groupId != 0L }
                    onMainDispatcher { subscriptions.forEach { GroupUpdater.startUpdate(it, true) } }
                    for (node in nodes) {
                        if (!GroupUpdater.updating.add(node.groupId)) continue
                        val message = refreshRayNode(app, node, node.groupId)
                        onMainDispatcher { Toast.makeText(app, message, Toast.LENGTH_SHORT).show() }
                    }
                }
            }
            .show()
    }

    private val actions = object : SwitchActions {
        override fun back() = finish()

        override fun tab(subs: Boolean) {
            state = state.copy(subsTab = subs, searching = false, query = "")
        }

        override fun search(on: Boolean) {
            state = state.copy(searching = on, query = if (on) state.query else "")
        }

        override fun query(text: String) {
            state = state.copy(query = text)
        }

        override fun order(byDelay: Boolean) {
            DataStore.switchByDelay = byDelay
            state = state.copy(byDelay = byDelay)
        }

        override fun select(id: Long) = use(id)

        override fun test(groupId: Long) {
            ConfigsTest.start(groupId, connection.service)
        }

        override fun stopTest() = ConfigsTest.stop()

        override fun quick(action: QuickAction) {
            when (action) {
                QuickAction.FASTEST -> state.fastest?.let(::use)
                QuickAction.TEST_ALL -> ConfigsTest.start(state.groups.orEmpty().map { it.id }, connection.service)
                QuickAction.PREVIOUS -> state.previous?.let { use(it.first) }
                QuickAction.UPDATE_SUBS -> updateAll()
            }
        }

        override fun open(row: SubRow) {
            val node = row.nodeId
            when {
                node != null -> startActivity(MainActivity.openNode(this@SwitchActivity, node))
                row.kind != SubKind.UNGROUPED -> startActivity(
                    Intent(this@SwitchActivity, GroupSettingsActivity::class.java).putExtra(GroupSettingsActivity.EXTRA_GROUP_ID, row.id),
                )
            }
        }
    }

    override fun stateChanged(state: BaseService.State, profileName: String?, msg: String?) {}

    override fun onServiceConnected(service: ISagerNetService) {}
}
