#!/usr/bin/env bash
# Build and package BOTH macOS (.app.zip) and Windows (.exe.zip) Webuddy Companion
# desktop clients directly on macOS (e.g. Mac mini CI/CD) with zero GitHub Actions
# minutes and zero Windows build hosts required.
#
# Usage:
#   desktop/scripts/build-all-on-mac.sh [options]
#
# Options:
#   --out <dir>              Output directory (default: <repo>/dist/desktop)
#   --version <ver>          Version label (default: $WEBUDDY_VERSION or v0.1.0-collab)
#   --commit <sha>           Git commit SHA (default: HEAD)
#   --targets <list>         Space/comma list of targets (default: "darwin/arm64 windows/amd64")
#   --companion-dir <dir>    Reuse prebuilt webuddy-companion-{os}-{arch}[.exe] from this dir
#   --skip-frontend          Skip rebuilding desktop/frontend/dist
#   --publish-github <tag>   Publish release assets via `gh release` (free, 0 Actions cost)
#   --github-repo <repo>     GitHub repo for --publish-github (default: auntunt/webuddy-next-loopforge)
#   --prerelease             Mark GitHub release as prerelease
set -euo pipefail

export PATH="/Users/cloudwaveai/.orbstack/bin:/opt/homebrew/bin:/usr/local/bin:${HOME}/go/bin:${HOME}/.local/bin:/usr/bin:/bin:/usr/sbin:/sbin:${PATH:-}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DESKTOP_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
ROOT_DIR="$(cd "$DESKTOP_DIR/.." && pwd)"

OUT_DIR="${WEBUDDY_DESKTOP_OUT:-$ROOT_DIR/dist/desktop}"
VERSION="${WEBUDDY_VERSION:-v0.1.0-collab}"
COMMIT="${WEBUDDY_COMMIT:-$(git -C "$ROOT_DIR" rev-parse HEAD 2>/dev/null || echo dev)}"
TARGETS="${WEBUDDY_DESKTOP_TARGETS:-darwin/arm64 windows/amd64}"
COMPANION_DIR="${WEBUDDY_COMPANION_DIR:-}"
SKIP_FRONTEND=0
PUBLISH_TAG=""
GITHUB_REPO="${WEBUDDY_GITHUB_REPO:-auntunt/webuddy-next-loopforge}"
PRERELEASE=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --out) OUT_DIR="$2"; shift 2 ;;
    --version) VERSION="$2"; shift 2 ;;
    --commit) COMMIT="$2"; shift 2 ;;
    --targets) TARGETS="$2"; shift 2 ;;
    --companion-dir) COMPANION_DIR="$2"; shift 2 ;;
    --skip-frontend) SKIP_FRONTEND=1; shift ;;
    --publish-github) PUBLISH_TAG="$2"; shift 2 ;;
    --github-repo) GITHUB_REPO="$2"; shift 2 ;;
    --prerelease) PRERELEASE=1; shift ;;
    -h|--help)
      sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
done

log() {
  printf '%s [desktop-build] %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"
}

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "ERROR: build-all-on-mac.sh must run on macOS" >&2
  exit 1
fi

find_go() {
  local cand
  for cand in "${GO_BIN:-}" "${WEBUDDY_SERVER_DIR:-$HOME/webuddy-server}/.toolchain/go/bin/go" /opt/homebrew/bin/go /usr/local/go/bin/go "$(command -v go 2>/dev/null || true)"; do
    if [[ -n "$cand" && -x "$cand" ]]; then
      echo "$cand"
      return 0
    fi
  done
  return 1
}

GO_BIN="$(find_go || true)"
if [[ -z "$GO_BIN" ]]; then
  echo "ERROR: Go toolchain not found" >&2
  exit 1
fi
export PATH="$(dirname "$GO_BIN"):$PATH"

find_wails() {
  local gopath
  gopath="$("$GO_BIN" env GOPATH 2>/dev/null || true)"
  local cand
  for cand in "${WAILS_BIN:-}" "$(command -v wails 2>/dev/null || true)" "${gopath:+$gopath/bin/wails}" "$HOME/go/bin/wails" "${WEBUDDY_SERVER_DIR:-$HOME/webuddy-server}/.toolchain/go/bin/wails"; do
    if [[ -n "$cand" && -x "$cand" ]]; then
      echo "$cand"
      return 0
    fi
  done
  return 1
}

