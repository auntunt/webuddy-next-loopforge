"""Navigation helpers so an agent can find code by index instead of reading everything.

`where`  — rank files for a set of keywords (requirement words, URL fragments,
           table names, Chinese business terms in comments/labels).
`impact` — reverse lookup for a class / table / file: who references it and
           which entry points sit on top of it.
"""
from __future__ import annotations

import json
import os
import tempfile
import re
from collections import defaultdict
from pathlib import Path

from . import config as cfgmod
from .fsutil import iter_files, read_text, rel
from .mapper import build_map
from .symbols import _GENERIC_NOISE_SYMBOLS, meaningful

SOURCE_SUFFIXES = {
    ".jsx", ".tsx", ".mjs", ".cjs", ".rs", ".rb", ".php", ".kt", ".kts", ".prisma",
    ".scala", ".c", ".cc", ".cpp", ".h", ".hpp", ".sh", ".svelte",
    ".go", ".java", ".cs", ".vb", ".xml", ".jsp", ".aspx", ".ascx", ".cshtml",
    ".js", ".ts", ".vue", ".html", ".sql", ".properties", ".yml", ".yaml", ".config", ".ftl", ".py",
}

_DYN_SQL_RE = re.compile(
    r"""(?:f['"]\s*(?:SELECT|INSERT|UPDATE|DELETE|MERGE|ALTER|DROP)\b[^'"\n]*\{"""
    r"""|['"]\s*(?:SELECT|INSERT|UPDATE|DELETE|MERGE)\b[^'"\n]{0,100}['"]\s*(?:\+|%|\.format\s*\()"""
    r"""|`[^`\n]*(?:SELECT|INSERT|UPDATE|DELETE|MERGE)\b[^`\n]*\$\{"""
    r"""|\.(?:execute|executemany|executescript|raw|query|Exec|Raw)\s*\(\s*(?:f['"]|['"][^'"]*['"]\s*[+%]|[A-Za-z_][A-Za-z0-9_.]*\s*\+))""",
    re.I,
)
_MYBATIS_DYN_INTERP_RE = re.compile(r"""\$\{[A-Za-z0-9_.]+\}""")
_STORED_PROC_RE = re.compile(r"""\b(?:CALL|EXEC(?:UTE)?)\s+([A-Za-z_][\w.]*)\s*\(""", re.I)
_REFLECTION_RE = re.compile(
    r"""\b(?:getattr|setattr|importlib\.import_module|__import__|eval|exec"""
    r"""|Class\.forName|getDeclaredMethod|getMethod|Activator\.CreateInstance|Assembly\.Load|reflect\.ValueOf|MethodByName)\s*\("""
    r"""|\.\s*invoke\s*\("""
)


def _blind_spot(kind: str, reason: str, location: str = "", severity: str = "medium") -> dict:
    return {"kind": kind, "reason": reason, "location": location, "severity": severity}


def _dedupe_blind_spots(items: list[dict], limit: int = 50) -> list[dict]:
    out: list[dict] = []
    seen: set[tuple[str, str, str]] = set()
    for item in items:
        if not isinstance(item, dict):
            continue
        k = (str(item.get("kind") or ""), str(item.get("location") or ""), str(item.get("reason") or ""))
        if not k[0] or k in seen:
            continue
        seen.add(k)
        out.append({"kind": k[0], "reason": k[2], "location": k[1], "severity": str(item.get("severity") or "medium")})
        if len(out) >= limit:
            break
    return out


def _flow_blind_spots(root: Path, related_files: set[str], target: str) -> list[dict]:
    p = cfgmod.tmh_dir(root) / "flows.json"
    if not p.is_file() or p.is_symlink():
        return []
    try:
        if not p.resolve().is_relative_to(root.resolve()):
            return []
        data = json.loads(p.read_text(encoding="utf-8"))
    except (OSError, ValueError, RecursionError):
        return []
    if not isinstance(data, dict):
        return []
    out: list[dict] = []
    target_up = target.upper()
    target_low = target.lower()
    for diag in data.get("diagnostics") or []:
        if isinstance(diag, dict):
            f = str(diag.get("file") or "")
            ln = diag.get("line") or 0
            out.append(_blind_spot(
                "parse_error",
                str(diag.get("message") or f"文件 `{f}` 解析失败，静态反查可能遗漏其引用"),
                f"{f}:{ln}" if f and ln else f,
                "high",
            ))
    for fl in data.get("flows") or []:
        if not isinstance(fl, dict):
            continue
        f_blind = fl.get("blind_spots")
        if not isinstance(f_blind, list) or not f_blind:
            continue
        flow_files = {str(fl.get("file") or "")}
        for n in fl.get("nodes") or []:
            if isinstance(n, dict) and n.get("file"):
                flow_files.add(str(n["file"]))
        crud_tables = {str(k).upper() for k in (fl.get("crud") or {}).keys()}
        relevant = (
            bool(flow_files & related_files)
            or target_up in crud_tables
            or target_low in str(fl.get("handler") or "").lower()
            or any(str(b.get("location") or "").split(":")[0] in related_files for b in f_blind if isinstance(b, dict))
        )
        if relevant:
            out.extend(f_blind)
    return out


