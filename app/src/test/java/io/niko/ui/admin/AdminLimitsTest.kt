package io.niko.ui.admin

import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.R
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.LocalDate
import java.time.ZoneId

/** A user's expiry and traffic limit, and app attest's settings, as the node's answers have them. */
class AdminLimitsTest {

    // a string as its id and arguments, so that a test sees which one was taken and with what
    private val t = AdminTexts { id, args -> "#$id" + args.joinToString(",", "(", ")") }
    private fun s(id: Int, vararg args: Any) = t(id, *args)
    private fun json(text: String): JsonObject = JsonParser.parseString(text).asJsonObject
    private val date = { seconds: Long -> "d$seconds" }
    private val size = { bytes: Long -> "${bytes}B" }

    @Test
    fun days() {
        val day = LocalDate.of(2027, 1, 31)
        assertEquals(day, typedDay(" 2027-01-31 "))
        assertEquals(day, typedDay("31.01.2027"))
        assertEquals(LocalDate.of(2027, 2, 1), typedDay("1.2.2027"))
        for (bad in listOf("", "31.02.2027", "2027-13-01", "31.01.27", "31/01/2027", "tomorrow", "2027-01-31T10:00")) assertNull(bad, typedDay(bad))
        // that day too, where the admin is
        assertEquals(1801439999L, dayEnd(day, ZoneId.of("UTC")))
        assertEquals(1801439999L - 3 * 3600, dayEnd(day, ZoneId.of("Europe/Moscow")))
        // a day of 25 hours has all of them
        assertEquals(25 * 3600L, dayEnd(LocalDate.of(2026, 10, 25), ZoneId.of("Europe/Berlin")) - dayEnd(LocalDate.of(2026, 10, 24), ZoneId.of("Europe/Berlin")))
    }

    @Test
    fun expiry() {
        assertEquals(s(R.string.raycontrol_admin_no_expiry), expiryText(json("{}"), t, date, 50))
        assertEquals(s(R.string.raycontrol_admin_expires, "d51"), expiryText(json("""{"expiresAt": "51"}"""), t, date, 50))
        assertEquals(s(R.string.ad_user_expired, "d50"), expiryText(json("""{"expiresAt": "50"}"""), t, date, 50))
    }

    @Test
    fun limits() {
        assertEquals(50_000_000_000L, limitBytes(" 50 "))
        assertEquals(500_000_000L, limitBytes("0,5"))
        assertEquals(500_000_000L, limitBytes("0.5"))
        assertEquals(5_000_000_000L, limitBytes("5."))
        assertEquals(0L, limitBytes("0"))
        assertEquals(999_999_999_999_999_999L, limitBytes("999999999.999999999"))
        for (bad in listOf("", "-1", "x", "1e9", "1 000", ".5", "1.2.3", "9999999999", "0.0000000001")) assertNull(bad, limitBytes(bad))
        // a limit set in other units (50 GiB) goes through the form unchanged
        for (bytes in listOf(0L, 1L, 53_687_091_200L, 50_000_000_000L, 100_000_000_000L)) assertEquals(bytes, limitBytes(limitTyped(bytes)))
        assertEquals("100", limitTyped(100_000_000_000L))

        val user = json("""{"trafficLimitBytes": "100", "trafficUsedBytes": "40"}""")
        assertTrue(limitCuts(user, 40))
        assertFalse(limitCuts(user, 41))
        assertFalse(limitCuts(user, 0))
        // the first limit and the last one gone have the node restart Xray
        val alice = json("""{"name": "alice", "trafficLimitBytes": "5"}""")
        val bob = json("""{"name": "bob"}""")
        assertTrue(countingFlips(listOf(bob), "bob", 7))
        assertTrue(countingFlips(listOf(alice, bob), "alice", 0))
        assertFalse(countingFlips(listOf(alice, bob), "bob", 7))
        assertFalse(countingFlips(listOf(alice, bob), "alice", 7))
        assertFalse(countingFlips(listOf(bob), "bob", 0))
        // counted from the limit on: nothing used yet
        assertFalse(limitCuts(json("{}"), 40))
    }

