import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function harness({canHandoff = true, dropDelayMs = 0} = {}) {
  const nodes = new Map();
  const calls = [];
  const messages = [];
  const storage = new Map();
  const topic = {
    id: 't_p2',
    title: 'P2 取消与排队状态一致性',
    status: 'active',
    docMarkdown: 'goal',
    createdBy: '甲',
    executorDeviceId: 'dev_c',
    executorDeviceName: '独立设备 C',
    activeRound: 1,
    updatedAt: '2026-12-17T10:00:00Z',
    contextVersion: 1,
  };
  const stateRef = {
    detail: {
      topic,
      canHandoff,
      entries: [],
      questions: [{questionId: 'q_1', round: 1, status: 'closed', prompt: '确认表头'}],
      commands: [],
      sources: [],
      rules: [],
      availableDevices: [{id: 'dev_c', name: '独立设备 C', status: 'online', tools: ['codex']}],
      executorDevice: {id: 'dev_c', name: '独立设备 C', status: 'online', tools: ['codex']},
      linkedIssue: {id: 'iss_1', key: 'EXP-1', status: 'cancelled', url: '#iss_1'},
      sheet: {},
      run: {id: 'run_1', round: 1, status: 'cancelled', verdict: 'cancelled', targetDevice: 'dev_c', targetDeviceName: '独立设备 C', updatedAt: '2026-12-17T10:02:00Z'},
      latestRun: {id: 'run_1', round: 1, status: 'cancelled', verdict: 'cancelled', targetDevice: 'dev_c', targetDeviceName: '独立设备 C', updatedAt: '2026-12-17T10:02:00Z'},
    },
  };
  function makeNode(tag = 'div') {
    const el = {
      tag, dataset: {}, elements: {}, style: {}, disabled: false, hidden: false, value: '', _html: '', _text: '',
      classList: {
        _set: new Set(),
        add(c) { this._set.add(c); },
        remove(c) { this._set.delete(c); },
        toggle(c, on) { if (on) this._set.add(c); else this._set.delete(c); },
        contains(c) { return this._set.has(c); },
      },
      setAttribute() {},
      focus() {},
      scrollIntoView() {},
      checkValidity: () => true,
      reportValidity: () => true,
      querySelectorAll: () => [],
      querySelector(sel) {
        if (sel === 'button[data-primary-action="retry"]' && el._html.includes('data-primary-action="retry"')) {
          el._retryBtn ||= makeNode('button');
          return el._retryBtn;
        }
        if (sel === 'button[data-primary-action="switch-device"]' && el._html.includes('data-primary-action="switch-device"')) {
          el._swBtn ||= makeNode('button');
          return el._swBtn;
        }
        return null;
      },
      set innerHTML(v) {
        el._html = v;
        if (!v.includes('data-primary-action="retry"')) el._retryBtn = null;
      },
      get innerHTML() { return el._html; },
      set textContent(v) { el._text = v; },
      get textContent() { return el._text; },
    };
    return el;
  }
  const $ = key => {
    if (!nodes.has(key)) nodes.set(key, makeNode());
    return nodes.get(key);
  };
  nodes.set('#ctTool', {...makeNode('select'), value: 'codex'});
  nodes.set('#ctDoc', {...makeNode('form'), elements: {docMarkdown: makeNode('textarea'), status: makeNode('select')}});
  nodes.set('.ct-pill-status', {...makeNode('span'), _text: '进行中'});
  const context = vm.createContext({
    $, crypto, AbortSignal, CSS: {escape: x => x},
    navigator: {clipboard: {async writeText() {}}},
    state: {currentUser: {id: 2, name: '乙'}},
    document: {},
    fetch: async () => {
      if (dropDelayMs > 0) await new Promise(r => setTimeout(r, dropDelayMs));
      return {ok: false, status: 503, json: async () => ({error: 'queued test'})};
    },
    toast: m => messages.push(m),
    escapeHTML: v => String(v ?? '').replaceAll('<', '&lt;'),
    renderMarkdown: v => v,
    sessionStorage: {getItem: k => storage.get(k), setItem: (k, v) => storage.set(k, v)},
    async api(path, options = {}) {
      if (!options.method) {
        if (path.includes('rstack-summary')) return {recentRuns: []};
        if (path.endsWith('/delivery-sheet')) return stateRef.detail.sheet;
        return stateRef.detail;
      }
      const data = options.body ? JSON.parse(options.body) : {};
      calls.push({method: options.method, path, data});
      if (path.endsWith('/dispatch')) {
        const nextRun = {
          id: 'run_2', round: 2, status: 'queued', verdict: 'queued',
          targetDevice: 'dev_c', targetDeviceName: '独立设备 C',
          updatedAt: '2026-12-17T10:03:00Z',
        };
        const nextTopic = {...topic, activeRound: 2, status: 'active'};
        stateRef.detail.linkedIssue = {id: 'iss_1', key: 'EXP-1', status: 'in_progress', url: '#iss_1'};
        stateRef.detail.run = nextRun;
        stateRef.detail.latestRun = nextRun;
        return {
          ok: true,
          topic: nextTopic,
          run: nextRun,
          linkedIssue: stateRef.detail.linkedIssue,
          targetDeviceId: 'dev_c',
          targetDeviceName: '独立设备 C',
          deviceOnline: true,
        };
      }
      return stateRef.detail;
    },
    apiJSON: async () => ({}),
    afConfirm: async () => true,
    loadProjects: async () => [],
  });
  vm.runInContext(source, context);
  const exports = vm.runInContext('({collabUI, collabProgress, collabRenderProgress, collabStart})', context);
  exports.collabUI.detail = stateRef.detail;
  return {context: exports, nodes, calls, messages, stateRef};
}

