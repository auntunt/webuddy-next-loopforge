import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  canClickFormalReviewApprove,
  extractCandidateId,
  nextTopicOpenRequest,
  resolveStudioNavTransition,
  shouldShowLocalStart,
  triggerBestEffortLocalFreeze,
} from '../studio/state/studioFocusHelpers.ts';

const __dirname = dirname(fileURLToPath(import.meta.url));

function makeTopic(overrides = {}) {
  return {
    id: 'ct_hotfix_1',
    projectId: 'proj_wexam',
    slug: 'wexam-hotfix',
    title: '预测试热修复回归项',
    status: 'active',
    docMarkdown: '任务描述',
    createdAt: '2026-12-23T10:00:00Z',
    updatedAt: '2026-12-23T10:05:00Z',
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
        reviewerUserId: topic.reviewerUserId,
        reviewerName: topic.reviewerName,
        signerUserId: topic.signerUserId,
        signerName: topic.signerName,
        updatedAt: topic.updatedAt,
      },
      decisionRevision: {
        revisionNumber: 1,
        openDisagreements: 0,
        consensusState: 'decided',
      },
      deliveryStage: 'tech_ready',
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      nextGap: '',
      generatedAt: '2026-12-23T10:05:00Z',
    },
    ...overrides,
  };
}

test('Point 1c: triggerBestEffortLocalFreeze posts local-freeze on Companion, refreshes on success, and never fails registration', async () => {
  assert.equal(extractCandidateId({ id: 'cand-direct' }), 'cand-direct');
  assert.equal(extractCandidateId({ candidate: { id: 'cand-wrapped' } }), 'cand-wrapped');
  assert.equal(extractCandidateId(null), '');

  const calls = [];
  let refreshed = 0;
  const okFetch = async (url, init) => {
    calls.push({ url, method: init?.method, body: JSON.parse(String(init?.body || '{}')) });
    return {
      ok: true,
      json: async () => ({ ok: true, uploaded: true }),
    };
  };

  const resOk = await triggerBestEffortLocalFreeze({
    apiBase: 'http://127.0.0.1:17390/',
    topicId: 'ct_hotfix_1',
    candidateId: 'cand_v1',
    projectId: 'proj_wexam',
    repositoryId: 'repo_wexam',
    versionLabel: 'V1',
    targetBranch: 'main',
    handoffMarkdown: '手动登记候选 V1',
    fetchImpl: okFetch,
    onFrozen: async () => {
      refreshed += 1;
    },
  });
  assert.deepEqual(resOk, { attempted: true, frozen: true });
  assert.equal(refreshed, 1);
  assert.equal(calls.length, 1);
  assert.equal(
    calls[0].url,
    'http://127.0.0.1:17390/api/collab/topics/ct_hotfix_1/candidates/cand_v1/local-freeze',
  );
  assert.equal(calls[0].method, 'POST');
  assert.equal(calls[0].body.projectId, 'proj_wexam');
  assert.equal(calls[0].body.versionLabel, 'V1');

  // Non-2xx (e.g. 400 when machine has no local workspace) must NOT throw and must NOT trigger refresh
  let failedRefresh = 0;
  const resNoWorkspace = await triggerBestEffortLocalFreeze({
    apiBase: 'http://127.0.0.1:17390',
    topicId: 'ct_hotfix_1',
    candidateId: 'cand_v1',
    fetchImpl: async () => ({
      ok: false,
      json: async () => ({ ok: false, error: '无法定位本机工作区或仓库目录' }),
    }),
    onFrozen: () => {
      failedRefresh += 1;
    },
  });
  assert.deepEqual(resNoWorkspace, { attempted: true, frozen: false });
  assert.equal(failedRefresh, 0);

  // Network error must be swallowed gracefully (best-effort)
  const resNetErr = await triggerBestEffortLocalFreeze({
    apiBase: 'http://127.0.0.1:17390',
    topicId: 'ct_hotfix_1',
    candidateId: 'cand_v1',
    fetchImpl: async () => {
      throw new Error('ECONNREFUSED');
    },
  });
  assert.deepEqual(resNetErr, { attempted: true, frozen: false });

  // Missing base or candidateId -> no-op without calling fetch
  let skippedFetchCalled = false;
  const resMissingBase = await triggerBestEffortLocalFreeze({
    apiBase: '',
    topicId: 'ct_hotfix_1',
    candidateId: 'cand_v1',
    fetchImpl: async () => {
      skippedFetchCalled = true;
      return { ok: true, json: async () => ({ ok: true }) };
    },
  });
  const resMissingCand = await triggerBestEffortLocalFreeze({
    apiBase: 'http://127.0.0.1:17390',
    topicId: 'ct_hotfix_1',
    candidateId: '',
    fetchImpl: async () => {
      skippedFetchCalled = true;
      return { ok: true, json: async () => ({ ok: true }) };
    },
  });
  assert.deepEqual(resMissingBase, { attempted: false, frozen: false });
  assert.deepEqual(resMissingCand, { attempted: false, frozen: false });
  assert.equal(skippedFetchCalled, false);
});

