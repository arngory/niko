package io.niko.raycontrol

import android.util.Base64
import com.google.gson.JsonArray
import com.google.gson.JsonParser
import io.niko.SagerNet
import io.niko.ktx.Logs
import libcore.Libcore
import java.security.SecureRandom
import java.util.concurrent.ConcurrentHashMap
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch

/**
 * app-attest-v1's registration and signature on the device (app-attest-client.md §3.1, §3.2, §4.2). The key is made
 * here, the wire is libcore's (raysub), the proofs are the core's: the core asks [sign] by the node's ID, so a new key
 * needs no restart.
 */
object RayAttestRegistration {

    // §3.1: a key not named by any record (a crash between its making and the answer) goes after an hour
    private const val ORPHAN_MS = 3600_000L

    private val signing = ConcurrentHashMap<String, Any>()

    private const val REFUSAL_FETCH_GAP = 3600L

    // node ID → when (unix s) a refusal of this process last went on to the lock
    private val refusalAsked = ConcurrentHashMap<String, Long>()

    // raysub.ErrAttestUnknown's words
    private const val OUTCOME_UNKNOWN = "its outcome is unknown"
    private val scope = CoroutineScope(Dispatchers.IO + SupervisorJob())

    // the exit's asks for a new registration (0x01, 0x03), by node: one an hour at most, of the 24 a day the node gives
    private val asked = ConcurrentHashMap<String, Long>()
    private const val ASKED_GAP = 3600L
    private const val RELAY_ASKED_GAP = 6 * 3600L

    // after an ask of a relay's that brought no registration (no network, the other process' own): the next one sooner
    private const val RELAY_FAILED_GAP = 600L

    // the node → when (unix s) this process last began a registration a relay asked for, and when one the node answered
    private val relayTried = ConcurrentHashMap<String, Long>()
    private val relayRegistered = ConcurrentHashMap<String, Long>()

    private fun now() = System.currentTimeMillis() / 1000

    private fun b64(bytes: ByteArray): String = Base64.encodeToString(bytes, Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP)

    private fun unb64(text: String): ByteArray = Base64.decode(text, Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP)

    private fun randomHex(): String = ByteArray(8).also { SecureRandom().nextBytes(it) }.joinToString("") { "%02x".format(it) }

    /**
     * [registerIfDue] in the background; a failure is logged, the next subscription tries again. [answered]: the node
     * answered a registration of this call, with a key taken or a refusal.
     */
    fun registerSoon(nodeId: String, force: Boolean = false, answered: () -> Unit = {}) {
        scope.launch {
            try {
                if (registerIfDue(nodeId, force)) answered()
            } catch (e: Exception) {
                Logs.w("app-attest: registration with node $nodeId: ${e.message}")
            }
        }
    }

    /** The running core's naive outbounds with attest, by tag: the node each proves to (ConfigBuildResult.attestTags). */
    @Volatile
    var outbounds: Map<String, String> = emptyMap()

    /** The relays the running core proves the phone to, by their node_id: the node the key is registered with. */
    @Volatile
    var relays: Map<String, String> = emptyMap()

    // the relays that have just not known the phone's key, and when (unix s): the core's next signature for each, which
    // comes at once, is the previous key's. A mark older than one proof is of a proof that ended before it signed
    private val previousNext = ConcurrentHashMap<String, Long>()
    private const val PREVIOUS_NEXT = 15L

    /** The node whose key proves to [nodeId], a relay's or a node's: an imported node is never taken for a relay. */
    internal fun keyNode(nodeId: String, imported: (String) -> Boolean): String =
        relays[nodeId]?.takeUnless { imported(nodeId) } ?: nodeId

    private fun keyNode(nodeId: String) = keyNode(nodeId) { RayNodes.get(it) != null }

