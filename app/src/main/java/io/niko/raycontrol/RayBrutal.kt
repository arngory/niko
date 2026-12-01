package io.niko.raycontrol

import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.database.DataStore
import io.niko.database.SagerDatabase
import io.niko.fmt.hysteria.HysteriaBean
import io.niko.ktx.Logs
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import libcore.Libcore
import java.util.concurrent.ConcurrentHashMap
import kotlin.math.abs
import kotlin.math.max

/**
 * Brutal rates of a node's Hysteria2 profiles on one network (kbit/s, 0 = BBR for that direction); [lowered]: how
 * often the ack rate lowered the download rate since the measurement; [mobileClass]: the network's class the share
 * was taken for (ChannelNetwork.mobileClass), null a record from before speed-v1, which counts for no class.
 */
data class BrutalRates(val at: Long, val downKbps: Long, val upKbps: Long, val lowered: Int = 0, val mobileClass: Boolean? = null) {
    val any get() = downKbps > 0 || upKbps > 0

    /** The same rates, whenever measured. */
    fun sameRates(other: BrutalRates?) = downKbps == (other?.downKbps ?: 0) && upKbps == (other?.upKbps ?: 0)

    /**
     * Close enough to [other] (null: BBR) that a restart of the core for the difference is not worth its broken
     * connections: within 20 % each direction, BBR only where both are BBR (P3).
     */
    fun closeTo(other: BrutalRates?): Boolean {
        fun close(a: Long, b: Long) = if (a == 0L || b == 0L) a == b else abs(a - b) <= max(a, b) / 5
        return close(downKbps, other?.downKbps ?: 0) && close(upKbps, other?.upKbps ?: 0)
    }

    fun toJson() = JsonObject().apply {
        addProperty("at", at)
        addProperty("down_kbps", downKbps)
        addProperty("up_kbps", upKbps)
        if (lowered > 0) addProperty("lowered", lowered)
        mobileClass?.let { addProperty("mobile_class", it) }
    }

    companion object {
        fun fromJson(o: JsonObject) = BrutalRates(
            o.get("at").asLong, o.get("down_kbps")?.asLong ?: 0, o.get("up_kbps")?.asLong ?: 0, o.get("lowered")?.asInt ?: 0,
            o.get("mobile_class")?.takeIf { it.isJsonPrimitive }?.asBoolean,
        )
    }
}

/**
 * Brutal for a raycontrol node's Hysteria2 by measurement (setting raycontrolBrutal, off by default): the channel
 * is measured directly (probe-v1: down, up, the UDP echo), once a day per network; the profile then declares a
 * share of what got through, each direction apart (a mobile network gives a smaller share: its capacity moves; mobile
 * as speed-v1 counts it, ChannelNetwork.mobileClass), and never more than the ceilings the node sends for the
 * profile's service (speed-v1 `speed.hy2`).
 * Without a measurement for this network, or when UDP does not pass well, the core keeps BBR. The config declares
 * the rates of the network it was built on: on another network, or when they change, the core restarts with the
 * right ones. While a rate is in use, the node's view of this device's own Hysteria2 session (link `own`,
 * niko-server v0.7.0; the address's median before) shows whether the path takes it: an ack rate under 0.9 twice in
 * a row lowers the download rate. The user's measurement on the node's card ([adjust], speed-v1 §3.2) measures anew
 * whatever the day's one said, and sets naive's receive windows besides.
 */
object RayBrutal {

    private const val ACK_MIN = 0.9
    private const val LOWER = 0.75
    private const val LINK_EVERY_EARLY = 5 * 60L
    private const val LINK_EVERY = 30 * 60L
    private const val EARLY = 15 * 60L

    // a measurement that could not run (the node's probe slot busy, no answer): tried again after this long
    private const val RETRY = 3600L

    // node ID and row key (appliedKey) → the rates the running config declares for that Hysteria2 row (null: BBR)
    private val applied = ConcurrentHashMap<String, Applied>()

    private fun appliedKey(nodeId: String, key: String) = "$nodeId/$key"

    /**
     * The service of a row Brutal may run on, by its key (svc, svc#n): null for a row through a relay (svc#via-…), whose
     * path may be narrower than the direct one measured (BBR until it is measured through the relay), a stale row and
     * anything else.
     */
    fun brutalSvc(key: String?): Int? {
        if (key == null || key.startsWith("stale:") || RayRelays.relayOfKey(key) != null) return null
        return key.substringBefore('#').toIntOrNull()
    }

