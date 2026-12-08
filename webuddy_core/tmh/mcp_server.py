"""Zero-dependency stdio MCP (Model Context Protocol) server for TMH.

Speaks JSON-RPC 2.0 over newline-delimited stdin/stdout so Cursor, Claude Code,
Codex, and other MCP clients can query TMH's deterministic code graph, living
knowledge base, impact analysis, and anti-hallucination evidence verifier
without installing any third-party Python packages.

Usage:
    tmh-mcp [--repo /path/to/repo]
    tmh mcp [--repo /path/to/repo]
    python -m tmh.mcp_server [--repo /path/to/repo]
"""
from __future__ import annotations

import argparse
import json
import math
import os
import sys
from pathlib import Path
from typing import Any, TextIO

from . import __version__
try:
    from . import bridge
except ImportError:
    _parent_dir = str(Path(__file__).resolve().parents[1])
    if _parent_dir not in sys.path:
        sys.path.insert(0, _parent_dir)
    import bridge  # type: ignore

SUPPORTED_PROTOCOL_VERSIONS = (
    "2025-06-18",
    "2025-03-26",
    "2024-11-05",
)
DEFAULT_PROTOCOL_VERSION = "2025-06-18"


class _InvalidParamsError(ValueError):
    pass


def _tool_definitions() -> list[dict[str, Any]]:
    return [
        {
            "name": "tmh_scan",
            "description": (
                "Scan and index a repository into TMH's deterministic SQLite code graph "
                "(.tmh/cache/graph.db) and bootstrap living knowledge pages (multi-language "
                "call chains, HTTP routes, DB tables/DDL, domains, flows, and statecharts)."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Local path to the repository (optional if server started with --repo or TMH_REPO).",
                    },
                },
            },
        },
        {
            "name": "tmh_overview",
            "description": (
                "Get architecture overview of the code graph: business domains, flows, "
                "database tables/DDL/FK relations, CRUD matrix, and built-in domain KBs."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Optional local repository path (omit to inspect built-in KBs only).",
                    },
                },
            },
        },
        {
            "name": "tmh_search",
            "description": (
                "Search across the code graph (domains, flows, tables, symbols), living "
                "project knowledge pages (.tmh/knowledge/), and built-in domain KBs "
                "(supports bilingual Chinese-English keyword expansion)."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "query": {
                        "type": "string",
                        "description": "Search query (symbol, table, business term, or file keyword).",
                    },
                    "repoPath": {
                        "type": "string",
                        "description": "Optional local repository path.",
                    },
                    "limit": {
                        "type": "integer",
                        "description": "Maximum number of results to return (default: 30).",
                        "default": 30,
                    },
                },
                "required": ["query"],
            },
        },
        {
            "name": "tmh_read",
            "description": (
                "Read a built-in domain KB (e.g. builtin:crypto-sm.md), a living knowledge "
                "page (.tmh/knowledge/...), or a repository source file by line range "
                "(secret files are automatically blocked)."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "path": {
                        "type": "string",
                        "description": "Document path such as builtin:db-dialects.md or a repo-relative path.",
                    },
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (required when reading repo files).",
                    },
                    "start": {
                        "type": "integer",
                        "description": "1-based start line number (0 = beginning).",
                        "default": 0,
                    },
                    "end": {
                        "type": "integer",
                        "description": "1-based end line number (0 = default window).",
                        "default": 0,
                    },
                },
                "required": ["path"],
            },
        },
        {
            "name": "tmh_verify_evidence",
            "description": (
                "Anti-hallucination source citation verifier: check a file:line or "
                "file:start-end reference against the repository and return exact lines."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "ref": {
                        "type": "string",
                        "description": "Source reference in file:line or file:start-end format.",
                    },
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                },
                "required": ["ref"],
            },
        },
        {
            "name": "tmh_impact",
            "description": (
                "Deterministic change impact analysis: given a file path, symbol, table, "
                "or HTTP route, return affected call chains, business domains, flows, and tables."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "target": {
                        "type": "string",
                        "description": "File path, function/class symbol, DB table, or route keyword.",
                    },
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                    "depth": {
                        "type": "integer",
                        "description": "Maximum call graph traversal depth (default: 3).",
                        "default": 3,
                    },
                },
                "required": ["target"],
            },
        },
        {
            "name": "tmh_chain",
            "description": (
                "Business-flow evidence Q&A: trace a business question or requirement "
                "to related domains, flows, data tables, and verifiable source citations."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "query": {
                        "type": "string",
                        "description": "Business question, feature description, or workflow keyword.",
                    },
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                    "flows": {
                        "type": "integer",
                        "description": "Maximum number of flows to trace (default: 6).",
                        "default": 6,
                    },
                },
                "required": ["query"],
            },
        },
        {
            "name": "tmh_statecharts",
            "description": (
                "Extract code-level state machines and state transitions detected in the repository."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                },
            },
        },
        {
            "name": "tmh_kb_status",
            "description": (
                "Inspect living knowledge base status: page coverage, confirmed vs. inferred "
                "pages, code-fingerprint staleness, and open questions."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                },
            },
        },
        {
            "name": "tmh_kb_next",
            "description": (
                "Fetch the next batch of unwritten or stale living knowledge pages with "
                "grounded code-graph facts so an agent can author or refresh them."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                    "limit": {
                        "type": "integer",
                        "description": "Number of pages to claim (default: 3).",
                        "default": 3,
                    },
                    "query": {
                        "type": "string",
                        "description": "Optional topic filter for prioritizing pages.",
                        "default": "",
                    },
                    "who": {
                        "type": "string",
                        "description": "Author identifier (default: tmh-ai).",
                        "default": "tmh-ai",
                    },
                },
            },
        },
        {
            "name": "tmh_kb_commit",
            "description": (
                "Write or update a living knowledge page (.tmh/knowledge/) with automatic "
                "source-citation validation and code-fingerprint anchoring."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "pageId": {
                        "type": "string",
                        "description": "Knowledge page ID returned by tmh_kb_next or tmh_kb_status.",
                    },
                    "title": {
                        "type": "string",
                        "description": "Human-readable page title.",
                    },
                    "summary": {
                        "type": "string",
                        "description": "Concise one-line summary of the page.",
                    },
                    "content": {
                        "type": "string",
                        "description": "Markdown body of the knowledge page.",
                    },
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                    "who": {
                        "type": "string",
                        "description": "Author identifier (default: tmh-ai).",
                        "default": "tmh-ai",
                    },
                },
                "required": ["pageId", "title", "summary", "content"],
            },
        },
        {
            "name": "tmh_kb_confirm",
            "description": (
                "Mark a living knowledge page as human/reviewer confirmed so downstream "
                "agents know its business rules have been verified."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "pageId": {
                        "type": "string",
                        "description": "Knowledge page ID to confirm.",
                    },
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                    "by": {
                        "type": "string",
                        "description": "Reviewer identifier (default: user).",
                        "default": "user",
                    },
                },
                "required": ["pageId"],
            },
        },
        {
            "name": "tmh_kb_sync",
            "description": (
                "Silently refresh living KB tmh:facts blocks and stale markers against current code "
                "without overwriting human-authored sections."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                    "rebuildGraph": {
                        "type": "boolean",
                        "description": "Whether to incrementally rebuild graph.db first (default: true).",
                        "default": True,
                    },
                },
            },
        },
        {
            "name": "tmh_review_context",
            "description": (
                "Fast pure-SQLite code-review context generator (<200ms): produces diffSymbolIndex, "
                "upstream/downstream hops, statecharts, DDL, blindSpots, 0-token pitfall checks, "
                "and 14K semantic connected-component review batches."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo).",
                    },
                    "baseRef": {
                        "type": "string",
                        "description": "Optional Git base ref or range (e.g. HEAD~1, main, A..B).",
                    },
                    "changedFiles": {
                        "type": "array",
                        "items": {"type": "string"},
                        "description": "Optional list of repo-relative changed file paths.",
                    },
                    "maxBatchChars": {
                        "type": "integer",
                        "description": "Max characters per connected-component review batch (default: 14000).",
                        "default": 14000,
                    },
                    "hops": {
                        "type": "integer",
                        "description": "Upstream/downstream BFS hop depth (default: 2).",
                        "default": 2,
                    },
                },
            },
        },
        {
            "name": "tmh_risk_check",
            "description": (
                "80/20 red-line change classifier with AST semantic debouncing: "
                "classifies diffs into COMMENT_OR_FORMAT_ONLY (AUTO_PASS, exempt409=true), "
                "LOW_RISK (FAST_TRACK), or RED_LINE (STRICT_DUAL_REVIEW for DDL/schema, "
                "auth/security, money/state-machine, weakened test assertions, or CI/infra "
                "boundaries) with structured file:line reasons."
            ),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "repoPath": {
                        "type": "string",
                        "description": "Local repository path (optional if server started with --repo or fileDiffs is provided).",
                    },
                    "baseRef": {
                        "type": "string",
                        "description": "Optional Git base ref or range (e.g. HEAD~1, main, A..B).",
                    },
                    "changedFiles": {
                        "type": "array",
                        "items": {"type": "string"},
                        "description": "Optional list of repo-relative changed file paths to analyze.",
                    },
                    "fileDiffs": {
                        "type": "array",
                        "items": {
                            "type": "object",
                            "properties": {
                                "path": {"type": "string"},
                                "before": {"type": ["string", "null"]},
                                "after": {"type": ["string", "null"]},
                            },
                            "required": ["path"],
                        },
                        "description": "Optional direct before/after file snapshots for non-Git repos or in-memory checks.",
                    },
                },
            },
        },
    ]


