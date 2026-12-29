#!/usr/bin/env bash
# Direct SSH deployment script for MoodleMark.
#
# Works in two modes:
#   1. CI mode (SKIP_BUILD=1): uploads pre-built BINARY_PATH and APK_PATH from
#      GitHub Actions, performs an atomic remote swap + Docker rebuild, repairs
#      non-root /var/lib/moodlemark ownership if upgrading from v1, and verifies
#      /healthz + /api/apk/info SHA-256 live on the server.
#   2. Manual mode (default): runs Go vet/tests, cross-compiles the Linux server
#      binary, optionally builds the signed Android APK when keystore config is
#      present, then deploys and verifies on the target server.
#
# Required environment variables:
#   DEPLOY_HOST            Remote server hostname or IP
#   DEPLOY_USER            Remote SSH username
#   SSH_KEY_FILE           Path to SSH private key file
#
# Optional environment variables:
#   DEPLOY_PORT            SSH port (default: 22)
#   DEPLOY_PATH            Remote deploy directory (default: /opt/moodlemark)
#   DEPLOY_ARCH            Target Linux Go architecture: amd64|arm64 (default: amd64)
#   DATA_DIR               Remote persistent data dir (default: /var/lib/moodlemark)
#   KNOWN_HOSTS_FILE       Optional pinned SSH known_hosts file
#   PUBLIC_URL             Optional canonical public URL to persist in remote .env
#   HEALTH_TIMEOUT         Seconds to wait for /healthz 200 (default: 30)
#   SKIP_BUILD             Set to 1 when CI already built BINARY_PATH & APK_PATH
#   REQUIRE_APK            Set to 1 to fail if APK_PATH is missing
#   BINARY_PATH            Path to pre-built Linux binary (default: dist/moodlemark)
#   APK_PATH               Path to signed release APK (default: dist/moodlemark-release.apk)
#   EXPECTED_APK_SHA256    Expected SHA-256 of APK to verify via /api/apk/info
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "$REPO_ROOT"

DEPLOY_HOST="${DEPLOY_HOST:-}"
DEPLOY_USER="${DEPLOY_USER:-}"
DEPLOY_PORT="${DEPLOY_PORT:-22}"
DEPLOY_PATH="${DEPLOY_PATH:-/opt/moodlemark}"
DEPLOY_ARCH="${DEPLOY_ARCH:-amd64}"
DATA_DIR="${DATA_DIR:-/var/lib/moodlemark}"
SSH_KEY_FILE="${SSH_KEY_FILE:-}"
KNOWN_HOSTS_FILE="${KNOWN_HOSTS_FILE:-}"
PUBLIC_URL="${PUBLIC_URL:-}"
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-30}"
SKIP_BUILD="${SKIP_BUILD:-0}"
REQUIRE_APK="${REQUIRE_APK:-0}"
BINARY_PATH="${BINARY_PATH:-dist/moodlemark}"
APK_PATH="${APK_PATH:-dist/moodlemark-release.apk}"
EXPECTED_APK_SHA256="${EXPECTED_APK_SHA256:-}"

missing=()
[ -n "$DEPLOY_HOST" ] || missing+=("DEPLOY_HOST")
[ -n "$DEPLOY_USER" ] || missing+=("DEPLOY_USER")
[ -n "$SSH_KEY_FILE" ] || missing+=("SSH_KEY_FILE")
if [ "${#missing[@]}" -gt 0 ]; then
  echo "Error: missing required environment variable(s): ${missing[*]}" >&2
  exit 1
fi

if [ ! -f "$SSH_KEY_FILE" ]; then
  echo "Error: SSH_KEY_FILE not found: $SSH_KEY_FILE" >&2
  exit 1
fi

case "$DEPLOY_ARCH" in
  amd64|arm64) ;;
  *)
    echo "Error: unsupported DEPLOY_ARCH='$DEPLOY_ARCH' (expected 'amd64' or 'arm64')" >&2
    exit 1
    ;;
