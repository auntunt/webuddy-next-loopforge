import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./collab.js', import.meta.url), 'utf8');

function createHarness(initialDetail, apiOverride) {
  const calls = [];
  const toasts = [];
  let refreshCount = 0;

  let currentHTML = '';
  const formNodes = [];
  const confirmButtons = [];
  const refreshButtons = [];
  const formByQid = new Map();
  const confirmByQid = new Map();

  const host = {
    renderKey: '',
    get innerHTML() { return currentHTML; },
    set innerHTML(val) {
      currentHTML = String(val || '');
      formNodes.length = 0;
      confirmButtons.length = 0;
      refreshButtons.length = 0;
      formByQid.clear();
      confirmByQid.clear();

      for (const m of currentHTML.matchAll(/data-reply-form="([^"]+)"/g)) {
        const qid = m[1];
        const submitBtn = { disabled: false };
        const replyInput = { value: '', focused: false, focus() { this.focused = true; } };
        const form = {
          dataset: { replyForm: qid },
          elements: { reply: replyInput },
          onsubmit: null,
          querySelector(sel) { return sel === 'button' ? submitBtn : null; },
          _submitBtn: submitBtn,
        };
        formNodes.push(form);
        formByQid.set(qid, form);
      }
      for (const m of currentHTML.matchAll(/data-confirm-review-delivery="([^"]+)"/g)) {
        const qid = m[1];
        const btn = { dataset: { confirmReviewDelivery: qid }, disabled: false, onclick: null };
        confirmButtons.push(btn);
        confirmByQid.set(qid, btn);
      }
      for (const m of currentHTML.matchAll(/data-refresh-review-snapshot="([^"]+)"/g)) {
        const qid = m[1];
        refreshButtons.push({ dataset: { refreshReviewSnapshot: qid }, onclick: null });
      }
    },
    querySelector(sel) {
      let m = sel.match(/^\[data-reply-form="([^"]+)"\]$/);
      if (m) return formByQid.get(m[1]) || null;
      m = sel.match(/^\[data-confirm-review-delivery="([^"]+)"\]$/);
      if (m) return confirmByQid.get(m[1]) || null;
      return null;
    },
    querySelectorAll(sel) {
      if (sel === '[data-reply-form]') return formNodes;
      if (sel === '[data-confirm-review-delivery]') return confirmButtons;
      if (sel === '[data-refresh-review-snapshot]') return refreshButtons;
      return [];
    },
  };

  const context = vm.createContext({
    $: (sel) => (sel === '#ctQuestions' ? host : null),
    CSS: { escape: (v) => String(v) },
    crypto,
    AbortSignal,
    document: { hidden: false },
    state: { currentUser: { id: 1, loginName: 'zhouyue', name: '周悦' } },
    toast: (m) => toasts.push(String(m)),
    escapeHTML: (v) => String(v ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    renderMarkdown: (v) => String(v ?? ''),
    sessionStorage: { getItem: () => null, setItem: () => {} },
    fetch: () => Promise.resolve({ ok: true, json: async () => ({}) }),
    api: async (path, options = {}) => {
      if (apiOverride) return apiOverride(path, options, calls);
      if (!options.method) {
        refreshCount++;
        if (path.endsWith('/delivery-sheet')) return initialDetail.sheet || {};
        if (path.includes('rstack-summary')) return { recentRuns: [] };
        return initialDetail;
      }
      const data = JSON.parse(options.body);
      calls.push({ path, method: options.method, data });
      return { ok: true, deviceOnline: true, deliveryState: 'waiting_device_ack' };
    },
  });

  const collabUI = vm.runInContext(source + '\ncollabUI', context);
  collabUI.detail = initialDetail;
  context.collabRefreshCards = async () => {
    refreshCount++;
  };

  return {
    context,
    host,
    calls,
    toasts,
    getRefreshCount: () => refreshCount,
    getForm: (qid) => formByQid.get(qid),
    getConfirmBtn: (qid) => confirmByQid.get(qid),
    getRefreshBtns: () => refreshButtons,
  };
}

function makeDetail(qOverrides = {}, topicOverrides = {}, sheetOverrides = {}) {
  const q = {
    questionId: 'q_amb_1',
    round: 1,
    contextVersion: 2,
    decisionRevision: 1,
    hasDecisionRevision: true,
    reason: 'auto_review_ambiguous',
    workspaceDigest: 'a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4',
    businessTreeSha: '85f51d719f6ceeb7c9cd4d2e51b08d5a820cf7f7',
    changedFiles: ['M README.md', '?? WEBUDDY-WTS7-LOCAL-TEST.txt'],
    prompt: '自动审查结论不明确：Neither affects application behavior.',
    status: 'open',
    assignee: 'zhouyue',
    forMe: true,
    ...qOverrides,
  };
  return {
    topic: {
      id: 'ct_wts8',
      title: 'WTS-8 测试',
      status: 'active',
      activeRound: 1,
      contextVersion: 2,
      updatedBy: 'zhouyue',
      ...topicOverrides,
    },
    entries: [],
    sources: [],
    questions: [q],
    sheet: {
      decisionRevision: { revisionNumber: 1 },
      ...sheetOverrides,
    },
  };
}

