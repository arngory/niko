package io.niko.raycontrol

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.atomic.AtomicInteger

/** The user's channel measurement runs once at a time per node (RayBrutal.adjustOnce), on past a closed dialog. */
class SingleFlightTest {

    @Test
    fun oneRunAtATime() = runBlocking {
        val flight = SingleFlight<Int>(CoroutineScope(SupervisorJob() + Dispatchers.Default))
        val runs = AtomicInteger()
        val gate = CompletableDeferred<Unit>()
        val first = flight.run("node") { gate.await(); runs.incrementAndGet() }
        assertFalse(first.joined)
        assertTrue(flight.running("node"))
        // opened again while it runs: the same run, no second one
        val second = flight.run("node") { runs.incrementAndGet() + 100 }
        assertTrue(second.joined)
        assertTrue(first.result === second.result)
        // another node runs apart
        val other = flight.run("other") { 7 }
        assertFalse(other.joined)
        assertEquals(7, other.result.await())
        gate.complete(Unit)
        assertEquals(1, withTimeout(5000) { second.result.await() })
        assertEquals(1, runs.get())
        // done: the next call measures anew
        withTimeout(5000) { while (flight.running("node")) kotlinx.coroutines.yield() }
        val third = flight.run("node") { runs.incrementAndGet() }
        assertFalse(third.joined)
        assertEquals(2, third.result.await())
    }

    /**
     * join starts nothing: none running gives null (roaming asks first then), a running one is joined; one that ended
     * meanwhile is not joined, and the next start is the caller's own decision.
     */
    @Test
    fun joinStartsNothing() = runBlocking {
        val flight = SingleFlight<Int>(CoroutineScope(SupervisorJob() + Dispatchers.Default))
        val runs = AtomicInteger()
        assertNull(flight.join("node"))
        assertFalse(flight.running("node"))
        val gate = CompletableDeferred<Unit>()
        val first = flight.run("node") { gate.await(); runs.incrementAndGet() }
        val joined = flight.join("node")!!
        assertTrue(joined.joined)
        assertTrue(joined.result === first.result)
        gate.complete(Unit)
        assertEquals(1, withTimeout(5000) { joined.result.await() })
        withTimeout(5000) { while (flight.running("node")) kotlinx.coroutines.yield() }
        assertNull(flight.join("node"))
        assertEquals(1, runs.get())
    }

    /** The measurement says which network it ran on: a dialog that joined it after a move tells it from the current one. */
    @Test
    fun adjustedKnowsItsNetwork() {
        val wifi = ChannelNetwork("wifi-key", mobile = false, kind = "wifi", metered = false)
        val cellular = ChannelNetwork("cell-key", mobile = true, kind = "cellular", metered = true)
        val adjusted = RayBrutal.Adjusted(RayBrutal.Measurement.Later(0), null, wifi)
        assertTrue(adjusted.on(wifi))
        assertTrue(adjusted.on(wifi.copy(roaming = true)))
        assertFalse(adjusted.on(cellular))
        assertFalse(adjusted.on(null))
    }

    /** A caller that stops waiting (the dialog closed) leaves the run going to its end. */
    @Test
    fun aCallerGoneLeavesTheRun() = runBlocking {
        val flight = SingleFlight<Int>(CoroutineScope(SupervisorJob() + Dispatchers.Default))
        val gate = CompletableDeferred<Unit>()
        val run = flight.run("node") { gate.await(); 5 }
        val waiter = async { run.result.await() }
        waiter.cancel()
        assertTrue(flight.running("node"))
        gate.complete(Unit)
        assertEquals(5, withTimeout(5000) { run.result.await() })
    }

    /** A run that failed is not kept: the next call starts anew. */
    @Test
    fun aFailedRunIsNotKept() = runBlocking {
        val flight = SingleFlight<Int>(CoroutineScope(SupervisorJob() + Dispatchers.Default))
        val failed = flight.run("node") { error("no answer") }
        assertTrue(runCatching { failed.result.await() }.isFailure)
        withTimeout(5000) { while (flight.running("node")) kotlinx.coroutines.yield() }
        val next = flight.run("node") { 3 }
        assertFalse(next.joined)
        assertEquals(3, next.result.await())
    }
}
