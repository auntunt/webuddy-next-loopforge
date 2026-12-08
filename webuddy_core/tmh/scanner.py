"""信创 compatibility scanner: a deterministic, explainable rule engine.

Rules live in tmh/rules/*.json (and optionally <repo>/.tmh/rules/*.json for
project-specific additions). Every finding carries file:line evidence so an agent
or a reviewer can open the exact spot instead of trusting a summary.
"""
from __future__ import annotations

import json
import os
import re
from collections import Counter, defaultdict
from pathlib import Path

from . import config as cfgmod
from .entry_rules import _check_repeats, regex_parser
from .fsutil import decode_file, is_safe_regular_file, is_text_candidate, match_any, read_regular_bytes, walk_entries

RULE_DIR = Path(__file__).parent / "rules"
SEVERITY_ORDER = {"high": 0, "medium": 1, "low": 2, "info": 3}
MAX_HITS_PER_RULE_FILE = 20
COMMENT_LINE = re.compile(r"^\s*(//|/\*|\*|--|'|<!--|#)")
BINARY_SUFFIXES = {".dll", ".so", ".dylib", ".exe", ".ocx"}
CODE_SUFFIXES = (
    ".java", ".cs", ".vb", ".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs",
    ".py", ".go", ".rs", ".rb", ".php", ".kt", ".kts", ".scala", ".sql",
)

BUILTIN_PITFALL_RULES: list[dict] = [
    {
        "id": "pitfall.bare_except",
        "category": "pitfall",
        "severity": "medium",
        "title": "Python 裸 except 可能吞掉系统异常或真实错误",
        "files": ["*.py"],
        "patterns": [r"^\s*except\s*:\s*(?:pass|\.\.\.)?\s*$"],
        "advice": "改为捕获具体异常类型并记录日志或显式上抛。",
        "kb": "pitfalls.md",
        "effort": "S",
    },
    {
        "id": "pitfall.empty_catch",
        "category": "pitfall",
        "severity": "medium",
        "title": "空 catch 块静默吞掉异常",
        "files": ["*.java", "*.js", "*.ts", "*.jsx", "*.tsx", "*.cs", "*.kt", "*.php"],
        "patterns": [r"\bcatch\s*\([^)\n]{1,80}\)\s*\{\s*\}"],
        "advice": "至少记录错误上下文或返回明确失败状态，避免故障静默。",
        "kb": "pitfalls.md",
        "effort": "S",
    },
    {
        "id": "pitfall.mutable_default_arg",
        "category": "pitfall",
        "severity": "medium",
        "title": "Python 可变默认参数（[]/{}）会在调用间共享状态",
        "files": ["*.py"],
        "patterns": [r"^\s*def\s+\w+\([^)\n]{0,120}=\s*(?:\[\s*\]|\{\s*\})\s*(?:,|\))"],
        "advice": "改为默认 None 并在函数体内初始化新列表或字典。",
        "kb": "pitfalls.md",
        "effort": "S",
    },
    {
        "id": "pitfall.dynamic_sql_interpolation",
        "category": "pitfall",
        "severity": "high",
        "title": "SQL 语句使用字符串插值或拼接，存在注入与解析失败风险",
        "files": ["*.py", "*.js", "*.ts", "*.jsx", "*.tsx", "*.java", "*.go", "*.cs", "*.php", "*.rb"],
        "patterns": [
            r"(?:SELECT|INSERT|UPDATE|DELETE)\b[^\n]{0,80}\$\{[^}\n]{1,60}\}",
            r"f[\"'][^\"'\n]{0,40}\b(?:SELECT|INSERT|UPDATE|DELETE)\b[^\n]{0,80}\{[^}\n]{1,60}\}",
        ],
        "flags": "i",
        "advice": "改用参数化查询/预编译占位符绑定变量。",
        "kb": "pitfalls.md",
        "effort": "M",
    },
    {
        "id": "pitfall.dynamic_eval_exec",
        "category": "pitfall",
        "severity": "high",
        "title": "动态 eval/exec 执行存在代码注入与可维护性风险",
        "files": ["*.py", "*.js", "*.ts", "*.jsx", "*.tsx", "*.php"],
        "patterns": [r"(?<![\w.])(?:eval|exec)\s*\("],
        "advice": "避免对不可信或动态拼接文本调用 eval/exec，改用结构化解析或显式分派。",
        "kb": "pitfalls.md",
        "effort": "M",
    },
]