esac

if ! [[ "$DEPLOY_PORT" =~ ^[0-9]+$ ]] || [ "$DEPLOY_PORT" -lt 1 ] || [ "$DEPLOY_PORT" -gt 65535 ]; then
  echo "Error: invalid DEPLOY_PORT='$DEPLOY_PORT'" >&2
  exit 1
fi

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "Error: neither sha256sum nor shasum found" >&2
    exit 1
  fi
}

if [ "$SKIP_BUILD" != "1" ]; then
  APP_VERSION="${APP_VERSION:-$(sed -n 's/.*versionName *= *"\([^"]*\)".*/\1/p' android/app/build.gradle.kts | head -n 1)}"
  APP_VERSION="${APP_VERSION:-2.1.0}"
  APP_VERSION_CODE="${APP_VERSION_CODE:-$(sed -n 's/.*versionCode *= *\([0-9][0-9]*\).*/\1/p' android/app/build.gradle.kts | head -n 1)}"
  APP_VERSION_CODE="${APP_VERSION_CODE:-3}"

  echo "==> 1. Running Go vet and tests"
  go vet ./...
  go test -race -count=1 ./...

  echo "==> 2. Building linux/${DEPLOY_ARCH} server binary (version ${APP_VERSION}, code ${APP_VERSION_CODE})"
  mkdir -p "$(dirname "$BINARY_PATH")"
  CGO_ENABLED=0 GOOS=linux GOARCH="$DEPLOY_ARCH" \
    go build -trimpath -ldflags="-s -w -X moodlemark/internal/config.AppVersion=${APP_VERSION} -X moodlemark/internal/config.AppVersionCode=${APP_VERSION_CODE}" \
    -o "$BINARY_PATH" ./cmd/moodlemark

  if { [ -n "${ANDROID_KEYSTORE_PATH:-}" ] && [ -n "${ANDROID_KEYSTORE_PASSWORD:-}" ]; } || [ -f android/keystore.properties ]; then
    echo "==> 3. Testing and building signed release APK"
    chmod +x android/gradlew
    (cd android && ./gradlew --no-daemon :app:testDebugUnitTest :app:assembleRelease)
    mkdir -p "$(dirname "$APK_PATH")"
    cp android/app/build/outputs/apk/release/app-release.apk "$APK_PATH"
  else
    echo "==> 3. Skipping APK build (no ANDROID_KEYSTORE_PATH/ANDROID_KEYSTORE_PASSWORD or android/keystore.properties)"
  fi
fi

if [ ! -s "$BINARY_PATH" ]; then
  echo "Error: server binary not found or empty at $BINARY_PATH" >&2
  exit 1
fi

HAS_APK=0
if [ -s "$APK_PATH" ]; then
  HAS_APK=1
  if [ -z "$EXPECTED_APK_SHA256" ]; then
    EXPECTED_APK_SHA256="$(sha256_file "$APK_PATH")"
  fi
elif [ "$REQUIRE_APK" = "1" ]; then
  echo "Error: REQUIRE_APK=1 but APK not found or empty at $APK_PATH" >&2
  exit 1
fi

SSH_COMMON_OPTS=(
  -i "$SSH_KEY_FILE"
  -o BatchMode=yes
  -o ConnectTimeout=15
  -o ServerAliveInterval=15
  -o ServerAliveCountMax=3
)

if [ -n "$KNOWN_HOSTS_FILE" ] && [ -s "$KNOWN_HOSTS_FILE" ]; then
  SSH_COMMON_OPTS+=(
    -o StrictHostKeyChecking=yes
    -o "UserKnownHostsFile=${KNOWN_HOSTS_FILE}"
  )
else
  SSH_COMMON_OPTS+=(
    -o StrictHostKeyChecking=accept-new
  )
fi

SSH_OPTS=(-p "$DEPLOY_PORT" "${SSH_COMMON_OPTS[@]}")
SCP_OPTS=(-P "$DEPLOY_PORT" "${SSH_COMMON_OPTS[@]}")

RELEASE_ID="moodlemark-stage-$(date -u +%Y%m%dT%H%M%SZ)-$$"
REMOTE_STAGE="/tmp/${RELEASE_ID}"

echo "==> Staging release artifacts to ${DEPLOY_USER}@${DEPLOY_HOST}:${REMOTE_STAGE} (port ${DEPLOY_PORT})"
ssh "${SSH_OPTS[@]}" "${DEPLOY_USER}@${DEPLOY_HOST}" "mkdir -p '${REMOTE_STAGE}' && chmod 700 '${REMOTE_STAGE}'"

# Normalize artifact filenames locally in a temp dir so remote staging names are exact.
LOCAL_STAGE="$(mktemp -d)"
cleanup_local() {
  rm -rf "$LOCAL_STAGE"
}
trap cleanup_local EXIT

cp "$BINARY_PATH" "${LOCAL_STAGE}/moodlemark"
cp deploy/Dockerfile.runtime "${LOCAL_STAGE}/Dockerfile.runtime"
cp docker-compose.yml "${LOCAL_STAGE}/docker-compose.yml"
cp deploy/deploy.sh "${LOCAL_STAGE}/deploy.sh"

UPLOAD_FILES=(
  "${LOCAL_STAGE}/moodlemark"
  "${LOCAL_STAGE}/Dockerfile.runtime"
  "${LOCAL_STAGE}/docker-compose.yml"
  "${LOCAL_STAGE}/deploy.sh"
)
if [ "$HAS_APK" = "1" ]; then
  cp "$APK_PATH" "${LOCAL_STAGE}/moodlemark-release.apk"
  UPLOAD_FILES+=("${LOCAL_STAGE}/moodlemark-release.apk")
fi

scp "${SCP_OPTS[@]}" "${UPLOAD_FILES[@]}" "${DEPLOY_USER}@${DEPLOY_HOST}:${REMOTE_STAGE}/"

echo "==> Deploying to ${DEPLOY_PATH} on ${DEPLOY_HOST} and verifying health"
ssh "${SSH_OPTS[@]}" "${DEPLOY_USER}@${DEPLOY_HOST}" bash -s -- \
  "$REMOTE_STAGE" \
  "$DEPLOY_PATH" \
  "$DATA_DIR" \
  "$DEPLOY_ARCH" \
  "$EXPECTED_APK_SHA256" \
  "$PUBLIC_URL" \
  "$HEALTH_TIMEOUT" <<'REMOTE_EOF'
set -euo pipefail

REMOTE_STAGE="$1"
DEPLOY_PATH="$2"
DATA_DIR="$3"
DEPLOY_ARCH="$4"
EXPECTED_APK_SHA256="$5"
PUBLIC_URL="$6"
HEALTH_TIMEOUT="$7"

cleanup_remote() {
  rm -rf "$REMOTE_STAGE"
}
trap cleanup_remote EXIT

# 1. Verify server CPU architecture matches the uploaded binary.
UNAME_M="$(uname -m)"
case "$UNAME_M" in
  x86_64) SERVER_ARCH="amd64" ;;
  aarch64|arm64) SERVER_ARCH="arm64" ;;
  *) SERVER_ARCH="$UNAME_M" ;;
