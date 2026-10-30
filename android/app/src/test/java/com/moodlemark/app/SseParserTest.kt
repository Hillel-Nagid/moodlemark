package com.moodlemark.app

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class SseParserTest {

    @Test
    fun parsesStepAndResultEvents() {
        val parser = SseParser()
        val events = mutableListOf<SseParser.Event>()

        fun feed(line: String) {
            parser.feed(line)?.let { events.add(it) }
        }

        feed("event: step")
        feed("""data: {"event":"step","phase":"session","status":"warm","message":"warm session reused"}""")
        feed("")
        feed("event: step")
        feed("""data: {"event":"step","phase":"open","status":"ok","message":"link opened (HTTP 200)"}""")
        feed("")
        feed("event: result")
        feed("""data: {"status":"confirmed","marked":true,"method":"auto","total_ms":23}""")
        feed("")

        assertEquals(3, events.size)
        assertEquals("step", events[0].name)
        assertEquals("warm", JSONObject(events[0].data).getString("status"))
        assertEquals("result", events[2].name)
        assertTrue(JSONObject(events[2].data).getBoolean("marked"))
        assertEquals("auto", JSONObject(events[2].data).getString("method"))
    }

    @Test
    fun ignoresKeepaliveComments() {
        val parser = SseParser()
        assertNull(parser.feed(": keepalive"))
        assertNull(parser.feed(""))
        assertNull(parser.feed(": keepalive"))
        assertNull(parser.feed(""))
    }

    @Test
    fun eventWithoutNameIsMessage() {
        val parser = SseParser()
        assertNull(parser.feed("""data: {"ok":true}"""))
        val ev = parser.feed("")
        assertEquals("message", ev!!.name)
        assertEquals(true, JSONObject(ev.data).getBoolean("ok"))
    }

    @Test
    fun streamEndWithoutTrailingBlankStillFlushesNothing() {
        val parser = SseParser()
        assertNull(parser.feed("event: result"))
        // stream closed mid-event: no complete event was delivered
    }
}
