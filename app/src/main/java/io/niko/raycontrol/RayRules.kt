package io.niko.raycontrol

import android.content.Intent
import android.content.pm.PackageManager
import android.provider.Settings
import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.Action
import io.niko.fmt.EnforcePlan
import io.niko.fmt.relayWay
import io.niko.fmt.RelayWay
import io.niko.ktx.Logs
import io.niko.ktx.app
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import libcore.Libcore
import libcore.RulesPackages
import java.io.File
import java.security.MessageDigest
import java.util.concurrent.atomic.AtomicBoolean

/**
 * rules-v1 on the phone: libcore/nikorules' store in the app's files, which both processes open (the store locks its
 * own file). The store trusts neither the node nor GitHub; this object only feeds it:
 * - [sync] after a subscription is stored: the node's rules field, and the node's port to fetch the lists from;
 * - [hold] before the service's core starts: the plan of the running profile's node, its files held for the core;
 * - [checkSoon] once the core runs: the check against GitHub through the tunnel, when it is due.
 *
 * While libcore's nikorules.Active is false every call answers the empty plan: the build is what it was.
 */
object RayRules {

    /** The slot of the service's core: its files stay until the next [hold] or [release]. */
    private const val SLOT = "bg"

    private val opened = AtomicBoolean(false)
    private val syncing = Mutex()
    private val scope = CoroutineScope(Dispatchers.IO + SupervisorJob())

    /** Opens the store once per process; false when it could not be (logged). */
    private fun open(): Boolean {
        if (opened.get()) return true
        return try {
            Libcore.rulesOpen(File(app.filesDir, "rules").absolutePath, bootId(), Packages)
            opened.set(true)
            true
        } catch (e: Exception) {
            Logs.w("rules: the store did not open: ${e.message}")
            false
        }
    }

    /**
     * The boot's identifier with its source's name (nikorules.SystemClock): Settings.Global.BOOT_COUNT; empty when it
     * cannot be read, and the platform's boot_id is taken.
     */
    private fun bootId(): String = runCatching {
        "boot_count:" + Settings.Global.getInt(app.contentResolver, Settings.Global.BOOT_COUNT)
    }.getOrDefault("")

    /**
     * Brings the store in step with [node]'s rules field as the subscription stored it, fetching from the node by
     * [request] (raysub.Request, the subscription's), directly and then through each of its relays while the node does
     * not answer ([RaySubscription.viaRelay]): in the background, one sync at a time, so that a download of
     * the lists never holds the subscription. Failures are logged: the subscription stands without the lists.
     */
    fun syncSoon(launched: RayNode, request: JsonObject) {
        scope.launch {
            syncing.withLock {
                if (!open()) return@withLock
                // the node as stored now: removed meanwhile, or synced again from a later subscription, the older
                // field is not the one to apply
                val node = RayNodes.get(launched.spa.nodeId)
                if (node == null || node.rules != launched.rules) {
                    retain()
                    return@withLock
                }
                try {
                    val relays = JsonArray().apply { node.relays.forEach { relay ->
                        add(JsonObject().apply {
                            addProperty("id", relay.id)
                            relay.country?.let { addProperty("country", it) }
                        })
                    } }
                    // the node directly, then through each relay while it does not answer: the subscription's ways
                    val requests = JsonArray().apply {
                        add(request)
                        node.relays.forEach { add(RaySubscription.viaRelay(node, request, it)) }
                    }
                    val before = rulesOf(node.spa.nodeId, status())
                    val after = Libcore.rulesSync(node.spa.nodeId, node.rules.orEmpty(), relays.toString(), requests.toString())
                    logAlarms(after)
                    notifyNew(node, before, rulesOf(node.spa.nodeId, after))
                    // a node removed while this sync ran, here or in the other process, is forgotten again
                    retain()
                } catch (e: Exception) {
                    Logs.w("rules: the sync of ${node.host}: ${e.message}")
                }
                reloadIfChanged()
                // the node's page shows its rules as the store now has them (the sync ends after the subscription)
                io.niko.database.GroupManager.postReload(node.groupId)
            }
        }
    }