    /**
     * The row key the config's Brutal goes to for a hop: only the hop that is the running profile ([currentId], the
     * one the watchdog measures and watches), dials the node itself ([entry]: the chain's last hop, no detour through a
     * group's front proxy) and is a direct row of [node] ([owner], RayNodes.ownerOf of the hop), and that no routing
     * rule names ([ruleNamed]: a rule keeps its outbound when the selector moves to another profile without a new
     * config, and the watchdog follows that one). null, BBR, for every other Hysteria2 hop (a chain's, a group's other
     * members, a rule's outbound, a profile not of the subscription): no watchdog follows it to another network.
     */
    fun hopKey(
        hopId: Long, currentId: Long, node: RayNode, owner: Pair<RayNode, String>?, entry: Boolean = true, ruleNamed: Boolean = false,
    ): String? {
        if (hopId != currentId || !entry || ruleNamed || owner == null || owner.first.spa.nodeId != node.spa.nodeId) return null
        return owner.second.takeIf { brutalSvc(it) != null }
    }

    /** A config with notes is being built: what an earlier one declared does not run any more. */
    fun clearApplied() = applied.clear()

    private data class Applied(val rates: BrutalRates?)

    private val retryAt = ConcurrentHashMap<String, Long>()

    // per watchdog run: when it started, the last link call, low ack rates in a row
    @Volatile
    private var runStart = 0L

    @Volatile
    private var lastLink = 0L

    @Volatile
    private var strikes = 0

    /** A run of the core began: its link watch starts over. */
    fun reset() {
        runStart = System.currentTimeMillis() / 1000
        lastLink = 0
        strikes = 0
    }

    /**
     * The rates a config should declare for [node]'s Hysteria2 row [key] on [network] (a row through a relay: BBR,
     * [brutalSvc]): measured, within the node's ceilings for its service ([capped]), not all zero; null is BBR. A
     * measurement older than a day (up to a week) still counts until a new one replaces it (P3): the core keeps its
     * rate instead of a restart to BBR and another one after the measurement. Roaming: BBR, nothing is measured there.
     */
    fun ratesFor(node: RayNode, network: ChannelNetwork?, key: String): BrutalRates? {
        val svc = brutalSvc(key) ?: return null
        if (!DataStore.raycontrolBrutal || network == null || network.roaming) return null
        return RayChannel.brutalRates(node.spa.nodeId, network, RayChannel.BRUTAL_KEPT)?.let { capped(it, node.speed, svc) }?.takeIf { it.any }
    }

    /**
     * [rates] within the ceilings of [speed] for service [svc] (RaySpeed.ceiling), each direction apart: Brutal sends
     * at its rate whatever is lost, so it never declares more than the node sends (client_down_max) or takes
     * (client_up_max). A direction under 1 Mbit/s after it is BBR (0), as a measurement's. No ceiling known: [rates].
     */
    fun capped(rates: BrutalRates, speed: RaySpeed?, svc: Int): BrutalRates {
        val ceiling = speed?.ceiling(svc) ?: return rates
        fun cap(kbps: Long, mbps: Long?): Long {
            if (kbps <= 0 || mbps == null) return kbps
            return minOf(kbps, RaySpeed.kbps(mbps)).takeIf { it >= 1000 } ?: 0
        }
        return rates.copy(downKbps = cap(rates.downKbps, ceiling.downMbps), upKbps = cap(rates.upKbps, ceiling.upMbps))
    }

    /** The main config was built with [rates] (null: BBR) for [node]'s Hysteria2 row [key]. */
    fun noteApplied(node: RayNode, key: String, rates: BrutalRates?) {
        applied[appliedKey(node.spa.nodeId, key)] = Applied(rates)
    }

