import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolve, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  deriveComposerSubmitLabel,
  fetchCandidatePRStatus,
  formatProjectMemberName,
  refreshCandidatePRStatusAfterSignoff,
  resolvePreviewLaunchUrl,
  shouldShowConfirmDecision,
  shouldShowLocalStart,
} from '../studio/state/studioFocusHelpers.ts';

const __dirname = dirname(fileURLToPath(import.meta.url));

function makeTopic(overrides = {}) {
  return {
    id: 'topic-wexam-1',
    projectId: 'proj-wexam',
    slug: 'wexam-anti-drag',
    title: '简答题防拖拽与提示文案',
    status: 'active',
    docMarkdown: '禁止简答题输入框通过拖拽绕过粘贴限制',
    createdAt: '2026-12-23T01:00:00Z',
    updatedAt: '2026-12-23T01:05:00Z',
    ...overrides,
  };
}

function makeDetail(topic, overrides = {}) {
  return {
    topic,
    sources: [],
    entries: [],
    deliverySheet: {
      topic: {
        id: topic.id,
        projectId: topic.projectId,
        title: topic.title,
        status: topic.status,
        assigneeUserId: topic.assigneeUserId,
        assigneeName: topic.assigneeName,
        updatedAt: topic.updatedAt,
      },
      decisionRevision: {
        revisionNumber: 0,
        openDisagreements: 0,
        consensusState: 'discussing',
      },
      deliveryStage: 'not_started',
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: '',
      generatedAt: '2026-12-23T01:05:00Z',
    },
    ...overrides,
  };
}