    /**
     * Forgets a removed node in the store (RulesSync without a field): its rules, its own sets, and the sets only it
     * needed, which the daily check would otherwise keep fetching for a node that is gone.
     */
    fun forget(nodeId: String) {
        scope.launch {
            syncing.withLock {
                if (!open()) return@withLock
                try {
                    Libcore.rulesSync(nodeId, "", "", "")
                } catch (e: Exception) {
                    Logs.w("rules: forgetting a node: ${e.message}")
                }
                retain()
                reloadIfChanged()
            }
        }
    }

    /** Forgets in the store every node this device no longer has (RulesRetain), whichever process removed it. */
    private fun retain() {
        try {
            val ids = JsonArray().apply { RayNodes.list().forEach { add(it.spa.nodeId) } }
            Libcore.rulesRetain(ids.toString())
        } catch (e: Exception) {
            Logs.w("rules: retaining the nodes: ${e.message}")
        }
    }

    /** The node's rules in [status] (nikorules.Status as JSON), none for a node without; null: the status did not read. */
    private fun rulesOf(nodeId: String, status: String?): List<NodeRule>? =
        RulesStatus.parse(status)?.let { it.nodes[nodeId].orEmpty() }

    private fun NodeRule.acts() = state != NodeRule.STATE_DROPPED && state != NodeRule.STATE_NOT_FOUND &&
        action in setOf(NodeRule.ACTION_BLOCK, NodeRule.ACTION_NODE, NodeRule.ACTION_DIRECT, NodeRule.ACTION_RELAY)

    /** A rule as the notification compares it: what the subscription says of it, not its state on this device. */
    private fun NodeRule.said() = listOf(set, action, relay, fallback, adaptive.toString()).joinToString("\u0000")

    /** Whether a rule on the node's relay [id] leads to it as this device is set now ([RayNode.relayWay]). */
    fun relayWay(node: RayNode, id: String, nodes: List<RayNode>): RelayWay =
        node.relayWay(id, nodes, System.currentTimeMillis() / 1000).let {
        when {
            io.niko.database.DataStore.serviceMode == io.niko.Key.MODE_VPN -> it
            // no app is told in proxy mode, and the set is led there without a proof
            it == RelayWay.BOTH -> RelayWay.OPEN
            it == RelayWay.ENTRY -> RelayWay.PROXY_MODE
            else -> it
        }
    }