WAILS_BIN="$(find_wails || true)"
if [[ -z "$WAILS_BIN" && "${WEBUDDY_AUTO_INSTALL_WAILS:-0}" == "1" ]]; then
  log "wails CLI not found; installing v2.17.2 via go install..."
  "$GO_BIN" install github.com/wailsapp/wails/v2/cmd/wails@v2.17.2
  WAILS_BIN="$(find_wails || true)"
fi

SHORT_COMMIT="${COMMIT:0:8}"
BUILT_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
COMP_LDFLAGS="-s -w -X agentflow/internal/companion.BuildVersion=${VERSION} -X agentflow/internal/companion.BuildCommit=${COMMIT}"

mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"
if [[ -n "$COMPANION_DIR" && -d "$COMPANION_DIR" ]]; then
  COMPANION_DIR="$(cd "$COMPANION_DIR" && pwd)"
fi
STAGE_DIR="$(mktemp -d "$OUT_DIR/.stage.XXXXXX")"
TMP_WORK="$(mktemp -d "${TMPDIR:-/tmp}/webuddy-desktop-work.XXXXXX")"
cleanup() {
  rm -rf "$STAGE_DIR" "$TMP_WORK"
  # Ensure interrupted Wails Windows builds never leave stray .syso files in git worktree.
  rm -f "$DESKTOP_DIR"/*.syso
}
trap cleanup EXIT

# 1. Build desktop frontend once (shared by macOS and Windows bundles via //go:embed all:frontend/dist).
if [[ "$SKIP_FRONTEND" != "1" || ! -f "$DESKTOP_DIR/frontend/dist/index.html" ]]; then
  log "1/4 Building desktop/frontend bundle..."
  if command -v pnpm >/dev/null 2>&1; then
    if [[ ! -d "$DESKTOP_DIR/frontend/node_modules" ]]; then
      pnpm --dir "$DESKTOP_DIR/frontend" install --frozen-lockfile
    fi
    pnpm --dir "$DESKTOP_DIR/frontend" build
  elif command -v npm >/dev/null 2>&1; then
    if [[ ! -d "$DESKTOP_DIR/frontend/node_modules" ]]; then
      npm --prefix "$DESKTOP_DIR/frontend" ci --no-audit --no-fund
    fi
    npm --prefix "$DESKTOP_DIR/frontend" run build
  elif command -v docker >/dev/null 2>&1; then
    log "Building desktop/frontend inside node:20-bookworm Docker container..."
    docker run --rm \
      -e "NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY:-https://registry.npmmirror.com}" \
      -v "$ROOT_DIR:/src" -w /src/desktop/frontend node:20-bookworm \
      sh -lc '(test -d node_modules || npm install --no-package-lock --no-audit --no-fund) && npm run build'
  else
    echo "ERROR: neither pnpm, npm, nor docker is available to build desktop/frontend" >&2
    exit 1
  fi
else
  log "1/4 Skipping desktop/frontend rebuild (--skip-frontend)"
fi

resolve_or_build_companion() {
  local target_os="$1"
  local target_arch="$2"
  local ext=""
  [[ "$target_os" == "windows" ]] && ext=".exe"
  local name="webuddy-companion-${target_os}-${target_arch}${ext}"
  if [[ -n "$COMPANION_DIR" && -x "$COMPANION_DIR/$name" ]]; then
    echo "$COMPANION_DIR/$name"
    return 0
  fi
  local out="$TMP_WORK/$name"
  log "Building sidecar webuddy-companion (${target_os}/${target_arch})..." >&2
  (
    cd "$ROOT_DIR"
    CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" \
      "$GO_BIN" build -trimpath -ldflags "$COMP_LDFLAGS" -o "$out" ./cmd/webuddy-companion
  )
  chmod 0755 "$out"
  echo "$out"
}

build_macos_target() {
  local arch="$1"
  local sidecar
  sidecar="$(resolve_or_build_companion darwin "$arch")"
  if [[ -z "$WAILS_BIN" ]]; then
    echo "ERROR: wails CLI is required to build macOS .app bundle (install: go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.2, or set WEBUDDY_AUTO_INSTALL_WAILS=1)" >&2
    exit 1
  fi

  log "Building macOS Wails desktop app (darwin/${arch})..."
  (
    cd "$DESKTOP_DIR"
    rm -rf "$DESKTOP_DIR/build/bin/Webuddy Companion.app"
    CGO_ENABLED=1 "$WAILS_BIN" build \
      -platform "darwin/${arch}" \
      -compiler "$GO_BIN" \
      -s -skipbindings -m -nosyncgomod -trimpath \
      -ldflags "-s -w"
  )

  local app_dir="$DESKTOP_DIR/build/bin/Webuddy Companion.app"
  local macos_bin_dir="$app_dir/Contents/MacOS"
  if [[ ! -d "$macos_bin_dir" ]]; then
    echo "ERROR: expected $macos_bin_dir after wails build" >&2
    exit 1
  fi

  cp -f "$sidecar" "$macos_bin_dir/webuddy-companion"
  chmod 0755 "$macos_bin_dir/webuddy-companion"

  # Ad-hoc codesign after injecting sidecar so Apple Silicon macOS accepts the bundle cleanly.
  if command -v codesign >/dev/null 2>&1; then
    codesign --force --deep --sign - "$app_dir" >/dev/null 2>&1 || true
  fi

  local zip_name="Webuddy-Companion-macOS-${arch}.zip"
  log "Packaging ${zip_name} via ditto..."
  ditto -c -k --sequesterRsrc --keepParent "$app_dir" "$STAGE_DIR/$zip_name"
  BUILT_FILES+=("$zip_name")
}

build_windows_target() {
  local arch="$1"
  local sidecar
  sidecar="$(resolve_or_build_companion windows "$arch")"
  local exe_out="$TMP_WORK/Webuddy Companion.exe"

  if [[ -n "$WAILS_BIN" ]]; then
    log "Cross-compiling Windows Wails desktop app (windows/${arch}) on macOS via wails..."
    (
      cd "$DESKTOP_DIR"
      rm -f "$DESKTOP_DIR/build/bin/Webuddy Companion.exe"
      CGO_ENABLED=0 "$WAILS_BIN" build \
        -platform "windows/${arch}" \
        -compiler "$GO_BIN" \
        -s -skipbindings -m -nosyncgomod -trimpath \
        -ldflags "-s -w"
    )
    cp -f "$DESKTOP_DIR/build/bin/Webuddy Companion.exe" "$exe_out"
  else
    log "Cross-compiling Windows desktop app (windows/${arch}) on macOS via pure Go (CGO_ENABLED=0)..."
    (
      cd "$DESKTOP_DIR"
      CGO_ENABLED=0 GOOS=windows GOARCH="$arch" \
        "$GO_BIN" build -trimpath -tags "desktop,production" -ldflags "-H windowsgui -s -w" \
        -o "$exe_out" .
    )
  fi

  local win_stage="$TMP_WORK/win-${arch}"
  rm -rf "$win_stage"
  mkdir -p "$win_stage"
  cp -f "$exe_out" "$win_stage/Webuddy Companion.exe"
  cp -f "$sidecar" "$win_stage/webuddy-companion.exe"

  # Write UTF-8 with BOM + CRLF into ASCII-named README.txt so Windows Explorer & Notepad render cleanly.
  printf '\xef\xbb\xbf' > "$win_stage/README.txt"
  awk '{printf "%s\r\n", $0}' <<EOF >> "$win_stage/README.txt"
Webuddy Companion (Windows ${arch})
版本: ${VERSION}
提交: ${SHORT_COMMIT}
构建时间: ${BUILT_AT}

快速开始:
1. 将本压缩包完整解压到任意目录（例如 D:\Webuddy\），确保
   "Webuddy Companion.exe" 与 "webuddy-companion.exe" 在同一目录。
2. 直接双击运行 "Webuddy Companion.exe"（Windows 10/11 已内置 WebView2）。
3. 首次使用可在左下角设置中填入团队 Webuddy 服务器地址与 Token；
   如需支持浏览器点击 webuddy:// 链接自动唤起桌面端，可在命令行运行一次：
     .\webuddy-companion.exe install-protocol
EOF

  local zip_name="Webuddy-Companion-Windows-${arch}.zip"
  log "Packaging ${zip_name}..."
  (
    cd "$win_stage"
    zip -q -r "$STAGE_DIR/$zip_name" .
  )
  BUILT_FILES+=("$zip_name")
}

BUILT_FILES=()
NORMALIZED_TARGETS="${TARGETS//,/ }"
log "2/4 Building targets: ${NORMALIZED_TARGETS} (${VERSION} / ${SHORT_COMMIT})"
for pair in $NORMALIZED_TARGETS; do
  os="${pair%/*}"
  arch="${pair#*/}"
  case "$os" in
    darwin)  build_macos_target "$arch" ;;
    windows) build_windows_target "$arch" ;;
    *) echo "ERROR: unsupported desktop target: $pair (expected darwin/arm64, darwin/amd64, windows/amd64)" >&2; exit 2 ;;
  esac
