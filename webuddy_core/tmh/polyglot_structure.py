"""Universal polyglot structure extractor for tmh code graphs.

When tmh's built-in Java/Go/Python static parser finds 0 flows/tables
(structure_needed=True), this module deterministically extracts verified
HTTP endpoints, scheduled jobs, message listeners, CLI entries, and database
tables/models across:
  - Node.js / TypeScript (Express, Koa, Fastify, Hono, NestJS, Next.js App/Pages API, Prisma, TypeORM)
  - C# / .NET (ASP.NET Core attributes, Minimal API, EF Core DbSet / [Table])
  - PHP (Laravel Route::*, Symfony #[Route], Eloquent $table / Schema::create)
  - Rust (Actix/Rocket #[get/post], Axum .route, Diesel/SeaORM tables)
  - Ruby (Rails routes.rb / Sinatra, ActiveRecord create_table)
  - Kotlin / Scala (Ktor, Spring/JAX-RS annotations, JPA @Table)
  - C / C++ (Crow, Drogon)
  - Universal SQL (CREATE TABLE across any .sql or source file)

Every extracted flow and table carries an exact repository-relative `file:line`
reference validated by `tmh.graph.build(root, proposal_text=...)`.
"""
from __future__ import annotations

import ast
import json
import os
import re
import tempfile
from pathlib import Path, PurePosixPath

from .fsutil import MAX_FILE_BYTES, is_safe_regular_file, iter_files, read_regular_bytes

MAX_POLYGLOT_ENTRIES = 180
MAX_DYNAMIC_ROUTE_BLIND_SPOTS = 30

SKIP_DIRS = {
    "__MACOSX",
    ".git", ".tmh", "node_modules", "__pycache__", "dist", "build", "target",
    ".venv", "venv", "vendor", "bin", "obj", ".next", ".nuxt", "coverage",
    "public", "static", "assets", "test", "tests", "__tests__", "spec",
}

CODE_EXTS = {
    ".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs",
    ".cs", ".php", ".rs", ".rb", ".kt", ".kts", ".scala",
    ".c", ".cc", ".cpp", ".h", ".hpp",
    ".sql", ".prisma",
}

# ---- Table / Schema Patterns ----
_SQL_CREATE_TABLE_RE = re.compile(
    r"""\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?[`"'\[]?(?:[A-Za-z0-9_]+\.)?([A-Za-z_][A-Za-z0-9_]*)[`"'\]]?""",
    re.I,
)
_PRISMA_MODEL_RE = re.compile(r"""^\s*model\s+([A-Za-z_][A-Za-z0-9_]*)\s*\{""")
_TYPEORM_ENTITY_RE = re.compile(r"""@Entity\s*\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]""")
_CSHARP_TABLE_RE = re.compile(r"""\[Table\s*\(\s*"([A-Za-z_][A-Za-z0-9_]*)"\s*\)\]""")
_CSHARP_DBSET_RE = re.compile(r"""\bDbSet<\s*([A-Za-z_][A-Za-z0-9_]*)\s*>\s+([A-Za-z_][A-Za-z0-9_]*)""")
_PHP_TABLE_RE = re.compile(r"""\$table\s*=\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]""")
_PHP_SCHEMA_CREATE_RE = re.compile(r"""Schema::create\s*\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]""")
_RUBY_CREATE_TABLE_RE = re.compile(r"""\bcreate_table\s+[:'"]([A-Za-z_][A-Za-z0-9_]*)['"]?""")
_RUST_SEAORM_TABLE_RE = re.compile(r'table_name\s*=\s*"([A-Za-z_][A-Za-z0-9_]*)"')
_RUST_DIESEL_TABLE_RE = re.compile(r'^\s*([A-Za-z_][A-Za-z0-9_]*)\s*\(\s*[a-z_]+\s*\)\s*\{')
_JPA_TABLE_RE = re.compile(r'@Table\s*\(\s*name\s*=\s*"([A-Za-z_][A-Za-z0-9_]*)"')

# ---- Route / Entry Patterns ----
# Node.js / TS: Express, Koa, Fastify, Hono
_JS_ROUTE_RE = re.compile(
    r"""\b(?:app|router|fastify|server|hono|r)\.(get|post|put|delete|patch|all)\s*\(\s*['"`]([^'"`\n]+)['"`]""",
    re.I,
)
# Native Node.js http.createServer / URL routing:
# e.g. if (req.method === 'POST' && pathname === '/api/orders')
# e.g. if (method === 'POST' && pathname.match(/^\/api\/orders\/([^/]+)\/approve$/))
_JS_NATIVE_ROUTE_EQ_RE = re.compile(
    r"""\b(?:req\.)?method\s*={2,3}\s*['"](GET|POST|PUT|DELETE|PATCH)['"][^;\n]{0,80}?(?:pathname|url|path)\s*={2,3}\s*['"`]([^'"`\n]+)['"`]""",
    re.I,
)
_JS_NATIVE_ROUTE_MATCH_RE = re.compile(
    r"""\b(?:req\.)?method\s*={2,3}\s*['"](GET|POST|PUT|DELETE|PATCH)['"][^;\n]{0,80}?(?:pathname|url|path)\.match\(\s*/\^?([^/\n]+?)\$?/\s*\)""",
    re.I,
)
_JS_URL_MATCH_ONLY_RE = re.compile(
    r"""\b(?:pathname|url)\.(?:startsWith|endsWith)\(\s*['"`](/[^'"`\n]+)['"`]\s*\)""",
)
_JS_FUNC_RE = re.compile(
    r"""^\s*(?:export\s+)?(?:async\s+)?function\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*\(""",
)
# NestJS / Spring-like / Kotlin decorators
_NEST_CTRL_RE = re.compile(r"""@Controller\s*\(\s*['"]([^'"]*)['"]""")
_NEST_METHOD_RE = re.compile(r"""@(Get|Post|Put|Delete|Patch)\s*\(\s*(?:['"]([^'"]*)['"])?\s*\)""")
# Next.js App Router: export async function GET/POST/...
_NEXT_HANDLER_RE = re.compile(r"""\bexport\s+(?:async\s+)?function\s+(GET|POST|PUT|DELETE|PATCH)\b""")
# C# / .NET ASP.NET Core attributes & Minimal API
_CSHARP_ROUTE_PREFIX_RE = re.compile(r"""\[Route\s*\(\s*"([^"]+)"\s*\)\]""")
_CSHARP_HTTP_ATTR_RE = re.compile(r"""\[Http(Get|Post|Put|Delete|Patch)(?:\s*\(\s*"([^"]*)"\s*\))?\]""")
_CSHARP_MINIMAL_RE = re.compile(r'\bMap(Get|Post|Put|Delete|Patch)\s*\(\s*"([^"]+)"')
# PHP Laravel & Symfony
_PHP_LARAVEL_ROUTE_RE = re.compile(
    r"""Route::(get|post|put|delete|patch|any|resource)\s*\(\s*['"]([^'"]+)['"]""",
    re.I,
)
_PHP_SYMFONY_ROUTE_RE = re.compile(r"""#\[Route\s*\(\s*['"]([^'"]+)['"]""")
# Rust Actix / Rocket / Axum
_RUST_ATTR_ROUTE_RE = re.compile(r"""#\[(get|post|put|delete|patch)\s*\(\s*"([^"]+)"\s*\)\]""", re.I)
_RUST_AXUM_ROUTE_RE = re.compile(r"""\.route\s*\(\s*"([^"]+)"\s*,\s*(get|post|put|delete|patch)\s*\(""", re.I)
# Ruby Rails / Sinatra
_RUBY_ROUTE_RE = re.compile(r"""^\s*(get|post|put|delete|patch|resources)\s+['":]([A-Za-z0-9_/:.-]+)['"]?""")
# Kotlin Ktor / Spring
_KTOR_ROUTE_RE = re.compile(r"""^\s*(get|post|put|delete|patch)\s*\(\s*"([^"]+)"\s*\)""")
_JVM_MAPPING_RE = re.compile(r'@(Get|Post|Put|Delete|Patch|Request)Mapping\s*\([^)]*"([^"]+)"')
# C / C++ Crow / Drogon
_CPP_CROW_RE = re.compile(r'CROW_ROUTE\s*\([^,]+,\s*"([^"]+)"\s*\)')
_CPP_DROGON_RE = re.compile(r'ADD_METHOD_TO\s*\([^,]+,\s*"([^"]+)"')
# Scheduled / Cron jobs (cross-language)
_CRON_JOB_RE = re.compile(
    r"""(?:cron\.schedule\s*\(\s*['"]([^'"]+)['"]|@Cron\s*\(\s*['"]([^'"]+)['"]|RecurringJob\.AddOrUpdate\s*\(\s*"([^"]+)")""",
    re.I,
)
# Message listeners (cross-language)
_MQ_LISTENER_RE = re.compile(
    r"""(?:@(?:KafkaListener|RabbitListener|EventPattern|MessagePattern)\s*\([^)]*['"]([^'"]+)['"]|\.subscribe\s*\(\s*['"]([^'"]+)['"])""",
    re.I,
)
# Dynamic route patterns that cannot be statically resolved to fixed paths
_JS_DYNAMIC_ROUTE_RE = re.compile(
    r"""\b(?:app|router|fastify|server|hono|r)\.(get|post|put|delete|patch|all)\s*\(\s*(?:`[^`\n]*\$\{[^`\n]*`|(?![\s'"`/])[A-Za-z_$][A-Za-z0-9_$.\[\]]*\s*,)""",
    re.I,
)
_JS_BRACKET_ROUTE_RE = re.compile(
    r"""\b(?:app|router|fastify|server|hono|r)\s*\[\s*[^'"`\]]+\s*\]\s*\(""",
)
_PHP_DYNAMIC_ROUTE_RE = re.compile(
    r"""Route::(?:get|post|put|delete|patch|any|match)\s*\(\s*\$""",
    re.I,
)