    @Test
    fun traffic() {
        assertEquals(s(R.string.raycontrol_admin_no_limit), trafficText(json("{}"), t, date, size))
        // before raycontrol v0.22.0: the limit alone
        assertEquals(s(R.string.raycontrol_admin_limit, "50B"), trafficText(json("""{"trafficLimitBytes": "50"}"""), t, date, size))
        assertEquals(
            listOf(s(R.string.ad_traffic_used, "12B", "50B"), s(R.string.ad_traffic_reset, "d9")).joinToString(" · "),
            trafficText(json("""{"trafficLimitBytes": "50", "trafficUsedBytes": "12", "trafficPeriod": "monthly", "trafficNextReset": "9"}"""), t, date, size),
        )
        assertEquals(
            listOf(s(R.string.ad_traffic_used, "60B", "50B"), s(R.string.ad_traffic_no_reset), s(R.string.ad_traffic_exhausted)).joinToString(" · "),
            trafficText(json("""{"trafficLimitBytes": "50", "trafficUsedBytes": "60", "trafficPeriod": "none", "trafficExhausted": true}"""), t, date, size),
        )
    }

    @Test
    fun attestAnswer() {
        val data = attestData(
            json(
                """{"mode": "consider", "unattestedDeny": true, "patchAge": 12, "allow": ["ads", "ru.cdn"], "exempt": ["alice"],
                "bootKeys": [{"sha256": "ab", "name": "Pixel\n8"}], "haveList": true, "listFetched": "7", "error": "no\nroute",
                "devices": [{"level": "strongbox", "rkp": true, "count": 2}, {"level": "tee", "count": 1}, {"level": "tee", "rkp": true}],
                "notEnforced": ["naive a runs\nwithout", 5]}""",
            ),
            t, date,
        )
        assertEquals("consider", data.mode)
        assertTrue(data.deny)
        assertFalse(data.rkpOnly)
        assertEquals(12, data.patchAge)
        assertEquals(listOf("ads", "ru.cdn"), data.tags)
        assertEquals(listOf("alice"), data.trusted)
        assertEquals(listOf(BootKey("ab", "Pixel 8")), data.bootKeys)
        assertEquals(listOf("\u2068naive a runs without\u2069"), data.notEnforced)
        assertEquals(
            listOf(s(R.string.ad_attest_devices, "StrongBox + RKP: 2, TEE: 1"), s(R.string.ad_attest_list, "d7"), "⚠ \u2068no route\u2069").joinToString("\n"),
            data.facts,
        )
        val empty = attestData(json("""{"mode": "off", "patchAge": 12}"""), t, date)
        assertEquals(s(R.string.ad_attest_devices_none) + "\n" + s(R.string.ad_attest_list_none), empty.facts)
        assertEquals(s(R.string.ad_off), attestMode("off", t))
        assertEquals("later", attestMode("later", t))
    }

    @Test
    fun attestQuestions() {
        val off = AttestData("off")
        assertFalse(modeCuts(off, "consider"))
        assertTrue(modeCuts(off.copy(deny = true), "consider"))
        assertTrue(modeCuts(off, "strict"))
        assertFalse(modeCuts(AttestData("strict", deny = true), "consider"))
        // off refuses nobody, whatever the switch says
        assertFalse(refusesUnproven(off.copy(deny = true)))
        assertFalse(refusesUnproven(AttestData("consider")))
        assertTrue(refusesUnproven(AttestData("consider", deny = true)))
        assertTrue(refusesUnproven(AttestData("strict")))
    }

    @Test
    fun attestTyped() {
        assertEquals("ru-inside-only", attestTag(" ru-inside-only "))
        // a set of the node's own
        assertEquals("own:office", attestTag("own:office"))
        for (bad in listOf("own:", "own:a.b", "own:Office", "other:a", "own:own:a")) assertNull(bad, attestTag(bad))
        for (bad in listOf("", "Ads", "a..b", ".a", "a b", "a".repeat(129))) assertNull(bad, attestTag(bad))
        val key = "ab".repeat(32)
        assertEquals(key, bootKey(key.uppercase().chunked(2).joinToString(":") + "\n"))
        for (bad in listOf("", key.dropLast(1), key + "a", "g" + key.drop(1))) assertNull(bad, bootKey(bad))
    }

    /** The proof in its device's row: by the name, of the device in use and not of a revoked one with that name. */
    @Test
    fun proofs() {
        val list = json(
            """{"devices": [{"id": "1", "name": "phone", "role": "user", "revokedAt": "3"}, {"id": "2", "name": "phone", "role": "user"},
            {"id": "4", "name": "pc", "role": "user"}], "invites": [{"id": "5", "name": "phone", "role": "user"}]}""",
        )
        val rows = deviceRows(list, t, date, listOf(json("""{"device": "phone", "level": "tee", "until": "9"}""")))
        assertEquals(listOf("2"), rows.filter { s(R.string.node_attest_proven, "TEE", "d9") in it.sub }.map { it.id })
        assertEquals(deviceRows(list, t, date).map { it.id }, rows.map { it.id })
    }
}
