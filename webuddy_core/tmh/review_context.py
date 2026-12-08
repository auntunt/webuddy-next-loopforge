"""Pure-SQLite <200ms review-context builder for PR/diff code review.

Queries `.tmh/cache/graph.db` directly (never triggering a full repository re-scan)
and pairs graph neighbourhood traversal with deterministic 0-token pitfall checks
and 14K-char semantic connected-component batching.
"""
from __future__ import annotations

import os
import re
import time
from collections import defaultdict, deque
from pathlib import Path

from . import scanner
from .fsutil import git_changed_files
from .graph import Graph, graph_path

_DDL_HEAD_RX = re.compile(
    r"CREATE\s+(?:OR\s+REPLACE\s+)?(?:TEMPORARY\s+|TEMP\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?"
    r"(?:(?:`[^`]+`|\[[^\]]+\]|\"[^\"]+\"|\w+)\.)?"
    r"(`[^`]+`|\[[^\]]+\]|\"[^\"]+\"|\w+)\s*\(",
    re.I,
)
_SQL_COL_KW = {
    "PRIMARY", "UNIQUE", "KEY", "INDEX", "CONSTRAINT", "FOREIGN", "CHECK", "FULLTEXT", "SPATIAL",
}
_CODE_EXTS = {
    ".py", ".go", ".java", ".kt", ".kts", ".scala", ".js", ".ts", ".jsx", ".tsx",
    ".mjs", ".cjs", ".cs", ".vb", ".rs", ".rb", ".php", ".sql", ".xml", ".yml", ".yaml",
}


def _norm_rel(path: str) -> str:
    s = (path or "").replace("\\", "/").strip()
    while s.startswith("./"):
        s = s[2:]
    return s


def _strip_ident(raw: str) -> str:
    s = raw.strip()
    if len(s) >= 2 and ((s[0] == "`" and s[-1] == "`") or (s[0] == '"' and s[-1] == '"') or (s[0] == "[" and s[-1] == "]")):
        return s[1:-1]
    return s


def _split_top_level_commas(body: str) -> list[str]:
    parts: list[str] = []
    cur: list[str] = []
    depth = 0
    in_sq = False
    in_dq = False
    prev = ""
    for ch in body:
        if ch == "'" and not in_dq and prev != "\\":
            in_sq = not in_sq
        elif ch == '"' and not in_sq and prev != "\\":
            in_dq = not in_dq
        elif not in_sq and not in_dq:
            if ch == "(":
                depth += 1
            elif ch == ")" and depth > 0:
                depth -= 1
            elif ch == "," and depth == 0:
                parts.append("".join(cur))
                cur = []
                prev = ch
                continue
        cur.append(ch)
        prev = ch
    if cur:
        parts.append("".join(cur))
    return parts


def _extract_ddl_blocks(sql_text: str, wanted_ci: set[str]) -> list[dict]:
    """Extract CREATE TABLE DDL summaries for tables matching `wanted_ci`."""
    results: list[dict] = []
    seen: set[str] = set()
    for m in _DDL_HEAD_RX.finditer(sql_text):
        tname = _strip_ident(m.group(1))
        if tname.casefold() not in wanted_ci:
            continue
        open_idx = m.end() - 1
        depth = 0
        in_sq = False
        in_dq = False
        in_line_comment = False
        in_block_comment = False
        end_idx = -1
        i = open_idx
        n = len(sql_text)
        while i < n:
            ch = sql_text[i]
            nxt = sql_text[i + 1] if i + 1 < n else ""
            if in_line_comment:
                if ch == "\n":
                    in_line_comment = False
            elif in_block_comment:
                if ch == "*" and nxt == "/":
                    in_block_comment = False
                    i += 1
            elif in_sq:
                if ch == "'" and (i == 0 or sql_text[i - 1] != "\\"):
                    in_sq = False
            elif in_dq:
                if ch == '"' and (i == 0 or sql_text[i - 1] != "\\"):
                    in_dq = False
            else:
                if ch == "-" and nxt == "-":
                    in_line_comment = True
                    i += 1
                elif ch == "/" and nxt == "*":
                    in_block_comment = True
                    i += 1
                elif ch == "'":
                    in_sq = True
                elif ch == '"':
                    in_dq = True
                elif ch == "(":
                    depth += 1
                elif ch == ")":
                    depth -= 1
                    if depth == 0:
                        end_idx = i
                        break
            i += 1
        if end_idx <= open_idx:
            continue
        body = sql_text[open_idx + 1:end_idx]
        cols: list[dict] = []
        constraints: list[str] = []
        for raw_item in _split_top_level_commas(body):
            item = re.sub(r"--[^\n]*", "", raw_item).strip()
            item = re.sub(r"/\*[\s\S]*?\*/", "", item).strip()
            if not item:
                continue
            first = item.split(None, 1)[0].upper()
            if first in _SQL_COL_KW:
                constraints.append(" ".join(item.split())[:180])
            else:
                tokens = item.split()
                cname = _strip_ident(tokens[0])
                ctype = tokens[1] if len(tokens) > 1 else ""
                cols.append({"name": cname, "type": ctype, "definition": " ".join(tokens)[:140]})
        if tname.casefold() not in seen:
            seen.add(tname.casefold())
            results.append({
                "table": tname,
                "columns": cols,
                "constraints": constraints,
                "ddl": sql_text[m.start():end_idx + 1][:2400],
            })
    return results


