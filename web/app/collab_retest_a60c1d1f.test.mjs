import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeMultiProjectEnv({
  user = {id: 1, loginName: 'alice', chineseName: '甲'},
  projects = [{id: 'proj-p', name: 'P', ownerId: 1}, {id: 'proj-q', name: 'Q', ownerId: 1}],
  apiOverride = null,
} = {}) {
  const nodes = new Map();
  const sStore = new Map();
  const lStore = new Map();
  const apiCalls = [];
  const toasts = [];

  const makeNode = (id = '') => ({
    id,
    dataset: {},
    elements: {},
    hidden: false,
    disabled: false,
    value: '',
    textContent: '',
    title: '',
    _html: '',
    attributes: {},
    classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = String(v ?? ''); },
    querySelector(sel) { return sel.startsWith('#') ? (nodes.get(sel) || null) : null; },
    querySelectorAll: () => [],
    contains: () => false,
    setAttribute(k, v) { this.attributes[k] = String(v); },
    getAttribute(k) { return this.attributes[k] ?? null; },
    checkValidity: () => true,
    reportValidity: () => true,
    focus() {},
    scrollIntoView() {},
  });

  const root = {
    _html: '',
    querySelectorAll: () => [],
    set innerHTML(html) {
      this._html = String(html ?? '');
      nodes.clear();
      nodes.set('.ct-pill-status', makeNode('pill'));
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode(id));
      const newForm = makeNode('ctNew');
      newForm._html = (html.match(/<form id="ctNew"[\s\S]*?<\/form>/) || [''])[0];
      const titleIn = makeNode('ctNewTitle');
      const bodyIn = nodes.get('#ctNewBody') || makeNode('ctNewBody');
      const bodyMatch = html.match(/id="ctNewBody"[^>]*>([\s\S]*?)<\/textarea>/);
      if (bodyMatch) bodyIn.value = bodyMatch[1];
      const projIn = nodes.get('#ctNewProject') || makeNode('ctNewProject');
      const submitBtn = makeNode('ctNewSubmit');
      submitBtn.disabled = /<button type="submit" disabled>/.test(newForm._html);
      newForm.elements = {title: titleIn, docMarkdown: bodyIn, projectId: projIn};
      newForm.querySelector = sel => {
        if (sel === '#ctClearHomeDraft' && newForm._html.includes('id="ctClearHomeDraft"')) return nodes.get('#ctClearHomeDraft') || makeNode('ctClearHomeDraft');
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
      const projSel = nodes.get('#ctProject') || makeNode('ctProject');
      nodes.set('#ctProject', projSel);
    },
  };

  const $ = k => (k === '#collabRoot' ? root : nodes.get(k));
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#/collab', origin: 'http://localhost:8095', pathname: '/'},
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: k => lStore.get(k) ?? null, setItem: (k, v) => lStore.set(k, String(v))},
    sessionStorage: {
      getItem: k => sStore.get(k) ?? null,
      setItem: (k, v) => sStore.set(k, String(v)),
      removeItem: k => sStore.delete(k),
    },
    state: {
      projectFilter: 'proj-p',
      currentUser: user,
      data: {projects},
    },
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
  const exports = vm.runInContext('({collabUI, collabStageHomeDraft, collabReadHomeDraft, collabClearHomeDraft, collabClearPendingHomeHandoff, collabRender, loadCollabView, collabStatusPillText})', ctx);
  return {ctx, exports, nodes, apiCalls, toasts, sStore};
}

