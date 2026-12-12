package io.niko.raycontrol

import com.google.gson.JsonObject
import com.google.gson.JsonParser

/**
 * The lists' state as the screens read it (nikorules.Status): the manifest in use, its freshness, the check against
 * GitHub, the alarms and each node's rules. Read from [RayRules.status]; a status that does not read is none.
 */
data class RulesStatus(
    /** rules-v1 is on in this build (nikorules.Active) */
    val active: Boolean,
    /** the manifest in use: its version, 0 with none; its build time, unix s; where it came from (SOURCE_*) */
    val version: Long,
    val issued: Long,
    val source: String,
    /** FRESH_*: the freshness of that manifest; [expires] the counted signature's, unix s, 0 none */
    val freshness: String,
    val expires: Long,
    /** a check against GitHub since this boot gave the time to hold signatures against */
    val reference: Boolean,
    /** the check against GitHub: the last good one and the last try, unix s, 0 never; the failures in a row */
    val lastOk: Long,
    val lastTry: Long,
    val failures: Int,
    val alarms: List<RulesAlarm>,
    /** each node's rules, by node id: a node without a rules field is not here */
    val nodes: Map<String, List<NodeRule>>,
) {
    companion object {
        const val SOURCE_NODE = "node"
        const val SOURCE_GITHUB = "github"
        const val SOURCE_SNAPSHOT = "snapshot"

        const val FRESH_CONFIRMED = "confirmed"
        const val FRESH_UNCONFIRMED = "unconfirmed"
        const val FRESH_EXPIRED = "expired"

        fun parse(json: String?): RulesStatus? = runCatching {
            val o = JsonParser.parseString(json ?: return null).asJsonObject
            val manifest = o.obj("manifest")
            val freshness = o.obj("freshness")
            val check = o.obj("check")
            RulesStatus(
                active = o.bool("active"),
                version = manifest.long("version"),
                issued = manifest.long("issued"),
                source = manifest.str("source"),
                freshness = freshness.str("state"),
                expires = freshness.long("expires"),
                reference = freshness.bool("reference"),
                lastOk = check.long("last_ok"),
                lastTry = check.long("last_try"),
                failures = check.long("failures").toInt(),
                alarms = o.getAsJsonArray("alarms")?.map {
                    val a = it.asJsonObject
                    RulesAlarm(a.str("code"), a.str("node"))
                }.orEmpty(),
                nodes = o.obj("nodes").entrySet().associate { (id, node) ->
                    id to node.asJsonObject.getAsJsonArray("rules")?.map { NodeRule.parse(it.asJsonObject) }.orEmpty()
                },
            )
        }.getOrNull()

        private fun JsonObject.obj(key: String): JsonObject = get(key)?.takeIf { it.isJsonObject }?.asJsonObject ?: JsonObject()
        private fun JsonObject.str(key: String): String = get(key)?.takeIf { it.isJsonPrimitive }?.asString.orEmpty()
        private fun JsonObject.long(key: String): Long = get(key)?.takeIf { it.isJsonPrimitive }?.asLong ?: 0
        private fun JsonObject.bool(key: String): Boolean = get(key)?.takeIf { it.isJsonPrimitive }?.asBoolean ?: false
        internal fun JsonObject.strings(key: String): List<String> =
            getAsJsonArray(key)?.mapNotNull { e -> e.takeIf { it.isJsonPrimitive }?.asString }.orEmpty()
    }
}

/** One thing the user must see (nikorules.Alarm): its code (ALARM_*), and the node it is about, empty for none. */
data class RulesAlarm(val code: String, val node: String) {
    companion object {
        const val NODE_SERVES_OLD_LISTS = "node-serves-old-lists"
        const val COULD_NOT_VERIFY = "could-not-verify"
        const val LISTS_CI = "lists-ci"
        const val EXPIRED = "expired"
        const val SNAPSHOT_IN_USE = "snapshot-in-use"
        const val MANIFEST_REFUSED = "manifest-refused"
        const val FILE_REFUSED = "file-refused"
    }
}

