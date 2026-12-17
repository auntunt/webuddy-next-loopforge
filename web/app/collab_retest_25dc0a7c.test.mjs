import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({user = {id: 2, loginName: 'bob', name: '乙'}, apiHandler, sessionData = {}, confirmFn} = {}) {
  const nodes = new Map();
  const toasts = [];
  const confirms = [];
  const storage = {...sessionData};
  const makeNode = (id = '') => {
    const classes = new Set();
    return {
      id, name: '', value: '', checked: false, type: '', readOnly: false,
      dataset: {}, elements: {}, hidden: false, disabled: false, textContent: '', title: '', placeholder: '', scrollTop: 0, isConnected: true, _html: '',
      _children: new Map(), _radios: [], _attrs: new Map(), _classes: classes, _composing: false,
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
        for (const [, tagAttrs, cid, tailAttrs] of this._html.matchAll(/<(\w+)[^>]* id="([\w-]+)"([^>]*)>/g)) {
          const child = makeNode(cid);
          if (tagAttrs === 'button' && /\bdisabled\b/.test(tailAttrs)) child.disabled = true;
          this._children.set('#' + cid, child);
        }
        if (this._html.includes('data-follow')) {
          this._children.set('[data-follow]', makeNode('followTrigger'));
        }
      },
      querySelector(sel) {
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
      for (const [, id] of html.matchAll(/ id="([\w-]+)"/g)) {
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
    refreshCollabInboxBadge() {},
    state: {projectFilter: 'proj-p', currentUser: user, data: {projects: [{id: 'proj-p', name: 'P', ownerId: 1}]}},
    document: {hidden: false, activeElement: null},
    navigator: {clipboard: {async writeText() {}}},
    setInterval: () => 1, clearInterval() {},
    MutationObserver: class { observe() {} disconnect() {} },
    toast: (msg, type, dur) => toasts.push({msg: String(msg), type, dur}),
    afConfirm: async msg => { confirms.push(String(msg)); return confirmImpl(msg); },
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
  return {ctx, ui, drafts, nodes, calls, toasts, confirms, storage, setConfirm: fn => { confirmImpl = fn; }};
}

function hydrateDoc(nodes, t) {
  const doc = nodes.get('#ctDoc');
  doc.elements.title.value = t.title ?? '';
  doc.elements.status.value = t.status ?? 'draft';
  doc.elements.docMarkdown.value = t.docMarkdown ?? '';
  doc.elements.acceptanceCriteria.value = t.acceptanceCriteria ?? '';
  doc.elements.verifyCmd.value = t.verifyCmd ?? '';
  doc.elements.metricsJson.value = t.metricsJson ?? '';
  doc.elements.baseBranch.value = t.baseBranch ?? '';
  doc.elements.headCommitSha.value = t.headCommitSha ?? '';
  doc.elements.repositoryId.value = t.repositoryId ?? '';
  doc.elements.maxAttempts.value = String(t.maxAttempts || 3);
  doc.elements.maxDurationSec.value = String(t.maxDurationSec || 1800);
  return doc;
}

function makeDetail(topic) {
  return {
    topic: {...topic},
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {
      deliveryStage: 'business_accepted',
      currentCandidate: {id: 'c1', versionLabel: 'V1', round: 1, latestStage: 'business_accepted', receipts: [{stage: 'business_accepted', actorName: '甲'}]},
    },
    run: {id: 'r1', round: 1, status: 'done', verdict: 'done'},
  };
}

test('P0: reopen 409 topic_conflict updates memory and #ctDoc atomically; retry sends 0 PUT and uses v3', async () => {
  const v2 = {
    id: 'ct_123', projectId: 'proj-p', title: '本周数据交办', status: 'resolved',
    docMarkdown: '导出 result.csv。', acceptanceCriteria: '采用 UTC 时间汇总', verifyCmd: '', metricsJson: '',
    activeRound: 1, contextVersion: 2, updatedAt: '2026-12-17T05:00:00Z',
    executorTool: 'codex', executorDeviceId: 'dev_a',
  };
  const v3 = {
    ...v2, title: '改为月度数据交办', acceptanceCriteria: '改为按上海时区汇总',
    contextVersion: 3, updatedAt: '2026-12-17T05:01:00Z',
  };
  let dispatchAttempt = 0;
  let releaseGet;
  const getGate = new Promise(r => { releaseGet = r; });
  const env = makeEnv({
    sessionData: {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_123: {candidateId: 'c1', candidateLabel: 'V1', expectedRound: 1, text: '需要增加空表测试。', requestId: 'fu-1'}},
      }),
    },
    apiHandler: async (url, opts) => {
      if (url.includes('/api/collab/inbox')) return {needsAction: [], summary: {totalNeedsAction: 0}};
      if (url.endsWith('/delivery-sheet')) { await getGate; return makeDetail(v3).sheet; }
      if (url.includes('rstack-summary')) { await getGate; return {run: makeDetail(v3).run}; }
      if ((!opts.method || opts.method === 'GET') && url.endsWith('/ct_123')) { await getGate; return makeDetail(v3); }
      if (opts.method === 'POST' && url.endsWith('/dispatch')) {
        dispatchAttempt++;
        const b = JSON.parse(opts.body);
        if (dispatchAttempt === 1) {
          assert.equal(b.expectedContextVersion, 2);
          assert.equal(b.expectedRound, 1);
          const err = new Error('文档已被更新');
          err.status = 409; err.code = 'topic_conflict';
          err.body = {code: 'topic_conflict', current: v3};
          throw err;
        }
        assert.equal(b.expectedContextVersion, 3, 'retry must dispatch with synced v3');
        assert.equal(b.expectedUpdatedAt, v3.updatedAt);
        assert.equal(b.expectedRound, 1);
        return {ok: true, run: {id: 'r2', round: 2}, command: {id: 'cmd2'}};
      }
      if (opts.method === 'PUT') throw new Error('unexpected PUT when user made no document edit');
      return {ok: true};
    },
  });
  env.ui.detail = makeDetail(v2);
  env.ctx.collabRender();
  const doc = hydrateDoc(env.nodes, v2);

  // Start first reopen while GET is delayed (Group 123).
  const firstClick = env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
  await new Promise(r => setTimeout(r, 15));
  // Even BEFORE GET unblocks, 409 current synced both memory AND visible #ctDoc inputs atomically and emitted warn toast.
  assert.equal(env.ui.detail.topic.title, '改为月度数据交办');
  assert.equal(env.ui.detail.topic.acceptanceCriteria, '改为按上海时区汇总');
  assert.equal(doc.elements.title.value, '改为月度数据交办');
  assert.equal(doc.elements.acceptanceCriteria.value, '改为按上海时区汇总');
  assert.equal(env.drafts.docDrafts.ct_123, undefined);
  assert.ok(env.toasts.some(t => t.msg.includes('确认期间议题内容已被同事更新')));
  assert.equal(env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').disabled, true, 'disabled while refresh is in flight');

  releaseGet();
  await firstClick;
  assert.equal(env.ui.detail.reopenSyncPending, false);
  assert.equal(env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').disabled, false);

  // Second reopen shows updated title (NOT "本地文档修改"), sends 0 PUTs, and dispatches once with v3.
  env.confirms.length = 0;
  await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
  assert.equal(env.confirms.length, 1);
  assert.ok(env.confirms[0].includes('改为月度数据交办'), env.confirms[0]);
  assert.ok(!env.confirms[0].includes('本地文档修改'), env.confirms[0]);
  assert.equal(env.calls.filter(c => c.method === 'PUT').length, 0);
  assert.equal(env.calls.filter(c => c.url.endsWith('/dispatch')).length, 2);
});

test('P0: reopen 409 without current and failed refresh keeps reopen blocked with retry-sync button until refresh succeeds', async () => {
  const v2 = {
    id: 'ct_syncfail', projectId: 'proj-p', title: '本周数据交办', status: 'resolved',
    docMarkdown: '导出 result.csv。', acceptanceCriteria: '采用 UTC 时间汇总', verifyCmd: '', metricsJson: '',
    activeRound: 1, contextVersion: 2, updatedAt: '2026-12-17T05:00:00Z',
    executorTool: 'codex', executorDeviceId: 'dev_a',
  };
  const v3 = {...v2, title: '改为月度数据交办', acceptanceCriteria: '改为按上海时区汇总', contextVersion: 3, updatedAt: '2026-12-17T05:01:00Z'};
  let allowGet = false;
  let dispatchCount = 0;
  const env = makeEnv({
    sessionData: {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_syncfail: {candidateId: 'c1', candidateLabel: 'V1', expectedRound: 1, text: '需要增加空表测试。', requestId: 'fu-1'}},
      }),
    },
    apiHandler: async (url, opts) => {
      if (url.includes('/api/collab/inbox')) return {needsAction: [], summary: {totalNeedsAction: 0}};
      if ((!opts.method || opts.method === 'GET') && url.endsWith('/ct_syncfail')) {
        if (!allowGet) throw new TypeError('Failed to fetch');
        return makeDetail(v3);
      }
      if (url.endsWith('/delivery-sheet')) return makeDetail(v3).sheet;
      if (url.includes('rstack-summary')) return {run: makeDetail(v3).run};
      if (opts.method === 'POST' && url.endsWith('/dispatch')) {
        dispatchCount++;
        if (dispatchCount === 1) {
          const err = new Error('conflict');
          err.status = 409; err.code = 'topic_conflict';
          err.body = {code: 'topic_conflict'}; // no current snapshot
          throw err;
        }
        return {ok: true, run: {id: 'r2', round: 2}, command: {id: 'cmd2'}};
      }
      return {ok: true};
    },
  });
  env.ui.detail = makeDetail(v2);
  env.ctx.collabRender();
  const doc = hydrateDoc(env.nodes, v2);

  await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
  assert.equal(env.ui.detail.reopenSyncPending, true);
  assert.ok(env.nodes.get('#ctFollowNotice').querySelector('#ctFollowRetrySync'), 'retry sync button must appear');
  assert.equal(env.drafts.followUps.ct_syncfail?.text, '需要增加空表测试。');

  // Clicking reopen while offline only retries sync; 0 confirms, 0 PUTs, 0 extra dispatches.
  env.confirms.length = 0;
  await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
  assert.equal(env.confirms.length, 0);
  assert.equal(dispatchCount, 1);
  assert.equal(env.calls.filter(c => c.method === 'PUT').length, 0);
  assert.equal(env.ui.detail.reopenSyncPending, true);

  // Restore network and click retry sync -> syncs v3 without auto-confirming or dispatching.
  allowGet = true;
  await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowRetrySync').onclick();
  assert.equal(env.ui.detail.reopenSyncPending, false);
  assert.equal(doc.elements.title.value, '改为月度数据交办');
  assert.equal(doc.elements.acceptanceCriteria.value, '改为按上海时区汇总');
  assert.equal(env.confirms.length, 0);
  assert.equal(dispatchCount, 1);

  // Subsequent reopen confirms updated title and succeeds with 0 PUTs.
  await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
  assert.equal(env.confirms.length, 1);
  assert.ok(env.confirms[0].includes('改为月度数据交办'));
  assert.equal(dispatchCount, 2);
  assert.equal(env.calls.filter(c => c.method === 'PUT').length, 0);
});

