# MoodleMark

A fast, trustworthy Go service and native Android client for marking Moodle attendance before short-TTL QR windows expire.

MoodleMark keeps your university Moodle session authenticated ahead of class with bounded active-session keep-alive, verifies credentials immediately when you connect a Moodle, handles both instant links and manual attendance forms (English & Hebrew), verifies ground-truth confirmation on the returned page, and persists every mark in your attendance history.

## Key Capabilities (v2)

- **1-step onboarding**: `POST /api/auth/register` returns a bearer token immediately, and `POST /api/moodles` validates and warms your Moodle credentials in a single call.
- **User-scoped Moodle connections**: Each user's Moodle URLs, custom labels, encrypted credentials (AES-256-GCM), and attendance history are strictly isolated in SQLite.
- **Bounded active-session keep-alive**: Preparing a session before class keeps it alive with a lightweight `/my/` check every ~4 minutes for up to 90 minutes, then auto-evicts idle sessions and HTTP transports.
- **Disconnect-resilient SSE marking + persistent history**: `POST /api/attendance/mark` streams real-time progress (`step`) and typed outcomes (`result`) over SSE, while decoupling execution from transient mobile disconnects so the mark still finishes and is recorded in `GET /api/attendance/history`.
- **SSO & SAML ready**: Supports classic Moodle `logintoken` forms and SAML/SimpleSAMLphp IdP login chains, with clean `mfa_required` detection for 1-step and 2-step OTP/MFA prompts and `password_required` detection for student-password sessions.
- **SSRF & rate-limit hardened**: Blocks loopback, RFC1918, and link-local Moodle targets at dial time (opt-in `ALLOW_PRIVATE_MOODLES=1` for local dev/e2e), enforces per-IP/per-user token-bucket rate limits, and serves the embedded landing page and cached APK checksums with strict HTTP security headers.

## API Overview

All protected routes require `Authorization: Bearer <token>`. Error responses use `{"error": "<message>", "code": "<typed_code>"}`.

```
GET    /healthz                          -> {"status":"ok"}
GET    /                                 -> Landing page HTML (or JSON overview with ?format=json)
GET    /moodlemark.apk                   -> Signed Android release APK
GET    /moodlemark.apk.sha256            -> "<sha256>  MoodleMark.apk"
GET    /api/apk/info                     -> Cached APK metadata (version, size, sha256)

POST   /api/auth/register                {"email","password"} -> 201 {token, token_type, expires_in, user}
POST   /api/auth/login                   {"email","password"} -> 200 {token, token_type, expires_in, user}
POST   /api/auth/logout                  -> 204 (revokes token & clears cached Moodle sessions)

GET    /api/moodles                      -> 200 {moodles: [{id, url, name, moodle_email, session_state, warmed_at, last_error, last_error_code}]}
POST   /api/moodles                      {"url","name?","moodle_email","moodle_password","skip_verify?"} -> 201/200 Moodle (422 on bad creds/MFA/unreachable)
PUT    /api/moodles/{id}                 {"name?","moodle_email?","moodle_password?","skip_verify?"} -> 200 Moodle
DELETE /api/moodles/{id}                 -> 204 (deletes connection & cached session)
DELETE /api/moodles/{id}/session         -> 204 (drops cached session only)

POST   /api/warm                         {"moodle_id?","moodle_url?"} -> 200 {warmed: [{id, url, name, session_state, warmed_at, reused, duration_ms, error, code}]}
POST   /api/attendance/mark              {"link","moodle_id?"} -> SSE stream (event: step + event: result)
GET    /api/attendance/history?limit=20  -> 200 {marks: [{id, moodle_id, moodle_name, link, status, code, method, detail, duration_ms, created_at}]}
```

### Typed Result Codes (`result.code`)

- `confirmed` — attendance recorded (`method`: `auto` or `form`)
- `already_marked` — attendance was already recorded (`status`: `confirmed`, `method`: `already`)
- `window_expired` — attendance window closed/timed out (`status`: `timeout`)
- `bad_credentials` — Moodle rejected stored credentials
- `mfa_required` — Moodle/IdP requires an OTP/MFA code
- `password_required` — attendance session requires an instructor-set student password
- `moodle_not_configured` — link does not match a connected Moodle
- `moodle_unreachable` — network error or Moodle timeout
- `unconfirmed_page` — Moodle returned an unrecognized page (includes a visible-text excerpt)
- `invalid_link` — invalid or restricted URL

## Run Locally

```bash
go build -o moodlemark ./cmd/moodlemark
./moodlemark -addr :9623
```

Environment variables:

| Variable | Default | Purpose |
|---|---|---|
| `ADDR` | `:9623` | HTTP listen address |
| `DB_PATH` | `moodlemark.db` | SQLite database path |
| `KEY_FILE` | `moodlemark.key` | 32-byte AES-256-GCM master key file |
| `APK_PATH` | `moodlemark-release.apk` | Android APK served on `/moodlemark.apk` |
| `PUBLIC_URL` | *(derived from request)* | Canonical public URL for the landing page |
| `REPO_URL` | `https://github.com/Hillel-Nagid/moodlemark` | Source link shown on the landing page |
| `APP_VERSION` | `2.0.0` | Version string (also settable via `-ldflags`) |
| `SESSION_FRESHNESS` | `5m` | Trust window between `/my/` liveness refreshes |
| `KEEP_ALIVE_WINDOW` | `90m` | Bounded keep-alive duration after warming |
| `MARK_DEADLINE` | `60s` | Hard cap for one mark request |
| `LOGIN_TIMEOUT` | `15s` | Budget for Moodle login/verification |
| `OPEN_TIMEOUT` | `12s` | Budget for opening an attendance link |
| `SUBMIT_TIMEOUT` | `12s` | Budget for manual attendance form submission |
| `TOKEN_TTL` | `720h` | API bearer token lifetime |
| `ALLOW_PRIVATE_MOODLES` | `false` | Allow loopback/RFC1918 Moodle URLs (dev/e2e only) |

## Test

```bash
go test -race -count=1 ./...
```

To run the real-Moodle 4.5 end-to-end suite:

```bash
bash dev/moodle/setup.sh
bash dev/run-e2e.sh
```

## Android Client

`android/` contains the native Kotlin + Material 3 app with built-in QR scanning (Google Code Scanner, zero camera permission required), Android Share integration, live foreground marking status, Moodle connection management, and recent attendance history:

```bash
cd android
./gradlew :app:testDebugUnitTest :app:assembleDebug
```
