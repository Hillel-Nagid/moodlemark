package com.moodlemark.app

/**
 * Translates MoodleMark v2 API codes and SSE steps into calm, honest,
 * student-facing copy — zero backend or networking jargon.
 */
object MarkAlerts {

    enum class Tone { SUCCESS, WARNING, ERROR }

    enum class RecoveryAction { NONE, SCAN_AGAIN, UPDATE_CREDENTIALS, BROWSER_SIGN_IN, ADD_MOODLE }

    data class Alert(
        val tone: Tone,
        val title: String,
        val subtitle: String,
        val action: RecoveryAction = RecoveryAction.NONE,
    ) {
        val isSuccess: Boolean get() = tone == Tone.SUCCESS
        val isWarning: Boolean get() = tone == Tone.WARNING
    }

    fun fromResult(result: MarkResult): Alert {
        if (result.results.size > 1) {
            return fromMultiResult(result)
        }
        val code = result.code.ifBlank {
            when {
                result.status == "confirmed" && result.method == "already" -> "already_marked"
                result.status == "confirmed" -> "confirmed"
                result.status == "timeout" -> "window_expired"
                else -> "failed"
            }
        }
        val prefix = if (result.moodleName.isNotBlank()) "${result.moodleName} · " else ""
        val dur = TimeFormat.formatDuration(result.durationMs)
        val inDur = if (dur.isNotBlank()) " in $dur" else ""

        return when (code) {
            "confirmed" -> {
                val desc = if (result.method == "form" || result.method == "manual") {
                    "Recorded via attendance form$inDur"
                } else {
                    "Marked present$inDur"
                }
                Alert(
                    tone = Tone.SUCCESS,
                    title = "Attendance confirmed",
                    subtitle = "$prefix$desc",
                )
            }

            "already_marked" -> Alert(
                tone = Tone.SUCCESS,
                title = "Already marked present",
                subtitle = "$prefix${result.detail.ifBlank { "Your attendance for this session was already recorded." }}",
            )

            "window_expired" -> Alert(
                tone = Tone.WARNING,
                title = "QR code expired",
                subtitle = result.detail.ifBlank {
                    "This attendance window closed before it could be recorded. Scan a fresh QR code."
                },
                action = RecoveryAction.SCAN_AGAIN,
            )

            "bad_credentials" -> Alert(
                tone = Tone.ERROR,
                title = "Moodle sign-in failed",
                subtitle = "${prefix}Your stored Moodle email or password was rejected. Update your credentials.",
                action = RecoveryAction.UPDATE_CREDENTIALS,
            )

            "mfa_required" -> Alert(
                tone = Tone.WARNING,
                title = "Extra verification required",
                subtitle = "${prefix}Your Moodle asked for a one-time code. Sign in with the in-app browser to verify.",
                action = RecoveryAction.BROWSER_SIGN_IN,
            )

            "captcha_required" -> Alert(
                tone = Tone.WARNING,
                title = "Browser sign-in required",
                subtitle = "${prefix}Your university login uses CAPTCHA. Sign in with the in-app browser instead.",
                action = RecoveryAction.BROWSER_SIGN_IN,
            )

            "browser_signin_required" -> Alert(
                tone = Tone.WARNING,
                title = "Moodle session expired",
                subtitle = "${prefix}Sign in again with the in-app browser to refresh your session.",
                action = RecoveryAction.BROWSER_SIGN_IN,
            )

            "password_required" -> Alert(
                tone = Tone.WARNING,
                title = "Session password required",
                subtitle = "This class requires a separate attendance password from your lecturer.",
                action = RecoveryAction.NONE,
            )

            "moodle_not_configured" -> Alert(
                tone = Tone.WARNING,
                title = "Moodle not connected",
                subtitle = "Connect this Moodle site in MoodleMark first, then scan again.",
                action = RecoveryAction.ADD_MOODLE,
            )

            "auto_mark_disabled" -> Alert(
                tone = Tone.WARNING,
                title = "Auto-mark is turned off",
                subtitle = "Enable Auto-mark for at least one matching Moodle in Manage Moodles.",
                action = RecoveryAction.NONE,
            )

            "moodle_unreachable" -> Alert(
                tone = Tone.ERROR,
                title = "Couldn't reach Moodle",
                subtitle = result.detail.ifBlank {
                    "Your university's Moodle server didn't respond in time. Try scanning again."
                },
                action = RecoveryAction.SCAN_AGAIN,
            )

            "invalid_link" -> Alert(
                tone = Tone.WARNING,
                title = "Invalid attendance link",
                subtitle = "That QR code doesn't contain a valid Moodle attendance link.",
                action = RecoveryAction.SCAN_AGAIN,
            )

            "unconfirmed_page" -> Alert(
                tone = Tone.WARNING,
                title = "Couldn't verify attendance",
                subtitle = result.detail.ifBlank {
                    "Moodle opened the page, but didn't show an attendance confirmation."
                },
                action = RecoveryAction.SCAN_AGAIN,
            )

            else -> Alert(
                tone = Tone.ERROR,
                title = "Attendance not marked",
                subtitle = result.detail.ifBlank { "Could not confirm attendance. Please try again." },
                action = RecoveryAction.SCAN_AGAIN,
            )
        }
    }