def load_map(root: Path, rebuild: bool = False) -> dict:
    p = cfgmod.tmh_dir(root) / "map.json"
    if p.exists() and not rebuild:
        try:
            saved = json.loads(p.read_text(encoding="utf-8"))
        except (ValueError, RecursionError, FileNotFoundError):
            saved = None
        if isinstance(saved, dict):
            return saved
    m = build_map(root)
    p.parent.mkdir(parents=True, exist_ok=True)
    tmp = tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=p.parent, delete=False)
    staged = Path(tmp.name)
    try:
        with tmp:
            json.dump(m, tmp, ensure_ascii=False)
        os.replace(staged, p)
    finally:
        staged.unlink(missing_ok=True)
    return m


def _rows(items, *fields):
    if isinstance(items, list):
        for row in items:
            if isinstance(row, dict) and all(isinstance(row.get(k), str) and row[k] for k in fields):
                yield row


def _mapping(items):
    return items if isinstance(items, dict) else {}


def where(root: Path, keywords: list[str], limit: int = 20) -> list[dict]:
    kws = list(dict.fromkeys(k.strip().lower() for k in keywords if isinstance(k, str) and k.strip()))
    if not kws:
        return []
    limit = max(1, int(limit))
    root = root.resolve()
    m = load_map(root)
    score: dict[str, float] = defaultdict(float)
    why: dict[str, list[str]] = defaultdict(list)

    def bump(f: str, s: float, reason: str) -> None:
        score[f] += s
        if len(why[f]) < 6 and reason not in why[f]:
            why[f].append(reason)

    for e in _rows(m.get("endpoints"), "method", "path", "handler", "file"):
        hay = (e["path"] + " " + e["handler"]).lower()
        for k in kws:
            if k in hay:
                bump(e["file"], 5, "入口 %s %s → %s (行 %s)" % (e["method"], e["path"], e["handler"], e.get("line", 0)))
    for name, defs in _mapping(m.get("symbols")).items():
        if not isinstance(name, str):
            continue
        for k in kws:
            if k in name.lower():
                for d in _rows(defs, "file", "kind"):
                    bump(d["file"], 4, "定义 %s %s (行 %s)" % (d["kind"], name, d.get("line", 0)))
    for table, files in _mapping(m.get("tables")).items():
        if not isinstance(table, str) or not isinstance(files, list):
            continue
        for k in kws:
            if k == table.lower() or (len(k) >= 4 and k in table.lower()):
                for f in files:
                    if isinstance(f, str) and f:
                        bump(f, 3, "访问表 %s" % table)
    for da in _rows(m.get("data_access"), "file", "namespace"):
        for st in _rows(da.get("statements"), "id"):
            for k in kws:
                if k in st["id"].lower():
                    bump(da["file"], 3, "SQL %s.%s (行 %s)" % (da["namespace"].rsplit(".", 1)[-1], st["id"], st.get("line", 0)))
    # Full-text pass: catches Chinese business words in comments, labels and messages.
    rxs = [re.compile(re.escape(k), re.I) for k in kws]
    for p in iter_files(root):
        if p.suffix.lower() not in SOURCE_SUFFIXES:
            continue
        text = read_text(p)
        if not text:
            continue
        rp = rel(root, p)
        for k, rx in zip(kws, rxs):
            hits = [i for i, line in enumerate(text.splitlines(), 1) if rx.search(line)]
            if hits:
                bump(rp, min(len(hits), 10) * 0.5 + 1, "文本含“%s” 行 %s" % (k, ",".join(map(str, hits[:5]))))
    ranked = sorted(score.items(), key=lambda kv: (-kv[1], kv[0]))[:limit]
    return [{"file": f, "score": round(s, 1), "why": why[f]} for f, s in ranked]


