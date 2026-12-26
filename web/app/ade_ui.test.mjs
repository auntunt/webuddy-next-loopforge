import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { JSDOM } from '../../webtest/node_modules/jsdom/lib/api.js';

const workitemsSrc = readFileSync(new URL('./ade-workitems.js', import.meta.url), 'utf8');
const tasteSrc = readFileSync(new URL('./ade-taste-graph.js', import.meta.url), 'utf8');
const vscodeSrc = readFileSync(new URL('../vscode.js', import.meta.url), 'utf8');
const extSrc = readFileSync(new URL('../extensions/agentflow-workspace/extension.js', import.meta.url), 'utf8');

function createADEDom() {
  const dom = new JSDOM(`<!doctype html><html><body class="ade-mode-focus">
    <div id="adeModeSwitch">
      <button type="button" class="ade-mode-btn is-active" data-ade-mode="focus" aria-selected="true">交付视图</button>
      <button type="button" class="ade-mode-btn" data-ade-mode="governance" aria-selected="false">工程治理</button>
    </div>
    <div id="collabRoot"></div>
    <div id="tasteHost"></div>
  </body></html>`, { url: 'http://127.0.0.1/', runScripts: 'outside-only' });
  const { window } = dom;
  const calls = [];
  const toasts = [];
  const opened = [];

  const sampleSheet = {
    workItem: {
      id: 'wi_1',
      projectId: 'proj_1',
      repositoryId: 'repo_1',
      title: '支付对账流水导出改造',
      intentMarkdown: '确保只导出已核验流水，禁止导出草稿状态记录',
      status: 'awaiting_review',
      deliveryStage: 'awaiting_review',
      activeRound: 2,
      contextVersion: 3,
      decisionRevision: 2,
      assigneeUserId: 101,
      assigneeName: '林溪',
      reviewerUserId: 202,
      reviewerName: '苏宁',
      signerName: '周悦',
      currentCandidateId: 'cand_v2',
    },
    currentCandidate: {
      id: 'cand_v2',
      workItemId: 'wi_1',
      versionLabel: 'V2',
      treeSha: 'abc123def4567890fedcba',
      writerId: 'codex',
      writerFamily: 'openai',
      reviewerExecutor: 'claude',
      verificationStatus: 'passed',
      evidenceSummary: '通过 12 条核验规则',
      changedFiles: ['internal/pay/settle.go', 'web/app/ade-workitems.js'],
      previewUrl: '/app-preview/_s/sess_v2',
    },
    candidates: [
      { id: 'cand_v1', versionLabel: 'V1', treeSha: '111222333', returned: true },
      { id: 'cand_v2', versionLabel: 'V2', treeSha: 'abc123def4567890fedcba', accepted: false },
    ],
    entries: [
      { id: 'e_1', kind: 'comment', authorName: '苏宁', bodyMarkdown: '请补齐 Boundary Test' },
    ],
    formalReview: { valid: false, status: 'pending', reviewerName: '苏宁' },
    codeReview: { verdict: 'pass', reviewer: 'claude' },
    tmhImpact: {
      codeMap: { stats: { changedFiles: 2 } },
      highRiskHits: ['internal/pay/settle.go'],
      blindSpots: [{ id: 'bs_1', title: '跨境币种舍入边界', status: 'open' }],
    },
    highRiskHits: ['internal/pay/settle.go'],
    blindSpots: [{ id: 'bs_1', title: '跨境币种舍入边界', status: 'open' }],
    autoTests: [{ status: 'passed', summary: 'smoke 12/12 passed' }],
    signoffs: [],
    subtasks: [
      { id: 'st_1', key: 'ST-1', title: '核验 SQL 过滤条件', status: 'completed', deliveryStage: 'signed_off' },
    ],
    traceReplayRows: [
      { id: 'tr_1', ticketNo: 'TR-1', scene: '剔除未结算流水', beforeText: '6 笔', afterText: '5 笔', pinned: false },
    ],
    roi: {
      roiMultiple: 3.4,
      tokensUsed: 12800,
      costCny: 0.42,
      estimatedManualHoursSaved: 4.5,
      blockingDefectsCaught: 2,
    },
  };

  window.state = {
    projectFilter: 'proj_1',
    currentUser: { id: 202, name: '苏宁' },
    data: {
      projects: [{ id: 'proj_1', name: '零售运营', defaultRepositoryId: 'repo_1' }],
      repositories: [{ id: 'repo_1', projectId: 'proj_1', name: 'retail-ops', defaultBranch: 'main' }],
      workflows: [{ id: 'wf_1', name: '标准化修复 SOP' }],
      users: [
        { id: 101, name: '林溪' },
        { id: 202, name: '苏宁' },
        { id: 303, name: '周悦' },
      ],
    },
  };
  window.toast = (msg, kind) => toasts.push({ msg, kind });
  window.open = (url) => { opened.push(url); };
  window.api = async (path, opts = {}) => {
    const method = (opts.method || 'GET').toUpperCase();
    const body = opts.body ? JSON.parse(opts.body) : undefined;
    calls.push({ method, path, body });
    if (method === 'GET' && path.startsWith('/api/v1/work-items?')) {
      return { items: [sampleSheet.workItem], total: 1 };
    }
    if (method === 'GET' && path.endsWith('/delivery-sheet')) {
      return structuredClone(sampleSheet);
    }
    if (method === 'GET' && path === '/api/v1/repositories/repo_1/ade-contract') {
      return {
        hasL1Contract: false,
        l1Valid: false,
        preset: 'vite',
        l2Contract: { tier: 'L2', previewCommand: 'npm run dev', port: 3000 },
        tier: 'L2',
      };
    }
    if (method === 'POST' && path === '/api/v1/repositories/repo_1/ade-contract/export') {
      return { ok: true, path: '.webuddy/ade.yaml' };
    }
    if (method === 'POST' && path.endsWith('/preview/launch')) {
      return {
        running: true,
        authBootstrapUrl: '/app-preview/_cand/wi_1/_auth?code=one_time_123',
        previewBaseUrl: '/app-preview/_cand/wi_1/',
        previewTier: 'l2_preset',
        preset: 'vite',
      };
    }
    if (method === 'POST' && path === '/api/v1/work-items/smart-entry') {
      return { workItem: { id: 'wi_new', title: body.prompt, status: 'draft' } };
    }
    if (method === 'POST' && path.endsWith('/confirm-challenge')) {
      return {
        nonce: 'nonce_aba_99',
        treeSha: 'abc123def4567890fedcba',
        contextVersion: 3,
        decisionRevision: 2,
        round: 2,
      };
    }
    if (method === 'POST' && (path.endsWith('/reviews') || path.endsWith('/signoffs'))) {
      return { ok: true };
    }
    if (method === 'GET' && path === '/api/v1/work-items/wi_1/vscode?candidateId=cand_v2') {
      return { url: '/vscode.html?workItem=wi_1&treeSha=abc123def4567890fedcba&readonly=1' };
    }
    if (method === 'GET' && path.startsWith('/api/v1/taste/report')) {
      return {
        overallScore: 82,
        dimensions: [
          { id: 'architecture', label: '架构整洁', saturation: 85, status: 'distilled', distilledCount: 6, candidateCount: 7 },
          { id: 'coding_taste', label: '编码品味', saturation: 72, status: 'partial', distilledCount: 4, candidateCount: 6 },
          { id: 'anti_pattern', label: '避坑红线', saturation: 90, status: 'distilled', distilledCount: 8, candidateCount: 8 },
          { id: 'workflow', label: '研发协作', saturation: 78, status: 'partial', distilledCount: 5, candidateCount: 6 },
          { id: 'domain_rule', label: '业务规则', saturation: 82, status: 'distilled', distilledCount: 4, candidateCount: 5 },
          { id: 'tooling', label: '工具链', saturation: 76, status: 'partial', distilledCount: 3, candidateCount: 4 },
        ],
        blindSpotAdvice: ['补齐跨境币种舍入边界校验规则'],
        atoms: [
          { id: 'ta_1', dimension: 'anti_pattern', title: '禁止未校验写入', rule: '所有写操作前先核对状态快照', status: 'active' },
        ],
      };
    }
    if (method === 'POST' && path === '/api/v1/taste/atoms') {
      return { id: 'ta_2', ...body };
    }
    if (method === 'POST' && path === '/api/v1/taste/publish') {
      return { ok: true, publishedCount: 1 };
    }
    return { ok: true };
  };

  vm.runInContext(workitemsSrc, dom.getInternalVMContext());
  vm.runInContext(tasteSrc, dom.getInternalVMContext());
  return { dom, window, document: window.document, calls, toasts, opened, sampleSheet };
}

