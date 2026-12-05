package io.niko.raycontrol

import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.R
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import kotlin.random.Random

/**
 * A node that answers busy (429 with Retry-After, raycontrol v0.37.3) and one whose answer broke off inside the pinned
 * TLS, as the subscription's schedule and its way through the relays take them. The errors are the core's, by their
 * text (libcore raysub: BusyError, ErrBroken, ErrNoAnswer, ErrNotFound).
 */
class RaySubscriptionBusyTest {

    private fun busy(seconds: Long) = Exception("raycontrol subscription: the node is busy, retry after $seconds s")
    private val broken = Exception("raycontrol subscription: the node's answer broke off: Get \"https://203.0.113.7:8443/sub/v1\": EOF")
    private val noAnswer = Exception("raycontrol subscription: the node did not answer: dial tcp: i/o timeout")
    private val unknown = Exception("raycontrol subscription: the node does not know this device (revoked, disabled or wrong key)")

    private val spa = RaySpaParams(
        nodeId = "33".repeat(16), epochLenS = 86400, slotLenS = 600,
        portKey = "44".repeat(32), portBase = 40000, portRange = 4096, lenMin = 96, lenMax = 160,
    )
    private val relay = RayRelay("r1", "198.51.100.20", spa.copy(nodeId = "b0".repeat(16)))
    private val node = RayNode(
        "203.0.113.7", spa, "0123456789abcdef", "w", emptyList(),
        subscription = RaySubscriptionInfo(8443, "A".repeat(43), "cd".repeat(32), "B".repeat(2603)),
        refreshAt = 1_800_500_000, failedFetches = 3, failedNetwork = "wifi:home", relays = listOf(relay),
    )

    @Test
    fun theWaitIsReadFromTheCoresError() {
        assertEquals(7L, RaySubscription.busyWait(busy(7)))
        assertEquals(30L, RaySubscription.busyWait(busy(30)))
        // names-v1's warning goes before the error
        assertEquals(12L, RaySubscription.busyWait(Exception("names: no address for n.example, the node's own addresses instead; ${busy(12).message}")))
        for (other in listOf(broken, noAnswer, unknown, Exception("raycontrol subscription: HTTP 503"), Exception("raycontrol app mirror: HTTP 429"), Exception())) {
            assertNull(other.message, RaySubscription.busyWait(other))
        }
    }

    /**
     * Only the error itself is read, at the message's end: names-v1's warning before it carries a resolver's own words,
     * and those, whatever they say, make no other error busy.
     */
    @Test
    fun aWarningBeforeAnotherErrorIsNotBusy() {
        val forged = "names: n.example did not resolve (lookup n.example: ${busy(1).message}), the node's own addresses instead; "
        assertNull(RaySubscription.busyWait(Exception(forged + noAnswer.message)))
        assertNull(RaySubscription.busyWait(Exception(forged + broken.message)))
        assertNull(RaySubscription.busyWait(Exception(forged + unknown.message)))
        assertFalse(RaySubscription.answered(Exception(forged + noAnswer.message)))
        // and a busy node behind such a warning is busy for what it says itself
        assertEquals(9L, RaySubscription.busyWait(Exception(forged + busy(9).message)))
        // nothing after the seconds
        assertNull(RaySubscription.busyWait(Exception(busy(7).message + "\n")))
        assertNull(RaySubscription.busyWait(Exception(busy(7).message + "; later")))
    }

    /**
     * The node's word, 15 min of it at most (its pace tells 1…~30 s; the core passes up to a day), a minute at least,
     * and up to half of that again: never sooner than the node says within those 15 min.
     */
    @Test
    fun aBusyNodeIsAskedAgainWhenItSays() {
        val random = Random(7)
        for ((wait, base) in listOf(
            1L to 60L, 7L to 60L, 30L to 60L, 60L to 60L, 90L to 90L, 899L to 899L, 900L to 900L, 901L to 900L, 3600L to 900L,
            21600L to 900L, 86400L to 900L, 0L to 60L, -5L to 60L, Long.MAX_VALUE to 900L,
        )) {
            assertEquals(base, RaySubscription.busyBase(wait, 1))
            repeat(200) {
                val after = RaySubscription.busyRetry(wait, 1, random)
                assertTrue("$wait s: in $after s", after in base..base + base / 2)
                assertTrue(after >= wait || wait > 900)
            }
        }
        // each device at its own moment
        assertTrue((1..50).map { RaySubscription.busyRetry(7, 1, random) }.toSet().size > 10)
    }

