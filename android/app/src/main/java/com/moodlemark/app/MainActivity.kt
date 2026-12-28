package com.moodlemark.app

import android.Manifest
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.os.Build
import android.os.Bundle
import android.view.View
import android.view.inputmethod.EditorInfo
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.widget.ImageViewCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import androidx.recyclerview.widget.LinearLayoutManager
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.google.android.material.snackbar.Snackbar
import com.google.mlkit.vision.barcode.common.Barcode
import com.google.mlkit.vision.codescanner.GmsBarcodeScannerOptions
import com.google.mlkit.vision.codescanner.GmsBarcodeScanning
import com.moodlemark.app.databinding.ActivityMainBinding
import com.moodlemark.app.databinding.SheetManageMoodlesBinding
import com.moodlemark.app.databinding.SheetMoodleFormBinding
import com.moodlemark.app.databinding.SheetPasteLinkBinding
import com.moodlemark.app.databinding.SheetServerUrlBinding
import com.moodlemark.app.databinding.SheetSettingsBinding
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Single-activity MoodleMark v2 client:
 * - Welcome / Sign-In (with hidden Server URL sheet)
 * - First-Time Moodle Setup (when 0 Moodles connected)
 * - Daily Home Workspace (Scan QR, Paste link, Live confirmation banner,
 *   Active Moodle readiness strip, Recent Activity history)
 */
class MainActivity : AppCompatActivity() {

    private lateinit var binding: ActivityMainBinding
    private val historyAdapter = HistoryAdapter()

    private var isSignUpMode = false
    private var moodles: List<MoodleConnection> = emptyList()
    private var moodlesLoadedOnce = false
    private var lastFinishedMarkKey: String? = null

