package io.niko.raycontrol

import io.niko.database.SagerDatabase
import io.niko.fmt.AbstractBean
import io.niko.fmt.v2ray.StandardV2RayBean
import io.niko.fmt.naive.NaiveBean
import io.niko.fmt.hysteria.HysteriaBean
import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import com.google.gson.JsonPrimitive
import io.niko.Key
import io.niko.database.DataStore
import io.niko.ktx.Logs
import io.niko.ktx.app
import libcore.Libcore
import java.io.File
import java.io.RandomAccessFile
import java.util.concurrent.locks.ReentrantLock

/**
 * The credentials of one subscription profile (subscription-v1 `link` and `next`): the row holds [link] or, from
 * [from] on (node time), [next]. [active] says which one the row holds now; the other is the fallback when the
 * running one stops working (raycontrol niko-r4-note.md §1).
 */
data class RayLinks(val name: String, val link: String, val next: String? = null, val from: Long = 0, val nextActive: Boolean = false) {
    val activeLink get() = if (nextActive && next != null) next else link

    fun toJson() = JsonObject().apply {
        addProperty("name", name)
        addProperty("link", link)
        next?.let { addProperty("next", it) }
        addProperty("from", from)
        addProperty("next_active", nextActive)
    }

    companion object {
        fun fromJson(o: JsonObject) = RayLinks(
            name = o.get("name")?.asString.orEmpty(),
            link = o.string("link"),
            next = o.get("next")?.takeIf { it.isJsonPrimitive }?.asString,
            from = o.get("from")?.asLong ?: 0,
            nextActive = o.get("next_active")?.asBoolean == true,
        )
    }
}

/**
 * The device's client certificate for the node's remote API (api-v1.md §1): the node knows the device by the key.
 * The key is wrapped by the Android Keystore like the device key.
 */
data class RayIdentity(val cert: String, val keyWrapped: String, val pin: String, val createdAt: Long) {
    fun toJson() = JsonObject().apply {
        addProperty("cert", cert)
        addProperty("key_wrapped", keyWrapped)
        addProperty("pin", pin)
        addProperty("created_at", createdAt)
    }

    companion object {
        fun fromJson(o: JsonObject) = RayIdentity(o.string("cert"), o.string("key_wrapped"), o.string("pin"), o.long("created_at"))
    }
}

/**
 * The subscription's `probe` (probe-v1.md §1): v1, the UDP echo, and the name inside the tunnels of tunnelSvc that
 * leads to the probe.
 */
data class RayProbeInfo(
    val v: Int, val udp: Boolean, val tunnel: String?, val tunnelSvc: List<Int>,
    // optional fields of the summary the node takes (probe-v1.md §6.1, raycontrol v0.8): sent only when listed
    val report: List<String> = emptyList(),
) {
    fun reachesThrough(svc: Int?) = svc != null && tunnel != null && svc in tunnelSvc

    fun toJson() = JsonObject().apply {
        addProperty("v", v)
        addProperty("udp", udp)
        tunnel?.let { addProperty("tunnel", it) }
        add("tunnel_svc", JsonArray().apply { tunnelSvc.forEach { add(it) } })
        if (report.isNotEmpty()) add("report", JsonArray().apply { report.forEach { add(it) } })
    }

    companion object {
        fun fromJson(o: JsonObject) = RayProbeInfo(
            v = o.get("v")?.asInt ?: 0,
            udp = o.get("udp")?.asBoolean ?: false,
            tunnel = o.get("tunnel")?.takeIf { it.isJsonPrimitive }?.asString,
            tunnelSvc = (o.get("tunnel_svc") as? JsonArray)?.mapNotNull { runCatching { it.asInt }.getOrNull() }.orEmpty(),
            report = (o.get("report") as? JsonArray)?.mapNotNull { runCatching { it.asString }.getOrNull() }.orEmpty(),
        )
    }
}

/**
 * The subscription's `traffic` (traffic-limit-v1 §4, raycontrol v0.22.0), only for a user with a limit: bytes used
 * since the period began, the limit, the next reset (unix s, 0: none, until the admin raises it). Whether it is used
 * up is the node's word ([exhausted]), never this client's sum.
 */
data class RayTraffic(val used: Long, val limit: Long, val since: Long, val reset: Long, val exhausted: Boolean) {
    /** Near the limit (90 %): the card warns. */
    val nearLimit get() = !exhausted && limit > 0 && used >= limit / 10 * 9

    fun toJson() = JsonObject().apply {
        addProperty("v", 1)
        addProperty("used", used)
        addProperty("limit", limit)
        addProperty("since", since)
        addProperty("reset", reset)
        if (exhausted) addProperty("exhausted", true)
    }

    companion object {
        /** `traffic` of version 1, else null: another version is unknown to this client. */
        fun fromJson(o: JsonObject?): RayTraffic? {
            if (o == null || runCatching { o.get("v")?.asInt }.getOrNull() != 1) return null
            fun long(name: String) = runCatching { o.get(name)?.asLong }.getOrNull()?.takeIf { it >= 0 } ?: 0L
            return RayTraffic(
                used = long("used"), limit = long("limit"), since = long("since"), reset = long("reset"),
                exhausted = runCatching { o.get("exhausted")?.asBoolean }.getOrNull() == true,
            )
        }
    }
}

/**
 * The subscription's `client` (client-min-v1 §3, raycontrol v0.32.0): the node's minimum versions by product, from
 * when they hold (unix s, 0: already) and whether the node refused this device for its version ([refused]: the
 * answer has no profiles, the rows stay as they are, like with the traffic used up).
 */
data class RayClientMin(val min: Map<String, String>, val from: Long, val refused: Boolean) {
    /** Niko's minimum, null none. */
    val niko get() = min[RayClient.PRODUCT]

