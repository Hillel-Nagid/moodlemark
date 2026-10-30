package com.moodlemark.app

import android.app.NotificationManager
import android.app.Service
import android.content.Context
import android.content.Intent
import android.os.IBinder
import org.json.JSONObject
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger

/**
 * Foreground service that streams a mark request from the moodlemark server
 * and turns every step into a live notification, ending with a high-priority
 * result notification (confirmed / timed out / failed).
 *
 * It runs as a foreground service so the flow survives the QR-scanner app
 * being in front and the phone being locked: the whole exchange must finish
 * inside the attendance link's short TTL.
 */
class MarkService : Service() {

    companion object {
        const val EXTRA_LINK = "link"

        /** Result notifications get their own id so stopForeground(REMOVE)
         *  (which clears the progress id) cannot remove them. */
        private const val RESULT_ID_OFFSET = 100_000

        fun start(context: Context, link: String) {
            val intent = Intent(context, MarkService::class.java).apply {
                putExtra(EXTRA_LINK, link)
            }
            context.startForegroundService(intent)
        }
    }

    private lateinit var executor: ExecutorService
    private val notificationIds = AtomicInteger(1000)

    override fun onCreate() {
        super.onCreate()
        executor = Executors.newSingleThreadExecutor()
        Notifications.ensureChannels(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val link = intent?.getStringExtra(EXTRA_LINK)
        if (link.isNullOrBlank()) {
            stopSelf()
            return START_NOT_STICKY
        }
        val notifId = notificationIds.incrementAndGet()
        startForeground(notifId,
            Notifications.progress(this, getString(R.string.marking_started), "Contacting the server…"))
        executor.execute { runMark(link, notifId) }
        return START_NOT_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        executor.shutdownNow()
        super.onDestroy()
    }

    private fun runMark(link: String, notifId: Int) {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        if (server.isNullOrBlank()) {
            finish(notifId, success = false, timeout = false,
                title = "Attendance not marked", text = getString(R.string.no_server_configured))
            return
        }
        if (token.isNullOrBlank()) {
            finish(notifId, success = false, timeout = false,
                title = "Attendance not marked", text = getString(R.string.not_logged_in))
            return
        }

        var result: JSONObject? = null
        var sawManualFallback = false
        try {
            Api.markStream(server, token, link) { event ->
                when (event.name) {
                    "step" -> {
                        val step = JSONObject(event.data)
                        if (step.optString("phase") == "verify" &&
                            step.optString("status") == "warn"
                        ) {
                            sawManualFallback = true
                        }
                        val message = step.optString("message")
                        if (message.isNotBlank()) {
                            val manager =
                                getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
                            manager.notify(
                                notifId,
                                Notifications.progress(
                                    this, getString(R.string.marking_started), message))
                            }
                    }
                    "result" -> result = try {
                        JSONObject(event.data)
                    } catch (_: Exception) {
                        null
                    }
                }
            }
        } catch (e: Exception) {
            finish(notifId, success = false, timeout = false,
                title = "Attendance not marked", text = e.message ?: "unknown error")
            return
        }

        val r = result
        val status = r?.optString("status")
        if (status.isNullOrBlank()) {
            finish(notifId, success = false, timeout = false,
                title = "Attendance not marked",
                text = "the server closed the stream without a result")
            return
        }
        val success = status == "confirmed"
        val timeout = status == "timeout"
        val title = when (status) {
            "confirmed" -> "Attendance confirmed"
            "timeout" -> "Attendance window timed out"
            else -> "Attendance not marked"
        }
        val text = when (status) {
            "confirmed" -> {
                val method = r.optString("method", "auto")
                val ms = r.optLong("total_ms", 0)
                val via = if (sawManualFallback) " (via the manual form fallback)" else ""
                "Marked present ($method) in ${ms}ms$via"
            }
            "timeout" -> "The window closed before the attendance could be recorded."
            else -> r.optString("detail", "could not confirm attendance")
        }
        finish(notifId, success = success, timeout = timeout, title = title, text = text)
    }

    private fun finish(notifId: Int, success: Boolean, timeout: Boolean, title: String, text: String) {
        Prefs.setLastResult(this, "$title — $text")
        stopForeground(STOP_FOREGROUND_REMOVE)
        Notifications.showResult(this, notifId + RESULT_ID_OFFSET, success, timeout, title, text)
        stopSelf()
    }
}
