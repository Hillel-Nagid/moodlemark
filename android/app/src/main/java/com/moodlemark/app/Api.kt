package com.moodlemark.app

import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.io.BufferedReader
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.TimeUnit

class ApiException(
    val httpCode: Int,
    val errorCode: String,
    override val message: String,
) : Exception(message) {
    val isUnauthorized: Boolean get() = httpCode == 401
}

/**
 * Singleton HTTP + SSE client for the MoodleMark v2 server API.
 * Shares a single OkHttpClient connection pool so TLS/HTTP2 sockets stay warm.
 */
object Api {

    private val JSON = "application/json; charset=utf-8".toMediaType()
    private val EMPTY_JSON = "{}".toRequestBody(JSON)

    private val httpClient: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(15, TimeUnit.SECONDS)
            .readTimeout(75, TimeUnit.SECONDS)
            .writeTimeout(15, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .build()
    }

    private val downloadClient: OkHttpClient by lazy {
        httpClient.newBuilder()
            .readTimeout(120, TimeUnit.SECONDS)
            .build()
    }

    fun normalizeUrl(raw: String): String {
        val trimmed = raw.trim().trimEnd('/')
        if (trimmed.isEmpty()) return ""
        return if (trimmed.contains("://")) trimmed else "https://$trimmed"
    }

    fun isValidHttpUrl(raw: String): Boolean {
        val u = normalizeUrl(raw)
        return (u.startsWith("https://") || u.startsWith("http://")) && u.length > 10 && !u.contains(" ")
    }

