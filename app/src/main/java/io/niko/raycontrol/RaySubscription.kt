package io.niko.raycontrol

import android.content.Context
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequest
import androidx.work.WorkerParameters
import androidx.work.multiprocess.RemoteWorkManager
import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import com.google.gson.JsonPrimitive
import io.niko.GroupType
import io.niko.R
import io.niko.SagerNet
import io.niko.database.DataStore
import io.niko.database.GroupManager
import io.niko.database.ProxyEntity
import io.niko.database.ProxyGroup
import io.niko.database.SagerDatabase
import io.niko.fmt.AbstractBean
import io.niko.fmt.DnsTunnel
import io.niko.fmt.parseCertificatePins
import io.niko.ktx.Logs
import io.niko.ktx.app
import io.niko.ktx.applyDefaultValues
import io.niko.ktx.readableMessage
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import libcore.Libcore
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import kotlin.math.abs
import kotlin.random.Random

/** What a subscription update did. */
data class RaySubscriptionResult(
    val profiles: Int,
    val skipped: Int,
    val clockSkew: Long,
    val spaOverTcp: Boolean,
    // the row the core runs with got other credentials
    val runningChanged: Boolean = false,
    // the core was asked to restart with the new rows
    val restarted: Boolean = false,
) {
    /** spa-v2.md §7: SPA v2 needs the clocks within 30 s */
    val clockWrong get() = abs(clockSkew) > 30
}

/**
 * The raycontrol subscription of a node (subscription-v1.md): the core opens the port with SPA v2, fetches over
 * TLS with X25519MLKEM768 only and the pinned key, checks both node signatures, the node, seq and expiry. The
 * profiles update the node's group in place (matched by service), and the next fetch is scheduled for the next
 * rotation or before the subscription expires.
 */
object RaySubscription {

    /** What to do when the row the core runs with changed. */
    enum class Reload {
        /** restart the core at once: the user asked */
        NOW,

        /** keep running connections; [RayWatchdog] restarts once the old credential fails (a rotation) */
        LATER,

        /** the watchdog fetched because the profile fails: restart at once, as the watchdog's own restart */
        WATCHDOG,
    }

    /** the core's error when the port stayed closed (raysub.ErrNoAnswer) */
    private const val NO_ANSWER = "the node did not answer"

    /**
     * the core's error when the connection completed its pinned TLS and failed after that (raysub.ErrBroken): the
     * node is there and took the knock, so no clock hint; tried again as a closed port is
     */
    private const val BROKEN = "the node's answer broke off"

    /**
     * the core's error of a busy node (raysub.BusyError: 429), its Retry-After in whole seconds. At the message's end
     * only: what the core puts before an error (names-v1's warning, which carries a resolver's own words) never makes
     * another error read as busy
     */
    private val BUSY = Regex("""the node is busy, retry after (\d+) s\z""")

    /**
     * The seconds a busy node asks to wait, null for another error. The node paces a device's requests for its
     * subscription (raycontrol v0.37.3) and tells one that came too soon when to come back: not a failure.
     */
    fun busyWait(e: Throwable): Long? = e.message?.let { BUSY.find(it) }?.groupValues?.get(1)?.toLongOrNull()

    private const val MIN_BUSY_RETRY = 60L

    /**
     * the most of a busy node's word the app takes: its pace tells 1…~30 s, and a node that says hours (the core
     * passes up to a day) does not park the app for them
     */
    private const val MAX_BUSY_WORD = 15 * 60L

    /** where the minute that doubles for each busy answer in a row ends */
    private const val MAX_BUSY_LADDER = 3600L

    /** the longest [busyRetry]: a [RayNode.busyUntil] further off than this is of another clock (set back since) */
    const val MAX_BUSY_RETRY = MAX_BUSY_LADDER + MAX_BUSY_LADDER / 2

    /**
     * The wait before a busy node is asked again (seconds), without its spread: the [wait] it told, 15 min of it at
     * most, or a minute doubling for each busy answer in a row to an hour ([inARow] counts this one: 60 s, 2, 4, 8, 16,
     * 32, 60 min), whichever is longer. A node that keeps saying busy is asked ever more rarely, whatever it says.
     */
    fun busyBase(wait: Long, inARow: Int): Long =
        maxOf(wait.coerceIn(0, MAX_BUSY_WORD), minOf(MIN_BUSY_RETRY shl (inARow - 1).coerceIn(0, 6), MAX_BUSY_LADDER))

    /**
     * A busy node is asked again after this (seconds): [busyBase] and up to half of it again, so that the devices it
     * turned away come back each at its own moment and none before the node's.
     */
    fun busyRetry(wait: Long, inARow: Int, random: Random = Random.Default): Long =
        busyBase(wait, inARow).let { it + Jitter.upTo(it / 2, random) }

    /**
     * [node] after it answered busy at [now] with a [wait]: one more busy answer in a row, its next fetch by them
     * ([busyRetry]), nothing but the user asking it sooner ([RayNode.busyUntil]). Not a failure: those in a row and
     * their network stay as they are.
     */
    internal fun planBusy(node: RayNode, wait: Long, now: Long, random: Random = Random.Default): RayNode {
        val inARow = node.busyFetches + 1
        val at = now + busyRetry(wait, inARow, random)
        return node.copy(refreshAt = at, busyUntil = at, busyFetches = inARow)
    }

    /** The busy answer again, of a node not asked: its wait is not over ([RayNode.busyUntil]). Plans nothing. */
    private class StillBusy(left: Long) : Exception("raycontrol subscription: the node is busy, retry after $left s")

    /**
     * The node itself refused this device or proved to hold other keys: a retry cannot fix it, the registration has
     * to be imported again (raysub.ErrNotFound and the signature checks, made inside the pinned TLS session). A pin
     * mismatch is not one: any TLS middlebox on the network path causes it, so it is retried like other failures.
     */
    private val REFUSED = listOf("does not know this device", "signature does not verify", "signed for another node")

    private fun refused(e: Throwable) = e.message?.let { m -> REFUSED.any { m.contains(it) } } == true

    /**
     * The node's own answer to the subscription's request, which a relay would only repeat: a refusal, or busy (the
     * relays reach the same node and the same pace). A broken answer is not one: a relay is another path.
     */
    internal fun answered(e: Throwable) = refused(e) || busyWait(e) != null

