import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function makeEnv({user = {id: 1, loginName: 'alice', name: '甲', isPlatformAdmin: true}, apiHandler, sessionData = {}, confirmFn} = {}) {
  const nodes = new Map();
  const toasts = [];
  const confirms = [];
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
  return {ctx, ui, drafts, nodes, calls, toasts, confirms, setConfirm: fn => { confirmImpl = fn; }};
}

function hydrateDoc(nodes, t) {
  const doc = nodes.get('#ctDoc');
  doc.elements.title.value = t.title ?? '';
  doc.elements.status.value = t.status ?? 'draft';
  doc.elements.docMarkdown.value = t.docMarkdown ?? '';
  doc.elements.acceptanceCriteria.value = t.acceptanceCriteria ?? '';
  doc.elements.verifyCmd.value = t.verifyCmd ?? '';
  doc.elements.metricsJson.value = t.metricsJson ?? '';
  doc.elements.maxAttempts.value = String(t.maxAttempts || 3);
  doc.elements.maxDurationSec.value = String(t.maxDurationSec || 1800);
  return doc;
}

test('P0-A: full snapshot backfills omitted clearable fields while partial patch preserves them; refresh clears DOM', async () => {
  const {ctx, ui, nodes} = makeEnv({
    apiHandler: url => {
      if (url.endsWith('/delivery-sheet')) return null;
      // Full snapshot omitting acceptanceCriteria (simulating legacy omitempty response).
      return {topic: {id: 'ct_a', title: '月表', status: 'draft', docMarkdown: '新版正文', contextVersion: 3, updatedAt: '2026-12-17T01:02:00Z'}, entries: [], sources: [], commands: []};
    },
  });
  const initial = {id: 'ct_a', projectId: 'proj-p', title: '月表', status: 'draft', docMarkdown: '旧正文', acceptanceCriteria: '仅已核验', verifyCmd: 'pytest', contextVersion: 2, updatedAt: '2026-12-17T01:00:00Z'};
  ui.detail = {topic: {...initial}, entries: [], sources: [], commands: [], rules: [], availableDevices: []};
  ctx.collabRender();
  const doc = hydrateDoc(nodes, initial);

  // Partial patch must preserve existing acceptanceCriteria.
  const partialTarget = {...initial};
  ctx.collabApplyTopicSnapshot(partialTarget, {id: 'ct_a', status: 'resolved'});
  assert.equal(partialTarget.acceptanceCriteria, '仅已核验');
  assert.equal(partialTarget.status, 'resolved');

  // Full snapshot refresh without acceptanceCriteria/verifyCmd clears both memory and DOM.
  await ctx.collabRefreshCards('ct_a');
  assert.equal(ui.detail.topic.acceptanceCriteria, '');
  assert.equal(ui.detail.topic.verifyCmd, '');
  assert.equal(doc.elements.acceptanceCriteria.value, '');
  assert.equal(doc.elements.verifyCmd.value, '');
});

