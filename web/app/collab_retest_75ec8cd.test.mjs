import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeCollabEnv(detail, apiHandler) {
  const nodes = new Map();
  const makeNode = (id = '') => {
    const n = {
      id, dataset: {}, elements: {}, hidden: false, disabled: false, value: '', textContent: '', title: '', _html: '',
      _children: new Map(),
      classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
      get innerHTML() { return this._html; },
      set innerHTML(v) {
        this._html = String(v ?? '');
        this._children.clear();
        for (const [, cid] of this._html.matchAll(/ id="(\w+)"/g)) {
          const child = makeNode(cid);
          if (cid === 'ctDeviceSelect') {
            const m = this._html.match(/<option value="([^"]+)"/);
            if (m) child.value = m[1];
          }
          this._children.set('#' + cid, child);
        }
        for (const [, act] of this._html.matchAll(/data-primary-action="([^"]+)"/g)) {
          this._children.set(`button[data-primary-action="${act}"]`, makeNode(act));
        }
      },
      querySelector(sel) { return this._children.get(sel) || null; },
      querySelectorAll: () => [],
      contains: () => false,
      checkValidity: () => true, reportValidity: () => true,
      focus() {}, scrollIntoView() {}, select() {}, reset() {},
    };
    return n;
  };
  const root = {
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
  const $ = k => k === '#collabRoot' ? root : (k === '#collabView' ? {classList: {contains: () => false}} : nodes.get(k));
  const calls = [];
  const toasts = [];
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#collab:ct_1'},
    history: {pushState() {}, replaceState() {}},
    state: {projectFilter: 'proj-p', data: {projects: [{id: 'proj-p', name: 'P'}]}},
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {}, MutationObserver: class { observe() {} disconnect() {} },
    toast(msg) { toasts.push(msg); }, afConfirm: async () => true,
    escapeHTML: v => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: v => String(v ?? ''),
    sessionStorage: {getItem: () => null, setItem() {}},
    FormData: class extends Map {},
    async api(url, opts = {}) {
      calls.push({url, method: opts.method || 'GET', body: opts.body ? JSON.parse(opts.body) : null});
      return apiHandler ? apiHandler(url, opts) : {ok: true};
    },
    async fetch() { throw new TypeError('blocked'); },
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  ui.detail = detail;
  ctx.collabRender();
  return {ctx, ui, nodes, calls, toasts};
}

test('P0-2: stopping_old_device shows waiting banner and ignores cancel command as pending continue', () => {
  const {nodes} = makeCollabEnv({
    topic: {id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '导出', status: 'active', docMarkdown: '导出', executorDeviceId: 'dev_c', executorDeviceName: '设备 C', updatedAt: '2026-12-16T01:00:00Z', contextVersion: 1},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    commands: [
      {id: 'c1', kind: 'start', status: 'awaiting_stop', targetDeviceId: 'dev_c'},
      {id: 'c2', kind: 'cancel', status: 'queued', targetDeviceId: 'dev_a'},
    ],
    sheet: {deliveryStage: 'not_started'},
    run: {id: 'cdr_1', round: 2, status: 'stopping_old_device', targetDevice: 'dev_c', targetDeviceName: '设备 C'},
  });
  const prog = nodes.get('#ctProgress').innerHTML;
  assert.match(prog, /正在停止原设备，尚未接手/);
  assert.equal(nodes.get('#ctDevicePicker').hidden, true);
});

test('P0-2: offline executor shows switch picker for authorized writer with compatible backup and calls /handoff', async () => {
  const {nodes, calls} = makeCollabEnv({
    topic: {id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '导出', status: 'active', docMarkdown: '导出', executorDeviceId: 'dev_a', executorDeviceName: '设备 A', executorTool: 'codex', updatedAt: '2026-12-16T01:00:00Z', contextVersion: 1},
    entries: [], sources: [], rules: [], canHandoff: true,
    executorDevice: {id: 'dev_a', name: '设备 A', status: 'offline', tools: ['codex']},
    availableDevices: [
      {id: 'dev_a2', name: '设备 A2', status: 'online', tools: ['codex']},
      {id: 'dev_claude', name: '设备 Claude', status: 'online', tools: ['claude']},
    ],
    commands: [{id: 'c1', kind: 'start', status: 'queued', targetDeviceId: 'dev_a'}],
    sheet: {deliveryStage: 'not_started'},
    run: {id: 'cdr_1', round: 1, status: 'queued', targetDevice: 'dev_a', targetDeviceName: '设备 A', builderModel: 'codex'},
  }, (url, opts) => {
    if (opts.method === 'POST' && url.endsWith('/handoff')) {
      return {ok: true, device: {id: 'dev_a2', name: '设备 A2'}, awaitingStop: false};
    }
    return {topic: {id: 'ct_1', executorDeviceId: 'dev_a2', executorDeviceName: '设备 A2'}, entries: [], sources: [], commands: [], availableDevices: []};
  });
  const prog = nodes.get('#ctProgress').innerHTML;
  assert.match(prog, /设备 A 已离线，可切换到其他在线设备继续/);
  assert.doesNotMatch(prog, /正在等设备 A 接收/);
  const picker = nodes.get('#ctDevicePicker');
  assert.equal(picker.hidden, false);
  assert.match(picker.innerHTML, /转交并继续/);
  assert.match(picker.innerHTML, /设备 A2/);
  assert.doesNotMatch(picker.innerHTML, /设备 Claude/);
  await picker.querySelector('#ctDeviceConfirm').onclick();
  const ho = calls.find(c => c.method === 'POST' && c.url.endsWith('/handoff'));
  assert.ok(ho, 'expected POST /handoff');
  assert.equal(ho.body.targetDeviceId, 'dev_a2');
});

test('P0-2: offline executor hides picker when canHandoff is false or no compatible online device exists', () => {
  const base = {
    topic: {id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '导出', status: 'active', docMarkdown: '导出', executorDeviceId: 'dev_a', executorDeviceName: '设备 A', executorTool: 'codex', updatedAt: '2026-12-16T01:00:00Z', contextVersion: 1},
    entries: [], sources: [], rules: [],
    executorDevice: {id: 'dev_a', name: '设备 A', status: 'offline', tools: ['codex']},
    commands: [{id: 'c1', kind: 'start', status: 'queued', targetDeviceId: 'dev_a'}],
    sheet: {deliveryStage: 'not_started'},
    run: {id: 'cdr_1', round: 1, status: 'queued', targetDevice: 'dev_a', targetDeviceName: '设备 A', builderModel: 'codex'},
  };
  const ro = makeCollabEnv({...base, canHandoff: false, availableDevices: [{id: 'dev_a2', name: '设备 A2', status: 'online', tools: ['codex']}]});
  assert.equal(ro.nodes.get('#ctDevicePicker').hidden, true);
  assert.match(ro.nodes.get('#ctProgress').innerHTML, /已离线/);

  const none = makeCollabEnv({...base, canHandoff: true, availableDevices: []});
  assert.equal(none.nodes.get('#ctDevicePicker').hidden, true);
});
