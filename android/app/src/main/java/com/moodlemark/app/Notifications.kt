package com.moodlemark.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.os.Build
import androidx.core.app.NotificationCompat

/** Notification plumbing: channels, the live progress notice and results. */
object Notifications {

    const val CHANNEL_PROGRESS = "attendance_progress"
    const val CHANNEL_RESULTS = "attendance_results"

    fun ensureChannels(context: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) {
            return
        }
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.createNotificationChannel(
            NotificationChannel(CHANNEL_PROGRESS,
                "Marking in progress", NotificationManager.IMPORTANCE_LOW).apply {
                description = "Live progress while marking attendance"
                setShowBadge(false)
            })
        manager.createNotificationChannel(
            NotificationChannel(CHANNEL_RESULTS,
                "Attendance results", NotificationManager.IMPORTANCE_HIGH).apply {
                description = "The outcome of an attendance mark"
            })
    }

    /** The ongoing foreground notice, updated live with each streamed step. */
    fun progress(context: Context, title: String, text: String): Notification =
        NotificationCompat.Builder(context, CHANNEL_PROGRESS)
            .setSmallIcon(R.drawable.ic_stat_check)
            .setContentTitle(title)
            .setContentText(text)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .build()

    /** The final outcome notification. */
    fun showResult(context: Context, id: Int, success: Boolean, timeout: Boolean, title: String, text: String) {
        val icon = when {
            success -> R.drawable.ic_stat_check
            else -> R.drawable.ic_stat_warn
        }
        val builder = NotificationCompat.Builder(context, CHANNEL_RESULTS)
            .setSmallIcon(icon)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setCategory(NotificationCompat.CATEGORY_EVENT)
            .setAutoCancel(true)
        if (timeout) {
            builder.setCategory(NotificationCompat.CATEGORY_REMINDER)
        }
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        try {
            manager.notify(id, builder.build())
        } catch (_: SecurityException) {
            // POST_NOTIFICATIONS not granted: the mark still completed.
        }
    }

    fun cancel(context: Context, id: Int) {
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.cancel(id)
    }
}
