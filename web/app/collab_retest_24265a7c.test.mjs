import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function unesc(s) {
  return String(s ?? '').replaceAll('&quot;', '"').replaceAll('&gt;', '>').replaceAll('&lt;', '<').replaceAll('&amp;', '&');
}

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
      _children: new Map(), _radios: [], _attrs: new Map(), _classes: classes, _scrolled: 0,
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
        for (const [, cid] of this._html.matchAll(/ id="([\w-]+)"/g)) {
          this._children.set('#' + cid, makeNode(cid));
        }
        for (const [, field] of this._html.matchAll(/data-conflict-field="([^"]+)"/g)) {
          this._children.set(`[data-conflict-field="${field}"]`, makeNode('cf_' + field));
        }
        for (const [, name, val, rest] of this._html.matchAll(/<input[^>]*type="radio"[^>]*name="([^"]+)"[^>]*value="([^"]+)"([^>]*)>/g)) {
          const r = makeNode('');
          r.type = 'radio'; r.name = name; r.value = val; r.checked = /\bchecked\b/.test(rest);
          const fpMatch = rest.match(/data-fp="([^"]*)"/);
          if (fpMatch) {
            const fp = unesc(fpMatch[1]);
            r.dataset.fp = fp;
            r._attrs.set('data-fp', fp);
          }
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
      setAttribute(k, v) { this._attrs.set(k, String(v)); if (k === 'data-fp') this.dataset.fp = String(v); },
      getAttribute(k) { return this._attrs.get(k) ?? null; },
      checkValidity: () => true, reportValidity: () => true,
      focus() {}, scrollIntoView() { this._scrolled++; }, select() {}, reset() {},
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
  doc.elements.maxAttempts.value = String(t.maxAttempts || 3);
  doc.elements.maxDurationSec.value = String(t.maxDurationSec || 1800);
  return doc;
}

function makeResolvedDetail(overrides = {}) {
  return {
    topic: {
      id: 'ct_r', projectId: 'proj-p', title: '本周数据交办', status: 'resolved',
      docMarkdown: '导出 result.csv。', acceptanceCriteria: '', verifyCmd: '', metricsJson: '',
      activeRound: 1, contextVersion: 2, updatedAt: '2026-12-17T02:00:00Z',
      executorTool: 'codex', executorDeviceId: 'dev_a',
      ...(overrides.topic || {}),
    },
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {
      deliveryStage: 'business_accepted',
      currentCandidate: {id: 'c1', versionLabel: 'V1', round: 1, latestStage: 'business_accepted', receipts: [{stage: 'business_accepted', actorName: '甲'}]},
      ...(overrides.sheet || {}),
    },
    run: overrides.run ?? {id: 'r1', round: 1, status: 'done', verdict: 'done'},
  };
}

