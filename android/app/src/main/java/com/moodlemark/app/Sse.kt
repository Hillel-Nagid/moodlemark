package com.moodlemark.app

import java.net.URI
import java.util.regex.Pattern

/**
 * Minimal server-sent-events parser, one line at a time. The moodlemark
 * server streams "step", "account_result", and "result" events plus ": keepalive"
 * comments over a single keep-alive connection.
 */
class SseParser {

    data class Event(val name: String, val data: String)

    private var eventName: String? = null
    private val data = StringBuilder()

    /** Feed one line of the stream; returns a completed event or null. */
    fun feed(line: String): Event? {
        return when {
            line.isEmpty() -> flush()
            line.startsWith(":") -> null // comment / keepalive
            line.startsWith("event:") -> {
                eventName = line.substring(6).trim()
                null
            }
            line.startsWith("data:") -> {
                data.append(line.substring(5).trim())
                null
            }
            else -> null
        }
    }

    private fun flush(): Event? {
        val name = eventName
        val payload = data.toString()
        eventName = null
        data.setLength(0)
        if (name == null && payload.isEmpty()) {
            return null
        }
        return Event(name ?: "message", payload)
    }
}

object Links {
    private val URL_RE = Pattern.compile("https?://\\S+")
    private val CUSTOM_SHARE_RE = Pattern.compile("moodlemark://share/([A-Za-z0-9_-]{16,128})", Pattern.CASE_INSENSITIVE)
    private val RAW_TOKEN_RE = Pattern.compile("^[A-Za-z0-9_-]{16,128}$")
    private val TRAILING = charArrayOf('.', ',', ')', ']', '}', '>', '"', '\'')

    /** Extracts the first http(s) URL from arbitrary shared text. */
    fun firstUrl(text: String?): String? {
        if (text.isNullOrBlank()) {
            return null
        }
        val m = URL_RE.matcher(text)
        if (!m.find()) {
            return null
        }
        return m.group().trim(*TRAILING)
    }

    /**
     * Extracts a MoodleMark share invite token from a `moodlemark://share/<token>`
     * deep link or an `https://<host>/share/<token>` URL. Returns null for ordinary
     * Moodle attendance links.
     */
    fun extractShareToken(text: String?): String? {
        if (text.isNullOrBlank()) return null
        val custom = CUSTOM_SHARE_RE.matcher(text)
        if (custom.find()) {
            return custom.group(1)
        }
        val urlStr = firstUrl(text) ?: return null
        return try {
            val uri = URI(urlStr)
            val segs = (uri.path ?: "").trim('/').split('/').filter { it.isNotEmpty() }
            val shareIdx = segs.indexOfFirst { it.equals("share", ignoreCase = true) }
            if (shareIdx >= 0 && shareIdx + 1 < segs.size) {
                val cand = segs[shareIdx + 1].trim()
                if (RAW_TOKEN_RE.matcher(cand).matches()) cand else null
            } else {
                null
            }
        } catch (_: Exception) {
            null
        }
    }

    /** Accepts either a full share link or a bare invite token pasted by the user. */
    fun extractShareTokenOrRaw(text: String?): String? {
        if (text.isNullOrBlank()) return null
        extractShareToken(text)?.let { return it }
        val trimmed = text.trim()
        return if (RAW_TOKEN_RE.matcher(trimmed).matches()) trimmed else null
    }
}