    /**
     * After a test that passed, from the watchdog: restarts the core when it declares other rates than this network
     * wants, measures this network once a day, and watches the ack rate of the declared one. [caller] is the
     * watchdog's job (its restart).
     */
    suspend fun afterTest(node: RayNode, key: String, caller: Job?) {
        val id = node.profileIds?.get(key) ?: return
        val bean = SagerDatabase.proxyDao.getById(id)?.requireBean() as? HysteriaBean ?: return
        // the config sets rates for Hysteria2 only
        if (bean.protocolVersion != 2) return
        val nodeId = node.spa.nodeId
        val network = RayChannel.network()
        val declared = applied[appliedKey(nodeId, key)]
        val now = System.currentTimeMillis() / 1000
        // a day old or a new network: measure first, then restart at most once for what it says (P3)
        val measuring = DataStore.raycontrolBrutal && network != null && !network.roaming && node.probe != null &&
                node.subscription != null && RayChannel.brutalRates(nodeId, network) == null
        if (measuring && now >= (retryAt[network!!.key] ?: 0)) {
            when (val m = measure(node, network, now, deep = false)) {
                is Measurement.Done -> {
                    RayChannel.recordBrutal(nodeId, network, m.rates)
                    Logs.i("raycontrol ${node.host}: Brutal on this network: down ${m.rates.downKbps} kbit/s, up ${m.rates.upKbps} kbit/s")
                }
                // the node's Retry-After when longer than an hour (the day's volume spent)
                is Measurement.Later -> max(RETRY, m.retryAfter).let { wait -> retryAt[network.key] = now + wait + Jitter.upTo(wait / 2) }
            }
        }
        val wanted = ratesFor(node, network, key)
        if (declared != null && restartFor(declared.rates, wanted, brutalSvc(key)?.let { node.speed?.ceiling(it) })) {
            Logs.i("raycontrol ${node.host}: the Brutal rates of the running core are not this network's, restarting")
            RayWatchdog.restart(caller)
            return
        }
        if (!DataStore.raycontrolBrutal || network == null) return
        val known = RayChannel.brutalRates(nodeId, network, RayChannel.BRUTAL_KEPT) ?: return
        val inUse = declared?.rates ?: return
        val every = if (now - runStart < EARLY) LINK_EVERY_EARLY else LINK_EVERY
        if (now - lastLink < every) return
        lastLink = now
        val ack = ackRate(node, key, inUse) ?: return
        if (ack >= ACK_MIN) {
            strikes = 0
            return
        }
        if (++strikes < 2) return
        strikes = 0
        // the measurement's time stays: the rate is measured again a day after it, not a day after lowering. A second
        // lowering since the measurement means the path does not hold a fixed rate: BBR for the rest of the day, not
        // a restart every ten minutes (P3)
        val lowered = known.lowered + 1
        val downKbps = if (lowered >= 2) 0 else (inUse.downKbps * LOWER).toLong().takeIf { it >= 1000 } ?: 0
        val lower = known.copy(downKbps = downKbps, lowered = lowered)
        RayChannel.recordBrutal(nodeId, network, lower)
        Logs.i("raycontrol ${node.host}: ack rate $ack under $ACK_MIN: download rate ${inUse.downKbps} → ${lower.downKbps} kbit/s")
        RayWatchdog.restart(caller)
    }

    /**
     * Whether a core declaring [declared] (null: BBR) restarts for [wanted]. At once where a declared direction is now
     * BBR, over the service's [ceiling], or over the new rate by more than 10 %: Brutal sends whatever is lost. A rate
     * a little lower (a day's measurement moves) keeps the core and its connections; otherwise closeTo's 20 % (P3).
     */
    fun restartFor(declared: BrutalRates?, wanted: BrutalRates?, ceiling: RaySpeedCeiling? = null): Boolean {
        fun over(declaredKbps: Long, wantedKbps: Long, ceilingMbps: Long?) = declaredKbps > 0 && (wantedKbps == 0L ||
                (ceilingMbps != null && declaredKbps > RaySpeed.kbps(ceilingMbps)) || declaredKbps * 10 > wantedKbps * 11)
        if (declared != null && (over(declared.downKbps, wanted?.downKbps ?: 0, ceiling?.downMbps) ||
                    over(declared.upKbps, wanted?.upKbps ?: 0, ceiling?.upMbps))
        ) return true
        return !(declared?.closeTo(wanted) ?: (wanted == null))
    }

    /**
     * What a measurement gave: rates (zeros: BBR for the day) and what was measured ([channel]), or try again later
     * ([status] the node's refusal, 0 none; [error] why it did not run, redacted).
     */
    sealed class Measurement {
        class Done(val rates: BrutalRates, val channel: Channel) : Measurement()
        class Later(val retryAfter: Long, val status: Int = 0, val error: String? = null) : Measurement()
    }

    /**
     * The channel as measured directly: down and up (kbit/s, null: that step failed), the echo's loss (%, null: no
     * echo) and the round trip (ms: the echo's mean, else the server's TCP RTT of the download; null none).
     */
    data class Channel(val downKbps: Long, val upKbps: Long?, val lossPct: Double?, val rttMs: Double?)

    /** A direct probe request to [node]'s subscription endpoint (libcore RaycontrolProbe), steps to be added. */
    fun request(node: RayNode) = JsonObject().apply {
        val sub = node.subscription!!
        RayNames.reach(this, node)
        addProperty("port", sub.port)
        addProperty("pin", sub.pin)
        addProperty("device_id", node.deviceId)
        add("spa", node.spaJson().apply { addProperty("device_key", RayNodes.deviceKeyHex(node)) })
    }