test('P0-1: reopen dialog freezes snapshot; peer edit or peer V2 blocks with 0 dispatch and keeps draft', async () => {
  // 1a. Peer edits title and acceptanceCriteria while confirm dialog is open (Group 114).
  {
    const sessionData = {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_r: {candidateId: 'c1', candidateLabel: 'V1', expectedRound: 1, text: '需要增加空表测试。', requestId: 'fu-1'}},
      }),
    };
    const env = makeEnv({sessionData});
    env.ui.detail = makeResolvedDetail();
    env.ctx.collabRender();
    hydrateDoc(env.nodes, env.ui.detail.topic);
    env.setConfirm(async () => {
      // Simulate poll updating topic to peer's v3 while modal stays open.
      Object.assign(env.ui.detail.topic, {
        title: '改为月度数据交办', acceptanceCriteria: '改为按上海时区汇总',
        contextVersion: 3, updatedAt: '2026-12-17T02:03:00Z',
      });
      return true;
    });
    await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
    assert.equal(env.calls.filter(c => c.url.endsWith('/dispatch')).length, 0, 'must not dispatch after peer edit');
    assert.equal(env.drafts.followUps.ct_r?.text, '需要增加空表测试。', 'draft must stay preserved');
    assert.ok(env.toasts.some(m => m.includes('本周数据交办') && m.includes('改为月度数据交办')));
    assert.ok(env.nodes.get('#ctFollowNotice').innerHTML.includes('改为月度数据交办'), 'inline notice must persist after toast fades');
    assert.ok(!env.toasts.some(m => m.includes('已带上原草稿新开一轮执行')));
  }

  // 1b. Peer starts V2 while confirm dialog is open (Group 115).
  {
    const sessionData = {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_r: {candidateId: 'c1', candidateLabel: 'V1', expectedRound: 1, text: '需要增加空表测试。', requestId: 'fu-1'}},
      }),
    };
    const env = makeEnv({sessionData});
    env.ui.detail = makeResolvedDetail();
    env.ctx.collabRender();
    env.setConfirm(async () => {
      Object.assign(env.ui.detail.topic, {status: 'active', activeRound: 2, contextVersion: 3, updatedAt: '2026-12-17T02:04:00Z'});
      env.ui.detail.run = {id: 'r2', round: 2, status: 'running', verdict: 'running'};
      return true;
    });
    await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
    assert.equal(env.calls.filter(c => c.url.endsWith('/dispatch')).length, 0, 'must not dispatch when peer already started V2');
    assert.equal(env.drafts.followUps.ct_r?.text, '需要增加空表测试。');
    assert.ok(env.toasts.some(m => m.includes('V2') && m.includes('尚未加入本轮')));
    assert.ok(env.nodes.get('#ctFollowNotice').innerHTML.includes('需要增加空表测试。'));
    assert.equal(env.nodes.get('#ctFollow').hidden, true);
  }

  // 1c. Unpolled tab sends frozen snapshot (including expectedRound=1); server 409 run_already_active keeps draft.
  {
    const sessionData = {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_r: {candidateId: 'c1', candidateLabel: 'V1', expectedRound: 1, text: '需要增加空表测试。', requestId: 'fu-1'}},
      }),
    };
    const env = makeEnv({
      sessionData,
      apiHandler: (url, opts) => {
        if (opts.method === 'POST' && url.endsWith('/dispatch')) {
          const b = JSON.parse(opts.body);
          assert.equal(b.expectedContextVersion, 2);
          assert.equal(b.expectedUpdatedAt, '2026-12-17T02:00:00Z');
          assert.equal(b.expectedRound, 1);
          const err = new Error('当前已有第 2 轮正在执行');
          err.status = 409; err.code = 'run_already_active';
          err.body = {code: 'run_already_active', alreadyActive: true, run: {round: 2}, current: {...env.ui.detail.topic, status: 'active', activeRound: 2, contextVersion: 3}};
          throw err;
        }
        return makeResolvedDetail({topic: {status: 'active', activeRound: 2, contextVersion: 3}, run: {id: 'r2', round: 2, status: 'running', verdict: 'running'}});
      },
    });
    env.ui.detail = makeResolvedDetail();
    env.ctx.collabRender();
    await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
    assert.equal(env.drafts.followUps.ct_r?.text, '需要增加空表测试。');
    assert.ok(env.toasts.some(m => m.includes('V2') && m.includes('尚未加入本轮')));
    assert.ok(!env.toasts.some(m => m.includes('已带上原草稿新开一轮执行')));
  }

  // 1d. Legacy 200 alreadyActive response must NEVER clear draft or emit fake success toast.
  {
    const sessionData = {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_r: {candidateId: 'c1', candidateLabel: 'V1', expectedRound: 1, text: '需要增加空表测试。', requestId: 'fu-1'}},
      }),
    };
    const env = makeEnv({
      sessionData,
      apiHandler: (url, opts) => {
        if (opts.method === 'POST' && url.endsWith('/dispatch')) return {ok: true, alreadyActive: true, run: {round: 2}};
        return makeResolvedDetail({topic: {status: 'active', activeRound: 2, contextVersion: 3}, run: {id: 'r2', round: 2, status: 'running', verdict: 'running'}});
      },
    });
    env.ui.detail = makeResolvedDetail();
    env.ctx.collabRender();
    await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
    assert.equal(env.drafts.followUps.ct_r?.text, '需要增加空表测试。');
    assert.ok(!env.toasts.some(m => m.includes('已带上原草稿新开一轮执行')));
  }

  // 1e. Same requestId is reused across transient network retry; 200 replay clears draft cleanly.
  {
    let attempt = 0;
    const seenReqIds = [];
    const sessionData = {
      'webuddy:collab:drafts:v1': JSON.stringify({
        followUps: {ct_r: {candidateId: 'c1', candidateLabel: 'V1', expectedRound: 1, text: '补单测', requestId: 'fu-1'}},
      }),
    };
    const env = makeEnv({
      sessionData,
      apiHandler: (url, opts) => {
        if (opts.method === 'POST' && url.endsWith('/dispatch')) {
          attempt++;
          seenReqIds.push(JSON.parse(opts.body).requestId);
          if (attempt === 1) throw new TypeError('Failed to fetch');
          return {ok: true, replay: true, run: {id: 'r2', round: 2}, command: {id: 'cmd2'}};
        }
        return makeResolvedDetail({topic: {status: 'active', activeRound: 2, contextVersion: 3}, run: {id: 'r2', round: 2, status: 'running', verdict: 'running'}});
      },
    });
    env.ui.detail = makeResolvedDetail();
    env.ctx.collabRender();
    await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
    assert.equal(env.drafts.followUps.ct_r?.text, '补单测', 'draft kept after network drop');
    await env.nodes.get('#ctFollowNotice').querySelector('#ctFollowReopen').onclick();
    assert.equal(seenReqIds.length, 2);
    assert.equal(seenReqIds[0], seenReqIds[1], 'retry must reuse reopenRequestId');
    assert.equal(env.drafts.followUps.ct_r, undefined, 'replay clears draft');
  }
});