def _blind_spot(kind: str, reason: str, location: str = "", severity: str = "medium") -> dict:
    return {
        "kind": kind,
        "reason": reason,
        "location": location,
        "severity": severity,
    }


def _dedupe_blind_spots(items: list[dict], limit: int = 80) -> list[dict]:
    out: list[dict] = []
    seen: set[tuple[str, str, str]] = set()
    for item in items:
        if not isinstance(item, dict):
            continue
        k = (str(item.get("kind") or ""), str(item.get("location") or ""), str(item.get("reason") or ""))
        if not k[0] or k in seen:
            continue
        seen.add(k)
        out.append({
            "kind": k[0],
            "reason": k[2],
            "location": k[1],
            "severity": str(item.get("severity") or "medium"),
        })
        if len(out) >= limit:
            break
    return out


def _derive_domain(url_or_name: str, rel_file: str) -> str:
    segs = [s for s in url_or_name.strip("/").split("/") if s and not s.startswith(":") and not s.startswith("{")]
    if segs and segs[0].lower() in ("api", "v1", "v2", "v3") and len(segs) >= 2:
        segs = segs[1:]
    if segs:
        dom = segs[0]
        if dom.lower() in ("admin", "me", "pub", "public", "internal") and len(segs) >= 2:
            dom = f"{dom}-{segs[1]}"
    else:
        dom = Path(rel_file).stem
    dom = re.sub(r"[^a-zA-Z0-9_-]+", "-", dom).strip("-").lower()
    return dom or "core"


def _detect_table_ops(snippet: str, tables_map: dict[str, str]) -> dict[str, str]:
    t_ops: dict[str, str] = {}
    for tname in tables_map:
        if not re.search(rf"\b{re.escape(tname)}\b", snippet, re.I):
            continue
        ops = ""
        if re.search(rf"(?:\bINSERT\b[^;]{{0,80}}\b{re.escape(tname)}\b|\b{re.escape(tname)}\b\.(?:create|insert|save|add)\b)", snippet, re.I):
            ops += "C"
        if re.search(rf"(?:\bSELECT\b[^;]{{0,120}}\b{re.escape(tname)}\b|\b{re.escape(tname)}\b\.(?:find|get|where|select|all|first|query)\b)", snippet, re.I):
            ops += "R"
        if re.search(rf"(?:\bUPDATE\b[^;]{{0,80}}\b{re.escape(tname)}\b|\b{re.escape(tname)}\b\.(?:update|upsert|patch)\b)", snippet, re.I):
            ops += "U"
        if re.search(rf"(?:\bDELETE\b[^;]{{0,80}}\b{re.escape(tname)}\b|\b{re.escape(tname)}\b\.(?:delete|remove|destroy)\b)", snippet, re.I):
            ops += "D"
        t_ops[tname] = ops or "R"
    return t_ops


def _is_safe_repo_file(root: Path, fp: Path, max_bytes: int = MAX_FILE_BYTES) -> bool:
    try:
        return is_safe_regular_file(root, fp) and fp.lstat().st_size <= max_bytes
    except OSError:
        return False


def _safe_output(root: Path, path: Path) -> bool:
    """Existing knowledge belongs to the user; skip unsafe or oversized targets."""
    try:
        return (path.resolve().is_relative_to(root) and not path.is_symlink()
                and (not path.exists() or _is_safe_repo_file(root, path)))
    except (RuntimeError, OSError):
        return False


def _repo_lines(root, extensions, max_bytes=MAX_FILE_BYTES, allowed_files=None):
    for dirpath, dirnames, filenames in os.walk(root):
        directory = Path(dirpath)
        dirnames[:] = sorted(d for d in dirnames if d not in SKIP_DIRS and not d.startswith(".")
                             and not (directory / d).is_symlink())
        for name in sorted(filenames):
            path = directory / name
            if path.suffix.lower() not in extensions:
                continue
            rel = path.relative_to(root).as_posix()
            if allowed_files is not None and rel not in allowed_files:
                continue
            if _is_safe_repo_file(root, path, max_bytes):
                raw = read_regular_bytes(path, max_bytes, root=root)
                if raw is not None:
                    yield path, rel, raw.decode("utf-8", errors="replace").splitlines()


def _code_lines(lines, ext):
    """Remove comments at their original offsets while preserving quoted route literals."""
    block = False
    quote = ""
    result = []
    for line in lines:
        chars = list(line)
        i = 0
        while i < len(line):
            if block:
                end = line.find("*/", i)
                stop = len(line) if end < 0 else end + 2
                chars[i:stop] = " " * (stop - i)
                i, block = stop, end < 0
            elif quote:
                if line[i] == "\\":
                    i += 2
                    continue
                if line[i] == quote:
                    quote = ""
                i += 1
            elif line.startswith("/*", i):
                chars[i:i + 2] = "  "
                block = True
                i += 2
            elif (line.startswith("//", i) or (ext == ".sql" and line.startswith("--", i))
                  or (ext in (".rb", ".php", ".py") and line[i] == "#" and not line.startswith("#[", i))):
                chars[i:] = " " * (len(line) - i)
                break
            else:
                if line[i] in ('"', "'", "`"):
                    quote = line[i]
                i += 1
        # A single apostrophe can also introduce a Rust lifetime.
        if ext == ".rs" and quote == "'":
            quote = ""
        result.append("".join(chars))
    return result


