import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');
const submit = {preventDefault() {}};

function makeEnv(opts = {}) {
  const storage = opts.storage || new Map();
  const nodes = new Map();
  const apiCalls = [];
  const fetchCalls = [];
  const messages = [];
  const tabs = ['doc', 'swipe'].map(centerTab => ({dataset: {centerTab}, classList: {toggle() {}}}));
  const projects = opts.projects || [{id: 'proj-p', name: 'P', defaultRepositoryId: 'repo-p'}];
  let topic = opts.topic || {
    id: 'ct_1',
    slug: 'ct_1',
    projectId: 'proj-p',
    repositoryId: 'repo-p',
    title: '支持批量导出',
    status: 'draft',
    docMarkdown: '全部导出',
    baseBranch: 'main',
    headCommitSha: 'abc1234',
    updatedAt: '2026-12-15T01:00:00.000Z',
    contextVersion: 1,
  };
  let entries = opts.entries ? structuredClone(opts.entries) : [];
  let sources = opts.sources ? structuredClone(opts.sources) : [];
  let sheet = opts.sheet ? structuredClone(opts.sheet) : {candidates: [], acceptanceReceipts: [], deliveryStage: 'not_started'};
  let summary = opts.summary ? structuredClone(opts.summary) : {recentRuns: []};
  let rules = opts.rules ? structuredClone(opts.rules) : [];
  let commands = opts.commands ? structuredClone(opts.commands) : [];
  let topics = opts.topics ? structuredClone(opts.topics) : [topic];

  function makeNode() {
    const children = new Map();
    const n = {
      dataset: {},
      elements: {},
      classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
      hidden: false,
      disabled: false,
      readOnly: false,
      value: '',
      textContent: '',
      _html: '',
      get innerHTML() { return this._html; },
      set innerHTML(v) {
        this._html = String(v ?? '');
        children.clear();
        // Parse minimal data-* buttons/disabled state for assertions.
        for (const m of this._html.matchAll(/<button\b([^>]*)>([\s\S]*?)<\/button>/g)) {
          const attrs = m[1], label = m[2].replace(/<[^>]+>/g, '').trim();
          const btn = makeNode();
          btn.disabled = /\bdisabled\b/.test(attrs);
          btn.textContent = label;
          for (const dm of attrs.matchAll(/data-([a-z-]+)(?:="([^"]*)")?/g)) {
            const camel = dm[1].replace(/-([a-z])/g, (_, c) => c.toUpperCase());
            btn.dataset[camel] = dm[2] ?? '';
            children.set(`[data-${dm[1]}]`, btn);
          }
          if (!children.has('button')) children.set('button', btn);
        }
        for (const m of this._html.matchAll(/<form\b[^>]*data-reply-form="([^"]*)"[^>]*>/g)) {
          const f = makeForm({reply: ''});
          f.dataset.replyForm = m[1];
          children.set(`[data-reply-form="${m[1]}"]`, f);
          children.set('form', f);
        }
      },
      querySelectorAll(sel) {
        const out = [];
        for (const [k, v] of children.entries()) {
          if (k === sel || (sel === '[data-reply-form]' && k.startsWith('[data-reply-form='))) out.push(v);
        }
        return out;
      },
      querySelector(sel) {
        if (!children.has(sel)) children.set(sel, makeNode());
        return children.get(sel);
      },
      contains: () => false,
      checkValidity: () => true,
      reportValidity: () => true,
      focus() { this.focused = true; },
      scrollIntoView() {},
      select() {},
      reset() {
        for (const el of Object.values(this.elements)) el.value = '';
        if (this.elements.kind) this.elements.kind.value = 'comment';
      },
    };
    return n;
  }

  function makeForm(fields) {
    const f = makeNode();
    f.elements = Object.fromEntries(Object.entries(fields).map(([k, v]) => {
      const el = makeNode();
      el.value = v;
      return [k, el];
    }));
    return f;
  }

  const root = {
    querySelectorAll: key => key === '[data-center-tab]' ? tabs : [],
    _html: '',
    get innerHTML() { return this._html; },
    set innerHTML(html) {
      this._html = html;
      nodes.clear();
      nodes.set('.ct-pill-status', makeNode());
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode());
      const cur = ui?.detail?.topic || topic;
      nodes.set('#ctNew', makeForm({title: '', projectId: ''}));
      nodes.set('#ctDoc', makeForm({
        title: cur.title,
        status: cur.status,
        docMarkdown: cur.docMarkdown,
        baseBranch: cur.baseBranch || '',
        headCommitSha: cur.headCommitSha || '',
        repositoryId: cur.repositoryId || '',
        metricsJson: cur.metricsJson || '',
      }));
      nodes.set('#ctMarkdown', nodes.get('#ctDoc').elements.docMarkdown);
      nodes.set('#ctEntry', makeForm({bodyMarkdown: '', kind: 'comment', stance: '', summary: '', agentName: '', commitSha: cur.headCommitSha || '', sessionTranscript: ''}));
      nodes.set('#ctFollow', makeForm({text: ''}));
    },
  };

  const $ = key => {
    if (key === '#collabRoot') return root;
    if (key === '#collabView') return {classList: {contains: () => false}};
    return nodes.get(key);
  };

  const context = vm.createContext({
    $,
    crypto,
    AbortSignal,
    URL,
    CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#/collab'},
    history: {pushState() {}, replaceState() {}},
    state: {
      projectFilter: opts.projectFilter ?? 'proj-p',
      data: {projects},
      currentUser: opts.currentUser || {id: 1, loginName: 'alice', chineseName: '甲'},
    },
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1,
    clearInterval() {},
    MutationObserver: class { observe() {} disconnect() {} },
    toast: m => messages.push(m),
    afConfirm: async () => true,
    escapeHTML: v => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: v => String(v ?? ''),
    sessionStorage: {getItem: k => storage.get(k), setItem: (k, v) => storage.set(k, v)},
    FormData: class extends Map {
      constructor(f) { super(Object.entries(f.elements).map(([k, x]) => [k, x.value])); }
    },
    async api(path, options = {}) {
      const method = (options.method || 'GET').toUpperCase();
      const body = options.body ? JSON.parse(options.body) : null;
      apiCalls.push({method, path, body});
      if (opts.apiOverride) {
        const res = await opts.apiOverride(method, path, body);
        if (res !== undefined) return res;
      }
      if (method === 'GET') {
        if (path.startsWith('/api/collab/topics?')) return structuredClone(topics);
        if (path.endsWith('/delivery-sheet')) return structuredClone(sheet);
        if (path.includes('/rstack-summary')) return structuredClone(summary);
        if (path.endsWith('/rules')) return {ok: true, rules: structuredClone(rules), conflicts: []};
        if (path.startsWith('/api/collab/topics/')) {
          return {
            topic: structuredClone(topic),
            entries: structuredClone(entries),
            sources: structuredClone(sources),
            commands: structuredClone(commands),
            rules: structuredClone(rules),
          };
        }
      }
      if (method === 'POST' && path === '/api/collab/topics') {
        const created = {...topic, id: 'ct_new', slug: 'ct_new', title: body.title, projectId: body.projectId || '', status: 'draft'};
        topics.push(created);
        return created;
      }
      if (method === 'PUT' && path.startsWith('/api/collab/topics/')) {
        if (body.expectedUpdatedAt && body.expectedUpdatedAt !== topic.updatedAt) {
          throw new Error('文档已被其他协作者更新，请刷新后再保存');
        }
        topic = {...topic, ...body, updatedAt: '2026-12-15T01:05:00.000Z', contextVersion: (topic.contextVersion || 1) + 1};
        return structuredClone(topic);
      }
      if (method === 'POST' && path.endsWith('/entries')) {
        const created = {id: 'ce_' + (entries.length + 1), createdAt: '2026-12-15T02:00:00.000Z', ...body};
        entries.push(created);
        return created;
      }
      if (method === 'POST' && path.endsWith('/accept')) {
        return {id: 'ar_1', ...body};
      }
      if (method === 'POST' && path.endsWith('/candidates')) {
        return {id: 'dc_new', ...body};
      }
      if (method === 'POST' && path.endsWith('/dispatch')) {
        const decisions = entries.filter(e => e.stance === 'decision').map(e => e.bodyMarkdown || e.summary);
        const ruleBlock = rules.map(r => `- [${r.id}@v${r.version} | ${r.scope || 'project'}] ${r.title}：${r.content}`).join('\n');
        const promptMarkdown = [
          `# 协作议题：${topic.title}`,
          topic.docMarkdown,
          decisions.length ? '## 最新决议\n' + decisions.join('\n') : '',
          ruleBlock ? '## 本次生效的已批准规则\n' + ruleBlock : '',
        ].filter(Boolean).join('\n\n');
        const cmd = {id: 'cmd_1', kind: 'start', status: 'queued', requestId: body.requestId};
        const run = {id: 'cdr_1', round: 1, status: 'queued', contextVersion: topic.contextVersion, ruleRefs: rules};
        commands.push(cmd);
        summary.recentRuns.unshift(run);
        return {ok: true, run, command: cmd, contextVersion: topic.contextVersion, ruleRefs: rules, promptMarkdown, deviceOnline: false};
      }
      if (method === 'POST' && path.endsWith('/follow-up')) {
        const cmd = {id: 'cmd_fu', kind: 'continue', status: 'queued', requestId: body.requestId, targetDeviceId: 'dev_a', payloadMarkdown: body.feedback};
        commands.push(cmd);
        if (body.candidateId && sheet.currentCandidate?.id === body.candidateId) {
          sheet.currentCandidate.latestStage = 'returned';
          sheet.deliveryStage = 'returned';
        }
        return {ok: true, command: cmd, targetDeviceId: 'dev_a', targetDeviceName: '设备 A', deviceOnline: false, deliveryState: 'waiting_device_ack'};
      }
      if (method === 'POST' && path.includes('/questions/') && path.endsWith('/reply')) {
        const cmd = {id: 'cmd_reply', kind: 'reply', status: 'queued', requestId: body.requestId};
        commands.push(cmd);
        return {ok: true, command: cmd, deliveryState: 'waiting_device_ack', deviceOnline: false};
      }
      if (method === 'POST' && path.endsWith('/rules/promote')) {
        const src = entries.find(e => e.id === body.sourceEntryId);
        return {ok: true, item: {id: 'skb_1', version: 1, content: src?.bodyMarkdown || body.content, sourceEntryId: body.sourceEntryId}};
      }
      if (method === 'POST' && path === '/api/webuddy/kb/shared') {
        return {ok: true, item: {id: 'skb_raw', ...body}};
      }
      return {ok: true};
    },
    async fetch(url, options = {}) {
      const body = options.body ? JSON.parse(options.body) : null;
      fetchCalls.push({url, method: options.method || 'GET', body});
      if (opts.fetchOverride) return opts.fetchOverride(url, options, body);
      throw new TypeError('offline');
    },
  });

  const ui = vm.runInContext(source + '\ncollabUI', context);
  return {
    context, ui, $, root, apiCalls, fetchCalls, messages, storage,
    setServerTopic(next) { topic = next; },
    getServerTopic() { return topic; },
    setServerEntries(next) { entries = next; },
    setServerSheet(next) { sheet = next; },
    setServerSummary(next) { summary = next; },
    setServerRules(next) { rules = next; },
    setServerCommands(next) { commands = next; },
  };
}

