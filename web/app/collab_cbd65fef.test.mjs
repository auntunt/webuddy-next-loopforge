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
  const exports = vm.runInContext('({collabUI, collabStageHomeDraft, collabReadHomeDraft, collabDeriveDraftTitle, collabRender, collabProgress, collabRenderProgress, collabRefreshCards, collabSyncServerTopic})', ctx);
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


test('P2-A: collaborator sees 等 甲 确认 and hides proxy prompt after reply; accepted V2 renders 验收记录', () => {
  const {exports, nodes} = makeEnv({
    user: {id: 2, loginName: 'bob', chineseName: '乙'},
    detail: {
      topic: {id: 'ct_p2a', title: '订单导出', projectId: 'proj-p', status: 'active', activeRound: 1, updatedBy: 'alice', createdBy: 'alice', updatedAt: '2026-12-18T00:00:00Z', contextVersion: 1},
      entries: [],
      sources: [],
      commands: [],
      questions: [{questionId: 'q1', round: 1, prompt: '是否保留表头？', assignee: 'alice', assigneeUserId: 1, forMe: false, status: 'open'}],
      availableDevices: [],
    },
  });
  const p = exports.collabProgress({
    topic: {id: 'ct_p2a', status: 'active', activeRound: 1, updatedBy: 'alice', createdBy: 'alice'},
    entries: [],
    questions: [{questionId: 'q1', round: 1, prompt: '是否保留表头？', assignee: 'alice', assigneeUserId: 1, forMe: false, status: 'open'}],
    commands: [],
  });
  assert.equal(p.status, '等 alice 确认');
  assert.equal(p.primaryAction, '代答并继续');
  assert.doesNotMatch(nodes.get('#ctQuestions')._html, /需要你决定|需要你补充/);
  assert.match(nodes.get('#ctQuestions')._html, /等 alice 确认（你可代答）/);

  // Once replied: NEVER render "你也可直接代答并继续"
  const envReplied = makeEnv({
    user: {id: 3, loginName: 'carol', chineseName: '丙'},
    detail: {
      topic: {id: 'ct_p2a2', title: '订单导出', projectId: 'proj-p', status: 'active', activeRound: 1, updatedBy: 'alice', createdBy: 'alice', updatedAt: '2026-12-18T00:00:00Z', contextVersion: 1},
      entries: [],
      sources: [],
      commands: [],
      questions: [{questionId: 'q1', round: 1, prompt: '是否保留表头？', assignee: 'alice', assigneeUserId: 1, forMe: false, status: 'replied', reply: '保留', repliedBy: 'bob'}],
      availableDevices: [],
    },
  });
  assert.doesNotMatch(envReplied.nodes.get('#ctQuestions')._html, /你也可直接代答并继续/);
  assert.match(envReplied.nodes.get('#ctQuestions')._html, /已由 bob 回答 · 等待执行设备接收/);

  // Accepted V2 receipt (topic resolved, no next stage) uses <h3>验收记录</h3>, NOT <h3>需要你看</h3>
  const envAccepted = makeEnv({
    user: {id: 1, loginName: 'alice', chineseName: '甲'},
    detail: {
      topic: {id: 'ct_p2a3', title: '订单导出', projectId: 'proj-p', status: 'resolved', activeRound: 2, updatedBy: 'alice', createdBy: 'alice', updatedAt: '2026-12-18T00:00:00Z', contextVersion: 2},
      entries: [],
      sources: [],
      commands: [],
      questions: [],
      sheet: {
        deliveryStage: 'business_accepted',
        nextGap: 'V2 已完成业务验收并结束交付',
        currentCandidate: {id: 'dc2', versionLabel: 'V2', latestStage: 'business_accepted', verificationStatus: 'passed', evidenceSummary: '全部通过'},
      },
      availableDevices: [],
    },
  });
  assert.match(envAccepted.nodes.get('#ctResult')._html, /<h3>验收记录<\/h3>/);
  assert.doesNotMatch(envAccepted.nodes.get('#ctResult')._html, /<h3>需要你看<\/h3>/);
});

