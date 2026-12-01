package io.niko.raycontrol

import com.google.gson.JsonParser
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.random.Random

/** speed-v1 on the client: the subscription's `speed`, Brutal within its ceilings and the network's class, naive's windows. */
class RaySpeedTest {

    private fun json(s: String) = JsonParser.parseString(s).asJsonObject

    @Test
    fun parse() {
        val speed = RaySpeed.fromJson(json(
            """{"v":1,"link_mbps":1000,"probe":true,"later":{"x":1},
               "hy2":[{"svc":5,"client_down_max":300,"client_up_max":50},{"svc":5,"client_down_max":1},
                      {"svc":7,"client_down_max":0},{"svc":8,"client_up_max":"200"},{"client_down_max":10},3]}"""
        ))!!
        assertEquals(1000L, speed.linkMbps)
        assertTrue(speed.probe)
        // the first of a service named twice; 0 is no ceiling, as an absent field; no svc, no element
        assertEquals(
            listOf(RaySpeedCeiling(5, 300, 50), RaySpeedCeiling(7, null, null), RaySpeedCeiling(8, null, 200)),
            speed.hy2,
        )
        assertEquals(speed, RaySpeed.fromJson(speed.toJson()))
        // another version is unknown to this client; the bare `{"v":1}` of a user without Hysteria2
        assertNull(RaySpeed.fromJson(json("""{"v":2,"hy2":[{"svc":5,"client_down_max":300}]}""")))
        assertNull(RaySpeed.fromJson(null))
        assertEquals(RaySpeed(null, false, emptyList()), RaySpeed.fromJson(json("""{"v":1}""")))
        assertEquals("""{"v":1}""", RaySpeed(null, false, emptyList()).toJson().toString())
    }

    @Test
    fun ceilingOfService() {
        val speed = RaySpeed(null, true, listOf(RaySpeedCeiling(5, 300, null), RaySpeedCeiling(7, 100, 40)))
        assertEquals(RaySpeedCeiling(5, 300, null), speed.ceiling(5))
        // a service without an element: not known
        assertNull(speed.ceiling(6))
        // a profile that is not a row: the lowest of each direction
        assertEquals(RaySpeedCeiling(0, 100, 40), speed.ceiling(null))
        assertNull(RaySpeed(null, true, emptyList()).ceiling(null))
    }

    @Test
    fun nodeKeepsSpeed() {
        val node = RayNode(
            host = "203.0.113.7",
            spa = RaySpaParams(
                nodeId = "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf", epochLenS = 600, slotLenS = 30,
                portKey = "11".repeat(32), portBase = 30000, portRange = 2000, lenMin = 96, lenMax = 160,
            ),
            deviceId = "d", deviceKeyWrapped = "w", services = emptyList(),
            speed = RaySpeed(1000, true, listOf(RaySpeedCeiling(5, 300, 50))),
        )
        assertEquals(node.speed, RayNode.fromJson(node.toJson()).speed)
        assertNull(RayNode.fromJson(node.copy(speed = null).toJson()).speed)
    }

    @Test
    fun brutalWithinCeilings() {
        val rates = BrutalRates(100, 400_000, 80_000)
        val speed = RaySpeed(null, true, listOf(RaySpeedCeiling(5, 300, 50), RaySpeedCeiling(6, null, 200), RaySpeedCeiling(7, 1, null)))
        assertEquals(BrutalRates(100, 300_000, 50_000), RayBrutal.capped(rates, speed, 5))
        // a direction without a ceiling keeps the measurement
        assertEquals(BrutalRates(100, 400_000, 80_000), RayBrutal.capped(rates, speed, 6))
        assertEquals(BrutalRates(100, 1000, 80_000), RayBrutal.capped(rates, speed, 7))
        // no element for the service, no speed at all: the measurement alone
        assertEquals(rates, RayBrutal.capped(rates, speed, 9))
        assertEquals(rates, RayBrutal.capped(rates, null, 5))
        // not a row: the lowest ceilings
        assertEquals(BrutalRates(100, 1000, 50_000), RayBrutal.capped(rates, speed, null))
        // BBR stays BBR; a lowered count stays
        assertEquals(BrutalRates(100, 0, 0, lowered = 1), RayBrutal.capped(BrutalRates(100, 0, 0, lowered = 1), speed, 5))
        // the core is told whole Mbit/s, never rounded up past the ceiling
        assertEquals(300, RayBrutal.mbps(RayBrutal.capped(BrutalRates(100, 300_999, 0), speed, 5).downKbps))
    }

