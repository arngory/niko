package io.niko.raycontrol

import io.niko.SagerNet
import io.niko.database.DataStore
import io.niko.ktx.Logs
import io.niko.utils.DefaultNetworkListener
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull

/**
 * Keeps a connection to a raycontrol node working across credential changes (raycontrol niko-r4-note.md §1). It
 * runs in the service process while the core runs a profile of a node subscription, and checks the running profile
 * with the connection test (through the core's main outbound):
 *
 * - after a scheduled rotation the core keeps the old credential, so running connections stay ([markStale]); once
 *   the test fails the core restarts with the new one;
 * - when the test fails twice and nothing is pending, the subscription is fetched at once (it does not depend on the
 *   profile: own port, SPA, pinned key) and the core restarts if the profile changed; if the fetch fails, the
 *   profile switches to its other credential (`link` ↔ `next`), if it has one;
 * - when neither changes anything, the network does not let the profile through: the node's other profiles are
 *   probed and the core moves to the best one that works ([RayChannel.failover], setting raycontrolAutoSwitch);
 * - while the node's DoH is the remote DNS, it is asked once in [DOH_PERIOD] besides the test: a 4xx is the node's
 *   word that it no longer takes this device's token (raycontrol v0.27.0: a revoked device, the token before a
 *   rotation, the shared token after its 72 hours) and the subscription is fetched, as after two failed tests. The
 *   connection test passes all the while: DNS is the one thing that fails.
 *
 * Tests run 20 s after the start, 15 s after a network change, every 10 min, every 30 s for 3 min after a
 * rotation, and at once when the running core's connections through the node do not open, five in 30 s to three
 * places or more (libcore dialfail.go, [connectionsFailing]). Fetches after failures back off from 5 min to 1 h; the backoff starts over on a network that comes back
 * and on any start of the core except the watchdog's own restarts (those must not loop). Without a network nothing
 * is tested: a failure there says nothing about the node's credentials.
 */
object RayWatchdog {

    private const val PERIOD = 10 * 60_000L
    private const val FIRST_BACKOFF = 5 * 60_000L
    private const val STALE_MAX = 12 * 60 * 60_000L
    private const val DOH_PERIOD = 30 * 60_000L
    private const val DOH_BACKOFF_MAX = 4 * 60 * 60_000L

    private val scope = CoroutineScope(Dispatchers.Default + SupervisorJob())

    // a summary on its way (RayReport.send): a child of the loop, not waited for
    @Volatile
    private var reportJob: Job? = null
    private var job: Job? = null
    private val wake = Channel<Long>(Channel.CONFLATED)

    // the running core holds an older credential than the profile row
    @Volatile
    private var stale = false

    // when the running row turned stale: the old credential (UUID, DoH token) is accepted 2 days after the switch,
    // and a stale DoH token does not fail the connection test, so the core restarts within STALE_MAX anyway
    @Volatile
    private var staleSince = 0L

    @Volatile
    private var fastUntil = 0L

    // the service's network listener sets it; null until its first report in this run (a start without a network
    // gets none), so nothing is tested before a network is known
    @Volatile
    private var online: Boolean? = null

    // The watchdog's own restart keeps the backoff, in two steps. restart() sends the reload and sets pendingOwn
    // (30 s for the broadcast to arrive: the receiver is in this process). The service's receiver turns it into
    // ownRestart only on the branch that really restarts the core (reloadReceived); that start, or the stop for good
    // after a failed one, clears it. So the mark covers exactly one restart, however long the start takes.
    private var pendingOwn = false
    private var pendingOwnUntil = 0L
    private var ownRestart = false

    @Volatile
    private var failures = 0

    @Volatile
    private var recoverAt = 0L

    @Volatile
    private var backoff = FIRST_BACKOFF

    // when the node's DoH was last asked; 0: at the next test that passes
    @Volatile
    private var dohAskedAt = 0L

    // the fetches for a refused DoH token back off on their own: a passing test (the profile works) resets the
    // fetches for failing tests, not these. Reset by an answer of the DoH and by a start not the watchdog's own
    @Volatile
    private var dohRetryAt = 0L

    @Volatile
    private var dohBackoff = FIRST_BACKOFF

    /**
     * The core connected: [probe] tests the running profile and returns whether it works; [doh] asks the running
     * core's remote DNS once and returns the HTTP status it refused with, or 0 or less (libcore's DohCheck).
     */
    @Synchronized
    fun start(probe: suspend () -> Boolean, doh: suspend () -> Int = { 0 }) {
        job?.cancel()
        // the core just started with the current rows
        stale = false
        failures = 0
        dohAskedAt = 0L
        // a start by the user or the system (perhaps on another network) fetches without waiting
        if (!ownRestart) {
            recoverAt = 0
            backoff = FIRST_BACKOFF
            dohRetryAt = 0
            dohBackoff = FIRST_BACKOFF
        }
        ownRestart = false
        RayBrutal.reset()
        job = scope.launch { loop(probe, doh) }
    }