def extract_polyglot_proposal(root: Path, *, allowed_files: set[str] | None = None) -> dict:
    """Scan repository files and return a tmh structure proposal dict {flows, tables, blindSpots, provenance}."""
    root = root.resolve()
    if allowed_files is None:
        try:
            from tmh import index_source
            allowed_files = set(index_source.snapshot(root).keys())
        except (OSError, RuntimeError, ValueError):
            allowed_files = {p.relative_to(root).as_posix() for p in iter_files(root)}
    tables_map: dict[str, str] = {}
    raw_entries: list[dict] = []
    blind_spots: list[dict] = []
    dynamic_route_count = 0

    for fp, rel, lines in _repo_lines(root, CODE_EXTS, allowed_files=allowed_files):
        fn, ext = fp.name, fp.suffix.lower()
        if fn.startswith("."):
            continue
        code_lines = _code_lines(lines, ext)
        # Track file-level controller prefix (NestJS / C# / Spring)
        ctrl_prefix = ""
        for idx, ln in enumerate(code_lines, start=1):
            # --- 1. Extract Tables / Models ---
            for tbl_re, group_idx in (
                (_SQL_CREATE_TABLE_RE, 1),
                (_PRISMA_MODEL_RE, 1),
                (_TYPEORM_ENTITY_RE, 1),
                (_CSHARP_TABLE_RE, 1),
                (_PHP_TABLE_RE, 1),
                (_PHP_SCHEMA_CREATE_RE, 1),
                (_RUBY_CREATE_TABLE_RE, 1),
                (_RUST_SEAORM_TABLE_RE, 1),
                (_JPA_TABLE_RE, 1),
            ):
                m = tbl_re.search(ln)
                if m:
                    tname = m.group(group_idx).strip()
                    if tname and len(tname) > 1 and tname not in tables_map:
                        tables_map[tname] = f"{rel}:{idx}"
            if ext == ".cs":
                m_db = _CSHARP_DBSET_RE.search(ln)
                if m_db:
                    tname = m_db.group(2).strip()
                    if tname and tname not in tables_map:
                        tables_map[tname] = f"{rel}:{idx}"
            if ext == ".rs" and "schema" in rel.lower():
                m_rs = _RUST_DIESEL_TABLE_RE.match(ln)
                if m_rs:
                    tname = m_rs.group(1).strip()
                    if tname and tname not in tables_map:
                        tables_map[tname] = f"{rel}:{idx}"

            # --- 2. Track Controller Prefixes ---
            if ext in (".ts", ".js"):
                mc = _NEST_CTRL_RE.search(ln)
                if mc:
                    ctrl_prefix = "/" + mc.group(1).strip("/")
            elif ext == ".cs":
                mc = _CSHARP_ROUTE_PREFIX_RE.search(ln)
                if mc:
                    ctrl_prefix = "/" + mc.group(1).strip("/").replace("[controller]", Path(rel).stem.replace("Controller", "").lower())

            # --- 3. Extract Routes / Jobs / Listeners ---
            def add_entry(kind: str, method: str, path_or_name: str, line_no: int):
                end_idx = min(len(lines), line_no + 25)
                raw_entries.append({
                    "kind": kind,
                    "method": method.upper(),
                    "path": path_or_name.strip(),
                    "file": rel,
                    "line": line_no,
                    "end": end_idx,
                    "snippet": "\n".join(lines[line_no - 1 : end_idx]),
                })

            if ext in (".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs"):
                m_rt = _JS_ROUTE_RE.search(ln)
                if m_rt:
                    rt_path = m_rt.group(2)
                    if "${" in rt_path:
                        if dynamic_route_count < MAX_DYNAMIC_ROUTE_BLIND_SPOTS:
                            blind_spots.append(_blind_spot(
                                "dynamic_route",
                                f"动态模板路由 `{rt_path.strip()[:60]}` 无法静态确定完整路径",
                                f"{rel}:{idx}",
                                "medium",
                            ))
                            dynamic_route_count += 1
                    else:
                        add_entry("接口", m_rt.group(1), rt_path, idx)
                elif (_JS_DYNAMIC_ROUTE_RE.search(ln) or _JS_BRACKET_ROUTE_RE.search(ln)) and dynamic_route_count < MAX_DYNAMIC_ROUTE_BLIND_SPOTS:
                    blind_spots.append(_blind_spot(
                        "dynamic_route",
                        f"动态路由注册 `{ln.strip()[:80]}` 无法静态解析路径与方法",
                        f"{rel}:{idx}",
                        "medium",
                    ))
                    dynamic_route_count += 1
                m_nat = _JS_NATIVE_ROUTE_EQ_RE.search(ln)
                if m_nat:
                    add_entry("接口", m_nat.group(1), m_nat.group(2), idx)
                else:
                    m_natm = _JS_NATIVE_ROUTE_MATCH_RE.search(ln)
                    if m_natm:
                        norm_p = re.sub(r"\([^)]+\)", ":id", m_natm.group(2).replace("\\/", "/"))
                        if not norm_p.startswith("/"):
                            norm_p = "/" + norm_p
                        add_entry("接口", m_natm.group(1), norm_p, idx)
                m_nest = _NEST_METHOD_RE.search(ln)
                if m_nest:
                    sub = (m_nest.group(2) or "").strip("/")
                    full_p = (ctrl_prefix + ("/" + sub if sub else "")) or "/"
                    add_entry("接口", m_nest.group(1), full_p, idx)
                rel_posix = rel.replace("\\", "/")
                if fn in ("route.ts", "route.js", "route.tsx", "route.jsx") and "/api/" in ("/" + rel_posix):
                    m_nx = _NEXT_HANDLER_RE.search(ln)
                    if m_nx:
                        api_path = "/" + re.sub(r"^.*?app/", "", PurePosixPath(rel_posix).parent.as_posix())
                        add_entry("接口", m_nx.group(1), api_path, idx)
            elif ext == ".cs":
                m_cs = _CSHARP_HTTP_ATTR_RE.search(ln)
                if m_cs:
                    sub = (m_cs.group(2) or "").strip("/")
                    full_p = (ctrl_prefix + ("/" + sub if sub else "")) or "/"
                    add_entry("接口", m_cs.group(1), full_p, idx)
                m_min = _CSHARP_MINIMAL_RE.search(ln)
                if m_min:
                    add_entry("接口", m_min.group(1), m_min.group(2), idx)
            elif ext == ".php":
                m_pl = _PHP_LARAVEL_ROUTE_RE.search(ln)
                if m_pl:
                    add_entry("接口", m_pl.group(1), m_pl.group(2), idx)
                elif _PHP_DYNAMIC_ROUTE_RE.search(ln) and dynamic_route_count < MAX_DYNAMIC_ROUTE_BLIND_SPOTS:
                    blind_spots.append(_blind_spot(
                        "dynamic_route",
                        f"PHP 动态路由 `{ln.strip()[:80]}` 无法静态解析路径",
                        f"{rel}:{idx}",
                        "medium",
                    ))
                    dynamic_route_count += 1
                m_ps = _PHP_SYMFONY_ROUTE_RE.search(ln)
                if m_ps:
                    add_entry("接口", "ROUTE", m_ps.group(1), idx)
            elif ext == ".rs":
                m_ra = _RUST_ATTR_ROUTE_RE.search(ln)
                if m_ra:
                    add_entry("接口", m_ra.group(1), m_ra.group(2), idx)
                m_ax = _RUST_AXUM_ROUTE_RE.search(ln)
                if m_ax:
                    add_entry("接口", m_ax.group(2), m_ax.group(1), idx)
            elif ext == ".rb":
                m_rb = _RUBY_ROUTE_RE.match(ln)
                if m_rb:
                    add_entry("接口", m_rb.group(1), "/" + m_rb.group(2).lstrip("/:"), idx)
            elif ext in (".kt", ".kts", ".scala"):
                m_kt = _KTOR_ROUTE_RE.match(ln)
                if m_kt:
                    add_entry("接口", m_kt.group(1), m_kt.group(2), idx)
                m_jm = _JVM_MAPPING_RE.search(ln)
                if m_jm:
                    add_entry("接口", m_jm.group(1), m_jm.group(2), idx)
            elif ext in (".c", ".cc", ".cpp", ".h", ".hpp"):
                m_cr = _CPP_CROW_RE.search(ln) or _CPP_DROGON_RE.search(ln)
                if m_cr:
                    add_entry("接口", "HTTP", m_cr.group(1), idx)

            m_cron = _CRON_JOB_RE.search(ln)
            if m_cron:
                expr = next((g for g in m_cron.groups() if g), "cron")
                add_entry("定时任务", "CRON", f"{Path(rel).stem}:{expr}", idx)
            m_mq = _MQ_LISTENER_RE.search(ln)
            if m_mq:
                topic = next((g for g in m_mq.groups() if g), "topic")
                add_entry("消息监听", "MQ", topic, idx)

    tables = [{"name": name, "where": where} for name, where in sorted(tables_map.items())]
    seen_ids: set[str] = set()
    seen_locs: set[tuple[str, int]] = set()
    seen_triggers: set[str] = set()
    flows = []
    truncated = len(raw_entries) > MAX_POLYGLOT_ENTRIES
    if truncated:
        omitted = len(raw_entries) - MAX_POLYGLOT_ENTRIES
        first_omitted = raw_entries[MAX_POLYGLOT_ENTRIES]
        blind_spots.insert(0, _blind_spot(
            "entry_limit_truncated",
            f"多语言入口静态提取达到上限 ({MAX_POLYGLOT_ENTRIES})，共发现 {len(raw_entries)} 条，已截断 {omitted} 条未纳入图谱",
            f"{first_omitted['file']}:{first_omitted['line']}",
            "high",
        ))
    for ent in raw_entries[:MAX_POLYGLOT_ENTRIES]:
        loc = (ent["file"], ent["line"])
        if loc in seen_locs:
            continue
        trigger = f"{ent['method']} {ent['path']}"
        if trigger in seen_triggers:
            continue
        seen_locs.add(loc)
        seen_triggers.add(trigger)
        slug = re.sub(r"[^a-zA-Z0-9]+", "-", f"{ent['method']}-{ent['path']}").strip("-").lower()
        if not slug:
            slug = f"entry-{ent['line']}"
        base_id = slug[:48]
        fid = base_id
        n = 2
        while fid in seen_ids:
            fid = f"{base_id}-{n}"
            n += 1
        seen_ids.add(fid)

        trigger = f"{ent['method']} {ent['path']}" if ent["kind"] == "接口" else f"{ent['method']} {ent['path']}"
        dom = _derive_domain(ent["path"], ent["file"])
        t_ops = _detect_table_ops(ent["snippet"], tables_map)
        flows.append({
            "id": fid,
            "name": trigger,
            "kind": ent["kind"],
            "trigger": trigger,
            "entry": f"{ent['file']}:{ent['line']}",
            "steps": [{"name": f"处理 {trigger}", "where": f"{ent['file']}:{ent['line']}-{ent['end']}"}],
            "tables": t_ops,
            "domain": dom,
        })

    return {
        "flows": flows,
        "tables": tables,
        "blindSpots": _dedupe_blind_spots(blind_spots),
        "provenance": {
            "extractor": "polyglot_static",
            "verified": False,
            "truncated": truncated,
            "maxEntries": MAX_POLYGLOT_ENTRIES,
            "totalRawEntries": len(raw_entries),
            "includedFlows": len(flows),
        },
    }


