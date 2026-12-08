"""Evidence packages: an append-only, hash-chained record of what was checked and who signed.

A ticket's acceptance used to be a status change that left nothing behind. An evidence package is the thing
left behind: one JSON line per record (the snapshot taken when the change is handed over for acceptance, a
screenshot added, an internal review, a sign-off link issued, the signature or the rejection). Each record
carries the hash of the one before it, so editing or deleting any line breaks every hash after it, and
`check` says where. The package belongs to the client; `html` renders it as a single page they can keep.

Used by the platform (tmh/platform/signoff.py, one package per ticket) and the CLI (`tmh accept evidence`,
one package per task contract).
"""
from __future__ import annotations

import hashlib
import json
import math
import os
import time
from contextlib import contextmanager
from pathlib import Path
from threading import Lock

GENESIS = "0" * 64
_fallback_lock = Lock()


@contextmanager
def _append_lock(path: Path):
    """Serialize writers on a stable sibling file, including creation of the log."""
    real_path = path.resolve()
    lock_path = real_path.with_name(real_path.name + ".lock")
    if lock_path.is_symlink():
        raise ValueError("证据包锁文件不能是符号链接")
    flags = os.O_RDWR | os.O_CREAT | os.O_APPEND | getattr(os, "O_NOFOLLOW", 0)
    with os.fdopen(os.open(lock_path, flags, 0o666), "a+b") as lock:
        try:
            import fcntl
        except ImportError:
            try:
                import msvcrt
            except ImportError:
                with _fallback_lock:
                    yield
                return
            lock.seek(0)
            msvcrt.locking(lock.fileno(), msvcrt.LK_LOCK, 1)
        else:
            fcntl.flock(lock.fileno(), fcntl.LOCK_EX)
        yield  # closing the descriptor releases either OS lock


def _append_line(path: Path, record: dict) -> None:
    """Append under the caller's lock, repairing a missing final delimiter."""
    line = json.dumps(record, ensure_ascii=True, allow_nan=False).encode("ascii") + b"\n"
    with path.open("a+b") as stream:
        if stream.seek(0, 2):
            stream.seek(-1, 2)
            if stream.read(1) != b"\n":
                line = b"\n" + line
        stream.write(line)
        stream.flush()


def now() -> str:
    return time.strftime("%Y-%m-%d %H:%M:%S")


def canon(obj) -> str:
    return json.dumps(obj, ensure_ascii=False, allow_nan=False, sort_keys=True, separators=(",", ":"))


def digest(rec: dict) -> str:
    return hashlib.sha256(canon({k: v for k, v in rec.items() if k != "hash"}).encode("utf-8")).hexdigest()


def _reject_non_finite(value: str):
    raise ValueError("记录包含非有限数：" + value)


def _finite_float(value: str) -> float:
    number = float(value)
    if not math.isfinite(number):
        _reject_non_finite(value)
    return number


def read(path: Path) -> list[dict]:
    path = Path(path)
    if not path.exists():
        return []
    out = []
    for line in path.read_bytes().split(b"\n"):
        line = line.removesuffix(b"\r")
        if not line.strip(b" \t"):
            continue
        try:
            record = json.loads(line.decode("utf-8"), parse_constant=_reject_non_finite, parse_float=_finite_float)
        except (ValueError, RecursionError):
            record = None
        if not isinstance(record, dict):
            record = {"kind": "unreadable", "_unreadable": True, "raw": line.decode("utf-8", errors="replace")[:200]}
        out.append(record)
    return out