    /**
     * A failed fetch is tried again after this: when the port stayed closed or the answer broke off, 15 min doubling to
     * 6 h for each failure in a row on the same network ([failures] counts this one); rarely otherwise. "No answer" is
     * also DNS, the dial and a clock off: every try is ~45 s under a wakelock, also with the VPN off.
     */
    fun retryAfter(e: Throwable, failures: Int): Long =
        if (e.message?.let { it.contains(NO_ANSWER) || it.contains(BROKEN) } == true) minOf(15 * 60L shl (failures - 1).coerceIn(0, 5), MAX_RETRY)
        else MAX_RETRY

    private const val MAX_RETRY = 6 * 3600L

    private val locks = ConcurrentHashMap<String, Mutex>()

    /**
     * Fetches and stores the subscription; a failure plans a retry, a refusal stops the schedule, a busy node is
     * asked again when it says, ever later while it keeps saying so ([busyRetry]), and counts as no failure.
     * [reschedule] is false only in the scheduled worker, which plans the next run itself.
     *
     * Until a busy node's time comes nothing asks it but the user ([byUser]: [refreshForUser]): the watchdog, the
     * worker, the LAN's switch and the others get its busy answer again from here, with what is left of the wait.
     * The user's own request is not held back, and its busy answer counts as any other.
     *
     * When the row the core runs with changed, [reload] says how the core restarts: at once ([Reload.NOW],
     * [Reload.WATCHDOG]), or ([Reload.LATER]: [RefreshTask], a rotation) only once the old credential stops working,
     * so the running connections stay (niko-r4-note.md §1).
     */
    suspend fun refresh(
        nodeId: String, reschedule: Boolean = true, reload: Reload = Reload.NOW, byUser: Boolean = false,
    ): RaySubscriptionResult =
        locks.getOrPut(nodeId) { Mutex() }.withLock {
            try {
                if (!byUser) stillBusy(nodeId)?.let { throw it }
                refreshLocked(nodeId, reload)
            } catch (e: CancellationException) {
                throw e
            } catch (e: StillBusy) {
                throw e
            } catch (e: Exception) {
                val now = System.currentTimeMillis() / 1000
                val wait = busyWait(e)
                if (wait != null) {
                    RayNodes.update(nodeId) { if (it.subscription == null) it else planBusy(it, wait, now) }
                    throw e
                }
                val network = RayChannel.network()?.key
                RayNodes.update(nodeId) {
                    if (it.subscription == null) return@update it
                    val failures = if (it.failedNetwork == network) it.failedFetches + 1 else 1
                    // each device at its own step of the backoff: not all of a node's at once after its restart
                    val at = if (refused(e)) RayNodes.STOPPED else now + Jitter.around(retryAfter(e, failures))
                    // the node no longer knows this device (404): its LAN goes with it (lan-v1 §5)
                    if (refused(e)) it.copy(
                        refreshAt = at, busyUntil = 0, busyFetches = 0, failedFetches = failures, failedNetwork = network,
                        lan = null, lanPrevious = null,
                    )
                    else it.copy(refreshAt = at, busyUntil = 0, busyFetches = 0, failedFetches = failures, failedNetwork = network)
                }
                if (refused(e)) RayLanNet.reloadIfChanged(System.currentTimeMillis() / 1000)
                throw e
            } finally {
                if (reschedule) schedule()
            }
        }

    /**
     * The busy answer of a node whose wait is not over, null when it may be asked. A fetch planned sooner than the
     * wait's end (by another network, the LAN) moves to it: the worker that came for it would come again at once.
     */
    private fun stillBusy(nodeId: String): StillBusy? {
        val now = System.currentTimeMillis() / 1000
        val left = RayNodes.get(nodeId)?.busyLeft(now)?.takeIf { it > 0 } ?: return null
        RayNodes.update(nodeId) {
            if (it.busyLeft(now) > 0 && it.refreshAt in 1 until it.busyUntil) it.copy(refreshAt = it.busyUntil) else it
        }
        return StillBusy(left)
    }

    /**
     * The subscription directly, then through the node's relays when the node does not answer (relay-v1 §2: a relay
     * forwards the subscription port; the pin and both signatures stay the node's). A refusal and busy are the node's
     * answer ([answered]) and are not asked again elsewhere. An answer that broke off is asked through each relay
     * once, as a closed port is. Returns the answer and the relay it came through.
     */
    private fun fetchDirectOrViaRelay(node: RayNode, request: JsonObject): Pair<String, String?> =
        directOrViaRelay(node, request, "subscription", ::answered) { Libcore.raycontrolFetchSubscription(it.toString()) }

    /**
     * [call] with [request] to the node, then through each of its relays (the request's host and SPA the relay's) while
     * the node does not answer; [answered] tells the node's own answer, which is not asked again elsewhere. Returns
     * the result and the relay it came through, [what] names it in the log.
     */
    internal fun <T> directOrViaRelay(
        node: RayNode, request: JsonObject, what: String, answered: (Throwable) -> Boolean, call: (JsonObject) -> T,
    ): Pair<T, String?> {
        try {
            return call(request) to null
        } catch (e: Exception) {
            if (answered(e) || node.relays.isEmpty()) throw e
            for (relay in node.relays) {
                val via = viaRelay(node, request, relay)
                try {
                    return call(via).also {
                        Logs.i("raycontrol ${node.host}: $what through relay ${relay.id} (directly: ${e.message})")
                    } to relay.id
                } catch (viaError: Exception) {
                    if (answered(viaError)) throw viaError
                    Logs.w("raycontrol ${node.host}: $what through relay ${relay.id}: ${viaError.message}")
                }
            }
            throw e
        }
    }

    /** [request] to [node] through [relay]: the request's host and SPA the relay's, the node's pin and signatures. */
    internal fun viaRelay(node: RayNode, request: JsonObject, relay: RayRelay): JsonObject = request.deepCopy().apply {
        // the relay by its address; the node's own addresses are not the relay's
        remove("addrs")
        addProperty("host", relay.host)
        add("spa", relay.spaJson(node, RayNodes.deviceKeyHex(node)))
    }

    /** The subscription request to [node], as app-attest's registration takes it too; null without a subscription. */
    internal fun requestOf(node: RayNode): JsonObject? = node.subscription?.let { request(node, it) }

    /** The subscription request to [node] (raysub.Request): its port, pin, signatures and this device's SPA. */
    private fun request(node: RayNode, info: RaySubscriptionInfo) = JsonObject().apply {
        RayNames.reach(this, node)
        addProperty("port", info.port)
        addProperty("pin", info.pin)
        addProperty("device_id", node.deviceId)
        addProperty("node_id", node.spa.nodeId)
        addProperty("ed25519", info.ed25519)
        addProperty("mldsa65", info.mldsa65)
        addProperty("last_seq", node.subSeq)
        // lan-v1 §1.1: the device's choice, once it made one; without it the node keeps the device hidden
        node.lanShow?.let { addProperty("lan", if (it) "on" else "off") }
        add("spa", node.spaJson().apply { addProperty("device_key", RayNodes.deviceKeyHex(node)) })
    }