test('Item 1: shouldShowConfirmDecision returns true ONLY for pure undecided discussion', () => {
  const pureDiscussion = makeTopic();
  const pureDetail = makeDetail(pureDiscussion, {
    entries: [
      {
        id: 'e1',
        topicId: pureDiscussion.id,
        kind: 'comment',
        authorName: '伊默',
        authorKind: 'human',
        summary: '',
        bodyMarkdown: '大家看看这个方案如何？',
        createdAt: '2026-12-23T01:02:00Z',
        updatedAt: '2026-12-23T01:02:00Z',
      },
    ],
  });
  assert.equal(shouldShowConfirmDecision(pureDiscussion, pureDetail), true);

  // Draft topic uses "提交评审", not "确认拍板"
  assert.equal(
    shouldShowConfirmDecision(makeTopic({ status: 'draft' }), makeDetail(makeTopic({ status: 'draft' }))),
    false,
  );

  // Resolved topic must hide "确认拍板"
  assert.equal(
    shouldShowConfirmDecision(
      makeTopic({ status: 'resolved' }),
      makeDetail(makeTopic({ status: 'resolved' })),
    ),
    false,
  );

  // Topic with currentCandidate (V1 delivered) MUST hide "确认拍板"
  const withCurrentCandidate = makeDetail(pureDiscussion, {
    deliverySheet: {
      ...makeDetail(pureDiscussion).deliverySheet,
      deliveryStage: 'tech_ready',
      currentCandidateId: 'cand-v1',
      currentCandidate: {
        id: 'cand-v1',
        versionLabel: 'V1',
        commitOrRef: 'abc1234',
        targetEnv: 'local_sample',
        verificationStatus: 'passed',
        evidenceSummary: '已实现防拖拽',
        createdBy: '林溪',
        createdAt: '2026-12-23T01:10:00Z',
        isCurrent: true,
        stale: false,
        needsReverify: false,
        receipts: [],
        autoTestRuns: [],
      },
    },
  });
  assert.equal(shouldShowConfirmDecision(pureDiscussion, withCurrentCandidate), false);

  // Topic with historical candidates.length > 0 MUST hide "确认拍板"
  const withCandidatesList = makeDetail(pureDiscussion, {
    deliverySheet: {
      ...makeDetail(pureDiscussion).deliverySheet,
      candidates: [{ id: 'cand-v1', versionLabel: 'V1' }],
    },
  });
  assert.equal(shouldShowConfirmDecision(pureDiscussion, withCandidatesList), false);

  // Dispatched / assigned / running / completed / env_blocked topics MUST hide "确认拍板"
  assert.equal(
    shouldShowConfirmDecision(
      makeTopic({ assigneeUserId: 4, assigneeName: '林溪' }),
      makeDetail(makeTopic({ assigneeUserId: 4, assigneeName: '林溪' })),
    ),
    false,
  );
  assert.equal(
    shouldShowConfirmDecision(
      makeTopic({ executorDeviceId: 'dev-linxi-mac' }),
      makeDetail(makeTopic({ executorDeviceId: 'dev-linxi-mac' })),
    ),
    false,
  );
  assert.equal(
    shouldShowConfirmDecision(
      pureDiscussion,
      makeDetail(pureDiscussion, {
        latestRun: { id: 'run-1', status: 'running', round: 1 },
      }),
    ),
    false,
  );
  assert.equal(
    shouldShowConfirmDecision(
      pureDiscussion,
      makeDetail(pureDiscussion, {
        latestRun: { id: 'run-1', status: 'done', round: 1 },
      }),
    ),
    false,
  );
  assert.equal(
    shouldShowConfirmDecision(
      pureDiscussion,
      makeDetail(pureDiscussion, {
        workSummary: { state: 'env_blocked', stateLabel: '执行环境受阻' },
      }),
    ),
    false,
  );
  assert.equal(
    shouldShowConfirmDecision(
      pureDiscussion,
      makeDetail(pureDiscussion, {
        workSummary: { state: 'waiting_review', stateLabel: '待复核' },
      }),
    ),
    false,
  );
  assert.equal(
    shouldShowConfirmDecision(
      pureDiscussion,
      makeDetail(pureDiscussion, {
        commands: [{ id: 'cmd-1', topicId: pureDiscussion.id, requestId: 'r1', kind: 'start', status: 'queued' }],
      }),
    ),
    false,
  );
  assert.equal(
    shouldShowConfirmDecision(
      pureDiscussion,
      makeDetail(pureDiscussion, {
        entries: [
          {
            id: 'e-dec',
            topicId: pureDiscussion.id,
            kind: 'debate_reply',
            stance: 'decision',
            authorName: '伊默',
            authorKind: 'human',
            summary: '',
            bodyMarkdown: '定了，按此执行。',
            createdAt: '2026-12-23T01:03:00Z',
            updatedAt: '2026-12-23T01:03:00Z',
          },
        ],
      }),
    ),
    false,
  );
});

