package com.moodlemark.app

import java.util.regex.Pattern

/**
 * Minimal server-sent-events parser, one line at a time. The moodlemark
 * server streams "step" and "result" events plus ": keepalive" comments
 * over a single keep-alive connection.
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
}
