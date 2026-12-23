import test from 'node:test';
import assert from 'node:assert/strict';
import {
  aggregateDeskCollabTopics,
  deriveDeskLocalToolsVisibility,
  isCollabOnlyDeskMode,
  partitionDeskReviews,
  resolveDeskDisplayName,
} from './deskTopics.ts';
import { buildCancelLoopGuardFromState } from '../studio/client.ts';
import { deliverySheet, candidateChip } from '../studio/state/deliverySheet.ts';
import { taskPresentation } from '../studio/state/taskPresentation.ts';
import { claimAndDispatchTeamTopic, isTopicClaimedOnServer } from '../studio/state/unifiedTakeover.ts';

test('aggregateDeskCollabTopics includes standalone active topics and deduplicates issues/loops/widgets', () => {
  const topics = [
    {
      id: 'ct_standalone',
      projectId: 'proj-intel',
      slug: 'intel',
      title: 'intel-system 情报抽取优化',
      status: 'active',
      docMarkdown: '优化检索',
      assigneeName: '林溪',
      reviewerName: '苏宁',
      entryCount: 3,
      createdAt: '2026-12-21T08:00:00Z',
      updatedAt: '2026-12-21T09:00:00Z',
    },
    {
      id: 'ct_linked_review',
      projectId: 'proj-intel',
      slug: 'linked',
      title: '已在待验收列表展示',
      status: 'active',
      docMarkdown: '',
      linkedIssueId: 'iss-1',
      createdAt: '2026-12-21T08:00:00Z',
      updatedAt: '2026-12-21T09:30:00Z',
    },
    {
      id: 'ct_in_loop',
      projectId: 'proj-intel',
      slug: 'loop',
      title: '正在本机后台运行',
      status: 'active',
      docMarkdown: '',
      createdAt: '2026-12-21T08:00:00Z',
      updatedAt: '2026-12-21T09:20:00Z',
    },
    {
      id: 'ct_widget',
      projectId: 'proj-intel',
      slug: 'widget',
      title: '方案对比',
      status: 'active',
      docMarkdown: '',
      metricsJson: JSON.stringify({ widget: 'slider' }),
      createdAt: '2026-12-21T08:00:00Z',
      updatedAt: '2026-12-21T09:10:00Z',
    },
    {
      id: 'ct_done',
      projectId: 'proj-intel',
      slug: 'done',
      title: '已结项任务',
      status: 'resolved',
      docMarkdown: '',
      createdAt: '2026-12-21T07:00:00Z',
      updatedAt: '2026-12-21T07:30:00Z',
    },
  ];
  const issues = [
    {
      id: 'iss-1',
      projectId: 'proj-intel',
      number: 1,
      title: '已在待验收列表展示',
      status: 'in_review',
      priority: 'high',
      collabTopicId: 'ct_linked_review',
    },
  ];
  const loops = [
    {
      id: 'lp-1',
      topicId: 'ct_in_loop',
      status: 'running',
      round: 1,
      updatedAt: '2026-12-21T09:20:00Z',
    },
  ];

  const rows = aggregateDeskCollabTopics({ topics, issues, loops });
  assert.equal(rows.length, 1);
  assert.equal(rows[0].id, 'ct_standalone');
  assert.equal(rows[0].badge, '复核 · 苏宁');
});

test('buildCancelLoopGuardFromState extracts required guard fields for CancelLoopGuarded', () => {
  const guard = buildCancelLoopGuardFromState({
    id: 'lp_42',
    topicId: 'ct_42',
    workspacePath: '/tmp/wt',
    tool: 'codex',
    status: 'running',
    round: 2,
    attempt: 2,
    maxAttempts: 5,
    stateVersion: 7,
    guardToken: 'tok_xyz',
  });
  assert.deepEqual(guard, {
    expectedGuard: 'tok_xyz',
    expectedStateVersion: 7,
    expectedLoopId: 'lp_42',
    expectedRound: 2,
    expectedStatus: 'running',
  });
});

test('deliverySheet blocks signoff until PR3 formalReview is approved and unlocks once approved', () => {
  const baseDetail = {
    topic: {
      id: 'ct_3u',
      projectId: 'proj-1',
      slug: 'order',
      title: '订单功能开发',
      status: 'active',
      docMarkdown: '完成订单导出',
      assigneeUserId: 2,
      assigneeName: '林溪',
      reviewerUserId: 3,
      reviewerName: '苏宁',
      signerUserId: 1,
      signerName: '周悦',
      createdAt: '2026-12-21T08:00:00Z',
      updatedAt: '2026-12-21T08:05:00Z',
    },
    sources: [],
    entries: [],
    deliverySheet: {
      topic: {
        id: 'ct_3u',
        projectId: 'proj-1',
        title: '订单功能开发',
        status: 'active',
        updatedAt: '2026-12-21T08:05:00Z',
      },
      decisionRevision: { revisionNumber: 1, openDisagreements: 0, consensusState: 'decided' },
      deliveryStage: 'in_verification',
      currentCandidateId: 'cand_v2',
      currentCandidate: {
        id: 'cand_v2',
        versionLabel: 'V2',
        commitOrRef: 'abc1234',
        targetEnv: 'local_sample',
        verificationStatus: 'passed',
        evidenceSummary: '修复字段并补单测',
        createdBy: '林溪',
        createdAt: '2026-12-21T08:04:00Z',
        isCurrent: true,
        stale: false,
        needsReverify: false,
        receipts: [],
        autoTestRuns: [],
      },
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      formalReview: {
        status: 'pending',
        reviewerUserId: 3,
        reviewerName: '苏宁',
        valid: false,
        required: true,
      },
      nextGap: '',
      generatedAt: '2026-12-21T08:05:00Z',
    },
  };

  const pendingView = deliverySheet(baseDetail);
  assert.equal(pendingView.formalReviewRequired, true);
  assert.equal(pendingView.formalReviewApproved, false);
  assert.equal(pendingView.formalReviewBlocked, true);
  assert.equal(pendingView.canSign, false, 'signoff MUST be blocked before formal review approval');
  assert.match(candidateChip(pendingView), /待 苏宁 复核/);

  const approvedDetail = {
    ...baseDetail,
    deliverySheet: {
      ...baseDetail.deliverySheet,
      formalReview: {
        id: 'rev_1',
        candidateId: 'cand_v2',
        versionLabel: 'V2',
        status: 'approved',
        reviewerUserId: 3,
        reviewerName: '苏宁',
        note: '预览核对无误，同意放行',
        valid: true,
        required: true,
      },
    },
  };
  const approvedView = deliverySheet(approvedDetail);
  assert.equal(approvedView.formalReviewApproved, true);
  assert.equal(approvedView.formalReviewBlocked, false);
  assert.equal(approvedView.canSign, true, 'signoff MUST unlock after formal review approval');

  // Also verify server's actual workSummary.review shape works when deliverySheet omits formalReview
  const viaWorkSummary = deliverySheet({
    ...baseDetail,
    deliverySheet: { ...baseDetail.deliverySheet, formalReview: null },
    workSummary: {
      review: {
        id: 'rev_ws',
        candidateId: 'cand_v2',
        versionLabel: 'V2',
        status: 'approved',
        reviewerUserId: 3,
        reviewerName: '苏宁',
        valid: true,
        required: true,
      },
    },
  });
  assert.equal(viaWorkSummary.formalReviewApproved, true);
  assert.equal(viaWorkSummary.canSign, true);
});

