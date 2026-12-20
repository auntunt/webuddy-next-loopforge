import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import {fileURLToPath} from 'node:url';

const dir = path.dirname(fileURLToPath(import.meta.url));
const source = fs.readFileSync(path.join(dir, 'collab.js'), 'utf8');

function makeNode(id = '') {
  return {
    id,
    _html: '',
    value: '',
    textContent: '',
    hidden: false,
    disabled: false,
    dataset: {},
    style: {},
    elements: {},
    childrenMap: new Map(),
    classList: {
      set: new Set(['active']),
      contains(c) { return this.set.has(c); },
      toggle(c, f) { if (f === undefined ? !this.set.has(c) : f) this.set.add(c); else this.set.delete(c); },
      add(c) { this.set.add(c); },
      remove(c) { this.set.delete(c); },
    },
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = String(v); },
    addEventListener() {},
    setAttribute() {},
    focus() {},
    scrollIntoView() {},
    querySelector(sel) { return this.childrenMap.get(sel) || null; },
    querySelectorAll() { return []; },
  };
}

function makeEnv({user, projects, sessionMap, apiHandler} = {}) {
  const nodes = new Map();
  const getNode = sel => {
    if (!nodes.has(sel)) nodes.set(sel, makeNode(sel));
    return nodes.get(sel);
  };
  const ctNew = getNode('#ctNew');
  const titleInput = makeNode('title');
  const bodyInput = makeNode('docMarkdown');
  const projSelect = makeNode('#ctNewProject');
  const submitBtn = makeNode('submit');
  const unavailNotice = makeNode('unavail');
  const createNotice = makeNode('createNotice');
  ctNew.elements = {title: titleInput, docMarkdown: bodyInput, projectId: projSelect};
  ctNew.childrenMap.set('#ctNewProject', projSelect);
  ctNew.childrenMap.set('button[type="submit"]', submitBtn);
  ctNew.childrenMap.set('[data-unavailable-target-notice]', unavailNotice);
  ctNew.childrenMap.set('[data-create-error-notice]', createNotice);

  const store = sessionMap || new Map();
  const localMap = new Map();
  const calls = [];
  const toasts = [];
  const state = {
    currentUser: user || {id: 2, loginName: 'bob', name: 'Bob'},
    projectFilter: '',
    data: {
      projects: projects || [
        {id: 'proj-p', name: 'P', defaultRepositoryId: 'repo-p'},
        {id: 'proj-q', name: 'Q', defaultRepositoryId: ''},
        {id: 'proj-r', name: 'R', defaultRepositoryId: 'repo-r'},
      ],
    },
  };
  const ctx = vm.createContext({
    console,
    Date,
    Math,
    JSON,
    URL,
    Set,
    Map,
    Array,
    Object,
    String,
    Number,
    Boolean,
    RegExp,
    Error,
    Promise,
    setTimeout,
    clearTimeout,
    setInterval: () => 0,
    clearInterval: () => {},
    localStorage: {
      getItem: k => localMap.get(k) ?? null,
      setItem: (k, v) => localMap.set(k, String(v)),
      removeItem: k => localMap.delete(k),
    },
    sessionStorage: {
      getItem: k => store.get(k) ?? null,
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: k => store.delete(k),
    },
    location: {href: 'http://127.0.0.1:8080/#/collab', hash: '#/collab', origin: 'http://127.0.0.1:8080'},
    history: {replaceState() {}, state: null},
    window: {innerWidth: 1440},
    document: {hidden: false, querySelectorAll: () => []},
    MutationObserver: class { observe() {} disconnect() {} },
    FormData: class extends Map {},
    state,
    $: sel => getNode(sel),
    escapeHTML: s => String(s ?? '').replace(/[&<>"']/g, m => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'}[m])),
    renderMarkdown: s => String(s ?? ''),
    fmtTime: s => String(s ?? ''),
    toast: msg => toasts.push(String(msg)),
    api: async (url, opts = {}) => {
      calls.push({url, opts});
      if (apiHandler) return apiHandler(url, opts);
      return [];
    },
    fetch: async () => { throw new TypeError('blocked'); },
    collabSyncProjectScope: () => {},
    loadCollabView: async () => {},
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  return {ctx, ui, state, nodes, ctNew, titleInput, bodyInput, projSelect, submitBtn, calls, toasts, store};
}

test('P0-1 Path A: reopening unassigned draft targeting R under filter P keeps picker and submits to R', async () => {
  const posted = [];
  const env = makeEnv({
    apiHandler: async (url, opts) => {
      if (opts.method === 'POST' && url === '/api/collab/topics') {
        const body = JSON.parse(opts.body);
        posted.push(body);
        return {id: 'ct_r_1', ...body, status: 'draft'};
      }
      if (url.startsWith('/api/collab/topics?')) return [];
      return {topic: {id: 'ct_r_1', title: '新口径 R-701', projectId: 'proj-r', status: 'draft', docMarkdown: ''}, entries: [], sources: [], commands: [], rules: []};
    },
  });
  const {ctx, ui, nodes, ctNew, titleInput, bodyInput, projSelect} = env;
  ctx.collabStageHomeDraft({
    text: '初始草稿',
    projectId: '',
    storageKey: '__unassigned__',
    fromWorkbench: true,
  });
  ui.projectId = '';
  ctx.collabRender();

  // Select R and edit R-701 under 全部项目
  projSelect.value = 'proj-r';
  projSelect.onchange();
  titleInput.value = '新口径 R-701';
  bodyInput.value = '改发 R 团队。仅限本期新口径 R-701。';
  bodyInput.oninput();
  titleInput.oninput();

  // Switch left filter to P, then click "打开 R 草稿" (focusedDraftKey = '__unassigned__')
  ui.projectId = 'proj-p';
  ui.focusedDraftKey = '__unassigned__';
  ctNew.dataset = {draftProject: 'proj-p', draftId: ''};
  projSelect.value = '';
  ctx.collabRender();

  const html = nodes.get('#collabRoot').innerHTML;
  assert.match(html, /id="ctNewProject"/, 'project picker must remain visible when opening unassigned draft under P');
  assert.match(html, /value="proj-r" selected/, 'saved target R must stay selected');
  assert.match(html, /在 R 创建并共享/, 'submit button must target R, not P');
  assert.equal(ctNew.dataset.explicitPicker, '1');

  projSelect.value = 'proj-r';
  await ctNew.onsubmit({preventDefault() {}, currentTarget: ctNew});
  assert.equal(posted.length, 1);
  assert.equal(posted[0].projectId, 'proj-r');
  assert.equal(posted[0].repositoryId, 'repo-r');
  assert.equal(posted[0].docMarkdown, '改发 R 团队。仅限本期新口径 R-701。');
});

test('P0-1 Path A undo: cleared unassigned draft opened under P blocks submit with 0 POSTs', async () => {
  const posted = [];
  const env = makeEnv({
    apiHandler: async (url, opts) => {
      if (opts.method === 'POST' && url === '/api/collab/topics') {
        posted.push(JSON.parse(opts.body));
        return {id: 'ct_bad'};
      }
      return [];
    },
  });
  const {ctx, ui, nodes, ctNew, titleInput, bodyInput, projSelect} = env;
  ctx.collabStageHomeDraft({
    text: '初始草稿',
    projectId: '',
    storageKey: '__unassigned__',
    fromWorkbench: true,
  });
  ui.projectId = '';
  ctx.collabRender();
  projSelect.value = 'proj-r';
  projSelect.onchange();
  bodyInput.value = 'R-701 撤回稿';
  bodyInput.oninput();
  projSelect.value = '';
  projSelect.onchange();

  ui.projectId = 'proj-p';
  ui.focusedDraftKey = '__unassigned__';
  ctNew.dataset = {draftProject: 'proj-p', draftId: ''};
  ctx.collabRender();

  const html = nodes.get('#collabRoot').innerHTML;
  assert.match(html, /id="ctNewProject"/);
  assert.doesNotMatch(html, /value="proj-r" selected/);
  assert.doesNotMatch(html, /在 P 创建并共享/);

  projSelect.value = '';
  titleInput.value = 'R-701';
  await ctNew.onsubmit({preventDefault() {}, currentTarget: ctNew});
  assert.equal(posted.length, 0, 'cleared unassigned draft must never submit to P');
});

test('P0-1 Path B: active Q draft retargeted to R keeps R after reload and when switching filter to Q', async () => {
  const posted = [];
  const sharedSession = new Map();
  const env1 = makeEnv({sessionMap: sharedSession});
  env1.ctx.collabStageHomeDraft({text: 'Q 初始稿', projectId: 'proj-q', fromWorkbench: true});

  // Open Q draft under filter P, retarget to R, edit body
  env1.ui.projectId = 'proj-p';
  env1.ui.focusedDraftKey = 'proj-q';
  env1.ctx.collabRender();
  env1.projSelect.value = 'proj-r';
  env1.projSelect.onchange();
  env1.titleInput.value = '新口径 R-701';
  env1.bodyInput.value = '改发 R 团队。仅限本期新口径 R-701。';
  env1.bodyInput.oninput();
  env1.titleInput.oninput();

  // Simulate full browser reload with fresh DOM & VM state sharing sessionStorage
  const env2 = makeEnv({
    sessionMap: sharedSession,
    apiHandler: async (url, opts) => {
      if (opts.method === 'POST' && url === '/api/collab/topics') {
        const body = JSON.parse(opts.body);
        posted.push(body);
        return {id: 'ct_r_2', ...body, status: 'draft'};
      }
      if (url.startsWith('/api/collab/topics?')) return [];
      return {topic: {id: 'ct_r_2', title: '新口径 R-701', projectId: 'proj-r', status: 'draft', docMarkdown: ''}, entries: [], sources: [], commands: [], rules: []};
    },
  });
  env2.ui.projectId = 'proj-p';
  env2.ui.focusedDraftKey = 'proj-q';
  env2.ctx.collabRender();

  const htmlUnderP = env2.nodes.get('#collabRoot').innerHTML;
  assert.match(htmlUnderP, /value="proj-r" selected/, 'after reload under P, Q draft must remember R');
  assert.match(htmlUnderP, /在 R 创建并共享/);

  // Also test switching left filter directly to Q (active-same): must still preserve R
  env2.ui.projectId = 'proj-q';
  env2.ui.focusedDraftKey = '';
  env2.ctNew.dataset = {};
  env2.ctx.collabRender();
  const htmlUnderQ = env2.nodes.get('#collabRoot').innerHTML;
  assert.match(htmlUnderQ, /id="ctNewProject"/, 'picker must stay visible under Q when retargeted to R');
  assert.match(htmlUnderQ, /value="proj-r" selected/, 'retargeted choice R must hold even under Q filter');
  assert.match(htmlUnderQ, /在 R 创建并共享/);

  env2.projSelect.value = 'proj-r';
  env2.titleInput.value = '新口径 R-701';
  env2.bodyInput.value = '改发 R 团队。仅限本期新口径 R-701。';
  await env2.ctNew.onsubmit({preventDefault() {}, currentTarget: env2.ctNew});
  assert.equal(posted.length, 1);
  assert.equal(posted[0].projectId, 'proj-r');
  assert.equal(posted[0].repositoryId, 'repo-r');
});

test('P2-1: previously passed candidate made stale by repo change shows reverify prompt instead of evidence missing', () => {
  const {ctx} = makeEnv();
  const detail = {
    topic: {id: 'ct_1', status: 'active', title: '导出任务', repositoryId: 'repo-backend'},
    entries: [],
    runs: [{id: 'run_1', round: 1, status: 'done', verdict: 'passed'}],
    latestRun: {id: 'run_1', round: 1, status: 'done', verdict: 'passed'},
    commands: [],
    questions: [],
    sheet: {
      currentCandidate: {
        id: 'dc_1',
        versionLabel: 'V1',
        sourceKind: 'loop_verified',
        verificationStatus: 'passed',
        evidenceComplete: false,
        stale: true,
        needsReverify: true,
        reverifyReason: '本轮交付来自仓库 repo-p，与议题指定仓库 repo-backend 不一致，不能验收，请切回正确仓库重新执行',
      },
    },
  };
  const prog = ctx.collabProgress(detail);
  assert.equal(prog.status, '需要你补充');
  assert.match(prog.headline, /repo-backend/);
  assert.doesNotMatch(prog.headline, /证据待补齐/);
});

test('P2-2: peer stop_unconfirmed notice does not duplicate stop-unconfirmed or check-artifacts phrasing', () => {
  const {ctx} = makeEnv({user: {id: 3, loginName: 'carol', name: 'Carol'}});
  const detail = {
    topic: {id: 'ct_1', status: 'active', title: '换机测试', createdBy: 'alice'},
    entries: [],
    runs: [{id: 'run_1', round: 2, status: 'stop_unconfirmed', createdBy: 'alice'}],
    latestRun: {id: 'run_1', round: 2, status: 'stop_unconfirmed', createdBy: 'alice'},
    commands: [],
    questions: [],
    canHandoff: true,
    handoffStopState: 'stop_unconfirmed',
    handoffStopReason: '暂时无法确认原电脑已停止（设备 A 已离线）；请先核对原设备产物后再决定是否强制接管',
    handoffInitiatedBy: 'alice',
    handoffInitiatedByUserId: 1,
  };
  const prog = ctx.collabProgress(detail);
  assert.equal(prog.status, '等待确认停止');
  assert.equal((prog.headline.match(/原电脑/g) || []).length, 1, 'should mention 原电脑 only once: ' + prog.headline);
  assert.equal((prog.headline.match(/核对/g) || []).length, 1, 'should mention 核对 only once: ' + prog.headline);
  assert.match(prog.headline, /设备 A 已离线/);
});

test('P2-3: delivery card deduplicates 责任人 when 主责人 hint is shown for peer reviewer', () => {
  const {ctx} = makeEnv({user: {id: 2, loginName: 'bob-e2e', name: 'bob-e2e'}});
  const candidate = {
    id: 'dc_1',
    versionLabel: 'V1',
    sourceKind: 'loop_verified',
    verificationStatus: 'passed',
    evidenceComplete: true,
    targetEnv: 'local_sample',
    evidenceSummary: '交付已生成。',
  };
  const detail = {
    topic: {id: 'ct_1', status: 'active', title: 'Mac 交接验收', createdBy: 'alice-e2e'},
    entries: [],
    runs: [{id: 'run_1', round: 1, status: 'done', verdict: 'passed'}],
    latestRun: {id: 'run_1', round: 1, status: 'done', verdict: 'passed'},
    commands: [],
    questions: [],
    sheet: {
      nextGap: '样例通过，可验收 · 责任人：alice-e2e',
      currentCandidate: candidate,
    },
  };
  const html = ctx.collabResultHTML(detail, {
    candidate,
    ai: null,
    receipt: null,
    questions: [],
    accepted: false,
    hasNextStage: false,
    isNewerActiveRound: false,
    verdict: 'passed',
    pendingCmds: [],
  });
  assert.match(html, /主责人：alice-e2e/);
  assert.doesNotMatch(html, /责任人：alice-e2e/, 'must not duplicate 责任人 when 主责人 is already shown');
});

test('P2-2 & P2-3 polish: delivery card deduplicates reverifyReason and inbox deduplicates 可换机', () => {
  const {ctx, ui, nodes} = makeEnv({user: {id: 2, loginName: 'bob-e2e', name: 'bob-e2e'}});
  const reason = '本轮交付来自仓库 repo-p，与议题指定仓库 repo-backend 不一致，不能验收';
  const candidate = {
    id: 'dc_2',
    versionLabel: 'V1',
    sourceKind: 'loop_verified',
    verificationStatus: 'passed',
    evidenceComplete: false,
    stale: true,
    needsReverify: true,
    reverifyReason: reason,
    targetEnv: 'local_sample',
  };
  const html = ctx.collabResultHTML({
    topic: {id: 'ct_2', status: 'active', title: '月度订单处理', createdBy: 'carol-e2e'},
    entries: [],
    runs: [],
    commands: [],
    questions: [],
    sheet: {
      nextGap: `V1 须复验：${reason} · 责任人：carol-e2e`,
      currentCandidate: candidate,
    },
  }, {
    candidate,
    ai: null,
    receipt: null,
    questions: [],
    accepted: false,
    hasNextStage: false,
    isNewerActiveRound: false,
    verdict: 'passed',
    pendingCmds: [],
  });
  assert.equal(html.split(reason).length - 1, 1, 'reverifyReason must appear only once in 需要你看');

  ui.inbox = {
    needsAction: [{
      topicId: 'ct_off',
      category: 'executor_offline',
      title: '离线交接',
      headline: '答复已保存，原电脑离线 · 可换机',
      projectName: 'P',
      assigneeName: 'alice-e2e',
      forMe: true,
    }],
    summary: {executorOffline: 1, totalNeedsAction: 1},
  };
  ctx.collabRenderInbox();
  const inboxHTML = nodes.get('#ctInbox').innerHTML;
  assert.match(inboxHTML, /<strong>可换机 · 离线交接<\/strong>/);
  assert.match(inboxHTML, /<span class="ct-inbox-line">答复已保存，原电脑离线<\/span>/);
  assert.doesNotMatch(inboxHTML, /原电脑离线 · 可换机/);
});