    /** The core stops; [final]: the service stops for good, so no start that follows is the watchdog's. */
    @Synchronized
    fun stop(final: Boolean = false) {
        if (final) {
            ownRestart = false
            pendingOwn = false
        }
        // the summary on its way is the loop's child: it goes with it
        job?.cancel()
        job = null
        // the listener stops with the service: what it reported may be stale at the next start
        online = null
    }

    /**
     * A run of the service begins (before its network listener registers): what the listener of the previous run
     * reported, perhaps after [stop], does not count.
     */
    fun beginRun() {
        online = null
    }

    /**
     * Restarts the core as the watchdog's own restart. [caller] is the job of the coroutine asking (call it as
     * `restart(currentCoroutineContext()[Job])` from the watchdog's own coroutine): a fetch that returns after its
     * watchdog run was stopped, perhaps with a new run started meanwhile, restarts nothing.
     */
    @Synchronized
    fun restart(caller: Job?) {
        if (caller == null || caller !== job || !caller.isActive) return
        pendingOwn = true
        pendingOwnUntil = System.currentTimeMillis() + 30_000L
        SagerNet.reloadService(force = true)
    }

    /**
     * The service received a reload; [restarts]: it restarts the core now. Only then the mark is decided: ours if a
     * restart of ours is pending, else not (a restart by someone else). A reload that restarts nothing (selector
     * switch, a service busy stopping or starting) drops only what is pending and leaves a mark for a restart
     * already under way.
     */
    @Synchronized
    fun reloadReceived(restarts: Boolean) {
        if (restarts) ownRestart = pendingOwn && System.currentTimeMillis() < pendingOwnUntil
        pendingOwn = false
    }

    /** A test in [delayMs]. */
    fun poke(delayMs: Long) {
        wake.trySend(delayMs)
    }

    /**
     * The running core's connections through the node's outbound do not open, many in a short while to more than one
     * place (libcore dialfail.go, at most once in 2 min): the profile is tested at once, as after its own failures.
     * Without a network nothing is tested (a failure there says nothing about the node).
     */
    fun connectionsFailing() {
        if (online == false) return
        io.niko.utils.Stats.event("watchdog", mapOf("action" to "connections_failing"))
        poke(Jitter.upTo(2_000L))
    }

    /**
     * The default network appeared or went away (the service's network listener). The first report of a run only
     * sets the state and schedules a test ([start] decided about the backoff); a network that comes back within the
     * run starts the backoff over.
     */
    fun network(available: Boolean) {
        val before = online
        if (available == before) return
        online = available
        when {
            before == false && available -> networkChanged()
            before == null && available -> poke(15_000L + Jitter.upTo(15_000L))
        }
    }

    /**
     * Another network: what failed on the old one says nothing here, test soon and fetch without waiting. A network
     * that flaps (A, B, A within minutes) starts the backoff over at most once per [RESET_PER_NETWORK] each, or the
     * recovery (a subscription fetch and test cores) would run every few minutes.
     */
    fun networkChanged() {
        val now = System.currentTimeMillis()
        val key = RayChannel.network()?.key
        val last = key?.let { lastReset[it] } ?: 0L
        // the running DNS tunnels' resolvers may be the network's before: the next step compares
        dnsRecheck = true
        if (key == null || now - last >= RESET_PER_NETWORK) {
            key?.let { lastReset[it] = now }
            failures = 0
            recoverAt = 0
            backoff = FIRST_BACKOFF
            // a subscription that failed on another network is tried here soon; a network that flaps does not
            // start its backoff over more often either (P2, P7)
            RaySubscription.networkChanged(key)
        }
        poke(15_000L + Jitter.upTo(15_000L))
    }

    @Volatile
    private var dnsRecheck = false

    /** A DNS tunnel's resolver was picked anew on this network: the next step compares with what the core runs. */
    fun dnsChanged() {
        dnsRecheck = true
        poke(5_000L)
    }

    // network key → when its arrival last started the backoff over
    private val lastReset = java.util.concurrent.ConcurrentHashMap<String, Long>()
    private const val RESET_PER_NETWORK = 30 * 60_000L