_COMPILED_PITFALL_CACHE: list[dict] | None = None
_PITFALL_WARN_RX = re.compile(r"(?:禁止|避免|不要|严禁|踩坑|切勿|慎用|pitfall|avoid|forbidden|deprecated|never\s+use)", re.I)
_PITFALL_PATTERN_RX = re.compile(r"pattern\s*:\s*`([^`]{2,120})`", re.I)
_PITFALL_SYMBOL_RX = re.compile(r"`([A-Za-z_][\w.:]{3,60}(?:\(\))?)`")
_PITFALL_STOPWORDS = {"true", "false", "null", "none", "void", "string", "int", "bool", "dict", "list", "json", "http", "https"}


def load_rules(root: Path | None = None) -> list[dict]:
    rules: list[dict] = []
    dirs = [(RULE_DIR, RULE_DIR)]
    if root is not None:
        root = root.resolve()
        dirs.append((cfgmod.tmh_dir(root) / "rules", root))
    for directory, boundary in dirs:
        if not directory.is_dir():
            continue
        for f in sorted(directory.glob("*.json")):
            try:
                if not is_safe_regular_file(boundary, f):
                    raise ValueError("expected a regular file inside the repository")
                raw = read_regular_bytes(f, f.lstat().st_size, root=boundary)
                if raw is None:
                    raise ValueError("cannot read rule file")
                entries = json.loads(raw.decode("utf-8"))
                if not isinstance(entries, list):
                    raise ValueError("expected a list of rules")
                for i, rule in enumerate(entries):
                    if not isinstance(rule, dict):
                        raise ValueError(f"rule[{i}] must be an object")
                    for key in ("id", "category", "severity", "title"):
                        if not isinstance(rule.get(key), str) or not rule[key].strip():
                            raise ValueError(f"rule[{i}].{key} must be a non-empty string")
                    for key in ("patterns", "path_patterns", "requires", "files"):
                        values = rule.get(key, [])
                        if not isinstance(values, list) or not all(isinstance(v, str) for v in values):
                            raise ValueError(f"rule[{i}].{key} must be a list of strings")
                    if not isinstance(rule.get("flags", ""), str):
                        raise ValueError(f"rule[{i}].flags must be a string")
                    flags = re.I if "i" in rule.get("flags", "") else 0
                    for key, dest, mode in (("patterns", "_res", flags), ("path_patterns", "_path_res", re.I)):
                        compiled = []
                        try:
                            for pattern in rule.get(key, []):
                                _check_repeats(regex_parser.parse(pattern, mode))
                                compiled.append(re.compile(pattern, mode))
                            rule[dest] = compiled
                        except (re.error, OverflowError, ValueError) as exc:
                            raise ValueError(f"rule[{i}].{key}: {exc}") from exc
                    rules.append(rule)
            except (ValueError, OSError) as exc:
                raise ValueError(f"{f}: {exc}") from exc
    return rules


def _condition_holds(cond: str, cfg: dict) -> bool:
    m = re.match(r"^\s*([\w.]+)\s+(not\s+in|in)\s+([\w,\-]+)\s*$", cond)
    if not m:
        raise ValueError("bad rule condition: " + cond)
    key, op, values = m.group(1), m.group(2), set(m.group(3).split(","))
    actual = cfgmod.lookup(cfg, key)
    # When target.* is unconfigured ("unknown"), keep compatibility rules active
    # rather than silently skipping them across the repository.
    if actual is None or actual == "unknown":
        return True
    if key.endswith(".os") and actual in {"kylin", "uos", "openeuler"}:
        actual_set = {actual, "linux"}
    else:
        actual_set = {actual}
    hit = bool(actual_set & values)
    return hit if op == "in" else not hit


def active_rules(rules: list[dict], cfg: dict) -> list[dict]:
    disabled = set(cfg.get("scan", {}).get("disabled_rules", []))
    out = []
    for r in rules:
        if r["id"] in disabled:
            continue
        if all(_condition_holds(c, cfg) for c in r.get("requires", [])):
            out.append(r)
    return out


def effective_severity(rule: dict, cfg: dict) -> str:
    for key, table in rule.get("severity_by", {}).items():
        v = cfgmod.lookup(cfg, key)
        if v in table:
            return table[v]
    return rule["severity"]


def scan_text(path: str, text: str, rules: list[dict], cfg: dict) -> list[dict]:
    findings: list[dict] = []
    lines = text.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    is_code = path.lower().endswith(CODE_SUFFIXES)
    for r in rules:
        if r["_path_res"] and any(p.search(path) for p in r["_path_res"]):
            findings.append(_finding(r, cfg, path, 0, "(文件本身即为相关产物)"))
        if not r["_res"] or not match_any(path, r.get("files", ["*"])):
            continue
        hits = 0
        for i, line in enumerate(lines, 1):
            if is_code and COMMENT_LINE.match(line):
                continue
            for rx in r["_res"]:
                if rx.search(line):
                    findings.append(_finding(r, cfg, path, i, line.strip()[:200]))
                    hits += 1
                    break
            if hits >= MAX_HITS_PER_RULE_FILE:
                break
    return findings


