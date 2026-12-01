#!/usr/bin/env bash
# pstack Prove-It-Works gate runner: executes a verification command, captures
# real exit status + output summary, and logs the proof row via log.sh.
# Usage: prove-gate.sh <logfile.tsv> <phase> <decision> -- <command...>
set -euo pipefail

if [ "$#" -lt 5 ]; then
  echo "usage: prove-gate.sh <logfile.tsv> <phase> <decision> -- <command...>" >&2
  exit 2
fi

logfile="$1"; phase="$2"; decision="$3"; shift 3
if [ "$1" = "--" ]; then shift; fi
if [ "$#" -eq 0 ]; then
  echo "error: missing verification command after --" >&2
  exit 2
fi

script_dir="$(cd "$(dirname "$0")" && pwd)"
tmp_out="$(mktemp)"
trap 'rm -f "$tmp_out"' EXIT

sha="$(git rev-parse --short HEAD 2>/dev/null || echo nogit)"
cmd_str="$*"
set +e
"$@" >"$tmp_out" 2>&1
rc=$?
set -e

tail_summary="$(tail -n 8 "$tmp_out" | tr '\t\n\r' '   ' | cut -c1-240)"
result="PASS(rc=0)"
if [ "$rc" -ne 0 ]; then
  result="FAIL(rc=$rc)"
fi

if [ -x "$script_dir/log.sh" ]; then
  "$script_dir/log.sh" "$logfile" "$phase" "$decision" "cmd: $cmd_str" "sha=$sha | $tail_summary" "$result"
fi

cat "$tmp_out"
echo "=== PROVE GATE: $result (sha=$sha) ===" >&2
exit "$rc"
