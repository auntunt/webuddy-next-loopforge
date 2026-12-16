import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({href = 'http://localhost:8095/#/collab', hash = '#/collab', projectFilter = 'proj-p', user = {id: 3, isPlatformAdmin: false}, apiHandler, viewActive = false} = {}) {
  const nodes = new Map();
  const storage = new Map();
  const makeNode = (id = '') => ({
    id, dataset: {}, elements: {}, hidden: false, disabled: false, value: '', textContent: '', title: '', scrollTop: 0, _html: '',
    _children: new Map(),
    classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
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
    querySelector(sel) {
      if (this._children.has(sel)) return this._children.get(sel);
      if (sel === '.ct-topic' && this._html.includes('class="ct-topic')) return makeNode('topic');
      return null;
    },
    querySelectorAll: () => [],
    contains: () => false,
    setAttribute() {},
    checkValidity: () => true, reportValidity: () => true,
    focus() {}, scrollIntoView() {}, select() {}, reset() {},
  });
  const navNode = makeNode('nav');
  const root = {
    querySelector(sel) {
      if (sel.includes('nav')) return navNode;
      return nodes.get(sel) || null;
    },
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
      const mNav = html.match(/<nav[^>]*>([\s\S]*?)<\/nav>/);
      navNode.innerHTML = mNav ? mNav[1] : '';
    },
  };
  const $ = k => {
    if (k === '#collabRoot') return root;
    if (k === '#collabView') return {classList: {contains: c => c === 'active' && viewActive}};
    if (k === '#projectSwitcher') return makeNode('projectSwitcher');
    if (k === '#collabNavBadge') return makeNode('collabNavBadge');
    return nodes.get(k);
  };
  let intervalFn = null;
  const calls = [];
  const loc = {href, hash, origin: 'http://localhost:8095', pathname: '/'};
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: loc,
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v))},
    sessionStorage: {getItem: () => null, setItem() {}},
    renderProjectSwitcher() {},
    state: {
      projectFilter,
      currentUser: user,
      data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]},
    },
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: fn => { intervalFn = fn; return 7; },
    clearInterval() {},
    MutationObserver: class { observe() {} disconnect() {} },
    toast() {},
    afConfirm: async () => true,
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
  return {ctx, ui, nodes, navNode, calls, getTick: () => intervalFn};
}

