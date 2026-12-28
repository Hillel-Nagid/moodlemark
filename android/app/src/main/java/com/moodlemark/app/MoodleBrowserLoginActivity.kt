package com.moodlemark.app

import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.os.Bundle
import android.view.View
import android.webkit.CookieManager
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.activity.OnBackPressedCallback
import androidx.activity.enableEdgeToEdge
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.widget.ImageViewCompat
import com.google.android.material.snackbar.Snackbar
import com.moodlemark.app.databinding.ActivityMoodleBrowserLoginBinding
import org.json.JSONArray
import org.json.JSONObject

/**
 * Full-screen Material 3 in-app browser for interactive Moodle SSO / 2FA / CAPTCHA sign-in.
 *
 * Preserves WebView cookies across launches so IdP "Remember this device" cookies survive,
 * tracks every origin visited during the SAML/SSO redirect chain, auto-detects when the
 * student reaches their authenticated Moodle dashboard, and returns all captured cookies
 * to MainActivity for server-side verification and encrypted persistence.
 */
class MoodleBrowserLoginActivity : AppCompatActivity() {

    private lateinit var binding: ActivityMoodleBrowserLoginBinding

    private lateinit var targetBaseUrl: String
    private var moodleId: Long = -1L
    private var moodleName: String = ""
    private var moodleEmail: String = ""

    private val visitedOrigins = LinkedHashSet<String>()
    private var currentUrl: String = ""
    private var triedRootFallback = false
    private var completed = false

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        binding = ActivityMoodleBrowserLoginBinding.inflate(layoutInflater)
        setContentView(binding.root)

        targetBaseUrl = Api.normalizeUrl(intent.getStringExtra(EXTRA_MOODLE_URL).orEmpty())
        moodleId = intent.getLongExtra(EXTRA_MOODLE_ID, -1L)
        moodleName = intent.getStringExtra(EXTRA_MOODLE_NAME).orEmpty()
        moodleEmail = intent.getStringExtra(EXTRA_MOODLE_EMAIL).orEmpty()

        if (!Api.isValidHttpUrl(targetBaseUrl)) {
            setResult(RESULT_CANCELED)
            finish()
            return
        }

        MoodleBrowserHelpers.originOf(targetBaseUrl)?.let { visitedOrigins.add(it) }

        applyWindowInsets()
        setupHeader()
        setupBackNavigation()
        setupWebView()

        binding.browserDoneBtn.setOnClickListener {
            captureAndFinish(manualTrigger = true)
        }

