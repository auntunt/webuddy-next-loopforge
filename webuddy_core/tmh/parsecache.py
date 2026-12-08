"""Per-repository, content-verified cache for derived parse results."""
from __future__ import annotations

import hashlib
import json
import os
import sqlite3
import stat
from pathlib import Path

from .config import tmh_dir
from .fsutil import MAX_FILE_BYTES, decode_file, is_safe_regular_file, open_db, read_regular_bytes

SCHEMA_VERSION = "9"


class ParseCache:
    def __init__(self, root: Path):
        self.root = root.resolve()
        self.db = None
        self.hits = 0
        self.miss_paths: set = set()
        self.seen: dict[str, set] = {}
        directory = tmh_dir(self.root) / "cache"
        path = directory / "parse.db"
        artifacts = [path, *(directory / ("parse.db" + suffix) for suffix in ("-journal", "-wal", "-shm"))]
        for attempt in range(2):
            try:
                for entry in (directory.parent, directory, *artifacts):
                    if entry.is_symlink() or not entry.resolve().is_relative_to(self.root):
                        return
                if any(p.exists() and not stat.S_ISREG(p.lstat().st_mode) for p in artifacts):
                    return
                directory.mkdir(parents=True, exist_ok=True)
                if not os.access(directory, os.W_OK) or (path.exists() and not os.access(path, os.W_OK)):
                    return
                self.db = open_db(path, timeout=15.0)
                self.db.execute("PRAGMA busy_timeout=5000")
                with self.db:
                    self.db.execute("BEGIN IMMEDIATE")
                    self.db.execute("CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT)")
                    ver = self.db.execute("SELECT v FROM meta WHERE k='schema'").fetchone()
                    if not ver or ver[0] != SCHEMA_VERSION:
                        self.db.execute("DROP TABLE IF EXISTS entries")
                        self.db.execute("INSERT OR REPLACE INTO meta VALUES('schema', ?)", (SCHEMA_VERSION,))
                    self.db.execute("CREATE TABLE IF NOT EXISTS entries(kind TEXT, path TEXT, stat TEXT, "
                                    "sha TEXT, payload TEXT, PRIMARY KEY(kind, path))")
                return
            except (OSError, RuntimeError, sqlite3.Error) as exc:
                self._disconnect()
                # Locks, read-only mounts and I/O errors do not establish corruption.
                if attempt or not isinstance(exc, sqlite3.DatabaseError):
                    return
                code = getattr(exc, "sqlite_errorcode", 0) & 255
                # SQLITE_CORRUPT (11) and SQLITE_NOTADB (26), including extended codes.
                if code not in (11, 26) and str(exc) not in (
                        "file is not a database", "database disk image is malformed"):
                    return
                try:
                    for artifact in artifacts:
                        artifact.unlink(missing_ok=True)
                except OSError:
                    return

    def _disconnect(self):
        if self.db is not None:
            try:
                self.db.close()
            except sqlite3.Error:
                pass
            self.db = None

    def get(self, kind: str, rp: str, p: Path, compute):
        """Return compute(text) for file p, cached. compute receives the decoded text (or None)."""
        self.seen.setdefault(kind, set()).add(rp)
        if not is_safe_regular_file(self.root, p):
            return None
        try:
            st = p.lstat()
        except OSError:
            return None
        if st.st_size > MAX_FILE_BYTES:
            return compute(None)
        raw = read_regular_bytes(p.absolute(), MAX_FILE_BYTES, root=self.root)
        if raw is None:
            return compute(None)
        try:
            rp.encode("utf-8")
            cacheable = self.db is not None
        except UnicodeEncodeError:
            cacheable = False
        if not cacheable:
            self.miss_paths.add(rp)
            return compute(decode_file(p, raw))

        stamp = f"{st.st_size}:{st.st_mtime_ns}"
        sha = hashlib.sha256(raw).hexdigest()
        key = (kind, rp)
        try:
            row = self.db.execute("SELECT stat, sha, payload FROM entries WHERE kind=? AND path=?", key).fetchone()
            if row and row[1] == sha:
                try:
                    val = json.loads(row[2])
                except (TypeError, ValueError):
                    with self.db:
                        self.db.execute("DELETE FROM entries WHERE kind=? AND path=? AND sha=?", (*key, sha))
                else:
                    if row[0] != stamp:
                        with self.db:
                            self.db.execute("UPDATE entries SET stat=? WHERE kind=? AND path=? AND sha=?",
                                            (stamp, *key, sha))
                    self.hits += 1
                    return val
        except sqlite3.Error:
            cacheable = False

        self.miss_paths.add(rp)
        val = compute(decode_file(p, raw))
        if cacheable:
            try:
                with self.db:
                    self.db.execute("INSERT OR REPLACE INTO entries VALUES(?,?,?,?,?)",
                                    (*key, stamp, sha, json.dumps(val, ensure_ascii=True)))
            except sqlite3.Error:
                pass
        return val

    @property
    def misses(self) -> int:
        return len(self.miss_paths)

    def close(self) -> None:
        if self.db is None:
            return
        try:
            with self.db:
                for kind, paths in self.seen.items():
                    known = self.db.execute("SELECT path FROM entries WHERE kind=?", (kind,)).fetchall()
                    gone = [(kind, path) for (path,) in known if path not in paths]
                    self.db.executemany("DELETE FROM entries WHERE kind=? AND path=?", gone)
        except sqlite3.Error:
            pass
        finally:
            self._disconnect()