test('Point 2: monotonic TopicOpenRequest + desk -> collab transition ALWAYS opens TaskFocusView directly', () => {
  // Monotonic counter advances even when clicking the EXACT same topic twice (or after null reset)
  let lastNonce = 0;
  const req1 = nextTopicOpenRequest(null, 'ct_same', lastNonce);
  assert.deepEqual(req1, { id: 'ct_same', nonce: 1 });
  lastNonce = req1.nonce;

  const req2 = nextTopicOpenRequest(null, 'ct_same', lastNonce);
  assert.deepEqual(req2, { id: 'ct_same', nonce: 2 });
  lastNonce = req2.nonce;

  const req3 = nextTopicOpenRequest(req2, 'ct_same', lastNonce);
  assert.deepEqual(req3, { id: 'ct_same', nonce: 3 });

  // Empty topicId is ignored
  assert.deepEqual(nextTopicOpenRequest(req3, '   ', req3.nonce), req3);

  // 1. First switch from DeskHome (studioSection='canvas') -> collab with task click opens TaskFocusView directly
  const t1 = resolveStudioNavTransition({
    prevSection: 'canvas',
    section: 'collab',
    currentSurface: { kind: 'board' },
    topicRequest: req1,
    lastHandledNonce: 0,
  });
  assert.equal(t1.shouldSwitchMode, true);
  assert.equal(t1.openedTopicId, 'ct_same');
  assert.deepEqual(t1.nextSurface, { kind: 'task', id: 'ct_same' });
  assert.equal(t1.nextHandledNonce, 1);

  // 2. Navigate back to DeskHome (collab -> canvas, request cleared to null) resets to board
  const tBackDesk = resolveStudioNavTransition({
    prevSection: t1.nextSection,
    section: 'canvas',
    currentSurface: t1.nextSurface,
    topicRequest: null,
    lastHandledNonce: t1.nextHandledNonce,
  });
  assert.equal(tBackDesk.shouldSwitchMode, true);
  assert.equal(tBackDesk.openedTopicId, null);
  assert.deepEqual(tBackDesk.nextSurface, { kind: 'board' });
  assert.equal(tBackDesk.nextHandledNonce, 1);

  // 3. Repeated click on the EXACT SAME task from DeskHome (or 「重新检查并继续」) STILL opens TaskFocusView!
  const t2 = resolveStudioNavTransition({
    prevSection: tBackDesk.nextSection,
    section: 'collab',
    currentSurface: tBackDesk.nextSurface,
    topicRequest: req2,
    lastHandledNonce: tBackDesk.nextHandledNonce,
  });
  assert.equal(t2.shouldSwitchMode, true);
  assert.equal(t2.openedTopicId, 'ct_same');
  assert.deepEqual(t2.nextSurface, { kind: 'task', id: 'ct_same' });
  assert.equal(t2.nextHandledNonce, 2);

  // 4. User clicked 返回列表 inside collab (still in section='collab'), then opens SAME task again -> opens TaskFocusView!
  const t3 = resolveStudioNavTransition({
    prevSection: 'collab',
    section: 'collab',
    currentSurface: { kind: 'board' },
    topicRequest: req3,
    lastHandledNonce: t2.nextHandledNonce,
  });
  assert.equal(t3.shouldSwitchMode, false);
  assert.equal(t3.openedTopicId, 'ct_same');
  assert.deepEqual(t3.nextSurface, { kind: 'task', id: 'ct_same' });
  assert.equal(t3.nextHandledNonce, 3);

  // 5. Clicking left-rail 「协作任务」 (desk -> collab with NO new topicRequest) opens board (not stale task)
  const tRailCollab = resolveStudioNavTransition({
    prevSection: 'canvas',
    section: 'collab',
    currentSurface: { kind: 'board' },
    topicRequest: null,
    lastHandledNonce: 3,
  });
  assert.equal(tRailCollab.shouldSwitchMode, true);
  assert.equal(tRailCollab.openedTopicId, null);
  assert.deepEqual(tRailCollab.nextSurface, { kind: 'board' });
});