    /**
     * Direct down, up and echo: the share of what got through, zeros (BBR for the day) when UDP does not pass well,
     * [Measurement.Later] when the measurement could not run (the node's probe slot busy, the day's volume spent, no
     * answer). The size follows the network's price: 6 MiB where it is metered (a phone's hotspot as well), 24 MiB
     * where not (P4); [deep], the user's measurement, takes more: 24 MiB and 160 MiB, a fast path's download still
     * past its first second (a node's probe-v1 takes 1 GiB a device a UTC day).
     */
    fun measure(node: RayNode, network: ChannelNetwork, now: Long, deep: Boolean): Measurement {
        // roaming is paid as metered, whatever the network says
        val metered = network.metered || network.roaming
        val r = request(node).apply {
            addProperty("down_bytes", if (deep) (if (metered) 16L shl 20 else 128L shl 20) else if (metered) 4L shl 20 else 16L shl 20)
            addProperty("up_bytes", if (deep) (if (metered) 8L shl 20 else 32L shl 20) else if (metered) 2L shl 20 else 8L shl 20)
            if (node.probe?.udp == true) {
                addProperty("echo_count", 50)
                addProperty("echo_size", 1200)
            }
            addProperty("window_ms", 10_000)
        }
        val o = try {
            JsonParser.parseString(Libcore.raycontrolProbe(r.toString())).asJsonObject
        } catch (e: Exception) {
            Logs.w("raycontrol ${node.host}: channel measurement: ${e.message}")
            return Measurement.Later(0, error = RayDiagnostics.redact(e.message ?: e.javaClass.simpleName, node.host))
        }
        return measurement(o, now, network.mobileClass) { RayDiagnostics.redact(it, node.host) }
    }

    /**
     * What libcore's RaycontrolProbe answer [o] (down, up, echo) measured at [now] gives, on a network of the class
     * [mobile]; [redact] takes the node's address out of an error.
     */
    fun measurement(o: JsonObject, now: Long, mobile: Boolean, redact: (String) -> String = { it }): Measurement {
        val down = o.getAsJsonObject("down")
        val up = o.getAsJsonObject("up")
        val echo = o.getAsJsonObject("echo")
        val steps = listOfNotNull(down, up, echo)
        // a refused step (4xx) ended the measurement in the core: try again after the node's Retry-After
        if (steps.any { it.get("status")?.asInt?.let { s -> s in 400..499 } == true }) {
            val refused = steps.first { it.get("status")?.asInt?.let { s -> s in 400..499 } == true }
            return Measurement.Later(steps.maxOfOrNull { it.get("retry_after")?.asLong ?: 0 } ?: 0, refused.get("status").asInt)
        }
        if (down?.get("ok")?.asBoolean != true) {
            return Measurement.Later(0, error = down?.get("error")?.takeIf { it.isJsonPrimitive }?.asString?.let(redact))
        }
        val sent = echo?.get("sent")?.asInt ?: 0
        val echoOk = echo?.get("ok")?.asBoolean == true
        val lossPct = if (sent > 0) (echo?.get("lost")?.asInt ?: 0) * 100.0 / sent else 100.0
        val upKbps = up?.takeIf { it.get("ok")?.asBoolean == true }?.get("kbps")?.asLong
        val downKbps = down.get("kbps")?.asLong ?: 0
        val echoRtt = echo?.takeIf { echoOk && (it.get("received")?.asInt ?: 0) > 0 }?.get("rtt_avg_ms")?.asDouble?.takeIf { it > 0 }
        // the node's TCP_INFO of the download (its Probe-Result trailer, libcore's down.server)
        val tcpRtt = (down.get("server") as? JsonObject)?.get("rtt_us")?.takeIf { it.isJsonPrimitive }
            ?.let { runCatching { it.asDouble }.getOrNull() }?.takeIf { it > 0 }?.div(1000)
        val channel = Channel(downKbps, upKbps, lossPct.takeIf { echo != null }, echoRtt ?: tcpRtt)
        return Measurement.Done(rates(now, channel, echoOk, mobile), channel)
    }

    /**
     * Brutal's rates from a [channel] measured at [now]: the share of each direction, 0.7 on a mobile network
     * ([mobile], ChannelNetwork.mobileClass) and 0.85 on the rest; zeros (BBR) where the echo did not pass or lost
     * over 20 %: Brutal sends at its rate regardless of loss, where UDP is lossy or blocked it only adds to it.
     */
    fun rates(now: Long, channel: Channel, echoOk: Boolean, mobile: Boolean): BrutalRates {
        if (!echoOk || (channel.lossPct ?: 100.0) > 20) return BrutalRates(now, 0, 0, mobileClass = mobile)
        val share = if (mobile) 0.7 else 0.85
        fun rate(kbps: Long?) = ((kbps ?: 0) * share).toLong().takeIf { it >= 1000 } ?: 0
        return BrutalRates(now, rate(channel.downKbps), rate(channel.upKbps), mobileClass = mobile)
    }

