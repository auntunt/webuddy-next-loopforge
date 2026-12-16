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
  let topic = opts.topic || {
    id: 'ct_1', slug: 'ct_1', projectId: 'proj-p', title: '支持批量导出', status: 'draft',
    docMarkdown: '第一版正文', baseBranch: 'main', headCommitSha: 'abc1234', repositoryId: 'repo-p',
    updatedAt: '2026-12-15T01:00:00.000Z', contextVersion: 1, maxAttempts: 0, maxDurationSec: 0,
  };
  let detail = {
    topic: structuredClone(topic),
    entries: structuredClone(opts.entries || []),
    sources: [],
    commands: structuredClone(opts.commands || []),
    rules: [],
    availableDevices: structuredClone(opts.availableDevices || []),
  };
  let sheet = structuredClone(opts.sheet || {candidates: [], acceptanceReceipts: [], deliveryStage: 'not_started'});
  let summary = structuredClone(opts.summary || {recentRuns: []});

  function makeNode() {
    const children = new Map();
    return {
      dataset: {}, elements: {}, hidden: false, disabled: false, readOnly: false, value: '', textContent: '', _html: '',
      classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
      get innerHTML() { return this._html; },
      set innerHTML(v) {
        this._html = String(v ?? '');
        children.clear();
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
        for (const m of this._html.matchAll(/<select\b([^>]*)>([\s\S]*?)<\/select>/g)) {
          const sel = makeNode();
          const opt = m[2].match(/<option[^>]*value="([^"]*)"/);
          sel.value = opt ? opt[1] : '';
          const idm = m[1].match(/\bid="([^"]+)"/);
          if (idm) children.set('#' + idm[1], sel);
        }
      },
      querySelector(sel) { return children.get(sel) || null; },
      querySelectorAll(sel) { return children.has(sel) ? [children.get(sel)] : []; },
      contains(el) { return Object.values(this.elements || {}).includes(el); },
      checkValidity: () => true, reportValidity: () => true, focus() {}, scrollIntoView() {}, select() {}, reset() {},
      setSelectionRange(s, e) { this.selectionStart = s; this.selectionEnd = e; },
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
      if (method === 'PUT') {
        detail.topic = {...detail.topic, ...body, updatedAt: '2026-12-15T01:05:00.000Z', contextVersion: (detail.topic.contextVersion || 1) + 1};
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
  return {ctx, ui, $, apiCalls, fetchCalls, messages, storage, setDetail(d) { detail = d; }};
}

test('1: normalizes string budget fields, clamps bounds, and sanitizes legacy drafts', async () => {
  const storage = new Map([['webuddy:collab:drafts:v1', JSON.stringify({
    docDrafts: {ct_1: {docMarkdown: '历史草稿', maxAttempts: '99', maxDurationSec: '10', expectedUpdatedAt: '2026-12-15T01:00:00.000Z'}},
  })]]);
  const env = makeEnv({storage});
  await env.$('#ctDoc').onsubmit(submit);
  const put = env.apiCalls.find(c => c.method === 'PUT');
  assert.equal(put.body.maxAttempts, 10);
  assert.equal(put.body.maxDurationSec, 60);
  assert.equal(typeof put.body.maxAttempts, 'number');
  assert.equal(typeof put.body.maxDurationSec, 'number');

  // Friendly error hides raw Go unmarshal text and preserves draft.
  const env2 = makeEnv({
    apiOverride: async (m) => {
      if (m === 'PUT') throw new Error('json: cannot unmarshal string into Go struct field collabTopicInput.maxAttempts of type int');
    },
  });
  env2.$('#ctDoc').elements.docMarkdown.value = '保留正文';
  env2.$('#ctDoc').oninput();
  await env2.$('#ctDoc').onsubmit(submit);
  assert.equal(env2.$('#ctDoc').elements.docMarkdown.value, '保留正文');
  assert.doesNotMatch(env2.messages.at(-1), /cannot unmarshal/);
  assert.match(env2.messages.at(-1), /整数/);
});

test('1b: focused clean textarea syncs value and version atomically preserving selection', async () => {
  const env = makeEnv();
  const md = env.$('#ctMarkdown');
  md.selectionStart = 2; md.selectionEnd = 4;
  env.ctx.document.activeElement = md;
  env.setDetail({...env.ui.detail, topic: {...env.ui.detail.topic, docMarkdown: '第二版：仅导出已核验', updatedAt: '2026-12-15T02:00:00.000Z', contextVersion: 2}});
  await env.ctx.collabRefreshCards('ct_1', false);
  assert.equal(md.value, '第二版：仅导出已核验');
  assert.equal(env.ui.detail.topic.updatedAt, '2026-12-15T02:00:00.000Z');
  assert.equal(md.selectionStart, 2);
  assert.equal(md.selectionEnd, 4);
});

