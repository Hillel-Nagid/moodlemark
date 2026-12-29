package com.moodlemark.app

import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.net.URI

data class AuthSession(
    val token: String,
    val expiresIn: Long,
    val userId: Long,
    val email: String,
)

data class BrowserCookie(
    val origin: String,
    val name: String,
    val value: String,
)

data class ApkUpdateInfo(
    val available: Boolean,
    val versionName: String,
    val versionCode: Int,
    val minVersionCode: Int,
    val releaseNotes: String,
    val downloadUrl: String,
    val sizeBytes: Long,
    val sizeHuman: String,
    val sha256: String,
    val updatedAt: String,
)

data class MoodleConnection(
    val id: Long,
    val url: String,
    val name: String,
    val moodleEmail: String,
    val authMode: String = "password", // "password" | "browser"
    val hasSavedSession: Boolean = false,
    val sessionState: String, // "ready" | "stale" | "none"
    val warmedAt: String,
    val lastError: String,
    val lastErrorCode: String,
    val isOwner: Boolean = true,
    val ownerEmail: String = "",
    val alias: String = "",
    val autoMark: Boolean = true,
    val shareCount: Int = 0,
) {
    val displayName: String
        get() = name.ifBlank { hostOf(url).ifBlank { url } }

    val isReady: Boolean
        get() = sessionState == "ready"

    val isBrowserAuth: Boolean
        get() = authMode == "browser"

    val needsBrowserSignIn: Boolean
        get() = lastErrorCode == "browser_signin_required" ||
            lastErrorCode == "captcha_required" ||
            lastErrorCode == "mfa_required"

    val hasError: Boolean
        get() = lastError.isNotBlank() || lastErrorCode.isNotBlank()

    companion object {
        fun hostOf(rawUrl: String): String = try {
            URI(rawUrl).host?.removePrefix("www.") ?: ""
        } catch (_: Exception) {
            ""
        }
    }
}

data class ShareRecipient(
    val id: Long,
    val moodleId: Long,
    val userId: Long,
    val email: String,
    val createdAt: String,
)

data class ShareInvite(
    val id: Long,
    val moodleId: Long,
    val createdAt: String,
    val expiresAt: String,
)

data class CreatedShareInvite(
    val id: Long,
    val moodleId: Long,
    val token: String,
    val shareUrl: String,
    val deepLink: String,
    val createdAt: String,
    val expiresAt: String,
)

data class MoodleSharesState(
    val shares: List<ShareRecipient>,
    val invites: List<ShareInvite>,
)

data class WarmItem(
    val id: Long,
    val url: String,
    val name: String,
    val sessionState: String,
    val warmedAt: String,
    val reused: Boolean,
    val durationMs: Long,
    val error: String,
    val code: String,
)

data class MarkStep(
    val step: String,
    val detail: String,
    val moodleId: Long = 0L,
    val moodleName: String = "",
)

data class MarkResult(
    val id: Long,
    val moodleId: Long,
    val moodleName: String,
    val link: String,
    val status: String,
    val code: String,
    val method: String,
    val detail: String,
    val durationMs: Long,
    val createdAt: String,
    val triggeredByEmail: String = "",
    val triggeredBySelf: Boolean = false,
    val results: List<MarkResult> = emptyList(),
)

/** Pure JSON parsers for the MoodleMark v2 API contract. */
object ApiParsers {

    fun parseApkInfo(jsonText: String): ApkUpdateInfo {
        val obj = JSONObject(jsonText)
        val ver = obj.optString("version_name", "").ifBlank { obj.optString("version", "") }
        return ApkUpdateInfo(
            available = obj.optBoolean("available", false),
            versionName = ver,
            versionCode = obj.optInt("version_code", 0),
            minVersionCode = obj.optInt("min_version_code", 0),
            releaseNotes = obj.optString("release_notes", ""),
            downloadUrl = obj.optString("download_url", "/moodlemark.apk"),
            sizeBytes = obj.optLong("size_bytes", 0L),
            sizeHuman = obj.optString("size_human", ""),
            sha256 = obj.optString("sha256", ""),
            updatedAt = obj.optString("updated_at", ""),
        )
    }

    fun parseAuthSession(jsonText: String): AuthSession {
        val obj = JSONObject(jsonText)
        val token = obj.getString("token")
        val expiresIn = obj.optLong("expires_in", 0L)
        val user = obj.optJSONObject("user")
        val userId = user?.optLong("id", 0L) ?: 0L
        val email = user?.optString("email", "") ?: ""
        return AuthSession(token, expiresIn, userId, email)
    }

    fun parseMoodle(obj: JSONObject): MoodleConnection = MoodleConnection(
        id = obj.optLong("id", 0L),
        url = obj.optString("url", ""),
        name = obj.optString("name", ""),
        moodleEmail = obj.optString("moodle_email", ""),
        authMode = obj.optString("auth_mode", "password").ifBlank { "password" },
        hasSavedSession = obj.optBoolean("has_saved_session", false),
        sessionState = obj.optString("session_state", "none"),
        warmedAt = obj.optString("warmed_at", ""),
        lastError = obj.optString("last_error", ""),
        lastErrorCode = obj.optString("last_error_code", ""),
        isOwner = if (obj.has("is_owner")) obj.optBoolean("is_owner", true) else true,
        ownerEmail = obj.optString("owner_email", ""),
        alias = obj.optString("alias", ""),
        autoMark = if (obj.has("auto_mark")) obj.optBoolean("auto_mark", true) else true,
        shareCount = obj.optInt("share_count", 0),
    )

