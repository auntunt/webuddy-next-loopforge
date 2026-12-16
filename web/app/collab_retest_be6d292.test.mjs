import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({href = 'http://localhost:8095/#/collab', hash = '#/collab', projectFilter = 'proj-p', user = {id: 1, isPlatformAdmin: true}, apiHandler} = {}) {
  const nodes = new Map();
  const storage = new Map();
  const makeNode = (id = '') => ({
    id, dataset: {}, elements: {}, hidden: false, disabled: false, value: '', textContent: '', title: '', _html: '',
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
    querySelector(sel) { return this._children.get(sel) || null; },
    querySelectorAll: () => [],
    contains: () => false,
    setAttribute() {},
    checkValidity: () => true, reportValidity: () => true,
    focus() {}, scrollIntoView() {}, select() {}, reset() {},
  });
  const switcher = makeNode('projectSwitcher');
  switcher.value = projectFilter;
  const badge = makeNode('collabNavBadge');
  badge.hidden = true;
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
  const $ = k => {
    if (k === '#collabRoot') return root;
    if (k === '#collabView') return {classList: {contains: () => false}};
    if (k === '#projectSwitcher') return switcher;
    if (k === '#collabNavBadge') return badge;
    return nodes.get(k);
  };
  const calls = [];
  const toasts = [];
  const loc = {href, hash, origin: 'http://localhost:8095', pathname: '/'};
  let switchRendered = 0;
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: loc,
    history: {
      state: null,
      pushState(_, __, u) { if (typeof u === 'string' && u.startsWith('#')) loc.hash = u; },
      replaceState(_, __, u) {
        if (typeof u === 'string') {
          if (u.startsWith('#')) loc.hash = u;
          else loc.href = 'http://localhost:8095' + u;
        }
      },
    },
    localStorage: {getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v))},
    sessionStorage: {getItem: () => null, setItem() {}},
    renderProjectSwitcher() { switchRendered++; },
    state: {
      projectFilter,
      currentUser: user,
      data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}, {id: 'proj-q', name: 'Q', ownerId: 1}]},
    },
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {}, MutationObserver: class { observe() {} disconnect() {} },
    toast(msg) { toasts.push(msg); },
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
  return {ctx, ui, nodes, calls, toasts, storage, switcher, badge, loc, getSwitchRendered: () => switchRendered};
}

test('Issue #1: stop_unconfirmed hides #ctStart and renders #ctForceTakeover calling forceImmediate', async () => {
  const {ctx, ui, nodes, calls} = makeEnv({
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/handoff')) return {ok: true, device: {id: 'dev_a', name: '设备 A'}};
      return {topic: {id: 'ct_1', executorDeviceId: 'dev_a'}, entries: [], sources: [], commands: [], availableDevices: []};
    },
  });
  ui.detail = {
    topic: {id: 'ct_1', projectId: 'proj-p', title: '停机', status: 'active', docMarkdown: 'x', executorDeviceId: 'dev_a', executorDeviceName: '设备 A'},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    handoffStopState: 'stop_unconfirmed',
    handoffStopReason: '设备 C 超过 20 秒未确认停止',
    commands: [{id: 'c1', kind: 'start', status: 'awaiting_stop', targetDeviceId: 'dev_a'}],
    sheet: {deliveryStage: 'not_started'},
    run: {id: 'r2', round: 2, status: 'stopping_old_device', targetDevice: 'dev_a', targetDeviceName: '设备 A'},
  };
  ctx.collabRender();
  assert.equal(nodes.get('#ctStart').hidden, true);
  const picker = nodes.get('#ctDevicePicker');
  assert.equal(picker.hidden, false);
  assert.match(picker.innerHTML, /核对后强制接管/);
  await picker.querySelector('#ctForceTakeover').onclick();
  const ho = calls.find(c => c.method === 'POST' && c.url.endsWith('/handoff'));
  assert.equal(ho.body.forceImmediate, true);
  assert.equal(ho.body.targetDeviceId, 'dev_a');
});

test('Issue #2: offline pending reply shows 原电脑离线, hides #ctStart, and offers compatible switch picker', () => {
  const {ctx, ui, nodes} = makeEnv();
  ui.detail = {
    topic: {id: 'ct_2', projectId: 'proj-p', title: '答复', status: 'active', docMarkdown: 'x', executorDeviceId: 'dev_a', executorDeviceName: '设备 A', executorTool: 'codex'},
    entries: [], sources: [], rules: [], canHandoff: true,
    executorDevice: {id: 'dev_a', name: '设备 A', status: 'offline', tools: ['codex']},
    availableDevices: [{id: 'dev_c', name: '设备 C', status: 'online', tools: ['codex']}],
    questions: [{questionId: 'q1', prompt: '保留表头？', status: 'replied', reply: '保留'}],
    commands: [{id: 'c_rep', kind: 'reply', status: 'queued', targetDeviceId: 'dev_a'}],
    sheet: {deliveryStage: 'not_started'},
    run: {id: 'r1', round: 1, status: 'waiting_human', targetDevice: 'dev_a', targetDeviceName: '设备 A', builderModel: 'codex'},
  };
  ctx.collabRender();
  assert.match(nodes.get('#ctProgress').innerHTML, /答复已保存，原电脑离线/);
  assert.equal(nodes.get('#ctStart').hidden, true);
  assert.equal(nodes.get('#ctDevicePicker').hidden, false);
  assert.match(nodes.get('#ctDevicePicker').innerHTML, /设备 C/);
});