    /** Fetches APK release version & update policy metadata from the server. */
    fun getApkInfo(serverUrl: String): ApkUpdateInfo {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/apk/info")
            .get()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not check for updates")
            }
            return ApiParsers.parseApkInfo(text)
        }
    }

    /** Streams a binary file download (e.g. APK) to [onBody]. */
    fun downloadStream(url: String, onBody: (InputStream, Long) -> Unit) {
        val req = Request.Builder()
            .url(url)
            .get()
            .build()
        downloadClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                throw IOException("Download failed (HTTP ${resp.code})")
            }
            val body = resp.body ?: throw IOException("Empty download response")
            body.byteStream().use { stream ->
                onBody(stream, body.contentLength())
            }
        }
    }

    /** 1-step registration returning a ready bearer session. */
    fun register(serverUrl: String, email: String, password: String): AuthSession {
        val body = JSONObject().apply {
            put("email", email)
            put("password", password)
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/auth/register")
            .post(body.toString().toRequestBody(JSON))
            .build()
        return executeAuth(req, "Could not create account")
    }

    fun login(serverUrl: String, email: String, password: String): AuthSession {
        val body = JSONObject().apply {
            put("email", email)
            put("password", password)
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/auth/login")
            .post(body.toString().toRequestBody(JSON))
            .build()
        return executeAuth(req, "Could not sign in")
    }

    fun logout(serverUrl: String, token: String) {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/auth/logout")
            .header("Authorization", "Bearer $token")
            .post(EMPTY_JSON)
            .build()
        try {
            httpClient.newCall(req).execute().close()
        } catch (_: Exception) {
            // Best-effort server revocation; local token is always cleared.
        }
    }

    fun listMoodles(serverUrl: String, token: String): List<MoodleConnection> {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles")
            .header("Authorization", "Bearer $token")
            .get()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not load connected Moodles")
            }
            return ApiParsers.parseMoodlesResponse(text)
        }
    }

    /** Connects and immediately verifies a Moodle site on the server. */
    fun addMoodle(
        serverUrl: String,
        token: String,
        url: String,
        name: String?,
        moodleEmail: String,
        moodlePassword: String,
    ): MoodleConnection {
        val body = JSONObject().apply {
            put("url", normalizeUrl(url))
            if (!name.isNullOrBlank()) put("name", name.trim())
            put("moodle_email", moodleEmail.trim())
            put("moodle_password", moodlePassword)
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not connect Moodle")
            }
            return ApiParsers.parseMoodle(JSONObject(text))
        }
    }

    /** Connects a Moodle site using cookies captured from the in-app browser (no password stored). */
    fun addBrowserMoodle(
        serverUrl: String,
        token: String,
        url: String,
        name: String?,
        moodleEmail: String?,
        cookies: List<BrowserCookie>,
    ): MoodleConnection {
        val body = JSONObject().apply {
            put("url", normalizeUrl(url))
            if (!name.isNullOrBlank()) put("name", name.trim())
            if (!moodleEmail.isNullOrBlank()) put("moodle_email", moodleEmail.trim())
            put("auth_mode", "browser")
            put("cookies", cookiesToJson(cookies))
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not verify browser session with Moodle")
            }
            return ApiParsers.parseMoodle(JSONObject(text))
        }
    }

    /** Uploads refreshed browser cookies for an existing (owned or shared) Moodle connection. */
    fun importMoodleSession(
        serverUrl: String,
        token: String,
        moodleId: Long,
        cookies: List<BrowserCookie>,
        name: String? = null,
        moodleEmail: String? = null,
    ): MoodleConnection {
        val body = JSONObject().apply {
            put("cookies", cookiesToJson(cookies))
            if (!name.isNullOrBlank()) put("name", name.trim())
            if (!moodleEmail.isNullOrBlank()) put("moodle_email", moodleEmail.trim())
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId/session")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not verify browser session with Moodle")
            }
            return ApiParsers.parseMoodle(JSONObject(text))
        }
    }

    private fun cookiesToJson(cookies: List<BrowserCookie>): JSONArray = JSONArray().apply {
        for (c in cookies) {
            put(
                JSONObject().apply {
                    put("origin", c.origin)
                    put("name", c.name)
                    put("value", c.value)
                }
            )
        }
    }

    fun updateMoodle(
        serverUrl: String,
        token: String,
        moodleId: Long,
        name: String? = null,
        moodleEmail: String? = null,
        moodlePassword: String? = null,
        alias: String? = null,
        autoMark: Boolean? = null,
    ): MoodleConnection {
        val body = JSONObject().apply {
            if (name != null) put("name", name.trim())
            if (alias != null) put("alias", alias.trim())
            if (!moodleEmail.isNullOrBlank()) put("moodle_email", moodleEmail.trim())
            if (!moodlePassword.isNullOrBlank()) put("moodle_password", moodlePassword)
            if (autoMark != null) put("auto_mark", autoMark)
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId")
            .header("Authorization", "Bearer $token")
            .put(body.toString().toRequestBody(JSON))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not update Moodle")
            }
            return ApiParsers.parseMoodle(JSONObject(text))
        }
    }

    fun deleteMoodle(serverUrl: String, token: String, moodleId: Long) {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId")
            .header("Authorization", "Bearer $token")
            .delete()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw apiError(resp.code, text, "Could not remove Moodle")
            }
        }
    }

    fun revokeSession(serverUrl: String, token: String, moodleId: Long) {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId/session")
            .header("Authorization", "Bearer $token")
            .delete()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw apiError(resp.code, text, "Could not clear session")
            }
        }
    }

    // ==================== ACCOUNT SHARING ====================

    fun listMoodleShares(serverUrl: String, token: String, moodleId: Long): MoodleSharesState {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId/shares")
            .header("Authorization", "Bearer $token")
            .get()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not load sharing details")
            }
            return ApiParsers.parseMoodleShares(text)
        }
    }

    fun createShareInvite(serverUrl: String, token: String, moodleId: Long): CreatedShareInvite {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId/shares/invites")
            .header("Authorization", "Bearer $token")
            .post(EMPTY_JSON)
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not create sharing link")
            }
            return ApiParsers.parseCreatedShareInvite(text)
        }
    }

    fun revokeShareInvite(serverUrl: String, token: String, moodleId: Long, inviteId: Long) {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId/shares/invites/$inviteId")
            .header("Authorization", "Bearer $token")
            .delete()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw apiError(resp.code, text, "Could not revoke invite")
            }
        }
    }

    fun revokeMoodleShare(serverUrl: String, token: String, moodleId: Long, recipientUserId: Long) {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId/shares/$recipientUserId")
            .header("Authorization", "Bearer $token")
            .delete()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw apiError(resp.code, text, "Could not remove access")
            }
        }
    }

    fun leaveMoodleShare(serverUrl: String, token: String, moodleId: Long) {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/moodles/$moodleId/leave")
            .header("Authorization", "Bearer $token")
            .delete()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw apiError(resp.code, text, "Could not leave shared Moodle")
            }
        }
    }

    fun acceptShareInvite(
        serverUrl: String,
        token: String,
        inviteToken: String,
        alias: String? = null,
    ): MoodleConnection {
        val body = JSONObject().apply {
            put("token", inviteToken.trim())
            if (!alias.isNullOrBlank()) put("alias", alias.trim())
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/shares/accept")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not join shared Moodle")
            }
            return ApiParsers.parseMoodle(JSONObject(text))
        }
    }

    /** Prepares (warms) one Moodle by id or all Moodles when [moodleId] is null. */
    fun warm(serverUrl: String, token: String, moodleId: Long? = null): List<WarmItem> {
        val body = JSONObject().apply {
            if (moodleId != null && moodleId > 0L) put("moodle_id", moodleId)
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/warm")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not prepare session")
            }
            return ApiParsers.parseWarmResponse(text)
        }
    }

    fun getHistory(serverUrl: String, token: String, limit: Int = 20): List<MarkResult> {
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/attendance/history?limit=$limit")
            .header("Authorization", "Bearer $token")
            .get()
            .build()
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, "Could not load recent activity")
            }
            return ApiParsers.parseHistoryResponse(text)
        }
    }

    /** Streams attendance marking steps, account_result events, and final result over SSE. */
    fun markStream(
        serverUrl: String,
        token: String,
        link: String,
        moodleId: Long? = null,
        onEvent: (SseParser.Event) -> Unit,
    ) {
        val body = JSONObject().apply {
            put("link", link)
            if (moodleId != null && moodleId > 0L) put("moodle_id", moodleId)
        }
        val req = Request.Builder()
            .url("${normalizeUrl(serverUrl)}/api/attendance/mark")
            .header("Authorization", "Bearer $token")
            .header("Accept", "text/event-stream")
            .post(body.toString().toRequestBody(JSON))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw apiError(resp.code, text, "Attendance request failed")
            }
            val contentType = resp.header("Content-Type") ?: ""
            if (!contentType.startsWith("text/event-stream")) {
                throw IOException("Unexpected server response ($contentType)")
            }
            val parser = SseParser()
            BufferedReader(resp.body!!.byteStream().reader(Charsets.UTF_8)).use { reader ->
                while (true) {
                    val line = reader.readLine() ?: break
                    parser.feed(line)?.let(onEvent)
                }
            }
        }
    }

    private fun executeAuth(req: Request, fallback: String): AuthSession {
        httpClient.newCall(req).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw apiError(resp.code, text, fallback)
            }
            return try {
                ApiParsers.parseAuthSession(text)
            } catch (_: JSONException) {
                throw ApiException(resp.code, "bad_response", "Unexpected response from server")
            }
        }
    }

    private fun apiError(httpCode: Int, body: String, fallback: String): ApiException {
        val (msg, code) = ApiParsers.parseError(body, fallback)
        return ApiException(httpCode, code, msg)
    }
}
