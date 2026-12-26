#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

WORK="$(mktemp -d)"
SERVER_PID=""

cleanup() {
  local rc=$?
  if [[ -n "${SERVER_PID}" ]] && kill -0 "${SERVER_PID}" 2>/dev/null; then
    kill -TERM "${SERVER_PID}" 2>/dev/null || true
    for _ in $(seq 1 30); do
      if ! kill -0 "${SERVER_PID}" 2>/dev/null; then
        break
      fi
      sleep 0.1
    done
    if kill -0 "${SERVER_PID}" 2>/dev/null; then
      kill -KILL "${SERVER_PID}" 2>/dev/null || true
    fi
    wait "${SERVER_PID}" 2>/dev/null || true
  fi
  rm -rf "$WORK"
  exit "$rc"
}
trap cleanup EXIT INT TERM

export GOMODCACHE="${GOMODCACHE:-$(go env GOMODCACHE)}"
export GOPATH="${GOPATH:-$(go env GOPATH)}"
export GOCACHE="${GOCACHE:-/tmp/agentflow-gocache}"
export HOME="$WORK/home"
mkdir -p "$HOME" "$WORK/workspaces" "$WORK/demo-repo" "$WORK/data" "$WORK/team-kb" "$WORK/snapshots" "$WORK/pw-out" "$WORK/companion"

export AGENTFLOW_AUTH_REQUIRED="true"
export AGENTFLOW_SESSION_SECRET="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
export AGENTFLOW_SCHEDULER_ENABLED="false"
export WEBUDDY_PREVIEW_RUNTIME="host"
export WEBUDDY_DATA_DIR="$WORK/data"
export WEBUDDY_TEAM_KB_DIR="$WORK/team-kb"
export WEBUDDY_TAKEOVER_SNAPSHOT_DIR="$WORK/snapshots"
export AGENTFLOW_MCP_V2_STORE="$WORK/mcp_v2.json"
export WEBUDDY_COMPANION_HOME="$WORK/companion"
export GOCACHE="${GOCACHE:-/tmp/agentflow-gocache}"
export PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:-/Users/auntlee/.cache/ms-playwright-ade}"
export ADE_TEST_PASSWORD="${ADE_TEST_PASSWORD:-ade-test-pass-2026}"

# Pick an unused ephemeral loopback port (never touching protected live ports).
PORT="$(python3 - <<'PY'
import socket
forbidden = {17390, 17490, 18490, 18499}
for _ in range(32):
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(('127.0.0.1', 0))
        port = s.getsockname()[1]
        if port not in forbidden:
            print(port)
            break
else:
    raise RuntimeError("failed to pick unused ephemeral port")
PY
)"

export ADE_BASE_URL="http://127.0.0.1:${PORT}"
export ADE_REPO_DIR="$WORK/demo-repo"
export ADE_PLAYWRIGHT_OUT="$WORK/pw-out"

echo "[1/4] Building isolated ade-testserver..."
go build -tags testserver -o "$WORK/ade-testserver" ./cmd/ade-testserver

echo "[2/4] Starting isolated ade-testserver on ${ADE_BASE_URL} (HOME=${HOME})..."
"$WORK/ade-testserver" \
  -addr "127.0.0.1:${PORT}" \
  -workspaces "$WORK/workspaces" \
  -repo-dir "$WORK/demo-repo" \
  -seed-password "$ADE_TEST_PASSWORD" \
  >"$WORK/server.log" 2>&1 &
SERVER_PID=$!

READY=0
for _ in $(seq 1 100); do
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then
    echo "ade-testserver exited prematurely:" >&2
    cat "$WORK/server.log" >&2 || true
    exit 1
  fi
  if curl -fsS "${ADE_BASE_URL}/api/health" >/dev/null 2>&1; then
    READY=1
    break
  fi
  sleep 0.1
done
if [[ "$READY" -ne 1 ]]; then
  echo "ade-testserver did not become ready in time:" >&2
  cat "$WORK/server.log" >&2 || true
  exit 1
fi

echo "[3/4] Running ADE API E2E suite (node --test)..."
node --test --test-reporter=spec e2e/ade/ade-api-e2e.test.mjs

echo "[4/4] Running ADE Playwright Browser E2E & Responsive/Theme Audit..."
./e2e/node_modules/.bin/playwright test -c e2e/ade/playwright.ade.config.mjs

echo "ALL ADE 4-PILLAR E2E CHECKS PASSED (${ADE_BASE_URL})"
