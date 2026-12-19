import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv(opts = {}) {
  const storage = opts.storage || new Map();
  const nodes = new Map();
  const apiCalls = [];
  const fetchCalls = [];
  const messages = [];
  let detail = {
    topic: structuredClone(opts.topic || {
      id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '导出任务', status: 'active',
      docMarkdown: '请新建 `result.csv`', baseBranch: 'main', headCommitSha: 'abc1234',
      repositoryId: 'repo-p', updatedAt: '2026-12-15T01:00:00.000Z', contextVersion: 2,
      executorTool: 'claude',
    }),
    entries: structuredClone(opts.entries || []),
    sources: structuredClone(opts.sources || []),
    commands: structuredClone(opts.commands || []),
    rules: structuredClone(opts.rules || []),
    availableDevices: structuredClone(opts.availableDevices || []),
  };
  let sheet = structuredClone(opts.sheet || {candidates: [], acceptanceReceipts: [], deliveryStage: 'not_started'});
  let summary = structuredClone(opts.summary || {recentRuns: []});

  function makeNode() {
    const children = new Map();
    const radios = [];
    return {
      dataset: {}, elements: {}, hidden: false, disabled: false, readOnly: false, checked: false,
      value: '', textContent: '', title: '', _html: '', isConnected: true,
      classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
      get innerHTML() { return this._html; },
      set innerHTML(v) {
        this._html = String(v ?? '');
        children.clear();
        radios.length = 0;
        for (const m of this._html.matchAll(/<button\b([^>]*)>([\s\S]*?)<\/button>/g)) {
          const btn = makeNode();
          btn.disabled = /\bdisabled\b/.test(m[1]);
          btn.textContent = m[2].replace(/<[^>]+>/g, '').trim();
          const idm = m[1].match(/\bid="([^"]+)"/);
          if (idm) children.set('#' + idm[1], btn);
          for (const dm of m[1].matchAll(/data-([a-z-]+)(?:="([^"]*)")?/g)) {
            children.set(`[data-${dm[1]}]`, btn);
          }
        }
        for (const m of this._html.matchAll(/<input\b([^>]*?)>/g)) {
          const inp = makeNode();
          const attrs = m[1];
          const nm = attrs.match(/\bname="([^"]+)"/);
          const vm2 = attrs.match(/\bvalue="([^"]*)"/);
          inp.name = nm ? nm[1] : '';
          inp.value = vm2 ? vm2[1] : '';
          inp.checked = /\bchecked\b/.test(attrs);
          if (/\btype="radio"/.test(attrs)) radios.push(inp);
        }
        for (const m of this._html.matchAll(/<select\b([^>]*)>([\s\S]*?)<\/select>/g)) {
          const sel = makeNode();
          const opt = m[2].match(/<option[^>]*value="([^"]*)"/);
          sel.value = opt ? opt[1] : '';
          const idm = m[1].match(/\bid="([^"]+)"/);
          if (idm) children.set('#' + idm[1], sel);
        }
      },
      querySelector(sel) {
        const rm = sel.match(/^input\[name="([^"]+)"\]:checked$/);
        if (rm) return radios.find(r => r.name === rm[1] && r.checked) || null;
        return children.get(sel) || null;
      },
      querySelectorAll(sel) {
        if (sel === 'input[type="radio"]' || sel.startsWith('input[name="')) return [...radios];
        return children.has(sel) ? [children.get(sel)] : [];
      },
      contains: () => false,
      checkValidity: () => true, reportValidity: () => true, focus() {}, scrollIntoView() {}, select() {}, reset() {},
    };
  }
  function makeForm(fields) {
    const f = makeNode();
    f.elements = Object.fromEntries(Object.entries(fields).map(([k, v]) => [k, Object.assign(makeNode(), {value: String(v ?? '')})]));
    return f;
  }
  const root = {
    querySelectorAll: () => [],
    set innerHTML(html) {
      nodes.clear();
      nodes.set('.ct-pill-status', makeNode());
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) nodes.set('#' + id, makeNode());
      const cur = ui?.detail?.topic || detail.topic;
      nodes.set('#ctDoc', makeForm({
        title: cur.title, status: cur.status, docMarkdown: cur.docMarkdown, baseBranch: cur.baseBranch || '',
        headCommitSha: cur.headCommitSha || '', repositoryId: cur.repositoryId || '', metricsJson: cur.metricsJson || '',
        acceptanceCriteria: cur.acceptanceCriteria || '', verifyCmd: cur.verifyCmd || '',
        maxAttempts: String(cur.maxAttempts || 3), maxDurationSec: String(cur.maxDurationSec || 1800),
      }));
      nodes.set('#ctMarkdown', nodes.get('#ctDoc').elements.docMarkdown);
      nodes.set('#ctEntry', makeForm({bodyMarkdown: '', kind: 'comment', stance: '', summary: '', agentName: '', commitSha: ''}));
      nodes.set('#ctFollow', makeForm({text: ''}));
    },
  };
  const $ = k => k === '#collabRoot' ? root : (k === '#collabView' ? {classList: {contains: () => false}} : nodes.get(k));
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#collab:ct_1'},
    history: {pushState() {}, replaceState() {}},
    state: {projectFilter: 'proj-p', data: {projects: [{id: 'proj-p', name: 'P'}]}},
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {}, MutationObserver: class { observe() {} disconnect() {} },
    toast: m => messages.push(m), afConfirm: async () => true,
    escapeHTML: v => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: v => String(v ?? ''),
    sessionStorage: {getItem: k => storage.get(k), setItem: (k, v) => storage.set(k, v)},
    FormData: class extends Map { constructor(f) { super(Object.entries(f.elements).map(([k, x]) => [k, x.value])); } },
    async api(path, options = {}) {
      const method = (options.method || 'GET').toUpperCase();
      const body = options.body ? JSON.parse(options.body) : null;
      apiCalls.push({method, path, body});
      if (opts.apiOverride) {
        const res = await opts.apiOverride(method, path, body);
        if (res !== undefined) return res;
      }
      if (method === 'GET') {
        if (path.endsWith('/delivery-sheet')) return structuredClone(sheet);
        if (path.includes('/rstack-summary')) return structuredClone(summary);
        return structuredClone(detail);
      }
      if (method === 'POST' && path.endsWith('/rules/promote')) {
        return {item: {id: 'r_1', version: 1}};
      }
      if (method === 'PUT') {
        detail.topic = {...detail.topic, ...body};
        return structuredClone(detail.topic);
      }
      return {ok: true};
    },
    async fetch(url, options = {}) {
      fetchCalls.push({url, body: options.body ? JSON.parse(options.body) : null});
      throw new TypeError('csp blocked');
    },
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  ui.detail = {...structuredClone(detail), sheet: structuredClone(sheet), run: summary.recentRuns[0]};
  ctx.collabRender();
  return {ctx, ui, $, apiCalls, fetchCalls, messages, setDetail(d) { detail = d; }};
}

