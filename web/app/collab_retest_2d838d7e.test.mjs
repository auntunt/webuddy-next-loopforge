import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({user = {id: 1, loginName: 'alice', name: '甲', isPlatformAdmin: true}, apiHandler, sessionData = {}, confirmFn} = {}) {
  const nodes = new Map();
  const toasts = [];
  const storage = {...sessionData};
  const makeNode = (id = '') => {
    const classes = new Set();
    return {
      id, name: '', value: '', checked: false, type: '', readOnly: false,
      dataset: {}, elements: {}, hidden: false, disabled: false, textContent: '', title: '', placeholder: '', scrollTop: 0, isConnected: true, _html: '',
      _children: new Map(), _radios: [], _attrs: new Map(), _classes: classes,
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
        this._radios = [];
        for (const [, cid] of this._html.matchAll(/ id="(\w+)"/g)) {
          this._children.set('#' + cid, makeNode(cid));
        }
        for (const [, name, val, rest] of this._html.matchAll(/<input[^>]*type="radio"[^>]*name="([^"]+)"[^>]*value="([^"]+)"([^>]*)>/g)) {
          const r = makeNode('');
          r.type = 'radio'; r.name = name; r.value = val; r.checked = /\bchecked\b/.test(rest);
          this._radios.push(r);
        }
        const acc = this._html.match(/data-accept([^>]*)>([^<]*)</);
        if (acc) {
          const b = makeNode('acceptBtn');
          b.disabled = /\bdisabled\b/.test(acc[1]);
          b.textContent = acc[2];
          this._children.set('[data-accept]', b);
        }
        if (this._html.includes('data-follow')) {
          this._children.set('[data-follow]', makeNode('followTrigger'));
        }
      },
      querySelector(sel) {
        const checkedMatch = String(sel).match(/^input\[name="([^"]+)"\]:checked$/);
        if (checkedMatch) return this._radios.find(r => r.name === checkedMatch[1] && r.checked) || null;
        return this._children.get(sel) || null;
      },
      querySelectorAll(sel) {
        if (sel === 'input[type="radio"]') return this._radios;
        return [];
      },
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
      for (const [, id] of html.matchAll(/ id="(\w+)"/g)) {
        const n = makeNode(id);
        if (id === 'ctConflictPanel' || id === 'ctDevicePicker' || id === 'ctFollowNotice' || id === 'ctFollow') n.hidden = true;
        nodes.set('#' + id, n);
      }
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
      follow.hidden = true;
      follow.elements = {text: makeNode()};
      const followBtn = makeNode('followSubmit');
      followBtn.textContent = '提交修改要求';
      follow._children.set('button', followBtn);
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
  class MockFormData {
    constructor(form) { this._entries = Object.entries(form?.elements || {}).map(([k, el]) => [k, el?.value ?? '']); }
    [Symbol.iterator]() { return this._entries[Symbol.iterator](); }
  }
  let confirmImpl = confirmFn || (async () => true);
  const ctx = vm.createContext({
    $, crypto, AbortSignal, URL, CSS: {escape: s => s},
    location: {href: 'http://localhost:8095/#/collab', hash: '#/collab', origin: 'http://localhost:8095', pathname: '/'},
    history: {state: null, pushState() {}, replaceState() {}},
    localStorage: {getItem: () => null, setItem() {}},
    sessionStorage: {
      getItem: k => (Object.prototype.hasOwnProperty.call(storage, k) ? storage[k] : null),
      setItem: (k, v) => { storage[k] = String(v); },
    },
    renderProjectSwitcher() {},
    state: {projectFilter: 'proj-p', currentUser: user, data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]}},
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {},
    MutationObserver: class { observe() {} disconnect() {} },
    toast: msg => toasts.push(String(msg)),
    afConfirm: (...args) => confirmImpl(...args),
    escapeHTML: v => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: v => String(v ?? ''),
    FormData: MockFormData,
    async api(url, opts = {}) {
      calls.push({url, method: opts.method || 'GET', body: opts.body ? JSON.parse(opts.body) : null});
      return apiHandler ? apiHandler(url, opts) : {ok: true};
    },
    async fetch() { throw new TypeError('blocked'); },
  });
  const ui = vm.runInContext(source + '\ncollabUI', ctx);
  const drafts = vm.runInContext('collabDrafts', ctx);
  return {ctx, ui, drafts, nodes, calls, toasts, storage, setConfirm: fn => { confirmImpl = fn; }};
}

