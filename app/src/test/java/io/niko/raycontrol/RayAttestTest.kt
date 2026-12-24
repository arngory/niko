package io.niko.raycontrol

import com.google.gson.JsonParser
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** app-attest-v1 on the client: the subscription's `attest` and the device's own keys in the node record. */
class RayAttestTest {

    private fun json(s: String) = JsonParser.parseString(s).asJsonObject

    @Test
    fun parse() {
        val attest = RayAttest.fromJson(json(
            """{"v":1,"mode":"consider","rkp_only":false,"unattested":"allow","until":1767312000,"level":"tee","rkp":true,"later":1}"""
        ))!!
        assertEquals(RayAttest("consider", false, false, 1767312000, "tee", true), attest)
        assertEquals(attest, RayAttest.fromJson(attest.toJson()))
        // strict, deny, no registration: no verdict either
        val strict = RayAttest.fromJson(json("""{"v":1,"mode":"strict","rkp_only":true,"unattested":"deny","until":0,"level":"tee"}"""))!!
        assertEquals(RayAttest("strict", true, true, 0, null, null), strict)
        // an unattested this client does not know is deny; a mode it does not know, another version: off
        assertTrue(RayAttest.fromJson(json("""{"v":1,"mode":"consider","unattested":"later","until":0}"""))!!.unattestedDeny)
        assertFalse(RayAttest.fromJson(json("""{"v":1,"mode":"consider","until":0}"""))!!.unattestedDeny)
        assertNull(RayAttest.fromJson(json("""{"v":1,"mode":"off","until":0}""")))
        assertNull(RayAttest.fromJson(json("""{"v":2,"mode":"strict","until":0}""")))
        assertNull(RayAttest.fromJson(json("""{"mode":"strict"}""")))
        assertNull(RayAttest.fromJson(null))
        // a level not known is no level
        assertNull(RayAttest.fromJson(json("""{"v":1,"mode":"strict","until":5,"level":"software"}"""))!!.level)
    }

    @Test
    fun registrationDue() {
        val now = 1_000_000L
        fun until(u: Long) = RayAttest("consider", false, false, u, null, null)
        assertTrue(until(0).registrationDue(now))
        assertTrue(until(now - 1).registrationDue(now))
        assertTrue(until(now + RayAttest.DAY).registrationDue(now))
        assertFalse(until(now + RayAttest.DAY + 1).registrationDue(now))
    }

    @Test
    fun keys() {
        val node = "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf"
        val key = RayAttestKeys.aliasOf(node, "0011223344556677")
        assertEquals("niko-attest-v1/a0a1a2a3a4a5a6a7a8a9aaabacadaeaf/0011223344556677", key)
        assertTrue(RayAttestKeys.ofNode(key, node.uppercase()))
        assertFalse(RayAttestKeys.ofNode(key, "b0a1a2a3a4a5a6a7a8a9aaabacadaeaf"))

        val now = 5_000L
        val keys = RayAttestKeys(key = key, pending = "${key}x", pendingAt = now - 60, previous = "${key}y", previousAt = now - 60, refused = "patch", refusedAt = now - 60)
        assertTrue(keys.refusedRecently(now))
        assertFalse(keys.refusedRecently(now + RayAttest.DAY))
        // the exit's ask too is held back under the same settings, not under others
        val under = keys.copy(refusedUnder = RayAttest("strict", true, true, 0, null, null).settings)
        assertTrue(under.holdsBack(now, "strict/rkp-only"))
        assertFalse(under.holdsBack(now, "strict/any"))
        assertEquals(under, RayAttestKeys.fromJson(under.toJson()))
        // the unsure mark survives the record, and alone keeps it
        val unsure = RayAttestKeys(unsureAt = now)
        assertEquals(unsure, RayAttestKeys.fromJson(unsure.toJson()))
        // a key the node took minutes ago holds a fetch's registration back, ten minutes later not
        val taken = RayAttestKeys(key = key, keyAt = now)
        assertEquals(taken, RayAttestKeys.fromJson(taken.toJson()))
        assertTrue(taken.keyFresh(now + 60))
        assertFalse(taken.keyFresh(now + 600))
        // a relay that does not know the key learns it from its node in the first minutes; later only a new
        // registration brings it (the node forgot the chains), made once in six hours
        assertFalse(RayAttestRegistration.relayNeedsKey(taken, null, null, now + 60))
        assertTrue(RayAttestRegistration.relayNeedsKey(taken, null, null, now + 600))
        assertFalse(RayAttestRegistration.relayNeedsKey(taken, now + 600, now + 610, now + 4200))
        assertTrue(RayAttestRegistration.relayNeedsKey(taken, now + 600, now + 610, now + 610 + 6 * 3600))
        assertTrue(RayAttestRegistration.relayNeedsKey(null, null, null, now))
        // one that came to nothing (no network) is made again in ten minutes
        assertFalse(RayAttestRegistration.relayNeedsKey(taken, now + 600, null, now + 700))
        assertTrue(RayAttestRegistration.relayNeedsKey(taken, now + 600, null, now + 1200))
        // the relay may know the key before this one alone: not while that one is kept
        val replaced = taken.copy(previous = "${key}y", previousAt = now)
        assertFalse(RayAttestRegistration.relayNeedsKey(replaced, null, null, now + 600))
        assertTrue(RayAttestRegistration.relayNeedsKey(replaced, null, null, now + RayAttestKeys.PREVIOUS))
        // the mark of a refusal's fetch survives the record, and alone keeps it
        val fetched = RayAttestKeys(refusalFetchAt = now)
        assertEquals(fetched, RayAttestKeys.fromJson(fetched.toJson()))
        // the node's 429 survives the record, alone keeps it, and holds until its wait is over
        val busy = RayAttestKeys(busyUntil = now + 300)
        assertEquals(busy, RayAttestKeys.fromJson(busy.toJson()))
        assertTrue(busy.busy(now))
        assertFalse(busy.busy(now + 300))
        assertFalse(RayAttestKeys(busyUntil = now + 2 * RayAttest.DAY).busy(now))
        assertTrue(RaySubscription.busyWait(Exception("raycontrol attest: the node is busy, retry after 120 s")) == 120L)
        // a mark ahead of the clock (a clock corrected since) holds nothing back
        assertFalse(keys.copy(pendingAt = now + RayAttest.DAY).pendingFresh(now))
        assertFalse(keys.copy(refusedAt = now + 2 * RayAttest.DAY).refusedRecently(now))
        assertFalse(taken.copy(keyAt = now + 3600).keyFresh(now))
        // the clock's small step back keeps them
        assertTrue(keys.copy(pendingAt = now + 5).pendingFresh(now))
        assertTrue(taken.copy(keyAt = now + 5).keyFresh(now))
        // a lost challenge (the node restarted) holds nothing back
        assertFalse(keys.copy(refused = "challenge").refusedRecently(now))
        assertEquals(keys, RayAttestKeys.fromJson(keys.toJson()))
        assertTrue(keys.pendingFresh(now))
        assertFalse(keys.pendingFresh(now + RayAttestKeys.PENDING))
        assertEquals(setOf(key, "${key}x", "${key}y"), keys.kept(now))
        // a previous key over an hour is the cleanup's
        assertEquals(setOf(key, "${key}x"), keys.kept(now + RayAttestKeys.PREVIOUS))
        assertEquals("${key}y", keys.previousAt(now + 3000))
        assertNull(keys.previousAt(now + RayAttestKeys.PREVIOUS))
        // an alias not of the prefix is not taken; nothing left is no keys
        assertNull(RayAttestKeys.fromJson(json("""{"key":"other/alias"}""")))
        assertNull(RayAttestKeys.fromJson(null))
    }