test('F1: clickable relative artifact links + preview, rejects unsafe URLs, blocks incomplete 可验收', () => {
  const env = makeEnv({
    sources: [
      {id: 's_in', fileName: 'rows.json', mimeType: 'application/json', downloadUrl: '/api/collab/topics/ct_1/sources/s_in/raw', repoRelativePath: '.webuddy/topics/ct_1/sources/rows.json'},
      {id: 's_art', fileName: 'r1-result.csv', mimeType: 'text/csv', caption: 'artifact:result.csv:abc123', downloadUrl: '/api/collab/topics/ct_1/sources/s_art/raw', repoRelativePath: '.webuddy/topics/ct_1/sources/r1-result.csv'},
    ],
    summary: {recentRuns: [{id: 'cdr_1', round: 1, status: 'done', updatedAt: '2026-12-15T01:05:00Z'}]},
    sheet: {
      deliveryStage: 'tech_ready',
      currentCandidate: {
        id: 'dc_1', versionLabel: 'V1', round: 1, sourceKind: 'loop_verified',
        evidenceComplete: true, verificationStatus: 'passed',
        artifacts: [
          {path: 'result.csv', url: '/api/collab/topics/ct_1/sources/s_art/raw', change: 'added', preview: 'id,name\n1,A'},
          {path: 'evil.csv', url: 'javascript:alert(1)'},
        ],
      },
    },
  });
  const html = env.$('#ctResult').innerHTML;
  assert.match(html, /href="\/api\/collab\/topics\/ct_1\/sources\/s_art\/raw\?inline=1"/);
  assert.match(html, /href="\/api\/collab\/topics\/ct_1\/sources\/s_art\/raw" download/);
  assert.match(html, /<pre class="ct-artifact-preview">id,name\n1,A<\/pre>/);
  assert.doesNotMatch(html, /javascript:/);
  assert.match(env.$('#ctSourceList').innerHTML, /rows\.json/);
  assert.doesNotMatch(env.$('#ctSourceList').innerHTML, /r1-result\.csv/);

  const envInc = makeEnv({
    summary: {recentRuns: [{id: 'cdr_1', round: 1, status: 'done', updatedAt: '2026-12-15T01:05:00Z'}]},
    sheet: {
      deliveryStage: 'in_verification',
      nextGap: 'V1 证据待补齐 · 缺少要求文件 result.csv',
      currentCandidate: {
        id: 'dc_2', versionLabel: 'V1', round: 1, sourceKind: 'loop_verified',
        evidenceComplete: false, verificationStatus: 'passed',
      },
    },
  });
  assert.equal(envInc.$('#ctProgress').dataset.status, '处理失败');
  assert.doesNotMatch(envInc.$('#ctProgress').innerHTML, /V1 可验收/);
  assert.equal(envInc.$('#ctResult').querySelector('[data-accept]').disabled, true);
  assert.equal(envInc.$('#ctResult').querySelector('[data-accept]').textContent, '证据待补齐');
});

