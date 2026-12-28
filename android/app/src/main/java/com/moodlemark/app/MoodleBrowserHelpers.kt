package com.moodlemark.app

import java.net.URI

/**
 * Pure JVM-testable helpers for the in-app Moodle browser sign-in flow:
 * cookie header parsing, origin normalization, and Moodle base URL derivation.
 */
object MoodleBrowserHelpers {

    private val LOGIN_MARKERS = listOf(
        "/login/",
        "/login",
        "/simplesaml/",
        "/idp/",
        "/adfs/",
        "/cas/login",
        "/shibboleth",
        "/saml",
        "/oauth",
        "/auth/",
    )

    private val AUTHENTICATED_SUFFIXES = listOf(
        "/my/index.php",
        "/my/courses.php",
        "/my/",
        "/my",
        "/course/view.php",
        "/course/",
        "/user/",
        "/mod/",
        "/local/",
        "/index.php",
    )

    /** Returns "scheme://host[:port]" lowercased, or null if not http(s). */
    fun originOf(rawUrl: String?): String? {
        if (rawUrl.isNullOrBlank()) return null
        return try {
            val u = URI(rawUrl.trim())
            val scheme = u.scheme?.lowercase() ?: return null
            if (scheme != "http" && scheme != "https") return null
            val host = u.host?.lowercase() ?: return null
            val portPart = when {
                u.port == -1 -> ""
                scheme == "http" && u.port == 80 -> ""
                scheme == "https" && u.port == 443 -> ""
                else -> ":${u.port}"
            }
            "$scheme://$host$portPart"
        } catch (_: Exception) {
            null
        }
    }

    /** Parses a CookieManager "a=1; b=2" string into structured BrowserCookie items. */
    fun parseCookieHeader(origin: String, cookieHeader: String?): List<BrowserCookie> {
        val normOrigin = originOf(origin) ?: return emptyList()
        if (cookieHeader.isNullOrBlank()) return emptyList()
        val seen = LinkedHashMap<String, BrowserCookie>()
        for (part in cookieHeader.split(';')) {
            val trimmed = part.trim()
            if (trimmed.isEmpty()) continue
            val eq = trimmed.indexOf('=')
            if (eq <= 0) continue
            val name = trimmed.substring(0, eq).trim()
            val value = trimmed.substring(eq + 1).trim()
            if (name.isEmpty()) continue
            seen[name] = BrowserCookie(origin = normOrigin, name = name, value = value)
        }
        return seen.values.toList()
    }

    /** Reports whether [currentUrl] looks like a login/SSO/IdP screen rather than an authenticated Moodle page. */
    fun isLoginOrSsoUrl(currentUrl: String?): Boolean {
        if (currentUrl.isNullOrBlank()) return true
        val lower = currentUrl.lowercase()
        return LOGIN_MARKERS.any { lower.contains(it) }
    }

    /**
     * Reports whether [currentUrl] is back on the target Moodle's host (allowing
     * subdomain/root matches like moodle.cs.huji.ac.il -> moodle.huji.ac.il).
     */
    fun isOnTargetMoodleHost(targetMoodleUrl: String, currentUrl: String?): Boolean {
        if (currentUrl.isNullOrBlank()) return false
        val targetHost = try {
            URI(targetMoodleUrl.trim()).host?.lowercase()
        } catch (_: Exception) {
            null
        } ?: return false
        val curHost = try {
            URI(currentUrl.trim()).host?.lowercase()
        } catch (_: Exception) {
            null
        } ?: return false
        return curHost == targetHost ||
            curHost.endsWith(".$targetHost") ||
            targetHost.endsWith(".$curHost")
    }

    /**
     * Derives the canonical Moodle base URL from the final authenticated page
     * (e.g. "https://moodle.huji.ac.il/2026-27/my/" -> "https://moodle.huji.ac.il/2026-27").
     * Falls back to [fallbackBaseUrl] if [authenticatedUrl] is on a different host or unusable.
     */
    fun resolveMoodleBaseUrl(fallbackBaseUrl: String, authenticatedUrl: String?): String {
        val cleanFallback = fallbackBaseUrl.trim().trimEnd('/')
        if (authenticatedUrl.isNullOrBlank() || !isOnTargetMoodleHost(cleanFallback, authenticatedUrl)) {
            return cleanFallback
        }
        return try {
            val u = URI(authenticatedUrl.trim())
            val origin = originOf(authenticatedUrl) ?: return cleanFallback
            var path = (u.path ?: "").trimEnd('/')
            val lowerPath = path.lowercase()
            for (suffix in AUTHENTICATED_SUFFIXES) {
                val idx = lowerPath.indexOf(suffix)
                if (idx >= 0) {
                    path = path.substring(0, idx)
                    break
                }
            }
            path = path.trimEnd('/')
            if (path.isEmpty()) origin else "$origin$path"
        } catch (_: Exception) {
            cleanFallback
        }
    }

    /** Removes the Android "; wv" token from the WebView UA so IdPs/reCAPTCHA see a standard mobile browser UA. */
    fun cleanWebViewUserAgent(defaultUa: String): String =
        defaultUa.replace("; wv)", ")").replace(" wv)", ")")
}
