import test from 'node:test';
import assert from 'node:assert/strict';
import { companionApi } from './api.ts';
import {
  webuddyCompanionApi,
  workItemDetailToCollabDetail,
  workItemToCollabTopic,
} from '../studio/client.ts';

function withMockFetch(handler) {
  const prevFetch = globalThis.fetch;
  const prevWindow = globalThis.window;
  globalThis.fetch = handler;
  globalThis.window = {
    setTimeout: globalThis.setTimeout,
    clearTimeout: globalThis.clearTimeout,
  };
  return () => {
    globalThis.fetch = prevFetch;
    globalThis.window = prevWindow;
  };
}

test('workItemToCollabTopic & workItemDetailToCollabDetail align with Go domain.WorkItem & FormalReviewSummary DTOs', () => {
  const workItem = {
    id: 'wi_ade_1',
    key: 'WI-42',
    projectId: 'proj_ade',
    repositoryId: 'repo_ade',
    title: '支持 WorkItem 全链路收口',
    intentMarkdown: '统一前端视图与状态机',
    acceptanceCriteria: 'tsc 与 test 通过',
    kind: 'feature',
    priority: 'high',
    labels: ['ade', 'm4'],
    status: 'awaiting_review',
    deliveryStage: 'awaiting_review',
    baseBranch: 'main',
    headCommitSha: 'abc1234',
    boundWorkspaceId: 'wt_local_1',
    contextVersion: 5,
    decisionRevision: 3,
    activeRound: 2,
    activeRunId: 'run_2',
    currentCandidateId: 'cand_v2',
    assigneeUserId: 4,
    assigneeName: '林溪',
    reviewerUserId: 5,
    reviewerName: '苏宁',
    signerUserId: 3,
    signerName: '伊默',
    policy: {
      sopMode: 'none',
      executorTool: 'codex',
      previewTier: 'auto',
      requireHeteroAi: true,
      requireHumanReview: true,
    },
    canvasLayout: { x: 240, y: 120, width: 320, height: 180 },
    createdBy: '伊默',
    updatedBy: '林溪',
    createdAt: '2026-12-25T08:00:00Z',
    updatedAt: '2026-12-25T09:00:00Z',
  };

  const topic = workItemToCollabTopic(workItem);
  assert.equal(topic.id, 'wi_ade_1');
  assert.equal(topic.status, 'active');
  assert.equal(topic.deliveryStage, 'awaiting_review');
  assert.deepEqual(topic.canvasLayout, { x: 240, y: 120, width: 320, height: 180 });
  assert.equal(topic.policy?.requireHumanReview, true);
  assert.equal(topic.policy?.executorTool, 'codex');

  const candV2 = {
    id: 'cand_v2',
    workItemId: 'wi_ade_1',
    round: 2,
    versionLabel: 'V2',
    commitSha: 'def5678',
    treeSha: 'tree_sha_v2',
    targetEnv: 'local_sample',
    verificationStatus: 'passed',
    evidenceSummary: '新增单测并通过',
    writerId: '4',
    contextVersion: 5,
    decisionRevision: 3,
    createdAt: '2026-12-25T08:45:00Z',
  };

  const detail = workItemDetailToCollabDetail({
    workItem,
    entries: [
      {
        id: 'ent_1',
        workItemId: 'wi_ade_1',
        kind: 'review',
        authorName: '苏宁',
        bodyMarkdown: '请补齐边界单测',
        createdAt: '2026-12-25T08:30:00Z',
      },
    ],
    candidates: [candV2],
    reviews: [],
    signoffs: [],
    deliverySheet: {
      workItem,
      currentCandidate: candV2,
      candidates: [candV2],
      reviews: [],
      signoffs: [],
      formalReview: {
        required: true,
        status: 'approved',
        valid: true,
        candidateId: 'cand_v2',
        treeSha: 'tree_sha_v2',
        reviewerUserId: 5,
        reviewerName: '苏宁',
        review: {
          id: 'rev_1',
          workItemId: 'wi_ade_1',
          candidateId: 'cand_v2',
          treeSha: 'tree_sha_v2',
          requestId: 'req_1',
          reviewKind: 'formal_human',
          decision: 'approved',
          reviewerUserId: 5,
          reviewerId: '5',
          reviewerName: '苏宁',
          contextVersion: 5,
          decisionRevision: 3,
          valid: true,
          note: '代码验证通过',
          createdAt: '2026-12-25T08:50:00Z',
        },
      },
      nextGap: '待签收',
    },
  });

  assert.equal(detail.entries[0].kind, 'formal_review');
  assert.equal(detail.deliverySheet?.currentCandidate?.id, 'cand_v2');
  assert.equal(detail.deliverySheet?.formalReview?.id, 'rev_1');
  assert.equal(detail.deliverySheet?.formalReview?.status, 'approved');
  assert.equal(detail.deliverySheet?.formalReview?.valid, true);
  assert.equal(detail.deliverySheet?.formalReview?.fileDigest, 'tree_sha_v2');
  assert.equal(detail.deliverySheet?.formalReview?.note, '代码验证通过');
});