    fun toJson() = JsonObject().apply {
        addProperty("v", 1)
        add("min", JsonObject().apply { min.forEach { (product, version) -> addProperty(product, version) } })
        if (from > 0) addProperty("from", from)
        if (refused) addProperty("refused", true)
    }

    companion object {
        // the node's limits (client-min-v1 §2): up to 8 products, a version up to 64 bytes
        private const val PRODUCTS = 8
        private const val VERSION_LEN = 64
        private val PRODUCT_NAME = Regex("[a-z][a-z0-9-]{0,15}")

        /** `client` of version 1, else null: another version is unknown to this client. */
        fun fromJson(o: JsonObject?): RayClientMin? {
            if (o == null || runCatching { o.get("v")?.asInt }.getOrNull() != 1) return null
            val min = (o.get("min") as? JsonObject)?.entrySet().orEmpty().mapNotNull { (product, version) ->
                val v = (version as? JsonPrimitive)?.takeIf { it.isString }?.asString ?: return@mapNotNull null
                if (!PRODUCT_NAME.matches(product) || v.isEmpty() || v.length > VERSION_LEN) null else product to v
            }.take(PRODUCTS).toMap()
            return RayClientMin(
                min = min,
                from = runCatching { o.get("from")?.asLong }.getOrNull()?.takeIf { it > 0 } ?: 0L,
                refused = runCatching { o.get("refused")?.asBoolean }.getOrNull() == true,
            )
        }
    }
}

