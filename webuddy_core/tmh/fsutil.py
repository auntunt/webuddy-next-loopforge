"""Repository traversal, tolerant text decoding and small git helpers (stdlib only)."""
from __future__ import annotations

import codecs
import errno
import fnmatch
import hashlib
import io
import os
import re
import shutil
import stat
import subprocess
import tempfile
import tokenize
from pathlib import Path
from typing import Iterator

SKIP_DIRS = {
    ".git", ".svn", ".hg", ".idea", ".vs", ".vscode", ".tmh", ".claude", ".agents", ".codex",
    "node_modules", "bower_components", "mvn-repo", "target", "build", "out", "bin", "obj", "dist",
    ".gradle", ".mvn", "__pycache__", ".venv", "venv", "logs", "TestResults", "vendor", "__MACOSX",
}
# These are inventory hints only. Source files need no framework parser to be cited.
SOURCE_SUFFIXES = {
    ".java", ".kt", ".kts", ".groovy", ".scala", ".go", ".py", ".cs", ".vb", ".fs",
    ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".vue", ".svelte", ".sql", ".prisma", ".graphql", ".proto",
    ".jsp", ".aspx", ".cshtml", ".sh", ".ps1", ".bat", ".cmd", ".rb", ".rs", ".php",
    ".c", ".cc", ".cpp", ".h", ".hpp", ".swift", ".dart", ".ex", ".exs",
}
TEXT_SUFFIXES = SOURCE_SUFFIXES | {
    ".xml", ".properties", ".yml", ".yaml", ".json", ".jspf", ".tag", ".ftl", ".vm", ".html", ".htm", ".css",
    ".vbhtml", ".razor", ".ascx", ".asax", ".ashx", ".asmx", ".master", ".svc", ".config", ".csproj",
    ".vbproj", ".fsproj", ".sln", ".props", ".targets", ".gradle", ".conf", ".ini", ".txt", ".md", ".jrxml",
    ".pkb", ".pks", ".prc", ".trg", ".xmi", ".asp", ".dockerfile", ".toml", ".edmx", ".mod",
}
TEXT_NAMES = {"Dockerfile", "Jenkinsfile", "Makefile", "packages.config", "pom.xml", "mvnw", "gradlew"}
MAX_FILE_BYTES = 2 * 1024 * 1024


def open_db(path, **kw):
    """sqlite3.connect with a journal mode that works on mounted/synced folders.

    The default DELETE journal fails ("disk I/O error") on mounts that forbid
    unlinking files (sandboxed VMs, some network/sync drives); TRUNCATE keeps the
    journal file and only empties it, which works everywhere.
    """
    import sqlite3
    db = sqlite3.connect(str(path), **kw)
    try:
        db.execute("PRAGMA journal_mode=TRUNCATE")
    except sqlite3.Error:
        pass
    return db


def remove_file(p: Path) -> None:
    """Delete a derived file; where deleting is not allowed, empty it instead (readers treat empty as absent)."""
    try:
        p.unlink()
    except FileNotFoundError:
        pass
    except OSError:
        p.write_bytes(b"")


def replace_file(src: Path, dst: Path) -> None:
    """Replace atomically, staging a cross-filesystem copy beside the destination if needed."""
    if dst.is_symlink():
        raise ValueError(f"destination is a symlink: {dst}")
    try:
        src.replace(dst)
        return
    except OSError:
        if dst.is_symlink():
            raise ValueError(f"destination is a symlink: {dst}")
    # Never open the destination for writing. A link installed during the copy
    # is replaced by rename, and an interrupted copy leaves the old file intact.
    fd, name = tempfile.mkstemp(dir=dst.parent)
    temp = Path(name)
    try:
        with os.fdopen(fd, "wb") as stage, src.open("rb") as source:
            shutil.copyfileobj(source, stage)
        os.replace(temp, dst)
    finally:
        temp.unlink(missing_ok=True)
    try:
        src.unlink()
    except OSError:
        pass


def is_safe_regular_file(root: Path, p: Path) -> bool:
    try:
        return stat.S_ISREG(p.lstat().st_mode) and p.resolve().is_relative_to(root.resolve())
    except (OSError, RuntimeError):
        return False


