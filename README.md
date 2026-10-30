# moodlemark

A Go service that marks attendance on Moodle from short-TTL links, as fast and
as dependably as possible.

It stores Moodle instances and per-user Moodle credentials (email+password,
many-to-many) in SQLite, pre-warms authenticated Moodle sessions, and — when
an attendance link arrives — opens it with the warm session, verifies the
attendance was **actually recorded**, and if opening alone was not enough it
alerts the sender and submits the manual attendance form found on the page.
If the window says it timed out, it says so and stops. Every step is streamed
to the requester over an SSE keep-alive connection, and the connection is
closed as soon as the final result (success or give-up) is delivered.

Login works on classic Moodle sites (logintoken form) and on sites that
front the login with an SSO IdP (SAML/SimpleSAMLphp chains): the client
posts the stored email+password to the IdP's credentials form and follows
the hidden-field SAML relays back into Moodle — verified against a live
university Moodle.

## Why it is fast

| Trick | Effect |
|---|---|
| `POST /api/warm` before the link is sent | the Moodle login is already done; the link open is the first Moodle round trip |
| Warm session cache with liveness re-checks | no login latency on the critical path |
| Shared keep-alive transports + periodic TCP pings per Moodle host | no TCP/TLS handshake on the critical path |
| Pre-fetched anonymous login sessions with CSRF tokens | a cold login costs one round trip instead of two |
| Single-round-trip verification from the opened page itself | confirmation latency is just the page analysis |

## API

Auth is email+password only. All protected routes take `Authorization: Bearer
<token>` (or `?access_token=` for SSE clients that cannot set headers).

```
POST /api/auth/register      {"email","password"}            -> 201
POST /api/auth/login         {"email","password"}            -> {"token"}
POST /api/auth/logout                                        -> {"ok"}
GET  /api/moodles                                            -> list (+ has_credentials)
POST /api/moodles            {"url","name"}                  -> moodle (url is canonicalized)
POST /api/moodles/{id}/credentials {"moodle_email","moodle_password"}
GET  /api/moodles/{id}/credentials                          -> metadata only
POST /api/warm               {"moodle_url"}                   -> warm session info
                                                               (omit moodle_url: warms your only registered Moodle;
                                                                409 + list when several are registered)
POST /api/attendance/mark    {"link"}                        -> SSE stream
GET  /healthz
```

`POST /api/attendance/mark` replies `text/event-stream`:

```
event: step
data: {"event":"step","phase":"session","status":"warm","message":"warm session reused (no login round trips)"}
event: step
data: {"event":"step","phase":"open","status":"ok","message":"link opened (HTTP 200)","http_status":200,"latency_ms":18}
event: step
data: {"event":"step","phase":"verify","status":"ok","message":"attendance recorded confirmation found on the page"}
event: result
data: {"status":"confirmed","marked":true,"method":"auto","total_ms":23}
```

`result.status` is one of:

- `confirmed` — attendance is recorded in Moodle (`method`: `auto` or `manual`)
- `timeout` — the window says it timed out; the server stops
- `failed` — could not confirm; `detail` explains why

Keepalive comments (`: keepalive`) are sent every second while longer steps
run. The connection closes after the `result` event.

## Android client

`android/` holds a native Kotlin app that pairs with the server:

- **Share from any QR scanner**: scanner apps' *share* action sends the
  scanned link straight to Moodlemark; the app extracts the URL and starts
  marking immediately.
