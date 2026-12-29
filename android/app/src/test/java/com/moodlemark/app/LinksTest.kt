package com.moodlemark.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class LinksTest {

    @Test
    fun extractsPlainUrl() {
        assertEquals(
            "https://moodle.example.com/local/quickatt/mark.php?token=abc",
            Links.firstUrl("https://moodle.example.com/local/quickatt/mark.php?token=abc"))
    }

    @Test
    fun extractsUrlFromSharedText() {
        assertEquals(
            "https://moodle.example.com/mod/attendance/attendance.php?sessid=5&sesskey=x",
            Links.firstUrl(
                "Scan result:\nhttps://moodle.example.com/mod/attendance/attendance.php?sessid=5&sesskey=x\n"))
    }

    @Test
    fun stripsTrailingPunctuation() {
        assertEquals(
            "https://moodle.example.com/att",
            Links.firstUrl("Check this: https://moodle.example.com/att."))
        assertEquals(
            "https://moodle.example.com/att",
            Links.firstUrl("(https://moodle.example.com/att)"))
    }

    @Test
    fun returnsNullWhenNoUrl() {
        assertNull(Links.firstUrl(null))
        assertNull(Links.firstUrl(""))
        assertNull(Links.firstUrl("just some words"))
        assertNull(Links.firstUrl("ftp://not-http.example.com"))
    }

    @Test
    fun extractsShareTokensFromDeepLinksAndHttpsUrls() {
        val tok = "AbCdEfGhIjKlMnOpQrStUvWxYz012345"
        assertEquals(tok, Links.extractShareToken("moodlemark://share/$tok"))
        assertEquals(tok, Links.extractShareToken("Join my Moodle: https://mark.syncer.net/share/$tok."))
        assertNull(Links.extractShareToken("https://moodle.uni.edu/mod/attendance/attendance.php?qrpass=123"))
        assertEquals(tok, Links.extractShareTokenOrRaw(tok))
        assertNull(Links.extractShareTokenOrRaw("short"))
    }
}