def build_polyglot_structure(root: Path) -> dict:
    """Extract polyglot structure and commit it into tmh's verified graph.db.

    Automatically avoids colliding with any flows/tables already parsed by tmh's
    native Java/Go/Python/C# extractors (supports mixed-language monorepos).
    """
    from . import index_source, kb_structure
    from .graph import Graph, build as graph_build, graph_path

    root = root.resolve()
    struct_path = root / ".tmh" / "knowledge" / "structure.json"
    graph_file = graph_path(root)
    if (not _safe_output(root, struct_path) or not graph_file.resolve().is_relative_to(root)
            or graph_file.is_symlink() or graph_file.exists() and not is_safe_regular_file(root, graph_file)):
        raise ValueError("unsafe graph or structure output path")
    existing_triggers: set[str] = set()
    existing_ids: set[str] = set()
    existing_tables: set[str] = set()
    canonical_tables: dict[str, str] = {}
    parsed_flows_for_val: list[dict] = []
    if not graph_file.exists():
        graph_build(root, use_cache=True)
    if graph_file.exists():
        g = Graph(root)
        try:
            for n in g.nodes("flow"):
                data = n.get("data") or {}
                if data.get("source") == "模型提出":
                    continue
                trigger = data.get("trigger") or n.get("trigger")
                if trigger:
                    existing_triggers.add(trigger)
                fid = n["id"].removeprefix("flow:")
                existing_ids.add(fid)
                parsed_flows_for_val.append({
                    "id": fid,
                    "trigger": trigger or "",
                    "file": n.get("file") or "",
                    "line": n.get("line") or 0,
                })
            for n in g.nodes("tbl"):
                if (n.get("data") or {}).get("source") != "模型提出" and n.get("name"):
                    tname = str(n["name"])
                    existing_tables.add(tname.lower())
                    canonical_tables[tname.lower()] = tname
        finally:
            g.db.close()

    existing_manual_flows: list[dict] = []
    existing_manual_tables: list[dict] = []
    if struct_path.exists() and _is_safe_repo_file(root, struct_path):
        raw_struct = read_regular_bytes(struct_path, root=root)
        if raw_struct is not None:
            try:
                old_data = json.loads(raw_struct.decode("utf-8"))
                if isinstance(old_data, dict):
                    if isinstance(old_data.get("flows"), list):
                        existing_manual_flows = [f for f in old_data["flows"] if isinstance(f, dict)]
                    if isinstance(old_data.get("tables"), list):
                        existing_manual_tables = [t for t in old_data["tables"] if isinstance(t, dict)]
            except (UnicodeDecodeError, ValueError):
                pass

    proposal = extract_polyglot_proposal(root)
    statecharts = extract_and_write_statecharts(root)
    combined_blind_spots: list[dict] = list(proposal.get("blindSpots") or [])
    for sc in statecharts:
        if isinstance(sc, dict):
            combined_blind_spots.extend(sc.get("blindSpots") or [])
    combined_blind_spots = _dedupe_blind_spots(combined_blind_spots)
    provenance = dict(proposal.get("provenance") or {"extractor": "polyglot_static", "verified": False})
    provenance["verified"] = False
    provenance["statecharts"] = {
        "total": len(statecharts),
        "verified": sum(1 for sc in statecharts if isinstance(sc, dict) and sc.get("verified")),
        "unverified": sum(1 for sc in statecharts if isinstance(sc, dict) and not sc.get("verified")),
    }
    _write_polyglot_meta(root, {
        "blindSpots": combined_blind_spots,
        "provenance": provenance,
    })

    new_flows = [
        f for f in proposal["flows"]
        if f["trigger"] not in existing_triggers and f["id"] not in existing_ids
    ]
    new_tables = [
        t for t in proposal["tables"]
        if t["name"].lower() not in existing_tables
    ]
    for t in new_tables:
        canonical_tables.setdefault(t["name"].lower(), t["name"])

    def _remap_flow_tables(fl: dict) -> dict:
        tbls = fl.get("tables")
        if not isinstance(tbls, dict):
            return fl
        mapped: dict[str, str] = {}
        for name, ops in tbls.items():
            cname = canonical_tables.get(str(name).lower(), str(name))
            if cname in mapped:
                merged = "".join(dict.fromkeys(mapped[cname] + str(ops)))
                mapped[cname] = merged
            else:
                mapped[cname] = str(ops)
        out_f = dict(fl)
        out_f["tables"] = mapped
        return out_f

    new_flows = [_remap_flow_tables(f) for f in new_flows]
    existing_manual_flows = [_remap_flow_tables(f) for f in existing_manual_flows]

    core_pages = ensure_tmh_core_pages(root, proposal, statecharts)
    if not new_flows and not new_tables:
        return {
            "applied": False,
            "flows": 0,
            "tables": 0,
            "statecharts": len(statecharts),
            "corePages": core_pages,
            "blindSpots": combined_blind_spots,
            "provenance": provenance,
            "errors": [],
        }

    def _merge_proposal(extra_flows: list[dict], extra_tables: list[dict]) -> dict:
        merged_tables: list[dict] = []
        seen_table_names: set[str] = set()
        for t in extra_tables + new_tables:
            tname = str(t.get("name") or "").strip()
            if not tname or tname.lower() in existing_tables or tname.lower() in seen_table_names:
                continue
            seen_table_names.add(tname.lower())
            merged_tables.append(t)

        merged_flows: list[dict] = []
        seen_flow_ids: set[str] = set()
        seen_flow_triggers: set[str] = set()
        # Keep auto-extracted flows fresh while preserving manual entries not extracted automatically.
        for f in new_flows + extra_flows:
            fid = str(f.get("id") or "").strip()
            ftrig = str(f.get("trigger") or "").strip()
            if not fid or not ftrig:
                continue
            if fid in existing_ids or ftrig in existing_triggers:
                continue
            if fid in seen_flow_ids or ftrig in seen_flow_triggers:
                continue
            seen_flow_ids.add(fid)
            seen_flow_triggers.add(ftrig)
            merged_flows.append(f)
        return {"flows": merged_flows, "tables": merged_tables}

    proposal_to_apply = _merge_proposal(existing_manual_flows, existing_manual_tables)
    proposal_text = json.dumps(proposal_to_apply, ensure_ascii=False, indent=2)
    parsed_table_names = set(canonical_tables.values())
    val_source_files = set(index_source.snapshot(root).keys()) - {".tmh/knowledge/structure.json"}
    _, _, val_errors, _ = kb_structure.validate(
        root, proposal_text, parsed_table_names, parsed_flows_for_val, val_source_files, committed=False
    )
    if val_errors and (existing_manual_flows or existing_manual_tables):
        # Validate legacy manual entries in-memory in O(N) without O(N) full repo rescans.
        kept_tables: list[dict] = []
        for t in existing_manual_tables:
            cand = _merge_proposal([], [t])
            _, _, errs, _ = kb_structure.validate(
                root, json.dumps(cand, ensure_ascii=False), parsed_table_names, parsed_flows_for_val, val_source_files, committed=False
            )
            if not errs:
                kept_tables.append(t)
        kept_flows: list[dict] = []
        for f in existing_manual_flows:
            cand = _merge_proposal([f], kept_tables)
            _, _, errs, _ = kb_structure.validate(
                root, json.dumps(cand, ensure_ascii=False), parsed_table_names, parsed_flows_for_val, val_source_files, committed=False
            )
            if not errs:
                kept_flows.append(f)
        cand_proposal = _merge_proposal(kept_flows, kept_tables)
        cand_text = json.dumps(cand_proposal, ensure_ascii=False, indent=2)
        _, _, cand_errs, _ = kb_structure.validate(
            root, cand_text, parsed_table_names, parsed_flows_for_val, val_source_files, committed=False
        )
        if not cand_errs:
            proposal_to_apply = cand_proposal
            proposal_text = cand_text
            val_errors = []

    res: dict = {"structure_errors": val_errors}
    if not val_errors:
        struct_path.parent.mkdir(parents=True, exist_ok=True)
        fd, name = tempfile.mkstemp(dir=struct_path.parent)
        temp = Path(name)
        try:
            with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as f:
                f.write(proposal_text)
            res = graph_build(root, use_cache=True, proposal_text=proposal_text)
            if not res.get("structure_errors"):
                temp.replace(struct_path)
                provenance["verified"] = True
                _write_polyglot_meta(root, {
                    "blindSpots": combined_blind_spots,
                    "provenance": provenance,
                })
        finally:
            temp.unlink(missing_ok=True)
    return {
        "applied": not bool(res.get("structure_errors")),
        "flows": len(proposal_to_apply["flows"]),
        "tables": len(proposal_to_apply["tables"]),
        "statecharts": len(statecharts),
        "corePages": core_pages,
        "blindSpots": combined_blind_spots,
        "provenance": provenance,
        "errors": res.get("structure_errors") or [],
    }


def _polyglot_meta_path(root: Path) -> Path:
    return root.resolve() / ".tmh" / "cache" / "polyglot_meta.json"


def _write_polyglot_meta(root: Path, payload: dict) -> None:
    meta_path = _polyglot_meta_path(root)
    if not _safe_output(root, meta_path):
        return
    try:
        meta_path.parent.mkdir(parents=True, exist_ok=True)
        fd, name = tempfile.mkstemp(dir=meta_path.parent)
        temp = Path(name)
        try:
            with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as f:
                f.write(json.dumps(payload, ensure_ascii=False, indent=2))
            temp.replace(meta_path)
        finally:
            temp.unlink(missing_ok=True)
    except OSError:
        pass