test('Focus workspace renders SmartEntry, Candidate TreeSHA, ABA confirmation, and L2 ade.yaml export', async () => {
  const { window, document, calls, toasts, opened, sampleSheet } = createADEDom();
  await window.WebuddyADE.mountFocusWorkspace('#collabRoot', 'wi_1');

  const html = document.querySelector('#collabRoot').innerHTML;
  assert.match(html, /支付对账流水导出改造/);
  assert.match(html, /abc123def4/);
  assert.match(html, /Writer:.*!=.*Reviewer:/);
  assert.match(html, /导出为 \.webuddy\/ade\.yaml/);
  assert.match(html, /4\.5h/);
  assert.match(html, /smoke 12\/12 passed/);
  assert.match(html, /剔除未结算流水/);

  // Filtering #adeStreamSearch preserves unsaved #adeSmartPrompt draft
  document.querySelector('#adeSmartPrompt').value = '草稿不丢失';
  const searchEl = document.querySelector('#adeStreamSearch');
  searchEl.value = '支付';
  searchEl.dispatchEvent(new window.Event('input', { bubbles: true }));
  assert.equal(document.querySelector('#adeSmartPrompt').value, '草稿不丢失');
  searchEl.value = '';
  searchEl.dispatchEvent(new window.Event('input', { bubbles: true }));

  // SmartEntry enforces Writer != Reviewer locally before hitting server
  document.querySelector('#adeSmartPolicyToggle').click();
  document.querySelector('#adeSmartPrompt').value = '修复结算舍入误差';
  document.querySelector('#adeSmartAssignee').value = '101';
  document.querySelector('#adeSmartReviewer').value = '101';
  document.querySelector('#adeSmartSubmitBtn').click();
  await new Promise((r) => setTimeout(r, 10));
  assert.ok(toasts.some((t) => /Writer != Reviewer/.test(t.msg)));
  assert.equal(calls.filter((c) => c.path === '/api/v1/work-items/smart-entry').length, 0);

  // Changing reviewer allows SmartEntry POST /api/v1/work-items/smart-entry
  document.querySelector('#adeSmartReviewer').value = '202';
  document.querySelector('#adeSmartSubmitBtn').click();
  await new Promise((r) => setTimeout(r, 20));
  const smartCall = calls.find((c) => c.path === '/api/v1/work-items/smart-entry');
  assert.ok(smartCall);
  assert.equal(smartCall.body.assigneeUserId, 101);
  assert.equal(smartCall.body.reviewerUserId, 202);

  // Export L2 contract as .webuddy/ade.yaml
  document.querySelector('#adeExportContractBtn').click();
  await new Promise((r) => setTimeout(r, 15));
  assert.ok(calls.some((c) => c.path === '/api/v1/repositories/repo_1/ade-contract/export'));

  // Launch isolated preview -> uses candidatePreviewStatusDTO fields (running, authBootstrapUrl, previewTier)
  document.querySelector('#adeLaunchPreviewBtn').click();
  await new Promise((r) => setTimeout(r, 15));
  const previewLink = [...document.querySelectorAll('a')].find((a) => /打开受保护预览/.test(a.textContent || ''));
  assert.ok(previewLink, 'protected preview link should render after launch');
  assert.equal(previewLink.getAttribute('href'), '/app-preview/_cand/wi_1/_auth?code=one_time_123');
  assert.match(document.querySelector('#collabRoot').innerHTML, /l2_preset/);

  // Simulate SSE preview_changed refresh on the same WorkItem/candidate (without authBootstrapUrl in delivery-sheet)
  sampleSheet.previewStatus = { candidateId: 'cand_v2', active: true, upstreamUrl: 'http://127.0.0.1:4123' };
  await window.WebuddyADE.loadWorkItems(document.querySelector('#collabRoot'), window.WebuddyADE.state.selectedId);
  const previewLinkAfterSSE = [...document.querySelectorAll('a')].find((a) => /打开受保护预览/.test(a.textContent || ''));
  assert.ok(previewLinkAfterSSE, 'protected preview link must survive SSE preview_changed refresh');
  assert.equal(previewLinkAfterSSE.getAttribute('href'), '/app-preview/_cand/wi_1/_auth?code=one_time_123');

  // Open read-only VS Code
  document.querySelector('#adeOpenVSCodeBtn').click();
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(opened.at(-1), '/vscode.html?workItem=wi_1&treeSha=abc123def4567890fedcba&readonly=1');

  // ABA Confirmation Challenge -> /signoffs with nonce + TreeSHA + contextVersion + decisionRevision
  document.querySelector('[data-ade-aba-action="signoff_accept"]').click();
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(document.querySelector('#adeConfirmModal'), 'ABA confirmation modal should open');
  document.querySelector('#adeAbaNote').value = '核验无误，确认业务签收';
  document.querySelector('#adeAbaSubmitBtn').click();
  await new Promise((r) => setTimeout(r, 20));
  const signoffCall = calls.find((c) => c.path.endsWith('/signoffs'));
  assert.ok(signoffCall);
  assert.equal(signoffCall.body.challengeNonce, 'nonce_aba_99');
  assert.equal(signoffCall.body.expectedTreeSha, 'abc123def4567890fedcba');
  assert.equal(signoffCall.body.expectedContextVersion, 3);
  assert.equal(signoffCall.body.expectedDecisionRevision, 2);
});