test('Control 1: author saves own edit before start and sends updated text', async () => {
  const env = makeEnv({
    fetchOverride: async (url) => {
      if (url.endsWith('/drop')) return {ok: true, json: async () => ({ok: true, woke: true, loop: {id: 'loop_1', status: 'queued'}})};
      return {ok: true, json: async () => ({ok: true})};
    },
  });
  await env.context.loadCollabView();
  env.$('#ctDoc').elements.docMarkdown.value = '只导出已核验结果（本人修改）';
  env.$('#ctDoc').oninput();
  await env.$('#ctStart').onclick();
  const put = env.apiCalls.find(c => c.method === 'PUT' && c.path === '/api/collab/topics/ct_1');
  assert.ok(put, 'should save dirty doc draft');
  assert.equal(put.body.docMarkdown, '只导出已核验结果（本人修改）');
  const drop = env.fetchCalls.find(c => c.url.endsWith('/drop'));
  assert.ok(drop, 'should send drop to local Companion');
  assert.match(drop.body.promptMarkdown, /只导出已核验结果（本人修改）/);
});

test('Control 2: follow-up on existing candidate records return and feedback', async () => {
  const env = makeEnv({
    sheet: {
      deliveryStage: 'tech_ready',
      currentCandidate: {id: 'dc_1', versionLabel: 'V1', verificationStatus: 'passed', isCurrent: true, createdAt: '2026-12-15T02:00:00Z'},
    },
    fetchOverride: async () => { throw new TypeError('offline'); },
  });
  await env.context.loadCollabView();
  env.$('#ctResult').querySelector('[data-follow]').onclick();
  const form = env.$('#ctFollow');
  form.elements.text.value = '请补充空表测试';
  form.oninput();
  await form.onsubmit(submit);
  const posted = env.apiCalls.some(c =>
    (c.method === 'POST' && c.path.endsWith('/follow-up') && c.body.feedback === '请补充空表测试') ||
    (c.method === 'POST' && c.path.endsWith('/accept') && c.body.stage === 'returned')
  );
  assert.ok(posted, 'must persist return feedback to shared server');
});