test('WExam P0-2: deliverySheet blocks signoff when workSummary omits accept_delivery (non-signer) or when no candidate exists', () => {
  const noCandDetail = {
    topic: {
      id: 'ct_nocand',
      projectId: 'proj-wexam',
      slug: 'resume',
      title: '断点续学',
      status: 'active',
      docMarkdown: '实现断点续学',
      signerUserId: 1,
      signerName: '周悦',
      createdAt: '2026-12-22T01:00:00Z',
      updatedAt: '2026-12-22T01:05:00Z',
    },
    sources: [],
    entries: [
      {
        id: 'e1',
        topicId: 'ct_nocand',
        kind: 'fix_receipt',
        authorName: '林溪',
        bodyMarkdown: '改完了',
        createdAt: '2026-12-22T01:05:00Z',
      },
    ],
    deliverySheet: {
      topic: { id: 'ct_nocand', projectId: 'proj-wexam', title: '断点续学', status: 'active', updatedAt: '2026-12-22T01:05:00Z' },
      deliveryStage: 'in_progress',
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: '尚无交付候选',
      generatedAt: '2026-12-22T01:05:00Z',
    },
  };
  assert.equal(deliverySheet(noCandDetail).canSign, false);

  const nonSignerDetail = {
    ...noCandDetail,
    deliverySheet: {
      ...noCandDetail.deliverySheet,
      deliveryStage: 'in_verification',
      currentCandidateId: 'cand_1',
      currentCandidate: {
        id: 'cand_1',
        versionLabel: 'V1',
        commitOrRef: 'abc',
        targetEnv: 'local_sample',
        verificationStatus: 'passed',
        createdAt: '2026-12-22T01:05:00Z',
        isCurrent: true,
        receipts: [],
        autoTestRuns: [],
      },
    },
    workSummary: {
      state: 'waiting_signoff',
      signerName: '周悦',
      forMe: false,
      allowedActions: ['download'],
    },
  };
  const view = deliverySheet(nonSignerDetail);
  assert.equal(view.canSign, false, 'non-signer developer MUST NOT be allowed to sign off in UI');
});

test('WExam P2: taskPresentation must not show 正在做 when authoritative latestRun failed at same/newer round', () => {
  const topic = {
    id: 'ct_fail_contradict',
    projectId: 'proj-wexam',
    slug: 'resume',
    title: '断点续学',
    status: 'active',
    docMarkdown: '实现断点续学',
    createdAt: '2026-12-22T01:00:00Z',
    updatedAt: '2026-12-22T01:05:00Z',
  };
  const detail = {
    topic,
    sources: [],
    entries: [],
    latestRun: {
      id: 'run_1',
      topicId: topic.id,
      status: 'failed',
      verdict: 'failed',
      round: 1,
      lastError: 'unittest failed',
    },
  };
  const staleRunningLoop = {
    id: 'lp_1',
    topicId: topic.id,
    status: 'running',
    round: 1,
    attempt: 1,
    maxAttempts: 3,
    updatedAt: '2026-12-22T01:04:00Z',
  };
  const pres = taskPresentation(topic, detail, null, undefined, staleRunningLoop);
  assert.equal(pres.label, '没有完成', 'failed latestRun at same round must beat stale running loop');
});

test('WExam P2: exited PTY with non-zero exitCode immediately reports 没有完成 over stale running server run', () => {
  const topic = {
    id: 'ct_pty_exit_1',
    projectId: 'proj-wexam',
    slug: 'resume',
    title: '断点续学',
    status: 'active',
    docMarkdown: '实现断点续学',
    createdAt: '2026-12-22T01:00:00Z',
    updatedAt: '2026-12-22T01:00:10Z',
  };
  const detail = {
    topic,
    sources: [],
    entries: [],
    latestRun: {
      id: 'run_stale',
      topicId: topic.id,
      status: 'running',
      round: 1,
      createdAt: '2026-12-22T01:00:05Z',
      updatedAt: '2026-12-22T01:00:06Z',
    },
  };
  const exitedPty = {
    id: 'pty_1',
    topicId: topic.id,
    worktreePath: '/tmp/wexam',
    toolId: 'claude',
    command: 'claude',
    state: 'exited',
    startedAt: '2026-12-22T01:00:05Z',
    lastOutputAt: '2026-12-22T01:00:08Z',
    exitCode: 1,
  };
  const pres = taskPresentation(topic, detail, null, exitedPty, null);
  assert.equal(pres.label, '没有完成', 'exited PTY (exitCode=1) must override stale running status');
});

test('WExam P2: aggregateDeskCollabTopics highlights 你来接手 for assigned-to-me or open unassigned topics', () => {
  const topics = [
    {
      id: 'ct_assigned_me',
      projectId: 'proj-wexam',
      slug: 'w1',
      title: '指派给林溪的任务',
      status: 'active',
      docMarkdown: '断点续学',
      assigneeUserId: 4,
      assigneeName: '林溪',
      reviewerUserId: 5,
      reviewerName: '苏宁',
      signerUserId: 3,
      signerName: '周悦',
      createdBy: '周悦',
      entryCount: 1,
      createdAt: '2026-12-22T08:00:00Z',
      updatedAt: '2026-12-22T08:01:00Z',
    },
    {
      id: 'ct_open_team',
      projectId: 'proj-wexam',
      slug: 'w2',
      title: '未指派团队需求',
      status: 'active',
      docMarkdown: '断点续学',
      signerUserId: 3,
      signerName: '周悦',
      createdBy: '周悦',
      entryCount: 1,
      createdAt: '2026-12-22T08:02:00Z',
      updatedAt: '2026-12-22T08:03:00Z',
    },
  ];
  const rows = aggregateDeskCollabTopics({
    topics,
    issues: [],
    loops: [],
    currentUserId: 4,
    currentUserName: '林溪',
    currentUserLogin: 'linxi',
  });
  assert.equal(rows.length, 2);
  assert.equal(rows[0].badge, '你来接手');
  assert.equal(rows[0].needsMyTakeover, true);
  assert.equal(rows[1].badge, '你来接手');
  assert.equal(rows[1].needsMyTakeover, true);
});

