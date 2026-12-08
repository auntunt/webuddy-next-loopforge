"""Project knowledge graph: the deterministic, incrementally rebuilt fact layer.

`build()` turns the project map, code index and traced business flows into one
graph stored in `.tmh/cache/graph.db` (SQLite):

  nodes  mod: module · file: source file · cls: class · fn: method · ep: entry
         (URL / job / listener) · tbl: table or procedure · flow: business flow ·
         dom: business domain · sm: state machine (table.column) · ext: side effect
  edges  contains · handles (ep→fn) · calls (fn→fn) · reads/writes (fn→tbl, op C/R/U/D/P)
         · effect (fn→ext) · step (flow→fn) · uses (flow→tbl) · in (flow/tbl→dom)
         · transition (flow→sm) · depends (mod→mod)

Every node carries a content hash (method body, class members, table DDL and SQL
touching it, …). Wiki pages record the hashes of the nodes they describe, so a
code change marks exactly the affected pages stale (see kb.py). Parsing is cached
per file (parsecache.py), so a rebuild after a small change only re-parses the
changed files; the graph itself is cheap to recompute in memory.
"""
from __future__ import annotations

import hashlib
import json
import os
import shutil
import tempfile
from contextlib import closing
import re
import sqlite3
import subprocess
from collections import Counter, defaultdict
from pathlib import Path

from . import domains as dommod, kb_structure
from .config import tmh_dir
from .fsutil import SOURCE_SUFFIXES, iter_files, open_db, read_text, rel
from .golang import biz_leaf

LAYER_WORDS = {"controller", "controllers", "service", "services", "impl", "web", "action", "actions", "dao", "daos", "mapper",
               "mappers", "repository", "repositories", "api", "job", "jobs", "task", "tasks", "entity", "entities", "model",
               "models", "domain", "dto", "vo", "po", "bo", "util", "utils", "common", "core", "config", "handler", "handlers",
               "listener", "listeners", "data", "biz", "manager", "facade", "provider", "rest", "endpoint", "servlet", "main",
               "java", "src", "com", "cn", "org", "net", "www", "app"}


def _safe_text(s):
    if isinstance(s, str) and re.search(r"[\ud800-\udfff]", s):
        return s.encode("utf-8", "replace").decode("utf-8")
    return s


def _h(*parts) -> str:
    h = hashlib.sha1()
    for p in parts:
        h.update(json.dumps(p, ensure_ascii=False, sort_keys=True, default=str).encode("utf-8", "backslashreplace"))
        h.update(b"\x00")
    return h.hexdigest()[:16]


def _norm_code(s: str) -> str:
    return " ".join((s or "").split())


def graph_path(root: Path) -> Path:
    return tmh_dir(root) / "cache" / "graph.db"


# ---- modules -----------------------------------------------------------
BUILD_FILES = ("pom.xml", "build.gradle", "build.gradle.kts")


def detect_modules(root: Path, files: list[str]) -> dict:
    """Map module dir ('' = repo root) -> info, from build files (Maven/Gradle module, .csproj)."""
    mods = {}
    for f in files:
        name = f.rsplit("/", 1)[-1]
        d = f.rsplit("/", 1)[0] if "/" in f else ""
        if name == "go.mod":
            mods[d] = {"dir": d, "build": f, "name": d.rsplit("/", 1)[-1] or root.name}
        elif name in BUILD_FILES or name.endswith((".csproj", ".vbproj")):
            mods[d] = {"dir": d, "build": f, "name": (name[:-7] if name.endswith((".csproj", ".vbproj")) else (d.rsplit("/", 1)[-1] or root.name))}
    mod_dirs = list(mods)
    if "" not in mods and (not mods or any(not module_of(path, mod_dirs) for path in files)):
        mods[""] = {"dir": "", "build": "", "name": root.name}
    return mods


def module_of(path: str, mod_dirs: list[str]) -> str:
    best = None
    for d in mod_dirs:
        if d == "" or path == d or path.startswith(d + "/"):
            if best is None or len(d) > len(best):
                best = d
    return best if best is not None else ""


