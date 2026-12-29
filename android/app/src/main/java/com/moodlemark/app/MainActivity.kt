package com.moodlemark.app

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.DialogInterface
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.os.Build
import android.os.Bundle
import android.view.Gravity
import android.view.View
import android.view.inputmethod.EditorInfo
import android.widget.LinearLayout
import android.widget.TextView
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AlertDialog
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
import com.google.android.material.button.MaterialButton
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.google.android.material.snackbar.Snackbar
import com.google.android.material.textfield.TextInputEditText
import com.google.android.material.textfield.TextInputLayout
import com.google.mlkit.vision.barcode.common.Barcode
import com.google.mlkit.vision.codescanner.GmsBarcodeScannerOptions
import com.google.mlkit.vision.codescanner.GmsBarcodeScanning
import com.moodlemark.app.databinding.ActivityMainBinding
import com.moodlemark.app.databinding.DialogAppUpdateBinding
import com.moodlemark.app.databinding.SheetAcceptShareBinding
import com.moodlemark.app.databinding.SheetManageMoodlesBinding
import com.moodlemark.app.databinding.SheetMoodleFormBinding
import com.moodlemark.app.databinding.SheetPasteLinkBinding
import com.moodlemark.app.databinding.SheetServerUrlBinding
import com.moodlemark.app.databinding.SheetSettingsBinding
import com.moodlemark.app.databinding.SheetShareMoodleBinding
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File

/**
 * Single-activity MoodleMark v2 client:
 * - Welcome / Sign-In (with hidden Server URL sheet)
 * - First-Time Moodle Setup (connect own Moodle or join a shared link)
 * - Daily Home Workspace (Scan QR, Paste link, Live confirmation banner,
 *   Active Moodle readiness strip, Recent Activity history)
 * - Server-controlled in-app APK updates & Moodle account sharing
 */
class MainActivity : AppCompatActivity() {

    private lateinit var binding: ActivityMainBinding
    private val historyAdapter = HistoryAdapter()

    private var isSignUpMode = false
    private var setupIsBrowserMode = true
    private var moodles: List<MoodleConnection> = emptyList()
    private var moodlesLoadedOnce = false
    private var lastFinishedMarkKey: String? = null
    private var lastFailedBrowserMoodleId: Long? = null
    private var activeMoodleFormDialog: BottomSheetDialog? = null

    // In-app update state (in-memory per launch so optional updates re-prompt on every new launch).
    private var latestUpdateInfo: ApkUpdateInfo? = null
    private var updatePromptShownThisLaunch = false
    private var activeUpdateDialog: AlertDialog? = null
    private var pendingInstallApkFile: File? = null

