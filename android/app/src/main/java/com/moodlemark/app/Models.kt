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
)

/** Pure JSON parsers for the MoodleMark v2 API contract. */
object ApiParsers {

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
        return MarkStep(step = step, detail = detail)
    }

    fun parseMarkResult(jsonText: String): MarkResult {
        val obj = JSONObject(jsonText)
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
        )
    }

    fun parseHistoryResponse(jsonText: String): List<MarkResult> {
        val obj = JSONObject(jsonText)
        val arr = obj.optJSONArray("marks") ?: return emptyList()
        return buildList(arr.length()) {
            for (i in 0 until arr.length()) {
                add(parseMarkResult(arr.getJSONObject(i).toString()))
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
