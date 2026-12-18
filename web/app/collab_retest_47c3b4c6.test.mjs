import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import crypto from 'node:crypto';

const source = fs.readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeNode(id = '') {
  return {
    id,
    value: '',
    textContent: '',
    _html: '',
    hidden: false,
    disabled: false,
    focused: false,
    dataset: {},
    classList: {add() {}, remove() {}, toggle() {}, contains() { return false; }},
    style: {},
    focus() { this.focused = true; },
    setAttribute() {},
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener() {},
    removeEventListener() {},
  };
}

function makeEnv({projects, projectFilter = '', apiOverride, view = 'collab', sharedStorage} = {}) {
  const nodes = new Map();
  const sStore = sharedStorage || new Map();
  const lStore = new Map();
  const apiCalls = [];
  const toasts = [];
  let currentView = view;
  const switcher = makeNode('projectSwitcher');
  switcher.value = projectFilter;
  const projList = projects || [
    {id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'},
    {id: 'proj-q', name: 'Q', ownerId: 1, defaultRepositoryId: 'repo-q'},
  ];

  const root = {
    _html: '',
    querySelectorAll: () => [],
    set innerHTML(html) {
      this._html = String(html ?? '');
      nodes.clear();
      nodes.set('#projectSwitcher', switcher);
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode(id));
      const newForm = makeNode('ctNew');
      newForm._html = (html.match(/<form id="ctNew"[\s\S]*?<\/form>/) || [''])[0];
      const titleIn = makeNode('ctNewTitle');
      const titleMatch = newForm._html.match(/name="title"[^>]*value="([^"]*)"/);
      if (titleMatch) titleIn.value = titleMatch[1];
      const bodyIn = nodes.get('#ctNewBody');
      const bodyMatch = html.match(/id="ctNewBody"[^>]*>([\s\S]*?)<\/textarea>/);
      if (bodyIn && bodyMatch) bodyIn.value = bodyMatch[1];
      const projIn = nodes.get('#ctNewProject');
      if (projIn) {
        const selMatch = html.match(/<select[^>]*id="ctNewProject"[^>]*>([\s\S]*?)<\/select>/);
        const optMatch = selMatch?.[1]?.match(/<option value="([^"]*)" selected>/);
        projIn.value = optMatch ? optMatch[1] : '';
      }
      const submitBtn = makeNode('ctNewSubmit');
      const submitMatch = newForm._html.match(/<button type="submit"([^>]*)>([\s\S]*?)<\/button>/);
      submitBtn.disabled = !!(submitMatch && /\bdisabled\b/.test(submitMatch[1]));
      submitBtn.textContent = submitMatch ? submitMatch[2] : '';
      const clearBtn = nodes.get('#ctClearHomeDraft');
      newForm.elements = {title: titleIn};
      if (bodyIn) newForm.elements.docMarkdown = bodyIn;
      if (projIn) newForm.elements.projectId = projIn;
      newForm.querySelector = sel => {
        if (sel === '#ctClearHomeDraft') return clearBtn || null;
        if (sel === '#ctNewProject') return projIn || null;
        if (sel === 'button[type="submit"]') return submitBtn;
        if (sel.startsWith('#')) return nodes.get(sel) || null;
        return null;
      };
      nodes.set('#ctNew', newForm);
      nodes.set('#ctNewSubmit', submitBtn);
      const doc = makeNode('ctDoc');
      doc.elements = {
        title: makeNode(), status: makeNode(), docMarkdown: makeNode(), baseBranch: makeNode(),
        headCommitSha: makeNode(), repositoryId: makeNode(), metricsJson: makeNode(),
        acceptanceCriteria: makeNode(), verifyCmd: makeNode(), maxAttempts: makeNode(), maxDurationSec: makeNode(),
      };
      nodes.set('#ctDoc', doc);
      nodes.set('#ctMarkdown', doc.elements.docMarkdown);
      const entry = makeNode('ctEntry');
      entry.elements = {bodyMarkdown: makeNode(), kind: makeNode(), stance: makeNode(), summary: makeNode(), agentName: makeNode(), commitSha: makeNode()};
      const follow = makeNode('ctFollow');
      follow.elements = {text: makeNode()};
      nodes.set('#ctEntry', entry);
      nodes.set('#ctFollow', follow);
    },
  };

  const $ = k => (k === '#collabRoot' ? root : (k === '#projectSwitcher' ? switcher : nodes.get(k)));
  const stateObj = {projectFilter, currentUser: {id: 2, loginName: 'bob', chineseName: '乙'}, data: {projects: projList}};
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#/collab', origin: 'http://localhost:8095', pathname: '/', search: ''},
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: k => lStore.get(k) ?? null, setItem: (k, v) => lStore.set(k, String(v))},
    sessionStorage: {
      getItem: k => sStore.get(k) ?? null,
      setItem: (k, v) => sStore.set(k, String(v)),
      removeItem: k => sStore.delete(k),
    },
    state: stateObj,
    activeViewName: () => currentView,
    setCurrentView: v => { currentView = v; },
    renderProjectSwitcher() {},
    async api(path, opts = {}) {
      const method = (opts.method || 'GET').toUpperCase();
      const body = opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({method, path, body});
      if (apiOverride) return await apiOverride(method, path, body);
      return {};
    },
    async fetch() { return {ok: true, status: 200, json: async () => ({ok: true})}; },
    escapeHTML: s => String(s ?? ''),
    renderMarkdown: s => String(s ?? ''),
    toast: m => toasts.push(m),
    afConfirm: async () => true,
    setInterval: () => 1, clearInterval() {}, setTimeout: () => 1, clearTimeout() {},
    document: {hidden: false, activeElement: null, addEventListener() {}, removeEventListener() {}, querySelectorAll: () => []},
    window: {innerWidth: 1280, addEventListener() {}},
    navigator: {clipboard: {writeText: async () => {}}},
  });
  vm.runInContext(source, ctx);
  const collabUI = vm.runInContext('collabUI', ctx);
  return {ctx, collabUI, root, nodes, apiCalls, toasts, sStore, stateObj};
}