/** An imported raycontrol node: SPA v2 parameters and this device's wrapped key. */
data class RayNode(
    val host: String,
    val spa: RaySpaParams,
    val deviceId: String,
    val deviceKeyWrapped: String,
    val services: List<RayService>,
    val subscription: RaySubscriptionInfo? = null,
    // the last accepted subscription (seq never goes back) and the group its profiles live in
    val subSeq: Long = 0,
    val groupId: Long = 0,
    // profile key (svc, see RaySubscription.profileKeys) → its row, so an update keeps the rows and the selection;
    // null = a record from 1.13.0, which kept no ids: its group's rows are matched by name once
    val profileIds: Map<String, Long>? = emptyMap(),
    // when to fetch the subscription again (unix s): the next rotation or before expiry;
    // 0 = not planned yet (planned at start), STOPPED = the node refused this device, import it again
    val refreshAt: Long = 0,
    // profile key → its current and next credential, for the switch at `from` and the fallback
    val links: Map<String, RayLinks> = emptyMap(),
    // node clock minus ours at the last fetch (s): rotation times are the node's
    val clockSkew: Long = 0,
    // the node's DoH from the subscription (https://<name>/dns-query/<token>, niko-* dropped): the remote DNS
    // while a profile of this node runs
    val doh: String? = null,
    // the pins of the DoH's key from the same row (cert-pin-v1, `niko-pin`: SHA-256 of the leaf's key, comma
    // separated), null none: the web PKI alone then
    val dohPins: String? = null,
    // admin devices: the node's remote API and this device's client certificate for it
    val api: RayApiInfo? = null,
    val identity: RayIdentity? = null,
    // a rotation under way: the new key is kept before the node switches to it (api-v1.md §6)
    val identityNext: RayIdentity? = null,
    // the subscription's `probe`: the node answers channel probes (probe-v1.md), directly and through these tunnels
    val probe: RayProbeInfo? = null,
    // the subscription's spa.carriers (raycontrol v0.10.1): the SPA carriers the node takes, in the order to try
    // them; null = an older node (UDP, ClientHello, bare TCP)
    val spaCarriers: List<String>? = null,
    // the subscription's spa.versions (spa-v3 §5); null before the first subscription, when the package's count
    val spaVersions: List<Int>? = null,
    // fetches of the subscription failed in a row on that network (the backoff of the retries); 0 after a success
    val failedFetches: Int = 0,
    val failedNetwork: String? = null,
    // the node answered busy (429, raycontrol v0.37.3) and is asked again at this moment (unix s, the planned fetch's
    // when it was set): nothing but the user asks it sooner (RaySubscription.refresh); 0 = it did not
    val busyUntil: Long = 0,
    // its busy answers in a row (the wait before the next request grows with them, RaySubscription.busyRetry); 0
    // after any other outcome of a fetch, a success or a failure
    val busyFetches: Int = 0,
    // relays in front of the node (relay-v1 §4, a draft): profiles of the subscription's `via` go through them
    val relays: List<RayRelay> = emptyList(),
    // the subscription's dns_probe key (dnsprobe-v1): probes the resolvers of the node's DNS tunnels, base64url
    val dnsProbeKey: String? = null,
    // when the last subscription was taken, and until when it holds (this device's clock, unix s; 0 = unknown):
    // the node's card
    val subUpdatedAt: Long = 0,
    val subExpires: Long = 0,
    // the name the node's admin gave it (the subscription's `name`), null none: what its group and card show
    val name: String? = null,
    // the app's releases the node holds whole (app-update-v1: the subscription's app.niko), the update's mirror
    val appReleases: List<RayAppRelease> = emptyList(),
    // what the node's owner tells its users (the subscription's `note`, raycontrol v0.21.0), null none: the card
    val note: String? = null,
    // the user's traffic and limit (the subscription's `traffic`, raycontrol v0.22.0), null none: the card
    val traffic: RayTraffic? = null,
    // the node's minimum app version (the subscription's `client`, client-min-v1, raycontrol v0.32.0), null none
    val client: RayClientMin? = null,
    // the node's speed ceilings (the subscription's `speed`, speed-v1, raycontrol v0.37.2), null none: Brutal's rates
    // stay under its Hysteria2 services' ones, and the card offers the measurement that adjusts to the channel
    val speed: RaySpeed? = null,
    // the last subscription's `rules` (rules-v1 §5) as the node signed it, a JSON text kept as text
    // (RaySubscription.rulesOf) and read by nobody here; null none
    val rules: String? = null,
    // the subscription's `attest` (app-attest-v1 §3.1), null none: the mode is off, or an older node
    val attest: RayAttest? = null,
    // the device's own app-attest keys of this node (RayAttestKeys), never in the subscription, null none
    val attestKeys: RayAttestKeys? = null,
    // the user's choice not to prove this phone to the node (app-attest-client.md §8): no key, no registration, no
    // proofs; kept through a new registration of the node
    val attestOff: Boolean = false,
    // lan-v1 (raycontrol v0.23.0): the user's choice to show this device to their other devices (X-Raycontrol-LAN),
    // null = never chosen (no header: the node keeps it hidden); when it was last switched (unix s)
    val lanShow: Boolean? = null,
    val lanShowAt: Long = 0,
    // the subscription's `lan`, null none (not allowed, no Yggdrasil service, an older node)
    val lan: RayLan? = null,
    // addresses the user's devices had before a rotation, still taken for a while (lan-v1 §5)
    val lanPrevious: List<RayLanPrevious>? = null,
    // every name a line of the subscription carried (server name, address), lower case → when it was last there
    // (this device's clock, unix s): the node's front still serves a naive name for a while after the subscription
    // dropped it (up to 3 previous ones a service, raycontrol R4-42), so a fake QUIC Initial must not name it either
    val pastNames: Map<String, Long> = emptyMap(),
    // names-v1 (RayNames): the node's name and addresses as its package (or the last subscription) gives them, and
    // the addresses of the last subscription; none from a node before raycontrol v0.34.0
    val dnsName: String? = null,
    val addrs: List<String> = emptyList(),
    val subAddrs: List<String> = emptyList(),
) {
    /** The node's `attest` where this phone proves itself to it: null with the node's mode off or the user's choice off. */
    val attestUsed: RayAttest? get() = attest.takeUnless { attestOff }

    /** The phone has what it proves itself with at [now] (this device's clock): a key, and the node's word that it holds. */
    fun attestProves(now: Long) = attestKeys?.key != null && (attestUsed?.until ?: 0) > now + clockSkew

    /** The registration whose claim ([RayAttestKeys.pending]) is [claim] goes on: not switched off since, nor off and on. */
    fun attestClaimed(claim: String) = attestUsed != null && attestKeys?.pending == claim

    /**
     * names-v1: the node's addresses its signed data names, the package's and the last subscription's, with its host
     * when that is an address (a row may dial it as it is); none for a node before raycontrol v0.34.0, which goes as
     * before.
     */
    val knownAddrs: List<String>
        get() = if (addrs.isEmpty() && subAddrs.isEmpty()) emptyList()
        else (addrs + subAddrs + RayNames.addrs(listOf(host))).distinct()

    /** names-v1: the node's name when it has addresses to fall back to, null otherwise (reached by [host] as before). */
    val reachName get() = dnsName?.takeIf { knownAddrs.isNotEmpty() }

    /** What the node is called in the app: its admin's name, else "raycontrol · <host>" as before. */
    val displayName get() = groupName(host, name)

    /** The node in a line of text: its name and address, or the address alone. */
    val label get() = name?.let { "$it · $host" } ?: host

    /** The SPA versions the node takes: the last subscription's, the device package's before it (spa-v3 §5). */
    val knockVersions get() = spaVersions ?: spa.versions

    /** The node's SPA parameters for the core, with the carriers and the versions it takes. */
    fun spaJson(): JsonObject = spa.copy(versions = knockVersions).toJson().apply {
        spaCarriers?.let { carriers -> add("carriers", JsonArray().apply { carriers.forEach { add(it) } }) }
    }

    /** an admin device of the node, registered through the API: the admin mode is available */
    val isAdmin get() = api != null && identity != null

    /** the key reference handed to the core; the key itself never enters the config */
    val keyRef get() = "raycontrol:${spa.nodeId}:$deviceId"

    fun matchesHost(address: String?) =
        !address.isNullOrBlank() && address.trim().removePrefix("[").removeSuffix("]").removeSuffix(".").let {
            it.equals(host, ignoreCase = true) || it.equals(dnsName, ignoreCase = true)
        }

    fun toJson() = JsonObject().apply {
        addProperty("host", host)
        add("spa", spa.toJson())
        addProperty("device_id", deviceId)
        addProperty("device_key_wrapped", deviceKeyWrapped)
        add("services", JsonArray().apply { services.forEach { add(it.toJson()) } })
        subscription?.let { add("sub", it.toJson()) }
        addProperty("sub_seq", subSeq)
        addProperty("group_id", groupId)
        profileIds?.let { ids -> add("profile_ids", JsonObject().apply { ids.forEach { (k, v) -> addProperty(k, v) } }) }
        addProperty("refresh_at", refreshAt)
        add("links", JsonObject().apply { links.forEach { (k, v) -> add(k, v.toJson()) } })
        addProperty("clock_skew", clockSkew)
        doh?.let { addProperty("doh", it) }
        dohPins?.let { addProperty("doh_pins", it) }
        api?.let { add("api", it.toJson()) }
        identity?.let { add("identity", it.toJson()) }
        identityNext?.let { add("identity_next", it.toJson()) }
        probe?.let { add("probe", it.toJson()) }
        spaCarriers?.let { carriers -> add("spa_carriers", JsonArray().apply { carriers.forEach { add(it) } }) }
        spaVersions?.let { versions -> add("spa_versions", JsonArray().apply { versions.forEach { add(it) } }) }
        if (failedFetches > 0) addProperty("failed_fetches", failedFetches)
        failedNetwork?.let { addProperty("failed_network", it) }
        if (busyUntil > 0) addProperty("busy_until", busyUntil)
        if (busyFetches > 0) addProperty("busy_fetches", busyFetches)
        if (relays.isNotEmpty()) add("relays", JsonArray().apply { relays.forEach { add(it.toJson()) } })
        dnsProbeKey?.let { addProperty("dns_probe_key", it) }
        if (subUpdatedAt > 0) addProperty("sub_updated_at", subUpdatedAt)
        if (subExpires > 0) addProperty("sub_expires", subExpires)
        name?.let { addProperty("name", it) }
        if (appReleases.isNotEmpty()) add("app_releases", JsonArray().apply { appReleases.forEach { add(it.toJson()) } })
        note?.let { addProperty("note", it) }
        traffic?.let { add("traffic", it.toJson()) }
        client?.let { add("client", it.toJson()) }
        speed?.let { add("speed", it.toJson()) }
        // a string, not a member's value: Gson would read its numbers back as it likes, the text comes back as it was
        rules?.let { addProperty("rules", it) }
        attest?.let { add("attest", it.toJson()) }
        attestKeys?.let { add("attest_keys", it.toJson()) }
        if (attestOff) addProperty("attest_off", true)
        lanShow?.let { addProperty("lan_show", it) }
        if (lanShowAt > 0) addProperty("lan_show_at", lanShowAt)
        lan?.let { add("lan", it.toJson()) }
        lanPrevious?.takeIf { it.isNotEmpty() }?.let { list -> add("lan_previous", JsonArray().apply { list.forEach { add(it.toJson()) } }) }
        if (pastNames.isNotEmpty()) add("past_names", JsonObject().apply { pastNames.forEach { (k, v) -> addProperty(k, v) } })
        dnsName?.let { addProperty("dns_name", it) }
        if (addrs.isNotEmpty()) add("addrs", JsonArray().apply { addrs.forEach { add(it) } })
        if (subAddrs.isNotEmpty()) add("sub_addrs", JsonArray().apply { subAddrs.forEach { add(it) } })
    }

    /**
     * The seconds left at [now] of a busy node's wait ([busyUntil]), 0 when it is over or there is none. One longer
     * than any the app plans is of a clock set back since, and is none.
     */
    fun busyLeft(now: Long): Long = (busyUntil - now).takeIf { it in 1..RaySubscription.MAX_BUSY_RETRY } ?: 0

    /** The relay with this address, for a profile row through it. */
    fun relayAt(address: String?): RayRelay? {
        val host = address?.trim()?.removePrefix("[")?.removeSuffix("]") ?: return null
        return relays.firstOrNull { it.host.trim('[', ']').equals(host, ignoreCase = true) }
    }

    companion object {
        fun fromJson(o: JsonObject) = RayNode(
            host = o.string("host"),
            spa = RaySpaParams.fromJson(o.getAsJsonObject("spa")),
            deviceId = o.string("device_id"),
            deviceKeyWrapped = o.string("device_key_wrapped"),
            services = o.getAsJsonArray("services")?.map { RayService.fromJson(it.asJsonObject) }.orEmpty(),
            subscription = (o.get("sub") as? JsonObject)?.let { RaySubscriptionInfo.fromJson(it) },
            subSeq = o.get("sub_seq")?.asLong ?: 0,
            groupId = o.get("group_id")?.asLong ?: 0,
            profileIds = (o.get("profile_ids") as? JsonObject)?.entrySet()?.associate { it.key to it.value.asLong },
            refreshAt = o.get("refresh_at")?.asLong ?: 0,
            links = (o.get("links") as? JsonObject)?.entrySet()?.associate { it.key to RayLinks.fromJson(it.value.asJsonObject) }.orEmpty(),
            clockSkew = o.get("clock_skew")?.asLong ?: 0,
            doh = o.get("doh")?.takeIf { it.isJsonPrimitive }?.asString,
            dohPins = o.get("doh_pins")?.takeIf { it.isJsonPrimitive }?.asString,
            api = (o.get("api") as? JsonObject)?.let { RayApiInfo.fromJson(it) },
            identity = (o.get("identity") as? JsonObject)?.let { RayIdentity.fromJson(it) },
            identityNext = (o.get("identity_next") as? JsonObject)?.let { RayIdentity.fromJson(it) },
            probe = (o.get("probe") as? JsonObject)?.let { RayProbeInfo.fromJson(it) },
            spaCarriers = (o.get("spa_carriers") as? JsonArray)?.mapNotNull { runCatching { it.asString }.getOrNull() },
            spaVersions = (o.get("spa_versions") as? JsonArray)?.let { spaVersions(JsonObject().apply { add("versions", it) }) },
            failedFetches = o.get("failed_fetches")?.asInt ?: 0,
            failedNetwork = o.get("failed_network")?.takeIf { it.isJsonPrimitive }?.asString,
            busyUntil = o.get("busy_until")?.asLong ?: 0,
            busyFetches = o.get("busy_fetches")?.asInt ?: 0,
            relays = RayRelay.listFromJson(o.get("relays") as? JsonArray),
            dnsProbeKey = o.get("dns_probe_key")?.takeIf { it.isJsonPrimitive }?.asString,
            subUpdatedAt = o.get("sub_updated_at")?.asLong ?: 0,
            subExpires = o.get("sub_expires")?.asLong ?: 0,
            name = o.get("name")?.takeIf { it.isJsonPrimitive }?.asString?.let(::nodeName),
            appReleases = RayAppRelease.listFromJson(o.get("app_releases") as? JsonArray),
            note = o.get("note")?.takeIf { it.isJsonPrimitive }?.asString?.let(::nodeNote),
            traffic = RayTraffic.fromJson(o.get("traffic") as? JsonObject),
            client = RayClientMin.fromJson(o.get("client") as? JsonObject),
            speed = RaySpeed.fromJson(o.get("speed") as? JsonObject),
            rules = (o.get("rules") as? JsonPrimitive)?.takeIf { it.isString }?.asString?.takeIf { it.isNotEmpty() },
            attest = RayAttest.fromJson(o.get("attest") as? JsonObject),
            attestKeys = RayAttestKeys.fromJson(o.get("attest_keys") as? JsonObject),
            attestOff = o.get("attest_off")?.takeIf { it.isJsonPrimitive }?.let { runCatching { it.asBoolean }.getOrNull() } == true,
            lanShow = o.get("lan_show")?.takeIf { it.isJsonPrimitive }?.let { runCatching { it.asBoolean }.getOrNull() },
            lanShowAt = o.get("lan_show_at")?.asLong ?: 0,
            lan = RayLan.fromJson(o.get("lan") as? JsonObject),
            lanPrevious = (o.get("lan_previous") as? JsonArray)?.mapNotNull { (it as? JsonObject)?.let(RayLanPrevious::fromJson) },
            pastNames = (o.get("past_names") as? JsonObject)?.entrySet()?.mapNotNull { (name, at) ->
                runCatching { name.trim().lowercase() to at.asLong }.getOrNull()?.takeIf { it.first.isNotEmpty() }
            }?.toMap().orEmpty(),
            dnsName = RayNames.name(o.get("dns_name")?.takeIf { it.isJsonPrimitive }?.asString),
            addrs = RayNames.addrs((o.get("addrs") as? JsonArray)?.mapNotNull { runCatching { it.asString }.getOrNull() }),
            subAddrs = RayNames.addrs((o.get("sub_addrs") as? JsonArray)?.mapNotNull { runCatching { it.asString }.getOrNull() }),
        )

        /** The group name of the node at [host] called [name] (null: none given). */
        fun groupName(host: String, name: String?) = name ?: "raycontrol · $host"

        // a name is shown as it is, its length in characters (code points) bounded
        private const val MAX_NAME = 48

        /**
         * [raw] as a name to show, or null: none, or nothing left. Control and format characters go (a right-to-left
         * override would turn the rest around, a line break would split it), whitespace runs become one space, at
         * most [MAX_NAME] characters stay.
         */
        fun nodeName(raw: String?): String? {
            if (raw == null) return null
            val out = StringBuilder()
            var space = false
            var count = 0
            var i = 0
            while (i < raw.length && count < MAX_NAME) {
                val cp = raw.codePointAt(i)
                i += Character.charCount(cp)
                when {
                    Character.isWhitespace(cp) || Character.isSpaceChar(cp) -> space = out.isNotEmpty()
                    dropped(cp) -> {}
                    else -> {
                        if (space) {
                            out.append(' ')
                            count++
                            space = false
                        }
                        if (count < MAX_NAME) {
                            out.appendCodePoint(cp)
                            count++
                        }
                    }
                }
            }
            return out.toString().trim().takeIf { it.isNotEmpty() }
        }

        // the node's note: one line, its length in characters (code points) bounded as the node bounds it
        const val MAX_NOTE = 200

        // marks on one character the note keeps: the node takes no more (a stack of them runs over the card's lines)
        private const val MAX_MARKS = 4

        private fun isMark(cp: Int) = Character.getType(cp).let {
            it == Character.NON_SPACING_MARK.toInt() || it == Character.ENCLOSING_MARK.toInt() ||
                it == Character.COMBINING_SPACING_MARK.toInt()
        }

        private fun isTag(cp: Int) = cp in 0xE0020..0xE007E

        /**
         * [raw] as the node's note to show, or null: none, or nothing left. The name's rules (control, format,
         * private use and unassigned characters go, whitespace runs and line breaks become one space) and what emoji
         * and scripts need: a zero-width joiner or non-joiner between two characters, the tags of a subdivision flag
         * after U+1F3F4 up to their U+E007F; a mark only on a character, at most [MAX_MARKS] on one. More than
         * [MAX_NOTE] characters end in "…": the note is never cut short without a sign.
         */
        fun nodeNote(raw: String?, max: Int = MAX_NOTE): String? {
            if (raw == null) return null
            val out = StringBuilder()
            var count = 0
            var space = false
            // a joiner waits for the character after it: before a space, a mark or the end it goes
            var joiner = 0
            // marks on the last character; -1 none can go on (the start, after a space or a joiner)
            var marks = -1
            // where the last character with what holds to it (marks, a joined one, a skin tone, a flag's other half,
            // tags) began: a cut goes back to it, never into the middle of one
            var boundary = 0
            var regional = 0
            var cut = false
            fun put(cp: Int): Boolean {
                if (count >= max) {
                    cut = true
                    return false
                }
                out.appendCodePoint(cp)
                count++
                return true
            }
            var i = 0
            while (i < raw.length && !cut) {
                val cp = raw.codePointAt(i)
                i += Character.charCount(cp)
                when {
                    Character.isWhitespace(cp) || Character.isSpaceChar(cp) -> {
                        space = out.isNotEmpty()
                        joiner = 0
                        marks = -1
                        regional = 0
                    }
                    cp == 0x200C || cp == 0x200D -> if (marks >= 0 && !space && joiner == 0) joiner = cp
                    isMark(cp) -> if (marks in 0 until MAX_MARKS && joiner == 0 && !space && put(cp)) marks++
                    dropped(cp) -> {}
                    else -> {
                        regional = if (cp in 0x1F1E6..0x1F1FF) regional + 1 else 0
                        // a new character, unless it holds to the last: joined to it, a skin tone, the second of a
                        // flag's two letters
                        val holds = joiner != 0 || cp in 0x1F3FB..0x1F3FF || (regional > 0 && regional % 2 == 0)
                        if (!holds) boundary = out.length
                        if (space) {
                            if (!put(' '.code)) break
                            space = false
                        }
                        if (joiner != 0) {
                            if (!put(joiner)) break
                            joiner = 0
                        }
                        if (!put(cp)) break
                        marks = 0
                        // a subdivision flag: U+1F3F4, its tags and their end, whole or without the tags
                        if (cp == 0x1F3F4) {
                            var j = i
                            while (j < raw.length && isTag(raw.codePointAt(j))) j += Character.charCount(raw.codePointAt(j))
                            if (j > i && j < raw.length && raw.codePointAt(j) == 0xE007F) {
                                val end = j + Character.charCount(0xE007F)
                                val tags = raw.substring(i, end)
                                if (count + tags.codePointCount(0, tags.length) > max) {
                                    cut = true
                                    break
                                }
                                out.append(tags)
                                count += tags.codePointCount(0, tags.length)
                                i = end
                            }
                        }
                    }
                }
            }
            if (cut) out.setLength(boundary)
            val text = out.toString().trim()
            if (text.isEmpty()) return null
            return if (cut) "$text…" else text
        }

        /**
         * A character a name or a note leaves out: control, format (bidi controls, invisible ones, tags), private use,
         * surrogates; unassigned ones too, but not where emoji are added (U+1F000-U+1FAFF): the node takes newer emoji
         * than an older Android knows, and those cannot turn text around or break a line.
         */
        private fun dropped(cp: Int) = when (Character.getType(cp).toByte()) {
            Character.CONTROL, Character.FORMAT, Character.PRIVATE_USE, Character.SURROGATE -> true
            Character.UNASSIGNED -> cp !in 0x1F000..0x1FAFF
            else -> false
        }
    }
}

