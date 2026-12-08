"""Unified CLI entrypoint for TMH.

Exposes:
- All deterministic code-graph & living-KB commands (scan, overview, search,
  read, verify-evidence, statecharts, impact, chain, questions, ask, answer,
  confirm-page, kb-status, kb-next, kb-commit)
- Tamper-evident hash-chain evidence commands (evidence-append,
  evidence-export, evidence-verify)
- Built-in stdio MCP server (`tmh mcp [--repo <path>]`)
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Any

from . import __version__, evidence, mcp_server
try:
    from . import bridge
except ImportError:
    _parent_dir = str(Path(__file__).resolve().parents[1])
    if _parent_dir not in sys.path:
        sys.path.insert(0, _parent_dir)
    import bridge  # type: ignore
from .mcp_server import _strict_json_loads, _write_stream_json


def _print_json(data: Any, pretty: bool = False) -> None:
    _write_stream_json(sys.stdout, data, pretty=pretty)


def _evidence_append(path: str, kind: str, by: str, data_json: str) -> dict[str, Any]:
    parsed = _strict_json_loads(data_json)
    if not isinstance(parsed, dict):
        raise ValueError("--data must be a JSON object")
    rec = evidence.append(Path(path).expanduser(), kind=kind, by=by, data=parsed)
    return {"ok": True, "record": rec}


def _evidence_export(
    path: str, name: str, summary_json: str, commit: str, out_path: str
) -> dict[str, Any]:
    summary = _strict_json_loads(summary_json)
    if not isinstance(summary, dict):
        raise ValueError("--summary must be a JSON object")
    log_p = Path(path).expanduser()
    if not log_p.is_file():
        raise ValueError(f"evidence log not found: {path}")
    recs = evidence.read(log_p)
    ok, why = evidence.check(recs)
    if not ok:
        raise ValueError(f"evidence chain is broken: {why}")
    stmt = evidence.statement(name=name, recs=recs, summary=summary, commit=commit)
    if out_path:
        dest = Path(out_path).expanduser()
        if dest.resolve() == log_p.resolve() or (dest.exists() and dest.samefile(log_p)):
            raise ValueError("--out must not point to the same file as --log")
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_text(json.dumps(stmt, ensure_ascii=False, allow_nan=False, indent=2), encoding="utf-8")
        return {"ok": True, "path": str(dest), "records": len(recs), "head": evidence.head(recs)}
    return stmt


def _evidence_verify(statement_path: str, anchor: str, key: str) -> dict[str, Any]:
    raw = Path(statement_path).expanduser().read_text(encoding="utf-8")
    stmt = _strict_json_loads(raw)
    if not isinstance(stmt, dict):
        raise ValueError("statement must be a JSON object")
    verdict, notes = evidence.verify_statement(stmt, anchor=anchor, key=key, marked=True)
    return {
        "ok": verdict in ("consistent", "anchored"),
        "verdict": verdict,
        "notes": [{"mark": m, "text": t} for m, t in notes],
    }


def _parse_file_diffs_arg(raw: str) -> list[dict[str, Any]]:
    text = (raw or "").strip()
    if text.startswith("@"):
        p = Path(text[1:]).expanduser()
        text = p.read_text(encoding="utf-8")
    elif text == "-":
        text = sys.stdin.read()
    parsed = _strict_json_loads(text)
    if not isinstance(parsed, list):
        raise ValueError("--file-diffs must be a JSON array of {path, before, after} objects")
    return parsed


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="tmh",
        description="TMH — Deterministic Code Graph, Living Knowledge Base & Evidence Engine",
    )
    parser.add_argument("--version", action="version", version=f"tmh {__version__}")
    parser.add_argument(
        "--pretty",
        action="store_true",
        help="Pretty-print JSON output with indentation.",
    )
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_mcp = sub.add_parser("mcp", help="Start the zero-dependency stdio MCP server")
    p_mcp.add_argument(
        "--repo",
        default="",
        help="Optional default repository path for MCP tool calls",
    )
    p_mcp.add_argument(
        "--allow-repo",
        action="append",
        default=[],
        metavar="DIR",
        help="Repeatable allowed repository root for multi-repo MCP sessions (also reads TMH_ALLOWED_REPOS)",
    )
    p_mcp.add_argument("--allow-any-repo", action="store_true", help="Allow repoPath outside the configured workspace")

    p_scan = sub.add_parser("scan", help="Scan a repository and build .tmh/cache/graph.db")
    p_scan.add_argument("--repo", required=True)

    p_ov = sub.add_parser("overview", help="Show architecture overview and built-in KBs")
    p_ov.add_argument("--repo", default="")

    p_search = sub.add_parser("search", help="Search code graph, living KB, and built-in KBs")
    p_search.add_argument("--repo", default="")
    p_search.add_argument("--query", required=True)
    p_search.add_argument("--limit", type=int, default=30)

    p_read = sub.add_parser("read", help="Read built-in KB, .tmh/knowledge page, or source file")
    p_read.add_argument("--repo", default="")
    p_read.add_argument("--path", required=True)
    p_read.add_argument("--start", type=int, default=0)
    p_read.add_argument("--end", type=int, default=0)

    p_ev = sub.add_parser("verify-evidence", help="Verify a file:line[-end] source citation")
    p_ev.add_argument("--repo", required=True)
    p_ev.add_argument("--ref", required=True)

    p_sc = sub.add_parser("statecharts", help="Extract code-level statecharts")
    p_sc.add_argument("--repo", default="")

    p_imp = sub.add_parser("impact", help="Analyze change impact for a file, symbol, or table")
    p_imp.add_argument("--repo", required=True)
    p_imp.add_argument("--target", required=True)
    p_imp.add_argument("--depth", type=int, default=3)

    p_ch = sub.add_parser("chain", help="Trace business flows and verifiable source citations")
    p_ch.add_argument("--repo", required=True)
    p_ch.add_argument("--query", required=True)
    p_ch.add_argument("--flows", type=int, default=6)

    p_qs = sub.add_parser("questions", help="List open knowledge questions")
    p_qs.add_argument("--repo", required=True)

    p_ask = sub.add_parser("ask", help="Record an open business question")
    p_ask.add_argument("--repo", required=True)
    p_ask.add_argument("--question", required=True)
    p_ask.add_argument("--pages", default="")
    p_ask.add_argument("--who", default="user")

    p_ans = sub.add_parser("answer", help="Answer an open business question")
    p_ans.add_argument("--repo", required=True)
    p_ans.add_argument("--num", type=int, required=True)
    p_ans.add_argument("--text", required=True)
    p_ans.add_argument("--by", default="user")

    p_cf = sub.add_parser("confirm-page", help="Mark a living knowledge page as confirmed")
    p_cf.add_argument("--repo", required=True)
    p_cf.add_argument("--page-id", required=True)
    p_cf.add_argument("--by", default="user")

    p_kbs = sub.add_parser("kb-status", help="Show living knowledge base status and staleness")
    p_kbs.add_argument("--repo", required=True)

    p_kbn = sub.add_parser("kb-next", help="Claim next batch of unwritten/stale knowledge pages")
    p_kbn.add_argument("--repo", required=True)
    p_kbn.add_argument("--limit", type=int, default=3)
    p_kbn.add_argument("--query", default="")
    p_kbn.add_argument("--who", default="tmh-ai")

    p_kbc = sub.add_parser("kb-commit", help="Commit a living knowledge page (body from stdin)")
    p_kbc.add_argument("--repo", required=True)
    p_kbc.add_argument("--page-id", required=True)
    p_kbc.add_argument("--title", required=True)
    p_kbc.add_argument("--summary", required=True)
    p_kbc.add_argument("--who", default="tmh-ai")

    p_ea = sub.add_parser("evidence-append", help="Append a record to a hash-chained evidence log")
    p_ea.add_argument("--log", required=True, help="Path to JSONL evidence log file")
    p_ea.add_argument("--kind", required=True, help="Event kind (e.g. review, test, signoff)")
    p_ea.add_argument("--by", default="user", help="Actor identifier")
    p_ea.add_argument("--data", default="{}", help="JSON object payload")

    p_ee = sub.add_parser("evidence-export", help="Export an in-toto Statement v1 evidence package")
    p_ee.add_argument("--log", required=True, help="Path to JSONL evidence log file")
    p_ee.add_argument("--name", required=True, help="Package/ticket subject name")
    p_ee.add_argument("--summary", default="{}", help="JSON summary object")
    p_ee.add_argument("--commit", default="", help="Optional 40-char git commit SHA")
    p_ee.add_argument("--out", default="", help="Optional output file path (stdout if omitted)")

    p_evf = sub.add_parser("evidence-verify", help="Verify an exported in-toto evidence package")
    p_evf.add_argument("--statement", required=True, help="Path to exported statement JSON")
    p_evf.add_argument("--anchor", default="", help="Optional >=32-hex anchor hash kept at sign-off")
    p_evf.add_argument("--key", default="", help="Optional expected signer key fingerprint")

    p_kbsy = sub.add_parser("kb-sync", help="Silently refresh living KB facts and stale markers")
    p_kbsy.add_argument("--repo", required=True)
    p_kbsy.add_argument("--no-rebuild", action="store_true")

    p_rc = sub.add_parser(
        "risk-check",
        help="80/20 red-line change classifier with AST semantic debouncing",
    )
    p_rc.add_argument("--repo", default=".", help="Path to repository (default: current directory)")
    p_rc.add_argument("--base", default="", help="Optional Git base ref or range (e.g. HEAD~1, main)")
    p_rc.add_argument(
        "--files",
        nargs="+",
        action="extend",
        default=[],
        help="Optional changed repo-relative file paths (space or comma separated)",
    )
    p_rc.add_argument(
        "--file-diffs",
        default="",
        help="Optional JSON array (or @path/to/diffs.json or '-' for stdin) of {path, before, after} objects",
    )
    p_rc.add_argument(
        "--fail-on-red-line",
        action="store_true",
        help="Exit with non-zero status code (2) when tier is RED_LINE",
    )
    p_rc.add_argument(
        "--json",
        action="store_true",
        dest="as_json",
        help="Emit JSON output (enabled by default)",
    )

    p_rctx = sub.add_parser(
        "review-context",
        help="Fast pure-SQLite code review context & 14K semantic connected-component batching",
    )
    p_rctx.add_argument("--repo", default=".", help="Path to repository (default: current directory)")
    p_rctx.add_argument("--base", default="", help="Optional Git base ref or range (e.g. HEAD~1, main)")
    p_rctx.add_argument(
        "--files",
        nargs="+",
        action="extend",
        default=[],
        help="Optional changed repo-relative file paths (space or comma separated)",
    )
    p_rctx.add_argument("--max-batch-chars", type=int, default=14000)
    p_rctx.add_argument("--hops", type=int, default=2)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    try:
        if args.cmd == "mcp":
            return mcp_server.TMHMCPServer(
                default_repo=args.repo or None,
                allow_any_repo=args.allow_any_repo,
                allowed_repos=args.allow_repo,
            ).serve()
        if args.cmd == "scan":
            out = bridge._scan(args.repo)
        elif args.cmd == "overview":
            out = bridge._overview(args.repo or None)
        elif args.cmd == "search":
            out = bridge._search(args.repo or None, args.query, args.limit)
        elif args.cmd == "read":
            out = bridge._read(args.repo or None, args.path, args.start, args.end)
        elif args.cmd == "verify-evidence":
            out = bridge._verify_evidence(args.repo, args.ref)
        elif args.cmd == "statecharts":
            out = bridge._statecharts(args.repo or None)
        elif args.cmd == "impact":
            out = bridge._impact(args.repo, args.target, args.depth)
        elif args.cmd == "chain":
            out = bridge._chain(args.repo, args.query, args.flows)
        elif args.cmd == "questions":
            out = bridge._questions(args.repo)
        elif args.cmd == "ask":
            pgs = [x.strip() for x in (args.pages or "").split(",") if x.strip()]
            out = bridge._ask_question(args.repo, args.question, pgs, args.who)
        elif args.cmd == "answer":
            out = bridge._answer_question(args.repo, args.num, args.text, args.by)
        elif args.cmd == "confirm-page":
            out = bridge._confirm_page(args.repo, args.page_id, args.by)
        elif args.cmd == "kb-status":
            out = bridge._kb_status(args.repo)
        elif args.cmd == "kb-next":
            out = bridge._kb_next(args.repo, args.limit, args.query, args.who)
        elif args.cmd == "kb-commit":
            body_text = sys.stdin.read()
            out = bridge._kb_commit(args.repo, args.page_id, args.title, args.summary, body_text, args.who)
        elif args.cmd == "kb-sync":
            out = bridge._kb_sync(args.repo, rebuild_graph=not args.no_rebuild)
        elif args.cmd == "evidence-append":
            out = _evidence_append(args.log, args.kind, args.by, args.data)
        elif args.cmd == "evidence-export":
            out = _evidence_export(args.log, args.name, args.summary, args.commit, args.out)
        elif args.cmd == "evidence-verify":
            out = _evidence_verify(args.statement, args.anchor, args.key)
        elif args.cmd == "risk-check":
            files_list = [f.strip() for item in (args.files or []) for f in item.split(",") if f.strip()]
            file_diffs = _parse_file_diffs_arg(args.file_diffs) if args.file_diffs else None
            repo_arg = None if (file_diffs is not None and not args.repo) else (args.repo or ".")
            if file_diffs is not None and args.repo == ".":
                repo_arg = args.repo
            out = bridge._risk_check(
                repo_arg,
                changed_files=files_list or None,
                base_ref=args.base or None,
                file_diffs=file_diffs,
            )
        elif args.cmd == "review-context":
            files_list = [f.strip() for item in (args.files or []) for f in item.split(",") if f.strip()]
            out = bridge._review_context(
                args.repo or ".",
                changed_files=files_list or None,
                base_ref=args.base or None,
                max_batch_chars=args.max_batch_chars,
                hops=args.hops,
            )
        else:
            raise ValueError(f"unknown command: {args.cmd}")
        _print_json(out, pretty=args.pretty)
        if args.cmd in ("evidence-verify", "kb-commit") and isinstance(out, dict) and out.get("ok") is False:
            return 1
        if args.cmd == "risk-check" and getattr(args, "fail_on_red_line", False) and isinstance(out, dict) and out.get("tier") == "RED_LINE":
            return 2
        return 0
    except Exception as exc:
        _write_stream_json(sys.stderr, {"error": str(exc)})
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