def git_churn(root: Path, limit: int = 2000) -> Counter:
    try:
        out = subprocess.run(
            ["git", "-c", "core.quotepath=off", "log", "-n", str(limit), "--name-only", "--format="],
            cwd=root,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=60,
        )
    except (OSError, subprocess.SubprocessError):
        return Counter()
    return Counter(l.strip() for l in out.stdout.splitlines() if l.strip())


def business_key(cls_name: str, fqn: str, common_prefix: list[str]) -> str:
    segs = [s for s in fqn.split(".")[:-1]]
    segs = segs[len(common_prefix):] if segs[:len(common_prefix)] == common_prefix else segs
    segs = [s for s in segs if s.lower() not in LAYER_WORDS]
    if segs:
        return segs[-1].lower()
    base = re.sub(r"(Controller|Service|ServiceImpl|Impl|Action|Servlet|Job|Task|Listener|Handler|Facade|Api|Resource|Endpoint|Manager|Biz)$", "", cls_name)
    return base.lower() or cls_name.lower()


# ---- build ---------------------------------------------------------------
def build(root: Path, use_cache: bool = True, *, proposal_text: str | None = None, validate_only: bool = False) -> dict:
    from . import flow as flowmod, mapper, codeindex
    from .parsecache import ParseCache
    root = root.resolve()
    from . import index_source
    source_files = index_source.snapshot(root)
    original_digest = index_source.digest(source_files)
    proposal_path = ".tmh/knowledge/structure.json"
    if proposal_text is not None:
        source_files[proposal_path] = proposal_text.encode("utf-8", "backslashreplace")
    if validate_only:
        if proposal_path not in source_files:
            return {"structure_errors": [], "structure_duplicates": []}
        try:
            source_files[proposal_path].decode("utf-8")
        except UnicodeDecodeError:
            return {"structure_errors": ["structure.json：文件必须为 UTF-8"], "structure_duplicates": []}
    provenance = index_source.metadata(root, source_files)
    pc = ParseCache(root) if use_cache and not validate_only else None
    try:
        m = mapper.build_map(root, pc)
        idx = codeindex.build_index(root, pc)
        stats = {"parsed": pc.misses if pc else -1, "cached": pc.hits if pc else 0}
    finally:
        if pc:
            pc.close()
    fb = flowmod.FlowBuilder(root, m, idx)
    fdata = flowmod.build_flows(root, builder=fb)
    flows = fdata["flows"]

    files = [rel(root, p) for p in iter_files(root)]
    mods = detect_modules(root, files)
    mod_dirs = list(mods)
    churn = git_churn(root)

    nodes: dict[str, dict] = {}
    edges: list[tuple] = []

    def node(nid, kind, name, label="", file="", line=0, end=0, h="", **data):
        n = nodes.get(nid)
        if n is None:
            n = nodes[nid] = {"id": nid, "kind": kind, "name": name, "label": label or name, "file": file, "line": line, "end": end or line,
                              "domain": "", "module": "", "hash": h, "data": {}}
        n["data"].update({k: v for k, v in data.items() if v not in (None, "", [], {})})
        if h:
            n["hash"] = h
        return n

    def edge(src, dst, kind, op="", file="", line=0):
        edges.append((src, dst, kind, op, file, line))

    # modules and files
    line_count = {}
    for d, info in mods.items():
        node("mod:" + (d or "."), "mod", info["name"], info["name"], info["build"], 0)
    file_suffixes = SOURCE_SUFFIXES | {".xml", ".properties", ".yml", ".yaml", ".config"}
    for f in files:
        if Path(f).suffix.lower() not in file_suffixes:
            continue
        md = module_of(f, mod_dirs)
        n = node("file:" + f, "file", f.rsplit("/", 1)[-1], f, f, 1)
        n["module"] = md or "."
        if f.endswith(".py"):
            diagnostics = [d for d in idx.get("diagnostics", []) if d["file"] == f]
            n["data"].update(analysis_status="unknown" if diagnostics else "parsed", diagnostics=diagnostics,
                              analysis_scope="Python AST 静态索引；不执行项目代码")
        is_test = bool(re.search(r"(^|/)(src/test|[^/]*\.Tests?|test|tests)/|Tests?\.(java|cs)$|_test\.go$|(^|/)(test_[^/]+|[^/]+_test)\.py$", f))
        n["data"].update({"churn": churn.get(f, 0), "test": is_test} if churn.get(f) or is_test else {})
        edge("mod:" + (md or "."), "file:" + f, "contains")

    # classes and methods
    common = _common_package([c["fqn"] for cs in idx["classes"].values() for c in cs])
    flow_keys = set()
    for cname, cs in idx["classes"].items():
        for c in cs:
            cid = "cls:" + c["fqn"]
            members = sorted(c["methods"]) + sorted(c["fields"])
            layer = fb._layer(c)
            node(cid, "cls", c["name"], c["fqn"], c["file"], c["line"], h=_h(members, c["bases"], c["annos"]), layer=layer, kind_=c["kind"],
                 bases=c["bases"], comment=c.get("comment", ""), bkey=c.get("bkey") or business_key(c["name"], c["fqn"], common))
            edge("file:" + c["file"], cid, "contains")
            for b in c["bases"]:
                for bc in idx["classes"].get(b, []):
                    edge(cid, "cls:" + bc["fqn"], "extends")
            for mname, ms in c["methods"].items():
                mm = next((x for x in ms if "body" in x), ms[0])
                fid = "fn:%s.%s" % (fb._class_key(c), mname)
                body_lines = (mm.get("end_line", mm["line"]) - mm["line"] + 1) if "body" in mm else 0
                node(fid, "fn", mname, "%s.%s" % (c["name"], mname), mm["file"], mm["line"], mm.get("end_line", mm["line"]),
                     h=_h([_norm_code(x.get("body", "")) for x in ms], [sorted(x["params"].items()) for x in ms], mm.get("annos", "")),
                     cls=cid, layer=layer, comment=mm.get("comment", ""), lines=body_lines, overloads=len(ms) if len(ms) > 1 else None,
                     abstract=True if mm.get("abstract") else None, texts=_cjk_literals(mm.get("body", "")),
                     bkey=((biz_leaf(mm["file"].rsplit("/", 1)[0]) if "/" in mm["file"] else "")
                           or re.split(r"[_\-.]", mm["file"].rsplit("/", 1)[-1])[0].lower()) if c.get("kind") == "package" else None)
                edge(cid, fid, "contains")

    # per-method direct facts: calls, table access, rules, effects
    table_sql = defaultdict(list)
    for c in (c for cs in idx["classes"].values() for c in cs):
        for mname in c["methods"]:
            t = fb.trace(fb._class_key(c), mname, max_depth=0)
            if not t["nodes"]:
                continue
            by_id = {n["id"]: n for n in t["nodes"]}
            root_key = by_id[t["root"]]["key"] if t.get("root") else None
            if not root_key:
                continue
            src = "fn:" + root_key
            for e in t["edges"]:
                a, b = by_id[e["from"]], by_id[e["to"]]
                if b["layer"] == "table":
                    tid = "tbl:" + b["label"].rstrip("()")
                    node(tid, "tbl", b["label"].rstrip("()"), b["label"], kind_="procedure" if b["key"].startswith("P:") else "table")
                    edge("fn:" + a["key"], tid, "writes" if e.get("op") in ("C", "U", "D", "P") else "reads", e.get("op", "R"))
                else:
                    if ("fn:" + b["key"]) not in nodes:  # MyBatis statement without Java body
                        node("fn:" + b["key"], "fn", b["key"].split(".")[-1], b["key"], b["file"], b["line"], layer="dao", mapper=True)
                    edge("fn:" + a["key"], "fn:" + b["key"], "calls", file=a.get("file", ""), line=0)
            for op in t["data_ops"]:
                table_sql[op["table"]].append([op["via"], op["op"], op["sql"]])
            n = nodes.get(src)
            if n is not None:
                if t["rules"]:
                    n["data"]["rules"] = [{"if": r["condition"], "msg": r["message"] or r["exception"], "line": r["line"]} for r in t["rules"]][:12]
                for se in t["side_effects"]:
                    xid = "ext:" + se["kind"]
                    node(xid, "ext", se["kind"])
                    edge(src, xid, "effect", file=se["file"], line=se["line"])
                if t["transactions"]:
                    n["data"]["tx"] = True
                if t["unresolved"]:
                    n["data"]["unresolved"] = [u["call"] for u in t["unresolved"]][:8]

    # MyBatis statements: the SQL lives in XML, so it is part of the method's fingerprint
    for (ns, sid), info in fb.mybatis_sql.items():
        cls = fb._class(ns)
        fid = "fn:%s.%s" % (fb._class_key(cls) if cls else ns.split(".")[-1], sid)
        n = nodes.get(fid)
        if n is not None:
            n["hash"] = _h(n["hash"], _norm_code(info["sql"]))
            n["data"].update({"sql": info["sql"][:600], "sql_at": "%s:%d" % (info["file"], info["line"])})

    # tables: DDL + SQL fingerprint
    ddl = {}
    for o in m["db_objects"]:
        ddl.setdefault(o["name"], o)
    for e in m["entities"]:
        tid = "tbl:" + e["table"]
        node(tid, "tbl", e["table"], e["table"], kind_="table", entity=e["class"].split(".")[-1], entity_file=e["file"])
    for t in list(m["tables"]) + list(ddl):
        node("tbl:" + t, "tbl", t, t, kind_="table")
    for nid, n in nodes.items():
        if n["kind"] != "tbl":
            continue
        o = ddl.get(n["name"])
        text = ""
        if o:
            n["file"], n["line"] = o["file"], o["line"]
            text = _ddl_text(root / o["file"], o["line"])
            n["data"]["ddl"] = text[:1500]
            n["data"]["db_kind"] = o["kind"]
        n["data"]["files"] = m["tables"].get(n["name"], [])[:20]
        n["hash"] = _h(_norm_code(text), sorted({(v, o) for v, o, _ in table_sql.get(n["name"], [])}))

    for n in nodes.values():
        if n["kind"] == "tbl":
            n["data"]["source"] = kb_structure.PARSED

    # entries
    for f in flows:
        epid = "ep:" + f["trigger"]
        node(epid, "ep", f["trigger"], f["trigger"], f["file"], f["line"], h=_h(f["trigger"], f["handler"]), entry_kind=f["kind"], handler=f["handler"], source=kb_structure.PARSED,
             scope=f.get("scope"), limitations=f.get("limitations"), registration=f.get("registration"))
        edge(epid, "fn:" + f["handler"], "handles")

    # flows
    for f in flows:
        fid = "flow:" + f["id"]
        for step in f["nodes"]:
            if step.get("dispatch"):
                node("fn:" + step["key"], "fn", step["key"], step["label"], step["file"], step["line"],
                     layer=step["layer"], dispatch=True)
        steps = ["fn:" + n["key"] for n in f["nodes"] if n["layer"] != "table"]
        tabs = sorted(f["crud"])
        node(fid, "flow", f["name"] or f["trigger"], f["name"] or f["trigger"], f["file"], f["line"], trigger=f["trigger"], entry_kind=f["kind"],
             handler=f["handler"], source=kb_structure.PARSED, crud=f["crud"], rules=len(f["rules"]), states=len(f["states"]), effects=sorted({s["kind"] for s in f["side_effects"]}),
             unresolved=len(f["unresolved"]), steps=len(steps), scope=f.get("scope"), limitations=f.get("limitations"),
             registration=f.get("registration"), blind_spots=f.get("blind_spots"))
        edge(fid, "ep:" + f["trigger"], "entry")
        for s in steps:
            edge(fid, s, "step")
        for t, ops in f["crud"].items():
            edge(fid, "tbl:" + t, "uses", ops)
        nodes[fid]["hash"] = _h(f["trigger"], sorted(nodes[s]["hash"] for s in steps if s in nodes), f["crud"])
        flow_keys.add(fid)
    for sm in fdata["state_machines"]:
        sid = "sm:%s.%s" % (sm["table"], sm["column"])
        node(sid, "sm", "%s.%s" % (sm["table"], sm["column"]), h=_h(sm["transitions"]), states=sm["states"],
             transitions=[{"from": t["from"], "to": t["to"], "flow": t["flow"]} for t in sm["transitions"]])
        for fl in {t["flow"] for t in sm["transitions"]}:
            edge("flow:" + fl, sid, "transition")
        if "tbl:" + sm["table"] in nodes:
            edge("tbl:" + sm["table"], sid, "has_state")

    has_proposal = proposal_path in source_files
    errors, duplicates = [], []
    if has_proposal:
        previous = Graph(root) if proposal_text is None and graph_path(root).exists() else None
        try:
            text = source_files[proposal_path].decode("utf-8")
        except UnicodeDecodeError:
            errors.append("structure.json：文件必须为 UTF-8")
        else:
            declared, tables, errors, duplicates = kb_structure.validate(
                root, text, {n["name"] for n in nodes.values() if n["kind"] == "tbl"}, flows, source_files.keys() - {proposal_path}, previous,
                committed=proposal_text is None)
            if validate_only:
                return {"structure_errors": errors, "structure_duplicates": duplicates}
            if proposal_text is not None and errors:
                raise kb_structure.InvalidProposal(errors)
            for name, ref, code in tables:
                node("tbl:" + name, "tbl", name, file=ref["file"], line=ref["line"], end=ref["end"],
                     h=_h(code), source=kb_structure.MODEL, citations=[ref], kind_="table")
            for row, refs, code in declared:
                entry = refs[0]
                trigger, crud = row["trigger"], row["tables"]
                fid, eid = "flow:" + row["id"], "ep:" + trigger
                node(eid, "ep", trigger, file=entry["file"], line=entry["line"], end=entry["end"],
                     h=_h(trigger, code[0]), entry_kind=row["kind"], source=kb_structure.MODEL)
                node(fid, "flow", row["name"], file=entry["file"], line=entry["line"], end=entry["end"],
                     h=_h(code, [(r["file"], r["name"]) for r in refs], trigger, crud, row["name"], row["kind"]),
                     source=kb_structure.MODEL, citations=refs, entry_kind=row["kind"], trigger=trigger,
                     crud=crud, steps=len(refs)-1)
                edge(fid, eid, "entry")
                for table, ops in crud.items():
                    edge(fid, "tbl:" + table, "uses", ops)
                flows.append(dict(id=row["id"], kind=row["kind"], name=row["name"], name_source=kb_structure.MODEL, trigger=trigger,
                                  file=entry["file"], line=entry["line"], handler=entry["file"], crud=crud,
                                  source=kb_structure.MODEL, domain=row["domain"], citations=refs,
                                  nodes=[], edges=[], root=None, states=[], data_ops=[], transactions=[],
                                  rules=[], side_effects=[], unresolved=[]))
            fdata["matrix"] = flowmod.crud_matrix(flows)
        finally:
            if previous:
                previous.db.close()

    # fan-in / fan-out for code health
    fan_in, fan_out = Counter(), Counter()
    for s, d, k, *_ in edges:
        if k == "calls":
            fan_out[s] += 1
            fan_in[d] += 1
    for nid, n in nodes.items():
        if n["kind"] == "fn":
            if fan_in[nid]:
                n["data"]["fan_in"] = fan_in[nid]
            if fan_out[nid]:
                n["data"]["fan_out"] = fan_out[nid]
        if n["file"] and "file:" + n["file"] in nodes:
            n["module"] = nodes["file:" + n["file"]]["module"]

    # module dependencies (class-level calls across modules)
    mdeps = Counter()
    for s, d, k, *_ in edges:
        if k == "calls" and s in nodes and d in nodes:
            a, b = nodes[s]["module"], nodes[d]["module"]
            if a and b and a != b:
                mdeps[(a, b)] += 1
    for (a, b), c in mdeps.items():
        edge("mod:" + a, "mod:" + b, "depends", str(c))

    # domains (sticky assignment persisted in .tmh/knowledge/domains.json)
    from .kb import _Lock
    x = tmh_dir(root)
    with _Lock(x / "cache" / "kb.lock"), tempfile.TemporaryDirectory(dir=x) as directory:
        stage = Path(directory)
        staged_domains = dommod.domains_path(stage)
        live_domains = dommod.domains_path(root)
        if live_domains.exists():
            staged_domains.parent.mkdir(parents=True)
            shutil.copy2(live_domains, staged_domains)
        dres = dommod.assign(stage, flows, nodes, common)
        for did, d in dres["domains"].items():
            node("dom:" + did, "dom", d["title"], d["title"], h=_h(sorted(d["flows"]), sorted(d["tables"])), key=d.get("key", ""))
            for fl in d["flows"]:
                if "flow:" + fl in nodes:
                    nodes["flow:" + fl]["domain"] = did
                    edge("flow:" + fl, "dom:" + did, "in")
            for t in d["tables"]:
                if "tbl:" + t in nodes:
                    nodes["tbl:" + t]["domain"] = did
                    edge("tbl:" + t, "dom:" + did, "in")
        for nid, did in dres["code_domain"].items():
            if nid in nodes:
                nodes[nid]["domain"] = did

        for mid, n in nodes.items():
            if n["kind"] == "mod":
                d = mid[4:]
                mfiles = [x for x in nodes.values() if x["kind"] == "file" and x["module"] == d]
                n["data"].update({"files": len(mfiles), "tests": sum(1 for x in mfiles if x["data"].get("test"))})
                code = sorted((x["id"], x["hash"]) for x in nodes.values() if x["module"] == d and x["kind"] in ("cls", "fn"))
                n["hash"] = _h(code, sorted(x["id"] for x in mfiles), sorted(k for k in mdeps if d in k))

        diagnostics = idx.get("diagnostics", [])
        python_files = [f for f in files if f.endswith(".py")]
        failed_python = sorted({d["file"] for d in diagnostics})
        analysis = {"python": {"files": len(python_files), "parsed": len(python_files) - len(failed_python),
                               "unknown": failed_python}, "diagnostics": diagnostics}
        needed = not flows and any(Path(f).suffix.lower() in SOURCE_SUFFIXES for f in files) and (not has_proposal or bool(errors))
        _write_db(stage, nodes, edges, {"flows": len(flows), "structure_needed": needed,
                                      "analysis": analysis, "provenance": provenance,
                                      "blind_spots": fdata.get("blind_spots", []), **stats}, source_files)
        staged = tmh_dir(stage)
        m["provenance"] = provenance
        fdata["provenance"] = provenance
        (staged / "map.json").write_text(json.dumps(m, ensure_ascii=True), encoding="utf-8")
        (staged / "flows.json").write_text(json.dumps(fdata, ensure_ascii=True), encoding="utf-8")
        # Domain assignment above only touched the staged copy. Recheck the tree
        # after all serialization and before the first live file changes.
        if index_source.digest_root(root) != original_digest:
            raise ValueError("建图期间源码发生变化；旧索引保持，请重新构建")
        _publish(staged, x)
    cnt = Counter(n["kind"] for n in nodes.values())
    return {"nodes": len(nodes), "edges": len(edges), "kinds": dict(cnt), "domains": len(dres["domains"]), **stats,
            "structure_errors": errors, "structure_duplicates": duplicates,
            "map": m, "flows": fdata, "diagnostics": diagnostics, "analysis": analysis}


