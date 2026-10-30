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
}