test('WExam P0-1: claimAndDispatchTeamTopic atomically calls acceptTakeover and NEVER falls back on 409 takeover_already_accepted', async () => {
  const topic = {
    id: 'ct_unassigned_1',
    projectId: 'proj-wexam',
    slug: 'resume',
    title: '断点续学',
    status: 'active',
    docMarkdown: '实现断点续学',
    updatedAt: '2026-12-22T01:00:00Z',
    contextVersion: 1,
    createdAt: '2026-12-22T01:00:00Z',
  };
  const calls = [];
  const res1 = await claimAndDispatchTeamTopic({
    base: 'http://127.0.0.1:4190',
    topic,
    detail: { topic, sources: [], entries: [], workSummary: { state: 'waiting_takeover' } },
    targetDeviceId: 'dev-linxi',
    tool: 'claude',
    accept: true,
    requestId: 'req-1',
    api: {
      acceptTakeover: async (_b, tid, body) => {
        calls.push({ fn: 'acceptTakeover', tid, body });
        return { ok: true, deviceOnline: true, topic: { ...topic, executorDeviceId: 'dev-linxi' } };
      },
      dispatchCollabTopic: async (_b, tid, body) => {
        calls.push({ fn: 'dispatchCollabTopic', tid, body });
        return { ok: true, deviceOnline: true };
      },
      pollCollabCommands: async () => {
        calls.push({ fn: 'pollCollabCommands' });
        return { ok: true, applied: 1 };
      },
    },
  });
  assert.equal(res1.mode, 'accepted_takeover');
  assert.equal(calls.filter((c) => c.fn === 'acceptTakeover').length, 1);
  assert.equal(calls.filter((c) => c.fn === 'dispatchCollabTopic').length, 0);
  assert.equal(calls.filter((c) => c.fn === 'pollCollabCommands').length, 1);

  // Second colleague receiving 409 takeover_already_accepted MUST propagate error and NEVER dispatch!
  let secondDispatched = false;
  await assert.rejects(
    () =>
      claimAndDispatchTeamTopic({
        base: 'http://127.0.0.1:4190',
        topic,
        detail: { topic, sources: [], entries: [], workSummary: { state: 'waiting_takeover' } },
        targetDeviceId: 'dev-suning',
        tool: 'codex',
        accept: true,
        requestId: 'req-2',
        api: {
          acceptTakeover: async () => {
            const err = new Error('该请求已由 林溪 接手');
            err.status = 409;
            err.code = 'takeover_already_accepted';
            throw err;
          },
          dispatchCollabTopic: async () => {
            secondDispatched = true;
            return { ok: true };
          },
          pollCollabCommands: async () => ({ ok: true, applied: 0 }),
        },
      }),
    /已由 林溪 接手/,
  );
  assert.equal(secondDispatched, false, '409 takeover_already_accepted must NEVER fall back to dispatch');

  // Topic without takeover_request (404 takeover_not_found) falls back cleanly to /dispatch
  const fallbackCalls = [];
  const res3 = await claimAndDispatchTeamTopic({
    base: 'http://127.0.0.1:4190',
    topic,
    detail: { topic, sources: [], entries: [] },
    targetDeviceId: 'dev-linxi',
    tool: 'codex',
    accept: true,
    requestId: 'req-3',
    api: {
      acceptTakeover: async () => {
        const err = new Error('当前没有待接手的请求');
        err.status = 404;
        err.code = 'takeover_not_found';
        throw err;
      },
      dispatchCollabTopic: async (_b, tid, body) => {
        fallbackCalls.push({ tid, body });
        return { ok: true, deviceOnline: true, alreadyActive: false };
      },
      pollCollabCommands: async () => ({ ok: true, applied: 1 }),
    },
  });
  assert.equal(res3.mode, 'dispatched');
  assert.equal(fallbackCalls.length, 1);

  assert.equal(
    isTopicClaimedOnServer(topic, { topic, sources: [], entries: [], workSummary: { state: 'waiting_takeover' } }),
    false,
  );
  assert.equal(
    isTopicClaimedOnServer(topic, {
      topic,
      sources: [],
      entries: [],
      takeoverRequest: { status: 'accepted', acceptedBy: '林溪' },
      workSummary: { state: 'running' },
    }),
    true,
  );
});

test('WExam P2: taskPresentation displayLabel avoids addressing non-actor as 你 when workSummary.forMe is false', () => {
  const topic = {
    id: 'ct_pronoun',
    projectId: 'proj-wexam',
    slug: 'resume',
    title: '断点续学',
    status: 'active',
    docMarkdown: '实现断点续学',
    signerName: '周悦',
    createdAt: '2026-12-22T01:00:00Z',
    updatedAt: '2026-12-22T01:05:00Z',
  };
  const detailSignoff = {
    topic,
    sources: [],
    entries: [],
    deliverySheet: {
      topic: { id: topic.id, projectId: topic.projectId, title: topic.title, status: 'active', updatedAt: topic.updatedAt },
      deliveryStage: 'tech_ready',
      currentCandidateId: 'cand_1',
      currentCandidate: {
        id: 'cand_1',
        versionLabel: 'V1',
        commitOrRef: 'abc',
        targetEnv: 'local_sample',
        verificationStatus: 'passed',
        evidenceComplete: true,
        createdAt: topic.updatedAt,
        isCurrent: true,
        receipts: [],
        autoTestRuns: [],
      },
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: '',
      generatedAt: topic.updatedAt,
    },
    workSummary: {
      state: 'waiting_signoff',
      stateLabel: '待周悦签收',
      nextActor: '周悦',
      signerName: '周悦',
      forMe: false,
      allowedActions: ['download'],
    },
  };
  const pres = taskPresentation(topic, detailSignoff, null, undefined, null);
  assert.equal(pres.displayLabel, '等周悦确认');
  assert.notEqual(pres.displayLabel, '等你确认');
});

test('WExam P2-2 & P2-3 (9360d8bf): taskPresentation sets forMe=false for colleague waiting_signoff and clears stale running loop once V1 candidate arrives', () => {
  const topic = {
    id: 'ct_canvas_race',
    projectId: 'proj-wexam',
    slug: 'resume',
    title: '断点续学',
    status: 'active',
    activeRound: 1,
    docMarkdown: '实现断点续学',
    signerName: '周悦',
    createdAt: '2026-12-22T01:00:00Z',
    updatedAt: '2026-12-22T01:05:00Z',
  };
  const detailV1 = {
    topic,
    sources: [],
    entries: [],
    latestRun: {
      id: 'run_1',
      round: 1,
      status: 'review',
      verdict: 'review',
      createdAt: '2026-12-22T01:00:10Z',
      updatedAt: '2026-12-22T01:00:12Z',
    },
    deliverySheet: {
      topic: { id: topic.id, projectId: topic.projectId, title: topic.title, status: 'active', updatedAt: topic.updatedAt },
      deliveryStage: 'tech_ready',
      currentCandidateId: 'cand_v1',
      currentCandidate: {
        id: 'cand_v1',
        round: 1,
        versionLabel: 'V1',
        commitOrRef: 'abc123',
        targetEnv: 'local_sample',
        verificationStatus: 'passed',
        evidenceComplete: true,
        createdAt: '2026-12-22T01:00:12Z',
        isCurrent: true,
        receipts: [],
        autoTestRuns: [],
      },
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: '',
      generatedAt: '2026-12-22T01:00:12Z',
    },
    workSummary: {
      state: 'waiting_signoff',
      stateLabel: '待周悦签收',
      nextActor: '周悦',
      signerName: '周悦',
      forMe: false,
      allowedActions: ['download'],
    },
  };
  // Stale local loop from 2s earlier still says running at round 1, even though V1 is already delivered!
  const staleLoop = {
    id: 'loop_1',
    topicId: topic.id,
    round: 1,
    attempt: 1,
    maxAttempts: 3,
    tool: 'claude',
    status: 'running',
    updatedAt: '2026-12-22T01:00:10Z',
  };
  const pres = taskPresentation(topic, detailV1, null, undefined, staleLoop);
  assert.equal(pres.displayLabel, '等周悦确认', 'P2-3: stale round-1 running loop must not override delivered V1');
  assert.equal(pres.forMe, false, 'P2-2: presentation must expose forMe=false so InfiniteCanvas core excludes colleague waiting_signoff');
});

