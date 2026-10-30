#!/usr/bin/env bash
# Brings up the local Moodle (if needed) and runs the full e2e suite against
# the real Moodle with 15s-TTL attendance links.
set -euo pipefail
cd "$(dirname "$0")/.."

if ! curl -fsS http://localhost:9622/login/index.php >/dev/null 2>&1; then
	echo "==> Provisioning local Moodle (needs sudo)"
	bash dev/moodle/setup.sh
fi

echo "==> Running unit + integration tests"
go test ./internal/... -count=1

echo "==> Running e2e suite against real Moodle"
E2E=1 go test -count=1 -v -timeout 600s ./test/e2e