test('P2-B: offline queued task blocks #ctStart and suppresses duplicate #ctProgress button when switchable', async () => {
  // 1. Offline without backup device -> #ctStart blocked, 等原电脑恢复，已保存
  const envNoAlt = makeEnv({
    detail: {
      topic: {id: 'ct_off1', title: '离线排队', projectId: 'proj-p', status: 'active', activeRound: 1, executorDeviceId: 'dev_a', executorDeviceName: '甲的 Mac', updatedAt: '2026-12-18T00:00:00Z', contextVersion: 1},
      entries: [],
      sources: [],
      commands: [{id: 'cmd1', kind: 'start', status: 'queued', targetDeviceId: 'dev_a', targetRound: 1}],
      questions: [],
      run: {id: 'run1', round: 1, status: 'queued_for_device', targetDevice: 'dev_a', targetDeviceName: '甲的 Mac'},
      executorDevice: {id: 'dev_a', name: '甲的 Mac', status: 'offline'},
      availableDevices: [],
      canHandoff: true,
    },
  });
  assert.equal(envNoAlt.nodes.get('#ctStart').hidden, true);
  assert.equal(envNoAlt.nodes.get('#ctStart').dataset.queuedBlocked, '1');
  assert.match(envNoAlt.nodes.get('#ctProgress')._html, /等原电脑恢复，已保存/);
  await envNoAlt.nodes.get('#ctStart').onclick();
  assert.equal(envNoAlt.apiCalls.length, 0, 'offline queued task must block duplicate /dispatch');

  // 2. Offline WITH switchable backup device -> single 转交并继续 button (NO duplicate 切换设备 button in #ctProgress)
  const envWithAlt = makeEnv({
    detail: {
      topic: {id: 'ct_off2', title: '离线转交', projectId: 'proj-p', status: 'active', activeRound: 1, executorDeviceId: 'dev_a', executorDeviceName: '甲的 Mac', updatedAt: '2026-12-18T00:00:00Z', contextVersion: 1},
      entries: [],
      sources: [],
      commands: [{id: 'cmd1', kind: 'start', status: 'queued', targetDeviceId: 'dev_a', targetRound: 1}],
      questions: [],
      run: {id: 'run1', round: 1, status: 'queued', targetDevice: 'dev_a', targetDeviceName: '甲的 Mac'},
      executorDevice: {id: 'dev_a', name: '甲的 Mac', status: 'offline'},
      availableDevices: [{id: 'dev_b', name: '备用 Mac', status: 'online', tools: ['codex']}],
      canHandoff: true,
    },
  });
  assert.doesNotMatch(envWithAlt.nodes.get('#ctProgress')._html, /data-primary-action="switch-device"/);
  assert.match(envWithAlt.nodes.get('#ctDevicePicker')._html, /转交并继续/);
});

test('P2-C: delayed round-1 cancelled poll does not revert round-2 queued state', async () => {
  const {exports, nodes} = makeEnv({
    detail: {
      topic: {id: 'ct_lag', title: '防回退', projectId: 'proj-p', status: 'active', activeRound: 2, executorDeviceId: 'dev_a', executorDeviceName: '甲的 Mac', updatedAt: '2026-12-18T00:05:00Z', contextVersion: 2},
      entries: [],
      sources: [],
      commands: [{id: 'cmd2', kind: 'start', status: 'queued', targetDeviceId: 'dev_a', targetRound: 2}],
      questions: [],
      run: {id: 'run2', round: 2, status: 'queued', targetDevice: 'dev_a', targetDeviceName: '甲的 Mac'},
      availableDevices: [{id: 'dev_a', name: '甲的 Mac', status: 'online'}],
    },
    apiOverride: async (m, p) => {
      if (m === 'GET' && String(p).startsWith('/api/collab/topics/ct_lag')) {
        return {
          topic: {id: 'ct_lag', title: '防回退', projectId: 'proj-p', status: 'active', activeRound: 1, executorDeviceId: 'dev_a', executorDeviceName: '甲的 Mac', updatedAt: '2026-12-18T00:01:00Z', contextVersion: 1},
          entries: [],
          sources: [],
          commands: [],
          questions: [],
          run: {id: 'run1', round: 1, status: 'cancelled', summary: '第 1 轮已取消'},
        };
      }
      return {};
    },
  });
  exports.collabUI.stopPoll = () => {};
  const outcome = await exports.collabRefreshCards('ct_lag', true);
  assert.equal(outcome, 'stale');
  assert.equal(nodes.get('#ctStart').hidden, true);
  assert.match(nodes.get('#ctProgress')._html, /第 2 轮已排队/);
});