/**
 * The knock outbound options for a node: SPA v2 with the device key passed by reference. Scope is empty, so the
 * node opens everything the device is allowed to use.
 */
fun RayNode.knockOptions(relay: RayRelay? = null): Map<String, Any> = mapOf(
    // through a relay: its SPA, with K_relay out of the same device key (relay-v1 §3)
    "spa_v2" to (relay?.spa ?: spa).let { p ->
        mapOf(
            "node_id" to p.nodeId,
            "epoch_len_s" to p.epochLenS,
            "slot_len_s" to p.slotLenS,
            "port_key" to p.portKey,
            "port_base" to p.portBase,
            "port_range" to p.portRange,
            "len_min" to p.lenMin,
            "len_max" to p.lenMax,
            "device_key_ref" to keyRef,
        ) + (
            // spa-v3: the relay's own word (relays[].spa.versions), the node's last signed one
            (if (relay != null) relay.spa.versions else knockVersions).takeIf { 3 in it }?.let { mapOf("versions" to it) } ?: emptyMap()
        )
    } + (if (relay != null) mapOf("relay" to mapOf("exit_node_id" to spa.nodeId, "id" to relay.id))
    else spaCarriers?.let { mapOf("carriers" to it) } ?: emptyMap()),
    // a UDP session without replies sends a new packet once
    "silence" to "15s",
) + (
    // names-v1: the node's own addresses, the only ones its names are knocked and dialled at (with SPA v3 a DNS
    // answer too, spa-v3 §6, these after it); through a relay, the relay's (relay-names-v1 §8: a row by the relay's
    // name dials the name, which resolves to the relay)
    if (relay != null) RayNames.addrs(listOf(relay.host)).takeIf { it.isNotEmpty() }?.let { mapOf("node_addresses" to it) } ?: emptyMap()
    else if (knownAddrs.isNotEmpty()) mapOf("node_addresses" to knownAddrs) else emptyMap()
)

