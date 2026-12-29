package com.moodlemark.app

import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.core.content.FileProvider
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.security.MessageDigest
import java.util.Locale

/**
 * Pure update-policy evaluator + APK download/checksum/install helper.
 */
object AppUpdater {

    sealed class Decision {
        data object UpToDate : Decision()
        data class OptionalUpdate(val info: ApkUpdateInfo) : Decision()
        data class MandatoryUpdate(val info: ApkUpdateInfo) : Decision()
    }

    /** Evaluates server APK metadata against the installed [installedVersionCode]. */
    fun evaluate(info: ApkUpdateInfo, installedVersionCode: Int): Decision {
        if (!info.available || info.versionCode <= 0) {
            return Decision.UpToDate
        }
        if (info.minVersionCode > installedVersionCode) {
            return Decision.MandatoryUpdate(info)
        }
        if (info.versionCode > installedVersionCode) {
            return Decision.OptionalUpdate(info)
        }
        return Decision.UpToDate
    }

    fun resolveDownloadUrl(serverUrl: String, downloadUrl: String): String {
        val trimmed = downloadUrl.trim()
        if (trimmed.startsWith("https://") || trimmed.startsWith("http://")) {
            return trimmed
        }
        val base = Api.normalizeUrl(serverUrl)
        val path = when {
            trimmed.isEmpty() -> "/moodlemark.apk"
            trimmed.startsWith("/") -> trimmed
            else -> "/$trimmed"
        }
        return "$base$path"
    }

    fun formatBytes(bytes: Long): String {
        if (bytes <= 0L) return ""
        val mb = bytes / (1024.0 * 1024.0)
        return String.format(Locale.US, "%.1f MB", mb)
    }

    fun updatesDir(context: Context): File = File(context.cacheDir, "updates").apply { mkdirs() }

    /** Removes stale downloaded APKs once installed or abandoned. */
    fun cleanupOldUpdates(context: Context, installedVersionCode: Int) {
        val dir = File(context.cacheDir, "updates")
        if (!dir.isDirectory) return
        val files = dir.listFiles() ?: return
        for (f in files) {
            if (f.name.endsWith(".tmp")) {
                f.delete()
                continue
            }
            val code = Regex("""moodlemark-v(\d+)\.apk""").matchEntire(f.name)
                ?.groupValues?.getOrNull(1)?.toIntOrNull()
            if (code == null || code <= installedVersionCode) {
                f.delete()
            }
        }
    }

    /**
     * Downloads the APK from [serverUrl], verifies its SHA-256 digest against [info.sha256],
     * and returns the verified local APK file ready for installation via [FileProvider].
     */
    fun downloadAndVerify(
        context: Context,
        serverUrl: String,
        info: ApkUpdateInfo,
        onProgress: (bytesRead: Long, totalBytes: Long) -> Unit,
    ): File {
        val dir = updatesDir(context)
        val finalFile = File(dir, "moodlemark-v${info.versionCode}.apk")
        val expectedSha = info.sha256.trim().lowercase(Locale.US)

        // Reuse an already-downloaded file if its SHA-256 matches.
        if (finalFile.isFile && finalFile.length() > 0 && expectedSha.isNotEmpty()) {
            if (sha256Hex(finalFile) == expectedSha) {
                onProgress(finalFile.length(), finalFile.length())
                return finalFile
            }
            finalFile.delete()
        }

        val tmpFile = File(dir, "moodlemark-v${info.versionCode}.apk.tmp")
        tmpFile.delete()

        val url = resolveDownloadUrl(serverUrl, info.downloadUrl)
        val digest = MessageDigest.getInstance("SHA-256")
        try {
            Api.downloadStream(url) { inputStream, contentLength ->
                val expectedTotal = if (contentLength > 0L) contentLength else info.sizeBytes
                val buf = ByteArray(16 * 1024)
                var totalRead = 0L
                FileOutputStream(tmpFile).use { out ->
                    while (true) {
                        val n = inputStream.read(buf)
                        if (n <= 0) break
                        out.write(buf, 0, n)
                        digest.update(buf, 0, n)
                        totalRead += n
                        onProgress(totalRead, expectedTotal)
                    }
                    out.flush()
                }
            }

            val actualSha = digest.digest().joinToString("") { "%02x".format(it) }
            if (expectedSha.isNotEmpty() && actualSha != expectedSha) {
                tmpFile.delete()
                throw IOException("Downloaded APK failed integrity verification (SHA-256 mismatch).")
            }

            if (finalFile.exists()) finalFile.delete()
            if (!tmpFile.renameTo(finalFile)) {
                tmpFile.copyTo(finalFile, overwrite = true)
                tmpFile.delete()
            }
            return finalFile
        } catch (e: Exception) {
            tmpFile.delete()
            throw e
        }
    }

    fun canRequestPackageInstalls(context: Context): Boolean {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            context.packageManager.canRequestPackageInstalls()
        } else {
            true
        }
    }

    fun unknownSourcesSettingsIntent(context: Context): Intent {
        return Intent(
            Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
            Uri.parse("package:${context.packageName}"),
        )
    }

    fun installApkIntent(context: Context, apkFile: File): Intent {
        val uri = FileProvider.getUriForFile(
            context,
            "${context.packageName}.fileprovider",
            apkFile,
        )
        return Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, "application/vnd.android.package-archive")
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
    }

    private fun sha256Hex(file: File): String {
        val digest = MessageDigest.getInstance("SHA-256")
        file.inputStream().use { input ->
            val buf = ByteArray(16 * 1024)
            while (true) {
                val n = input.read(buf)
                if (n <= 0) break
                digest.update(buf, 0, n)
            }
        }
        return digest.digest().joinToString("") { "%02x".format(it) }
    }
}
