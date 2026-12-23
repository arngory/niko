package io.niko.ui.admin

import com.google.gson.JsonObject
import io.niko.R
import java.math.BigDecimal
import java.time.LocalDate
import java.time.ZoneId

// ---- a user's expiry (SetUserExpiry, raycontrol v0.34.0) and traffic limit (SetUserTraffic, traffic-limit-v1, v0.22.0)

/** The expiries offered, in days from now, before a date of one's own. */
internal val EXPIRY_DAYS = longArrayOf(30, 90, 365)

/** The last reset day a node takes: 29 to 31 are not in every month. */
internal const val MAX_RESET_DAY = 28

private const val GB = 9 // a gigabyte's zeros, as the new user's form counts them

private val DAY_ISO = Regex("(\\d{4})-(\\d{1,2})-(\\d{1,2})")
private val DAY_DOTS = Regex("(\\d{1,2})\\.(\\d{1,2})\\.(\\d{4})")

/** A day as typed, 2027-01-31 or 31.01.2027; null for anything else and for a day no month has. */
internal fun typedDay(text: String): LocalDate? {
    val (year, month, day) = DAY_ISO.matchEntire(text.trim())?.destructured?.toList()
        ?: DAY_DOTS.matchEntire(text.trim())?.destructured?.toList()?.reversed() ?: return null
    return runCatching { LocalDate.of(year.toInt(), month.toInt(), day.toInt()) }.getOrNull()
}

/** The last second of [day] where the admin is: access until a day has that day too. */
internal fun dayEnd(day: LocalDate, zone: ZoneId): Long = day.plusDays(1).atStartOfDay(zone).toEpochSecond() - 1

/** A user's expiry in words: none, until when, or that it has passed. */
internal fun expiryText(user: JsonObject, t: AdminTexts, date: (Long) -> String, now: Long): String {
    val at = user.l("expiresAt")
    return when {
        at == 0L -> t(R.string.raycontrol_admin_no_expiry)
        at <= now -> t(R.string.ad_user_expired, date(at))
        else -> t(R.string.raycontrol_admin_expires, date(at))
    }
}

/**
 * A user's traffic in words: no limit, or what is used of it and when the count starts again, and that it is used up by
 * the node's word, not by comparing the two. A node before v0.22.0 names only the limit.
 */
internal fun trafficText(user: JsonObject, t: AdminTexts, date: (Long) -> String, size: (Long) -> String): String {
    val limit = user.l("trafficLimitBytes")
    if (limit == 0L) return t(R.string.raycontrol_admin_no_limit)
    if (user.s("trafficPeriod").isEmpty()) return t(R.string.raycontrol_admin_limit, size(limit))
    val parts = mutableListOf(t(R.string.ad_traffic_used, size(user.l("trafficUsedBytes")), size(limit)))
    val reset = user.l("trafficNextReset")
    parts += if (reset == 0L) t(R.string.ad_traffic_no_reset) else t(R.string.ad_traffic_reset, date(reset))
    if (user.b("trafficExhausted")) parts += t(R.string.ad_traffic_exhausted)
    return parts.joinToString(" · ")
}

/** A limit typed in gigabytes, 0.5 or 0,5 too, as bytes; 0: none. Null for what is no such number. */
internal fun limitBytes(text: String): Long? {
    val typed = text.trim().replace(',', '.')
    // up to a billion gigabytes, to the byte: fits an int64
    if (!Regex("\\d{1,9}(\\.\\d{0,9})?").matches(typed)) return null
    return BigDecimal(typed.removeSuffix(".")).movePointRight(GB).toLong()
}

/** A limit in bytes as the form takes it, to the byte: one that was set in other units does not change unseen. */
internal fun limitTyped(bytes: Long): String =
    if (bytes == 0L) "0" else BigDecimal(bytes).movePointLeft(GB).stripTrailingZeros().toPlainString()

/**
 * With a limit of [bytes] for [name] the node starts to count traffic, or no longer does: the first user with a limit or
 * the last one. Unless root keeps the counting on, which the API does not say, Xray restarts for it and its connections
 * drop, everyone's.
 */
internal fun countingFlips(users: List<JsonObject>, name: String, bytes: Long): Boolean {
    val limited = users.filter { it.l("trafficLimitBytes") > 0 }.map { it.s("name") }
    return if (bytes > 0) limited.isEmpty() else limited == listOf(name)
}

/** A limit of [bytes] takes the user off the node at once: they have used that much in this period already. */
internal fun limitCuts(user: JsonObject, bytes: Long) = bytes > 0 && user.l("trafficLimitBytes") > 0 && user.l("trafficUsedBytes") >= bytes