test('Issue #5: deep-link syncs mismatched ?projectId=proj-q to proj-p; 403 hides #ctNew', async () => {
  const env = makeEnv({
    href: 'http://localhost:8095/?projectId=proj-q#collab:ct_p',
    hash: '#collab:ct_p',
    projectFilter: 'proj-q',
    apiHandler: url => {
      if (url === '/api/collab/topics/ct_p') return {topic: {id: 'ct_p', projectId: 'proj-p', title: 'P议题', status: 'draft', docMarkdown: ''}, entries: [], sources: [], commands: []};
      if (url.startsWith('/api/collab/topics?projectId=proj-p')) return [{id: 'ct_p', title: 'P议题', status: 'draft', sourceCount: 0, auditCount: 0}];
      if (url.startsWith('/api/collab/inbox')) return {needsAction: [], running: [], summary: {totalNeedsAction: 0}};
      return null;
    },
  });
  await env.ctx.loadCollabView();
  assert.equal(env.ui.projectId, 'proj-p');
  assert.equal(env.ctx.state.projectFilter, 'proj-p');
  assert.equal(env.switcher.value, 'proj-p');
  assert.equal(env.storage.get('agentflow.activeProject'), 'proj-p');
  assert.match(env.loc.href, /projectId=proj-p/);

  const denied = makeEnv({
    href: 'http://localhost:8095/#collab:ct_secret',
    hash: '#collab:ct_secret',
    projectFilter: 'proj-q',
    apiHandler: () => { throw new Error('无权访问'); },
  });
  await denied.ctx.loadCollabView();
  assert.equal(denied.nodes.get('#ctNew'), undefined);
});

test('Issue #3 & #4: inbox renders pills & mine/team groups; no_available_device shows takeover request and assignee sees accept', () => {
  const bobEnv = makeEnv({user: {id: 2, isPlatformAdmin: false}});
  bobEnv.ui.inbox = {
    needsAction: [
      {topicId: 't1', title: '订单', category: 'needs_reply', headline: '保留表头？', forMe: true, assigneeName: '乙', projectName: 'P', focus: 'questions'},
      {topicId: 't2', title: '票据', category: 'ready_for_acceptance', headline: 'V1 可验收', forMe: false, assigneeName: '甲', projectName: 'P', focus: 'result'},
    ],
    summary: {needsReply: 1, readyForAcceptance: 1, totalNeedsAction: 2, mineCount: 1, teamCount: 1},
  };
  bobEnv.ui.detail = {
    topic: {id: 't3', projectId: 'proj-p', title: '交办', status: 'draft', docMarkdown: 'x', acceptanceCriteria: '含表头'},
    entries: [], sources: [], rules: [], commands: [], availableDevices: [], canHandoff: true,
    takeoverCandidates: [{userId: 1, name: '甲', isOwner: true, hasOnlineDevice: true}],
    devicePrompt: {code: 'no_available_device', message: '还没开始，请选择执行设备', devices: []},
  };
  bobEnv.ctx.collabRender();
  const inboxHTML = bobEnv.nodes.get('#ctInbox').innerHTML;
  assert.match(inboxHTML, /待答复 1/);
  assert.match(inboxHTML, /待验收 1/);
  assert.match(inboxHTML, /等我处理（1）/);
  assert.match(inboxHTML, /团队可见（1）/);
  assert.match(bobEnv.nodes.get('#ctDevicePicker').innerHTML, /请同事接手/);

  const aliceEnv = makeEnv({user: {id: 1, isPlatformAdmin: true}});
  aliceEnv.ui.detail = {
    topic: {id: 't3', projectId: 'proj-p', title: '交办', status: 'draft', docMarkdown: 'x', acceptanceCriteria: '含表头'},
    entries: [], sources: [], rules: [], commands: [], availableDevices: [{id: 'dev_a', name: '设备 A', status: 'online'}], canHandoff: true,
    takeoverRequest: {id: 'to_1', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲', note: '请帮忙'},
  };
  aliceEnv.ctx.collabRender();
  assert.match(aliceEnv.nodes.get('#ctDevicePicker').innerHTML, /接手并开始/);
});
