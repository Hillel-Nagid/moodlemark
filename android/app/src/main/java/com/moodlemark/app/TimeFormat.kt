package com.moodlemark.app

import java.time.Duration
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale

/** Pure formatting helpers for timestamps and durations. */
object TimeFormat {

    private val TIME_FMT = DateTimeFormatter.ofPattern("HH:mm", Locale.US)
    private val DATE_TIME_FMT = DateTimeFormatter.ofPattern("MMM d, HH:mm", Locale.US)

    fun formatDuration(ms: Long): String = when {
        ms <= 0L -> ""
        ms < 100L -> "< 0.1s"
        else -> String.format(Locale.US, "%.1fs", ms / 1000.0)
    }

    fun formatRelative(
        isoTimestamp: String,
        now: Instant = Instant.now(),
        zone: ZoneId = ZoneId.systemDefault(),
    ): String {
        if (isoTimestamp.isBlank()) return ""
        val instant = try {
            Instant.parse(isoTimestamp)
        } catch (_: Exception) {
            return ""
        }
        val seconds = Duration.between(instant, now).seconds
        if (seconds < 0) {
            return TIME_FMT.format(instant.atZone(zone))
        }
        return when {
            seconds < 60 -> "Just now"
            seconds < 3600 -> "${seconds / 60}m ago"
            else -> {
                val zdt = instant.atZone(zone)
                val today = LocalDate.ofInstant(now, zone)
                when (zdt.toLocalDate()) {
                    today -> TIME_FMT.format(zdt)
                    today.minusDays(1) -> "Yesterday"
                    else -> DATE_TIME_FMT.format(zdt)
                }
            }
        }
    }
}