test('P2 cancelled shows exact round pill, single restart button, and hides #ctStart', () => {
  const h = harness({canHandoff: true});
  h.context.collabRenderProgress();

  const pill = h.nodes.get('.ct-pill-status');
  assert.equal(pill.textContent, '第 1 轮已取消');
  assert.notEqual(pill.textContent, '进行中');

  const bar = h.nodes.get('#ctProgress');
  assert.equal(bar.dataset.status, '已取消');
  assert.ok(bar.innerHTML.includes('第 1 轮'));
  assert.ok(bar.innerHTML.includes('class="ct-btn-primary" data-primary-action="retry">重新开始</button>'));

  const start = h.nodes.get('#ctStart');
  assert.equal(start.hidden, true);

  // Without permission: zero restart buttons and #ctStart hidden.
  const noPerm = harness({canHandoff: false});
  noPerm.context.collabRenderProgress();
  assert.equal(noPerm.nodes.get('#ctStart').hidden, true);
  assert.ok(!noPerm.nodes.get('#ctProgress').innerHTML.includes('data-primary-action="retry"'));
});

test('P2 restart transitions immediately to queued with zero second dispatch and no stale cancelled', async () => {
  const h = harness({canHandoff: true, dropDelayMs: 10});
  h.context.collabRenderProgress();
  const bar = h.nodes.get('#ctProgress');
  const retryBtn = bar.querySelector('button[data-primary-action="retry"]');
  assert.ok(retryBtn);

  // Trigger retry and also attempt duplicate programmatic collabStart immediately while queued/in-flight.
  const p1 = retryBtn.onclick();
  await h.context.collabStart(h.stateRef.detail.topic);
  await p1;
  // Calling collabStart again after /drop returns while queued must also emit zero extra /dispatch calls.
  await h.context.collabStart(h.stateRef.detail.topic);

  const dispatches = h.calls.filter(c => c.path.endsWith('/dispatch'));
  assert.equal(dispatches.length, 1, `expected strictly 1 dispatch, got ${dispatches.length}`);

  assert.equal(bar.dataset.status, '等待执行设备');
  assert.ok(bar.innerHTML.includes('第 2 轮已排队，可以关页'));
  assert.ok(!bar.innerHTML.includes('（cancelled）'), `stale cancelled leaked in metaParts: ${bar.innerHTML}`);
  assert.ok(bar.innerHTML.includes('（in_progress）'));
  assert.ok(!bar.innerHTML.includes('data-primary-action="retry"'));

  const start = h.nodes.get('#ctStart');
  assert.equal(start.hidden, true);
  assert.equal(start.disabled, true);
  assert.equal(h.nodes.get('.ct-pill-status').textContent, '第 2 轮已排队');
});

test('P2 queued preserves offline switch entry and unassigned device picker', async () => {
  const h = harness({canHandoff: true});
  h.stateRef.detail.run = {
    id: 'run_2', round: 2, status: 'queued', verdict: 'queued',
    targetDevice: 'dev_c', targetDeviceName: '独立设备 C',
  };
  h.stateRef.detail.latestRun = h.stateRef.detail.run;
  h.stateRef.detail.executorDevice = {id: 'dev_c', name: '独立设备 C', status: 'offline', tools: ['codex']};
  h.stateRef.detail.availableDevices = [
    {id: 'dev_c', name: '独立设备 C', status: 'offline', tools: ['codex']},
    {id: 'dev_d', name: '设备 D', status: 'online', tools: ['codex']},
  ];
  h.context.collabUI.detail = h.stateRef.detail;
  const pOffline = h.context.collabProgress(h.stateRef.detail);
  assert.equal(pOffline.offlineSwitch, true);
  assert.equal(pOffline.primaryAction, '切换设备');
  assert.equal(pOffline.isQueued, false);

  // Unassigned queued run (no targetDeviceId yet) allows starting with device selection.
  h.stateRef.detail.topic.executorDeviceId = '';
  h.stateRef.detail.run = {id: 'run_2', round: 2, status: 'queued', verdict: 'queued'};
  h.stateRef.detail.latestRun = h.stateRef.detail.run;
  h.context.collabUI.detail = h.stateRef.detail;
  const pNoDev = h.context.collabProgress(h.stateRef.detail);
  assert.equal(pNoDev.isQueued, false);
  assert.equal(pNoDev.primaryAction, '选择设备');
  h.context.collabRenderProgress();
  assert.equal(h.nodes.get('#ctStart').hidden, false);
});
