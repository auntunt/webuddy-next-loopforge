import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  buildConfirmReviewDeliveryPayload,
  buildNormalQuestionReplyPayload,
  evaluateAmbiguousReviewConfirm,
  executeQuestionActionOnce,
  extractReviewConfirmContext,
  findRejectedReviewConfirmDraft,
  formatReviewConfirmErrorMessage,
  isReviewConfirmStaleError,
} from '../studio/state/reviewConfirm.ts';

const __dirname = dirname(fileURLToPath(import.meta.url));

function makeValidQuestion(overrides = {}) {
  return {
    questionId: 'q_wts8_amb_1',
    round: 1,
    contextVersion: 2,
    decisionRevision: 1,
    hasDecisionRevision: true,
    reason: 'auto_review_ambiguous',
    workspaceDigest: 'a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90',
    businessTreeSha: '85f51d719f6ceeb7c9cd4d2e51b08d5a820cf7f7',
    changedFiles: ['M README.md', '?? WEBUDDY-WTS7-LOCAL-TEST.txt'],
    prompt: '执行已暂停，需要人工确认：自动审查结论不明确；Neither affects application behavior.',
    status: 'open',
    ...overrides,
  };
}

function makeMatchingCtx(overrides = {}) {
  return {
    topicActiveRound: 1,
    topicContextVersion: 2,
    currentDecisionRevision: 1,
    hasCurrentDecisionRevision: true,
    ...overrides,
  };
}

test('positive: valid auto_review_ambiguous question exposes exact trusted snapshot and confirm payload', () => {
  const q = makeValidQuestion();
  const ctx = makeMatchingCtx();
  const ev = evaluateAmbiguousReviewConfirm(q, ctx);
  assert.equal(ev.isAmbiguousReview, true);
  assert.equal(ev.eligible, true);
  assert.equal(ev.staleReason, '');
  assert.ok(ev.snapshot);
  assert.equal(ev.snapshot.round, 1);
  assert.equal(ev.snapshot.contextVersion, 2);
  assert.equal(ev.snapshot.decisionRevision, 1);
  assert.equal(ev.snapshot.workspaceDigest, q.workspaceDigest);
  assert.equal(ev.snapshot.workspaceDigestShort, q.workspaceDigest.slice(0, 12));
  assert.equal(ev.snapshot.businessTreeSha, q.businessTreeSha);
  assert.equal(ev.snapshot.businessTreeShaShort, q.businessTreeSha.slice(0, 12));
  assert.deepEqual(ev.snapshot.changedFiles, ['M README.md', '?? WEBUDDY-WTS7-LOCAL-TEST.txt']);

  const payload = buildConfirmReviewDeliveryPayload(q, ctx, '  已独立核对 README diff 与空白检查，确认交付  ', 'req-confirm-1');
  assert.deepEqual(payload, {
    reply: '已独立核对 README diff 与空白检查，确认交付',
    requestId: 'req-confirm-1',
    action: 'confirm_review_delivery',
    round: ev.snapshot.round,
    contextVersion: ev.snapshot.contextVersion,
    decisionRevision: ev.snapshot.decisionRevision,
    workspaceDigest: ev.snapshot.workspaceDigest,
    businessTreeSha: ev.snapshot.businessTreeSha,
  });
});

test('negative: normal reply NEVER upgrades to confirm_review_delivery regardless of text', () => {
  const payload = buildNormalQuestionReplyPayload('confirm_review_delivery 确认当前快照并交付，同意放行', 'req-normal-1');
  assert.deepEqual(payload, {
    reply: 'confirm_review_delivery 确认当前快照并交付，同意放行',
    requestId: 'req-normal-1',
  });
  assert.equal('action' in payload, false);
  assert.equal('workspaceDigest' in payload, false);
  assert.equal('businessTreeSha' in payload, false);
  assert.equal(buildNormalQuestionReplyPayload('   ', 'req-empty'), null);
});

test('negative: non-ambiguous reasons and closed/replied statuses never allow confirm_review_delivery', () => {
  for (const reason of ['decision_required', 'budget_exhausted', 'timeout', 'repeated_error', 'env_blocked', '']) {
    const q = makeValidQuestion({ reason });
    const ev = evaluateAmbiguousReviewConfirm(q, makeMatchingCtx());
    assert.equal(ev.isAmbiguousReview, false, `reason=${reason}`);
    assert.equal(ev.eligible, false, `reason=${reason}`);
    assert.equal(buildConfirmReviewDeliveryPayload(q, makeMatchingCtx(), '确认', 'req-1'), null);
  }
  for (const status of ['replied', 'resolved', 'closed', 'superseded']) {
    const q = makeValidQuestion({ status });
    const ev = evaluateAmbiguousReviewConfirm(q, makeMatchingCtx());
    assert.equal(ev.eligible, false, `status=${status}`);
    assert.match(ev.staleReason, /刷新/);
    assert.equal(buildConfirmReviewDeliveryPayload(q, makeMatchingCtx(), '确认', 'req-1'), null);
  }
});