/**
 * One writer at a time across the app's processes: the UI and the scheduled refresh (`:bg`) both change the node
 * list and the node's profile rows. Reentrant within a thread.
 */
object RayNodesLock {
    private val local = ReentrantLock()

    fun <T> withLock(block: () -> T): T {
        local.lock()
        try {
            if (local.holdCount > 1) return block()
            RandomAccessFile(File(app.filesDir, "raycontrol.lock"), "rw").channel.use { channel ->
                // FileLock is AutoCloseable only from API 24
                val lock = channel.lock()
                try {
                    return block()
                } finally {
                    lock.release()
                }
            }
        } finally {
            local.unlock()
        }
    }
}

object RayNodes {

    const val STOPPED = -1L

    /** The last parsed list and the text it came from: a config build asks for it once per hop. */
    @Volatile
    private var parsed: Pair<String, List<RayNode>>? = null

    fun list(): List<RayNode> {
        val raw = DataStore.configurationStore.getString(Key.RAYCONTROL_NODES, null)
        if (raw.isNullOrBlank()) return emptyList()
        parsed?.let { (text, nodes) -> if (text == raw) return nodes }
        return parse(raw).also { parsed = raw to it }
    }

    private fun parse(raw: String): List<RayNode> {
        return try {
            JsonParser.parseString(raw).asJsonArray.mapNotNull {
                try {
                    RayNode.fromJson(it.asJsonObject)
                } catch (e: Exception) {
                    Logs.w("raycontrol: skipping a broken node entry: ${e.message}")
                    null
                }
            }
        } catch (e: Exception) {
            Logs.w("raycontrol: broken node list: ${e.message}")
            emptyList()
        }
    }