test('2: queued run never shows 正在处理; device_required opens picker without calling /drop', async () => {
  const env = makeEnv({
    summary: {recentRuns: [{id: 'cdr_1', round: 1, status: 'queued', targetDevice: 'dev_a', targetDeviceName: '设备 A', createdAt: '2026-12-15T01:00:00Z'}]},
  });
  assert.equal(env.$('#ctProgress').dataset.status, '等待执行设备');
  assert.match(env.$('#ctProgress').innerHTML, /已保存，正在等设备 A 接收/);

  const env0 = makeEnv({
    apiOverride: async (m, p) => {
      if (m === 'POST' && p.endsWith('/dispatch')) {
        const err = new Error('检测到多台可用执行设备，请选择执行设备');
        err.code = 'device_required'; err.status = 409;
        err.body = {devices: [{id: 'dev_a', name: '设备 A', tools: ['codex']}, {id: 'dev_a2', name: '设备 A2', tools: ['codex']}]};
        throw err;
      }
    },
  });
  env0.$('#ctTool').value = 'codex';
  await env0.$('#ctStart').onclick();
  assert.equal(env0.fetchCalls.length, 0);
  assert.equal(env0.$('#ctDevicePicker').hidden, false);
  assert.match(env0.$('#ctDevicePicker').innerHTML, /设备 A2/);
});

test('4: stale V1 receipt never masks round 2 running; incomplete candidate and returned receipt are guarded', () => {
  const env = makeEnv({
    summary: {recentRuns: [{id: 'cdr_2', instanceId: 'loop_1', leaseId: 'L2', round: 2, status: 'running', targetDevice: 'dev_a', targetDeviceName: '设备 A', updatedAt: '2026-12-15T01:05:00Z'}]},
    entries: [
      {id: 'ce_r1', kind: 'fix_receipt', createdAt: '2026-12-15T01:02:00Z', metaJson: JSON.stringify({source: 'loop', status: 'review', runId: 'loop_1', leaseId: 'L1', round: 1})},
      {id: 'ce_ret', kind: 'acceptance_receipt', createdAt: '2026-12-15T01:03:00Z', metaJson: JSON.stringify({stage: 'returned'})},
    ],
    sheet: {deliveryStage: 'returned', currentCandidate: {id: 'dc_1', versionLabel: 'V1', round: 1, sourceKind: 'loop_verified', evidenceComplete: false, verificationStatus: 'unverified'}},
  });
  assert.equal(env.$('#ctProgress').dataset.status, '正在处理');
  assert.match(env.$('#ctProgress').innerHTML, /设备 A 正在处理第 2 轮，可以关闭页面/);
  assert.equal(env.ctx.collabIsPromotableEntry({kind: 'acceptance_receipt', metaJson: JSON.stringify({stage: 'returned'})}), false);
  assert.equal(env.ctx.collabIsPromotableEntry({kind: 'acceptance_receipt', metaJson: JSON.stringify({stage: 'business_accepted'})}), false);
  assert.equal(env.ctx.collabIsPromotableEntry({kind: 'acceptance_receipt', metaJson: JSON.stringify({stage: 'business_accepted', note: '每次开票需填写采购方全称'})}), true);
  assert.equal(env.$('#ctResult').querySelector('[data-accept]').disabled, true);

  const envInc = makeEnv({
    sheet: {deliveryStage: 'in_verification', nextGap: 'V1 证据待补齐 · 缺少产物文件或提交引用', currentCandidate: {id: 'dc_inc', versionLabel: 'V1', sourceKind: 'loop_verified', evidenceComplete: false, verificationStatus: 'unverified'}},
  });
  const btnInc = envInc.$('#ctResult').querySelector('[data-accept]');
  assert.equal(btnInc.disabled, true);
  assert.equal(btnInc.textContent, '证据待补齐');
});

test('4b: target-env UI distinguishes local-sample-only from required customer_intranet', async () => {
  const envLocal = makeEnv({
    sheet: {deliveryStage: 'tech_ready', nextGap: '样例通过，可验收', currentCandidate: {id: 'dc_1', versionLabel: 'V1', targetEnv: 'local_sample', requiredTargetEnv: '', verificationStatus: 'passed', sourceKind: 'loop_verified', evidenceComplete: true}},
  });
  assert.match(envLocal.$('#ctResult').innerHTML, /样例通过，可验收/);
  const b1 = envLocal.$('#ctResult').querySelector('[data-accept]');
  await b1.onclick({currentTarget: b1});
  assert.equal(envLocal.ui.detail.topic.status, 'resolved');

  const envIntra = makeEnv({
    sheet: {deliveryStage: 'awaiting_target_env', nextGap: '样例已绿 · 待客户内网验证', currentCandidate: {id: 'dc_2', versionLabel: 'V1', targetEnv: 'local_sample', requiredTargetEnv: 'customer_intranet', verificationStatus: 'passed', sourceKind: 'loop_verified', evidenceComplete: true}},
  });
  assert.match(envIntra.$('#ctResult').innerHTML, /待客户内网验证/);
  const b2 = envIntra.$('#ctResult').querySelector('[data-accept]');
  await b2.onclick({currentTarget: b2});
  assert.notEqual(envIntra.ui.detail.topic.status, 'resolved');
});