def _opt_str(args, key, default=""):
    value = args.get(key, default)
    if not isinstance(value, str):
        raise _InvalidParamsError(f"{key} must be a string")
    return value


def _req_str(args, key):
    value = _opt_str(args, key).strip()
    if not value:
        raise _InvalidParamsError(f"{key} is required")
    return value


def _opt_int(args, key, default, *, min_val=None, max_val=None):
    if key not in args:
        return default
    value = args[key]
    if isinstance(value, bool) or not isinstance(value, int):
        raise _InvalidParamsError(f"{key} must be an integer")
    if min_val is not None and value < min_val:
        raise _InvalidParamsError(f"{key} must be >= {min_val}")
    if max_val is not None and value > max_val:
        raise _InvalidParamsError(f"{key} must be <= {max_val}")
    return value


def _opt_bool(args, key, default):
    if key not in args:
        return default
    value = args[key]
    if not isinstance(value, bool):
        raise _InvalidParamsError(f"{key} must be a boolean")
    return value


def _reject_non_finite(value: str):
    raise ValueError(f"Invalid JSON constant: {value}")


def _parse_finite_float(value: str) -> float:
    num = float(value)
    if not math.isfinite(num):
        raise ValueError(f"Non-finite float is not valid JSON: {value}")
    return num


