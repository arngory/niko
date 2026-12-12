package io.niko.raycontrol

import android.content.pm.PackageManager
import android.provider.Settings
import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.fmt.EnforcePlan
import io.niko.ktx.Logs
import io.niko.ktx.app
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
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
    private val checking = AtomicBoolean(false)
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
     * [request] (raysub.Request, the subscription's): in the background, one sync at a time, so that a download of
     * the lists never holds the subscription. Failures are logged: the subscription stands without the lists.
     */
    fun syncSoon(node: RayNode, request: JsonObject) {
        scope.launch {
            syncing.withLock {
                if (!open()) return@withLock
                try {
                    val relays = JsonArray().apply { node.relays.forEach { add(JsonObject().apply { addProperty("id", it.id) }) } }
                    logAlarms(Libcore.rulesSync(node.spa.nodeId, node.rules.orEmpty(), relays.toString(), request.toString()))
                } catch (e: Exception) {
                    Logs.w("rules: the sync of ${node.host}: ${e.message}")
                }
            }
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
            return null
        }
        return try {
            EnforcePlan.parse(Libcore.rulesHold(SLOT, node.spa.nodeId))?.takeIf { it.rules.isNotEmpty() }
        } catch (e: Exception) {
            Logs.w("rules: the plan of ${node.host}: ${e.message}")
            null
        }
    }

    /** The service's core stopped: its files are let go. */
    fun release() {
        if (!opened.get()) return
        runCatching { Libcore.rulesRelease(SLOT) }.onFailure { Logs.w("rules: release: ${it.message}") }
    }

    /** The check against GitHub through the running [core], when it is due; one at a time, after the core settles. */
    fun checkSoon(core: () -> libcore.BoxInstance?) {
        if (!checking.compareAndSet(false, true)) return
        scope.launch {
            try {
                // the proxy settles first: a check at the first second competes with the user's own traffic
                kotlinx.coroutines.delay(20_000)
                if (!open()) return@launch
                val through = core() ?: return@launch
                logAlarms(Libcore.rulesCheck(through, false))
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                Logs.w("rules: the check: ${e.message}")
            } finally {
                checking.set(false)
            }
        }
    }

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