def check(recs: list[dict]) -> tuple[bool, str]:
    """(intact, problem): every record's hash matches its content and links to the one before it."""
    if not isinstance(recs, list):
        return False, "记录字段不是列表"
    prev = GENESIS
    for i, r in enumerate(recs, 1):
        if not isinstance(r, dict) or r.get("_unreadable") or r.get("kind") == "unreadable":
            return False, "第 %d 条记录不是合法 JSON（被改过）" % i
        if type(r.get("seq")) is not int or r["seq"] != i or not isinstance(r.get("prev"), str) or r["prev"] != prev:
            return False, "第 %d 条记录的顺序或前一条哈希对不上（有记录被删除、插入或调换）" % i
        try:
            matches = isinstance(r.get("hash"), str) and digest(r) == r["hash"]
        except (TypeError, ValueError, RecursionError):  # includes unencodable lone surrogates
            matches = False
        if not matches:
            return False, "第 %d 条记录（%s）的内容和哈希对不上（被改过）" % (i, r.get("kind"))
        prev = r["hash"]
    return True, ""


def head(recs: list[dict]) -> str:
    return recs[-1]["hash"] if recs else GENESIS


def append(path: Path, kind: str, by: str, data: dict) -> dict:
    """Add one record. Refuses to extend a chain that no longer checks out: a broken package stays visibly broken."""
    if not isinstance(kind, str) or kind == "unreadable":
        raise ValueError("记录类型非法或为保留字：unreadable")
    by = by or ""
    canon([by, data])  # Validate caller input before creating the directory or lock.
    real_path = Path(path).resolve()
    real_path.parent.mkdir(parents=True, exist_ok=True)
    with _append_lock(real_path):
        recs = read(real_path)
        ok, why = check(recs)
        if not ok:
            raise ValueError("证据包已被改动，不能再追加：%s" % why)
        rec = {"seq": len(recs) + 1, "ts": now(), "kind": kind, "by": by, "data": data, "prev": head(recs)}
        rec["hash"] = digest(rec)
        _append_line(real_path, rec)
        return rec


def latest(recs: list[dict], kind: str) -> dict | None:
    for r in reversed(recs):
        if r.get("kind") == kind:
            return r
    return None


def since(recs: list[dict], seq: int) -> list[dict]:
    return [r for r in recs if r.get("seq", 0) > seq]


# ---------------------------------------------------------------- page

CSS = ("*{box-sizing:border-box}body{font:15px/1.7 -apple-system,'PingFang SC','Microsoft YaHei',sans-serif;color:#1d2433;background:#fff;"
       "max-width:860px;margin:0 auto;padding:24px 16px 48px}h1{font-size:22px;margin:0 0 4px;text-wrap:balance}"
       "h2{font-size:16px;margin:28px 0 8px;padding-top:12px;border-top:1px solid #e3e7ef}.sub{color:#5b6475;font-size:13px}"
       "table{border-collapse:collapse;width:100%;margin:8px 0;font-variant-numeric:tabular-nums}"
       "th,td{border:1px solid #dfe3eb;padding:6px 10px;text-align:left;vertical-align:top}th{background:#f4f6fa;font-weight:600}"
       ".wrap{overflow-x:auto}.ok{color:#1a7f37}.bad{color:#c62828}.warn{color:#9a6700}.tag{display:inline-block;padding:0 8px;border-radius:10px;"
       "font-size:12px;background:#eef1f6}.seal{border:2px solid #1a7f37;border-radius:8px;padding:12px 16px;margin:12px 0}"
       ".seal.bad{border-color:#c62828}.pv a{display:inline-block;padding:10px 18px;background:#1d4ed8;color:#fff;border-radius:6px;text-decoration:none;font-weight:600}"
       "img{max-width:100%;border:1px solid #dfe3eb;border-radius:4px;margin:4px 0}"
       "code{background:#f1f3f7;padding:0 4px;border-radius:3px;word-break:break-all}ul{padding-left:20px}"
       "@media print{body{padding:0}h2{break-after:avoid}table{break-inside:avoid}}")


def page(title: str, body: str, extra_css: str = "") -> str:
    import html as H
    return ("<!doctype html><html lang=zh><meta charset=utf-8><meta name=viewport content='width=device-width,initial-scale=1'>"
            "<meta name=robots content=noindex><title>%s</title><style>%s%s</style><body>%s</body></html>" % (H.escape(title), CSS, extra_css, body))


