// Package config loads runtime configuration from environment variables,
// tuned for reliable, low-latency attendance marking.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// AppVersion and AppVersionCode can be overridden at build time via -ldflags:
// -X moodlemark/internal/config.AppVersion=2.1.0
// -X moodlemark/internal/config.AppVersionCode=3
var (
	AppVersion     = "2.1.0"
	AppVersionCode = "3"
)

const DefaultRepoURL = "https://github.com/Hillel-Nagid/moodlemark"

type Config struct {
	Addr                  string        // listen address of the API server
	DBPath                string        // sqlite database file
	KeyFile               string        // master key file for credential encryption
	APKPath               string        // path to the Android APK file served for download
	PublicURL             string        // optional canonical public base URL (e.g. https://mark.syncer.net)
	RepoURL               string        // open-source repository URL shown on the landing page
	Version               string        // service/app version string
	VersionCode           int           // fallback Android versionCode if APK manifest lacks one
	MinAndroidVersionCode int           // minimum allowed Android versionCode (0 = no forced update)
	UpdateNotes           string        // optional release notes shown in mobile update prompts
	UpdatePolicyFile      string        // optional JSON policy file hot-reloaded on mtime change
	AndroidAppCertSHA256  string        // optional comma-separated SHA-256 signing cert fingerprint(s) for assetlinks.json
	ShareInviteTTL        time.Duration // lifetime of a single-use Moodle share invite link
	SessionFreshness      time.Duration // how long a verified Moodle session is trusted without re-check
	KeepAliveWindow       time.Duration // how long a warmed session is proactively kept alive
	MarkDeadline          time.Duration // hard cap for one mark request
	LoginTimeout          time.Duration // time budget for a Moodle login / verification
	OpenTimeout           time.Duration // time budget for opening the attendance link
	SubmitTimeout         time.Duration // time budget for a manual form submit
	TokenTTL              time.Duration // lifetime of an API auth token
	AllowPrivateMoodles   bool          // permit loopback/RFC1918 Moodle targets (dev/e2e only)
	DisableRateLimit      bool          // disable in-memory rate limiting (tests only)
}

func FromEnv() Config {
	defaultVerCode, _ := strconv.Atoi(strings.TrimSpace(AppVersionCode))
	return Config{
		Addr:                  envOr("ADDR", ":9623"),
		DBPath:                envOr("DB_PATH", "moodlemark.db"),
		KeyFile:               envOr("KEY_FILE", "moodlemark.key"),
		APKPath:               envOr("APK_PATH", "moodlemark-release.apk"),
		PublicURL:             strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_URL")), "/"),
		RepoURL:               envOr("REPO_URL", DefaultRepoURL),
		Version:               envOr("APP_VERSION", AppVersion),
		VersionCode:           envInt("APP_VERSION_CODE", defaultVerCode),
		MinAndroidVersionCode: envInt("MIN_ANDROID_VERSION_CODE", 0),
		UpdateNotes:           strings.TrimSpace(os.Getenv("UPDATE_NOTES")),
		UpdatePolicyFile:      strings.TrimSpace(os.Getenv("UPDATE_POLICY_FILE")),
		AndroidAppCertSHA256:  strings.TrimSpace(os.Getenv("ANDROID_APP_CERT_SHA256")),
		ShareInviteTTL:        envDur("SHARE_INVITE_TTL", 24*time.Hour),
		SessionFreshness:      envDur("SESSION_FRESHNESS", 5*time.Minute),
		KeepAliveWindow:       envDur("KEEP_ALIVE_WINDOW", 90*time.Minute),
		MarkDeadline:          envDur("MARK_DEADLINE", 60*time.Second),
		LoginTimeout:          envDur("LOGIN_TIMEOUT", 15*time.Second),
		OpenTimeout:           envDur("OPEN_TIMEOUT", 12*time.Second),
		SubmitTimeout:         envDur("SUBMIT_TIMEOUT", 12*time.Second),
		TokenTTL:              envDur("TOKEN_TTL", 30*24*time.Hour),
		AllowPrivateMoodles:   envBool("ALLOW_PRIVATE_MOODLES", false),
		DisableRateLimit:      envBool("DISABLE_RATE_LIMIT", false),
	}
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envDur(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}