test('P0: #ctConflictMergeSave preserves single-side local acceptanceCriteria, blocks unchosen two-side field conflict, and keeps explicit clears', async () => {
  const baseDoc = '请导出 CSV。';
  const baseCriteria = '输出 CSV，保留表头';
  const filteredCriteria = '输出 CSV，保留表头；仅已核验';
  let server = {
    id: 'ct_81', projectId: 'proj-p', title: '周报', status: 'draft',
    docMarkdown: baseDoc, acceptanceCriteria: baseCriteria,
    contextVersion: 2, updatedAt: '2026-12-16T10:00:00Z', updatedBy: 'bob', maxAttempts: 3, maxDurationSec: 1800,
  };
  const {ctx, ui, nodes, calls} = makeEnv({
    apiHandler: (url, opts) => {
      if (opts.method === 'PUT' && url.endsWith('/ct_81')) {
        const b = JSON.parse(opts.body);
        assert.equal(b.expectedContextVersion, server.contextVersion);
        assert.equal(b.baseFields, undefined);
        assert.equal(b.fieldChoices, undefined);
        server = {...server, ...b, contextVersion: 4, updatedAt: '2026-12-16T10:05:00Z'};
        return server;
      }
      if (url.endsWith('/delivery-sheet')) return {deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 0}, currentCandidate: {id: 'c1', versionLabel: 'V1', round: 1, verificationStatus: 'passed', isCurrent: true}};
      return {topic: {...server}, entries: [], sources: [], commands: []};
    },
  });
  ui.detail = {topic: {...server}, entries: [], sources: [], rules: [], availableDevices: []};
  ctx.collabRender();

  // Hydrate mock inputs to match real browser DOM before editing.
  const doc = nodes.get('#ctDoc');
  doc.elements.title.value = '周报';
  doc.elements.status.value = 'draft';
  doc.elements.acceptanceCriteria.value = baseCriteria;
  doc.elements.maxAttempts.value = '3';
  doc.elements.maxDurationSec.value = '1800';

  // Local edits docMarkdown and acceptanceCriteria.
  doc.elements.docMarkdown.value = baseDoc + ' 请增加空表测试。';
  doc.oninput();
  doc.elements.acceptanceCriteria.value = filteredCriteria;
  doc.oninput();

  // Remote v3 edits only docMarkdown.
  server = {...server, docMarkdown: baseDoc + ' 请按上海时区汇总。', contextVersion: 3, updatedAt: '2026-12-16T10:02:00Z'};
  ui.detail.remoteConflict = {...server};
  ctx.collabRenderConflictPanel(ui.detail.topic);

  await nodes.get('#ctConflictPanel').querySelector('#ctConflictMergeSave').onclick();
  const puts = calls.filter(c => c.method === 'PUT');
  assert.equal(puts.length, 1);
  assert.equal(puts[0].body.docMarkdown, '请导出 CSV。 请按上海时区汇总。 请增加空表测试。');
  assert.equal(puts[0].body.acceptanceCriteria, filteredCriteria, 'single-side local acceptanceCriteria must survive merge');

  // Reverse control: explicit clearing must never be re-added.
  const clearOne = ctx.collabComputeFieldMerge(
    {acceptanceCriteria: '', baseFields: {acceptanceCriteria: filteredCriteria}},
    {acceptanceCriteria: filteredCriteria},
  );
  assert.equal(clearOne.resolved.acceptanceCriteria, '', 'local explicit clear must stay empty');
  const clearBoth = ctx.collabComputeFieldMerge(
    {acceptanceCriteria: '', baseFields: {acceptanceCriteria: filteredCriteria}},
    {acceptanceCriteria: ''},
  );
  assert.equal(clearBoth.resolved.acceptanceCriteria, '', 'both-cleared field must stay empty');
  assert.equal(ctx.collabMergeTexts('仅已核验', '仅已核验', '').text, '');

  // Two-side divergent acceptanceCriteria requires explicit selection.
  ui.detail = {
    topic: {...server, contextVersion: 4, acceptanceCriteria: '基线'},
    entries: [], sources: [], rules: [], availableDevices: [],
    remoteConflict: {...server, contextVersion: 5, acceptanceCriteria: '基线；上海时区', updatedBy: 'bob'},
  };
  ctx.collabRender();
  const d2 = nodes.get('#ctDoc');
  d2.elements.title.value = '周报';
  d2.elements.status.value = 'draft';
  d2.elements.docMarkdown.value = server.docMarkdown;
  d2.elements.acceptanceCriteria.value = '基线';
  ui.detail.remoteConflict = null;
  d2.oninput();
  d2.elements.acceptanceCriteria.value = '基线；仅已核验';
  d2.oninput();
  ui.detail.remoteConflict = {...server, contextVersion: 5, acceptanceCriteria: '基线；上海时区', updatedBy: 'bob'};
  ctx.collabRenderConflictPanel(ui.detail.topic);

  const beforePuts = calls.filter(c => c.method === 'PUT').length;
  await nodes.get('#ctConflictPanel').querySelector('#ctConflictMergeSave').onclick();
  assert.equal(calls.filter(c => c.method === 'PUT').length, beforePuts, 'must not save before choosing conflicted field');
  // Choose "both" -> saves merged acceptanceCriteria without duplicating base.
  const bothRadio = nodes.get('#ctConflictPanel').querySelectorAll('input[type="radio"]').find(r => r.value === 'both');
  assert.ok(bothRadio, 'acceptanceCriteria divergence should offer both option');
  bothRadio.checked = true;
  bothRadio.onchange();
  server = {...server, contextVersion: 5, acceptanceCriteria: '基线；上海时区'};
  await nodes.get('#ctConflictPanel').querySelector('#ctConflictMergeSave').onclick();
  const puts2 = calls.filter(c => c.method === 'PUT');
  assert.equal(puts2.length, beforePuts + 1);
  assert.equal(puts2.at(-1).body.acceptanceCriteria, '基线；上海时区；仅已核验');
});

