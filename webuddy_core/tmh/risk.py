"""Two-eight (80/20) red-line change classifier and AST semantic debouncer for TMH.

Zero external dependencies (Python standard library only).

Tiers:
- COMMENT_OR_FORMAT_ONLY -> gate=AUTO_PASS, exempt409=True, requireIndependentReview=False
- LOW_RISK               -> gate=FAST_TRACK, exempt409=False, requireIndependentReview=False
- RED_LINE               -> gate=STRICT_DUAL_REVIEW, exempt409=False, requireIndependentReview=True, require409Guard=True
"""
from __future__ import annotations

import ast
import difflib
import json
import os
import re
import subprocess
from pathlib import Path
from typing import Any

# File extension groups for semantic equivalence checks
_PY_EXTS = {".py", ".pyi"}
_JSON_EXTS = {".json"}
_JS_TS_EXTS = {".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs"}
_JSX_EXTS = {".jsx", ".tsx"}
_C_LIKE_EXTS = {
    ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs",
    ".java", ".go", ".cs", ".c", ".cc", ".cpp", ".h", ".hpp",
    ".rs", ".kt", ".kts", ".swift", ".php", ".scala",
}
_SQL_EXTS = {".sql"}
_HASH_COMMENT_EXTS = {".yml", ".yaml", ".sh", ".bash", ".zsh", ".toml", ".ini", ".cfg", ".conf"}
_DOC_STYLE_EXTS = {".md", ".markdown", ".txt", ".rst", ".adoc", ".css", ".scss", ".sass", ".less", ".svg"}

_JS_ASI_KEYWORDS = frozenset({"return", "throw", "break", "continue", "yield"})
_JS_REGEX_PREV_TOKENS = frozenset({
    "(", "[", "{", ",", ";", ":", "=", "!", "&", "|", "^", "~", "?",
    "+", "-", "*", "/", "%", "<", ">", "=>", "==", "===", "!=", "!==",
    "<=", ">=", "&&", "||", "+=", "-=", "*=", "/=", "%=", "??",
    "return", "throw", "case", "else", "yield", "await", "typeof", "void",
    "delete", "in", "of", "instanceof", "new",
})
_MULTI_CHAR_OPS = (
    "===", "!==", "==", "!=", "<=", ">=", "+=", "-=", "*=", "/=", "%=",
    "&&", "||", "++", "--", "->", "=>", "::", ":=", "<-", "<<", ">>", "??", "?.",
)
_PY_DIRECTIVE_RE = re.compile(
    r"#\s*(?:nosec|noqa|type:\s*ignore|pragma:\s*no\s*cover|pylint:\s*disable)\b[^\n]*",
    re.I,
)

# Test file detection
_TEST_DIR_PARTS = {"test", "tests", "__tests__", "spec", "specs"}
_TEST_FILE_RE = re.compile(
    r"(?:^test_.*\.py$|_test\.(?:py|go)$|\.(?:test|spec)\.(?:js|jsx|ts|tsx|mjs|cjs)$"
    r"|Tests?\.(?:java|cs|kt)$)",
    re.I,
)

# 1. DDL / Schema patterns
_DDL_PATH_RE = re.compile(
    r"(?:\.sql$|(?:/|^)(?:migrations?|migrate|alembic|flyway|liquibase|ddl|schema)(?:/|\.|_|-|$)|schema\.prisma$)",
    re.I,
)
_DDL_LINE_RE = re.compile(
    r"\b(?:CREATE\s+(?:OR\s+REPLACE\s+)?(?:TABLE|UNIQUE\s+INDEX|INDEX|VIEW|TRIGGER)"
    r"|ALTER\s+TABLE|DROP\s+(?:TABLE|INDEX|VIEW|COLUMN|DATABASE|SCHEMA)"
    r"|TRUNCATE\s+TABLE|ADD\s+COLUMN|DROP\s+COLUMN|MODIFY\s+COLUMN|RENAME\s+COLUMN"
    r"|FOREIGN\s+KEY"
    r"|op\.(?:add_column|drop_column|create_table|drop_table|alter_column|create_index|drop_index)"
    r"|migrations\.(?:AddField|RemoveField|AlterField|CreateModel|DeleteModel|RunSQL)"
    r"|migrationBuilder\.(?:AddColumn|DropColumn|CreateTable|DropTable|AlterColumn|Sql)"
    r"|Schema::create|AutoMigrate|create_table|add_column|drop_table|alter_table)\b",
    re.I,
)

# 2. Auth / Security patterns
_AUTH_PATH_RE = re.compile(
    r"(?:^|[/._-])(?:auth|authn|authz|acl|rbac|jwt|oauth|oidc|sso|token|permission|permissions|perms"
    r"|login|logout|signin|signup|secret|secrets|crypto|cipher|security|session|guard|policy|credential|credentials)(?:$|[/._-])",
    re.I,
)
_AUTH_LINE_RE = re.compile(
    r"(?:@(?:PreAuthorize|PostAuthorize|Secured|RolesAllowed|UseGuards|Roles|Public)\b"
    r"|\[(?:Authorize|AllowAnonymous)\b"
    r"|\b(?:rbac|acl|jwt|oauth|oidc|sso|bearer|authorize|authorization|permission|permissions"
    r"|require_auth|requireAuth|login_required|is_admin|isAdmin|check_permission|checkPermission"
    r"|verify_token|verifyToken|secret_key|SECRET_KEY|api_key|API_KEY|private_key|PRIVATE_KEY"
    r"|password_hash|sm2|sm3|sm4|hmac|csrf|cors|allow_any_repo"
    r"|SecurityFilterChain|HttpSecurity|WebSecurityConfigurerAdapter|UsernamePasswordAuthenticationFilter"
    r"|antMatchers|requestMatchers|permitAll|hasRole|hasAuthority"
    r"|AddAuthentication|AddAuthorization|UseAuthentication|UseAuthorization|ClaimsPrincipal|RequireAuthorization"
    r"|AuthGuard|RolesGuard|CanActivate)\b)",
    re.I,
)