    /**
     * The file [name] of the app's release [tag] from [node]'s mirror (app-update-v1) into [out], on the
     * subscription's way (directly, then through the node's relays); [etag] (the file's sha256 in quotes) goes on from a
     * part already in [out]. The node's 404 (it does not hold the file) is its answer, not asked through a relay.
     */
    fun appFile(node: RayNode, tag: String, name: String, out: java.io.File, etag: String, deadline: Long = 0) {
        val info = node.subscription ?: throw Exception("raycontrol node ${node.host}: its registration has no subscription")
        // the ways not tried yet: the direct one, then each relay
        var ways = 1 + node.relays.size
        directOrViaRelay(node, request(node, info), "the update's $name", { e -> refused(e) || notHeld(e) }) {
            // with a deadline (wall clock, ms) the ways not tried yet share what is left of it, the Go call stopping by
            // itself: a node that drops the direct way (its dial waits out every carrier) leaves the relays their part,
            // and the last way takes all that remains. The direct way keeps half at least: a node that answers busy
            // (429, Retry-After) is waited for there, the relays reaching the same node
            // this way counted as tried before anything can fail it: a way that ends early leaves the next its share
            val direct = ways == 1 + node.relays.size
            val sharing = ways.coerceAtLeast(1)
            ways--
            if (deadline > 0) {
                val left = deadline - System.currentTimeMillis()
                if (left <= 0) throw Exception("the update's $name: its time is up")
                val share = left / sharing
                val within = (if (direct) maxOf(share, left / 2) else share).coerceIn(1L, Int.MAX_VALUE.toLong()).toInt()
                Libcore.raycontrolAppFileWithin(it.toString(), tag, name, out.canonicalPath, etag, within)
            } else {
                Libcore.raycontrolAppFile(it.toString(), tag, name, out.canonicalPath, etag)
            }
        }
    }

    // libcore raysub.ErrAppNotHeld
    const val APP_NOT_HELD = "the node does not hold this file"

    /** Whether [e], of [appFile], is the node's answer that it does not hold the file. */
    fun notHeld(e: Throwable) = e.message?.contains(APP_NOT_HELD) == true

    private suspend fun refreshLocked(nodeId: String, reload: Reload): RaySubscriptionResult {
        val node = RayNodes.get(nodeId) ?: throw Exception("raycontrol node $nodeId was removed")
        val info = node.subscription ?: throw Exception("raycontrol node ${node.host}: its registration has no subscription")
        val (raw, viaRelay) = fetchDirectOrViaRelay(node, request(node, info))
        val result = JsonParser.parseString(raw).asJsonObject
        val payload = result.getAsJsonObject("payload")
        val now = System.currentTimeMillis() / 1000
        // rotation times are the node's: a device clock off by minutes would switch too early or too late
        val skew = result.get("clock_skew_s")?.asLong ?: 0
        val nodeNow = now + skew
        val parsed = parse(payload, node.services.associate { it.id to it.kind }, nodeNow)

        // the UI and the scheduled worker (`:bg`) may both get here: one writer across the processes
        // with the LAN shown, sooner: a revoked device leaves the others' lists, an `on` not taken yet is asked again
        // the addresses this answer keeps, for when the next fetch is due (one expiring) as for the store
        val lanPrevious = RayLanNet.previous(node, parsed.lan, now)
        val planned = minOf(
            maxOf(now + 60, nextRefresh(payload, nodeNow) - skew),
            RayLanNet.refreshBy(node.copy(lanPrevious = lanPrevious), parsed.lan, now),
            // app-attest-v1 §3.2: a day before the registration ends, so that a node fetched rarely still renews it
            // (one already within the day is the registration's own, after this fetch: not a fetch a minute)
            parsed.attest?.takeUnless { node.attestOff }?.until?.let { it - RayAttest.DAY - skew }?.takeIf { it > now } ?: Long.MAX_VALUE,
        )
        // a moment every device of the node shares (a rotation's `from`, a LAN device's switch, the clock skew
        // corrected to the second): each fetches within 15 min after it, not all in one second. The credentials of
        // `next` are stored already and switch at `from` without a fetch; the minute's retry stays a minute
        val refreshAt = if (planned > now + 120) planned + Jitter.upTo(15 * 60) else planned
        val subExpires = payload.get("expires")?.takeIf { it.isJsonPrimitive }?.asLong?.minus(skew) ?: 0
        // the user's traffic is used up (traffic-limit-v1 §4): the node answers with no profiles until the reset,
        // the rows and the selection stay as they are for then; only what the card shows and the next fetch change
        // (the answer expires by the reset, within an hour). The same for a device the node refused for its version
        // (client-min-v1 §4): no profiles and no `next`, but the app's releases and the relays, the way to update
        val refused = parsed.client?.refused == true
        if (parsed.traffic?.exhausted == true || refused) {
            val seq = payload.get("seq").asLong
            RayNodesLock.withLock {
                RayNodes.update(nodeId) { node ->
                    if (seq < node.subSeq) node
                    else node.copy(
                        subSeq = seq, refreshAt = refreshAt, busyUntil = 0, busyFetches = 0, clockSkew = skew,
                        failedFetches = 0, failedNetwork = null,
                        subUpdatedAt = now, subExpires = subExpires, traffic = parsed.traffic, note = parsed.note,
                        client = parsed.client, lan = parsed.lan, lanPrevious = RayLanNet.previous(node, parsed.lan, now),
                        appReleases = if (refused) parsed.appReleases else node.appReleases,
                        relays = if (refused) parsed.relays else node.relays,
                    )
                }
            }
            if (refused) Logs.w("raycontrol ${node.host}: the node requires Niko ${parsed.client?.niko} (this is ${RayClient.version})")
            RayLanNet.reloadIfChanged(now)
            RayNodes.get(nodeId)?.groupId?.takeIf { it > 0 }?.let { GroupManager.postReload(it) }
            return RaySubscriptionResult(
                profiles = 0, skipped = 0, clockSkew = skew,
                spaOverTcp = result.get("spa_over_tcp")?.asBoolean == true, runningChanged = false, restarted = false,
            )
        }
        val stored = RayNodesLock.withLock {
            store(nodeId, payload.get("seq").asLong, refreshAt, skew, parsed.beans, parsed.links, parsed.doh, parsed.dohPins, parsed.name)?.also {
                RayNodes.update(nodeId) { node ->
                    node.copy(
                        probe = parsed.probe, spaCarriers = parsed.carriers, busyUntil = 0, busyFetches = 0,
                        failedFetches = 0, failedNetwork = null,
                        // spa-v3 §5: the subscription's word over the package's, a rolled-back node's [2] too
                        spaVersions = parsed.spaVersions,
                        relays = parsed.relays, dnsProbeKey = parsed.dnsProbeKey, subUpdatedAt = now,
                        appReleases = parsed.appReleases, note = parsed.note, traffic = parsed.traffic,
                        client = parsed.client, subExpires = subExpires, lan = parsed.lan, lanPrevious = RayLanNet.previous(node, parsed.lan, now),
                        speed = parsed.speed,
                        // rules-v1 §5: the subscription's rules as signed, gone with a subscription that has none
                        rules = parsed.rules,
                        // app-attest-v1 §3.1: the node's word; the device's own keys (attestKeys) stay as they are
                        attest = parsed.attest,
                        // names-v1: the subscription's name and addresses; a node rolled back before v0.34.0 sends
                        // none, and the package's are kept (§8)
                        dnsName = parsed.dnsName ?: node.dnsName, subAddrs = parsed.addrs,
                    )
                }
            }
        }
        // rules-v1: the lists the rules field names, from this node, after the store and without holding it
        if (stored != null) RayNodes.get(nodeId)?.let { RayRules.syncSoon(it, request(it, info)) }
        // app-attest-v1 §3.2: the registration when due, its own task, outside the fetch
        if (stored != null) RayAttestRegistration.registerSoon(nodeId)
        // the hints are for the network this subscription was asked from: directly, the node saw its address (through
        // a relay it saw the relay's)
        if (viaRelay == null) RayChannel.network()?.let { network ->
            RayChannel.recordHints(nodeId, network, parsed.hints?.let { RayHints.fromJson(it, now) })
        }
        return finish(stored, reload, parsed, skew, spaOverTcp = result.get("spa_over_tcp")?.asBoolean == true).also {
            if (!it.restarted) RayLanNet.reloadIfChanged(now)
        }
    }