def collect_polyglot_blind_spots(root: Path) -> list[dict]:
    """Read-only helper returning blind spots recorded by polyglot extraction and statecharts."""
    root = root.resolve()
    items: list[dict] = []
    meta_path = _polyglot_meta_path(root)
    if meta_path.exists() and _is_safe_repo_file(root, meta_path):
        raw = read_regular_bytes(meta_path, root=root)
        if raw is not None:
            try:
                data = json.loads(raw.decode("utf-8"))
                if isinstance(data, dict) and isinstance(data.get("blindSpots"), list):
                    items.extend(data["blindSpots"])
            except (UnicodeDecodeError, ValueError):
                pass
    sc_dir = root / ".tmh" / "knowledge" / "statecharts"
    if sc_dir.is_dir() and not sc_dir.is_symlink() and sc_dir.resolve().is_relative_to(root):
        for fp in sorted(sc_dir.glob("*.json")):
            if not _is_safe_repo_file(root, fp):
                continue
            raw = read_regular_bytes(fp, root=root)
            if raw is None:
                continue
            try:
                sc = json.loads(raw.decode("utf-8"))
            except (UnicodeDecodeError, ValueError):
                continue
            if not isinstance(sc, dict):
                continue
            if isinstance(sc.get("blindSpots"), list):
                items.extend(sc["blindSpots"])
            if sc.get("verified") is False or sc.get("provenance") == "heuristic_unverified":
                if not sc.get("blindSpots"):
                    items.append(_blind_spot(
                        "unverified_state_machine",
                        f"状态机 `{sc.get('title') or fp.stem}` 未获静态转移证据证实，请人工核对",
                        fp.relative_to(root).as_posix(),
                        "medium",
                    ))
    return _dedupe_blind_spots(items)


_STATE_ASSIGN_RE = re.compile(
    r"""(?:\b([a-zA-Z_][a-zA-Z0-9_]*)\.)?status\s*(?<![=!<>])=(?!=)\s*['"]([a-zA-Z][a-zA-Z0-9_-]{1,28})['"]""",
)
_STATE_GUARD_RE = re.compile(
    r"""(?:\b([a-zA-Z_][a-zA-Z0-9_]*)\.)?status\s*(?:===|==)\s*['"]([a-zA-Z][a-zA-Z0-9_-]{1,28})['"]""",
)
_STATE_IGNORED_RECEIVERS = {"self", "this", "cls"}
_NEGATIVE_THROW_RE = re.compile(r"""\b(?:throw|raise)\b""")
_STATE_IGNORED_VALS = {"ok", "error", "err", "true", "false", "null", "none", "success", "fail", "200", "400", "401", "403", "404", "500"}
_FUNC_DEF_ANY_RE = re.compile(
    r"""^\s*(?:export\s+)?(?:async\s+)?(?:function|def|func|public\s+\S+|private\s+\S+)\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*\(""",
)
_AUTH_GUARD_RE = re.compile(r"""(?:401|403|unauthorized|forbidden|role\s*!==|role\s*!=|requireAuth|isAdmin)""", re.I)
_TRANSITION_TABLE_NAME_RE = re.compile(
    r"^(?:[A-Za-z0-9_]*?_?)?(?:allowed|valid|legal|state|status|lifecycle|workflow|fsm)_?transitions?(?:_?map|_?table|_?graph)?$"
    r"|^(?:state|status)_?machine(?:_?transitions?)?$"
    r"|^(?:[A-Za-z][A-Za-z0-9_]*_)?transitions?(?:_?map|_?table|_?graph)?$",
    re.I,
)
_TRANSITION_NAME_EXCLUDE_RE = re.compile(r"(?:^|_)(?:css|style|anim|animation|ui|fade|slide|route|page|view)(?:_|$)", re.I)


def _is_transition_table_name(name: str) -> bool:
    return bool(_TRANSITION_TABLE_NAME_RE.match(name) and not _TRANSITION_NAME_EXCLUDE_RE.search(name))
_JS_TRANSITION_DECL_RE = re.compile(
    r"""(?:export\s+)?(?:const|let|var|static\s+readonly|readonly|static)\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*(?::[^=\n]+)?=\s*\{""",
)
_JS_STRING_LIT_RE = re.compile(r"""^['"`]([A-Za-z0-9_.-]{1,40})['"`]$""")
_JS_ENUM_REF_RE = re.compile(r"""^[A-Za-z_$][A-Za-z0-9_$]*\.([A-Za-z_][A-Za-z0-9_]{0,39})$""")


def _derive_statechart_entity(var_name: str, class_name: str, rel_file: str) -> str:
    prefix = re.sub(
        r"_?(?:allowed|valid|legal|state|status|lifecycle|workflow|fsm)_?transitions?(?:_?map|_?table|_?graph)?$"
        r"|_?(?:state|status)_?machine(?:_?transitions?)?$"
        r"|_?transitions?(?:_?map|_?table)?$",
        "",
        var_name,
        flags=re.I,
    ).strip("_")
    if prefix and prefix.lower() not in ("default", "base", "all", "app", "global", "main"):
        return re.sub(r"[^a-zA-Z0-9_-]+", "-", prefix).strip("-").lower()
    if class_name:
        cls_clean = re.sub(r"(Service|Manager|Handler|Controller|Model|Entity|FSM|StateMachine)$", "", class_name) or class_name
        return re.sub(r"[^a-zA-Z0-9_-]+", "-", cls_clean).strip("-").lower()
    stem = Path(rel_file).stem
    stem_clean = re.sub(
        r"(?:_|-)?(?:service|manager|handler|controller|model|entity|fsm|state|states|status|workflow|lifecycle)s?$",
        "",
        stem,
        flags=re.I,
    ) or stem
    return re.sub(r"[^a-zA-Z0-9_-]+", "-", stem_clean).strip("-").lower() or "entity"


def _new_entity_bucket() -> dict:
    return {
        "states": {},
        "transitions": [],
        "terminal_states": set(),
        "rules": [],
        "blind_spots": [],
        "has_explicit": False,
        "has_guard": False,
    }


def _ast_state_label(node: ast.AST) -> str | None:
    if isinstance(node, ast.Constant) and isinstance(node.value, (str, int)) and not isinstance(node.value, bool):
        val = str(node.value).strip()
        if val and val.lower() not in _STATE_IGNORED_VALS:
            return val
        return None
    if isinstance(node, ast.Attribute):
        if node.attr == "value" and isinstance(node.value, ast.Attribute):
            val = node.value.attr.strip()
        else:
            val = node.attr.strip()
        if val and val.lower() not in _STATE_IGNORED_VALS:
            return val
    return None