# 3. Money / Settlement / State machine patterns
_MONEY_STATE_PATH_RE = re.compile(
    r"(?:^|[/._-])(?:payment|payments|pay|billing|ledger|settle|settlement|refund|refunds"
    r"|reimburse|reimbursement|expense|expenses|invoice|invoices|payroll|salary|wallet"
    r"|finance|treasury|checkout|pricing|order_service|state_machine|statechart|workflow_state)(?:$|[/._-])",
    re.I,
)
_STATE_MACHINE_LINE_RE = re.compile(
    r"\b(?:ALLOWED_TRANSITIONS|STATE_TRANSITIONS|VALID_TRANSITIONS|STATUS_TRANSITIONS"
    r"|TRANSITIONS|StateMachine|state_machine|transition_order_status|transition_status)\b"
    r"|\bclass\s+\w*(?:Status|State)\s*\("
    r"|\benum\s+\w*(?:Status|State)\b"
    r"|\bSET\s+\w*status\s*="
    r"|\.status\s*=(?!=)",
    re.I,
)
_MONEY_LINE_RE = re.compile(
    r"\b(?:amount_cents|amount|balance|settlement|settle|refund|reimburse|payment|payroll"
    r"|salary|ledger|invoice|commission|tax_rate|currency|Decimal\s*\(|price_cents|unit_price)\b",
    re.I,
)

# 4. Test assertion weakening patterns
_COMMENTED_ASSERT_RE = re.compile(
    r"^\s*(?:#|//|/\*)\s*(?:assert\b|self\.assert\w+|expect\s*\(|assert(?:Equal|Equals|True|False|Raises|Is|In|NotNull|Throws)\b"
    r"|(?:Assert|CollectionAssert|StringAssert)\.\w+\s*(?:<[^>]+>)?\s*\("
    r"|require\.\w+\s*\(|pytest\.raises\b)",
    re.I,
)
_SKIP_MARKER_RE = re.compile(
    r"(?:@(?:unittest\.)?(?:skip(?:If|Unless)?|expectedFailure)\b|@pytest\.mark\.(?:skip(?:if)?|xfail)\b|@skip\b"
    r"|\bself\.skipTest\s*\(|\bpytest\.(?:skip|xfail)\s*\(|\bunittest\.SkipTest\b"
    r"|\b(?:it|test|describe)\.skip\s*\(|\bx(?:it|test|describe)\s*\("
    r"|@(?:Ignore|Disabled)\b|\bt\.Skip(?:Now|f)?\s*\()",
)
_GENERIC_ASSERT_LINE_RE = re.compile(
    r"(?:\bassert\b|\bself\.assert\w+\s*\(|\bexpect\s*\(|\bpytest\.raises\s*\("
    r"|\b(?:Assert|CollectionAssert|StringAssert)\.\w+\s*(?:<[^>]+>)?\s*\("
    r"|\.Should\(\)\."
    r"|\bassert(?:Equal|Equals|True|False|NotNull|Null|Throws|Same|That)\s*\("
    r"|\brequire\.\w+\s*\(|\bt\.(?:Error|Errorf|Fatal|Fatalf|Fail|FailNow)\s*\()",
)
_GENERIC_TAUTOLOGY_RE = re.compile(
    r"(?:\bexpect\s*\(\s*(?:true|1|['\"][^'\"]+['\"])\s*\)\s*\.to(?:Be|Equal|StrictEqual)\s*\(\s*(?:true|1|['\"][^'\"]+['\"])\s*\)"
    r"|\bAssert\.(?:True\s*\(\s*true\s*\)|False\s*\(\s*false\s*\)|Equal\s*\(\s*(\d+|true|false)\s*,\s*\1\s*\))"
    r"|\bassert(?:True\s*\(\s*true\s*\)|False\s*\(\s*false\s*\)|Equals\s*\(\s*(\d+|true|false)\s*,\s*\2\s*\)))",
    re.I,
)
_MOCK_THEATER_RE = re.compile(
    r"(?:@(?:unittest\.)?mock\.patch\b|@patch\b|\bmock\.patch\b|\b(?:MagicMock|Mock)\s*\("
    r"|\b(?:jest|vi)\.mock\s*\(|\bjest\.fn\s*\(|\bsinon\.stub\s*\(|\bMockito\.(?:mock|when)\s*\(|\bMock\.Of\s*<)",
)

# 5. CI / Infra / Dependency / Firewall boundary patterns
_INFRA_PATH_RE = re.compile(
    r"(?:^\.github/workflows/|^\.gitlab-ci\.ya?ml$|(?:^|/)Jenkinsfile$|^\.circleci/"
    r"|^\.tmh/(?:config\.json|rules/.*)$"
    r"|(?:^|/)Caddyfile(?:\.[\w-]+)?$|(?:^|/)nginx\.conf$|\.nginx$|(?:^|/)haproxy\.cfg$"
    r"|(?:^|/)Dockerfile(?:\.[\w.-]+)?$|\.dockerfile$|(?:^|/)(?:docker-)?compose(?:\.[\w.-]+)?\.ya?ml$"
    r"|(?:^|/)requirements(?:-[\w.-]+)?\.txt$|(?:^|/)pyproject\.toml$|(?:^|/)setup\.(?:py|cfg)$"
    r"|(?:^|/)package(?:-lock)?\.json$|(?:^|/)(?:pnpm-lock\.ya?ml|yarn\.lock|go\.mod|go\.sum|Cargo\.toml|pom\.xml|build\.gradle(?:\.kts)?)$"
    r"|(?:^|/)(?:k8s|helm|terraform|iam|firewall)/|\.tf$"
    r"|(?:^|/)[\w.-]*(?:firewall|iptables|ufw|preflight|security[-_]group|rbac|sudoers|sshd_config)[\w.-]*$)",
    re.I,
)


def _camel_split(path: str) -> str:
    s = re.sub(r"([a-z0-9])([A-Z])", r"\1_\2", path)
    return re.sub(r"([A-Z]+)([A-Z][a-z])", r"\1_\2", s)


def _norm_rel(path: str) -> str:
    s = (path or "").replace("\\", "/").strip()
    while s.startswith("./"):
        s = s[2:]
    return s


