package com.moodlemark.app

import android.app.NotificationManager
import android.app.Service
import android.content.Context
import android.content.Intent
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger

/**
 * Foreground service that streams POST /api/attendance/mark over SSE so
 * marking completes reliably even if the phone locks or another app is open.
 * Supports both single-account and parallel multi-account marking updates.
 */
class MarkService : Service() {

    companion object {
        const val EXTRA_LINK = "link"
        const val EXTRA_MOODLE_ID = "moodle_id"

        private const val PROGRESS_NOTIF_ID = 1001
        private val resultNotifIds = AtomicInteger(100_000)

        fun start(context: Context, link: String, moodleId: Long? = null) {
            val intent = Intent(context, MarkService::class.java).apply {
                putExtra(EXTRA_LINK, link)
                if (moodleId != null && moodleId > 0L) {
                    putExtra(EXTRA_MOODLE_ID, moodleId)
                }
            }
            context.startForegroundService(intent)
        }
    }

    private lateinit var executor: ExecutorService
    private val mainHandler = Handler(Looper.getMainLooper())

    /** Mutated strictly on the main thread to eliminate start/stop races. */
    private var activeMarks = 0

    override fun onCreate() {
        super.onCreate()
        executor = Executors.newSingleThreadExecutor()
        Notifications.ensureChannels(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val initialStep = getString(R.string.marking_connecting)
        // Always satisfy startForegroundService() contract on Android 8+ before any early return.
        startForeground(
            PROGRESS_NOTIF_ID,
            Notifications.progress(this, getString(R.string.marking_title), initialStep),
        )

        val link = intent?.getStringExtra(EXTRA_LINK)?.trim()
        if (link.isNullOrBlank()) {
            if (activeMarks == 0) {
                stopForeground(STOP_FOREGROUND_REMOVE)
                stopSelfResult(startId)
            }
            return START_NOT_STICKY
        }
        val moodleId = intent.getLongExtra(EXTRA_MOODLE_ID, -1L).takeIf { it > 0L }

        activeMarks++
        MarkStateRepository.setMarking(link, initialStep)

        executor.execute {
            try {
                runMark(link, moodleId)
            } finally {
                mainHandler.post {
                    activeMarks = (activeMarks - 1).coerceAtLeast(0)
                    if (activeMarks == 0) {
                        stopForeground(STOP_FOREGROUND_REMOVE)
                        stopSelfResult(startId)
                    }
                }
            }
        }
        return START_NOT_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        mainHandler.removeCallbacksAndMessages(null)
        executor.shutdownNow()
        super.onDestroy()
    }

    private fun runMark(link: String, moodleId: Long?) {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        if (token.isNullOrBlank()) {
            val alert = MarkAlerts.Alert(
                tone = MarkAlerts.Tone.ERROR,
                title = "Sign in required",
                subtitle = "Sign in to MoodleMark before marking attendance.",
            )
            MarkStateRepository.setError(alert, unauthorized = true)
            Notifications.showResult(this, resultNotifIds.incrementAndGet(), alert)
            return
        }

        var finalResult: MarkResult? = null
        var completedAccounts = 0
        try {
            Api.markStream(server, token, link, moodleId) { event ->
                when (event.name) {
                    "step" -> {
                        val step = try {
                            ApiParsers.parseMarkStep(event.data)
                        } catch (_: Exception) {
                            null
                        }
                        if (step != null) {
                            val baseLabel = MarkAlerts.humanStep(step.step, step.detail)
                            val label = if (step.moodleName.isNotBlank()) {
                                "${step.moodleName}: $baseLabel"
                            } else {
                                baseLabel
                            }
                            MarkStateRepository.setMarking(link, label)
                            updateProgress(label)
                        }
                    }
                    "account_result" -> {
                        val ar = try {
                            ApiParsers.parseMarkResult(event.data)
                        } catch (_: Exception) {
                            null
                        }
                        if (ar != null) {
                            completedAccounts++
                            val name = ar.moodleName.ifBlank { "Account $completedAccounts" }
                            val status = MarkAlerts.shortHistoryTitle(ar)
                            val label = "$name: $status"
                            MarkStateRepository.setMarking(link, label)
                            updateProgress(label)
                        }
                    }
                    "result" -> {
                        finalResult = try {
                            ApiParsers.parseMarkResult(event.data)
                        } catch (_: Exception) {
                            null
                        }
                    }
                }
            }
        } catch (e: ApiException) {
            if (e.isUnauthorized) {
                Prefs.clearAccount(this)
                val alert = MarkAlerts.Alert(
                    tone = MarkAlerts.Tone.ERROR,
                    title = "Session expired",
                    subtitle = getString(R.string.error_session_expired),
                )
                MarkStateRepository.setError(alert, unauthorized = true)
                Notifications.showResult(this, resultNotifIds.incrementAndGet(), alert)
                return
            }
            val alert = MarkAlerts.fromApiError(e.errorCode, e.message)
            MarkStateRepository.setError(alert)
            Notifications.showResult(this, resultNotifIds.incrementAndGet(), alert)
            return
        } catch (e: Exception) {
            val alert = MarkAlerts.Alert(
                tone = MarkAlerts.Tone.ERROR,
                title = "Attendance not marked",
                subtitle = e.message?.ifBlank { null } ?: "Network error while contacting server.",
                action = MarkAlerts.RecoveryAction.SCAN_AGAIN,
            )
            MarkStateRepository.setError(alert)
            Notifications.showResult(this, resultNotifIds.incrementAndGet(), alert)
            return
        }

        val result = finalResult
        if (result == null) {
            val alert = MarkAlerts.Alert(
                tone = MarkAlerts.Tone.ERROR,
                title = "Attendance not marked",
                subtitle = "Connection closed before confirmation arrived. Check recent activity.",
                action = MarkAlerts.RecoveryAction.SCAN_AGAIN,
            )
            MarkStateRepository.setError(alert)
            Notifications.showResult(this, resultNotifIds.incrementAndGet(), alert)
            return
        }

        val alert = MarkAlerts.fromResult(result)
        MarkStateRepository.setFinished(result, alert)
        Notifications.showResult(this, resultNotifIds.incrementAndGet(), alert)
    }

    private fun updateProgress(text: String) {
        val manager = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        try {
            manager.notify(
                PROGRESS_NOTIF_ID,
                Notifications.progress(this, getString(R.string.marking_title), text),
            )
        } catch (_: SecurityException) {
            // Notifications permission not granted.
        }
    }
}