test('P0-2: fieldChoices bind to exact field fingerprint and allowed options; hidden both or stale remote cannot submit', async () => {
  const base = '输出 CSV，保留表头。';
  const mine = base + '请用 UTF-8 编码。';
  const peerV3 = base + '仅已核验。';
  const peerV4Wide = base + '导出全部订单。';

  const setup = () => {
    let server = {id: 'ct_f', projectId: 'proj-p', title: '周报', status: 'draft', docMarkdown: '正文。', acceptanceCriteria: base, contextVersion: 2, updatedAt: '2026-12-17T01:00:00Z', updatedBy: 'bob'};
    const env = makeEnv({
      apiHandler: (url, opts) => {
        if (opts.method === 'PUT' && url.endsWith('/ct_f')) {
          const b = JSON.parse(opts.body);
          server = {...server, ...b, contextVersion: server.contextVersion + 1, updatedAt: '2026-12-17T01:10:00Z'};
          return server;
        }
        if (opts.method === 'POST' && url.endsWith('/accept-takeover')) return {ok: true, targetDeviceName: 'A', topic: server};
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
    doc.elements.acceptanceCriteria.value = mine;
    doc.oninput();
    server = {...server, acceptanceCriteria: peerV3, contextVersion: 3, updatedAt: '2026-12-17T01:02:00Z'};
    env.ui.detail.remoteConflict = {...server};
    env.ctx.collabRenderConflictPanel(env.ui.detail.topic);
    return {env, doc, setServer: next => { server = next; env.ui.detail.remoteConflict = {...next}; env.ctx.collabRenderConflictPanel(env.ui.detail.topic); }, getServer: () => server};
  };

  // Group 110: choose both on v3 -> peer clears to "" on v4 -> both hidden -> #ctAcceptTakeover / #ctSave / #ctConflictMergeSave all block.
  {
    const {env, doc, setServer, getServer} = setup();
    const panel = env.nodes.get('#ctConflictPanel');
    const both = panel.querySelectorAll('input[type="radio"]').find(r => r.value === 'both');
    both.checked = true; both.onchange();
    // Unrelated docMarkdown edit must NOT invalidate acceptanceCriteria choice.
    doc.elements.docMarkdown.value = '正文。 补一行。';
    doc.oninput();
    assert.equal(env.drafts.docDrafts.ct_f.fieldChoices.acceptanceCriteria.value, 'both');

    // Peer clears acceptanceCriteria on v4.
    setServer({...getServer(), acceptanceCriteria: '', contextVersion: 4, updatedAt: '2026-12-17T01:04:00Z'});
    const radios = panel.querySelectorAll('input[type="radio"]');
    assert.deepEqual(radios.map(r => [r.value, r.checked]), [['local', false], ['remote', false]]);
    assert.ok(panel.innerHTML.includes('内容已更新，请重新选择'));

    await env.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
    await doc.onsubmit({preventDefault() {}});
    await panel.querySelector('#ctConflictMergeSave').onclick();
    assert.equal(env.calls.filter(c => c.method === 'PUT').length, 0);
    assert.equal(env.calls.filter(c => c.url.endsWith('/accept-takeover')).length, 0);

    // Even a manually injected stale DOM radio check with old fp or legacy bare string cannot submit.
    env.drafts.docDrafts.ct_f.fieldChoices = {acceptanceCriteria: 'both'};
    radios[0].checked = true;
    radios[0].dataset.fp = 'stale-fp';
    await env.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
    assert.equal(env.calls.filter(c => c.method === 'PUT').length, 0);

    // Selecting local on v4 succeeds in 1 click.
    const freshLocal = panel.querySelectorAll('input[type="radio"]').find(r => r.value === 'local');
    freshLocal.checked = true; freshLocal.onchange();
    await env.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
    assert.equal(env.calls.find(c => c.method === 'PUT').body.acceptanceCriteria, mine);
    assert.equal(env.calls.filter(c => c.url.endsWith('/accept-takeover')).length, 1);
  }

  // Group 112: choose remote on v3 -> peer widens scope on v4 -> choice invalidated, blocks until re-selected.
  {
    const {env, doc, setServer, getServer} = setup();
    const panel = env.nodes.get('#ctConflictPanel');
    doc.elements.docMarkdown.value = '正文。 补空表。';
    doc.oninput();
    const rem3 = panel.querySelectorAll('input[type="radio"]').find(r => r.value === 'remote');
    rem3.checked = true; rem3.onchange();
    setServer({...getServer(), acceptanceCriteria: peerV4Wide, contextVersion: 4, updatedAt: '2026-12-17T01:04:00Z'});
    const radios = panel.querySelectorAll('input[type="radio"]');
    assert.deepEqual(radios.map(r => [r.value, r.checked]), [['local', false], ['remote', false], ['both', false]]);
    await env.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
    assert.equal(env.calls.filter(c => c.method === 'PUT').length, 0);
    assert.equal(env.calls.filter(c => c.url.endsWith('/accept-takeover')).length, 0);

    const rem4 = panel.querySelectorAll('input[type="radio"]').find(r => r.value === 'remote');
    rem4.checked = true; rem4.onchange();
    await env.nodes.get('#ctDevicePicker').querySelector('#ctAcceptTakeover').onclick();
    assert.equal(env.calls.find(c => c.method === 'PUT').body.acceptanceCriteria, peerV4Wide);
    assert.equal(env.calls.filter(c => c.url.endsWith('/accept-takeover')).length, 1);
  }
});

test('P1-3: V2 previousDraft fills when empty, appends with undo when non-empty, and guards explicit replace with confirm', async () => {
  const makeV2Detail = () => ({
    topic: {id: 'ct_v', projectId: 'proj-p', title: '周报', status: 'active', docMarkdown: '导出', activeRound: 2, contextVersion: 2, updatedAt: '2026-12-17T01:00:00Z'},
    entries: [], sources: [], commands: [], rules: [], availableDevices: [],
    sheet: {deliveryStage: 'tech_ready', currentCandidate: {id: 'c2', versionLabel: 'V2', round: 2, verificationStatus: 'passed', isCurrent: true}},
  });

  // Non-empty V2 input -> default click appends, persists across reload, supports undo, cancel replace keeps text intact, submit once to V2.
  const initialSession = {
    'webuddy:collab:drafts:v1': JSON.stringify({
      followUps: {
        ct_v: {
          candidateId: 'c2', candidateLabel: 'V2', parentEntryId: 'c2', expectedRound: 2,
          text: 'V2 已核对，请增加空表测试。', requestId: 'req-v2',
          previousDraft: {text: 'V1 的草稿，检查销售额。', label: 'V1'},
        },
      },
    }),
  };
  const env = makeEnv({
    sessionData: initialSession,
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/follow-up')) return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true};
      return makeV2Detail();
    },
  });
  env.ui.detail = makeV2Detail();
  env.ctx.collabRender();

  const notice = env.nodes.get('#ctFollowNotice');
  const follow = env.nodes.get('#ctFollow');
  assert.ok(notice.innerHTML.includes('追加 V1 草稿'));
  assert.ok(notice.innerHTML.includes('替换当前意见'));

  // Cancel explicit replace -> not a single character changed.
  env.setConfirm(async () => false);
  await notice.querySelector('#ctFollowReplacePrev').onclick();
  assert.equal(follow.elements.text.value, 'V2 已核对，请增加空表测试。');
  assert.equal(env.drafts.followUps.ct_v.previousDraft.text, 'V1 的草稿，检查销售额。');

  // Default carry-over appends with blank line and saves undoCarryOver.
  notice.querySelector('#ctFollowCarryOver').onclick();
  const expectedCombined = 'V2 已核对，请增加空表测试。\n\nV1 的草稿，检查销售额。';
  assert.equal(follow.elements.text.value, expectedCombined);
  assert.equal(env.drafts.followUps.ct_v.previousDraft, undefined);
  assert.equal(env.drafts.followUps.ct_v.undoCarryOver.prevText, 'V2 已核对，请增加空表测试。');

  // Reload simulation preserves combined text and undo button.
  const env2 = makeEnv({
    sessionData: env.storage,
    apiHandler: (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/follow-up')) return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true};
      return makeV2Detail();
    },
  });
  env2.ui.detail = makeV2Detail();
  env2.ctx.collabRender();
  assert.equal(env2.nodes.get('#ctFollow').elements.text.value, expectedCombined);
  assert.ok(env2.nodes.get('#ctFollowNotice').querySelector('#ctFollowUndoCarryOver'));

  // Undo restores exact original V2 text and V1 previousDraft.
  env2.nodes.get('#ctFollowNotice').querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(env2.nodes.get('#ctFollow').elements.text.value, 'V2 已核对，请增加空表测试。');
  assert.equal(env2.drafts.followUps.ct_v.previousDraft.text, 'V1 的草稿，检查销售额。');

  // Confirm explicit replace replaces with V1 and keeps undo.
  env2.setConfirm(async () => true);
  await env2.nodes.get('#ctFollowNotice').querySelector('#ctFollowReplacePrev').onclick();
  assert.equal(env2.nodes.get('#ctFollow').elements.text.value, 'V1 的草稿，检查销售额。');
  env2.nodes.get('#ctFollowNotice').querySelector('#ctFollowUndoCarryOver').onclick();
  assert.equal(env2.nodes.get('#ctFollow').elements.text.value, 'V2 已核对，请增加空表测试。');

  // Empty box directly fills V1 draft without replace button or undo bar.
  const f2 = env2.nodes.get('#ctFollow');
  f2.elements.text.value = '';
  f2.oninput();
  assert.ok(env2.nodes.get('#ctFollowNotice').innerHTML.includes('带入 V1 草稿'));
  assert.equal(env2.nodes.get('#ctFollowNotice').querySelector('#ctFollowReplacePrev'), null);
  env2.nodes.get('#ctFollowNotice').querySelector('#ctFollowCarryOver').onclick();
  assert.equal(f2.elements.text.value, 'V1 的草稿，检查销售额。');
  assert.equal(env2.drafts.followUps.ct_v.undoCarryOver, undefined);

  // Submitting once from env (with undoCarryOver still present) omits internal draft metadata and targets V2.
  await follow.onsubmit({preventDefault() {}});
  const posts = env.calls.filter(c => c.url.endsWith('/follow-up'));
  assert.equal(posts.length, 1);
  assert.equal(posts[0].body.candidateId, 'c2');
  assert.equal(posts[0].body.expectedRound, 2);
  assert.equal(posts[0].body.feedback, expectedCombined);
  assert.equal(posts[0].body.undoCarryOver, undefined);
  assert.equal(posts[0].body.previousDraft, undefined);
});