    /**
     * A new or changed rule of the node, brought by the subscription's update, is in force at once and said so in a
     * notification (rules-v1 §6.3, the owner 2026-12-05: "клиент показывает уведомление и применяет правило сразу"):
     * which node, which rules, a direct one first, as it shows the services the user's own address.
     */
    private fun notifyNew(node: RayNode, before: List<NodeRule>?, after: List<NodeRule>?) {
        // what was in force before is not known: no rule is called new for it
        if (before == null || after == null) return
        val known = before.map { it.said() }.toSet()
        // the order is the rules' too (the first that matches acts; a direct rule waits for those above it): the
        // rules both have, from the first whose place among them moved, are changed
        val kept = after.map { it.said() }.filter { it in known }
        val keptBefore = before.map { it.said() }.filter { k -> kept.contains(k) }
        val moved = kept.indices.firstOrNull { kept[it] != keptBefore.getOrNull(it) }?.let { kept.drop(it).toSet() }.orEmpty()
        // only a rule that does something: a dropped one, one whose set is not found, an action unknown are not
        // in force, and the node's page says so
        val new = after.filter { (it.said() !in known || it.said() in moved) && it.acts() }
        if (new.isEmpty()) return
        val nm = androidx.core.app.NotificationManagerCompat.from(app)
        if (!nm.areNotificationsEnabled()) return
        val name = runCatching { io.niko.database.SagerDatabase.groupDao.getById(node.groupId)?.displayName() }.getOrNull()
            ?.takeIf { it.isNotBlank() } ?: node.host
        val direct = new.any { it.action == NodeRule.ACTION_DIRECT }
        val lines = new.sortedBy { if (it.action == NodeRule.ACTION_DIRECT) 0 else 1 }.map { rule ->
            val does = when (rule.action) {
                NodeRule.ACTION_BLOCK -> app.getString(io.niko.R.string.rule_do_block)
                NodeRule.ACTION_NODE -> app.getString(io.niko.R.string.rule_do_node)
                NodeRule.ACTION_DIRECT -> app.getString(io.niko.R.string.rule_do_direct)
                // to the relay's entry, or what the rule does without one
                NodeRule.ACTION_RELAY -> if (relayWay(node, rule.relay, RayNodes.list()).dialled) {
                    app.getString(io.niko.R.string.rule_do_relay_unknown)
                } else app.getString(
                    if (rule.fallback == NodeRule.FALLBACK_NODE) io.niko.R.string.rule_do_node else io.niko.R.string.rule_do_block,
                )
                else -> rule.action
            }
            "$does · ${rule.set.removePrefix(NodeRule.OWN_PREFIX)}"
        }
        val open = app.packageManager.getLaunchIntentForPackage(app.packageName)?.let {
            android.app.PendingIntent.getActivity(app, 0, it, android.app.PendingIntent.FLAG_IMMUTABLE)
        }
        val title = app.getString(if (direct) io.niko.R.string.rules_new_direct else io.niko.R.string.rules_new, name)
        val text = app.getString(io.niko.R.string.rules_new_text) + "\n" + lines.joinToString("\n")
        val notification = androidx.core.app.NotificationCompat.Builder(app, "service-subscription")
            .setSmallIcon(io.niko.R.drawable.ic_service_active)
            .setContentTitle(title)
            .setContentText(lines.joinToString(", "))
            .setStyle(androidx.core.app.NotificationCompat.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setAutoCancel(true)
            .build()
        try {
            nm.notify(("rules:" + node.spa.nodeId).hashCode(), notification)
        } catch (e: SecurityException) {
            Logs.w("rules: the notification of ${node.host}: ${e.message}")
        }
    }

    /**
     * The plan of the node of [profileId] for the core about to start, its files held for it; null for a profile of
     * no node, or a plan with no rule (the build is then what it was). A plan that could not be read is no plan:
     * logged, and null.
     */
    fun hold(profileId: Long): EnforcePlan? {
        val node = RayNodes.ownerOf(profileId)?.first
        if (node == null || !open()) {
            release()
            heldFile.writeText(held(null))
            heldNode = null
            return null
        }
        val plan = try {
            EnforcePlan.parse(Libcore.rulesHold(SLOT, node.spa.nodeId))?.takeIf { it.rules.isNotEmpty() }
        } catch (e: Exception) {
            Logs.w("rules: the plan of ${node.host}: ${e.message}")
            null
        }
        runCatching { heldFile.writeText(held(plan) { entryMark(node, it) }) }
        heldNode = node.spa.nodeId
        return plan
    }

    /** The node whose plan the service's core holds, in the service's process; null for a profile of no node. */
    @Volatile
    private var heldNode: String? = null

    /**
     * A selector switched to [profileId] needs a new core: rules-v1 is on and the profile is of another node than the
     * one whose plan the core holds, and one of the two has rules. Read on the service's main thread: no store, no
     * lock, only the nodes' record (the next sync or check compares the plans themselves, [reloadIfChanged]).
     */
    fun selectorNeedsCore(profileId: Long): Boolean {
        if (!Libcore.rulesActive()) return false
        val node = RayNodes.ownerOf(profileId)?.first
        if (node?.spa?.nodeId == heldNode) return false
        val heldRules = heldNode?.let { RayNodes.get(it)?.rules } != null
        return heldRules || node?.rules != null
    }

    /**
     * What the running core's config took of its plan, for [reloadIfChanged]; in a file, since the sync may run in
     * the UI's process and the core in the service's. No file: no core holds a plan.
     */
    private val heldFile get() = File(app.filesDir, "rules-held")

    /**
     * The plan as the build reads it ([EnforcePlan]), and the entries its rules lead to ([entry]: the mark of a rule's,
     * null for one that leads to none): what a config with it differs by.
     */
    internal fun held(plan: EnforcePlan?, entry: (EnforcePlan.Rule) -> String? = { null }): String = plan?.rules.orEmpty().joinToString("\n") {
        (listOf(it.action, it.tag, it.path, it.kinds.toString(), it.packages.joinToString(",")) +
            listOfNotNull("inside".takeIf { _ -> it.inside }, entry(it))).joinToString("\t")
    }

    private fun entryMark(node: RayNode, rule: EnforcePlan.Rule) =
        rule.relay?.let { entryMark(node, rule, relayWay(node, it, RayNodes.list())) }

    internal fun entryMark(node: RayNode, rule: EnforcePlan.Rule, way: RelayWay): String? {
        val relay = node.relays.firstOrNull { it.id == rule.relay } ?: return null
        // by the proof go the set's apps alone: a rule with none of them on the phone does not lead there (enforcedRules)
        if (!way.dialled || way == RelayWay.ENTRY && rule.packages.isEmpty()) return null
        return relay.entry?.mark(relay.host, System.currentTimeMillis() / 1000 + node.clockSkew)?.let { "$way ${rule.adaptive} $it" }
    }

    /**
     * After a sync or a check: when the plan of the running profile's node is not the one its core was built with
     * (the administrator changed the rules, a set came, a package's check changed), the core is rebuilt. A plan is
     * read only while a core holds one.
     */
    internal fun reloadIfChanged() {
        if (differsFor(io.niko.database.DataStore.currentProfile)) {
            Logs.i("rules: the plan of the running profile changed, the core is rebuilt")
            io.niko.SagerNet.reloadService(force = true)
        }
    }

    /**
     * Whether the plan of [profileId]'s node now is not the one the running core holds: false with no core holding
     * one, or a plan that could not be read (logged).
     */
    fun differsFor(profileId: Long): Boolean {
        val was = runCatching { heldFile.readText() }.getOrNull() ?: return false
        val node = RayNodes.ownerOf(profileId)?.first
        val now = if (node == null || !open()) null else try {
            EnforcePlan.parse(Libcore.rulesPlan(node.spa.nodeId))?.takeIf { it.rules.isNotEmpty() }
        } catch (e: Exception) {
            Logs.w("rules: the plan of ${node.host}: ${e.message}")
            return false
        }
        return held(now) { rule -> node?.let { entryMark(it, rule) } } != was
    }

    /** The service's core stopped: its files are let go. */
    fun release() {
        heldFile.delete()
        if (!opened.get()) return
        runCatching { Libcore.rulesRelease(SLOT) }.onFailure { Logs.w("rules: release: ${it.message}") }
    }

    /**
     * The check against GitHub through the running [core] while it runs: 20 s after it connects (the proxy settles
     * first), then every hour. The store says whether a check is due (a week after the last, a day with files missing,
     * sooner with the freshness expired); this only asks. Stopped with the core ([stopChecks]).
     */
    fun checkSoon(core: () -> libcore.BoxInstance?) {
        synchronized(this) {
            // by the job's own state: a job stopped by stopChecks may still be inside a call into Go, and is no
            // reason for the new core to go without checks
            if (checks?.isActive == true) return
            checks = launchChecks(core)
        }
    }

    private fun launchChecks(core: () -> libcore.BoxInstance?) = scope.launch {
        try {
            kotlinx.coroutines.delay(20_000)
            while (true) {
                val through = core() ?: break
                try {
                    if (open()) {
                        // one check in Go at a time: rulesCheckStop stops the one there is
                        checking.withLock { logAlarms(Libcore.rulesCheck(through, false)) }
                        // stopped while in Go: the core is gone, nothing of its to rebuild
                        if (!isActive) break
                        reloadIfChanged()
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    Logs.w("rules: the check: ${e.message}")
                }
                kotlinx.coroutines.delay(CHECK_EVERY)
            }
        } catch (_: CancellationException) {
        }
    }

    private const val CHECK_EVERY = 60 * 60_000L

    @Volatile
    private var checks: kotlinx.coroutines.Job? = null

    /** The core closes: the checks stop, a check that runs among them (it counts as no try). */
    fun stopChecks() {
        synchronized(this) {
            checks?.cancel()
            checks = null
            asked?.cancel()
            asked = null
        }
        runCatching { Libcore.rulesCheckStop() }
    }

    /**
     * The check against GitHub now, asked for on the lists' page: through the running [core], forced (not only when
     * due), at most one at a time; then [Action.RULES_CHECKED] to the screens, whether it got through or not.
     */
    fun checkNow(core: () -> libcore.BoxInstance?) {
        synchronized(this) {
            if (asked?.isActive == true) return
            asked = scope.launch {
                try {
                    val through = core()
                    if (through != null && open()) {
                        checking.withLock { logAlarms(Libcore.rulesCheck(through, true)) }
                        if (isActive) reloadIfChanged()
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    Logs.w("rules: the check asked for: ${e.message}")
                }
            }.also { job ->
                // cancelled before it ran too: the page is answered whatever became of the check
                job.invokeOnCompletion {
                    app.sendBroadcast(Intent(Action.RULES_CHECKED).setPackage(app.packageName), "${app.packageName}.SERVICE")
                }
            }
        }
    }

    private var asked: kotlinx.coroutines.Job? = null
    private val checking = Mutex()

    /** The lists' status for the screens (nikorules.Status as JSON), null when the store is not open. */
    fun status(): String? = if (open()) runCatching { Libcore.rulesStatus() }.getOrNull() else null

    private fun logAlarms(status: String) {
        val alarms = runCatching { JsonParser.parseString(status).asJsonObject.getAsJsonArray("alarms") }.getOrNull() ?: return
        alarms.forEach { Logs.w("rules: alarm $it") }
    }

    /**
     * The device's check of a set's records (rules-v1: "cert_sha256 gates ROUTING too"): a package joins a rule only
     * when it is installed and every certificate it is signed with now is one its record lists.
     */
    private object Packages : RulesPackages {
        override fun installed(tag: String, entriesJSON: String): String {
            val out = JsonArray()
            runCatching {
                JsonParser.parseString(entriesJSON).asJsonArray.forEach { entry ->
                    entry.asJsonObject.getAsJsonArray("android")?.forEach { app ->
                        val o = app.asJsonObject
                        val name = o.get("package")?.asString ?: return@forEach
                        val certs = o.getAsJsonArray("cert_sha256")?.map { it.asString }?.toSet().orEmpty()
                        if (certs.isNotEmpty() && signedBy(name, certs)) out.add(name)
                    }
                }
            }.onFailure { Logs.w("rules: the records of $tag: ${it.message}") }
            return out.toString()
        }

        private fun signedBy(name: String, certs: Set<String>): Boolean = try {
            val signers = app.packageManager.getPackageInfo(name, PackageManager.GET_SIGNING_CERTIFICATES)
                .signingInfo?.apkContentsSigners
            !signers.isNullOrEmpty() && signers.all { sha256(it.toByteArray()) in certs }
        } catch (_: PackageManager.NameNotFoundException) {
            false
        }

        private fun sha256(der: ByteArray) =
            MessageDigest.getInstance("SHA-256").digest(der).joinToString("") { "%02x".format(it) }
    }
}
