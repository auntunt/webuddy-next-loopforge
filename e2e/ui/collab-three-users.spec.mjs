import { test, expect } from '@playwright/test';
import { spawn, execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import readline from 'node:readline';
import { fileURLToPath } from 'node:url';

// Self-contained: each test starts its own isolated real Go server, real Companion,
// real local Git repo, controlled CLI, and 3 independent authenticated Chromium sessions.
test.use({ storageState: { cookies: [], origins: [] } });

const here = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(here, '..', '..');
const evidenceOutDir =
  process.env.WEBUDDY_E2E_EVIDENCE_DIR ||
  path.join(repoRoot, 'e2e', 'test-results', 'three-user-evidence');

let sharedBuildDir = '';
let serverBin = '';
let companionBin = '';

function canonicalTmpBase() {
  const base = fs.existsSync('/private/tmp') ? '/private/tmp' : '/tmp';
  return fs.mkdtempSync(path.join(base, 'webuddy-3user-e2e-'));
}

function sha256File(filePath) {
  return crypto.createHash('sha256').update(fs.readFileSync(filePath)).digest('hex');
}

function sha256Text(text) {
  return crypto.createHash('sha256').update(text, 'utf8').digest('hex');
}

function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      srv.close(() => resolve(addr.port));
    });
  });
}

function makeControlledCodexScript(binDir, auditLogPath) {
  const scriptPath = path.join(binDir, 'codex');
  const claudePath = path.join(binDir, 'claude');
  const py = `#!/usr/bin/env python3
import hashlib, json, os, re, subprocess, sys

audit_path = ${JSON.stringify(auditLogPath)}
args = sys.argv[1:]

def log_event(obj):
    with open(audit_path, "a", encoding="utf-8") as f:
        f.write(json.dumps(obj, ensure_ascii=False) + "\\n")

if not args or args[0] in ("--version", "-V", "version", "--help", "-h"):
    print("codex 0.1.0-controlled")
    sys.exit(0)

if args[0] == "review":
    cwd = os.getcwd()
    log_event({"kind": "tool_review", "args": args, "cwd": cwd})
    print("PASS: no actionable issues found")
    sys.exit(0)

# Extract workspace dir (-C <dir>) and prompt text (argv or stdin).
cwd = os.getcwd()
prompt_parts = []
i = 0
while i < len(args):
    a = args[i]
    if a == "-C" and i + 1 < len(args):
        cwd = args[i + 1]
        i += 2
        continue
    if a in ("--message", "-m") and i + 1 < len(args):
        prompt_parts.append(args[i + 1])
        i += 2
        continue
    if a == "--":
        prompt_parts.extend(args[i + 1:])
        break
    if a == "-":
        prompt_parts.append(sys.stdin.read())
        i += 1
        continue
    i += 1

prompt = "\\n".join(prompt_parts)
if not prompt.strip() and not sys.stdin.isatty():
    prompt = sys.stdin.read()

rows_path = os.path.join(cwd, "rows.json")
with open(rows_path, "r", encoding="utf-8") as f:
    rows = json.load(f)

# Determine requested output CSV filename dynamically from prompt (never hardcoded).
m_file = re.search(r'([A-Za-z0-9_.-]+\\.csv)\\b', prompt)
out_name = m_file.group(1) if m_file else "export.csv"

# Extract any excluded IDs dynamically from prompt/rework instructions (supports both verb-before-ID and ID-before-verb Chinese phrasing).
excluded = set()
for m in re.finditer(r'(?:剔除|排除|去掉|移除|删除|不要|不含)\\s*(?:订单|单号|记录)?\\s*([A-Za-z][A-Za-z0-9_-]*\\d[A-Za-z0-9_-]*)', prompt):
    excluded.add(m.group(1).strip())
for m in re.finditer(r'\\b([A-Za-z][A-Za-z0-9_-]*\\d[A-Za-z0-9_-]*)\\b[^。！？\\n]{0,14}(?:需要|要|请|务必|应)?(?:被)?(?:剔除|排除|去掉|移除|删除|不要)', prompt):
    excluded.add(m.group(1).strip())

selected = []
for row in rows:
    if not row.get("verified", False):
        continue
    rid = str(row.get("id", "")).strip()
    if rid and rid not in excluded:
        selected.append(rid)

out_path = os.path.join(cwd, out_name)
csv_content = "id\\n" + "\\n".join(selected) + ("\\n" if selected else "")
with open(out_path, "w", encoding="utf-8", newline="\\n") as f:
    f.write(csv_content)

digest = hashlib.sha256(csv_content.encode("utf-8")).hexdigest()
branch = ""
try:
    branch = subprocess.check_output(["git", "rev-parse", "--abbrev-ref", "HEAD"], cwd=cwd, text=True).strip()
except Exception:
    pass

# Keep a deterministic snapshot copy in audit dir so download SHA256 can verify BOTH V1 and V2 even after V2 overwrites result.csv!
snap_dir = os.path.join(os.path.dirname(audit_path), "disk_snapshots")
os.makedirs(snap_dir, exist_ok=True)
existing_biz = 0
if os.path.exists(audit_path):
    with open(audit_path, "r", encoding="utf-8") as f:
        for line in f:
            try:
                if json.loads(line).get("kind") == "business":
                    existing_biz += 1
            except Exception:
                pass
ver_num = existing_biz + 1
snap_path = os.path.join(snap_dir, f"V{ver_num}-{out_name}")
with open(snap_path, "w", encoding="utf-8", newline="\\n") as f:
    f.write(csv_content)

log_event({
    "kind": "business",
    "version": f"V{ver_num}",
    "cwd": cwd,
    "branch": branch,
    "outputFile": out_name,
    "outputPath": out_path,
    "snapshotPath": snap_path,
    "sha256": digest,
    "rows": selected,
    "excluded": sorted(excluded),
})
print(f"thread_id: thr_e2e_controlled_1")
print(f"Exported {len(selected)} verified rows to {out_name} (excluded={sorted(excluded)}).")
`;
  fs.writeFileSync(scriptPath, py, { mode: 0o755 });
  fs.writeFileSync(claudePath, py, { mode: 0o755 });
  return scriptPath;
}

function readAuditEvents(auditLogPath) {
  if (!fs.existsSync(auditLogPath)) return [];
  return fs
    .readFileSync(auditLogPath, 'utf8')
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)
    .map((l) => JSON.parse(l));
}

