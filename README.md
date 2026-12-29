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
GET    /api/apk/info                     -> Cached APK metadata & update policy (version_code, min_version_code, release_notes, sha256)
GET    /share/{token}                    -> Public invite fallback page (deep link + copyable code + APK download)
GET    /.well-known/assetlinks.json      -> Android App Links verification (when ANDROID_APP_CERT_SHA256 is set)

POST   /api/auth/register                {"email","password"} -> 201 {token, token_type, expires_in, user}
POST   /api/auth/login                   {"email","password"} -> 200 {token, token_type, expires_in, user}
POST   /api/auth/logout                  -> 204 (revokes token & clears unshared cached Moodle sessions)

GET    /api/moodles                      -> 200 {moodles: [{id, url, name, moodle_email, auth_mode, session_state, is_owner, owner_email, auto_mark, share_count, ...}]}
POST   /api/moodles                      {"url","name?","moodle_email?","moodle_password?","auth_mode?","cookies?","skip_verify?"} -> 201/200 Moodle
PUT    /api/moodles/{id}                 {"name?","alias?","moodle_email?","moodle_password?","auto_mark?","skip_verify?"} -> 200 Moodle
DELETE /api/moodles/{id}                 -> 204 (owner-only; deletes connection & cached session)
POST   /api/moodles/{id}/session         {"cookies","name?","moodle_email?"} -> 200 Moodle (owner or linked recipient browser re-auth)
DELETE /api/moodles/{id}/session         -> 204 (owner-only; drops cached session & saved cookies)

GET    /api/moodles/{id}/shares                   -> 200 {shares: [...], invites: [...]} (owner-only)
POST   /api/moodles/{id}/shares/invites           -> 201 {id, moodle_id, token, share_url, deep_link, expires_at} (owner-only, single-use)
DELETE /api/moodles/{id}/shares/invites/{inviteId}-> 204 (owner-only; revokes pending invite)
DELETE /api/moodles/{id}/shares/{userId}          -> 204 (owner-only; revokes recipient access & hides history)
DELETE /api/moodles/{id}/leave                    -> 204 (recipient leaves shared Moodle)
POST   /api/shares/accept                         {"token","alias?"} -> 200 Moodle (redeems single-use invite)

POST   /api/warm                         {"moodle_id?","moodle_url?"} -> 200 {warmed: [...]}
POST   /api/attendance/mark              {"link","moodle_id?"} -> SSE stream (step + account_result? + result)
GET    /api/attendance/history?limit=20  -> 200 {marks: [{id, moodle_id, moodle_name, triggered_by_email, triggered_by_self, status, code, ...}]}
```

### Typed Result Codes (`result.code`)

- `confirmed` — attendance recorded (`method`: `auto` or `form`)
- `already_marked` — attendance was already recorded (`status`: `confirmed`, `method`: `already`)
- `partial_confirmed` — multi-account mark confirmed some matching accounts while at least one failed (`results` contains per-account outcomes)
- `window_expired` — attendance window closed/timed out (`status`: `timeout`)
- `bad_credentials` — Moodle rejected stored credentials
- `mfa_required` — Moodle/IdP requires an OTP/MFA code
- `password_required` — attendance session requires an instructor-set student password
- `moodle_not_configured` — link does not match a connected Moodle
- `auto_mark_disabled` — all matching Moodle accounts have `auto_mark` disabled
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
| `APK_PATH` | `moodlemark-release.apk` | Android APK served on `/moodlemark.apk` (versionCode/versionName auto-parsed from manifest) |
| `PUBLIC_URL` | *(derived from request)* | Canonical public URL for the landing page & share links |
| `REPO_URL` | `https://github.com/Hillel-Nagid/moodlemark` | Source link shown on the landing page |
| `APP_VERSION` | `2.1.0` | Fallback version string (also settable via `-ldflags`) |
| `APP_VERSION_CODE` | `3` | Fallback Android `versionCode` if APK manifest cannot be parsed |
| `MIN_ANDROID_VERSION_CODE` | `0` | Minimum allowed Android `versionCode` for mandatory in-app updates (`0` = optional only) |
| `UPDATE_NOTES` | *(empty)* | Optional release notes displayed in mobile update prompts |
| `UPDATE_POLICY_FILE` | `<DB_DIR>/update-policy.json` | Optional hot-reloaded JSON file overriding `min_version_code` / `release_notes` without restart |
| `ANDROID_APP_CERT_SHA256` | *(empty)* | Optional comma-separated SHA-256 signing cert fingerprint(s) for `/.well-known/assetlinks.json` |
| `SHARE_INVITE_TTL` | `24h` | Expiration window for single-use Moodle sharing links |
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

