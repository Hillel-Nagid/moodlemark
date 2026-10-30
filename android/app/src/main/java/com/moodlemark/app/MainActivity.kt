package com.moodlemark.app

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.view.View
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import com.moodlemark.app.databinding.ActivityMainBinding
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Setup and control screen: server + email+password login, session warm and
 * manual mark. Shared QR links arrive here too (ACTION_SEND) and are
 * forwarded straight to the mark service.
 */
class MainActivity : AppCompatActivity() {

    private lateinit var binding: ActivityMainBinding

    private val notifPermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            if (!granted) {
                Toast.makeText(this, R.string.notifications_needed, Toast.LENGTH_LONG).show()
            }
        }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        binding = ActivityMainBinding.inflate(layoutInflater)
        setContentView(binding.root)
        Notifications.ensureChannels(this)
        askForNotificationPermission()

        binding.serverUrl.setText(Prefs.serverUrl(this) ?: "")
        binding.email.setText(Prefs.email(this) ?: "")
        binding.moodleUrl.setText(Prefs.moodleUrl(this) ?: "")

        binding.loginButton.setOnClickListener { doLogin() }
        binding.logoutButton.setOnClickListener { doLogout() }
        binding.warmButton.setOnClickListener { doWarm() }
        binding.markButton.setOnClickListener { onMarkClicked() }

        refreshAccountUi()
        maybeHandleSharedLink(intent)
        showLastResult()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        maybeHandleSharedLink(intent)
        showLastResult()
    }

    private fun askForNotificationPermission() {
        if (Build.VERSION.SDK_INT >= 33 &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS) !=
            PackageManager.PERMISSION_GRANTED
        ) {
            notifPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
    }

    /** QR scanners share the scanned link (ACTION_SEND, text/plain). */
    private fun maybeHandleSharedLink(intent: Intent?) {
        if (intent?.action != Intent.ACTION_SEND) {
            return
        }
        val shared = intent.getStringExtra(Intent.EXTRA_TEXT)
            ?: intent.getStringExtra(Intent.EXTRA_SUBJECT)
        val link = Links.firstUrl(shared)
        if (link == null) {
            Toast.makeText(this, R.string.link_required, Toast.LENGTH_SHORT).show()
            return
        }
        if (Prefs.token(this).isNullOrBlank() || Prefs.serverUrl(this).isNullOrBlank()) {
            binding.linkInput.setText(link)
            Toast.makeText(this, R.string.share_no_account, Toast.LENGTH_LONG).show()
            return
        }
        MarkService.start(this, link)
        Toast.makeText(this, R.string.marking_started, Toast.LENGTH_SHORT).show()
    }

    private fun onMarkClicked() {
        val link = binding.linkInput.text?.toString()?.trim()
        if (link.isNullOrBlank()) {
            Toast.makeText(this, R.string.link_required, Toast.LENGTH_SHORT).show()
            return
        }
        if (Prefs.token(this).isNullOrBlank()) {
            Toast.makeText(this, R.string.not_logged_in, Toast.LENGTH_SHORT).show()
            return
        }
        MarkService.start(this, link)
    }

    private fun doLogin() {
        val server = Api.normalizeUrl(binding.serverUrl.text?.toString() ?: "")
        val email = binding.email.text?.toString()?.trim() ?: ""
        val password = binding.password.text?.toString() ?: ""
        if (server.isEmpty() || email.isEmpty() || password.isEmpty()) {
            binding.loginStatus.text = getString(R.string.login_failed, "all fields are required")
            return
        }
        binding.loginButton.isEnabled = false
        binding.loginStatus.text = "Logging in…"
        lifecycleScope.launch {
            try {
                val token = withContext(Dispatchers.IO) { Api.login(server, email, password) }
                Prefs.setServerUrl(this@MainActivity, server)
                Prefs.setToken(this@MainActivity, token)
                Prefs.setEmail(this@MainActivity, email)
                refreshAccountUi()
                binding.loginStatus.text = getString(R.string.logged_in_as, email)
            } catch (e: Exception) {
                binding.loginStatus.text = getString(R.string.login_failed, e.message)
            } finally {
                binding.loginButton.isEnabled = true
            }
        }
    }

    private fun doLogout() {
        Prefs.setToken(this@MainActivity, null)
        refreshAccountUi()
    }

    private fun doWarm() {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        val moodleUrl = Api.normalizeUrl(binding.moodleUrl.text?.toString() ?: "")
        if (server.isNullOrBlank() || token.isNullOrBlank()) {
            binding.warmStatus.text = getString(R.string.not_logged_in)
            return
        }
        if (moodleUrl.isEmpty()) {
            binding.warmStatus.text = getString(R.string.link_required)
            return
        }
        Prefs.setMoodleUrl(this@MainActivity, moodleUrl)
        binding.warmButton.isEnabled = false
        binding.warmStatus.text = "Warming…"
        lifecycleScope.launch {
            try {
                val info = withContext(Dispatchers.IO) { Api.warm(server, token, moodleUrl) }
                val state = info.optString("state")
                val ms = info.optLong("login_latency_ms", 0)
                binding.warmStatus.text = when (state) {
                    "warm", "rewarmed" ->
                        "Warm: session ready (state: $state) — the link open will be one round trip."
                    else -> "Logged in fresh ($state) in ${ms}ms — session is warm now."
                }
            } catch (e: Exception) {
                binding.warmStatus.text = "Warm failed: ${e.message}"
            } finally {
                binding.warmButton.isEnabled = true
            }
        }
    }

    private fun refreshAccountUi() {
        val loggedIn = !Prefs.token(this@MainActivity).isNullOrBlank() &&
            !Prefs.serverUrl(this@MainActivity).isNullOrBlank()
        if (loggedIn) {
            binding.serverUrlLayout.visibility = View.GONE
            binding.emailLayout.visibility = View.GONE
            binding.passwordLayout.visibility = View.GONE
            binding.loginButton.visibility = View.GONE
            binding.logoutButton.visibility = View.VISIBLE
            binding.loginStatus.text = getString(
                R.string.logged_in_as, Prefs.email(this@MainActivity) ?: "")
        } else {
            binding.serverUrlLayout.visibility = View.VISIBLE
            binding.emailLayout.visibility = View.VISIBLE
            binding.passwordLayout.visibility = View.VISIBLE
            binding.loginButton.visibility = View.VISIBLE
            binding.logoutButton.visibility = View.GONE
        }
    }

    private fun showLastResult() {
        val last = Prefs.lastResult(this)
        if (!last.isNullOrBlank()) {
            binding.lastResult.text = getString(R.string.last_result, last)
            binding.lastResult.visibility = View.VISIBLE
        }
    }
}