    private val notifPermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            updateNotificationBanner()
            if (granted) {
                showSnack("Notifications enabled.")
            }
        }

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        binding = ActivityMainBinding.inflate(layoutInflater)
        setContentView(binding.root)
        Notifications.ensureChannels(this)

        applyWindowInsets()
        setupAuthUi()
        setupOnboardingUi()
        setupHomeUi()
        observeMarkState()

        renderTopLevelScreen()
        if (Prefs.isSignedIn(this)) {
            refreshAllData()
        }
        handleIncomingIntent(intent)
    }

    override fun onResume() {
        super.onResume()
        updateNotificationBanner()
        if (Prefs.isSignedIn(this)) {
            refreshAllData()
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleIncomingIntent(intent)
    }

    private fun applyWindowInsets() {
        ViewCompat.setOnApplyWindowInsetsListener(binding.rootContainer) { view, insets ->
            val sys = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.ime())
            view.setPadding(sys.left, sys.top, sys.right, sys.bottom)
            insets
        }
    }

    // ==================== AUTH SETUP ====================

    private fun setupAuthUi() {
        binding.authEmailInput.setText(Prefs.email(this) ?: "")
        updateServerFooter()

        binding.authModeToggle.addOnButtonCheckedListener { _, checkedId, isChecked ->
            if (!isChecked) return@addOnButtonCheckedListener
            isSignUpMode = checkedId == R.id.modeSignUpBtn
            binding.authSubmitButton.text = getString(
                if (isSignUpMode) R.string.action_create_account else R.string.action_sign_in
            )
            binding.authPasswordLayout.helperText = if (isSignUpMode) {
                getString(R.string.password_helper_signup)
            } else {
                null
            }
            hideAuthError()
        }

        binding.authPasswordInput.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_DONE) {
                submitAuth()
                true
            } else {
                false
            }
        }
        binding.authSubmitButton.setOnClickListener { submitAuth() }
        binding.authChangeServerButton.setOnClickListener { showServerUrlSheet() }
    }

    private fun updateServerFooter() {
        val host = MoodleConnection.hostOf(Prefs.serverUrl(this)).ifBlank { Prefs.serverUrl(this) }
        binding.authServerLabel.text = getString(R.string.server_footer_label, host)
    }

    private fun submitAuth() {
        val email = binding.authEmailInput.text?.toString()?.trim().orEmpty()
        val password = binding.authPasswordInput.text?.toString().orEmpty()
        if (email.isEmpty() || password.isEmpty()) {
            showAuthError(getString(R.string.error_fill_credentials))
            return
        }
        if (isSignUpMode && password.length < 8) {
            showAuthError(getString(R.string.error_password_short))
            return
        }

        hideAuthError()
        setAuthLoading(true)
        val server = Prefs.serverUrl(this)

        lifecycleScope.launch {
            try {
                val session = withContext(Dispatchers.IO) {
                    if (isSignUpMode) Api.register(server, email, password)
                    else Api.login(server, email, password)
                }
                Prefs.setToken(this@MainActivity, session.token)
                Prefs.setEmail(this@MainActivity, session.email.ifBlank { email })
                binding.authPasswordInput.setText("")
                moodlesLoadedOnce = false
                refreshAllData()
            } catch (e: Exception) {
                showAuthError(e.message ?: "Authentication failed")
            } finally {
                setAuthLoading(false)
            }
        }
    }

    private fun setAuthLoading(loading: Boolean) {
        binding.authSubmitButton.isEnabled = !loading
        binding.authSubmitButton.text = if (loading) "" else getString(
            if (isSignUpMode) R.string.action_create_account else R.string.action_sign_in
        )
        binding.authProgress.visibility = if (loading) View.VISIBLE else View.GONE
        binding.modeSignInBtn.isEnabled = !loading
        binding.modeSignUpBtn.isEnabled = !loading
    }

    private fun showAuthError(msg: String) {
        binding.authErrorText.text = msg
        binding.authErrorText.visibility = View.VISIBLE
    }

    private fun hideAuthError() {
        binding.authErrorText.visibility = View.GONE
    }

    // ==================== FIRST-TIME MOODLE SETUP ====================

    private fun setupOnboardingUi() {
        binding.onboardingToolbar.inflateMenu(R.menu.menu_top_bar)
        binding.onboardingToolbar.setOnMenuItemClickListener { item ->
            if (item.itemId == R.id.action_settings) {
                showSettingsSheet()
                true
            } else {
                false
            }
        }
        binding.setupMoodlePassword.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_DONE) {
                submitOnboardingMoodle()
                true
            } else {
                false
            }
        }
        binding.setupSubmitButton.setOnClickListener { submitOnboardingMoodle() }
    }

    private fun submitOnboardingMoodle() {
        val url = Api.normalizeUrl(binding.setupMoodleUrl.text?.toString().orEmpty())
        val name = binding.setupMoodleName.text?.toString()?.trim().orEmpty()
        val email = binding.setupMoodleEmail.text?.toString()?.trim().orEmpty()
        val password = binding.setupMoodlePassword.text?.toString().orEmpty()

        if (url.isEmpty() || email.isEmpty() || password.isEmpty()) {
            showSetupError(getString(R.string.error_moodle_fields_required))
            return
        }
        if (!Api.isValidHttpUrl(url)) {
            showSetupError(getString(R.string.error_invalid_url))
            return
        }

        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        if (token.isNullOrBlank()) {
            handleUnauthorized()
            return
        }
        binding.setupErrorText.visibility = View.GONE
        setSetupLoading(true)

        lifecycleScope.launch {
            try {
                val created = withContext(Dispatchers.IO) {
                    Api.addMoodle(server, token, url, name.ifBlank { null }, email, password)
                }
                binding.setupMoodlePassword.setText("")
                Prefs.setSelectedMoodleId(this@MainActivity, created.id)
                moodles = listOf(created)
                moodlesLoadedOnce = true
                renderTopLevelScreen()
                renderActiveMoodle()
                refreshHistory()
                consumePendingShareIfReady()
            } catch (e: ApiException) {
                if (e.isUnauthorized) {
                    handleUnauthorized()
                } else {
                    showSetupError(e.message)
                }
            } catch (e: Exception) {
                showSetupError(e.message ?: "Could not connect Moodle")
            } finally {
                setSetupLoading(false)
            }
        }
    }

    private fun setSetupLoading(loading: Boolean) {
        binding.setupSubmitButton.isEnabled = !loading
        binding.setupSubmitButton.text = if (loading) "" else getString(R.string.action_connect_verify)
        binding.setupProgress.visibility = if (loading) View.VISIBLE else View.GONE
    }

    private fun showSetupError(msg: String) {
        binding.setupErrorText.text = msg
        binding.setupErrorText.visibility = View.VISIBLE
    }

    // ==================== DAILY HOME WORKSPACE ====================

    private fun setupHomeUi() {
        binding.homeToolbar.inflateMenu(R.menu.menu_top_bar)
        binding.homeToolbar.setOnMenuItemClickListener { item ->
            if (item.itemId == R.id.action_settings) {
                showSettingsSheet()
                true
            } else {
                false
            }
        }

        binding.notifEnableBtn.setOnClickListener { requestNotificationsIfNeeded() }
        binding.notifDismissBtn.setOnClickListener {
            Prefs.setNotifBannerDismissed(this, true)
            binding.notifBannerCard.visibility = View.GONE
        }

        binding.markResultDismiss.setOnClickListener { MarkStateRepository.clear() }
        binding.scanQrButton.setOnClickListener { launchQrScanner() }
        binding.pasteLinkButton.setOnClickListener { showPasteLinkSheet() }
        binding.activeMoodleCard.setOnClickListener { showManageMoodlesSheet() }
        binding.prepareButton.setOnClickListener { prepareActiveMoodle() }
        binding.refreshHistoryButton.setOnClickListener { refreshAllData() }

        binding.historyRecycler.layoutManager = LinearLayoutManager(this)
        binding.historyRecycler.adapter = historyAdapter
    }

    private fun observeMarkState() {
        lifecycleScope.launch {
            repeatOnLifecycle(Lifecycle.State.STARTED) {
                MarkStateRepository.state.collect { state ->
                    renderMarkState(state)
                }
            }
        }
    }

    private fun renderMarkState(state: MarkUiState) {
        when (state) {
            is MarkUiState.Idle -> {
                binding.markingProgressCard.visibility = View.GONE
                binding.markResultBanner.visibility = View.GONE
            }
            is MarkUiState.Marking -> {
                binding.markingProgressCard.visibility = View.VISIBLE
                binding.markResultBanner.visibility = View.GONE
                binding.markingStepText.text = state.stepText
            }
            is MarkUiState.Finished -> {
                binding.markingProgressCard.visibility = View.GONE
                renderOutcomeBanner(state.alert)
                val key = "${state.result.id}:${state.result.createdAt}:${state.result.code}"
                if (key != lastFinishedMarkKey) {
                    lastFinishedMarkKey = key
                    if (Prefs.isSignedIn(this)) {
                        refreshHistory()
                        refreshMoodles()
                    }
                }
            }
            is MarkUiState.Error -> {
                binding.markingProgressCard.visibility = View.GONE
                if (state.unauthorized) {
                    handleUnauthorized()
                } else {
                    renderOutcomeBanner(state.alert)
                }
            }
        }
    }

    private fun renderOutcomeBanner(alert: MarkAlerts.Alert) {
        val (iconRes, fgRes, bgRes) = when (alert.tone) {
            MarkAlerts.Tone.SUCCESS -> Triple(R.drawable.ic_check_circle, R.color.status_ok_fg, R.color.status_ok_bg)
            MarkAlerts.Tone.WARNING -> Triple(R.drawable.ic_schedule, R.color.status_warn_fg, R.color.status_warn_bg)
            MarkAlerts.Tone.ERROR -> Triple(R.drawable.ic_error_outline, R.color.status_err_fg, R.color.status_err_bg)
        }
        val fg = ContextCompat.getColor(this, fgRes)
        val bg = ContextCompat.getColor(this, bgRes)

        binding.markResultBanner.visibility = View.VISIBLE
        binding.markResultBanner.backgroundTintList = ColorStateList.valueOf(bg)
        binding.markResultIcon.setImageResource(iconRes)
        ImageViewCompat.setImageTintList(binding.markResultIcon, ColorStateList.valueOf(fg))
        ImageViewCompat.setImageTintList(binding.markResultDismiss, ColorStateList.valueOf(fg))

        binding.markResultTitle.text = alert.title
        binding.markResultTitle.setTextColor(fg)
        binding.markResultSubtitle.text = alert.subtitle
        binding.markResultSubtitle.setTextColor(fg)

        when (alert.action) {
            MarkAlerts.RecoveryAction.NONE -> {
                binding.markResultActionBtn.visibility = View.GONE
            }
            MarkAlerts.RecoveryAction.SCAN_AGAIN -> {
                binding.markResultActionBtn.visibility = View.VISIBLE
                binding.markResultActionBtn.text = getString(R.string.action_scan_again)
                binding.markResultActionBtn.setOnClickListener { launchQrScanner() }
            }
            MarkAlerts.RecoveryAction.UPDATE_CREDENTIALS -> {
                binding.markResultActionBtn.visibility = View.VISIBLE
                binding.markResultActionBtn.text = getString(R.string.action_update_credentials)
                binding.markResultActionBtn.setOnClickListener {
                    val active = activeMoodle()
                    if (active != null) showMoodleFormSheet(editing = active)
                    else showManageMoodlesSheet()
                }
            }
            MarkAlerts.RecoveryAction.ADD_MOODLE -> {
                binding.markResultActionBtn.visibility = View.VISIBLE
                binding.markResultActionBtn.text = getString(R.string.action_add_moodle)
                binding.markResultActionBtn.setOnClickListener { showMoodleFormSheet(editing = null) }
            }
        }
    }

    private fun renderTopLevelScreen() {
        val signedIn = Prefs.isSignedIn(this)
        when {
            !signedIn -> {
                binding.authContainer.visibility = View.VISIBLE
                binding.onboardingContainer.visibility = View.GONE
                binding.homeContainer.visibility = View.GONE
                updateServerFooter()
            }
            moodlesLoadedOnce && moodles.isEmpty() -> {
                binding.authContainer.visibility = View.GONE
                binding.onboardingContainer.visibility = View.VISIBLE
                binding.homeContainer.visibility = View.GONE
            }
            else -> {
                binding.authContainer.visibility = View.GONE
                binding.onboardingContainer.visibility = View.GONE
                binding.homeContainer.visibility = View.VISIBLE
                updateNotificationBanner()
                renderActiveMoodle()
            }
        }
    }

    private fun activeMoodle(): MoodleConnection? {
        if (moodles.isEmpty()) return null
        val savedId = Prefs.selectedMoodleId(this)
        return moodles.firstOrNull { it.id == savedId } ?: moodles.first().also {
            Prefs.setSelectedMoodleId(this, it.id)
        }
    }

    private fun renderActiveMoodle() {
        val active = activeMoodle()
        if (active == null) {
            binding.activeMoodleCard.visibility = View.GONE
            return
        }
        binding.activeMoodleCard.visibility = View.VISIBLE
        binding.activeMoodleName.text = active.displayName
        binding.activeMoodleEmail.text = active.moodleEmail.ifBlank { MoodleConnection.hostOf(active.url) }
        binding.moodleManageHint.text = if (moodles.size > 1) {
            getString(R.string.manage_moodles_count, moodles.size)
        } else {
            getString(R.string.manage_moodles_hint)
        }

        val (statusText, fgRes, bgRes) = when {
            active.isReady -> {
                val ago = TimeFormat.formatRelative(active.warmedAt)
                val label = if (ago.isNotBlank()) getString(R.string.status_ready_ago, ago)
                else getString(R.string.status_ready)
                Triple(label, R.color.status_ok_fg, R.color.status_ok_bg)
            }
            active.hasError -> Triple(
                getString(R.string.status_needs_attention),
                R.color.status_warn_fg,
                R.color.status_warn_bg,
            )
            active.sessionState == "stale" -> Triple(
                getString(R.string.status_stale),
                R.color.status_warn_fg,
                R.color.status_warn_bg,
            )
            else -> Triple(
                getString(R.string.status_none),
                R.color.status_neutral_fg,
                R.color.status_neutral_bg,
            )
        }
        val fg = ContextCompat.getColor(this, fgRes)
        val bg = ContextCompat.getColor(this, bgRes)
        binding.activeMoodleStatusText.text = statusText
        binding.activeMoodleStatusText.setTextColor(fg)
        binding.activeMoodleStatusPill.backgroundTintList = ColorStateList.valueOf(bg)
        binding.activeMoodleStatusDot.backgroundTintList = ColorStateList.valueOf(fg)

        if (active.lastError.isNotBlank()) {
            binding.activeMoodleError.text = active.lastError
            binding.activeMoodleError.visibility = View.VISIBLE
        } else {
            binding.activeMoodleError.visibility = View.GONE
        }
    }

    private fun prepareActiveMoodle() {
        val active = activeMoodle() ?: return
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this) ?: return

        setPrepareLoading(true)
        lifecycleScope.launch {
            try {
                val warmed = withContext(Dispatchers.IO) { Api.warm(server, token, active.id) }
                val first = warmed.firstOrNull()
                if (first != null && first.error.isNotBlank()) {
                    showSnack(first.error)
                } else {
                    showSnack("Session ready for ${active.displayName}.")
                }
                refreshMoodles()
            } catch (e: ApiException) {
                if (e.isUnauthorized) handleUnauthorized()
                else showSnack(e.message)
            } catch (e: Exception) {
                showSnack(e.message ?: "Could not prepare session")
            } finally {
                setPrepareLoading(false)
            }
        }
    }

    private fun setPrepareLoading(loading: Boolean) {
        binding.prepareButton.isEnabled = !loading
        binding.prepareButton.text = if (loading) "" else getString(R.string.action_prepare)
        binding.prepareProgress.visibility = if (loading) View.VISIBLE else View.GONE
    }

    // ==================== DATA REFRESH ====================

    private fun refreshAllData() {
        refreshMoodles()
        refreshHistory()
    }

    private fun refreshMoodles() {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this) ?: return
        lifecycleScope.launch {
            try {
                val list = withContext(Dispatchers.IO) { Api.listMoodles(server, token) }
                moodles = list
                moodlesLoadedOnce = true
                renderTopLevelScreen()
                renderActiveMoodle()
                consumePendingShareIfReady()
            } catch (e: ApiException) {
                if (e.isUnauthorized) {
                    handleUnauthorized()
                }
            } catch (_: Exception) {
                // Keep last rendered state on transient network failure.
            }
        }
    }

    private fun refreshHistory() {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this) ?: return
        lifecycleScope.launch {
            try {
                val marks = withContext(Dispatchers.IO) { Api.getHistory(server, token, limit = 20) }
                historyAdapter.submitList(marks)
                binding.historyEmptyText.visibility = if (marks.isEmpty()) View.VISIBLE else View.GONE
                binding.historyRecycler.visibility = if (marks.isEmpty()) View.GONE else View.VISIBLE
            } catch (e: ApiException) {
                if (e.isUnauthorized) {
                    handleUnauthorized()
                }
            } catch (_: Exception) {
                // Non-fatal on transient offline state.
            }
        }
    }

    // ==================== QR SCANNING & SHARE INTENT ====================

    private fun launchQrScanner() {
        try {
            val options = GmsBarcodeScannerOptions.Builder()
                .setBarcodeFormats(Barcode.FORMAT_QR_CODE)
                .enableAutoZoom()
                .build()
            val scanner = GmsBarcodeScanning.getClient(this, options)
            scanner.startScan()
                .addOnSuccessListener { barcode ->
                    val raw = barcode.rawValue
                    val url = Links.firstUrl(raw)
                    if (url != null) {
                        startMark(url)
                    } else {
                        showSnack(getString(R.string.scanner_no_url))
                    }
                }
                .addOnFailureListener {
                    showSnack(getString(R.string.scanner_unavailable))
                    showPasteLinkSheet()
                }
        } catch (_: Exception) {
            showSnack(getString(R.string.scanner_unavailable))
            showPasteLinkSheet()
        }
    }

    private fun handleIncomingIntent(intent: Intent?) {
        if (intent?.action != Intent.ACTION_SEND) return
        val shared = intent.getStringExtra(Intent.EXTRA_TEXT)
            ?: intent.getStringExtra(Intent.EXTRA_SUBJECT)
        val link = Links.firstUrl(shared) ?: run {
            showSnack(getString(R.string.error_paste_valid_link))
            return
        }
        // Clear action so configuration changes don't re-trigger the same share.
        intent.action = Intent.ACTION_MAIN

        if (!Prefs.isSignedIn(this)) {
            Prefs.setPendingShareLink(this, link)
            showSnack(getString(R.string.share_saved_sign_in))
            return
        }
        if (moodlesLoadedOnce && moodles.isEmpty()) {
            Prefs.setPendingShareLink(this, link)
            showSnack("Connect your Moodle first — your shared link will mark automatically.")
            return
        }
        startMark(link)
    }

    private fun consumePendingShareIfReady() {
        val pending = Prefs.pendingShareLink(this) ?: return
        if (!Prefs.isSignedIn(this) || moodles.isEmpty()) return
        Prefs.setPendingShareLink(this, null)
        startMark(pending)
    }

    private fun startMark(link: String) {
        // Omit moodleId so the server matches the attendance URL against all connected Moodles.
        MarkService.start(this, link, null)
    }

    // ==================== BOTTOM SHEETS ====================

    private fun showPasteLinkSheet() {
        val dialog = BottomSheetDialog(this)
        val sb = SheetPasteLinkBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        fun submit() {
            val raw = sb.pasteLinkInput.text?.toString().orEmpty()
            val link = Links.firstUrl(raw)
            if (link == null) {
                sb.pasteErrorText.text = getString(R.string.error_paste_valid_link)
                sb.pasteErrorText.visibility = View.VISIBLE
                return
            }
            dialog.dismiss()
            startMark(link)
        }

        sb.pasteClipboardBtn.setOnClickListener {
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
            val clip = cm?.primaryClip
                ?.takeIf { it.itemCount > 0 }
                ?.getItemAt(0)
                ?.coerceToText(this)
                ?.toString()
            val link = Links.firstUrl(clip)
            if (link != null) {
                sb.pasteLinkInput.setText(link)
                sb.pasteLinkInput.setSelection(link.length)
                sb.pasteErrorText.visibility = View.GONE
            } else {
                sb.pasteErrorText.text = getString(R.string.clipboard_empty)
                sb.pasteErrorText.visibility = View.VISIBLE
            }
        }
        sb.pasteLinkInput.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_DONE) {
                submit()
                true
            } else {
                false
            }
        }
        sb.pasteSubmitBtn.setOnClickListener { submit() }
        dialog.show()
    }

    private fun showManageMoodlesSheet() {
        val dialog = BottomSheetDialog(this)
        val sb = SheetManageMoodlesBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        val adapter = MoodleManageAdapter(
            onSelect = { moodle ->
                Prefs.setSelectedMoodleId(this, moodle.id)
                renderActiveMoodle()
                dialog.dismiss()
            },
            onEdit = { moodle ->
                dialog.dismiss()
                showMoodleFormSheet(editing = moodle)
            },
            onClearSession = { moodle ->
                revokeMoodleSession(moodle, dialog)
            },
            onRemove = { moodle ->
                confirmRemoveMoodle(moodle, dialog)
            },
        )
        sb.manageMoodlesRecycler.layoutManager = LinearLayoutManager(this)
        sb.manageMoodlesRecycler.adapter = adapter
        adapter.submit(moodles, activeMoodle()?.id ?: -1L)

        sb.manageAddMoodleBtn.setOnClickListener {
            dialog.dismiss()
            showMoodleFormSheet(editing = null)
        }
        dialog.show()
    }

    private fun revokeMoodleSession(moodle: MoodleConnection, parentDialog: BottomSheetDialog) {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this) ?: return
        lifecycleScope.launch {
            try {
                withContext(Dispatchers.IO) { Api.revokeSession(server, token, moodle.id) }
                parentDialog.dismiss()
                showSnack(getString(R.string.session_cleared))
                refreshMoodles()
            } catch (e: ApiException) {
                if (e.isUnauthorized) {
                    parentDialog.dismiss()
                    handleUnauthorized()
                } else {
                    showSnack(e.message)
                }
            } catch (e: Exception) {
                showSnack(e.message ?: "Could not clear session")
            }
        }
    }

    private fun confirmRemoveMoodle(moodle: MoodleConnection, parentDialog: BottomSheetDialog) {
        MaterialAlertDialogBuilder(this)
            .setTitle(getString(R.string.confirm_remove_title, moodle.displayName))
            .setMessage(R.string.confirm_remove_body)
            .setNegativeButton(R.string.action_cancel, null)
            .setPositiveButton(R.string.action_remove) { _, _ ->
                val server = Prefs.serverUrl(this)
                val token = Prefs.token(this) ?: return@setPositiveButton
                lifecycleScope.launch {
                    try {
                        withContext(Dispatchers.IO) { Api.deleteMoodle(server, token, moodle.id) }
                        parentDialog.dismiss()
                        showSnack(getString(R.string.moodle_removed))
                        refreshMoodles()
                    } catch (e: ApiException) {
                        if (e.isUnauthorized) {
                            parentDialog.dismiss()
                            handleUnauthorized()
                        } else {
                            showSnack(e.message)
                        }
                    } catch (e: Exception) {
                        showSnack(e.message ?: "Could not remove Moodle")
                    }
                }
            }
            .show()
    }

    private fun showMoodleFormSheet(editing: MoodleConnection?) {
        val dialog = BottomSheetDialog(this)
        val sb = SheetMoodleFormBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        if (editing != null) {
            sb.moodleFormTitle.text = getString(R.string.edit_moodle_title)
            sb.formMoodleUrl.setText(editing.url)
            sb.formMoodleUrl.isEnabled = false
            sb.formMoodleUrlLayout.isEnabled = false
            sb.formMoodleName.setText(editing.name)
            sb.formMoodleEmail.setText(editing.moodleEmail)
            sb.formMoodlePasswordLayout.hint = getString(R.string.moodle_password_optional_hint)
            sb.formSubmitButton.text = getString(R.string.action_save_verify)
        } else {
            sb.moodleFormTitle.text = getString(R.string.add_moodle_title)
            sb.formSubmitButton.text = getString(R.string.action_connect_verify)
        }

        fun setLoading(loading: Boolean) {
            sb.formSubmitButton.isEnabled = !loading
            sb.formSubmitButton.text = if (loading) "" else getString(
                if (editing != null) R.string.action_save_verify else R.string.action_connect_verify
            )
            sb.formProgress.visibility = if (loading) View.VISIBLE else View.GONE
        }

        fun showErr(msg: String) {
            sb.formErrorText.text = msg
            sb.formErrorText.visibility = View.VISIBLE
        }

        sb.formSubmitButton.setOnClickListener {
            val url = Api.normalizeUrl(sb.formMoodleUrl.text?.toString().orEmpty())
            val name = sb.formMoodleName.text?.toString()?.trim().orEmpty()
            val email = sb.formMoodleEmail.text?.toString()?.trim().orEmpty()
            val password = sb.formMoodlePassword.text?.toString().orEmpty()

            if (editing == null) {
                if (url.isEmpty() || email.isEmpty() || password.isEmpty()) {
                    showErr(getString(R.string.error_moodle_fields_required))
                    return@setOnClickListener
                }
                if (!Api.isValidHttpUrl(url)) {
                    showErr(getString(R.string.error_invalid_url))
                    return@setOnClickListener
                }
            } else if (email.isEmpty()) {
                showErr("Enter your Moodle email or username.")
                return@setOnClickListener
            }

            val server = Prefs.serverUrl(this)
            val token = Prefs.token(this)
            if (token.isNullOrBlank()) {
                dialog.dismiss()
                handleUnauthorized()
                return@setOnClickListener
            }
            sb.formErrorText.visibility = View.GONE
            setLoading(true)

            lifecycleScope.launch {
                try {
                    val saved = withContext(Dispatchers.IO) {
                        if (editing == null) {
                            Api.addMoodle(server, token, url, name.ifBlank { null }, email, password)
                        } else {
                            Api.updateMoodle(
                                serverUrl = server,
                                token = token,
                                moodleId = editing.id,
                                name = name.ifBlank { null },
                                moodleEmail = email,
                                moodlePassword = password.ifBlank { null },
                            )
                        }
                    }
                    Prefs.setSelectedMoodleId(this@MainActivity, saved.id)
                    dialog.dismiss()
                    showSnack("${saved.displayName} connected and ready.")
                    refreshMoodles()
                } catch (e: ApiException) {
                    if (e.isUnauthorized) {
                        dialog.dismiss()
                        handleUnauthorized()
                    } else {
                        showErr(e.message)
                    }
                } catch (e: Exception) {
                    showErr(e.message ?: "Could not save Moodle")
                } finally {
                    setLoading(false)
                }
            }
        }
        dialog.show()
    }

    private fun showSettingsSheet() {
        val dialog = BottomSheetDialog(this)
        val sb = SheetSettingsBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        sb.settingsEmailText.text = Prefs.email(this) ?: "—"
        sb.settingsMoodlesSummary.text = when (moodles.size) {
            0 -> "None connected"
            1 -> moodles.first().displayName
            else -> "${moodles.size} connected"
        }
        sb.settingsNotificationsStatus.text = getString(
            if (areNotificationsGranted()) R.string.settings_notifications_on
            else R.string.settings_notifications_off
        )
        sb.settingsServerValue.text = Prefs.serverUrl(this)
        sb.settingsVersionText.text = getString(R.string.version_label, BuildConfig.VERSION_NAME)

        sb.settingsMoodlesRow.setOnClickListener {
            dialog.dismiss()
            if (moodles.isEmpty()) showMoodleFormSheet(editing = null)
            else showManageMoodlesSheet()
        }
        sb.settingsNotificationsRow.setOnClickListener {
            dialog.dismiss()
            requestNotificationsIfNeeded()
        }
        sb.settingsServerRow.setOnClickListener {
            dialog.dismiss()
            showServerUrlSheet()
        }
        sb.settingsSignOutBtn.setOnClickListener {
            dialog.dismiss()
            signOut()
        }
        dialog.show()
    }

    private fun showServerUrlSheet() {
        val dialog = BottomSheetDialog(this)
        val sb = SheetServerUrlBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        sb.serverUrlInput.setText(Prefs.serverUrl(this))

        sb.serverResetBtn.setOnClickListener {
            sb.serverUrlInput.setText(Prefs.DEFAULT_SERVER_URL)
            sb.serverUrlError.visibility = View.GONE
        }

        sb.serverSaveBtn.setOnClickListener {
            val raw = Api.normalizeUrl(sb.serverUrlInput.text?.toString().orEmpty())
            if (!Api.isValidHttpUrl(raw)) {
                sb.serverUrlError.text = getString(R.string.error_invalid_url)
                sb.serverUrlError.visibility = View.VISIBLE
                return@setOnClickListener
            }
            val changed = raw != Prefs.serverUrl(this)
            Prefs.setServerUrl(this, raw)
            updateServerFooter()
            dialog.dismiss()
            if (changed && Prefs.isSignedIn(this)) {
                signOut(callServer = false, message = "Server updated. Sign in to continue.")
            } else {
                showSnack("Server set to $raw")
            }
        }
        dialog.show()
    }

    // ==================== NOTIFICATIONS & SESSION LIFECYCLE ====================

    private fun areNotificationsGranted(): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return true
        return ContextCompat.checkSelfPermission(
            this,
            Manifest.permission.POST_NOTIFICATIONS,
        ) == PackageManager.PERMISSION_GRANTED
    }

    private fun updateNotificationBanner() {
        val show = Prefs.isSignedIn(this) &&
            moodles.isNotEmpty() &&
            !areNotificationsGranted() &&
            !Prefs.isNotifBannerDismissed(this)
        binding.notifBannerCard.visibility = if (show) View.VISIBLE else View.GONE
    }

    private fun requestNotificationsIfNeeded() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU && !areNotificationsGranted()) {
            notifPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            showSnack("Notifications are already enabled.")
        }
    }

    private fun signOut(callServer: Boolean = true, message: String? = null) {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        Prefs.clearAccount(this)
        MarkStateRepository.clear()
        moodles = emptyList()
        moodlesLoadedOnce = false
        historyAdapter.submitList(emptyList())
        renderTopLevelScreen()
        if (!message.isNullOrBlank()) {
            showAuthError(message)
        }
        if (callServer && !token.isNullOrBlank()) {
            lifecycleScope.launch(Dispatchers.IO) {
                Api.logout(server, token)
            }
        }
    }

    private fun handleUnauthorized() {
        signOut(callServer = false, message = getString(R.string.error_session_expired))
    }

    private fun showSnack(message: String) {
        Snackbar.make(binding.rootContainer, message, Snackbar.LENGTH_SHORT).show()
    }
}