def _fetch_nodes_by_files(g: Graph, files: list[str]) -> list[dict]:
    if not files:
        return []
    out: list[dict] = []
    for i in range(0, len(files), 400):
        chunk = files[i:i + 400]
        ph = ",".join("?" for _ in chunk)
        rows = g.db.execute(f"SELECT * FROM nodes WHERE file IN ({ph}) ORDER BY file, line, id", chunk).fetchall()
        out.extend(g._node(r) for r in rows)
    return out


def _fetch_nodes_by_ids(g: Graph, ids: set[str]) -> dict[str, dict]:
    if not ids:
        return {}
    id_list = sorted(ids)
    out: dict[str, dict] = {}
    for i in range(0, len(id_list), 400):
        chunk = id_list[i:i + 400]
        ph = ",".join("?" for _ in chunk)
        for r in g.db.execute(f"SELECT * FROM nodes WHERE id IN ({ph})", chunk):
            n = g._node(r)
            out[n["id"]] = n
    return out


def _fetch_edges_by_files(g: Graph, files: list[str]) -> list[dict]:
    if not files:
        return []
    out: list[dict] = []
    for i in range(0, len(files), 400):
        chunk = files[i:i + 400]
        ph = ",".join("?" for _ in chunk)
        rows = g.db.execute(f"SELECT src, dst, kind, op, file, line FROM edges WHERE file IN ({ph})", chunk).fetchall()
        out.extend(dict(r) for r in rows)
    return out


def _bfs_edges(
    g: Graph,
    seeds: set[str],
    direction: str,
    hops: int,
    max_nodes: int = 250,
) -> dict[str, dict]:
    """Bounded SQLite BFS (`upstream` follows dst->src, `downstream` follows src->dst)."""
    visited: dict[str, dict] = {}
    if not seeds:
        return visited
    frontier: deque[tuple[str, int]] = deque((nid, 0) for nid in sorted(seeds))
    seen_ids: set[str] = set(seeds)
    col_match = "dst" if direction == "upstream" else "src"
    col_next = "src" if direction == "upstream" else "dst"

    while frontier and len(visited) < max_nodes:
        batch_ids: list[str] = []
        batch_hops: dict[str, int] = {}
        while frontier and len(batch_ids) < 200:
            nid, depth = frontier.popleft()
            if depth >= hops:
                continue
            batch_ids.append(nid)
            batch_hops[nid] = depth
        if not batch_ids:
            break
        ph = ",".join("?" for _ in batch_ids)
        rows = g.db.execute(
            f"SELECT src, dst, kind, op, file, line FROM edges WHERE {col_match} IN ({ph})",
            batch_ids,
        ).fetchall()
        for r in rows:
            cur_id = r[col_match]
            nxt_id = r[col_next]
            depth = batch_hops[cur_id] + 1
            if nxt_id in seeds:
                continue
            if nxt_id not in visited or depth < visited[nxt_id]["hop"]:
                visited[nxt_id] = {
                    "id": nxt_id,
                    "hop": depth,
                    "viaKind": r["kind"] or "",
                    "viaOp": r["op"] or "",
                    "edgeFile": r["file"] or "",
                    "edgeLine": r["line"] or 0,
                }
            if nxt_id not in seen_ids and len(visited) < max_nodes:
                seen_ids.add(nxt_id)
                # Stop upstream expansion past table hubs unless the table itself was a seed.
                if not (direction == "upstream" and nxt_id.startswith("tbl:")):
                    frontier.append((nxt_id, depth))
    return visited