test('Item 4①: shouldShowLocalStart hides local start CTA from non-executors (Yimo viewing Linxi task) and shows for Linxi / unassigned', () => {
  const yimo = { id: 3, loginName: 'yimo', chineseName: '伊默' };
  const linxi = { id: 4, loginName: 'linxi', chineseName: '林溪' };
  const suning = { id: 5, loginName: 'suning', chineseName: '苏宁' };

  const assignedToLinxi = makeTopic({
    assigneeUserId: 4,
    assigneeName: '林溪',
    reviewerUserId: 5,
    reviewerName: '苏宁',
    signerUserId: 3,
    signerName: '伊默',
  });
  const assignedDetail = makeDetail(assignedToLinxi);

  // Yimo (business initiator) MUST NOT see `▶ 让 <CLI> 开始做`
  assert.equal(
    shouldShowLocalStart({ topic: assignedToLinxi, detail: assignedDetail, currentUser: yimo }),
    false,
  );
  // Suning (reviewer) MUST NOT see `▶ 让 <CLI> 开始做`
  assert.equal(
    shouldShowLocalStart({ topic: assignedToLinxi, detail: assignedDetail, currentUser: suning }),
    false,
  );
  // Unknown viewer fails closed when assignee is designated
  assert.equal(
    shouldShowLocalStart({ topic: assignedToLinxi, detail: assignedDetail, currentUser: null }),
    false,
  );
  // Linxi (designated executor) DOES see `▶ 让 <CLI> 开始做`
  assert.equal(
    shouldShowLocalStart({ topic: assignedToLinxi, detail: assignedDetail, currentUser: linxi }),
    true,
  );
  // Also works when identity comes from deliverySheet.viewerUserId (TaskFocusView)
  assert.equal(
    shouldShowLocalStart({
      topic: assignedToLinxi,
      detail: {
        ...assignedDetail,
        deliverySheet: { ...assignedDetail.deliverySheet, viewerUserId: 4, viewerName: '林溪' },
      },
      currentUser: null,
    }),
    true,
  );
  assert.equal(
    shouldShowLocalStart({
      topic: assignedToLinxi,
      detail: {
        ...assignedDetail,
        deliverySheet: { ...assignedDetail.deliverySheet, viewerUserId: 3, viewerName: '伊默' },
      },
      currentUser: null,
    }),
    false,
  );

  // Assignee designated by name only
  const assignedByName = makeTopic({ assigneeName: '林溪' });
  assert.equal(shouldShowLocalStart({ topic: assignedByName, currentUser: yimo }), false);
  assert.equal(shouldShowLocalStart({ topic: assignedByName, currentUser: linxi }), true);

  // Unassigned topic -> eligible executor can start
  const unassigned = makeTopic();
  assert.equal(shouldShowLocalStart({ topic: unassigned, currentUser: linxi }), true);
  assert.equal(shouldShowLocalStart({ topic: unassigned, currentUser: yimo }), true);

  // Already delivered candidate -> hide local start even for Linxi
  const deliveredDetail = makeDetail(assignedToLinxi, {
    deliverySheet: {
      ...assignedDetail.deliverySheet,
      currentCandidate: { id: 'cand-v1', versionLabel: 'V1' },
    },
  });
  assert.equal(
    shouldShowLocalStart({ topic: assignedToLinxi, detail: deliveredDetail, currentUser: linxi }),
    false,
  );
});

test('Item 4③: post-signoff pr-status refresh immediately re-fetches stepper transition to ✓ 已签收', async () => {
  const calls = [];
  let signedOnServer = false;

  const mockFetch = async (url, init) => {
    calls.push({ url, cache: init?.cache });
    return {
      ok: true,
      json: async () => ({
        ok: true,
        status: {
          targetBranch: 'main',
          signedOff: signedOnServer,
          currentStage: signedOnServer ? 'signed_off' : 'pending_signoff',
          currentStageLabel: signedOnServer ? '已签收' : '待签收',
          steps: [
            { key: 'signed_off', label: '已签收', reached: signedOnServer },
            { key: 'pr_opened', label: '已提 PR', reached: false },
            { key: 'pr_merged', label: '已合入', reached: false },
            { key: 'deployed', label: '已上线', reached: false },
          ],
        },
      }),
    };
  };

  // Before signoff
  const before = await fetchCandidatePRStatus(
    'http://127.0.0.1:4177/',
    'topic-wexam-1',
    'cand-v1',
    mockFetch,
  );
  assert.equal(before?.currentStageLabel, '待签收');
  assert.equal(before?.steps?.[0]?.reached, false);

  // Simulate signoff completing on server -> immediately refresh detail + pr-status
  signedOnServer = true;
  let topicRefreshed = 0;
  const after = await refreshCandidatePRStatusAfterSignoff({
    apiBase: 'http://127.0.0.1:4177',
    topicId: 'topic-wexam-1',
    candidateId: 'cand-v1',
    onRefreshTopic: async () => {
      topicRefreshed += 1;
    },
    fetchImpl: mockFetch,
  });

  assert.equal(topicRefreshed, 1);
  assert.equal(calls.length, 2);
  assert.equal(
    calls[1].url,
    'http://127.0.0.1:4177/api/collab/topics/topic-wexam-1/candidates/cand-v1/pr-status',
  );
  assert.equal(calls[1].cache, 'no-store');
  assert.equal(after?.signedOff, true);
  assert.equal(after?.currentStageLabel, '已签收');
  assert.equal(after?.steps?.[0]?.label, '已签收');
  assert.equal(after?.steps?.[0]?.reached, true);
});