test('Top-level mode switch toggles focus and governance classes without dropping capabilities', () => {
  const { window, document } = createADEDom();
  assert.ok(document.body.classList.contains('ade-mode-focus'));
  window.WebuddyADE.setMode('governance');
  assert.ok(document.body.classList.contains('ade-mode-governance'));
  assert.equal(document.querySelector('[data-ade-mode="governance"]').getAttribute('aria-selected'), 'true');
  window.WebuddyADE.setMode('focus');
  assert.ok(document.body.classList.contains('ade-mode-focus'));
});

test('Taste Graph renders 6-dimension SVG radar, creates atom, and publishes to KB', async () => {
  const { window, document, calls } = createADEDom();
  const host = document.querySelector('#tasteHost');
  await window.WebuddyTasteGraph.loadReport(host, 'proj_1');
  const svg = host.querySelector('svg.ade-taste-svg');
  assert.ok(svg, 'should render 6-dimension SVG radar');
  assert.ok(host.querySelectorAll('svg.ade-taste-svg text').length >= 6);

  host.querySelector('#adeTasteTitleInput').value = '要求所有 API 返回错误码';
  host.querySelector('#adeTasteRuleInput').value = '禁止仅返回模糊 500';
  host.querySelector('#adeTasteAtomForm').dispatchEvent(new window.Event('submit', { bubbles: true, cancelable: true }));
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/taste/atoms'));

  host.querySelector('[data-taste-publish]').click();
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/taste/publish'));
});

