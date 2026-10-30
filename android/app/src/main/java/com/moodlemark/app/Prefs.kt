package com.moodlemark.app

import android.content.Context
import android.content.SharedPreferences

/** Simple private preferences holder for server URL, account and token. */
object Prefs {
    private const val FILE = "moodlemark"

    private const val KEY_SERVER = "server_url"
    private const val KEY_TOKEN = "token"
    private const val KEY_EMAIL = "email"
    private const val KEY_LAST_RESULT = "last_result"
    private const val KEY_LAST_MOODLE = "last_moodle"

    private fun prefs(ctx: Context): SharedPreferences =
        ctx.getSharedPreferences(FILE, Context.MODE_PRIVATE)

    fun serverUrl(ctx: Context): String? = prefs(ctx).getString(KEY_SERVER, null)?.trimEnd('/')

    fun setServerUrl(ctx: Context, url: String) {
        prefs(ctx).edit().putString(KEY_SERVER, url.trim().trimEnd('/')).apply()
    }

    fun token(ctx: Context): String? = prefs(ctx).getString(KEY_TOKEN, null)

    fun setToken(ctx: Context, token: String?) {
        prefs(ctx).edit().putString(KEY_TOKEN, token).apply()
    }

    fun email(ctx: Context): String? = prefs(ctx).getString(KEY_EMAIL, null)

    fun setEmail(ctx: Context, email: String) {
        prefs(ctx).edit().putString(KEY_EMAIL, email).apply()
    }

    fun lastResult(ctx: Context): String? = prefs(ctx).getString(KEY_LAST_RESULT, null)

    fun setLastResult(ctx: Context, text: String) {
        prefs(ctx).edit().putString(KEY_LAST_RESULT, text).apply()
    }

    fun lastMoodle(ctx: Context): String? = prefs(ctx).getString(KEY_LAST_MOODLE, null)

    fun setLastMoodle(ctx: Context, url: String) {
        prefs(ctx).edit().putString(KEY_LAST_MOODLE, url).apply()
    }
}