test('P0: Q->P stages per-project without inheriting Q DOM, P->Q preserves P draft on Q submit', async () => {
  let failPost = false;
  const {exports, nodes, apiCalls, toasts} = makeMultiProjectEnv({
    apiOverride: async (m, p, b) => {
      if (m === 'GET' && p.startsWith('/api/collab/topics?')) return [];
      if (m === 'POST' && p === '/api/collab/topics') {
        if (failPost) throw new Error('network error');
        return {id: 'ct_q_1', title: b.title, projectId: b.projectId, docMarkdown: b.docMarkdown || '', status: 'draft'};
      }
      if (m === 'GET' && p.startsWith('/api/collab/topics/ct_q_1')) {
        return {topic: {id: 'ct_q_1', title: 'Q 需求', projectId: 'proj-q', docMarkdown: 'Q 正文', status: 'draft'}, entries: [], sources: []};
      }
      return {};
    },
  });

  // 1) Stage Q from Home
  exports.collabStageHomeDraft({text: 'Q 项目请汇总周会要点。', projectId: 'proj-q'});
  await exports.loadCollabView();
  assert.equal(exports.collabUI.projectId, 'proj-q');
  assert.equal(nodes.get('#ctNew').elements.title.value, 'Q 项目请汇总周会要点。');
  assert.equal(nodes.get('#ctNew').elements.docMarkdown.value, 'Q 项目请汇总周会要点。');
  assert.match(nodes.get('#ctNew')._html, /在 Q 创建并共享/);
  assert.match(nodes.get('#ctNew')._html, /项目成员可见，创建后可再安排处理/);

  // 2) Go Home and stage P (different project, same browser session)
  exports.collabStageHomeDraft({text: 'P 项目月度订单，已核验范围。', projectId: 'proj-p'});
  await exports.loadCollabView();
  assert.equal(exports.collabUI.projectId, 'proj-p');
  assert.equal(nodes.get('#ctNew').elements.title.value, 'P 项目月度订单，已核验范围。');
  assert.equal(nodes.get('#ctNew').elements.docMarkdown.value, 'P 项目月度订单，已核验范围。');
  assert.match(nodes.get('#ctNew')._html, /已保留其他项目的私有草稿（Q）/);

  // 3) Same-project 2nd input replaces 1st input cleanly without carrying stale DOM
  exports.collabStageHomeDraft({text: 'P 项目采购单，不含供应商联系人。', projectId: 'proj-p'});
  await exports.loadCollabView();
  assert.equal(nodes.get('#ctNew').elements.title.value, 'P 项目采购单，不含供应商联系人。');
  assert.equal(nodes.get('#ctNew').elements.docMarkdown.value, 'P 项目采购单，不含供应商联系人。');

  // 4) Switch to Q manually -> Q has its own draft, and P draft stays preserved; fail POST keeps Q draft
  await nodes.get('#ctProject').onchange({target: {value: 'proj-q'}});
  assert.equal(exports.collabUI.projectId, 'proj-q');
  assert.equal(nodes.get('#ctNew').elements.docMarkdown.value, 'Q 项目请汇总周会要点。');
  failPost = true;
  await nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: nodes.get('#ctNew')});
  assert.ok(toasts.some(t => t.includes('network error')));
  assert.equal(exports.collabReadHomeDraft('proj-q')?.text, 'Q 项目请汇总周会要点。', 'failed POST must keep Q draft');

  // 5) Retry POST on Q succeeds -> clears ONLY Q draft, keeps P draft
  failPost = false;
  await nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: nodes.get('#ctNew')});
  const createdQ = apiCalls.filter(c => c.method === 'POST' && c.path === '/api/collab/topics').at(-1);
  assert.equal(createdQ.body.projectId, 'proj-q');
  assert.equal(createdQ.body.docMarkdown, 'Q 项目请汇总周会要点。');
  assert.equal(exports.collabReadHomeDraft('proj-q'), null, 'submitted Q draft cleared');
  assert.equal(exports.collabReadHomeDraft('proj-p')?.text, 'P 项目采购单，不含供应商联系人。', 'P draft must remain untouched');
  assert.equal(exports.collabStatusPillText({status: 'draft'}, {}), '待开始');
});

test('P0/slow: switching P->Q disables create until Q loads and ignores delayed P response', async () => {
  let resolveQ;
  const qPromise = new Promise(r => { resolveQ = r; });
  const {exports, nodes} = makeMultiProjectEnv({
    apiOverride: async (m, p) => {
      if (m === 'GET' && p.includes('projectId=proj-q')) return await qPromise;
      if (m === 'GET' && p.startsWith('/api/collab/topics?')) return [];
      return {};
    },
  });

  exports.collabStageHomeDraft({text: 'P 私有正文', projectId: 'proj-p'});
  await exports.loadCollabView();
  assert.equal(nodes.get('#ctNewSubmit').disabled, false);

  // Start switching P -> Q (Q fetch held)
  const swPromise = nodes.get('#ctProject').onchange({target: {value: 'proj-q'}});
  assert.equal(exports.collabUI.projectId, 'proj-q');
  assert.equal(exports.collabUI.projectSwitching, true);
  assert.equal(nodes.get('#ctNewSubmit').disabled, true, 'submit must be disabled during project switch');
  assert.equal(nodes.get('#ctNew').elements.title.value, '', 'Q without draft must not inherit P title');
  assert.equal(nodes.get('#ctNewBody'), undefined, 'Q without draft must not inherit P body');

  resolveQ([]);
  await swPromise;
  assert.equal(exports.collabUI.projectSwitching, false);
  assert.equal(nodes.get('#ctNewSubmit').disabled, false);
  assert.equal(exports.collabUI.projectId, 'proj-q');
});

test('P2-A: manually clearing body persists empty body across re-render while keeping custom title', async () => {
  const {exports, nodes} = makeMultiProjectEnv({
    apiOverride: async (m, p) => {
      if (m === 'GET' && p.startsWith('/api/collab/topics?')) return [];
      return {};
    },
  });
  exports.collabStageHomeDraft({text: '最初需求正文', projectId: 'proj-p'});
  await exports.loadCollabView();
  const form = nodes.get('#ctNew');
  form.elements.title.value = '手动改过的标题';
  form.elements.title.oninput();
  form.elements.docMarkdown.value = '';
  form.elements.docMarkdown.oninput();

  const saved = exports.collabReadHomeDraft('proj-p');
  assert.equal(saved.text, '');
  assert.equal(saved.bodyCleared, true);
  assert.equal(saved.title, '手动改过的标题');

  // Re-render (simulating reload restore from sessionStorage)
  exports.collabRender();
  assert.equal(nodes.get('#ctNew').elements.title.value, '手动改过的标题');
  assert.equal(nodes.get('#ctNew').elements.docMarkdown.value, '', 'cleared body must NOT resurrect on reload');

  // Explicit clear button removes draft completely
  nodes.get('#ctClearHomeDraft').onclick();
  assert.equal(exports.collabReadHomeDraft('proj-p'), null);
});