    /** Brutal never declares more than the measurement's share or the node's ceiling, whatever the numbers. */
    @Test
    fun brutalNeverOverEither() {
        val random = Random(7)
        repeat(2000) {
            val mobile = random.nextBoolean()
            val channel = RayBrutal.Channel(random.nextLong(0, 2_000_000), random.nextLong(0, 2_000_000), random.nextDouble(0.0, 30.0), 50.0)
            val share = if (mobile) 0.7 else 0.85
            val measured = RayBrutal.rates(100, channel, echoOk = true, mobile = mobile)
            val down = random.nextLong(1, 2000).takeIf { random.nextBoolean() }
            val up = random.nextLong(1, 2000).takeIf { random.nextBoolean() }
            val speed = RaySpeed(null, true, listOf(RaySpeedCeiling(5, down, up)))
            val r = RayBrutal.capped(measured, speed, 5)
            if (r.downKbps > 0) {
                assertTrue(RayBrutal.mbps(r.downKbps) * 1000.0 <= channel.downKbps * share)
                down?.let { assertTrue(RayBrutal.mbps(r.downKbps) <= it) }
            }
            if (r.upKbps > 0) {
                assertTrue(RayBrutal.mbps(r.upKbps) * 1000.0 <= channel.upKbps!! * share)
                up?.let { assertTrue(RayBrutal.mbps(r.upKbps) <= it) }
            }
            if ((channel.lossPct ?: 100.0) > 20) assertFalse(r.any)
        }
    }

    /** A running core over what the network wants restarts at once; under it, only past the 20 % (P3). */
    @Test
    fun restartOverCeiling() {
        val running = BrutalRates(1, 100_000, 100_000)
        // the node's up ceiling 100 → 85: within 20 %, but over it
        assertTrue(RayBrutal.restartFor(running, BrutalRates(1, 100_000, 85_000)))
        assertTrue(RayBrutal.restartFor(running, BrutalRates(1, 100_000, 0)))
        assertTrue(RayBrutal.restartFor(running, null))
        // a rate that grew within 20 % keeps the core; past it restarts
        assertFalse(RayBrutal.restartFor(running, BrutalRates(2, 115_000, 100_000)))
        assertTrue(RayBrutal.restartFor(running, BrutalRates(2, 130_000, 100_000)))
        assertFalse(RayBrutal.restartFor(null, null))
        assertTrue(RayBrutal.restartFor(null, running))
    }

    @Test
    fun brutalShareByClass() {
        val channel = RayBrutal.Channel(100_000, 20_000, 1.0, 40.0)
        assertEquals(BrutalRates(1, 85_000, 17_000, mobileClass = false), RayBrutal.rates(1, channel, echoOk = true, mobile = false))
        assertEquals(BrutalRates(1, 70_000, 14_000, mobileClass = true), RayBrutal.rates(1, channel, echoOk = true, mobile = true))
        // the class goes with the record: one taken for another class (or before speed-v1) does not count
        val r = RayBrutal.rates(1, channel, echoOk = true, mobile = true)
        assertEquals(r, BrutalRates.fromJson(r.toJson()))
        assertNull(BrutalRates.fromJson(BrutalRates(1, 85_000, 17_000).toJson()).mobileClass)
        // the echo lost over 20 %, did not pass, or none: BBR
        assertFalse(RayBrutal.rates(1, channel.copy(lossPct = 21.0), echoOk = true, mobile = false).any)
        assertFalse(RayBrutal.rates(1, channel, echoOk = false, mobile = false).any)
        assertFalse(RayBrutal.rates(1, channel.copy(lossPct = null), echoOk = true, mobile = false).any)
        // up not measured: BBR that way
        assertEquals(BrutalRates(1, 85_000, 0, mobileClass = false), RayBrutal.rates(1, channel.copy(upKbps = null), echoOk = true, mobile = false))
    }