    /** What a subscription's payload gives the node and its rows ([parse]), without the network or the store. */
    data class Parsed(
        val beans: LinkedHashMap<String, AbstractBean>,
        val links: HashMap<String, RayLinks>,
        val doh: String?,
        val skipped: Int,
        val relays: List<RayRelay>,
        val dnsProbeKey: String?,
        val probe: RayProbeInfo? = null,
        val carriers: List<String>? = null,
        val hints: JsonObject? = null,
        // the node's name its admin gave it (raycontrol: the subscription's `name`), shown, null none
        val name: String? = null,
        // the app's releases the node holds (app-update-v1)
        val appReleases: List<RayAppRelease> = emptyList(),
        // what the node's owner tells its users (raycontrol v0.21.0 `note`), shown on the card, null none
        val note: String? = null,
        // the user's traffic and limit (raycontrol v0.22.0 `traffic`), null none
        val traffic: RayTraffic? = null,
        // the node's minimum app version (client-min-v1 `client`, raycontrol v0.32.0), null none
        val client: RayClientMin? = null,
        // the user's devices on the node's Yggdrasil (raycontrol v0.23.0 `lan`), null none
        val lan: RayLan? = null,
        // the pins of the DoH's key (cert-pin-v1), null none
        val dohPins: String? = null,
        // names-v1: the node's name, and its addresses (the payload's and its links' niko-ip), none before v0.34.0
        val dnsName: String? = null,
        val addrs: List<String> = emptyList(),
        // spa.versions (spa-v3 §5): [2, 3] from a node that takes v3, [2] without the field
        val spaVersions: List<Int> = listOf(2),
        // the node's speed ceilings (speed-v1 `speed`, raycontrol v0.37.2), null none
        val speed: RaySpeed? = null,
        // the payload's `rules` (rules-v1 §5), not read here: its JSON text ([rulesOf]), null none
        val rules: String? = null,
        // the payload's `attest` (app-attest-v1 §3.1), null none
        val attest: RayAttest? = null,
    )

    /**
     * How long a payload's `rules` may be to be kept, in bytes of its text: the node record holds it whole, every node
     * in one row of the settings, and a field naming 512 sets and as many rules is half of this.
     */
    const val MAX_RULES = 256 shl 10

    /**
     * The `rules` of [payload] (rules-v1 §5) as the node record keeps it: the value's JSON text without the white
     * space between its tokens, its members in the node's order and each number in the node's digits, so none passes
     * through a Double (a manifest's version may be 2^53). Null for none, for a JSON null, and for a text over
     * [MAX_RULES]. What the field means is libcore's to say (nikorules), not this code's.
     */
    fun rulesOf(payload: JsonObject): String? {
        val value = payload.get("rules")?.takeUnless { it.isJsonNull } ?: return null
        return value.toString().takeIf { it.toByteArray().size <= MAX_RULES }
    }

