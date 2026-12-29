package com.moodlemark.app

import android.content.Context
import android.content.SharedPreferences

/** Private local preferences for server URL, account session, and UI choices. */
object Prefs {
    const val DEFAULT_SERVER_URL = "https://mark.syncer.net"

    private const val FILE = "moodlemark_v2"
    private const val KEY_SERVER = "server_url"
    private const val KEY_TOKEN = "token"
    private const val KEY_EMAIL = "email"
    private const val KEY_SELECTED_MOODLE_ID = "selected_moodle_id"
    private const val KEY_PENDING_SHARE_LINK = "pending_share_link"
    private const val KEY_PENDING_SHARE_INVITE = "pending_share_invite"
    private const val KEY_NOTIF_BANNER_DISMISSED = "notif_banner_dismissed"

    private fun prefs(ctx: Context): SharedPreferences =
        ctx.getSharedPreferences(FILE, Context.MODE_PRIVATE)

    fun serverUrl(ctx: Context): String =
        prefs(ctx).getString(KEY_SERVER, null)?.trim()?.trimEnd('/')?.ifBlank { DEFAULT_SERVER_URL }
            ?: DEFAULT_SERVER_URL

    fun setServerUrl(ctx: Context, url: String) {
        val clean = url.trim().trimEnd('/').ifBlank { DEFAULT_SERVER_URL }
        prefs(ctx).edit().putString(KEY_SERVER, clean).apply()
    }

    fun token(ctx: Context): String? = prefs(ctx).getString(KEY_TOKEN, null)

    fun setToken(ctx: Context, token: String?) {
        prefs(ctx).edit().putString(KEY_TOKEN, token).apply()
    }

    fun email(ctx: Context): String? = prefs(ctx).getString(KEY_EMAIL, null)

    fun setEmail(ctx: Context, email: String?) {
        prefs(ctx).edit().putString(KEY_EMAIL, email).apply()
    }

    fun selectedMoodleId(ctx: Context): Long = prefs(ctx).getLong(KEY_SELECTED_MOODLE_ID, -1L)

    fun setSelectedMoodleId(ctx: Context, id: Long) {
        prefs(ctx).edit().putLong(KEY_SELECTED_MOODLE_ID, id).apply()
    }

    fun pendingShareLink(ctx: Context): String? = prefs(ctx).getString(KEY_PENDING_SHARE_LINK, null)

    fun setPendingShareLink(ctx: Context, link: String?) {
        prefs(ctx).edit().putString(KEY_PENDING_SHARE_LINK, link).apply()
    }

    fun pendingShareInvite(ctx: Context): String? = prefs(ctx).getString(KEY_PENDING_SHARE_INVITE, null)

    fun setPendingShareInvite(ctx: Context, token: String?) {
        prefs(ctx).edit().putString(KEY_PENDING_SHARE_INVITE, token).apply()
    }

    fun isNotifBannerDismissed(ctx: Context): Boolean =
        prefs(ctx).getBoolean(KEY_NOTIF_BANNER_DISMISSED, false)

    fun setNotifBannerDismissed(ctx: Context, dismissed: Boolean) {
        prefs(ctx).edit().putBoolean(KEY_NOTIF_BANNER_DISMISSED, dismissed).apply()
    }

    fun isSignedIn(ctx: Context): Boolean = !token(ctx).isNullOrBlank()

    /** Clears all account/session state while preserving the configured server address. */
    fun clearAccount(ctx: Context) {
        prefs(ctx).edit()
            .remove(KEY_TOKEN)
            .remove(KEY_EMAIL)
            .remove(KEY_SELECTED_MOODLE_ID)
            .apply()
    }
}
