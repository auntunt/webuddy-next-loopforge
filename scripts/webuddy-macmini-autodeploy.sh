#!/usr/bin/env bash
# Safely tracks a single Git branch on the Mac mini host, builds agentflow and
# multi-platform webuddy-companion binaries into a staging directory, restarts
# com.cloudwave.webuddy via launchd, verifies /api/health, and rolls back on
# failure. Running webuddy-companion daemons then self-update when idle via
# GET /runners/webuddy-companion.
set -euo pipefail

export PATH="/Users/cloudwaveai/.orbstack/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin:${PATH:-}"

BASE_DIR="${WEBUDDY_SERVER_DIR:-$HOME/webuddy-server}"
REPO_DIR="${WEBUDDY_REPO_DIR:-$BASE_DIR/repo}"
BIN_DIR="${WEBUDDY_BIN_DIR:-$BASE_DIR/bin}"
LOG_DIR="${WEBUDDY_LOG_DIR:-$BASE_DIR/logs}"
STATE_DIR="${WEBUDDY_STATE_DIR:-$BASE_DIR/.autodeploy}"
BRANCH="${WEBUDDY_BRANCH:-feat/collab-topics}"
VERSION="${WEBUDDY_VERSION:-v0.1.0-collab}"
HEALTH_URL="${WEBUDDY_HEALTH_URL:-http://127.0.0.1:8095/api/health}"
LAUNCHD_LABEL="${WEBUDDY_LAUNCHD_LABEL:-com.cloudwave.webuddy}"
COMPANION_TARGETS="${WEBUDDY_COMPANION_TARGETS:-darwin/arm64 darwin/amd64 linux/amd64 windows/amd64}"

FORCE=0
SYNC_LOCAL_COMPANION=0
for arg in "$@"; do
  case "$arg" in
    --force) FORCE=1 ;;
    --sync-local-companion) SYNC_LOCAL_COMPANION=1 ;;
    *) echo "unknown flag: $arg" >&2; exit 2 ;;
  esac
done

mkdir -p "$BIN_DIR" "$LOG_DIR" "$STATE_DIR"
LOG_FILE="$LOG_DIR/autodeploy.log"
if [[ -f "$LOG_FILE" ]]; then
  size="$(wc -c < "$LOG_FILE" | tr -d ' ')"
  if [[ "${size:-0}" -gt 2097152 ]]; then
    tail -n 500 "$LOG_FILE" > "$LOG_FILE.tmp" && mv "$LOG_FILE.tmp" "$LOG_FILE"
  fi
fi

log() {
  printf '%s [autodeploy] %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"
}

if [[ -f "$BASE_DIR/.no-autodeploy" && "$FORCE" != "1" ]]; then
  exit 0
fi

LOCK_DIR="$STATE_DIR/lock"
STAGE_DIR=""
cleanup() {
  [[ -n "$STAGE_DIR" && -d "$STAGE_DIR" ]] && rm -rf "$STAGE_DIR"
  rm -rf "$LOCK_DIR"
}
if ! mkdir "$LOCK_DIR" 2>/dev/null; then
  old_pid="$(cat "$LOCK_DIR/pid" 2>/dev/null || true)"
  if [[ -n "$old_pid" ]] && kill -0 "$old_pid" 2>/dev/null; then
    exit 0
  fi
  rm -rf "$LOCK_DIR"
  mkdir "$LOCK_DIR"
fi
echo "$$" > "$LOCK_DIR/pid"
trap cleanup EXIT

find_go() {
  local cand
  for cand in "$BASE_DIR/.toolchain/go/bin/go" /opt/homebrew/bin/go /usr/local/go/bin/go "$(command -v go 2>/dev/null || true)"; do
    if [[ -n "$cand" && -x "$cand" ]]; then
      echo "$cand"
      return 0
    fi
  done
  return 1
}

if [[ ! -d "$REPO_DIR/.git" ]]; then
  log "ERROR: repo not found at $REPO_DIR"
  exit 1
fi

if [[ -n "$(git -C "$REPO_DIR" status --porcelain --untracked-files=no)" ]]; then
  log "ERROR: tracked files in $REPO_DIR are dirty; refusing to auto-deploy"
  exit 1
fi

git -C "$REPO_DIR" fetch --quiet --prune origin "$BRANCH"
local_sha="$(git -C "$REPO_DIR" rev-parse HEAD)"
remote_sha="$(git -C "$REPO_DIR" rev-parse "origin/$BRANCH")"
deployed_sha="$(cat "$STATE_DIR/deployed-commit" 2>/dev/null || true)"
failed_sha="$(cat "$STATE_DIR/failed-commit" 2>/dev/null || true)"
short_remote="${remote_sha:0:8}"

if [[ "$FORCE" != "1" && "$remote_sha" == "$deployed_sha" && "$local_sha" == "$remote_sha" && -x "$BIN_DIR/agentflow" && -x "$BIN_DIR/webuddy-companion-darwin-arm64" ]]; then
  exit 0