test('P0-B: #ctSave and #ctAcceptTakeover and #ctStart all apply selected fieldChoice and block when unchosen', async () => {
  const base = '输出 CSV，保留表头。';
  const mine = base + '请用 UTF-8 编码。';
  const peer = base + '仅已核验。';

  const setup = (mode, early) => {
    let server = {id: 'ct_b', projectId: 'proj-p', title: '周报', status: 'draft', docMarkdown: '正文。', acceptanceCriteria: base, contextVersion: 2, updatedAt: '2026-12-17T01:00:00Z', updatedBy: 'bob'};
    const env = makeEnv({
      apiHandler: (url, opts) => {
        if (opts.method === 'PUT' && url.endsWith('/ct_b')) {
          const b = JSON.parse(opts.body);
          server = {...server, ...b, contextVersion: server.contextVersion + 1, updatedAt: '2026-12-17T01:05:00Z'};
          return server;
        }
        if (opts.method === 'POST' && (url.endsWith('/accept-takeover') || url.endsWith('/dispatch'))) {
          return {ok: true, targetDeviceName: 'A', topic: server};
        }
        if (url.endsWith('/delivery-sheet')) return null;
        return {topic: {...server}, entries: [], sources: [], commands: [], availableDevices: [{id: 'dev_a', name: 'A', tools: ['codex']}]};
      },
    });
    env.ui.detail = {
      topic: {...server}, entries: [], sources: [], commands: [], rules: [],
      availableDevices: [{id: 'dev_a', name: 'A', tools: ['codex']}], canHandoff: true,
      takeoverRequest: {id: 'to1', status: 'open', requestedBy: '乙', requestedByUserId: 2, assigneeUserId: 1, assigneeName: '甲'},
    };
    env.ctx.collabRender();
    const doc = hydrateDoc(env.nodes, server);
    if (early) { doc.elements.docMarkdown.value = '正文。 空表测试。'; doc.oninput(); }
    doc.elements.acceptanceCriteria.value = mine;
    doc.oninput();
    server = {...server, acceptanceCriteria: peer, contextVersion: 3, updatedAt: '2026-12-17T01:02:00Z'};
    env.ui.detail.remoteConflict = {...server};
    env.ctx.collabRenderConflictPanel(env.ui.detail.topic);
    if (!early) { doc.elements.docMarkdown.value = '正文。 空表测试。'; doc.oninput(); }
    return {env, doc, getServer: () => server};
  };

  // Unchosen radio blocks #ctSave and names 验收条件.
  {
    const {env, doc} = setup('save', false);
    await doc.onsubmit({preventDefault() {}});
    assert.equal(env.calls.filter(c => c.method === 'PUT').length, 0);
    assert.ok(env.toasts.some(m => m.includes('验收条件')));
  }

  // Group 96: choose both -> click #ctSave -> saves merged criteria.
  {
    const {env, doc} = setup('save', false);
    const r = env.nodes.get('#ctConflictPanel').querySelectorAll('input[type="radio"]').find(x => x.value === 'both');
    r.checked = true; r.onchange();
    await doc.onsubmit({preventDefault() {}});
    const put = env.calls.find(c => c.method === 'PUT');
    assert.ok(put);
    assert.ok(put.body.acceptanceCriteria.includes('仅已核验') && put.body.acceptanceCriteria.includes('UTF-8'));
    assert.equal(put.body.docMarkdown, '正文。 空表测试。');
  }

  // Group 98 & 99: choose remote -> click #ctAcceptTakeover -> saves remote criteria (not mine).
  for (const early of [false, true]) {
    const {env} = setup('take', early);
    const r = env.nodes.get('#ctConflictPanel').querySelectorAll('input[type="radio"]').find(x => x.value === 'remote');
    r.checked = true; r.onchange();
    await env.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
    const put = env.calls.find(c => c.method === 'PUT');
    assert.ok(put, `early=${early}: expected PUT`);
    assert.equal(put.body.acceptanceCriteria, peer, `early=${early}: must apply remote choice`);
    assert.equal(put.body.docMarkdown, '正文。 空表测试。');
    assert.equal(env.calls.filter(c => c.url.endsWith('/accept-takeover')).length, 1);
  }

  // #ctStart also honors fieldChoice (remote).
  {
    const {env} = setup('start', false);
    env.ui.detail.takeoverRequest = null;
    env.nodes.get('#ctTool').value = 'codex';
    const r = env.nodes.get('#ctConflictPanel').querySelectorAll('input[type="radio"]').find(x => x.value === 'remote');
    r.checked = true; r.onchange();
    await env.nodes.get('#ctStart').onclick();
    const put = env.calls.find(c => c.method === 'PUT');
    assert.ok(put);
    assert.equal(put.body.acceptanceCriteria, peer);
    assert.equal(env.calls.filter(c => c.url.endsWith('/dispatch')).length, 1);
  }
});

test('P1-C: stale V1 draft shows #ctFollowNotice on V2 arrival, and clicking V2 [data-follow] rebinds with previousDraft', async () => {
  const sessionData = {
    'webuddy:collab:drafts:v1': JSON.stringify({
      followUps: {ct_c: {candidateId: 'c1', candidateLabel: 'V1', parentEntryId: 'c1', expectedRound: 1, text: 'V1 旧草稿', requestId: 'req-v1'}},
    }),
  };
  const {ctx, ui, drafts, nodes, calls} = makeEnv({
    sessionData,
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/follow-up')) return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true};
      return {topic: {...ui.detail.topic}, entries: [], sources: [], commands: []};
    },
  });
  ui.detail = {
    topic: {id: 'ct_c', projectId: 'proj-p', title: '周报', status: 'active', docMarkdown: '导出', activeRound: 2, contextVersion: 1, updatedAt: '2026-12-17T01:00:00Z'},
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {deliveryStage: 'tech_ready', currentCandidate: {id: 'c2', versionLabel: 'V2', round: 2, verificationStatus: 'passed', isCurrent: true}},
  };
  ctx.collabRender();

  const follow = nodes.get('#ctFollow');
  const notice = nodes.get('#ctFollowNotice');
  assert.equal(follow.hidden, true, 'stale V1 form must stay hidden on V2');
  assert.equal(notice.hidden, false);
  assert.ok(notice.innerHTML.includes('你有一份针对 V1 的未发送意见'));
  assert.ok(notice.innerHTML.includes('带到 V2 修改'));

  // Clicking "带到 V2 修改" preserves text and generates fresh V2 binding & requestId.
  notice.querySelector('#ctFollowCarryOver').onclick();
  assert.equal(follow.hidden, false);
  assert.equal(drafts.followUps.ct_c.candidateId, 'c2');
  assert.equal(drafts.followUps.ct_c.expectedRound, 2);
  assert.notEqual(drafts.followUps.ct_c.requestId, 'req-v1');
  assert.equal(drafts.followUps.ct_c.text, 'V1 旧草稿');

  // Clicking V2 [data-follow] directly when stale opens empty V2 draft while keeping previousDraft.
  drafts.followUps.ct_c = {candidateId: 'c1', candidateLabel: 'V1', parentEntryId: 'c1', expectedRound: 1, text: 'V1 旧草稿', requestId: 'req-v1'};
  ctx.collabSyncFollowUpForm(ui.detail.topic);
  nodes.get('#ctResult').querySelector('[data-follow]').onclick();
  assert.equal(follow.hidden, false);
  assert.equal(drafts.followUps.ct_c.candidateId, 'c2');
  assert.equal(drafts.followUps.ct_c.text, '');
  assert.equal(drafts.followUps.ct_c.previousDraft.text, 'V1 旧草稿');
  assert.equal(notice.hidden, false);

  // Typing new V2 feedback and submitting targets c2 with round 2 and fresh requestId.
  follow.elements.text.value = 'V2 新意见';
  follow.oninput();
  await follow.onsubmit({preventDefault() {}});
  const fu = calls.find(c => c.url.endsWith('/follow-up'));
  assert.ok(fu);
  assert.equal(fu.body.candidateId, 'c2');
  assert.equal(fu.body.expectedRound, 2);
  assert.equal(fu.body.feedback, 'V2 新意见');
  assert.notEqual(fu.body.requestId, 'req-v1');
  assert.equal(fu.body.previousDraft, undefined);
});

