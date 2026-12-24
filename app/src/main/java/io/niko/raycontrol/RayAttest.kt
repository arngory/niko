package io.niko.raycontrol

import com.google.gson.JsonElement
import com.google.gson.JsonObject

/**
 * The subscription's `attest` (app-attest-v1 §3.1, raycontrol v0.37.5), signed by the node: its mode and this device's
 * registration as the node sees it. Present only when the mode is not off.
 *
 * [until] 0 is no registration; [level] and [rkp] are the device's verdict, null without one. [unattestedDeny]: a
 * flow without a tag in a connection that is not proven is refused at the exit over naive (§2).
 */
data class RayAttest(
    val mode: String,
    val rkpOnly: Boolean,
    val unattestedDeny: Boolean,
    val until: Long,
    val level: String?,
    val rkp: Boolean?,
) {
    fun toJson() = JsonObject().apply {
        addProperty("v", 1)
        addProperty("mode", mode)
        if (rkpOnly) addProperty("rkp_only", true)
        addProperty("unattested", if (unattestedDeny) "deny" else "allow")
        addProperty("until", until)
        level?.let { addProperty("level", it) }
        rkp?.let { addProperty("rkp", it) }
    }

    /**
     * Whether the device registers now (app-attest-client.md §3.2): no registration, one over, or one that ends within
     * a day (the client registers once a day, as it takes the subscription).
     */
    fun registrationDue(now: Long) = until <= now + DAY

    /** The node's settings a registration's verdict depends on, as one word to compare. */
    val settings get() = "$mode/${if (rkpOnly) "rkp-only" else "any"}"

    companion object {
        const val DAY = 86400L

        private fun primitive(e: JsonElement?) = e?.takeIf { it.isJsonPrimitive }
        private fun string(e: JsonElement?) = primitive(e)?.takeIf { it.asJsonPrimitive.isString }?.asString
        private fun bool(e: JsonElement?) = primitive(e)?.takeIf { it.asJsonPrimitive.isBoolean }?.asBoolean

        /**
         * `attest` of version 1 with a mode this client knows (consider, strict), else null: app-attest is then off for
         * the node. An unknown `unattested` reads as allow only if absent; another value is deny, the careful reading.
         */
        fun fromJson(o: JsonObject?): RayAttest? {
            if (o == null || runCatching { primitive(o.get("v"))?.asInt }.getOrNull() != 1) return null
            val mode = string(o.get("mode"))?.takeIf { it == "consider" || it == "strict" } ?: return null
            val unattested = string(o.get("unattested"))
            val until = runCatching { primitive(o.get("until"))?.asLong }.getOrNull()?.takeIf { it > 0 } ?: 0
            return RayAttest(
                mode = mode,
                rkpOnly = bool(o.get("rkp_only")) == true,
                unattestedDeny = unattested != null && unattested != "allow",
                until = until,
                level = string(o.get("level"))?.takeIf { until > 0 && (it == "tee" || it == "strongbox") },
                rkp = bool(o.get("rkp"))?.takeIf { until > 0 },
            )
        }
    }
}

/**
 * The device's own app-attest keys of a node (app-attest-client.md §3.1), kept in the node record beside the node's
 * word, never sent: the Keystore alias of the registered key, the one a registration under way is making ([pending],
 * set before the key is made, under RayNodesLock, so that the other process starts none), and the one replaced by the
 * last registration ([previous], kept an hour: a relay may not know the new one yet, app-attest-v1 §3.3; a signature begun
 * in the other process before the swap takes it too).
 */
