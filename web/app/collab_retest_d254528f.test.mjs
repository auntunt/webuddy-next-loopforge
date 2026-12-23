import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import {fileURLToPath} from 'node:url';

const dir = path.dirname(fileURLToPath(import.meta.url));
const source = fs.readFileSync(path.join(dir, 'collab.js'), 'utf8');

function makeNode(id = '') {
  return {
    id,
    _html: '',
    value: '',
    textContent: '',
    hidden: false,
    disabled: false,
    readOnly: false,
    isConnected: true,
    dataset: {},
    style: {},
    elements: {},
    childrenMap: new Map(),
    listeners: new Map(),
    classList: {
      set: new Set(['active']),
      contains(c) { return this.set.has(c); },
      toggle(c, f) { if (f === undefined ? !this.set.has(c) : f) this.set.add(c); else this.set.delete(c); },
      add(c) { this.set.add(c); },
      remove(c) { this.set.delete(c); },
    },
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = String(v); },
    addEventListener(ev, fn) { this.listeners.set(ev, fn); },
    setAttribute() {},
    focus() {},
    scrollIntoView() {},
    querySelector(sel) { return this.childrenMap.get(sel) || null; },
    querySelectorAll() { return []; },
  };
}

function makeEnv({apiHandler} = {}) {
  const nodes = new Map();
  const getNode = sel => {
    if (!nodes.has(sel)) nodes.set(sel, makeNode(sel));
    return nodes.get(sel);
  };
  const ctFollow = getNode('#ctFollow');
  const followText = makeNode('text');
  const followSubmit = makeNode('submit');
  ctFollow.elements = {text: followText};
  ctFollow.childrenMap.set('button[type="submit"]', followSubmit);
  const ctDoc = getNode('#ctDoc');
  ctDoc.elements = {status: makeNode('status')};

  const calls = [];
  const toasts = [];
  const store = new Map();
  const localMap = new Map();
  const state = {
    currentUser: {id: 1, loginName: 'zhouyue', name: '周悦'},
    projectFilter: '',
    data: {projects: [{id: 'proj-wexam', name: 'WExam'}]},
  };
  const ctx = vm.createContext({
    console, Date, Math, JSON, URL, Set, Map, Array, Object, String, Number, Boolean, RegExp, Error, Promise,
    setTimeout, clearTimeout,
    crypto: {randomUUID: () => 'uuid-test-1'},
    AbortSignal: {timeout: () => ({})},
    fetch: async () => ({ok: false, json: async () => null}),
    CSS: {escape: s => String(s)},
    sessionStorage: {
      getItem: k => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: k => store.delete(k),
    },
    localStorage: {
      getItem: k => (localMap.has(k) ? localMap.get(k) : null),
      setItem: (k, v) => localMap.set(k, String(v)),
      removeItem: k => localMap.delete(k),
    },
    location: {hash: '', search: ''},
    history: {replaceState() {}},
    window: {addEventListener() {}, removeEventListener() {}, location: {hash: '', search: ''}},
    document: {
      getElementById: id => getNode('#' + id),
      querySelector: sel => getNode(sel),
      querySelectorAll: () => [],
      addEventListener() {},
      hidden: false,
      visibilityState: 'visible',
    },
    $: sel => getNode(sel),
    $$: () => [],
    state,
    toast: (msg, level) => toasts.push({msg: String(msg), level: level || 'info'}),
    escapeHTML: s => String(s ?? '').replace(/[&<>"']/g, m => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[m])),
    api: async (url, opts = {}) => {
      const body = opts.body ? JSON.parse(opts.body) : null;
      calls.push({url, method: opts.method || 'GET', body});
      if (apiHandler) return apiHandler(url, opts, body);
      return {};
    },
  });
  vm.runInContext(source + '\n;globalThis.__test = {collabUI, followUps};', ctx, {filename: 'collab.js'});
  return {ctx, nodes, getNode, ctFollow, followText, followSubmit, calls, toasts, hooks: ctx.__test};
}

test('P1-3 (#78): pending_next_round follow-up toast never claims "正在送达" even when deviceOnline is true', async () => {
  const env = makeEnv({
    apiHandler: async (url) => {
      if (url.endsWith('/follow-up')) {
        return {
          ok: true,
          lateFeedback: true,
          pendingNextRound: true,
          deliveryState: 'pending_next_round',
          deviceOnline: true,
          targetDeviceName: '设备 A',
          message: '新一轮修改已开始，该意见已记录为待处理，不会触发重复返修，也不会伪称已被正在执行的轮次采纳',
        };
      }
      return {};
    },
  });
  const topic = {
    id: 'ct_78',
    projectId: 'proj-wexam',
    title: '双人并发返修',
    status: 'active',
    activeRound: 2,
    executorDeviceName: '设备 A',
    updatedAt: '2026-12-22T00:00:00Z',
    contextVersion: 1,
  };
  env.hooks.collabUI.detail = {
    topic,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: {id: 'dc_v1', round: 1, versionLabel: 'V1'}},
  };
  env.ctx.collabRefreshCards = async () => {};
  env.ctx.collabRender = () => {};
  env.followText.value = '还需要增加空表边界测试';
  env.hooks.followUps['ct_78'] = {
    text: '还需要增加空表边界测试',
    candidateId: 'dc_v1',
    parentEntryId: 'dc_v1',
    requestId: 'req-late-78',
    expectedRound: 2,
  };
  env.ctx.collabBindFollowUp(topic);

  await env.ctFollow.onsubmit({preventDefault() {}});

  assert.equal(env.toasts.length, 1);
  assert.doesNotMatch(env.toasts[0].msg, /正在送达/, 'must NEVER claim late feedback is being delivered to running round');
  assert.match(env.toasts[0].msg, /新一轮修改已开始|待处理/);
});

test('P1-3 (#78): collabResultHTML surfaces pending late feedback disposition and collabAccept sends ignorePendingLateFeedback', async () => {
  const env = makeEnv({
    apiHandler: async (url, opts, body) => {
      if (url.endsWith('/accept')) {
        return {id: 'ar_1', stage: 'business_accepted', env: 'local_sample', body};
      }
      return {};
    },
  });
  const topic = {
    id: 'ct_78_disp',
    projectId: 'proj-wexam',
    title: '双人并发返修',
    status: 'active',
    activeRound: 2,
    signerUserId: 1,
    signerName: '周悦',
    contextVersion: 1,
  };
  const candidate = {
    id: 'dc_v2',
    versionLabel: 'V2',
    round: 2,
    isCurrent: true,
    verificationStatus: 'passed',
    evidenceSummary: 'V2 完成边界校验',
    evidenceComplete: true,
    sourceKind: 'loop_verified',
    targetEnv: 'local_sample',
  };
  const detail = {
    topic,
    sheet: {currentCandidate: candidate, deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {
      lateFeedbackCount: 1,
      pendingLateFeedback: [
        {entryId: 'ce_late_1', authorName: '林溪', body: '需要增加空表测试'},
      ],
    },
  };
  const html = env.ctx.collabResultHTML(detail, {
    candidate,
    ai: null,
    receipt: null,
    questions: [],
    accepted: false,
    hasNextStage: false,
    isNewerActiveRound: false,
    verdict: 'review',
    pendingCmds: [],
  });
  assert.match(html, /data-late-feedback-notice="true"/);
  assert.match(html, /需要增加空表测试/);
  assert.match(html, /纳入下一轮修改/);
  assert.match(html, /data-accept-ignore-late/);
  assert.match(html, /忽略补充意见并签收/);

  env.hooks.collabUI.detail = detail;
  env.ctx.collabRefreshCards = async () => {};
  env.ctx.collabRender = () => {};
  await env.ctx.collabAccept(topic, candidate, null, {ignorePendingLateFeedback: true});
  const acceptCall = env.calls.find(c => c.url.endsWith('/accept'));
  assert.ok(acceptCall, 'expected POST /accept call');
  assert.equal(acceptCall.body.ignorePendingLateFeedback, true);
});

test('P1-2 & P2-1 (9360d8bf): detail "纳入下一轮修改" triggers 1-click follow-up and V3 hides adopted late feedback from "需要你看"', async () => {
  const env = makeEnv({
    apiHandler: async (url, opts, body) => {
      if (url.endsWith('/follow-up')) return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, body};
      return {};
    },
  });
  const topic = {
    id: 'ct_78_v2_detail',
    projectId: 'proj-wexam',
    title: '双人并发返修',
    status: 'active',
    activeRound: 2,
    signerUserId: 1,
    signerName: '周悦',
    contextVersion: 1,
    updatedAt: '2026-12-22T01:00:00Z',
  };
  const candV2 = {
    id: 'dc_v2',
    versionLabel: 'V2',
    round: 2,
    isCurrent: true,
    verificationStatus: 'passed',
    evidenceSummary: 'V2 完成边界校验',
    evidenceComplete: true,
    sourceKind: 'loop_verified',
    targetEnv: 'local_sample',
  };
  const detailV2 = {
    topic,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candV2, deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {
      lateFeedbackCount: 1,
      pendingLateFeedback: [{entryId: 'ce_late_1', authorName: '林溪', body: '需要增加空表测试'}],
    },
  };
  const htmlV2 = env.ctx.collabResultHTML(detailV2, {
    candidate: candV2, ai: null, receipt: null, questions: [], accepted: false,
    hasNextStage: false, isNewerActiveRound: false, verdict: 'review', pendingCmds: [],
  });
  // P1-2: Detail card exposes a dedicated 1-click adopt button (data-adopt-late-feedback) matching HomeWelcome!
  assert.match(htmlV2, /data-adopt-late-feedback/, 'expected dedicated 1-click data-adopt-late-feedback button');

  // P2-1: Once V3 adopts the late feedback entry, collabResultHTML MUST NOT show "待处理补充意见" under "需要你看"!
  const candV3 = {...candV2, id: 'dc_v3', versionLabel: 'V3', round: 3};
  const adoptedEntry = {
    id: 'ce_late_1',
    kind: 'comment',
    stance: 'disagree',
    resolved: false,
    authorName: '林溪',
    summary: '待处理补充意见（新一轮已开始）',
    bodyMarkdown: '需要增加空表测试',
    metaJson: JSON.stringify({lateFeedback: true, pendingNextRound: false, lateFeedbackDisposition: 'adopted'}),
    _meta: {lateFeedback: true, pendingNextRound: false, lateFeedbackDisposition: 'adopted'},
  };
  const detailV3 = {
    topic: {...topic, activeRound: 3},
    entries: [adoptedEntry],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candV3, deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 0, pendingLateFeedback: []},
  };
  const htmlV3 = env.ctx.collabResultHTML(detailV3, {
    candidate: candV3, ai: null, receipt: null, questions: [adoptedEntry], accepted: false,
    hasNextStage: false, isNewerActiveRound: false, verdict: 'review', pendingCmds: [],
  });
  assert.doesNotMatch(htmlV3, /待处理补充意见/, 'V3 result card must NOT display already-adopted late feedback under 需要你看');
});