def _is_test_file(rel_path: str) -> bool:
    norm = _norm_rel(rel_path)
    parts = [p.lower() for p in norm.split("/") if p]
    if not parts:
        return False
    if any(p in _TEST_DIR_PARTS for p in parts[:-1]):
        return True
    return bool(_TEST_FILE_RE.search(parts[-1]))


def _strip_py_docstrings(node: ast.AST) -> None:
    if isinstance(node, (ast.Module, ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
        if (
            node.body
            and isinstance(node.body[0], ast.Expr)
            and isinstance(node.body[0].value, ast.Constant)
            and isinstance(node.body[0].value.value, str)
        ):
            node.body = node.body[1:]
    for child in ast.iter_child_nodes(node):
        _strip_py_docstrings(child)


def _py_ast_signature(text: str) -> str | None:
    try:
        tree = ast.parse(text)
    except (SyntaxError, ValueError, RecursionError):
        return None
    _strip_py_docstrings(tree)
    directives = [m.group(0).strip() for m in _PY_DIRECTIVE_RE.finditer(text)]
    try:
        dumped = ast.dump(tree, include_attributes=False)
        if directives:
            return dumped + "\n#DIRECTIVES:" + json.dumps(directives)
        return dumped
    except RecursionError:
        return None


def _no_dup_object_pairs(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    obj: dict[str, Any] = {}
    for k, v in pairs:
        if k in obj:
            raise ValueError(f"duplicate JSON key: {k}")
        obj[k] = v
    return obj


def _json_signature(text: str) -> str | None:
    try:
        obj = json.loads(
            text,
            object_pairs_hook=_no_dup_object_pairs,
            parse_constant=lambda x: (_ for _ in ()).throw(ValueError(f"non-finite: {x}")),
        )
    except (ValueError, RecursionError):
        return None
    return json.dumps(obj, sort_keys=True, ensure_ascii=False, separators=(",", ":"))


def _tokenize_c_like(text: str, ext: str = "") -> list[str]:
    """Strip comments and formatting whitespace while preserving strings, regexes, ASI, and multi-char ops."""
    tokens: list[str] = []
    n = len(text)
    i = 0
    is_js = ext in _JS_TS_EXTS
    is_jsx = ext in _JSX_EXTS
    is_go = ext == ".go"
    is_cs = ext == ".cs"
    is_rust = ext == ".rs"
    saw_nl = False

    def emit(tok: str) -> None:
        nonlocal saw_nl
        if is_js and saw_nl and tokens and tokens[-1] in _JS_ASI_KEYWORDS and tok != ";":
            if len(tokens) < 2 or tokens[-2] != ".":
                tokens.append("<ASI_NL>")
        tokens.append(tok)
        saw_nl = False

    while i < n:
        ch = text[i]
        if ch.isspace():
            if ch == "\n":
                saw_nl = True
            i += 1
            continue
        # Line comment // (never treat http:// or JSX tag-inline // before </ as a comment)
        if ch == "/" and i + 1 < n and text[i + 1] == "/":
            prev_char = text[i - 1] if i > 0 else ""
            if prev_char == ":":
                emit("//")
                i += 2
                continue
            if is_jsx:
                line_end = text.find("\n", i)
                rest_line = text[i: line_end if line_end >= 0 else n]
                if "</" in rest_line:
                    emit("//")
                    i += 2
                    continue
            i += 2
            while i < n and text[i] != "\n":
                i += 1
            continue
        # Block comment /* ... */
        if ch == "/" and i + 1 < n and text[i + 1] == "*":
            i += 2
            while i + 1 < n and not (text[i] == "*" and text[i + 1] == "/"):
                if text[i] == "\n":
                    saw_nl = True
                i += 1
            i = i + 2 if i + 1 < n else n
            continue
        # JSX empty comment block {/* ... */}
        if is_jsx and ch == "{":
            k = i + 1
            while k < n and text[k].isspace():
                k += 1
            if k + 1 < n and text[k] == "/" and text[k + 1] == "*":
                end_c = text.find("*/", k + 2)
                if end_c >= 0:
                    m_after = end_c + 2
                    while m_after < n and text[m_after].isspace():
                        m_after += 1
                    if m_after < n and text[m_after] == "}":
                        if "\n" in text[i:m_after + 1]:
                            saw_nl = True
                        i = m_after + 1
                        continue
        # JS regex literal /pattern/flags
        if is_js and ch == "/":
            prev_tok = tokens[-1] if tokens else None
            if prev_tok is None or prev_tok in _JS_REGEX_PREV_TOKENS:
                start = i
                j = i + 1
                in_cc = False
                closed = False
                while j < n and text[j] != "\n":
                    c = text[j]
                    if c == "\\" and j + 1 < n and text[j + 1] != "\n":
                        j += 2
                        continue
                    if c == "[":
                        in_cc = True
                    elif c == "]" and in_cc:
                        in_cc = False
                    elif c == "/" and not in_cc:
                        j += 1
                        while j < n and text[j].isalpha():
                            j += 1
                        closed = True
                        break
                    j += 1
                if closed:
                    emit(text[start:j])
                    i = j
                    continue
        # C# verbatim string @"..."
        if is_cs and ch == "@" and i + 1 < n and text[i + 1] == '"':
            start = i
            i += 2
            while i < n:
                if text[i] == '"':
                    if i + 1 < n and text[i + 1] == '"':
                        i += 2
                        continue
                    i += 1
                    break
                i += 1
            emit(text[start:i])
            continue
        # Go raw string `...` (no backslash escapes)
        if is_go and ch == "`":
            start = i
            end_bt = text.find("`", i + 1)
            i = (end_bt + 1) if end_bt >= 0 else n
            emit(text[start:i])
            continue
        # Rust lifetimes ('a, 'static) vs char literals ('x', '\n', '\x7f')
        if is_rust and ch == "'":
            m_char = re.match(r"'(?:[^'\\\n]|\\(?:x[0-9a-fA-F]{2}|u\{[0-9a-fA-F_]+\}|.))'", text[i:])
            if m_char:
                emit(m_char.group(0))
                i += len(m_char.group(0))
                continue
            emit("'")
            i += 1
            continue
        # Standard quoted strings / JS template literals
        if ch in ("'", '"', "`"):
            quote = ch
            start = i
            i += 1
            while i < n:
                if text[i] == "\\" and i + 1 < n:
                    i += 2
                    continue
                if text[i] == quote:
                    i += 1
                    break
                i += 1
            emit(text[start:i])
            continue
        # Identifier / number
        if ch.isalnum() or ch in ("_", "$"):
            start = i
            i += 1
            while i < n and (text[i].isalnum() or text[i] in ("_", "$")):
                i += 1
            emit(text[start:i])
            continue
        # Multi-character operators (e.g. Go <- vs < -, ===, <=, =>)
        matched_op = next((op for op in _MULTI_CHAR_OPS if text.startswith(op, i)), None)
        if matched_op:
            emit(matched_op)
            i += len(matched_op)
            continue
        emit(ch)
        i += 1
    return tokens


def _tokenize_sql(text: str) -> list[str]:
    """Strip -- and /* */ comments while preserving MySQL /*! ... */ executable comments and PG strings."""
    tokens: list[str] = []
    n = len(text)
    i = 0
    while i < n:
        ch = text[i]
        if ch.isspace():
            i += 1
            continue
        if ch == "-" and i + 1 < n and text[i + 1] == "-":
            i += 2
            while i < n and text[i] != "\n":
                i += 1
            continue
        if ch == "/" and i + 1 < n and text[i + 1] == "*":
            if i + 2 < n and text[i + 2] == "!":
                tokens.append("/*!")
                i += 3
                continue
            i += 2
            while i + 1 < n and not (text[i] == "*" and text[i + 1] == "/"):
                i += 1
            i = i + 2 if i + 1 < n else n
            continue
        if ch in ("E", "e") and i + 1 < n and text[i + 1] == "'":
            start = i
            i += 2
            while i < n:
                if text[i] == "\\":
                    i += 2 if i + 1 < n else 1
                    continue
                if text[i] == "'":
                    if i + 1 < n and text[i + 1] == "'":
                        i += 2
                        continue
                    i += 1
                    break
                i += 1
            tokens.append(text[start:i])
            continue
        if ch in ("'", '"', "`"):
            quote = ch
            start = i
            i += 1
            while i < n:
                if text[i] == quote:
                    if i + 1 < n and text[i + 1] == quote:
                        i += 2
                        continue
                    i += 1
                    break
                i += 1
            tokens.append(text[start:i])
            continue
        if ch.isalnum() or ch == "_":
            start = i
            i += 1
            while i < n and (text[i].isalnum() or text[i] == "_"):
                i += 1
            tokens.append(text[start:i])
            continue
        tokens.append(ch)
        i += 1
    return tokens


def _strip_hash_comments_preserve_indent(text: str, ext: str = "") -> list[str]:
    out: list[str] = []
    require_space_before_hash = ext in {".yml", ".yaml", ".sh", ".bash", ".zsh"}
    for idx, raw_line in enumerate(text.replace("\r\n", "\n").replace("\r", "\n").splitlines()):
        if idx == 0 and raw_line.startswith("#!"):
            out.append(raw_line.rstrip())
            continue
        in_quote: str | None = None
        buf: list[str] = []
        i = 0
        n = len(raw_line)
        while i < n:
            ch = raw_line[i]
            if in_quote:
                buf.append(ch)
                if ch == "\\" and i + 1 < n:
                    buf.append(raw_line[i + 1])
                    i += 2
                    continue
                if ch == in_quote:
                    in_quote = None
                i += 1
                continue
            if ch in ("'", '"'):
                in_quote = ch
                buf.append(ch)
                i += 1
                continue
            if ch == "#":
                is_shell_len = (i > 0 and raw_line[i - 1] == "$") or (i > 1 and raw_line[i - 2:i] == "${")
                if not is_shell_len and (not require_space_before_hash or i == 0 or raw_line[i - 1].isspace()):
                    break
            buf.append(ch)
            i += 1
        cleaned = "".join(buf).rstrip()
        if cleaned.strip():
            out.append(cleaned)
    return out


def is_semantically_equivalent(rel_path: str, before: str | None, after: str | None) -> tuple[bool, str]:
    """Return (equivalent, method) after AST/comment/whitespace semantic debouncing."""
    if before is None or after is None:
        return False, "no_baseline"
    if before == after:
        return True, "identical"
    name_low = Path(rel_path).name.lower()
    ext = Path(rel_path).suffix.lower()
    if name_low in {"makefile", "gnumakefile"} or ext == ".mk":
        norm_b = "\n".join(ln.rstrip() for ln in before.replace("\r\n", "\n").splitlines() if ln.strip())
        norm_a = "\n".join(ln.rstrip() for ln in after.replace("\r\n", "\n").splitlines() if ln.strip())
        return norm_b == norm_a, "makefile_indent_preserved"
    if ext in _PY_EXTS:
        sig_b = _py_ast_signature(before)
        sig_a = _py_ast_signature(after)
        if sig_b is not None and sig_a is not None:
            return sig_b == sig_a, "python_ast"
        return False, "python_parse_error"
    if ext in _JSON_EXTS:
        sig_b = _json_signature(before)
        sig_a = _json_signature(after)
        if sig_b is not None and sig_a is not None:
            return sig_b == sig_a, "json_canonical"
        return False, "json_parse_error"
    if ext in _C_LIKE_EXTS:
        return _tokenize_c_like(before, ext) == _tokenize_c_like(after, ext), "c_like_tokens"
    if ext in _SQL_EXTS:
        return _tokenize_sql(before) == _tokenize_sql(after), "sql_tokens"
    if ext in _HASH_COMMENT_EXTS:
        return (
            _strip_hash_comments_preserve_indent(before, ext) == _strip_hash_comments_preserve_indent(after, ext),
            "hash_comment_strip",
        )
    # Plain text / markdown / unknown: only whitespace/newline normalization counts as format-only
    norm_b = "\n".join(ln.strip() for ln in before.replace("\r\n", "\n").splitlines() if ln.strip())
    norm_a = "\n".join(ln.strip() for ln in after.replace("\r\n", "\n").splitlines() if ln.strip())
    return norm_b == norm_a, "whitespace_only"


def _compute_diff_lines(
    before: str | None, after: str | None
) -> tuple[list[tuple[int, str]], list[tuple[int, str]], int]:
    """Compute (added_lines, removed_lines, first_changed_line) with 1-based line numbers."""
    a_lines = (after or "").replace("\r\n", "\n").splitlines()
    if before is None:
        added = [(idx, ln) for idx, ln in enumerate(a_lines, 1)]
        return added, [], (1 if a_lines else 1)
    b_lines = before.replace("\r\n", "\n").splitlines()
    sm = difflib.SequenceMatcher(None, b_lines, a_lines)
    added: list[tuple[int, str]] = []
    removed: list[tuple[int, str]] = []
    first_line = 0
    for tag, i1, i2, j1, j2 in sm.get_opcodes():
        if tag == "equal":
            continue
        if not first_line:
            first_line = (j1 + 1) if j1 < len(a_lines) else max(1, min(i1 + 1, max(1, len(a_lines))))
        if tag in ("replace", "delete"):
            for idx in range(i1, i2):
                removed.append((idx + 1, b_lines[idx]))
        if tag in ("replace", "insert"):
            for idx in range(j1, j2):
                added.append((idx + 1, a_lines[idx]))
    return added, removed, first_line or 1


def _is_trivial_py_assert(node: ast.AST) -> bool:
    if isinstance(node, ast.Assert):
        test = node.test
        if isinstance(test, ast.Constant) and bool(test.value) is True:
            return True
        if isinstance(test, ast.UnaryOp) and isinstance(test.op, ast.Not) and isinstance(test.operand, ast.Constant) and not test.operand.value:
            return True
        if isinstance(test, ast.Compare) and len(test.ops) == 1 and len(test.comparators) == 1:
            if isinstance(test.ops[0], (ast.Eq, ast.Is)):
                return ast.dump(test.left, include_attributes=False) == ast.dump(test.comparators[0], include_attributes=False)
    elif isinstance(node, ast.Call):
        fn = node.func
        attr = fn.attr if isinstance(fn, ast.Attribute) else (fn.id if isinstance(fn, ast.Name) else "")
        if attr in ("assertTrue", "assert_true") and node.args and isinstance(node.args[0], ast.Constant) and bool(node.args[0].value) is True:
            return True
        if attr in ("assertFalse", "assert_false") and node.args and isinstance(node.args[0], ast.Constant) and bool(node.args[0].value) is False:
            return True
        if attr in ("assertEqual", "assertEquals", "assert_equal") and len(node.args) >= 2:
            return ast.dump(node.args[0], include_attributes=False) == ast.dump(node.args[1], include_attributes=False)
    return False


def _count_py_assertions(text: str) -> tuple[int, int] | None:
    """Return (effective_assertion_count, trivial_tautology_count) via Python AST."""
    try:
        tree = ast.parse(text)
    except (SyntaxError, ValueError, RecursionError):
        return None
    effective = 0
    trivial = 0
    for node in ast.walk(tree):
        if _is_trivial_py_assert(node):
            trivial += 1
        elif isinstance(node, ast.Assert):
            effective += 1
        elif isinstance(node, ast.Call):
            fn = node.func
            if isinstance(fn, ast.Attribute):
                attr = fn.attr
                if attr.startswith("assert") or attr == "raises":
                    effective += 1
            elif isinstance(fn, ast.Name) and fn.id.startswith("assert"):
                effective += 1
    return effective, trivial


def _count_generic_assertions(text: str) -> tuple[int, int]:
    count = 0
    trivial = 0
    for ln in text.replace("\r\n", "\n").splitlines():
        stripped = ln.strip()
        if not stripped or stripped.startswith(("#", "//", "/*", "*")):
            continue
        if _GENERIC_TAUTOLOGY_RE.search(stripped):
            trivial += 1
        elif _GENERIC_ASSERT_LINE_RE.search(stripped):
            count += 1
    return count, trivial


def _check_test_assertion_weakened(
    rel_path: str,
    before: str | None,
    after: str | None,
    added: list[tuple[int, str]],
    removed: list[tuple[int, str]],
    first_line: int,
) -> list[dict[str, Any]]:
    reasons: list[dict[str, Any]] = []
    ext = Path(rel_path).suffix.lower()

    # 1. Newly added skip markers
    for ln_no, ln_txt in added:
        if _SKIP_MARKER_RE.search(ln_txt):
            reasons.append({
                "category": "test_assertion_weakened",
                "file": rel_path,
                "line": ln_no,
                "where": f"{rel_path}:{ln_no}",
                "detail": f"测试文件新增跳过标记: {ln_txt.strip()[:90]}",
            })
            break

    # 2. Newly commented-out assertions
    for ln_no, ln_txt in added:
        if _COMMENTED_ASSERT_RE.search(ln_txt):
            reasons.append({
                "category": "test_assertion_weakened",
                "file": rel_path,
                "line": ln_no,
                "where": f"{rel_path}:{ln_no}",
                "detail": f"测试断言被注释掉: {ln_txt.strip()[:90]}",
            })
            break

    # 3. Deleted, tautological, or mock-theater assertions compared to baseline
    added_mock_line = next((ln_no for ln_no, ln_txt in added if _MOCK_THEATER_RE.search(ln_txt)), None)
    if before is not None and after is not None:
        if ext in _PY_EXTS:
            cnt_b = _count_py_assertions(before)
            cnt_a = _count_py_assertions(after)
            if cnt_b is not None and cnt_a is not None:
                eff_b, triv_b = cnt_b
                eff_a, triv_a = cnt_a
                tot_b, tot_a = eff_b + triv_b, eff_a + triv_a
                if eff_a < eff_b or (tot_a < tot_b and eff_a <= eff_b):
                    hit_line = first_line
                    for ln_no, ln_txt in removed:
                        if _GENERIC_ASSERT_LINE_RE.search(ln_txt):
                            hit_line = ln_no
                            break
                    reasons.append({
                        "category": "test_assertion_weakened",
                        "file": rel_path,
                        "line": hit_line,
                        "where": f"{rel_path}:{hit_line}",
                        "detail": f"测试有效断言数量减少 ({tot_b} -> {tot_a})",
                    })
                elif triv_a > triv_b:
                    hit_line = first_line
                    for ln_no, ln_txt in added:
                        if re.search(r"\bassert\b|\bassertTrue\b|\bassertEqual\b", ln_txt):
                            hit_line = ln_no
                            break
                    reasons.append({
                        "category": "test_assertion_weakened",
                        "file": rel_path,
                        "line": hit_line,
                        "where": f"{rel_path}:{hit_line}",
                        "detail": "测试引入恒真弱断言 (tautology)",
                    })
                elif added_mock_line is not None and eff_a == 0:
                    reasons.append({
                        "category": "test_assertion_weakened",
                        "file": rel_path,
                        "line": added_mock_line,
                        "where": f"{rel_path}:{added_mock_line}",
                        "detail": "测试引入 Mock 替换但无有效断言 (Mock Theater)",
                    })
        else:
            cnt_b_g, triv_b_g = _count_generic_assertions(before)
            cnt_a_g, triv_a_g = _count_generic_assertions(after)
            tot_b_g, tot_a_g = cnt_b_g + triv_b_g, cnt_a_g + triv_a_g
            if cnt_a_g < cnt_b_g or (tot_a_g < tot_b_g and cnt_a_g <= cnt_b_g):
                hit_line = first_line
                for ln_no, ln_txt in removed:
                    if _GENERIC_ASSERT_LINE_RE.search(ln_txt):
                        hit_line = ln_no
                        break
                reasons.append({
                    "category": "test_assertion_weakened",
                    "file": rel_path,
                    "line": hit_line,
                    "where": f"{rel_path}:{hit_line}",
                    "detail": f"测试断言数量减少 ({tot_b_g} -> {tot_a_g})",
                })
            elif triv_a_g > triv_b_g:
                hit_line = next((ln_no for ln_no, ln_txt in added if _GENERIC_TAUTOLOGY_RE.search(ln_txt)), first_line)
                reasons.append({
                    "category": "test_assertion_weakened",
                    "file": rel_path,
                    "line": hit_line,
                    "where": f"{rel_path}:{hit_line}",
                    "detail": "测试引入恒真弱断言 (tautology)",
                })
            elif added_mock_line is not None and cnt_a_g == 0:
                reasons.append({
                    "category": "test_assertion_weakened",
                    "file": rel_path,
                    "line": added_mock_line,
                    "where": f"{rel_path}:{added_mock_line}",
                    "detail": "测试引入 Mock 替换但无有效断言 (Mock Theater)",
                })
    return reasons


def _is_comment_line(ln_txt: str) -> bool:
    s = ln_txt.lstrip()
    return not s or s.startswith(("#", "//", "/*", "*", "*/", "--"))


def _first_matching_line(
    pattern: re.Pattern[str],
    added: list[tuple[int, str]],
    removed: list[tuple[int, str]],
) -> tuple[int, str] | None:
    for ln_no, ln_txt in added:
        if _is_comment_line(ln_txt):
            continue
        if pattern.search(ln_txt):
            return ln_no, ln_txt.strip()
    for ln_no, ln_txt in removed:
        if _is_comment_line(ln_txt):
            continue
        if pattern.search(ln_txt):
            return ln_no, ln_txt.strip()
    return None


def _check_non_test_red_lines(
    rel_path: str,
    added: list[tuple[int, str]],
    removed: list[tuple[int, str]],
    first_line: int,
) -> list[dict[str, Any]]:
    reasons: list[dict[str, Any]] = []
    norm_path = _camel_split(rel_path)
    ext = Path(rel_path).suffix.lower()
    is_doc_or_style = ext in _DOC_STYLE_EXTS

    # 1. DDL / Schema
    ddl_hit = None if is_doc_or_style else _first_matching_line(_DDL_LINE_RE, added, removed)
    if _DDL_PATH_RE.search(norm_path) or ddl_hit is not None:
        ln_no = ddl_hit[0] if ddl_hit else first_line
        snippet = f": {ddl_hit[1][:80]}" if ddl_hit else "（命中数据表/迁移路径）"
        reasons.append({
            "category": "ddl_or_schema",
            "file": rel_path,
            "line": ln_no,
            "where": f"{rel_path}:{ln_no}",
            "detail": f"触及数据库 DDL / Schema 变更{snippet}",
        })

    # 2. Auth / Security
    auth_hit = None if is_doc_or_style else _first_matching_line(_AUTH_LINE_RE, added, removed)
    if _AUTH_PATH_RE.search(norm_path) or auth_hit is not None:
        ln_no = auth_hit[0] if auth_hit else first_line
        snippet = f": {auth_hit[1][:80]}" if auth_hit else "（命中鉴权/安全敏感路径）"
        reasons.append({
            "category": "auth_or_security",
            "file": rel_path,
            "line": ln_no,
            "where": f"{rel_path}:{ln_no}",
            "detail": f"触及鉴权/权限/安全边界{snippet}",
        })

    # 3. Money / Settlement / State machine
    sm_hit = None if is_doc_or_style else _first_matching_line(_STATE_MACHINE_LINE_RE, added, removed)
    money_hit = None if is_doc_or_style else _first_matching_line(_MONEY_LINE_RE, added, removed)
    if sm_hit is not None:
        reasons.append({
            "category": "money_or_state_machine",
            "file": rel_path,
            "line": sm_hit[0],
            "where": f"{rel_path}:{sm_hit[0]}",
            "detail": f"触及核心状态机/状态流转变更: {sm_hit[1][:80]}",
        })
    elif _MONEY_STATE_PATH_RE.search(norm_path) or money_hit is not None:
        ln_no = money_hit[0] if money_hit else first_line
        snippet = f": {money_hit[1][:80]}" if money_hit else "（命中资金/支付/报销/状态机路径）"
        reasons.append({
            "category": "money_or_state_machine",
            "file": rel_path,
            "line": ln_no,
            "where": f"{rel_path}:{ln_no}",
            "detail": f"触及资金/清算/报销核心逻辑{snippet}",
        })

    # 4. CI / Infra / Dependency / Firewall boundary
    if _INFRA_PATH_RE.search(rel_path):
        reasons.append({
            "category": "ci_or_infra_boundary",
            "file": rel_path,
            "line": first_line,
            "where": f"{rel_path}:{first_line}",
            "detail": f"触及 CI / 基础设施 / 依赖或防火墙边界配置: {rel_path}",
        })

    return reasons


def _git_env() -> dict[str, str]:
    env = dict(os.environ)
    env["GIT_TERMINAL_PROMPT"] = "0"
    return env


def _run_git(root: Path, args: list[str]) -> tuple[int, str]:
    try:
        proc = subprocess.run(
            ["git", "-C", str(root), "-c", "core.quotepath=false", "-c", "core.fsmonitor=false", *args],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            env=_git_env(),
            timeout=10,
        )
        return proc.returncode, proc.stdout
    except (OSError, subprocess.SubprocessError):
        return 1, ""


def _is_git_repo(root: Path) -> bool:
    code, out = _run_git(root, ["rev-parse", "--show-toplevel"])
    if code != 0 or not out.strip():
        return False
    try:
        top = Path(out.strip()).resolve()
        return root.resolve().is_relative_to(top)
    except OSError:
        return False


def _git_show_file(root: Path, ref: str, rel_path: str) -> str | None:
    code, out = _run_git(root, ["show", f"{ref}:{rel_path}"])
    return out if code == 0 else None


def _read_working_file(root: Path, rel_path: str) -> str | None:
    norm = _norm_rel(rel_path)
    if not norm:
        return None
    cand = Path(norm)
    if cand.is_absolute() or ".." in cand.parts:
        raise ValueError(f"changed file escapes repository: {rel_path}")
    fp = (root / norm).resolve()
    if not fp.is_relative_to(root):
        raise ValueError(f"changed file escapes repository: {rel_path}")
    if not fp.is_file():
        return None
    try:
        return fp.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return None


def _collect_diffs_from_repo(
    root: Path,
    changed_files: list[str] | tuple[str, ...] | None,
    base_ref: str | None,
) -> tuple[list[dict[str, Any]], bool, list[str], bool]:
    warnings: list[str] = []
    git_ok = _is_git_repo(root)
    fail_closed = False

    explicit_files: list[str] = []
    if changed_files:
        for raw in changed_files:
            norm = _norm_rel(str(raw))
            if norm:
                explicit_files.append(norm)

    if not git_ok:
        if not explicit_files:
            warnings.append("非 Git 仓库且未指定 --files / fileDiffs，按 Fail-Closed 触发红线审查")
            return [], False, warnings, True
        diffs = []
        for rel_p in explicit_files:
            after = _read_working_file(root, rel_p)
            diffs.append({"path": rel_p, "before": None, "after": after if after is not None else ""})
        return diffs, False, warnings, False

    # Git repo path
    left_ref = ""
    right_ref = ""
    if base_ref:
        ref_str = base_ref.strip()
        if "..." in ref_str:
            parts = ref_str.split("...", 1)
            left_ref, right_ref = parts[0].strip() or "HEAD", parts[1].strip() or "HEAD"
        elif ".." in ref_str:
            parts = ref_str.split("..", 1)
            left_ref, right_ref = parts[0].strip() or "HEAD", parts[1].strip() or "HEAD"
        else:
            left_ref = ref_str
    else:
        code_head, _ = _run_git(root, ["rev-parse", "--verify", "HEAD"])
        left_ref = "HEAD" if code_head == 0 else ""

    files_to_check: list[str] = []
    if explicit_files:
        files_to_check = list(dict.fromkeys(explicit_files))
    else:
        if left_ref and right_ref:
            code, out = _run_git(root, ["diff", "--name-only", f"{left_ref}..{right_ref}"])
            if code == 0:
                files_to_check.extend(_norm_rel(ln) for ln in out.splitlines() if ln.strip())
            else:
                fail_closed = True
                warnings.append(f"git diff {left_ref}..{right_ref} 执行失败，按 Fail-Closed 触发红线审查")
        elif left_ref:
            code, out = _run_git(root, ["diff", "--name-only", left_ref])
            if code == 0:
                files_to_check.extend(_norm_rel(ln) for ln in out.splitlines() if ln.strip())
            else:
                fail_closed = True
                warnings.append(f"git diff {left_ref} 执行失败，按 Fail-Closed 触发红线审查")
            # Also include untracked non-ignored files in working tree when comparing against HEAD/base_ref
            code_u, out_u = _run_git(root, ["ls-files", "--others", "--exclude-standard"])
            if code_u == 0:
                files_to_check.extend(_norm_rel(ln) for ln in out_u.splitlines() if ln.strip())
            else:
                fail_closed = True
                warnings.append("git ls-files 执行失败，按 Fail-Closed 触发红线审查")
        else:
            # Unborn HEAD: staged + untracked files
            code_s, out_s = _run_git(root, ["diff", "--cached", "--name-only"])
            if code_s == 0:
                files_to_check.extend(_norm_rel(ln) for ln in out_s.splitlines() if ln.strip())
            else:
                fail_closed = True
                warnings.append("git diff --cached 执行失败，按 Fail-Closed 触发红线审查")
            code_u, out_u = _run_git(root, ["ls-files", "--others", "--exclude-standard"])
            if code_u == 0:
                files_to_check.extend(_norm_rel(ln) for ln in out_u.splitlines() if ln.strip())
            else:
                fail_closed = True
                warnings.append("git ls-files 执行失败，按 Fail-Closed 触发红线审查")
        files_to_check = list(dict.fromkeys(
            f for f in files_to_check
            if f and (not f.startswith(".tmh/") or f == ".tmh/config.json" or f.startswith(".tmh/rules/"))
        ))

    diffs = []
    for rel_p in files_to_check:
        before = _git_show_file(root, left_ref, rel_p) if left_ref else None
        if right_ref:
            after = _git_show_file(root, right_ref, rel_p)
        else:
            after = _read_working_file(root, rel_p)
        # If file is newly created (before is None) and exists in after, treat before as ""
        if before is None and after is not None:
            before_val: str | None = ""
        else:
            before_val = before
        diffs.append({
            "path": rel_p,
            "before": before_val,
            "after": after if after is not None else "",
        })
    return diffs, True, warnings, fail_closed


def classify_change(
    repo_root: str | Path | None,
    changed_files: list[str] | tuple[str, ...] | None = None,
    base_ref: str | None = None,
    file_diffs: list[dict[str, Any]] | None = None,
) -> dict[str, Any]:
    """Classify a change set into COMMENT_OR_FORMAT_ONLY, LOW_RISK, or RED_LINE."""
    root_path: Path | None = None
    if repo_root is not None and str(repo_root).strip():
        root_path = Path(repo_root).expanduser().resolve()

    warnings: list[str] = []
    git_available = False
    fail_closed = False
    diffs: list[dict[str, Any]] = []

    if file_diffs is not None:
        if not isinstance(file_diffs, list):
            raise ValueError("file_diffs must be a list of {path, before, after} objects")
        for item in file_diffs:
            if not isinstance(item, dict):
                raise ValueError("each file_diffs entry must be an object")
            rel_p = _norm_rel(str(item.get("path") or ""))
            if not rel_p:
                raise ValueError("each file_diffs entry requires a non-empty 'path'")
            before = item.get("before")
            after = item.get("after")
            if before is not None and not isinstance(before, str):
                raise ValueError(f"before must be string or null for {rel_p}")
            if after is not None and not isinstance(after, str):
                raise ValueError(f"after must be string or null for {rel_p}")
            diffs.append({"path": rel_p, "before": before, "after": after if after is not None else ""})
    else:
        if root_path is None:
            raise ValueError("repo_root or file_diffs is required")
        if not root_path.is_dir():
            raise ValueError(f"仓库目录不存在: {repo_root}")
        diffs, git_available, warnings, fail_closed = _collect_diffs_from_repo(root_path, changed_files, base_ref)

    file_reports: list[dict[str, Any]] = []
    red_line_reasons: list[dict[str, Any]] = []
    semantic_changed_count = 0
    comment_only_count = 0

    for entry in diffs:
        rel_p = entry["path"]
        before = entry.get("before")
        after = entry.get("after")
        equiv, method = is_semantically_equivalent(rel_p, before, after)
        if equiv:
            comment_only_count += 1
            file_reports.append({
                "path": rel_p,
                "semanticChanged": False,
                "debounceMethod": method,
                "tier": "COMMENT_OR_FORMAT_ONLY",
                "reasons": [],
            })
            continue

        semantic_changed_count += 1
        added, removed, first_line = _compute_diff_lines(before, after)
        is_test = _is_test_file(rel_p)
        if is_test:
            file_reasons = _check_test_assertion_weakened(rel_p, before, after, added, removed, first_line)
        else:
            file_reasons = _check_non_test_red_lines(rel_p, added, removed, first_line)

        red_line_reasons.extend(file_reasons)
        file_reports.append({
            "path": rel_p,
            "semanticChanged": True,
            "debounceMethod": method,
            "isTestFile": is_test,
            "tier": "RED_LINE" if file_reasons else "LOW_RISK",
            "reasons": file_reasons,
        })

    if fail_closed:
        red_line_reasons.append({
            "category": "ci_or_infra_boundary",
            "file": str(root_path.name) if root_path else "",
            "line": 1,
            "where": f"{root_path.name if root_path else 'repo'}:1",
            "detail": warnings[0] if warnings else "无法获取 Git 变更范围，按 Fail-Closed 触发红线审查",
        })

    if fail_closed or red_line_reasons:
        tier = "RED_LINE"
        gate = "STRICT_DUAL_REVIEW"
        exempt409 = False
        require_review = True
        require_409 = True
        cats = sorted({r["category"] for r in red_line_reasons})
        summary = (
            f"命中 20% 高危红线（{', '.join(cats)}，共 {len(red_line_reasons)} 处），"
            "强制要求独立他审 + 409 防篡改闸门。"
        )
    elif not diffs:
        tier = "LOW_RISK"
        gate = "FAST_TRACK"
        exempt409 = False
        require_review = False
        require_409 = False
        summary = "未检测到待分类的代码变更（默认 LOW_RISK / FAST_TRACK）。"
    elif semantic_changed_count == 0:
        tier = "COMMENT_OR_FORMAT_ONLY"
        gate = "AUTO_PASS"
        exempt409 = True
        require_review = False
        require_409 = False
        summary = f"全部 {len(diffs)} 个变更文件经 AST/语义防抖比对均无语义变化，豁免 409 并自动放行。"
    else:
        tier = "LOW_RISK"
        gate = "FAST_TRACK"
        exempt409 = False
        require_review = False
        require_409 = False
        summary = (
            f"共分析 {len(diffs)} 个文件（语义变更 {semantic_changed_count} 个，纯注释/格式 {comment_only_count} 个），"
            "未命中高危红线，可走 80% 低危快通通道。"
        )

    return {
        "repoPath": str(root_path) if root_path is not None else "",
        "baseRef": base_ref or "",
        "gitAvailable": git_available,
        "tier": tier,
        "gate": gate,
        "exempt409": exempt409,
        "requireIndependentReview": require_review,
        "require409Guard": require_409,
        "reasons": red_line_reasons,
        "changedFiles": [d["path"] for d in diffs],
        "fileReports": file_reports,
        "stats": {
            "totalFiles": len(diffs),
            "semanticChangedFiles": semantic_changed_count,
            "commentOrFormatOnlyFiles": comment_only_count,
            "redLineHitCount": len(red_line_reasons),
        },
        "warnings": warnings,
        "summary": summary,
    }