test('P0: collabSyncServerTopic preserves real unsaved local draft as conflict and ignores stale snapshots', () => {
  const v2 = {
    id: 'ct_dirty', projectId: 'proj-p', title: '周报', status: 'resolved',
    docMarkdown: '正文。', acceptanceCriteria: 'UTC', verifyCmd: '', metricsJson: '',
    activeRound: 1, contextVersion: 2, updatedAt: '2026-12-17T05:00:00Z',
  };
  const v3 = {...v2, title: '月报', acceptanceCriteria: '上海时区', contextVersion: 3, updatedAt: '2026-12-17T05:02:00Z'};
  const v1 = {...v2, title: '旧周报', contextVersion: 1, updatedAt: '2026-12-17T04:50:00Z'};
  const env = makeEnv();
  env.ui.detail = makeDetail(v2);
  env.ctx.collabRender();
  const doc = hydrateDoc(env.nodes, v2);

  // Stale snapshot rejected.
  assert.equal(env.ctx.collabSyncServerTopic(env.ui.detail, v1), 'stale');
  assert.equal(env.ui.detail.topic.title, '周报');

  // Real local edit preserved and surfaced in remoteConflict.
  doc.elements.acceptanceCriteria.value = '我的本地修改';
  doc.oninput();
  assert.equal(env.ctx.collabSyncServerTopic(env.ui.detail, v3), 'conflict');
  assert.equal(doc.elements.acceptanceCriteria.value, '我的本地修改');
  assert.equal(env.ui.detail.remoteConflict.acceptanceCriteria, '上海时区');
  assert.equal(env.drafts.docDrafts.ct_dirty.acceptanceCriteria, '我的本地修改');
});

