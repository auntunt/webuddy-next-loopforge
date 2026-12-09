#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DESKTOP_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
ROOT_DIR="$(cd "$DESKTOP_DIR/.." && pwd)"

echo "1/3 Building webuddy-companion sidecar binary..."
cd "$ROOT_DIR"
go build -o "$ROOT_DIR/bin/webuddy-companion" ./cmd/webuddy-companion

echo "2/3 Building native Wails macOS app..."
WAILS_BIN="$(command -v wails || true)"
if [[ -z "$WAILS_BIN" ]]; then
  WAILS_BIN="$(go env GOPATH)/bin/wails"
fi
cd "$DESKTOP_DIR"
"$WAILS_BIN" build -clean

APP_MACOS_DIR="$DESKTOP_DIR/build/bin/Webuddy Companion.app/Contents/MacOS"
if [[ -d "$APP_MACOS_DIR" ]]; then
  echo "3/3 Bundling sidecar binary into Webuddy Companion.app..."
  cp "$ROOT_DIR/bin/webuddy-companion" "$APP_MACOS_DIR/webuddy-companion"
  chmod +x "$APP_MACOS_DIR/webuddy-companion"
  du -sh "$DESKTOP_DIR/build/bin/Webuddy Companion.app"
else
  echo "ERROR: $APP_MACOS_DIR not found" >&2
  exit 1
fi