test('Point 4a: canClickFormalReviewApprove allows ONLY designated reviewer (viewerUserId === reviewerUserId)', () => {
  const topic = makeTopic({
    assigneeUserId: 4,
    assigneeName: '林溪',
    reviewerUserId: 5,
    reviewerName: '苏宁',
    signerUserId: 3,
    signerName: '伊默',
  });
  const pendingReview = {
    required: true,
    status: 'pending',
    valid: false,
    reviewerUserId: 5,
    reviewerName: '苏宁',
  };

  // Designated reviewer (苏宁, id=5) -> TRUE
  const forReviewer = makeDetail(topic, {
    deliverySheet: {
      ...makeDetail(topic).deliverySheet,
      viewerUserId: 5,
      viewerName: '苏宁',
      formalReview: pendingReview,
    },
  });
  assert.equal(canClickFormalReviewApprove(forReviewer), true);

  // Initiator / Signer (伊默, id=3) -> FALSE
  const forSigner = makeDetail(topic, {
    deliverySheet: {
      ...makeDetail(topic).deliverySheet,
      viewerUserId: 3,
      viewerName: '伊默',
      formalReview: pendingReview,
    },
  });
  assert.equal(canClickFormalReviewApprove(forSigner), false);

  // Executor (林溪, id=4) -> FALSE
  const forExecutor = makeDetail(topic, {
    deliverySheet: {
      ...makeDetail(topic).deliverySheet,
      viewerUserId: 4,
      viewerName: '林溪',
      formalReview: pendingReview,
    },
  });
  assert.equal(canClickFormalReviewApprove(forExecutor), false);

  // Unknown viewer (viewerUserId missing/0) -> fails closed FALSE
  const forUnknown = makeDetail(topic, {
    deliverySheet: {
      ...makeDetail(topic).deliverySheet,
      viewerUserId: 0,
      formalReview: pendingReview,
    },
  });
  assert.equal(canClickFormalReviewApprove(forUnknown), false);

  // Reviewer ID present ONLY on formalReview -> still strictly enforced
  const topicNoRevField = makeTopic({ reviewerUserId: 0 });
  const reviewOnlyDetail = makeDetail(topicNoRevField, {
    deliverySheet: {
      ...makeDetail(topicNoRevField).deliverySheet,
      viewerUserId: 3,
      formalReview: pendingReview,
    },
  });
  assert.equal(canClickFormalReviewApprove(reviewOnlyDetail), false);
  assert.equal(canClickFormalReviewApprove(reviewOnlyDetail, 5), true);

  // Already approved formalReview -> FALSE even for reviewer
  const alreadyApproved = makeDetail(topic, {
    deliverySheet: {
      ...makeDetail(topic).deliverySheet,
      viewerUserId: 5,
      formalReview: { ...pendingReview, status: 'approved', valid: true },
    },
  });
  assert.equal(canClickFormalReviewApprove(alreadyApproved), false);

  // Invalidated formalReview -> TRUE only for reviewer, FALSE for signer
  const invalidated = makeDetail(topic, {
    deliverySheet: {
      ...makeDetail(topic).deliverySheet,
      viewerUserId: 5,
      formalReview: { ...pendingReview, status: 'invalidated', valid: false },
    },
  });
  assert.equal(canClickFormalReviewApprove(invalidated), true);
  assert.equal(canClickFormalReviewApprove(invalidated, 3), false);
});

