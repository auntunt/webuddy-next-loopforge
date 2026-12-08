"""Customer distribution allowlist, shared by wheels, project installation and offline packs."""
import stat
from pathlib import Path

PKG = Path(__file__).resolve().parent
DIRECTORIES = ("templates", "skills", "agents", "kb")
# New resources require an explicit review; recursively copying these folders is not allowed.
FILES = (
    'tmh.py',
    'pyproject.toml',
    'setup.py',
    'MANIFEST.in',
    'docs/agent-commands.md',
    'docs/customer/README.md',
    'docs/customer/installation.md',
    'docs/customer/knowledge.md',
    'docs/customer/acceptance.md',
    'docs/customer/operating-boundaries.md',
    'agents/code-cartographer.md',
    'agents/impact-analyst.md',
    'agents/independent-verifier.md',
    'agents/kb-writer.md',
    'agents/sql-dialect-converter.md',
    'kb/crypto-sm.md',
    'kb/db-dialects.md',
    'kb/dotnet.md',
    'kb/frontend.md',
    'kb/middleware.md',
    'kb/os-arch.md',
    'skills/acceptance-l2/SKILL.md',
    'skills/acceptance-route/SKILL.md',
    'skills/business-flow/SKILL.md',
    'skills/dotnet-modernize/SKILL.md',
    'skills/knowledge-upkeep/SKILL.md',
    'skills/legacy-feature/SKILL.md',
    'skills/legacy-onboard/SKILL.md',
    'skills/ops-tools/SKILL.md',
    'skills/xinchuang-assess/SKILL.md',
    'skills/xinchuang-migrate/SKILL.md',
    'skills/migrate-to-java/LICENSE',
    'skills/migrate-to-java/NOTICE',
    'skills/migrate-to-java/references/java-engineering.md',
    'skills/migrate-to-java/assets/migration-blueprint.md',
    'skills/migrate-to-java/assets/acceptance.md',
    'skills/xinchuang-migrate/LICENSE',
    'skills/xinchuang-migrate/NOTICE',
    'skills/xinchuang-migrate/references/platform-adaptation.md',
    'skills/xinchuang-migrate/assets/target-environment.yaml',
    'skills/xinchuang-migrate/assets/compatibility-matrix.csv',
    'skills/xinchuang-migrate/assets/cutover-rollback.md',
    'skills/migrate-to-java/SKILL.md',
    'templates/AGENTS.block.md',
    'templates/CLAUDE.block.md',
    'templates/integration_plugin_example.py',
    'templates/knowledge-README.md',
)
PACKAGE_DIRECTORIES = (".", "integrations", "platform", "platform/api", "platform/httpd", "probes")
PACKAGE_ASSETS = ("rules/*.json", "platform/*.cjs", "platform/vendor/*.js", "platform/vendor/*LICENSE*",
                  "platform/web_dist/*.html", "platform/web_dist/assets/*")


def root() -> Path:
    bundled = PKG / "_resources"
    if bundled.is_dir():
        return bundled
    if (PKG.parent / "tmh.py").is_file():
        return PKG.parent
    checkout = PKG.parent.parent
    if (checkout / "pyproject.toml").is_file() or (checkout / "tmh.py").is_file():
        return checkout
    return PKG.parent


def _regular_file(base: Path, path: Path) -> bool:
    try:
        if path.is_symlink() or not path.resolve().is_relative_to(base):
            raise ValueError(f"resource escapes its base or is a symlink: {path}")
        if not stat.S_ISREG(path.lstat().st_mode):
            raise ValueError(f"resource must be a regular file: {path}")
    except FileNotFoundError:
        return False
    except (RuntimeError, OSError) as exc:
        raise ValueError(f"invalid resource: {path}") from exc
    return True


def files(base: Path, strict: bool = True):
    """Yield approved runtime resources, never repository history or user state."""
    base_resolved = base.resolve()
    for name in FILES:
        path = base / name
        if not _regular_file(base_resolved, path):
            if not strict:
                continue
            raise FileNotFoundError("missing tmh resource file: %s" % name)
        yield path, name


def code_files(base: Path):
    """Product modules and declared runtime assets only; exclude generated resources and caches."""
    base_resolved = base.resolve()
    paths = set()
    for directory in PACKAGE_DIRECTORIES:
        paths.update((base / directory).glob("*.py"))
    for pattern in PACKAGE_ASSETS:
        paths.update(base.glob(pattern))
    for path in sorted(paths):
        if not _regular_file(base_resolved, path):
            raise ValueError("product module must be a regular file: %s" % path.relative_to(base))
        yield path, path.relative_to(base).as_posix()