test('WExam P2 (f71eff00 slowreply): waiting_human loop before server needs_reply detail shows 正在确认答复人 instead of stale executor name', () => {
  const topic = {
    id: 'ct_slow_reply',
    projectId: 'proj-wexam',
    slug: 'slow-reply',
    title: '断点续学',
    status: 'active',
    activeRound: 1,
    docMarkdown: '实现断点续学',
    assigneeName: '林溪',
    signerName: '周悦',
    createdAt: '2026-12-22T01:00:00Z',
    updatedAt: '2026-12-22T01:05:00Z',
  };
  // Stale detail still reflects previous "running" snapshot with nextActor = "林溪" and NO openQuestions yet!
  const staleRunningDetail = {
    topic,
    sources: [],
    entries: [],
    latestRun: {
      id: 'run_sr',
      round: 1,
      status: 'running',
      verdict: 'running',
      createdAt: '2026-12-22T01:00:10Z',
      updatedAt: '2026-12-22T01:00:12Z',
    },
    workSummary: {
      state: 'running',
      stateLabel: '处理中',
      nextActor: '林溪',
      forMe: false,
      allowedActions: [],
    },
  };
  const waitingLoop = {
    id: 'loop_sr',
    topicId: topic.id,
    round: 1,
    attempt: 2,
    maxAttempts: 2,
    tool: 'claude',
    status: 'waiting_human',
    humanQuestion: '自动修复失败，请确认方案',
    updatedAt: '2026-12-22T01:00:20Z',
  };
  const pres = taskPresentation(topic, staleRunningDetail, null, undefined, waitingLoop);
  assert.equal(pres.displayLabel, '正在确认答复人', 'P2 REPRODUCED [slowreply]: must not pair stale running nextActor with 等林溪回答');
  assert.equal(pres.replyAssigneePending, true);
  assert.equal(pres.forMe, false);

  // Positive control: local interactive PTY needs_input MUST still show 需要你回答 + forMe=true!
  const presPty = taskPresentation(
    topic,
    staleRunningDetail,
    null,
    { id: 'pty_1', worktreePath: '/tmp/w', toolId: 'claude', command: 'claude', state: 'needs_input', startedAt: '2026-12-22T01:00:20Z' },
    undefined,
  );
  assert.equal(presPty.displayLabel, '需要你回答');
  assert.equal(presPty.forMe, true);
  assert.equal(presPty.replyAssigneePending, false);
});

test('WExam P2 (f71eff00 deskok): partitionDeskReviews excludes colleague waiting_signoff from personal pending count and labels wait actor', () => {
  const issue = {
    id: 'iss_1',
    projectId: 'proj-wexam',
    number: 1,
    title: 'AI自习室断点续学',
    status: 'in_review',
    priority: 'medium',
    collabTopicId: 'ct_1',
    collabSummary: {
      state: 'waiting_signoff',
      stateLabel: '待周悦签收',
      nextActor: '周悦',
      signerName: '周悦',
      forMe: false,
    },
  };
  // For executor Linxi (forMe=false): personal myReviews=0, peerReviews=1 with "等周悦签收"!
  const forLinxi = partitionDeskReviews({
    issues: [issue],
    linkedTopicIds: new Set(),
    currentUserId: 4,
    currentUserName: '林溪',
    currentUserLogin: 'linxi',
  });
  assert.equal(forLinxi.myReviews.length, 0);
  assert.equal(forLinxi.peerReviews.length, 1);
  assert.equal(forLinxi.peerReviews[0].waitLabel, '等周悦签收');

  // For signer Zhouyue (forMe=true): personal myReviews=1, peerReviews=0!
  const forZhouyue = partitionDeskReviews({
    issues: [{ ...issue, collabSummary: { ...issue.collabSummary, forMe: true } }],
    linkedTopicIds: new Set(),
    currentUserId: 3,
    currentUserName: '周悦',
    currentUserLogin: 'zhouyue',
  });
  assert.equal(forZhouyue.myReviews.length, 1);
  assert.equal(forZhouyue.peerReviews.length, 0);
  assert.equal(forZhouyue.myReviews[0].waitLabel, '待你签收');
});

test('WExam P2 (964fdf09 ownok): stale same-round claimed command must not keep 正在做 once V1 candidate & waiting_signoff arrive', () => {
  const topic = {
    id: 'ct_ownok_964',
    projectId: 'proj-wexam',
    slug: 'ownok',
    title: '断点续学',
    status: 'active',
    activeRound: 1,
    docMarkdown: '实现断点续学',
    signerName: '林溪',
    createdAt: '2026-12-22T01:00:00Z',
    updatedAt: '2026-12-22T01:05:00Z',
  };
  const detailV1 = {
    topic,
    sources: [],
    entries: [],
    // Stale round-1 claimed command still present in snapshot when V1 candidate & waiting_signoff already arrived!
    commands: [{ id: 'cmd_r1', kind: 'start', status: 'claimed', round: 1 }],
    latestRun: {
      id: 'run_ownok',
      round: 1,
      status: 'done',
      verdict: 'review',
      createdAt: '2026-12-22T01:00:01Z',
      updatedAt: '2026-12-22T01:00:05Z',
    },
    deliverySheet: {
      topic: { id: topic.id, projectId: topic.projectId, title: topic.title, status: 'active', updatedAt: topic.updatedAt },
      deliveryStage: 'tech_ready',
      currentCandidateId: 'dc_ownok_v1',
      currentCandidate: {
        id: 'dc_ownok_v1',
        round: 1,
        versionLabel: 'V1',
        commitOrRef: 'abc123',
        targetEnv: 'local_sample',
        verificationStatus: 'passed',
        evidenceComplete: true,
        createdAt: '2026-12-22T01:00:05Z',
        isCurrent: true,
        receipts: [],
        autoTestRuns: [],
      },
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: '',
      generatedAt: '2026-12-22T01:00:05Z',
    },
    workSummary: {
      state: 'waiting_signoff',
      stateLabel: '待林溪签收',
      nextActor: '林溪',
      signerName: '林溪',
      round: 1,
      forMe: true,
      allowedActions: ['accept_delivery', 'return_rework'],
    },
  };
  const staleLoop = {
    id: 'loop_ownok',
    topicId: topic.id,
    round: 1,
    attempt: 1,
    maxAttempts: 3,
    tool: 'claude',
    status: 'running',
    updatedAt: '2026-12-22T01:00:02Z',
  };
  const pres = taskPresentation(topic, detailV1, null, undefined, staleLoop);
  assert.equal(pres.displayLabel, '等你确认', 'P2 REPRODUCED [ownok]: stale round-1 claimed command must not keep 正在做 alongside V1');
});

