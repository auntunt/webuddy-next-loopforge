import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({
  user = {id: 2, loginName: 'bob', chineseName: '乙'},
  detail = null,
  apiOverride = null,
} = {}) {
  const nodes = new Map();
  const sStore = new Map();
  const lStore = new Map();
  const apiCalls = [];
  const toasts = [];

  const makeNode = (id = '') => {
    const node = {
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
      querySelector(sel) {
        if (sel.startsWith('#') && nodes.has(sel)) return nodes.get(sel);
        return null;
      },
      querySelectorAll: () => [],
      contains: () => false,
      setAttribute(k, v) { this.attributes[k] = String(v); },
      getAttribute(k) { return this.attributes[k] ?? null; },
      checkValidity: () => true,
      reportValidity: () => true,
      focus() {},
      scrollIntoView() {},
      select() {},
      reset() {},
    };
    return node;
  };

  const root = {
    _html: '',
    querySelectorAll: () => [],
    set innerHTML(html) {
      this._html = String(html ?? '');
      nodes.clear();
      nodes.set('.ct-pill-status', makeNode('pill'));
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode(id));
      const newForm = makeNode('ctNew');
      newForm._html = (html.match(/<form id="ctNew">[\s\S]*?<\/form>/) || [''])[0];
      const titleIn = makeNode('ctNewTitle');
      const bodyIn = nodes.get('#ctNewBody') || makeNode('ctNewBody');
      const bodyMatch = html.match(/id="ctNewBody"[^>]*>([\s\S]*?)<\/textarea>/);
      if (bodyMatch) bodyIn.value = bodyMatch[1];
      const projIn = nodes.get('#ctNewProject') || makeNode('ctNewProject');
      newForm.elements = {title: titleIn, docMarkdown: bodyIn, projectId: projIn};
      nodes.set('#ctNew', newForm);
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
      data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]},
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
  const exports = vm.runInContext('({collabUI, collabStageHomeDraft, collabReadHomeDraft, collabDeriveDraftTitle, collabRender, collabProgress, collabRenderProgress})', ctx);
  if (detail) {
    exports.collabUI.detail = detail;
    exports.collabRender();
  }
  return {ctx, exports, nodes, apiCalls, toasts, sStore};
}

test('P1-A: home draft stages privately, derives clean title, and creates topic with docMarkdown without prior POST', async () => {
  const {exports, nodes, apiCalls, sStore} = makeEnv({
    apiOverride: async (m, p, b) => {
      if (m === 'POST' && p === '/api/collab/topics') {
        return {id: 'ct_new', title: b.title, projectId: b.projectId, docMarkdown: b.docMarkdown, status: 'draft'};
      }
      if (m === 'GET' && p.startsWith('/api/collab/topics?')) return [];
      if (m === 'GET' && p.startsWith('/api/collab/topics/ct_new')) {
        return {topic: {id: 'ct_new', title: '请按团队规则导出本周订单，保留表头。', projectId: 'proj-p', docMarkdown: 'x', status: 'draft'}, entries: [], sources: []};
      }
      return {};
    },
  });
  const staged = exports.collabStageHomeDraft({
    text: '请帮我实现 / 修复以下需求，先确认改动范围后按 SOP 执行并交付 PR：\n请按团队规则导出本周订单，保留表头。',
    projectId: 'proj-p',
  });
  assert.equal(staged.title, '请按团队规则导出本周订单，保留表头。');
  assert.equal(apiCalls.length, 0, 'staging home draft must NOT issue any server request');
  exports.collabRender();
  assert.equal(nodes.get('#ctNew').elements.title.value, '请按团队规则导出本周订单，保留表头。');
  assert.match(nodes.get('#ctNew')._html, /私有草稿（提交前仅本人可见/);
  await nodes.get('#ctNew').onsubmit({preventDefault() {}, currentTarget: nodes.get('#ctNew')});
  const created = apiCalls.find(c => c.method === 'POST' && c.path === '/api/collab/topics');
  assert.ok(created);
  assert.match(created.body.docMarkdown, /请按团队规则导出本周订单，保留表头。/);
  assert.equal(exports.collabReadHomeDraft(), null, 'staged home draft should clear after creating topic');
  assert.equal([...sStore.keys()].filter(k => k.includes('home_draft')).length, 0);
});

test('P1-A: peer-only online device renders #ctStart as 请同事接手 without calling failing /dispatch', async () => {
  const {exports, nodes, apiCalls} = makeEnv({
    detail: {
      topic: {id: 'ct_peer', title: '导出', projectId: 'proj-p', status: 'draft', docMarkdown: '需求正文', updatedAt: '2026-12-18T00:00:00Z', contextVersion: 1},
      entries: [],
      sources: [],
      commands: [],
      questions: [],
      availableDevices: [],
      canHandoff: true,
      takeoverCandidates: [{userId: 3, name: '丙', hasOnlineDevice: true, onlineDeviceCount: 1}],
    },
    apiOverride: async (m, p) => {
      if (m === 'PUT' && p === '/api/collab/topics/ct_peer') {
        return {id: 'ct_peer', title: '导出', projectId: 'proj-p', status: 'draft', docMarkdown: '需求正文', updatedAt: '2026-12-18T00:00:00Z', contextVersion: 1};
      }
      return {};
    },
  });
  const btn = nodes.get('#ctStart');
  assert.equal(btn.textContent, '请同事接手');
  assert.equal(btn.hidden, false);
  await btn.onclick();
  assert.equal(apiCalls.some(c => c.path.endsWith('/dispatch')), false, 'must NOT fire failing /dispatch when only peer has device');
  assert.equal(nodes.get('#ctDevicePicker').hidden, false);
});
