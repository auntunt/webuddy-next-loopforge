#!/usr/bin/env bash
# Read-only pre-release independent audit script (never modifies files).
# Usage: release-audit.sh [repo-path] [base-ref=origin/main]
set -euo pipefail

repo="${1:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
base_ref="${2:-}"
cd "$repo"

echo "=== PRE-RELEASE INDEPENDENT AUDIT (READ-ONLY) ==="
echo "repo: $repo"
echo "timestamp_utc: $(date -u +%Y-%m-%dT%H:%M:%SZ)"

if ! git rev-parse --git-dir >/dev/null 2>&1; then
  echo "error: not a git repository" >&2
  exit 1
fi

if [ -z "$base_ref" ]; then
  for cand in origin/main origin/master HEAD~1; do
    if git rev-parse --verify --quiet "$cand^{commit}" >/dev/null 2>&1; then
      base_ref="$cand"; break
    fi
  done
fi

echo "branch: $(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo detached)"
echo "head: $(git rev-parse --short HEAD 2>/dev/null || echo none)"
echo "base: ${base_ref:-none}"

echo ""
echo "--- 1. Working Tree Cleanliness ---"
dirty="$(git status --porcelain)"
if [ -z "$dirty" ]; then
  echo "CLEAN (no uncommitted changes)"
else
  echo "DIRTY:"
  echo "$dirty" | head -n 40
fi

if [ -n "$base_ref" ]; then
  echo ""
  echo "--- 2. Diff Scope vs $base_ref ---"
  git diff --stat "$base_ref"...HEAD 2>/dev/null || git diff --stat "$base_ref" || true
  echo ""
  echo "--- 3. Potential Secret / Debug Artifact Scan in Added Lines ---"
  hits="$( (git diff "$base_ref"...HEAD 2>/dev/null || git diff "$base_ref" || true) | grep -E '^\+[^+]' | grep -nE 'AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{20,}|sk-[A-Za-z0-9]{20,}|BEGIN (RSA|EC|OPENSSH) PRIVATE KEY|console\.log\(|debugger;' | head -n 20 || true )"
  if [ -z "$hits" ]; then
    echo "PASS (no obvious secret or debugger hits in added lines)"
  else
    echo "WARN (review added lines):"
    echo "$hits"
  fi
fi
