import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({href = 'http://localhost:8095/#/collab', hash = '#/collab', user = {id: 3, loginName: 'carol', name: '丙', isPlatformAdmin: false}, apiHandler, confirmResult = true} = {}) {
  const nodes = new Map();
  const toasts = [];
  const confirms = [];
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
    querySelector(sel) { return this._children.get(sel) || null; },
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
    location: {href, hash, origin: 'http://localhost:8095', pathname: '/'},
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: () => null, setItem() {}},
    sessionStorage: {getItem: () => null, setItem() {}},
    renderProjectSwitcher() {},
    state: {
      projectFilter: 'proj-p',
      currentUser: user,
      data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]},
    },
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

test('P0-01: peer sees initiator wait copy; force takeover sends handoffId/expectedRound; 409 handoff_in_progress refreshes', async () => {
  const {ctx, ui, nodes, calls, toasts} = makeEnv({
    user: {id: 3, loginName: 'carol', name: '丙', isPlatformAdmin: false},
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/handoff')) {
        const body = JSON.parse(opts.body);
        if (!body.forceImmediate) {
          const err = new Error('甲 已发起转交，正在等原电脑停止，无需操作');
          err.code = 'handoff_in_progress';
          throw err;
        }
        return {ok: true, device: {name: '备用机'}};
      }
      return {topic: {id: 'ct_1', activeRound: 2, executorDeviceId: 'dev_bak'}, entries: [], sources: [], commands: [], availableDevices: [], canHandoff: true, latestRun: {id: 'r1', status: 'running', targetDevice: 'dev_bak', round: 2}};
    },
  });
  ui.detail = {
    topic: {id: 'ct_1', projectId: 'proj-p', title: '双人换机', status: 'active', activeRound: 2, docMarkdown: '', executorDeviceId: 'dev_bak'},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true, canUndoHandoff: true,
    handoffStopState: 'stopping', handoffId: 'cmd_cancel_1', handoffInitiatedBy: '甲',
    run: {id: 'r1', status: 'stopping_old_device', targetDevice: 'dev_bak', round: 2},
  };
  ctx.collabRender();
  assert.match(nodes.get('#ctProgress').innerHTML, /甲 已发起转交，正在等原电脑停止，无需操作/);

  ui.detail.handoffStopState = 'stop_unconfirmed';
  ui.detail.run.status = 'stop_unconfirmed';
  ctx.collabRender();
  const picker = nodes.get('#ctDevicePicker');
  assert.match(picker.innerHTML, /甲 已发起转交，暂未确认原电脑停止/);
  assert.match(nodes.get('#ctProgress').innerHTML, /甲 已发起转交，暂未确认原电脑停止/);
  assert.doesNotMatch(nodes.get('#ctProgress').innerHTML, /需要你补充/);
  assert.doesNotMatch(nodes.get('#ctProgress').innerHTML, /无需操作/);
  assert.doesNotMatch(nodes.get('#ctProgress').innerHTML, /确认接管/);
  await picker.querySelector('#ctForceTakeover').onclick();
  const forceCall = calls.find(c => c.method === 'POST' && c.url.endsWith('/handoff'));
  assert.equal(forceCall.body.handoffId, 'cmd_cancel_1');
  assert.equal(forceCall.body.expectedRound, 2);

  // Ordinary handoff from stale offline-running tab hitting 409 handoff_in_progress clears prompt, refreshes, and toasts.
  ui.detail.handoffStopState = '';
  ui.detail.run.status = 'running';
  ui.detail.devicePrompt = {code: 'executor_offline', message: '离线', handoff: true, devices: [{id: 'dev_c', name: 'C'}]};
  ctx.collabRenderProgress();
  await picker.querySelector('#ctDeviceConfirm').onclick();
  assert.equal(ui.detail.devicePrompt, null);
  assert.ok(toasts.some(t => t.includes('已发起转交')));
});

