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
    innerText: '',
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
  const postedMessages = [];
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
      const noticeMatch = newForm._html.match(/<div[^>]*data-create-error-notice[^>]*>([\s\S]*?)<\/div>/);
      const noticeNode = makeNode('createErrorNotice');
      if (noticeMatch) {
        noticeNode.textContent = noticeMatch[1].replace(/<[^>]+>/g, '').trim();
        noticeNode._html = noticeMatch[1];
        noticeNode.hidden = /data-create-error-notice[^>]*\bhidden\b/.test(newForm._html);
      }
      const clearBtn = nodes.get('#ctClearHomeDraft');
      newForm.elements = {title: titleIn};
      if (bodyIn) newForm.elements.docMarkdown = bodyIn;
      if (projIn) newForm.elements.projectId = projIn;
      newForm.querySelector = sel => {
        if (sel === '#ctClearHomeDraft') return clearBtn || null;
        if (sel === '#ctNewProject') return projIn || null;
        if (sel === 'button[type="submit"]') return submitBtn;
        if (sel === '[data-create-error-notice]') return noticeMatch ? noticeNode : null;
        if (sel.startsWith('#')) return nodes.get(sel) || null;
        return null;
      };
      nodes.set('#ctNew', newForm);
      nodes.set('#ctNewSubmit', submitBtn);
      nodes.set('[data-create-error-notice]', noticeMatch ? noticeNode : null);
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
    document: {hidden: false, activeElement: null, addEventListener() {}, removeEventListener() {}, querySelectorAll: () => [], getElementById: () => null},
    window: {innerWidth: 1280, addEventListener() {}, postMessage: m => postedMessages.push(m)},
    navigator: {clipboard: {writeText: async () => {}}},
  });
  vm.runInContext(source, ctx);
  const collabUI = vm.runInContext('collabUI', ctx);
  return {ctx, collabUI, root, nodes, apiCalls, toasts, postedMessages, sStore, stateObj};
}