test('WExam P2 (7edc7241 ownok5 mixed-direct): torn snapshot with stale running latestRun + delivered round-1 V1 must show 等你确认, while genuine round-2 running still shows 正在做', () => {
  const topic = {
    id: 'ct_ownok5_7edc',
    projectId: 'proj-wexam',
    slug: 'ownok5',
    title: '断点续学',
    status: 'active',
    activeRound: 1,
    docMarkdown: '实现断点续学',
    signerName: '林溪',
    createdAt: '2026-12-22T01:00:00Z',
    updatedAt: '2026-12-22T01:05:00Z',
  };
  const v1Candidate = {
    id: 'dc_ownok5_v1',
    round: 1,
    versionLabel: 'V1',
    commitOrRef: 'abc123',
    targetEnv: 'local_sample',
    verificationStatus: 'passed',
    evidenceComplete: true,
    createdAt: '2026-12-22T01:00:05Z',
    isCurrent: true,
    receipts: [],
    autoTestRuns: [],
  };
  // Torn snapshot (native/mixed.json Group E): fetchCollabTopic returned running latestRun (round 1),
  // then fetchDeliverySheet returned V1 passed (round 1).
  const tornDetail = {
    topic,
    sources: [],
    entries: [],
    commands: [{ id: 'cmd_r1', kind: 'start', status: 'applied', round: 1 }],
    latestRun: {
      id: 'run_r1',
      round: 1,
      status: 'running',
      verdict: 'running',
      createdAt: '2026-12-22T01:00:01Z',
      updatedAt: '2026-12-22T01:00:02Z',
    },
    deliverySheet: {
      topic: { id: topic.id, projectId: topic.projectId, title: topic.title, status: 'active', updatedAt: topic.updatedAt },
      deliveryStage: 'tech_ready',
      currentCandidateId: v1Candidate.id,
      currentCandidate: v1Candidate,
      candidates: [v1Candidate],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: '样例通过，可验收',
      generatedAt: '2026-12-22T01:00:05Z',
    },
    workSummary: {
      state: 'waiting_signoff',
      stateLabel: '待林溪签收',
      nextActor: '林溪',
      signerName: '林溪',
      round: 1,
      forMe: true,
      allowedActions: ['accept_delivery', 'return_rework'],
    },
  };
  const doneLoop = {
    id: 'loop_r1',
    topicId: topic.id,
    round: 1,
    attempt: 1,
    maxAttempts: 3,
    tool: 'claude',
    status: 'done',
    updatedAt: '2026-12-22T01:00:05Z',
  };
  const presTorn = taskPresentation(topic, tornDetail, null, undefined, doneLoop);
  assert.equal(presTorn.displayLabel, '等你确认', 'P2 REPRODUCED [ownok5 mixed-direct]: stale round-1 running latestRun must not override delivered V1');

  // Positive control: genuine round-2 rework running over round-1 V1 MUST still report 正在做!
  const v2RunningDetail = {
    ...tornDetail,
    topic: { ...topic, activeRound: 2 },
    latestRun: {
      id: 'run_r2',
      round: 2,
      status: 'running',
      verdict: 'running',
      createdAt: '2026-12-22T01:02:00Z',
      updatedAt: '2026-12-22T01:02:05Z',
    },
  };
  const presV2Run = taskPresentation(v2RunningDetail.topic, v2RunningDetail, null, undefined, doneLoop);
  assert.equal(presV2Run.displayLabel, '正在做', 'control: genuine round-2 running over V1 must remain 正在做');
});

test('WExam P1 (31e2a709 teamcache & owndirect): stale running workSummary + delivered V1 must NEVER substitute executor as reviewer or drop self-signer forMe', () => {
  // 1. teamcache: Linxi is executor, Suning is reviewer, Zhouyue is signer.
  // Both detail reads return stale running workSummary (nextActor='林溪', forMe=false), while deliverySheet has V1 tech_ready!
  const teamTopic = {
    id: 'ct_teamcache_31e',
    projectId: 'proj-wexam',
    slug: 'teamcache',
    title: '断点续学',
    status: 'active',
    activeRound: 1,
    docMarkdown: '实现断点续学',
    assigneeUserId: 4,
    assigneeName: '林溪',
    reviewerUserId: 5,
    reviewerName: '苏宁',
    signerUserId: 3,
    signerName: '周悦',
    createdAt: '2026-12-23T01:00:00Z',
    updatedAt: '2026-12-23T01:05:00Z',
  };
  const v1Cand = {
    id: 'dc_tc_v1',
    round: 1,
    versionLabel: 'V1',
    commitOrRef: 'abc123',
    targetEnv: 'local_sample',
    verificationStatus: 'passed',
    evidenceComplete: true,
    createdAt: '2026-12-23T01:00:05Z',
    isCurrent: true,
    receipts: [],
    autoTestRuns: [],
  };
  const staleTeamDetail = {
    topic: teamTopic,
    sources: [],
    entries: [],
    commands: [{ id: 'cmd_tc1', kind: 'start', status: 'applied', round: 1 }],
    latestRun: {
      id: 'run_tc1',
      round: 1,
      status: 'running',
      verdict: 'running',
      createdAt: '2026-12-23T01:00:01Z',
      updatedAt: '2026-12-23T01:00:02Z',
    },
    formalReview: { required: true, status: 'pending', valid: false, reviewerUserId: 5, reviewerName: '苏宁' },
    deliverySheet: {
      topic: { id: teamTopic.id, projectId: teamTopic.projectId, title: teamTopic.title, status: 'active', updatedAt: teamTopic.updatedAt },
      deliveryStage: 'tech_ready',
      currentCandidateId: v1Cand.id,
      currentCandidate: v1Cand,
      candidates: [v1Cand],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: 'V1 样例通过，可验收',
      generatedAt: '2026-12-23T01:00:05Z',
    },
    workSummary: {
      state: 'running',
      stateLabel: '执行中',
      nextActor: '林溪',
      assigneeUserId: 4,
      assigneeName: '林溪',
      reviewerUserId: 5,
      reviewerName: '苏宁',
      signerUserId: 3,
      signerName: '周悦',
      round: 1,
      forMe: false,
      allowedActions: [],
    },
  };
  const presTeam = taskPresentation(teamTopic, staleTeamDetail, null, undefined, null);
  assert.equal(presTeam.displayLabel, '等苏宁复核', 'P1 REPRODUCED [teamcache]: stale running workSummary.nextActor (林溪) must NEVER be displayed as 等林溪复核!');
  assert.equal(presTeam.forMe, false);

  // Also test when reviewerName is genuinely unknown during stale detail -> must show 正在确认复核人, NEVER 等林溪复核!
  const unknownRevTopic = { ...teamTopic, reviewerName: '' };
  const unknownRevDetail = {
    ...staleTeamDetail,
    topic: unknownRevTopic,
    formalReview: { required: true, status: 'pending', valid: false, reviewerUserId: 5, reviewerName: '' },
    workSummary: { ...staleTeamDetail.workSummary, reviewerName: '' },
  };
  const presUnknownRev = taskPresentation(unknownRevTopic, unknownRevDetail, null, undefined, null);
  assert.equal(presUnknownRev.displayLabel, '正在确认复核人', 'P1 REPRODUCED [teamcache unknown reviewer]: must show 正在确认复核人 instead of 等林溪复核');

  // 2. owndirect: Linxi is BOTH executor and signer, no reviewer.
  // Stale running workSummary has forMe=false, nextActor='林溪', while deliverySheet already has V1 tech_ready!
  const ownTopic = {
    ...teamTopic,
    id: 'ct_owndirect_31e',
    reviewerUserId: 0,
    reviewerName: '',
    signerUserId: 4,
    signerName: '林溪',
  };
  const staleOwnDetail = {
    ...staleTeamDetail,
    topic: ownTopic,
    formalReview: { required: false, status: 'pending', valid: false },
    workSummary: {
      state: 'running',
      stateLabel: '执行中',
      nextActor: '林溪',
      assigneeUserId: 4,
      assigneeName: '林溪',
      signerUserId: 4,
      signerName: '林溪',
      round: 1,
      forMe: false,
      allowedActions: [],
    },
  };
  const presOwn = taskPresentation(ownTopic, staleOwnDetail, null, undefined, null);
  assert.equal(presOwn.displayLabel, '等你确认', 'P1 REPRODUCED [owndirect]: self-signer must remain 等你确认 instead of degrading to 等林溪确认');
  assert.equal(presOwn.forMe, true);
});