    private val browserLoginLauncher =
        registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
            if (result.resultCode != RESULT_OK) return@registerForActivityResult
            val data = result.data ?: return@registerForActivityResult
            val moodleId = data.getLongExtra(MoodleBrowserLoginActivity.RESULT_MOODLE_ID, -1L)
            val resolvedUrl = data.getStringExtra(MoodleBrowserLoginActivity.RESULT_RESOLVED_URL).orEmpty()
            val name = data.getStringExtra(MoodleBrowserLoginActivity.RESULT_MOODLE_NAME).orEmpty()
            val email = data.getStringExtra(MoodleBrowserLoginActivity.RESULT_MOODLE_EMAIL).orEmpty()
            val cookies = MoodleBrowserLoginActivity.parseResultCookies(
                data.getStringExtra(MoodleBrowserLoginActivity.RESULT_COOKIES_JSON),
            )
            if (cookies.isEmpty()) {
                showSnack("No Moodle session cookies were captured. Please try signing in again.")
                return@registerForActivityResult
            }
            submitBrowserSession(moodleId, resolvedUrl, name, email, cookies)
        }

    private val notifPermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            updateNotificationBanner()
            if (granted) {
                showSnack("Notifications enabled.")
            }
        }

    private val unknownSourcesLauncher =
        registerForActivityResult(ActivityResultContracts.StartActivityForResult()) {
            val apk = pendingInstallApkFile ?: return@registerForActivityResult
            if (AppUpdater.canRequestPackageInstalls(this) && apk.isFile) {
                pendingInstallApkFile = null
                launchApkInstaller(apk)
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
        lifecycleScope.launch(Dispatchers.IO) {
            AppUpdater.cleanupOldUpdates(this@MainActivity, BuildConfig.VERSION_CODE)
        }
        checkForAppUpdate(manual = false)

        if (Prefs.isSignedIn(this)) {
            refreshAllData()
        }
        handleIncomingIntent(intent)
    }

    override fun onResume() {
        super.onResume()
        updateNotificationBanner()
        val pendingInfo = latestUpdateInfo
        if (pendingInfo != null &&
            AppUpdater.evaluate(pendingInfo, BuildConfig.VERSION_CODE) is AppUpdater.Decision.MandatoryUpdate &&
            activeUpdateDialog?.isShowing != true
        ) {
            showAppUpdateDialog(pendingInfo, mandatory = true)
        } else if (!updatePromptShownThisLaunch) {
            checkForAppUpdate(manual = false)
        }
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

    // ==================== IN-APP MOBILE UPDATES ====================

    private fun checkForAppUpdate(manual: Boolean) {
        val server = Prefs.serverUrl(this)
        lifecycleScope.launch {
            try {
                val info = withContext(Dispatchers.IO) { Api.getApkInfo(server) }
                when (val decision = AppUpdater.evaluate(info, BuildConfig.VERSION_CODE)) {
                    is AppUpdater.Decision.MandatoryUpdate -> {
                        latestUpdateInfo = decision.info
                        updatePromptShownThisLaunch = true
                        renderUpdateBanner()
                        if (activeUpdateDialog?.isShowing != true) {
                            showAppUpdateDialog(decision.info, mandatory = true)
                        }
                    }
                    is AppUpdater.Decision.OptionalUpdate -> {
                        latestUpdateInfo = decision.info
                        renderUpdateBanner()
                        if ((manual || !updatePromptShownThisLaunch) && activeUpdateDialog?.isShowing != true) {
                            updatePromptShownThisLaunch = true
                            showAppUpdateDialog(decision.info, mandatory = false)
                        }
                    }
                    AppUpdater.Decision.UpToDate -> {
                        latestUpdateInfo = null
                        renderUpdateBanner()
                        if (manual) {
                            showSnack(getString(R.string.update_up_to_date_toast, BuildConfig.VERSION_NAME))
                        }
                    }
                }
            } catch (e: Exception) {
                if (manual) {
                    showSnack(e.message ?: "Could not check for updates.")
                }
            }
        }
    }

    private fun renderUpdateBanner() {
        val info = latestUpdateInfo
        if (info != null && AppUpdater.evaluate(info, BuildConfig.VERSION_CODE) !is AppUpdater.Decision.UpToDate) {
            binding.updateBannerCard.visibility = View.VISIBLE
            binding.updateBannerTitle.text = getString(R.string.update_banner_title, info.versionName.ifBlank { "#${info.versionCode}" })
            binding.updateBannerSubtitle.text = info.releaseNotes.ifBlank { getString(R.string.update_banner_body) }
        } else {
            binding.updateBannerCard.visibility = View.GONE
        }
    }

    private fun showAppUpdateDialog(info: ApkUpdateInfo, mandatory: Boolean) {
        activeUpdateDialog?.dismiss()
        val ub = DialogAppUpdateBinding.inflate(layoutInflater)

        val versionLabel = buildString {
            append("v${info.versionName.ifBlank { info.versionCode.toString() }}")
            if (info.sizeHuman.isNotBlank()) {
                append(" · ")
                append(info.sizeHuman)
            }
        }
        ub.updateVersionMeta.text = versionLabel
        ub.updateNotesText.text = info.releaseNotes.ifBlank {
            getString(
                if (mandatory) R.string.update_dialog_mandatory_notes
                else R.string.update_dialog_default_notes
            )
        }

        val builder = MaterialAlertDialogBuilder(this)
            .setTitle(
                if (mandatory) R.string.update_dialog_mandatory_title
                else R.string.update_dialog_title
            )
            .setView(ub.root)
            .setCancelable(!mandatory)
            .setPositiveButton(R.string.action_update_now, null)
        if (!mandatory) {
            builder.setNegativeButton(R.string.action_later, null)
        }

        val dialog = builder.create()
        dialog.setCanceledOnTouchOutside(!mandatory)
        dialog.setOnDismissListener {
            if (activeUpdateDialog === dialog) activeUpdateDialog = null
        }
        activeUpdateDialog = dialog
        dialog.show()

        var downloadedFile: File? = null
        var downloading = false

        val posBtn = dialog.getButton(DialogInterface.BUTTON_POSITIVE)
        val negBtn = dialog.getButton(DialogInterface.BUTTON_NEGATIVE)

        fun triggerInstall(apkFile: File) {
            if (!AppUpdater.canRequestPackageInstalls(this)) {
                pendingInstallApkFile = apkFile
                ub.updateProgressContainer.visibility = View.GONE
                ub.updateErrorText.text = getString(R.string.update_permission_needed)
                ub.updateErrorText.visibility = View.VISIBLE
                posBtn.isEnabled = true
                posBtn.text = getString(R.string.action_open_settings)
                negBtn?.isEnabled = !mandatory
                return
            }
            if (!mandatory) {
                dialog.dismiss()
            }
            launchApkInstaller(apkFile)
        }

        posBtn.setOnClickListener {
            if (downloading) return@setOnClickListener
            val ready = downloadedFile
            if (ready != null && ready.isFile) {
                if (!AppUpdater.canRequestPackageInstalls(this)) {
                    pendingInstallApkFile = ready
                    unknownSourcesLauncher.launch(AppUpdater.unknownSourcesSettingsIntent(this))
                } else {
                    triggerInstall(ready)
                }
                return@setOnClickListener
            }

            downloading = true
            ub.updateErrorText.visibility = View.GONE
            ub.updateProgressContainer.visibility = View.VISIBLE
            ub.updateProgressBar.isIndeterminate = true
            ub.updateProgressText.text = getString(R.string.update_downloading_indeterminate, "")
            posBtn.isEnabled = false
            negBtn?.isEnabled = false

            val server = Prefs.serverUrl(this)
            lifecycleScope.launch {
                try {
                    val file = withContext(Dispatchers.IO) {
                        AppUpdater.downloadAndVerify(this@MainActivity, server, info) { read, total ->
                            runOnUiThread {
                                if (!dialog.isShowing) return@runOnUiThread
                                if (total > 0L) {
                                    val pct = ((read * 100L) / total).toInt().coerceIn(0, 100)
                                    ub.updateProgressBar.isIndeterminate = false
                                    ub.updateProgressBar.progress = pct
                                    val human = "${AppUpdater.formatBytes(read)} / ${AppUpdater.formatBytes(total)}"
                                    ub.updateProgressText.text = if (pct >= 100) {
                                        getString(R.string.update_verifying)
                                    } else {
                                        getString(R.string.update_downloading, pct, human)
                                    }
                                } else {
                                    ub.updateProgressBar.isIndeterminate = true
                                    ub.updateProgressText.text = getString(
                                        R.string.update_downloading_indeterminate,
                                        AppUpdater.formatBytes(read),
                                    )
                                }
                            }
                        }
                    }
                    downloadedFile = file
                    downloading = false
                    triggerInstall(file)
                } catch (e: Exception) {
                    downloading = false
                    if (dialog.isShowing) {
                        ub.updateProgressContainer.visibility = View.GONE
                        ub.updateErrorText.text = e.message ?: "Update download failed."
                        ub.updateErrorText.visibility = View.VISIBLE
                        posBtn.isEnabled = true
                        posBtn.text = getString(R.string.action_update_now)
                        negBtn?.isEnabled = !mandatory
                    }
                }
            }
        }
    }

    private fun launchApkInstaller(apkFile: File) {
        try {
            startActivity(AppUpdater.installApkIntent(this, apkFile))
        } catch (e: Exception) {
            showSnack(e.message ?: "Could not open Android package installer.")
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
        binding.setupAuthModeToggle.addOnButtonCheckedListener { _, checkedId, isChecked ->
            if (!isChecked) return@addOnButtonCheckedListener
            setupIsBrowserMode = checkedId == R.id.setupModeBrowserBtn
            renderSetupAuthMode()
        }
        binding.setupMoodleName.setOnEditorActionListener { _, actionId, _ ->
            if (setupIsBrowserMode && actionId == EditorInfo.IME_ACTION_DONE) {
                submitOnboardingMoodle()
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
        binding.setupBrowserFallbackBtn.setOnClickListener {
            val url = Api.normalizeUrl(binding.setupMoodleUrl.text?.toString().orEmpty())
            val name = binding.setupMoodleName.text?.toString()?.trim().orEmpty()
            val email = binding.setupMoodleEmail.text?.toString()?.trim().orEmpty()
            if (Api.isValidHttpUrl(url)) {
                launchBrowserLogin(moodleUrl = url, moodleName = name, moodleEmail = email)
            }
        }
        binding.setupSubmitButton.setOnClickListener { submitOnboardingMoodle() }
        binding.setupJoinShareBtn.setOnClickListener { showAcceptShareSheet() }
        renderSetupAuthMode()
    }

    private fun renderSetupAuthMode() {
        binding.setupPasswordFields.visibility = if (setupIsBrowserMode) View.GONE else View.VISIBLE
        binding.setupSecurityNote.text = getString(
            if (setupIsBrowserMode) R.string.browser_signin_note else R.string.encryption_note
        )
        binding.setupSubmitButton.text = getString(
            if (setupIsBrowserMode) R.string.action_continue_browser else R.string.action_connect_verify
        )
        binding.setupErrorText.visibility = View.GONE
        binding.setupBrowserFallbackBtn.visibility = View.GONE
    }

    private fun submitOnboardingMoodle() {
        val url = Api.normalizeUrl(binding.setupMoodleUrl.text?.toString().orEmpty())
        val name = binding.setupMoodleName.text?.toString()?.trim().orEmpty()

        if (url.isEmpty()) {
            showSetupError(getString(R.string.error_moodle_url_required))
            return
        }
        if (!Api.isValidHttpUrl(url)) {
            showSetupError(getString(R.string.error_invalid_url))
            return
        }

        if (setupIsBrowserMode) {
            binding.setupErrorText.visibility = View.GONE
            binding.setupBrowserFallbackBtn.visibility = View.GONE
            launchBrowserLogin(moodleUrl = url, moodleName = name)
            return
        }

        val email = binding.setupMoodleEmail.text?.toString()?.trim().orEmpty()
        val password = binding.setupMoodlePassword.text?.toString().orEmpty()
        if (email.isEmpty() || password.isEmpty()) {
            showSetupError(getString(R.string.error_moodle_fields_required))
            return
        }

        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        if (token.isNullOrBlank()) {
            handleUnauthorized()
            return
        }
        binding.setupErrorText.visibility = View.GONE
        binding.setupBrowserFallbackBtn.visibility = View.GONE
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
                    showSetupError(
                        e.message,
                        suggestBrowser = e.errorCode == "captcha_required" || e.errorCode == "mfa_required",
                    )
                }
            } catch (e: Exception) {
                showSetupError(e.message ?: "Could not connect Moodle")
            } finally {
                setSetupLoading(false)
            }
        }
    }

    private fun launchBrowserLogin(
        moodleUrl: String,
        moodleId: Long = -1L,
        moodleName: String = "",
        moodleEmail: String = "",
    ) {
        val intent = MoodleBrowserLoginActivity.createIntent(
            context = this,
            moodleUrl = moodleUrl,
            moodleId = moodleId,
            moodleName = moodleName,
            moodleEmail = moodleEmail,
        )
        browserLoginLauncher.launch(intent)
    }

    private fun submitBrowserSession(
        moodleId: Long,
        resolvedUrl: String,
        name: String,
        email: String,
        cookies: List<BrowserCookie>,
    ) {
        val server = Prefs.serverUrl(this)
        val token = Prefs.token(this)
        if (token.isNullOrBlank()) {
            handleUnauthorized()
            return
        }
        val onOnboarding = binding.onboardingContainer.visibility == View.VISIBLE
        if (onOnboarding) {
            binding.setupErrorText.visibility = View.GONE
            binding.setupBrowserFallbackBtn.visibility = View.GONE
            setSetupLoading(true)
        } else {
            setPrepareLoading(true)
        }

        lifecycleScope.launch {
            try {
                val saved = withContext(Dispatchers.IO) {
                    if (moodleId > 0L) {
                        Api.importMoodleSession(
                            serverUrl = server,
                            token = token,
                            moodleId = moodleId,
                            cookies = cookies,
                            name = name.ifBlank { null },
                            moodleEmail = email.ifBlank { null },
                        )
                    } else {
                        Api.addBrowserMoodle(
                            serverUrl = server,
                            token = token,
                            url = resolvedUrl,
                            name = name.ifBlank { null },
                            moodleEmail = email.ifBlank { null },
                            cookies = cookies,
                        )
                    }
                }
                activeMoodleFormDialog?.dismiss()
                activeMoodleFormDialog = null
                Prefs.setSelectedMoodleId(this@MainActivity, saved.id)
                if (moodles.isEmpty()) {
                    moodles = listOf(saved)
                    moodlesLoadedOnce = true
                }
                renderTopLevelScreen()
                renderActiveMoodle()
                refreshAllData()
                showSnack("${saved.displayName} connected and ready.")
                consumePendingShareIfReady()
            } catch (e: ApiException) {
                if (e.isUnauthorized) {
                    handleUnauthorized()
                } else if (onOnboarding) {
                    showSetupError(e.message)
                } else {
                    showSnack(e.message)
                }
            } catch (e: Exception) {
                val msg = e.message ?: "Could not verify browser session"
                if (onOnboarding) showSetupError(msg) else showSnack(msg)
            } finally {
                if (onOnboarding) setSetupLoading(false) else setPrepareLoading(false)
            }
        }
    }

    private fun setSetupLoading(loading: Boolean) {
        binding.setupSubmitButton.isEnabled = !loading
        binding.setupSubmitButton.text = if (loading) "" else getString(
            if (setupIsBrowserMode) R.string.action_continue_browser else R.string.action_connect_verify
        )
        binding.setupProgress.visibility = if (loading) View.VISIBLE else View.GONE
        binding.setupModeBrowserBtn.isEnabled = !loading
        binding.setupModePasswordBtn.isEnabled = !loading
    }

    private fun showSetupError(msg: String, suggestBrowser: Boolean = false) {
        binding.setupErrorText.text = msg
        binding.setupErrorText.visibility = View.VISIBLE
        binding.setupBrowserFallbackBtn.visibility = if (suggestBrowser) View.VISIBLE else View.GONE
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

        binding.updateBannerActionBtn.setOnClickListener {
            val info = latestUpdateInfo
            if (info != null) {
                val mandatory = AppUpdater.evaluate(info, BuildConfig.VERSION_CODE) is AppUpdater.Decision.MandatoryUpdate
                showAppUpdateDialog(info, mandatory = mandatory)
            } else {
                checkForAppUpdate(manual = true)
            }
        }
        binding.updateBannerCard.setOnClickListener { binding.updateBannerActionBtn.performClick() }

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
                lastFailedBrowserMoodleId = state.result.results.firstOrNull {
                    it.code == "browser_signin_required" || it.code == "captcha_required" || it.code == "mfa_required"
                }?.moodleId ?: state.result.moodleId.takeIf { it > 0L }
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
                    if (active != null && active.isOwner) showMoodleFormSheet(editing = active)
                    else showManageMoodlesSheet()
                }
            }
            MarkAlerts.RecoveryAction.BROWSER_SIGN_IN -> {
                binding.markResultActionBtn.visibility = View.VISIBLE
                binding.markResultActionBtn.text = getString(R.string.action_sign_in_browser)
                binding.markResultActionBtn.setOnClickListener {
                    val target = lastFailedBrowserMoodleId?.let { id -> moodles.firstOrNull { it.id == id } }
                        ?: activeMoodle()
                    if (target != null) {
                        launchBrowserLogin(
                            moodleUrl = target.url,
                            moodleId = target.id,
                            moodleName = target.name,
                            moodleEmail = target.moodleEmail,
                        )
                    } else {
                        showMoodleFormSheet(editing = null)
                    }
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
                renderUpdateBanner()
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
        val host = MoodleConnection.hostOf(active.url)
        binding.activeMoodleEmail.text = when {
            !active.isOwner && active.ownerEmail.isNotBlank() ->
                getString(R.string.shared_by_subtitle, active.ownerEmail, host.ifBlank { active.url })
            active.moodleEmail.isNotBlank() -> active.moodleEmail
            active.isBrowserAuth && host.isNotBlank() -> getString(R.string.browser_auth_subtitle, host)
            else -> host
        }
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
                    if (first.code == "browser_signin_required" ||
                        first.code == "captcha_required" ||
                        first.code == "mfa_required"
                    ) {
                        showSnack("Sign in through your university page to refresh ${active.displayName}.")
                        launchBrowserLogin(
                            moodleUrl = active.url,
                            moodleId = active.id,
                            moodleName = active.name,
                            moodleEmail = active.moodleEmail,
                        )
                    } else {
                        showSnack(first.error)
                    }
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

    // ==================== QR SCANNING, DEEP LINKS & SHARE INTENT ====================

    private fun launchQrScanner(
        shareOnly: Boolean = false,
        onShareTokenScanned: ((String) -> Unit)? = null,
    ) {
        try {
            val options = GmsBarcodeScannerOptions.Builder()
                .setBarcodeFormats(Barcode.FORMAT_QR_CODE)
                .enableAutoZoom()
                .build()
            val scanner = GmsBarcodeScanning.getClient(this, options)
            scanner.startScan()
                .addOnSuccessListener { barcode ->
                    val raw = barcode.rawValue
                    if (shareOnly) {
                        val tok = Links.extractShareTokenOrRaw(raw)
                        if (tok != null) {
                            onShareTokenScanned?.invoke(tok)
                        } else {
                            showSnack(getString(R.string.error_invalid_share_code))
                        }
                        return@addOnSuccessListener
                    }
                    // Detect MoodleMark share QR codes automatically alongside attendance QR codes.
                    val shareToken = Links.extractShareToken(raw)
                    if (shareToken != null) {
                        showAcceptShareSheet(prefillToken = shareToken)
                        return@addOnSuccessListener
                    }
                    val url = Links.firstUrl(raw)
                    if (url != null) {
                        startMark(url)
                    } else {
                        showSnack(getString(R.string.scanner_no_url))
                    }
                }
                .addOnFailureListener {
                    showSnack(getString(R.string.scanner_unavailable))
                    if (!shareOnly) showPasteLinkSheet()
                }
        } catch (_: Exception) {
            showSnack(getString(R.string.scanner_unavailable))
            if (!shareOnly) showPasteLinkSheet()
        }
    }

    private fun handleIncomingIntent(intent: Intent?) {
        when (intent?.action) {
            Intent.ACTION_VIEW -> {
                val raw = intent.dataString ?: return
                val shareToken = Links.extractShareToken(raw) ?: return
                intent.action = Intent.ACTION_MAIN
                intent.data = null
                handleIncomingShareInvite(shareToken)
            }
            Intent.ACTION_SEND -> {
                val shared = intent.getStringExtra(Intent.EXTRA_TEXT)
                    ?: intent.getStringExtra(Intent.EXTRA_SUBJECT)
                intent.action = Intent.ACTION_MAIN

                val shareToken = Links.extractShareToken(shared)
                if (shareToken != null) {
                    handleIncomingShareInvite(shareToken)
                    return
                }
                val link = Links.firstUrl(shared) ?: run {
                    showSnack(getString(R.string.error_paste_valid_link))
                    return
                }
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
        }
    }

    private fun handleIncomingShareInvite(token: String) {
        if (!Prefs.isSignedIn(this)) {
            Prefs.setPendingShareInvite(this, token)
            showSnack(getString(R.string.share_invite_saved_sign_in))
            return
        }
        showAcceptShareSheet(prefillToken = token)
    }

    private fun consumePendingShareIfReady() {
        if (!Prefs.isSignedIn(this)) return
        val pendingInvite = Prefs.pendingShareInvite(this)
        if (!pendingInvite.isNullOrBlank()) {
            Prefs.setPendingShareInvite(this, null)
            showAcceptShareSheet(prefillToken = pendingInvite)
            return
        }
        val pendingLink = Prefs.pendingShareLink(this) ?: return
        if (moodles.isEmpty()) return
        Prefs.setPendingShareLink(this, null)
        startMark(pendingLink)
    }

    private fun startMark(link: String) {
        // Omit moodleId so the server marks all matching auto_mark=true accounts in parallel.
        MarkService.start(this, link, null)
    }

    // ==================== ACCOUNT SHARING SHEETS ====================

    private fun showShareMoodleSheet(moodle: MoodleConnection) {
        val dialog = BottomSheetDialog(this)
        val sb = SheetShareMoodleBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        sb.shareSheetTitle.text = getString(R.string.share_sheet_title, moodle.displayName)
        var latestInvite: CreatedShareInvite? = null

        fun showErr(msg: String?) {
            if (msg.isNullOrBlank()) {
                sb.shareErrorText.visibility = View.GONE
            } else {
                sb.shareErrorText.text = msg
                sb.shareErrorText.visibility = View.VISIBLE
            }
        }

        fun loadShares() {
            val server = Prefs.serverUrl(this)
            val token = Prefs.token(this) ?: return
            lifecycleScope.launch {
                try {
                    val state = withContext(Dispatchers.IO) { Api.listMoodleShares(server, token, moodle.id) }
                    if (!dialog.isShowing) return@launch
                    sb.shareLinkedContainer.removeAllViews()
                    sb.shareLinkedEmpty.visibility = if (state.shares.isEmpty()) View.VISIBLE else View.GONE
                    for (recipient in state.shares) {
                        sb.shareLinkedContainer.addView(
                            buildShareRowView(
                                title = recipient.email,
                                subtitle = TimeFormat.formatRelative(recipient.createdAt).let { ago ->
                                    if (ago.isNotBlank()) "Linked $ago" else "Linked"
                                },
                                onRevoke = {
                                    lifecycleScope.launch {
                                        try {
                                            withContext(Dispatchers.IO) {
                                                Api.revokeMoodleShare(server, token, moodle.id, recipient.userId)
                                            }
                                            showSnack(getString(R.string.share_access_revoked, recipient.email))
                                            loadShares()
                                            refreshMoodles()
                                        } catch (e: ApiException) {
                                            if (e.isUnauthorized) {
                                                dialog.dismiss()
                                                handleUnauthorized()
                                            } else {
                                                showErr(e.message)
                                            }
                                        } catch (e: Exception) {
                                            showErr(e.message ?: "Could not revoke access")
                                        }
                                    }
                                },
                            )
                        )
                    }

                    sb.sharePendingContainer.removeAllViews()
                    sb.sharePendingHeader.visibility = if (state.invites.isEmpty()) View.GONE else View.VISIBLE
                    for (inv in state.invites) {
                        sb.sharePendingContainer.addView(
                            buildShareRowView(
                                title = "Invite #${inv.id}",
                                subtitle = "Expires ${TimeFormat.formatRelative(inv.expiresAt).ifBlank { inv.expiresAt }}",
                                onRevoke = {
                                    lifecycleScope.launch {
                                        try {
                                            withContext(Dispatchers.IO) {
                                                Api.revokeShareInvite(server, token, moodle.id, inv.id)
                                            }
                                            showSnack(getString(R.string.share_invite_revoked))
                                            loadShares()
                                        } catch (e: ApiException) {
                                            if (e.isUnauthorized) {
                                                dialog.dismiss()
                                                handleUnauthorized()
                                            } else {
                                                showErr(e.message)
                                            }
                                        } catch (e: Exception) {
                                            showErr(e.message ?: "Could not revoke invite")
                                        }
                                    }
                                },
                            )
                        )
                    }
                } catch (e: ApiException) {
                    if (e.isUnauthorized) {
                        dialog.dismiss()
                        handleUnauthorized()
                    } else {
                        showErr(e.message)
                    }
                } catch (e: Exception) {
                    showErr(e.message ?: "Could not load sharing details")
                }
            }
        }

        sb.shareCreateInviteBtn.setOnClickListener {
            val server = Prefs.serverUrl(this)
            val token = Prefs.token(this) ?: return@setOnClickListener
            showErr(null)
            sb.shareCreateInviteBtn.isEnabled = false
            sb.shareCreateInviteBtn.text = ""
            sb.shareCreateProgress.visibility = View.VISIBLE

            lifecycleScope.launch {
                try {
                    val created = withContext(Dispatchers.IO) { Api.createShareInvite(server, token, moodle.id) }
                    val qrBitmap = withContext(Dispatchers.Default) {
                        QrCode.renderBitmap(created.shareUrl.ifBlank { created.deepLink }, targetSizePx = 600)
                    }
                    if (!dialog.isShowing) return@launch
                    latestInvite = created
                    sb.shareQrImage.setImageBitmap(qrBitmap)
                    sb.shareGeneratedUrlText.text = created.shareUrl.ifBlank { created.token }
                    sb.shareGeneratedMeta.text = "Single-use · expires in 24 hours"
                    sb.shareGeneratedCard.visibility = View.VISIBLE
                    loadShares()
                } catch (e: ApiException) {
                    if (e.isUnauthorized) {
                        dialog.dismiss()
                        handleUnauthorized()
                    } else {
                        showErr(e.message)
                    }
                } catch (e: Exception) {
                    showErr(e.message ?: "Could not create sharing link")
                } finally {
                    sb.shareCreateInviteBtn.isEnabled = true
                    sb.shareCreateInviteBtn.text = getString(R.string.action_create_share_link)
                    sb.shareCreateProgress.visibility = View.GONE
                }
            }
        }

        sb.shareCopyLinkBtn.setOnClickListener {
            val inv = latestInvite ?: return@setOnClickListener
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
            cm?.setPrimaryClip(ClipData.newPlainText("MoodleMark Share Link", inv.shareUrl.ifBlank { inv.token }))
            showSnack(getString(R.string.share_link_copied))
        }

        sb.shareSystemBtn.setOnClickListener {
            val inv = latestInvite ?: return@setOnClickListener
            val send = Intent(Intent.ACTION_SEND).apply {
                type = "text/plain"
                putExtra(
                    Intent.EXTRA_TEXT,
                    "Join my shared Moodle (${moodle.displayName}) on MoodleMark:\n${inv.shareUrl.ifBlank { inv.deepLink }}",
                )
            }
            startActivity(Intent.createChooser(send, getString(R.string.action_share_link)))
        }

        dialog.show()
        loadShares()
    }

    private fun buildShareRowView(title: String, subtitle: String, onRevoke: () -> Unit): View {
        val density = resources.displayMetrics.density
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (6 * density).toInt(), 0, (6 * density).toInt())
        }
        val textCol = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val titleTv = TextView(this).apply {
            text = title
            textSize = 14f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_primary))
        }
        val subTv = TextView(this).apply {
            text = subtitle
            textSize = 12f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_secondary))
        }
        textCol.addView(titleTv)
        textCol.addView(subTv)

        val revokeBtn = MaterialButton(this, null, com.google.android.material.R.attr.borderlessButtonStyle).apply {
            text = getString(R.string.action_revoke)
            isAllCaps = false
            textSize = 12f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_err_fg))
            setOnClickListener { onRevoke() }
        }
        row.addView(textCol)
        row.addView(revokeBtn)
        return row
    }

    private fun showAcceptShareSheet(prefillToken: String? = null) {
        val dialog = BottomSheetDialog(this)
        val sb = SheetAcceptShareBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        if (!prefillToken.isNullOrBlank()) {
            sb.acceptShareTokenInput.setText(prefillToken)
        }

        fun setLoading(loading: Boolean) {
            sb.acceptShareSubmitBtn.isEnabled = !loading
            sb.acceptShareSubmitBtn.text = if (loading) "" else getString(R.string.action_join_moodle)
            sb.acceptShareProgress.visibility = if (loading) View.VISIBLE else View.GONE
            sb.acceptSharePasteBtn.isEnabled = !loading
            sb.acceptShareScanBtn.isEnabled = !loading
        }

        fun submit() {
            val raw = sb.acceptShareTokenInput.text?.toString().orEmpty()
            val inviteToken = Links.extractShareTokenOrRaw(raw)
            if (inviteToken == null) {
                sb.acceptShareError.text = getString(R.string.error_invalid_share_code)
                sb.acceptShareError.visibility = View.VISIBLE
                return
            }
            val alias = sb.acceptShareAliasInput.text?.toString()?.trim().orEmpty()
            val server = Prefs.serverUrl(this)
            val authToken = Prefs.token(this)
            if (authToken.isNullOrBlank()) {
                dialog.dismiss()
                handleUnauthorized()
                return
            }
            sb.acceptShareError.visibility = View.GONE
            setLoading(true)

            lifecycleScope.launch {
                try {
                    val linked = withContext(Dispatchers.IO) {
                        Api.acceptShareInvite(server, authToken, inviteToken, alias.ifBlank { null })
                    }
                    Prefs.setSelectedMoodleId(this@MainActivity, linked.id)
                    dialog.dismiss()
                    showSnack("Joined ${linked.displayName}.")
                    refreshAllData()
                } catch (e: ApiException) {
                    if (e.isUnauthorized) {
                        dialog.dismiss()
                        handleUnauthorized()
                    } else {
                        sb.acceptShareError.text = e.message
                        sb.acceptShareError.visibility = View.VISIBLE
                    }
                } catch (e: Exception) {
                    sb.acceptShareError.text = e.message ?: "Could not join shared Moodle"
                    sb.acceptShareError.visibility = View.VISIBLE
                } finally {
                    setLoading(false)
                }
            }
        }

        sb.acceptSharePasteBtn.setOnClickListener {
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
            val clip = cm?.primaryClip
                ?.takeIf { it.itemCount > 0 }
                ?.getItemAt(0)
                ?.coerceToText(this)
                ?.toString()
            val tok = Links.extractShareTokenOrRaw(clip)
            if (tok != null) {
                sb.acceptShareTokenInput.setText(tok)
                sb.acceptShareTokenInput.setSelection(tok.length)
                sb.acceptShareError.visibility = View.GONE
            } else {
                sb.acceptShareError.text = getString(R.string.error_invalid_share_code)
                sb.acceptShareError.visibility = View.VISIBLE
            }
        }

        sb.acceptShareScanBtn.setOnClickListener {
            launchQrScanner(shareOnly = true) { scannedToken ->
                sb.acceptShareTokenInput.setText(scannedToken)
                sb.acceptShareTokenInput.setSelection(scannedToken.length)
                sb.acceptShareError.visibility = View.GONE
            }
        }

        sb.acceptShareAliasInput.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_DONE) {
                submit()
                true
            } else {
                false
            }
        }
        sb.acceptShareSubmitBtn.setOnClickListener { submit() }
        dialog.show()
    }

    private fun showRenameSharedMoodleDialog(moodle: MoodleConnection) {
        val density = resources.displayMetrics.density
        val padH = (20 * density).toInt()
        val padTop = (8 * density).toInt()
        val container = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(padH, padTop, padH, 0)
        }
        val inputLayout = TextInputLayout(this).apply {
            hint = getString(R.string.rename_shared_hint)
        }
        val editText = TextInputEditText(this).apply {
            setText(moodle.alias.ifBlank { moodle.displayName })
            maxLines = 1
        }
        inputLayout.addView(editText)
        container.addView(inputLayout)

        MaterialAlertDialogBuilder(this)
            .setTitle(getString(R.string.rename_shared_title, moodle.displayName))
            .setView(container)
            .setNegativeButton(R.string.action_cancel, null)
            .setPositiveButton(R.string.action_save) { _, _ ->
                val newAlias = editText.text?.toString()?.trim().orEmpty()
                val server = Prefs.serverUrl(this)
                val token = Prefs.token(this) ?: return@setPositiveButton
                lifecycleScope.launch {
                    try {
                        val updated = withContext(Dispatchers.IO) {
                            Api.updateMoodle(server, token, moodle.id, alias = newAlias)
                        }
                        showSnack("Renamed to ${updated.displayName}.")
                        refreshAllData()
                    } catch (e: ApiException) {
                        if (e.isUnauthorized) handleUnauthorized() else showSnack(e.message)
                    } catch (e: Exception) {
                        showSnack(e.message ?: "Could not rename Moodle")
                    }
                }
            }
            .show()
    }

    private fun confirmLeaveSharedMoodle(moodle: MoodleConnection, parentDialog: BottomSheetDialog) {
        MaterialAlertDialogBuilder(this)
            .setTitle(getString(R.string.confirm_leave_title, moodle.displayName))
            .setMessage(R.string.confirm_leave_body)
            .setNegativeButton(R.string.action_cancel, null)
            .setPositiveButton(R.string.action_leave) { _, _ ->
                val server = Prefs.serverUrl(this)
                val token = Prefs.token(this) ?: return@setPositiveButton
                lifecycleScope.launch {
                    try {
                        withContext(Dispatchers.IO) { Api.leaveMoodleShare(server, token, moodle.id) }
                        parentDialog.dismiss()
                        showSnack(getString(R.string.moodle_left))
                        refreshAllData()
                    } catch (e: ApiException) {
                        if (e.isUnauthorized) {
                            parentDialog.dismiss()
                            handleUnauthorized()
                        } else {
                            showSnack(e.message)
                        }
                    } catch (e: Exception) {
                        showSnack(e.message ?: "Could not leave shared Moodle")
                    }
                }
            }
            .show()
    }

    // ==================== BOTTOM SHEETS ====================

    private fun showPasteLinkSheet() {
        val dialog = BottomSheetDialog(this)
        val sb = SheetPasteLinkBinding.inflate(layoutInflater)
        dialog.setContentView(sb.root)

        fun submit() {
            val raw = sb.pasteLinkInput.text?.toString().orEmpty()
            val shareToken = Links.extractShareToken(raw)
            if (shareToken != null) {
                dialog.dismiss()
                showAcceptShareSheet(prefillToken = shareToken)
                return
            }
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
            val link = Links.firstUrl(clip) ?: Links.extractShareToken(clip)?.let { "moodlemark://share/$it" }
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

        lateinit var adapter: MoodleManageAdapter
        adapter = MoodleManageAdapter(
            onSelect = { moodle ->
                Prefs.setSelectedMoodleId(this, moodle.id)
                renderActiveMoodle()
                dialog.dismiss()
            },
            onBrowserSignIn = { moodle ->
                dialog.dismiss()
                launchBrowserLogin(
                    moodleUrl = moodle.url,
                    moodleId = moodle.id,
                    moodleName = moodle.name,
                    moodleEmail = moodle.moodleEmail,
                )
            },
            onShare = { moodle ->
                dialog.dismiss()
                showShareMoodleSheet(moodle)
            },
            onToggleAutoMark = { moodle, enabled ->
                val server = Prefs.serverUrl(this)
                val token = Prefs.token(this) ?: return@MoodleManageAdapter
                lifecycleScope.launch {
                    try {
                        val updated = withContext(Dispatchers.IO) {
                            Api.updateMoodle(server, token, moodle.id, autoMark = enabled)
                        }
                        moodles = moodles.map { if (it.id == updated.id) updated else it }
                        adapter.submit(moodles, activeMoodle()?.id ?: -1L)
                    } catch (e: ApiException) {
                        adapter.submit(moodles, activeMoodle()?.id ?: -1L)
                        if (e.isUnauthorized) {
                            dialog.dismiss()
                            handleUnauthorized()
                        } else {
                            showSnack(e.message)
                        }
                    } catch (e: Exception) {
                        adapter.submit(moodles, activeMoodle()?.id ?: -1L)
                        showSnack(e.message ?: "Could not update Auto-mark setting")
                    }
                }
            },
            onEdit = { moodle ->
                dialog.dismiss()
                if (moodle.isOwner) showMoodleFormSheet(editing = moodle)
                else showRenameSharedMoodleDialog(moodle)
            },
            onClearSession = { moodle ->
                revokeMoodleSession(moodle, dialog)
            },
            onRemove = { moodle ->
                if (moodle.isOwner) confirmRemoveMoodle(moodle, dialog)
                else confirmLeaveSharedMoodle(moodle, dialog)
            },
        )
        sb.manageMoodlesRecycler.layoutManager = LinearLayoutManager(this)
        sb.manageMoodlesRecycler.adapter = adapter
        adapter.submit(moodles, activeMoodle()?.id ?: -1L)

        sb.manageJoinShareBtn.setOnClickListener {
            dialog.dismiss()
            showAcceptShareSheet()
        }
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
                        refreshAllData()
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
        activeMoodleFormDialog = dialog
        dialog.setOnDismissListener {
            if (activeMoodleFormDialog === dialog) activeMoodleFormDialog = null
        }

        var isBrowserMode = editing?.isBrowserAuth ?: true

        if (editing != null) {
            sb.moodleFormTitle.text = getString(R.string.edit_moodle_title)
            sb.formMoodleUrl.setText(editing.url)
            sb.formMoodleUrl.isEnabled = false
            sb.formMoodleUrlLayout.isEnabled = false
            sb.formMoodleName.setText(editing.name)
            sb.formMoodleEmail.setText(editing.moodleEmail)
            sb.formMoodlePasswordLayout.hint = getString(R.string.moodle_password_optional_hint)
            sb.formAuthModeToggle.check(
                if (isBrowserMode) R.id.formModeBrowserBtn else R.id.formModePasswordBtn
            )
        } else {
            sb.moodleFormTitle.text = getString(R.string.add_moodle_title)
            sb.formAuthModeToggle.check(R.id.formModeBrowserBtn)
        }

        fun renderFormMode() {
            sb.formPasswordFields.visibility = if (isBrowserMode) View.GONE else View.VISIBLE
            sb.formSecurityNote.text = getString(
                if (isBrowserMode) R.string.browser_signin_note else R.string.encryption_note
            )
            sb.formSubmitButton.text = when {
                isBrowserMode && editing != null -> getString(R.string.action_refresh_browser_signin)
                isBrowserMode -> getString(R.string.action_continue_browser)
                editing != null -> getString(R.string.action_save_verify)
                else -> getString(R.string.action_connect_verify)
            }
            sb.formErrorText.visibility = View.GONE
            if (isBrowserMode && editing != null && editing.isBrowserAuth) {
                sb.formBrowserFallbackBtn.text = getString(R.string.action_save_changes)
                sb.formBrowserFallbackBtn.visibility = View.VISIBLE
            } else {
                sb.formBrowserFallbackBtn.text = getString(R.string.action_browser_signin_instead)
                sb.formBrowserFallbackBtn.visibility = View.GONE
            }
        }

        fun setLoading(loading: Boolean) {
            sb.formSubmitButton.isEnabled = !loading
            sb.formModeBrowserBtn.isEnabled = !loading
            sb.formModePasswordBtn.isEnabled = !loading
            sb.formBrowserFallbackBtn.isEnabled = !loading
            sb.formSubmitButton.text = if (loading) "" else when {
                isBrowserMode && editing != null -> getString(R.string.action_refresh_browser_signin)
                isBrowserMode -> getString(R.string.action_continue_browser)
                editing != null -> getString(R.string.action_save_verify)
                else -> getString(R.string.action_connect_verify)
            }
            sb.formProgress.visibility = if (loading) View.VISIBLE else View.GONE
        }

        fun showErr(msg: String, suggestBrowser: Boolean = false) {
            sb.formErrorText.text = msg
            sb.formErrorText.visibility = View.VISIBLE
            if (suggestBrowser) {
                sb.formBrowserFallbackBtn.text = getString(R.string.action_browser_signin_instead)
                sb.formBrowserFallbackBtn.visibility = View.VISIBLE
            }
        }

        sb.formAuthModeToggle.addOnButtonCheckedListener { _, checkedId, isChecked ->
            if (!isChecked) return@addOnButtonCheckedListener
            isBrowserMode = checkedId == R.id.formModeBrowserBtn
            renderFormMode()
        }
        renderFormMode()

        sb.formBrowserFallbackBtn.setOnClickListener {
            val url = Api.normalizeUrl(sb.formMoodleUrl.text?.toString().orEmpty())
            val name = sb.formMoodleName.text?.toString()?.trim().orEmpty()
            val email = sb.formMoodleEmail.text?.toString()?.trim().orEmpty()

            if (isBrowserMode && editing != null && editing.isBrowserAuth) {
                val server = Prefs.serverUrl(this)
                val token = Prefs.token(this) ?: return@setOnClickListener
                setLoading(true)
                lifecycleScope.launch {
                    try {
                        val saved = withContext(Dispatchers.IO) {
                            Api.updateMoodle(
                                serverUrl = server,
                                token = token,
                                moodleId = editing.id,
                                name = name.ifBlank { null },
                                moodleEmail = null,
                                moodlePassword = null,
                            )
                        }
                        dialog.dismiss()
                        showSnack("${saved.displayName} updated.")
                        refreshMoodles()
                    } catch (e: ApiException) {
                        if (e.isUnauthorized) {
                            dialog.dismiss()
                            handleUnauthorized()
                        } else {
                            showErr(e.message)
                        }
                    } catch (e: Exception) {
                        showErr(e.message ?: "Could not save changes")
                    } finally {
                        setLoading(false)
                    }
                }
            } else if (Api.isValidHttpUrl(url)) {
                launchBrowserLogin(
                    moodleUrl = url,
                    moodleId = editing?.id ?: -1L,
                    moodleName = name,
                    moodleEmail = email,
                )
            }
        }

        sb.formSubmitButton.setOnClickListener {
            val url = Api.normalizeUrl(sb.formMoodleUrl.text?.toString().orEmpty())
            val name = sb.formMoodleName.text?.toString()?.trim().orEmpty()

            if (isBrowserMode) {
                if (url.isEmpty()) {
                    showErr(getString(R.string.error_moodle_url_required))
                    return@setOnClickListener
                }
                if (!Api.isValidHttpUrl(url)) {
                    showErr(getString(R.string.error_invalid_url))
                    return@setOnClickListener
                }
                launchBrowserLogin(
                    moodleUrl = url,
                    moodleId = editing?.id ?: -1L,
                    moodleName = name,
                    moodleEmail = editing?.moodleEmail.orEmpty(),
                )
                return@setOnClickListener
            }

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
            sb.formBrowserFallbackBtn.visibility = View.GONE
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
                        showErr(
                            e.message,
                            suggestBrowser = e.errorCode == "captcha_required" || e.errorCode == "mfa_required",
                        )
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
        val pendingUpd = latestUpdateInfo
        sb.settingsUpdateSummary.text = if (pendingUpd != null &&
            AppUpdater.evaluate(pendingUpd, BuildConfig.VERSION_CODE) !is AppUpdater.Decision.UpToDate
        ) {
            getString(R.string.settings_updates_available, pendingUpd.versionName.ifBlank { "#${pendingUpd.versionCode}" })
        } else {
            getString(R.string.settings_updates_up_to_date, BuildConfig.VERSION_NAME)
        }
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
        sb.settingsUpdateRow.setOnClickListener {
            dialog.dismiss()
            checkForAppUpdate(manual = true)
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
            if (changed) {
                latestUpdateInfo = null
                updatePromptShownThisLaunch = false
                checkForAppUpdate(manual = false)
            }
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