fi

if [[ "$FORCE" != "1" && "$remote_sha" == "$failed_sha" ]]; then
  exit 0
fi

if ! git -C "$REPO_DIR" merge-base --is-ancestor "$local_sha" "$remote_sha" && [[ "${WEBUDDY_ALLOW_NON_FF:-0}" != "1" ]]; then
  log "PAUSED: origin/$BRANCH ($short_remote) is not a fast-forward of ${local_sha:0:8}"
  echo "$remote_sha" > "$STATE_DIR/blocked-commit"
  exit 0
fi

# Pause instead of blindly applying new SQL migrations to production MySQL.
if [[ -n "$deployed_sha" && "${WEBUDDY_ALLOW_MIGRATIONS:-0}" != "1" ]] && git -C "$REPO_DIR" cat-file -e "$deployed_sha^{commit}" 2>/dev/null; then
  mig_diff="$(git -C "$REPO_DIR" diff --name-status "$deployed_sha..$remote_sha" -- 'migrations/*.sql' || true)"
  if [[ -n "$mig_diff" ]]; then
    if [[ "$(cat "$STATE_DIR/blocked-commit" 2>/dev/null || true)" != "$remote_sha" ]]; then
      log "PAUSED: new/modified SQL migration in $short_remote; run manually then re-run with --force:"
      log "$mig_diff"
      echo "$remote_sha" > "$STATE_DIR/blocked-commit"
    fi
    exit 0
  fi
fi

GO_BIN="$(find_go || true)"
if [[ -z "$GO_BIN" ]]; then
  log "ERROR: Go toolchain not found (install under $BASE_DIR/.toolchain/go)"
  exit 1
fi

log "updating $BRANCH: ${deployed_sha:0:8} -> $short_remote"
git -C "$REPO_DIR" checkout --quiet "$BRANCH"
if [[ "$local_sha" != "$remote_sha" ]]; then
  if [[ "${WEBUDDY_ALLOW_NON_FF:-0}" == "1" ]]; then
    git -C "$REPO_DIR" reset --hard --quiet "$remote_sha"
  else
    git -C "$REPO_DIR" merge --ff-only --quiet "$remote_sha"
  fi
fi

need_chatbot=0
if [[ ! -f "$REPO_DIR/web/native-chat/index.html" ]]; then
  need_chatbot=1
elif [[ -n "$deployed_sha" ]] && git -C "$REPO_DIR" cat-file -e "$deployed_sha^{commit}" 2>/dev/null; then
  if [[ -n "$(git -C "$REPO_DIR" diff --name-only "$deployed_sha..$remote_sha" -- chatbot/)" ]]; then
    need_chatbot=1
  fi
fi

if [[ "$need_chatbot" == "1" ]]; then
  log "building chatbot bundle"
  if command -v npm >/dev/null 2>&1; then
    npm --prefix "$REPO_DIR/chatbot" ci --include=dev --no-audit --no-fund
    npm --prefix "$REPO_DIR/chatbot" run build
  elif command -v docker >/dev/null 2>&1; then
    docker run --rm -v "$REPO_DIR:/src" -w /src/chatbot node:20-bookworm \
      sh -lc 'npm ci --include=dev --no-audit --no-fund && npm run build'
  else
    log "ERROR: chatbot bundle rebuild required but neither npm nor docker is available"
    echo "$remote_sha" > "$STATE_DIR/failed-commit"
    exit 1
  fi
fi

export CGO_ENABLED=0
export GOTOOLCHAIN=local
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export GOCACHE="$BASE_DIR/.cache/go-build"
export GOMODCACHE="$BASE_DIR/.cache/go-mod"
export GOFLAGS="-p=${WEBUDDY_BUILD_JOBS:-2}"
mkdir -p "$GOCACHE" "$GOMODCACHE"

STAGE_DIR="$(mktemp -d "$BIN_DIR/.stage.XXXXXX")"
server_ldflags="-s -w -X agentflow/internal/httpapi.BuildVersion=${VERSION} -X agentflow/internal/httpapi.BuildCommit=${remote_sha}"
comp_ldflags="-s -w -X agentflow/internal/companion.BuildVersion=${VERSION} -X agentflow/internal/companion.BuildCommit=${remote_sha}"

log "building agentflow ($VERSION / $short_remote)"
if ! (cd "$REPO_DIR" && GOOS=darwin GOARCH=arm64 "$GO_BIN" build -trimpath -ldflags "$server_ldflags" -o "$STAGE_DIR/agentflow" ./cmd/agentflow); then
  log "ERROR: agentflow build failed for $short_remote"
  echo "$remote_sha" > "$STATE_DIR/failed-commit"
  exit 1
fi

