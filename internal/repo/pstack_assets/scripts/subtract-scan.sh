#!/usr/bin/env bash
# Read-only subtraction & complexity hotspot scanner for safe refactoring.
# Usage: subtract-scan.sh [repo-path] [base-ref=HEAD]
set -euo pipefail

repo="${1:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
base_ref="${2:-HEAD}"
cd "$repo"

echo "=== SUBTRACT-FIRST SCAN ==="
echo "repo: $repo"
echo "timestamp_utc: $(date -u +%Y-%m-%dT%H:%M:%SZ)"

if git rev-parse --git-dir >/dev/null 2>&1; then
  echo ""
  echo "--- Current Net Line Delta vs $base_ref ---"
  git diff --shortstat "$base_ref" || true
  echo ""
  echo "--- Largest Tracked Source Files (by line count, top 20) ---"
  git ls-files | grep -E '\.(go|ts|tsx|js|jsx|py|java|rs|sh|css)$' | head -n 500 | xargs wc -l 2>/dev/null | sort -rn | grep -v ' total$' | head -n 20 || true
  echo ""
  echo "--- TODO / FIXME / DEPRECATED Hotspots (top 25) ---"
  if command -v rg >/dev/null 2>&1; then
    rg -n 'TODO|FIXME|DEPRECATED|HACK' --max-filesize 256K . | head -n 25 || true
  else
    git grep -n -E 'TODO|FIXME|DEPRECATED|HACK' 2>/dev/null | head -n 25 || true
  fi
else
  echo "warn: not a git repository"
fi