test('P1-3 & P2 (f71eff00 late78 doc/doc-note/blank): adopt-late saves dirty doc draft before /follow-up, aborts on save error, and clears textarea required when late feedback exists', async () => {
  let putCount = 0;
  let followUpCalls = [];
  const env = makeEnv({
    apiHandler: async (url, opts, body) => {
      if (opts.method === 'PUT' && url.includes('/api/collab/topics/ct_doc_late')) {
        putCount++;
        return {
          id: 'ct_doc_late',
          projectId: 'proj-wexam',
          title: '订单导出',
          status: 'active',
          docMarkdown: body.docMarkdown,
          activeRound: 2,
          contextVersion: 2,
          updatedAt: '2026-12-22T02:00:00Z',
        };
      }
      if (url.endsWith('/follow-up')) {
        followUpCalls.push(body);
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topic = {
    id: 'ct_doc_late',
    projectId: 'proj-wexam',
    title: '订单导出',
    status: 'active',
    docMarkdown: '原始正文。',
    activeRound: 2,
    signerUserId: 1,
    signerName: '周悦',
    contextVersion: 1,
    updatedAt: '2026-12-22T01:00:00Z',
  };
  const candV2 = {
    id: 'dc_v2_doc',
    versionLabel: 'V2',
    round: 2,
    isCurrent: true,
    verificationStatus: 'passed',
    evidenceSummary: 'V2 完成',
    evidenceComplete: true,
    sourceKind: 'loop_verified',
    targetEnv: 'local_sample',
  };
  env.hooks.collabUI.detail = {
    topic,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candV2, deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {
      lateFeedbackCount: 1,
      pendingLateFeedback: [{entryId: 'ce_l1', authorName: '甲', body: '需要增加空表测试。'}],
    },
  };
  // P2 blank: syncing follow-up form with lateFeedbackCount > 0 MUST clear textarea.required!
  env.followText.required = true;
  env.ctx.collabSyncFollowUpForm(topic);
  assert.equal(env.followText.required, false, 'P2 REPRODUCED [blank]: textarea.required must be false when lateFeedbackCount > 0');

  // P1-3 doc-note: user edits docMarkdown without manual save, types follow-up note, clicks [data-adopt-late-feedback]
  const docForm = env.getNode('#ctDoc');
  const mdInput = env.getNode('#ctMarkdown');
  mdInput.value = '原始正文。\n另请更新标题。';
  docForm.elements = {
    title: {value: topic.title},
    status: {value: topic.status},
    docMarkdown: mdInput,
    baseBranch: {value: ''},
    headCommitSha: {value: ''},
    repositoryId: {value: ''},
    acceptanceCriteria: {value: ''},
    verifyCmd: {value: ''},
    maxAttempts: {value: '3'},
    maxDurationSec: {value: '1800'},
    metricsJson: {value: ''},
  };
  env.ctx.collabFlushDocMarkdown(topic);
  env.followText.value = '调整进度显示。';
  const resultNode = env.getNode('#ctResult');
  const adoptBtn = {disabled: false, isConnected: true};
  resultNode.childrenMap.set('[data-adopt-late-feedback]', adoptBtn);
  env.ctx.collabRefreshCards = async () => {};
  env.ctx.collabRender = () => {};
  env.ctx.collabRenderProgress();
  await adoptBtn.onclick({currentTarget: adoptBtn});

  assert.equal(putCount, 1, 'P1-3 REPRODUCED [doc-note]: adopt-late MUST PUT dirty docMarkdown before /follow-up');
  assert.equal(followUpCalls.length, 1, 'expected 1 /follow-up call after saving doc');
  assert.equal(followUpCalls[0].expectedContextVersion, 2, 'follow-up must use updated contextVersion after doc save');
  assert.equal(followUpCalls[0].feedback, '调整进度显示。');

  // Negative control: when saving dirty doc fails, adopt-late MUST abort without posting /follow-up!
  let abortedFollowCalls = 0;
  const envFail = makeEnv({
    apiHandler: async (url, opts) => {
      if (opts.method === 'PUT' && url.includes('/api/collab/topics/ct_doc_fail')) {
        const err = new Error('保存冲突');
        err.status = 409;
        throw err;
      }
      if (url.endsWith('/follow-up')) {
        abortedFollowCalls++;
      }
      return {};
    },
  });
  const topicFail = {...topic, id: 'ct_doc_fail'};
  envFail.hooks.collabUI.detail = {
    topic: topicFail,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candV2, deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 1, pendingLateFeedback: [{entryId: 'ce_l2', authorName: '甲', body: '空表'}]},
  };
  const failDoc = envFail.getNode('#ctDoc');
  const failMd = envFail.getNode('#ctMarkdown');
  failMd.value = '原始正文。\n未保存冲突改动。';
  failDoc.elements = {
    title: {value: topicFail.title},
    status: {value: topicFail.status},
    docMarkdown: failMd,
    baseBranch: {value: ''},
    headCommitSha: {value: ''},
    repositoryId: {value: ''},
    acceptanceCriteria: {value: ''},
    verifyCmd: {value: ''},
    maxAttempts: {value: '3'},
    maxDurationSec: {value: '1800'},
    metricsJson: {value: ''},
  };
  envFail.ctx.collabFlushDocMarkdown(topicFail);
  const resFail = envFail.getNode('#ctResult');
  const adoptFailBtn = {disabled: false, isConnected: true};
  resFail.childrenMap.set('[data-adopt-late-feedback]', adoptFailBtn);
  envFail.ctx.collabRenderProgress();
  await adoptFailBtn.onclick({currentTarget: adoptFailBtn});
  assert.equal(abortedFollowCalls, 0, 'adopt-late must NEVER call /follow-up when saving dirty doc fails');
});

test('P1-3 & P2 (964fdf09 late78/reverify & conflict & incomplete): [data-reverify] carries #ctFollow note, clears draft, suppresses 可以关页 while draft exists, and hides 可验收 on incomplete artifacts', async () => {
  let followCalls = [];
  const env = makeEnv({
    apiHandler: async (url, opts, body) => {
      if (url.endsWith('/follow-up')) {
        followCalls.push(body);
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topic = {
    id: 'ct_reverify_964',
    projectId: 'proj-wexam',
    title: '并发合并后复验',
    status: 'active',
    docMarkdown: '合并后的正文。',
    activeRound: 2,
    signerUserId: 1,
    signerName: '周悦',
    contextVersion: 4,
    updatedAt: '2026-12-22T04:00:00Z',
  };
  const candStale = {
    id: 'dc_v2_stale',
    versionLabel: 'V2',
    round: 2,
    isCurrent: true,
    stale: true,
    reverifyReason: '任务正文已更新',
    verificationStatus: 'passed',
    evidenceSummary: 'V2 完成',
    evidenceComplete: true,
    artifactsComplete: true,
    sourceKind: 'loop_verified',
    targetEnv: 'local_sample',
  };
  env.hooks.collabUI.detail = {
    topic,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candStale, deliveryStage: 'needs_reverify', decisionRevision: {revisionNumber: 1}},
    workSummary: {
      lateFeedbackCount: 1,
      pendingLateFeedback: [{entryId: 'ce_l1', authorName: '甲', body: '需要增加空表测试。'}],
    },
  };
  // P2: When stale reverify is primary (merged doc), lateNoticeHTML MUST NOT mention hidden "忽略后再签收" button!
  const staleHtml = env.ctx.collabResultHTML(env.hooks.collabUI.detail, {
    candidate: candStale, ai: null, receipt: null, questions: [], accepted: false,
    hasNextStage: false, isNewerActiveRound: false, verdict: 'review', pendingCmds: [],
  });
  assert.doesNotMatch(staleHtml, /或明确选择忽略后再签收/, 'P2 REPRODUCED [conflict notice]: stale reverify card must not point to hidden ignore-and-signoff action');

  // P1-3: User typed "调整进度显示。" in #ctFollow, then clicked [data-reverify]
  env.followText.value = '调整进度显示。';
  env.hooks.followUps[topic.id] = {text: '调整进度显示。', candidateId: candStale.id, requestId: 'req-rv-1'};
  // Before clicking, check collabProgress never says 可以关页 while followUps text is unsaved!
  const progWithFollowDraft = env.ctx.collabProgress({
    ...env.hooks.collabUI.detail,
    commands: [{id: 'cmd_1', kind: 'continue', status: 'queued', round: 3, targetDeviceId: 'dev_a'}],
  });
  assert.doesNotMatch(progWithFollowDraft.headline, /可以关页/, 'P1-3 REPRODUCED [paired-0]: must not show 可以关页 while #ctFollow has unsaved draft text');

  const resNode = env.getNode('#ctResult');
  const reverifyBtn = {disabled: false, isConnected: true};
  resNode.childrenMap.set('[data-reverify]', reverifyBtn);
  env.ctx.collabRefreshCards = async () => {};
  env.ctx.collabRender = () => {};
  env.ctx.collabRenderProgress();
  await reverifyBtn.onclick({currentTarget: reverifyBtn});

  assert.equal(followCalls.length, 1, 'expected 1 /follow-up call from [data-reverify]');
  assert.match(followCalls[0].feedback, /调整进度显示。/, 'P1-3 REPRODUCED [reverify]: [data-reverify] dropped #ctFollow note!');
  assert.equal(env.hooks.followUps[topic.id], undefined, 'reverify must clear followUps draft after submitting it');
  assert.equal(env.followText.value, '', 'reverify must clear #ctFollow textarea value');

  // P1-2 Detail contradiction: when candidate has artifactsComplete=false, collabProgress must NOT say 可验收!
  const candInc = {...candStale, id: 'dc_inc', stale: false, artifactsOmittedCount: 5, artifactsComplete: false};
  const progInc = env.ctx.collabProgress({
    topic,
    entries: [],
    sources: [],
    commands: [],
    latestRun: {id: 'run_1', round: 2, status: 'done', verdict: 'done'},
    sheet: {currentCandidate: candInc, deliveryStage: 'in_verification'},
  });
  assert.doesNotMatch(progInc.headline, /可验收/, 'P1-2 REPRODUCED [detail]: incomplete artifacts must never display 可验收');
});

test('P0-3 (7edc7241 stale-auto & stale-carry): [data-reverify] MUST NOT send or clear unconfirmed V1 follow-up draft, but DOES send it after explicit carry-over', async () => {
  let followCalls = [];
  const env = makeEnv({
    apiHandler: async (url, opts, body) => {
      if (url.endsWith('/follow-up')) {
        followCalls.push(body);
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topic = {
    id: 'ct_stale_auto_7edc',
    projectId: 'proj-wexam',
    title: '订单导出',
    status: 'active',
    docMarkdown: '原始需求。\n同时记录导出时间。',
    activeRound: 2,
    signerUserId: 1,
    signerName: '乙',
    contextVersion: 2,
    updatedAt: '2026-12-23T01:00:00Z',
  };
  const candV2 = {
    id: 'dc_v2_cur',
    versionLabel: 'V2',
    round: 2,
    isCurrent: true,
    stale: true,
    reverifyReason: '需求正文已更新至 v2',
    verificationStatus: 'passed',
    evidenceSummary: 'V2 完成',
    evidenceComplete: true,
    artifactsComplete: true,
    sourceKind: 'loop_verified',
    targetEnv: 'local_sample',
  };
  env.hooks.collabUI.detail = {
    topic,
    entries: [],
    sources: [],
    commands: [],
    sheet: {
      currentCandidate: candV2,
      candidates: [{id: 'dc_v1_old', versionLabel: 'V1', round: 1}, candV2],
      deliveryStage: 'needs_reverify',
      decisionRevision: {revisionNumber: 1},
    },
    workSummary: {lateFeedbackCount: 0, pendingLateFeedback: []},
  };
  // Unconfirmed stale V1 draft: hidden form still holds old text, notice explicitly promises NOT to auto-send!
  const staleText = '给历史订单增加空表测试。';
  env.hooks.followUps[topic.id] = {
    text: staleText,
    candidateId: 'dc_v1_old',
    candidateLabel: 'V1',
    expectedRound: 1,
    requestId: 'req-v1-stale',
  };
  env.followText.value = staleText;
  const followForm = env.getNode('#ctFollow');
  followForm.hidden = true;

  const resNode = env.getNode('#ctResult');
  const reverifyBtn = {disabled: false, isConnected: true};
  resNode.childrenMap.set('[data-reverify]', reverifyBtn);
  env.ctx.collabRefreshCards = async () => {};
  env.ctx.collabRender = () => {};
  env.ctx.collabRenderProgress();

  // Case 1 (stale-auto): User did NOT choose carry-over; clicks [data-reverify]
  await reverifyBtn.onclick({currentTarget: reverifyBtn});
  assert.equal(followCalls.length, 1, 'expected 1 /follow-up call');
  assert.doesNotMatch(followCalls[0].feedback, /给历史订单增加空表测试/, 'P0-3 REPRODUCED [stale-auto]: unconfirmed V1 draft leaked into [data-reverify] POST!');
  assert.equal(env.hooks.followUps[topic.id]?.text, staleText, 'P0-3 REPRODUCED [stale-auto]: unconfirmed V1 draft must remain preserved locally!');

  // Case 2 (stale-carry): User explicitly carries draft over to V2, then clicks [data-reverify]
  env.hooks.followUps[topic.id] = {
    text: staleText,
    candidateId: candV2.id,
    candidateLabel: 'V2',
    expectedRound: 2,
    requestId: 'req-v2-carried',
  };
  env.ctx.collabSyncFollowUpForm(topic);
  env.followText.value = staleText;
  await reverifyBtn.onclick({currentTarget: reverifyBtn});
  assert.equal(followCalls.length, 2, 'expected 2nd /follow-up call');
  assert.match(followCalls[1].feedback, /给历史订单增加空表测试/, 'stale-carry must send explicitly carried V2 draft');
  assert.equal(env.hooks.followUps[topic.id], undefined, 'stale-carry must clear submitted V2 draft');
});

test('P0-3 & P1-4 (31e2a709 stale-put / stale-slow / stale-adopt-put / stale-adopt-slow): click-time snapshot prevents post-click text leaking during doc PUT and preserves post-click text during follow-up POST', async () => {
  // ---- Scenario A (stale-put): dirty doc PUT delayed; user types extra text while PUT is in flight ----
  let releasePut = null;
  let followCallsPut = [];
  const envPut = makeEnv({
    apiHandler: async (url, opts, body) => {
      if (opts.method === 'PUT' && url.includes('/api/collab/topics/ct_stale_put_31e')) {
        await new Promise(resolve => { releasePut = resolve; });
        return {
          id: 'ct_stale_put_31e',
          projectId: 'proj-wexam',
          title: '订单导出',
          status: 'active',
          docMarkdown: body.docMarkdown,
          activeRound: 2,
          contextVersion: 3,
          updatedAt: '2026-12-23T02:00:00Z',
        };
      }
      if (url.endsWith('/follow-up')) {
        followCallsPut.push(body);
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topicPut = {
    id: 'ct_stale_put_31e',
    projectId: 'proj-wexam',
    title: '订单导出',
    status: 'active',
    docMarkdown: '原始正文。',
    activeRound: 2,
    signerUserId: 1,
    signerName: '乙',
    contextVersion: 2,
    updatedAt: '2026-12-23T01:00:00Z',
  };
  const candV2Put = {
    id: 'dc_v2_put',
    versionLabel: 'V2',
    round: 2,
    isCurrent: true,
    stale: true,
    reverifyReason: '需求正文已更新',
    verificationStatus: 'passed',
    evidenceSummary: 'V2 完成',
    evidenceComplete: true,
    artifactsComplete: true,
    sourceKind: 'loop_verified',
    targetEnv: 'local_sample',
  };
  envPut.hooks.collabUI.detail = {
    topic: topicPut,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candV2Put, candidates: [candV2Put], deliveryStage: 'needs_reverify', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 0, pendingLateFeedback: []},
  };
  const docFormPut = envPut.getNode('#ctDoc');
  const mdInputPut = envPut.getNode('#ctMarkdown');
  mdInputPut.value = '导出时保留表头。';
  docFormPut.elements = {
    title: {value: topicPut.title},
    status: {value: topicPut.status},
    docMarkdown: mdInputPut,
    baseBranch: {value: ''},
    headCommitSha: {value: ''},
    repositoryId: {value: ''},
    acceptanceCriteria: {value: ''},
    verifyCmd: {value: ''},
    maxAttempts: {value: '3'},
    maxDurationSec: {value: '1800'},
    metricsJson: {value: ''},
  };
  envPut.ctx.collabFlushDocMarkdown(topicPut);
  envPut.hooks.followUps[topicPut.id] = {
    text: '请调整进度条。',
    candidateId: candV2Put.id,
    candidateLabel: 'V2',
    expectedRound: 2,
    requestId: 'req-put-1',
  };
  envPut.followText.value = '请调整进度条。';
  envPut.ctx.collabBindFollowUp(topicPut);
  const resNodePut = envPut.getNode('#ctResult');
  const reverifyBtnPut = {disabled: false, isConnected: true};
  resNodePut.childrenMap.set('[data-reverify]', reverifyBtnPut);
  envPut.ctx.collabRefreshCards = async () => {};
  envPut.ctx.collabRender = () => {};
  envPut.ctx.collabRenderProgress();

  const clickPromisePut = reverifyBtnPut.onclick({currentTarget: reverifyBtnPut});
  // Wait for PUT to be in flight
  await new Promise(r => setTimeout(r, 10));
  assert.equal(typeof releasePut, 'function', 'PUT should be in flight');
  // Simulate user typing an unconfirmed second sentence during PUT (even if input wasn't locked)
  envPut.followText.value = '请调整进度条。\n请追加年度空表测试。';
  envPut.getNode('#ctFollow').oninput?.();
  releasePut();
  await clickPromisePut;

  assert.equal(followCallsPut.length, 1, 'expected 1 /follow-up call after PUT');
  assert.match(followCallsPut[0].feedback, /请调整进度条/, 'initial clicked sentence must be sent');
  assert.doesNotMatch(followCallsPut[0].feedback, /请追加年度空表测试/, 'P0-3 REPRODUCED [stale-put]: post-click text typed during PUT leaked into /follow-up POST!');
  assert.match(String(envPut.hooks.followUps[topicPut.id]?.text || ''), /请追加年度空表测试/, 'P1-4 REPRODUCED [stale-put]: post-click text must be preserved locally after 201!');

  // ---- Scenario B (stale-slow): /follow-up POST delayed; user types extra text while POST is in flight ----
  let releasePost = null;
  let followCallsSlow = [];
  const envSlow = makeEnv({
    apiHandler: async (url, _opts, body) => {
      if (url.endsWith('/follow-up')) {
        followCallsSlow.push(body);
        await new Promise(resolve => { releasePost = resolve; });
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topicSlow = {...topicPut, id: 'ct_stale_slow_31e'};
  envSlow.hooks.collabUI.detail = {
    topic: topicSlow,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candV2Put, candidates: [candV2Put], deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 1, pendingLateFeedback: [{entryId: 'ce_l1', authorName: '甲', body: '空表'}]},
  };
  envSlow.hooks.followUps[topicSlow.id] = {
    text: '另请更新标题。',
    candidateId: candV2Put.id,
    candidateLabel: 'V2',
    expectedRound: 2,
    requestId: 'req-slow-1',
  };
  envSlow.followText.value = '另请更新标题。';
  envSlow.ctx.collabBindFollowUp(topicSlow);
  const resNodeSlow = envSlow.getNode('#ctResult');
  const adoptBtnSlow = {disabled: false, isConnected: true};
  resNodeSlow.childrenMap.set('[data-adopt-late-feedback]', adoptBtnSlow);
  envSlow.ctx.collabRefreshCards = async () => {};
  envSlow.ctx.collabRender = () => {};
  envSlow.ctx.collabRenderProgress();

  const clickPromiseSlow = adoptBtnSlow.onclick({currentTarget: adoptBtnSlow});
  await new Promise(r => setTimeout(r, 10));
  assert.equal(typeof releasePost, 'function', 'POST should be in flight');
  // Simulate user typing extra text while POST is waiting
  envSlow.followText.value = '另请更新标题。\n计入已取消订单。';
  envSlow.getNode('#ctFollow').oninput?.();
  releasePost();
  await clickPromiseSlow;

  assert.equal(followCallsSlow.length, 1);
  assert.equal(followCallsSlow[0].feedback, '另请更新标题。');
  assert.match(String(envSlow.hooks.followUps[topicSlow.id]?.text || ''), /计入已取消订单/, 'P1-4 REPRODUCED [stale-adopt-slow]: post-click text typed during POST was wiped on 201!');
  assert.match(String(envSlow.followText.value || ''), /计入已取消订单/, 'P1-4 REPRODUCED [stale-adopt-slow]: textarea value was wiped on 201!');
});

test('WExam P1/P2 (e7eb69b6 late): previousDraft survives empty-box/new-note reverify & adopt, 503 re-enables undo controls, and twin buttons block duplicate POST', async () => {
  // ---- Case 1 (stale-previous-empty): V1 draft -> V2 arrives -> click 继续修改 -> empty box -> click 按新要求复验 -> V1 draft MUST survive! ----
  const followCalls1 = [];
  const env1 = makeEnv({
    apiHandler: async (url, _opts, body) => {
      if (url.endsWith('/follow-up')) {
        followCalls1.push(body);
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topic1 = {id: 'ct_prev_empty_e7eb', title: '保留旧稿', status: 'active', activeRound: 2, contextVersion: 2, updatedAt: '2026-12-23T01:00:00Z', docMarkdown: '需求'};
  const candV1 = {id: 'dc_v1', versionLabel: 'V1', round: 1, isCurrent: false, receipts: []};
  const candV2 = {id: 'dc_v2', versionLabel: 'V2', round: 2, isCurrent: true, stale: true, needsReverify: true, reverifyReason: '需求已更新', receipts: []};
  env1.hooks.collabUI.detail = {
    topic: topic1,
    entries: [],
    sources: [],
    commands: [],
    sheet: {currentCandidate: candV2, candidates: [candV1, candV2], deliveryStage: 'needs_reverify', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 0, pendingLateFeedback: []},
  };
  env1.hooks.followUps[topic1.id] = {
    text: 'V1旧稿必须保留',
    candidateId: candV1.id,
    candidateLabel: 'V1',
    expectedRound: 1,
    requestId: 'req-v1',
  };
  env1.ctx.collabBindFollowUp(topic1);
  const res1 = env1.getNode('#ctResult');
  const followBtn1 = {disabled: false, isConnected: true};
  const reverifyBtn1 = {disabled: false, isConnected: true};
  res1.childrenMap.set('[data-follow]', followBtn1);
  res1.childrenMap.set('[data-reverify]', reverifyBtn1);
  env1.ctx.collabRefreshCards = async () => {};
  env1.ctx.collabRender = () => {};
  env1.ctx.collabRenderProgress();

  // User clicks "继续修改" -> opens empty V2 box with previousDraft={V1}
  followBtn1.onclick();
  assert.equal(env1.hooks.followUps[topic1.id]?.previousDraft?.text, 'V1旧稿必须保留');
  assert.equal(env1.followText.value, '');

  // User clicks "按新要求复验" WITHOUT typing anything or clicking carry-over/discard
  await reverifyBtn1.onclick({currentTarget: reverifyBtn1});
  assert.equal(followCalls1.length, 1);
  assert.doesNotMatch(followCalls1[0].feedback, /V1旧稿必须保留/, 'V1 previousDraft must NOT be auto-sent');
  assert.ok(
    env1.hooks.followUps[topic1.id]?.text === 'V1旧稿必须保留' || env1.hooks.followUps[topic1.id]?.previousDraft?.text === 'V1旧稿必须保留',
    'P1-2 REPRODUCED [stale-previous-empty]: untouched V1 previousDraft was wiped on empty-box reverify!',
  );

  // ---- Case 2 (stale-previous-undo-submit-fail): ordinary submit 503 MUST re-enable #ctFollowUndoCarryOver ----
  const env2 = makeEnv({
    apiHandler: async (url) => {
      if (url.endsWith('/follow-up')) {
        const err = new Error('HTTP 503');
        err.status = 503;
        throw err;
      }
      return {};
    },
  });
  const topic2 = {...topic1, id: 'ct_undo_503_e7eb'};
  env2.hooks.collabUI.detail = {
    topic: topic2, entries: [], sources: [], commands: [],
    sheet: {currentCandidate: candV2, candidates: [candV1, candV2], deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 0},
  };
  env2.hooks.followUps[topic2.id] = {
    text: 'V2新意见\n\nV1旧稿',
    candidateId: candV2.id,
    candidateLabel: 'V2',
    expectedRound: 2,
    requestId: 'req-v2-503',
    undoCarryOver: {mode: 'append', prevText: 'V2新意见', separator: '\n\n', resultText: 'V2新意见\n\nV1旧稿', previousDraft: {text: 'V1旧稿', label: 'V1'}},
  };
  env2.followText.value = 'V2新意见\n\nV1旧稿';
  const notice2 = env2.getNode('#ctFollowNotice');
  const undoBtn2 = {disabled: false, isConnected: true};
  notice2.childrenMap.set('#ctFollowUndoCarryOver', undoBtn2);
  env2.ctx.collabBindFollowUp(topic2);
  await env2.getNode('#ctFollow').onsubmit({preventDefault() {}});
  assert.equal(undoBtn2.disabled, false, 'P2 REPRODUCED [stale-previous-undo-submit-fail]: #ctFollowUndoCarryOver stayed disabled after 503!');

  // ---- Case 3 (stale-continuous-twin): slow #ctFollow.onsubmit MUST block simultaneous [data-reverify] click ----
  let releaseTwin = null;
  const twinCalls = [];
  const env3 = makeEnv({
    apiHandler: async (url, _opts, body) => {
      if (url.endsWith('/follow-up')) {
        twinCalls.push(body);
        await new Promise(r => { releaseTwin = r; });
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topic3 = {...topic1, id: 'ct_twin_e7eb'};
  env3.hooks.collabUI.detail = {
    topic: topic3, entries: [], sources: [], commands: [],
    sheet: {currentCandidate: candV2, candidates: [candV1, candV2], deliveryStage: 'needs_reverify', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 0},
  };
  env3.hooks.followUps[topic3.id] = {
    text: '第一次提交意见',
    candidateId: candV2.id,
    candidateLabel: 'V2',
    expectedRound: 2,
    requestId: 'req-twin-1',
  };
  env3.followText.value = '第一次提交意见';
  env3.ctx.collabBindFollowUp(topic3);
  const res3 = env3.getNode('#ctResult');
  const reverifyBtn3 = {disabled: false, isConnected: true};
  res3.childrenMap.set('[data-reverify]', reverifyBtn3);
  env3.ctx.collabRefreshCards = async () => {};
  env3.ctx.collabRender = () => {};
  env3.ctx.collabRenderProgress();

  const p1 = env3.getNode('#ctFollow').onsubmit({preventDefault() {}});
  await new Promise(r => setTimeout(r, 10));
  assert.equal(reverifyBtn3.disabled, true, 'P2 REPRODUCED [stale-continuous-twin]: [data-reverify] must be disabled while #ctFollow POST is in flight!');
  const p2 = reverifyBtn3.onclick({currentTarget: reverifyBtn3});
  releaseTwin();
  await Promise.all([p1, p2]);
  assert.equal(twinCalls.length, 1, 'P2 REPRODUCED [stale-continuous-twin]: twin click sent 2 /follow-up requests!');
});

test('WExam P1 (4f4c1a59 stale-stack): carrying V2 to V3 or opening V3 manual box preserves untouched V1 across refresh and V4 submit', async () => {
  const sent = [];
  const env = makeEnv({
    apiHandler: async (url, _opts, body) => {
      if (url.endsWith('/follow-up')) {
        sent.push(body);
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const candV1 = {id: 'dc_s1', versionLabel: 'V1', round: 1, isCurrent: false, receipts: []};
  const candV2 = {id: 'dc_s2', versionLabel: 'V2', round: 2, isCurrent: true, receipts: []};
  const candV3 = {id: 'dc_s3', versionLabel: 'V3', round: 3, isCurrent: true, receipts: []};
  const topic = {id: 'ct_stack_4f4c', title: '多轮草稿栈', status: 'active', activeRound: 2, contextVersion: 2, updatedAt: '2026-12-23T01:00:00Z', docMarkdown: '需求'};

  // 1. Start with unsent V1 draft, V2 arrives -> click 继续修改 -> write V2 draft -> BOTH V1 and V2 exist
  env.hooks.collabUI.detail = {
    topic, entries: [], sources: [], commands: [],
    sheet: {currentCandidate: candV2, candidates: [candV1, candV2], deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 0},
  };
  env.hooks.followUps[topic.id] = {text: '给历史订单增加空表测试。', candidateId: candV1.id, candidateLabel: 'V1', expectedRound: 1, requestId: 'req-v1'};
  env.ctx.collabBindFollowUp(topic);
  const resNode = env.getNode('#ctResult');
  const followBtn = {disabled: false, isConnected: true};
  resNode.childrenMap.set('[data-follow]', followBtn);
  env.ctx.collabRefreshCards = async () => {};
  env.ctx.collabRender = () => {};
  env.ctx.collabRenderProgress();

  followBtn.onclick();
  env.followText.value = '另请更新标题。';
  env.getNode('#ctFollow').oninput?.();

  // 2. V3 arrives (colleague re-verified) -> refresh renders stale notice for V2, user clicks 带到 V3 修改!
  env.hooks.collabUI.detail.topic = {...topic, activeRound: 3};
  env.hooks.collabUI.detail.sheet = {currentCandidate: candV3, candidates: [candV1, candV2, candV3], deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}};
  const notice = env.getNode('#ctFollowNotice');
  const carryBtn = {disabled: false, isConnected: true};
  notice.childrenMap.set('#ctFollowCarryOver', carryBtn);
  env.ctx.collabSyncFollowUpForm(env.hooks.collabUI.detail.topic);
  carryBtn.onclick();

  // Immediately after carrying V2 -> V3 (BEFORE submit!), V1 MUST still be preserved!
  const afterCarry = env.hooks.followUps[topic.id];
  const hasV1AfterCarry = afterCarry?.previousDraft?.text === '给历史订单增加空表测试。'
    || (Array.isArray(afterCarry?.previousDrafts) && afterCarry.previousDrafts.some(x => x.text === '给历史订单增加空表测试。'));
  assert.equal(hasV1AfterCarry, true, 'P1-2 REPRODUCED [stale-stack-carry]: V1 draft vanished immediately when carrying V2 to V3!');

  // Submit V2 text (201) -> ONLY V2 sent; V1 MUST survive for V4!
  await env.getNode('#ctFollow').onsubmit({preventDefault() {}});
  assert.equal(sent.length, 1);
  assert.equal(sent[0].feedback, '另请更新标题。');
  assert.equal(env.hooks.followUps[topic.id]?.text, '给历史订单增加空表测试。', 'P1-2 REPRODUCED [stale-stack-carry after V4]: V1 draft vanished after submitting V2!');

  // ---- Case B (stale-stack-manual): V1 + V2 exist -> V3 arrives -> click 继续修改 & submit V3 -> BOTH V2 and V1 MUST survive! ----
  const sentB = [];
  const envB = makeEnv({
    apiHandler: async (url, _opts, body) => {
      if (url.endsWith('/follow-up')) {
        sentB.push(body);
        return {ok: true, deliveryState: 'waiting_device_ack', deviceOnline: true, targetDeviceName: '设备 A'};
      }
      return {};
    },
  });
  const topicB = {...topic, id: 'ct_stack_manual_4f4c', activeRound: 2};
  envB.hooks.collabUI.detail = {
    topic: topicB, entries: [], sources: [], commands: [],
    sheet: {currentCandidate: candV2, candidates: [candV1, candV2], deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}},
    workSummary: {lateFeedbackCount: 0},
  };
  envB.hooks.followUps[topicB.id] = {text: '给历史订单增加空表测试。', candidateId: candV1.id, candidateLabel: 'V1', expectedRound: 1, requestId: 'req-b1'};
  envB.ctx.collabBindFollowUp(topicB);
  const resB = envB.getNode('#ctResult');
  const followBtnB = {disabled: false, isConnected: true};
  resB.childrenMap.set('[data-follow]', followBtnB);
  envB.ctx.collabRefreshCards = async () => {};
  envB.ctx.collabRender = () => {};
  envB.ctx.collabRenderProgress();

  // Open V2 manual box & type V2 draft
  followBtnB.onclick();
  envB.followText.value = '另请更新标题。';
  envB.getNode('#ctFollow').oninput?.();

  // V3 arrives -> click 继续修改 to open V3 manual box & type V3 draft
  envB.hooks.collabUI.detail.topic = {...topicB, activeRound: 3};
  envB.hooks.collabUI.detail.sheet = {currentCandidate: candV3, candidates: [candV1, candV2, candV3], deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}};
  envB.ctx.collabRenderProgress();
  followBtnB.onclick();
  envB.followText.value = '请调整进度条。';
  envB.getNode('#ctFollow').oninput?.();

  const stackBeforeSubmit = envB.hooks.followUps[topicB.id]?.previousDrafts || [];
  assert.equal(stackBeforeSubmit.length, 2, 'P1-2 REPRODUCED [stale-stack-manual]: V3 manual box must preserve BOTH V2 and V1!');
  assert.equal(stackBeforeSubmit[0].text, '另请更新标题。');
  assert.equal(stackBeforeSubmit[1].text, '给历史订单增加空表测试。');

  // Submit V3 -> ONLY V3 is sent; V2 becomes restored draft AND V1 remains in its previousDrafts!
  await envB.getNode('#ctFollow').onsubmit({preventDefault() {}});
  assert.equal(sentB.length, 1);
  assert.equal(sentB[0].feedback, '请调整进度条。');
  assert.equal(envB.hooks.followUps[topicB.id]?.text, '另请更新标题。');
  assert.equal(envB.hooks.followUps[topicB.id]?.previousDraft?.text, '给历史订单增加空表测试。', 'P1-2 REPRODUCED [stale-stack-manual after V4]: V1 lost after submitting V3!');

  // ---- Case C (stale-stack-discard): explicitly discarding V1 removes ONLY V1 while keeping V2 ----
  const noticeB = envB.getNode('#ctFollowNotice');
  const discBtn = {disabled: false, isConnected: true};
  noticeB.childrenMap.set('#ctFollowDiscardPrev', discBtn);
  envB.hooks.collabUI.detail.sheet = {currentCandidate: candV2, candidates: [candV1, candV2], deliveryStage: 'tech_ready', decisionRevision: {revisionNumber: 1}};
  envB.ctx.collabSyncFollowUpForm(envB.hooks.collabUI.detail.topic);
  discBtn.onclick();
  assert.equal(envB.hooks.followUps[topicB.id]?.text, '另请更新标题。');
  assert.equal(envB.hooks.followUps[topicB.id]?.previousDraft, undefined);
  assert.equal(envB.hooks.followUps[topicB.id]?.previousDrafts, undefined);
});