test('R1: creating a collab topic inherits globally selected project P instead of empty projectId', async () => {
  const env = makeEnv({
    projectFilter: 'proj-p',
    projects: [{id: 'proj-p', name: 'P', defaultRepositoryId: 'repo-p'}],
    topics: [],
  });
  await env.context.loadCollabView();
  const form = env.$('#ctNew');
  form.elements.title.value = '支持批量导出';
  await form.onsubmit({preventDefault() {}, currentTarget: form});
  const create = env.apiCalls.find(c => c.method === 'POST' && c.path === '/api/collab/topics');
  assert.ok(create, 'expected POST /api/collab/topics');
  assert.equal(create.body.projectId, 'proj-p', 'R1: projectId must inherit global project P');
});

test('R2: after collaborator saves V2 doc and decision, start without local draft must NOT mix V1 doc with V2 decision', async () => {
  const env = makeEnv({
    fetchOverride: async (url) => {
      if (url.endsWith('/drop')) return {ok: true, json: async () => ({ok: true, woke: true, loop: {id: 'loop_1', status: 'queued'}})};
      return {ok: true, json: async () => ({ok: true})};
    },
  });
  await env.context.loadCollabView();
  assert.equal(env.ui.detail.topic.docMarkdown, '全部导出');
  // Collaborator B updates doc to V2 and posts decision.
  env.setServerTopic({
    ...env.getServerTopic(),
    docMarkdown: '只导出已核验结果',
    updatedAt: '2026-12-15T01:10:00.000Z',
    contextVersion: 2,
  });
  env.setServerEntries([{
    id: 'ce_dec',
    kind: 'comment',
    stance: 'decision',
    summary: '拍板',
    bodyMarkdown: '按第二版执行',
    createdAt: '2026-12-15T01:10:01.000Z',
  }]);
  await env.context.collabRefreshCards('ct_1', false);
  await env.$('#ctStart').onclick();
  const drop = env.fetchCalls.find(c => c.url.endsWith('/drop'));
  assert.ok(drop, 'expected /drop');
  assert.doesNotMatch(drop.body.promptMarkdown, /全部导出/, 'R2: stale V1 doc leaked into dispatch prompt');
  assert.match(drop.body.promptMarkdown, /只导出已核验结果/, 'R2: V2 doc missing from dispatch prompt');
});