    private fun save(nodes: List<RayNode>) {
        DataStore.configurationStore.putString(
            Key.RAYCONTROL_NODES, JsonArray().apply { nodes.forEach { add(it.toJson()) } }.toString()
        )
        syncLogRedactions(nodes)
    }

    /** The relays' addresses, as a link and as the core write them, and their entries' passwords (relay-entry-v1). */
    internal fun relaySecrets(relays: List<RayRelay>): List<String> = relays.flatMap { relay ->
        listOfNotNull(relay.host, relay.host.trim('[', ']'), relay.entry?.password, relay.entry?.nextPassword)
    }.distinct()

    /**
     * The nodes' addresses never reach the log or the debug export (libcore redact.go): set at each process' start
     * and whenever the nodes change.
     */
    fun syncLogRedactions(nodes: List<RayNode> = runCatching { list() }.getOrDefault(emptyList())) {
        val hosts = nodes.flatMap { node ->
            RayRows.nodeHosts(node.host, node.doh, node.links.values.flatMap { listOfNotNull(it.link, it.next) }) +
                listOfNotNull(node.dnsName) + node.knownAddrs
        }
        // subscription links carry their token in the path (panels: /sub/<token>)
        val paths = runCatching { SagerDatabase.groupDao.allGroups() }.getOrDefault(emptyList())
            .mapNotNull { it.subscription?.link }.flatMap(RayRows::subscriptionSecrets)
        runCatching { libcore.Libcore.setLogRedactions((hosts + paths + nodes.flatMap { relaySecrets(it.relays) }).distinct().joinToString("\n")) }
    }