esac
if [ "$SERVER_ARCH" != "$DEPLOY_ARCH" ]; then
  echo "ERROR: Binary was built for '${DEPLOY_ARCH}', but server architecture is '${SERVER_ARCH}' (${UNAME_M})." >&2
  echo "Set GitHub Actions variable DEPLOY_ARCH=${SERVER_ARCH} and re-run." >&2
  exit 1
fi

# 2. Detect Docker access (prefer docker group; fall back to passwordless sudo).
DOCKER=(docker)
if ! docker info >/dev/null 2>&1; then
  if command -v sudo >/dev/null 2>&1 && sudo -n docker info >/dev/null 2>&1; then
    DOCKER=(sudo -n docker)
  else
    echo "ERROR: Cannot talk to Docker daemon as user '$(id -un)'." >&2
    echo "Add '$(id -un)' to the docker group (sudo usermod -aG docker $(id -un)) or grant passwordless sudo for docker." >&2
    exit 1
  fi
fi

if ! "${DOCKER[@]}" compose version >/dev/null 2>&1; then
  echo "ERROR: 'docker compose' v2 plugin is required on the server." >&2
  exit 1
fi

# 3. Ensure deploy directory exists and is writable by the deploy user.
if [ ! -d "$DEPLOY_PATH" ]; then
  if ! mkdir -p "$DEPLOY_PATH" 2>/dev/null; then
    if command -v sudo >/dev/null 2>&1 && sudo -n mkdir -p "$DEPLOY_PATH" 2>/dev/null; then
      sudo -n chown "$(id -u):$(id -g)" "$DEPLOY_PATH"
    else
      echo "ERROR: Cannot create ${DEPLOY_PATH}. Run once on the server: sudo mkdir -p ${DEPLOY_PATH} && sudo chown $(id -un):$(id -gn) ${DEPLOY_PATH}" >&2
      exit 1
    fi
  fi