test('Web UI renders trusted snapshot metadata, separates normal reply from explicit confirm_review_delivery, and guards duplicates', async () => {
  const d = makeDetail();
  let resolvePost;
  let postGate = null;
  const h = createHarness(d, async (path, options, calls) => {
    if (!options.method) {
      if (path.endsWith('/delivery-sheet')) return d.sheet;
      if (path.includes('rstack-summary')) return { recentRuns: [] };
      return d;
    }
    const data = JSON.parse(options.body);
    calls.push({ path, method: options.method, data });
    if (postGate) await postGate;
    return { ok: true, deviceOnline: true, deliveryState: 'waiting_device_ack' };
  });

  const progress = h.context.collabProgress(d);
  h.context.collabRenderQuestions(d, progress);

  // Snapshot box renders exact bound info and changedFiles, and confirm button is outside <form>.
  assert.match(h.host.innerHTML, /data-review-confirm-snapshot="q_amb_1"/);
  assert.match(h.host.innerHTML, /第 1 轮/);
  assert.match(h.host.innerHTML, /v2/);
  assert.match(h.host.innerHTML, /R1/);
  assert.match(h.host.innerHTML, /a1b2c3d4e5f6/);
  assert.match(h.host.innerHTML, /85f51d719f6c/);
  assert.match(h.host.innerHTML, /M README\.md/);
  assert.match(h.host.innerHTML, /<\/form><div class="ct-review-confirm-box"/);
  assert.ok(h.getConfirmBtn('q_amb_1'));

  // 1. Normal form submit MUST NOT upgrade to confirm_review_delivery even with confirmation wording.
  const form = h.getForm('q_amb_1');
  form.elements.reply.value = 'confirm_review_delivery 确认当前快照并交付';
  await form.onsubmit({ preventDefault() {} });
  assert.equal(h.calls.length, 1);
  assert.equal(h.calls[0].data.reply, 'confirm_review_delivery 确认当前快照并交付');
  assert.equal('action' in h.calls[0].data, false);
  assert.equal('workspaceDigest' in h.calls[0].data, false);
  assert.equal('businessTreeSha' in h.calls[0].data, false);

  // 2. Empty rationale on explicit confirm click sends 0 requests.
  form.elements.reply.value = '   ';
  await h.getConfirmBtn('q_amb_1').onclick();
  assert.equal(h.calls.length, 1);
  assert.match(h.toasts.at(-1), /填写人工核对与确认说明/);

  // 3. Explicit confirm click sends exact bound snapshot fields, and duplicate in-flight click is dropped.
  form.elements.reply.value = '已人工核对 README diff，确认当前快照交付';
  postGate = new Promise((r) => { resolvePost = r; });
  const p1 = h.getConfirmBtn('q_amb_1').onclick();
  const p2 = h.getConfirmBtn('q_amb_1').onclick();
  resolvePost();
  await Promise.all([p1, p2]);
  assert.equal(h.calls.length, 2, 'duplicate in-flight click must not fire a second POST');
  assert.equal(h.calls[1].data.action, 'confirm_review_delivery');
  assert.equal(h.calls[1].data.round, 1);
  assert.equal(h.calls[1].data.contextVersion, 2);
  assert.equal(h.calls[1].data.decisionRevision, 1);
  assert.equal(h.calls[1].data.workspaceDigest, d.questions[0].workspaceDigest);
  assert.equal(h.calls[1].data.businessTreeSha, d.questions[0].businessTreeSha);
});

test('Web UI stale 409 and non-409 failures preserve draft, prompt refresh, and never fall back to normal reply', async () => {
  const d = makeDetail();
  let mode = '409';
  const h = createHarness(d, async (path, options, calls) => {
    if (!options.method) {
      if (path.endsWith('/delivery-sheet')) return d.sheet;
      if (path.includes('rstack-summary')) return { recentRuns: [] };
      return d;
    }
    const data = JSON.parse(options.body);
    calls.push({ path, method: options.method, data });
    if (mode === '409') {
      const err = new Error('工作区状态指纹不一致');
      err.status = 409;
      err.code = 'workspace_digest_mismatch';
      throw err;
    }
    const err = new Error('服务暂时不可用');
    err.status = 500;
    throw err;
  });

  const progress = h.context.collabProgress(d);
  h.context.collabRenderQuestions(d, progress);
  h.getForm('q_amb_1').elements.reply.value = '人工核对说明 A';
  await h.getConfirmBtn('q_amb_1').onclick();

  // Only the failed confirm request was sent (ZERO fallback normal reply).
  assert.equal(h.calls.length, 1);
  assert.equal(h.calls[0].data.action, 'confirm_review_delivery');
  assert.ok(h.getRefreshCount() >= 1, 'stale 409 must refresh topic state');
  assert.match(h.toasts.at(-1), /刷新/);

  // Non-409 error preserves textarea draft and does not upgrade or fall back.
  mode = '500';
  h.getForm('q_amb_1').elements.reply.value = '人工核对说明 B';
  await h.getConfirmBtn('q_amb_1').onclick();
  assert.equal(h.calls.length, 2);
  assert.equal(h.calls[1].data.action, 'confirm_review_delivery');
  assert.equal(h.getForm('q_amb_1').elements.reply.value, '人工核对说明 B');
  assert.match(h.host.innerHTML, /data-review-confirm-error/);
});