test('R3: done local loop with verified fix_receipt does not leave result blank or regress to running on second refresh', async () => {
  const env = makeEnv({
    summary: {recentRuns: [{id: 'cdr_1', instanceId: 'loop_1', verdict: 'running', status: 'running', round: 1, createdAt: '2026-12-15T01:00:00Z'}]},
    entries: [{
      id: 'ce_rcpt',
      kind: 'fix_receipt',
      summary: '第 1 轮验证通过',
      bodyMarkdown: '导出已实现',
      commitSha: 'def5678',
      createdAt: '2026-12-15T01:02:00Z',
      metaJson: JSON.stringify({schemaVersion: 1, runId: 'loop_1', eventId: 'loop:L1:verified', source: 'loop', status: 'review', checks: [{name: '验证命令', status: 'passed'}], files: [{path: 'export.py', change: 'added'}]}),
    }],
    sheet: {deliveryStage: 'not_started', candidates: [], acceptanceReceipts: []},
    fetchOverride: async (url) => {
      if (url.endsWith('/loop')) return {ok: true, json: async () => ({loop: {id: 'loop_1', status: 'done', updatedAt: '2026-12-15T01:02:01Z'}})};
      return {ok: true, json: async () => ({ok: true})};
    },
  });
  await env.context.loadCollabView();
  env.context.collabMarkRunning(env.ui.detail.topic, {id: 'loop_1', status: 'running'});
  await env.context.collabRefreshCards('ct_1', false);
  assert.notEqual(env.$('#ctResult').innerHTML.trim(), '', 'R3: result card must not be blank when fix_receipt arrived');
  // Second refresh after local handoff cleared: must NOT regress to 正在处理.
  await env.context.collabRefreshCards('ct_1', false);
  assert.notEqual(env.$('#ctProgress').dataset.status, '正在处理', 'R3: status must not regress back to 正在处理');
});

