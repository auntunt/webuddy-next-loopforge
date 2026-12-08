"""Business domains: group flows, tables and code into the areas people talk about.

First pass is automatic: flows are joined when their entry classes share a
business key (package segment or class stem, e.g. `leave` from LeaveController)
or when they write the same table (ignoring hub tables such as logs that many
areas write). The result is saved to `.tmh/knowledge/domains.json` and is
*sticky*: later rebuilds keep every flow where it was, put new flows into the
domain their cluster mostly belongs to, and only create domains for clusters
that match nothing. People (or the agent) rename and regroup domains by editing
that file; titles and assignments there always win.
"""
from __future__ import annotations

import json
import os
import re
import tempfile
from collections import Counter, defaultdict
from pathlib import Path

from .config import tmh_dir

SHARED = "shared"

# Names that describe a layer (controller/service/handler/…), a language or
# build directory, or a route convention — never a business area on their own.
LAYER_WORDS = {"controller", "controllers", "service", "services", "impl", "web", "action", "actions", "dao", "daos",
               "mapper", "mappers", "repository", "repositories", "api", "job", "jobs", "task", "tasks", "entity",
               "entities", "model", "models", "domain", "dto", "vo", "po", "bo", "util", "utils", "common", "core",
               "config", "handler", "handlers", "listener", "listeners", "data", "biz", "manager", "facade",
               "provider", "rest", "endpoint", "servlet", "main", "java", "src", "com", "cn", "org", "net", "www",
               "app", "server", "servers", "router", "routers", "mux", "internal", "cmd", "pkg", "vendor", "test",
               "tests", "middleware"}

_ROUTE_PATH = re.compile(r"(?:^|\s+)(/[^\s?]*)")
_ROUTE_VER = re.compile(r"^v\d+$")


def route_key(trigger: str) -> str:
    """First meaningful segment of an endpoint's path: /api/auth/options → auth."""
    m = _ROUTE_PATH.search(trigger or "")
    if not m:
        return ""
    for seg in m.group(1).split("/"):
        s = seg.strip("{}").lower()
        if s and s not in LAYER_WORDS and not _ROUTE_VER.match(s):
            return s
    return ""


def domains_path(root: Path) -> Path:
    return tmh_dir(root) / "knowledge" / "domains.json"


def load(root: Path) -> dict:
    p = domains_path(root)
    if p.exists():
        try:
            d = json.loads(p.read_text(encoding="utf-8"))
            if not isinstance(d, dict):
                raise ValueError("顶层必须是对象")
            for field in ("domains", "assign"):
                if not isinstance(d.setdefault(field, {}), dict):
                    raise ValueError("%s 必须是对象" % field)
            if not all(isinstance(domain, dict) for domain in d["domains"].values()):
                raise ValueError("域定义必须是对象")
            if not all(isinstance(target, str) for target in d["assign"].values()):
                raise ValueError("分配的域 ID 必须是字符串")
            return d
        except (ValueError, RecursionError) as exc:
            raise ValueError("domains.json 已损坏或格式非法，已拒绝自动覆写以防丢失人工划分：%s" % exc) from exc
    return {"_说明": "业务域划分。可以改 title（域名称）和 assign（业务流 → 域）；tmh 重建时保留这里的划分，只为新业务流分配域。",
            "domains": {}, "assign": {}}


def _slug(s: str) -> str:
    s = re.sub(r"[^\w一-鿿]+", "-", s).strip("-").lower()
    return s[:40] or "domain"


def _winner(scores):
    """Highest score, with the lexically first key winning ties."""
    return max(sorted(scores), key=scores.__getitem__)


class _UF:
    def __init__(self):
        self.p = {}

    def find(self, x):
        self.p.setdefault(x, x)
        while self.p[x] != x:
            self.p[x] = self.p[self.p[x]]
            x = self.p[x]
        return x

    def union(self, a, b):
        ra, rb = self.find(a), self.find(b)
        if ra != rb:
            self.p[rb] = ra


def _source_module(flow: dict) -> str:
    """A convention entry's module is its source directory; shared tables never merge modules."""
    if flow.get("scope") != "source-backed-action-candidate":
        return ""
    first, separator, _ = flow.get("file", "").replace("\\", "/").partition("/")
    return first if separator else ""