test('ABA confirm-challenge uses exact decision/expectedRound fields and honors pre-fetched challenge', async () => {
  const calls = [];
  const restore = withMockFetch(async (url, init = {}) => {
    calls.push({
      url: String(url),
      method: init.method || 'GET',
      body: init.body ? JSON.parse(String(init.body)) : undefined,
    });
    if (String(url).endsWith('/confirm-challenge')) {
      return new Response(
        JSON.stringify({
          nonce: 'nonce_aba_1',
          workItemId: 'wi_1',
          candidateId: 'cand_v2',
          treeSha: 'tree_v2',
          contextVersion: 5,
          decisionRevision: 3,
          round: 2,
          action: JSON.parse(String(init.body || '{}')).action,
          expiresAt: '2026-12-25T12:00:00Z',
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    }
    return new Response(JSON.stringify({ ok: true, id: 'rec_1' }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    });
  });

  try {
    // 1. Two-step explicit ABA: fetch challenge first, show modal, then submit with challenge.
    const ch = await webuddyCompanionApi.createConfirmChallenge(
      'http://127.0.0.1:4177',
      'wi_1',
      'cand_v2',
      'review_approve',
    );
    await webuddyCompanionApi.recordFormalReview('http://127.0.0.1:4177', 'wi_1', {
      candidateId: 'cand_v2',
      decision: 'approved',
      note: '代码验证通过',
      challenge: ch,
    });
    // 2. Also support review_return + signoff_accept
    await webuddyCompanionApi.recordFormalReview('http://127.0.0.1:4177', 'wi_1', {
      candidateId: 'cand_v2',
      decision: 'returned',
      note: '请补单测',
    });
    await webuddyCompanionApi.submitDeliveryAcceptance('http://127.0.0.1:4177', 'wi_1', {
      candidateId: 'cand_v2',
      stage: 'business_accepted',
      env: 'local_sample',
      note: '准予上线',
    });
    // 3. Signoff return ABA flow (two-step: challenge first -> signoffs stage='returned')
    const returnChallenge = await webuddyCompanionApi.createConfirmChallenge(
      'http://127.0.0.1:4177',
      'wi_1',
      'cand_v2',
      'signoff_return',
    );
    await webuddyCompanionApi.submitDeliveryAcceptance('http://127.0.0.1:4177', 'wi_1', {
      candidateId: 'cand_v2',
      stage: 'returned',
      env: 'local_sample',
      note: '接口返回码不一致，请退回修复',
      challenge: returnChallenge,
    });
    // 4. Candidate manual registration includes treeSha
    await webuddyCompanionApi.createDeliveryCandidate('http://127.0.0.1:4177', 'wi_1', {
      commitOrRef: 'abc1234567890abcdef1234567890abcdef123456',
      treeSha: 'fedcba9876543210fedcba9876543210fedcba98',
      versionLabel: 'V3',
      targetEnv: 'local_sample',
      evidenceSummary: '手动登记候选 V3',
    });
  } finally {
    restore();
  }

  assert.equal(calls.length, 9);
  // Pre-fetched challenge reused (no duplicate confirm-challenge)
  assert.equal(calls[0].url, 'http://127.0.0.1:4177/api/v1/work-items/wi_1/candidates/cand_v2/confirm-challenge');
  assert.equal(calls[0].body.action, 'review_approve');
  assert.equal(calls[1].url, 'http://127.0.0.1:4177/api/v1/work-items/wi_1/candidates/cand_v2/reviews');
  assert.equal(calls[1].body.decision, 'approved');
  assert.equal(calls[1].body.verdict, undefined);
  assert.equal(calls[1].body.expectedRound, 2);
  assert.equal(calls[1].body.round, undefined);
  assert.equal(calls[1].body.challengeNonce, 'nonce_aba_1');

  assert.equal(calls[2].body.action, 'review_return');
  assert.equal(calls[3].body.decision, 'returned');
  assert.equal(calls[3].body.expectedRound, 2);

  assert.equal(calls[4].body.action, 'signoff_accept');
  assert.equal(calls[5].url, 'http://127.0.0.1:4177/api/v1/work-items/wi_1/candidates/cand_v2/signoffs');
  assert.equal(calls[5].body.expectedRound, 2);
  assert.equal(calls[5].body.round, undefined);

  assert.equal(calls[6].body.action, 'signoff_return');
  assert.equal(calls[7].url, 'http://127.0.0.1:4177/api/v1/work-items/wi_1/candidates/cand_v2/signoffs');
  assert.equal(calls[7].body.stage, 'returned');
  assert.equal(calls[7].body.challengeNonce, 'nonce_aba_1');
  assert.equal(calls[7].body.expectedRound, 2);

  assert.equal(calls[8].url, 'http://127.0.0.1:4177/api/v1/work-items/wi_1/candidates');
  assert.equal(calls[8].body.treeSha, 'fedcba9876543210fedcba9876543210fedcba98');
});

test('CanvasLayout, Taste distilled[], smartEntry prompt, policy, TMH, TraceReplay, ROI, VSCode align to Go M1 DTOs', async () => {
  const calls = [];
  const restore = withMockFetch(async (url, init = {}) => {
    calls.push({
      url: String(url),
      method: init.method || 'GET',
      body: init.body ? JSON.parse(String(init.body)) : undefined,
    });
    if (String(url).includes('/taste/distill-from-work-item')) {
      return new Response(
        JSON.stringify({
          ok: true,
          count: 1,
          distilled: [
            {
              id: 'atom_distilled_1',
              dimension: 'anti_pattern',
              title: '显式处理错误',
              rule: '不要隐式 swallow error',
              sourceTool: 'work_item',
              sourceWorkItemId: 'wi_2',
              status: 'candidate',
            },
          ],
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    }
    if (String(url).endsWith('/vscode')) {
      return new Response(
        JSON.stringify({
          readOnly: true,
          workItemId: 'wi_2',
          candidateId: 'cand_1',
          treeSha: 'tree_1',
          url: '/vscode.html?workItem=wi_2&readonly=1',
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    }
    return new Response(
      JSON.stringify({
        ok: true,
        workItem: { id: 'wi_2', key: 'WI-2', projectId: 'proj_1', title: 'X', status: 'open', deliveryStage: 'not_started', contextVersion: 1, decisionRevision: 1, activeRound: 0, policy: {}, createdBy: 'u', updatedBy: 'u', createdAt: '', updatedAt: '' },
        rows: [{ id: 'tr_1', ticketNo: 'WI-2', scene: '登录态校验', beforeText: '200', afterText: '401', changed: true, pinned: false }],
        codeMap: { available: true, stats: { changedFiles: 2, upstreamFiles: 1, affectedEntrypoints: 1, touchedTables: 0, affectedFlows: 1 } },
        highRiskHits: ['internal/auth/session.go'],
        blindSpots: [],
        executionMinutes: 3.5,
        estimatedManualHoursSaved: 1.5,
        blockingDefectsCaught: 2,
        blindSpotsAcknowledged: 1,
        tokensUsed: 1200,
        costUsd: 0.012,
      }),
      { status: 200, headers: { 'Content-Type': 'application/json' } },
    );
  });

  try {
    await webuddyCompanionApi.updateCollabTopic('http://127.0.0.1:4177', 'wi_2', {
      canvasLayout: { x: 480, y: 260 },
    });
    await webuddyCompanionApi.updateWorkItemPolicy('http://127.0.0.1:4177', 'wi_2', {
      requireHumanReview: true,
      requireHeteroAi: true,
    });
    const tmh = await webuddyCompanionApi.fetchTMHImpact('http://127.0.0.1:4177', 'wi_2', 'cand_1');
    assert.equal(tmh.codeMap?.stats?.changedFiles, 2);
    assert.deepEqual(tmh.highRiskHits, ['internal/auth/session.go']);

    await webuddyCompanionApi.runAutoTest('http://127.0.0.1:4177', 'wi_2', 'cand_1');
    const tr = await webuddyCompanionApi.fetchTraceReplay('http://127.0.0.1:4177', 'wi_2', 'cand_1');
    assert.equal(tr.rows[0].scene, '登录态校验');
    await webuddyCompanionApi.pinTraceReplayGuardrail('http://127.0.0.1:4177', 'wi_2', 'cand_1', {
      rowId: 'tr_1',
      title: '登录态校验',
      beforeText: '200',
      afterText: '401',
    });
    const roi = await webuddyCompanionApi.fetchWorkItemROI('http://127.0.0.1:4177', 'wi_2');
    assert.equal(roi.estimatedManualHoursSaved, 1.5);
    const vsc = await webuddyCompanionApi.fetchVSCodeDescriptor('http://127.0.0.1:4177', 'wi_2');
    assert.equal(vsc.url, '/vscode.html?workItem=wi_2&readonly=1');

    await companionApi.smartEntryWorkItem({ projectId: 'proj_1', prompt: '修登录超时', autoDispatch: false });
    await companionApi.fetchDistillReport('proj_1');
    const dist = await companionApi.distillFromWorkItem('wi_2', '不要隐式 swallow error');
    assert.equal(dist.distilled?.[0]?.id, 'atom_distilled_1');
    await webuddyCompanionApi.promoteCollabTopicRule('http://127.0.0.1:4177', 'wi_2', {
      title: '显式处理错误',
      content: '不要隐式 swallow error',
      approve: true,
    });
  } finally {
    restore();
  }

  assert.equal(calls[0].method, 'PATCH');
  assert.deepEqual(calls[0].body.canvasLayout, { x: 480, y: 260 });
  assert.equal(calls[1].method, 'PUT');
  assert.equal(calls[1].body.requireHumanReview, true);
  assert.equal(calls[5].body.rowId, 'tr_1');
  assert.equal(calls[8].url, 'http://127.0.0.1:17390/api/v1/work-items/smart-entry');
  assert.equal(calls[8].body.prompt, '修登录超时');
  assert.equal(calls[8].body.input, undefined);
  assert.equal(calls[11].url, 'http://127.0.0.1:4177/api/v1/taste/distill-from-work-item');
  assert.equal(calls[12].url, 'http://127.0.0.1:4177/api/v1/taste/publish');
  assert.equal(calls[12].body.atomId, 'atom_distilled_1');
});
