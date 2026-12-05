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

    /** The node's wait, a minute at least and 6 h at most, and up to half of that again: never sooner than it says. */
    @Test
    fun aBusyNodeIsAskedAgainWhenItSays() {
        val random = Random(7)
        for ((wait, base) in listOf(1L to 60L, 7L to 60L, 30L to 60L, 60L to 60L, 90L to 90L, 3600L to 3600L, 21600L to 21600L, 86400L to 21600L, 0L to 60L)) {
            repeat(200) {
                val after = RaySubscription.busyRetry(wait, random)
                assertTrue("$wait s: in $after s", after in base..base + base / 2)
                assertTrue(after >= wait || wait > 21600)
                assertTrue(after <= RaySubscription.MAX_BUSY_RETRY)
            }
        }
        // each device at its own moment
        assertTrue((1..50).map { RaySubscription.busyRetry(7, random) }.toSet().size > 10)
    }

    /** Busy is no failure: the failures in a row and their network are neither advanced nor reset. */
    @Test
    fun busyLeavesTheFailuresInARow() {
        val now = 1_800_000_000L
        val planned = RaySubscription.planBusy(node, 7, now, Random(1))
        assertTrue(planned.refreshAt in now + 60..now + 90)
        assertEquals(planned.refreshAt, planned.busyUntil)
        assertEquals(node.copy(refreshAt = planned.refreshAt, busyUntil = planned.busyUntil), planned)
        assertEquals(3, planned.failedFetches)
        assertEquals("wifi:home", planned.failedNetwork)
        // kept across the processes: the worker and the watchdog read it from the store
        assertEquals(planned, RayNode.fromJson(JsonParser.parseString(planned.toJson().toString()).asJsonObject))
        assertFalse(node.toJson().has("busy_until"))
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
        // the clock was set back a day since: no node asks for that long
        assertEquals(0L, planned.busyLeft(now - 86400))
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
        assertEquals(R.string.raycontrol_wait_hours to 2L, RaySubscription.waitParts(7200))
        assertEquals(R.string.raycontrol_wait_hours to 9L, RaySubscription.waitParts(RaySubscription.MAX_BUSY_RETRY))
    }
}