test('Point 4b: shouldShowLocalStart hides 接手并交给 <CLI> for non-designated executors and collab-only users with zero local workspaces', () => {
  const yimo = { id: 3, loginName: 'yimo', chineseName: '伊默' };
  const linxi = { id: 4, loginName: 'linxi', chineseName: '林溪' };
  const suning = { id: 5, loginName: 'suning', chineseName: '苏宁' };

  const assignedToLinxi = makeTopic({ assigneeUserId: 4, assigneeName: '林溪' });
  const assignedDetail = makeDetail(assignedToLinxi, {
    deliverySheet: { ...makeDetail(assignedToLinxi).deliverySheet, candidates: [] },
  });
  const unassigned = makeTopic();
  const unassignedDetail = makeDetail(unassigned, {
    deliverySheet: { ...makeDetail(unassigned).deliverySheet, candidates: [] },
  });

  // Non-designated executor -> FALSE even if they have a local workspace
  assert.equal(
    shouldShowLocalStart({
      topic: assignedToLinxi,
      detail: assignedDetail,
      currentUser: yimo,
      hasLocalWorkspace: true,
    }),
    false,
  );
  assert.equal(
    shouldShowLocalStart({
      topic: assignedToLinxi,
      detail: assignedDetail,
      currentUser: suning,
      hasLocalWorkspace: true,
    }),
    false,
  );

  // Collab-only user with zero local workspaces -> FALSE even on unassigned or self-assigned topic
  assert.equal(
    shouldShowLocalStart({
      topic: unassigned,
      detail: unassignedDetail,
      currentUser: yimo,
      hasLocalWorkspace: false,
    }),
    false,
  );
  assert.equal(
    shouldShowLocalStart({
      topic: assignedToLinxi,
      detail: assignedDetail,
      currentUser: linxi,
      hasLocalWorkspace: false,
    }),
    false,
  );

  // Designated executor WITH local workspace -> TRUE
  assert.equal(
    shouldShowLocalStart({
      topic: assignedToLinxi,
      detail: assignedDetail,
      currentUser: linxi,
      hasLocalWorkspace: true,
    }),
    true,
  );

  // Unassigned topic WITH local workspace -> TRUE
  assert.equal(
    shouldShowLocalStart({
      topic: unassigned,
      detail: unassignedDetail,
      currentUser: linxi,
      hasLocalWorkspace: true,
    }),
    true,
  );
});

test('Structural regression guard: App, StudioWorkspace, DeliverySheetPanel, and CanvasArtifacts wire all 4 hotfix points', () => {
  const appSrc = readFileSync(resolve(__dirname, '../App.tsx'), 'utf8');
  const workspaceSrc = readFileSync(resolve(__dirname, '../studio/StudioWorkspace.tsx'), 'utf8');
  const deliverySrc = readFileSync(
    resolve(__dirname, '../studio/components/DeliverySheetPanel.tsx'),
    'utf8',
  );
  const artifactsSrc = readFileSync(
    resolve(__dirname, '../studio/components/CanvasArtifacts.tsx'),
    'utf8',
  );

  // Point 1c: DeliverySheetPanel invokes best-effort local-freeze after manual registerCandidate
  assert.match(deliverySrc, /triggerBestEffortLocalFreeze\(/);
  assert.match(deliverySrc, /extractCandidateId\(created\)/);
  assert.match(deliverySrc, /onFrozen:\s*\(\)\s*=>\s*onChanged\(\)/);

  // Point 2: App uses TopicOpenRequest + monotonic nonce; StudioWorkspace uses resolveStudioNavTransition
  assert.match(appSrc, /useState<TopicOpenRequest>\(null\)/);
  assert.match(appSrc, /initialTopicRequest=\{studioTopicRequest\}/);
  assert.match(workspaceSrc, /resolveStudioNavTransition\(/);
  assert.match(workspaceSrc, /initialTopicRequest\?: TopicOpenRequest/);

  // Point 4a: DeliverySheetPanel gates 「复核通过」 button and openSignoff/openDelivery drawers on canFormalReview
  assert.match(deliverySrc, /const canFormalReview = canClickFormalReviewApprove\(detail\);/);
  assert.match(deliverySrc, /\{active && canFormalReview && \(/);
  assert.doesNotMatch(
    deliverySrc,
    /formalReviewRequired && !formalReviewApproved && !drawer/,
  );

  // Point 4b: CanvasArtifacts imports and enforces shouldShowLocalStart + hasLocalWorkspace
  assert.match(artifactsSrc, /import \{ shouldShowLocalStart \} from "\.\.\/state\/studioFocusHelpers"/);
  assert.match(artifactsSrc, /const canStartLocally = shouldShowLocalStart\(/);
  assert.match(artifactsSrc, /hasLocalWorkspace,/);
  assert.match(artifactsSrc, /!canStartLocally \?/);
});