def _strict_json_loads(raw: str) -> Any:
    return json.loads(raw, parse_constant=_reject_non_finite, parse_float=_parse_finite_float)


def _write_stream_json(stream: TextIO, data: Any, *, pretty: bool = False) -> None:
    indent = 2 if pretty else None
    line = json.dumps(data, ensure_ascii=False, allow_nan=False, indent=indent) + "\n"
    buffer = getattr(stream, "buffer", None)
    if buffer is not None:
        # Escaped lone surrogates from JSON input must stay escaped on the wire.
        buffer.write(line.encode("utf-8", errors="backslashreplace"))
        buffer.flush()
    else:
        try:
            stream.write(line)
        except UnicodeEncodeError:
            stream.write(json.dumps(data, ensure_ascii=True, allow_nan=False, indent=indent) + "\n")
        stream.flush()


def _write_response(out_stream: TextIO, resp: Any) -> None:
    _write_stream_json(out_stream, resp)


def _parse_allowed_repos(
    default_repo: str | None,
    allowed_repos: list[str] | tuple[str, ...] | None,
    env_allowed: str,
) -> list[str]:
    raw_entries: list[str] = []
    if default_repo:
        raw_entries.append(default_repo)
    if allowed_repos:
        for item in allowed_repos:
            if isinstance(item, str) and item.strip():
                raw_entries.append(item.strip())
    if env_allowed:
        for segment in env_allowed.split(os.pathsep):
            for piece in segment.split(","):
                piece = piece.strip()
                if piece:
                    raw_entries.append(piece)
    resolved_list: list[str] = []
    seen: set[str] = set()
    for entry in raw_entries:
        resolved = str(Path(entry).expanduser().resolve())
        if resolved not in seen:
            seen.add(resolved)
            resolved_list.append(resolved)
    return resolved_list


