#!/usr/bin/env bash
# Read-only runtime & git forensics collector for systematic debugging.
# Usage: forensics-collect.sh [repo-path] [keyword]
set -euo pipefail

repo="${1:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
keyword="${2:-}"
cd "$repo"

echo "=== FORENSICS COLLECT ==="
echo "repo: $repo"
echo "timestamp_utc: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
if git rev-parse --git-dir >/dev/null 2>&1; then
  echo "branch: $(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo detached) @ $(git rev-parse --short HEAD 2>/dev/null || echo none)"
  echo ""
  echo "--- Uncommitted Diff Summary ---"
  git diff --stat || true
  echo ""
  echo "--- Last 8 Commits With Stat ---"
  git log -n 8 --stat --oneline || true
fi

if [ -n "$keyword" ]; then
  echo ""
  echo "--- Code References Matching: $keyword ---"
  if command -v rg >/dev/null 2>&1; then
    rg -n --max-count 5 --max-filesize 256K -- "$keyword" . | head -n 60 || true
  else
    grep -rn -- "$keyword" . 2>/dev/null | head -n 60 || true
  fi
fi