def _finding(r: dict, cfg: dict, path: str, line: int, snippet: str) -> dict:
    return {
        "rule": r["id"], "category": r["category"], "severity": effective_severity(r, cfg),
        "title": r["title"], "file": path, "line": line, "snippet": snippet,
        "advice": r.get("advice", ""), "kb": r.get("kb", ""), "effort": r.get("effort", "M"),
    }


def _compile_rule_patterns(patterns: list[str], flags: int = 0) -> list[re.Pattern]:
    compiled: list[re.Pattern] = []
    for pattern in patterns:
        _check_repeats(regex_parser.parse(pattern, flags))
        compiled.append(re.compile(pattern, flags))
    return compiled


def _builtin_pitfall_rules() -> list[dict]:
    global _COMPILED_PITFALL_CACHE
    if _COMPILED_PITFALL_CACHE is not None:
        return _COMPILED_PITFALL_CACHE
    out: list[dict] = []
    for raw in BUILTIN_PITFALL_RULES:
        r = dict(raw)
        flags = re.I if "i" in r.get("flags", "") else 0
        r["_res"] = _compile_rule_patterns(r.get("patterns", []), flags)
        r["_path_res"] = []
        out.append(r)
    _COMPILED_PITFALL_CACHE = out
    return out


def _kb_pitfall_rules(root: Path) -> list[dict]:
    """Derive 0-token regex rules from <repo>/.tmh/knowledge/pitfalls.md."""
    kb_file = cfgmod.tmh_dir(root) / "knowledge" / "pitfalls.md"
    if not kb_file.is_file() or not is_safe_regular_file(root, kb_file):
        return []
    raw = read_regular_bytes(kb_file, root=root)
    text = decode_file(kb_file, raw) if raw is not None else None
    if not text:
        return []
    rules: list[dict] = []
    seen_patterns: set[str] = set()
    for idx, line in enumerate(text.splitlines(), 1):
        stripped = line.strip()
        if not stripped or stripped.startswith("<!--"):
            continue
        m_pat = _PITFALL_PATTERN_RX.search(stripped)
        if m_pat:
            pat = m_pat.group(1).strip()
            if pat and pat not in seen_patterns:
                try:
                    compiled = _compile_rule_patterns([pat], 0)
                    seen_patterns.add(pat)
                    rules.append({
                        "id": f"pitfall.kb.line{idx}",
                        "category": "pitfall",
                        "severity": "medium",
                        "title": f"知识库避坑规则命中 (pitfalls.md:{idx})",
                        "files": [f"*{s}" for s in CODE_SUFFIXES],
                        "patterns": [pat],
                        "_res": compiled,
                        "_path_res": [],
                        "advice": stripped[:180],
                        "kb": "pitfalls.md",
                        "effort": "S",
                    })
                except (re.error, OverflowError, ValueError):
                    pass
            continue
        if not _PITFALL_WARN_RX.search(stripped):
            continue
        for sym_m in _PITFALL_SYMBOL_RX.finditer(stripped):
            sym = sym_m.group(1)
            base = sym[:-2] if sym.endswith("()") else sym
            if base.lower() in _PITFALL_STOPWORDS or len(base) < 4:
                continue
            pat = re.escape(base) + (r"\s*\(" if sym.endswith("()") else r"(?![\w])")
            if pat in seen_patterns:
                continue
            try:
                compiled = _compile_rule_patterns([pat], 0)
            except (re.error, OverflowError, ValueError):
                continue
            seen_patterns.add(pat)
            rules.append({
                "id": f"pitfall.kb.{re.sub(r'[^A-Za-z0-9_]+', '_', base).strip('_')[:40]}",
                "category": "pitfall",
                "severity": "medium",
                "title": f"命中历史踩坑符号 `{sym}` (pitfalls.md:{idx})",
                "files": [f"*{s}" for s in CODE_SUFFIXES],
                "patterns": [pat],
                "_res": compiled,
                "_path_res": [],
                "advice": stripped[:180],
                "kb": "pitfalls.md",
                "effort": "S",
            })
    return rules