test('Web UI hides confirm button and prompts refresh on missing bindings, version drift, or non-ambiguous reason', () => {
  // 1. Missing businessTreeSha -> stale banner + refresh button, NO confirm button.
  const dMissing = makeDetail({ businessTreeSha: '' });
  const hMissing = createHarness(dMissing);
  hMissing.context.collabRenderQuestions(dMissing, hMissing.context.collabProgress(dMissing));
  assert.equal(hMissing.getConfirmBtn('q_amb_1'), undefined);
  assert.match(hMissing.host.innerHTML, /data-review-confirm-stale/);
  assert.equal(hMissing.getRefreshBtns().length, 1);

  // 2. Context version drifted (topic v3 vs question v2) -> stale banner, NO confirm button.
  const dDrift = makeDetail({}, { contextVersion: 3 });
  const hDrift = createHarness(dDrift);
  hDrift.context.collabRenderQuestions(dDrift, hDrift.context.collabProgress(dDrift));
  assert.equal(hDrift.getConfirmBtn('q_amb_1'), undefined);
  assert.match(hDrift.host.innerHTML, /v3.*刷新/);

  // 3. Decision revision drifted (sheet R2 vs question R1) -> stale banner, NO confirm button.
  const dDecDrift = makeDetail({}, {}, { decisionRevision: { revisionNumber: 2 } });
  const hDecDrift = createHarness(dDecDrift);
  hDecDrift.context.collabRenderQuestions(dDecDrift, hDecDrift.context.collabProgress(dDecDrift));
  assert.equal(hDecDrift.getConfirmBtn('q_amb_1'), undefined);
  assert.match(hDecDrift.host.innerHTML, /R2.*刷新/);

  // 4. Non-ambiguous decision_required -> NO confirm snapshot box at all.
  const dRisk = makeDetail({ reason: 'decision_required' });
  const hRisk = createHarness(dRisk);
  hRisk.context.collabRenderQuestions(dRisk, hRisk.context.collabProgress(dRisk));
  assert.doesNotMatch(hRisk.host.innerHTML, /data-review-confirm-snapshot/);
  assert.equal(hRisk.getConfirmBtn('q_amb_1'), undefined);
});

test('Web UI restores editable reply draft and shows truthful error after async Companion rejection of confirm_review_delivery', () => {
  const dReopened = makeDetail(
    {
      reason: 'decision_required',
      status: 'open',
      workspaceDigest: '',
      businessTreeSha: '',
      changedFiles: null,
      commandId: 'cmd_rej_1',
      reply: '我刚才手写的核对说明，拒单后应恢复到可编辑输入框',
    },
    {},
    {},
  );
  dReopened.commands = [
    {
      id: 'cmd_rej_1',
      kind: 'reply',
      status: 'rejected',
      questionId: 'q_amb_1',
      payloadMarkdown: '我刚才手写的核对说明，拒单后应恢复到可编辑输入框',
      rejectReason: '工作区自上次自动审查暂停后已发生变化，旧审查确认已失效，请重新执行审查',
      metaJson: JSON.stringify({ replyAction: 'confirm_review_delivery' }),
    },
  ];

  const h = createHarness(dReopened);
  h.context.collabRenderQuestions(dReopened, h.context.collabProgress(dReopened));

  // Inline error shows real stale reason (never 找不到项目目录), confirm button is gone,
  // and editable textarea is prefilled with the user's rejected rationale.
  assert.equal(h.getConfirmBtn('q_amb_1'), undefined);
  assert.match(h.host.innerHTML, /data-rejected-confirm-cmd="cmd_rej_1"/);
  assert.match(h.host.innerHTML, /工作区自上次自动审查暂停后已发生变化/);
  assert.doesNotMatch(h.host.innerHTML, /找不到项目目录/);
  assert.equal(
    h.getForm('q_amb_1').elements.reply.value,
    '我刚才手写的核对说明，拒单后应恢复到可编辑输入框',
  );

  // Subsequent user edits must NOT be clobbered on a polling re-render!
  h.getForm('q_amb_1').elements.reply.value = '用户修改后的重审指令';
  h.context.collabRenderQuestions(dReopened, h.context.collabProgress(dReopened));
  assert.equal(h.getForm('q_amb_1').elements.reply.value, '用户修改后的重审指令');
});