elif [ ! -w "$DEPLOY_PATH" ]; then
  if command -v sudo >/dev/null 2>&1 && sudo -n chown "$(id -u):$(id -g)" "$DEPLOY_PATH" 2>/dev/null; then
    :
  else
    echo "ERROR: ${DEPLOY_PATH} is not writable by $(id -un). Run once: sudo chown -R $(id -un):$(id -gn) ${DEPLOY_PATH}" >&2
    exit 1
  fi
fi

# 4. Atomic swap of staged release files into DEPLOY_PATH (preserving .env and data).
atomic_install() {
  local mode="$1" src="$2" dst="$3"
  local tmp="${dst}.tmp.$$"
  install -m "$mode" "$src" "$tmp"
  mv -f "$tmp" "$dst"
}

atomic_install 0755 "${REMOTE_STAGE}/moodlemark" "${DEPLOY_PATH}/moodlemark"
atomic_install 0644 "${REMOTE_STAGE}/Dockerfile.runtime" "${DEPLOY_PATH}/Dockerfile.runtime"
atomic_install 0644 "${REMOTE_STAGE}/Dockerfile.runtime" "${DEPLOY_PATH}/Dockerfile"
atomic_install 0644 "${REMOTE_STAGE}/docker-compose.yml" "${DEPLOY_PATH}/docker-compose.yml"
atomic_install 0755 "${REMOTE_STAGE}/deploy.sh" "${DEPLOY_PATH}/deploy.sh"

if [ -f "${REMOTE_STAGE}/moodlemark-release.apk" ]; then
  atomic_install 0644 "${REMOTE_STAGE}/moodlemark-release.apk" "${DEPLOY_PATH}/moodlemark-release.apk"
fi

# 5. Preserve existing .env; only upsert PUBLIC_URL if explicitly provided.
ENV_FILE="${DEPLOY_PATH}/.env"
if [ -n "$PUBLIC_URL" ]; then
  tmp_env="${ENV_FILE}.tmp.$$"
  if [ -f "$ENV_FILE" ]; then
    grep -v '^PUBLIC_URL=' "$ENV_FILE" > "$tmp_env" || true
  else
    : > "$tmp_env"
  fi
  printf 'PUBLIC_URL=%s\n' "$PUBLIC_URL" >> "$tmp_env"
  chmod 0600 "$tmp_env"
  mv -f "$tmp_env" "$ENV_FILE"
fi

