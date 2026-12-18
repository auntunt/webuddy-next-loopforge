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

function makeEnv({projects, projectFilter = 'proj-p', apiOverride, view = 'collab'} = {}) {
  const nodes = new Map();
  const sStore = new Map();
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
    querySelectorAll: sel => {
      if (sel === '[data-topic]') {
        return [...nodes.values()].filter(n => n._isTopicBtn);
      }
      return [];
    },
    set innerHTML(html) {
      this._html = String(html ?? '');
      nodes.clear();
      nodes.set('#projectSwitcher', switcher);
      nodes.set('.ct-pill-status', makeNode('pill'));
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode(id));
      for (const [, tid] of html.matchAll(/data-topic="([^"]+)"/g)) {
        const b = makeNode('topic-' + tid);
        b._isTopicBtn = true;
        b.dataset = {topic: tid};
        nodes.set('[data-topic="' + tid + '"]', b);
      }
      const newForm = makeNode('ctNew');
      newForm._html = (html.match(/<form id="ctNew"[\s\S]*?<\/form>/) || [''])[0];
      const titleIn = makeNode('ctNewTitle');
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
      submitBtn.disabled = /<button type="submit" disabled>/.test(newForm._html);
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
  const stateObj = {projectFilter, currentUser: {id: 1, loginName: 'alice', chineseName: '甲'}, data: {projects: projList}};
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
  const exports = vm.runInContext('({collabUI, collabStageHomeDraft, collabReadHomeDraft, collabClearHomeDraft, collabResolveCreateProject, collabRender, collabSelect, loadCollabView})', ctx);
  return {ctx, exports, nodes, apiCalls, toasts, stateObj, switcher, setView: v => { currentView = v; }};
}

test('P0-A: blank #ctNewProject never falls back to detail Q or global filter P; unassigned draft consumed once', async () => {
  const {exports, nodes, apiCalls, toasts, switcher} = makeEnv({
    apiOverride: async (m, p, b) => {
      if (m === 'GET' && p.startsWith('/api/collab/topics?')) return [];
      if (m === 'POST' && p === '/api/collab/topics') {
        return {id: 'ct_q_1', title: b.title, projectId: b.projectId, docMarkdown: b.docMarkdown || '', status: 'draft'};
      }
      if (m === 'GET' && p.startsWith('/api/collab/topics/ct_q_1')) {
        return {topic: {id: 'ct_q_1', title: 'Q 议题', projectId: 'proj-q', docMarkdown: '待分配正文', status: 'draft'}, entries: [], sources: []};
      }
      return {};
    },
  });

  // Unassigned multi-project draft opens directly in "全部项目" with visible body and blank #ctNewProject.
  exports.collabStageHomeDraft({text: '待分配正文', projectId: ''});
  await exports.loadCollabView();
  assert.equal(exports.collabUI.projectId, '');
  assert.equal(nodes.get('#ctNew').elements.docMarkdown.value, '待分配正文');
  assert.equal(nodes.get('#ctNewProject').value, '', '#ctNewProject must NOT auto-preselect state.projectFilter');

  // Submitting with blank #ctNewProject must NOT POST to P.
  await nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: nodes.get('#ctNew')});
  assert.equal(apiCalls.filter(c => c.method === 'POST').length, 0);
  assert.ok(toasts.some(t => t.includes('请先选择')));

  // Explicitly choose Q, submit -> creates in Q, clears __unassigned__, syncs header switcher to Q while keeping #ctNewProject.
  nodes.get('#ctNewProject').value = 'proj-q';
  nodes.get('#ctNewProject').onchange();
  await nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: nodes.get('#ctNew')});
  const posts = apiCalls.filter(c => c.method === 'POST' && c.path === '/api/collab/topics');
  assert.equal(posts.length, 1);
  assert.equal(posts[0].body.projectId, 'proj-q');
  assert.equal(exports.collabReadHomeDraft(''), null, 'unassigned draft must NOT resurrect');
  assert.equal(switcher.value, 'proj-q', 'P1-D q-label: header switcher must match opened Q topic');
  assert.equal(exports.collabUI.projectId, '', 'left filter stays on 全部项目 so #ctNewProject remains usable');
  assert.match(nodes.get('#ctPromoteRule').id, /ctPromoteRule/);

  // q-blank: with Q detail open and #ctNewProject blank, submitting must STILL block (0 extra POST).
  assert.equal(nodes.get('#ctNewProject').value, '');
  nodes.get('#ctNew').elements.title.value = '暂不选项目';
  await nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: nodes.get('#ctNew')});
  assert.equal(apiCalls.filter(c => c.method === 'POST').length, 1);
});