# ---------------------------------------------------------------- export for third parties
# The package leaves tmh as an in-toto Statement v1 (https://in-toto.io/Statement/v1): the subject is the
# chain's head hash (and the commit the change landed in, when known), the predicate carries every record, so
# anyone can recompute the chain without tmh. The hashes carry no key: a file that is consistent with itself
# proves nothing on its own, since whoever edits a record can recompute every hash after it. What proves the
# records were not changed is a hash the client wrote down when it signed (the sign-off page shows it) still being
# in the chain, with the same records before it.
STATEMENT = "https://in-toto.io/Statement/v1"
PREDICATE = "https://tmh.dev/evidence/v1"
ACCEPTED_PREDICATES = frozenset({PREDICATE, "https://webuddy.ai/evidence/v1"})
MIN_ANCHOR = 32  # hex characters of a kept hash we accept: shorter prefixes can be matched by trial edits


def _statement_integrity(subject: list, summary: object) -> str:
    return hashlib.sha256(canon({"subject": subject, "summary": summary}).encode("utf-8")).hexdigest()


def statement(name: str, recs: list[dict], summary: dict, commit: str = "") -> dict:
    subject = [{"name": name, "digest": {"sha256": head(recs)}}]
    if commit and len(commit) == 40:
        subject.append({"name": name + " 的代码提交", "digest": {"gitCommit": commit}})
    return {"_type": STATEMENT, "subject": subject, "predicateType": PREDICATE,
            "predicate": {"exported": now(), "summary": summary,
                          "integrity": _statement_integrity(subject, summary),
                          "records": recs}}


def payload(st: dict) -> bytes:
    """The bytes a signature covers: the statement without its signature, in canonical JSON."""
    return canon({k: v for k, v in st.items() if k != "signature"}).encode("utf-8")


def check_signature(st: dict, key: str = "") -> tuple[str, str]:
    """("none" | "good" | "bad" | "other-key" | "unverifiable", note) for the statement's signature; key is the
    provider's fingerprint. Asking for a key makes a missing or uncheckable signature a failure, never a pass."""
    sig = st.get("signature")
    key = (key or "").strip()
    if sig is None:
        if key:
            return "bad", "你要求签名出自 %s，但文件里没有签名：签名可能被去掉了" % key
        return "none", "没有签名：证明不了这份文件是谁导出的"
    if not isinstance(sig, dict) or not isinstance(sig.get("sig"), str) or not sig["sig"]:
        return "bad", "签名字段不完整：文件被改过"
    try:
        from . import sign
    except ImportError:
        return ("bad" if key else "unverifiable"), "未安装签名验证模块；所以没法确认签名%s" % ("，按你的要求判为不可信" if key else "")
    try:
        ok, fp = sign.verify(sig, payload(st))
    except sign.Unverifiable as e:
        return ("bad" if key else "unverifiable"), "%s；所以没法确认签名%s" % (e, "，按你的要求判为不可信" if key else "")
    except (TypeError, ValueError, AttributeError, RecursionError):
        return "bad", "签名或声明内容格式非法"
    if not ok:
        return "bad", "签名不对：文件在签名之后被改过，或签名是伪造的"
    if key and fp != key:
        return "other-key", "签名有效，但签名公钥是 %s，不是你给的 %s：不是你认识的那个乙方导出的" % (fp, key)
    return "good", "签名有效，签名公钥指纹 %s%s" % (fp, "，和你给的一致" if key else "（请和乙方公布的指纹对一下，核对时加 --key 指纹）")


