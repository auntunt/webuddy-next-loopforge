#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

WORK="$(mktemp -d)"
SERVER_PID=""
COMP_PID=""

cleanup() {
  local rc=$?
  for pid in "$COMP_PID" "$SERVER_PID"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null || true
      for _ in $(seq 1 30); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.1
      done
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -rf "$WORK"
  exit "$rc"
}
trap cleanup EXIT INT TERM

export GOMODCACHE="${GOMODCACHE:-$(go env GOMODCACHE)}"
export GOPATH="${GOPATH:-$(go env GOPATH)}"
export GOCACHE="${GOCACHE:-/tmp/agentflow-gocache}"
export HOME="$WORK/home"
mkdir -p "$HOME" "$WORK/workspaces" "$WORK/demo-repo" "$WORK/data" "$WORK/team-kb" "$WORK/snapshots" "$WORK/companion"

export AGENTFLOW_AUTH_REQUIRED="true"
export AGENTFLOW_SESSION_SECRET="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
export AGENTFLOW_SCHEDULER_ENABLED="false"
export WEBUDDY_DATA_DIR="$WORK/data"
export WEBUDDY_TEAM_KB_DIR="$WORK/team-kb"
export WEBUDDY_TAKEOVER_SNAPSHOT_DIR="$WORK/snapshots"
export AGENTFLOW_MCP_V2_STORE="$WORK/mcp_v2.json"
export PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:-/Users/auntlee/.cache/ms-playwright-ade}"
export ADE_TEST_PASSWORD="${ADE_TEST_PASSWORD:-ade-test-pass-2026}"

PORTS="$(python3 - <<'PY'
import socket
forbidden = {17390, 17490, 18490, 18499}
picked = []
while len(picked) < 2:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(('127.0.0.1', 0))
        p = s.getsockname()[1]
        if p not in forbidden and p not in picked:
            picked.append(p)
print(f"{picked[0]} {picked[1]}")
PY
)"
HUB_PORT="$(echo "$PORTS" | awk '{print $1}')"
COMP_PORT="$(echo "$PORTS" | awk '{print $2}')"

export HUB_BASE_URL="http://127.0.0.1:${HUB_PORT}"
export COMPANION_BASE_URL="http://127.0.0.1:${COMP_PORT}"

echo "[1/5] Building ade-testserver and webuddy-companion..."
go build -tags testserver -o "$WORK/ade-testserver" ./cmd/ade-testserver
go build -o "$WORK/webuddy-companion" ./cmd/webuddy-companion

echo "[2/5] Starting Cloud Hub server on ${HUB_BASE_URL}..."
"$WORK/ade-testserver" \
  -addr "127.0.0.1:${HUB_PORT}" \
  -workspaces "$WORK/workspaces" \
  -repo-dir "$WORK/demo-repo" \
  -seed-password "$ADE_TEST_PASSWORD" \
  >"$WORK/hub.log" 2>&1 &
SERVER_PID=$!

for _ in $(seq 1 100); do
  curl -fsS "${HUB_BASE_URL}/api/health" >/dev/null 2>&1 && break
  sleep 0.1
done
curl -fsS "${HUB_BASE_URL}/api/health" >/dev/null

echo "[3/5] Signing in as admin to create isolated Companion API token..."
curl -fsS -c "$WORK/cj" -H "Origin: ${HUB_BASE_URL}" -H "Content-Type: application/json" \
  -d "{\"login\":\"admin\",\"password\":\"${ADE_TEST_PASSWORD}\"}" \
  "${HUB_BASE_URL}/api/auth/password" >/dev/null
TOKEN="$(curl -fsS -b "$WORK/cj" -X POST -H "Origin: ${HUB_BASE_URL}" -H "Content-Type: application/json" \
  -d '{"name":"E2E Companion"}' \
  "${HUB_BASE_URL}/api/auth/tokens" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("token") or d.get("data",{}).get("token",""))')"
if [[ -z "$TOKEN" ]]; then
  echo "Failed to obtain API token" >&2
  exit 1
fi

echo "[4/5] Starting Desktop Companion sidecar (with full React ADE UI) on ${COMPANION_BASE_URL}..."
env WEBUDDY_COMPANION_HOME="$WORK/companion" \
    WEBUDDY_COMPANION_DISABLE_KEYRING=1 \
    WEBUDDY_COMPANION_AUTO_UPDATE=0 \
    WEBUDDY_LISTEN_ADDR="127.0.0.1:${COMP_PORT}" \
    WEBUDDY_SERVER_URL="${HUB_BASE_URL}" \
    WEBUDDY_API_TOKEN="${TOKEN}" \
    WEBUDDY_COMPANION_UI_DIR="${ROOT_DIR}/desktop/frontend/dist" \
    "$WORK/webuddy-companion" serve -addr "127.0.0.1:${COMP_PORT}" \
    >"$WORK/companion.log" 2>&1 &
COMP_PID=$!

for _ in $(seq 1 100); do
  curl -fsS "${COMPANION_BASE_URL}/api/health" >/dev/null 2>&1 && break
  sleep 0.1
done
curl -fsS "${COMPANION_BASE_URL}/api/health" >/dev/null

# Deterministically wait until Companion initial heartbeat marks device online in Cloud Hub
ONLINE_OK=0
for _ in $(seq 1 40); do
  if curl -fsS -b "$WORK/cj" "${HUB_BASE_URL}/api/v1/hub/devices" 2>/dev/null | grep -q '"online":true'; then
    ONLINE_OK=1
    break
  fi
  sleep 0.25
done
if [[ "$ONLINE_OK" -ne 1 ]]; then
  echo "Companion device did not report online heartbeat in time" >&2
  cat "$WORK/companion.log" >&2 || true
  curl -sS -b "$WORK/cj" "${HUB_BASE_URL}/api/v1/hub/devices" >&2 || true
  exit 1
fi

echo "[5/5] Running Playwright dual-end Cloud Hub + Desktop Companion E2E..."
./e2e/node_modules/.bin/playwright test -c e2e/ade/playwright.hub.config.mjs

echo "ALL DUAL-END CLOUD HUB + COMPANION E2E CHECKS PASSED"