def _publish(staged: Path, live: Path) -> None:
    # Replace the DB last. A failed rename restores already-published JSON.
    published = []
    try:
        for relative in ("knowledge/domains.json", "map.json", "flows.json", "cache/graph.db"):
            dest = live / relative
            dest.parent.mkdir(parents=True, exist_ok=True)
            backup = None
            if dest.exists() and relative != "cache/graph.db":
                backup = staged / (dest.name + ".previous")
                shutil.copy2(dest, backup)
            if dest.is_file():
                shutil.copymode(dest, staged / relative)
            os.replace(staged / relative, dest)
            published.append((dest, backup))
    except BaseException:
        for dest, backup in reversed(published):
            if backup is None:
                dest.unlink(missing_ok=True)
            else:
                os.replace(backup, dest)
        raise


def _common_package(fqns: list[str]) -> list[str]:
    pk = [f.split(".")[:-1] for f in fqns if "." in f]
    if not pk:
        return []
    pre = pk[0]
    for p in pk[1:]:
        k = 0
        while k < len(pre) and k < len(p) and pre[k] == p[k]:
            k += 1
        pre = pre[:k]
    return pre


def _ddl_text(p: Path, line: int) -> str:
    text = read_text(p) or ""
    lines = text.splitlines()[max(0, line - 1):]
    out = []
    for l in lines[:120]:
        out.append(l)
        if l.rstrip().endswith(";") or l.strip() == "/" or l.strip().upper() == "GO":
            break
    return "\n".join(out)


