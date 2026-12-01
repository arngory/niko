package io.niko.raycontrol

import com.google.gson.JsonArray
import com.google.gson.JsonElement
import com.google.gson.JsonObject

/**
 * A Hysteria2 service's ceilings in the subscription's `speed` (speed-v1 §3.1), Mbit/s as the client sees them: the
 * node sends no faster than [downMbps] whatever the client declares, and takes up to [upMbps]. null: not known (the
 * node leaves the field out, never 0), the measurement alone bounds that direction then.
 */
data class RaySpeedCeiling(val svc: Int, val downMbps: Long?, val upMbps: Long?)

/**
 * The subscription's `speed` (speed-v1 §3.1, raycontrol v0.37.2), only from a node with `rayctl speed adapt on`: the
 * node's link when it is trusted ([linkMbps], not a promise to one client), whether the probe for the adjustment is
 * there, and the ceilings of its Hysteria2 services. A service without an element has no known ceiling.
 */
data class RaySpeed(val linkMbps: Long?, val probe: Boolean, val hy2: List<RaySpeedCeiling>) {

    /**
     * The ceilings for a profile of service [svc]; null [svc] (a profile that is not a row of the subscription): the
     * lowest of each direction over the node's services, any of them could be the one it reaches.
     */
    fun ceiling(svc: Int?): RaySpeedCeiling? {
        if (svc != null) return hy2.firstOrNull { it.svc == svc }
        if (hy2.isEmpty()) return null
        return RaySpeedCeiling(0, hy2.mapNotNull { it.downMbps }.minOrNull(), hy2.mapNotNull { it.upMbps }.minOrNull())
    }

    fun toJson() = JsonObject().apply {
        addProperty("v", 1)
        linkMbps?.let { addProperty("link_mbps", it) }
        if (probe) addProperty("probe", true)
        if (hy2.isNotEmpty()) add("hy2", JsonArray().apply {
            hy2.forEach { h ->
                add(JsonObject().apply {
                    addProperty("svc", h.svc)
                    h.downMbps?.let { addProperty("client_down_max", it) }
                    h.upMbps?.let { addProperty("client_up_max", it) }
                })
            }
        })
    }

    companion object {
        private fun primitive(e: JsonElement?) = e?.takeIf { it.isJsonPrimitive }

        // a ceiling: a positive number; 0, a negative one or anything else is no ceiling, as an absent field
        private fun positive(e: JsonElement?) = primitive(e)?.let { runCatching { it.asLong }.getOrNull() }?.takeIf { it > 0 }

        /**
         * `speed` of version 1, else null: another version is unknown to this client. Unknown fields are left; an
         * element of `hy2` without a service id is skipped, a service named twice keeps its first.
         */
        fun fromJson(o: JsonObject?): RaySpeed? {
            if (o == null || runCatching { o.get("v")?.asInt }.getOrNull() != 1) return null
            val hy2 = (o.get("hy2") as? JsonArray)?.mapNotNull { e ->
                val h = e as? JsonObject ?: return@mapNotNull null
                val svc = primitive(h.get("svc"))?.let { runCatching { it.asInt }.getOrNull() } ?: return@mapNotNull null
                RaySpeedCeiling(svc, positive(h.get("client_down_max")), positive(h.get("client_up_max")))
            }.orEmpty().distinctBy { it.svc }
            return RaySpeed(positive(o.get("link_mbps")), runCatching { o.get("probe")?.asBoolean }.getOrNull() == true, hy2)
        }

        /** kbit/s of [mbps], saturated. */
        fun kbps(mbps: Long) = if (mbps > Long.MAX_VALUE / 1000) Long.MAX_VALUE else mbps * 1000
    }
}

/**
 * The receive windows of naive's Chromium (speed-v1 §3.3): set on the engine, the outbound's, not on a stream, so UDP
 * over TCP shares them. From a measurement: the speed × RTT × 2, between [MIN] and [MAX], [MOBILE_MAX] on a mobile
 * network (cellular, or metered: a phone's hotspot, a modem over Bluetooth or USB); without one [DEFAULT],
 * [MOBILE_DEFAULT] on a mobile network. Chromium's own were 128 MiB for HTTP/2 and 6/15 MiB for QUIC: a slow reader
 * kept tens of MB in it, and the datagrams of UDP over TCP got lost at the client. They take effect with the next
 * config, not on the fly.
 */
object RayNaiveWindow {
    const val MIN = 8L shl 20
    const val MAX = 64L shl 20
    const val MOBILE_MAX = 16L shl 20
    const val DEFAULT = 16L shl 20
    const val MOBILE_DEFAULT = 8L shl 20

    /** The window without a measurement. */
    fun default(mobile: Boolean) = if (mobile) MOBILE_DEFAULT else DEFAULT

    /** The window for [downKbps] at [rttMs]: bytes = kbit/s × 1000 / 8 × ms / 1000 × 2. */
    fun of(downKbps: Long, rttMs: Double, mobile: Boolean): Long {
        val bytes = downKbps.toDouble() * rttMs / 4
        return bytes.coerceIn(MIN.toDouble(), (if (mobile) MOBILE_MAX else MAX).toDouble()).toLong()
    }

    /**
     * The outbound's fields for a [window] (the session's): over HTTP/2 stream_receive_window is the session's and
     * a stream gets half (cronet-go SetHTTP2Options); over QUIC [quic] the session's is its own field, a stream's
     * half of it, as over HTTP/2.
     */
    fun options(window: Long, quic: Boolean): Map<String, Long> =
        if (quic) mapOf("stream_receive_window" to window / 2, "quic_session_receive_window" to window)
        else mapOf("stream_receive_window" to window)
}