test('P0-04: sender sees #ctTakeoverSentNote when privateNote returned; third-party without privateNote does not', () => {
  const sender = makeEnv({user: {id: 2, loginName: 'bob', name: '乙', isPlatformAdmin: false}});
  sender.ui.detail = {
    topic: {id: 'ct_4', projectId: 'proj-p', title: '留言', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    takeoverRequest: {id: 'to_4', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲', privateNote: '私密123'},
  };
  sender.ctx.collabRender();
  assert.match(sender.nodes.get('#ctDevicePicker').innerHTML, /ctTakeoverSentNote/);
  assert.match(sender.nodes.get('#ctDevicePicker').innerHTML, /私密123/);

  const peer = makeEnv({user: {id: 3, loginName: 'carol', name: '丙', isPlatformAdmin: false}});
  peer.ui.detail = {
    topic: {id: 'ct_4', projectId: 'proj-p', title: '留言', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    takeoverRequest: {id: 'to_4', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲'},
  };
  peer.ctx.collabRender();
  assert.doesNotMatch(peer.nodes.get('#ctDevicePicker').innerHTML, /ctTakeoverSentNote/);
  assert.equal(peer.nodes.get('#ctDevicePicker').hidden, true);
});

test('P1-06: explicit codex passes toolExplicit, preselects recipient #ctTool, confirms tool switch; implicit leaves toolExplicit false', async () => {
  const reqEnv = makeEnv({
    user: {id: 2, loginName: 'bob', name: '乙', isPlatformAdmin: false},
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/request-takeover')) return {ok: true, takeoverRequest: {id: 'to_6', assigneeName: '甲'}};
      return {topic: {id: 'ct_6', projectId: 'proj-p', title: '工具', status: 'draft', docMarkdown: ''}, entries: [], sources: [], commands: [], availableDevices: [], canHandoff: true, takeoverCandidates: [{userId: 1, name: '甲', isOwner: true, hasOnlineDevice: true}]};
    },
  });
  reqEnv.ui.detail = {
    topic: {id: 'ct_6', projectId: 'proj-p', title: '工具', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [], canHandoff: true,
    takeoverCandidates: [{userId: 1, name: '甲', isOwner: true, hasOnlineDevice: true}],
    devicePrompt: {code: 'no_available_device', message: '无设备', devices: []},
  };
  reqEnv.ctx.collabRender();
  // Implicit submit -> toolExplicit false.
  await reqEnv.nodes.get('#ctDevicePicker').querySelector('#ctRequestTakeover').onclick();
  const imp = reqEnv.calls.find(c => c.url.endsWith('/request-takeover'));
  assert.equal(imp.body.toolExplicit, false);

  // Explicit codex selection -> toolExplicit true, requestedTool codex.
  reqEnv.ui.detail.devicePrompt = {code: 'no_available_device', message: '无设备', devices: []};
  reqEnv.ctx.collabRenderProgress();
  reqEnv.nodes.get('#ctTool').value = 'codex';
  reqEnv.ui.tool = 'codex';
  reqEnv.ui.toolExplicit = true;
  await reqEnv.nodes.get('#ctDevicePicker').querySelector('#ctRequestTakeover').onclick();
  const exp = reqEnv.calls.filter(c => c.url.endsWith('/request-takeover')).at(-1);
  assert.equal(exp.body.toolExplicit, true);
  assert.equal(exp.body.requestedTool, 'codex');

  // Recipient sees #ctTool preselected to codex and explicit label; switching away prompts confirm.
  const accEnv = makeEnv({
    user: {id: 1, loginName: 'alice', name: '甲', isPlatformAdmin: true},
    confirmResult: false,
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/accept-takeover')) return {ok: true, targetDeviceName: '甲双工具'};
      return {topic: {id: 'ct_6', projectId: 'proj-p', title: '工具', status: 'draft', docMarkdown: ''}, entries: [], sources: [], commands: [], availableDevices: [], canHandoff: true, takeoverCandidates: [{userId: 1, name: '甲', isOwner: true, hasOnlineDevice: true}]};
    },
  });
  accEnv.ui.detail = {
    topic: {id: 'ct_6', projectId: 'proj-p', title: '工具', status: 'draft', docMarkdown: ''},
    entries: [], sources: [], rules: [], availableDevices: [{id: 'dev_a', name: '甲双工具', tools: ['claude', 'codex']}],
    canHandoff: true,
    takeoverRequest: {id: 'to_6', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲', requestedTool: 'codex', toolExplicit: true},
  };
  accEnv.ctx.collabRender();
  assert.equal(accEnv.nodes.get('#ctTool').value, 'codex');
  assert.match(accEnv.nodes.get('#ctDevicePicker').innerHTML, /发起人指定工具：.*Codex/);

  // Attempt switching to claude with confirm=false -> no POST sent.
  accEnv.nodes.get('#ctTool').value = 'claude';
  accEnv.ui.tool = 'claude';
  accEnv.ui.toolExplicit = true;
  await accEnv.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
  assert.equal(accEnv.confirms.length, 1);
  assert.equal(accEnv.calls.filter(c => c.url.endsWith('/accept-takeover')).length, 0);

  // Confirm=true -> POST sent with confirmToolSwitch: true.
  accEnv.setConfirm(true);
  await accEnv.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
  const swCall = accEnv.calls.find(c => c.url.endsWith('/accept-takeover'));
  assert.equal(swCall.body.tool, 'claude');
  assert.equal(swCall.body.confirmToolSwitch, true);
});