def walk_entries(root: Path):
    """Include rejected leaf entries so scanners can report why they skipped a file."""
    root = Path(root).resolve()
    for dirpath, dirnames, filenames in os.walk(root):
        directory = Path(dirpath)
        rel_dir = "." if directory == root else directory.relative_to(root).as_posix()
        dirnames[:] = sorted(
            d for d in dirnames
            if d not in SKIP_DIRS
            and (not d.startswith(".") or (rel_dir == "." and d == ".github"))
            and not (directory / d).is_symlink()
        )
        for name in sorted(filenames):
            yield directory / name


def iter_files(root: Path, include_binary_names: bool = False) -> Iterator[Path]:
    """Yield repository files, pruning build output and VCS directories."""
    root = root.resolve()
    for p in walk_entries(root):
        if (is_text_candidate(p) or include_binary_names) and is_safe_regular_file(root, p):
            yield p


def is_text_candidate(p: Path) -> bool:
    return p.suffix.lower() in TEXT_SUFFIXES or p.name in TEXT_NAMES


_JAVA_UESC = None


def _java_unescape(text: str) -> str:
    """Decompiled Java often spells Chinese as \\u5355\\u636e. Java itself translates these before lexing,
    so decoding them (non-ASCII only, never quotes/newlines) keeps meaning and line numbers while making
    messages, comments and SQL readable and searchable by their Chinese business terms."""
    global _JAVA_UESC
    import re
    if _JAVA_UESC is None:
        _JAVA_UESC = re.compile(r"(?<!\\)((?:\\\\)*)\\u+([0-9a-fA-F]{4})")

    def sub(m):
        cp = int(m.group(2), 16)
        return m.group(1) + chr(cp) if cp >= 0x80 and not 0xD800 <= cp <= 0xDFFF else m.group(0)
    return _JAVA_UESC.sub(sub, text)


def read_text(p: Path) -> str | None:
    """Decode a source file. Legacy Chinese projects are often GBK, so fall back to it."""
    return _read_text(p)


def read_regular_bytes(p: Path, limit: int = MAX_FILE_BYTES, *, root: Path | None = None) -> bytes | None:
    """Read a bounded regular file. Pin repository directories during the open."""
    directory = None
    try:
        if root is not None:
            p = p.parent.resolve() / p.name
            if not p.is_relative_to(root):
                return None
        st = p.lstat()
        if not stat.S_ISREG(st.st_mode) or st.st_size > limit:
            return None
        name = p
        if root is not None and os.open in os.supports_dir_fd:
            relative = p.relative_to(root)
            flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
            directory = os.open(root, flags)
            for part in relative.parts[:-1]:
                child = os.open(part, flags, dir_fd=directory)
                os.close(directory)
                directory = child
            name = relative.name
        flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NONBLOCK", 0) | getattr(os, "O_NOFOLLOW", 0)
        fd = os.open(name, flags, dir_fd=directory)
        with os.fdopen(fd, "rb") as f:
            opened = os.fstat(f.fileno())
            if not stat.S_ISREG(opened.st_mode) or opened.st_size > limit or not os.path.samestat(st, opened):
                return None
            raw = f.read(limit + 1)
            return raw if len(raw) <= limit else None
    except (OSError, ValueError, RuntimeError):
        return None
    finally:
        if directory is not None:
            os.close(directory)


def _read_text(p: Path) -> str | None:
    raw = read_regular_bytes(p, MAX_FILE_BYTES)
    return decode_file(p, raw) if raw is not None else None


def decode_file(p: Path, raw: bytes) -> str | None:
    suffix = p.suffix.lower()
    if suffix == ".py" and b"\0" not in raw:
        try:
            encoding, _ = tokenize.detect_encoding(io.BytesIO(raw).readline)
            text = raw.decode(encoding)
            return None if "\0" in text else text
        except (SyntaxError, UnicodeError, LookupError):
            pass
    text = decode_source(raw)
    if text and suffix in (".java", ".properties") and "\\u" in text:
        return _java_unescape(text)
    return text


def decode_source(raw: bytes) -> str | None:
    for boms, encoding in (((codecs.BOM_UTF32_LE, codecs.BOM_UTF32_BE), "utf-32"),
                           ((codecs.BOM_UTF16_LE, codecs.BOM_UTF16_BE), "utf-16")):
        if raw.startswith(boms):
            try:
                text = raw.decode(encoding)
            except UnicodeDecodeError:
                return None
            return None if "\0" in text else text
    if b"\0" in raw:
        return None
    for enc in ("utf-8-sig", "gb18030"):
        try:
            return raw.decode(enc)
        except UnicodeDecodeError:
            continue
    return raw.decode("utf-8", errors="replace")