def _file_char_estimate(root: Path, rel: str, source_sizes: dict[str, int], sym_count: int) -> int:
    if rel in source_sizes:
        size = source_sizes[rel]
    else:
        p = root / rel
        try:
            size = p.lstat().st_size if p.is_file() and not p.is_symlink() else 0
        except OSError:
            size = 0
    return max(200, min(int(size), 12000) + sym_count * 90)


def _pack_semantic_batches(
    root: Path,
    files: list[str],
    diff_symbols: dict[str, list[dict]],
    file_flows: dict[str, set[str]],
    file_tables: dict[str, set[str]],
    file_neighbors: dict[str, set[str]],
    source_sizes: dict[str, int],
    max_batch_chars: int,
) -> list[dict]:
    """Group changed files into connected components and pack under `max_batch_chars`."""
    if not files:
        return []
    parent = {f: f for f in files}

    def find(x: str) -> str:
        while parent[x] != x:
            parent[x] = parent[parent[x]]
            x = parent[x]
        return x

    def union(a: str, b: str) -> None:
        ra, rb = find(a), find(b)
        if ra != rb:
            if ra < rb:
                parent[rb] = ra
            else:
                parent[ra] = rb

    file_set = set(files)
    # Connect files sharing direct graph edges, flows, or tables.
    for f, nbrs in file_neighbors.items():
        if f not in file_set:
            continue
        for nf in nbrs:
            if nf in file_set:
                union(f, nf)

    for bucket_map in (file_flows, file_tables):
        owners: dict[str, list[str]] = defaultdict(list)
        for f, items in bucket_map.items():
            for item in items:
                owners[item].append(f)
        for flist in owners.values():
            head = flist[0]
            for other in flist[1:]:
                union(head, other)

    comps: dict[str, list[str]] = defaultdict(list)
    for f in files:
        comps[find(f)].append(f)
    ordered_comps = [sorted(c) for _, c in sorted(comps.items(), key=lambda kv: kv[0])]

    est_cache = {
        f: _file_char_estimate(root, f, source_sizes, len(diff_symbols.get(f, [])))
        for f in files
    }

    # Split any oversized connected component so batches honor max_batch_chars,
    # then merge tiny components only if they stay well inside max_batch_chars.
    chunks: list[list[str]] = []
    for comp in ordered_comps:
        comp_cost = sum(est_cache[f] for f in comp)
        if comp_cost <= max_batch_chars or len(comp) == 1:
            chunks.append(comp)
            continue
        cur: list[str] = []
        cur_cost = 0
        for f in comp:
            fcost = est_cache[f]
            if cur and cur_cost + fcost > max_batch_chars:
                chunks.append(cur)
                cur = [f]
                cur_cost = fcost
            else:
                cur.append(f)
                cur_cost += fcost
        if cur:
            chunks.append(cur)

    packed: list[list[str]] = []
    cur_files: list[str] = []
    cur_chars = 0
    for chunk in chunks:
        ccost = sum(est_cache[f] for f in chunk)
        if cur_files and cur_chars + ccost > max_batch_chars:
            packed.append(cur_files)
            cur_files = list(chunk)
            cur_chars = ccost
        else:
            cur_files.extend(chunk)
            cur_chars += ccost
    if cur_files:
        packed.append(cur_files)

    batches: list[dict] = []
    for idx, bfiles in enumerate(packed, 1):
        est = sum(est_cache[f] for f in bfiles)
        syms = [s["name"] for f in bfiles for s in diff_symbols.get(f, [])][:40]
        flows = sorted({fl for f in bfiles for fl in file_flows.get(f, set())})
        tables = sorted({tb for f in bfiles for tb in file_tables.get(f, set())})
        batches.append({
            "batchId": f"batch-{idx}",
            "files": bfiles,
            "symbolCount": sum(len(diff_symbols.get(f, [])) for f in bfiles),
            "symbols": syms,
            "flows": flows,
            "tables": tables,
            "estimatedChars": est,
            "oversized": est > max_batch_chars,
        })
    return batches


