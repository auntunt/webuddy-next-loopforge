import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({user = {id: 1, loginName: 'alice', name: '甲', isPlatformAdmin: true}, apiHandler, sessionData = {}} = {}) {
  const nodes = new Map();
  const toasts = [];
  const storage = {...sessionData};
  const makeNode = (id = '') => {
    const classes = new Set();
    return {
      id, dataset: {}, elements: {}, hidden: false, disabled: false, value: '', textContent: '', title: '', placeholder: '', scrollTop: 0, isConnected: true, _html: '',
      _children: new Map(), _attrs: new Map(), _classes: classes,
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        toggle(c, on) { if (on === undefined) { classes.has(c) ? classes.delete(c) : classes.add(c); } else if (on) classes.add(c); else classes.delete(c); },
        contains: c => classes.has(c),
      },
      get innerHTML() { return this._html; },
      set innerHTML(v) {
        this._html = String(v ?? '');
        this._children.clear();
        for (const [, cid] of this._html.matchAll(/ id="(\w+)"/g)) {
          this._children.set('#' + cid, makeNode(cid));
        }
        const acc = this._html.match(/data-accept([^>]*)>([^<]*)</);
        if (acc) {
          const b = makeNode('acceptBtn');
          b.disabled = /\bdisabled\b/.test(acc[1]);
          b.textContent = acc[2];
          this._children.set('[data-accept]', b);
        }
      },
      querySelector(sel) { return this._children.get(sel) || null; },
      querySelectorAll: () => [],
      contains: () => false,
      setAttribute(k, v) { this._attrs.set(k, String(v)); },
      getAttribute(k) { return this._attrs.get(k) ?? null; },
      checkValidity: () => true, reportValidity: () => true,
      focus() {}, scrollIntoView() {}, select() {}, reset() {},
    };
  };
  const navNode = makeNode('nav');
  const root = {
    querySelector(sel) { return sel.includes('nav') ? navNode : (nodes.get(sel) || null); },
    querySelectorAll: () => [],
    set innerHTML(html) {
      nodes.clear();
      nodes.set('.ct-pill-status', makeNode('pill'));
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) {
        const n = makeNode(id);
        if (id === 'ctConflictPanel' || id === 'ctDevicePicker') n.hidden = true;
        nodes.set('#' + id, n);
      }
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
  const $ = k => {
    if (k === '#collabRoot') return root;
    if (k === '#collabView') return {classList: {contains: () => false}};
    if (k === '#projectSwitcher') return makeNode('projectSwitcher');
    if (k === '#collabNavBadge') return makeNode('collabNavBadge');
    return nodes.get(k);
  };
  const calls = [];
  class MockFormData {
    constructor(form) { this._entries = Object.entries(form?.elements || {}).map(([k, el]) => [k, el?.value ?? '']); }
    [Symbol.iterator]() { return this._entries[Symbol.iterator](); }
  }
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#/collab', origin: 'http://localhost:8095', pathname: '/'},
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: () => null, setItem() {}},
    sessionStorage: {
      getItem: k => (Object.prototype.hasOwnProperty.call(storage, k) ? storage[k] : null),
      setItem: (k, v) => { storage[k] = String(v); },
    },
    renderProjectSwitcher() {},
    state: {projectFilter: 'proj-p', currentUser: user, data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]}},
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {},
    MutationObserver: class { observe() {} disconnect() {} },
    toast: msg => toasts.push(String(msg)),
    afConfirm: async () => true,
    escapeHTML: v => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: v => String(v ?? ''),
    FormData: MockFormData,
    async api(url, opts = {}) {
      calls.push({url, method: opts.method || 'GET', body: opts.body ? JSON.parse(opts.body) : null});
      return apiHandler ? apiHandler(url, opts) : {ok: true};
    },
    async fetch() { throw new TypeError('blocked'); },
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  return {ctx, ui, nodes, calls, toasts, storage};
}

test('P0: #ctStart is hidden during pending acceptance and [data-accept] disabled when newer round is active', () => {
  const {ctx, ui, nodes} = makeEnv();
  ui.detail = {
    topic: {id: 'ct_p', projectId: 'proj-p', title: '待验收', status: 'active', docMarkdown: '导出', activeRound: 1, contextVersion: 1, updatedAt: '2026-12-16T10:00:00Z'},
    entries: [], sources: [], commands: [], questions: [], availableDevices: [], rules: [],
    run: {id: 'r1', status: 'done', verdict: 'passed', round: 1, updatedAt: '2026-12-16T10:05:00Z'},
    sheet: {deliveryStage: 'tech_ready', currentCandidate: {id: 'c1', versionLabel: 'V1', round: 1, sourceKind: 'loop_verified', evidenceComplete: true, verificationStatus: 'passed', isCurrent: true, createdAt: '2026-12-16T10:05:00Z'}},
  };
  ctx.collabRender();
  assert.equal(nodes.get('#ctStart').hidden, true, '#ctStart must be hidden while V1 is pending acceptance');
  assert.equal(nodes.get('#ctResult').querySelector('[data-accept]').disabled, false, 'V1 accept button should be enabled');

  // Round 2 starts -> V1 accept button becomes disabled with clear label.
  ui.detail.topic.activeRound = 2;
  ui.detail.run = {id: 'r2', status: 'running', verdict: 'running', round: 2, updatedAt: '2026-12-16T10:06:00Z'};
  ctx.collabRenderProgress();
  const accBtn = nodes.get('#ctResult').querySelector('[data-accept]');
  assert.equal(accBtn.disabled, true, 'V1 accept button must be disabled when round 2 is active');
  assert.match(accBtn.textContent, /新一轮执行中/);
});