def _extract_python_transition_tables(rel: str, text: str, by_entity: dict[str, dict]) -> None:
    try:
        tree = ast.parse(text, filename=rel)
    except (SyntaxError, RecursionError, ValueError, TypeError) as exc:
        # Record parse failure only if the file mentions transition tables.
        if _TRANSITION_TABLE_NAME_RE.search(text) or "TRANSITIONS" in text:
            bucket = by_entity.setdefault(Path(rel).stem.lower(), _new_entity_bucket())
            bucket["blind_spots"].append(_blind_spot(
                "parse_error",
                f"Python AST 解析失败（{type(exc).__name__}），无法静态提取状态转移表",
                f"{rel}:1",
                "high",
            ))
        return

    def visit_body(stmts: list[ast.stmt], class_name: str = "") -> None:
        for stmt in stmts:
            if isinstance(stmt, ast.ClassDef):
                visit_body(stmt.body, stmt.name)
                continue
            target_names: list[str] = []
            value: ast.AST | None = None
            if isinstance(stmt, ast.Assign):
                target_names = [t.id for t in stmt.targets if isinstance(t, ast.Name)]
                value = stmt.value
            elif isinstance(stmt, ast.AnnAssign) and isinstance(stmt.target, ast.Name):
                target_names = [stmt.target.id]
                value = stmt.value
            if not target_names or value is None:
                continue
            matched_var = next((nm for nm in target_names if _is_transition_table_name(nm)), None)
            if not matched_var:
                continue
            ent = _derive_statechart_entity(matched_var, class_name, rel)
            bucket = by_entity.setdefault(ent, _new_entity_bucket())
            if not isinstance(value, ast.Dict):
                bucket["blind_spots"].append(_blind_spot(
                    "dynamic_transition",
                    f"状态转移表 `{matched_var}` 非静态字典字面量（类型为 {type(value).__name__}），无法静态穷尽转移规则",
                    f"{rel}:{getattr(stmt, 'lineno', 1)}",
                    "high",
                ))
                continue

            bucket["has_explicit"] = True
            for k_node, v_node in zip(value.keys, value.values):
                if k_node is None:
                    bucket["blind_spots"].append(_blind_spot(
                        "dynamic_transition",
                        f"状态转移表 `{matched_var}` 包含动态字典解包 (**expr)，无法静态确定展开后的状态转移",
                        f"{rel}:{getattr(v_node, 'lineno', getattr(stmt, 'lineno', 1))}",
                        "high",
                    ))
                    continue
                k_line = getattr(k_node, "lineno", getattr(stmt, "lineno", 1))
                src = _ast_state_label(k_node)
                if not src:
                    bucket["blind_spots"].append(_blind_spot(
                        "dynamic_transition",
                        f"状态转移表 `{matched_var}` 存在无法静态求值的源状态键",
                        f"{rel}:{k_line}",
                        "high",
                    ))
                    continue

                targets: list[tuple[str, str, int]] = []  # (dst, label, line)
                is_terminal = False

                def _consume_iterable(elts: list[ast.expr], label: str) -> None:
                    nonlocal is_terminal
                    if not elts:
                        is_terminal = True
                        return
                    for elt in sorted(elts, key=lambda n: (getattr(n, "lineno", k_line), getattr(n, "col_offset", 0))):
                        e_line = getattr(elt, "lineno", k_line)
                        dst = _ast_state_label(elt)
                        if dst:
                            targets.append((dst, label, e_line))
                        else:
                            bucket["blind_spots"].append(_blind_spot(
                                "dynamic_transition",
                                f"状态转移表 `{matched_var}[{src}]` 含动态目标表达式，无法静态确定目标状态",
                                f"{rel}:{e_line}",
                                "high",
                            ))

                if isinstance(v_node, (ast.Set, ast.List, ast.Tuple)):
                    _consume_iterable(list(v_node.elts), matched_var)
                elif isinstance(v_node, ast.Call) and isinstance(v_node.func, ast.Name) and v_node.func.id in ("set", "frozenset", "list", "tuple"):
                    if not v_node.args and not v_node.keywords:
                        is_terminal = True
                    elif len(v_node.args) == 1 and isinstance(v_node.args[0], (ast.Set, ast.List, ast.Tuple)):
                        _consume_iterable(list(v_node.args[0].elts), matched_var)
                    else:
                        bucket["blind_spots"].append(_blind_spot(
                            "dynamic_transition",
                            f"状态转移表 `{matched_var}[{src}]` 使用动态集合构造，无法静态确定目标状态",
                            f"{rel}:{getattr(v_node, 'lineno', k_line)}",
                            "high",
                        ))
                elif isinstance(v_node, ast.Dict):
                    if not v_node.keys:
                        is_terminal = True
                    for ak, av in zip(v_node.keys, v_node.values):
                        if ak is None:
                            bucket["blind_spots"].append(_blind_spot(
                                "dynamic_transition",
                                f"状态转移表 `{matched_var}[{src}]` 含动态解包映射",
                                f"{rel}:{getattr(av, 'lineno', k_line)}",
                                "high",
                            ))
                            continue
                        action = _ast_state_label(ak) or matched_var
                        a_line = getattr(av, "lineno", k_line)
                        dst = _ast_state_label(av)
                        if dst:
                            targets.append((dst, action, a_line))
                        elif isinstance(av, (ast.Set, ast.List, ast.Tuple)):
                            _consume_iterable(list(av.elts), action)
                        else:
                            bucket["blind_spots"].append(_blind_spot(
                                "dynamic_transition",
                                f"状态转移表 `{matched_var}[{src}][{action}]` 目标状态无法静态确定",
                                f"{rel}:{a_line}",
                                "high",
                            ))
                else:
                    dst = _ast_state_label(v_node)
                    if dst:
                        targets.append((dst, matched_var, getattr(v_node, "lineno", k_line)))
                    else:
                        bucket["blind_spots"].append(_blind_spot(
                            "dynamic_transition",
                            f"状态转移表 `{matched_var}[{src}]` 值非静态字面量，无法静态确定允许流转的目标状态",
                            f"{rel}:{getattr(v_node, 'lineno', k_line)}",
                            "high",
                        ))

                target_names_list = [dst for dst, _, _ in targets]
                if is_terminal and not target_names_list:
                    bucket["terminal_states"].add(src)
                    summary = f"显式状态转移表 {matched_var}（终态，禁止继续流转）"
                    rule_txt = f"{matched_var}: {src} 为终态（禁止继续流转）"
                elif target_names_list:
                    summary = f"显式状态转移表 {matched_var}（可流转至 {', '.join(target_names_list)}）"
                    rule_txt = f"{matched_var}: {src} -> {', '.join(target_names_list)}"
                else:
                    summary = f"显式状态转移表 {matched_var}"
                    rule_txt = f"{matched_var}: {src}"

                bucket["states"][src] = {"where": f"{rel}:{k_line}", "summary": summary}
                bucket["rules"].append({
                    "text": rule_txt,
                    "where": f"{rel}:{k_line}",
                    "holds": True,
                })
                for dst, lbl, e_line in targets:
                    bucket["states"].setdefault(dst, {"where": f"{rel}:{e_line}", "summary": f"显式状态转移表 {matched_var} 目标状态"})
                    bucket["transitions"].append({
                        "from": src,
                        "to": dst,
                        "label": lbl,
                        "where": f"{rel}:{e_line}",
                        "file": rel,
                        "line": e_line,
                        "provenance": "explicit_transition_table",
                    })

    visit_body(tree.body)


def _js_parse_state_token(expr: str) -> str | None:
    s = expr.strip()
    m = _JS_STRING_LIT_RE.match(s)
    if m:
        val = m.group(1).strip()
        return val if val and val.lower() not in _STATE_IGNORED_VALS else None
    me = _JS_ENUM_REF_RE.match(s)
    if me:
        val = me.group(1).strip()
        return val if val and val.lower() not in _STATE_IGNORED_VALS else None
    return None


def _split_top_level_js(body: str) -> list[tuple[str, int]]:
    """Split top-level comma-separated segments in JS/TS object/array literal with 0-based line offset."""
    parts: list[tuple[str, int]] = []
    depth = 0
    quote = ""
    start = 0
    i = 0
    while i < len(body):
        ch = body[i]
        if quote:
            if ch == "\\":
                i += 2
                continue
            if ch == quote:
                quote = ""
        elif ch in ('"', "'", "`"):
            quote = ch
        elif ch in "{[(":
            depth += 1
        elif ch in "}])":
            depth = max(0, depth - 1)
        elif ch == "," and depth == 0:
            seg = body[start:i]
            if seg.strip():
                lead_ws = len(seg) - len(seg.lstrip())
                parts.append((seg.strip(), body.count("\n", 0, start + lead_ws)))
            start = i + 1
        i += 1
    tail = body[start:]
    if tail.strip():
        lead_ws = len(tail) - len(tail.lstrip())
        parts.append((tail.strip(), body.count("\n", 0, start + lead_ws)))
    return parts