async function waitForCondition(fn, timeoutMs = 45_000, intervalMs = 250, label = 'condition') {
  const deadline = Date.now() + timeoutMs;
  let lastErr = null;
  while (Date.now() < deadline) {
    try {
      const val = await fn();
      if (val) return val;
    } catch (e) {
      lastErr = e;
    }
    await new Promise((r) => setTimeout(r, intervalMs));
  }
  throw new Error(`Timed out waiting for ${label}${lastErr ? `: ${lastErr.message}` : ''}`);
}

async function apiReq(baseUrl, cookie, method, apiPath, body) {
  const headers = { Origin: baseUrl };
  if (cookie) headers.Cookie = cookie;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const res = await fetch(`${baseUrl}${apiPath}`, {
    method,
    headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  let json = null;
  try {
    json = JSON.parse(text);
  } catch {}
  return { status: res.status, ok: res.ok, headers: res.headers, text, json };
}

function extractCookieHeader(headers) {
  const setCookies = typeof headers.getSetCookie === 'function'
    ? headers.getSetCookie()
    : (headers.get('set-cookie') ? [headers.get('set-cookie')] : []);
  return setCookies.map((c) => c.split(';')[0]).filter(Boolean).join('; ');
}

async function startThreeUserEnv(config) {
  const workDir = canonicalTmpBase();
  const serverDataDir = path.join(workDir, 'server');
  const compHomeDir = path.join(workDir, 'companion-home');
  const binDir = path.join(workDir, 'bin');
  const auditLogPath = path.join(workDir, 'codex-audit.jsonl');
  fs.mkdirSync(serverDataDir, { recursive: true });
  fs.mkdirSync(compHomeDir, { recursive: true });
  fs.mkdirSync(binDir, { recursive: true });

  makeControlledCodexScript(binDir, auditLogPath);

  // 1. Create real bare Git repo + working clone with rows.json on branch main.
  const bareRepoDir = path.join(workDir, `origin-${config.repoName}.git`);
  const workRepoDir = path.join(workDir, `work-${config.repoName}`);
  execFileSync('git', ['init', '--bare', '-b', 'main', bareRepoDir], { stdio: 'pipe' });
  execFileSync('git', ['clone', bareRepoDir, workRepoDir], { stdio: 'pipe' });
  execFileSync('git', ['config', 'user.email', 'e2e@webuddy.local'], { cwd: workRepoDir });
  execFileSync('git', ['config', 'user.name', 'Webuddy E2E'], { cwd: workRepoDir });
  execFileSync('git', ['checkout', '-B', 'main'], { cwd: workRepoDir, stdio: 'pipe' });

  const rowsJsonPath = path.join(workRepoDir, 'rows.json');
  fs.writeFileSync(rowsJsonPath, JSON.stringify(config.rowsData, null, 2) + '\n', 'utf8');
  const initialRowsSha = sha256File(rowsJsonPath);
  fs.writeFileSync(path.join(workRepoDir, 'README.md'), `# ${config.repoName}\n`, 'utf8');
  execFileSync('git', ['add', 'rows.json', 'README.md'], { cwd: workRepoDir });
  execFileSync('git', ['commit', '-m', 'seed rows.json'], { cwd: workRepoDir, stdio: 'pipe' });
  execFileSync('git', ['push', '-u', 'origin', 'main'], { cwd: workRepoDir, stdio: 'pipe' });

  // 2. Seed real bcrypt password accounts (platform_admin + B + A + C).
  const seedFile = path.join(workDir, 'seed.json');
  const pw = 'WebuddyE2E!2026';
  fs.writeFileSync(
    seedFile,
    JSON.stringify({
      users: [
        { login: 'e2e_admin', password: pw, name: '系统管理员', admin: true },
        { login: config.actors.B.login, password: pw, name: config.actors.B.name, admin: false },
        { login: config.actors.A.login, password: pw, name: config.actors.A.name, admin: false },
        { login: config.actors.C.login, password: pw, name: config.actors.C.name, admin: false },
      ],
    }),
  );

  // 3. Start real Go server (serves web/ + web/native-chat/ from repoRoot).
  const serverProc = spawn(
    serverBin,
    ['-addr', '127.0.0.1:0', '-seed', seedFile, '-work-root', serverDataDir],
    {
      cwd: repoRoot,
      env: {
        ...process.env,
        TMPDIR: workDir,
        AGENTFLOW_AUTH_REQUIRED: 'true',
        WEBUDDY_SIGNUP_ENABLED: '1',
        WEBUDDY_DATA_DIR: path.join(serverDataDir, 'data'),
        WEBUDDY_TEAM_KB_DIR: path.join(serverDataDir, 'team_kb'),
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    },
  );
  const serverLogs = [];
  serverProc.stderr.on('data', (d) => serverLogs.push(d.toString()));

  const readyInfo = await new Promise((resolve, reject) => {
    let settled = false;
    const rl = readline.createInterface({ input: serverProc.stdout });
    const timer = setTimeout(() => reject(new Error(`Server start timeout:\n${serverLogs.join('')}`)), 25_000);
    rl.on('line', (line) => {
      if (serverLogs.length < 400) serverLogs.push(line + '\n');
      if (!settled && line.startsWith('READY ')) {
        settled = true;
        clearTimeout(timer);
        resolve(JSON.parse(line.slice(6)));
      }
    });
    serverProc.on('exit', (code) => {
      if (!settled) {
        clearTimeout(timer);
        reject(new Error(`Server exited early (${code}):\n${serverLogs.join('')}`));
      }
    });
  });

  const baseUrl = readyInfo.baseUrl;
  const usersByLogin = Object.fromEntries(readyInfo.users.map((u) => [u.loginName, u]));

  // 4. Authenticate all 3 accounts via real POST /api/auth/password.
  async function loginAPI(login) {
    const res = await apiReq(baseUrl, '', 'POST', '/api/auth/password', { login, password: pw });
    if (!res.ok) throw new Error(`login ${login} failed (${res.status}): ${res.text}`);
    return extractCookieHeader(res.headers);
  }
  const cookieAdmin = await loginAPI('e2e_admin');
  const cookieA = await loginAPI(config.actors.A.login);
  const cookieB = await loginAPI(config.actors.B.login);
  const cookieC = await loginAPI(config.actors.C.login);

  // 5. Create shared team tenant (A creates, B & C join via real inviteCode).
  const tRes = await apiReq(baseUrl, cookieA, 'POST', '/api/tenants', {
    name: `${config.primaryProject.name}协作空间`,
    description: 'Three-user collaboration E2E team',
  });
  if (!tRes.ok) throw new Error(`createTenant failed (${tRes.status}): ${tRes.text}`);
  const tenant = tRes.json.tenant || tRes.json;
  const inviteCode = tenant.inviteCode;
  if (!inviteCode) throw new Error(`missing inviteCode: ${tRes.text}`);

  for (const ck of [cookieB, cookieC]) {
    const jRes = await apiReq(baseUrl, ck, 'POST', '/api/tenants/join', { inviteCode });
    if (!jRes.ok) throw new Error(`joinTenant failed (${jRes.status}): ${jRes.text}`);
  }

  // 6. Create primary project & secondary project + repository via real APIs.
  const userA = usersByLogin[config.actors.A.login];
  const userB = usersByLogin[config.actors.B.login];
  const userC = usersByLogin[config.actors.C.login];

  const p1Res = await apiReq(baseUrl, cookieA, 'POST', '/api/projects', {
    id: config.primaryProject.id,
    key: config.primaryProject.key,
    name: config.primaryProject.name,
    ownerId: userA.id,
    members: [
      { userId: userA.id, role: 'owner' },
      { userId: userB.id, role: 'member' },
      { userId: userC.id, role: 'member' },
    ],
  });
  if (!p1Res.ok) throw new Error(`create primary project failed (${p1Res.status}): ${p1Res.text}`);
  const proj1 = p1Res.json;

  const p2Res = await apiReq(baseUrl, cookieA, 'POST', '/api/projects', {
    id: config.secondaryProject.id,
    key: config.secondaryProject.key,
    name: config.secondaryProject.name,
    ownerId: userA.id,
    members: [
      { userId: userA.id, role: 'owner' },
      { userId: userB.id, role: 'member' },
    ],
  });
  if (!p2Res.ok) throw new Error(`create secondary project failed (${p2Res.status}): ${p2Res.text}`);
  const proj2 = p2Res.json;

  const repoRes = await apiReq(baseUrl, cookieAdmin, 'POST', '/api/repositories', {
    id: config.repoId,
    projectId: proj1.id,
    name: config.repoName,
    gongfengProjectId: `team/${config.repoName}`,
    defaultBranch: 'main',
    cloneUrl: `file://${bareRepoDir}`,
  });
  if (!repoRes.ok) throw new Error(`create repo failed (${repoRes.status}): ${repoRes.text}`);
  const repoObj = repoRes.json;

  // Bind defaultRepositoryId on proj1.
  await apiReq(baseUrl, cookieA, 'PUT', '/api/projects', {
    ...proj1,
    defaultRepositoryId: repoObj.id,
  });

  // 7. Create real API token for Tech A & launch real webuddy-companion daemon.
  const tokRes = await apiReq(baseUrl, cookieA, 'POST', '/api/auth/tokens', {
    name: 'companion-e2e',
  });
  if (!tokRes.ok) throw new Error(`create token failed (${tokRes.status}): ${tokRes.text}`);
  const apiToken = tokRes.json.token;
  if (!apiToken) throw new Error(`empty token: ${tokRes.text}`);

  const compPort = await getFreePort();
  const deviceId = `dev-${config.actors.A.login}`;
  const deviceName = `${config.actors.A.name}的电脑`;
  const compCfg = {
    deviceId,
    deviceName,
    serverUrl: baseUrl,
    apiToken,
    listenAddr: `127.0.0.1:${compPort}`,
    worktreeRoot: path.join(compHomeDir, 'worktrees'),
    repoCacheRoot: path.join(compHomeDir, 'repos'),
    repoPaths: {
      [proj1.id]: workRepoDir,
      [repoObj.id]: workRepoDir,
      [config.repoName]: workRepoDir,
    },
    defaultTui: 'codex',
  };
  fs.writeFileSync(path.join(compHomeDir, 'config.json'), JSON.stringify(compCfg, null, 2), 'utf8');

  const compProc = spawn(companionBin, ['serve', '--addr', `127.0.0.1:${compPort}`, '--open=false'], {
    cwd: workRepoDir,
    env: {
      ...process.env,
      TMPDIR: workDir,
      PATH: `${binDir}:${path.dirname(execFileSync('which', ['python3'], { encoding: 'utf8' }).trim())}:${path.dirname(execFileSync('which', ['git'], { encoding: 'utf8' }).trim())}:/usr/bin:/bin`,
      WEBUDDY_COMPANION_HOME: compHomeDir,
      WEBUDDY_COMPANION_DISABLE_KEYRING: '1',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  const compLogs = [];
  compProc.stdout.on('data', (d) => compLogs.push(d.toString()));
  compProc.stderr.on('data', (d) => compLogs.push(d.toString()));

  // Wait until Companion has sent its real heartbeat and appears online for Tech A.
  await waitForCondition(
    async () => {
      const r = await apiReq(baseUrl, cookieA, 'GET', '/api/collab/devices');
      if (!r.ok) return false;
      const list = Array.isArray(r.json?.devices) ? r.json.devices : Array.isArray(r.json) ? r.json : [];
      return list.some((d) => d.id === deviceId && d.status === 'online');
    },
    25_000,
    300,
    'companion device online heartbeat',
  );

  return {
    workDir,
    baseUrl,
    pw,
    proj1,
    proj2,
    repoObj,
    workRepoDir,
    bareRepoDir,
    rowsJsonPath,
    initialRowsSha,
    auditLogPath,
    deviceId,
    deviceName,
    users: { B: userB, A: userA, C: userC },
    cookies: { B: cookieB, A: cookieA, C: cookieC },
    serverLogs,
    compLogs,
    async cleanup() {
      try { compProc.kill('SIGTERM'); } catch {}
      try { serverProc.kill('SIGTERM'); } catch {}
      await new Promise((r) => setTimeout(r, 400));
      try { compProc.kill('SIGKILL'); } catch {}
      try { serverProc.kill('SIGKILL'); } catch {}
      fs.rmSync(workDir, { recursive: true, force: true });
    },
  };
}

async function openAuthenticatedHome(browser, baseUrl, login, password, initialProjectId = '') {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    locale: 'zh-CN',
    acceptDownloads: true,
  });
  const page = await context.newPage();

  // Authenticate via real password API in this browser context so HttpOnly cookie is set cleanly.
  await page.goto(`${baseUrl}/`, { waitUntil: 'domcontentloaded' });
  const loginStatus = await page.evaluate(
    async ({ login, password }) => {
      const r = await fetch('/api/auth/password', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ login, password }),
      });
      return r.status;
    },
    { login, password },
  );
  if (loginStatus !== 200) {
    throw new Error(`Browser login failed for ${login}: HTTP ${loginStatus}`);
  }
  if (initialProjectId) {
    await page.evaluate((pid) => {
      localStorage.setItem('agentflow.projectFilter', pid);
      localStorage.setItem('agentflow.chat.project', pid);
    }, initialProjectId);
  }

  const targetUrl = initialProjectId
    ? `${baseUrl}/?projectId=${encodeURIComponent(initialProjectId)}`
    : `${baseUrl}/`;
  await page.goto(targetUrl, { waitUntil: 'networkidle' });

  const frame = page.frameLocator('#chatNextFrame');
  await frame.locator('.welcome, .home-welcome, textarea').first().waitFor({ state: 'visible', timeout: 20_000 });

  const metrics = {
    steps: [],
    activations: 0,
    textEntries: 0,
    requiredPageChanges: 0,
    requiredMessages: 0,
    manualDownloads: [],
    newTabs: 0,
  };
  let initialNavSettled = true;
  page.on('framenavigated', (f) => {
    if (f === page.mainFrame() && initialNavSettled) {
      metrics.requiredPageChanges += 1;
    }
  });
  context.on('page', () => {
    metrics.newTabs += 1;
  });

  return { context, page, frame, metrics };
}

async function triggerManualDownload(page, locator, versionLabel, actorKey, metrics) {
  const targetAttr = await locator.getAttribute('target');
  expect(targetAttr).not.toBe('_blank');
  const [download] = await Promise.all([
    page.waitForEvent('download', { timeout: 20_000 }),
    locator.click(),
  ]);
  const dlPath = await download.path();
  expect(dlPath, `download path for ${actorKey} ${versionLabel}`).toBeTruthy();
  const sha = sha256File(dlPath);
  const content = fs.readFileSync(dlPath, 'utf8');
  metrics.activations += 1;
  metrics.manualDownloads.push({
    actor: actorKey,
    version: versionLabel,
    suggestedFilename: download.suggestedFilename(),
    sha256: sha,
    bytes: Buffer.byteLength(content, 'utf8'),
    content,
  });
  metrics.steps.push({ actor: actorKey, kind: 'download', label: `下载 ${versionLabel}` });
  return { sha, content, suggestedFilename: download.suggestedFilename() };
}

test.describe.serial('Webuddy Three-User Real Collaboration E2E', () => {
  test.beforeAll(() => {
    fs.mkdirSync(evidenceOutDir, { recursive: true });
    sharedBuildDir = canonicalTmpBase();
    serverBin = path.join(sharedBuildDir, 'three-user-server');
    companionBin = path.join(sharedBuildDir, 'webuddy-companion');
    execFileSync('go', ['build', '-o', serverBin, './e2e/lib/three-user-server'], {
      cwd: repoRoot,
      stdio: 'inherit',
    });
    execFileSync('go', ['build', '-o', companionBin, './cmd/webuddy-companion'], {
      cwd: repoRoot,
      stdio: 'inherit',
    });
  });

  test.afterAll(() => {
    if (sharedBuildDir) {
      fs.rmSync(sharedBuildDir, { recursive: true, force: true });
    }
  });

  const standardRows = [
    { id: 'DD2019', verified: true, amount: 120 },
    { id: 'DD2023', verified: false, amount: 80 },
    { id: 'DD2008', verified: true, amount: 240 },
    { id: 'DD2031', verified: true, amount: 95 },
    { id: 'DD2033', verified: false, amount: 50 },
    { id: 'DD2003', verified: false, amount: 30 },
    { id: 'DD2042', verified: true, amount: 310 },
    { id: 'DD2051', verified: false, amount: 65 },
    { id: 'DD2026', verified: true, amount: 185 },
    { id: 'DD2067', verified: true, amount: 420 },
  ];

  test('Round 1 (Inline Default Path): 3 users complete full V1->V2->Review->Signoff with <= [3,1,3] activations, 0 page changes, and 4 synced before/after views', async ({ browser }) => {
    const env = await startThreeUserEnv({
      actors: {
        B: { login: 'zhouyue', name: '周悦' },
        A: { login: 'linxi', name: '林溪' },
        C: { login: 'suning', name: '苏宁' },
      },
      primaryProject: { id: 'proj-retail', key: 'EXP', name: '零售运营' },
      secondaryProject: { id: 'proj-channel', key: 'CHN', name: '渠道分析' },
      repoId: 'repo-export-sample',
      repoName: 'export-sample',
      rowsData: standardRows,
    });

    const sessions = [];
    try {
      const sessB = await openAuthenticatedHome(browser, env.baseUrl, 'zhouyue', env.pw);
      const sessA = await openAuthenticatedHome(browser, env.baseUrl, 'linxi', env.pw, env.proj2.id);
      const sessC = await openAuthenticatedHome(browser, env.baseUrl, 'suning', env.pw);
      sessions.push(sessB, sessA, sessC);

      // --- Step B1: Ops B describes task once in natural language on homepage & clicks 1-click submit ---
      const composerB = sessB.frame.locator('textarea').first();
      const promptB =
        '零售运营的对账表请林溪处理，只要已核验订单，按原顺序导出 result.csv，单列 id，苏宁复核，我签收。';
      await composerB.fill(promptB);
      sessB.metrics.textEntries += 1;
      sessB.metrics.steps.push({ actor: 'B', kind: 'input', label: '首页输入自然语言交办' });

      const handoffBar = sessB.frame.locator('[data-handoff-bar="true"]');
      await expect(handoffBar).toBeVisible({ timeout: 10_000 });
      const submitBtnB = sessB.frame.locator('[data-handoff-submit="true"]');
      await expect(submitBtnB).toBeEnabled();
      await expect(submitBtnB).toContainText('发给林溪');
      await submitBtnB.click();
      sessB.metrics.activations += 1;
      sessB.metrics.steps.push({ actor: 'B', kind: 'click', label: '点击「发给林溪」' });

      // B immediately sees waiting-takeover card on homepage (no page navigation).
      await expect(sessB.frame.locator('.home-work-card').first()).toBeVisible({ timeout: 15_000 });

      // --- Step A1: Tech A (currently viewing 渠道分析) sees cross-project card on homepage & clicks 接手并开始 ---
      const cardA = sessA.frame.locator('.home-work-card[data-for-me="true"]').first();
      await expect(cardA).toBeVisible({ timeout: 15_000 });
      await expect(cardA).toContainText('零售运营');
      await expect(cardA).toContainText('EXP-1');
      await expect(cardA).toContainText('林溪的电脑');
      await expect(cardA).toContainText('export-sample');
      await expect(cardA).toContainText('main');
      const takeoverBtn = cardA.locator('[data-home-action="accept_takeover"]');
      await expect(takeoverBtn).toBeVisible();
      await takeoverBtn.click();
      sessA.metrics.activations += 1;
      sessA.metrics.steps.push({ actor: 'A', kind: 'click', label: '点击「接手并开始」' });

      // --- Wait for real Companion + controlled codex to produce V1 (6 rows) ---
      const cardCV1 = sessC.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_review"]').first();
      await expect(cardCV1).toBeVisible({ timeout: 45_000 });
      await expect(cardCV1).toContainText('V1');
      await expect(cardCV1).toContainText('共 6 笔');
      for (const id of ['DD2019', 'DD2008', 'DD2031', 'DD2042', 'DD2026', 'DD2067']) {
        await expect(cardCV1.locator('.home-work-table')).toContainText(id);
      }

      // --- Step C1 + C2: Finance C types exclusion comment & clicks 退回重做 ---
      const commentInputC = cardCV1.locator('.home-work-comment-input');
      await commentInputC.fill('剔除 DD2031，其余不变');
      sessC.metrics.textEntries += 1;
      sessC.metrics.steps.push({ actor: 'C', kind: 'input', label: '填写退回意见（剔除 DD2031）' });

      const returnBtnC = cardCV1.locator('[data-home-action="return_rework"]');
      await expect(returnBtnC).toBeEnabled();
      await returnBtnC.click();
      sessC.metrics.activations += 1;
      sessC.metrics.steps.push({ actor: 'C', kind: 'click', label: '点击「退回重做」' });

      // --- Wait for real Companion to produce V2 (5 rows, DD2031 removed) ---
      const cardCV2 = sessC.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_review"]').first();
      await expect(cardCV2).toContainText('V2', { timeout: 45_000 });
      await expect(cardCV2).toContainText('共 5 笔');
      await expect(cardCV2.locator('[data-artifact-diff="true"]')).toContainText('6 笔变 5 笔');
      await expect(cardCV2.locator('[data-artifact-diff="true"]')).toContainText('DD2031');
      await expect(cardCV2.locator('.home-work-table')).not.toContainText('DD2031');

      // --- Step C3: Finance C clicks 复核通过 (0 text entries) ---
      const approveBtnC = cardCV2.locator('[data-home-action="approve_review"]');
      await approveBtnC.click();
      sessC.metrics.activations += 1;
      sessC.metrics.steps.push({ actor: 'C', kind: 'click', label: '点击「复核通过」' });

      // Wait for B's homepage to auto-update to waiting_signoff (V2 reviewed by 苏宁).
      const cardBV2 = sessB.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_signoff"]').first();
      await expect(cardBV2).toBeVisible({ timeout: 15_000 });
      await expect(cardBV2).toContainText('苏宁已复核 V2');
      await expect(cardBV2).toContainText('共 5 笔');

      // --- Capture 4 real screenshots BEFORE B's signoff (using isolated observer context for cross-page views) ---
      const shotDir = path.join(evidenceOutDir, 'screenshots');
      fs.mkdirSync(shotDir, { recursive: true });
      await sessB.page.screenshot({ path: path.join(shotDir, 'before_01_home.png'), fullPage: false });

      const obsCtx = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: 'zh-CN' });
      sessions.push({ context: obsCtx });
      const obsIssuesPage = await obsCtx.newPage();
      await obsIssuesPage.goto(`${env.baseUrl}/`, { waitUntil: 'domcontentloaded' });
      await obsIssuesPage.evaluate(
        async ({ login, password }) => {
          await fetch('/api/auth/password', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ login, password }),
          });
        },
        { login: 'zhouyue', password: env.pw },
      );

      // Fetch authoritative issueId & topicId from API.
      const issuesBeforeRes = await apiReq(env.baseUrl, env.cookies.B, 'GET', `/api/issues?projectId=${env.proj1.id}`);
      expect(issuesBeforeRes.ok).toBeTruthy();
      expect(issuesBeforeRes.json.length).toBe(1);
      const primaryIssue = issuesBeforeRes.json[0];
      const topicId = primaryIssue.collabSummary.topicId;

      // Observer Tab 1: Issues list (kept open across signoff to prove <5s live sync without manual refresh!).
      await obsIssuesPage.goto(`${env.baseUrl}/?projectId=${env.proj1.id}#issues`, { waitUntil: 'networkidle' });
      await expect(obsIssuesPage.locator(`.issue-table-row[data-id="${primaryIssue.id}"]`)).toBeVisible({ timeout: 15_000 });
      await expect(obsIssuesPage.locator(`.issue-table-row[data-id="${primaryIssue.id}"]`)).toContainText('待周悦签收');
      await expect(obsIssuesPage.locator(`.issue-table-row[data-id="${primaryIssue.id}"]`)).toContainText('85%');
      await obsIssuesPage.screenshot({ path: path.join(shotDir, 'before_02_issues_list.png') });

      // Observer Tab 2: Issue drawer (kept open across signoff).
      const obsDrawerPage = await obsCtx.newPage();
      await obsDrawerPage.goto(`${env.baseUrl}/?projectId=${env.proj1.id}#issues`, { waitUntil: 'networkidle' });
      await obsDrawerPage.locator(`.issue-table-row[data-id="${primaryIssue.id}"]`).click();
      await expect(obsDrawerPage.locator('#issueDetailDrawer.open')).toBeVisible({ timeout: 15_000 });
      await expect(obsDrawerPage.locator('#issueDetailBody')).toContainText('复核通过：苏宁');
      await expect(obsDrawerPage.locator('#issueDetailBody')).not.toContainText('尚未执行');
      await obsDrawerPage.screenshot({ path: path.join(shotDir, 'before_03_issue_drawer.png') });

      // Observer Tab 3: Collab detail page.
      const obsCollabPage = await obsCtx.newPage();
      await obsCollabPage.goto(`${env.baseUrl}/?projectId=${env.proj1.id}#collab:${encodeURIComponent(topicId)}`, { waitUntil: 'networkidle' });
      await expect(obsCollabPage.locator('#collabView')).toContainText('V2', { timeout: 15_000 });
      await obsCollabPage.screenshot({ path: path.join(shotDir, 'before_04_collab_detail.png') });

      // --- Step B2: Ops B clicks 签收 V2 directly on homepage (0 text entries) ---
      const signoffStartMs = Date.now();
      const acceptBtnB = cardBV2.locator('[data-home-action="accept_delivery"]');
      await expect(acceptBtnB).toContainText('签收 V2');
      await acceptBtnB.click();
      sessB.metrics.activations += 1;
      sessB.metrics.steps.push({ actor: 'B', kind: 'click', label: '点击「签收 V2」' });

      // Homepage updates in-place to completed.
      const doneCardB = sessB.frame.locator('.home-work-card[data-work-state="completed"]').first();
      await expect(doneCardB).toBeVisible({ timeout: 5_000 });
      await expect(doneCardB).toContainText('周悦已签收 V2');
      await sessB.page.screenshot({ path: path.join(shotDir, 'after_01_home.png') });

      // Cross-page live convergence within 5 seconds WITHOUT manual refresh!
      await expect(obsIssuesPage.locator(`.issue-table-row[data-id="${primaryIssue.id}"]`)).toContainText('已完成', { timeout: 5_000 });
      await expect(obsIssuesPage.locator(`.issue-table-row[data-id="${primaryIssue.id}"]`)).toContainText('100%', { timeout: 5_000 });
      const issuesSyncMs = Date.now() - signoffStartMs;
      await obsIssuesPage.screenshot({ path: path.join(shotDir, 'after_02_issues_list.png') });

      await expect(obsDrawerPage.locator('#issueDetailBody')).toContainText('周悦已签收 V2', { timeout: 5_000 });
      await obsDrawerPage.screenshot({ path: path.join(shotDir, 'after_03_issue_drawer.png') });

      await obsCollabPage.reload({ waitUntil: 'networkidle' });
      await expect(obsCollabPage.locator('#collabView')).toContainText('已验收完成', { timeout: 10_000 });
      await obsCollabPage.screenshot({ path: path.join(shotDir, 'after_04_collab_detail.png') });

      // --- Verify ALL hard invariants & Section 05 JSON contract ---
      const auditEvents = readAuditEvents(env.auditLogPath);
      const bizRuns = auditEvents.filter((e) => e.kind === 'business');
      const toolReviews = auditEvents.filter((e) => e.kind === 'tool_review');
      expect(bizRuns.length).toBe(2);
      expect(bizRuns[0].rows).toEqual(['DD2019', 'DD2008', 'DD2031', 'DD2042', 'DD2026', 'DD2067']);
      expect(bizRuns[1].rows).toEqual(['DD2019', 'DD2008', 'DD2042', 'DD2026', 'DD2067']);
      expect(sha256File(env.rowsJsonPath)).toBe(env.initialRowsSha);

      const issuesAfterRes = await apiReq(env.baseUrl, env.cookies.B, 'GET', `/api/issues?projectId=${env.proj1.id}`);
      expect(issuesAfterRes.json.length).toBe(1);
      expect(issuesAfterRes.json[0].status).toBe('done');
      expect(issuesAfterRes.json[0].collabSummary.state).toBe('completed');
      expect(issuesAfterRes.json[0].collabSummary.progressPct).toBe(100);
      expect(issuesAfterRes.json[0].collabSummary.review.reviewerName).toBe('苏宁');
      expect(issuesAfterRes.json[0].collabSummary.review.valid).toBe(true);
      expect(issuesAfterRes.json[0].collabSummary.receipt.acceptedBy).toBe('周悦');
      expect(issuesAfterRes.json[0].collabSummary.receipt.versionLabel).toBe('V2');

      const reviewTime = Date.parse(issuesAfterRes.json[0].collabSummary.review.reviewedAt);
      const signTime = Date.parse(issuesAfterRes.json[0].collabSummary.receipt.acceptedAt);
      expect(signTime).toBeGreaterThan(reviewTime);

      // Strict Section 05 inline quotas: maxActivations [3,1,3], maxTextEntries [1,0,1], 0 page changes.
      const actCounts = [sessB.metrics.activations, sessA.metrics.activations, sessC.metrics.activations];
      const textCounts = [sessB.metrics.textEntries, sessA.metrics.textEntries, sessC.metrics.textEntries];
      const stepCounts = [sessB.metrics.steps.length, sessA.metrics.steps.length, sessC.metrics.steps.length];
      expect(actCounts[0]).toBeLessThanOrEqual(3);
      expect(actCounts[1]).toBeLessThanOrEqual(1);
      expect(actCounts[2]).toBeLessThanOrEqual(3);
      expect(textCounts[0]).toBeLessThanOrEqual(1);
      expect(textCounts[1]).toBe(0);
      expect(textCounts[2]).toBeLessThanOrEqual(1);
      expect(stepCounts[0]).toBeLessThanOrEqual(3);
      expect(stepCounts[1]).toBeLessThanOrEqual(1);
      expect(stepCounts[2]).toBeLessThanOrEqual(3);
      expect(sessB.metrics.requiredPageChanges).toBe(0);
      expect(sessA.metrics.requiredPageChanges).toBe(0);
      expect(sessC.metrics.requiredPageChanges).toBe(0);

      fs.writeFileSync(
        path.join(evidenceOutDir, 'round1_inline.json'),
        JSON.stringify(
          {
            mode: 'inline_default',
            actorOrder: ['B', 'A', 'C'],
            steps: stepCounts,
            activations: actCounts,
            textEntries: textCounts,
            requiredPageChanges: [
              sessB.metrics.requiredPageChanges,
              sessA.metrics.requiredPageChanges,
              sessC.metrics.requiredPageChanges,
            ],
            issuesSyncMs,
            businessRuns: bizRuns.length,
            toolReviewRuns: toolReviews.length,
            diskArtifacts: bizRuns,
            rowsJsonSha256: env.initialRowsSha,
            rowsJsonUnchanged: true,
            visiblePrimaryIssues: issuesAfterRes.json.length,
            reviewAt: issuesAfterRes.json[0].collabSummary.review.reviewedAt,
            signoffAt: issuesAfterRes.json[0].collabSummary.receipt.acceptedAt,
            perActorSteps: { B: sessB.metrics.steps, A: sessA.metrics.steps, C: sessC.metrics.steps },
          },
          null,
          2,
        ),
      );
    } finally {
      for (const s of sessions) {
        try { await s.context.close(); } catch {}
      }
      await env.cleanup();
    }
  });

  test('Round 2 (Download Parity Path): all 3 users manually download V1 & V2 (6 files verified SHA256 against disk), <= [5,3,5] activations, 0 blank tabs', async ({ browser }) => {
    const env = await startThreeUserEnv({
      actors: {
        B: { login: 'zhouyue', name: '周悦' },
        A: { login: 'linxi', name: '林溪' },
        C: { login: 'suning', name: '苏宁' },
      },
      primaryProject: { id: 'proj-retail-r2', key: 'EXP', name: '零售运营' },
      secondaryProject: { id: 'proj-channel-r2', key: 'CHN', name: '渠道分析' },
      repoId: 'repo-export-r2',
      repoName: 'export-sample',
      rowsData: standardRows,
    });

    const sessions = [];
    try {
      const sessB = await openAuthenticatedHome(browser, env.baseUrl, 'zhouyue', env.pw);
      const sessA = await openAuthenticatedHome(browser, env.baseUrl, 'linxi', env.pw, env.proj2.id);
      const sessC = await openAuthenticatedHome(browser, env.baseUrl, 'suning', env.pw);
      sessions.push(sessB, sessA, sessC);

      // B submits work request (1 text, 1 activation).
      await sessB.frame.locator('textarea').first().fill(
        '零售运营的对账表请林溪处理，只要已核验订单，按原顺序导出 result.csv，单列 id，苏宁复核，我签收。',
      );
      sessB.metrics.textEntries += 1;
      await sessB.frame.locator('[data-handoff-submit="true"]').click();
      sessB.metrics.activations += 1;

      // A clicks 接手并开始 (0 text, 1 activation).
      const cardA = sessA.frame.locator('.home-work-card[data-for-me="true"]').first();
      await expect(cardA).toBeVisible({ timeout: 15_000 });
      await cardA.locator('[data-home-action="accept_takeover"]').click();
      sessA.metrics.activations += 1;

      // Wait for V1 on C, B, A; all 3 manually click V1 download link!
      const cardCV1 = sessC.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_review"]').first();
      await expect(cardCV1).toBeVisible({ timeout: 45_000 });
      await expect(sessB.frame.locator('a.home-work-download-link[data-download-version="V1"]').first()).toBeVisible({ timeout: 15_000 });
      await expect(sessA.frame.locator('a.home-work-download-link[data-download-version="V1"]').first()).toBeVisible({ timeout: 15_000 });

      const dlBV1 = await triggerManualDownload(sessB.page, sessB.frame.locator('a.home-work-download-link[data-download-version="V1"]').first(), 'V1', 'B', sessB.metrics);
      const dlAV1 = await triggerManualDownload(sessA.page, sessA.frame.locator('a.home-work-download-link[data-download-version="V1"]').first(), 'V1', 'A', sessA.metrics);
      const dlCV1 = await triggerManualDownload(sessC.page, cardCV1.locator('a.home-work-download-link[data-download-version="V1"]').first(), 'V1', 'C', sessC.metrics);

      // C returns V1 with 1 text entry + 1 click.
      await cardCV1.locator('.home-work-comment-input').fill('剔除 DD2031，其余不变');
      sessC.metrics.textEntries += 1;
      await cardCV1.locator('[data-home-action="return_rework"]').click();
      sessC.metrics.activations += 1;

      // Wait for V2; C downloads V2 & approves V2.
      const cardCV2 = sessC.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_review"]').first();
      await expect(cardCV2).toContainText('V2', { timeout: 45_000 });
      const dlCV2 = await triggerManualDownload(sessC.page, cardCV2.locator('a.home-work-download-link[data-download-version="V2"]').first(), 'V2', 'C', sessC.metrics);
      await cardCV2.locator('[data-home-action="approve_review"]').click();
      sessC.metrics.activations += 1;

      // B sees waiting_signoff, downloads V2, and signs V2.
      const cardBV2 = sessB.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_signoff"]').first();
      await expect(cardBV2).toBeVisible({ timeout: 15_000 });
      const dlBV2 = await triggerManualDownload(sessB.page, cardBV2.locator('a.home-work-download-link[data-download-version="V2"]').first(), 'V2', 'B', sessB.metrics);
      await cardBV2.locator('[data-home-action="accept_delivery"]').click();
      sessB.metrics.activations += 1;

      // A downloads V2 right from A's homepage card (completed/running).
      const linkAV2 = sessA.frame.locator('a.home-work-download-link[data-download-version="V2"]').first();
      await expect(linkAV2).toBeVisible({ timeout: 15_000 });
      const dlAV2 = await triggerManualDownload(sessA.page, linkAV2, 'V2', 'A', sessA.metrics);

      // Verify all 6 downloaded files byte-for-byte SHA256 against actual V1/V2 disk files!
      const bizRuns = readAuditEvents(env.auditLogPath).filter((e) => e.kind === 'business');
      expect(bizRuns.length).toBe(2);
      const diskV1Sha = bizRuns[0].sha256;
      const diskV2Sha = bizRuns[1].sha256;

      for (const dl of [dlBV1, dlAV1, dlCV1]) {
        expect(dl.sha).toBe(diskV1Sha);
      }
      for (const dl of [dlBV2, dlAV2, dlCV2]) {
        expect(dl.sha).toBe(diskV2Sha);
      }

      // Verify strict Section 05 download-parity quotas: [5, 3, 5] activations, [2, 2, 2] manual downloads, 0 blank tabs.
      expect(sessB.metrics.activations).toBeLessThanOrEqual(5);
      expect(sessA.metrics.activations).toBeLessThanOrEqual(3);
      expect(sessC.metrics.activations).toBeLessThanOrEqual(5);
      expect(sessB.metrics.manualDownloads.length).toBe(2);
      expect(sessA.metrics.manualDownloads.length).toBe(2);
      expect(sessC.metrics.manualDownloads.length).toBe(2);
      expect(sessB.metrics.newTabs + sessA.metrics.newTabs + sessC.metrics.newTabs).toBe(0);
      expect(sessB.metrics.requiredPageChanges + sessA.metrics.requiredPageChanges + sessC.metrics.requiredPageChanges).toBe(0);

      fs.writeFileSync(
        path.join(evidenceOutDir, 'round2_download_parity.json'),
        JSON.stringify(
          {
            mode: 'download_parity',
            actorOrder: ['B', 'A', 'C'],
            activations: [sessB.metrics.activations, sessA.metrics.activations, sessC.metrics.activations],
            textEntries: [sessB.metrics.textEntries, sessA.metrics.textEntries, sessC.metrics.textEntries],
            manualDownloadsPerActor: [
              sessB.metrics.manualDownloads.length,
              sessA.metrics.manualDownloads.length,
              sessC.metrics.manualDownloads.length,
            ],
            newTabs: [sessB.metrics.newTabs, sessA.metrics.newTabs, sessC.metrics.newTabs],
            diskV1Sha256: diskV1Sha,
            diskV2Sha256: diskV2Sha,
            downloads: [
              ...sessB.metrics.manualDownloads,
              ...sessA.metrics.manualDownloads,
              ...sessC.metrics.manualDownloads,
            ].map(({ content, ...rest }) => rest),
          },
          null,
          2,
        ),
      );
    } finally {
      for (const s of sessions) {
        try { await s.context.close(); } catch {}
      }
      await env.cleanup();
    }
  });

  test('Round 3 (Zero Hardcoding + Resilience): alternate names/projects/orders succeed under 800ms slow unrelated reviews & transient 503', async ({ browser }) => {
    const altRows = [
      { id: 'ORD-101', verified: true },
      { id: 'ORD-102', verified: false },
      { id: 'ORD-103', verified: true },
      { id: 'ORD-104', verified: true },
      { id: 'ORD-105', verified: false },
      { id: 'ORD-106', verified: true },
    ];
    const env = await startThreeUserEnv({
      actors: {
        B: { login: 'wuning', name: '吴宁' },
        A: { login: 'chenhang', name: '陈航' },
        C: { login: 'shenqing', name: '沈青' },
      },
      primaryProject: { id: 'proj-settle', key: 'STL', name: '结算中心' },
      secondaryProject: { id: 'proj-risk', key: 'RSK', name: '风控中心' },
      repoId: 'repo-settle-data',
      repoName: 'settle-data',
      rowsData: altRows,
    });

    const sessions = [];
    try {
      const sessB = await openAuthenticatedHome(browser, env.baseUrl, 'wuning', env.pw);
      const sessA = await openAuthenticatedHome(browser, env.baseUrl, 'chenhang', env.pw, env.proj2.id);
      const sessC = await openAuthenticatedHome(browser, env.baseUrl, 'shenqing', env.pw);
      sessions.push(sessB, sessA, sessC);

      // Inject 800ms slow unrelated /api/code-reviews and 1 transient 503 on B's inbox.
      let bInbox503Fired = false;
      await sessB.context.route('**/api/code-reviews*', async (route) => {
        await new Promise((r) => setTimeout(r, 800));
        await route.continue();
      });
      await sessB.context.route('**/api/collab/inbox*', async (route) => {
        if (!bInbox503Fired && sessB.metrics.activations > 0) {
          bInbox503Fired = true;
          await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'temporary 503' }) });
          return;
        }
        await route.continue();
      });

      await sessB.frame.locator('textarea').first().fill(
        '结算中心的清分清单请陈航导出 settlement.csv，只要已核验记录，按原顺序，单列 id，沈青复核，我签收。',
      );
      sessB.metrics.textEntries += 1;
      const submitB = sessB.frame.locator('[data-handoff-submit="true"]');
      await expect(submitB).toContainText('发给陈航');
      await submitB.click();
      sessB.metrics.activations += 1;

      const cardA = sessA.frame.locator('.home-work-card[data-for-me="true"]').first();
      await expect(cardA).toBeVisible({ timeout: 15_000 });
      await expect(cardA).toContainText('结算中心');
      await expect(cardA).toContainText('陈航的电脑');
      await cardA.locator('[data-home-action="accept_takeover"]').click();
      sessA.metrics.activations += 1;

      const cardCV1 = sessC.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_review"]').first();
      await expect(cardCV1).toBeVisible({ timeout: 45_000 });
      await expect(cardCV1).toContainText('settlement.csv');
      await expect(cardCV1).toContainText('共 4 笔');
      await cardCV1.locator('.home-work-comment-input').fill('排除 ORD-104，其余保持不变');
      sessC.metrics.textEntries += 1;
      await cardCV1.locator('[data-home-action="return_rework"]').click();
      sessC.metrics.activations += 1;

      const cardCV2 = sessC.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_review"]').first();
      await expect(cardCV2).toContainText('V2', { timeout: 45_000 });
      await expect(cardCV2).toContainText('共 3 笔');
      await expect(cardCV2.locator('[data-artifact-diff="true"]')).toContainText('ORD-104');
      await cardCV2.locator('[data-home-action="approve_review"]').click();
      sessC.metrics.activations += 1;

      const cardBV2 = sessB.frame.locator('.home-work-card[data-for-me="true"][data-work-state="waiting_signoff"]').first();
      await expect(cardBV2).toBeVisible({ timeout: 20_000 });
      await cardBV2.locator('[data-home-action="accept_delivery"]').click();
      sessB.metrics.activations += 1;

      await expect(sessB.frame.locator('.home-work-card[data-work-state="completed"]').first()).toContainText('吴宁已签收 V2', { timeout: 10_000 });

      const bizRuns = readAuditEvents(env.auditLogPath).filter((e) => e.kind === 'business');
      expect(bizRuns.length).toBe(2);
      expect(bizRuns[0].rows).toEqual(['ORD-101', 'ORD-103', 'ORD-104', 'ORD-106']);
      expect(bizRuns[1].rows).toEqual(['ORD-101', 'ORD-103', 'ORD-106']);
      expect(bizRuns[1].outputFile).toBe('settlement.csv');
      expect(sha256File(env.rowsJsonPath)).toBe(env.initialRowsSha);

      fs.writeFileSync(
        path.join(evidenceOutDir, 'round3_alt_resilience.json'),
        JSON.stringify(
          {
            mode: 'alternate_names_and_resilience',
            actors: ['吴宁', '陈航', '沈青'],
            project: '结算中心',
            outputFile: 'settlement.csv',
            activations: [sessB.metrics.activations, sessA.metrics.activations, sessC.metrics.activations],
            textEntries: [sessB.metrics.textEntries, sessA.metrics.textEntries, sessC.metrics.textEntries],
            businessRuns: bizRuns.length,
            v1Rows: bizRuns[0].rows,
            v2Rows: bizRuns[1].rows,
            transient503Injected: bInbox503Fired,
          },
          null,
          2,
        ),
      );
    } finally {
      for (const s of sessions) {
        try { await s.context.close(); } catch {}
      }
      await env.cleanup();
    }
  });
});