    /** A rotation changed the running row without a restart: restart once the old credential fails. */
    fun markStale() {
        if (!stale) staleSince = System.currentTimeMillis()
        stale = true
        fastUntil = System.currentTimeMillis() + 3 * 60_000L
        poke(15_000L + Jitter.upTo(15_000L))
    }

    private suspend fun loop(probe: suspend () -> Boolean, doh: suspend () -> Int) {
        var wait = 20_000L
        while (true) {
            // a poke sets a new delay; the test runs when the delay passes without one
            val poked = withTimeoutOrNull(wait) { wake.receive() }
            wait = poked ?: try {
                step(probe, doh)
            } catch (e: CancellationException) {
                // the run was stopped (a restart, the service stopping): not an error
                throw e
            } catch (e: Exception) {
                Logs.w(e)
                PERIOD
            }
        }
    }

    private suspend fun step(probe: suspend () -> Boolean, doh: suspend () -> Int): Long {
        // without network callbacks (fallback) the state is unknown: test anyway
        if (online != true && !DefaultNetworkListener.fallback) return PERIOD
        // Doze: the device sleeps and so may the channel; a test now would only wake the radio (P1)
        if (SagerNet.power.isDeviceIdleMode) return PERIOD
        // a DNS tunnel left to the client runs with another network's resolvers (its own, a pick, masterdns's list):
        // a restart takes this one's before a test blames them
        if (dnsRecheck) {
            dnsRecheck = false
            if (RayDnsResolvers.runningStale()) {
                Logs.i("raycontrol: the DNS tunnel's resolvers are another network's, restarting with this one's")
                io.niko.utils.Stats.event("watchdog", mapOf("action" to "dns_resolvers"))
                restart(currentCoroutineContext()[Job])
                return PERIOD
            }
        }
        // stale without an owner: the running row left the subscription; the core still runs it
        val owner = RayNodes.ownerOf(DataStore.currentProfile)
        if (owner == null && !stale) return PERIOD
        val now = System.currentTimeMillis()
        val ok = probe()
        // stopped meanwhile (a restart): this result belongs to the old core
        currentCoroutineContext().ensureActive()
        if (ok) {
            failures = 0
            backoff = FIRST_BACKOFF
            // Brutal by measurement: this network measured once a day, the rate's ack watched (RayBrutal)
            owner?.let { (node, key) ->
                try {
                    RayBrutal.afterTest(node, key, currentCoroutineContext()[Job])
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    Logs.w("raycontrol ${node.host}: Brutal: ${e.message}")
                }
                // the anonymous summary of this network, with consent, once a day (RayReport): on its own, so a
                // direct path that does not answer never holds the next connection test, and a child of this loop,
                // so a stop or restart that cancels the loop (also during a long Brutal measurement) cancels it
                val loop = currentCoroutineContext()
                loop.ensureActive()
                if (reportJob?.isActive != true) reportJob = CoroutineScope(loop).launch {
                    try {
                        RayReport.send(node)
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        Logs.w("raycontrol ${node.host}: summary: ${e.message}")
                    }
                }
            }
            // the node's DoH: the connection test passes with a token the node refuses, DNS alone fails
            owner?.let { (node, _) ->
                if (node.doh != null && now - dohAskedAt >= DOH_PERIOD) {
                    dohAskedAt = now
                    val code = doh()
                    currentCoroutineContext().ensureActive()
                    if (code == 0) {
                        dohRetryAt = 0
                        dohBackoff = FIRST_BACKOFF
                    } else if (dohRefused(code)) {
                        Logs.i("raycontrol ${node.host}: the node's DoH refuses this device's token (HTTP $code)")
                        if (now >= dohRetryAt) {
                            dohRetryAt = now + Jitter.around(dohBackoff)
                            dohBackoff = minOf(dohBackoff * 2, DOH_BACKOFF_MAX)
                            Logs.i("raycontrol ${node.host}: fetching the subscription for a new DoH token")
                        io.niko.utils.Stats.event("watchdog", mapOf("action" to "doh_token"))
                            if (refetch(node)) return 60_000L
                        }
                    }
                }
            }
            if (stale && now - staleSince > STALE_MAX) {
                // the old credential still works but not for long (raycontrol R4-1: 2 days after the switch)
                Logs.i("raycontrol: restarting with the new credential before the old one expires")
                io.niko.utils.Stats.event("watchdog", mapOf("action" to "credential"))
                stale = false
                restart(currentCoroutineContext()[Job])
                return PERIOD
            }
            return if (now < fastUntil) 30_000L else PERIOD
        }
        failures++
        if (stale) {
            // the old credential stopped working: the row already holds the new one
            Logs.i("raycontrol: the running credential fails, restarting with the stored one")
            io.niko.utils.Stats.event("watchdog", mapOf("action" to "credential"))
            stale = false
            restart(currentCoroutineContext()[Job])
            return PERIOD
        }
        val (node, key) = owner ?: return PERIOD
        if (failures < 2) return 15_000L
        if (now < recoverAt) return minOf(PERIOD, recoverAt - now)
        // each device at its own step: a NAT's devices recovering together do not fetch together
        recoverAt = now + Jitter.around(backoff)
        backoff = minOf(backoff * 2, 60 * 60_000L)
        recover(node, key)
        return 60_000L
    }