    /**
     * The rows of [payload] (profile key → bean and its credentials; DoH as the remote DNS; rows through the relays)
     * and what the node record takes from it; [kinds] are the node's service kinds by id, [nodeNow] the node's clock.
     */
    fun parse(payload: JsonObject, kinds: Map<Int, String>, nodeNow: Long): Parsed {
        val profiles = (payload.get("profiles") as? JsonArray ?: JsonArray()).map { it.asJsonObject }
        var skipped = 0
        val beans = LinkedHashMap<String, AbstractBean>()
        val links = HashMap<String, RayLinks>()
        var doh: String? = null
        var dohPins: String? = null
        // relays in front of the node (relay-v1 §4, a draft): a profile with `via` gets a row through each
        val relays = RayRelay.listFromJson(payload.get("relays") as? JsonArray)
        // dnsauth-v2 (raycontrol v0.15): the node's niko-server checks the hint; its links still say niko-dnsauth=v1
        // ("sign"), which old clients take as v1
        val dnsAuthV2 = ((payload.get("dnsauth") as? JsonObject)?.get("v") as? JsonArray)
            ?.any { runCatching { it.asInt }.getOrNull() == 2 } == true
        // dnsprobe-v1: the key that probes the resolvers of the node's DNS tunnels (only for a user with one)
        val dnsProbeKey = (payload.get("dns_probe") as? JsonObject)?.takeIf { it.get("v")?.asInt == 1 }
            ?.get("key")?.takeIf { it.isJsonPrimitive }?.asString
        // names-v1: the node's addresses as the links name them (niko-ip), the payload's beside them
        val linkAddrs = mutableListOf<String>()
        profiles.zip(profileKeys(profiles)).forEach { (profile, key) ->
            try {
                val pair = linksOf(profile, nodeNow)
                linkAddrs += RayNames.ofLink(pair.link) + RayNames.ofLink(pair.next)
                // DoH is not a proxy: it becomes the remote DNS while a profile of the node runs
                val kind = profile.get("svc")?.takeIf { it.isJsonPrimitive }?.asInt?.let { kinds[it] }
                if (isDoh(pair.activeLink, kind)) {
                    if (doh == null) {
                        // the pins first: a row whose list does not read is not taken without them
                        dohPins = dohPins(pair.activeLink)
                        doh = dohUrl(pair.activeLink)
                    }
                    return@forEach
                }
                // the spec's schemes only, without sent JSON (RayRows): a row that breaks it is skipped
                val bean = RayRows.parse(pair.activeLink)
                if (pair.name.isNotBlank()) bean.name = pair.name
                bean.applyDefaultValues()
                DnsTunnel.signWithHint(bean, dnsAuthV2)
                beans[key] = bean
                links[key] = pair
                // relay-names-v1 §8: the node's own line through the relay by its name where it sends one, else the
                // profile's line with the relay's address for the host, as before
                val viaLinks = viaLinksOf(profile)
                val nextViaLinks = viaLinksOf(profile.get("next") as? JsonObject)
                for (relay in viaOf(profile).mapNotNull { id -> relays.firstOrNull { it.id == id } }) {
                    val name = "${bean.name} · ${relay.id}"
                    val byName = viaLinks[relay.id]
                    val via = RayLinks(
                        name = name,
                        link = byName ?: RayRelays.viaLink(pair.link, relay) ?: continue,
                        // the same switch as the profile's: next.via_links, or via_links as it is when it has none
                        next = pair.next?.let { if (byName != null) nextViaLinks[relay.id] ?: byName else RayRelays.viaLink(it, relay) },
                        from = pair.from,
                        nextActive = pair.nextActive,
                    )
                    val viaBean = RayRows.parse(via.activeLink)
                    viaBean.name = name
                    viaBean.applyDefaultValues()
                    DnsTunnel.signWithHint(viaBean, dnsAuthV2)
                    beans[RayRelays.viaKey(key, relay.id)] = viaBean
                    links[RayRelays.viaKey(key, relay.id)] = via
                }
            } catch (e: Exception) {
                Logs.w("raycontrol subscription: profile ${profile.get("name")}: ${e.message}")
                skipped++
            }
        }
        // probe v1 only: another version is unknown to this client
        val probe = (payload.get("probe") as? JsonObject)?.let { RayProbeInfo.fromJson(it) }?.takeIf { it.v == 1 }
        // the SPA carriers the node takes (v0.10.1); none = an older node, which gets the whole ladder
        val carriers = ((payload.get("spa") as? JsonObject)?.get("carriers") as? JsonArray)
            ?.mapNotNull { runCatching { it.asString }.getOrNull() }?.takeIf { it.isNotEmpty() }
        val name = RayNode.nodeName(payload.get("name")?.takeIf { it.isJsonPrimitive }?.asString)
        val (dnsName, payloadAddrs) = RayNames.of(payload)
        val addrs = (payloadAddrs + linkAddrs).distinct()
        return Parsed(
            beans, links, doh, skipped, relays, dnsProbeKey, probe, carriers, payload.get("hints") as? JsonObject, name,
            RayAppRelease.listFromPayload(payload),
            RayNode.nodeNote(payload.get("note")?.takeIf { it.isJsonPrimitive }?.asString),
            RayTraffic.fromJson(payload.get("traffic") as? JsonObject),
            RayClientMin.fromJson(payload.get("client") as? JsonObject),
            RayLan.fromJson(payload.get("lan") as? JsonObject),
            dohPins,
            // the name only with addresses (§3)
            dnsName.takeIf { addrs.isNotEmpty() },
            addrs,
            spaVersions(payload.get("spa") as? JsonObject),
            RaySpeed.fromJson(payload.get("speed") as? JsonObject),
            rulesOf(payload),
            RayAttest.fromJson(payload.get("attest") as? JsonObject),
        )
    }

    /** After the store: the group, the core's restart where the running row changed, the result for the caller. */
    private suspend fun finish(stored: Stored?, reload: Reload, parsed: Parsed, skew: Long, spaOverTcp: Boolean): RaySubscriptionResult {
        var restarted = false
        if (stored != null) {
            if (stored.groupCreated) GroupManager.iterator { groupAdd(stored.group) }
            if (stored.groupRenamed) GroupManager.iterator { groupUpdated(stored.group) }
            GroupManager.postReload(stored.group.id)
            // a running row that is gone cannot wait: the core runs a profile that no longer exists
            when {
                !stored.runningChanged && !stored.runningGone -> {}
                // the watchdog's own restart: it keeps its backoff
                reload == Reload.WATCHDOG -> {
                    RayWatchdog.restart(currentCoroutineContext()[Job])
                    restarted = true
                }
                // a running row that is gone cannot wait: the core runs a profile that no longer exists
                reload == Reload.NOW || stored.runningGone -> {
                    SagerNet.reloadService(force = true)
                    restarted = true
                }

                else -> RayWatchdog.markStale()
            }
        }
        return RaySubscriptionResult(
            profiles = parsed.beans.size,
            skipped = parsed.skipped,
            clockSkew = skew,
            spaOverTcp = spaOverTcp,
            runningChanged = stored?.runningChanged == true,
            restarted = restarted,
        )
    }

    private class Stored(
        val group: ProxyGroup, val groupCreated: Boolean, val runningChanged: Boolean, val runningGone: Boolean,
        val groupRenamed: Boolean = false,
    )