    /**
     * Imports a registration; the same node is replaced (a new device key for it). [identity] is the client
     * certificate a registration through the API made; a package of the same device keeps the one it had.
     */
    fun import(registration: RayRegistration, identity: RayIdentity? = null): RayNode = RayNodesLock.withLock {
        val wrapped = DeviceKeyVault.wrap(hexToBytes(registration.deviceKey))
        // a new registration of the same node keeps its profile group and rows
        val old = list().firstOrNull { it.spa.nodeId == registration.spa.nodeId }
        checkForApp(registration, old)
        val node = RayNode(
            registration.host, registration.spa, registration.deviceId, wrapped, registration.services,
            registration.subscription, groupId = old?.groupId ?: 0, profileIds = if (old == null) emptyMap() else old.profileIds,
            api = registration.api,
            identity = identity ?: old?.identity?.takeIf { old.deviceId == registration.deviceId && registration.api != null },
            // an older package of the same node (same signing and TLS keys) must not let an older subscription in;
            // a node with new keys starts its seq anew
            subSeq = old?.subSeq?.takeIf {
                val a = old.subscription
                val b = registration.subscription
                a != null && b != null && a.pin == b.pin && a.ed25519 == b.ed25519 && a.mldsa65 == b.mldsa65
            } ?: 0,
            // names-v1: the package's name and addresses; a package without them (an older node's) keeps none
            dnsName = registration.dnsName,
            addrs = registration.addrs,
            // app-attest-v1: the same device keeps its registration and its keys (one under way among them); another
            // device's are not its
            attest = old?.attest?.takeIf { old.deviceId == registration.deviceId },
            attestKeys = old?.attestKeys?.takeIf { old.deviceId == registration.deviceId },
            attestOff = old?.attestOff == true,
        )
        save(list().filter { it.spa.nodeId != node.spa.nodeId } + node)
        node
    }

    /**
     * Throws unless [registration] is a package for this app, before anything is kept: one that names a bot's role
     * ([RayApi.IntegrationRole]), or one with no subscription where the node's kept package [old] has one
     * ([RayApi.NoSubscription]: a bot's package from a node before roles were named). Kept, either would replace this
     * device's own registration at the node with one that brings no profiles.
     */
    fun checkForApp(registration: RayRegistration, old: RayNode?) {
        registration.role?.let { if (it !in RayApi.APP_ROLES) throw RayApi.IntegrationRole(it) }
        if (registration.subscription == null && old?.subscription != null) throw RayApi.NoSubscription()
    }

    /**
     * Removes the stored node and drops its key from this process's core (latency tests ran here). The service's
     * core drops it on the reload that follows (buildConfig).
     */
    fun remove(nodeId: String) {
        val left = RayNodesLock.withLock {
            RayChannel.forget(nodeId)
            list().filter { it.spa.nodeId != nodeId }.also { save(it) }
        }
        retainCoreKeys(left)
        // its rules, its own sets and the sets they needed go with it
        RayRules.forget(nodeId)
    }

    fun get(nodeId: String) = list().firstOrNull { it.spa.nodeId == nodeId }

    /**
     * Whether a group is a node's: its rows are this device's (its credentials, the knock with this device's key), so
     * they are not shared; another device registers with an invite of its own (salamander-device-v1 §6).
     */
    fun ownsGroup(groupId: Long) = groupId != 0L && list().any { it.groupId == groupId }

    /**
     * Changes the stored node in place: [change] gets the current entry, so a re-import (a new key) in between is
     * kept. Returns the stored node, or null when it was removed meanwhile.
     */
    fun update(nodeId: String, change: (RayNode) -> RayNode): RayNode? = RayNodesLock.withLock {
        var updated: RayNode? = null
        val nodes = list().map {
            if (it.spa.nodeId == nodeId) change(it).also { n -> updated = n } else it
        }
        if (updated != null) save(nodes)
        updated
    }

    /**
     * dnsauth's key of [node]'s device for service [serviceId] (dnsauth-v1 §2), as hex, for the slipstream client's
     * environment; the device key itself stays here.
     */
    fun dnsAuthKeyHex(node: RayNode, serviceId: Int): String {
        val key = try {
            DeviceKeyVault.unwrap(node.deviceKeyWrapped)
        } catch (e: Exception) {
            throw Exception("raycontrol node ${node.host}: the device key cannot be read (import the node again): ${e.message}")
        }
        val derived = try {
            DnsAuthKey.derive(key, node.spa.nodeId, serviceId)
        } finally {
            key.fill(0)
        }
        return derived.joinToString("") { "%02x".format(it) }.also { derived.fill(0) }
    }

    /** the device key as hex, for the core */
    fun deviceKeyHex(node: RayNode): String {
        val key = DeviceKeyVault.unwrap(node.deviceKeyWrapped)
        return key.joinToString("") { "%02x".format(it) }.also { key.fill(0) }
    }

    /** the node whose subscription row [profileId] is, with the row's key */
    fun ownerOf(profileId: Long): Pair<RayNode, String>? {
        if (profileId <= 0) return null
        for (node in list()) {
            val key = node.profileIds?.entries?.firstOrNull { it.value == profileId && !it.key.startsWith("stale:") }?.key
            if (key != null) return node to key
        }
        return null
    }

    fun forHost(address: String?): RayNode? = if (address.isNullOrBlank()) null else list().firstOrNull { it.matchesHost(address) }