test('WExam P1/P2 (e7eb69b6 teamself/teamonce/teamcache): stale waiting_review detail with approved deliverySheet.formalReview must flip to signer, and candidateChip must not show 可验收 while review pending', async () => {
  const { deliverySheet, candidateChip } = await import('../studio/state/deliverySheet.ts');
  const v1Cand = {
    id: 'dc_team_e7eb',
    round: 1,
    versionLabel: 'V1',
    commitOrRef: 'abc1234',
    targetEnv: 'local_sample',
    verificationStatus: 'passed',
    evidenceComplete: true,
    createdAt: '2026-12-23T01:00:05Z',
    isCurrent: true,
    receipts: [],
    autoTestRuns: [],
  };
  const teamTopic = {
    id: 'ct_teamself_e7eb',
    projectId: 'proj-wexam',
    slug: 'teamself',
    title: '断点续学',
    status: 'active',
    activeRound: 1,
    docMarkdown: '实现断点续学',
    assigneeUserId: 4,
    assigneeName: '林溪',
    reviewerUserId: 5,
    reviewerName: '苏宁',
    signerUserId: 3,
    signerName: '周悦',
    createdBy: '周悦',
    createdAt: '2026-12-23T01:00:00Z',
    updatedAt: '2026-12-23T01:05:00Z',
  };

  // 1. teamself (Zhouyue viewing): detail.workSummary is stale at waiting_review (nextActor='苏宁', forMe=false),
  //    while deliverySheet ALREADY carries formalReview={required:true, valid:true, status:'approved'} & viewerUserId=3!
  const staleWaitingReviewForZhouyue = {
    topic: teamTopic,
    sources: [],
    entries: [],
    commands: [],
    latestRun: { id: 'run_1', round: 1, status: 'done', verdict: 'review', createdAt: '2026-12-23T01:00:01Z', updatedAt: '2026-12-23T01:00:05Z' },
    formalReview: { required: true, status: 'pending', valid: false, reviewerUserId: 5, reviewerName: '苏宁' },
    deliverySheet: {
      topic: { id: teamTopic.id, projectId: teamTopic.projectId, title: teamTopic.title, status: 'active', signerUserId: 3, signerName: '周悦', reviewerUserId: 5, reviewerName: '苏宁', updatedAt: '2026-12-23T01:06:00Z' },
      deliveryStage: 'tech_ready',
      currentCandidateId: v1Cand.id,
      currentCandidate: v1Cand,
      candidates: [v1Cand],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      formalReview: { required: true, status: 'approved', valid: true, reviewerUserId: 5, reviewerName: '苏宁' },
      viewerUserId: 3,
      viewerName: '周悦',
      nextGap: '样例通过，可验收 · 责任人：周悦',
      generatedAt: '2026-12-23T01:06:00Z',
    },
    workSummary: {
      state: 'waiting_review',
      stateLabel: '待苏宁复核',
      nextActor: '苏宁',
      assigneeUserId: 4,
      assigneeName: '林溪',
      reviewerUserId: 5,
      reviewerName: '苏宁',
      signerUserId: 3,
      signerName: '周悦',
      round: 1,
      forMe: false,
      allowedActions: [],
    },
  };
  const presZhou = taskPresentation(teamTopic, staleWaitingReviewForZhouyue, null, undefined, null);
  assert.equal(presZhou.displayLabel, '等你确认', 'P1 REPRODUCED [teamself]: stale waiting_review detail kept 苏宁 instead of 等你确认!');
  assert.equal(presZhou.forMe, true, 'P1 REPRODUCED [teamself]: signer Zhouyue must have forMe=true once formalReview is approved!');

  // 2. teamonce (Linxi viewing): same stale waiting_review detail, viewerUserId=4 (林溪) -> MUST say 等周悦确认, forMe=false!
  const staleWaitingReviewForLinxi = {
    ...staleWaitingReviewForZhouyue,
    deliverySheet: { ...staleWaitingReviewForZhouyue.deliverySheet, viewerUserId: 4, viewerName: '林溪' },
  };
  const presLin = taskPresentation(teamTopic, staleWaitingReviewForLinxi, null, undefined, null);
  assert.equal(presLin.displayLabel, '等周悦确认', 'P1 REPRODUCED [teamonce]: stale waiting_review detail showed 苏宁 instead of 等周悦确认!');
  assert.equal(presLin.forMe, false);

  // 3. P2 (teamcache candidateChip): when formalReview is pending, candidateChip MUST NOT show "可验收" even if gap string says so!
  const pendingRevDetail = {
    ...staleWaitingReviewForZhouyue,
    deliverySheet: {
      ...staleWaitingReviewForZhouyue.deliverySheet,
      formalReview: { required: true, status: 'pending', valid: false, reviewerUserId: 5, reviewerName: '苏宁' },
      nextGap: '样例通过，可验收 · 责任人：周悦',
    },
  };
  const chip = candidateChip(deliverySheet(pendingRevDetail));
  assert.ok(!chip.includes('可验收'), `P2 REPRODUCED [teamcache candidateChip]: should not say 可验收 while 苏宁 review pending, got ${chip}`);
  assert.ok(chip.includes('苏宁') && chip.includes('复核'), `P2 [teamcache candidateChip]: expected 待 苏宁 复核, got ${chip}`);
});