test('UX-1 & UX-2: primary artifacts render above <details>; status-only accept reopens in 1 confirmation', async () => {
  const {ctx, ui, nodes, calls, confirms} = makeEnv({
    sessionData: {
      'webuddy:collab:drafts:v1': JSON.stringify({
        docDrafts: {
          ct_u: {
            title: '周报', status: 'active', docMarkdown: '正文。 补边界。', acceptanceCriteria: '仅已核验',
            expectedContextVersion: 1, expectedUpdatedAt: '2026-12-17T01:00:00Z', baseDocMarkdown: '正文。',
            baseFields: {title: '周报', status: 'active', docMarkdown: '正文。', baseBranch: '', headCommitSha: '', repositoryId: '', metricsJson: '', acceptanceCriteria: '仅已核验', verifyCmd: '', maxAttempts: '3', maxDurationSec: '1800'},
          },
        },
        followUps: {ct_u: {candidateId: 'c1', candidateLabel: 'V1', text: '补空表测试', requestId: 'fu-1'}},
      }),
    },
    apiHandler: (url, opts) => {
      if (opts.method === 'PUT' && url.endsWith('/ct_u')) {
        const b = JSON.parse(opts.body);
        assert.equal(b.status, 'resolved', 'doc save before reopen must not prematurely revert resolved status');
        return {...ui.detail.topic, ...b, contextVersion: 2, updatedAt: '2026-12-17T01:05:00Z'};
      }
      if (opts.method === 'POST' && url.endsWith('/dispatch')) return {ok: true, run: {round: 2}};
      return {topic: {...ui.detail.topic}, entries: [], sources: [], commands: []};
    },
  });
  ui.detail = {
    topic: {id: 'ct_u', projectId: 'proj-p', title: '周报', status: 'resolved', docMarkdown: '正文。', acceptanceCriteria: '仅已核验', contextVersion: 1, updatedAt: '2026-12-17T01:02:00Z', executorTool: 'codex', executorDeviceId: 'dev_a'},
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {
      deliveryStage: 'business_accepted',
      deliverableContract: {expectedFiles: ['result.csv']},
      currentCandidate: {
        id: 'c1', versionLabel: 'V1', latestStage: 'business_accepted',
        receipts: [{stage: 'business_accepted', actorName: '甲'}],
        artifacts: [
          {path: 'notes.log', url: '/dl/notes.log'},
          {path: 'result.csv', url: '/dl/result.csv', preview: 'id\nA\nC'},
        ],
      },
    },
  };
  ctx.collabRender();

  // UX-1: result.csv appears before <details> and before notes.log without duplication.
  const resHtml = nodes.get('#ctResult').innerHTML;
  const detailsIdx = resHtml.indexOf('<details><summary>查看产物与技术细节</summary>');
  const csvIdx = resHtml.indexOf('result.csv');
  const logIdx = resHtml.indexOf('notes.log');
  assert.ok(detailsIdx > 0 && csvIdx > 0 && csvIdx < detailsIdx, 'primary artifact must render above details');
  assert.ok(csvIdx < logIdx, 'expected deliverable must sort before auxiliary artifact');
  assert.equal(resHtml.match(/class="ct-artifact-row"/g)?.length, 2, 'artifacts must not be duplicated');

  // UX-2: peer only changed status active->resolved; reload auto-rebases status-only draft, so reopen takes 1 confirm.
  assert.equal(ui.detail.remoteConflict, null);
  await nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
  assert.equal(confirms.length, 1);
  assert.ok(confirms[0].includes('V1') && confirms[0].includes('V2'));
  assert.equal(calls.filter(c => c.method === 'PUT').length, 1);
  assert.equal(calls.filter(c => c.url.endsWith('/dispatch')).length, 1);
});