    /**
     * The core's [libcore.NikoInterface.attestRefused] (§6): the exit refused a flow of [outbound]. Only `attest` on a
     * CONNECT asks anything of the app, a flow with a set or one without (under `unattested: deny`: the device is not
     * proven either way): the node's subscription, at most once an hour per node across the processes
     * (the mark set under the lock before the fetch), and its registration after it if `until` passed (the fetch's
     * own [registerSoon]). The others are the core's (a proof, a refusal of the flow) or the rule's (`policy`).
     */
    fun refused(outbound: String, refused: String, udp: Boolean) {
        if (udp || refused != "attest") return
        val nodeId = outbounds[outbound] ?: return
        // a lasting verdict refuses every flow of the set: one in an hour per process goes on to the lock, the rest
        // stop here (the mark under the lock is the two processes' one)
        val now = now()
        var first = false
        refusalAsked.compute(nodeId) { _, last ->
            if (last != null && fresh(now, last, REFUSAL_FETCH_GAP)) last else now.also { first = true }
        }
        if (!first) return
        // off the core's thread: the lock may be the other process'
        scope.launch {
            try {
                var due = false
                RayNodes.update(nodeId) { n ->
                    val k = n.attestKeys ?: RayAttestKeys()
                    if (n.attestUsed == null || fresh(now, k.refusalFetchAt, REFUSAL_FETCH_GAP)) n
                    else n.copy(attestKeys = k.copy(refusalFetchAt = now)).also { due = true }
                }
                if (!due) return@launch
                // an ordinary fetch: under the busy ladder, and the running core keeps its connections
                RaySubscription.refresh(nodeId, reload = RaySubscription.Reload.LATER)
            } catch (e: Exception) {
                Logs.w("app-attest: node $nodeId: the subscription after a refusal: ${e.message}")
            }
        }
    }

    /**
     * Whether a relay that does not know the phone's key takes a new registration with its node: [tried], when one was
     * last begun for a relay, [registered], when the node last answered one. Not while the key before the last one is
     * kept, an hour: the relay learns the key from its node, may know the one before it alone meanwhile, and a new
     * registration would push that one out. Later the key does not come by itself: a node forgets the kept chains of its
     * registrations while no relay's entry is on (app-attest-v1 §3.7). A relay may refuse the phone for good, so not
     * often, whichever relay it is.
     */
    internal fun relayNeedsKey(keys: RayAttestKeys?, tried: Long?, registered: Long?, now: Long): Boolean =
        keys?.keyFresh(now) != true && keys?.previousAt(now) == null &&
            (tried == null || !fresh(now, tried, RELAY_FAILED_GAP)) &&
            (registered == null || !fresh(now, registered, RELAY_ASKED_GAP))

    /** The core's [libcore.NikoInterface.attestRegister]: the exit does not know the key, or its verdict no longer fits. */
    fun exitAsks(nodeId: String) {
        val now = now()
        // the core asks for one more signature at once: with the key before this one (app-attest-v1 §3.3)
        keyNode(nodeId).takeIf { it != nodeId }?.let { exit ->
            previousNext[nodeId] = now
            if (!relayNeedsKey(RayNodes.get(exit)?.attestKeys, relayTried[exit], relayRegistered[exit], now)) return
            relayTried[exit] = now
            return registerSoon(exit, force = true) { relayRegistered[exit] = now() }
        }
        val last = asked[nodeId] ?: 0
        if (now - last < ASKED_GAP) return
        asked[nodeId] = now
        registerSoon(nodeId, force = true)
    }