    /**
     * Writes the profiles into the node's group (under [RayNodesLock]): a known key updates its row (the id, the
     * selection and the user's own tweaks stay), a new key adds a row, rows of keys gone are deleted. Rows the user
     * added to the group by hand stay.
     *
     * Crash safety: the rows and the node record are in two databases. The node record is written last inside the
     * rows' transaction and keeps the rows to delete as `stale:` keys until they are gone, so a crash at any point
     * leaves no row of the node unknown to it: the next refresh adds what is missing and deletes the stale rows.
     *
     * Returns null when another process already stored a newer subscription.
     */
    private fun store(
        nodeId: String, seq: Long, refreshAt: Long, skew: Long, beans: Map<String, AbstractBean>, links: Map<String, RayLinks>,
        doh: String?, dohPins: String?, name: String?,
    ): Stored? {
        val node = RayNodes.get(nodeId) ?: throw Exception("raycontrol node $nodeId was removed")
        if (seq < node.subSeq) return null
        var group = SagerDatabase.groupDao.getById(node.groupId)
        val groupCreated = group == null
        val groupName = RayNode.groupName(node.host, name)
        var groupRenamed = false
        if (group == null) {
            group = ProxyGroup(name = groupName, type = GroupType.BASIC).applyDefaultValues()
            group.userOrder = SagerDatabase.groupDao.nextOrder() ?: 1
            group.id = SagerDatabase.groupDao.createGroup(group)
        } else if (group.name != groupName && group.name == node.displayName) {
            // the node was named or renamed: its group follows, unless the user named it themselves
            group.name = groupName
            SagerDatabase.groupDao.updateGroup(group)
            groupRenamed = true
        }
        // a 1.13.0 record (no ids at all; an empty map is a subscription without profiles): that version replaced
        // the whole group, so its rows are this node's, matched by name once
        val known = node.profileIds ?: if (groupCreated) emptyMap() else legacyIds(group.id, beans)
        val rows = SagerDatabase.proxyDao.getByGroup(group.id).associateBy { it.id }
        val ids = LinkedHashMap<String, Long>()
        val changed = HashSet<Long>()
        SagerDatabase.instance.runInTransaction {
            val toUpdate = ArrayList<ProxyEntity>()
            var order = 1L
            for ((key, bean) in beans) {
                val row = known[key]?.let { rows[it] }
                if (row == null) {
                    ids[key] = SagerDatabase.proxyDao.addProxy(ProxyEntity(groupId = group.id, userOrder = order).apply { putBean(bean) })
                } else {
                    val old = row.requireBean()
                    keepUserTweaks(old, bean)
                    val beanChanged = old != bean
                    if (beanChanged) changed += row.id
                    if (beanChanged || row.userOrder != order) {
                        row.putBean(bean)
                        row.userOrder = order
                        toUpdate.add(row)
                    }
                    ids[key] = row.id
                }
                order++
            }
            if (toUpdate.isNotEmpty()) SagerDatabase.proxyDao.updateProxy(toUpdate)
            val stale = known.values.filter { it !in ids.values && it in rows }.associateBy { "stale:$it" }
            RayNodes.update(nodeId) {
                val kept = links.filterKeys { k -> k in ids }
                it.copy(
                    subSeq = seq, groupId = group.id, profileIds = ids + stale, refreshAt = refreshAt,
                    links = kept, clockSkew = skew, doh = doh, dohPins = dohPins, name = name,
                    // the names this subscription carries, remembered past it: the front serves them a while longer
                    pastNames = RayNodes.rememberNames(it.pastNames, kept, System.currentTimeMillis() / 1000),
                )
            }
        }
        val gone = known.values.filter { it !in ids.values }.mapNotNull { rows[it] }
        if (gone.isNotEmpty()) {
            SagerDatabase.proxyDao.deleteProxy(gone)
            RayNodes.update(nodeId) { it.copy(profileIds = ids) }
            changed += gone.map { it.id }
        }
        val selected = DataStore.selectedProxy
        if (selected in gone.map { it.id }) {
            // the selected service left the subscription: keep a profile of this node selected
            DataStore.selectedProxy = ids.values.firstOrNull() ?: 0L
        }
        val running = DataStore.currentProfile
        // the node's DoH is in the running config of its profile: another address, token or key pins take a restart
        val dohChanged = (node.doh != doh || node.dohPins != dohPins) && running in ids.values
        val runningChanged = selected in changed || running in changed || dohChanged
        val runningGone = gone.any { it.id == running || it.id == selected }
        return Stored(group, groupCreated, runningChanged, runningGone, groupRenamed)
    }

    private fun legacyIds(groupId: Long, beans: Map<String, AbstractBean>): Map<String, Long> {
        val rows = SagerDatabase.proxyDao.getByGroup(groupId)
        val byName = rows.groupBy { it.requireBean().name }
        val ids = HashMap<String, Long>()
        val used = HashSet<Long>()
        for ((key, bean) in beans) {
            byName[bean.name]?.firstOrNull { it.id !in used }?.let { ids[key] = it.id; used += it.id }
        }
        // the rest are stale rows of the node: keys nothing matches, so store() deletes them
        rows.filter { it.id !in used }.forEach { ids["stale:${it.id}"] = it.id }
        return ids
    }

    /**
     * The worker could not fetch at a rotation: switch the rows whose `next` is due by the node's clock to it from
     * what the last subscription carried. Returns whether the running row changed.
     */
    suspend fun applyDue(nodeId: String): Boolean {
        val node = RayNodes.get(nodeId) ?: return false
        val nodeNow = System.currentTimeMillis() / 1000 + node.clockSkew
        var running = false
        for ((key, l) in node.links) {
            if (l.next != null && !l.nextActive && nodeNow >= l.from) running = setActive(nodeId, key, true) || running
        }
        return running
    }

    /**
     * The running row of the node fails and the subscription could not be fetched: switch it to its other
     * credential, `link` ↔ `next` (niko-r4-note.md §1 p. 2). Only rows in a rotation have one. Returns whether the
     * row changed; the caller restarts the core.
     */
    suspend fun useAlternative(nodeId: String, key: String): Boolean {
        val node = RayNodes.get(nodeId) ?: return false
        val l = node.links[key] ?: return false
        if (l.next == null) return false
        // `next` is not accepted before `from` (REALITY keys): only from shortly before it, for a clock behind
        val nodeNow = System.currentTimeMillis() / 1000 + node.clockSkew
        if (!l.nextActive && nodeNow < l.from - 120) return false
        // one switch for the profile: its own row and its rows through the relays move together (relay-names-v1 §8)
        val profile = key.substringBefore(RayRelays.VIA)
        var running = false
        for ((k, other) in node.links) {
            if (k != profile && !k.startsWith(profile + RayRelays.VIA)) continue
            if (other.next == null || other.nextActive != l.nextActive) continue
            running = setActive(nodeId, k, !l.nextActive) || running
        }
        return running
    }

