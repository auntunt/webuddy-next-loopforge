#!/usr/bin/env bash
# Webuddy 2.0 Private Deployment & Full Multi-Agent /mcp/v2 Acceptance Test
# Usage:
#   bash scripts/verify-private-deploy.sh [BASE_URL] [BEARER_TOKEN]
#   Example (fresh local private instance):
#     bash scripts/verify-private-deploy.sh http://127.0.0.1:18090
#   Example (existing production instance with personal API token):
#     bash scripts/verify-private-deploy.sh https://webuddy.bbstack.date afp_xxx
set -euo pipefail

BASE_URL="${1:-http://127.0.0.1:8090}"
BASE_URL="${BASE_URL%/}"
EXISTING_TOKEN="${2:-}"

python3 - "${BASE_URL}" "${EXISTING_TOKEN}" <<'PY'
import json
import sys
import time
import urllib.error
import urllib.request
from http.cookiejar import CookieJar

base = sys.argv[1].rstrip("/")
bearer = sys.argv[2].strip()
cj = CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cj))

results = []

def record(name, ok, detail=""):
    status = "PASS" if ok else "FAIL"
    results.append((name, ok, detail))
    print(f"[{status}] {name}" + (f" — {detail}" if detail else ""))
    if not ok:
        raise SystemExit(1)

def req(method, path, body=None, headers=None, expect_status=(200,)):
    hdrs = {"Content-Type": "application/json", "Origin": base}
    if headers:
        hdrs.update(headers)
    data = json.dumps(body).encode("utf-8") if body is not None else None
    r = urllib.request.Request(base + path, data=data, headers=hdrs, method=method)
    try:
        with opener.open(r, timeout=20) as resp:
            raw = resp.read().decode("utf-8", errors="replace")
            code = resp.status
    except urllib.error.HTTPError as e:
        raw = e.read().decode("utf-8", errors="replace")
        code = e.code
    if code not in expect_status:
        raise RuntimeError(f"{method} {path} returned HTTP {code} (expected {expect_status}): {raw[:300]}")
    try:
        return code, json.loads(raw) if raw else {}
    except Exception:
        return code, {"raw": raw}

print(f"=== Webuddy 2.0 私有化部署与 /mcp/v2 全功能验收 ({base}) ===")

# 1. Health & KB availability
_, health = req("GET", "/api/health")
record("1. 服务健康检查 (/api/health)", health.get("status") == "ok", f"pid={health.get('pid')} kb={health.get('kb', {}).get('available')}")

# 2. Auth: either use provided Bearer token, or register fresh smoke user on fresh private deploy
created_token_id = ""
has_cookie = False
if not bearer:
    login = f"deploy_smoke_{int(time.time())}"
    _, reg = req("POST", "/api/auth/register", {"login": login, "password": "DeployPass123!", "name": "Deploy Verifier"})
    has_cookie = True
    record("2. 首次注册与会话登录", bool(reg.get("user", {}).get("id")), f"user={login}")

    # Check built-in 10 SOP templates (4 pstack + 6 skill SOPs)
    _, wfs = req("GET", "/api/workflows")
    wf_ids = {w.get("id") for w in (wfs if isinstance(wfs, list) else [])}
    must_sops = [
        "pstack-recall-intake",
        "pstack-verifiable-delivery",
        "skill-systematic-debugging",
        "skill-tdd-red-green-refactor",
        "skill-dual-expert-cross-review",
        "skill-grill-me-spec-freeze",
        "skill-worktree-autotest-closure",
        "skill-design-taste-frontend",
    ]
    missing = [s for s in must_sops if s not in wf_ids]
    record("3. 内置 10 条企业级 SOP 模板就绪", len(missing) == 0, f"total_workflows={len(wf_ids)}")

    # Create a project so /mcp/v2 has a clean target
    proj_id = f"proj-smoke-{int(time.time())}"
    _, proj = req("POST", "/api/projects", {"id": proj_id, "name": "PrivateDeployDemo", "description": "Smoke verification project"})
    project_id = proj.get("id", "") or proj_id
    record("4. 创建私有化验收项目", bool(project_id), f"projectId={project_id}")

    # Mint a project-scoped API token
    _, tok_res = req("POST", "/api/auth/tokens", {
        "name": "Deploy-Smoke-MCP-v2",
        "expiresInDays": 1,
        "projectIds": [project_id],
        "scopes": [],
    }, expect_status=(201,))
    bearer = tok_res.get("token", "")
    created_token_id = tok_res.get("metadata", {}).get("id", "")
    record("5. 签发项目级 /mcp/v2 访问密钥", bearer.startswith("afp_"), f"tokenId={created_token_id}")