class TMHMCPServer:
    """Pure-stdlib JSON-RPC 2.0 stdio server for TMH."""

    def __init__(
        self,
        default_repo: str | None = None,
        *,
        allow_any_repo: bool = False,
        allowed_repos: list[str] | tuple[str, ...] | None = None,
    ) -> None:
        env_repo = os.environ.get("TMH_REPO", "").strip()
        chosen = (default_repo or env_repo).strip()
        self.default_repo: str | None = str(Path(chosen).expanduser().resolve()) if chosen else None
        self.allowed_repos: list[str] = _parse_allowed_repos(
            self.default_repo,
            allowed_repos,
            os.environ.get("TMH_ALLOWED_REPOS", "").strip(),
        )
        self.allow_any_repo = allow_any_repo
        self.protocol_version: str = DEFAULT_PROTOCOL_VERSION
        self.tools = _tool_definitions()
        self._tool_names = {t["name"] for t in self.tools}

    def _resolve_repo(self, args: dict[str, Any], *, required: bool) -> str | None:
        raw = _opt_str(args, "repoPath").strip() if args.get("repoPath") is not None else ""
        if raw:
            resolved = Path(raw).expanduser().resolve()
            if self.allowed_repos and not self.allow_any_repo:
                if not any(resolved.is_relative_to(Path(allowed)) for allowed in self.allowed_repos):
                    raise ValueError(
                        f"repoPath is outside the allowed repository whitelist (--repo / --allow-repo / TMH_ALLOWED_REPOS): {raw}"
                    )
            return str(resolved)
        if self.default_repo:
            return self.default_repo
        if required:
            raise ValueError(
                "repoPath is required (or start tmh-mcp with --repo / TMH_REPO)"
            )
        return None

    def _call_tool(self, name: str, args: dict[str, Any]) -> Any:
        if name == "tmh_scan":
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            return bridge._scan(repo)

        if name == "tmh_overview":
            repo = self._resolve_repo(args, required=False)
            return bridge._overview(repo)

        if name == "tmh_search":
            query = _req_str(args, "query")
            repo = self._resolve_repo(args, required=False)
            limit = _opt_int(args, "limit", 30, min_val=0)
            return bridge._search(repo, query, limit)

        if name == "tmh_read":
            path = _req_str(args, "path")
            repo = self._resolve_repo(args, required=not path.startswith("builtin:"))
            start = _opt_int(args, "start", 0, min_val=0)
            end = _opt_int(args, "end", 0, min_val=0)
            return bridge._read(repo, path, start, end)

        if name == "tmh_verify_evidence":
            ref = _req_str(args, "ref")
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            return bridge._verify_evidence(repo, ref)

        if name == "tmh_impact":
            target = _req_str(args, "target")
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            depth = _opt_int(args, "depth", 3, min_val=1)
            return bridge._impact(repo, target, depth)

        if name == "tmh_chain":
            query = _req_str(args, "query")
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            flows = _opt_int(args, "flows", 6, min_val=1)
            return bridge._chain(repo, query, flows)

        if name == "tmh_statecharts":
            repo = self._resolve_repo(args, required=False)
            return bridge._statecharts(repo)

        if name == "tmh_kb_status":
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            return bridge._kb_status(repo)

        if name == "tmh_kb_next":
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            limit = _opt_int(args, "limit", 3, min_val=1)
            query = _opt_str(args, "query")
            who = _opt_str(args, "who", "tmh-ai")
            return bridge._kb_next(repo, limit, query, who)

        if name == "tmh_kb_commit":
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            page_id = _req_str(args, "pageId")
            title = _req_str(args, "title")
            summary = _req_str(args, "summary")
            content = _opt_str(args, "content")
            who = _opt_str(args, "who", "tmh-ai")
            return bridge._kb_commit(repo, page_id, title, summary, content, who)

        if name == "tmh_kb_confirm":
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            page_id = _req_str(args, "pageId")
            by = _opt_str(args, "by", "user")
            return bridge._confirm_page(repo, page_id, by)

        if name == "tmh_kb_sync":
            rebuild = _opt_bool(args, "rebuildGraph", True)
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            return bridge._kb_sync(repo, rebuild_graph=rebuild)

        if name == "tmh_review_context":
            base_ref = _opt_str(args, "baseRef") if args.get("baseRef") is not None else ""
            raw_files = args.get("changedFiles")
            changed_files: list[str] | None = None
            if raw_files is not None:
                if not isinstance(raw_files, list) or not all(isinstance(x, str) for x in raw_files):
                    raise _InvalidParamsError("changedFiles must be an array of strings")
                changed_files = [x.strip() for x in raw_files if x.strip()]
            max_batch_chars = _opt_int(args, "maxBatchChars", 14000, min_val=500)
            hops = _opt_int(args, "hops", 2, min_val=1, max_val=5)
            repo = self._resolve_repo(args, required=True)
            assert repo is not None
            return bridge._review_context(
                repo,
                changed_files=changed_files,
                base_ref=base_ref or None,
                max_batch_chars=max_batch_chars,
                hops=hops,
            )

        if name == "tmh_risk_check":
            base_ref = _opt_str(args, "baseRef") if args.get("baseRef") is not None else ""
            raw_files = args.get("changedFiles")
            changed_files: list[str] | None = None
            if raw_files is not None:
                if not isinstance(raw_files, list) or not all(isinstance(x, str) for x in raw_files):
                    raise _InvalidParamsError("changedFiles must be an array of strings")
                changed_files = [x.strip() for x in raw_files if x.strip()]
            raw_diffs = args.get("fileDiffs")
            file_diffs: list[dict[str, Any]] | None = None
            if raw_diffs is not None:
                if not isinstance(raw_diffs, list) or not all(isinstance(x, dict) for x in raw_diffs):
                    raise _InvalidParamsError("fileDiffs must be an array of {path, before, after} objects")
                file_diffs = raw_diffs
            repo = self._resolve_repo(args, required=file_diffs is None)
            return bridge._risk_check(
                repo,
                changed_files=changed_files,
                base_ref=base_ref or None,
                file_diffs=file_diffs,
            )

        raise KeyError(f"unknown tool: {name}")

    def handle_message(self, msg: Any) -> dict | list | None:
        if isinstance(msg, list):
            if not msg or self.protocol_version == "2025-06-18":
                return self._error(None, -32600, "Invalid Request: batch requests are not supported")
            responses = []
            for item in msg:
                try:
                    response = self._handle_single(item)
                except Exception:
                    response = self._internal_error(item)
                if response is not None:
                    responses.append(response)
            return responses or None
        return self._handle_single(msg)

    def _internal_error(self, msg: Any) -> dict | None:
        if isinstance(msg, dict) and "id" not in msg:
            return None
        return self._error(msg.get("id") if isinstance(msg, dict) else None, -32603, "Internal error")

    def _handle_single(self, msg: Any) -> dict | None:
        if not isinstance(msg, dict):
            return self._error(None, -32600, "Invalid Request: expected JSON object")
        if msg.get("jsonrpc") != "2.0":
            return self._error(None, -32600, "Invalid Request: jsonrpc must be '2.0'")

        req_id = msg.get("id")
        is_notification = "id" not in msg
        if not is_notification and (
            isinstance(req_id, bool) or not isinstance(req_id, (str, int, float))
            or (isinstance(req_id, float) and not math.isfinite(req_id))
        ):
            return self._error(None, -32600, "Invalid Request: invalid id")
        method = msg.get("method")
        if not isinstance(method, str) or not method:
            return self._error(req_id, -32600, "Invalid Request: missing method")
        params = msg.get("params")
        if params is None:
            params = {}
        elif not isinstance(params, dict):
            return None if is_notification else self._error(req_id, -32602, "Invalid params: expected object")

        if is_notification:
            return None
        if method.startswith("notifications/"):
            return self._error(req_id, -32600, "Invalid Request: notifications must not include id")
        if method == "initialize":
            client_version = params.get("protocolVersion")
            version = client_version if client_version in SUPPORTED_PROTOCOL_VERSIONS else DEFAULT_PROTOCOL_VERSION
            self.protocol_version = version
            return self._result(
                req_id,
                {
                    "protocolVersion": version,
                    "capabilities": {"tools": {"listChanged": False}},
                    "serverInfo": {"name": "tmh", "version": __version__},
                },
            )

        if method == "ping":
            return self._result(req_id, {})

        if method == "tools/list":
            return self._result(req_id, {"tools": self.tools})

        if method == "tools/call":
            tool_name = params.get("name")
            arguments = params.get("arguments")
            if arguments is None:
                arguments = {}
            if not isinstance(tool_name, str) or tool_name not in self._tool_names:
                return self._error(req_id, -32602, f"Unknown tool: {tool_name}")
            if not isinstance(arguments, dict):
                return self._error(req_id, -32602, "Invalid params: arguments must be an object")
            try:
                data = self._call_tool(tool_name, arguments)
                payload = json.dumps(data, ensure_ascii=False, allow_nan=False, indent=2)
                return self._result(
                    req_id,
                    {
                        "content": [{"type": "text", "text": payload}],
                        "isError": isinstance(data, dict) and data.get("ok") is False,
                    },
                )
            except _InvalidParamsError as exc:
                return self._error(req_id, -32602, f"Invalid params: {exc}")
            except Exception as exc:
                return self._result(
                    req_id,
                    {
                        "content": [
                            {
                                "type": "text",
                                "text": json.dumps({"error": str(exc)}, ensure_ascii=False),
                            }
                        ],
                        "isError": True,
                    },
                )

        return self._error(req_id, -32601, f"Method not found: {method}")

    @staticmethod
    def _result(req_id: Any, result: dict[str, Any]) -> dict[str, Any]:
        return {"jsonrpc": "2.0", "id": req_id, "result": result}

    @staticmethod
    def _error(req_id: Any, code: int, message: str) -> dict[str, Any]:
        return {
            "jsonrpc": "2.0",
            "id": req_id,
            "error": {"code": code, "message": message},
        }

    def serve(self, stdin: TextIO | None = None, stdout: TextIO | None = None) -> int:
        in_stream = stdin or sys.stdin
        out_stream = stdout or sys.stdout
        frames = iter(getattr(in_stream, "buffer", in_stream))
        old_stdout = sys.stdout
        # Protect JSON-RPC stdio stream from stray print() calls inside underlying libraries.
        sys.stdout = sys.stderr
        try:
            while True:
                try:
                    line = next(frames)
                    if isinstance(line, bytes):
                        line = line.decode("utf-8")
                    if not line.strip():
                        continue
                    msg = _strict_json_loads(line)
                except StopIteration:
                    break
                except (ValueError, RecursionError) as exc:
                    # UnicodeDecodeError and JSONDecodeError both derive from ValueError.
                    resp = self._error(None, -32700, f"Parse error: {exc}")
                else:
                    try:
                        resp = self.handle_message(msg)
                    except Exception:
                        resp = self._internal_error(msg)
                if resp is not None:
                    _write_response(out_stream, resp)
        except BrokenPipeError:
            if out_stream is sys.__stdout__:
                # Prevent a second flush of the broken pipe at interpreter shutdown.
                with open(os.devnull, "wb") as sink:
                    os.dup2(sink.fileno(), out_stream.fileno())
        finally:
            sys.stdout = old_stdout
        return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="tmh-mcp",
        description="TMH zero-dependency stdio MCP server for AI coding agents",
    )
    parser.add_argument(
        "--repo",
        default="",
        help="Optional default repository path so MCP clients can omit repoPath.",
    )
    parser.add_argument(
        "--allow-repo",
        action="append",
        default=[],
        metavar="DIR",
        help="Repeatable allowed repository root for multi-repo MCP sessions (also reads TMH_ALLOWED_REPOS).",
    )
    parser.add_argument(
        "--version",
        action="version",
        version=f"tmh-mcp {__version__}",
    )
    parser.add_argument("--allow-any-repo", action="store_true", help="Allow repoPath outside the configured workspace")
    args = parser.parse_args(argv)
    try:
        server = TMHMCPServer(
            default_repo=args.repo or None,
            allow_any_repo=args.allow_any_repo,
            allowed_repos=args.allow_repo,
        )
    except Exception as exc:
        _write_stream_json(sys.stderr, {"error": str(exc)})
        return 1
    return server.serve()


if __name__ == "__main__":
    raise SystemExit(main())