test('P1-A: unassigned draft with explicit target Q is never auto-reassigned to P after Q is archived', async () => {
  const sharedStorage = new Map();
  // Step 1: User stages unassigned draft with P and Q available, then explicitly picks Q and writes private text.
  const env1 = makeEnv({sharedStorage});
  env1.collabUI.projectId = '';
  env1.ctx.collabStageHomeDraft({
    storageKey: '__unassigned__',
    projectId: '',
    targetProjectId: 'proj-q',
    targetProjectName: 'Q',
    title: 'Q 项目成本复核',
    text: '只限 Q 查看。Q-Q4-184。',
  });

  // Step 2: Q is archived so only P remains; user reloads.
  const env2 = makeEnv({
    sharedStorage,
    projects: [{id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'}],
    projectFilter: 'proj-p',
  });
  env2.collabUI.projectId = 'proj-p';
  env2.ctx.collabRender();

  // Direct read for P must NOT migrate Q's draft to P!
  assert.equal(env2.ctx.collabReadHomeDraft('proj-p'), null);
  const storeAfter = env2.ctx.collabReadHomeDraftStore();
  assert.equal(storeAfter.byProject.__unassigned__?.targetProjectId, 'proj-q');
  assert.equal(storeAfter.byProject['proj-p'], undefined);

  // Rendered UI preserves private text, shows unavailable-target notice, keeps submit disabled and NOT labeled P.
  const submit = env2.nodes.get('#ctNewSubmit');
  const body = env2.nodes.get('#ctNewBody');
  const projSel = env2.nodes.get('#ctNewProject');
  assert.equal(body.value, '只限 Q 查看。Q-Q4-184。');
  assert.equal(projSel.value, '');
  assert.equal(submit.disabled, true);
  assert.ok(!submit.textContent.includes('P'));
  assert.ok(env2.root._html.includes('原项目'));

  // Attempting to submit without explicitly choosing a new target project makes 0 POST requests.
  const form = env2.nodes.get('#ctNew');
  await form.onsubmit({preventDefault() {}, currentTarget: form});
  assert.equal(env2.apiCalls.filter(c => c.method === 'POST').length, 0);

  // Control: truly unassigned draft (never chose targetProjectId) still auto-migrates cleanly to sole project P.
  const envControl = makeEnv({
    projects: [{id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'}],
    projectFilter: 'proj-p',
  });
  envControl.ctx.collabStageHomeDraft({storageKey: '__unassigned__', projectId: '', targetProjectId: '', title: '单项目任务', text: '正文'});
  const migrated = envControl.ctx.collabReadHomeDraft('proj-p');
  assert.equal(migrated?.projectId, 'proj-p');
  assert.equal(migrated?.targetProjectId, 'proj-p');
});

test('P1-B: in-flight create preserves newer edits across delayed 201 and lost-ack retries with same clientRequestId across reload', async () => {
  const sharedStorage = new Map();
  let resolvePost;
  const postPromise = new Promise(r => { resolvePost = r; });

  const env = makeEnv({
    sharedStorage,
    apiOverride: async (method, path, body) => {
      if (method === 'POST' && path === '/api/collab/topics') {
        await postPromise;
        return {id: 'ct_first', projectId: body.projectId, title: body.title, docMarkdown: body.docMarkdown, status: 'draft'};
      }
      if (path.startsWith('/api/collab/topics?')) return [{id: 'ct_first', title: '本周订单核对', status: 'draft', sourceCount: 0, auditCount: 0}];
      if (path === '/api/collab/topics/ct_first') return {topic: {id: 'ct_first', projectId: 'proj-p', title: '本周订单核对', docMarkdown: 'P 初稿', status: 'draft'}, entries: [], sources: []};
      return {};
    },
  });
  env.collabUI.projectId = 'proj-p';
  env.ctx.collabStageHomeDraft({projectId: 'proj-p', title: '本周订单核对', text: 'P 初稿'});
  env.ctx.collabRender();

  const form = env.nodes.get('#ctNew');
  const submitP = form.onsubmit({preventDefault() {}, currentTarget: form});

  // While POST is in flight, user edits title and body.
  form.elements.title.value = '新增一项非公开修订';
  form.elements.title.oninput();
  form.elements.docMarkdown.value = '更新过的私有正文。';
  form.elements.docMarkdown.oninput();

  // Delayed 201 arrives.
  resolvePost();
  await submitP;

  // Newer in-flight edits must survive both in sessionStorage and in rendered form!
  const storedAfter = env.ctx.collabReadHomeDraft('proj-p');
  assert.equal(storedAfter?.title, '新增一项非公开修订');
  assert.equal(storedAfter?.text, '更新过的私有正文。');
  assert.equal(env.nodes.get('#ctNew').elements.title.value, '新增一项非公开修订');
  assert.equal(env.nodes.get('#ctNewBody').value, '更新过的私有正文。');

  // Part 2: Lost-ack retry across reload reuses exact same clientRequestId.
  const retryStorage = new Map();
  const seenReqIds = [];
  const envFail = makeEnv({
    sharedStorage: retryStorage,
    apiOverride: async (method, path, body) => {
      if (method === 'POST' && path === '/api/collab/topics') {
        seenReqIds.push(body.clientRequestId);
        throw new TypeError('Failed to fetch');
      }
      return {};
    },
  });
  envFail.collabUI.projectId = 'proj-p';
  envFail.ctx.collabStageHomeDraft({projectId: 'proj-p', title: '订单核对', text: '正文'});
  envFail.ctx.collabRender();
  const formFail = envFail.nodes.get('#ctNew');
  await formFail.onsubmit({preventDefault() {}, currentTarget: formFail});

  // Reload into fresh environment sharing sessionStorage and retry.
  const envRetry = makeEnv({
    sharedStorage: retryStorage,
    apiOverride: async (method, path, body) => {
      if (method === 'POST' && path === '/api/collab/topics') {
        seenReqIds.push(body.clientRequestId);
        return {id: 'ct_reused', projectId: body.projectId, title: body.title, docMarkdown: body.docMarkdown, status: 'draft'};
      }
      if (path.startsWith('/api/collab/topics?')) return [{id: 'ct_reused', title: '订单核对', status: 'draft', sourceCount: 0, auditCount: 0}];
      if (path === '/api/collab/topics/ct_reused') return {topic: {id: 'ct_reused', projectId: 'proj-p', title: '订单核对', docMarkdown: '正文', status: 'draft'}, entries: [], sources: []};
      return {};
    },
  });
  envRetry.collabUI.projectId = 'proj-p';
  envRetry.ctx.collabRender();
  const formRetry = envRetry.nodes.get('#ctNew');
  await formRetry.onsubmit({preventDefault() {}, currentTarget: formRetry});

  assert.equal(seenReqIds.length, 2);
  assert.ok(seenReqIds[0] && seenReqIds[0].startsWith('creq_'));
  assert.equal(seenReqIds[0], seenReqIds[1], 'retry after reload must send identical clientRequestId');
});

test('P1-C: waiting_rule_fix renders 等待规则精简 with saved reply message and blocks duplicate start', () => {
  const env = makeEnv({});
  const detail = {
    topic: {id: 'ct_cap', projectId: 'proj-p', title: '每日订单导出', status: 'active', activeRound: 1, executorDeviceId: 'dev_c', executorDeviceName: '设备 C'},
    entries: [],
    sheet: {},
    questions: [{questionId: 'q_1', status: 'replied', prompt: '空表要保留表头吗？', reply: '需要保留表头。AFTER-REPLY'}],
    commands: [{id: 'cmd_1', kind: 'reply', status: 'waiting_rule_fix', rejectReason: '答复已保存，等待规则精简：有 1 条强制规则超过单条长度上限会被截断'}],
    latestRun: {id: 'cdr_1', round: 1, status: 'waiting_rule_fix', verdict: 'waiting_rule_fix', lastError: '答复已保存，等待规则精简：有 1 条强制规则超过单条长度上限会被截断'},
  };
  const progress = env.ctx.collabProgress(detail);
  assert.equal(progress.status, '等待规则精简');
  assert.ok(progress.headline.includes('答复已保存，等待规则精简'));
  assert.equal(progress.waitingRuleFix, true);
  assert.equal(env.ctx.collabStartBlocked(progress), true);
  const qHost = {innerHTML: '', renderKey: '', querySelector: () => null, querySelectorAll: () => []};
  env.nodes.set('#ctQuestions', qHost);
  env.ctx.collabRenderQuestions(detail, progress);
  assert.ok(qHost.innerHTML.includes('答复已保存 · 等待规则精简'));
  assert.ok(!qHost.innerHTML.includes('可以关页'));
});