test('Item 2 Bug A: env_blocked pins & highlights at top for Linxi (forMe=true) and NEVER displays 复核 · suning on any user', () => {
  const blockedTopicBase = {
    id: 'ct_env_blocked_1',
    projectId: 'proj-wexam',
    slug: 'trial-notice',
    title: '统一试考提示，明确不计成绩',
    status: 'active',
    docMarkdown: '统一不计成绩提示',
    assigneeUserId: 4,
    assigneeName: '林溪',
    reviewerUserId: 5,
    reviewerName: '苏宁',
    signerUserId: 3,
    signerName: '伊默',
    executorDeviceId: 'dev-linxi',
    createdBy: '伊默',
    entryCount: 2,
    createdAt: '2026-12-23T08:00:00Z',
    updatedAt: '2026-12-23T08:05:00Z',
  };
  const newerTakeoverTopic = {
    id: 'ct_newer_takeover',
    projectId: 'proj-wexam',
    slug: 'newer',
    title: '更新的普通待接手需求',
    status: 'active',
    docMarkdown: '普通需求',
    assigneeUserId: 4,
    assigneeName: '林溪',
    createdBy: '伊默',
    entryCount: 1,
    createdAt: '2026-12-23T09:00:00Z',
    updatedAt: '2026-12-23T09:30:00Z',
    workSummary: {
      state: 'waiting_takeover',
      stateLabel: '等接手',
      nextActor: '林溪',
      nextActorUserId: 4,
      forMe: true,
    },
  };

  // 1. Linxi (executor / device owner): env_blocked MUST pin to index 0 above newer topics with unmistakable alert badge!
  const linxiTopic = {
    ...blockedTopicBase,
    workSummary: {
      state: 'env_blocked',
      stateLabel: '执行环境受阻',
      headline: '执行工具 codex 初始化失败：状态库不可写',
      primaryAction: '重新检查并继续',
      nextActor: '林溪',
      nextActorUserId: 4,
      forMe: true,
      envBlock: {
        reason: 'tool_init_failed',
        errorClass: 'state_db_unwritable',
        summary: '执行工具 codex 初始化失败：状态库不可写',
        diagnostic: 'Read-only file system (os error 30)',
        ownerUserId: 4,
        ownerName: '林溪',
        status: 'open',
        canRecheck: true,
      },
    },
  };
  const linxiRows = aggregateDeskCollabTopics({
    topics: [newerTakeoverTopic, linxiTopic],
    issues: [],
    loops: [],
    currentUserId: 4,
    currentUserName: '林溪',
    currentUserLogin: 'linxi',
  });
  assert.equal(linxiRows.length, 2);
  assert.equal(linxiRows[0].id, 'ct_env_blocked_1', 'env_blocked MUST pin above newer normal tasks on Linxi DeskHome');
  assert.equal(linxiRows[0].pinnedAlert, true);
  assert.equal(linxiRows[0].isEnvBlocked, true);
  assert.equal(linxiRows[0].tone, 'alert');
  assert.equal(linxiRows[0].badge, '执行环境受阻 · 需你处理');
  assert.equal(linxiRows[0].primaryAction, '重新检查并继续');
  assert.ok(!linxiRows[0].badge.includes('复核'), 'env_blocked must NEVER display 复核 · suning');

  // 2. Yimo (initiator/signer) & Suning (reviewer): accurate non-technical wait status, NEVER 复核 · suning or technical diagnostics!
  const nonExecTopic = {
    ...blockedTopicBase,
    workSummary: {
      state: 'env_blocked',
      stateLabel: '执行环境受阻',
      headline: '林溪的电脑暂时无法启动任务，等林溪处理',
      primaryAction: '查看详情',
      nextActor: '林溪',
      nextActorUserId: 4,
      forMe: false,
      envBlock: {
        reason: 'tool_init_failed',
        errorClass: 'state_db_unwritable',
        summary: '执行工具 codex 初始化失败：状态库不可写',
        diagnostic: 'Read-only file system (os error 30)',
        ownerUserId: 4,
        ownerName: '林溪',
        status: 'open',
        canRecheck: false,
      },
    },
  };
  const yimoRows = aggregateDeskCollabTopics({
    topics: [nonExecTopic],
    issues: [],
    loops: [],
    currentUserId: 3,
    currentUserName: '伊默',
    currentUserLogin: 'yimo',
  });
  assert.equal(yimoRows.length, 1);
  assert.equal(yimoRows[0].pinnedAlert, undefined);
  assert.equal(yimoRows[0].isEnvBlocked, true);
  assert.equal(yimoRows[0].badge, '等 林溪 处理');
  assert.ok(!yimoRows[0].badge.includes('复核') && !yimoRows[0].badge.includes('苏宁'));
  assert.ok(!(yimoRows[0].headline || '').includes('os error 30'));

  const suningRows = aggregateDeskCollabTopics({
    topics: [nonExecTopic],
    issues: [],
    loops: [],
    currentUserId: 5,
    currentUserName: '苏宁',
    currentUserLogin: 'suning',
  });
  assert.equal(suningRows.length, 1);
  assert.equal(suningRows[0].badge, '等 林溪 处理');
  assert.equal(suningRows[0].forMe, undefined);
  assert.ok(!suningRows[0].badge.includes('复核') && !suningRows[0].badge.includes('苏宁'));

  // 3. Even if a stale linked issue is still marked in_review (e.g. V2 rework hit env_blocked after V1),
  //    partitionDeskReviews skips it and aggregateDeskCollabTopics still surfaces & pins env_blocked for Linxi!
  const staleReviewIssue = {
    id: 'iss_v1_env_blk',
    projectId: 'proj-wexam',
    number: 9,
    title: blockedTopicBase.title,
    status: 'in_review',
    priority: 'medium',
    collabTopicId: blockedTopicBase.id,
    collabSummary: { state: 'env_blocked', forMe: true, nextActor: '林溪' },
  };
  const partitioned = partitionDeskReviews({
    issues: [staleReviewIssue],
    topics: [linxiTopic],
    linkedTopicIds: new Set(),
    currentUserId: 4,
    currentUserName: '林溪',
    currentUserLogin: 'linxi',
  });
  assert.equal(partitioned.myReviews.length, 0);
  assert.equal(partitioned.peerReviews.length, 0);
  const linxiWithStaleIssue = aggregateDeskCollabTopics({
    topics: [linxiTopic],
    issues: [staleReviewIssue],
    loops: [],
    currentUserId: 4,
    currentUserName: '林溪',
    currentUserLogin: 'linxi',
  });
  assert.equal(linxiWithStaleIssue.length, 1);
  assert.equal(linxiWithStaleIssue[0].pinnedAlert, true);
  assert.equal(linxiWithStaleIssue[0].badge, '执行环境受阻 · 需你处理');
});