test('Item 3 & 4①: preview URL resolver & CommandComposer Chinese member naming / submit labels', () => {
  assert.equal(
    resolvePreviewLaunchUrl('http://127.0.0.1:4177/', {
      state: 'running',
      running: true,
      authBootstrapUrl: '/app-preview/_cand/cand-1/_auth?code=abc',
    }),
    'http://127.0.0.1:4177/app-preview/_cand/cand-1/_auth?code=abc',
  );
  assert.equal(
    resolvePreviewLaunchUrl('http://127.0.0.1:4177', {
      state: 'queued',
      running: false,
      authBootstrapUrl: '/app-preview/_cand/cand-1/_auth?code=abc',
    }),
    '',
  );

  const members = [
    { userId: 4, loginName: 'linxi', chineseName: '林溪', displayName: 'linxi' },
    { userId: 5, loginName: 'suning', chineseName: '苏宁' },
  ];
  assert.equal(formatProjectMemberName(members[0]), '林溪');
  assert.equal(formatProjectMemberName({ loginName: 'ops_bot' }), 'ops_bot');
  assert.equal(
    deriveComposerSubmitLabel({
      canvas: true,
      intent: 'ai',
      expanded: false,
      assigneeUserId: 4,
      currentUserId: 3,
      members,
    }),
    '派给 林溪',
  );
  assert.equal(
    deriveComposerSubmitLabel({
      canvas: true,
      intent: 'ai',
      expanded: false,
      assigneeUserId: undefined,
      currentUserId: 3,
      members,
    }),
    '开始做',
  );
});

test('Structural regression guard: unified CandidateAcceptanceCard, preview stage CSS, and composer role bar', () => {
  const focusSrc = readFileSync(
    resolve(__dirname, '../studio/components/TaskFocusView.tsx'),
    'utf8',
  );
  const canvasDetailSrc = readFileSync(
    resolve(__dirname, '../studio/components/CanvasDetail.tsx'),
    'utf8',
  );
  const cardSrc = readFileSync(
    resolve(__dirname, '../studio/components/CandidateAcceptanceCard.tsx'),
    'utf8',
  );
  const composerSrc = readFileSync(
    resolve(__dirname, '../studio/components/CommandComposer.tsx'),
    'utf8',
  );
  const cssSrc = readFileSync(
    resolve(__dirname, '../studio/webuddy-canvas.css'),
    'utf8',
  );

  // Both views share the exact same CandidateAcceptanceCard component (zero inline duplicate)
  assert.match(focusSrc, /from '\.\/CandidateAcceptanceCard'/);
  assert.match(focusSrc, /<CandidateAcceptanceCard/);
  assert.match(canvasDetailSrc, /from '\.\/CandidateAcceptanceCard'/);
  assert.match(canvasDetailSrc, /<CandidateAcceptanceCard/);
  assert.doesNotMatch(canvasDetailSrc, /function CandidateAcceptanceCard\(/);

  // Sandboxed iframe uses native src with zero document.write and has fullscreen toggle + preview-stage
  assert.match(cardSrc, /data-wb="preview-stage"/);
  assert.match(cardSrc, /data-wb="preview-fullscreen-toggle"/);
  assert.match(cardSrc, /sandbox="allow-scripts allow-forms allow-same-origin"/);
  assert.match(cardSrc, /referrerPolicy="no-referrer"/);
  assert.doesNotMatch(cardSrc, /document\.write/);

  // CSS escapes task-top 42% squeeze and sets generous preview-stage height
  assert.match(cssSrc, /\[data-wb="task-top"\]\[data-preview-open="true"\][\s\S]*?max-height:\s*none/);
  assert.match(cssSrc, /\[data-wb="preview-stage"\][\s\S]*?min-height:\s*560px[\s\S]*?height:\s*68vh/);

  // CommandComposer renders role-assign-bar directly when creating (not hidden behind expanded)
  assert.match(composerSrc, /const showRoleBar = canCreate && members\.length > 0/);
  assert.match(composerSrc, /\{showRoleBar && \(/);
});