    /** Puts `next` ([nextActive]) or `link` into the key's row. Returns whether the running row changed. */
    private suspend fun setActive(nodeId: String, key: String, nextActive: Boolean): Boolean {
        val l = RayNodes.get(nodeId)?.links?.get(key) ?: return false
        val target = l.copy(nextActive = nextActive)
        val bean = try {
            RayRows.parse(target.activeLink)
        } catch (e: Exception) {
            null
        } ?: return false
        if (target.name.isNotBlank()) bean.name = target.name
        bean.applyDefaultValues()
        return locks.getOrPut(nodeId) { Mutex() }.withLock {
            RayNodesLock.withLock {
                val node = RayNodes.get(nodeId) ?: return@withLock false
                // a refresh meanwhile replaced the links: theirs win
                if (node.links[key] != l) return@withLock false
                val row = node.profileIds?.get(key)?.let { SagerDatabase.proxyDao.getById(it) } ?: return@withLock false
                SagerDatabase.instance.runInTransaction {
                    DnsTunnel.signAsBefore(bean, row.requireBean().dnsTunnelAuth)
                    keepUserTweaks(row.requireBean(), bean)
                    row.putBean(bean)
                    SagerDatabase.proxyDao.updateProxy(row)
                    RayNodes.update(nodeId) { it.copy(links = it.links + (key to target)) }
                }
                row.id == DataStore.selectedProxy || row.id == DataStore.currentProfile
            }
        }.also { if (it) Logs.i("raycontrol: profile $key of $nodeId now uses ${if (nextActive) "next" else "link"}") }
    }

    /** settings the user set on a profile that the subscription link does not carry */
    private fun keepUserTweaks(old: AbstractBean, new: AbstractBean) {
        new.customOutboundJson = old.customOutboundJson
        new.customConfigJson = old.customConfigJson
        new.tlsFragment = old.tlsFragment
        new.udpPrelude = old.udpPrelude
        new.udpPreludeSni = old.udpPreludeSni
        new.udpPreludeTtl = old.udpPreludeTtl
        new.udpReorderInitial = old.udpReorderInitial
    }

    /** Stable keys of the profiles: the service id, `svc#n` for its n-th profile when a service has several. */
    fun profileKeys(profiles: List<JsonObject>): List<String> {
        val seen = HashMap<String, Int>()
        return profiles.map {
            val svc = it.get("svc")?.takeIf { s -> s.isJsonPrimitive }?.asString ?: "-"
            val n = seen.merge(svc, 1, Int::plus)!!
            if (n == 1) svc else "$svc#$n"
        }
    }

    /** A DoH profile of the subscription (subscription-v1.md §4): the service kind, or the RFC 8484 path. */
    fun isDoh(link: String, kind: String?): Boolean =
        kind == "doh" || (link.startsWith("https://") && link.toHttpUrlOrNull()?.encodedPath?.startsWith("/dns-query") == true)

    /** The DoH URL to query: the link without `niko-*` parameters and the name (niko-r3-note.md §2 p. 2). */
    fun dohUrl(link: String): String {
        val url = link.toHttpUrlOrNull() ?: throw IllegalArgumentException("DoH: not a URL")
        require(url.isHttps) { "DoH: not https" }
        return url.newBuilder().apply {
            url.queryParameterNames.filter { it.startsWith("niko-") }.forEach { removeAllQueryParameters(it) }
            fragment(null)
        }.build().toString()
    }

    /**
     * The key pins of a DoH row (cert-pin-v1, `niko-pin`), null without the parameter; a list that does not read is
     * an error, as in the profile rows.
     */
    fun dohPins(link: String): String? {
        val pins = link.toHttpUrlOrNull()?.queryParameter("niko-pin")?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        require(parseCertificatePins(pins).isNotEmpty()) { "niko-pin: no pin" }
        return pins
    }

    /** rotation (R4): from `next.from` on (the node's clock), the next credential replaces the current one */
    fun currentLink(profile: JsonObject, nodeNow: Long) = linksOf(profile, nodeNow).activeLink

    /**
     * A profile's or its `next`'s lines through its relays by their names (relay-names-v1 §8, `via_links`): relay id →
     * link. Only the relays of `via` are looked up in it: an id that is not there is never read.
     */
    fun viaLinksOf(o: JsonObject?): Map<String, String> = (o?.get("via_links") as? JsonObject)?.entrySet()
        ?.mapNotNull { (id, v) -> (v as? JsonPrimitive)?.takeIf { it.isString }?.asString?.takeIf { it.isNotBlank() }?.let { id to it } }
        ?.toMap().orEmpty()

    /** The relays a profile also goes through (its `via`). */
    fun viaOf(profile: JsonObject): List<String> = (profile.get("via") as? JsonArray)
        ?.mapNotNull { runCatching { it.asString }.getOrNull()?.takeIf { id -> id.isNotBlank() } }?.distinct().orEmpty()

    fun linksOf(profile: JsonObject, nodeNow: Long): RayLinks {
        val next = profile.get("next") as? JsonObject
        val from = next?.get("from")?.asLong ?: 0
        return RayLinks(
            name = profile.get("name")?.takeIf { it.isJsonPrimitive }?.asString.orEmpty(),
            link = profile.get("link").asString,
            next = next?.get("link")?.asString,
            from = from,
            nextActive = next != null && nodeNow >= from,
        )
    }

    /**
     * When to fetch again: at the earliest rotation still ahead, or once three quarters of the subscription's life
     * have passed, so a renewed one arrives before it expires. Never sooner than a minute from now.
     */
    fun nextRefresh(payload: JsonObject, now: Long): Long {
        val issued = payload.get("issued")?.asLong ?: now
        val expires = payload.get("expires").asLong
        val renew = issued + (expires - issued) * 3 / 4
        // the relays' entries turn their passwords the same way (relay-entry-v1 §13), taken as leniently as they are read
        val entries = (payload.get("relays") as? JsonArray ?: JsonArray()).mapNotNull {
            (it as? JsonObject)?.let(RayRelay::fromJson)?.entry?.nextFrom?.takeIf { from -> from > now }
        }
        val rotation = ((payload.get("profiles") as? JsonArray ?: JsonArray()).mapNotNull {
            (it.asJsonObject.get("next") as? JsonObject)?.get("from")?.asLong?.takeIf { from -> from > now }
        } + entries).minOrNull()
        return maxOf(now + 60, minOf(renew, rotation ?: Long.MAX_VALUE))
    }

    private const val WORK_NAME = "RaycontrolSubscription"