test('P1: reload with stale draft surfaces #ctConflictPanel, blocks unmerged overwrite, and saves merged text at server version', async () => {
  const doc = '请把订单整理成 result.csv。';
  const remote = doc + ' 请按上海时区汇总。';
  const local = doc + ' 请增加空表测试。';
  const merged = doc + ' 请按上海时区汇总。 请增加空表测试。';
  let serverTopic = {id: 'ct_c', projectId: 'proj-p', title: '周报', status: 'draft', docMarkdown: remote, contextVersion: 3, updatedAt: '2026-12-16T10:02:00.000Z', updatedBy: 'bob-e2e', maxAttempts: 3, maxDurationSec: 1800};

  const savedSession = {
    'webuddy:collab:drafts:v1': JSON.stringify({
      docDrafts: {
        ct_c: {title: '周报', status: 'draft', docMarkdown: local, expectedContextVersion: 2, expectedUpdatedAt: '2026-12-16T10:00:00.000Z', baseDocMarkdown: doc},
      },
    }),
  };
  const {ctx, ui, nodes, calls, toasts} = makeEnv({
    sessionData: savedSession,
    apiHandler: (url, opts) => {
      if (opts.method === 'PUT' && url.endsWith('/ct_c')) {
        const b = JSON.parse(opts.body);
        if (b.expectedContextVersion !== serverTopic.contextVersion) {
          const err = new Error('文档版本已更新');
          err.status = 409; err.code = 'topic_conflict'; err.body = {current: serverTopic};
          throw err;
        }
        serverTopic = {...serverTopic, docMarkdown: b.docMarkdown, contextVersion: serverTopic.contextVersion + 1, updatedAt: '2026-12-16T10:05:00.000Z'};
        return serverTopic;
      }
      if (opts.method === 'POST' && url.endsWith('/accept-takeover')) {
        return {ok: true, targetDeviceName: 'A', takeoverRequest: {id: 'to1', status: 'accepted'}, topic: serverTopic};
      }
      return {topic: {...serverTopic}, entries: [], sources: [], commands: [], availableDevices: [{id: 'dev_a', name: 'A', tools: ['codex']}], canHandoff: true};
    },
  });
  ui.detail = {
    topic: {...serverTopic}, entries: [], sources: [], rules: [], availableDevices: [{id: 'dev_a', name: 'A', tools: ['codex']}], canHandoff: true,
    takeoverRequest: {id: 'to1', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲'},
  };
  ctx.collabRender();
  assert.ok(ui.detail.remoteConflict, 'reload must detect stale draft conflict');
  assert.match(nodes.get('#ctSync').textContent, /更新/);
  assert.equal(nodes.get('#ctConflictPanel').hidden, false, 'conflict panel must be visible after reload');
  assert.ok(nodes.get('#ctConflictPanel').innerHTML.includes('请按上海时区汇总'), 'conflict panel must show remote v3 text');

  // Unmerged save MUST NOT silently overwrite v3.
  await nodes.get('#ctDoc').onsubmit({preventDefault() {}});
  assert.equal(calls.filter(c => c.method === 'PUT').length, 0, 'unmerged save must be blocked');

  // Unmerged accept MUST NOT start.
  await nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
  assert.equal(calls.filter(c => c.url.endsWith('/accept-takeover')).length, 0);

  // Manual merge containing both remote and local -> save sends expectedContextVersion=3 and succeeds to v4.
  nodes.get('#ctDoc').elements.docMarkdown.value = merged;
  nodes.get('#ctDoc').oninput();
  await nodes.get('#ctDoc').onsubmit({preventDefault() {}});
  const put = calls.find(c => c.method === 'PUT' && c.url.endsWith('/ct_c'));
  assert.ok(put, 'merged save must send PUT');
  assert.equal(put.body.expectedContextVersion, 3, 'merged save must target confirmed server v3');
  assert.equal(put.body.baseDocMarkdown, undefined, 'internal draft metadata must not be sent');
  assert.equal(ui.detail.remoteConflict, null, 'remoteConflict cleared after successful merged save');
  assert.equal(nodes.get('#ctConflictPanel').hidden, true, 'conflict panel hidden after save');

  // Accept now succeeds at v4.
  await nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
  const acc = calls.find(c => c.url.endsWith('/accept-takeover'));
  assert.ok(acc && acc.body.expectedContextVersion === 4, 'accept must send updated v4');
  assert.ok(toasts.length > 0);
});

test('P1: #ctConflictMergeSave handles clean merge and surfaces v4 if a third concurrent edit arrives', async () => {
  const doc = '基线。';
  const remoteV3 = '基线。 上海时区。';
  const remoteV4 = '基线。 上海时区。 第三人修改。';
  const local = '基线。 空表测试。';
  let serverVersion = 4; // third edit already landed on server
  const {ctx, ui, nodes, calls} = makeEnv({
    sessionData: {
      'webuddy:collab:drafts:v1': JSON.stringify({
        docDrafts: {ct_m: {title: 'T', status: 'draft', docMarkdown: local, expectedContextVersion: 2, expectedUpdatedAt: '2026-12-16T10:00:00Z', baseDocMarkdown: doc}},
      }),
    },
    apiHandler: (url, opts) => {
      if (opts.method === 'PUT' && url.endsWith('/ct_m')) {
        const b = JSON.parse(opts.body);
        if (b.expectedContextVersion !== serverVersion) {
          const err = new Error('文档版本已更新');
          err.status = 409; err.code = 'topic_conflict';
          err.body = {current: {id: 'ct_m', docMarkdown: remoteV4, contextVersion: 4, updatedAt: '2026-12-16T10:04:00Z', updatedBy: 'carol'}};
          throw err;
        }
        return {id: 'ct_m', docMarkdown: b.docMarkdown, contextVersion: 5, updatedAt: '2026-12-16T10:05:00Z'};
      }
      return {topic: {id: 'ct_m', docMarkdown: remoteV4, contextVersion: 4, updatedAt: '2026-12-16T10:04:00Z', updatedBy: 'carol'}, entries: [], sources: [], commands: [], availableDevices: []};
    },
  });
  ui.detail = {
    topic: {id: 'ct_m', projectId: 'proj-p', title: 'T', status: 'draft', docMarkdown: remoteV3, contextVersion: 3, updatedAt: '2026-12-16T10:02:00Z', updatedBy: 'bob'},
    entries: [], sources: [], rules: [], availableDevices: [],
  };
  ctx.collabRender();
  const mergeBtn = nodes.get('#ctConflictPanel').querySelector('#ctConflictMergeSave');
  assert.ok(mergeBtn, 'merge-and-save button must exist');
  await mergeBtn.onclick();
  const put = calls.find(c => c.method === 'PUT');
  assert.equal(put.body.expectedContextVersion, 3, 'merge targets v3, never omits version guard');
  assert.equal(put.body.docMarkdown, '基线。 上海时区。 空表测试。', '3-way append merge preserves both without duplicating base');
  assert.equal(ui.detail.remoteConflict?.contextVersion, 4, 'third concurrent edit surfaces v4 conflict');
  assert.ok(nodes.get('#ctConflictPanel').innerHTML.includes('第三人修改'));
});

test('P0: collabAccept sends expectedRound and ignores stale 409 from follow-up collabSetStatus', async () => {
  const {ctx, ui, calls} = makeEnv({
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/accept')) return {id: 'ar_1', env: 'local_sample', stage: 'business_accepted'};
      if (opts.method === 'PUT' && url.endsWith('/ct_a')) {
        const err = new Error('conflict'); err.status = 409; err.code = 'topic_conflict'; throw err;
      }
      return {topic: {id: 'ct_a', status: 'active', activeRound: 2, contextVersion: 2}, entries: [], sources: [], commands: [], availableDevices: []};
    },
  });
  const topic = {id: 'ct_a', projectId: 'proj-p', title: 'A', status: 'active', activeRound: 1, contextVersion: 1, updatedAt: '2026-12-16T10:00:00Z'};
  ui.detail = {topic, entries: [], sources: [], rules: [], availableDevices: [], sheet: {decisionRevision: {revisionNumber: 0}}};
  ctx.collabRender();
  await ctx.collabAccept(topic, {id: 'c1', round: 1, targetEnv: 'local_sample', latestStage: 'tech_ready'}, null);
  const acc = calls.find(c => c.url.endsWith('/accept'));
  assert.equal(acc.body.expectedRound, 1, 'collabAccept must send expectedRound');
  const put = calls.find(c => c.method === 'PUT');
  assert.equal(put.body.expectedContextVersion, 1, 'collabSetStatus must send expectedContextVersion');
});