for pair in $COMPANION_TARGETS; do
  os="${pair%/*}"
  arch="${pair#*/}"
  ext=""
  [[ "$os" == "windows" ]] && ext=".exe"
  out="$STAGE_DIR/webuddy-companion-${os}-${arch}${ext}"
  log "building webuddy-companion ${os}/${arch}"
  if ! (cd "$REPO_DIR" && GOOS="$os" GOARCH="$arch" "$GO_BIN" build -trimpath -ldflags "$comp_ldflags" -o "$out" ./cmd/webuddy-companion); then
    log "ERROR: webuddy-companion ${os}/${arch} build failed for $short_remote"
    echo "$remote_sha" > "$STATE_DIR/failed-commit"
    exit 1
  fi
  chmod 0755 "$out"
done
chmod 0755 "$STAGE_DIR/agentflow"

# Backup previous server binary (keep last 3 timestamped auto-backups).
if [[ -f "$BIN_DIR/agentflow" ]]; then
  cp -f "$BIN_DIR/agentflow" "$BIN_DIR/agentflow.prev"
  if [[ -n "$deployed_sha" ]]; then
    cp -f "$BIN_DIR/agentflow" "$BIN_DIR/agentflow.autobak.$(date +%Y%m%d%H%M%S)-${deployed_sha:0:8}"
    while IFS= read -r old_bak; do
      [[ -n "$old_bak" ]] && rm -f "$old_bak"
    done < <(ls -1t "$BIN_DIR"/agentflow.autobak.* 2>/dev/null | tail -n +4)
  fi
fi

# Atomically swap server binary and restart via launchd before publishing companion artifacts.
mv -f "$STAGE_DIR/agentflow" "$BIN_DIR/agentflow"
uid="$(id -u)"
launchctl kickstart -k "gui/${uid}/${LAUNCHD_LABEL}"

healthy=0
for _ in $(seq 1 30); do
  body="$(curl -fsS --max-time 2 "$HEALTH_URL" 2>/dev/null || true)"
  if [[ "$body" == *"$remote_sha"* ]] && echo "$body" | grep -qE '"status"[[:space:]]*:[[:space:]]*"ok"'; then
    healthy=1
    break
  fi
  sleep 1
done

if [[ "$healthy" != "1" ]]; then
  log "ERROR: health check failed for $short_remote; rolling back"
  if [[ -f "$BIN_DIR/agentflow.prev" ]]; then
    mv -f "$BIN_DIR/agentflow.prev" "$BIN_DIR/agentflow"
    launchctl kickstart -k "gui/${uid}/${LAUNCHD_LABEL}" || true
  fi
  echo "$remote_sha" > "$STATE_DIR/failed-commit"
  exit 1
fi

# Publish multi-platform companion artifacts atomically only after server health is verified.
for pair in $COMPANION_TARGETS; do
  os="${pair%/*}"
  arch="${pair#*/}"
  ext=""
  [[ "$os" == "windows" ]] && ext=".exe"
  mv -f "$STAGE_DIR/webuddy-companion-${os}-${arch}${ext}" "$BIN_DIR/webuddy-companion-${os}-${arch}${ext}"
done

if [[ "$SYNC_LOCAL_COMPANION" == "1" && -f "$BIN_DIR/webuddy-companion-darwin-arm64" ]]; then
  [[ -f "$BIN_DIR/webuddy-companion" ]] && cp -f "$BIN_DIR/webuddy-companion" "$BIN_DIR/webuddy-companion.prev"
  cp -f "$BIN_DIR/webuddy-companion-darwin-arm64" "$BIN_DIR/.webuddy-companion.new"
  chmod 0755 "$BIN_DIR/.webuddy-companion.new"
  mv -f "$BIN_DIR/.webuddy-companion.new" "$BIN_DIR/webuddy-companion"
  launchctl kickstart -k "gui/${uid}/com.cloudwave.webuddy-companion" || true
  log "synced local Mac mini companion binary"
fi

# Keep installed wrapper script in sync with repository copy.
if [[ -f "$REPO_DIR/scripts/webuddy-macmini-autodeploy.sh" && "$BASE_DIR/auto-deploy.sh" != "$REPO_DIR/scripts/webuddy-macmini-autodeploy.sh" ]]; then
  if ! cmp -s "$REPO_DIR/scripts/webuddy-macmini-autodeploy.sh" "$BASE_DIR/auto-deploy.sh" 2>/dev/null; then
    cp -f "$REPO_DIR/scripts/webuddy-macmini-autodeploy.sh" "$BASE_DIR/.auto-deploy.sh.new"
    chmod 0755 "$BASE_DIR/.auto-deploy.sh.new"
    mv -f "$BASE_DIR/.auto-deploy.sh.new" "$BASE_DIR/auto-deploy.sh"
  fi
fi

echo "$remote_sha" > "$STATE_DIR/deployed-commit"
rm -f "$STATE_DIR/failed-commit" "$STATE_DIR/blocked-commit"
log "DEPLOYED $short_remote ($VERSION) successfully"