test('P0-C: switching list filter to all-projects must NOT retarget archived Q draft to sole remaining project P', () => {
  const sharedStorage = new Map();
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

  // Q is archived -> only P remains; user switches list filter to "" ("全部项目").
  const env2 = makeEnv({
    sharedStorage,
    projects: [{id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'}],
    projectFilter: '',
  });
  env2.collabUI.projectId = '';
  env2.ctx.collabRender();

  const submit = env2.nodes.get('#ctNewSubmit');
  const body = env2.nodes.get('#ctNewBody');
  const projSel = env2.nodes.get('#ctNewProject');
  assert.equal(body.value, '只限 Q 查看。Q-Q4-184。');
  assert.ok(projSel, 'must render explicit target project selector for unavailable target');
  assert.equal(projSel.value, '');
  assert.equal(submit.disabled, true, 'must keep submit disabled under all-projects until explicitly retargeted');
  assert.ok(!submit.textContent.includes('P'), 'button must NOT auto-target P: got ' + submit.textContent);
});

test('P0-C: direct-reload after manual retarget from archived Q to P preserves draft across reload', () => {
  const sharedStorage = new Map();
  const env1 = makeEnv({sharedStorage});
  env1.ctx.collabStageHomeDraft({
    projectId: 'proj-q',
    targetProjectId: 'proj-q',
    targetProjectName: 'Q',
    title: 'Q 项目成本复核',
    text: '只限 Q 查看。Q-Q4-184。',
  });

  // Q is archived -> only P remains; user reloads, manually picks P in #ctNewProject, then reloads again.
  const env2 = makeEnv({
    sharedStorage,
    projects: [{id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'}],
    projectFilter: 'proj-p',
  });
  env2.collabUI.projectId = 'proj-p';
  env2.ctx.collabRender();
  const projSel = env2.nodes.get('#ctNewProject');
  assert.ok(projSel, 'orphaned Q draft must show explicit target picker');
  projSel.value = 'proj-p';
  projSel.onchange();

  // Reload page again on P -> retargeted draft MUST still be visible!
  const env3 = makeEnv({
    sharedStorage,
    projects: [{id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'}],
    projectFilter: 'proj-p',
  });
  env3.collabUI.projectId = 'proj-p';
  env3.ctx.collabRender();
  assert.equal(env3.nodes.get('#ctNewBody')?.value, '只限 Q 查看。Q-Q4-184。');
  assert.equal(env3.nodes.get('#ctNewSubmit')?.disabled, false);
});

test('P0-C: other-draft keeps existing P draft on P view and recovers archived Q draft under all-projects', () => {
  const sharedStorage = new Map();
  const env1 = makeEnv({sharedStorage});
  env1.ctx.collabStageHomeDraft({projectId: 'proj-p', text: 'P 项目周报'});
  env1.ctx.collabStageHomeDraft({projectId: 'proj-q', text: 'Q 项目私有成本复核'});

  // Q is archived -> only P remains.
  const env2 = makeEnv({
    sharedStorage,
    projects: [{id: 'proj-p', name: 'P', ownerId: 1, defaultRepositoryId: 'repo-p'}],
    projectFilter: 'proj-p',
  });
  env2.collabUI.projectId = 'proj-p';
  env2.ctx.collabRender();
  assert.equal(env2.nodes.get('#ctNewBody')?.value, 'P 项目周报');

  // Switch filter to "" ("全部项目") -> archived Q draft must be recoverable and disabled!
  env2.collabUI.projectId = '';
  env2.ctx.collabRender();
  assert.equal(env2.nodes.get('#ctNewBody')?.value, 'Q 项目私有成本复核');
  assert.equal(env2.nodes.get('#ctNewSubmit')?.disabled, true);
});

test('P1-A: returning from workbench without edits reuses clientRequestId on lost-ack and preserves collab edits', () => {
  const sharedStorage = new Map();
  const env = makeEnv({sharedStorage});
  // First workbench send.
  const d1 = env.ctx.collabStageHomeDraft({
    projectId: 'proj-p',
    text: 'P 项目周报，仅包含已确认订单。',
    fromWorkbench: true,
    workbenchTransferId: 'wb_1',
  });
  const reqId1 = d1.clientRequestId;

  // User returns to workbench and sends same text again without editing -> MUST reuse exact clientRequestId!
  const d2 = env.ctx.collabStageHomeDraft({
    projectId: 'proj-p',
    text: 'P 项目周报，仅包含已确认订单。',
    fromWorkbench: true,
    workbenchTransferId: 'wb_1',
  });
  assert.equal(d2.clientRequestId, reqId1, 're-sending same workbench draft must reuse clientRequestId');
  assert.equal(d2.draftId, d1.draftId);

  // User edits draft on collab page.
  env.ctx.collabStageHomeDraft({
    ...d2,
    storageKey: 'proj-p',
    preserveDraftId: true,
    title: '新增一项非公开修订',
    text: '更新过的私有正文。',
  });

  // User returns to workbench without changing workbench input and clicks send again -> MUST preserve collab edits!
  const d3 = env.ctx.collabStageHomeDraft({
    projectId: 'proj-p',
    text: 'P 项目周报，仅包含已确认订单。',
    fromWorkbench: true,
    workbenchTransferId: 'wb_1',
  });
  assert.equal(d3.text, '更新过的私有正文。', 'stale workbench text must NOT overwrite newer collab edits');
  assert.equal(d3.title, '新增一项非公开修订');

  // User types a DIFFERENT demand on workbench in same project P -> old edited draft MUST still be backed up!
  const d4 = env.ctx.collabStageHomeDraft({
    projectId: 'proj-p',
    text: '另一份采购单，按部门汇总。',
    fromWorkbench: true,
    workbenchTransferId: 'wb_2',
  });
  assert.equal(d4.text, '另一份采购单，按部门汇总。');
  const rawStore = JSON.stringify(env.ctx.collabReadHomeDraftStore().byProject);
  assert.ok(rawStore.includes('更新过的私有正文。'), 'displaced edited draft must be backed up in store');
});

test('P1-A: title-only create persists title and clientRequestId across page reload', async () => {
  const sharedStorage = new Map();
  let reqId1 = '';
  const env1 = makeEnv({
    sharedStorage,
    apiOverride: async (method, path, body) => {
      if (method === 'POST' && path === '/api/collab/topics') {
        reqId1 = body.clientRequestId;
        throw new Error('Failed to fetch');
      }
      return [];
    },
  });
  env1.collabUI.projectId = 'proj-p';
  env1.ctx.collabRender();
  const form1 = env1.nodes.get('#ctNew');
  form1.elements.title.value = '本周订单核对';
  form1.elements.title.oninput();
  await form1.onsubmit({preventDefault() {}, currentTarget: form1});
  assert.ok(reqId1, 'first attempt should send a clientRequestId');

  // Reload page -> title AND clientRequestId MUST survive!
  let reqId2 = '';
  const env2 = makeEnv({
    sharedStorage,
    apiOverride: async (method, path, body) => {
      if (method === 'POST' && path === '/api/collab/topics') {
        reqId2 = body.clientRequestId;
        return {id: 'ct_reused', projectId: 'proj-p', title: body.title};
      }
      return [];
    },
  });
  env2.collabUI.projectId = 'proj-p';
  env2.ctx.collabRender();
  const form2 = env2.nodes.get('#ctNew');
  assert.equal(form2.elements.title.value, '本周订单核对', 'title must persist across reload after lost-ack');
  await form2.onsubmit({preventDefault() {}, currentTarget: form2});
  assert.equal(reqId2, reqId1, 'retrying after reload must reuse exact clientRequestId');
});

test('P1-B: POST 201 followed by list GET failure reports created success and isolates notices per project', async () => {
  const sharedStorage = new Map();
  const env = makeEnv({
    sharedStorage,
    apiOverride: async (method, path, body) => {
      if (method === 'POST' && path === '/api/collab/topics') {
        return {id: 'ct_created_1', projectId: body.projectId, title: body.title, status: 'draft'};
      }
      if (method === 'GET' && path.startsWith('/api/collab/topics?projectId=')) {
        throw new Error('Failed to fetch');
      }
      return {};
    },
  });
  env.ctx.collabStageHomeDraft({projectId: 'proj-p', text: 'P 项目周报', title: '本周订单核对'});
  env.collabUI.projectId = 'proj-p';
  env.ctx.collabRender();

  const form = env.nodes.get('#ctNew');
  await form.onsubmit({preventDefault() {}, currentTarget: form});

  // Notice on P must report creation SUCCESS, never "未能确认是否已创建成功"!
  const noticeP = env.nodes.get('[data-create-error-notice]')?.textContent || '';
  assert.ok(/已创建|创建成功/.test(noticeP), 'must inform user topic was created: got ' + JSON.stringify(noticeP));
  assert.ok(!/未能确认/.test(noticeP), 'must NOT claim unconfirmed when POST succeeded: got ' + JSON.stringify(noticeP));

  // Switch to unrelated project Q -> Q must NOT display P's notice!
  env.collabUI.projectId = 'proj-q';
  env.ctx.collabRender();
  const noticeQ = env.nodes.get('[data-create-error-notice]')?.textContent || '';
  assert.equal(noticeQ, '', 'project Q must NOT inherit project P create notice');
});