test('F2: stale CSV with pending reverify banner, requirement vs rule labels, and expected version guards', async () => {
  const env = makeEnv({
    topic: {
      id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '导出任务', status: 'active',
      docMarkdown: '改为 `result.xlsx`', updatedAt: '2026-12-15T01:06:00.000Z', contextVersion: 3,
    },
    commands: [{id: 'cmd_rev', kind: 'continue', status: 'queued', targetDeviceId: 'dev_a'}],
    summary: {recentRuns: [{id: 'cdr_1', round: 1, status: 'done', targetDevice: 'dev_a', targetDeviceName: '设备 A'}]},
    sheet: {
      deliveryStage: 'needs_reverify',
      decisionRevision: {revisionNumber: 4},
      currentCandidate: {
        id: 'dc_1', versionLabel: 'V1', round: 1, sourceKind: 'loop_verified',
        evidenceComplete: true, verificationStatus: 'passed', stale: true, needsReverify: true,
        contextVersion: 2, reverifyReason: 'V1 基于旧要求（v2），当前要求已更新至 v3',
        artifacts: [{path: 'result.csv', change: 'added'}],
      },
    },
  });
  assert.match(env.$('#ctProgress').innerHTML, /已按旧要求生成 CSV，正在按新要求验证/);
  assert.equal(env.$('#ctResult').querySelector('[data-accept]'), null);
  const reverifyBtn = env.$('#ctResult').querySelector('[data-reverify]');
  assert.equal(reverifyBtn.disabled, true);
  assert.equal(reverifyBtn.textContent, '正在按新要求复验');

  const envRule = makeEnv({
    sheet: {
      currentCandidate: {
        id: 'dc_r', versionLabel: 'V1', sourceKind: 'loop_verified', evidenceComplete: true,
        verificationStatus: 'passed', stale: true, reverifyReason: 'V1 缺少已生效的强制规则',
      },
    },
  });
  assert.equal(envRule.$('#ctResult').querySelector('[data-accept]'), null);
  assert.match(envRule.$('#ctResult').innerHTML, /旧版本曾通过 · 团队规则已变更/);
  assert.equal(envRule.$('#ctResult').querySelector('[data-reverify]').textContent, '按新规则复验');

  const envAcc = makeEnv({
    topic: {id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '导出', status: 'active', docMarkdown: 'ok', updatedAt: '2026-12-15T01:00:00Z', contextVersion: 3},
    sheet: {
      deliveryStage: 'tech_ready',
      decisionRevision: {revisionNumber: 4},
      currentCandidate: {id: 'dc_ok', versionLabel: 'V2', sourceKind: 'loop_verified', evidenceComplete: true, verificationStatus: 'passed', targetEnv: 'local_sample'},
    },
  });
  const btn = envAcc.$('#ctResult').querySelector('[data-accept]');
  await btn.onclick({currentTarget: btn});
  const post = envAcc.apiCalls.find(c => c.method === 'POST' && c.path.endsWith('/accept'));
  assert.equal(post.body.expectedContextVersion, 3);
  assert.equal(post.body.expectedDecisionRevision, 4);
});