data class RayAttestKeys(
    val key: String? = null,
    val pending: String? = null,
    val pendingAt: Long = 0,
    val previous: String? = null,
    val previousAt: Long = 0,
    // the node's reason of the last refused registration, null none, and when (unix s): a reason that stays (an
    // unlocked boot, old patches) is asked again a day later, not at every fetch
    val refused: String? = null,
    val refusedAt: Long = 0,
    // the node's settings the refusal came under (RayAttest.settings): changed since, the refusal holds nothing back
    val refusedUnder: String? = null,
    // when (unix s) a registration's answer broke off twice: the node may hold a key this record does not name; the
    // next fetch registers whatever the node's `until` (kept here, not in `attest`, which each fetch replaces)
    val unsureAt: Long = 0,
    // when (unix s, local) the node last took a key ([key]): a fetch answered before it may still bring the old
    // `until`, and must not register once more
    val keyAt: Long = 0,
    // when (unix s, local) a refusal `attest` at the exit last fetched the node's subscription (§6): at most once an
    // hour, set under the lock before the fetch, so the two processes make one
    val refusalFetchAt: Long = 0,
    // until when (unix s, local) the node said 429 to app-attest (`Retry-After`, at most a day): no registration
    // before, the exit's ask included (§3.2)
    val busyUntil: Long = 0,
) {
    /** The node's 429 still holds: no registration now. A mark over a day ahead (a clock set back) holds nothing. */
    fun busy(now: Long) = busyUntil > now && busyUntil - now <= RayAttest.DAY

    /** A key the node took in the last 10 minutes: a registration not asked by the exit is not due. */
    fun keyFresh(now: Long) = key != null && fresh(now, keyAt, 600)

    /** A refusal of the last day: no registration without the exit's ask. */
    fun refusedRecently(now: Long) = refused != null && refused != "challenge" && fresh(now, refusedAt, RayAttest.DAY)

    /**
     * A refusal that holds a registration back, the exit's ask included: of the last day, under the node's settings as
     * they are now ([settings]). Another mode or rkp-only since may take the device.
     */
    fun holdsBack(now: Long, settings: String) = refusedRecently(now) && refusedUnder == settings

    fun toJson() = JsonObject().apply {
        key?.let { addProperty("key", it) }
        pending?.let { addProperty("pending", it); addProperty("pending_at", pendingAt) }
        previous?.let { addProperty("previous", it); addProperty("previous_at", previousAt) }
        refused?.let { addProperty("refused", it); addProperty("refused_at", refusedAt) }
        refusedUnder?.let { addProperty("refused_under", it) }
        if (unsureAt > 0) addProperty("unsure_at", unsureAt)
        if (keyAt > 0) addProperty("key_at", keyAt)
        if (refusalFetchAt > 0) addProperty("refusal_fetch_at", refusalFetchAt)
        if (busyUntil > 0) addProperty("busy_until", busyUntil)
    }

    /** What stays once the user turned the proof off: no key; the node's refusal and its 429 hold as they did. */
    fun withoutKeys() = copy(
        key = null, pending = null, pendingAt = 0, previous = null, previousAt = 0, unsureAt = 0, keyAt = 0,
    ).takeUnless { it.isEmpty }

    /** A registration under way that is fresh: under 10 minutes, the life of the node's challenge. */
    fun pendingFresh(now: Long) = pending != null && fresh(now, pendingAt, PENDING)

    /** The aliases the cleanup leaves: the key, a pending one, a previous one under an hour. */
    fun kept(now: Long): Set<String> = listOfNotNull(key, pending, previousAt(now)).toSet()

    /** The key before the last registration, for the hour a relay may still know it alone. */
    fun previousAt(now: Long): String? = previous?.takeIf { now - previousAt < PREVIOUS }

    val isEmpty get() = key == null && pending == null && previous == null && refused == null && unsureAt == 0L &&
        refusalFetchAt == 0L && busyUntil == 0L

    companion object {
        const val PENDING = 600L
        const val PREVIOUS = 3600L

        // niko-attest-v1/<node_id hex>/<16 hex random>: one key per node and per registration (§3.1)
        const val PREFIX = "niko-attest-v1/"

        fun aliasOf(nodeId: String, random: String) = "$PREFIX${nodeId.lowercase()}/$random"

        /** Whether [alias] is one of node [nodeId]'s. */
        fun ofNode(alias: String, nodeId: String) = alias.startsWith("$PREFIX${nodeId.lowercase()}/")

        private fun alias(e: JsonElement?) = e?.takeIf { it.isJsonPrimitive && it.asJsonPrimitive.isString }?.asString
            ?.takeIf { it.startsWith(PREFIX) }

        fun fromJson(o: JsonObject?): RayAttestKeys? {
            o ?: return null
            val pending = alias(o.get("pending"))
            val previous = alias(o.get("previous"))
            return RayAttestKeys(
                key = alias(o.get("key")),
                pending = pending,
                pendingAt = if (pending != null) runCatching { o.get("pending_at")?.asLong }.getOrNull() ?: 0 else 0,
                previous = previous,
                previousAt = if (previous != null) runCatching { o.get("previous_at")?.asLong }.getOrNull() ?: 0 else 0,
                refused = o.get("refused")?.takeIf { it.isJsonPrimitive }?.asString,
                refusedAt = runCatching { o.get("refused_at")?.asLong }.getOrNull() ?: 0,
                refusedUnder = o.get("refused_under")?.takeIf { it.isJsonPrimitive }?.asString,
                unsureAt = runCatching { o.get("unsure_at")?.asLong }.getOrNull() ?: 0,
                keyAt = runCatching { o.get("key_at")?.asLong }.getOrNull() ?: 0,
                refusalFetchAt = runCatching { o.get("refusal_fetch_at")?.asLong }.getOrNull() ?: 0,
                busyUntil = runCatching { o.get("busy_until")?.asLong }.getOrNull() ?: 0,
            ).takeUnless { it.isEmpty }
        }
    }
}

/**
 * A mark of the device's clock (unix s) is of the last [gap] seconds: not older, and not more than [CLOCK_STEP_BACK]
 * ahead of [now]. The clock's own small steps back (NTP, NITZ) keep a mark; one that was days ahead when the mark was
 * set, corrected since, would otherwise hold back for days what holds an hour.
 */
internal fun fresh(now: Long, at: Long, gap: Long) = now - at in -CLOCK_STEP_BACK until gap

internal const val CLOCK_STEP_BACK = 300L