test('R4: returned candidate V1 (even if verification passed) must NOT allow clicking accept', async () => {
  const env = makeEnv({
    sheet: {
      deliveryStage: 'returned',
      currentCandidate: {
        id: 'dc_v1',
        versionLabel: 'V1',
        verificationStatus: 'passed',
        latestStage: 'returned',
        isCurrent: true,
        evidenceSummary: '初版通过',
        createdAt: '2026-12-15T01:02:00Z',
      },
    },
  });
  await env.context.loadCollabView();
  const acceptBtn = env.$('#ctResult').querySelector('[data-accept]');
  assert.ok(acceptBtn.disabled, 'R4: returned V1 candidate must have accept button disabled');
});

test('R5: while waiting_human with no candidate, plain decision entry must NOT falsely mark task running; blocking card renders reply-and-continue', async () => {
  const env = makeEnv({
    summary: {recentRuns: [{id: 'cdr_1', instanceId: 'loop_1', status: 'waiting_human', verdict: 'waiting_human', round: 1, createdAt: '2026-12-15T01:00:00Z'}]},
    entries: [{
      id: 'ce_q1',
      kind: 'comment',
      stance: 'question',
      summary: '空结果要保留表头吗？',
      bodyMarkdown: '空结果要保留表头吗？',
      createdAt: '2026-12-15T01:01:00Z',
      metaJson: JSON.stringify({questionId: 'q_1', runId: 'loop_1', round: 1, prompt: '空结果要保留表头吗？', options: ['保留表头', '返回空文件'], status: 'open'}),
    }],
  });
  await env.context.loadCollabView();
  const qBox = env.$('#ctQuestions');
  assert.ok(qBox && /空结果要保留表头吗/.test(qBox.innerHTML), 'R5: blocking question must render independently even with no candidate');
  // Post a plain discussion decision entry (not via reply-and-continue).
  env.$('#ctEntry').elements.stance.value = 'decision';
  env.$('#ctEntry').elements.bodyMarkdown.value = '普通讨论决议：保留表头';
  await env.$('#ctEntry').onsubmit(submit);
  assert.notEqual(env.$('#ctProgress').dataset.status, '正在处理', 'R5: plain decision must NOT falsely mark waiting_human loop as running');
});

test('R6: promoting rule must use saved decision, NOT unsaved opposite draft in editor', async () => {
  const env = makeEnv({
    topic: {
      id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '支持批量导出', status: 'active',
      docMarkdown: '旧草稿正文', updatedAt: '2026-12-15T01:00:00Z', contextVersion: 1,
    },
    entries: [{
      id: 'ce_dec_1', kind: 'comment', stance: 'decision', summary: '导出范围决议',
      bodyMarkdown: '仅导出已核验结果', createdAt: '2026-12-15T01:02:00Z',
    }],
  });
  await env.context.loadCollabView();
  env.$('#ctDoc').elements.docMarkdown.value = '导出全部含未核验数据（未保存草稿）';
  env.$('#ctDoc').oninput();
  await env.$('#ctPromoteRule').onclick();
  const rawKB = env.apiCalls.find(c => c.method === 'POST' && c.path === '/api/webuddy/kb/shared');
  const promote = env.apiCalls.find(c => c.method === 'POST' && c.path.endsWith('/rules/promote'));
  assert.ok(promote || (rawKB && !rawKB.body.content.includes('未保存草稿')), 'R6: must promote saved decision, never unsaved opposite draft');
  if (promote) {
    assert.equal(promote.body.sourceEntryId, 'ce_dec_1');
  }
});