done

log "3/4 Generating SHA256SUMS.txt and manifest.json..."
(
  cd "$STAGE_DIR"
  shasum -a 256 "${BUILT_FILES[@]}" > "$STAGE_DIR/SHA256SUMS.txt"
)
cat > "$STAGE_DIR/manifest.json" <<EOF
{
  "version": "${VERSION}",
  "commit": "${COMMIT}",
  "builtAt": "${BUILT_AT}"
}
EOF

log "4/4 Atomically publishing artifacts into $OUT_DIR..."
for f in "${BUILT_FILES[@]}" SHA256SUMS.txt manifest.json; do
  mv -f "$STAGE_DIR/$f" "$OUT_DIR/$f"
done

ls -lh "$OUT_DIR"
cat "$OUT_DIR/SHA256SUMS.txt"

if [[ -n "$PUBLISH_TAG" ]]; then
  if [[ "$GITHUB_REPO" == cloudwaveai/* && "${WEBUDDY_ALLOW_ORG_REPO:-0}" != "1" ]]; then
    echo "ERROR: refusing to publish release to company repo $GITHUB_REPO (use personal repo or set WEBUDDY_ALLOW_ORG_REPO=1)" >&2
    exit 1
  fi
  if ! command -v gh >/dev/null 2>&1; then
    echo "ERROR: gh CLI not found; cannot publish GitHub Release" >&2
    exit 1
  fi
  log "Publishing desktop release ${PUBLISH_TAG} to GitHub (${GITHUB_REPO}, 0 Actions cost)..."
  UPLOAD_ARGS=()
  for f in "${BUILT_FILES[@]}" SHA256SUMS.txt manifest.json; do
    UPLOAD_ARGS+=("$OUT_DIR/$f")
  done
  if gh release view "$PUBLISH_TAG" --repo "$GITHUB_REPO" >/dev/null 2>&1; then
    gh release upload "$PUBLISH_TAG" "${UPLOAD_ARGS[@]}" --clobber --repo "$GITHUB_REPO"
    gh release edit "$PUBLISH_TAG" \
      --title "Webuddy Companion ${PUBLISH_TAG}" \
      --notes "Built on macOS (0 GitHub Actions cost). Commit: \`${SHORT_COMMIT}\` (${BUILT_AT})." \
      --repo "$GITHUB_REPO"
  else
    CREATE_FLAGS=(--repo "$GITHUB_REPO" --target "$COMMIT" --title "Webuddy Companion ${PUBLISH_TAG}" --notes "Built on macOS (0 GitHub Actions cost). Commit: \`${SHORT_COMMIT}\` (${BUILT_AT}).")
    if [[ "$PRERELEASE" == "1" ]]; then
      CREATE_FLAGS+=(--prerelease)
    fi
    gh release create "$PUBLISH_TAG" "${UPLOAD_ARGS[@]}" "${CREATE_FLAGS[@]}"
  fi
  log "GitHub Release published: https://github.com/${GITHUB_REPO}/releases/tag/${PUBLISH_TAG}"
fi

log "DONE! Desktop packages ready in $OUT_DIR"
