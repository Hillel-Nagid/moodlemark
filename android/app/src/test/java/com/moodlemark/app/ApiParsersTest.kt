package com.moodlemark.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Instant
import java.time.ZoneOffset

class ApiParsersTest {

    @Test
    fun parsesAuthSessionFromV2RegisterAndLogin() {
        val json = """
            {
              "token": "tok_abc123",
              "expires_in": 2592000,
              "user": { "id": 7, "email": "student@uni.edu" }
            }
        """.trimIndent()
        val session = ApiParsers.parseAuthSession(json)
        assertEquals("tok_abc123", session.token)
        assertEquals(2592000L, session.expiresIn)
        assertEquals(7L, session.userId)
        assertEquals("student@uni.edu", session.email)
    }

    @Test
    fun parsesMoodlesListEnvelope() {
        val json = """
            {
              "moodles": [
                {
                  "id": 12,
                  "url": "https://moodle.cs.huji.ac.il",
                  "name": "CS Moodle",
                  "moodle_email": "",
                  "auth_mode": "browser",
                  "has_saved_session": true,
                  "session_state": "ready",
                  "warmed_at": "2026-12-28T09:58:00Z",
                  "last_error": "",
                  "last_error_code": ""
                },
                {
                  "id": 13,
                  "url": "https://moodle.example.edu",
                  "name": "",
                  "moodle_email": "bob@example.edu",
                  "auth_mode": "password",
                  "has_saved_session": false,
                  "session_state": "none",
                  "warmed_at": "",
                  "last_error": "Invalid password",
                  "last_error_code": "bad_credentials"
                }
              ]
            }
        """.trimIndent()
        val list = ApiParsers.parseMoodlesResponse(json)
        assertEquals(2, list.size)
        assertEquals("CS Moodle", list[0].displayName)
        assertTrue(list[0].isReady)
        assertTrue(list[0].isBrowserAuth)
        assertTrue(list[0].hasSavedSession)
        assertFalse(list[0].hasError)

        assertEquals("moodle.example.edu", list[1].displayName)
        assertFalse(list[1].isReady)
        assertFalse(list[1].isBrowserAuth)
        assertTrue(list[1].hasError)
        assertEquals("bad_credentials", list[1].lastErrorCode)
    }

    @Test
    fun parsesWarmResponse() {
        val json = """
            {
              "warmed": [
                {
                  "id": 12,
                  "url": "https://moodle.cs.huji.ac.il",
                  "name": "CS Moodle",
                  "session_state": "ready",
                  "warmed_at": "2026-12-28T10:00:00Z",
                  "reused": true,
                  "duration_ms": 14,
                  "error": "",
                  "code": ""
                }
              ]
            }
        """.trimIndent()
        val items = ApiParsers.parseWarmResponse(json)
        assertEquals(1, items.size)
        assertEquals(12L, items[0].id)
        assertTrue(items[0].reused)
        assertEquals("ready", items[0].sessionState)
    }

    @Test
    fun parsesMarkStepAndResultAndHistory() {
        val step = ApiParsers.parseMarkStep("""{"step":"open","detail":"Opening attendance link"}""")
        assertEquals("open", step.step)
        assertEquals("Opening attendance link", step.detail)

        val historyJson = """
            {
              "marks": [
                {
                  "id": 99,
                  "moodle_id": 12,
                  "moodle_name": "CS Moodle",
                  "link": "https://moodle.cs.huji.ac.il/mod/attendance/attendance.php?qrpass=1",
                  "status": "confirmed",
                  "code": "confirmed",
                  "method": "auto",
                  "detail": "Attendance recorded.",
                  "duration_ms": 380,
                  "created_at": "2026-12-28T10:02:00Z"
                }
              ]
            }
        """.trimIndent()
        val history = ApiParsers.parseHistoryResponse(historyJson)
        assertEquals(1, history.size)
        assertEquals(99L, history[0].id)
        assertEquals("confirmed", history[0].code)
        assertEquals(380L, history[0].durationMs)
    }

    @Test
    fun parsesBothFlatAndNestedErrorShapes() {
        val (msg1, code1) = ApiParsers.parseError(
            """{"error":"Invalid Moodle password","code":"bad_credentials"}""",
            "fallback",
        )
        assertEquals("Invalid Moodle password", msg1)
        assertEquals("bad_credentials", code1)

        val (msg2, code2) = ApiParsers.parseError(
            """{"error":{"message":"Unauthorized","code":"unauthorized"}}""",
            "fallback",
        )
        assertEquals("Unauthorized", msg2)
        assertEquals("unauthorized", code2)
    }

    @Test
    fun formatsRelativeTimestampsAndDurations() {
        val now = Instant.parse("2026-12-28T10:10:00Z")
        val utc = ZoneOffset.UTC
        assertEquals("Just now", TimeFormat.formatRelative("2026-12-28T10:09:30Z", now, utc))
        assertEquals("8m ago", TimeFormat.formatRelative("2026-12-28T10:02:00Z", now, utc))
        assertEquals("08:15", TimeFormat.formatRelative("2026-12-28T08:15:00Z", now, utc))
        assertEquals("Yesterday", TimeFormat.formatRelative("2026-12-27T14:00:00Z", now, utc))
        assertEquals("Dec 20, 09:30", TimeFormat.formatRelative("2026-12-20T09:30:00Z", now, utc))

        assertEquals("< 0.1s", TimeFormat.formatDuration(45))
        assertEquals("0.4s", TimeFormat.formatDuration(420))
        assertEquals("1.3s", TimeFormat.formatDuration(1280))
    }
}