    /**
     * At start: nodes whose fetch was never planned (imported by 1.13.0, or before their first fetch) are due now.
     */
    fun startup() {
        val now = System.currentTimeMillis() / 1000
        val due = RayNodes.list().filter { it.subscription != null && it.refreshAt == 0L }
        due.forEach { n -> RayNodes.update(n.spa.nodeId) { if (it.refreshAt == 0L) it.copy(refreshAt = now) else it } }
        if (due.isNotEmpty()) schedule()
    }

    /** Plans the next scheduled fetch for the earliest node due; none due cancels it. */
    /**
     * The service saw another network ([network], its key): a fetch that failed on a different one is due within a
     * minute and its backoff starts over there. Called from the watchdog, which limits how often per network.
     */
    fun networkChanged(network: String?) {
        val now = System.currentTimeMillis() / 1000
        // into a Wi-Fi with the LAN shown: the list anew, a revoked device's window is the refresh (lan-v1 §4.2)
        val lanDue = if (RayChannel.network()?.kind != "wifi") emptyList() else RayNodes.list().filter {
            it.lanShow == true && it.lan != null && it.refreshAt != RayNodes.STOPPED && it.refreshAt > now + 120
        }
        for (node in lanDue) {
            RayNodes.update(node.spa.nodeId) {
                if (it.refreshAt > now + 120) it.copy(refreshAt = now + maxOf(30 + (0L..30L).random(), it.busyLeft(now))) else it
            }
        }
        val due = RayNodes.list().filter {
            it.subscription != null && it.failedFetches > 0 && it.failedNetwork != network &&
                    it.refreshAt != RayNodes.STOPPED && it.refreshAt > now + 60
        }
        if (due.isEmpty()) {
            if (lanDue.isNotEmpty()) schedule()
            return
        }
        for (node in due) {
            RayNodes.update(node.spa.nodeId) {
                if (it.failedFetches == 0 || it.refreshAt == RayNodes.STOPPED) it
                // a node that answered busy since: not before its time
                else it.copy(refreshAt = now + maxOf(30 + (0L..30L).random(), it.busyLeft(now)))
            }
        }
        schedule()
    }

    fun schedule(fromWorker: Boolean = false) {
        val at = RayNodes.list().filter { it.subscription != null && it.refreshAt > 0 }.minOfOrNull { it.refreshAt }
        val manager = RemoteWorkManager.getInstance(app)
        if (at == null) {
            if (!fromWorker) manager.cancelUniqueWork(WORK_NAME)
            return
        }
        val delay = (at - System.currentTimeMillis() / 1000).coerceAtLeast(0)
        val request = OneTimeWorkRequest.Builder(RefreshTask::class.java)
            .setInitialDelay(delay, TimeUnit.SECONDS)
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
            .build()
        // REPLACE would cancel the worker that is calling this; it runs after it instead
        val policy = if (fromWorker) ExistingWorkPolicy.APPEND_OR_REPLACE else ExistingWorkPolicy.REPLACE
        manager.enqueueUniqueWork(WORK_NAME, policy, request)
    }

    class RefreshTask(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
        override suspend fun doWork(): Result {
            val now = System.currentTimeMillis() / 1000
            for (node in RayNodes.list()) {
                if (node.subscription == null || node.refreshAt <= 0 || node.refreshAt > now) continue
                try {
                    refresh(node.spa.nodeId, reschedule = false, reload = Reload.LATER)
                } catch (e: Exception) {
                    // refresh() planned the retry; a rotation due now still happens from the stored `next`
                    Logs.w("raycontrol subscription ${node.host}: ${e.message}")
                    if (applyDue(node.spa.nodeId)) RayWatchdog.markStale()
                }
            }
            // admin devices: the client key changes every 90 days (api-v1.md §6)
            for (node in RayNodes.list()) {
                if (!node.isAdmin) continue
                try {
                    RayApi.rotateIfDue(node)
                } catch (e: Exception) {
                    Logs.w("raycontrol ${node.host}: client key rotation: ${e.message}")
                }
            }
            schedule(fromWorker = true)
            return Result.success()
        }
    }

    /** One line for the user: what was imported, and a warning when the clocks disagree. */
    fun describe(context: Context, node: RayNode, r: RaySubscriptionResult) = buildString {
        // client-min-v1: refused for this version, the rows kept as they were; not "0 profiles"
        val min = RayNodes.get(node.spa.nodeId)?.client?.takeIf { it.refused && RayClient.below(it) }?.niko
        if (min != null && r.profiles == 0) {
            append(context.getString(R.string.raycontrol_sub_client_min, node.host, min))
            return@buildString
        }
        append(context.getString(R.string.raycontrol_sub_updated, node.host, r.profiles))
        if (r.skipped > 0) append(" ").append(context.getString(R.string.raycontrol_sub_skipped, r.skipped))
        if (r.clockWrong) append(" ").append(context.getString(R.string.raycontrol_clock_wrong, r.clockSkew))
    }

    /**
     * A refresh the user started: the line to show, success or failure. A closed port gets the hint that a wrong
     * clock is a likely cause; a busy node is no failure, the line says when it is asked again ([refresh] planned
     * it). [context] is the application context: the screen may be gone when this returns.
     */
    suspend fun refreshForUser(context: Context, node: RayNode): String = try {
        describe(context, node, refresh(node.spa.nodeId, byUser = true))
    } catch (e: Exception) {
        val busy = busyWait(e)
        if (busy != null) {
            Logs.i("raycontrol ${node.host}: subscription: ${e.message}")
            val left = RayNodes.get(node.spa.nodeId)?.busyLeft(System.currentTimeMillis() / 1000)?.takeIf { it > 0 }
                ?: busyBase(busy, 1)
            val (unit, count) = waitParts(left)
            context.getString(R.string.raycontrol_sub_busy, node.host, context.getString(unit, count))
        } else {
            Logs.w(e)
            buildString {
                append(context.getString(R.string.raycontrol_sub_failed, e.readableMessage))
                if (e.message?.contains(NO_ANSWER) == true) append(" ").append(context.getString(R.string.raycontrol_clock_hint))
                if (refused(e)) append(" ").append(context.getString(R.string.raycontrol_sub_reimport))
            }
        }
    }

    /** A wait of [seconds] as a line names it: the unit's string and the number, seconds under 2 min, minutes from there. */
    internal fun waitParts(seconds: Long): Pair<Int, Long> =
        if (seconds < 120) R.string.raycontrol_wait_seconds to seconds else R.string.raycontrol_wait_minutes to (seconds + 30) / 60
}