test('Item 2 Bug B: waiting_review & waiting_signoff with empty executorDeviceId NEVER show 待 linxi 接手 or 你来接手', () => {
  const baseV1Topic = {
    id: 'ct_v1_no_device',
    projectId: 'proj-wexam',
    slug: 'v1-review',
    title: '成绩导出 CSV 补齐考生编号',
    status: 'active',
    docMarkdown: '补齐考生编号',
    assigneeUserId: 4,
    assigneeName: 'linxi',
    reviewerUserId: 5,
    reviewerName: '苏宁',
    signerUserId: 3,
    signerName: '伊默',
    executorDeviceId: '',
    activeRunId: '',
    hasCandidate: true,
    deliveryStage: 'tech_ready',
    createdBy: '伊默',
    entryCount: 3,
    createdAt: '2026-12-23T08:00:00Z',
    updatedAt: '2026-12-23T08:15:00Z',
  };

  // Waiting review: Suning sees 待你复核, Yimo & Linxi see 待 苏宁 复核 (NEVER 待 linxi 接手!)
  const suningView = aggregateDeskCollabTopics({
    topics: [
      {
        ...baseV1Topic,
        workSummary: {
          state: 'waiting_review',
          stateLabel: '待苏宁复核',
          headline: 'V1 待你复核',
          primaryAction: '复核通过',
          nextActor: '苏宁',
          nextActorUserId: 5,
          versionLabel: 'V1',
          hasCandidate: true,
          forMe: true,
        },
      },
    ],
    issues: [],
    loops: [],
    currentUserId: 5,
    currentUserName: '苏宁',
    currentUserLogin: 'suning',
  });
  assert.equal(suningView[0].badge, '待你复核');
  assert.equal(suningView[0].needsMyTakeover, undefined);
  assert.equal(suningView[0].tone, 'review');

  const yimoView = aggregateDeskCollabTopics({
    topics: [
      {
        ...baseV1Topic,
        workSummary: {
          state: 'waiting_review',
          stateLabel: '待苏宁复核',
          headline: '等 苏宁 复核 V1',
          nextActor: '苏宁',
          nextActorUserId: 5,
          versionLabel: 'V1',
          hasCandidate: true,
          forMe: false,
        },
      },
    ],
    issues: [],
    loops: [],
    currentUserId: 3,
    currentUserName: '伊默',
    currentUserLogin: 'yimo',
  });
  assert.equal(yimoView[0].badge, '待 苏宁 复核');
  assert.equal(yimoView[0].needsMyTakeover, undefined);
  assert.ok(!yimoView[0].badge.includes('接手'));

  const linxiView = aggregateDeskCollabTopics({
    topics: [
      {
        ...baseV1Topic,
        workSummary: {
          state: 'waiting_review',
          stateLabel: '待苏宁复核',
          headline: '等 苏宁 复核 V1',
          nextActor: '苏宁',
          nextActorUserId: 5,
          versionLabel: 'V1',
          hasCandidate: true,
          forMe: false,
        },
      },
    ],
    issues: [],
    loops: [],
    currentUserId: 4,
    currentUserName: '林溪',
    currentUserLogin: 'linxi',
  });
  assert.equal(linxiView[0].badge, '待 苏宁 复核');
  assert.equal(linxiView[0].needsMyTakeover, undefined);
  assert.ok(!linxiView[0].badge.includes('接手'));

  // Waiting signoff: Yimo sees 待你签收, Linxi sees 待 伊默 签收!
  const yimoSignView = aggregateDeskCollabTopics({
    topics: [
      {
        ...baseV1Topic,
        workSummary: {
          state: 'waiting_signoff',
          stateLabel: '待伊默签收',
          headline: '苏宁已复核 V1',
          primaryAction: '签收 V1',
          nextActor: '伊默',
          nextActorUserId: 3,
          versionLabel: 'V1',
          hasCandidate: true,
          forMe: true,
        },
      },
    ],
    issues: [],
    loops: [],
    currentUserId: 3,
    currentUserName: '伊默',
    currentUserLogin: 'yimo',
  });
  assert.equal(yimoSignView[0].badge, '待你签收');
  assert.equal(yimoSignView[0].needsMyTakeover, undefined);

  const linxiSignView = aggregateDeskCollabTopics({
    topics: [
      {
        ...baseV1Topic,
        workSummary: {
          state: 'waiting_signoff',
          stateLabel: '待伊默签收',
          headline: '苏宁已复核 V1',
          nextActor: '伊默',
          nextActorUserId: 3,
          versionLabel: 'V1',
          hasCandidate: true,
          forMe: false,
        },
      },
    ],
    issues: [],
    loops: [],
    currentUserId: 4,
    currentUserName: '林溪',
    currentUserLogin: 'linxi',
  });
  assert.equal(linxiSignView[0].badge, '待 伊默 签收');
  assert.equal(linxiSignView[0].needsMyTakeover, undefined);

  // Even without workSummary, hasCandidate=true MUST suppress heuristic "待 linxi 接手"!
  const candidateOnlyFallback = aggregateDeskCollabTopics({
    topics: [baseV1Topic],
    issues: [],
    loops: [],
    currentUserId: 3,
    currentUserName: '伊默',
    currentUserLogin: 'yimo',
  });
  assert.equal(candidateOnlyFallback[0].badge, '待 苏宁 复核');
  assert.equal(candidateOnlyFallback[0].needsMyTakeover, undefined);
});

test('Item 4②: collab-only mode collapses 本机助手 & 本地终端 by default and prefers chineseName over loginName', () => {
  // Collab-only members (Yimo & Suning: connected to team, 0 worktrees, runner off)
  assert.equal(isCollabOnlyDeskMode({ worktreeCount: 0, hasTeam: true, runnerRunning: false }), true);
  const collabVis = deriveDeskLocalToolsVisibility({ worktreeCount: 0, hasTeam: true, runnerRunning: false });
  assert.deepEqual(collabVis, {
    collabOnly: true,
    collapseLocalToolsByDefault: true,
    showLocalTerminalInPrimaryNav: false,
    showLocalAssistantsExpandedByDefault: false,
  });

  // Executor with local worktree bound (Linxi): local tools remain directly visible
  assert.equal(isCollabOnlyDeskMode({ worktreeCount: 1, hasTeam: true, runnerRunning: false }), false);
  const devVis = deriveDeskLocalToolsVisibility({ worktreeCount: 1, hasTeam: true, runnerRunning: false });
  assert.deepEqual(devVis, {
    collabOnly: false,
    collapseLocalToolsByDefault: false,
    showLocalTerminalInPrimaryNav: true,
    showLocalAssistantsExpandedByDefault: true,
  });

  // Unbound local-only mode: keep local tools visible
  assert.equal(isCollabOnlyDeskMode({ worktreeCount: 0, hasTeam: false, runnerRunning: false }), false);

  // Display name preference: always prefer chineseName over loginName across onboarding & remote
  assert.equal(
    resolveDeskDisplayName({
      onboardingUser: { loginName: 'yimo', chineseName: '伊默' },
      remoteUser: { loginName: 'yimo', chineseName: '' },
    }),
    '伊默',
  );
  assert.equal(
    resolveDeskDisplayName({
      onboardingUser: { loginName: 'yimo', chineseName: '   ' },
      remoteUser: { loginName: 'yimo', chineseName: '伊默' },
    }),
    '伊默',
    'must check remoteUser.chineseName before falling back to onboardingUser.loginName',
  );
  assert.equal(
    resolveDeskDisplayName({
      onboardingUser: { loginName: 'suning', chineseName: '' },
      remoteUser: { loginName: 'suning', chineseName: '' },
    }),
    'suning',
    'falls back to loginName when chineseName is empty',
  );
  assert.equal(
    resolveDeskDisplayName({
      onboardingUser: { loginName: 'guest', chineseName: '访客', isGuest: true },
      remoteUser: { loginName: 'linxi', chineseName: '林溪' },
    }),
    '林溪',
  );
});
