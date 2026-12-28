package com.moodlemark.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class MarkAlertsTest {

    private fun result(
        code: String = "",
        status: String = "failed",
        method: String = "",
        detail: String = "",
        moodleName: String = "CS Moodle",
        durationMs: Long = 420L,
    ) = MarkResult(
        id = 1L,
        moodleId = 2L,
        moodleName = moodleName,
        link = "https://moodle.example.edu/mod/attendance/attendance.php?qrpass=abc",
        status = status,
        code = code,
        method = method,
        detail = detail,
        durationMs = durationMs,
        createdAt = "2026-12-28T10:02:00Z",
    )

    @Test
    fun confirmedAutoShowsCleanDuration() {
        val alert = MarkAlerts.fromResult(result(code = "confirmed", status = "confirmed", method = "auto", durationMs = 420))
        assertTrue(alert.isSuccess)
        assertEquals(MarkAlerts.Tone.SUCCESS, alert.tone)
        assertEquals("Attendance confirmed", alert.title)
        assertEquals("CS Moodle · Marked present in 0.4s", alert.subtitle)
        assertEquals(MarkAlerts.RecoveryAction.NONE, alert.action)
    }

    @Test
    fun confirmedFormMentionsAttendanceForm() {
        val alert = MarkAlerts.fromResult(result(code = "confirmed", status = "confirmed", method = "form", durationMs = 1250))
        assertTrue(alert.isSuccess)
        assertEquals("CS Moodle · Recorded via attendance form in 1.3s", alert.subtitle)
    }

    @Test
    fun alreadyMarkedIsSuccessWithDedicatedTitle() {
        val alert = MarkAlerts.fromResult(
            result(code = "already_marked", status = "confirmed", method = "already", detail = "Your attendance has already been set.")
        )
        assertTrue(alert.isSuccess)
        assertEquals("Already marked present", alert.title)
        assertEquals("CS Moodle · Your attendance has already been set.", alert.subtitle)
    }

    @Test
    fun windowExpiredSuggestsScanAgain() {
        val alert = MarkAlerts.fromResult(
            result(code = "window_expired", status = "timeout", detail = "The QR code has expired.")
        )
        assertFalse(alert.isSuccess)
        assertTrue(alert.isWarning)
        assertEquals("QR code expired", alert.title)
        assertEquals("The QR code has expired.", alert.subtitle)
        assertEquals(MarkAlerts.RecoveryAction.SCAN_AGAIN, alert.action)
    }

    @Test
    fun badCredentialsSuggestsUpdateCredentials() {
        val alert = MarkAlerts.fromResult(result(code = "bad_credentials"))
        assertEquals(MarkAlerts.Tone.ERROR, alert.tone)
        assertEquals("Moodle sign-in failed", alert.title)
        assertEquals(MarkAlerts.RecoveryAction.UPDATE_CREDENTIALS, alert.action)
    }

    @Test
    fun moodleNotConfiguredSuggestsAddMoodle() {
        val alert = MarkAlerts.fromResult(result(code = "moodle_not_configured"))
        assertEquals(MarkAlerts.Tone.WARNING, alert.tone)
        assertEquals("Moodle not connected", alert.title)
        assertEquals(MarkAlerts.RecoveryAction.ADD_MOODLE, alert.action)
    }

    @Test
    fun mfaCaptchaBrowserSessionAndPasswordRequiredReturnClearWarnings() {
        val mfa = MarkAlerts.fromResult(result(code = "mfa_required"))
        assertEquals(MarkAlerts.Tone.WARNING, mfa.tone)
        assertEquals("Extra verification required", mfa.title)
        assertEquals(MarkAlerts.RecoveryAction.BROWSER_SIGN_IN, mfa.action)

        val captcha = MarkAlerts.fromResult(result(code = "captcha_required"))
        assertEquals(MarkAlerts.Tone.WARNING, captcha.tone)
        assertEquals("Browser sign-in required", captcha.title)
        assertEquals(MarkAlerts.RecoveryAction.BROWSER_SIGN_IN, captcha.action)

        val expired = MarkAlerts.fromResult(result(code = "browser_signin_required"))
        assertEquals(MarkAlerts.Tone.WARNING, expired.tone)
        assertEquals("Moodle session expired", expired.title)
        assertEquals(MarkAlerts.RecoveryAction.BROWSER_SIGN_IN, expired.action)

        val pwd = MarkAlerts.fromResult(result(code = "password_required"))
        assertEquals(MarkAlerts.Tone.WARNING, pwd.tone)
        assertEquals("Session password required", pwd.title)
        assertEquals(MarkAlerts.RecoveryAction.NONE, pwd.action)
    }

    @Test
    fun humanStepTranslatesRawBackendSteps() {
        assertEquals("Preparing Moodle session…", MarkAlerts.humanStep("session", "reusing warm cookie jar"))
        assertEquals("Opening attendance link…", MarkAlerts.humanStep("open", "HTTP 200"))
        assertEquals("Submitting attendance form…", MarkAlerts.humanStep("form", "submitting manual status"))
        assertEquals("Verifying confirmation…", MarkAlerts.humanStep("verify", "checking page"))
        assertEquals("Custom detail", MarkAlerts.humanStep("other", "Custom detail"))
    }
}