def _extract_js_transition_tables(rel: str, code_lines: list[str], by_entity: dict[str, dict]) -> None:
    full = "\n".join(code_lines)
    for m in _JS_TRANSITION_DECL_RE.finditer(full):
        var_name = m.group(1)
        if not _is_transition_table_name(var_name):
            continue
        open_idx = m.end() - 1
        depth = 0
        quote = ""
        close_idx = -1
        i = open_idx
        while i < len(full):
            ch = full[i]
            if quote:
                if ch == "\\":
                    i += 2
                    continue
                if ch == quote:
                    quote = ""
            elif ch in ('"', "'", "`"):
                quote = ch
            elif ch == "{":
                depth += 1
            elif ch == "}":
                depth -= 1
                if depth == 0:
                    close_idx = i
                    break
            i += 1
        if close_idx < 0:
            continue
        base_line = full.count("\n", 0, open_idx) + 1
        obj_body = full[open_idx + 1 : close_idx]
        ent = _derive_statechart_entity(var_name, "", rel)
        bucket = by_entity.setdefault(ent, _new_entity_bucket())
        bucket["has_explicit"] = True

        for entry, rel_off in _split_top_level_js(obj_body):
            entry_line = base_line + rel_off
            if entry.startswith("..."):
                bucket["blind_spots"].append(_blind_spot(
                    "dynamic_transition",
                    f"JS/TS 状态转移表 `{var_name}` 包含动态展开 `{entry[:50]}`，无法静态穷尽状态转移",
                    f"{rel}:{entry_line}",
                    "high",
                ))
                continue
            # Split first top-level ':'
            colon_idx = -1
            q = ""
            d = 0
            j = 0
            while j < len(entry):
                c = entry[j]
                if q:
                    if c == "\\":
                        j += 2
                        continue
                    if c == q:
                        q = ""
                elif c in ('"', "'", "`"):
                    q = c
                elif c in "[{(":
                    d += 1
                elif c in "]})":
                    d = max(0, d - 1)
                elif c == ":" and d == 0:
                    colon_idx = j
                    break
                j += 1
            if colon_idx < 0:
                continue
            raw_key = entry[:colon_idx].strip()
            raw_val = entry[colon_idx + 1 :].strip()
            # Unwrap computed key `[Status.DRAFT]` or quoted/bare identifier
            if raw_key.startswith("[") and raw_key.endswith("]"):
                src = _js_parse_state_token(raw_key[1:-1])
            elif re.fullmatch(r"[A-Za-z_][A-Za-z0-9_-]{0,39}", raw_key):
                src = raw_key if raw_key.lower() not in _STATE_IGNORED_VALS else None
            else:
                src = _js_parse_state_token(raw_key)
            if not src:
                bucket["blind_spots"].append(_blind_spot(
                    "dynamic_transition",
                    f"JS/TS 状态转移表 `{var_name}` 存在无法静态求值的源状态键 `{raw_key[:40]}`",
                    f"{rel}:{entry_line}",
                    "high",
                ))
                continue

            targets: list[tuple[str, str, int]] = []
            is_terminal = False
            # Handle `new Set([...])` / `new Set()`
            m_set = re.match(r"^new\s+Set\s*\((.*)\)$", raw_val, re.S)
            if m_set:
                inner = m_set.group(1).strip()
                if not inner:
                    is_terminal = True
                elif inner.startswith("[") and inner.endswith("]"):
                    raw_val = inner
                else:
                    bucket["blind_spots"].append(_blind_spot(
                        "dynamic_transition",
                        f"JS/TS 状态转移表 `{var_name}[{src}]` 使用动态 Set 参数，无法静态解析目标状态",
                        f"{rel}:{entry_line}",
                        "high",
                    ))
                    raw_val = ""

            if raw_val.startswith("[") and raw_val.endswith("]"):
                inner_arr = raw_val[1:-1].strip()
                if not inner_arr:
                    is_terminal = True
                else:
                    for item, item_off in _split_top_level_js(inner_arr):
                        dst = _js_parse_state_token(item)
                        if dst:
                            targets.append((dst, var_name, entry_line + item_off))
                        else:
                            bucket["blind_spots"].append(_blind_spot(
                                "dynamic_transition",
                                f"JS/TS 状态转移表 `{var_name}[{src}]` 含动态目标 `{item[:40]}`",
                                f"{rel}:{entry_line + item_off}",
                                "high",
                            ))
            elif raw_val.startswith("{") and raw_val.endswith("}"):
                inner_obj = raw_val[1:-1].strip()
                if not inner_obj:
                    is_terminal = True
                else:
                    for pair, pair_off in _split_top_level_js(inner_obj):
                        if ":" not in pair:
                            continue
                        ak, av = pair.split(":", 1)
                        action = ak.strip().strip("'\"`") or var_name
                        dst = _js_parse_state_token(av)
                        if dst:
                            targets.append((dst, action, entry_line + pair_off))
                        else:
                            bucket["blind_spots"].append(_blind_spot(
                                "dynamic_transition",
                                f"JS/TS 状态转移表 `{var_name}[{src}][{action}]` 目标 `{av.strip()[:40]}` 无法静态解析",
                                f"{rel}:{entry_line + pair_off}",
                                "high",
                            ))
            elif raw_val:
                dst = _js_parse_state_token(raw_val)
                if dst:
                    targets.append((dst, var_name, entry_line))
                else:
                    bucket["blind_spots"].append(_blind_spot(
                        "dynamic_transition",
                        f"JS/TS 状态转移表 `{var_name}[{src}]` 值 `{raw_val[:40]}` 非静态字面量",
                        f"{rel}:{entry_line}",
                        "high",
                    ))

            target_names_list = [dst for dst, _, _ in targets]
            if is_terminal and not target_names_list:
                bucket["terminal_states"].add(src)
                summary = f"显式状态转移表 {var_name}（终态，禁止继续流转）"
                rule_txt = f"{var_name}: {src} 为终态（禁止继续流转）"
            elif target_names_list:
                summary = f"显式状态转移表 {var_name}（可流转至 {', '.join(target_names_list)}）"
                rule_txt = f"{var_name}: {src} -> {', '.join(target_names_list)}"
            else:
                summary = f"显式状态转移表 {var_name}"
                rule_txt = f"{var_name}: {src}"

            bucket["states"][src] = {"where": f"{rel}:{entry_line}", "summary": summary}
            bucket["rules"].append({
                "text": rule_txt,
                "where": f"{rel}:{entry_line}",
                "holds": True,
            })
            for dst, lbl, e_line in targets:
                bucket["states"].setdefault(dst, {"where": f"{rel}:{e_line}", "summary": f"显式状态转移表 {var_name} 目标状态"})
                bucket["transitions"].append({
                    "from": src,
                    "to": dst,
                    "label": lbl,
                    "where": f"{rel}:{e_line}",
                    "file": rel,
                    "line": e_line,
                    "provenance": "explicit_transition_table",
                })


def extract_and_write_statecharts(root: Path) -> list[dict]:
    """Deterministically extract code-level status state machines into .tmh/knowledge/statecharts/*.json.

    Never fabricates or synthesizes unverified transition edges.
    """
    root = root.resolve()
    sc_dir = root / ".tmh" / "knowledge" / "statecharts"
    all_exts = CODE_EXTS | {".py", ".go", ".java"}
    by_entity: dict[str, dict] = {}

    for fp, rel, lines in _repo_lines(root, all_exts, 300_000):
        fn, ext = fp.name, fp.suffix.lower()
        code_lines = _code_lines(lines, ext)

        # 1. Explicit static transition tables (Python AST & JS/TS object/Set literals)
        if ext == ".py":
            _extract_python_transition_tables(rel, "\n".join(lines), by_entity)
        elif ext in (".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs"):
            _extract_js_transition_tables(rel, code_lines, by_entity)

        # 2. Guard + assign evidence in code (comment-stripped so comments never fabricate states)
        cur_fn = Path(fn).stem
        recent_guard: tuple[str, str, int] | None = None  # (entity, state, line)
        for idx, ln in enumerate(code_lines, 1):
            mf = _FUNC_DEF_ANY_RE.match(ln)
            if mf:
                cur_fn = mf.group(1)
                recent_guard = None

            mg = _STATE_GUARD_RE.search(ln)
            if mg and not _NEGATIVE_THROW_RE.search(ln):
                recv = mg.group(1)
                ent = (Path(fn).stem if (not recv or recv.lower() in _STATE_IGNORED_RECEIVERS) else recv).lower()
                st = mg.group(2).strip()
                if st.lower() not in _STATE_IGNORED_VALS:
                    recent_guard = (ent, st, idx)
                    bucket = by_entity.setdefault(ent, _new_entity_bucket())
                    bucket["states"].setdefault(st, {"where": f"{rel}:{idx}", "summary": f"前置状态校验 ({cur_fn})"})
                    bucket["rules"].append({
                        "text": f"{cur_fn}: 前置状态校验 {lines[idx - 1].strip()[:80]}",
                        "where": f"{rel}:{idx}",
                        "holds": True,
                    })

            ma = _STATE_ASSIGN_RE.search(ln)
            if ma:
                recv = ma.group(1)
                ent = (Path(fn).stem if (not recv or recv.lower() in _STATE_IGNORED_RECEIVERS) else recv).lower()
                st = ma.group(2).strip()
                if st.lower() in _STATE_IGNORED_VALS:
                    continue
                bucket = by_entity.setdefault(ent, _new_entity_bucket())
                bucket["states"].setdefault(st, {"where": f"{rel}:{idx}", "summary": f"由 {cur_fn} 写入状态"})
                if recent_guard and recent_guard[0] == ent and (idx - recent_guard[2]) <= 25 and recent_guard[1] != st:
                    bucket["has_guard"] = True
                    bucket["transitions"].append({
                        "from": recent_guard[1],
                        "to": st,
                        "label": cur_fn,
                        "where": f"{rel}:{idx}",
                        "file": rel,
                        "line": idx,
                        "provenance": "guard_assign",
                    })
                elif any(k in cur_fn.lower() for k in ("create", "new", "init", "insert", "add")):
                    bucket["has_guard"] = True
                    bucket["transitions"].append({
                        "from": "[*]",
                        "to": st,
                        "label": cur_fn,
                        "where": f"{rel}:{idx}",
                        "file": rel,
                        "line": idx,
                        "provenance": "creation_assign",
                    })

    written: list[dict] = []
    for ent, info in by_entity.items():
        if len(info["states"]) < 2 and not info["transitions"] and not info["blind_spots"]:
            continue
        slug = re.sub(r"[^a-zA-Z0-9_-]+", "-", ent).strip("-").lower() or "entity"
        out_path = sc_dir / f"{slug}-lifecycle.json"
        # Preserve human-authored statecharts
        if not _safe_output(root, out_path):
            continue
        if out_path.exists():
            try:
                raw = read_regular_bytes(out_path, root=root)
                if raw is None:
                    continue
                existing = json.loads(raw)
                if isinstance(existing, dict) and existing.get("status") == "已确认":
                    written.append(existing)
                    continue
            except ValueError:
                pass

        # Deduplicate real transitions without ever synthesizing fake edges
        seen_tr_keys: set[tuple[str, str, str]] = set()
        seen_pair_explicit: set[tuple[str, str]] = set()
        deduped_transitions: list[dict] = []
        # Explicit transition tables take priority over guard/assign for identical (from, to) pairs
        ordered_raw = sorted(
            info["transitions"],
            key=lambda tr: (0 if tr.get("provenance") == "explicit_transition_table" else 1, tr.get("file", ""), tr.get("line", 0)),
        )
        for tr in ordered_raw:
            pair = (tr["from"], tr["to"])
            k = (tr["from"], tr["to"], tr["label"])
            if tr.get("provenance") == "explicit_transition_table":
                seen_pair_explicit.add(pair)
            elif pair in seen_pair_explicit:
                continue
            if k in seen_tr_keys:
                continue
            seen_tr_keys.add(k)
            deduped_transitions.append(tr)

        state_names = list(info["states"].keys())
        chart_blind_spots = list(info["blind_spots"])
        verified = bool(deduped_transitions)
        if not verified:
            first_where = next((m.get("where", "") for m in info["states"].values() if m.get("where")), "")
            chart_blind_spots.append(_blind_spot(
                "unverified_state_machine",
                f"仅在源码中观察到实体 `{slug}` 的 {len(state_names)} 个状态值（{', '.join(state_names[:8])}），未提取到可静态证实的状态转移边（拒绝伪造连边，需人工核对）",
                first_where,
                "medium",
            ))

        if info["has_explicit"] and verified:
            fact_level = "explicit_transition_table"
            provenance = "static_evidence"
        elif verified:
            fact_level = "guard_inferred"
            provenance = "static_evidence"
        else:
            fact_level = "states_only_unverified"
            provenance = "heuristic_unverified"

        mermaid_text = ""
        if deduped_transitions:
            mermaid_lines = ["stateDiagram-v2"]
            for tr in deduped_transitions[:48]:
                lbl = re.sub(r"[:;\r\n]+", "_", tr["label"])
                mermaid_lines.append(f"  {tr['from']} --> {tr['to']} : {lbl}")
            mermaid_text = "\n".join(mermaid_lines) + "\n"

        payload = {
            "title": f"{slug} 状态机流转图",
            "domain": slug,
            "status": "待确认",
            "provenance": provenance,
            "verified": verified,
            "fact_level": fact_level,
            "mermaid": mermaid_text,
            "states": info["states"],
            "terminalStates": sorted(info["terminal_states"]),
            "transitions": deduped_transitions[:48],
            "rules": info["rules"][:24],
            "blindSpots": _dedupe_blind_spots(chart_blind_spots),
            "paths": [],
        }
        sc_dir.mkdir(parents=True, exist_ok=True)
        out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
        written.append(payload)
    return written


