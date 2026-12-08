#!/usr/bin/env python3
"""TMH Knowledge Base & Code Graph Engine / CLI Bridge.

Provides deterministic JSON operations:
  - scan --repo <path>
  - overview [--repo <path>]
  - search [--repo <path>] --query <text> [--limit 30]
  - read [--repo <path>] --path <path> [--start 0] [--end 0]
  - verify-evidence --repo <path> --ref <file:line[-end]>
  - statecharts [--repo <path>]
  - impact --repo <path> --target <symbol|file|table> [--depth 3]
  - chain --repo <path> --query <text> [--flows 6]
  - questions / ask / answer / confirm-page
  - kb-status / kb-next / kb-commit
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import stat
import sys
import time
from pathlib import Path

BASE_DIR = Path(__file__).resolve().parent
if (BASE_DIR / "tmh").is_dir() and str(BASE_DIR) not in sys.path:
    sys.path.insert(0, str(BASE_DIR))
elif (BASE_DIR.parent / "tmh").is_dir() and str(BASE_DIR.parent) not in sys.path:
    sys.path.insert(0, str(BASE_DIR.parent))
BUILTIN_KB_DIR = (BASE_DIR / "kb") if (BASE_DIR / "kb").is_dir() else (BASE_DIR / "tmh" / "kb")

_FK_TABLE_RE = re.compile(
    r"FOREIGN\s+KEY\s*\(\s*([^)]+)\s*\)\s*REFERENCES\s+([A-Za-z0-9_.\"`\[\]]+)(?:\s*\(\s*([^)]+)\s*\))?",
    re.I,
)
_FK_INLINE_RE = re.compile(
    r"\bREFERENCES\s+([A-Za-z0-9_.\"`\[\]]+)(?:\s*\(\s*([^)]+)\s*\))?",
    re.I,
)
_TABLE_CONSTRAINT_RE = re.compile(
    r"^(?:PRIMARY\s+KEY|UNIQUE|CHECK|CONSTRAINT|FOREIGN\s+KEY|INDEX|KEY)\b", re.I
)


def _strip_ident(raw: str) -> str:
    return (raw or "").strip().strip('"`[]').split(".")[-1]


def _extract_ddl_body(ddl: str) -> str:
    """Extract the top-level (...) column/constraint list, ignoring trailing comments and table options."""
    start = ddl.find("(")
    if start < 0:
        return ""
    depth = 0
    quote = ""
    i = start
    n = len(ddl)
    out: list[str] = []
    while i < n:
        ch = ddl[i]
        nx = ddl[i + 1] if i + 1 < n else ""
        if quote:
            if i > start:
                out.append(ch)
            if quote != "`" and quote != "]" and ch == "\\" and i + 1 < n:
                out.append(nx)
                i += 2
                continue
            if ch == quote:
                if quote in ("'", '"') and nx == quote:
                    out.append(nx)
                    i += 2
                    continue
                quote = ""
            i += 1
            continue
        if ch == "-" and nx == "-":
            j = ddl.find("\n", i + 2)
            if j < 0:
                break
            out.append(" ")
            i = j + 1
            continue
        if ch == "/" and nx == "*":
            j = ddl.find("*/", i + 2)
            if j < 0:
                break
            out.append(" ")
            i = j + 2
            continue
        if ch in ("'", '"', "`"):
            quote = ch
            if i > start:
                out.append(ch)
            i += 1
            continue
        if ch == "[":
            quote = "]"
            if i > start:
                out.append(ch)
            i += 1
            continue
        if ch == "(":
            depth += 1
            if depth > 1:
                out.append(ch)
        elif ch == ")":
            depth -= 1
            if depth == 0:
                return "".join(out)
            out.append(ch)
        elif depth >= 1:
            out.append(ch)
        i += 1
    return ""


def _split_ddl_items(body: str) -> list[str]:
    items: list[str] = []
    buf: list[str] = []
    depth = 0
    quote = ""
    i = 0
    n = len(body)
    while i < n:
        ch = body[i]
        nx = body[i + 1] if i + 1 < n else ""
        if quote:
            buf.append(ch)
            if quote not in ("`", "]") and ch == "\\" and i + 1 < n:
                buf.append(nx)
                i += 2
                continue
            if ch == quote:
                if quote in ("'", '"') and nx == quote:
                    buf.append(nx)
                    i += 2
                    continue
                quote = ""
            i += 1
            continue
        if ch in ("'", '"', "`"):
            quote = ch
            buf.append(ch)
            i += 1
            continue
        if ch == "[":
            quote = "]"
            buf.append(ch)
            i += 1
            continue
        if ch == "(":
            depth += 1
            buf.append(ch)
        elif ch == ")":
            depth = max(0, depth - 1)
            buf.append(ch)
        elif ch == "," and depth == 0:
            piece = " ".join("".join(buf).split())
            if piece:
                items.append(piece)
            buf = []
        else:
            buf.append(ch)
        i += 1
    tail = " ".join("".join(buf).split())
    if tail:
        items.append(tail)
    return items


def _parse_table_ddl(ddl: str, table_name_map: dict[str, str]) -> tuple[list[dict], list[dict]]:
    if not ddl or "(" not in ddl or ")" not in ddl:
        return [], []
    body = _extract_ddl_body(ddl)
    if not body:
        return [], []
    raw_items = _split_ddl_items(body)

    columns, fks, col_fk_map = [], [], {}
    for raw in raw_items:
        item = raw.rstrip(",").strip()
        if not item or item.startswith("--"):
            continue
        m_tbl_fk = _FK_TABLE_RE.search(item)
        if m_tbl_fk:
            from_col = _strip_ident(m_tbl_fk.group(1).split(",")[0])
            raw_target = _strip_ident(m_tbl_fk.group(2))
            to_table = table_name_map.get(raw_target.lower(), raw_target)
            to_col = _strip_ident((m_tbl_fk.group(3) or "id").split(",")[0]) or "id"
            fk_obj = {"table": to_table, "column": to_col}
            col_fk_map[from_col.lower()] = fk_obj
            fks.append({"from_col": from_col, "to_table": to_table, "to_col": to_col})
            continue
        if _TABLE_CONSTRAINT_RE.match(item):
            continue
        parts = item.split()
        if len(parts) < 2:
            continue
        col_name = _strip_ident(parts[0])
        if not col_name:
            continue
        col_type = parts[1].rstrip(",")
        is_pk = bool(re.search(r"\bPRIMARY\s+KEY\b", item, re.I))
        fk_obj = None
        m_inline = _FK_INLINE_RE.search(item)
        if m_inline:
            raw_target = _strip_ident(m_inline.group(1))
            to_table = table_name_map.get(raw_target.lower(), raw_target)
            to_col = _strip_ident((m_inline.group(2) or "id").split(",")[0]) or "id"
            fk_obj = {"table": to_table, "column": to_col}
            fks.append({"from_col": col_name, "to_table": to_table, "to_col": to_col})
        columns.append({"name": col_name, "type": col_type, "pk": is_pk, "fk": fk_obj})

    for col in columns:
        if not col["fk"] and col["name"].lower() in col_fk_map:
            col["fk"] = col_fk_map[col["name"].lower()]
    return columns, fks


def _builtin_docs() -> list[dict]:
    docs = []
    if not BUILTIN_KB_DIR.is_dir():
        return docs
    for fp in sorted(BUILTIN_KB_DIR.glob("*.md")):
        text = fp.read_text(encoding="utf-8", errors="replace")
        title = fp.stem
        for line in text.splitlines():
            if line.startswith("# "):
                title = line[2:].strip()
                break
        docs.append({
            "source": "builtin",
            "path": f"builtin:{fp.name}",
            "name": fp.name,
            "title": title,
            "size": len(text),
        })
    return docs


def _require_readable_repo(repo_path: str) -> Path:
    root = Path(repo_path).expanduser().resolve()
    if not root.is_dir():
        raise ValueError(f"仓库目录不存在: {repo_path}")
    try:
        os.listdir(root)
        # Elevated processes can list a directory even after chmod 000.
        if not root.stat().st_mode & 0o444:
            raise PermissionError
    except OSError as exc:
        raise PermissionError(f"仓库目录无读取权限: {repo_path}") from exc
    return root


def _normalize_blind_spot(item: object) -> dict | None:
    if not isinstance(item, dict):
        return None
    kind = str(item.get("kind") or "unknown").strip() or "unknown"
    reason = str(item.get("reason") or item.get("message") or item.get("detail") or "").strip()
    location = str(item.get("location") or item.get("where") or item.get("file") or "").strip()
    severity = str(item.get("severity") or "warning").strip().lower() or "warning"
    if not reason and not location:
        return None
    return {
        "kind": kind,
        "reason": reason or kind,
        "location": location,
        "severity": severity,
    }


def _merge_blind_spots(*collections: object) -> list[dict]:
    merged: list[dict] = []
    seen: set[tuple[str, str, str]] = set()
    for col in collections:
        if not isinstance(col, (list, tuple)):
            continue
        for raw in col:
            spot = _normalize_blind_spot(raw)
            if not spot:
                continue
            key = (spot["kind"], spot["location"], spot["reason"])
            if key in seen:
                continue
            seen.add(key)
            merged.append(spot)
    return merged


def _coverage_summary(confirmed_count: int, confirmed_label: str, blind_spots: list[dict]) -> dict:
    blind_count = len(blind_spots)
    return {
        "confirmedCount": int(confirmed_count),
        "blindSpotCount": blind_count,
        "summaryText": f"已确认 {int(confirmed_count)} {confirmed_label} | ⚠️ 未穿透盲区 {blind_count} 处",
        "requiresDeveloperAck": blind_count > 0,
    }


def _collect_repo_blind_spots(
    root: Path,
    *,
    include_polyglot: bool = True,
    include_flows_json: bool = True,
    include_statecharts: bool = True,
) -> list[dict]:
    spots: list[dict] = []
    if include_polyglot:
        try:
            from tmh import polyglot_structure
            collector = getattr(polyglot_structure, "collect_polyglot_blind_spots", None)
            if callable(collector):
                res = collector(root)
                if isinstance(res, list):
                    spots.extend(res)
        except Exception:
            pass
    if include_flows_json:
        flows_fp = root / ".tmh" / "flows.json"
        if flows_fp.exists() and _is_safe_repo_file(root, flows_fp, check_sensitive=False):
            try:
                fdata = json.loads(flows_fp.read_text(encoding="utf-8", errors="replace"))
                if isinstance(fdata, dict):
                    spots.extend(fdata.get("blind_spots") or [])
                    spots.extend(fdata.get("blindSpots") or [])
                    for fl in fdata.get("flows") or []:
                        if isinstance(fl, dict):
                            spots.extend(fl.get("blind_spots") or [])
                            spots.extend(fl.get("blindSpots") or [])
            except Exception:
                pass
    if include_statecharts:
        sc_dir = root / ".tmh" / "knowledge" / "statecharts"
        if sc_dir.is_dir() and not sc_dir.is_symlink() and sc_dir.resolve().is_relative_to(root):
            for fp in sorted(sc_dir.glob("*.json")):
                if not _is_safe_repo_file(root, fp):
                    continue
                try:
                    sdata = json.loads(fp.read_text(encoding="utf-8", errors="replace"))
                except Exception:
                    continue
                if isinstance(sdata, dict):
                    spots.extend(sdata.get("blindSpots") or [])
                    spots.extend(sdata.get("blind_spots") or [])
    return _merge_blind_spots(spots)


def _overview(repo_path: str | None) -> dict:
    builtins = _builtin_docs()
    if not repo_path:
        return {
            "built": False,
            "repoPath": "",
            "domains": [],
            "flows": [],
            "tables": [],
            "erEdges": [],
            "crudMatrix": [],
            "pages": [],
            "builtinDocs": builtins,
            "blindSpots": [],
            "coverageSummary": _coverage_summary(0, "项图谱实证", []),
        }

    root = _require_readable_repo(repo_path)

    from tmh import kb
    from tmh.graph import Graph, graph_path

    pages = []
    kb_dir = root / ".tmh" / "knowledge"
    if kb_dir.is_dir():
        for fp in sorted(kb_dir.rglob("*.md")):
            rel = fp.relative_to(root).as_posix()
            pages.append({
                "source": "project",
                "path": rel,
                "name": fp.name,
                "size": fp.stat().st_size,
            })

    gp = graph_path(root)
    if not gp.exists():
        unbuilt_spots = _merge_blind_spots([
            {
                "kind": "graph_not_built",
                "reason": "尚未执行 tmh scan 构建代码图谱，当前静态覆盖率为 0",
                "location": root.name,
                "severity": "warning",
            }
        ])
        return {
            "built": False,
            "repoPath": str(root),
            "pageCount": len(pages),
            "domains": [],
            "flows": [],
            "tables": [],
            "erEdges": [],
            "crudMatrix": [],
            "pages": pages[:300],
            "builtinDocs": builtins,
            "blindSpots": unbuilt_spots,
            "coverageSummary": _coverage_summary(0, "项图谱实证", unbuilt_spots),
        }

    g = Graph(root)
    flows_raw = g.nodes("flow")
    tables_raw = g.nodes("tbl")
    dom_nodes = g.nodes("dom")
    reg = kb.load_registry(root)
    path_to_meta = {}
    page_stats = {"total": 0, "confirmed": 0, "pending": 0, "stale": 0}
    if isinstance(reg, dict):
        for pid, meta in reg.items():
            if not isinstance(meta, dict):
                continue
            try:
                rel_p = kb.page_path(root, pid).relative_to(root).as_posix()
            except Exception:
                rel_p = ""
            st = str(meta.get("status") or "待确认")
            page_stats["total"] += 1
            if meta.get("stale") or st in ("过期", "已过期", "stale"):
                page_stats["stale"] += 1
            elif st == "已确认":
                page_stats["confirmed"] += 1
            else:
                page_stats["pending"] += 1
            if rel_p:
                path_to_meta[rel_p] = {
                    "pageId": pid,
                    "title": str(meta.get("title") or pid),
                    "scope": str(meta.get("scope") or ""),
                    "status": st,
                    "summary": str(meta.get("summary") or "")[:180],
                    "updated": str(meta.get("updated") or ""),
                }

    special_labels = [
        ("index.md", "项目知识总览"),
        ("glossary.md", "业务术语表"),
        ("decisions.md", "架构决策记录 (ADR)"),
        ("pitfalls.md", "历史踩坑与避坑"),
        ("open-questions.md", "待澄清问题池"),
    ]
    special_docs = []
    kb_dir = root / ".tmh" / "knowledge"
    if kb_dir.is_dir():
        for fname, label in special_labels:
            fp = kb_dir / fname
            if fp.is_file():
                special_docs.append({
                    "name": fname,
                    "title": label,
                    "path": fp.relative_to(root).as_posix(),
                    "size": fp.stat().st_size,
                })

    for pg in pages:
        m = path_to_meta.get(pg["path"])
        if m:
            pg.update(m)
        else:
            p = pg["path"]
            pg["pageId"] = ""
            pg["title"] = pg["name"].replace(".md", "")
            pg["scope"] = "业务域" if "/domains/" in p else "业务流程" if "/flows/" in p else "数据实体" if "/entities/" in p else "总览与规范"
            pg["status"] = "待确认"
            pg["summary"] = ""
            pg["updated"] = ""

    open_q_count = 0
    try:
        from tmh import kbqa
        qs = kbqa.questions(root)
        open_q_count = sum(1 for q in qs if bool(q.get("open", False)))
    except Exception:
        open_q_count = 0

    dom_title = {}
    for n in dom_nodes:
        dom_title[n["name"]] = n["label"] or n["name"]
        if n["id"].startswith("dom:"):
            dom_title[n["id"][4:]] = n["label"] or n["name"]

    dom_counts: dict[str, int] = {}
    flows = []
    crud_matrix = []
    for f in flows_raw:
        d = f.get("domain") or "（未划分）"
        dom_counts[d] = dom_counts.get(d, 0) + 1
        dd = f.get("data") or {}
        crud = dd.get("crud") or {}
        flows.append({
            "id": f["id"],
            "name": f.get("name") or f["id"],
            "label": f.get("label") or f.get("name") or f["id"],
            "kind": dd.get("entry_kind") or dd.get("kind") or "",
            "trigger": dd.get("trigger") or "",
            "handler": dd.get("handler") or "",
            "file": f.get("file") or "",
            "line": f.get("line") or 0,
            "domain": d,
            "domainTitle": dom_title.get(d, d),
            "crud": crud,
            "pageStatus": (reg.get(f["id"]) or {}).get("status", ""),
        })
        if crud:
            crud_matrix.append({
                "flowId": f["id"],
                "flowName": f.get("name") or f["id"],
                "domain": d,
                "tables": crud,
            })

    table_name_map = {(t.get("name") or "").lower(): (t.get("name") or "") for t in tables_raw}
    # Batch count inbound 'uses' edges in a single SQL query instead of N+1 per table.
    table_user_counts: dict[str, int] = {}
    try:
        for dst_id, cnt in g.db.execute("SELECT dst, COUNT(*) FROM edges WHERE kind = 'uses' GROUP BY dst").fetchall():
            table_user_counts[str(dst_id)] = int(cnt)
    except Exception:
        table_user_counts = {}
    tables = []
    er_edges = []
    for t in tables_raw:
        dd = t.get("data") or {}
        ddl = dd.get("ddl") or ""
        cols, fks = _parse_table_ddl(ddl, table_name_map)
        tname = t.get("name") or t["id"]
        tables.append({
            "id": t["id"],
            "name": tname,
            "entity": dd.get("entity") or "",
            "file": t.get("file") or "",
            "line": t.get("line") or 0,
            "columns": cols,
            "users": table_user_counts.get(t["id"], 0) if table_user_counts else len(g.inn(t["id"], "uses")),
        })
        for fk in fks:
            er_edges.append({
                "fromTable": tname,
                "fromColumn": fk["from_col"],
                "toTable": fk["to_table"],
                "toColumn": fk["to_col"],
            })

    domains = [
        {"key": k, "title": dom_title.get(k, k), "flowCount": v}
        for k, v in sorted(dom_counts.items(), key=lambda x: -x[1])
    ]

    kb_mode = "code_graph"
    if not flows and not tables:
        if pages:
            reg_items = list(reg.values()) if isinstance(reg, dict) else []
            if any(str(v.get("scope") or "").startswith("保底文档") for v in reg_items):
                kb_mode = "doc_fallback"
            else:
                kb_mode = "partial_fallback"
            if not domains:
                for pid, info in sorted(reg.items())[:24]:
                    if not isinstance(info, dict):
                        continue
                    files_cnt = len(info.get("files") or [])
                    domains.append({
                        "key": pid,
                        "title": info.get("title") or pid,
                        "flowCount": max(1, files_cnt),
                        "fallback": True,
                    })
        else:
            kb_mode = "empty"

    source_files = []
    source_files_truncated = False
    readme_excerpt = ""
    skip_dirs = {"__MACOSX", ".git", ".tmh", "node_modules", "__pycache__", "dist", "build", "target", ".venv", "venv"}
    try:
        for dirpath, dirnames, filenames in os.walk(root):
            dirnames[:] = [d for d in sorted(dirnames) if d not in skip_dirs and not d.startswith(".")]
            for fn in sorted(filenames):
                if fn.startswith("."):
                    continue
                if len(source_files) >= 200:
                    source_files_truncated = True
                    break
                fp = Path(dirpath) / fn
                rel = fp.relative_to(root).as_posix()
                source_files.append(rel)
                if not readme_excerpt and fn.lower() in ("readme.md", "readme.txt", "readme"):
                    try:
                        if _is_safe_repo_file(root, fp):
                            readme_excerpt = fp.read_text(encoding="utf-8", errors="replace")[:1500]
                    except Exception:
                        pass
            if source_files_truncated:
                break
    except Exception:
        pass

    ov_blind_spots: list[dict] = []
    try:
        meta_spots = g.meta().get("blind_spots") or []
        if isinstance(meta_spots, list):
            ov_blind_spots.extend(meta_spots)
    except Exception:
        pass
    try:
        g.db.close()
    except Exception:
        pass
    for f in flows_raw:
        dd = f.get("data") or {}
        ov_blind_spots.extend(dd.get("blind_spots") or [])
        ov_blind_spots.extend(dd.get("blindSpots") or [])
    if source_files_truncated:
        ov_blind_spots.append({
            "kind": "overview_files_truncated",
            "reason": "总览源码文件枚举达到 200 文件上限，其余文件未列出",
            "location": root.name,
            "severity": "info",
        })
    if len(flows) > 300:
        ov_blind_spots.append({
            "kind": "overview_flows_truncated",
            "reason": f"总览流程列表超过 300 条上限（共 {len(flows)} 条），已截断展示",
            "location": root.name,
            "severity": "warning",
        })
    if len(tables) > 200:
        ov_blind_spots.append({
            "kind": "overview_tables_truncated",
            "reason": f"总览数据表列表超过 200 张上限（共 {len(tables)} 张），已截断展示",
            "location": root.name,
            "severity": "warning",
        })
    merged_spots = _merge_blind_spots(ov_blind_spots, _collect_repo_blind_spots(root))
    confirmed_count = len(flows) + len(tables)

    return {
        "built": True,
        "kbMode": kb_mode,
        "repoPath": str(root),
        "builtAt": time.strftime("%Y-%m-%d %H:%M", time.localtime(gp.stat().st_mtime)),
        "flowCount": len(flows),
        "tableCount": len(tables),
        "pageCount": len(pages),
        "sourceFileCount": len(source_files),
        "sourceFiles": source_files[:80],
        "readmeExcerpt": readme_excerpt,
        "pageStats": page_stats,
        "specialDocs": special_docs,
        "openQuestionCount": open_q_count,
        "flowsWithTables": len(crud_matrix),
        "coverage": kb.coverage(reg),
        "domains": domains,
        "flows": flows[:300],
        "tables": tables[:200],
        "erEdges": er_edges[:300],
        "crudMatrix": crud_matrix[:200],
        "pages": pages[:500],
        "builtinDocs": builtins,
        "blindSpots": merged_spots,
        "coverageSummary": _coverage_summary(confirmed_count, "项图谱实证", merged_spots),
    }


def _is_safe_repo_file(root: Path, fp: Path, *, check_sensitive: bool = True) -> bool:
    try:
        if fp.is_symlink():
            return False
        root_res = root.resolve()
        fp_res = fp.resolve()
        if not fp_res.is_relative_to(root_res):
            return False
        st = fp_res.stat()
        if not stat.S_ISREG(st.st_mode):
            return False
        if check_sensitive:
            rel_p = fp_res.relative_to(root_res).as_posix()
            if _is_sensitive_rel_path(rel_p) or _is_sensitive_rel_path(fp_res.name):
                return False
        return True
    except OSError:
        return False


def _read_build_head(root: Path) -> str:
    p = root / ".tmh" / "cache" / "build_head.txt"
    try:
        if _is_safe_repo_file(root, p, check_sensitive=False):
            return p.read_text(encoding="utf-8").strip()
    except Exception:
        pass
    return ""


def _write_build_head(root: Path, head: str) -> None:
    if not head:
        return
    try:
        import tempfile
        root_res = root.resolve()
        tmh_root = root / ".tmh"
        cache_dir = tmh_root / "cache"
        p = cache_dir / "build_head.txt"
        if tmh_root.is_symlink() or cache_dir.is_symlink() or p.is_symlink():
            return
        cache_dir.mkdir(parents=True, exist_ok=True)
        cache_res = cache_dir.resolve()
        if not cache_res.is_relative_to(root_res):
            return
        if p.exists() and not p.resolve().is_relative_to(cache_res):
            return
        fd, tmp_name = tempfile.mkstemp(prefix=".build_head.", suffix=".tmp", dir=cache_res)
        tmp_path = Path(tmp_name)
        try:
            with os.fdopen(fd, "w", encoding="utf-8", newline="") as fh:
                fh.write(head.strip() + "\n")
                fh.flush()
            if p.is_symlink():
                return
            os.replace(tmp_path, p)
        finally:
            tmp_path.unlink(missing_ok=True)
    except Exception:
        pass


def _scan(repo_path: str) -> dict:
    root = _require_readable_repo(repo_path)
    from tmh import kb
    from tmh.graph import build
    from tmh.polyglot_structure import build_polyglot_structure

    config_path = root / ".tmh" / "config.json"
    if config_path.exists() or config_path.is_symlink():
        if not _is_safe_repo_file(root, config_path, check_sensitive=False):
            raise ValueError("Invalid .tmh/config.json: must be a regular file inside repository")
        try:
            config = json.loads(config_path.read_text(encoding="utf-8"))
        except ValueError as exc:
            raise ValueError(f"Invalid .tmh/config.json: {exc}") from exc
        if not isinstance(config, dict):
            raise ValueError(".tmh/config.json must be a JSON object")
    stats = build(root, use_cache=True)
    stage_errors: dict[str, str] = {}
    try:
        poly = build_polyglot_structure(root)
        if poly.get("applied") or poly.get("statecharts") or poly.get("corePages"):
            stats["polyglot"] = poly
    except Exception as exc:
        stage_errors["polyglot"] = str(exc)
    kb_ok = False
    try:
        kb_stats = kb.build(root)
        stats["kbBuild"] = kb_stats
        kb_ok = True
    except Exception as exc:
        stage_errors["kbBuild"] = str(exc)
    try:
        reg_after = _bootstrap_generic_kb_pages(root, kb.load_registry(root))
        if reg_after:
            stats["fallbackPages"] = len(reg_after)
    except Exception:
        pass
    if stage_errors:
        stats["stageErrors"] = stage_errors
    if kb_ok:
        _write_build_head(root, _kb_git_head(root))
    ov = _overview(str(root))
    poly_res = stats.get("polyglot") if isinstance(stats.get("polyglot"), dict) else {}
    poly_spots = (poly_res.get("blindSpots") or []) + (poly_res.get("blind_spots") or [])
    if poly_spots:
        merged = _merge_blind_spots(ov.get("blindSpots") or [], poly_spots)
        ov["blindSpots"] = merged
        ov["coverageSummary"] = _coverage_summary(
            int(ov.get("flowCount") or 0) + int(ov.get("tableCount") or 0),
            "项图谱实证",
            merged,
        )
    ov["scanStats"] = stats
    return ov


def _search(repo_path: str | None, query: str, limit: int) -> dict:
    q = (query or "").strip()
    root = _require_readable_repo(repo_path) if repo_path else None
    if limit < 0:
        raise ValueError("limit must be >= 0")
    if not q or limit == 0:
        return {
            "query": q,
            "hits": [],
            "blindSpots": [],
            "coverageSummary": _coverage_summary(0, "条检索命中", []),
        }

    hits = []
    blind_spots: list[dict] = []
    q_lower = q.lower()
    terms = [t for t in re.split(r"\s+", q_lower) if t]
    expanded_terms = _extract_query_terms(q) or terms
    # 1. Search project graph + KB via tmh.context.search
    if root is not None:
        seen_ids: set[str] = set()
        from tmh.graph import Graph, graph_path
        if graph_path(root).exists():
            from tmh.context import search as ctx_search
            g = Graph(root)
            try:
                queries_to_run = [q]
                if expanded_terms and any("\u4e00" <= ch <= "\u9fff" for ch in q):
                    queries_to_run.append(" ".join(expanded_terms))
                for qq in queries_to_run:
                    for score, item in ctx_search(root, qq, limit=limit):
                        nid = item.get("id", "")
                        if nid and nid in seen_ids:
                            continue
                        if nid:
                            seen_ids.add(nid)
                        node = g.node(nid) if nid else None
                        file_path = (node or {}).get("file") or item.get("file") or ""
                        line = (node or {}).get("line") or item.get("line") or 0
                        hits.append({
                            "source": "graph",
                            "kind": item.get("type") or nid.split(":")[0],
                            "id": nid,
                            "title": (node or {}).get("label") or (node or {}).get("name") or nid,
                            "path": file_path,
                            "line": line,
                            "snippet": (item.get("summary") or item.get("text") or "")[:280],
                            "score": round(float(score), 2),
                        })
            finally:
                try:
                    g.db.close()
                except Exception:
                    pass

        # Fallback source/doc scan when Chinese/expanded queries yield few graph hits
        if len(hits) < limit and expanded_terms:
            skip_dirs = {"__MACOSX", ".git", ".tmh", "node_modules", "vendor", "dist", "build", "__pycache__", ".venv", "venv", "target"}
            text_exts = {
                ".go", ".py", ".js", ".jsx", ".ts", ".tsx", ".java", ".cs", ".rs",
                ".php", ".rb", ".kt", ".c", ".cpp", ".h", ".hpp", ".swift", ".dart", ".lua",
                ".md", ".markdown", ".txt", ".rst", ".adoc",
                ".yaml", ".yml", ".json", ".toml", ".ini", ".conf", ".cfg", ".csv", ".xml",
                ".html", ".css", ".vue", ".svelte", ".proto", ".graphql", ".sql", ".sh", ".ps1",
            }
            term_patterns = [
                (
                    tok,
                    re.compile(r"(?<![a-z0-9_])" + re.escape(tok) + r"(?![a-z0-9_])")
                    if tok.isascii()
                    else None,
                )
                for tok in expanded_terms
            ]

            def _term_matches(tok: str, pat, text_low: str) -> bool:
                return bool(pat.search(text_low)) if pat is not None else (tok in text_low)

            scan_deadline = time.monotonic() + 2.0
            scanned = 0
            truncated_by_files = False
            truncated_by_timeout = False
            skipped_oversized = 0
            for dirpath, dirnames, filenames in os.walk(root):
                if time.monotonic() > scan_deadline:
                    truncated_by_timeout = True
                    break
                cur_dir = Path(dirpath)
                rel_dir = "." if cur_dir == root else cur_dir.relative_to(root).as_posix()
                dirnames[:] = [
                    d for d in sorted(dirnames)
                    if d not in skip_dirs
                    and (not d.startswith(".") or (rel_dir == "." and d == ".github"))
                    and not (cur_dir / d).is_symlink()
                ]
                for fn in sorted(filenames):
                    if time.monotonic() > scan_deadline:
                        truncated_by_timeout = True
                        break
                    fp = cur_dir / fn
                    if fp.suffix.lower() not in text_exts:
                        continue
                    rel_p = fp.relative_to(root).as_posix()
                    if _is_sensitive_rel_path(rel_p):
                        continue
                    if scanned >= 250:
                        truncated_by_files = True
                        break
                    try:
                        resolved = _safe_project_path(root, rel_p)
                        info = resolved.stat()
                        if not stat.S_ISREG(info.st_mode):
                            continue
                        if info.st_size > 200_000:
                            skipped_oversized += 1
                            continue
                        scanned += 1
                        raw_text = resolved.read_text(encoding="utf-8", errors="replace")
                    except (OSError, ValueError, RuntimeError):
                        continue
                    low = (rel_p + "\n" + raw_text).lower()
                    matched_toks = [tok for tok, pat in term_patterns if _term_matches(tok, pat, low)]
                    if not matched_toks:
                        continue
                    if any(h.get("path") == rel_p for h in hits):
                        continue
                    matched_pats = [(tok, pat) for tok, pat in term_patterns if tok in matched_toks]
                    lines_split = raw_text.splitlines()
                    best_ln = 1
                    best_snippet = ""
                    for idx_ln, ln_txt in enumerate(lines_split, 1):
                        ln_low = ln_txt.lower()
                        if any(_term_matches(tok, pat, ln_low) for tok, pat in matched_pats):
                            best_ln = idx_ln
                            best_snippet = ln_txt.strip()[:240]
                            break
                    hits.append({
                        "source": "project-code",
                        "kind": "code",
                        "id": f"code:{rel_p}:{best_ln}",
                        "title": fp.name,
                        "path": rel_p,
                        "line": best_ln,
                        "snippet": best_snippet or rel_p,
                        "score": round(min(7.5, 5.0 + 0.8 * len(matched_toks)), 2),
                    })
                if truncated_by_files or truncated_by_timeout:
                    break

            if truncated_by_files:
                blind_spots.append({
                    "kind": "search_file_limit_truncated",
                    "reason": "源码全文回退搜索达到 250 文件上限，剩余文件未被扫描",
                    "location": root.name,
                    "severity": "warning",
                })
            if truncated_by_timeout:
                blind_spots.append({
                    "kind": "search_timeout_truncated",
                    "reason": "源码全文回退搜索达到 2.0s 超时上限，结果可能不完整",
                    "location": root.name,
                    "severity": "warning",
                })
            if skipped_oversized > 0:
                blind_spots.append({
                    "kind": "search_oversized_files_skipped",
                    "reason": f"源码全文回退搜索跳过了 {skipped_oversized} 个超过 200KB 的大文件",
                    "location": root.name,
                    "severity": "info",
                })

        kb_dir = root / ".tmh" / "knowledge"
        if kb_dir.is_dir():
            pages_json = kb_dir / ".pages.json"
            if pages_json.is_file():
                try:
                    from tmh import kb as tmh_kb
                    safe_registry = _safe_project_path(root, pages_json.relative_to(root).as_posix())
                    reg = json.loads(safe_registry.read_text(encoding="utf-8", errors="replace"))
                    if isinstance(reg, dict):
                        for key, meta in reg.items():
                            if not isinstance(meta, dict):
                                continue
                            title = str(meta.get("title") or key)
                            summary = str(meta.get("summary") or "")
                            scope = str(meta.get("scope") or "")
                            hay = f"{key} {title} {summary} {scope}".lower()
                            if all(t in hay for t in terms):
                                try:
                                    rel_p = tmh_kb.page_path(root, key).relative_to(root).as_posix()
                                except Exception:
                                    rel_p = f".tmh/knowledge/{key}.md"
                                hits.append({
                                    "source": "project-kb",
                                    "kind": scope or "page",
                                    "id": rel_p,
                                    "title": title,
                                    "path": rel_p,
                                    "line": 1,
                                    "snippet": summary[:240] or title,
                                    "score": 8.5 if q_lower in title.lower() else 8.0,
                                })
                except Exception:
                    pass
            else:
                deadline = time.monotonic() + 2.5
                kb_mds = sorted(kb_dir.rglob("*.md"))
                if len(kb_mds) > 120:
                    blind_spots.append({
                        "kind": "kb_search_file_limit_truncated",
                        "reason": f"知识库全文搜索达到 120 页上限（共 {len(kb_mds)} 页），剩余页面未扫描",
                        "location": ".tmh/knowledge",
                        "severity": "warning",
                    })
                for fp in kb_mds[:120]:
                    if time.monotonic() > deadline:
                        blind_spots.append({
                            "kind": "kb_search_timeout_truncated",
                            "reason": "知识库全文搜索达到 2.5s 超时上限，结果可能不完整",
                            "location": ".tmh/knowledge",
                            "severity": "warning",
                        })
                        break
                    try:
                        safe_page = _safe_project_path(root, fp.relative_to(root).as_posix())
                        if not safe_page.is_file():
                            continue
                        text = safe_page.read_text(encoding="utf-8", errors="replace")
                    except (OSError, ValueError, RuntimeError):
                        continue
                    low = text.lower()
                    if all(t in low for t in terms):
                        idx = low.find(terms[0])
                        start = max(0, idx - 60)
                        snippet = text[start : start + 240].replace("\n", " ").strip()
                        hits.append({
                            "source": "project-kb",
                            "kind": "page",
                            "id": fp.relative_to(root).as_posix(),
                            "title": fp.stem,
                            "path": fp.relative_to(root).as_posix(),
                            "line": 1,
                            "snippet": snippet,
                            "score": 8.0,
                        })

    # 2. Search built-in domain KB (kb/*.md)
    if BUILTIN_KB_DIR.is_dir():
        for fp in sorted(BUILTIN_KB_DIR.glob("*.md")):
            text = fp.read_text(encoding="utf-8", errors="replace")
            low = text.lower()
            matched = sum(1 for t in terms if t in low)
            if matched > 0:
                idx = low.find(next(t for t in terms if t in low))
                start = max(0, idx - 60)
                snippet = text[start : start + 240].replace("\n", " ").strip()
                title = fp.stem
                for line in text.splitlines():
                    if line.startswith("# "):
                        title = line[2:].strip()
                        break
                builtin_weight = 2.0 if root is not None else 5.0
                hits.append({
                    "source": "builtin",
                    "kind": "domain-kb",
                    "id": f"builtin:{fp.name}",
                    "title": title,
                    "path": f"builtin:{fp.name}",
                    "line": 1,
                    "snippet": snippet,
                    "score": round(builtin_weight * matched / max(1, len(terms)), 2),
                })

    hits.sort(key=lambda h: -h["score"])
    returned = hits[:limit]
    merged_spots = _merge_blind_spots(blind_spots)
    return {
        "query": q,
        "hits": returned,
        "blindSpots": merged_spots,
        "coverageSummary": _coverage_summary(len(returned), "条检索命中", merged_spots),
    }


_SENSITIVE_EXACT_NAMES = {
    ".env", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
    "credentials.json", ".credentials.json", "auth.json",
    "secrets.yaml", "secrets.yml", "secrets.json", ".npmrc", ".pypirc",
}
_SENSITIVE_ALLOWED_EXAMPLES = {".env.example", ".env.sample", ".env.template", ".env.dist"}
_SENSITIVE_SUFFIXES = (".pem", ".key", ".p12", ".pfx", ".jks", ".keystore")


def _is_sensitive_rel_path(rel_path: str) -> bool:
    norm = rel_path.replace("\\", "/").strip()
    parts = [p.lower() for p in norm.split("/") if p]
    if not parts:
        return False
    base = parts[-1]
    if base in _SENSITIVE_ALLOWED_EXAMPLES:
        return False
    if base in _SENSITIVE_EXACT_NAMES or base.startswith(".env."):
        return True
    if any(base.endswith(ext) for ext in _SENSITIVE_SUFFIXES):
        return True
    return False


def _is_sensitive_resolved(root: Path, fp: Path) -> bool:
    resolved = fp.resolve()
    return _is_sensitive_rel_path(resolved.name) or (
        resolved.is_relative_to(root) and _is_sensitive_rel_path(resolved.relative_to(root).as_posix())
    )


def _safe_project_path(root: Path, rel_path: str) -> Path:
    fp = (root / rel_path).resolve()
    if not fp.is_relative_to(root):
        raise ValueError("路径必须在仓库内")
    if _is_sensitive_rel_path(rel_path) or _is_sensitive_resolved(root, fp):
        raise ValueError(f"安全策略禁止读取敏感凭据或密钥文件: {rel_path}")
    return fp


def _read(repo_path: str | None, rel_path: str, start: int, end: int) -> dict:
    if start < 0 or end < 0:
        raise ValueError("start and end must be >= 0")
    if not rel_path:
        raise ValueError("path 不能为空")
    if rel_path.startswith("builtin:"):
        name = Path(rel_path.split(":", 1)[1]).name
        fp = (BUILTIN_KB_DIR / name).resolve()
        if not fp.is_relative_to(BUILTIN_KB_DIR.resolve()) or not fp.is_file():
            raise ValueError(f"内置知识文档不存在: {name}")
        source = "builtin"
    else:
        if not repo_path:
            raise ValueError("读取项目文件需要提供 repoPath")
        root = _require_readable_repo(repo_path)
        candidate = Path(rel_path)
        if candidate.is_absolute() or ".." in candidate.parts:
            raise ValueError("路径必须是仓库内相对路径")
        fp = _safe_project_path(root, rel_path)
        if not fp.is_file():
            raise ValueError(f"文件不存在: {rel_path}")
        source = "project"

    s = max(1, start)
    stop = max(s, end) if end else None
    byte_limit = None if end else 2 * 1024 * 1024
    content = bytearray()
    total = 0
    last = s
    at_line_start = True
    truncated = False
    with fp.open("r", encoding="utf-8", errors="replace") as fh:
        # Bound the temporary buffer even for a single enormous line.
        for chunk in iter(lambda: fh.readline(64 * 1024), ""):
            if at_line_start:
                total += 1
            if not truncated and total >= s and (stop is None or total <= stop):
                separator = "\n" if at_line_start and total > s else ""
                data = (separator + chunk.removesuffix("\n")).encode("utf-8")
                if byte_limit is not None and len(content) + len(data) > byte_limit:
                    data = data[:byte_limit - len(content)]
                    truncated = True
                if data or not truncated:
                    last = total
                content.extend(data)
            at_line_start = chunk.endswith("\n")
    return {
        "source": source,
        "path": rel_path,
        "start": s,
        "end": last,
        "totalLines": total,
        "content": content.decode("utf-8", errors="ignore"),
        **({"truncated": True} if truncated else {}),
    }


def _verify_evidence(repo_path: str, ref: str) -> dict:
    root = _require_readable_repo(repo_path)
    file_part = str(ref or "").split(":", 1)[0].strip()
    _safe_project_path(root, file_part)
    from tmh.kb_structure import evidence

    meta, snippet = evidence(root, ref)
    _safe_project_path(root, file_part)
    if meta["file"] != file_part:
        _safe_project_path(root, meta["file"])
    return {
        "valid": True,
        "where": meta["where"],
        "file": meta["file"],
        "line": meta["line"],
        "end": meta["end"],
        "snippet": snippet,
    }


def _parse_mermaid_states(mermaid_text: str) -> tuple[list[dict], list[dict]]:
    labels: dict[str, str] = {}
    for m in re.finditer(r'state\s+"([^"]+)"\s+as\s+([\w.-]+)', mermaid_text or ""):
        labels[m.group(2)] = m.group(1).strip()
    nodes_order: list[str] = []
    edges: list[dict] = []
    for line in (mermaid_text or "").splitlines():
        s = line.strip()
        m = re.match(r'^(\[\*\]|[\w.-]+)\s*-->\s*(\[\*\]|[\w.-]+)(?:\s*:\s*(.+))?$', s)
        if not m:
            continue
        src, dst, lbl = m.group(1), m.group(2), (m.group(3) or "").strip()
        for sid in (src, dst):
            if sid != "[*]" and sid not in nodes_order:
                nodes_order.append(sid)
        edges.append({"from": src, "to": dst, "label": lbl})
    nodes = [{"id": sid, "label": labels.get(sid, sid)} for sid in nodes_order]
    return nodes, edges


def _statecharts(repo_path: str | None) -> dict:
    if not repo_path:
        return {
            "repoPath": "",
            "charts": [],
            "blindSpots": [],
            "coverageSummary": _coverage_summary(0, "条已证实状态转移", []),
        }
    root = _require_readable_repo(repo_path)

    charts: list[dict] = []
    blind_spots: list[dict] = []

    from tmh.graph import Graph, graph_path
    gp = graph_path(root)
    dom_title: dict[str, str] = {}
    if gp.exists():
        g_pre = Graph(root)
        try:
            for dn in g_pre.nodes("dom"):
                t_lbl = dn.get("label") or dn.get("name") or ""
                if dn.get("name"):
                    dom_title[dn["name"]] = t_lbl
                if dn["id"].startswith("dom:"):
                    dom_title[dn["id"][4:]] = t_lbl
        finally:
            g_pre.db.close()

    # 1. Native .tmh/knowledge/statecharts/*.json
    sc_dir = root / ".tmh" / "knowledge" / "statecharts"
    if sc_dir.is_dir() and not sc_dir.is_symlink() and sc_dir.resolve().is_relative_to(root):
        for fp in sorted(sc_dir.glob("*.json")):
            if not _is_safe_repo_file(root, fp):
                continue
            try:
                data = json.loads(fp.read_text(encoding="utf-8", errors="replace"))
            except Exception:
                continue
            if not isinstance(data, dict):
                continue
            mermaid = str(data.get("mermaid") or "")
            nodes, edges = _parse_mermaid_states(mermaid)
            raw_transitions = data.get("transitions") if isinstance(data.get("transitions"), list) else []
            if raw_transitions:
                structured_edges: list[dict] = []
                node_ids = [n["id"] for n in nodes]
                for tr in raw_transitions:
                    if not isinstance(tr, dict):
                        continue
                    src = str(tr.get("from") or "").strip()
                    dst = str(tr.get("to") or "").strip()
                    if not src or not dst:
                        continue
                    for sid in (src, dst):
                        if sid != "[*]" and sid not in node_ids:
                            node_ids.append(sid)
                            nodes.append({"id": sid, "label": sid})
                    edge_obj: dict = {
                        "from": src,
                        "to": dst,
                        "label": str(tr.get("label") or "").strip(),
                    }
                    if tr.get("where"):
                        edge_obj["where"] = str(tr["where"])
                    if tr.get("file"):
                        edge_obj["file"] = str(tr["file"])
                    if tr.get("line"):
                        edge_obj["line"] = tr["line"]
                    if tr.get("provenance"):
                        edge_obj["provenance"] = str(tr["provenance"])
                    structured_edges.append(edge_obj)
                if structured_edges:
                    edges = structured_edges

            states_meta = data.get("states") if isinstance(data.get("states"), dict) else {}
            existing_node_ids = {n["id"] for n in nodes}
            for st_id in states_meta.keys():
                if isinstance(st_id, str) and st_id and st_id not in existing_node_ids:
                    nodes.append({"id": st_id, "label": st_id})
                    existing_node_ids.add(st_id)
            for n in nodes:
                meta = states_meta.get(n["id"]) or {}
                if isinstance(meta, dict):
                    n["where"] = str(meta.get("where") or "")
                    n["summary"] = str(meta.get("summary") or "")

            fact_level = str(data.get("fact_level") or "").strip()
            raw_prov = str(data.get("provenance") or "").strip()
            if raw_prov:
                provenance = raw_prov
            elif fact_level in ("synthesized", "heuristic_unverified"):
                provenance = "heuristic_unverified"
            elif (
                str(data.get("status") or "") == "已确认"
                or fact_level in ("static_evidence", "explicit_table", "code_extracted", "inferred_candidate", "verified")
                or bool(edges)
            ):
                provenance = "static_evidence"
            else:
                provenance = "heuristic_unverified"

            if isinstance(data.get("verified"), bool):
                verified = data["verified"]
            else:
                verified = provenance == "static_evidence" and (
                    bool(edges) or str(data.get("status") or "") == "已确认"
                )

            chart_spots = _merge_blind_spots(data.get("blindSpots") or [], data.get("blind_spots") or [])
            blind_spots.extend(chart_spots)
            rel_sc = fp.relative_to(root).as_posix()
            dom_key = str(data.get("domain") or fp.stem)
            raw_title = str(data.get("title") or fp.stem)
            cn_title = dom_title.get(dom_key) or dom_title.get(fp.stem) or ""
            display_title = f"{cn_title} ({raw_title})" if cn_title and cn_title != raw_title else raw_title
            if not verified:
                blind_spots.append({
                    "kind": "unverified_statechart",
                    "reason": f"状态图 '{display_title}' 未包含经代码静态证实的状态转移边 ({provenance})",
                    "location": rel_sc,
                    "severity": "warning",
                })
            charts.append({
                "id": fp.stem,
                "title": display_title,
                "domain": dom_key,
                "sourceKind": "native",
                "sourceLabel": (
                    "代码静态状态机证据 (.tmh/knowledge/statecharts)"
                    if verified
                    else "未证实状态图文件 (.tmh/knowledge/statecharts)"
                ),
                "provenance": provenance,
                "verified": verified,
                "status": str(data.get("status") or ("静态实证" if verified else "待确认")),
                "commit": str(data.get("commit") or ""),
                "mermaid": mermaid,
                "nodes": nodes,
                "edges": edges,
                "transitions": raw_transitions if raw_transitions else edges,
                "terminalStates": data.get("terminalStates") if isinstance(data.get("terminalStates"), list) else [],
                "rules": data.get("rules") if isinstance(data.get("rules"), list) else [],
                "paths": data.get("paths") if isinstance(data.get("paths"), list) else [],
                "blindSpots": chart_spots,
            })

    # 1.5 Scan top-level .tmh/knowledge/*.md for fenced ```mermaid blocks (bounded to avoid slow iCloud/large-tree I/O)
    kb_dir = root / ".tmh" / "knowledge"
    if kb_dir.is_dir() and not kb_dir.is_symlink() and kb_dir.resolve().is_relative_to(root):
        mermaid_re = re.compile(r"```mermaid\s*(.*?)```", re.S | re.I)
        deadline = time.monotonic() + 2.0
        md_files = sorted(kb_dir.glob("*.md"))
        if len(md_files) > 40:
            blind_spots.append({
                "kind": "statechart_doc_scan_truncated",
                "reason": f"知识页 Mermaid 扫描超过 40 个文件上限（共 {len(md_files)} 个），其余未扫描",
                "location": ".tmh/knowledge",
                "severity": "info",
            })
        for fp in md_files[:40]:
            if time.monotonic() > deadline:
                blind_spots.append({
                    "kind": "statechart_doc_scan_timeout",
                    "reason": "知识页 Mermaid 扫描达到 2.0s 超时上限，结果可能不完整",
                    "location": ".tmh/knowledge",
                    "severity": "warning",
                })
                break
            if not _is_safe_repo_file(root, fp):
                continue
            text = fp.read_text(encoding="utf-8", errors="replace")
            if "```mermaid" not in text.lower():
                continue
            for idx, m in enumerate(mermaid_re.finditer(text), 1):
                body = m.group(1).strip()
                nodes, edges = _parse_mermaid_states(body)
                if not nodes:
                    continue
                rel = fp.relative_to(root).as_posix()
                blind_spots.append({
                    "kind": "unverified_statechart",
                    "reason": f"知识页图示 '{fp.stem} #{idx}' 来自 Markdown 文档，未经代码静态转移验证",
                    "location": rel,
                    "severity": "info",
                })
                charts.append({
                    "id": f"md-{fp.stem}-{idx}",
                    "title": f"{fp.stem} · Mermaid 图 #{idx}",
                    "domain": fp.parent.name,
                    "sourceKind": "native",
                    "sourceLabel": f"知识页 Mermaid 文档图示（未经静态代码验证: {rel}）",
                    "provenance": "heuristic_unverified",
                    "verified": False,
                    "status": "文档图示（未静态证实）",
                    "commit": "",
                    "mermaid": body,
                    "nodes": nodes,
                    "edges": edges,
                    "transitions": [],
                    "terminalStates": [],
                    "rules": [],
                    "paths": [],
                    "blindSpots": [],
                })

    # 1.8 Wire graph.db sm:* state machine nodes (extracted from SQL / Java / Go state transitions)
    if gp.exists():
        g_sm = Graph(root)
        try:
            seen_chart_keys = {str(c.get("id") or "").lower() for c in charts} | {
                str(c.get("domain") or "").lower() for c in charts
            }
            flow_by_id = {f["id"]: f for f in g_sm.nodes("flow")}
            for sm in g_sm.nodes("sm"):
                sm_name = str(sm.get("name") or sm["id"].removeprefix("sm:"))
                tbl_part = sm_name.split(".", 1)[0].lower()
                if sm["id"].lower() in seen_chart_keys or tbl_part in seen_chart_keys:
                    continue
                sd = sm.get("data") or {}
                raw_tr = sd.get("transitions") if isinstance(sd.get("transitions"), list) else []
                edges = []
                node_ids: list[str] = []
                nodes = []
                mermaid_lines = ["stateDiagram-v2"]
                for tr in raw_tr:
                    if not isinstance(tr, dict):
                        continue
                    src = str(tr.get("from") or "").strip()
                    dst = str(tr.get("to") or "").strip()
                    if not src or not dst:
                        continue
                    for sid in (src, dst):
                        if sid != "[*]" and sid not in node_ids:
                            node_ids.append(sid)
                            nodes.append({"id": sid, "label": sid})
                    fl_id = str(tr.get("flow") or "")
                    fnode = flow_by_id.get("flow:" + fl_id) or flow_by_id.get(fl_id)
                    edge_obj = {"from": src, "to": dst, "label": fl_id}
                    if fnode and fnode.get("file"):
                        edge_obj["file"] = fnode["file"]
                        edge_obj["line"] = fnode.get("line") or 0
                        edge_obj["where"] = f"{fnode['file']}:{fnode.get('line') or 1}"
                    edges.append(edge_obj)
                    mermaid_lines.append(f"  {src} --> {dst}" + (f" : {fl_id}" if fl_id else ""))
                for st_id in sd.get("states") or []:
                    if isinstance(st_id, str) and st_id and st_id not in node_ids:
                        node_ids.append(st_id)
                        nodes.append({"id": st_id, "label": st_id})
                verified = bool(edges)
                charts.append({
                    "id": sm["id"],
                    "title": f"{sm_name} 状态机 (graph.db)",
                    "domain": sm.get("domain") or tbl_part,
                    "sourceKind": "graph",
                    "sourceLabel": "图谱静态 SQL/代码状态机 (graph.db sm:*)",
                    "provenance": "static_evidence" if verified else "heuristic_unverified",
                    "verified": verified,
                    "status": "静态实证" if verified else "待确认",
                    "commit": "",
                    "mermaid": "\n".join(mermaid_lines) + "\n" if edges else "",
                    "nodes": nodes,
                    "edges": edges,
                    "transitions": edges,
                    "terminalStates": [],
                    "rules": [],
                    "paths": [],
                    "blindSpots": [],
                })
        finally:
            g_sm.db.close()

    # 2. Structural entry grouping by domain (honest heuristic view: NO fabricated transition edges)
    if gp.exists():
        g = Graph(root)
        try:
            flows_raw = g.nodes("flow")
            dom_title = {}
            for dn in g.nodes("dom"):
                dom_title[dn["name"]] = dn["label"] or dn["name"]
                if dn["id"].startswith("dom:"):
                    dom_title[dn["id"][4:]] = dn["label"] or dn["name"]
        finally:
            g.db.close()
        by_dom: dict[str, list[dict]] = {}
        for f in flows_raw:
            d = f.get("domain") or "（未划分）"
            by_dom.setdefault(d, []).append(f)

        sorted_doms = sorted(by_dom.items(), key=lambda kv: -len(kv[1]))
        if len(sorted_doms) > 12:
            blind_spots.append({
                "kind": "statechart_domains_truncated",
                "reason": f"业务域入口分组视图仅展示前 12 个域（共 {len(sorted_doms)} 个域）",
                "location": root.name,
                "severity": "info",
            })
        top_doms = sorted_doms[:12]
        for dkey, dflows in top_doms:
            stages = [
                ("entry", "入口接入 / 查询", []),
                ("create", "创建 / 发起", []),
                ("process", "业务处理 / 变更", []),
                ("settle", "审批 / 校验 / 终态", []),
            ]
            for f in dflows:
                nm = ((f.get("name") or "") + " " + ((f.get("data") or {}).get("trigger") or "")).lower()
                if any(k in nm for k in ("add", "create", "new", "save", "insert", "init", "新增", "创建", "保存")):
                    stages[1][2].append(f)
                elif any(k in nm for k in ("approve", "audit", "confirm", "finish", "close", "delete", "del", "cancel", "审批", "确认", "审核", "删除", "关闭")):
                    stages[3][2].append(f)
                elif any(k in nm for k in ("update", "edit", "modify", "sync", "pay", "transfer", "submit", "修改", "更新", "同步", "提交", "支付")):
                    stages[2][2].append(f)
                else:
                    stages[0][2].append(f)

            nodes = []
            rules = []
            for sid, slabel, items in stages:
                if not items:
                    continue
                rep = items[0]
                where = f"{rep.get('file')}:{rep.get('line')}" if rep.get("file") and rep.get("line") else ""
                nodes.append({
                    "id": sid,
                    "label": f"{slabel} ({len(items)})",
                    "where": where,
                    "summary": "、".join((x.get("name") or x["id"]) for x in items[:5]),
                    "flowCount": len(items),
                })
                for x in items[:2]:
                    if x.get("file") and x.get("line"):
                        crud = (x.get("data") or {}).get("crud") or {}
                        crud_txt = ("，涉及表 " + ", ".join(list(crud.keys())[:3])) if crud else ""
                        rules.append({
                            "text": f"{slabel}：{x.get('name') or x['id']}{crud_txt}",
                            "where": f"{x['file']}:{x['line']}",
                            "holds": False,
                        })
            if nodes:
                reason = (
                    f"域 '{dom_title.get(dkey, dkey)}' 视图仅按方法/入口命名启发式分组，未证实真实状态转移边"
                )
                spot = {
                    "kind": "unverified_statechart",
                    "reason": reason,
                    "location": f"domain:{dkey}",
                    "severity": "warning",
                }
                blind_spots.append(spot)
                charts.append({
                    "id": f"graph-dom-{dkey}",
                    "title": f"{dom_title.get(dkey, dkey)} · 入口分组视图（非已证实状态机）",
                    "domain": dkey,
                    "sourceKind": "heuristic_unverified",
                    "sourceLabel": "启发式入口分组（未经状态转移验证，不生成伪造状态边）",
                    "provenance": "heuristic_unverified",
                    "verified": False,
                    "status": "未证实启发式分组",
                    "commit": "",
                    "mermaid": "",
                    "nodes": nodes,
                    "edges": [],
                    "transitions": [],
                    "terminalStates": [],
                    "rules": rules[:10],
                    "paths": [],
                    "blindSpots": [spot],
                })

    merged_spots = _merge_blind_spots(blind_spots)
    verified_charts = [c for c in charts if c.get("verified") is True]
    confirmed_edges = sum(len(c.get("edges") or []) for c in verified_charts)
    confirmed_count = confirmed_edges if confirmed_edges > 0 else len(verified_charts)
    return {
        "repoPath": str(root),
        "charts": charts,
        "blindSpots": merged_spots,
        "coverageSummary": _coverage_summary(confirmed_count, "条已证实状态转移", merged_spots),
    }


_ZH_STOP_PHRASES = (
    "请问", "帮我", "看一下", "查看", "怎么", "如何", "为什么", "什么", "哪里", "在哪",
    "一下", "这个", "那个", "哪些", "有没有", "是否", "可以", "应该", "需要", "逻辑",
)

_ZH_EN_SYNONYMS: dict[str, list[str]] = {
    "发票": ["invoice", "invoices", "receipt", "ocr", "ofd", "pdf"],
    "报销": ["claim", "claims", "reimburse", "expense", "me"],
    "提交": ["submit", "post", "create", "claim", "claims", "upload"],
    "薪酬": ["payroll", "salary", "pay"],
    "工资": ["payroll", "salary", "pay"],
    "发薪": ["payroll", "salary"],
    "核算": ["payroll", "calc", "calculate", "month"],
    "审批": ["approve", "approval", "review", "audit"],
    "审核": ["approve", "review", "audit", "verify"],
    "核验": ["verify", "validate", "check", "invoice"],
    "校验": ["verify", "validate", "check"],
    "员工": ["employee", "employees", "staff", "user"],
    "登录": ["login", "auth", "oauth", "session"],
    "飞书": ["feishu", "lark"],
    "导出": ["export", "xlsx", "excel"],
    "上传": ["upload", "multipart", "file", "files"],
    "替票": ["substitute", "ticket", "invoice"],
    "外派": ["dispatch", "site", "allowance"],
    "项目": ["project", "projects"],
    "成本": ["cost", "token", "effort"],
    "精力": ["effort", "allocation"],
    "考勤": ["attendance", "leave", "late"],
    "请假": ["leave", "attendance"],
    "考试": ["exam", "score"],
    "提成": ["commission", "bonus"],
    "奖金": ["bonus", "commission"],
    "通知": ["notify", "notification", "message"],
    "管理员": ["admin", "manager"],
    "后台": ["admin", "dashboard"],
    "权限": ["role", "auth", "rbac", "admin", "permission", "acl"],
    "鉴权": ["auth", "login", "token", "jwt", "rbac", "permission"],
    "退款": ["refund", "chargeback", "rebate"],
    "国密": ["sm4", "sm3", "sm2", "crypto", "cipher"],
    "密钥": ["secret", "key", "token", "credential"],
    "加密": ["encrypt", "decrypt", "crypto", "sm4", "aes"],
    "租户": ["tenant", "workspace"],
    "订单": ["order", "orders"],
    "支付": ["pay", "payment", "refund", "order"],
    "删除": ["delete", "remove"],
    "修改": ["update", "edit", "put", "patch"],
    "查询": ["get", "list", "query", "search"],
    "配置": ["config", "setting", "env"],
}


def _extract_query_terms(query: str) -> list[str]:
    raw = (query or "").strip()
    if not raw:
        return []
    terms: list[str] = []
    seen: set[str] = set()

    def add(tok: str) -> None:
        t = tok.strip().lower()
        if len(t) >= 2 and t not in seen:
            seen.add(t)
            terms.append(t)

    # 1. ASCII tokens / paths / identifiers
    for m in re.findall(r"[A-Za-z0-9_./-]{2,}", raw):
        add(m)
        for part in re.split(r"[_./-]+", m):
            if len(part) >= 2:
                add(part)

    # 2. Chinese segments after stripping common question fillers
    cleaned = raw
    for sp in _ZH_STOP_PHRASES:
        cleaned = cleaned.replace(sp, " ")
    for seg in re.findall(r"[\u4e00-\u9fff]+", cleaned):
        seg = seg.strip("的了呢吗吧呀啊")
        if len(seg) >= 2:
            add(seg)
            # Extract 2-char keywords for compound Chinese queries (e.g. "提交发票" -> "提交", "发票")
            if len(seg) > 2:
                for i in range(len(seg) - 1):
                    bg = seg[i : i + 2]
                    if bg not in _ZH_STOP_PHRASES:
                        add(bg)

    # 3. Expand matched Chinese domain terms to English code equivalents
    for zh, en_list in _ZH_EN_SYNONYMS.items():
        if zh in raw:
            add(zh)
            for en in en_list:
                add(en)

    return terms[:32]


_IMPACT_GENERIC_TOKENS = frozenset({
    "src", "app", "api", "lib", "libs", "pkg", "pkgs", "cmd", "internal", "packages", "package",
    "service", "services", "controller", "controllers", "handler", "handlers", "model", "models",
    "entity", "entities", "dao", "daos", "mapper", "mappers", "repo", "repos", "repository",
    "route", "routes", "router", "routers", "util", "utils", "helper", "helpers", "common", "core",
    "base", "config", "configs", "index", "main", "init", "test", "tests", "spec", "specs",
    "py", "js", "ts", "jsx", "tsx", "mjs", "cjs", "go", "java", "cs", "rb", "rs", "php", "sql",
    "kt", "kts", "vue", "html", "xml", "json", "yml", "yaml", "md", "txt",
})


def _impact(repo_path: str, target: str, depth: int = 3) -> dict:
    root = _require_readable_repo(repo_path)
    if depth < 1:
        raise ValueError("depth must be >= 1")
    t = (target or "").strip()
    if not t:
        raise ValueError("请输入要分析变更影响的文件路径、符号、表名或接口关键词")
    from tmh import query as tmh_query
    from tmh.graph import Graph, graph_path

    is_path_target = ("/" in t or "\\" in t or bool(re.search(r"\.[A-Za-z0-9]{1,6}$", t))) and not t.startswith("/")
    raw_terms = _extract_query_terms(t)
    specific_terms = [
        tok for tok in raw_terms
        if tok not in _IMPACT_GENERIC_TOKENS and len(tok) >= (2 if any("\u4e00" <= ch <= "\u9fff" for ch in tok) else 3)
    ]
    if is_path_target:
        # For a file path target, avoid matching generic directory/extension tokens across the whole repo;
        # rely on caller_files / defined_in / table_users plus specific non-generic stem if meaningful.
        stem = Path(t.replace("\\", "/")).stem.lower()
        specific_terms = [stem] if (len(stem) >= 4 and stem not in _IMPACT_GENERIC_TOKENS) else []

    raw_impact = {}
    try:
        raw_impact = tmh_query.impact(root, t, depth=min(depth, 5), limit=80) or {}
    except Exception:
        raw_impact = {}

    # Collect caller file paths from raw_impact so we can link them back to graph flows/domains/tables
    caller_files: set[str] = set()
    for c_item in list(raw_impact.get("callers") or []) + list(raw_impact.get("referenced_by") or []):
        cf = str(c_item.get("file") or "").strip().lower()
        if cf:
            caller_files.add(cf)
    for df in list(raw_impact.get("defined_in") or []) + list(raw_impact.get("table_users") or []):
        if isinstance(df, str) and df.strip():
            caller_files.add(df.strip().lower())

    affected_flows = []
    affected_domains: dict[str, int] = {}
    affected_tables_map: dict[str, dict] = {}
    impact_blind_spots: list[dict] = []
    if isinstance(raw_impact, dict):
        impact_blind_spots.extend(raw_impact.get("blind_spots") or [])
        impact_blind_spots.extend(raw_impact.get("blindSpots") or [])

    gp = graph_path(root)
    if gp.exists():
        g = Graph(root)
        try:
            tl = t.replace("\\", "/").lower()
            tbl_index = {str(tb.get("name") or "").lower(): tb for tb in g.nodes("tbl")}
            for f in g.nodes("flow"):
                dd = f.get("data") or {}
                crud = dd.get("crud") or {}
                ffile = str(f.get("file") or "").lower()
                hay = " ".join([
                    str(f.get("name") or ""),
                    ffile,
                    str(f.get("domain") or ""),
                    str(dd.get("trigger") or ""),
                    str(dd.get("handler") or ""),
                    " ".join(crud.keys()),
                ]).lower()
                if is_path_target:
                    matched = (
                        ffile == tl
                        or ffile.endswith("/" + tl)
                        or (ffile in caller_files)
                        or any(re.search(r"(?<![a-z0-9_])" + re.escape(tok) + r"(?![a-z0-9_])", hay) for tok in specific_terms)
                    )
                else:
                    matched = (
                        (tl in hay)
                        or (ffile in caller_files)
                        or any(tok in hay for tok in specific_terms)
                    )
                if matched:
                    impact_blind_spots.extend(dd.get("blind_spots") or [])
                    impact_blind_spots.extend(dd.get("blindSpots") or [])
                    dom = f.get("domain") or "（未划分）"
                    affected_domains[dom] = affected_domains.get(dom, 0) + 1
                    affected_flows.append({
                        "id": f["id"],
                        "name": f.get("name") or f["id"],
                        "domain": dom,
                        "trigger": dd.get("trigger") or "",
                        "file": f.get("file") or "",
                        "line": f.get("line") or 0,
                        "tables": list(crud.keys()),
                    })
                    for tk in crud.keys():
                        tkl = tk.lower()
                        if tkl not in affected_tables_map:
                            tb_node = tbl_index.get(tkl)
                            affected_tables_map[tkl] = {
                                "name": tk,
                                "file": (tb_node.get("file") or "") if tb_node else "",
                                "line": (tb_node.get("line") or 0) if tb_node else 0,
                                "users": len(g.inn(tb_node["id"], "uses")) if tb_node else 1,
                            }
            for tbl in g.nodes("tbl"):
                tname = str(tbl.get("name") or "")
                tfile = str(tbl.get("file") or "").lower()
                thay = (tname + " " + tfile).lower()
                if is_path_target:
                    tmatched = (tfile == tl) or (tfile.endswith("/" + tl)) or (tfile in caller_files)
                else:
                    tmatched = (tl in thay) or (tfile in caller_files) or any(tok in thay for tok in specific_terms)
                if tmatched:
                    tkl = tname.lower()
                    if tkl not in affected_tables_map:
                        affected_tables_map[tkl] = {
                            "name": tname,
                            "file": tbl.get("file") or "",
                            "line": tbl.get("line") or 0,
                            "users": len(g.inn(tbl["id"], "uses")),
                        }
        finally:
            g.db.close()

    if len(affected_flows) > 60:
        impact_blind_spots.append({
            "kind": "impact_flows_truncated",
            "reason": f"波及流程数超过 60 条上限（共 {len(affected_flows)} 条），其余已截断",
            "location": t,
            "severity": "warning",
        })
    if len(affected_tables_map) > 30:
        impact_blind_spots.append({
            "kind": "impact_tables_truncated",
            "reason": f"波及数据表超过 30 张上限（共 {len(affected_tables_map)} 张），其余已截断",
            "location": t,
            "severity": "warning",
        })
    ref_by = list(raw_impact.get("referenced_by") or []) if isinstance(raw_impact, dict) else []
    defined_in = list(raw_impact.get("defined_in") or []) if isinstance(raw_impact, dict) else []
    table_users = list(raw_impact.get("table_users") or []) if isinstance(raw_impact, dict) else []
    confirmed_count = len(affected_flows) + len(affected_tables_map) + len(ref_by) + len(table_users)
    if confirmed_count == 0 and not defined_in and not impact_blind_spots:
        impact_blind_spots.append({
            "kind": "unindexed_target",
            "reason": f"未静态定位到目标 '{t}' 的定义或引用，可能涉及动态 SQL、反射调用或未索引文件",
            "location": t,
            "severity": "warning",
        })
    merged_spots = _merge_blind_spots(impact_blind_spots)

    return {
        "repoPath": str(root),
        "target": t,
        "depth": depth,
        "codeImpact": raw_impact,
        "affectedDomains": [
            {"domain": k, "flowCount": v}
            for k, v in sorted(affected_domains.items(), key=lambda kv: -kv[1])
        ],
        "affectedFlows": affected_flows[:60],
        "affectedTables": list(affected_tables_map.values())[:30],
        "blindSpots": merged_spots,
        "coverageSummary": _coverage_summary(confirmed_count, "处波及节点", merged_spots),
    }


def _chain(repo_path: str, query: str, flows: int = 6) -> dict:
    root = _require_readable_repo(repo_path)
    q = (query or "").strip()
    if not q:
        raise ValueError("请输入业务问题或需求描述")
    from tmh import kbqa
    from tmh.graph import Graph, graph_path

    if flows < 1:
        raise ValueError("flows must be >= 1")
    max_flows = min(flows, 12)
    c = kbqa.chain(root, q, budget=24000, flows=max_flows)
    text = kbqa.chain_text(root, c)
    chain_blind_spots: list[dict] = []
    if isinstance(c, dict):
        chain_blind_spots.extend(c.get("blind_spots") or [])
        chain_blind_spots.extend(c.get("blindSpots") or [])

    # Bilingual semantic fallback when tmh exact-string chain finds no pages/flows
    has_hits = bool(
        (isinstance(c, dict) and (c.get("pages") or c.get("flows") or c.get("hits")))
        and "没有找到相关页面" not in (text or "")
    )
    if not has_hits:
        terms = _extract_query_terms(q)
        scored_pages: list[tuple[int, str, str]] = []
        modules_dir = root / ".tmh" / "knowledge" / "modules"
        if modules_dir.is_dir() and not modules_dir.is_symlink() and modules_dir.resolve().is_relative_to(root):
            for md_file in sorted(modules_dir.glob("*.md")):
                if not _is_safe_repo_file(root, md_file):
                    continue
                try:
                    content = md_file.read_text(encoding="utf-8", errors="ignore")
                except Exception:
                    continue
                low = (md_file.name + "\n" + content).lower()
                score = sum(3 if tok in md_file.name.lower() else 1 for tok in terms if tok in low)
                if score > 0:
                    rel = md_file.relative_to(root).as_posix()
                    scored_pages.append((score, rel, content[:1800].strip()))
        scored_pages.sort(key=lambda x: -x[0])

        scored_flows: list[tuple[int, dict]] = []
        matched_files: list[str] = []
        gp = graph_path(root)
        if gp.exists():
            g = Graph(root)
            for f in g.nodes("flow"):
                dd = f.get("data") or {}
                crud = dd.get("crud") or {}
                hay = " ".join([
                    str(f.get("name") or ""),
                    str(f.get("file") or ""),
                    str(f.get("domain") or ""),
                    str(dd.get("trigger") or ""),
                    str(dd.get("handler") or ""),
                    " ".join(crud.keys()),
                ]).lower()
                score = sum(2 if tok in str(f.get("name") or "").lower() or tok in str(dd.get("trigger") or "").lower() else 1 for tok in terms if tok in hay)
                if score > 0:
                    chain_blind_spots.extend(dd.get("blind_spots") or [])
                    chain_blind_spots.extend(dd.get("blindSpots") or [])
                    scored_flows.append((score, {
                        "name": f.get("name") or f["id"],
                        "domain": f.get("domain") or "未划分",
                        "trigger": dd.get("trigger") or "",
                        "file": f.get("file") or "",
                        "line": f.get("line") or 0,
                        "tables": list(crud.keys()),
                    }))
            scored_flows.sort(key=lambda x: -x[0])
            if len(scored_flows) > max_flows:
                chain_blind_spots.append({
                    "kind": "chain_flows_truncated",
                    "reason": f"链路追溯命中 {len(scored_flows)} 条流程，受限于 flows={max_flows} 仅展示前 {max_flows} 条",
                    "location": q,
                    "severity": "info",
                })

        sections: list[str] = [f"## 与「{q}」相关的业务链路与源码证据", f"（已自动扩展关键词：{', '.join(terms[:10])}）"]
        if scored_flows:
            sections.append("### 命中的业务流程与接口")
            for _, fl in scored_flows[:max_flows]:
                loc = f"{fl['file']}:{fl['line']}" if fl["file"] else ""
                tbls = f" | 数据表: {', '.join(fl['tables'])}" if fl["tables"] else ""
                sections.append(f"- **{fl['name']}**（域：{fl['domain']}） `{loc}`{tbls}")
                if fl["file"] and fl["file"] not in matched_files:
                    matched_files.append(fl["file"])

        if scored_pages:
            sections.append("### 命中的知识库模块文档")
            for _, rel, snippet in scored_pages[:3]:
                sections.append(f"#### {rel}\n{snippet}")

        # Extract concise source evidence lines from top matched files
        code_hits: list[str] = []
        for mf in matched_files[:4]:
            fp = root / mf
            if not _is_safe_repo_file(root, fp):
                continue
            try:
                lines = fp.read_text(encoding="utf-8", errors="ignore").splitlines()
            except Exception:
                continue
            for idx, ln in enumerate(lines, 1):
                ll = ln.lower()
                if any(tok in ll for tok in terms[:12]):
                    code_hits.append(f"- `{mf}:{idx}` `{ln.strip()[:140]}`")
                    if len(code_hits) >= 12:
                        break
            if len(code_hits) >= 12:
                break
        if code_hits:
            sections.append("### 命中源码行号证据")
            sections.extend(code_hits)

        if scored_flows or scored_pages or code_hits:
            text = "\n\n".join(sections)
            c = {
                "query": q,
                "terms": terms[:12],
                "flows": [fl for _, fl in scored_flows[:max_flows]],
                "pages": [rel for _, rel, _ in scored_pages[:4]],
            }
        else:
            chain_blind_spots.append({
                "kind": "no_static_chain_match",
                "reason": f"未能为查询 '{q}' 静态匹配到确定的业务链路，可能涉及动态路由、反射或未建库模块",
                "location": q,
                "severity": "warning",
            })

    # Include any blind spots attached to matched flows (string IDs or dicts) in graph.db or .tmh/flows.json
    matched_flow_files: set[str] = set()
    matched_flow_ids: set[str] = set()
    if isinstance(c, dict):
        flow_entries = list(c.get("flows") or [])
        str_ids = [fl for fl in flow_entries if isinstance(fl, str) and fl.strip()]
        if str_ids and graph_path(root).exists():
            g_fl = Graph(root)
            try:
                for fid in str_ids:
                    matched_flow_ids.add(fid.removeprefix("flow:"))
                    fnode = g_fl.node(fid) or g_fl.node("flow:" + fid.removeprefix("flow:"))
                    if fnode:
                        if fnode.get("file"):
                            matched_flow_files.add(str(fnode["file"]).lower())
                        dd = fnode.get("data") or {}
                        chain_blind_spots.extend(dd.get("blind_spots") or [])
                        chain_blind_spots.extend(dd.get("blindSpots") or [])
            finally:
                g_fl.db.close()
        for fl in flow_entries:
            if isinstance(fl, dict) and fl.get("file"):
                matched_flow_files.add(str(fl["file"]).lower())
                if fl.get("id"):
                    matched_flow_ids.add(str(fl["id"]).removeprefix("flow:"))
    if matched_flow_files or matched_flow_ids:
        for spot in _collect_repo_blind_spots(root, include_polyglot=False, include_flows_json=True, include_statecharts=False):
            loc_low = spot["location"].lower()
            if any(mf in loc_low for mf in matched_flow_files):
                chain_blind_spots.append(spot)

    confirmed_count = 0
    if isinstance(c, dict):
        confirmed_count = len(c.get("flows") or []) + len(c.get("pages") or []) + len(c.get("hits") or [])
    merged_spots = _merge_blind_spots(chain_blind_spots)

    return {
        "repoPath": str(root),
        "query": q,
        "chain": c,
        "markdown": text,
        "blindSpots": merged_spots,
        "coverageSummary": _coverage_summary(confirmed_count, "条链路证据", merged_spots),
    }


def _risk_check(
    repo_path: str | None,
    changed_files: list[str] | None = None,
    base_ref: str | None = None,
    file_diffs: list[dict] | None = None,
) -> dict:
    from tmh import risk
    root = _require_readable_repo(repo_path) if repo_path else None
    return risk.classify_change(
        root,
        changed_files=changed_files,
        base_ref=base_ref or None,
        file_diffs=file_diffs,
    )


def _questions(repo_path: str) -> dict:
    root = _require_readable_repo(repo_path)
    from tmh import kbqa
    rows = kbqa.questions(root)
    return {"repoPath": str(root), "questions": rows}


from contextlib import contextmanager


@contextmanager
def _repo_write_lock(root: Path):
    from tmh import kb
    lock_dir = root / ".tmh" / "cache"
    lock_dir.mkdir(parents=True, exist_ok=True)
    with kb._Lock(lock_dir / "kb.lock"):
        yield


def _ask_question(repo_path: str, question: str, pages: list[str], who: str) -> dict:
    root = _require_readable_repo(repo_path)
    q = (question or "").strip()
    if not q:
        raise ValueError("问题内容不能为空")
    from tmh import kbqa
    with _repo_write_lock(root):
        num = kbqa.ask(root, q, [p for p in (pages or []) if p], who=who or "", by=who or "user")
        qs = kbqa.questions(root)
    return {"ok": True, "id": num, "questions": qs}


def _answer_question(repo_path: str, num: int, text: str, by: str) -> dict:
    root = _require_readable_repo(repo_path)
    if num <= 0 or not (text or "").strip():
        raise ValueError("请提供有效的问题编号与回答内容")
    from tmh import kbqa
    with _repo_write_lock(root):
        res = kbqa.answer(root, num, text.strip(), by or "user")
        qs = kbqa.questions(root)
    return {"ok": True, "result": res, "questions": qs}


def _confirm_page(repo_path: str, page_id: str, by: str) -> dict:
    root = _require_readable_repo(repo_path)
    pid = (page_id or "").strip()
    if not pid:
        raise ValueError("pageId 不能为空")
    from tmh import kb
    with _repo_write_lock(root):
        if hasattr(kb, "confirm"):
            kb.confirm(root, pid, who=by or "user")
            reg = kb.load_registry(root)
            entry = reg.get(pid) or {"status": "已确认"}
            return {"ok": True, "pageId": pid, "status": entry.get("status", "已确认"), "entry": entry}
        reg = kb.load_registry(root)
        entry = reg.get(pid)
        if not isinstance(entry, dict):
            raise ValueError(f"知识页注册表中未找到: {pid}")
        entry["status"] = "已确认"
        entry["confirmedBy"] = by or "user"
        entry["confirmedAt"] = time.strftime("%Y-%m-%d %H:%M", time.localtime())
        reg[pid] = entry
        kb.save_registry(root, reg, _atomic=True)
        return {"ok": True, "pageId": pid, "status": "已确认", "entry": entry}


def _kb_coverage_summary(root: Path, reg: dict) -> dict:
    from tmh import kb
    cov = kb.coverage(reg)
    tot_map = cov.get("total") or {}
    confirmed = int(tot_map.get("已确认", 0))
    draft = int(tot_map.get("待确认", 0))
    pending = int(tot_map.get("未分析", 0))
    stale = int(tot_map.get("过期", 0))
    facts_only = int(tot_map.get("仅事实", 0))
    total = sum(int(v) for v in tot_map.values())
    analyzed = confirmed + draft
    return {
        "total": total,
        "analyzed": analyzed,
        "confirmed": confirmed,
        "draft": draft,
        "pending": pending,
        "stale": stale,
        "factsOnly": facts_only,
        "raw": tot_map,
    }


def _kb_git_head(root: Path) -> str:
    try:
        import subprocess
        resolved = root.resolve()
        cmd = ["git", "-C", str(resolved), "-c", "core.fsmonitor=false"]
        top = subprocess.check_output(
            [*cmd, "rev-parse", "--show-toplevel"],
            stderr=subprocess.DEVNULL,
            timeout=5,
        ).decode("utf-8", errors="replace").strip()
        if not top or Path(top).resolve() != resolved:
            return ""
        out = subprocess.check_output(
            [*cmd, "rev-parse", "--short=10", "HEAD"],
            stderr=subprocess.DEVNULL,
            timeout=5,
        )
        return out.decode("utf-8", errors="replace").strip()
    except Exception:
        return ""


def _has_populated_kb_pages(reg: dict) -> bool:
    skeleton_only = {"index", "glossary", "decisions", "pitfalls", "open-questions"}
    return any(k not in skeleton_only for k in reg)


def _bootstrap_generic_kb_pages(root: Path, reg: dict) -> dict:
    """Universal KB fallback: when static code-graph parsing finds 0 pages
    (e.g. pure documentation folders, PRDs, configs, or partial/incomplete code
    projects), automatically build structured directory/document knowledge pages
    with headings, excerpts, and file:line indices so KB browsing & QA always work."""
    if _has_populated_kb_pages(reg):
        return reg
    root = root.resolve()
    from tmh import kb
    skip_dirs = {"__MACOSX", ".git", ".tmh", "node_modules", "__pycache__", "dist", "build", "target", ".venv", "venv", "vendor"}
    code_only_exts = {
        ".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs", ".py", ".go", ".java", ".kt",
        ".rb", ".php", ".cs", ".rs", ".c", ".cpp", ".h", ".hpp", ".swift", ".dart",
        ".lua", ".vue", ".svelte", ".sql", ".sh", ".bat", ".ps1",
    }
    doc_config_exts = {
        ".md", ".markdown", ".txt", ".rst", ".adoc", ".json", ".yaml", ".yml",
        ".toml", ".ini", ".conf", ".cfg", ".csv", ".tsv", ".xml", ".html", ".css",
        ".proto", ".graphql",
    }
    named_text_files = {"readme", "changelog", "makefile", "dockerfile", "jenkinsfile", "procfile"}
    supported_exts = code_only_exts | doc_config_exts

    groups: dict[str, list[dict]] = {}
    code_file_count = 0
    doc_file_count = 0
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = [d for d in sorted(dirnames) if d not in skip_dirs and not d.startswith(".") and not (Path(dirpath) / d).is_symlink()]
        for fn in sorted(filenames):
            if fn.startswith(".") or fn in ("package-lock.json", "yarn.lock", "pnpm-lock.yaml"):
                continue
            fp = Path(dirpath) / fn
            ext = fp.suffix.lower()
            if ext not in supported_exts and fn.lower() not in named_text_files:
                continue
            rel = fp.relative_to(root).as_posix()
            if _is_sensitive_rel_path(rel):
                continue
            try:
                source = _safe_project_path(root, rel)
                if not source.is_file() or source.stat().st_size > 512_000:
                    continue
                raw_text = source.read_text(encoding="utf-8", errors="replace")
            except (ValueError, RuntimeError, OSError):
                continue
            lines_list = raw_text.splitlines()
            lines_cnt = max(1, len(lines_list))
            if ext in code_only_exts:
                code_file_count += 1
            else:
                doc_file_count += 1

            headings: list[str] = []
            excerpt = ""
            for ln in lines_list[:80]:
                s = ln.strip()
                if not s:
                    continue
                if s.startswith("#") and len(headings) < 4:
                    headings.append(s.lstrip("#").strip()[:80])
                elif not excerpt and not s.startswith(("---", "```", "<!--", "//", "/*", "*")):
                    excerpt = s[:140]
            parts = rel.split("/")
            if len(parts) >= 3:
                grp = f"{parts[0]}/{parts[1]}"
            elif len(parts) == 2:
                grp = parts[0]
            else:
                grp = "root"
            groups.setdefault(grp, []).append({
                "rel": rel,
                "lines": lines_cnt,
                "headings": headings,
                "excerpt": excerpt,
            })
    if not groups:
        return reg

    is_doc_only = code_file_count == 0 and doc_file_count > 0
    scope_label = "保底文档库" if is_doc_only else "保底目录/残缺代码"
    with _repo_write_lock(root):
        reg = kb.load_registry(root)
        if _has_populated_kb_pages(reg):
            return reg
        used_slugs: set[str] = set()
        for grp, flist in sorted(groups.items())[:24]:
            ascii_slug = re.sub(r"[^a-zA-Z0-9_-]+", "-", grp).strip("-")
            digest = hashlib.md5(grp.encode("utf-8")).hexdigest()[:6]
            if not ascii_slug or ascii_slug in used_slugs or any(ord(ch) > 127 for ch in grp):
                slug = f"{ascii_slug or 'dir'}-{digest}"
            else:
                slug = ascii_slug
            used_slugs.add(slug)
            pid = f"mod:{slug}"
            p = kb.page_path(root, pid)
            facts_lines = []
            outline_lines = []
            for fobj in flist[:25]:
                rel = fobj["rel"]
                ln_cnt = fobj["lines"]
                facts_lines.append(f"- `{rel}:1-{min(ln_cnt, 120)}`（共 {ln_cnt} 行）")
                if fobj["headings"]:
                    outline_lines.append(f"- **{rel}**：" + " / ".join(fobj["headings"][:3]))
                elif fobj["excerpt"]:
                    outline_lines.append(f"- **{rel}**：{fobj['excerpt']}")
            facts_md = "## 文件与源码清单\n" + "\n".join(facts_lines)
            summary_txt = f"{scope_label}自动收录 {len(flist)} 份文件（目录：{grp}），支持关键词与行号溯源检索。"
            body_lines = [
                "## 自动保底知识摘要",
                f"> 当前目录未检测到完整后端路由/数据表结构，系统已自动启用 **{scope_label}** 保底模式。",
                "",
                "### 收录内容大纲",
            ] + (outline_lines[:15] or ["- 已收录上述文件，可直接提问或触发 AI 深度补全。"])
            meta = {"id": pid, "title": f"{'文档' if is_doc_only else '目录'}：{grp}", "summary": summary_txt, "status": "自动保底"}
            p.parent.mkdir(parents=True, exist_ok=True)
            kb._atomic_text(p, kb.render_page(pid, meta, facts_md, "\n".join(body_lines)))
            reg[pid] = {
                "scope": scope_label,
                "status": "自动保底",
                "title": meta["title"],
                "summary": summary_txt,
                "files": [fobj["rel"] for fobj in flist[:25]],
            }
        kb.save_registry(root, reg, _atomic=True)
    return reg


def _kb_status(repo_path: str) -> dict:
    root = _require_readable_repo(repo_path)
    from tmh import kb
    reg = kb.load_registry(root)
    cov = _kb_coverage_summary(root, reg)
    recent = []
    for pid, meta in (reg or {}).items():
        if not isinstance(meta, dict) or meta.get("orphan"):
            continue
        upd = str(meta.get("updated") or "").strip()
        if not upd:
            continue
        try:
            rel_p = kb.page_path(root, pid).relative_to(root).as_posix()
        except Exception:
            rel_p = ""
        recent.append({
            "pageId": pid,
            "title": str(meta.get("title") or pid),
            "summary": str(meta.get("summary") or "")[:140],
            "status": "过期" if meta.get("stale") else str(meta.get("status") or ""),
            "stale": bool(meta.get("stale")),
            "commit": str(meta.get("commit") or ""),
            "updated": upd,
            "by": str(meta.get("by") or ""),
            "relPath": rel_p,
        })
    recent.sort(key=lambda x: x["updated"], reverse=True)
    git_head = _kb_git_head(root)
    build_head = _read_build_head(root)
    return {
        "ok": True,
        "repoPath": str(root),
        "gitHead": git_head,
        "buildHead": build_head,
        "headDrifted": bool(git_head and build_head != git_head),
        "coverage": cov,
        "recentUpdated": recent[:8],
    }


def _claim_kb_pages(root: Path, reg: dict, limit: int, query: str, who: str) -> tuple[list[str], int]:
    """Select and lease pages while the caller holds the shared KB write lock."""
    from tmh import kb
    from tmh.graph import Graph, graph_path

    queue = kb.pending(root, reg)
    generic = {pid for pid, meta in reg.items() if meta.get("scope") == "自动模块"}
    graph_queue = graph_path(root).exists() and queue != ["structure"]
    if graph_queue and not generic and not query.strip():
        result = kb.next_jobs(root, n=limit, who=who)
        return result["jobs"], result["remaining"]
    if queue == ["structure"]:
        # This endpoint authors Markdown. Existing pages remain claimable while
        # a separate worker prepares the native queue's JSON structure proposal.
        queue = [pid for pid, meta in reg.items() if not meta.get("orphan") and (
            meta.get("stale") or meta.get("revise") or meta.get("status") == kb.STATUS_NEW
        )]
    for pid in sorted(generic.difference(queue)):
        # A graph rebuild marks file-based modules orphan because they have no
        # graph node. Their source files determine whether they still exist.
        meta = reg[pid]
        if (meta.get("stale") or meta.get("revise") or meta.get("status") == kb.STATUS_NEW) and any(
            (root / name).is_file() for name in meta.get("files", [])
        ):
            queue.append(pid)

    tokens = [t for t in re.split(r"[\s,，、/]+", query.lower()) if t]

    def matches(pid: str) -> bool:
        meta = reg[pid]
        hay = f"{pid} {meta.get('title', '')} {meta.get('summary', '')}".lower()
        return any(token in hay for token in tokens)

    claims_path = kb._claims_path(root)
    now = time.time()
    claims = json.loads(claims_path.read_text(encoding="utf-8")) if claims_path.exists() else {}
    claims = {pid: lease for pid, lease in claims.items() if now - lease["at"] < 30 * 60}
    graph = Graph(root) if graph_queue else None
    pending = set(queue)
    picked = []
    for pid in sorted(queue, key=lambda pid: (matches(pid), pid not in claims), reverse=True):
        if pid in claims and claims[pid]["by"] != who:
            continue
        if graph is not None and pid not in generic:
            if kb._blocked(graph, reg, pid, pending):
                continue
            if not kb.next_jobs(root, n=1, who=who, only=pid)["jobs"]:
                continue
        claims[pid] = {"by": who, "at": now}
        picked.append(pid)
        if len(picked) == limit:
            break
    kb._atomic_text(claims_path, json.dumps(claims, ensure_ascii=False))
    return picked, len(queue)


def _kb_next(repo_path: str, limit: int, query: str, who: str) -> dict:
    root = _require_readable_repo(repo_path)
    if limit < 1:
        raise ValueError("limit must be >= 1")
    limit = min(limit, 5)
    from tmh import kb
    from tmh.graph import build as graph_build, graph_path
    from tmh.polyglot_structure import build_polyglot_structure

    git_head = _kb_git_head(root)
    with _repo_write_lock(root):
        build_head = _read_build_head(root)
        if not graph_path(root).exists() or (git_head and build_head != git_head):
            try:
                graph_build(root, use_cache=True)
                build_polyglot_structure(root)
                kb.build(root)
                _write_build_head(root, git_head)
            except Exception:
                pass
        reg = _bootstrap_generic_kb_pages(root, kb.load_registry(root))
        cov = _kb_coverage_summary(root, reg)
        picked_pids, remaining = _claim_kb_pages(root, reg, limit, query, who or "tmh-ai")

    jobs = []
    for pid in picked_pids:
        kind = kb.page_kind(pid)
        p = kb.page_path(root, pid)
        rel_p = p.relative_to(root).as_posix() if p.is_relative_to(root) else str(p)
        meta = reg.get(pid) if isinstance(reg.get(pid), dict) else {}
        pack_txt = kb.pack(root, pid) if graph_path(root).exists() else ""
        if len(pack_txt.strip()) < 300 and isinstance(meta.get("files"), list):
            parts = [pack_txt.strip()] if pack_txt.strip() else []
            for rel_f in meta.get("files")[:6]:
                try:
                    lines = _read(str(root), rel_f, 1, 90)["content"].splitlines()
                    numbered = "\n".join(f"{i+1}: {ln}" for i, ln in enumerate(lines))
                    parts.append(f"### 源码文件 `{rel_f}` (1-{len(lines)})\n```\n{numbered}\n```")
                except Exception:
                    pass
            pack_txt = "\n\n".join(parts)
        if len(pack_txt) > 10000:
            pack_txt = pack_txt[:10000] + "\n...(后续上下文已截断)"
        jobs.append({
            "pageId": pid,
            "kind": kind,
            "relPath": rel_p,
            "currentTitle": str(meta.get("title") or pid),
            "requiredSections": list(kb.SECTIONS.get(kind, [])),
            "instructions": kb.instructions(root, pid),
            "packText": pack_txt,
        })
    return {
        "ok": True,
        "repoPath": str(root),
        "gitHead": _kb_git_head(root),
        "coverage": cov,
        "remaining": remaining,
        "jobs": jobs,
    }


_ANSWER_HEADING = "## 业务方答复"
_ANSWER_BLOCK = re.compile(
    r"^##[ \t]+业务方答复[ \t]*$(?:\n(?!##[ \t])[^\n]*)*"
    r"|^- \d{4}-\d{2}-\d{2} [^\n]*答复（问题 #[^\n]*）[：:][^\n]*(?:\n(?:[ \t]+[^\n]*|(?=\n)))*",
    re.MULTILINE,
)


def _extract_human_answer_section(md_body: str) -> str:
    parts = []
    for match in _ANSWER_BLOCK.finditer(md_body):
        block = match.group()
        if block.startswith("##"):
            block = block.partition("\n")[2]
        if block.strip():
            parts.append(block.strip("\n"))
    return _ANSWER_HEADING + "\n\n" + "\n\n".join(parts) if parts else ""


def _kb_commit(repo_path: str, page_id: str, title: str, summary: str, body: str, who: str) -> dict:
    root = _require_readable_repo(repo_path)
    pid = (page_id or "").strip()
    if not pid:
        raise ValueError("pageId 不能为空")
    from tmh import kb, kb_structure
    try:
        p = kb.page_path(root, pid)
    except KeyError as exc:
        raise ValueError(f"无效的 pageId: {pid}") from exc
    kb_root = (root / ".tmh" / "knowledge").resolve()
    if not kb_root.is_relative_to(root):
        raise ValueError("知识库路径必须在仓库内")

    with _repo_write_lock(root):
        p_res = p.resolve()
        if p.is_symlink() or not p_res.is_relative_to(kb_root):
            raise ValueError(f"无效的知识页路径: {p}")
        if not p.is_file():
            raise ValueError(f"知识页文件不存在: {p}")
        reg_before = kb.load_registry(root)
        for other_pid, entry in reg_before.items():
            if not isinstance(entry, dict):
                continue
            if entry.get("status") != "已确认" or entry.get("stale") or entry.get("revise"):
                continue
            try:
                other_path = kb.page_path(root, other_pid)
            except KeyError:
                continue
            if other_pid == pid or other_path.resolve() == p_res or (other_path.exists() and p.samefile(other_path)):
                return {
                    "ok": False,
                    "pageId": pid,
                    "errors": ["该知识页已由人工确认且代码未过期，跳过覆盖"],
                }

        existing = p.read_bytes().decode("utf-8")
        pg = kb.parse_page(existing.replace("\r\n", "\n").replace("\r", "\n"))
        meta = dict(pg.get("meta") or {})
        facts = pg.get("facts") or ""
        old_body = pg.get("body") or ""
        preserved_qa = _extract_human_answer_section(old_body)

        clean_body = (body or "").strip()
        if preserved_qa:
            incoming_qa = _extract_human_answer_section(clean_body)
            clean_body = _ANSWER_BLOCK.sub("", clean_body).rstrip() + "\n\n" + preserved_qa
            # Keep additional submitted answers without creating duplicate headings.
            for block in re.split(r"(?m)(?=^- \d{4}-\d{2}-\d{2} )", incoming_qa.removeprefix(_ANSWER_HEADING)):
                if block.strip() and block.strip() not in preserved_qa:
                    clean_body += "\n\n" + block.strip("\n")

        clean_title = (title or "").strip()
        clean_summary = (summary or "").strip()
        if clean_title:
            meta["title"] = clean_title
        if clean_summary:
            meta["summary"] = clean_summary[:115]
        candidate = kb.render_page(pid, meta, facts, clean_body)
        errs, info = kb.validate_content(root, pid, candidate)
        if errs:
            return {
                "ok": False,
                "pageId": pid,
                "errors": errs,
            }

        kb._atomic_text(p, candidate)
        try:
            ok, done_errs = kb.done(root, pid, who=who or "tmh-ai")
        except Exception:
            kb._atomic_text(p, existing)
            raise
        if not ok:
            kb._atomic_text(p, existing)
            return {
                "ok": False,
                "pageId": pid,
                "errors": done_errs,
            }
        reg = kb.load_registry(root)
        entry = reg.get(pid) if isinstance(reg.get(pid), dict) else {}
        cov = _kb_coverage_summary(root, reg)

    refs = []
    seen_refs = set()
    for m in kb_structure.REFERENCE.finditer(clean_body):
        ref_str = m.group()
        if ref_str not in seen_refs:
            seen_refs.add(ref_str)
            refs.append(ref_str)
            if len(refs) >= 6:
                break

    rel_p = p.relative_to(root).as_posix() if p.is_relative_to(root) else str(p)
    return {
        "ok": True,
        "pageId": pid,
        "title": str(entry.get("title") or info.get("title") or clean_title or pid),
        "summary": str(entry.get("summary") or info.get("summary") or clean_summary),
        "status": str(entry.get("status") or "待确认"),
        "commit": str(entry.get("commit") or _kb_git_head(root)),
        "updated": str(entry.get("updated") or time.strftime("%Y-%m-%d %H:%M")),
        "by": str(entry.get("by") or who or "tmh-ai"),
        "relPath": rel_p,
        "evidenceRefs": refs,
        "coverage": cov,
    }


def _kb_sync(repo_path: str, *, rebuild_graph: bool = True, pids: list[str] | None = None) -> dict:
    root = _require_readable_repo(repo_path)
    from tmh import kb
    res = kb.refresh_auto_facts(root, use_cache=True, rebuild_graph=rebuild_graph, pids=pids)
    return {"ok": True, "repoPath": str(root), **res}


def _review_context(
    repo_path: str,
    *,
    changed_files: list[str] | None = None,
    base_ref: str | None = None,
    max_batch_chars: int = 14000,
    hops: int = 2,
) -> dict:
    root = _require_readable_repo(repo_path)
    from tmh import review_context
    return review_context.build_review_context(
        root,
        changed_files=changed_files,
        base_ref=base_ref or None,
        max_batch_chars=max_batch_chars,
        hops=hops,
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="TMH Knowledge Base & Code Graph CLI")
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_scan = sub.add_parser("scan")
    p_scan.add_argument("--repo", required=True)

    p_ov = sub.add_parser("overview")
    p_ov.add_argument("--repo", default="")

    p_search = sub.add_parser("search")
    p_search.add_argument("--repo", default="")
    p_search.add_argument("--query", required=True)
    p_search.add_argument("--limit", type=int, default=30)

    p_read = sub.add_parser("read")
    p_read.add_argument("--repo", default="")
    p_read.add_argument("--path", required=True)
    p_read.add_argument("--start", type=int, default=0)
    p_read.add_argument("--end", type=int, default=0)

    p_ev = sub.add_parser("verify-evidence")
    p_ev.add_argument("--repo", required=True)
    p_ev.add_argument("--ref", required=True)

    p_sc = sub.add_parser("statecharts")
    p_sc.add_argument("--repo", default="")

    p_imp = sub.add_parser("impact")
    p_imp.add_argument("--repo", required=True)
    p_imp.add_argument("--target", required=True)
    p_imp.add_argument("--depth", type=int, default=3)

    p_ch = sub.add_parser("chain")
    p_ch.add_argument("--repo", required=True)
    p_ch.add_argument("--query", required=True)
    p_ch.add_argument("--flows", type=int, default=6)

    p_qs = sub.add_parser("questions")
    p_qs.add_argument("--repo", required=True)

    p_ask = sub.add_parser("ask")
    p_ask.add_argument("--repo", required=True)
    p_ask.add_argument("--question", required=True)
    p_ask.add_argument("--pages", default="")
    p_ask.add_argument("--who", default="user")

    p_ans = sub.add_parser("answer")
    p_ans.add_argument("--repo", required=True)
    p_ans.add_argument("--num", type=int, required=True)
    p_ans.add_argument("--text", required=True)
    p_ans.add_argument("--by", default="user")

    p_cf = sub.add_parser("confirm-page")
    p_cf.add_argument("--repo", required=True)
    p_cf.add_argument("--page-id", required=True)
    p_cf.add_argument("--by", default="user")

    p_kbs = sub.add_parser("kb-status")
    p_kbs.add_argument("--repo", required=True)

    p_kbn = sub.add_parser("kb-next")
    p_kbn.add_argument("--repo", required=True)
    p_kbn.add_argument("--limit", type=int, default=3)
    p_kbn.add_argument("--query", default="")
    p_kbn.add_argument("--who", default="tmh-ai")

    p_kbc = sub.add_parser("kb-commit")
    p_kbc.add_argument("--repo", required=True)
    p_kbc.add_argument("--page-id", required=True)
    p_kbc.add_argument("--title", required=True)
    p_kbc.add_argument("--summary", required=True)
    p_kbc.add_argument("--who", default="tmh-ai")

    p_kbsy = sub.add_parser("kb-sync")
    p_kbsy.add_argument("--repo", required=True)
    p_kbsy.add_argument("--no-rebuild", action="store_true")

    p_rc = sub.add_parser("risk-check")
    p_rc.add_argument("--repo", default=".")
    p_rc.add_argument("--base", default="")
    p_rc.add_argument("--files", nargs="+", action="extend", default=[])
    p_rc.add_argument("--json", action="store_true", dest="as_json")

    p_rctx = sub.add_parser("review-context")
    p_rctx.add_argument("--repo", default=".")
    p_rctx.add_argument("--base", default="")
    p_rctx.add_argument("--files", nargs="+", action="extend", default=[])
    p_rctx.add_argument("--max-batch-chars", type=int, default=14000)
    p_rctx.add_argument("--hops", type=int, default=2)

    sub.add_parser("worker")

    def _dispatch(parsed: argparse.Namespace, stdin_text: str | None = None):
        if parsed.cmd == "scan":
            return _scan(parsed.repo)
        elif parsed.cmd == "overview":
            return _overview(parsed.repo or None)
        elif parsed.cmd == "search":
            return _search(parsed.repo or None, parsed.query, parsed.limit)
        elif parsed.cmd == "read":
            return _read(parsed.repo or None, parsed.path, parsed.start, parsed.end)
        elif parsed.cmd == "verify-evidence":
            return _verify_evidence(parsed.repo, parsed.ref)
        elif parsed.cmd == "statecharts":
            return _statecharts(parsed.repo or None)
        elif parsed.cmd == "impact":
            return _impact(parsed.repo, parsed.target, parsed.depth)
        elif parsed.cmd == "chain":
            return _chain(parsed.repo, parsed.query, parsed.flows)
        elif parsed.cmd == "questions":
            return _questions(parsed.repo)
        elif parsed.cmd == "ask":
            pgs = [x.strip() for x in (parsed.pages or "").split(",") if x.strip()]
            return _ask_question(parsed.repo, parsed.question, pgs, parsed.who)
        elif parsed.cmd == "answer":
            return _answer_question(parsed.repo, parsed.num, parsed.text, parsed.by)
        elif parsed.cmd == "confirm-page":
            return _confirm_page(parsed.repo, parsed.page_id, parsed.by)
        elif parsed.cmd == "kb-status":
            return _kb_status(parsed.repo)
        elif parsed.cmd == "kb-next":
            return _kb_next(parsed.repo, parsed.limit, parsed.query, parsed.who)
        elif parsed.cmd == "kb-commit":
            body_text = stdin_text if stdin_text is not None else sys.stdin.read()
            return _kb_commit(parsed.repo, parsed.page_id, parsed.title, parsed.summary, body_text, parsed.who)
        elif parsed.cmd == "kb-sync":
            return _kb_sync(parsed.repo, rebuild_graph=not parsed.no_rebuild)
        elif parsed.cmd == "risk-check":
            files_list = [f.strip() for item in (parsed.files or []) for f in item.split(",") if f.strip()]
            return _risk_check(parsed.repo or ".", changed_files=files_list or None, base_ref=parsed.base or None)
        elif parsed.cmd == "review-context":
            files_list = [f.strip() for item in (parsed.files or []) for f in item.split(",") if f.strip()]
            return _review_context(
                parsed.repo or ".",
                changed_files=files_list or None,
                base_ref=parsed.base or None,
                max_batch_chars=parsed.max_batch_chars,
                hops=parsed.hops,
            )
        else:
            raise ValueError(f"unknown command: {parsed.cmd}")

    args = parser.parse_args(argv)
    if args.cmd == "worker":
        # Protect JSON-Lines protocol frame from any stray print() inside tmh.* by redirecting stdout -> stderr.
        proto_out = sys.stdout
        old_stdout = sys.stdout
        sys.stdout = sys.stderr
        try:
            try:
                import tmh.graph  # noqa: F401
                import tmh.kb  # noqa: F401
                import tmh.kbqa  # noqa: F401
            except Exception:
                pass
            for raw_line in sys.stdin:
                line = raw_line.strip()
                if not line:
                    continue
                try:
                    req = json.loads(line)
                    req_args = req.get("args") or []
                    req_stdin = req.get("stdin") or ""
                    parsed = parser.parse_args(req_args)
                    out = _dispatch(parsed, req_stdin)
                    resp = {"ok": True, "data": out}
                except SystemExit as exc:
                    resp = {"ok": False, "error": f"invalid bridge args (exit {exc.code})"}
                except Exception as exc:
                    resp = {"ok": False, "error": str(exc)}
                proto_out.write(json.dumps(resp, ensure_ascii=False, allow_nan=False) + "\n")
                proto_out.flush()
            return 0
        finally:
            sys.stdout = old_stdout

    try:
        out = _dispatch(args)
        sys.stdout.write(json.dumps(out, ensure_ascii=False, allow_nan=False))
        return 1 if isinstance(out, dict) and out.get("ok") is False else 0
    except Exception as exc:
        sys.stderr.write(json.dumps({"error": str(exc)}, ensure_ascii=False, allow_nan=False))
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