# 6. Warn or disable legacy competing systemd units if still active.
if command -v systemctl >/dev/null 2>&1; then
  for unit in moodlemark.service moodlemark-autodeploy.timer; do
    if systemctl is-active --quiet "$unit" 2>/dev/null; then
      if command -v sudo >/dev/null 2>&1 && sudo -n systemctl disable --now "$unit" 2>/dev/null; then
        echo "Disabled legacy systemd unit: ${unit}"
      else
        echo "WARNING: Legacy systemd unit '${unit}' is active and may conflict with GitHub Actions deploys." >&2
      fi
    fi
  done
fi

# 7. Rebuild runtime Docker image.
cd "$DEPLOY_PATH"
DOCKERFILE=Dockerfile.runtime DATA_DIR="$DATA_DIR" "${DOCKER[@]}" compose build

# 8. Non-root volume upgrade safety: ensure DATA_DIR (and any v1 root-owned
#    moodlemark.db / moodlemark.key / secret.key) is owned by container user 10001:10001
#    without needing host sudo or running the long-lived service as root.
"${DOCKER[@]}" run --rm --user 0:0 \
  -v "${DATA_DIR}:/var/lib/moodlemark" \
  --entrypoint /bin/sh moodlemark:latest \
  -c 'chown -R 10001:10001 /var/lib/moodlemark && chmod 0750 /var/lib/moodlemark && for k in moodlemark.key secret.key; do [ -f "/var/lib/moodlemark/$k" ] && chmod 0600 "/var/lib/moodlemark/$k" || true; done'

# 9. Recreate and start the container cleanly.
DOCKERFILE=Dockerfile.runtime DATA_DIR="$DATA_DIR" "${DOCKER[@]}" compose up -d --force-recreate --remove-orphans

# 10. Post-deploy live health & APK checksum verification.
HEALTH_OK=0
for _ in $(seq 1 "$HEALTH_TIMEOUT"); do
  HTTP_CODE="$(curl -sS -o /tmp/moodlemark-healthz.$$ -w '%{http_code}' http://127.0.0.1:9623/healthz 2>/dev/null || echo '000')"
  if [ "$HTTP_CODE" = "200" ]; then
    HEALTH_OK=1
    break
  fi
  sleep 1
done

if [ "$HEALTH_OK" != "1" ]; then
  echo "ERROR: MoodleMark did not return HTTP 200 on /healthz within ${HEALTH_TIMEOUT}s" >&2
  rm -f /tmp/moodlemark-healthz.$$
  DOCKERFILE=Dockerfile.runtime DATA_DIR="$DATA_DIR" "${DOCKER[@]}" compose logs --tail=60 >&2 || true
  exit 1
fi

echo "Health check OK: $(cat /tmp/moodlemark-healthz.$$)"
rm -f /tmp/moodlemark-healthz.$$

APK_INFO="$(curl -fsS http://127.0.0.1:9623/api/apk/info)"
echo "APK info: ${APK_INFO}"

if [ -n "$EXPECTED_APK_SHA256" ]; then
  APK_INFO_COMPACT="$(printf '%s' "$APK_INFO" | tr -d ' \t\r\n')"
  case "$APK_INFO_COMPACT" in
    *'"available":true'*'"sha256":"'"${EXPECTED_APK_SHA256}"'"'*|*'"sha256":"'"${EXPECTED_APK_SHA256}"'"'*'"available":true'*)
      echo "APK verification OK (available=true, sha256=${EXPECTED_APK_SHA256})"
      ;;
    *)
      echo "ERROR: /api/apk/info failed verification (expected available=true and sha256=${EXPECTED_APK_SHA256})" >&2
      DOCKERFILE=Dockerfile.runtime DATA_DIR="$DATA_DIR" "${DOCKER[@]}" compose logs --tail=60 >&2 || true
      exit 1
      ;;
  esac
fi
REMOTE_EOF