test('P1: collabRenderConflictPanel keeps button DOM nodes across blur/change/input', () => {
  const {ctx, ui, nodes} = makeEnv();
  const base = {id: 'ct_79', projectId: 'proj-p', title: 'T', status: 'draft', docMarkdown: '基线。', acceptanceCriteria: '原条件', contextVersion: 2, updatedAt: '2026-12-16T10:00:00Z'};
  ui.detail = {topic: {...base}, entries: [], sources: [], rules: [], availableDevices: []};
  ctx.collabRender();
  const doc = nodes.get('#ctDoc');
  doc.elements.title.value = 'T';
  doc.elements.status.value = 'draft';
  doc.elements.acceptanceCriteria.value = '原条件';
  doc.elements.docMarkdown.value = '基线。 本地。';
  doc.oninput();
  ui.detail.remoteConflict = {...base, docMarkdown: '基线。 远端。', contextVersion: 3, updatedBy: 'bob'};
  ctx.collabRenderConflictPanel(ui.detail.topic);

  const panel = nodes.get('#ctConflictPanel');
  const mergeBtn = panel.querySelector('#ctConflictMergeSave');
  const remoteBtn = panel.querySelector('#ctConflictUseRemote');
  assert.ok(mergeBtn && remoteBtn);

  // Simulate blur -> change after further input while clicking button.
  doc.elements.docMarkdown.value = '基线。 本地再改。';
  doc.oninput();
  doc.onchange();
  assert.equal(panel.querySelector('#ctConflictMergeSave'), mergeBtn, 'merge button must keep DOM identity');
  assert.equal(panel.querySelector('#ctConflictUseRemote'), remoteBtn, 'remote button must keep DOM identity');
  assert.equal(panel.querySelector('#ctConflictLocal').textContent, '基线。 本地再改。');
});

test('P0: resolved topic hides #ctFollow, preserves draft in #ctFollowNotice, and reopens only on explicit confirmation', async () => {
  const sessionData = {
    'webuddy:collab:drafts:v1': JSON.stringify({
      followUps: {ct_76: {candidateId: 'c1', parentEntryId: 'c1', text: '需要增加空表测试。', requestId: 'fu-76'}},
    }),
  };
  const {ctx, ui, drafts, nodes, calls, setConfirm} = makeEnv({
    sessionData,
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/dispatch')) return {ok: true, run: {round: 2}};
      return {topic: {...ui.detail.topic}, entries: [], sources: [], commands: []};
    },
  });
  ui.detail = {
    topic: {id: 'ct_76', projectId: 'proj-p', title: '周报', status: 'resolved', docMarkdown: '导出', contextVersion: 2, updatedAt: '2026-12-16T10:00:00Z', executorTool: 'codex', executorDeviceId: 'dev_a'},
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {deliveryStage: 'business_accepted', currentCandidate: {id: 'c1', versionLabel: 'V1', latestStage: 'business_accepted', receipts: [{stage: 'business_accepted', actorName: '乙'}]}},
  };
  ctx.collabRender();

  assert.equal(nodes.get('#ctFollow').hidden, true, '#ctFollow must stay hidden when resolved');
  const notice = nodes.get('#ctFollowNotice');
  assert.equal(notice.hidden, false, '#ctFollowNotice must display preserved draft');
  assert.ok(notice.innerHTML.includes('V1 已由 乙 签收完成'));
  assert.ok(notice.innerHTML.includes('需要增加空表测试。'));
  assert.equal(drafts.followUps.ct_76.text, '需要增加空表测试。');

  // Cancelled confirm -> 0 dispatch calls.
  setConfirm(async () => false);
  await notice.querySelector('#ctFollowReopen').onclick();
  assert.equal(calls.filter(c => c.url.endsWith('/dispatch')).length, 0);
  assert.ok(drafts.followUps.ct_76);

  // Confirmed reopen -> explicit new_round dispatch.
  setConfirm(async () => true);
  await notice.querySelector('#ctFollowReopen').onclick();
  const disp = calls.find(c => c.url.endsWith('/dispatch'));
  assert.ok(disp);
  assert.equal(disp.body.intent, 'new_round');
  assert.equal(disp.body.reopenReason, '需要增加空表测试。');
  assert.equal(drafts.followUps.ct_76, undefined);
});

