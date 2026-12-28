package com.moodlemark.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.os.Build
import androidx.core.app.NotificationCompat

/** Notification channels, live progress notice, and tappable outcome alerts. */
object Notifications {

    const val CHANNEL_PROGRESS = "attendance_progress"
    const val CHANNEL_RESULTS = "attendance_results"

    fun ensureChannels(context: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.createNotificationChannel(
            NotificationChannel(
                CHANNEL_PROGRESS,
                "Marking in progress",
                NotificationManager.IMPORTANCE_LOW,
            ).apply {
                description = "Live status while marking attendance"
                setShowBadge(false)
            }
        )
        manager.createNotificationChannel(
            NotificationChannel(
                CHANNEL_RESULTS,
                "Attendance confirmations",
                NotificationManager.IMPORTANCE_HIGH,
            ).apply {
                description = "Confirmation or warning when attendance finishes"
            }
        )
    }

    private fun openAppIntent(context: Context): PendingIntent {
        val intent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        return PendingIntent.getActivity(
            context,
            0,
            intent,
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
    }

    fun progress(context: Context, title: String, text: String): Notification =
        NotificationCompat.Builder(context, CHANNEL_PROGRESS)
            .setSmallIcon(R.drawable.ic_stat_check)
            .setContentTitle(title)
            .setContentText(text)
            .setContentIntent(openAppIntent(context))
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .build()

    fun showResult(context: Context, id: Int, alert: MarkAlerts.Alert) {
        val icon = if (alert.isSuccess) R.drawable.ic_stat_check else R.drawable.ic_stat_warn
        val builder = NotificationCompat.Builder(context, CHANNEL_RESULTS)
            .setSmallIcon(icon)
            .setContentTitle(alert.title)
            .setContentText(alert.subtitle)
            .setStyle(NotificationCompat.BigTextStyle().bigText(alert.subtitle))
            .setContentIntent(openAppIntent(context))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setCategory(
                if (alert.isWarning) NotificationCompat.CATEGORY_REMINDER
                else NotificationCompat.CATEGORY_EVENT
            )
            .setAutoCancel(true)

        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        try {
            manager.notify(id, builder.build())
        } catch (_: SecurityException) {
            // POST_NOTIFICATIONS not granted; in-app live banner still displays the outcome.
        }
    }
}
