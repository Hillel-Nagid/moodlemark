package com.moodlemark.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AppUpdaterAndSharingTest {

    @Test
    fun evaluatesUpToDateOptionalAndMandatoryUpdates() {
        val base = ApkUpdateInfo(
            available = true,
            versionName = "2.2.0",
            versionCode = 4,
            minVersionCode = 0,
            releaseNotes = "Bug fixes",
            downloadUrl = "/moodlemark.apk",
            sizeBytes = 4_200_000L,
            sizeHuman = "4.01 MB",
            sha256 = "abc123",
            updatedAt = "2026-12-28T10:00:00Z",
        )

        assertTrue(AppUpdater.evaluate(base, installedVersionCode = 4) is AppUpdater.Decision.UpToDate)
        assertTrue(AppUpdater.evaluate(base, installedVersionCode = 5) is AppUpdater.Decision.UpToDate)

        val opt = AppUpdater.evaluate(base, installedVersionCode = 3)
        assertTrue(opt is AppUpdater.Decision.OptionalUpdate)
        assertEquals(4, (opt as AppUpdater.Decision.OptionalUpdate).info.versionCode)

        val forced = AppUpdater.evaluate(base.copy(minVersionCode = 4), installedVersionCode = 3)
        assertTrue(forced is AppUpdater.Decision.MandatoryUpdate)

        val unavailable = AppUpdater.evaluate(base.copy(available = false), installedVersionCode = 1)
        assertTrue(unavailable is AppUpdater.Decision.UpToDate)
    }

    @Test
    fun resolvesRelativeAndAbsoluteDownloadUrls() {
        assertEquals(
            "https://mark.syncer.net/moodlemark.apk",
            AppUpdater.resolveDownloadUrl("https://mark.syncer.net/", "/moodlemark.apk"),
        )
        assertEquals(
            "https://cdn.example.com/app.apk",
            AppUpdater.resolveDownloadUrl("https://mark.syncer.net", "https://cdn.example.com/app.apk"),
        )
    }

    @Test
    fun parsesApkInfoAndSharingPayloads() {
        val apkJson = """
            {
              "available": true,
              "version": "2.1.0",
              "version_name": "2.1.0",
              "version_code": 3,
              "min_version_code": 2,
              "release_notes": "Account sharing & updates",
              "download_url": "/moodlemark.apk",
              "size_bytes": 5242880,
              "size_human": "5.00 MB",
              "sha256": "deadbeef"
            }
        """.trimIndent()
        val info = ApiParsers.parseApkInfo(apkJson)
        assertTrue(info.available)
        assertEquals("2.1.0", info.versionName)
        assertEquals(3, info.versionCode)
        assertEquals(2, info.minVersionCode)
        assertEquals("Account sharing & updates", info.releaseNotes)
        assertEquals("deadbeef", info.sha256)

        val moodleJson = """
            {
              "moodles": [
                {
                  "id": 22,
                  "url": "https://moodle.uni.edu",
                  "name": "Alice's Uni",
                  "moodle_email": "",
                  "auth_mode": "password",
                  "has_saved_session": true,
                  "session_state": "ready",
                  "warmed_at": "2026-12-28T10:00:00Z",
                  "last_error": "",
                  "last_error_code": "",
                  "is_owner": false,
                  "owner_email": "alice@example.com",
                  "alias": "Alice's Uni",
                  "auto_mark": true,
                  "share_count": 0
                }
              ]
            }
        """.trimIndent()
        val moodles = ApiParsers.parseMoodlesResponse(moodleJson)
        assertEquals(1, moodles.size)
        assertFalse(moodles[0].isOwner)
        assertEquals("alice@example.com", moodles[0].ownerEmail)
        assertEquals("Alice's Uni", moodles[0].alias)
        assertTrue(moodles[0].autoMark)

        val sharesJson = """
            {
              "shares": [
                {"id": 1, "moodle_id": 22, "user_id": 9, "email": "bob@example.com", "created_at": "2026-12-28T09:00:00Z"}
              ],
              "invites": [
                {"id": 3, "moodle_id": 22, "created_at": "2026-12-28T09:30:00Z", "expires_at": "2026-12-29T09:30:00Z"}
              ]
            }
        """.trimIndent()
        val sharesState = ApiParsers.parseMoodleShares(sharesJson)
        assertEquals(1, sharesState.shares.size)
        assertEquals("bob@example.com", sharesState.shares[0].email)
        assertEquals(1, sharesState.invites.size)
        assertEquals(3L, sharesState.invites[0].id)
    }

    @Test
    fun parsesAndFormatsMultiAccountMarkResults() {
        val multiJson = """
            {
              "id": 10,
              "moodle_id": 1,
              "moodle_name": "2 accounts",
              "status": "failed",
              "code": "partial_confirmed",
              "detail": "Confirmed 1 of 2 accounts.",
              "duration_ms": 950,
              "created_at": "2026-12-28T10:02:00Z",
              "results": [
                {
                  "id": 10,
                  "moodle_id": 1,
                  "moodle_name": "My Uni",
                  "status": "confirmed",
                  "code": "confirmed",
                  "method": "auto",
                  "detail": "Attendance confirmed on Moodle.",
                  "duration_ms": 400,
                  "created_at": "2026-12-28T10:02:00Z"
                },
                {
                  "id": 11,
                  "moodle_id": 2,
                  "moodle_name": "Alice's Uni",
                  "status": "failed",
                  "code": "browser_signin_required",
                  "method": "",
                  "detail": "Session expired",
                  "duration_ms": 950,
                  "created_at": "2026-12-28T10:02:00Z"
                }
              ]
            }
        """.trimIndent()
        val parsed = ApiParsers.parseMarkResult(multiJson)
        assertEquals(2, parsed.results.size)
        val alert = MarkAlerts.fromResult(parsed)
        assertEquals(MarkAlerts.Tone.WARNING, alert.tone)
        assertEquals("Marked 1/2 accounts", alert.title)
        assertTrue(alert.subtitle.contains("Alice's Uni"))
        assertEquals(MarkAlerts.RecoveryAction.BROWSER_SIGN_IN, alert.action)
    }

    @Test
    fun qrCodeMatrixEncodesShareUrlCleanly() {
        val url = "https://mark.syncer.net/share/AbCdEfGhIjKlMnOpQrStUvWxYz012345"
        val matrix = QrCode.encodeMatrix(url)
        assertTrue(matrix.size >= 29)
        assertEquals(matrix.size, matrix[0].size)
        // Top-left finder pattern center (3,3) must be dark, separator (7,0) must be light.
        assertTrue(matrix[3][3])
        assertFalse(matrix[0][7])
        // Dark module at (8, size - 8) must always be dark.
        assertTrue(matrix[matrix.size - 8][8])
    }
}