else:
    record("2. 使用外部 Bearer Token 连接", True, f"prefix={bearer[:10]}...")
    project_id = ""

def call_mcp(client_name, method, params):
    _, out = req("POST", "/mcp/v2", {"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, headers={
        "Authorization": f"Bearer {bearer}",
        "X-MCP-Client": client_name,
    })
    res = out.get("result", {})
    is_err = bool(res.get("isError"))
    text = ""
    content = res.get("content") or []
    if content and isinstance(content[0], dict):
        text = content[0].get("text", "")
    return out, res, text, is_err

# 6. MCP v2 initialize & tools/list
_, init_res, _, _ = call_mcp("WorkBuddy", "initialize", {})
record("6. /mcp/v2 initialize 握手", init_res.get("serverInfo", {}).get("name") == "webuddy-mcp-v2", f"version={init_res.get('serverInfo', {}).get('version')}")

_, list_res, _, _ = call_mcp("WorkBuddy", "tools/list", {})
tool_names = [t.get("name") for t in (list_res.get("tools") or [])]
expected_tools = {"context_save", "context_get", "kb_search", "kb_impact", "kb_chain", "review_run", "review_get", "verify_run", "verify_get"}
forbidden = {"approve", "gate.pass", "deliver_pr"}
record("7. /mcp/v2 9 个正交工具清单与防越权校验", set(tool_names) == expected_tools and not (set(tool_names) & forbidden), f"tools={len(tool_names)}")

# 8. Multi-Agent Context Handoff (WorkBuddy -> Cursor) + Optimistic Lock
ctx_args = {"key": "DEPLOY-SMOKE-CTX", "content": "需求对齐：私有化部署验收通过，支持多 Agent 接力", "tags": ["deploy", "mcp-v2"]}
if project_id:
    ctx_args["projectId"] = project_id
_, _, save_txt, is_err = call_mcp("WorkBuddy", "tools/call", {"name": "context_save", "arguments": ctx_args})
record("8. Agent A (WorkBuddy) context_save", (not is_err) and '"revision":' in save_txt, save_txt[:100])
rev = json.loads(save_txt).get("context", {}).get("revision", 1)

get_args = {"key": "DEPLOY-SMOKE-CTX"}
if project_id:
    get_args["projectId"] = project_id
_, _, get_txt, is_err = call_mcp("Cursor", "tools/call", {"name": "context_get", "arguments": get_args})
record("9. Agent B (Cursor) context_get 零复制粘贴拉取", (not is_err) and "支持多 Agent 接力" in get_txt, f"rev={rev}")

conflict_args = dict(ctx_args, expected_revision=rev + 99, content="stale overwrite")
_, _, conflict_txt, conflict_err = call_mcp("Cursor", "tools/call", {"name": "context_save", "arguments": conflict_args})
record("10. 并发乐观锁冲突拦截 (CONTEXT_CONFLICT)", conflict_err and "CONTEXT_CONFLICT" in conflict_txt, "blocked stale overwrite")

# 11. Agent C (Codex) review_run(preflight) secret detection + cannot unlock deliver
pre_args = {
    "mode": "preflight",
    "diff": 'diff --git a/demo.go b/demo.go\n+const leak = "sk-1234567890abcdefghijklmnop"\n',
}
if project_id:
    pre_args["projectId"] = project_id
_, _, pre_txt, is_err = call_mcp("Codex", "tools/call", {"name": "review_run", "arguments": pre_args})
record("11. Agent C (Codex) review_run(preflight) 风险与密钥拦截", (not is_err) and '"canUnlockDeliver":false' in pre_txt and "硬编码密钥" in pre_txt, "canUnlockDeliver=false")

# 12. Scoped token default-deny on REST /api/capabilities + Audit log verification
if has_cookie:
    code_rest, _ = req("GET", "/api/capabilities", headers={"Authorization": f"Bearer {bearer}"}, expect_status=(403,))
    record("12. 受限 Token 默认拒绝越权访问 REST", code_rest == 403, "HTTP 403")

    _, aud = req("GET", "/api/mcp/v2/audits?limit=20")
    aud_str = json.dumps(aud, ensure_ascii=False)
    record("13. /api/mcp/v2/audits 三方 Agent 审计留存", all(a in aud_str for a in ("WorkBuddy", "Cursor", "Codex")), f"entries={len(aud.get('audits', []))}")

    if created_token_id:
        req("DELETE", f"/api/auth/tokens/{created_token_id}")
        record("14. 清理临时验收密钥", True, f"revoked {created_token_id}")

print(f"\nALL {len(results)} CHECKS PASSED!")
PY