test('R7: next-day topic start includes approved scoped rule body or verifiable rule ref in dispatched prompt', async () => {
  const env = makeEnv({
    topic: {
      id: 'ct_2', slug: 'ct_2', projectId: 'proj-p', repositoryId: 'repo-p',
      title: '再支持定时导出', status: 'draft', docMarkdown: '每天凌晨导出',
      updatedAt: '2026-12-16T01:00:00Z', contextVersion: 1,
    },
    rules: [{id: 'skb_verified', version: 1, scope: 'project', title: '仅导出已核验结果', content: '导出结果必须排除未核验数据'}],
    fetchOverride: async (url) => {
      if (url.endsWith('/drop')) return {ok: true, json: async () => ({ok: true, woke: true, loop: {id: 'loop_2', status: 'queued'}})};
      return {ok: true, json: async () => ({ok: true})};
    },
  });
  await env.context.loadCollabView();
  await env.$('#ctStart').onclick();
  const drop = env.fetchCalls.find(c => c.url.endsWith('/drop'));
  assert.ok(drop, 'expected /drop');
  assert.match(drop.body.promptMarkdown, /skb_verified|仅导出已核验结果/, 'R7: approved rule ref/body must be injected into new task prompt');
});

test('R8: reviewer B whose local Companion lacks a workspace can still submit follow-up to shared server queue', async () => {
  const env = makeEnv({
    currentUser: {id: 2, loginName: 'bob', chineseName: '乙'},
    topic: {
      id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '支持批量导出', status: 'active',
      docMarkdown: '只导出已核验结果', executorDeviceId: 'dev_a', executorDeviceName: '设备 A',
      updatedAt: '2026-12-15T01:00:00Z', contextVersion: 2,
    },
    sheet: {
      deliveryStage: 'tech_ready',
      currentCandidate: {id: 'dc_1', versionLabel: 'V1', verificationStatus: 'passed', isCurrent: true, createdAt: '2026-12-15T01:02:00Z'},
    },
    fetchOverride: async (url) => {
      if (url.includes('/loop/continue')) {
        return {ok: false, status: 400, json: async () => ({error: '缺少本机工作区路径'})};
      }
      return {ok: true, json: async () => ({ok: true})};
    },
  });
  await env.context.loadCollabView();
  env.$('#ctResult').querySelector('[data-follow]').onclick();
  const form = env.$('#ctFollow');
  form.elements.text.value = '请补充空表测试';
  form.oninput();
  await form.onsubmit(submit);
  const queued = env.apiCalls.find(c => c.method === 'POST' && c.path.endsWith('/follow-up'));
  assert.ok(queued, 'R8: reviewer B must submit follow-up to shared server queue without requiring local repo');
  assert.equal(queued.body.feedback, '请补充空表测试');
  assert.equal(env.fetchCalls.filter(c => c.url.includes('/loop/continue')).length, 0, 'R8: must not call reviewer B local /loop/continue first');
});

test('R1b: browsing all projects across multiple projects requires explicit project selection before creating', async () => {
  const env = makeEnv({
    projectFilter: '',
    projects: [{id: 'proj-p', name: 'P'}, {id: 'proj-q', name: 'Q'}],
    topics: [],
  });
  await env.context.loadCollabView();
  assert.ok(env.$('#ctNewProject'), 'must render explicit project selector when ambiguous');
  const form = env.$('#ctNew');
  form.elements.title.value = '未选项目议题';
  form.elements.projectId.value = '';
  await form.onsubmit({preventDefault() {}, currentTarget: form});
  assert.equal(env.apiCalls.filter(c => c.method === 'POST' && c.path === '/api/collab/topics').length, 0);
  assert.match(env.messages.at(-1), /请先选择该议题所属项目/);
  form.elements.projectId.value = 'proj-p';
  await form.onsubmit({preventDefault() {}, currentTarget: form});
  const created = env.apiCalls.find(c => c.method === 'POST' && c.path === '/api/collab/topics');
  assert.equal(created.body.projectId, 'proj-p');
});