## GitHub Actions Deployment

Pushes to `main` (and manual **Actions -> Deploy -> Run workflow** dispatches) run `.github/workflows/deploy.yml`, which vets and tests the Go backend, builds a static Linux binary with version metadata, tests and signs the Android release APK, atomically deploys the Docker runtime stack over SSH, ensures non-root `/var/lib/moodlemark` ownership, and verifies both `/healthz` and the live `/api/apk/info` SHA-256 against the newly built APK.

### 1. One-Time Server Prerequisites

On your Linux production server:

```bash
# Install Docker Engine + Compose v2 plugin (Ubuntu/Debian example)
sudo apt-get update && sudo apt-get install -y docker.io docker-compose-v2
sudo systemctl enable --now docker

# Allow the deploy SSH user to manage Docker without root SSH login
sudo usermod -aG docker "$USER"

# Create the deploy directory owned by the deploy user
sudo mkdir -p /opt/moodlemark
sudo chown "$USER:$USER" /opt/moodlemark
```

- Point your reverse proxy (Caddy / Nginx / Traefik) to `http://127.0.0.1:9623` (make sure SSE buffering is disabled on `/api/attendance/mark`, e.g. `proxy_buffering off;` in Nginx).
- If you previously installed the legacy root systemd git-polling timer, disable and remove it so it does not compete with GitHub Actions:
  ```bash
  sudo systemctl disable --now moodlemark-autodeploy.timer moodlemark-autodeploy.service
  sudo rm -f /etc/systemd/system/moodlemark-autodeploy.timer /etc/systemd/system/moodlemark-autodeploy.service /usr/local/bin/moodlemark-autodeploy
  sudo systemctl daemon-reload
  ```

### 2. Required GitHub Repository Secrets

Configure these under **Settings -> Secrets and variables -> Actions -> Secrets**:

| Secret | Description |
|---|---|
| `DEPLOY_HOST` | Production server hostname or IP address |
| `DEPLOY_USER` | SSH user on the server (in the `docker` group) |
| `DEPLOY_SSH_KEY` | Dedicated SSH private key authorized in `~DEPLOY_USER/.ssh/authorized_keys` |
| `ANDROID_KEYSTORE_BASE64` | Single-line Base64-encoded `.jks` release keystore |
| `ANDROID_KEYSTORE_PASSWORD` | Release keystore password |
| `ANDROID_KEY_ALIAS` | Signing key alias inside the keystore (e.g. `moodlemark`) |
| `ANDROID_KEY_PASSWORD` | Signing key password |

Generate `ANDROID_KEYSTORE_BASE64` without line wraps:

```bash
# Linux / macOS
base64 -w 0 /path/to/moodlemark-release.jks 2>/dev/null || base64 /path/to/moodlemark-release.jks | tr -d '\n'
```

```powershell
# Windows PowerShell
[Convert]::ToBase64String([IO.File]::ReadAllBytes("C:\path\to\moodlemark-release.jks"))
```

### 3. Optional GitHub Variables (or Secrets)

Configure under **Settings -> Secrets and variables -> Actions -> Variables** (or Secrets):

| Name | Default | Description |
|---|---|---|
| `DEPLOY_ARCH` | `amd64` | Server CPU architecture (`amd64` or `arm64`) |
| `DEPLOY_PORT` | `22` | Server SSH port |
| `DEPLOY_PATH` | `/opt/moodlemark` | Remote directory for compose/runtime files and `.env` |
| `DEPLOY_KNOWN_HOSTS` | *(auto-scanned)* | Pinned `ssh-keyscan` host key line(s) for strict host verification |
| `DATA_DIR` | `/var/lib/moodlemark` | Persistent host directory for `moodlemark.db` and `moodlemark.key` |
| `PUBLIC_URL` | *(derived from request)* | Canonical public HTTPS URL written to remote `.env` |

### 4. Manual Local Deploy

The same script supports direct manual deploys without hardcoding any host:

```bash
DEPLOY_HOST=your.server.example \
DEPLOY_USER=deploy \
DEPLOY_ARCH=amd64 \
SSH_KEY_FILE=~/.ssh/moodlemark_deploy \
./deploy/deploy.sh
```