test('P0-3: unassigned writer sees waiting-for-assignee copy and #ctStart is hidden', () => {
  const {ctx, ui, nodes} = makeEnv({user: {id: 3, isPlatformAdmin: false}});
  ui.detail = {
    topic: {id: 'ct_3', projectId: 'proj-p', title: '指定甲', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [{id: 'dev_c', name: 'C', status: 'online'}],
    canHandoff: true,
    takeoverRequest: {id: 'to_3', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲'},
  };
  ctx.collabRender();
  const prog = nodes.get('#ctProgress').innerHTML;
  assert.doesNotMatch(prog, /请你接手/);
  assert.match(prog, /等 甲 接手/);
  assert.equal(nodes.get('#ctStart').hidden, true);
  assert.equal(nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover'), null);
});

test('P0-4: stop_unconfirmed shows unconfirmed heading and #ctUndoHandoff calls /cancel-handoff', async () => {
  const {ctx, ui, nodes, calls} = makeEnv({
    user: {id: 1, isPlatformAdmin: true},
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/cancel-handoff')) return {ok: true, restoredDeviceId: 'dev_c'};
      return {topic: {id: 'ct_4', executorDeviceId: 'dev_c'}, entries: [], sources: [], commands: [], availableDevices: []};
    },
  });
  ui.detail = {
    topic: {id: 'ct_4', projectId: 'proj-p', title: '离线停机', status: 'active', docMarkdown: '', executorDeviceId: 'dev_a', executorDeviceName: 'A'},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true, canUndoHandoff: true,
    handoffStopState: 'stop_unconfirmed',
    run: {id: 'r4', status: 'stop_unconfirmed', targetDevice: 'dev_a', targetDeviceName: 'A', round: 2},
  };
  ctx.collabRender();
  const picker = nodes.get('#ctDevicePicker');
  assert.match(picker.innerHTML, /暂时无法确认原电脑已停止/);
  const undoBtn = picker.querySelector('#ctUndoHandoff');
  assert.ok(undoBtn, 'expected #ctUndoHandoff');
  await undoBtn.onclick();
  assert.ok(calls.some(c => c.method === 'POST' && c.url.endsWith('/ct_4/cancel-handoff')));
});

test('P1-1: takeover form separates taskRequirement and privateNote', async () => {
  const {ctx, ui, nodes, calls} = makeEnv({
    user: {id: 2, isPlatformAdmin: false},
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/request-takeover')) return {ok: true, takeoverRequest: {id: 'to1', assigneeName: '甲'}};
      return {topic: {id: 'ct_5'}, entries: [], sources: [], commands: [], availableDevices: []};
    },
  });
  ui.detail = {
    topic: {id: 'ct_5', projectId: 'proj-p', title: '导出', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    takeoverCandidates: [{userId: 1, name: '甲', isOwner: true, hasOnlineDevice: true}],
    devicePrompt: {code: 'no_available_device', message: '无设备', devices: []},
  };
  ctx.collabRender();
  const picker = nodes.get('#ctDevicePicker');
  const noteIn = picker.querySelector('#ctTakeoverNote');
  const privIn = picker.querySelector('#ctTakeoverPrivateNote');
  assert.ok(noteIn && privIn, 'expected both #ctTakeoverNote and #ctTakeoverPrivateNote');
  noteIn.value = '仅已核验';
  privIn.value = '辛苦甲哥';
  await picker.querySelector('#ctRequestTakeover').onclick();
  const req = calls.find(c => c.url.endsWith('/request-takeover'));
  assert.equal(req.body.taskRequirement, '仅已核验');
  assert.equal(req.body.privateNote, '辛苦甲哥');
});

test('P1-2 & P1-3: collabPoll runs on empty project, merges new topics, and renders executor_offline pill', async () => {
  let topics = [];
  const {ctx, ui, nodes, navNode, getTick} = makeEnv({
    user: {id: 1, isPlatformAdmin: true},
    viewActive: true,
    apiHandler: url => {
      if (url.startsWith('/api/collab/topics')) return topics;
      if (url.startsWith('/api/collab/inbox')) return {
        needsAction: topics.length ? [{topicId: 'ct_6', category: 'executor_offline', title: '新任务', headline: '原电脑离线 · 可换机', forMe: true}] : [],
        summary: {executorOffline: topics.length ? 1 : 0, totalNeedsAction: topics.length ? 1 : 0},
      };
      return {ok: true};
    },
  });
  ui.projectId = 'proj-p';
  ui.topics = [];
  ui.detail = null;
  ctx.collabRender();
  assert.match(navNode.innerHTML, /暂无协作议题/);
  const tick = getTick();
  assert.ok(tick, 'collabPoll should register interval even without open topic id');
  topics = [{id: 'ct_6', title: '第一条任务', status: 'draft', sourceCount: 0, auditCount: 0, updatedAt: '2026-01-01T00:00:00Z'}];
  await tick();
  assert.match(navNode.innerHTML, /第一条任务/);
  assert.match(nodes.get('#ctInbox').innerHTML, /可换机 1/);
});

test('P1-4: single Claude device never says 多台, and tool_not_supported shows #ctRequestTakeover', async () => {
  const {ctx, ui, nodes} = makeEnv({
    user: {id: 2, isPlatformAdmin: false},
    href: 'http://localhost:8095/#collab:ct_8?prompt=takeover',
    hash: '#collab:ct_8?prompt=takeover',
    apiHandler: url => {
      if (url === '/api/collab/topics/ct_8') return {
        topic: {id: 'ct_8', projectId: 'proj-p', title: '单设备', status: 'draft', docMarkdown: ''},
        entries: [], sources: [], commands: [], canHandoff: true,
        availableDevices: [{id: 'dev_b_claude', name: 'Claude本', status: 'online', tools: ['claude']}],
        takeoverCandidates: [{userId: 1, name: '甲'}],
      };
      if (url.startsWith('/api/collab/topics?')) return [];
      return {needsAction: [], summary: {}};
    },
  });
  await ctx.loadCollabView();
  assert.doesNotMatch(nodes.get('#ctDevicePicker').innerHTML, /多台/);

  // Explicit tool_not_supported shows #ctRequestTakeover
  ui.detail.devicePrompt = {code: 'tool_not_supported', message: '不支持 codex', devices: []};
  ctx.collabRenderProgress();
  assert.ok(nodes.get('#ctDevicePicker').querySelector('#ctRequestTakeover'), 'expected #ctRequestTakeover on tool_not_supported');
});