        // Start directly at /login/index.php; if the Moodle returns 404/500 on root
        // (e.g. https://moodle.huji.ac.il/login/index.php -> 500 while root redirects to /2026-27/),
        // onReceivedHttpError automatically falls back to targetBaseUrl.
        val initialUrl = "$targetBaseUrl/login/index.php"
        updateHostIndicator(initialUrl)
        binding.browserWebView.loadUrl(initialUrl)
    }

    override fun onDestroy() {
        binding.browserWebView.stopLoading()
        binding.browserWebView.destroy()
        super.onDestroy()
    }

    private fun applyWindowInsets() {
        ViewCompat.setOnApplyWindowInsetsListener(binding.browserRoot) { view, insets ->
            val sys = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.ime())
            view.setPadding(sys.left, sys.top, sys.right, sys.bottom)
            insets
        }
    }

    private fun setupHeader() {
        binding.browserTitle.text = if (moodleName.isNotBlank()) {
            "Sign in · $moodleName"
        } else {
            getString(R.string.browser_login_title)
        }
        binding.browserCloseBtn.setOnClickListener {
            setResult(RESULT_CANCELED)
            finish()
        }
        binding.browserRefreshBtn.setOnClickListener {
            binding.browserWebView.reload()
        }
    }

    private fun setupBackNavigation() {
        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (binding.browserWebView.canGoBack()) {
                    binding.browserWebView.goBack()
                } else {
                    setResult(RESULT_CANCELED)
                    finish()
                }
            }
        })
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun setupWebView() {
        val cm = CookieManager.getInstance()
        cm.setAcceptCookie(true)
        cm.setAcceptThirdPartyCookies(binding.browserWebView, true)

        val settings = binding.browserWebView.settings
        settings.javaScriptEnabled = true
        settings.domStorageEnabled = true
        settings.databaseEnabled = true
        settings.cacheMode = WebSettings.LOAD_DEFAULT
        settings.setSupportMultipleWindows(false)
        settings.userAgentString = MoodleBrowserHelpers.cleanWebViewUserAgent(settings.userAgentString)

        binding.browserWebView.webChromeClient = object : WebChromeClient() {
            override fun onProgressChanged(view: WebView?, newProgress: Int) {
                if (completed) return
                if (newProgress in 1..99) {
                    binding.browserProgress.visibility = View.VISIBLE
                    binding.browserProgress.setProgressCompat(newProgress, true)
                } else {
                    binding.browserProgress.visibility = View.INVISIBLE
                }
            }
        }

        binding.browserWebView.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView?, request: WebResourceRequest?): Boolean {
                val url = request?.url?.toString() ?: return false
                MoodleBrowserHelpers.originOf(url)?.let { visitedOrigins.add(it) }
                // Keep all http(s) SSO / IdP / Moodle hops inside this WebView.
                return !(url.startsWith("https://") || url.startsWith("http://"))
            }

            override fun onPageStarted(view: WebView?, url: String?, favicon: Bitmap?) {
                super.onPageStarted(view, url, favicon)
                if (!url.isNullOrBlank()) {
                    currentUrl = url
                    MoodleBrowserHelpers.originOf(url)?.let { visitedOrigins.add(it) }
                    updateHostIndicator(url)
                }
            }

            override fun onLoadResource(view: WebView?, url: String?) {
                super.onLoadResource(view, url)
                // Also record origins seen during intermediate SSO redirects.
                val origin = MoodleBrowserHelpers.originOf(url)
                if (origin != null && visitedOrigins.size < 24) {
                    val lower = origin.lowercase()
                    if (lower.contains("moodle") || lower.contains("idp") || lower.contains("sso") ||
                        lower.contains("saml") || lower.contains("auth") || lower.contains("login") ||
                        MoodleBrowserHelpers.isOnTargetMoodleHost(targetBaseUrl, origin)
                    ) {
                        visitedOrigins.add(origin)
                    }
                }
            }

            override fun onReceivedHttpError(
                view: WebView?,
                request: WebResourceRequest?,
                errorResponse: WebResourceResponse?,
            ) {
                super.onReceivedHttpError(view, request, errorResponse)
                if (request?.isForMainFrame == true && !triedRootFallback) {
                    val failedUrl = request.url?.toString().orEmpty()
                    val code = errorResponse?.statusCode ?: 0
                    if (code >= 400 && failedUrl.endsWith("/login/index.php")) {
                        triedRootFallback = true
                        view?.post { view.loadUrl("$targetBaseUrl/") }
                    }
                }
            }

            override fun onPageFinished(view: WebView?, url: String?) {
                super.onPageFinished(view, url)
                if (completed || url.isNullOrBlank()) return
                currentUrl = url
                MoodleBrowserHelpers.originOf(url)?.let { visitedOrigins.add(it) }
                updateHostIndicator(url)

                val onMoodleHost = MoodleBrowserHelpers.isOnTargetMoodleHost(targetBaseUrl, url)
                val looksLikeLogin = MoodleBrowserHelpers.isLoginOrSsoUrl(url)

                // Show manual "I'm signed in" fallback once user reaches Moodle host outside /login/.
                if (onMoodleHost && !looksLikeLogin) {
                    binding.browserDoneBtn.visibility = View.VISIBLE
                    probeAuthenticatedMoodleDom(view, url)
                }
            }
        }
    }

    private fun updateHostIndicator(url: String) {
        val host = MoodleConnection.hostOf(url).ifBlank { url }
        binding.browserHostSubtitle.text = host
        val isHttps = url.startsWith("https://", ignoreCase = true)
        val tintRes = if (isHttps) R.color.status_ok_fg else R.color.status_warn_fg
        ImageViewCompat.setImageTintList(
            binding.browserLockIcon,
            android.content.res.ColorStateList.valueOf(ContextCompat.getColor(this, tintRes)),
        )
    }

    private fun probeAuthenticatedMoodleDom(view: WebView?, url: String) {
        if (view == null || completed) return
        // Read-only check for Moodle's authenticated shell (logout link / user menu / userid)
        // with no password inputs on the page.
        val js = """
            (function() {
              try {
                if (document.querySelector('input[type="password"]')) return "login";
                var hasLogout = !!document.querySelector('a[href*="logout.php"]');
                var hasUserMenu = !!document.querySelector('.usermenu, [data-userid], #nav-notification-popover-container');
                var hasGuestLogin = !!document.querySelector('a[href*="/login/index.php"]');
                if ((hasLogout || hasUserMenu) && !hasGuestLogin) return "authed";
                if (hasLogout) return "authed";
                return "guest";
              } catch (e) { return "err"; }
            })();
        """.trimIndent()
        view.evaluateJavascript(js) { raw ->
            val state = raw?.trim()?.trim('"') ?: ""
            if (state == "authed" && !completed && currentUrl == url) {
                captureAndFinish(manualTrigger = false)
            }
        }
    }

    private fun captureAndFinish(manualTrigger: Boolean) {
        if (completed) return
        val cm = CookieManager.getInstance()
        cm.flush()

        val allCookies = collectCookies(cm)
        val hasTargetHostCookie = allCookies.any {
            MoodleBrowserHelpers.isOnTargetMoodleHost(targetBaseUrl, it.origin)
        }
        if (allCookies.isEmpty() || !hasTargetHostCookie) {
            if (manualTrigger) {
                Snackbar.make(
                    binding.browserRoot,
                    getString(R.string.browser_login_no_cookies),
                    Snackbar.LENGTH_LONG,
                ).show()
            }
            return
        }

        completed = true
        binding.browserFooterIcon.visibility = View.GONE
        binding.browserFinishingProgress.visibility = View.VISIBLE
        binding.browserDoneBtn.visibility = View.GONE
        binding.browserStatusText.text = getString(R.string.browser_login_finishing)
        binding.browserStatusText.setTextColor(ContextCompat.getColor(this, R.color.status_ok_fg))

        val resolvedBaseUrl = if (moodleId > 0L) {
            targetBaseUrl
        } else {
            MoodleBrowserHelpers.resolveMoodleBaseUrl(targetBaseUrl, currentUrl)
        }

        val cookiesJson = JSONArray().apply {
            for (c in allCookies) {
                put(
                    JSONObject().apply {
                        put("origin", c.origin)
                        put("name", c.name)
                        put("value", c.value)
                    }
                )
            }
        }

        val result = Intent().apply {
            putExtra(RESULT_MOODLE_ID, moodleId)
            putExtra(RESULT_RESOLVED_URL, resolvedBaseUrl)
            putExtra(RESULT_MOODLE_NAME, moodleName)
            putExtra(RESULT_MOODLE_EMAIL, moodleEmail)
            putExtra(RESULT_COOKIES_JSON, cookiesJson.toString())
        }
        setResult(RESULT_OK, result)
        finish()
    }

    private fun collectCookies(cm: CookieManager): List<BrowserCookie> {
        val urlsToQuery = LinkedHashSet<String>()
        urlsToQuery.add(targetBaseUrl)
        if (currentUrl.isNotBlank()) {
            urlsToQuery.add(currentUrl)
        }
        urlsToQuery.addAll(visitedOrigins)

        val dedup = LinkedHashMap<String, BrowserCookie>()
        for (u in urlsToQuery) {
            val origin = MoodleBrowserHelpers.originOf(u) ?: continue
            val header = cm.getCookie(u) ?: cm.getCookie(origin)
            for (c in MoodleBrowserHelpers.parseCookieHeader(origin, header)) {
                dedup["${c.origin}|${c.name}"] = c
            }
        }
        return dedup.values.toList()
    }

    companion object {
        const val EXTRA_MOODLE_URL = "extra_moodle_url"
        const val EXTRA_MOODLE_ID = "extra_moodle_id"
        const val EXTRA_MOODLE_NAME = "extra_moodle_name"
        const val EXTRA_MOODLE_EMAIL = "extra_moodle_email"

        const val RESULT_MOODLE_ID = "result_moodle_id"
        const val RESULT_RESOLVED_URL = "result_resolved_url"
        const val RESULT_MOODLE_NAME = "result_moodle_name"
        const val RESULT_MOODLE_EMAIL = "result_moodle_email"
        const val RESULT_COOKIES_JSON = "result_cookies_json"

        fun createIntent(
            context: Context,
            moodleUrl: String,
            moodleId: Long = -1L,
            moodleName: String = "",
            moodleEmail: String = "",
        ): Intent = Intent(context, MoodleBrowserLoginActivity::class.java).apply {
            putExtra(EXTRA_MOODLE_URL, moodleUrl)
            putExtra(EXTRA_MOODLE_ID, moodleId)
            putExtra(EXTRA_MOODLE_NAME, moodleName)
            putExtra(EXTRA_MOODLE_EMAIL, moodleEmail)
        }

        fun parseResultCookies(jsonText: String?): List<BrowserCookie> {
            if (jsonText.isNullOrBlank()) return emptyList()
            return try {
                val arr = JSONArray(jsonText)
                buildList(arr.length()) {
                    for (i in 0 until arr.length()) {
                        val obj = arr.getJSONObject(i)
                        val origin = obj.optString("origin", "")
                        val name = obj.optString("name", "")
                        val value = obj.optString("value", "")
                        if (origin.isNotBlank() && name.isNotBlank()) {
                            add(BrowserCookie(origin, name, value))
                        }
                    }
                }
            } catch (_: Exception) {
                emptyList()
            }
        }
    }
}
