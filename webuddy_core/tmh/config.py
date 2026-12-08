"""Per-repository harness configuration stored in <repo>/.tmh/config.json."""
from __future__ import annotations

import json
import os
import tempfile
from pathlib import Path

from .fsutil import is_safe_regular_file, read_regular_bytes, replace_file

TMH_DIR = ".tmh"

# Recognised values. "unknown" means "not decided yet": rules that depend on the
# value still run so nothing is silently hidden.
CHOICES = {
    "db": ["unknown", "oracle", "mysql", "sqlserver", "postgresql", "dm8", "kingbase", "opengauss", "gaussdb", "oceanbase", "gbase", "shentong"],
    "appserver": ["unknown", "tomcat", "weblogic", "websphere", "jboss", "iis", "tongweb", "apusic", "bes", "inforsuite", "kestrel"],
    "os": ["unknown", "windows", "linux", "kylin", "uos", "openeuler"],
    "arch": ["unknown", "x86_64", "arm64", "loongarch64", "mips64"],
    "crypto": ["none", "sm"],
    "mq": ["unknown", "ibmmq", "activemq", "rabbitmq", "kafka", "rocketmq", "tonglinkq"],
    "cache": ["unknown", "redis", "tongrds", "other"],
    "browser": ["unknown", "ie", "chromium"],
    "jdk": ["unknown", "oracle", "openjdk", "bisheng", "kona", "dragonwell", "loongson"],
}

DEFAULT_CONFIG = {
    "version": 1,
    "project": {"name": "", "description": ""},
    "source": {"db": "unknown", "appserver": "unknown", "os": "unknown", "arch": "x86_64"},
    "target": {
        "db": "unknown", "appserver": "unknown", "os": "kylin", "arch": "unknown",
        "crypto": "none", "mq": "unknown", "cache": "unknown", "browser": "chromium", "jdk": "unknown",
    },
    "commands": {"build": "", "test": "", "extra_checks": []},
    "protected": [
        "**/src/test/**", "**/*Test.java", "**/*Tests.java", "**/*Tests.cs", "**/*.Tests/**", "**/*.UnitTests/**",
        ".tmh/config.json", ".tmh/baseline.json", ".claude/settings.json",
    ],
    "allow_protected_edits": False,
    "allow_db_cli": False,
    # Ops tools (Jira, Jenkins, GitLab, 禅道, SonarQube …). Credentials are env-var names only.
    "integrations": {"tools": {}, "defaults": {}, "agent_writes": False},
    "scan": {"exclude": ["**/vendor/**", "**/*.min.js", "**/static/lib/**", "**/wwwroot/lib/**"], "disabled_rules": []},
}


def tmh_dir(root: Path) -> Path:
    return root / TMH_DIR


def _config_path(root: Path) -> Path:
    directory = tmh_dir(root)
    path = directory / "config.json"
    try:
        if directory.is_symlink() or path.is_symlink() or not path.resolve().is_relative_to(root):
            raise ValueError(".tmh/config.json must be a regular repository file")
        if path.exists() and not is_safe_regular_file(root, path):
            raise ValueError(".tmh/config.json must be a regular repository file")
    except (OSError, RuntimeError) as exc:
        raise ValueError(f".tmh/config.json: {exc}") from exc
    return path


def _invalid_constant(value):
    raise ValueError(f"invalid JSON constant {value}")


def load(root: Path) -> dict:
    root = root.resolve()
    p = _config_path(root)
    cfg = json.loads(json.dumps(DEFAULT_CONFIG))
    if not p.exists():
        return cfg
    try:
        raw = read_regular_bytes(p, p.lstat().st_size, root=root)
        if raw is None:
            raise ValueError("cannot read regular file")
        user = json.loads(raw.decode("utf-8"), parse_constant=_invalid_constant)
    except (OSError, ValueError) as exc:
        raise ValueError(f".tmh/config.json: {exc}") from exc
    if not isinstance(user, dict):
        raise ValueError(".tmh/config.json must contain a JSON object")
    for section in ("project", "source", "target", "commands", "integrations", "scan"):
        if section in user and not isinstance(user[section], dict):
            raise ValueError(f".tmh/config.json: {section} must be an object")
    for key in ("scan.exclude", "scan.disabled_rules", "protected", "commands.extra_checks"):
        parent, _, name = key.rpartition(".")
        section = user.get(parent, {}) if parent else user
        if name in section and not (isinstance(section[name], list) and all(isinstance(v, str) for v in section[name])):
            raise ValueError(f".tmh/config.json: {key} must be a list of strings")
    _merge(cfg, user)
    return cfg


def save(root: Path, cfg: dict) -> Path:
    p = _config_path(root.resolve())
    p.parent.mkdir(parents=True, exist_ok=True)
    payload = json.dumps(cfg, ensure_ascii=False, indent=2, allow_nan=False) + "\n"
    fd, name = tempfile.mkstemp(dir=p.parent)
    temp = Path(name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(payload)
        replace_file(temp, p)
    finally:
        temp.unlink(missing_ok=True)
    return p


def _merge(base: dict, over: dict) -> None:
    for k, v in over.items():
        if isinstance(v, dict) and isinstance(base.get(k), dict):
            _merge(base[k], v)
        else:
            base[k] = v


def lookup(cfg: dict, dotted: str) -> str:
    cur = cfg
    for part in dotted.split("."):
        if not isinstance(cur, dict) or part not in cur:
            return "unknown"
        cur = cur[part]
    return "unknown" if cur is None else str(cur)