test('negative: missing binding fields fail closed and instruct refresh', () => {
  const missingCases = [
    { name: 'missing workspaceDigest', patch: { workspaceDigest: '' } },
    { name: 'missing businessTreeSha', patch: { businessTreeSha: '' } },
    { name: 'zero round', patch: { round: 0 } },
    { name: 'zero contextVersion', patch: { contextVersion: 0 } },
    { name: 'missing hasDecisionRevision', patch: { hasDecisionRevision: false } },
    { name: 'negative decisionRevision', patch: { decisionRevision: -1 } },
    { name: 'missing questionId', patch: { questionId: '' } },
  ];
  for (const tc of missingCases) {
    const q = makeValidQuestion(tc.patch);
    const ev = evaluateAmbiguousReviewConfirm(q, makeMatchingCtx());
    assert.equal(ev.isAmbiguousReview, true, tc.name);
    assert.equal(ev.eligible, false, tc.name);
    assert.match(ev.staleReason, /缺少|刷新/, tc.name);
    assert.equal(buildConfirmReviewDeliveryPayload(q, makeMatchingCtx(), '确认', 'req-1'), null, tc.name);
  }
  assert.equal(buildConfirmReviewDeliveryPayload(makeValidQuestion(), makeMatchingCtx(), '   ', 'req-1'), null);
  assert.equal(buildConfirmReviewDeliveryPayload(makeValidQuestion(), makeMatchingCtx(), '确认', ''), null);
});

test('negative: round, contextVersion, or decisionRevision drift disables confirm and prompts refresh', () => {
  const q = makeValidQuestion();
  const roundDrift = evaluateAmbiguousReviewConfirm(q, makeMatchingCtx({ topicActiveRound: 2 }));
  assert.equal(roundDrift.eligible, false);
  assert.match(roundDrift.staleReason, /第 2 轮.*刷新/);
  assert.equal(buildConfirmReviewDeliveryPayload(q, makeMatchingCtx({ topicActiveRound: 2 }), '确认', 'req-r'), null);

  const ctxDrift = evaluateAmbiguousReviewConfirm(q, makeMatchingCtx({ topicContextVersion: 3 }));
  assert.equal(ctxDrift.eligible, false);
  assert.match(ctxDrift.staleReason, /v3.*刷新/);
  assert.equal(buildConfirmReviewDeliveryPayload(q, makeMatchingCtx({ topicContextVersion: 3 }), '确认', 'req-c'), null);

  const decDrift = evaluateAmbiguousReviewConfirm(q, makeMatchingCtx({ currentDecisionRevision: 2 }));
  assert.equal(decDrift.eligible, false);
  assert.match(decDrift.staleReason, /R2.*刷新/);
  assert.equal(buildConfirmReviewDeliveryPayload(q, makeMatchingCtx({ currentDecisionRevision: 2 }), '确认', 'req-d'), null);
});

test('extractReviewConfirmContext reads topic, workSummary, and deliverySheet decisionRevision accurately', () => {
  const ctx = extractReviewConfirmContext(
    { activeRound: 1, contextVersion: 2 },
    {
      entries: [],
      sources: [],
      deliverySheet: { decisionRevision: { revisionNumber: 0 } },
      workSummary: { round: 1, contextVersion: 2, decisionRevision: 0 },
    },
  );
  assert.deepEqual(ctx, {
    topicActiveRound: 1,
    topicContextVersion: 2,
    currentDecisionRevision: 0,
    hasCurrentDecisionRevision: true,
  });
});

