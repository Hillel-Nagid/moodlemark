package com.moodlemark.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class MoodleBrowserHelpersTest {

    @Test
    fun parsesCookieHeaderAndDeduplicates() {
        val cookies = MoodleBrowserHelpers.parseCookieHeader(
            "https://moodle.huji.ac.il/2026-27/my/",
            "MoodleSession=abc123; MOODLEID1_=xyz; MoodleSession=newer456",
        )
        assertEquals(2, cookies.size)
        assertEquals("https://moodle.huji.ac.il", cookies[0].origin)
        assertEquals("MoodleSession", cookies[0].name)
        assertEquals("newer456", cookies[0].value)
        assertEquals("MOODLEID1_", cookies[1].name)
        assertEquals("xyz", cookies[1].value)
    }

    @Test
    fun resolvesVersionedHujiMoodleBaseUrl() {
        assertEquals(
            "https://moodle.huji.ac.il/2026-27",
            MoodleBrowserHelpers.resolveMoodleBaseUrl(
                "https://moodle.huji.ac.il",
                "https://moodle.huji.ac.il/2026-27/my/",
            ),
        )
        assertEquals(
            "https://moodle.huji.ac.il/2026-27",
            MoodleBrowserHelpers.resolveMoodleBaseUrl(
                "https://moodle.huji.ac.il/2026-27",
                "https://moodle.huji.ac.il/2026-27/course/view.php?id=42",
            ),
        )
        assertEquals(
            "https://moodle.example.edu",
            MoodleBrowserHelpers.resolveMoodleBaseUrl(
                "https://moodle.example.edu",
                "https://idp.example.edu/simplesaml/login",
            ),
        )
    }

    @Test
    fun distinguishesLoginAndAuthenticatedUrls() {
        assertTrue(MoodleBrowserHelpers.isLoginOrSsoUrl("https://moodle.huji.ac.il/2026-27/login/index.php"))
        assertTrue(MoodleBrowserHelpers.isLoginOrSsoUrl("https://idp.cc.huji.ac.il/simplesaml/module.php/hujicc/login"))
        assertFalse(MoodleBrowserHelpers.isLoginOrSsoUrl("https://moodle.huji.ac.il/2026-27/my/"))
    }

    @Test
    fun stripsWvTokenFromWebViewUserAgent() {
        val raw = "Mozilla/5.0 (Linux; Android 14; Pixel 8 Build/UQ1A; wv) AppleWebKit/537.36 Chrome/131.0.0.0 Mobile Safari/537.36"
        val clean = MoodleBrowserHelpers.cleanWebViewUserAgent(raw)
        assertFalse(clean.contains("; wv)"))
        assertTrue(clean.contains("Pixel 8 Build/UQ1A)"))
    }
}
