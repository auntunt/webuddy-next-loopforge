#!/usr/bin/env bash
# Read-only Recall context snapshot for pstack intake & blast-radius scoping.
# Usage: recall-snapshot.sh [repo-path] [recent-commits=10]
set -euo pipefail

repo="${1:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
limit="${2:-10}"
cd "$repo"

echo "=== RECALL SNAPSHOT ==="
echo "repo: $repo"
echo "timestamp_utc: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
if git rev-parse --git-dir >/dev/null 2>&1; then
  echo "branch: $(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo detached)"
  echo "head: $(git rev-parse --short HEAD 2>/dev/null || echo none)"
  echo ""
  echo "--- Working Tree Status ---"
  git status -sb || true
  echo ""
  echo "--- Recent Commits ($limit) ---"
  git log -n "$limit" --oneline --no-decorate || true
  echo ""
  echo "--- Recently Touched Files (last $limit commits) ---"
  git log -n "$limit" --name-only --pretty=format: | sed '/^$/d' | sort | uniq -c | sort -rn | head -n 25 || true
else
  echo "warn: not a git repository"
fi
echo ""
echo "--- Top-Level Layout ---"
ls -la "$repo" | head -n 30