test('F3: tool_not_supported opens device picker without falling back to incompatible devices or /drop', async () => {
  const env = makeEnv({
    availableDevices: [{id: 'dev_codex', name: '仅 Codex 设备', tools: ['codex']}],
    apiOverride: async (m, p) => {
      if (m === 'POST' && p.endsWith('/dispatch')) {
        const err = new Error('所选设备不支持 claude');
        err.code = 'tool_not_supported'; err.status = 409;
        err.body = {devices: []};
        throw err;
      }
    },
  });
  await env.$('#ctStart').onclick();
  assert.equal(env.fetchCalls.length, 0);
  assert.equal(env.$('#ctDevicePicker').hidden, false);
  assert.match(env.$('#ctDevicePicker').innerHTML, /支持所选执行工具/);
  assert.doesNotMatch(env.$('#ctDevicePicker').innerHTML, /仅 Codex 设备/);

  const envCap = makeEnv({
    apiOverride: async (m, p) => {
      if (m === 'POST' && p.endsWith('/dispatch')) {
        const err = new Error('所选设备不支持 claude');
        err.code = 'tool_not_supported'; err.status = 409;
        err.body = {devices: [{id: 'dev_c', name: '设备 C', tools: ['claude']}]};
        throw err;
      }
    },
  });
  await envCap.$('#ctStart').onclick();
  assert.match(envCap.$('#ctDevicePicker').innerHTML, /设备 C/);
});

test('F4: promotes formal decision over boilerplate receipt & single-task reply; opens picker for multiple', async () => {
  const env1 = makeEnv({
    entries: [
      {id: 'e_dec', kind: 'comment', stance: 'decision', bodyMarkdown: '每次开票需填写采购方全称'},
      {id: 'e_tmp', kind: 'debate_reply', stance: 'decision', bodyMarkdown: '仅本次保留表头', metaJson: JSON.stringify({isSingleTaskDecision: true})},
      {id: 'e_rcpt', kind: 'acceptance_receipt', bodyMarkdown: '### business_accepted · V1 (local_sample)\n\nbob：', metaJson: JSON.stringify({stage: 'business_accepted'})},
    ],
  });
  assert.match(env1.$('#ctPromoteRule').title, /每次开票需填写采购方全称/);
  await env1.$('#ctPromoteRule').onclick();
  const prom = env1.apiCalls.find(c => c.method === 'POST' && c.path.endsWith('/rules/promote'));
  assert.equal(prom.body.sourceEntryId, 'e_dec');
  assert.match(env1.messages.at(-1), /每次开票需填写采购方全称/);

  const env2 = makeEnv({
    entries: [
      {id: 'e_d1', kind: 'comment', stance: 'decision', bodyMarkdown: '规则一：保留表头'},
      {id: 'e_d2', kind: 'comment', stance: 'decision', bodyMarkdown: '规则二：金额保留两位小数'},
    ],
  });
  await env2.$('#ctPromoteRule').onclick();
  assert.equal(env2.apiCalls.filter(c => c.path.endsWith('/rules/promote')).length, 0);
  const picker = env2.$('#ctPromotePicker');
  assert.equal(picker.hidden, false);
  const radios = picker.querySelectorAll('input[type="radio"]');
  for (const r of radios) r.checked = (r.value === 'e_d1');
  await picker.querySelector('#ctPromoteConfirm').onclick();
  const prom2 = env2.apiCalls.find(c => c.method === 'POST' && c.path.endsWith('/rules/promote'));
  assert.equal(prom2.body.sourceEntryId, 'e_d1');
  assert.equal(picker.hidden, true);

  const env0 = makeEnv({
    entries: [
      {id: 'e_rcpt', kind: 'acceptance_receipt', metaJson: JSON.stringify({stage: 'business_accepted', note: '通过'})},
      {id: 'e_tmp', kind: 'debate_reply', stance: 'decision', bodyMarkdown: '仅本次', metaJson: JSON.stringify({isSingleTaskDecision: true})},
    ],
  });
  await env0.$('#ctPromoteRule').onclick();
  assert.equal(env0.apiCalls.filter(c => c.path.endsWith('/rules/promote')).length, 0);
  assert.match(env0.messages.at(-1), /尚无包含业务规则的正式决议/);
});
