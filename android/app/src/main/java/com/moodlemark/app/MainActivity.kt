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

        binding.loginButton.setOnClickListener { doLogin() }
        binding.logoutButton.setOnClickListener { doLogout() }
        binding.warmButton.setOnClickListener { doWarm() }
        binding.markButton.setOnClickListener { onMarkClicked() }
        binding.addMoodleButton.setOnClickListener { doAddMoodle() }

        refreshAccountUi()
        refreshMoodles()
        maybeHandleSharedLink(intent)
        showLastResult()
    }

    override fun onResume() {
        super.onResume()
        refreshMoodles()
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
        if (server.isNullOrBlank() || token.isNullOrBlank()) {
            binding.warmStatus.text = getString(R.string.not_logged_in)
            return
        }
        val moodleUrl = selectedMoodleUrl()
        if (moodleUrl == null) {
            binding.warmStatus.text = getString(R.string.warm_none)
            return
        }
        Prefs.setLastMoodle(this, moodleUrl)
        binding.warmButton.isEnabled = false
        binding.warmStatus.text = "Warming…"
        lifecycleScope.launch {
            try {
                val info = withContext(Dispatchers.IO) { Api.warm(server, token, moodleUrl) }
                val state = info.optString("state")
                binding.warmStatus.text = when (state) {
                    "warm", "rewarmed" ->
                        "Session warm ($state) — opening the link will be one round trip."
                    else ->
                        "Logged in fresh ($state) in ${info.optLong("login_latency_ms", 0)}ms — session is warm now."
                }
            } catch (e: Exception) {
                binding.warmStatus.text = "Warm failed: ${e.message}"
            } finally {
                binding.warmButton.isEnabled = true
            }
        }
    }

    /** Registers a new Moodle (or updates its credentials) from the phone. */
    private fun doAddMoodle() {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        if (server.isNullOrBlank() || token.isNullOrBlank()) {
            binding.warmStatus.text = getString(R.string.not_logged_in)
            return
        }
        val url = Api.normalizeUrl(binding.newMoodleUrl.text?.toString() ?: "")
        val moodleEmail = binding.newMoodleEmail.text?.toString()?.trim() ?: ""
        val moodlePassword = binding.newMoodlePassword.text?.toString() ?: ""
        if (url.isEmpty() || moodleEmail.isEmpty() || moodlePassword.isEmpty()) {
            Toast.makeText(this, R.string.all_fields_required, Toast.LENGTH_SHORT).show()
            return
        }
        binding.addMoodleButton.isEnabled = false
        binding.warmStatus.text = "Adding Moodle…"
        lifecycleScope.launch {
            try {
                val moodle = withContext(Dispatchers.IO) {
                    Api.addMoodle(server, token, url, "Added from app")
                }
                withContext(Dispatchers.IO) {
                    Api.putCredential(server, token, moodle.getLong("id"), moodleEmail, moodlePassword)
                }
                binding.newMoodlePassword.setText("")
                Prefs.setLastMoodle(this@MainActivity, url)
                binding.warmStatus.text = getString(R.string.add_moodle_done)
                refreshMoodles()
            } catch (e: Exception) {
                binding.warmStatus.text = getString(R.string.add_moodle_failed, e.message)
            } finally {
                binding.addMoodleButton.isEnabled = true
            }
        }
    }

    /** Shows the user's registered Moodles as a selectable list. */
    private fun refreshMoodles() {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        if (server.isNullOrBlank() || token.isNullOrBlank()) {
            binding.moodleGroup.removeAllViews()
            binding.moodleList.visibility = View.VISIBLE
            binding.moodleList.text = getString(R.string.moodle_list_placeholder)
            binding.warmButton.isEnabled = false
            return
        }
        lifecycleScope.launch {
            try {
                val arr = withContext(Dispatchers.IO) { Api.listMoodles(server, token) }
                buildMoodleChoices(arr)
            } catch (_: Exception) {
                // list refresh is best-effort; login errors surface elsewhere
            }
        }
    }

    /** Builds one radio button per Moodle the user has credentials on. */
    private fun buildMoodleChoices(arr: org.json.JSONArray) {
        val group = binding.moodleGroup
        group.removeAllViews()
        val lastSelected = Prefs.lastMoodle(this)
        var firstId = -1
        var selectedId = -1
        var warmable = 0
        for (i in 0 until arr.length()) {
            val m = arr.getJSONObject(i)
            if (!m.optBoolean("has_credentials")) {
                continue
            }
            warmable++
            val url = m.optString("url")
            val rb = android.widget.RadioButton(this).apply {
                text = url
                id = View.generateViewId()
                tag = url
            }
            group.addView(rb)
            if (firstId == -1) firstId = rb.id
            if (url == lastSelected) selectedId = rb.id
        }
        if (warmable == 0) {
            binding.moodleList.visibility = View.VISIBLE
            binding.moodleList.text = getString(R.string.moodle_list_empty)
            binding.warmButton.isEnabled = false
        } else {
            binding.moodleList.visibility = View.GONE
            group.check(if (selectedId != -1) selectedId else firstId)
            binding.warmButton.isEnabled = true
        }
    }

    private fun selectedMoodleUrl(): String? {
        val id = binding.moodleGroup.checkedRadioButtonId
        if (id == -1) {
            return null
        }
        return binding.moodleGroup.findViewById<android.widget.RadioButton>(id)?.tag as? String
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