    /** libcore's RaycontrolProbe answer as it comes: the echo's RTT, else the node's TCP RTT of the download (down.server). */
    @Test
    fun measurementOfProbe() {
        val withEcho = json(
            """{"down":{"ok":true,"kbps":200000,"server":{"bytes":134217728,"ms":5300,"rtt_us":42000,"retrans":3}},
               "up":{"ok":true,"kbps":50000},
               "echo":{"ok":true,"size":1200,"sent":50,"received":50,"lost":0,"rtt_avg_ms":38.5}}"""
        )
        val m = RayBrutal.measurement(withEcho, 7, mobile = false) as RayBrutal.Measurement.Done
        assertEquals(RayBrutal.Channel(200_000, 50_000, 0.0, 38.5), m.channel)
        assertEquals(BrutalRates(7, 170_000, 42_500, mobileClass = false), m.rates)
        // no echo (a node without UDP): BBR, and the window from the node's TCP RTT
        val noEcho = json("""{"down":{"ok":true,"kbps":200000,"server":{"rtt_us":42000}},"up":{"ok":false,"error":"x"}}""")
        val n = RayBrutal.measurement(noEcho, 7, mobile = true) as RayBrutal.Measurement.Done
        assertEquals(RayBrutal.Channel(200_000, null, null, 42.0), n.channel)
        assertFalse(n.rates.any)
        // a refused step: later, with the node's status and Retry-After
        val busy = RayBrutal.measurement(json("""{"down":{"ok":false,"status":429,"retry_after":30}}"""), 7, mobile = false)
        assertTrue(busy is RayBrutal.Measurement.Later && busy.status == 429 && busy.retryAfter == 30L)
    }

    @Test
    fun networkClass() {
        assertTrue(ChannelNetwork("k", mobile = true, kind = "cellular", metered = true).mobileClass)
        // a phone's hotspot, a modem over USB: Wi-Fi or Ethernet, metered
        assertTrue(ChannelNetwork("k", mobile = false, kind = "wifi", metered = true).mobileClass)
        assertTrue(ChannelNetwork("k", mobile = false, kind = "ethernet", metered = true).mobileClass)
        assertFalse(ChannelNetwork("k", mobile = false, kind = "wifi", metered = false).mobileClass)
        // the probes' sizes and the key keep to the transport
        assertFalse(ChannelNetwork("k", mobile = false, kind = "wifi", metered = true).mobile)
    }

    @Test
    fun naiveWindows() {
        val mib = 1L shl 20
        assertEquals(16 * mib, RayNaiveWindow.default(mobile = false))
        assertEquals(8 * mib, RayNaiveWindow.default(mobile = true))
        // 100 Mbit/s × 50 ms × 2 = 1.25 MB: the least, 8 MiB
        assertEquals(8 * mib, RayNaiveWindow.of(100_000, 50.0, mobile = false))
        // 1 Gbit/s × 100 ms × 2 = 25 MB; 16 MiB at most on a mobile network
        assertEquals(25_000_000L, RayNaiveWindow.of(1_000_000, 100.0, mobile = false))
        assertEquals(16 * mib, RayNaiveWindow.of(1_000_000, 100.0, mobile = true))
        assertEquals(64 * mib, RayNaiveWindow.of(1_000_000, 400.0, mobile = false))
        assertEquals(mapOf("stream_receive_window" to 16 * mib), RayNaiveWindow.options(16 * mib, quic = false))
        assertEquals(
            mapOf("stream_receive_window" to 8 * mib, "quic_session_receive_window" to 16 * mib),
            RayNaiveWindow.options(16 * mib, quic = true),
        )
    }

    @Test
    fun svcOfKey() {
        assertEquals(5, RayBrutal.svcOf("5"))
        assertEquals(5, RayBrutal.svcOf("5#2"))
        assertEquals(5, RayBrutal.svcOf("5#via-r1"))
        assertNull(RayBrutal.svcOf("stale:5"))
        assertNull(RayBrutal.svcOf(null))
    }
}