def _names_defined_in(m: dict, rp: str) -> set[str]:
    names = {n for n, defs in _mapping(m.get("symbols")).items() for d in _rows(defs, "file") if d["file"] == rp}
    for da in _rows(m.get("data_access"), "file", "namespace"):
        if da["file"] == rp and da.get("namespace"):
            names.add(da["namespace"].rsplit(".", 1)[-1])
    names = {n for n in names if meaningful(n)}
    if not names and "." in rp:
        names.add(rp.rsplit("/", 1)[-1].split(".")[0])
    return {n for n in names if meaningful(n)}


def _strip_comment_lines(text: str) -> str:
    return "\n".join("" if line.lstrip().startswith(("//", "#", "/*", "*")) else line for line in text.splitlines())


def impact(root: Path, target: str, depth: int = 3, limit: int = 80) -> dict:
    """Transitive reverse-reference walk: table/class/file/route → users → their users …"""
    res: dict = {"target": target, "defined_in": [], "table_users": [], "referenced_by": [],
                 "entrypoints_in_referrers": [], "jobs_in_referrers": [], "listeners_in_referrers": [],
                 "blind_spots": []}
    target = target.strip()
    if not target:
        return res
    root = root.resolve()
    m = load_map(root)
    is_route_target = target.startswith("/") or bool(re.match(r"^(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|ANY)\s+/", target, re.I))
    tgt_path = (root / target).resolve() if not target.startswith("/") else None
    if tgt_path is not None and not tgt_path.is_relative_to(root):
        return res
    blind_spots: list[dict] = []
    qualified_mismatch = False
    is_file = tgt_path is not None and tgt_path.is_file()
    is_table_target = False
    seeds: set[str] = set()
    if is_file:
        rp = rel(root, tgt_path)
        res["defined_in"] = [rp]
        res["tables_used"] = sorted(t for t, fs in _mapping(m.get("tables")).items() if isinstance(fs, list) and rp in fs)
        seeds = _names_defined_in(m, rp)
        is_table_target = rp.endswith(".sql") or bool(res["tables_used"])
    elif is_route_target:
        # Match /-prefixed HTTP route (or "METHOD /path") against indexed endpoints and graph ep nodes
        route_method, route_path = ("", target)
        rm = re.match(r"^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|ANY)\s+(/\S*)$", target, re.I)
        if rm:
            route_method, route_path = rm.group(1).upper(), rm.group(2)
        route_norm = route_path.rstrip("/") or "/"
        all_route_eps = list(_rows(m.get("endpoints"), "file")) + list(_rows(m.get("entrypoints"), "file"))
        from .graph import Graph, graph_path
        if graph_path(root).exists():
            graph = Graph(root)
            try:
                for node in graph.nodes("ep"):
                    data = node.get("data") or {}
                    trig = node.get("name", "")
                    m_part, _, p_part = trig.partition(" ")
                    all_route_eps.append(dict(
                        node,
                        method=data.get("method", m_part if p_part else ""),
                        path=data.get("path", p_part),
                        handler=data.get("handler", trig),
                    ))
            finally:
                graph.db.close()
        matched_eps = []
        for ep in all_route_eps:
            ep_path = str(ep.get("path") or "").strip()
            ep_norm = ep_path.rstrip("/") or "/"
            ep_meth = str(ep.get("method") or "").upper()
            if ep_norm == route_norm or (len(route_norm) > 1 and ep_norm.startswith(route_norm + "/")):
                if not route_method or route_method == "ANY" or ep_meth in ("", "ANY", route_method):
                    matched_eps.append(ep)
        res["defined_in"] = sorted({ep["file"] for ep in matched_eps if ep.get("file")})
        for ep in matched_eps:
            if ep.get("file"):
                seeds |= _names_defined_in(m, ep["file"])
            h = str(ep.get("handler") or ep.get("name") or "")
            for tok in re.split(r"[.:/]", h):
                if meaningful(tok):
                    seeds.add(tok)
        if meaningful(route_norm.strip("/")):
            seeds.add(route_norm)
    else:
        short_name = target.rsplit(".", 1)[-1].strip()
        symbols = _mapping(m.get("symbols"))
        sym_hits = list(_rows(symbols.get(target), "file"))
        all_short_candidates = list(_rows(symbols.get(short_name), "file")) if short_name else []
        if not sym_hits and short_name and short_name != target:
            candidates = all_short_candidates
            sym_hits = [row for row in candidates if row.get("fqn") == target]
            if not sym_hits:
                sym_hits = [row for row in candidates if not row.get("fqn")]
            qualified_mismatch = bool(candidates and not sym_hits)
        res["defined_in"] = [d["file"] for d in sym_hits]
        distinct_def_files = sorted(set(res["defined_in"]))
        if len(distinct_def_files) > 1:
            blind_spots.append(_blind_spot(
                "ambiguous_symbol",
                f"符号 `{target}` 在 {len(distinct_def_files)} 个文件中存在同名定义（{', '.join(distinct_def_files[:5])}），静态反查可能混淆同名符号",
                distinct_def_files[0],
                "medium",
            ))
        elif qualified_mismatch:
            cand_files = sorted({d["file"] for d in all_short_candidates})
            blind_spots.append(_blind_spot(
                "ambiguous_symbol",
                f"限定符号 `{target}` 未精确匹配，但同名短符号 `{short_name}` 存在于 {', '.join(cand_files[:5])}",
                cand_files[0] if cand_files else target,
                "medium",
            ))
        seeds = {target}
        if len(short_name) >= 3:
            seeds.add(short_name)
        up = target.upper()
        table_files = _mapping(m.get("tables")).get(up)
        if isinstance(table_files, list):
            is_table_target = True
            res["table_users"] = [f for f in table_files if isinstance(f, str)]
            for f in res["table_users"]:
                seeds |= _names_defined_in(m, f)
        elif target.lower().startswith(("t_", "tbl_")):
            is_table_target = True
    texts = {}
    for p in iter_files(root):
        if p.suffix.lower() in SOURCE_SUFFIXES:
            t = read_text(p)
            if t:
                texts[rel(root, p)] = _strip_comment_lines(t)
    if not is_file and not is_route_target and not res["defined_in"] and not qualified_mismatch:
        short_name = target.rsplit(".", 1)[-1].strip()
        if short_name:
            def_rx = re.compile(
                r"\b(?:func\s+(?:\([^)]*\)\s*)?|def\s+|class\s+|type\s+|interface\s+)"
                + re.escape(short_name)
                + r"(?!\w)"
            )
            found_defs = [rp for rp, txt in texts.items()
                          if any(def_rx.search(line) for line in txt.splitlines() if not line.lstrip().startswith(("#", "//")))]
            if found_defs:
                res["defined_in"] = sorted(found_defs)
                if len(found_defs) > 1:
                    blind_spots.append(_blind_spot(
                        "ambiguous_symbol",
                        f"短符号 `{short_name}` 在 {len(found_defs)} 个文件中存在定义（{', '.join(sorted(found_defs)[:5])}），存在多义引用风险",
                        sorted(found_defs)[0],
                        "medium",
                    ))
                for df in found_defs:
                    seeds |= _names_defined_in(m, df)
    if not is_file and not res["defined_in"] and not res["table_users"]:
        blind_spots.append(_blind_spot(
            "unindexed_target",
            f"未在静态符号表或数据表索引中找到 `{target}` 的明确定义，反查仅基于字面匹配且可能存在漏报",
            target,
            "medium",
        ))
    reached: dict[str, dict] = {}
    known_files = set(res["defined_in"]) | set(res["table_users"])
    frontier = {n for n in seeds if meaningful(n) or n.startswith("/")}
    seen_names: set[str] = set()
    for level in range(1, depth + 1):
        names = frontier - seen_names
        if not names:
            break
        seen_names |= names
        rx = re.compile(r"(?<!\w)(%s)(?!\w)" % "|".join(re.escape(n) for n in sorted(names)))
        nxt: set[str] = set()
        for rp, text in texts.items():
            if rp in known_files or rp in reached:
                continue
            lines = [i for i, l in enumerate(text.splitlines(), 1) if rx.search(l)]
            if not lines:
                continue
            via = sorted(set(rx.findall(text)))[:4]
            reached[rp] = {"file": rp, "level": level, "via": via, "lines": lines[:8]}
            nxt |= _names_defined_in(m, rp)
        frontier = nxt

    remaining_names = frontier - seen_names
    if remaining_names:
        rem_rx = re.compile(r"(?<!\w)(%s)(?!\w)" % "|".join(re.escape(n) for n in sorted(remaining_names)))
        unreached_hits = [rp for rp, text in texts.items() if rp not in known_files and rp not in reached and rem_rx.search(text)]
        if unreached_hits:
            blind_spots.append(_blind_spot(
                "depth_truncated",
                f"反向影响追踪达到最大深度 ({depth})，仍有至少 {len(unreached_hits)} 个更上游文件（如 {', '.join(sorted(unreached_hits)[:3])}）未继续展开",
                sorted(unreached_hits)[0],
                "high",
            ))

    sorted_reached = sorted(reached.values(), key=lambda r: (r["level"], r["file"]))
    if len(sorted_reached) > limit:
        blind_spots.append(_blind_spot(
            "limit_truncated",
            f"受影响引用文件共 {len(sorted_reached)} 个，超过返回上限 ({limit})，已截断 {len(sorted_reached) - limit} 个文件",
            target,
            "high",
        ))
    res["referenced_by"] = sorted_reached[:limit]
    files = set(reached) | known_files
    entries = list(_rows(m.get("endpoints"), "file")) + list(_rows(m.get("entrypoints"), "file"))
    from .graph import Graph, graph_path
    if graph_path(root).exists():
        graph = Graph(root)
        try:
            for node in graph.nodes("ep"):
                data = node.get("data") or {}
                trigger = node.get("name", "")
                method, _, path = trigger.partition(" ")
                entries.append(dict(
                    node,
                    kind=data.get("entry_kind", "entrypoint"),
                    method=data.get("method", method if path else ""),
                    path=data.get("path", path),
                    name=data.get("handler", trigger),
                ))
        finally:
            graph.db.close()
    unique = {}
    for e in entries:
        if e.get("file") not in files:
            continue
        ep = {
            "kind": e.get("kind", "http"),
            "method": e.get("method", ""),
            "path": e.get("path", ""),
            "name": e.get("name") or e.get("handler") or e.get("class") or "",
            "file": e["file"],
            "line": e.get("line", 0),
        }
        key = (ep["file"], ep["line"], ep["method"], ep["path"] or ep["name"])
        unique.setdefault(key, ep)
    all_eps = list(unique.values())
    all_jobs = [j for j in _rows(m.get("jobs"), "file") if j["file"] in files]
    all_listeners = [j for j in _rows(m.get("listeners"), "file") if j["file"] in files]
    if len(all_eps) > limit or len(all_jobs) > limit or len(all_listeners) > limit:
        blind_spots.append(_blind_spot(
            "limit_truncated",
            f"受影响入口/定时任务/监听数量超过上限 ({limit})，结果已被截断",
            target,
            "high",
        ))
    res["entrypoints_in_referrers"] = all_eps[:limit]
    res["jobs_in_referrers"] = all_jobs[:limit]
    res["listeners_in_referrers"] = all_listeners[:limit]

    # Scan relevant files (and repo-wide dynamic SQL when analyzing a table/schema target) for static blind spots.
    scan_dyn_files = sorted(texts.keys()) if is_table_target else sorted(files)
    dyn_sql_hits = 0
    for rp in scan_dyn_files:
        text = texts.get(rp)
        if not text:
            continue
        is_xml = rp.lower().endswith(".xml")
        for idx, ln in enumerate(text.splitlines(), 1):
            stripped = ln.lstrip()
            if stripped.startswith(("#", "//", "--", "/*")):
                continue
            if dyn_sql_hits < 12 and (_DYN_SQL_RE.search(ln) or (is_xml and _MYBATIS_DYN_INTERP_RE.search(ln))):
                scope_note = "（同仓动态 SQL 可能在运行期读写该表）" if (is_table_target and rp not in files) else ""
                blind_spots.append(_blind_spot(
                    "dynamic_sql",
                    f"检测到动态拼接 SQL 或变量插值 `{stripped[:70]}`{scope_note}，静态分析无法穿透真实表/字段影响",
                    f"{rp}:{idx}",
                    "high",
                ))
                dyn_sql_hits += 1
                break
            if rp in files:
                mp = _STORED_PROC_RE.search(ln)
                if mp:
                    blind_spots.append(_blind_spot(
                        "stored_procedure",
                        f"调用存储过程 `{mp.group(1)}()`，过程内部表读写静态不可见",
                        f"{rp}:{idx}",
                        "high",
                    ))
                    break

    refl_hits = 0
    for rp in sorted(files):
        text = texts.get(rp)
        if not text:
            continue
        for idx, ln in enumerate(text.splitlines(), 1):
            stripped = ln.lstrip()
            if stripped.startswith(("#", "//", "--", "/*")):
                continue
            rm = _REFLECTION_RE.search(ln)
            if rm and refl_hits < 12:
                expr = rm.group(0).strip().rstrip("(")
                blind_spots.append(_blind_spot(
                    "reflection_or_dynamic_call",
                    f"相关文件存在反射或动态调用 `{expr}`，可能包含静态反查无法穿透的隐式引用",
                    f"{rp}:{idx}",
                    "high",
                ))
                refl_hits += 1
                break

    blind_spots.extend(_flow_blind_spots(root, files, target))
    res["blind_spots"] = _dedupe_blind_spots(blind_spots)
    return res