    /**
     * The node and the relay of a row of the node's subscription through that relay, by the row's key: a row through
     * the relay by its name (relay-names-v1 §8) dials the name, not the relay's address.
     */
    fun relayOfRow(profileId: Long): Pair<RayNode, RayRelay>? {
        val (node, key) = ownerOf(profileId) ?: return null
        val id = RayRelays.relayOfKey(key) ?: return null
        return node.relays.firstOrNull { it.id == id }?.let { node to it }
    }

    /** The node behind the relay at this address, and the relay (a profile row through a relay, relay-v1 §4). */
    fun forRelayHost(address: String?): Pair<RayNode, RayRelay>? {
        if (address.isNullOrBlank()) return null
        for (node in list()) node.relayAt(address)?.let { return node to it }
        return null
    }

    /**
     * The names the node serves (its host, the SNI and server names of its profiles, its DoH): a fake QUIC Initial
     * naming one of them would pin the flow to that backend of the node's front (niko-mux-note.md §2).
     *
     * Every name the subscription carries counts, not the rows' current ones alone: the front serves a rotation's
     * next name ahead of its time and the previous one after it (naive's names, R4-42), so both lines of a row are
     * read, `link` and `next`, whichever is in the profile now; and the names earlier subscriptions carried
     * ([RayNode.pastNames]), which the front still serves for a while after the subscription has dropped them.
     */
    fun names(node: RayNode, now: Long = System.currentTimeMillis() / 1000): Set<String> {
        val names = mutableSetOf(node.host.lowercase())
        node.dnsName?.let { names += it }
        node.doh?.let { runCatching { java.net.URI(it).host }.getOrNull() }?.let { names += it.lowercase() }
        for (id in node.profileIds.orEmpty().values) {
            SagerDatabase.proxyDao.getById(id)?.requireBean()?.let { names += servedNames(it) }
        }
        return names + linkNames(node.links) + node.pastNames.filterValues { now - it <= PAST_NAMES_KEEP_S }.keys
    }

    // the front keeps a previous naive name until the next switches, up to 90 days without them: twice that here
    private const val PAST_NAMES_KEEP_S = 180L * 24 * 3600

    // a bound on the previous names of a node whose names change often: the most recently seen stay
    private const val PAST_NAMES_MAX = 64

    /**
     * [past] with the names of [links] seen [now]: each name's time is the last subscription that carried it. Every
     * name of [links] stays; of the others, those unseen for 180 days go, and at most [PAST_NAMES_MAX] stay, the most
     * recently seen. The bound is on the previous names alone: a node with many rows would otherwise push them out
     * with its current ones, the very names a fake must still not carry.
     */
    internal fun rememberNames(past: Map<String, Long>, links: Map<String, RayLinks>, now: Long): Map<String, Long> {
        val current = linkNames(links)
        val previous = past.filterKeys { it !in current }.filterValues { now - it <= PAST_NAMES_KEEP_S }.entries
            .sortedWith(compareByDescending<Map.Entry<String, Long>> { it.value }.thenBy { it.key })
            .take(PAST_NAMES_MAX).associate { it.key to it.value }
        return previous + current.associateWith { now }
    }

    /** The names in the subscription's lines themselves, `link` and `next` of every row. */
    internal fun linkNames(rows: Map<String, RayLinks>): Set<String> {
        val names = mutableSetOf<String>()
        for (links in rows.values) {
            for (link in listOfNotNull(links.link, links.next)) {
                runCatching { RayRows.parse(link) }.getOrNull()?.let { names += servedNames(it) }
            }
        }
        return names
    }

    /** The names a profile reaches its server by: the TLS server name and the address. */
    internal fun servedNames(bean: AbstractBean): List<String> = listOfNotNull(
        (bean as? HysteriaBean)?.sni, (bean as? StandardV2RayBean)?.sni, (bean as? NaiveBean)?.sni,
        bean.serverAddress, bean.yggPeer?.let { io.niko.fmt.yggPeerHost(it) },
    ).map { it.trim().lowercase() }.filter { it.isNotEmpty() }

    /** Hands the node's device key to the core and returns the knock outbound options. */
    fun prepareKnock(node: RayNode, relay: RayRelay? = null): Map<String, Any> {
        prepareDeviceKey(node)
        return node.knockOptions(relay)
    }

    /**
     * Puts the node's device key into the core under [RayNode.keyRef]: SPA and the dnsauth-v1 tag of its DNS tunnels
     * take it by that reference, so the key itself never is in a config.
     */
    fun prepareDeviceKey(node: RayNode) {
        // the Keystore unwrap is slow and a build asks once per hop: once per key and process (a new import of the
        // node wraps its key anew, so a changed key is set again)
        if (keysInCore[node.keyRef] == node.deviceKeyWrapped) return
        val key = try {
            DeviceKeyVault.unwrap(node.deviceKeyWrapped)
        } catch (e: Exception) {
            throw Exception("raycontrol node ${node.host}: the device key cannot be read (import the node again): ${e.message}")
        }
        Libcore.spaSetDeviceKey(node.keyRef, key.joinToString("") { "%02x".format(it) })
        key.fill(0)
        keysInCore[node.keyRef] = node.deviceKeyWrapped
    }

    /** the device keys this process put into its core: reference to the wrapped key it came from */
    private val keysInCore = java.util.concurrent.ConcurrentHashMap<String, String>()

    /** Drops from the core (and from [keysInCore]) the device keys of nodes no longer stored. */
    fun retainCoreKeys(nodes: List<RayNode> = list()) {
        val refs = nodes.map { it.keyRef }
        keysInCore.keys.retainAll(refs.toSet())
        Libcore.spaRetainDeviceKeys(refs.joinToString("\n"))
    }

    private fun hexToBytes(hex: String) = ByteArray(hex.length / 2) { hex.substring(it * 2, it * 2 + 2).toInt(16).toByte() }
}
