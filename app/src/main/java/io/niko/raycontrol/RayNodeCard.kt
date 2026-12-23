package io.niko.raycontrol

import kotlin.math.abs

/**
 * The short technical facts about a raycontrol node (its card, ui/node): when its subscription came and until when it
 * holds, what keeps it from updating, the path and the dnstt resolver on this network, a clock off.
 */
object RayNodeCard {

    sealed class Fact {
        /** The node refused this device: import it again. */
        data object Refused : Fact()
        data class Failing(val times: Int) : Fact()
        data class Expires(val at: Long, val past: Boolean) : Fact()
        data class Path(val relay: Boolean) : Fact()
        data class Dnstt(val kind: String) : Fact()
        data class Clock(val skew: Long) : Fact()
        data class Traffic(val traffic: RayTraffic) : Fact()

        /** This app is below the node's minimum [min] (client-min-v1): from [from] (unix s), 0 already. */
        data class ClientMin(val min: String, val from: Long) : Fact()
    }

    // a skew the card mentions: SPA v2 fails at 30 s
    const val CLOCK_OFF = 30L

    /**
     * What the card says about [node], in its order; [relay] and [dnsttKind] are this network's (null: unknown),
     * [version] this app's.
     */
    fun facts(node: RayNode, now: Long, relay: Boolean?, dnsttKind: String?, version: String = RayClient.version): List<Fact> = buildList {
        when {
            node.refreshAt == RayNodes.STOPPED -> add(Fact.Refused)
            node.failedFetches > 0 -> add(Fact.Failing(node.failedFetches))
        }
        // the node's minimum version, once this app is below it: refused already, or from a date (the node's clock)
        clientMin(node, now, version)?.let { add(it) }
        // the user's traffic: what is used of the limit, or used up; after what keeps the subscription from coming
        node.traffic?.let { add(Fact.Traffic(it)) }
        if (node.subExpires > 0) add(Fact.Expires(node.subExpires, node.subExpires <= now))
        // the path only for a node with relays: without one it is always direct
        if (relay != null && node.relays.isNotEmpty()) add(Fact.Path(relay))
        dnsttKind?.let { add(Fact.Dnstt(it)) }
        if (abs(node.clockSkew) > CLOCK_OFF) add(Fact.Clock(node.clockSkew))
    }

    /**
     * What the card says of this phone's app-attest at the node (app-attest-client.md §8), null where the node's mode
     * is off. [flowsRefused]: the exit refused a flow for want of a proof within the hour (§6), so the node lets only
     * proven phones in.
     */
    sealed class Attest {
        abstract val flowsRefused: Boolean

        /** proven: [level] tee or strongbox, until [until] (unix s, this phone's clock) */
        data class Proven(val level: String, val until: Long, override val flowsRefused: Boolean = false) : Attest()
        data class Registering(override val flowsRefused: Boolean = false) : Attest()

        /** the node refused the registration: [reason] its code */
        data class Refused(val reason: String, override val flowsRefused: Boolean = false) : Attest()

        /** no registration yet, or one over */
        data class Unproven(override val flowsRefused: Boolean = false) : Attest()

        /** the user turned the proof off here; [flowsRefused]: the node says it refuses what is not proven */
        data class Off(override val flowsRefused: Boolean = false) : Attest()
    }

    fun attest(node: RayNode, now: Long): Attest? {
        val attest = node.attest ?: return null
        if (node.attestOff) return Attest.Off(attest.unattestedDeny)
        val keys = node.attestKeys
        val flowsRefused = keys != null && fresh(now, keys.refusalFetchAt, 3600)
        return when {
            keys?.pendingFresh(now) == true -> Attest.Registering(flowsRefused)
            keys?.key != null && attest.until > now + node.clockSkew ->
                Attest.Proven(attest.level ?: "tee", attest.until - node.clockSkew, flowsRefused)
            keys?.refused != null -> Attest.Refused(keys.refused, flowsRefused)
            else -> Attest.Unproven(flowsRefused)
        }
    }

    /** The node's minimum this [version] is below, null none: the card says it and a tap leads to the update. */
    fun clientMin(node: RayNode, now: Long, version: String = RayClient.version): Fact.ClientMin? {
        val client = node.client?.takeIf { RayClient.below(it, version) } ?: return null
        val from = client.from - node.clockSkew
        return Fact.ClientMin(client.niko ?: return null, if (client.refused || from <= now) 0 else from)
    }

    /**
     * The node's note as the card shows it: plain text (no links, no markup: a TextView without autoLink) in an
     * isolate, so a right-to-left note keeps its own order and leaves the lines around it theirs. It wraps.
     */
    fun note(node: RayNode) = node.note?.let { "\u2068$it\u2069" }
}