def verify_statement(st: dict, anchor: str = "", key: str = "", marked: bool = False) -> tuple[str, list]:
    """What a client's auditor runs on an exported package. Returns (verdict, notes): "bad" (not ours, broken, or
    the kept hash is not in it), "consistent" (holds together, but nothing outside the file vouches for it), or
    "anchored" (the hash the client kept is in the chain: every record up to it is exactly what was there then).
    With marked, each note comes as (mark, text): "✓" fine, "!" a gap to know about, "✗" why it failed."""
    out = []

    def done(verdict):
        return verdict, (out if marked else [n for _, n in out])

    if (not isinstance(st, dict) or not isinstance(st.get("_type"), str) or st["_type"] != STATEMENT
            or not isinstance(st.get("predicateType"), str) or st["predicateType"] not in ACCEPTED_PREDICATES):
        out.append(("✗", "不是 tmh 导出的证据包（类型不对）"))
        return done("bad")
    predicate = st.get("predicate")
    if not isinstance(predicate, dict) or not isinstance(predicate.get("records"), list):
        out.append(("✗", "声明缺少合法的 predicate.records 记录列表"))
        return done("bad")
    recs = predicate["records"]
    if not recs:
        out.append(("✗", "证据链为空，无法通过校验"))
        return done("bad")
    ok, why = check(recs)
    if not ok:
        out.append(("✗", why))
        return done("bad")
    out.append(("✓", "哈希链自洽：%d 条记录，逐条重算一致" % len(recs)))
    sv, sn = check_signature(st, key)
    out.append(({"good": "✓", "none": "!", "unverifiable": "!"}.get(sv, "✗"), sn))
    if sv in ("bad", "other-key"):
        return done("bad")
    subjects = st.get("subject")
    if not isinstance(subjects, list) or any(
        not isinstance(x, dict) or not isinstance(x.get("digest"), dict)
        or ("sha256" in x["digest"] and not isinstance(x["digest"]["sha256"], str))
        or ("gitCommit" in x["digest"] and (
            not isinstance(x["digest"]["gitCommit"], str)
            or len(x["digest"]["gitCommit"]) != 40
            or any(c not in "0123456789abcdefABCDEF" for c in x["digest"]["gitCommit"])
        ))
        for x in subjects
    ):
        out.append(("✗", "声明的 subject 或 digest 字段格式非法"))
        return done("bad")
    sha = next((x["digest"]["sha256"] for x in subjects if "sha256" in x["digest"]), None)
    if sha is None:
        out.append(("✗", "声明缺少 sha256 摘要"))
        return done("bad")
    if sha != head(recs):
        out.append(("✗", "声明里的摘要 %s 和记录算出来的 %s 对不上" % (sha[:12], head(recs)[:12])))
        return done("bad")
    expected_integrity = predicate.get("integrity")
    if expected_integrity is not None:
        if (not isinstance(expected_integrity, str)
                or _statement_integrity(subjects, predicate.get("summary")) != expected_integrity):
            out.append(("✗", "声明的 subject / summary / gitCommit 摘要对不上（被篡改）"))
            return done("bad")
    if not anchor:
        out.append(("!", "没有核对你另外记下的哈希：文件只证明自身前后一致，改过记录的人也能重算出一致的文件"))
        return done("consistent")
    anchor = anchor.strip().lower()
    if len(anchor) < MIN_ANCHOR or any(c not in "0123456789abcdef" for c in anchor):
        out.append(("✗", "记下的哈希要至少 %d 位十六进制字符（签收页上显示的完整哈希）" % MIN_ANCHOR))
        return done("bad")
    at = next((i for i, r in enumerate(recs) if r.get("hash", "").startswith(anchor)), None)
    if at is None:
        out.append(("✗", "你记下的哈希不在这份记录里：签收时看到的记录被改过或被替换了"))
        return done("bad")
    r = recs[at]
    out.append(("✓", "你记下的哈希是第 %d 条（%s，%s %s）：它和之前的 %d 条记录与当时完全一致" % (at + 1, r.get("kind"), r.get("by", ""), r.get("ts", ""), at + 1)))
    later = recs[at + 1:]
    if later:
        out.append(("!", "之后又追加了 %d 条：%s（这几条不在你记下的哈希之内，只由文件自身和签名担保）" % (len(later), "、".join("%s（%s）" % (x.get("kind"), x.get("ts", "")) for x in later[:8]))))
    return done("anchored")
