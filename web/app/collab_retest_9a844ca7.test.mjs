import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({user = {id: 1, loginName: 'alice', name: '甲', isPlatformAdmin: true}, apiHandler, confirmResult = true} = {}) {
  const nodes = new Map();
  const toasts = [];
  const confirms = [];
  const makeNode = (id = '') => {
    const classes = new Set();
    return {
      id, dataset: {}, elements: {}, hidden: false, disabled: false, value: '', textContent: '', title: '', placeholder: '', scrollTop: 0, _html: '',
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
          const child = makeNode(cid);
          const m = this._html.match(new RegExp(`id="${cid}"[^>]*><option value="([^"]+)"`));
          if (m) child.value = m[1];
          this._children.set('#' + cid, child);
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
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode(id));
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
  let nextConfirm = confirmResult;
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#/collab', origin: 'http://localhost:8095', pathname: '/'},
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: () => null, setItem() {}},
    sessionStorage: {getItem: () => null, setItem() {}},
    renderProjectSwitcher() {},
    state: {projectFilter: 'proj-p', currentUser: user, data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]}},
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {},
    MutationObserver: class { observe() {} disconnect() {} },
    toast: msg => toasts.push(String(msg)),
    afConfirm: async msg => { confirms.push(String(msg)); return nextConfirm; },
    escapeHTML: v => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: v => String(v ?? ''),
    FormData: class extends Map {},
    async api(url, opts = {}) {
      calls.push({url, method: opts.method || 'GET', body: opts.body ? JSON.parse(opts.body) : null});
      return apiHandler ? apiHandler(url, opts) : {ok: true};
    },
    async fetch() { throw new TypeError('blocked'); },
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  return {ctx, ui, nodes, calls, toasts, confirms, setConfirm: v => { nextConfirm = v; }};
}