/**
 * One rule a node's subscription enforces, as the plan has it (nikorules.PlanRule): the set, what is done with it,
 * its state on this device, and what names the set for a person ([setKind], [setCountry], [setNames]).
 */
data class NodeRule(
    val set: String,
    /** ACTION_* as the subscription has it */
    val action: String,
    /** the relay's id for ACTION_RELAY, else empty */
    val relay: String,
    /** FALLBACK_* for a relay rule: what the set's connections do while the relay is not there */
    val fallback: String,
    /** a relay rule's adaptive mode: only the set's destinations go through the relay, the app's others through the node */
    val adaptive: Boolean,
    /** STATE_*; [reason] REASON_* where it is not STATE_OK */
    val state: String,
    val reason: String,
    val setKind: String = "",
    val setCountry: String = "",
    val setNames: List<String> = emptyList(),
    /** what a node's own set holds (nikorules.OwnCoverage); null for a set of the lists or one not built here */
    val coverage: OwnCoverage? = null,
) {
    /** a set the node's administrator made, not one of the lists' */
    val own get() = set.startsWith(OWN_PREFIX)

    companion object {
        const val OWN_PREFIX = "own:"

        const val ACTION_BLOCK = "block"
        const val ACTION_NODE = "node"
        const val ACTION_RELAY = "relay"
        const val ACTION_DIRECT = "direct"

        const val FALLBACK_NODE = "node"

        const val STATE_OK = "ok"
        const val STATE_NOT_FOUND = "not-found"
        const val STATE_WAITING = "waiting"
        const val STATE_DROPPED = "dropped"

        const val REASON_CDN = "cdn"
        const val REASON_RELAY_NOT_INSIDE_ONLY = "relay-not-inside-only"
        const val REASON_RELAY_OWN = "relay-own"
        const val REASON_RELAY_OTHER_COUNTRY = "relay-other-country"
        const val REASON_OWN_TAG = "own-tag"
        const val REASON_DIRECT_WAITS = "direct-waits"
        const val REASON_UNKNOWN_ACTION = "unknown-action"

        const val KIND_INSIDE_ONLY = "inside-only"
        const val KIND_BLOCKED = "blocked"
        const val KIND_ADS = "ads"
        const val KIND_COUNTRY = "country"
        const val KIND_CDN = "cdn"

        internal fun parse(o: JsonObject) = with(RulesStatus) {
            NodeRule(
                set = o.get("set")?.asString.orEmpty(),
                action = o.get("action")?.asString.orEmpty(),
                relay = o.get("relay")?.asString.orEmpty(),
                fallback = o.get("fallback")?.asString.orEmpty(),
                adaptive = o.get("adaptive")?.asBoolean ?: false,
                state = o.get("state")?.asString.orEmpty(),
                reason = o.get("reason")?.asString.orEmpty(),
                setKind = o.get("set_kind")?.asString.orEmpty(),
                setCountry = o.get("set_country")?.asString.orEmpty(),
                setNames = o.strings("set_names"),
                coverage = o.getAsJsonObject("own")?.let {
                    OwnCoverage(
                        names = it.get("names")?.asInt ?: 0,
                        subnets = it.get("subnets")?.asInt ?: 0,
                        // uint64: past Long's range as a decimal
                        ipv4 = it.get("ipv4")?.asBigDecimal?.toDouble() ?: 0.0,
                        ipv6 = it.get("ipv6_64")?.asBigDecimal?.toDouble() ?: 0.0,
                    )
                },
            )
        }
    }
}

/** A node's own set's size: its names and subnets, and the share of IPv4 (of 2^32) and IPv6 (/64 blocks of 2^64). */
data class OwnCoverage(val names: Int, val subnets: Int, val ipv4: Double, val ipv6: Double) {
    val ipv4Share get() = ipv4 / 4294967296.0
    val ipv6Share get() = ipv6 / 18446744073709551616.0
}