def build_review_context(
    root: Path,
    changed_files: list[str] | None = None,
    base_ref: str | None = None,
    max_batch_chars: int = 14000,
    hops: int = 2,
) -> dict:
    """Build deterministic SQLite-backed PR/diff review context in <200ms."""
    t0 = time.perf_counter()
    root = Path(root).resolve()
    hops = max(1, min(int(hops), 5))
    max_batch_chars = max(1000, int(max_batch_chars))

    blind_spots: list[dict] = []
    if changed_files is not None:
        files = sorted({_norm_rel(f) for f in changed_files if _norm_rel(f)})
    else:
        detected = git_changed_files(root, base_ref)
        if detected is None:
            files = []
            blind_spots.append({
                "code": "git_diff_unavailable",
                "message": "无法获取 git diff 变更文件列表，请显式传入 --changed-files 或检查 Git 历史。",
            })
        else:
            files = sorted({_norm_rel(f) for f in detected if _norm_rel(f)})

    pitfalls = scanner.check_pitfalls(root, only_files=files) if files else []

    if not graph_path(root).is_file():
        blind_spots.append({
            "code": "missing_graph",
            "message": "graph.db 未构建，仅输出 0-Token 踩坑检查与文件分批；运行 tmh kb build 后可获取调用链与状态机上下文。",
            "files": files,
        })
        batches = _pack_semantic_batches(root, files, {}, {}, {}, {}, {}, max_batch_chars)
        elapsed_ms = round((time.perf_counter() - t0) * 1000, 2)
        return {
            "repoPath": str(root),
            "baseRef": base_ref or "",
            "graphAvailable": False,
            "elapsedMs": elapsed_ms,
            "changedFiles": files,
            "diffSymbolIndex": {},
            "upstream": [],
            "downstream": [],
            "affectedFlows": [],
            "affectedTables": [],
            "statecharts": [],
            "ddl": [],
            "pitfallChecks": pitfalls,
            "blindSpots": blind_spots,
            "batches": batches,
            "coverageSummary": {
                "changedFilesTotal": len(files),
                "indexedFilesCount": 0,
                "unindexedFilesCount": len(files),
                "symbolCount": 0,
                "upstreamCount": 0,
                "downstreamCount": 0,
                "affectedFlowsCount": 0,
                "affectedTablesCount": 0,
                "statechartCount": 0,
                "pitfallCount": len(pitfalls),
                "batchCount": len(batches),
            },
        }

    g = Graph(root)
    try:
        meta = g.meta()
        raw_nodes = _fetch_nodes_by_files(g, files)
        file_edges = _fetch_edges_by_files(g, files)

        diff_symbol_index: dict[str, list[dict]] = {f: [] for f in files}
        seed_ids: set[str] = set()
        id_to_file: dict[str, str] = {}
        for n in raw_nodes:
            f = n.get("file") or ""
            seed_ids.add(n["id"])
            if f:
                id_to_file[n["id"]] = f
            if f in diff_symbol_index:
                diff_symbol_index[f].append({
                    "id": n["id"],
                    "kind": n["kind"],
                    "name": n["name"],
                    "label": n["label"] or n["name"],
                    "line": n["line"] or 0,
                    "endLine": n["end_line"] or n["line"] or 0,
                    "domain": n.get("domain") or "",
                    "module": n.get("module") or "",
                })
        for e in file_edges:
            if e.get("src"):
                seed_ids.add(e["src"])
                if e.get("file"):
                    id_to_file.setdefault(e["src"], e["file"])
            if e.get("dst"):
                seed_ids.add(e["dst"])

        up_meta = _bfs_edges(g, seed_ids, "upstream", hops)
        down_meta = _bfs_edges(g, seed_ids, "downstream", hops)
        all_ids = seed_ids | set(up_meta) | set(down_meta)
        node_map = _fetch_nodes_by_ids(g, all_ids)
        # Preserve any seed file info from nodes table.
        for nid, n in node_map.items():
            if n.get("file"):
                id_to_file.setdefault(nid, n["file"])

        def _format_hop_list(hop_map: dict[str, dict]) -> list[dict]:
            items: list[dict] = []
            for nid, hm in hop_map.items():
                n = node_map.get(nid)
                if not n:
                    continue
                items.append({
                    "id": nid,
                    "kind": n["kind"],
                    "name": n["name"],
                    "label": n["label"] or n["name"],
                    "file": n.get("file") or "",
                    "line": n.get("line") or 0,
                    "domain": n.get("domain") or "",
                    "hop": hm["hop"],
                    "viaKind": hm["viaKind"],
                    "viaOp": hm["viaOp"],
                    "edgeFile": hm["edgeFile"],
                    "edgeLine": hm["edgeLine"],
                })
            items.sort(key=lambda x: (x["hop"], x["kind"], x["file"], x["line"], x["id"]))
            return items

        upstream = _format_hop_list(up_meta)
        downstream = _format_hop_list(down_meta)

        # Resolve flow/table/file associations for context + semantic batching.
        file_flows: dict[str, set[str]] = defaultdict(set)
        file_tables: dict[str, set[str]] = defaultdict(set)
        file_neighbors: dict[str, set[str]] = defaultdict(set)

        if all_ids:
            id_list = sorted(all_ids)
            for i in range(0, len(id_list), 400):
                chunk = id_list[i:i + 400]
                ph = ",".join("?" for _ in chunk)
                edge_rows = g.db.execute(
                    f"SELECT src, dst, kind, file FROM edges WHERE src IN ({ph}) OR dst IN ({ph})",
                    chunk + chunk,
                ).fetchall()
                for er in edge_rows:
                    src, dst = er["src"], er["dst"]
                    f_src = node_map.get(src, {}).get("file") or id_to_file.get(src, "")
                    f_dst = node_map.get(dst, {}).get("file") or id_to_file.get(dst, "")
                    if f_src and f_dst and f_src != f_dst:
                        file_neighbors[f_src].add(f_dst)
                        file_neighbors[f_dst].add(f_src)
                    for end_id in (src, dst):
                        if end_id.startswith("flow:"):
                            if f_src in diff_symbol_index:
                                file_flows[f_src].add(end_id)
                            if f_dst in diff_symbol_index:
                                file_flows[f_dst].add(end_id)
                        elif end_id.startswith("tbl:"):
                            tname = node_map.get(end_id, {}).get("name") or end_id[4:]
                            if f_src in diff_symbol_index:
                                file_tables[f_src].add(tname)
                            if f_dst in diff_symbol_index:
                                file_tables[f_dst].add(tname)

        # Seed direct flow / tbl nodes defined inside changed files.
        for nid in seed_ids:
            n = node_map.get(nid)
            if not n:
                continue
            nf = n.get("file") or id_to_file.get(nid, "")
            if nf in diff_symbol_index:
                if n["kind"] == "flow":
                    file_flows[nf].add(nid)
                elif n["kind"] == "tbl":
                    file_tables[nf].add(n["name"])

        affected_flows: list[dict] = []
        affected_tables: list[dict] = []
        flow_ids_seen: set[str] = set()
        table_names_ci: set[str] = set()
        for nid, n in sorted(node_map.items()):
            if n["kind"] == "flow":
                flow_ids_seen.add(nid)
                fbs = n["data"].get("blind_spots") or []
                affected_flows.append({
                    "id": nid,
                    "name": n["name"],
                    "trigger": n["data"].get("trigger") or "",
                    "entryKind": n["data"].get("entry_kind") or "",
                    "file": n.get("file") or "",
                    "line": n.get("line") or 0,
                    "blindSpots": fbs,
                })
                for b in fbs:
                    blind_spots.append({"code": "flow_blind_spot", "flow": nid, "detail": b})
            elif n["kind"] == "tbl":
                tname = n["name"]
                table_names_ci.add(tname.casefold())
                affected_tables.append({
                    "id": nid,
                    "name": tname,
                    "kind": n["data"].get("kind_") or "table",
                    "entity": n["data"].get("entity") or "",
                    "entityFile": n["data"].get("entity_file") or "",
                    "sqlType": n["data"].get("sql_type") or "",
                })

        # Statecharts linked to affected tables or affected flows.
        sm_rows = [g._node(r) for r in g.db.execute("SELECT * FROM nodes WHERE kind='sm' ORDER BY id")]
        sm_touch_flows: dict[str, set[str]] = defaultdict(set)
        if sm_rows:
            for er in g.db.execute("SELECT src, dst FROM edges WHERE kind='touches'"):
                if er["dst"].startswith("sm:"):
                    sm_touch_flows[er["dst"]].add(er["src"])
        statecharts: list[dict] = []
        for sm in sm_rows:
            tbl_part = sm["name"].split(".", 1)[0].casefold()
            touched_by = sm_touch_flows.get(sm["id"], set())
            if tbl_part in table_names_ci or (touched_by & flow_ids_seen):
                statecharts.append({
                    "id": sm["id"],
                    "name": sm["name"],
                    "table": sm["name"].split(".", 1)[0],
                    "column": sm["name"].split(".", 1)[1] if "." in sm["name"] else "",
                    "states": sm["data"].get("states") or [],
                    "transitions": sm["data"].get("transitions") or [],
                })

        # Pure-SQLite DDL extraction for affected tables.
        ddl: list[dict] = []
        if table_names_ci:
            for srow in g.db.execute("SELECT path, content FROM sources WHERE path LIKE '%.sql'"):
                raw = srow["content"]
                if isinstance(raw, memoryview):
                    raw = bytes(raw)
                if isinstance(raw, bytes):
                    text = raw.decode("utf-8", errors="replace")
                else:
                    text = str(raw or "")
                for item in _extract_ddl_blocks(text, table_names_ci):
                    item["file"] = srow["path"]
                    ddl.append(item)

        # Source sizes from SQLite for fast batch character estimation.
        source_sizes: dict[str, int] = {}
        if files:
            for i in range(0, len(files), 400):
                chunk = files[i:i + 400]
                ph = ",".join("?" for _ in chunk)
                for r in g.db.execute(f"SELECT path, LENGTH(content) AS sz FROM sources WHERE path IN ({ph})", chunk):
                    source_sizes[r["path"]] = int(r["sz"] or 0)

        for bs in (meta.get("blind_spots") or []):
            blind_spots.append({"code": "repo_blind_spot", "detail": bs})

        indexed_count = 0
        unindexed_count = 0
        for f in files:
            has_syms = bool(diff_symbol_index.get(f))
            has_edges = any(e.get("file") == f for e in file_edges)
            if has_syms or has_edges:
                indexed_count += 1
            elif os.path.splitext(f)[1].lower() in _CODE_EXTS:
                unindexed_count += 1
                blind_spots.append({
                    "code": "unindexed_file",
                    "file": f,
                    "message": f"变更代码文件 {f} 尚未出现在 graph.db 索引中",
                })
            else:
                indexed_count += 1

        batches = _pack_semantic_batches(
            root,
            files,
            diff_symbol_index,
            file_flows,
            file_tables,
            file_neighbors,
            source_sizes,
            max_batch_chars,
        )
        symbol_count = sum(len(v) for v in diff_symbol_index.values())
        elapsed_ms = round((time.perf_counter() - t0) * 1000, 2)
        return {
            "repoPath": str(root),
            "baseRef": base_ref or "",
            "graphAvailable": True,
            "graphCommit": meta.get("commit", ""),
            "elapsedMs": elapsed_ms,
            "changedFiles": files,
            "diffSymbolIndex": diff_symbol_index,
            "upstream": upstream,
            "downstream": downstream,
            "affectedFlows": affected_flows,
            "affectedTables": affected_tables,
            "statecharts": statecharts,
            "ddl": ddl,
            "pitfallChecks": pitfalls,
            "blindSpots": blind_spots,
            "batches": batches,
            "coverageSummary": {
                "changedFilesTotal": len(files),
                "indexedFilesCount": indexed_count,
                "unindexedFilesCount": unindexed_count,
                "symbolCount": symbol_count,
                "upstreamCount": len(upstream),
                "downstreamCount": len(downstream),
                "affectedFlowsCount": len(affected_flows),
                "affectedTablesCount": len(affected_tables),
                "statechartCount": len(statecharts),
                "pitfallCount": len(pitfalls),
                "batchCount": len(batches),
            },
        }
    finally:
        g.db.close()
