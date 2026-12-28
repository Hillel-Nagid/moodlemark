#!/usr/bin/env bash
# Builds the signed Android APK (:app), cross-compiles the linux/arm64
# moodlemark server binary, uploads the artifacts and Docker stack to the
# production server, and starts/updates the Docker container.
set -euo pipefail

cd "$(dirname "$0")/.."

DEPLOY_HOST="${DEPLOY_HOST:-84.13.75.208}"
DEPLOY_USER="${DEPLOY_USER:-ubuntu}"
SSH_KEY_FILE="${SSH_KEY_FILE:-}"

if [ -z "$SSH_KEY_FILE" ]; then
  echo "Error: set SSH_KEY_FILE=/path/to/ssh-key.key" >&2
  exit 1
fi

echo "==> 1. Running Go tests"
go test -race ./internal/... -count=1

echo "==> 2. Building linux/arm64 server binary"
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o dist/moodlemark ./cmd/moodlemark

if [ -n "${ANDROID_KEYSTORE_PATH:-}" ] && [ -n "${ANDROID_KEYSTORE_PASSWORD:-}" ]; then
  echo "==> 3. Building signed release APK (:app)"
  (cd android && ./gradlew :app:testDebugUnitTest :app:assembleRelease)
  cp android/app/build/outputs/apk/release/app-release.apk dist/moodlemark-release.apk
else
  echo "==> 3. Skipping APK build (set ANDROID_KEYSTORE_PATH and ANDROID_KEYSTORE_PASSWORD to build signed APK)"
fi

echo "==> 4. Deploying Docker stack and artifacts to ${DEPLOY_USER}@${DEPLOY_HOST}"
SSH_OPTS=(-i "$SSH_KEY_FILE" -o StrictHostKeyChecking=accept-new -o BatchMode=yes)

scp "${SSH_OPTS[@]}" dist/moodlemark "${DEPLOY_USER}@${DEPLOY_HOST}:/tmp/moodlemark-new"
scp "${SSH_OPTS[@]}" deploy/Dockerfile.runtime "${DEPLOY_USER}@${DEPLOY_HOST}:/tmp/Dockerfile"
scp "${SSH_OPTS[@]}" docker-compose.yml "${DEPLOY_USER}@${DEPLOY_HOST}:/tmp/docker-compose.yml"

if [ -f dist/moodlemark-release.apk ]; then
  scp "${SSH_OPTS[@]}" dist/moodlemark-release.apk "${DEPLOY_USER}@${DEPLOY_HOST}:/tmp/moodlemark-release.apk"
fi

ssh "${SSH_OPTS[@]}" "${DEPLOY_USER}@${DEPLOY_HOST}" 'bash -s' <<'REMOTE_EOF'
set -euo pipefail

if ! command -v docker >/dev/null 2>&1; then
  sudo apt-get update
  sudo apt-get install -y docker.io docker-compose-v2 || sudo apt-get install -y docker.io docker-compose
  sudo systemctl enable --now docker
fi

sudo mkdir -p /opt/moodlemark /var/lib/moodlemark
sudo install -m 0755 /tmp/moodlemark-new /opt/moodlemark/moodlemark
sudo mv /tmp/Dockerfile /opt/moodlemark/Dockerfile
sudo mv /tmp/docker-compose.yml /opt/moodlemark/docker-compose.yml
rm -f /tmp/moodlemark-new

if [ -f /tmp/moodlemark-release.apk ]; then
  sudo install -m 0644 /tmp/moodlemark-release.apk /var/lib/moodlemark/moodlemark-release.apk
  rm -f /tmp/moodlemark-release.apk
fi

# Ensure non-root container user (UID/GID may vary across rebuilds; match image user).
cd /opt/moodlemark
sudo docker build -t moodlemark:latest .
CONTAINER_UID="$(sudo docker run --rm --entrypoint id moodlemark:latest -u)"
CONTAINER_GID="$(sudo docker run --rm --entrypoint id moodlemark:latest -g)"
sudo chown -R "${CONTAINER_UID}:${CONTAINER_GID}" /var/lib/moodlemark

if systemctl is-active --quiet moodlemark.service; then
  sudo systemctl stop moodlemark.service
  sudo systemctl disable moodlemark.service
fi
sudo install -m 0755 /opt/moodlemark/moodlemark /usr/local/bin/moodlemark
if sudo docker compose version >/dev/null 2>&1; then
  sudo docker compose up -d --force-recreate
else
  sudo docker rm -f moodlemark 2>/dev/null || true
  sudo docker run -d \
    --name moodlemark \
    --restart unless-stopped \
    -p 127.0.0.1:9623:9623 \
    -v /var/lib/moodlemark:/var/lib/moodlemark \
    -e ADDR=":9623" \
    -e DB_PATH="/var/lib/moodlemark/moodlemark.db" \
    -e KEY_FILE="/var/lib/moodlemark/moodlemark.key" \
    -e APK_PATH="/var/lib/moodlemark/moodlemark-release.apk" \
    moodlemark:latest
fi

for i in $(seq 1 15); do
  if curl -fsS http://127.0.0.1:9623/healthz >/dev/null 2>&1; then
    echo "Health check OK:"
    curl -fsS http://127.0.0.1:9623/healthz
    echo ""
    curl -fsS http://127.0.0.1:9623/api/apk/info
    echo ""
    exit 0
  fi
  sleep 1
done

echo "Error: moodlemark container did not become healthy" >&2
sudo docker logs moodlemark --tail 50
exit 1
REMOTE_EOF