_CJK_LIT = re.compile(r'"((?:[^"\\\n\u4e00-\u9fff]|\\.)*[\u4e00-\u9fff](?:[^"\\\n]|\\.)*)"')


def _cjk_literals(body: str, limit: int = 12) -> list:
    """Chinese string literals in a method (messages, labels, log text): the business words a requirement uses."""
    out = []
    for m in _CJK_LIT.finditer(body or ""):
        t = m.group(1).strip()
        if t and t not in out:
            out.append(t[:80])
        if len(out) >= limit:
            break
    return out or None


def _sensitive_source(path: str) -> bool:
    parts = path.lower().replace("\\", "/").split("/")
    name = parts[-1]
    return (name in {".env", "secrets.json", "credentials.json", "id_rsa", "id_ed25519", "id_ecdsa"}
            or name.startswith(".env.")
            or name.endswith((".key", ".pem", ".p12", ".pfx", ".crt", ".cer", ".jks", ".keystore"))
            or bool({"secrets", "credentials", ".ssh", ".git"}.intersection(parts)))


def _write_db(root: Path, nodes: dict, edges: list, meta: dict, sources=None) -> None:
    p = graph_path(root)
    p.parent.mkdir(parents=True, exist_ok=True)
    import uuid
    tmp = p.with_name(p.name + "." + uuid.uuid4().hex + ".tmp")
    try:
        with closing(open_db(tmp)) as db:
            db.executescript("""
            CREATE TABLE nodes(id TEXT PRIMARY KEY, kind TEXT, name TEXT, label TEXT, file TEXT, line INT, end_line INT,
                               domain TEXT, module TEXT, hash TEXT, data TEXT);
            CREATE TABLE edges(src TEXT, dst TEXT, kind TEXT, op TEXT, file TEXT, line INT);
            CREATE TABLE meta(k TEXT PRIMARY KEY, v TEXT);
            CREATE TABLE sources(path TEXT PRIMARY KEY, sha256 TEXT, content BLOB);
            """)
            fields = ("id", "kind", "name", "label", "file", "line", "end", "domain", "module", "hash")
            db.executemany("INSERT INTO nodes VALUES(?,?,?,?,?,?,?,?,?,?,?)",
                           (tuple(_safe_text(n[key]) for key in fields) + (json.dumps(n["data"], ensure_ascii=True),)
                            for n in nodes.values()))
            db.executemany("INSERT INTO edges VALUES(?,?,?,?,?,?)",
                           (tuple(_safe_text(value) for value in edge) for edge in dict.fromkeys(edges)))
            db.executescript(
                "CREATE INDEX e_src ON edges(src); CREATE INDEX e_dst ON edges(dst); "
                "CREATE INDEX n_kind ON nodes(kind); CREATE INDEX n_file ON nodes(file); "
                "CREATE INDEX e_file ON edges(file);"
            )
            db.executemany("INSERT INTO meta VALUES(?,?)",
                           ((_safe_text(k), json.dumps(v, ensure_ascii=True)) for k, v in meta.items()))
            db.executemany("INSERT INTO sources VALUES(?,?,?)", ((_safe_text(name), hashlib.sha256(content).hexdigest(), content)
                            for name, content in (sources or {}).items() if not _sensitive_source(name)))
            db.commit()
        os.replace(tmp, p)
    finally:
        for suffix in ("", "-journal", "-wal", "-shm"):
            tmp.with_name(tmp.name + suffix).unlink(missing_ok=True)