test('Read-only VS Code boots workItem snapshot banner, disables terminal, and blocks FS writes', async () => {
  const dom = new JSDOM(`<!doctype html><html><head></head><body><div id="workbench"></div></body></html>`, {
    url: 'http://127.0.0.1/vscode.html?workItem=wi_1&treeSha=abc123def456&readonly=1',
    runScripts: 'outside-only',
  });
  const win = dom.window;
  const fetched = [];
  let createdWorkbenchOpts = null;

  win.fetch = async (url) => {
    fetched.push(String(url));
    if (String(url).includes('/api/v1/work-items/wi_1/vscode')) {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          available: true,
          readOnly: true,
          candidateId: 'cand_v2',
          treeSha: 'abc123def456',
          repositories: ['workspace'],
          changes: [{ path: 'main.go', worktree: 'M' }],
        }),
      };
    }
    return { ok: true, status: 200, json: async () => ({}) };
  };
  win.require = Object.assign(
    (deps, cb) => {
      cb(
        { create: (_el, opts) => { createdWorkbenchOpts = opts; } },
        { URI: { from: (o) => o, parse: (s) => s } },
      );
    },
    { config: () => {} },
  );
  // Intercept script tags loaded dynamically by vscode.js
  const origAppend = win.document.head.appendChild.bind(win.document.head);
  win.document.head.appendChild = (el) => {
    origAppend(el);
    if (el.tagName === 'SCRIPT' && typeof el.onload === 'function') {
      queueMicrotask(() => el.onload());
    }
    return el;
  };

  vm.runInContext(vscodeSrc, dom.getInternalVMContext());
  await new Promise((r) => setTimeout(r, 30));

  const banner = win.document.querySelector('[data-ade-readonly-banner="1"]');
  assert.ok(banner && !banner.hidden, 'readonly banner must be visible');
  assert.match(banner.textContent, /abc123def456/);
  const termBtn = win.document.querySelector('.vscode-action');
  assert.equal(termBtn.disabled, true);
  assert.equal(termBtn.hidden, true);
  assert.ok(fetched.some((u) => u.includes('/api/v1/work-items/wi_1/vscode')));
  assert.equal(createdWorkbenchOpts.configurationDefaults['editor.readOnly'], true);

  // Also verify AgentFlowFS in extension.js forbids writeFile and queries /api/v1/work-items/.../vscode/*
  const registeredCommands = [];
  let registeredProvider = null;
  const mockVscode = {
    EventEmitter: class { constructor() { this.event = () => {}; } fire() {} dispose() {} },
    Disposable: class { constructor(fn) { this.fn = fn; } dispose() { this.fn?.(); } },
    FileType: { File: 1, Directory: 2 },
    FileChangeType: { Changed: 1 },
    FileSystemError: {
      NoPermissions: (m) => Object.assign(new Error(m || 'NoPermissions'), { code: 'NoPermissions' }),
      Unavailable: (m) => new Error(m || 'Unavailable'),
      FileNotFound: () => new Error('FileNotFound'),
      FileIsADirectory: () => new Error('FileIsADirectory'),
    },
    ThemeColor: class { constructor(id) { this.id = id; } },
    Uri: { from: (o) => o, parse: (s) => s },
    Range: class {},
    scm: { createSourceControl: () => ({ createResourceGroup: () => ({ hideWhenEmpty: false, resourceStates: [] }), inputBox: {} }) },
    workspace: {
      workspaceFolders: [{
        uri: {
          authority: 'wi_1',
          path: '/',
          query: 'writable=0&mode=workitem&workItemId=wi_1&candidateId=cand_v2&treeSha=abc123def456',
        },
      }],
      getConfiguration: () => ({ get: () => [] }),
      registerFileSystemProvider: (scheme, provider, opts) => {
        if (scheme === 'agentflow') registeredProvider = { provider, opts };
        return { dispose() {} };
      },
    },
    commands: {
      registerCommand: (id, fn) => { registeredCommands.push({ id, fn }); return { dispose() {} }; },
    },
    window: {
      showErrorMessage: () => {},
      registerFileDecorationProvider: () => ({ dispose() {} }),
    },
  };
  const extCalls = [];
  const extMod = { exports: {} };
  const extCtx = vm.createContext({
    require: (id) => (id === 'vscode' ? mockVscode : {}),
    module: extMod,
    exports: extMod.exports,
    fetch: async (url) => {
      extCalls.push(String(url));
      if (String(url).includes('/vscode/tree')) {
        return {
          ok: true,
          json: async () => ({
            entries: [
              { path: 'pkg', name: 'pkg', kind: 'dir' },
              { path: 'pkg/main.go', name: 'main.go', kind: 'file', size: 10 },
            ],
          }),
        };
      }
      if (String(url).includes('/vscode/file')) return { ok: true, json: async () => ({ content: 'package main\n' }) };
      return { ok: true, json: async () => ({ diff: '@@ -1 +1 @@\n-package old\n+package main\n' }) };
    },
    TextEncoder,
    TextDecoder,
    URLSearchParams,
    setTimeout,
    clearTimeout,
    console,
  });
  vm.runInContext(extSrc, extCtx);
  extMod.exports.activate({ subscriptions: [] });
  assert.equal(registeredProvider.opts.isReadonly, true);
  const pkgStat = await registeredProvider.provider.stat({ path: '/pkg', query: '' });
  assert.equal(pkgStat.type, mockVscode.FileType.Directory);
  const rootEntries = await registeredProvider.provider.readDirectory({ path: '', query: '' });
  assert.deepEqual(JSON.parse(JSON.stringify(rootEntries)), [['pkg', mockVscode.FileType.Directory]]);
  await registeredProvider.provider.readFile({ path: '/pkg/main.go', query: '' });
  assert.ok(extCalls.some((u) => u.includes('/api/v1/work-items/wi_1/vscode/file')));
  await assert.rejects(
    () => registeredProvider.provider.writeFile({ path: '/pkg/main.go', query: '' }, new TextEncoder().encode('hack'), {}),
    /只读候选快照禁止写入/,
  );
  assert.ok(registeredCommands.some((c) => c.id === 'agentflow.newTerminal'));
});