def check_pitfalls(
    root: Path,
    cfg: dict | None = None,
    only_files: list[str] | None = None,
) -> list[dict]:
    """Run deterministic 0-token pitfall checks (built-in + .tmh/knowledge/pitfalls.md)."""
    root = root.resolve()
    cfg = cfg or cfgmod.load(root)
    rules = active_rules(_builtin_pitfall_rules() + _kb_pitfall_rules(root), cfg)
    if not rules:
        return []
    excludes = cfg.get("scan", {}).get("exclude", [])
    paths = (root / f for f in only_files) if only_files is not None else walk_entries(root)
    findings: list[dict] = []
    for p in paths:
        rp = os.path.relpath(p, root).replace(os.sep, "/")
        if rp.startswith(".tmh/") or "/.tmh/" in rp or rp.endswith(".md"):
            continue
        if not is_safe_regular_file(root, p):
            continue
        if only_files is None and not is_text_candidate(p):
            continue
        if match_any(rp, excludes):
            continue
        raw = read_regular_bytes(p, root=root)
        text = decode_file(p, raw) if raw is not None else None
        if text is None:
            continue
        findings.extend(scan_text(rp, text, rules, cfg))
    findings.sort(key=lambda f: (SEVERITY_ORDER.get(f["severity"], 9), f["file"], f["line"], f["rule"]))
    return findings


def scan_repo(
    root: Path,
    cfg: dict | None = None,
    only_files: list[str] | None = None,
    include_pitfalls: bool = True,
) -> dict:
    root = root.resolve()
    cfg = cfg or cfgmod.load(root)
    rules = active_rules(load_rules(root), cfg)
    pitfall_rules = active_rules(_builtin_pitfall_rules() + _kb_pitfall_rules(root), cfg) if include_pitfalls else []
    excludes = cfg.get("scan", {}).get("exclude", [])
    findings: list[dict] = []
    pitfall_hits: list[dict] = []
    scanned = 0
    skipped: list[str] = []
    if only_files is not None:
        paths = (root / f for f in only_files)
    else:
        paths = walk_entries(root)
    for p in paths:
        rp = os.path.relpath(p, root).replace(os.sep, "/")
        if not is_safe_regular_file(root, p):
            skipped.append(rp)
            continue
        if only_files is None and not is_text_candidate(p) and p.suffix.lower() not in BINARY_SUFFIXES:
            continue
        if match_any(rp, excludes):
            continue
        # Binary artefacts (.dll/.so) can only be matched by path rules.
        raw = b"" if p.suffix.lower() in BINARY_SUFFIXES else read_regular_bytes(p, root=root)
        text = decode_file(p, raw) if raw is not None else None
        if text is None:
            for rule in rules:
                if any(rx.search(rp) for rx in rule["_path_res"]):
                    findings.append(_finding(rule, cfg, rp, 0, "(文件本身即为相关产物)"))
            skipped.append(rp)
            continue
        scanned += 1
        findings.extend(scan_text(rp, text, rules, cfg))
        if pitfall_rules and not (rp.startswith(".tmh/") or "/.tmh/" in rp or rp.endswith(".md")):
            p_hits = scan_text(rp, text, pitfall_rules, cfg)
            pitfall_hits.extend(p_hits)
            findings.extend(p_hits)
    findings.sort(key=lambda f: (SEVERITY_ORDER.get(f["severity"], 9), f["category"], f["rule"], f["file"], f["line"]))
    pitfall_hits.sort(key=lambda f: (SEVERITY_ORDER.get(f["severity"], 9), f["file"], f["line"], f["rule"]))
    all_rules = rules + pitfall_rules
    return {
        "root": str(root), "files_scanned": scanned, "files_skipped": skipped[:200],
        "rules_active": [r["id"] for r in all_rules], "findings": findings,
        "pitfall_checks": pitfall_hits, "summary": summarise(findings),
    }


def summarise(findings: list[dict]) -> dict:
    by_rule: dict[str, dict] = {}
    files_by_rule: dict[str, set] = defaultdict(set)
    for f in findings:
        e = by_rule.setdefault(f["rule"], {"rule": f["rule"], "title": f["title"], "category": f["category"],
                                           "severity": f["severity"], "effort": f["effort"], "kb": f["kb"],
                                           "advice": f["advice"], "hits": 0})
        e["hits"] += 1
        files_by_rule[f["rule"]].add(f["file"])
    for k, e in by_rule.items():
        e["files"] = len(files_by_rule[k])
    return {
        "by_severity": dict(Counter(f["severity"] for f in findings)),
        "by_category": dict(Counter(f["category"] for f in findings)),
        "by_rule": sorted(by_rule.values(), key=lambda e: (SEVERITY_ORDER.get(e["severity"], 9), -e["hits"])),
    }