test('P1-C: double-click creates once; slow POST never clears newer draft or hijacks Q; all-two preserves P draft', async () => {
  let resolveSlowPost;
  const {exports, nodes, apiCalls} = makeEnv({
    apiOverride: async (m, p, b) => {
      if (m === 'GET' && p.startsWith('/api/collab/topics?')) return [];
      if (m === 'POST' && p === '/api/collab/topics') {
        if (b.title === '第一条 P') {
          await new Promise(r => { resolveSlowPost = r; });
        }
        return {id: 'ct_' + apiCalls.length, title: b.title, projectId: b.projectId, docMarkdown: b.docMarkdown || '', status: 'draft'};
      }
      if (m === 'GET' && p.startsWith('/api/collab/topics/ct_')) {
        return {topic: {id: 'ct_1', title: '第一条 P', projectId: 'proj-p', docMarkdown: '旧正文', status: 'draft'}, entries: [], sources: []};
      }
      return {};
    },
  });

  // 1) Double-click + next-intent
  exports.collabStageHomeDraft({text: '第一条 P', projectId: 'proj-p'});
  await exports.loadCollabView();
  const form = nodes.get('#ctNew');
  const p1 = form.onsubmit({preventDefault() {}, currentTarget: form});
  const p2 = form.onsubmit({preventDefault() {}, currentTarget: form});
  await p2;
  assert.equal(apiCalls.filter(c => c.method === 'POST').length, 1, 'double-click must issue only 1 POST');

  // While slow POST is in flight, stage a newer draft in P
  exports.collabStageHomeDraft({text: '第二条新草稿', projectId: 'proj-p'});
  await exports.loadCollabView();
  assert.equal(nodes.get('#ctNew').elements.docMarkdown.value, '第二条新草稿');

  // Release slow POST -> must NOT wipe newer draft
  resolveSlowPost();
  await p1;
  assert.equal(exports.collabReadHomeDraft('proj-p')?.text, '第二条新草稿', 'slow POST must NOT clear newer draft');

  // 2) all-two: creating title-only topic for P from 全部项目 must NOT wipe P private draft
  await nodes.get('#ctProject').onchange({target: {value: ''}});
  nodes.get('#ctNewProject').value = 'proj-p';
  nodes.get('#ctNew').elements.title.value = '全部项目下新标题';
  await nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: nodes.get('#ctNew')});
  assert.equal(exports.collabReadHomeDraft('proj-p')?.text, '第二条新草稿', 'title-only topic from 全部项目 must NOT wipe P draft');
});

test('P1-C: clear-choice clears __unassigned__ without leaking to Q; stale-nav hides old topics; single-project unassigned goes to P', async () => {
  // 1) clear-choice
  const env1 = makeEnv({
    apiOverride: async (m, p) => (m === 'GET' && p.startsWith('/api/collab/topics?') ? [] : {}),
  });
  env1.exports.collabStageHomeDraft({text: '未分配初稿', projectId: ''});
  await env1.exports.loadCollabView();
  env1.nodes.get('#ctNewProject').value = 'proj-q';
  env1.nodes.get('#ctNewProject').onchange();
  env1.nodes.get('#ctNew').elements.docMarkdown.value = '在未分配下改写给 Q 的草稿';
  env1.nodes.get('#ctNew').elements.docMarkdown.oninput();
  env1.nodes.get('#ctClearHomeDraft').onclick();
  assert.equal(env1.exports.collabReadHomeDraft(''), null);
  assert.equal(env1.exports.collabReadHomeDraft('proj-q'), null, 'clear-choice must NOT leave ghost draft in Q');

  // 2) stale-nav: switching to Q immediately removes P topic buttons and releases lock on settle
  let resolveQ;
  const qPromise = new Promise(r => { resolveQ = r; });
  const env2 = makeEnv({
    apiOverride: async (m, p) => {
      if (m === 'GET' && p.includes('projectId=proj-q')) return await qPromise;
      if (m === 'GET' && p.startsWith('/api/collab/topics?')) return [{id: 'ct_p1', title: 'P 旧议题', projectId: 'proj-p', status: 'draft', sourceCount: 0, auditCount: 0}];
      if (m === 'GET' && p.startsWith('/api/collab/topics/ct_p1')) return {topic: {id: 'ct_p1', title: 'P 旧议题', projectId: 'proj-p', status: 'draft', docMarkdown: ''}, entries: [], sources: []};
      return {};
    },
  });
  await env2.exports.loadCollabView();
  assert.ok(env2.nodes.get('[data-topic="ct_p1"]'));
  const sw = env2.nodes.get('#ctProject').onchange({target: {value: 'proj-q'}});
  assert.equal(env2.nodes.get('[data-topic="ct_p1"]'), undefined, 'P topic button must be hidden during Q switch');
  resolveQ([]);
  await sw;
  assert.equal(env2.exports.collabUI.projectSwitching, false);
  assert.equal(env2.nodes.get('#ctNewSubmit').disabled, false);

  // 3) Control: single-project member staging unassigned draft sees it directly in P
  const env3 = makeEnv({
    projects: [{id: 'proj-p', name: 'P', ownerId: 1}],
    apiOverride: async (m, p) => (m === 'GET' && p.startsWith('/api/collab/topics?') ? [] : {}),
  });
  env3.exports.collabStageHomeDraft({text: '单项目未选正文', projectId: ''});
  await env3.exports.loadCollabView();
  assert.equal(env3.exports.collabUI.projectId, 'proj-p');
  assert.equal(env3.nodes.get('#ctNew').elements.docMarkdown.value, '单项目未选正文');
});