    /**
     * Registers the device with [nodeId] if its subscription has `attest` and the registration is due (§3.2), or
     * [force] (the exit's 0x01 or 0x03). One at a time per node across the processes ([RayAttestKeys.pending]). Runs
     * blocking: the caller's own task, after the subscription's fetch and outside its lock. False where none was made.
     */
    fun registerIfDue(nodeId: String, force: Boolean = false): Boolean {
        val node = RayNodes.get(nodeId) ?: return false
        val attest = node.attestUsed ?: return false
        val keys = node.attestKeys
        val haveKey = keys?.key?.let { RayAttestKeystore.keyIdOf(it) } != null
        // the node's clock: until is the node's time (spa-v2 §7, clockSkew as the last fetch saw it)
        val unsure = (keys?.unsureAt ?: 0) > 0
        if (!force && haveKey && !unsure && !attest.registrationDue(now() + node.clockSkew)) return false
        // a refusal of the last day under the same settings: the exit's ask too, or a lasting reason (rkp-only on a
        // device without RKP) would spend the node's 24 a day
        if (keys?.holdsBack(now(), attest.settings) == true) return false
        // the node's 429 (§3.2): its `Retry-After`, whoever asks
        if (keys?.busy(now()) == true) return false
        val alias = RayAttestKeys.aliasOf(nodeId, randomHex())
        // the alias before the key, under the lock of both processes: the other one starts none meanwhile
        var claimed = false
        RayNodes.update(nodeId) { n ->
            val k = n.attestKeys ?: RayAttestKeys()
            // again under the lock: the other process may have registered since the check above, and a fetch of its
            // answered before that may have brought the old `until` back
            // and its 429 or the node's refusal since, kept before it gave its pending up (the settings the record
            // holds now: the other's fetch may have changed them)
            // the user turned it off since, too
            if (n.attestOff || k.pendingFresh(now()) || k.busy(now()) || n.attest?.let { k.holdsBack(now(), it.settings) } == true ||
                !force && k.keyFresh(now())) n
            else n.copy(attestKeys = k.copy(pending = alias, pendingAt = now())).also { claimed = true }
        }
        if (!claimed) return false
        try {
            // §3.2: once more, with a new challenge and a new key, after the node lost its challenges (a restart) or
            // the answer broke off (the node may have taken the key: the next one replaces it)
            val first = try {
                register(nodeId, alias, alias)
            } catch (e: Exception) {
                if (e.message?.contains(OUTCOME_UNKNOWN) != true) throw e
                // the node may hold a key the record does not name: marked at once, whatever the retry comes to (a
                // 429, a lost network); only an ok clears it, until then each fetch registers
                RayNodes.update(nodeId) { n -> n.copy(attestKeys = (n.attestKeys ?: RayAttestKeys()).copy(unsureAt = now())) }
                Logs.w("app-attest: node $nodeId: ${e.message}; once more")
                "challenge"
            }
            if (first == "challenge") register(nodeId, alias, RayAttestKeys.aliasOf(nodeId, randomHex()))
            return true
        } catch (e: Exception) {
            // a 429 of the challenge or the registration: kept, so the fetches and the exit's asks wait it out
            RaySubscription.busyWait(e)?.let { wait ->
                RayNodes.update(nodeId) { n ->
                    val k = n.attestKeys ?: RayAttestKeys()
                    n.copy(attestKeys = k.copy(busyUntil = now() + wait.coerceIn(1, RayAttest.DAY)))
                }
            }
            throw e
        } finally {
            // the task's own pending goes, whatever came; another's stays
            RayNodes.update(nodeId) { n ->
                val k = n.attestKeys ?: return@update n
                if (k.pending != alias) n else n.copy(attestKeys = k.copy(pending = null, pendingAt = 0).takeUnless { it.isEmpty })
            }
        }
    }