    /**
     * What the user's measurement ([adjust]) did on [network], the one it ran on: the measurement, and naive's window
     * set from it (null: none). A dialog that joined it after the phone moved to another network says so.
     */
    class Adjusted(val measurement: Measurement, val naiveWindow: Long?, val network: ChannelNetwork) {
        /** Measured on [current], the network the phone is on now. */
        fun on(current: ChannelNetwork?) = current != null && current.key == network.key
    }

    // the user's measurements by node: one at a time, on past a dialog closed (SingleFlight)
    private val adjusting = SingleFlight<Adjusted>(CoroutineScope(SupervisorJob() + Dispatchers.IO))

    /** The user's measurement of [node] running now, joined; null none (nothing is started). */
    fun joinAdjust(node: RayNode): SingleFlight.Run<Adjusted>? = adjusting.join(node.spa.nodeId)

    /**
     * [adjust] once at a time for a node: a call while one runs joins it, and closing the dialog that waits for it
     * leaves it going (libcore's probe blocks); its result is the one both wait for.
     */
    fun adjustOnce(node: RayNode, network: ChannelNetwork): SingleFlight.Run<Adjusted> =
        adjusting.run(node.spa.nodeId) { adjust(node, network) }

    /**
     * The user's measurement on the node's card (speed-v1 §3.2, "Measure the channel and adjust"): the channel
     * measured directly as the day's one, deeper, whenever that one was; Brutal's rates of this network from it (used
     * where the setting is on, within the node's ceilings) and naive's receive window from its speed and RTT. Both take
     * effect with the next config. A measurement that could not run keeps what was there.
     */
    fun adjust(node: RayNode, network: ChannelNetwork): Adjusted {
        val now = System.currentTimeMillis() / 1000
        val m = measure(node, network, now, deep = true)
        if (m !is Measurement.Done) return Adjusted(m, null, network)
        val nodeId = node.spa.nodeId
        RayChannel.recordBrutal(nodeId, network, m.rates)
        retryAt.remove(network.key)
        val window = m.channel.rttMs?.takeIf { m.channel.downKbps > 0 }?.let { RayNaiveWindow.of(m.channel.downKbps, it, network.mobileClass) }
        // no RTT this time: the default, not an older measurement's
        RayChannel.recordNaiveWindow(nodeId, network, now, window)
        Logs.i("raycontrol ${node.host}: measured: down ${m.channel.downKbps} kbit/s, up ${m.channel.upKbps} kbit/s, rtt ${m.channel.rttMs} ms; " +
                "Brutal down ${m.rates.downKbps} kbit/s, up ${m.rates.upKbps} kbit/s; naive window ${window ?: "default"}")
        return Adjusted(m, window, network)
    }

    /**
     * The ack rate of this device's own session on the profile's service (link `own`), picked by the rate it
     * declared; the median over the address when the node has no `own` (niko-server before v0.7.0).
     */
    private fun ackRate(node: RayNode, key: String, declared: BrutalRates): Double? {
        val svc = key.substringBefore('#')
        val o = try {
            JsonParser.parseString(Libcore.raycontrolProbe(request(node).apply { addProperty("link", true) }.toString())).asJsonObject
        } catch (e: Exception) {
            Logs.w("raycontrol ${node.host}: link: ${e.message}")
            return null
        }
        val service = (o.get("link") as? JsonObject)?.let { it.get("hysteria2") as? JsonObject }?.let { it.get(svc) as? JsonObject }
            ?: return null
        val rateBps = declared.downKbps * 1000.0
        val own = (service.get("own") as? JsonArray)?.mapNotNull { (it as? JsonObject)?.get("brutal") as? JsonObject }
        if (own != null) {
            val mine = own.minByOrNull { abs((it.get("rate_bps")?.asDouble ?: 0.0) - rateBps) } ?: return null
            return mine.get("ack_rate")?.takeIf { it.isJsonPrimitive }?.asDouble
        }
        return ((service.get("brutal") as? JsonObject)?.get("ack_rate") as? JsonObject)?.get("median")?.takeIf { it.isJsonPrimitive }?.asDouble
    }

    /** Mbit/s for the core, at least 1, from kbit/s. */
    fun mbps(kbps: Long) = max(1L, kbps / 1000).toInt()
}
