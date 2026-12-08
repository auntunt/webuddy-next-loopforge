"""Content identity of indexed source; never infer an old index from current HEAD."""
import hashlib
import json
import os
import stat
import subprocess
from datetime import datetime, timezone
from itertools import chain
from pathlib import Path

try:
    from .bridge import _is_sensitive_rel_path
except ImportError:
    import sys as _sys
    _parent_dir = str(Path(__file__).resolve().parents[1])
    if _parent_dir not in _sys.path:
        _sys.path.insert(0, _parent_dir)
    from bridge import _is_sensitive_rel_path  # type: ignore
from .fsutil import MAX_FILE_BYTES, is_safe_regular_file, iter_files, read_regular_bytes


def _stream_sha256(p: Path, root: Path, limit: int = MAX_FILE_BYTES) -> str | None:
    """Compute SHA256 of a bounded regular file via chunked streaming without loading it all into RAM."""
    directory = None
    try:
        p = p.parent.resolve() / p.name
        if not p.is_relative_to(root):
            return None
        st = p.lstat()
        if not stat.S_ISREG(st.st_mode) or st.st_size > limit:
            return None
        name = p
        if os.open in os.supports_dir_fd:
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
            h = hashlib.sha256()
            total = 0
            for chunk in iter(lambda: f.read(65536), b""):
                total += len(chunk)
                if total > limit:
                    return None
                h.update(chunk)
            return h.hexdigest()
    except (OSError, ValueError, RuntimeError):
        return None
    finally:
        if directory is not None:
            os.close(directory)


def snapshot(root):
    root = Path(root).resolve()
    files = {}
    proposal = root / ".tmh/knowledge/structure.json"
    for path in chain(iter_files(root), (proposal,)):
        if is_safe_regular_file(root, path):
            rp = path.relative_to(root).as_posix()
            if _is_sensitive_rel_path(rp):
                continue
            raw = read_regular_bytes(path, root=root)
            if raw is not None:
                files[rp] = raw
    return files


def digest(files):
    hashed = {}
    for p, b in sorted(files.items()):
        hashed[p] = b if isinstance(b, str) else hashlib.sha256(b).hexdigest()
    return hashlib.sha256(json.dumps(hashed, sort_keys=True).encode()).hexdigest()


def digest_root(root) -> str:
    """Stream-hash repository source files without retaining file contents in memory."""
    root = Path(root).resolve()
    hashed = {}
    proposal = root / ".tmh/knowledge/structure.json"
    for path in chain(iter_files(root), (proposal,)):
        if is_safe_regular_file(root, path):
            rp = path.relative_to(root).as_posix()
            if _is_sensitive_rel_path(rp):
                continue
            sha = _stream_sha256(path, root)
            if sha is not None:
                hashed[rp] = sha
    return hashlib.sha256(json.dumps(hashed, sort_keys=True).encode()).hexdigest()


def metadata(root, files):
    root = Path(root).resolve()
    command = ["git", "-C", str(root), "-c", "core.quotepath=off", "-c", "core.fsmonitor=false"]

    def git(*args):
        try:
            result = subprocess.run([*command, *args], capture_output=True, timeout=15)
            return result.stdout.decode("utf-8", errors="replace").rstrip("\n") if result.returncode == 0 else None
        except (OSError, subprocess.SubprocessError):
            return None

    toplevel = git("rev-parse", "--show-toplevel")
    head = ""
    if toplevel and Path(toplevel).resolve() == root:
        head = git("rev-parse", "--verify", "HEAD") or ""
    dirty = git("status", "--porcelain", "--untracked-files=all", "--", ".", ":(exclude).tmh") if head else None
    proposal = ".tmh/knowledge/structure.json"
    if head and dirty == "":
        names = b"".join(os.fsencode(name) + b"\0" for name in files if name != proposal)
        if names:
            try:
                result = subprocess.run([*command, "check-ignore", "-z", "--stdin"], input=names,
                                        capture_output=True, timeout=15)
                if result.returncode != 1:
                    dirty = "ignored" if result.returncode == 0 else "unknown"
            except (OSError, subprocess.SubprocessError):
                dirty = "unknown"
    content = digest(files)
    parser = hashlib.sha256(b''.join(p.read_bytes() for p in sorted(Path(__file__).parent.glob('*.py')))).hexdigest()
    return {
        'source_version': head if head and dirty == '' else 'snapshot:' + content,
        'git_commit': head,
        'snapshot_sha256': content,
        'parser_version': parser,
        'generated_at': datetime.now(timezone.utc).isoformat(),
        'index_revision': hashlib.sha256((content + parser).encode()).hexdigest(),
        'scope': 'repository text candidates; build/VCS/cache directories excluded',
        'file_count': len(files),
    }