    /**
     * One registration with key [alias], under the task's pending [claim]. Returns the node's reason of a refusal, null
     * on ok. The new key goes unless the record took it.
     */
    private fun register(nodeId: String, claim: String, alias: String): String? {
        var recorded = false
        try {
            // turned off (setOff), or off and on, since the claim: this task ends, here before it spends a challenge
            val node = RayNodes.get(nodeId)?.takeIf { it.attestClaimed(claim) } ?: return null
            val request = RaySubscription.requestOf(node) ?: return null
            val (challengeText, _) = RaySubscription.directOrViaRelay(node, request, "attest challenge", RaySubscription::answered) {
                Libcore.raycontrolAttestChallenge(it.toString())
            }
            val c = unb64(JsonParser.parseString(challengeText).asJsonObject.get("c").asString)
            if (RayNodes.get(nodeId)?.attestClaimed(claim) != true) return null
            val chain = RayAttestKeystore.create(alias, c)
            // the chain does not leave the phone, and the key goes below
            if (RayNodes.get(nodeId)?.attestClaimed(claim) != true) return null
            val chainJson = JsonArray().apply { chain.forEach { add(it) } }.toString()
            // a broken-off answer is final (raysub.ErrAttestUnknown): its challenge is used, a relay would get "challenge"
            val final = { e: Throwable -> RaySubscription.answered(e) || e.message?.contains(OUTCOME_UNKNOWN) == true }
            val (verdictText, _) = RaySubscription.directOrViaRelay(node, request, "attest registration", final) {
                Libcore.raycontrolAttestRegister(it.toString(), chainJson)
            }
            val verdict = JsonParser.parseString(verdictText).asJsonObject
            when (verdict.get("verdict")?.asString) {
                "ok" -> {
                    val key = verdict.get("key")?.asString
                    if (key == null || key != RayAttestKeystore.keyIdText(alias)) {
                        throw Exception("app-attest: the node's key is not the new key's")
                    }
                    val until = verdict.get("until").asLong
                    val level = verdict.get("level")?.asString
                    val rkp = verdict.get("rkp")?.asBoolean
                    RayNodes.update(nodeId) { n ->
                        val k = n.attestKeys ?: RayAttestKeys()
                        // another task's pending (this one's went stale): its key and record stay
                        if (k.pending != claim) return@update n
                        recorded = true
                        n.copy(
                            // the node's word until the next subscription, which says the same
                            attest = n.attest?.copy(until = until, level = level, rkp = rkp),
                            // the old key stays an hour: a relay may know it alone, and the other process' core may be signing with it (§3.1)
                            attestKeys = k.copy(key = alias, pending = null, pendingAt = 0, previous = k.key, previousAt = now(), refused = null, refusedAt = 0, refusedUnder = null, unsureAt = 0, keyAt = now()),
                        )
                    }
                    if (recorded) Logs.i("app-attest: registered with node $nodeId (${level ?: "?"}${if (rkp == true) ", RKP" else ""})")
                    return null
                }
                "refused" -> {
                    val reason = verdict.get("reason")?.asString ?: "?"
                    Logs.w("app-attest: node $nodeId refused the registration: $reason")
                    RayNodes.update(nodeId) { n ->
                        n.copy(attestKeys = (n.attestKeys ?: RayAttestKeys()).copy(refused = reason, refusedAt = now(), refusedUnder = n.attest?.settings))
                    }
                    return reason
                }
                else -> throw Exception("app-attest: an unknown verdict")
            }
        } finally {
            if (!recorded) RayAttestKeystore.delete(alias)
        }
    }

    /**
     * The user's choice for [nodeId] (app-attest-client.md §8): [off], the phone's keys of the node go and none is made,
     * sent or signed with; a registration under way in either process finds its claim gone and drops its key. On again,
     * the phone registers anew before this returns, a failure left to the next subscription. The running core takes the
     * config without `attest` at once, with it after that registration: its restart does not cut the registration off.
     */
    fun setOff(nodeId: String, off: Boolean) {
        var changed = false
        RayNodesLock.withLock {
            var gone = emptyList<String>()
            RayNodes.update(nodeId) { n ->
                if (n.attestOff == off) return@update n
                changed = true
                if (!off) return@update n.copy(attestOff = false)
                gone = n.attestKeys?.let { listOfNotNull(it.key, it.pending, it.previous) }.orEmpty()
                n.copy(attestOff = true, attestKeys = n.attestKeys?.withoutKeys())
            }
            gone.forEach(RayAttestKeystore::delete)
        }
        if (!changed) return
        asked.remove(nodeId)
        relayTried.remove(nodeId)
        relayRegistered.remove(nodeId)
        if (!off) try {
            registerIfDue(nodeId)
        } catch (e: Exception) {
            Logs.w("app-attest: registration with node $nodeId: ${e.message}")
        }
        // switched again meanwhile: that call restarts the core
        if (RayNodes.get(nodeId)?.attestOff != off) return
        SagerNet.reloadService(force = true)
    }