test('P1: #ctFollow auto-saves dirty doc, toggles button label, aborts on 409 preserving both drafts, and collabAccept skips dirty doc', async () => {
  let server = {id: 'ct_82', projectId: 'proj-p', title: '周报', status: 'active', docMarkdown: '基线。', activeRound: 1, contextVersion: 1, updatedAt: '2026-12-16T10:00:00Z'};
  let failPutConflict = true;
  const {ctx, ui, drafts, nodes, calls} = makeEnv({
    apiHandler: (url, opts) => {
      if (opts.method === 'PUT' && url.endsWith('/ct_82')) {
        if (failPutConflict) {
          const err = new Error('文档版本已更新');
          err.status = 409; err.code = 'topic_conflict';
          err.body = {current: {...server, docMarkdown: '基线。 他人。', contextVersion: 2, updatedAt: '2026-12-16T10:01:00Z', updatedBy: 'carol'}};
          throw err;
        }
        const b = JSON.parse(opts.body);
        server = {...server, ...b, contextVersion: server.contextVersion + 1, updatedAt: '2026-12-16T10:05:00Z'};
        return server;
      }
      if (opts.method === 'POST' && url.endsWith('/follow-up')) return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true};
      if (opts.method === 'POST' && url.endsWith('/accept')) return {id: 'ar_1', env: 'local_sample', stage: 'business_accepted'};
      if (url.endsWith('/delivery-sheet')) return {deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 0}, currentCandidate: {id: 'c1', versionLabel: 'V1', round: 1, verificationStatus: 'passed', isCurrent: true}};
      return {topic: {...server}, entries: [], sources: [], commands: []};
    },
  });
  ui.detail = {
    topic: {...server}, entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 0}, currentCandidate: {id: 'c1', versionLabel: 'V1', round: 1, verificationStatus: 'passed', isCurrent: true}},
  };
  ctx.collabRender();

  const follow = nodes.get('#ctFollow');
  const followBtn = follow.querySelector('button');
  assert.equal(followBtn.textContent, '提交修改要求');

  const doc = nodes.get('#ctDoc');
  doc.elements.title.value = '周报';
  doc.elements.status.value = 'active';
  doc.elements.docMarkdown.value = '基线。 请增加空表测试。';
  doc.oninput();
  assert.equal(followBtn.textContent, '保存文档并提交返修');

  drafts.followUps.ct_82 = {candidateId: 'c1', parentEntryId: 'c1', expectedRound: 1, text: '按新正文修订', requestId: 'fu-req-82'};
  follow.elements.text.value = '按新正文修订';

  // Conflict on PUT -> 0 /follow-up calls, both drafts preserved with same requestId.
  await follow.onsubmit({preventDefault() {}});
  assert.equal(calls.filter(c => c.url.endsWith('/follow-up')).length, 0);
  assert.equal(nodes.get('#ctConflictPanel').hidden, false);
  assert.ok(drafts.docDrafts.ct_82);
  assert.equal(drafts.followUps.ct_82.requestId, 'fu-req-82');

  // Resolve cleanly and submit -> PUT then /follow-up with new contextVersion & same requestId.
  failPutConflict = false;
  server = {...server, contextVersion: 2, updatedAt: '2026-12-16T10:02:00Z'};
  ui.detail.topic = {...server};
  ui.detail.remoteConflict = null;
  drafts.docDrafts.ct_82.expectedContextVersion = 2;
  drafts.docDrafts.ct_82.expectedUpdatedAt = server.updatedAt;
  await follow.onsubmit({preventDefault() {}});
  const fuCall = calls.find(c => c.url.endsWith('/follow-up'));
  assert.ok(fuCall);
  assert.equal(fuCall.body.expectedContextVersion, 3, '/follow-up must bind to saved v3');
  assert.equal(fuCall.body.requestId, 'fu-req-82', 'retry must reuse requestId');
  assert.equal(server.docMarkdown, '基线。 请增加空表测试。');

  // collabAccept must NOT auto-save a dirty doc draft.
  calls.length = 0;
  drafts.docDrafts.ct_82 = {title: '周报', status: 'active', docMarkdown: '未保存的新草稿', expectedContextVersion: 3};
  await ctx.collabAccept(ui.detail.topic, {id: 'c1', versionLabel: 'V1', round: 1, verificationStatus: 'passed', isCurrent: true}, null);
  const docPuts = calls.filter(c => c.method === 'PUT' && c.body?.docMarkdown !== undefined);
  assert.equal(docPuts.length, 0, 'collabAccept must never auto-save unrelated doc draft');
});