test('stale error detection & duplicate in-flight submission guard', async () => {
  for (const code of [
    'workspace_digest_mismatch',
    'business_tree_mismatch',
    'context_version_mismatch',
    'decision_revision_mismatch',
    'round_mismatch',
    'confirm_review_not_allowed',
    'question_already_replied',
  ]) {
    const err = { status: 409, code, message: '快照已过期' };
    assert.equal(isReviewConfirmStaleError(err), true, code);
    assert.match(formatReviewConfirmErrorMessage(err), /刷新/);
  }
  assert.equal(isReviewConfirmStaleError({ status: 500, message: 'internal error' }), false);

  const inFlight = new Set();
  let calls = 0;
  let release;
  const gate = new Promise((r) => { release = r; });
  const p1 = executeQuestionActionOnce(inFlight, 't1:q1', async () => {
    calls++;
    await gate;
    return 'ok';
  });
  const p2 = executeQuestionActionOnce(inFlight, 't1:q1', async () => {
    calls++;
    return 'dup';
  });
  assert.deepEqual(await p2, { executed: false });
  release();
  assert.deepEqual(await p1, { executed: true, value: 'ok' });
  assert.equal(calls, 1);

  // After settlement, a new explicit call is permitted.
  const p3 = await executeQuestionActionOnce(inFlight, 't1:q1', async () => {
    calls++;
    return 'second';
  });
  assert.deepEqual(p3, { executed: true, value: 'second' });
  assert.equal(calls, 2);
});

test('Desktop views wire ReviewConfirmSnapshotPanel separately from normal form submit', () => {
  const focusSrc = readFileSync(resolve(__dirname, '../studio/components/TaskFocusView.tsx'), 'utf8');
  const canvasSrc = readFileSync(resolve(__dirname, '../studio/components/CanvasDetail.tsx'), 'utf8');
  const panelSrc = readFileSync(resolve(__dirname, '../studio/components/ReviewConfirmSnapshotPanel.tsx'), 'utf8');

  for (const [name, src] of [['TaskFocusView', focusSrc], ['CanvasDetail', canvasSrc]]) {
    assert.match(src, /buildNormalQuestionReplyPayload/, `${name} must use normal payload builder for form submit`);
    assert.match(src, /buildConfirmReviewDeliveryPayload/, `${name} must use explicit confirm payload builder`);
    assert.match(src, /executeQuestionActionOnce/, `${name} must guard duplicate in-flight actions`);
    assert.match(src, /findRejectedReviewConfirmDraft/, `${name} must restore editable draft on async confirm rejection`);
    assert.match(src, /<ReviewConfirmSnapshotPanel/, `${name} must render ReviewConfirmSnapshotPanel`);
  }
  assert.match(panelSrc, /type="button"[\s\S]*data-wb="confirm-review-delivery"/, 'confirm button must be explicit type=button (never form submit)');
  assert.match(panelSrc, /workspaceDigestShort/);
  assert.match(panelSrc, /businessTreeShaShort/);
  assert.match(panelSrc, /changedFiles/);
});

test('findRejectedReviewConfirmDraft extracts editable draft ONLY for open question with rejected confirm_review_delivery command', () => {
  const qOpen = makeValidQuestion({
    reason: 'decision_required',
    status: 'open',
    commandId: 'cmd_rej_confirm',
    reply: '用户原说明',
  });
  const cmds = [
    {
      id: 'cmd_rej_confirm',
      topicId: 't1',
      requestId: 'r1',
      kind: 'reply',
      status: 'rejected',
      payloadMarkdown: '用户原说明（来自命令）',
      rejectReason: '工作区自上次自动审查暂停后已发生变化，旧审查确认已失效，请重新执行审查',
      metaJson: JSON.stringify({ replyAction: 'confirm_review_delivery' }),
    },
    {
      id: 'cmd_rej_normal',
      topicId: 't1',
      requestId: 'r2',
      kind: 'reply',
      status: 'rejected',
      payloadMarkdown: '普通答复',
      rejectReason: '其他错误',
      metaJson: JSON.stringify({}),
    },
  ];
  assert.deepEqual(findRejectedReviewConfirmDraft(qOpen, cmds), {
    commandId: 'cmd_rej_confirm',
    text: '用户原说明（来自命令）',
    reason: '工作区自上次自动审查暂停后已发生变化，旧审查确认已失效，请重新执行审查',
  });
  // Normal rejected reply (without replyAction=confirm_review_delivery) does not match.
  assert.equal(findRejectedReviewConfirmDraft({ ...qOpen, commandId: 'cmd_rej_normal' }, cmds), null);
  // Already replied/closed question does not restore.
  assert.equal(findRejectedReviewConfirmDraft({ ...qOpen, status: 'replied' }, cmds), null);
  // Applied command does not restore.
  assert.equal(
    findRejectedReviewConfirmDraft(qOpen, [{ ...cmds[0], status: 'applied' }]),
    null,
  );
});