def rel(root: Path, p: Path) -> str:
    try:
        try:
            resolved = p.resolve(strict=True)
        except FileNotFoundError:
            resolved = p.resolve()
        except OSError as exc:
            if exc.errno == errno.ELOOP:
                raise ValueError(f"cannot resolve {p}") from exc
            raise
        return resolved.relative_to(root.resolve()).as_posix()
    except RuntimeError as exc:
        raise ValueError(f"cannot resolve {p}") from exc


def match_any(path: str, globs: list[str]) -> bool:
    """Glob match where "**/" may also match zero directories and bare names match basenames."""
    name = path.rsplit("/", 1)[-1]
    for g in globs:
        if fnmatch.fnmatch(path, g) or fnmatch.fnmatch("/" + path, g) or ("/" not in g and fnmatch.fnmatch(name, g)):
            return True
        if g.startswith("**/") and fnmatch.fnmatch(path, g[3:]):
            return True
    return False


def sha256_file(p: Path) -> str:
    h = hashlib.sha256()
    with open(p, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def git(root: Path, *args: str) -> str | None:
    try:
        # quotepath off: Chinese file names come back as names, not as "\350\257..." escapes
        r = subprocess.run(["git", "-C", str(root), "-c", "core.quotepath=off", "-c", "core.fsmonitor=false", *args], capture_output=True, timeout=60)
    except (OSError, subprocess.TimeoutExpired):
        return None
    return r.stdout.decode("utf-8", errors="replace").rstrip("\n") if r.returncode == 0 else None


def git_head(root: Path) -> str | None:
    return git(root, "rev-parse", "HEAD")


def git_changed_files(root: Path, base: str | None) -> list[str] | None:
    """Files changed relative to base (committed + staged + unstaged + untracked)."""
    if git(root, "rev-parse", "--is-inside-work-tree") != "true":
        return None
    revision = base or git_head(root)
    if revision:
        changed = git(root, "diff", "--name-only", "-z", revision, "--")
        if changed is None:
            return None
    else:
        changed = (git(root, "diff", "--cached", "--name-only", "-z") or "") + (
            git(root, "diff", "--name-only", "-z") or "")
    untracked = git(root, "ls-files", "-z", "--others", "--exclude-standard") or ""
    return sorted(set((changed + untracked).split("\0")) - {""})


def _git_path(header: str) -> str:
    path = header.rstrip("\t")
    if path.startswith('"') and path.endswith('"'):
        # Git's C-style escapes represent bytes (including octal UTF-8).
        def unescape(match):
            token = match[1]
            if token[:1].isdigit():
                return bytes([int(token, 8)])
            return {b"a": b"\a", b"b": b"\b", b"t": b"\t", b"n": b"\n",
                    b"v": b"\v", b"f": b"\f", b"r": b"\r"}.get(token, token)
        return re.sub(rb"\\([0-7]{3}|.)", unescape, path[1:-1].encode()).decode(errors="replace")
    return path


def git_changed_lines(root: Path, base: str | None) -> dict[str, list[tuple[int, int]]]:
    """New-side line ranges changed relative to base, per file (untracked files: whole file)."""
    out: dict[str, list[tuple[int, int]]] = {}
    d = git(root, "diff", "-U0", "--no-color", base or "HEAD", "--") or ""
    cur = None
    in_header = previous_old = False
    for line in d.split("\n"):
        if line.startswith("diff --git "):
            cur = None
            in_header = True
        elif in_header and previous_old and line.startswith("+++ "):
            path = _git_path(line[4:])
            cur = path[2:] if path.startswith("b/") else None
            in_header = False
        elif cur and line.startswith("@@"):
            m = re.match(r"@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@", line)
            if m:
                start, n = int(m.group(1)), int(m.group(2) or 1)
                out.setdefault(cur, []).append((start, start + max(n, 1) - 1))
        previous_old = in_header and line.startswith("--- ")
    for f in (git(root, "ls-files", "-z", "--others", "--exclude-standard") or "").split("\0"):
        if f:
            out[f] = [(1, 10 ** 9)]
    return out