- **Foreground service + notifications**: marking runs in a foreground
  service (it survives the scanner being in front or the phone locking, and
  finishes inside the link's TTL). Every streamed step updates a live
  notification, and the final outcome — *Attendance confirmed* / *window
  timed out* / *not marked* — arrives as a high-priority notification.
- **Server login vs Moodle registration — two separate things**: the top
  card logs you into the moodlemark *server* (its own account). Your Moodle
  sites and their email+password credentials are registered in the *Your
  Moodles* card, straight from the phone (*Add Moodle / update
  credentials*).
- **Warm with selection**: the *Your Moodles* card lists every Moodle you
  have credentials for as radio buttons. With one Moodle it is selected
  automatically; with several you pick the one to warm, and the choice is
  remembered. *Warm selected session* pre-authenticates it before class.
  You can also paste a link and mark manually.

Build (Android SDK 34, JDK 17+, Gradle wrapper included):

```bash
cd android
./gradlew assembleDebug          # app/build/outputs/apk/debug/app-debug.apk
./gradlew testDebugUnitTest
```

On the phone: enter the server URL (the machine running moodlemark,
reachable from the phone, e.g. `http://192.168.1.20:9623`), log in with
your server account, register your Moodle + its credentials in the *Your
Moodles* card, warm, and share QR-scanned links to the app.

## Run

```bash
go build -o moodlemark ./cmd/moodlemark
./moodlemark -addr :9623           # DB: ./moodlemark.db, key: ./moodlemark.key
```

Configuration via env: `ADDR`, `DB_PATH`, `KEY_FILE`, `SESSION_FRESHNESS`,
`MARK_DEADLINE`, `LOGIN_TIMEOUT`, `OPEN_TIMEOUT`, `SUBMIT_TIMEOUT`,
`PING_INTERVAL`, `TOKEN_TTL` (all durations, e.g. `15s`).

### Example session

```bash
curl -s -XPOST localhost:9623/api/auth/register -d '{"email":"me@example.com","password":"hunter2hunter2"}'
TOKEN=$(curl -s -XPOST localhost:9623/api/auth/login -d '{"email":"me@example.com","password":"hunter2hunter2"}' | jq -r .token)
curl -s -XPOST localhost:9623/api/moodles -H "Authorization: Bearer $TOKEN" -d '{"url":"https://moodle.example.com","name":"Uni"}'
curl -s -XPOST localhost:9623/api/moodles/1/credentials -H "Authorization: Bearer $TOKEN" -d '{"moodle_email":"me@example.com","moodle_password":"secret"}'

# before the attendance link is sent:
curl -s -XPOST localhost:9623/api/warm -H "Authorization: Bearer $TOKEN" -d '{"moodle_url":"https://moodle.example.com"}'

# when the link arrives:
curl -N -XPOST localhost:9623/api/attendance/mark -H "Authorization: Bearer $TOKEN" -d '{"link":"https://moodle.example.com/.../att?token=xyz"}'
```

## Test against a real local Moodle

`dev/moodle/setup.sh` provisions a **real Moodle 4.5** (official sources,
Apache + mod_php 8.3, MariaDB, stock theme and login flow — no mocks) at
`http://localhost:9622`, plus a small `local_quickatt` plugin that serves the
kind of link under test: opening it with a valid session marks the student
present; `manual` mode renders a status form (like core attendance plugins)
that must be submitted; links carry a configurable TTL (default 15s) and time
out with an explicit message. Requires sudo; idempotent.

```bash
bash dev/moodle/setup.sh          # provision Moodle + plugin + test users
bash dev/run-e2e.sh               # unit + integration + real-Moodle e2e suite
```

The e2e suite asserts, per scenario, that the service confirms **and** that
the real Moodle database actually contains the mark (ground-truth check via
the plugin CLI), within the 15s TTL:

- warm session auto-mark (must beat the TTL, must reuse the warm session)
- cold-session login path (still inside the TTL)
- manual fallback (sender is warned, form submitted, mark recorded)
- timed-out window (sender told, no fallback attempted, no marks)
- re-opening an already-marked link (idempotent confirmation)
- invalid token / bad credentials (clear failures)
- concurrent marks through one shared warm session

Moodle admin: `admin` / `Admin-pass-123!`; test students:
`student1@example.com` / `student2@example.com`, password `Passw0rd!`.

To drive the local Moodle by hand:

```bash
sudo -u www-data php /var/www/moodle/local/quickatt/cli/create_session.php --ttl=15 --mode=auto
# prints a link, e.g. http://localhost:9622/local/quickatt/mark.php?token=Ab12...
sudo -u www-data php /var/www/moodle/local/quickatt/cli/check_marks.php --token=Ab12...
```