    @Test
    fun nodeRecordKeepsBoth() {
        val attest = RayAttest("strict", false, true, 9, "strongbox", false)
        val keys = RayAttestKeys(key = RayAttestKeys.aliasOf("a0a1a2a3a4a5a6a7a8a9aaabacadaeaf", "00"))
        val o = json("""{"attest":${attest.toJson()},"attest_keys":${keys.toJson()}}""")
        assertEquals(attest, RayAttest.fromJson(o.getAsJsonObject("attest")))
        assertEquals(keys, RayAttestKeys.fromJson(o.getAsJsonObject("attest_keys")))
    }

    /** Turned off by the user: kept in the record, a record without the field is on; no key stays, the node's 429 does. */
    @Test
    fun turnedOff() {
        val spa = RaySpaParams(
            nodeId = "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf", epochLenS = 600, slotLenS = 30,
            portKey = "11".repeat(32), portBase = 30000, portRange = 2000, lenMin = 96, lenMax = 160,
        )
        val node = RayNode(host = "203.0.113.2", spa = spa, deviceId = "dev-1", deviceKeyWrapped = "w", services = emptyList())
        assertFalse(node.toJson().has("attest_off"))
        assertFalse(RayNode.fromJson(node.toJson()).attestOff)
        assertTrue(RayNode.fromJson(node.copy(attestOff = true).toJson()).attestOff)

        val alias = RayAttestKeys.aliasOf(spa.nodeId, "00")
        val keys = RayAttestKeys(
            key = alias, pending = "${alias}1", pendingAt = 5, previous = "${alias}2", previousAt = 4, unsureAt = 3, keyAt = 2,
        )
        assertNull(keys.withoutKeys())
        // a registration under way goes on only under its own claim: not once switched off, nor off and on again
        val under = node.copy(attest = RayAttest.fromJson(com.google.gson.JsonParser.parseString("""{"v": 1, "mode": "strict"}""").asJsonObject), attestKeys = keys)
        assertTrue(under.attestClaimed("${alias}1"))
        assertFalse(under.copy(attestOff = true).attestClaimed("${alias}1"))
        assertFalse(under.copy(attestKeys = keys.withoutKeys()).attestClaimed("${alias}1"))
        assertFalse(under.copy(attestKeys = keys.copy(pending = "${alias}3")).attestClaimed("${alias}1"))
        assertEquals(RayAttestKeys(refused = "boot", refusedAt = 7, refusedUnder = "strict/any", busyUntil = 9),
            keys.copy(refused = "boot", refusedAt = 7, refusedUnder = "strict/any", busyUntil = 9).withoutKeys())
    }
}