    private fun fromMultiResult(agg: MarkResult): Alert {
        val subs = agg.results
        val total = subs.size
        val confirmed = subs.filter { it.status == "confirmed" }
        val failed = subs.filter { it.status != "confirmed" }
        val dur = TimeFormat.formatDuration(agg.durationMs)
        val inDur = if (dur.isNotBlank()) " in $dur" else ""

        if (confirmed.size == total) {
            val names = confirmed.map { it.moodleName.ifBlank { "Moodle #${it.moodleId}" } }
            return Alert(
                tone = Tone.SUCCESS,
                title = "Marked $total/$total accounts",
                subtitle = "${names.joinToString(", ")}$inDur",
            )
        }

        val failedSummary = failed.joinToString(" · ") { r ->
            val label = r.moodleName.ifBlank { "Moodle #${r.moodleId}" }
            "$label: ${shortHistoryTitle(r)}"
        }
        val needsBrowser = failed.any {
            it.code == "browser_signin_required" || it.code == "captcha_required" || it.code == "mfa_required"
        }
        val recovery = when {
            needsBrowser -> RecoveryAction.BROWSER_SIGN_IN
            failed.all { it.code == "window_expired" } -> RecoveryAction.SCAN_AGAIN
            else -> RecoveryAction.SCAN_AGAIN
        }

        return if (confirmed.isNotEmpty()) {
            Alert(
                tone = Tone.WARNING,
                title = "Marked ${confirmed.size}/$total accounts",
                subtitle = failedSummary,
                action = recovery,
            )
        } else {
            val tone = if (failed.all { it.status == "timeout" }) Tone.WARNING else Tone.ERROR
            Alert(
                tone = tone,
                title = "0/$total accounts marked",
                subtitle = failedSummary.ifBlank { agg.detail },
                action = recovery,
            )
        }
    }

    fun fromApiError(code: String, message: String): Alert = when (code) {
        "bad_credentials" -> Alert(
            tone = Tone.ERROR,
            title = "Moodle sign-in failed",
            subtitle = message.ifBlank { "Your Moodle email or password was rejected." },
            action = RecoveryAction.UPDATE_CREDENTIALS,
        )
        "mfa_required" -> Alert(
            tone = Tone.WARNING,
            title = "Extra verification required",
            subtitle = message.ifBlank { "Sign in with the in-app browser to complete two-factor verification." },
            action = RecoveryAction.BROWSER_SIGN_IN,
        )
        "captcha_required" -> Alert(
            tone = Tone.WARNING,
            title = "Browser sign-in required",
            subtitle = message.ifBlank { "Your university login uses CAPTCHA. Sign in with the in-app browser instead." },
            action = RecoveryAction.BROWSER_SIGN_IN,
        )
        "browser_signin_required" -> Alert(
            tone = Tone.WARNING,
            title = "Moodle session expired",
            subtitle = message.ifBlank { "Sign in again with the in-app browser to refresh your session." },
            action = RecoveryAction.BROWSER_SIGN_IN,
        )
        "moodle_not_configured" -> Alert(
            tone = Tone.WARNING,
            title = "Moodle not connected",
            subtitle = message.ifBlank { "Connect this Moodle site first." },
            action = RecoveryAction.ADD_MOODLE,
        )
        "auto_mark_disabled" -> Alert(
            tone = Tone.WARNING,
            title = "Auto-mark is turned off",
            subtitle = message.ifBlank { "Enable Auto-mark for at least one matching Moodle." },
            action = RecoveryAction.NONE,
        )
        "invalid_link" -> Alert(
            tone = Tone.WARNING,
            title = "Invalid attendance link",
            subtitle = message.ifBlank { "Check the link and try again." },
            action = RecoveryAction.SCAN_AGAIN,
        )
        else -> Alert(
            tone = Tone.ERROR,
            title = "Attendance not marked",
            subtitle = message.ifBlank { "Could not complete request. Check your connection." },
            action = RecoveryAction.SCAN_AGAIN,
        )
    }

    /** Translates SSE step identifiers into plain, calm progress text. */
    fun humanStep(step: String, detail: String): String = when (step.lowercase()) {
        "session", "login", "warm" -> "Preparing Moodle session…"
        "open", "fetch" -> "Opening attendance link…"
        "submit", "form", "manual" -> "Submitting attendance form…"
        "verify", "check" -> "Verifying confirmation…"
        else -> detail.ifBlank { "Marking attendance…" }
    }

    /** Short outcome title for Recent Activity list rows. */
    fun shortHistoryTitle(result: MarkResult): String = when (result.code) {
        "confirmed" -> "Attendance confirmed"
        "already_marked" -> "Already marked"
        "partial_confirmed" -> "Partially marked"
        "window_expired" -> "QR code expired"
        "bad_credentials" -> "Sign-in failed"
        "mfa_required" -> "Verification required"
        "captcha_required" -> "Browser sign-in needed"
        "browser_signin_required" -> "Session expired"
        "password_required" -> "Password required"
        "moodle_not_configured" -> "Moodle not connected"
        "auto_mark_disabled" -> "Auto-mark off"
        "moodle_unreachable" -> "Moodle unreachable"
        "invalid_link" -> "Invalid link"
        "unconfirmed_page" -> "Unconfirmed"
        else -> when (result.status) {
            "confirmed" -> if (result.method == "already") "Already marked" else "Attendance confirmed"
            "timeout" -> "QR code expired"
            else -> "Not marked"
        }
    }
}