    /**
     * A node that keeps saying busy is asked ever more rarely, whatever it says: a minute doubling for each busy
     * answer in a row to an hour, or its word where that is longer. Nothing parks the app for longer than 90 min.
     */
    @Test
    fun busyInARowBacksOff() {
        assertEquals(listOf(60L, 120L, 240L, 480L, 960L, 1920L, 3600L, 3600L, 3600L), (1..9).map { RaySubscription.busyBase(7, it) })
        assertEquals(3600L, RaySubscription.busyBase(7, 1000))
        assertEquals(3600L, RaySubscription.busyBase(7, Int.MAX_VALUE))
        assertEquals(60L, RaySubscription.busyBase(7, 0))
        // the longer of the two: the node's 10 min until the ladder passes them, its day never more than 15 min
        assertEquals(listOf(600L, 600L, 600L, 600L, 960L, 1920L, 3600L), (1..7).map { RaySubscription.busyBase(600, it) })
        assertEquals(listOf(900L, 900L, 900L, 900L, 960L, 1920L, 3600L), (1..7).map { RaySubscription.busyBase(86400, it) })
        val random = Random(3)
        for (inARow in 1..12) for (wait in listOf(1L, 30L, 900L, 86400L)) repeat(50) {
            val base = RaySubscription.busyBase(wait, inARow)
            val after = RaySubscription.busyRetry(wait, inARow, random)
            assertTrue(after in base..base + base / 2)
            assertTrue(after <= RaySubscription.MAX_BUSY_RETRY)
        }
        assertEquals(90 * 60L, RaySubscription.MAX_BUSY_RETRY)

        // the node's record counts them: each busy answer one more, the next fetch by the count
        val now = 1_800_000_000L
        var record = node
        for ((count, base) in listOf(1 to 60L, 2 to 120L, 3 to 240L, 4 to 480L)) {
            record = RaySubscription.planBusy(record, 7, now, random)
            assertEquals(count, record.busyFetches)
            assertTrue(record.refreshAt in now + base..now + base + base / 2)
            assertEquals(record.refreshAt, record.busyUntil)
        }
        // not failures, however many
        assertEquals(3, record.failedFetches)
        assertEquals("wifi:home", record.failedNetwork)
    }

    /** Busy is no failure: the failures in a row and their network are neither advanced nor reset. */
    @Test
    fun busyLeavesTheFailuresInARow() {
        val now = 1_800_000_000L
        val planned = RaySubscription.planBusy(node, 7, now, Random(1))
        assertTrue(planned.refreshAt in now + 60..now + 90)
        assertEquals(planned.refreshAt, planned.busyUntil)
        assertEquals(node.copy(refreshAt = planned.refreshAt, busyUntil = planned.busyUntil, busyFetches = 1), planned)
        assertEquals(3, planned.failedFetches)
        assertEquals("wifi:home", planned.failedNetwork)
        // kept across the processes: the worker and the watchdog read it from the store
        assertEquals(planned, RayNode.fromJson(JsonParser.parseString(planned.toJson().toString()).asJsonObject))
        assertTrue(planned.toJson().has("busy_until") && planned.toJson().get("busy_fetches").asInt == 1)
        assertFalse(node.toJson().has("busy_until") || node.toJson().has("busy_fetches"))
    }

    /**
     * The watchdog, whose fetch for a failing profile got busy: at the node's first busy answer in a row it waits for
     * the subscription (no other credential, profile or peer, no restart); from the second it recovers by itself as
     * after a fetch that failed, and after any other error at once.
     */
    @Test
    fun theWatchdogWaitsForTheFirstBusyAnswerOnly() {
        assertTrue(RayWatchdog.waitsForBusy(busy(7), 1))
        // the record is gone or was not counted: the first as far as it is known
        assertTrue(RayWatchdog.waitsForBusy(busy(7), 0))
        for (inARow in listOf(2, 3, 7, 1000)) assertFalse(RayWatchdog.waitsForBusy(busy(7), inARow))
        // the app's own busy answer of a node not asked (its wait is not over) reads the same, by the record's count
        val held = Exception("raycontrol subscription: the node is busy, retry after 41 s")
        assertTrue(RayWatchdog.waitsForBusy(held, 1))
        assertFalse(RayWatchdog.waitsForBusy(held, 2))
        for (other in listOf(broken, noAnswer, unknown)) for (inARow in 0..3) assertFalse(RayWatchdog.waitsForBusy(other, inARow))
        // the count the watchdog reads is the record's after the fetch
        val now = 1_800_000_000L
        val first = RaySubscription.planBusy(node, 7, now, Random(1))
        val second = RaySubscription.planBusy(first, 7, first.busyUntil, Random(1))
        assertTrue(RayWatchdog.waitsForBusy(busy(7), first.busyFetches))
        assertFalse(RayWatchdog.waitsForBusy(busy(7), second.busyFetches))
    }

