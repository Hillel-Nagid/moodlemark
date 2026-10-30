package com.moodlemark.app

import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONException
import org.json.JSONObject
import java.io.BufferedReader
import java.io.IOException
import java.util.concurrent.TimeUnit

class ApiException(val httpCode: Int, message: String) : Exception(message)

/**
 * Client for the moodlemark server: login, session warm, and the streaming
 * attendance mark call.
 */
object Api {

    private val JSON = "application/json; charset=utf-8".toMediaType()

    private fun client(): OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(75, TimeUnit.SECONDS) // the server caps a mark at 60s
        .retryOnConnectionFailure(true)
        .build()

    fun normalizeUrl(raw: String): String = raw.trim().trimEnd('/')

    /** Logs in with email+password; returns the bearer token. */
    fun login(serverUrl: String, email: String, password: String): String {
        val body = JSONObject().apply {
            put("email", email)
            put("password", password)
        }
        val request = Request.Builder()
            .url("$serverUrl/api/auth/login")
            .post(body.toString().toRequestBody(JSON))
            .build()
        client().newCall(request).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw ApiException(resp.code, errorMessage(text, "login failed"))
            }
            val token = try {
                JSONObject(text).getString("token")
            } catch (e: JSONException) {
                throw ApiException(resp.code, "unexpected login response")
            }
            return token
        }
    }

    /** Warms the given Moodle session; returns the warm info. */
    fun warm(serverUrl: String, token: String, moodleUrl: String): JSONObject {
        val body = JSONObject().apply { put("moodle_url", moodleUrl) }
        val request = Request.Builder()
            .url("$serverUrl/api/warm")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        client().newCall(request).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw ApiException(resp.code, errorMessage(text, "warm failed"))
            }
            return org.json.JSONObject(text)
        }
    }

    /** Lists the user's registered Moodles (with credential flag). */
    fun listMoodles(serverUrl: String, token: String): org.json.JSONArray {
        val request = Request.Builder()
            .url("$serverUrl/api/moodles")
            .header("Authorization", "Bearer $token")
            .get()
            .build()
        client().newCall(request).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw ApiException(resp.code, errorMessage(text, "could not list moodles"))
            }
            return org.json.JSONArray(text)
        }
    }

    /** Registers (or updates) a Moodle instance; returns it with its id. */
    fun addMoodle(serverUrl: String, token: String, url: String, name: String): JSONObject {
        val body = JSONObject().apply {
            put("url", url)
            put("name", name)
        }
        val request = Request.Builder()
            .url("$serverUrl/api/moodles")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        client().newCall(request).execute().use { resp ->
            val text = resp.body?.string() ?: ""
            if (!resp.isSuccessful) {
                throw ApiException(resp.code, errorMessage(text, "could not add moodle"))
            }
            return JSONObject(text)
        }
    }

    /** Stores the Moodle credentials for a registered Moodle id. */
    fun putCredential(serverUrl: String, token: String, moodleId: Long, moodleEmail: String, moodlePassword: String) {
        val body = JSONObject().apply {
            put("moodle_email", moodleEmail)
            put("moodle_password", moodlePassword)
        }
        val request = Request.Builder()
            .url("$serverUrl/api/moodles/$moodleId/credentials")
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON))
            .build()
        client().newCall(request).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw ApiException(resp.code, errorMessage(text, "could not store credentials"))
            }
        }
    }

    /**
     * Posts the attendance link and consumes the SSE stream. [onEvent] is
     * called on the caller's thread for every streamed step and result
     * event. Returns when the server delivers the result event and closes
     * the stream.
     */
    fun markStream(
        serverUrl: String,
        token: String,
        link: String,
        onEvent: (SseParser.Event) -> Unit,
    ) {
        val body = JSONObject().apply { put("link", link) }
        val request = Request.Builder()
            .url("$serverUrl/api/attendance/mark")
            .header("Authorization", "Bearer $token")
            .header("Accept", "text/event-stream")
            .post(body.toString().toRequestBody(JSON))
            .build()
        client().newCall(request).execute().use { resp ->
            if (!resp.isSuccessful) {
                val text = resp.body?.string() ?: ""
                throw ApiException(resp.code, errorMessage(text, "mark request failed"))
            }
            val contentType = resp.header("Content-Type") ?: ""
            if (!contentType.startsWith("text/event-stream")) {
                throw IOException("expected an event stream, got $contentType")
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

    private fun errorMessage(jsonText: String, fallback: String): String = try {
        val err = JSONObject(jsonText).getJSONObject("error")
        err.optString("message", fallback)
    } catch (e: JSONException) {
        fallback
    }
}