    fun parseMoodlesResponse(jsonText: String): List<MoodleConnection> {
        val trimmed = jsonText.trim()
        val arr: JSONArray = if (trimmed.startsWith("[")) {
            JSONArray(trimmed)
        } else {
            JSONObject(trimmed).optJSONArray("moodles") ?: JSONArray()
        }
        return buildList(arr.length()) {
            for (i in 0 until arr.length()) {
                add(parseMoodle(arr.getJSONObject(i)))
            }
        }
    }

    fun parseCreatedShareInvite(jsonText: String): CreatedShareInvite {
        val obj = JSONObject(jsonText)
        return CreatedShareInvite(
            id = obj.optLong("id", 0L),
            moodleId = obj.optLong("moodle_id", 0L),
            token = obj.optString("token", ""),
            shareUrl = obj.optString("share_url", ""),
            deepLink = obj.optString("deep_link", ""),
            createdAt = obj.optString("created_at", ""),
            expiresAt = obj.optString("expires_at", ""),
        )
    }

    fun parseMoodleShares(jsonText: String): MoodleSharesState {
        val obj = JSONObject(jsonText)
        val sharesArr = obj.optJSONArray("shares") ?: JSONArray()
        val shares = buildList(sharesArr.length()) {
            for (i in 0 until sharesArr.length()) {
                val s = sharesArr.getJSONObject(i)
                add(
                    ShareRecipient(
                        id = s.optLong("id", 0L),
                        moodleId = s.optLong("moodle_id", 0L),
                        userId = s.optLong("user_id", 0L),
                        email = s.optString("email", ""),
                        createdAt = s.optString("created_at", ""),
                    )
                )
            }
        }
        val invitesArr = obj.optJSONArray("invites") ?: JSONArray()
        val invites = buildList(invitesArr.length()) {
            for (i in 0 until invitesArr.length()) {
                val inv = invitesArr.getJSONObject(i)
                add(
                    ShareInvite(
                        id = inv.optLong("id", 0L),
                        moodleId = inv.optLong("moodle_id", 0L),
                        createdAt = inv.optString("created_at", ""),
                        expiresAt = inv.optString("expires_at", ""),
                    )
                )
            }
        }
        return MoodleSharesState(shares = shares, invites = invites)
    }

    fun parseWarmResponse(jsonText: String): List<WarmItem> {
        val obj = JSONObject(jsonText)
        val arr = obj.optJSONArray("warmed") ?: return emptyList()
        return buildList(arr.length()) {
            for (i in 0 until arr.length()) {
                val w = arr.getJSONObject(i)
                add(
                    WarmItem(
                        id = w.optLong("id", 0L),
                        url = w.optString("url", ""),
                        name = w.optString("name", ""),
                        sessionState = w.optString("session_state", "none"),
                        warmedAt = w.optString("warmed_at", ""),
                        reused = w.optBoolean("reused", false),
                        durationMs = w.optLong("duration_ms", 0L),
                        error = w.optString("error", ""),
                        code = w.optString("code", ""),
                    )
                )
            }
        }
    }

    fun parseMarkStep(jsonText: String): MarkStep {
        val obj = JSONObject(jsonText)
        val step = obj.optString("step").ifBlank { obj.optString("phase", "") }
        val detail = obj.optString("detail").ifBlank { obj.optString("message", "") }
        return MarkStep(
            step = step,
            detail = detail,
            moodleId = obj.optLong("moodle_id", 0L),
            moodleName = obj.optString("moodle_name", ""),
        )
    }

    fun parseMarkResult(jsonText: String): MarkResult = parseMarkResultObject(JSONObject(jsonText))

    private fun parseMarkResultObject(obj: JSONObject): MarkResult {
        val subArr = obj.optJSONArray("results")
        val subResults = if (subArr != null && subArr.length() > 0) {
            buildList(subArr.length()) {
                for (i in 0 until subArr.length()) {
                    add(parseMarkResultObject(subArr.getJSONObject(i)))
                }
            }
        } else {
            emptyList()
        }
        return MarkResult(
            id = obj.optLong("id", 0L),
            moodleId = obj.optLong("moodle_id", 0L),
            moodleName = obj.optString("moodle_name", ""),
            link = obj.optString("link", ""),
            status = obj.optString("status", ""),
            code = obj.optString("code", ""),
            method = obj.optString("method", ""),
            detail = obj.optString("detail", ""),
            durationMs = obj.optLong("duration_ms", obj.optLong("total_ms", 0L)),
            createdAt = obj.optString("created_at", ""),
            triggeredByEmail = obj.optString("triggered_by_email", ""),
            triggeredBySelf = obj.optBoolean("triggered_by_self", false),
            results = subResults,
        )
    }

    fun parseHistoryResponse(jsonText: String): List<MarkResult> {
        val obj = JSONObject(jsonText)
        val arr = obj.optJSONArray("marks") ?: return emptyList()
        return buildList(arr.length()) {
            for (i in 0 until arr.length()) {
                add(parseMarkResultObject(arr.getJSONObject(i)))
            }
        }
    }

    /** Parses both v2 `{error, code}` and nested `{error: {message, code}}` shapes. */
    fun parseError(jsonText: String, fallback: String): Pair<String, String> = try {
        val obj = JSONObject(jsonText)
        val topCode = obj.optString("code", "")
        val rawErr = obj.opt("error")
        when (rawErr) {
            is JSONObject -> {
                val msg = rawErr.optString("message", fallback).ifBlank { fallback }
                val code = rawErr.optString("code", topCode)
                msg to code
            }
            is String -> rawErr.ifBlank { fallback } to topCode
            else -> fallback to topCode
        }
    } catch (_: JSONException) {
        fallback to ""
    }
}