    /**
     * The recovery waits for a busy node's subscription instead of going on by itself: only at its first busy answer
     * in a row ([busyInARow], RayNode.busyFetches). From the second on it goes on as after a fetch that failed (the
     * other credential, another profile or peer, the restart): a credential that died and a node that keeps saying
     * busy must not leave the user without a connection. Its fetches stay paced all the same (RaySubscription.refresh).
     */
    internal fun waitsForBusy(e: Throwable, busyInARow: Int) = RaySubscription.busyWait(e) != null && busyInARow < 2

    /** A 4xx from the node's DoH: the node does not take the token the running config carries (raycontrol v0.27.0). */
    internal fun dohRefused(code: Int) = code in 400..499

    /** Fetches the node's subscription for a refused DoH token. Returns whether the core restarts with new rows. */
    private suspend fun refetch(node: RayNode): Boolean = try {
        // restarts the core itself (as ours) when the running config changed: a new DoH token does
        RaySubscription.refresh(node.spa.nodeId, reload = RaySubscription.Reload.WATCHDOG).restarted
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        Logs.w("raycontrol ${node.host}: subscription: ${e.message}")
        false
    }

    private suspend fun recover(node: RayNode, key: String) {
        val nodeId = node.spa.nodeId
        Logs.i("raycontrol ${node.host}: the profile does not work, fetching the subscription")
        io.niko.utils.Stats.event("watchdog", mapOf("action" to "recover"))
        val restarted = try {
            // restarts the core itself (as ours) when the running row changed
            RaySubscription.refresh(nodeId, reload = RaySubscription.Reload.WATCHDOG).restarted
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            Logs.w("raycontrol ${node.host}: subscription: ${e.message}")
            // a node busy for the first time: its subscription comes within a minute or two by the schedule (which
            // marks a changed row stale for the restart here), so nothing is tried on its word and the core runs on.
            // One that keeps saying busy is a fetch that failed: what follows asks the node nothing
            if (waitsForBusy(e, RayNodes.get(nodeId)?.busyFetches ?: 0)) return
            if (RaySubscription.useAlternative(nodeId, key)) {
                restart(currentCoroutineContext()[Job])
                return
            }
            false
        }
        // a restart with changed rows is tested first
        if (restarted) return
        // the credentials are current and the profile still fails: this network does not let it through. The
        // refresh may have changed the node's rows: its current record and the running row's key
        val current = RayNodes.get(nodeId) ?: return
        val currentKey = current.profileIds?.entries?.firstOrNull { it.value == DataStore.currentProfile }?.key ?: return
        // both change the path on their own: only with automatic switching on
        if (!DataStore.raycontrolAutoSwitch) return
        // a Yggdrasil profile tries the node's public peers once on this network before another profile (R4-18)
        if (RayChannel.tryYggVia(current, currentKey)) {
            Logs.i("raycontrol ${current.host}: the direct Yggdrasil peer fails here, adding the node's public peers")
            io.niko.utils.Stats.event("watchdog", mapOf("action" to "ygg_peers"))
            restart(currentCoroutineContext()[Job])
            return
        }
        switchProfile(current, currentKey)
    }

    /** Moves to the node's best profile that works on this network (RayChannel.failover), if one does. */
    private suspend fun switchProfile(node: RayNode, key: String) {
        val failedId = node.profileIds?.get(key) ?: return
        val best = RayChannel.failover(node, key) ?: run {
            Logs.w("raycontrol ${node.host}: no other profile of the node works on this network")
            io.niko.utils.Stats.event("watchdog", mapOf("action" to "no_alternative"))
            return
        }
        currentCoroutineContext().ensureActive()
        val id = node.profileIds?.get(best) ?: return
        // the user picked another profile meanwhile: theirs stands
        if (DataStore.selectedProxy != failedId) return
        Logs.i("raycontrol ${node.host}: switching from $key to $best, which works on this network")
        io.niko.utils.Stats.event("watchdog", mapOf("action" to "switch"))
        DataStore.selectedProxy = id
        restart(currentCoroutineContext()[Job])
    }
}