    /** Until the planned moment the node is not asked (but by the user); a moment of another clock holds nothing. */
    @Test
    fun theWaitThatIsLeft() {
        val now = 1_800_000_000L
        val planned = RaySubscription.planBusy(node, 7, now, Random(1))
        assertEquals(planned.busyUntil - now, planned.busyLeft(now))
        assertEquals(1L, planned.busyLeft(planned.busyUntil - 1))
        assertEquals(0L, planned.busyLeft(planned.busyUntil))
        assertEquals(0L, planned.busyLeft(planned.busyUntil + 3600))
        assertEquals(0L, node.busyLeft(now))
        // the clock was set back a day since: the app waits for no node that long
        assertEquals(0L, planned.busyLeft(now - 86400))
        assertEquals(0L, node.copy(busyUntil = now + RaySubscription.MAX_BUSY_RETRY + 1).busyLeft(now))
        assertEquals(RaySubscription.MAX_BUSY_RETRY, node.copy(busyUntil = now + RaySubscription.MAX_BUSY_RETRY).busyLeft(now))
    }

    /** A broken answer is tried again as a closed port is: 15 min doubling to 6 h; another error rarely. */
    @Test
    fun aBrokenAnswerIsRetriedAsNoAnswer() {
        assertEquals((1..8).map { RaySubscription.retryAfter(noAnswer, it) }, (1..8).map { RaySubscription.retryAfter(broken, it) })
        assertEquals(900L, RaySubscription.retryAfter(broken, 1))
        assertEquals(21600L, RaySubscription.retryAfter(Exception("raycontrol subscription: HTTP 503"), 1))
    }

    /** Busy and a refusal are the node's answer; a broken one and none are not, and the relays are asked. */
    @Test
    fun whatTheNodeAnswered() {
        assertTrue(RaySubscription.answered(busy(7)))
        assertTrue(RaySubscription.answered(unknown))
        assertFalse(RaySubscription.answered(broken))
        assertFalse(RaySubscription.answered(noAnswer))
    }

    /** A busy node is not asked through its relays: they reach the same node and the same pace. */
    @Test
    fun busyIsNotAskedThroughRelays() {
        val request = JsonObject().apply { addProperty("host", node.host) }
        for (answer in listOf(busy(7), unknown)) {
            val asked = mutableListOf<String>()
            try {
                RaySubscription.directOrViaRelay(node, request, "subscription", RaySubscription::answered) {
                    asked += it.get("host").asString
                    throw answer
                }
                fail("no error")
            } catch (e: Exception) {
                assertSame(answer, e)
            }
            assertEquals(listOf(node.host), asked)
        }
        // without relays the error is the direct one's, whatever it is
        val alone = node.copy(relays = emptyList())
        try {
            RaySubscription.directOrViaRelay(alone, request, "subscription", RaySubscription::answered) { throw broken }
            fail("no error")
        } catch (e: Exception) {
            assertSame(broken, e)
        }
    }

    @Test
    fun theWaitAsALineNamesIt() {
        assertEquals(R.string.raycontrol_wait_seconds to 60L, RaySubscription.waitParts(60))
        assertEquals(R.string.raycontrol_wait_seconds to 119L, RaySubscription.waitParts(119))
        assertEquals(R.string.raycontrol_wait_minutes to 2L, RaySubscription.waitParts(120))
        assertEquals(R.string.raycontrol_wait_minutes to 60L, RaySubscription.waitParts(3590))
        assertEquals(R.string.raycontrol_wait_minutes to 90L, RaySubscription.waitParts(RaySubscription.MAX_BUSY_RETRY))
    }
}