    /**
     * The core's [libcore.NikoInterface.attestSign]: [messageB64] signed with node [nodeId]'s key, "<key_id>.<sig>" in
     * base64url, "" when there is none. The name is read from the record at each signature; one that fails because the
     * key changed meanwhile (the other process registered) is signed again with the new name, once (§4.2).
     */
    fun sign(nodeId: String, messageB64: String): String {
        val exit = keyNode(nodeId)
        val previous = previousNext.remove(nodeId)?.let { fresh(now(), it, PREVIOUS_NEXT) } == true
        if (previous && exit != nodeId) signPrevious(exit, messageB64)?.let { return it }
        return signAs(exit, messageB64)
    }

    /** [messageB64] signed with the key before the last registration, null where it is gone. */
    private fun signPrevious(nodeId: String, messageB64: String): String? = synchronized(signing.computeIfAbsent(nodeId) { Any() }) {
        runCatching {
            val previous = RayNodes.get(nodeId)?.attestKeys?.previousAt(now()) ?: return null
            RayAttestKeystore.sign(previous, unb64(messageB64))?.let { b64(it.first) + "." + b64(it.second) }
        }.onFailure { Logs.w("app-attest: sign for node $nodeId with the previous key: ${it.message}") }.getOrNull()
    }

    private fun signAs(nodeId: String, messageB64: String): String = synchronized(signing.computeIfAbsent(nodeId) { Any() }) {
        try {
            val message = unb64(messageB64)
            val first = RayNodes.get(nodeId)?.attestKeys?.key ?: return ""
            val signed = runCatching { RayAttestKeystore.sign(first, message) }.getOrNull()
                ?: RayNodes.get(nodeId)?.attestKeys?.key?.takeIf { it != first }?.let { RayAttestKeystore.sign(it, message) }
                ?: return "".also {
                    // no key under a name that did not change: the registration is over (a new lock screen, a reset)
                    Logs.w("app-attest: no key for node $nodeId, the next subscription registers again")
                    RayNodes.update(nodeId) { n -> n.copy(attest = n.attest?.copy(until = 0)) }
                }
            b64(signed.first) + "." + b64(signed.second)
        } catch (e: Exception) {
            Logs.w("app-attest: sign for node $nodeId: ${e.message}")
            ""
        }
    }

    /**
     * The cleanup at the process' start (§3.1), under the lock of both processes: a key no record names (nor its
     * pending, nor its previous under an hour) and over an hour old goes; a previous key over an hour goes with its
     * name.
     */
    fun cleanup() {
        runCatching {
            RayNodesLock.withLock {
                val now = now()
                val nodes = RayNodes.list()
                for (node in nodes) {
                    val keys = node.attestKeys ?: continue
                    if (keys.previous != null && now - keys.previousAt >= RayAttestKeys.PREVIOUS) {
                        RayAttestKeystore.delete(keys.previous)
                        RayNodes.update(node.spa.nodeId) { n ->
                            n.copy(attestKeys = n.attestKeys?.copy(previous = null, previousAt = 0)?.takeUnless { it.isEmpty })
                        }
                    }
                }
                val kept = RayNodes.list().flatMap { it.attestKeys?.kept(now).orEmpty() }.toSet()
                val nowMs = System.currentTimeMillis()
                for ((alias, made) in RayAttestKeystore.aliases()) {
                    if (alias !in kept && nowMs - made >= ORPHAN_MS) RayAttestKeystore.delete(alias)
                }
            }
        }.onFailure { Logs.w("app-attest: cleanup: ${it.message}") }
    }
}