def cluster(flows: list[dict], nodes: dict) -> tuple[list[list[str]], dict]:
    """Automatic clusters of flow ids, plus each flow's business key."""
    modules = defaultdict(list)
    rest = []
    for f in sorted(flows, key=lambda flow: flow["id"]):
        mod = _source_module(f)
        (modules[mod].append(f) if mod else rest.append(f))
    flows = rest
    uf = _UF()
    keys = {}
    for f in flows:
        fd = nodes.get("fn:" + f["handler"], {}).get("data", {})
        cls = fd.get("cls", "")
        bkey = fd.get("bkey") or (nodes.get(cls, {}).get("data", {}).get("bkey") if cls else None)  # Go package functions: their file
        parts = f["handler"].lower().split(".")
        raw = bkey or parts[0]
        if not bkey and raw in LAYER_WORDS:
            raw = next((s for s in parts[:-1] if s and s not in LAYER_WORDS), raw)
        # Go receiver/package names often say "handler"/"server": the route path
        # names the business area better. Keep a real bkey when there is one.
        keys[f["id"]] = raw if raw and len(raw) > 2 and raw not in LAYER_WORDS else (route_key(f.get("trigger", "")) or raw)
        uf.find(f["id"])
    by_key = defaultdict(list)
    for fid, k in keys.items():
        by_key[k].append(fid)
    for fids in by_key.values():
        for x in fids[1:]:
            uf.union(fids[0], x)
    # Groups that own no table, or have only background entries (jobs, listeners), join the
    # group that owns the table they write most. Groups with their own tables stay apart,
    # so shared tables such as approval logs do not glue unrelated areas together.
    for _ in range(3):
        gflows = defaultdict(list)
        for f in flows:
            gflows[uf.find(f["id"])].append(f)
        writes = defaultdict(Counter)  # table -> group -> writes
        for g, fl in gflows.items():
            for f in fl:
                for t, ops in f["crud"].items():
                    if set(ops) & set("CUD"):
                        writes[t][g] += 1
        gkey = {g: _winner(Counter(keys[f["id"]] for f in fl)) for g, fl in gflows.items()}
        owner = {}
        for t, c in writes.items():  # a table belongs to the group named after it (USERS ↔ user), else to its main writer
            words = set(t.lower().split("_"))
            named = [g for g in c if gkey[g] in words or gkey[g] + "s" in words or gkey[g] + "es" in words]
            owner[t] = max(sorted(named or c), key=c.__getitem__)
        changed = False
        for g, fl in gflows.items():
            owns = [t for t, o in owner.items() if o == g]
            weak = all(f["kind"] != "接口" for f in fl)
            if owns and not weak:
                continue
            mine = Counter()
            for f in fl:
                for t, ops in f["crud"].items():
                    if owner.get(t) not in (None, g):
                        mine[t] += 3 if set(ops) & set("CUD") else 1
            if mine:
                uf.union(owner[_winner(mine)], g)
                changed = True
        if not changed:
            break
    groups = defaultdict(list)
    for f in flows:
        groups[uf.find(f["id"])].append(f["id"])
    out = list(groups.values())
    for mod, candidates in sorted(modules.items()):
        out.append([f["id"] for f in candidates])
        keys.update({f["id"]: mod for f in candidates})
    return out, keys


def assign(root: Path, flows: list[dict], nodes: dict, common_pkg: list[str]) -> dict:
    state = load(root)
    doms, asg = state["domains"], state["assign"]
    live = {f["id"] for f in flows}
    for fid in list(asg):
        if live and fid not in live:
            del asg[fid]
    for target in asg.values():
        doms.setdefault(target, {"title": target, "key": target, "auto": False})
    for f in flows:
        if "domain" in f and f["id"] not in asg:
            target = f["domain"]
            doms.setdefault(target, {"title": target, "key": target, "auto": True})
            asg[f["id"]] = target
    groups, keys = cluster([f for f in flows if "domain" not in f], nodes)
    for g in groups:
        votes = Counter(asg[f] for f in g if f in asg)
        if votes:
            target = _winner(votes)
        else:
            key = _winner(Counter(keys[f] for f in g))
            target = _slug(key)
            base, k = target, 2
            while target in doms:
                target = "%s-%d" % (base, k)
                k += 1
            doms[target] = {"title": key, "key": key, "auto": True}
        for f in g:
            asg.setdefault(f, target)
    for did in list(doms):
        if did not in set(asg.values()) and doms[did].get("auto"):
            del doms[did]
    # tables follow the domain that writes them most (then reads)
    score = defaultdict(dict)
    for f in flows:
        did = asg[f["id"]]
        for t, ops in f["crud"].items():
            writes, reads = score[t].get(did, (0, 0))
            score[t][did] = (writes + bool(set("CUD").intersection(ops)), reads + ("R" in ops))
    table_dom = {t: _winner(c) for t, c in score.items()}
    # code follows the flows that reach it; code reached from several domains is shared
    code_dom = {}
    reach = defaultdict(set)
    for f in flows:
        did = asg.get(f["id"])
        for n in f["nodes"]:
            if n["layer"] != "table":
                reach["fn:" + n["key"]].add(did)
    for nid, ds in reach.items():
        code_dom[nid] = ds.pop() if len(ds) == 1 else SHARED
    cls_votes = defaultdict(Counter)
    for nid, did in code_dom.items():
        cls = nodes.get(nid, {}).get("data", {}).get("cls")
        if cls:
            cls_votes[cls][did] += 1
    for cls, c in cls_votes.items():
        code_dom[cls] = next(iter(c)) if len(c) == 1 else SHARED
    out = {}
    for did, d in doms.items():
        out[did] = {"title": d.get("title") or did, "key": d.get("key", ""),
                    "flows": sorted(f for f, x in asg.items() if x == did),
                    "tables": sorted(t for t, x in table_dom.items() if x == did)}
    state["domains"], state["assign"] = doms, dict(sorted(asg.items()))
    p = domains_path(root)
    p.parent.mkdir(parents=True, exist_ok=True)
    stream = tempfile.NamedTemporaryFile(mode="w", dir=p.parent, encoding="utf-8", delete=False)
    temp = Path(stream.name)
    try:
        with stream:
            json.dump(state, stream, ensure_ascii=False, indent=1)
        if p.exists():
            os.chmod(temp, p.stat().st_mode & 0o777)
        os.replace(temp, p)
    finally:
        temp.unlink(missing_ok=True)
    return {"domains": out, "code_domain": code_dom}