_KNOWN_EMPTY_STUBS = {
    "glossary.md": "# 术语表\n\n| 业务词 | 代码 / 表 | 说明 |\n|---|---|---|",
    "decisions.md": "# 技术与业务决定\n\n记录已经做出的决定和原因，新会话不再重复讨论。",
    "pitfalls.md": "# 坑与反直觉的地方\n\n隐藏的定时任务、靠触发器维护的字段、配置中心覆盖、魔法常量等。",
    "open-questions.md": "# 待确认问题\n\n| 问题 | 涉及页面 | 要问谁 | 答复 |\n|---|---|---|---|",
}


def _is_empty_stub(path: Path) -> bool:
    if path.is_symlink():
        return False
    if not path.exists():
        return True
    raw = read_regular_bytes(path)
    if raw is None:
        return False
    normalized = raw.decode("utf-8", errors="replace").replace("\r\n", "\n").replace("\r", "\n").strip()
    if not normalized:
        return True
    expected = _KNOWN_EMPTY_STUBS.get(path.name)
    if expected is not None and normalized == expected:
        return True
    try:
        from tmh.kb import FREE_PAGES
        kb_expected = FREE_PAGES.get(path.name)
        if isinstance(kb_expected, str) and normalized == kb_expected.replace("\r\n", "\n").strip():
            return True
    except Exception:
        pass
    return False


def _write_core_page(root: Path, path: Path, content: str) -> bool:
    if not _safe_output(root, path):
        return False
    fd, name = tempfile.mkstemp(dir=path.parent)
    temp = Path(name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as f:
            f.write(content)
        temp.replace(path)
        return True
    finally:
        temp.unlink(missing_ok=True)


def ensure_tmh_core_pages(root: Path, proposal: dict, statecharts: list[dict]) -> list[str]:
    """Populate empty TMH core knowledge stubs (glossary, decisions, pitfalls, open-questions) with file:line evidence."""
    root = root.resolve()
    kdir = root / ".tmh" / "knowledge"
    if not kdir.resolve().is_relative_to(root):
        return []
    kdir.mkdir(parents=True, exist_ok=True)
    updated: list[str] = []

    flows = proposal.get("flows") or []
    tables = proposal.get("tables") or []

    # 1. glossary.md
    gl_path = kdir / "glossary.md"
    if _is_empty_stub(gl_path) and (flows or tables or statecharts):
        rows = ["# 术语表", "", "| 业务词 | 代码 / 表 | 说明 |", "|---|---|---|"]
        for t in tables[:30]:
            rows.append(f"| `{t['name']}` | `{t.get('where', '')}` | 数据表 / 核心实体 |")
        for sc in statecharts[:10]:
            for st_name, meta in (sc.get("states") or {}).items():
                rows.append(f"| `{sc.get('domain', '')}.{st_name}` | `{meta.get('where', '')}` | {meta.get('summary', '业务状态')} |")
        for f in flows[:20]:
            rows.append(f"| `{f.get('trigger', f.get('name', ''))}` | `{f.get('entry', '')}` | 业务域 `{f.get('domain', 'core')}` 入口 |")
        if _write_core_page(root, gl_path, "\n".join(rows) + "\n"):
            updated.append("glossary.md")

    # 2. decisions.md
    dec_path = kdir / "decisions.md"
    if _is_empty_stub(dec_path):
        stack_notes: list[str] = []
        if (root / "package.json").exists():
            stack_notes.append("- **Node.js / JavaScript 运行时**：检测到 `package.json:1`，采用 Node.js 工程结构。")
        if (root / "go.mod").exists():
            stack_notes.append("- **Go 后端服务**：检测到 `go.mod:1`，采用 Go 模块化构建。")
        if (root / "pyproject.toml").exists() or (root / "requirements.txt").exists():
            stack_notes.append("- **Python 服务**：检测到 Python 依赖清单。")
        if (root / "pom.xml").exists() or (root / "build.gradle").exists():
            stack_notes.append("- **JVM / Spring 服务**：检测到 Maven/Gradle 构建配置。")
        if tables:
            stack_notes.append(f"- **数据存储模型**：共识别 {len(tables)} 张数据表（如 `{tables[0]['name']}` 位于 `{tables[0].get('where', '')}`）。")
        if flows:
            doms = sorted({f.get("domain") or "core" for f in flows})
            stack_notes.append(f"- **业务入口与分域**：共识别 {len(flows)} 条业务入口，归属 {len(doms)} 个业务域（`{', '.join(doms[:8])}`）。")
        if statecharts:
            stack_notes.append(f"- **状态机设计**：识别到 {len(statecharts)} 个实体生命周期状态机，已固化至 `.tmh/knowledge/statecharts/`。")
        if stack_notes:
            if _write_core_page(root, dec_path, "# 技术与业务决定\n\n以下为基于源码自动提取的架构与技术决策（含真实 `file:line` 证据，可人工补充原因）：\n\n" + "\n".join(stack_notes) + "\n"):
                updated.append("decisions.md")

    # 3. pitfalls.md
    pit_path = kdir / "pitfalls.md"
    if _is_empty_stub(pit_path):
        pits: list[str] = []
        for sc in statecharts:
            for r in (sc.get("rules") or [])[:8]:
                pits.append(f"- **状态前置约束**：{r.get('text', '')}（证据：`{r.get('where', '')}`）")
        for _, rel, lines in _repo_lines(root, CODE_EXTS | {".py", ".go", ".java"}):
            for idx, ln in enumerate(lines, 1):
                if _AUTH_GUARD_RE.search(ln) and len(pits) < 16:
                    pits.append(f"- **权限 / 边界拦截**：`{ln.strip()[:90]}`（证据：`{rel}:{idx}`）")
        if pits:
            if _write_core_page(root, pit_path, "# 坑与反直觉的地方\n\n以下为源码中的关键状态前置校验与权限拦截边界，改动时请重点核查：\n\n" + "\n".join(pits) + "\n"):
                updated.append("pitfalls.md")

    # 4. open-questions.md
    oq_path = kdir / "open-questions.md"
    if _is_empty_stub(oq_path) and (flows or statecharts):
        rows = ["# 待确认问题", "", "| 问题 | 涉及页面 | 要问谁 | 答复 |", "|---|---|---|---|"]
        for sc in statecharts[:5]:
            rows.append(f"| `{sc.get('domain', '')}` 状态机各终态是否允许回退或重复提交？ | `statecharts/{sc.get('domain', '')}-lifecycle.json` | 业务负责人 | 待确认 |")
        for f in flows[:5]:
            if f.get("kind") == "接口":
                rows.append(f"| 入口 `{f.get('trigger', '')}`（`{f.get('entry', '')}`）的权限角色边界与幂等策略是否已对齐线上？ | `modules/` | 接口负责人 | 待确认 |")
        if _write_core_page(root, oq_path, "\n".join(rows) + "\n"):
            updated.append("open-questions.md")

    return updated