# ---- reading -------------------------------------------------------------
class Graph:
    """Read-only access to graph.db."""

    def __init__(self, root: Path):
        p = graph_path(root)
        if not p.exists():
            raise FileNotFoundError("还没有知识图谱，先运行 tmh kb build")
        self.root = Path(root)
        self.db = sqlite3.connect(p.resolve().as_uri()+"?mode=ro", uri=True)
        self.db.row_factory = sqlite3.Row
        self.db.create_function("tmh_casefold", 1, lambda s: s.casefold() if isinstance(s, str) else "")

    def __del__(self):
        try:
            self.db.close()
        except Exception:
            pass

    def _node(self, r) -> dict:
        d = dict(r)
        try:
            data = json.loads(d.get("data") or "{}")
        except (TypeError, ValueError, RecursionError):
            data = {}
        d["data"] = data if isinstance(data, dict) else {}
        d["name"] = d.get("name") or ""
        return d

    def node(self, nid: str) -> dict | None:
        r = self.db.execute("SELECT * FROM nodes WHERE id=?", (_safe_text(nid),)).fetchone()
        return self._node(r) if r else None

    def nodes(self, kind: str | None = None) -> list[dict]:
        q = "SELECT * FROM nodes" + (" WHERE kind=?" if kind else "")
        return [self._node(r) for r in self.db.execute(q, (_safe_text(kind),) if kind else ())]

    def out(self, nid: str, kind: str | None = None) -> list[dict]:
        q = "SELECT * FROM edges WHERE src=?" + (" AND kind=?" if kind else "")
        return [dict(r) for r in self.db.execute(q, (_safe_text(nid), _safe_text(kind)) if kind else (_safe_text(nid),))]

    def inn(self, nid: str, kind: str | None = None) -> list[dict]:
        q = "SELECT * FROM edges WHERE dst=?" + (" AND kind=?" if kind else "")
        return [dict(r) for r in self.db.execute(q, (_safe_text(nid), _safe_text(kind)) if kind else (_safe_text(nid),))]

    def hashes(self) -> dict:
        return {r[0]: r[1] for r in self.db.execute("SELECT id, hash FROM nodes")}

    def meta(self) -> dict:
        return {r[0]: json.loads(r[1]) for r in self.db.execute("SELECT k, v FROM meta")}

    def provenance(self):
        from .index_source import digest_root
        saved = self.meta().get('provenance')
        if not isinstance(saved, dict) or not saved.get("snapshot_sha256"):
            return {'source_version':'','index_status':'unverifiable','reason':'历史索引未记录来源'}
        current = digest_root(self.root)
        return dict(saved, index_status='current' if current==saved['snapshot_sha256'] else 'stale', current_snapshot_sha256=current)

    def source_bytes(self, path):
        if not self.meta().get('provenance'):
            raise ValueError('历史索引未记录固定源码，不能读取当前工作树代替')
        row = self.db.execute('SELECT sha256,content FROM sources WHERE path=?',(_safe_text(path),)).fetchone()
        if row is None:
            raise FileNotFoundError('索引未保存此源码')
        content = bytes(row['content'])
        if hashlib.sha256(content).hexdigest()!=row['sha256']:
            raise ValueError('固定源码摘要不匹配')
        return content

    def find(self, text: str, limit: int = 20) -> list[dict]:
        try:
            limit = max(1, min(int(limit), 1000))
        except (ValueError, TypeError, OverflowError):
            limit = 20
        if not isinstance(text, str) or len(text) > 500:
            return []
        text = _safe_text(text)
        like = "%" + text.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_") + "%"
        rows = self.db.execute(r"""
            SELECT * FROM nodes
            WHERE id=? OR tmh_casefold(name)=? OR name LIKE ? ESCAPE '\' OR label LIKE ? ESCAPE '\'
            ORDER BY (id=?) DESC, (tmh_casefold(name)=?) DESC,
                     CASE kind WHEN 'flow' THEN 0 WHEN 'dom' THEN 1 WHEN 'tbl' THEN 2
                               WHEN 'ep' THEN 3 WHEN 'cls' THEN 4 WHEN 'fn' THEN 5
                               WHEN 'sm' THEN 6 WHEN 'mod' THEN 7 WHEN 'file' THEN 8 ELSE 9 END, id
            LIMIT ?
        """, (text, text.casefold(), like, like, text, text.casefold(), limit))
        return [self._node(r) for r in rows]
