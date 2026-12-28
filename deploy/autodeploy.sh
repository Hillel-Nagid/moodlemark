#!/usr/bin/env bash
# Server-side auto-deploy runner for mark.syncer.net.
# Triggered every 60 seconds by moodlemark-autodeploy.timer.
set -euo pipefail

REPO_DIR="/opt/moodlemark/repo"
STATE_FILE="/var/lib/moodlemark/.deployed_sha"
ENV_FILE="/etc/moodlemark/autodeploy.env"
LOCK_FILE="/run/moodlemark-autodeploy.lock"

exec 9>"$LOCK_FILE"
if ! flock -n 9; then
  exit 0
fi

if [ -f "$ENV_FILE" ]; then
  # shellcheck disable=SC1090
  source "$ENV_FILE"
fi

export PATH="/usr/local/go/bin:${PATH}"
export ANDROID_HOME="${ANDROID_HOME:-/opt/android-sdk}"

cd "$REPO_DIR"
git fetch origin main --quiet

REMOTE_SHA="$(git rev-parse origin/main)"
CURRENT_SHA=""
if [ -f "$STATE_FILE" ]; then
  CURRENT_SHA="$(cat "$STATE_FILE" || true)"
fi

if [ "$REMOTE_SHA" = "$CURRENT_SHA" ] && [ "${FORCE_DEPLOY:-0}" != "1" ]; then
  exit 0
fi

echo "[autodeploy] Detected new main commit: ${REMOTE_SHA} (was: ${CURRENT_SHA:-none})"
git reset --hard "$REMOTE_SHA"

echo "[autodeploy] 1/4 Running Go unit tests & building linux/arm64 binary..."
go test -race ./internal/... -count=1
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o /opt/moodlemark/moodlemark ./cmd/moodlemark
install -m 0755 /opt/moodlemark/moodlemark /usr/local/bin/moodlemark

if [ -n "${ANDROID_KEYSTORE_PATH:-}" ] && [ -f "${ANDROID_KEYSTORE_PATH}" ] && [ -n "${ANDROID_KEYSTORE_PASSWORD:-}" ]; then
  echo "[autodeploy] 2/4 Building signed release APK (:app)..."
  (cd android && ./gradlew --no-daemon :app:testDebugUnitTest :app:assembleRelease)
  install -m 0644 android/app/build/outputs/apk/release/app-release.apk /var/lib/moodlemark/moodlemark-release.apk
else
  echo "[autodeploy] 2/4 Skipping APK build (keystore not configured)"
fi

echo "[autodeploy] 3/4 Building and restarting moodlemark Docker container..."
cp deploy/Dockerfile.runtime /opt/moodlemark/Dockerfile
cp docker-compose.yml /opt/moodlemark/docker-compose.yml
cd /opt/moodlemark
docker build -t moodlemark:latest .
CONTAINER_UID="$(docker run --rm --entrypoint id moodlemark:latest -u)"
CONTAINER_GID="$(docker run --rm --entrypoint id moodlemark:latest -g)"
chown -R "${CONTAINER_UID}:${CONTAINER_GID}" /var/lib/moodlemark
docker compose up -d --force-recreate

echo "[autodeploy] 4/4 Verifying health check..."
for i in $(seq 1 15); do
  if curl -fsS http://127.0.0.1:9623/healthz >/dev/null 2>&1; then
    echo "$REMOTE_SHA" > "$STATE_FILE"
    echo "[autodeploy] Successfully deployed ${REMOTE_SHA}!"
    curl -fsS http://127.0.0.1:9623/api/apk/info
    echo ""
    exit 0
  fi
  sleep 1
done

echo "[autodeploy] ERROR: container failed health check after deploying ${REMOTE_SHA}" >&2
docker logs moodlemark --tail 50
exit 1