test('R2b: dirty doc draft + remote update preserves local draft, shows conflict, and blocks dispatch', async () => {
  const env = makeEnv();
  await env.context.loadCollabView();
  env.$('#ctDoc').elements.docMarkdown.value = '甲本地未保存草稿';
  env.$('#ctDoc').oninput();
  env.setServerTopic({
    ...env.getServerTopic(),
    docMarkdown: '乙已保存新版',
    updatedBy: '乙',
    updatedAt: '2026-12-15T01:20:00.000Z',
    contextVersion: 2,
  });
  await env.context.collabRefreshCards('ct_1', false);
  assert.equal(env.$('#ctDoc').elements.docMarkdown.value, '甲本地未保存草稿');
  assert.ok(env.ui.detail.remoteConflict);
  assert.match(env.$('#ctSync').textContent, /乙/);
  await env.$('#ctStart').onclick();
  assert.equal(env.fetchCalls.filter(c => c.url.endsWith('/drop')).length, 0);
});

test('R4b: accepted V2 on resolved topic displays 已验收完成 and hides #ctStart even with done run', async () => {
  const env = makeEnv({
    topic: {
      id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '支持批量导出', status: 'resolved',
      docMarkdown: '只导出已核验结果', updatedAt: '2026-12-15T01:00:00Z', contextVersion: 2,
    },
    summary: {recentRuns: [{id: 'cdr_2', status: 'done', verdict: 'passed', round: 2, updatedAt: '2026-12-15T02:05:00Z'}]},
    sheet: {
      deliveryStage: 'business_accepted',
      currentCandidate: {id: 'dc_v2', versionLabel: 'V2', verificationStatus: 'passed', latestStage: 'business_accepted', isCurrent: true, createdAt: '2026-12-15T02:00:00Z'},
    },
  });
  await env.context.loadCollabView();
  assert.equal(env.$('#ctProgress').dataset.status, '已验收完成');
  assert.equal(env.$('#ctStart').hidden, true);
});

test('R5b: submitting reply-and-continue stays 已答复，等待执行端接收 until device acks', async () => {
  const env = makeEnv({
    summary: {recentRuns: [{id: 'cdr_1', status: 'waiting_human', verdict: 'waiting_human', round: 1, createdAt: '2026-12-15T01:00:00Z'}]},
    entries: [{
      id: 'ce_q1', kind: 'comment', stance: 'question', summary: '空结果要保留表头吗？',
      bodyMarkdown: '空结果要保留表头吗？', createdAt: '2026-12-15T01:01:00Z',
      metaJson: JSON.stringify({questionId: 'q_1', runId: 'loop_1', round: 1, prompt: '空结果要保留表头吗？', status: 'open'}),
    }],
  });
  const baseOverride = env.context.api;
  env.context.api = async (path, options) => {
    const res = await baseOverride(path, options);
    if (options?.method === 'POST' && path.endsWith('/reply')) {
      env.setServerEntries([{
        id: 'ce_q1', kind: 'comment', stance: 'question', summary: '空结果要保留表头吗？',
        bodyMarkdown: '空结果要保留表头吗？', createdAt: '2026-12-15T01:01:00Z',
        metaJson: JSON.stringify({questionId: 'q_1', runId: 'loop_1', round: 1, prompt: '空结果要保留表头吗？', status: 'replied', reply: '空结果也保留表头'}),
      }]);
    }
    return res;
  };
  await env.context.loadCollabView();
  const replyForm = env.$('#ctQuestions').querySelector('[data-reply-form="q_1"]');
  replyForm.elements.reply.value = '空结果也保留表头';
  await replyForm.onsubmit(submit);
  assert.equal(env.$('#ctProgress').dataset.status, '已答复，等待执行端接收');
  assert.notEqual(env.$('#ctProgress').dataset.status, '正在处理');
});