test('P0-02: #ctStart is disabled (not hidden, not primary) while waiting for reply, and restores when idle', () => {
  const {ctx, ui, nodes} = makeEnv();
  ui.detail = {
    topic: {id: 'ct_w', projectId: 'proj-p', title: '等答复', status: 'active', activeRound: 1, docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [{id: 'dev_a', name: 'A'}],
    questions: [{questionId: 'q1', status: 'open', prompt: '请确认'}],
    run: {id: 'r1', status: 'waiting_human', round: 1},
  };
  ctx.collabRender();
  const btn = nodes.get('#ctStart');
  assert.equal(btn.hidden, false);
  assert.equal(btn.disabled, true);
  assert.equal(btn.classList.contains('ct-btn-primary'), false);
  assert.equal(btn.textContent, '等待答复后继续');

  ui.detail.questions = [{questionId: 'q1', status: 'resolved', prompt: '请确认'}];
  ui.detail.run = {id: 'r1', status: 'done', round: 1};
  ctx.collabRenderProgress();
  assert.equal(btn.disabled, false);
  assert.equal(btn.classList.contains('ct-btn-primary'), true);
  assert.equal(btn.textContent, '开始处理');
});

test('P0-03: #ctAcceptTakeover saves dirty docMarkdown before accepting and aborts on 409 conflict', async () => {
  let conflict = false;
  const {ctx, ui, nodes, calls, toasts} = makeEnv({
    apiHandler: (url, opts) => {
      if (opts.method === 'PUT' && url.endsWith('/ct_e')) {
        if (conflict) {
          const err = new Error('文档已被更新');
          err.status = 409; err.code = 'topic_conflict';
          throw err;
        }
        const b = JSON.parse(opts.body);
        return {id: 'ct_e', docMarkdown: b.docMarkdown, updatedAt: '2026-12-16T10:01:00.000Z', contextVersion: 2};
      }
      if (opts.method === 'POST' && url.endsWith('/accept-takeover')) {
        return {ok: true, targetDeviceName: 'A', takeoverRequest: {id: 'to1', status: 'accepted'}};
      }
      return {topic: {id: 'ct_e', docMarkdown: '他人更新', updatedAt: '2026-12-16T10:02:00.000Z', contextVersion: 3}, entries: [], sources: [], commands: [], availableDevices: [], canHandoff: true};
    },
  });
  ui.detail = {
    topic: {id: 'ct_e', projectId: 'proj-p', title: '改稿', status: 'draft', docMarkdown: '原稿', updatedAt: '2026-12-16T10:00:00.000Z', contextVersion: 1},
    entries: [], sources: [], rules: [], availableDevices: [{id: 'dev_a', name: 'A', tools: ['codex']}], canHandoff: true,
    takeoverRequest: {id: 'to1', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲'},
  };
  ctx.collabRender();
  nodes.get('#ctMarkdown').value = '原稿 + 空表测试';
  await nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
  const putIdx = calls.findIndex(c => c.method === 'PUT' && c.url.endsWith('/ct_e'));
  const accIdx = calls.findIndex(c => c.method === 'POST' && c.url.endsWith('/accept-takeover'));
  assert.ok(putIdx >= 0 && accIdx > putIdx, 'PUT must run before POST /accept-takeover');
  assert.equal(calls[putIdx].body.docMarkdown, '原稿 + 空表测试');
  assert.equal(calls[accIdx].body.expectedContextVersion, 2);

  // Conflict branch: PUT 409 stops before POST /accept-takeover and preserves draft.
  calls.length = 0;
  conflict = true;
  ui.detail.takeoverRequest = {id: 'to2', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲'};
  ui.detail.topic.docMarkdown = '原稿';
  ctx.collabRender();
  nodes.get('#ctMarkdown').value = '本地未保存改动';
  await nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
  assert.equal(calls.filter(c => c.url.endsWith('/accept-takeover')).length, 0);
  assert.ok(toasts.some(t => t.includes('已保留你的本地草稿')));
});

test('P1-04: #ctStart hidden for assignee during open takeover; direct collabStart still confirms tool switch', async () => {
  const {ctx, ui, nodes, calls, confirms} = makeEnv({confirmResult: false});
  ui.detail = {
    topic: {id: 'ct_t', projectId: 'proj-p', title: '工具', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [{id: 'dev_a', name: 'A', tools: ['claude', 'codex']}], canHandoff: true,
    takeoverRequest: {id: 'to1', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲', requestedTool: 'codex', toolExplicit: true},
  };
  ctx.collabRender();
  assert.equal(nodes.get('#ctStart').hidden, true);
  nodes.get('#ctTool').value = 'claude';
  await ctx.collabStart(ui.detail.topic);
  assert.equal(confirms.length, 1);
  assert.equal(calls.filter(c => c.url.endsWith('/dispatch')).length, 0);
});

test('P1-05 & OBS-62: duty-pool private note hint and honest takeover notification copy', () => {
  const {ctx, ui, nodes} = makeEnv({user: {id: 2, loginName: 'bob', name: '乙', isPlatformAdmin: false}});
  ui.detail = {
    topic: {id: 'ct_n', projectId: 'proj-p', title: '通知', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    takeoverCandidates: [{userId: 1, name: '甲', isOwner: true, hasOnlineDevice: true}],
    devicePrompt: {code: 'no_available_device', message: '无设备', devices: []},
  };
  ctx.collabRender();
  const picker = nodes.get('#ctDevicePicker');
  const sel = picker.querySelector('#ctTakeoverAssignee');
  sel.value = '0';
  sel.onchange();
  assert.match(picker.querySelector('#ctTakeoverPrivateHint').textContent, /未认领前其他同事不可见/);

  ui.detail.devicePrompt = null;
  ui.detail.takeoverRequest = {id: 'to_n', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 0, assigneeName: '项目值班人', privateNote: '私密话'};
  ui.detail.takeoverNotification = {configured: false, mode: 'inbox_only', sentCount: 0, queuedCount: 0, failedCount: 0};
  ctx.collabRenderProgress();
  assert.match(nodes.get('#ctProgress').innerHTML, /仅站内提醒/);
  assert.match(picker.innerHTML, /待认领期间其他同事不可见/);

  ui.detail.takeoverNotification = {configured: true, mode: 'sent', sentCount: 1, queuedCount: 0, failedCount: 0, channels: ['项目P通知群']};
  ctx.collabRenderProgress();
  assert.match(nodes.get('#ctProgress').innerHTML, /已通过 项目P通知群 通知/);
});