test('P1: undoCarryOver strips only intact V1 block after editing V2, and confirms before discarding edits touching V1 or replace', async () => {
  const v1 = 'V1 的草稿，检查销售额。';
  const v2 = 'V2 已核对，请增加空表测试。';
  const makeV2Detail = () => ({
    topic: {id: 'ct_u', projectId: 'proj-p', title: '周报', status: 'active', docMarkdown: '导出', activeRound: 2, contextVersion: 2, updatedAt: '2026-12-17T01:00:00Z'},
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {deliveryStage: 'tech_ready', currentCandidate: {id: 'c2', versionLabel: 'V2', round: 2, verificationStatus: 'passed', isCurrent: true}},
  });

  // 1. Group 119: append V1, prepend new text to V2, undo -> strips only V1, keeps prepended text, restores previousDraft, persists across reload.
  const env = makeEnv({
    sessionData: {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_u: {candidateId: 'c2', candidateLabel: 'V2', parentEntryId: 'c2', expectedRound: 2, text: v2, requestId: 'req-v2', previousDraft: {text: v1, label: 'V1'}}},
      }),
    },
  });
  env.ui.detail = makeV2Detail();
  env.ctx.collabRender();
  const follow = env.nodes.get('#ctFollow');
  const notice = env.nodes.get('#ctFollowNotice');
  notice.querySelector('#ctFollowCarryOver').onclick();
  assert.equal(follow.elements.text.value, `${v2}\n\n${v1}`);

  follow.elements.text.value = `另请核对退款金额。${v2}\n\n${v1}`;
  follow.oninput();
  await notice.querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(env.confirms.length, 0, 'unambiguous undo must not prompt');
  assert.equal(follow.elements.text.value, `另请核对退款金额。${v2}`);
  assert.equal(env.drafts.followUps.ct_u.previousDraft?.text, v1);

  // Reload confirms both preserved V2 text and restored V1 previousDraft.
  const reloaded = makeEnv({sessionData: env.storage});
  reloaded.ui.detail = makeV2Detail();
  reloaded.ctx.collabRender();
  assert.equal(reloaded.nodes.get('#ctFollow').elements.text.value, `另请核对退款金额。${v2}`);
  assert.equal(reloaded.drafts.followUps.ct_u.previousDraft?.text, v1);

  // 2. New paragraph appended BELOW intact V1 block -> undo cleanly strips only V1 paragraph.
  const f2 = reloaded.nodes.get('#ctFollow');
  const n2 = reloaded.nodes.get('#ctFollowNotice');
  n2.querySelector('#ctFollowCarryOver').onclick();
  f2.elements.text.value = `另请核对退款金额。${v2}\n\n${v1}\n\n补充尾部段落。`;
  f2.oninput();
  await n2.querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(f2.elements.text.value, `另请核对退款金额。${v2}\n\n补充尾部段落。`);
  assert.equal(reloaded.confirms.length, 0);

  // 3. Modified V1 paragraph (ambiguous boundary) -> cancel keeps every character untouched; confirm restores pre-append text.
  n2.querySelector('#ctFollowCarryOver').onclick();
  const editedInline = `另请核对退款金额。${v2}\n\n${v1}另加一句。`;
  f2.elements.text.value = editedInline;
  f2.oninput();
  reloaded.setConfirm(async () => false);
  await n2.querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(reloaded.confirms.length, 1);
  assert.equal(f2.elements.text.value, editedInline, 'cancel must not lose a single character');
  assert.ok(reloaded.drafts.followUps.ct_u.undoCarryOver);

  reloaded.setConfirm(async () => true);
  await n2.querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(f2.elements.text.value, `另请核对退款金额。${v2}\n\n补充尾部段落。`);

  // 4. Replace then edit -> undo asks confirm; cancel preserves edit, confirm restores pre-replace text; unedited replace undoes directly.
  const envR = makeEnv({
    sessionData: {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_u: {candidateId: 'c2', candidateLabel: 'V2', parentEntryId: 'c2', expectedRound: 2, text: v2, requestId: 'req-v2', previousDraft: {text: v1, label: 'V1'}}},
      }),
    },
  });
  envR.ui.detail = makeV2Detail();
  envR.ctx.collabRender();
  envR.setConfirm(async () => true);
  await envR.nodes.get('#ctFollowNotice').querySelector('#ctFollowReplacePrev').onclick();
  assert.equal(envR.nodes.get('#ctFollow').elements.text.value, v1);
  envR.confirms.length = 0;
  envR.nodes.get('#ctFollow').elements.text.value = v1 + '已修改。';
  envR.nodes.get('#ctFollow').oninput();
  envR.setConfirm(async () => false);
  await envR.nodes.get('#ctFollowNotice').querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(envR.confirms.length, 1);
  assert.equal(envR.nodes.get('#ctFollow').elements.text.value, v1 + '已修改。');
  envR.setConfirm(async () => true);
  await envR.nodes.get('#ctFollowNotice').querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(envR.nodes.get('#ctFollow').elements.text.value, v2);
});
