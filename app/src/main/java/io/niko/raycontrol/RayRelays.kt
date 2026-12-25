package io.niko.raycontrol

import com.google.gson.JsonArray
import com.google.gson.JsonObject
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

/**
 * A relay in front of a node (relay-v1 §4, a draft): its address and its own SPA, at which the device knocks with
 * K_relay (the core derives it from the device key, the node's node_id and the relay's id and node_id).
 */
data class RayRelay(
    val id: String, val host: String, val spa: RaySpaParams, val subPin: String? = null,
    // the relay's own probe-v1 endpoint (relay-v1 §9.2, R6-c); null: the relay measures nothing
    val probe: RayRelayProbe? = null,
    // relays[].local.country (relay-entry-v1 §13): the country the relay lets the device out in, lower case; null
    // when it says none. Read for the rules alone (rules-v1 §6.2: a relay rule on a set of another country is
    // dropped), so also of an entry the client does not take
    val country: String? = null,
    // relays[].local (relay-entry-v1 §13); null: the relay has no entry, or one this client does not read
    val entry: RayRelayEntry? = null,
) {

    fun toJson() = JsonObject().apply {
        addProperty("id", id)
        addProperty("host", host)
        add("spa", spa.toJson())
        subPin?.let { addProperty("sub_pin", it) }
        probe?.let { add("probe", it.toJson()) }
        if (country != null || entry != null) add("local", (entry?.toJson() ?: JsonObject()).apply {
            country?.let { addProperty("country", it) }
        })
    }

    /** The relay's SPA for the core: its parameters, the device key, and the node behind it (K_relay, §3). */
    fun spaJson(node: RayNode, deviceKeyHex: String) = spa.toJson().apply {
        addProperty("device_key", deviceKeyHex)
        add("relay", JsonObject().apply {
            addProperty("exit_node_id", node.spa.nodeId)
            addProperty("id", id)
        })
    }

    companion object {
        fun fromJson(o: JsonObject): RayRelay? = runCatching {
            RayRelay(
                id = o.get("id").asString,
                host = o.get("host").asString,
                spa = RaySpaParams.fromJson(o.getAsJsonObject("spa")),
                subPin = o.get("sub_pin")?.takeIf { it.isJsonPrimitive }?.asString,
                probe = (o.get("probe") as? JsonObject)?.let { RayRelayProbe.fromJson(it) }?.takeIf { it.v == 1 },
                country = ((o.get("local") as? JsonObject)?.get("country")?.takeIf { it.isJsonPrimitive }?.asString)
                    ?.takeIf { it.matches(Regex("[a-z]{2}")) },
                entry = (o.get("local") as? JsonObject)?.let { RayRelayEntry.fromJson(it) },
            )
        }.getOrNull()?.takeIf { it.id.isNotBlank() && it.host.isNotBlank() }

        fun listFromJson(a: JsonArray?): List<RayRelay> = a?.mapNotNull { (it as? JsonObject)?.let(::fromJson) }.orEmpty()
    }
}

/**
 * relays[].probe (relay-v1 §9.2): the relay's probe endpoint, pinned. svc is its service id for a knock with an
 * explicit scope; the client knocks at a relay with an empty scope ("all allowed"), which opens it as well (§9.1).
 */
data class RayRelayProbe(
    val v: Int, val port: Int, val pin: String, val udp: Boolean = false, val report: Boolean = false, val svc: Int? = null,
) {
    fun toJson() = JsonObject().apply {
        addProperty("v", v)
        addProperty("port", port)
        addProperty("pin", pin)
        addProperty("udp", udp)
        addProperty("report", report)
        svc?.let { addProperty("svc", it) }
    }

    companion object {
        fun fromJson(o: JsonObject): RayRelayProbe? = runCatching {
            RayRelayProbe(
                v = o.get("v").asInt, port = o.get("port").asInt, pin = o.get("pin").asString,
                udp = o.get("udp")?.asBoolean ?: false, report = o.get("report")?.asBoolean ?: false,
                svc = o.get("svc")?.takeIf { it.isJsonPrimitive }?.asInt,
            )
        }.getOrNull()?.takeIf { it.port in 1..65535 && it.pin.isNotBlank() }
    }
}

/**
 * relays[].local (relay-entry-v1 §13): the relay's own naive entry, which lets the device out in the relay's country.
 * [certs] are the certificates it may show, DER: the client takes a server with exactly one of them (§4.2).
 * [unattestedAllowed]: it takes a device that is not proven (node v0.38.0); absent or another value is no.
 */
data class RayRelayEntry(
    val port: Int, val udp: Boolean, val lists: Long, val certs: List<String>, val user: String, val password: String,
    val nextPassword: String? = null, val nextFrom: Long = 0, val unattestedAllowed: Boolean = false, val svc: Int? = null,
) {
    /**
     * What a config takes of the entry at [now] and of its [relay]'s knock, as a hash: the running core is built anew
     * when it changes (RayRules.held, a file). Not [lists], which moves with every version of the lists.
     */
    fun mark(relay: RayRelay, now: Long): String = java.security.MessageDigest.getInstance("SHA-256")
        .digest((listOf(relay.host, relay.spa.toJson(), port, udp, user, passwordAt(now), unattestedAllowed) + certs.sorted()).joinToString("\n").toByteArray())
        .joinToString("") { "%02x".format(it) }

    /** The password for [now], in seconds by the node's clock: the next one from its moment on. */
    fun passwordAt(now: Long) = nextPassword?.takeIf { now >= nextFrom } ?: password

    // no password in a log
    override fun toString() = "RayRelayEntry(port=$port, udp=$udp, lists=$lists, certs=${certs.size}, unattested=$unattestedAllowed)"

    fun toJson() = JsonObject().apply {
        addProperty("v", 1)
        svc?.let { addProperty("svc", it) }
        addProperty("port", port)
        addProperty("udp", udp)
        addProperty("lists", lists)
        add("certs", JsonArray().apply { certs.forEach { add(it) } })
        addProperty("user", user)
        addProperty("password", password)
        nextPassword?.let {
            add("next", JsonObject().apply { addProperty("password", it); addProperty("from", nextFrom) })
        }
        if (unattestedAllowed) addProperty("unattested", "allow")
    }

    companion object {
        // app-attest-v1 §4.2: a binding takes 1 to 8 values
        private const val MAX_CERTS = 8

        fun fromJson(o: JsonObject): RayRelayEntry? = runCatching {
            if (o.get("v").asInt != 1) return null
            val next = o.get("next") as? JsonObject
            RayRelayEntry(
                port = o.get("port").asInt,
                udp = o.get("udp")?.asBoolean ?: false,
                lists = o.get("lists")?.asLong ?: 0,
                certs = o.getAsJsonArray("certs").map { it.asString },
                user = o.get("user").asString,
                password = o.get("password").asString,
                nextPassword = next?.get("password")?.asString,
                nextFrom = next?.get("from")?.asLong ?: 0,
                unattestedAllowed = o.get("unattested")?.takeIf { it.isJsonPrimitive }?.asString == "allow",
                svc = o.get("svc")?.takeIf { it.isJsonPrimitive }?.asInt,
            )
        }.getOrNull()?.takeIf {
            it.port in 1..65535 && it.user.isNotBlank() && it.password.isNotBlank() &&
                it.nextPassword?.isBlank() != true && it.certs.size in 1..MAX_CERTS && it.certs.all(::isCertificate)
        }

        private fun isCertificate(der: String) = runCatching {
            val bytes = java.util.Base64.getUrlDecoder().decode(der)
            val read = java.security.cert.CertificateFactory.getInstance("X.509")
                .generateCertificate(java.io.ByteArrayInputStream(bytes))
            read.encoded.contentEquals(bytes)
        }.getOrDefault(false)
    }
}

object RayRelays {

    /** A probe-v1 request to the relay's own endpoint: its SPA with K_relay, RC1 on K_relay (§9.1). */
    fun probeRequest(node: RayNode, relay: RayRelay, deviceKeyHex: String): JsonObject? {
        val probe = relay.probe ?: return null
        return JsonObject().apply {
            addProperty("host", relay.host)
            addProperty("port", probe.port)
            addProperty("pin", probe.pin)
            addProperty("device_id", node.deviceId)
            add("spa", relay.spaJson(node, deviceKeyHex))
        }
    }

    /**
     * Rows in the order for a network: through a relay first where the node is reached that way (the detector or
     * the node's hints said so), last elsewhere; the order within each part stays.
     */
    fun order(keys: List<String>, viaFirst: Boolean): List<String> =
        keys.sortedBy { (relayOfKey(it) == null) == viaFirst }

    /**
     * The key of a profile row through a relay: the profile's own key and the relay's id. The part before the first
     * '#' stays the service id, so hints, probes and rates take the row as its service's.
     */
    fun viaKey(key: String, relayId: String) = "$key$VIA$relayId"

    fun relayOfKey(key: String): String? = key.substringAfter(VIA, "").takeIf { it.isNotEmpty() }

    /** What a row's key has between the profile's key and the relay's id. */
    const val VIA = "#via-"

    /**
     * The profile's link through the relay: the relay's host; UDP (Hysteria2) on 443 without port rotation, which
     * relay-v1 §4 leaves off. The credentials, the names and the pins stay the node's: the tunnel ends there.
     */
    fun viaLink(link: String, relay: RayRelay): String? {
        val scheme = link.substringBefore("://", "")
        if (scheme.isEmpty() || ("https://" + link.substringAfter("://")).toHttpUrlOrNull() == null) return null
        // the link as written, only its authority and the hopping parameter changed (a URL library would drop
        // the default port and add a path)
        val rest = link.substringAfter("://")
        val end = rest.indexOfFirst { it == '/' || it == '?' || it == '#' }.let { if (it < 0) rest.length else it }
        val authority = rest.substring(0, end)
        val userInfo = authority.substringBeforeLast('@', "")
        val hostPort = authority.substringAfterLast('@')
        val port = if (hostPort.startsWith("[")) hostPort.substringAfter("]", "").removePrefix(":")
        else hostPort.substringAfter(':', "")
        val udp = scheme == "hysteria2" || scheme == "hy2"
        val host = relay.host.trim('[', ']').let { if (':' in it) "[$it]" else it }
        val newPort = if (udp) "443" else port
        var tail = rest.substring(end)
        // the node's port hopping is not at the relay
        val query = tail.substringAfter('?', "").substringBefore('#')
        if (query.isNotEmpty()) {
            val kept = query.split('&').filterNot { it.substringBefore('=') == "mport" }.joinToString("&")
            tail = tail.substringBefore('?') + (if (kept.isEmpty()) "" else "?$kept") +
                    tail.substringAfter('#', "").let { if (it.isEmpty() && '#' !in tail) "" else "#$it" }
        }
        return scheme + "://" + (if (userInfo.isEmpty()) "" else "$userInfo@") + host +
                (if (newPort.isEmpty()) "" else ":$newPort") + tail
    }
}
