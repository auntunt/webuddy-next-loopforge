import test from 'node:test';
import assert from 'node:assert/strict';
import {
  advanceHealthReachability,
  createRemoteRefreshCoalescer,
  deriveDeskHomeSyncView,
  deriveRemoteRefreshIntervalMs,
  detectLocalSyncTransition,
  findUnconfirmedRecentFinishedTopics,
  mergeRemoteSnapshotResult,
  nextDeliveryConfirmDelayMs,
  resolveTaskModalPresentation,
  snapshotLocalSyncState,
} from './deskSync.ts';

test('P1-E: detects local completion, question generation, and sync drain without triggering on idle polls', () => {
  const idle1 = snapshotLocalSyncState([], { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0 }, true);
  const idle2 = snapshotLocalSyncState([], { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0 }, true);
  const idleTr = detectLocalSyncTransition(idle1, idle2);
  assert.equal(idleTr.shouldRefreshRemote, false);
  assert.equal(idleTr.deliveryFinished, false);

  // Active task finishes locally -> immediate remote refresh + deliveryFinished transitional cue.
  const running = snapshotLocalSyncState(
    [{ id: 'lp-1', topicId: 'ct_done_1', status: 'running', round: 1, updatedAt: '2026-12-19T00:00:00Z' }],
    { activeLoops: 1, waitingLoops: 0, pendingSyncCount: 0 },
    true,
  );
  const finished = snapshotLocalSyncState([], { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0 }, true);
  const finTr = detectLocalSyncTransition(running, finished);
  assert.equal(finTr.shouldRefreshRemote, true);
  assert.equal(finTr.deliveryFinished, true);
  assert.deepEqual(finTr.finishedTopicIds, ['ct_done_1']);

  // Question raised locally -> immediate remote refresh (not deliveryFinished).
  const waiting = snapshotLocalSyncState(
    [{ id: 'lp-1', topicId: 'ct_done_1', status: 'waiting_human', round: 1, questionId: 'q_1', updatedAt: '2026-12-19T00:00:05Z' }],
    { activeLoops: 0, waitingLoops: 1, pendingSyncCount: 0 },
    true,
  );
  const qTr = detectLocalSyncTransition(running, waiting);
  assert.equal(qTr.shouldRefreshRemote, true);
  assert.equal(qTr.deliveryFinished, false);

  // Outbox pendingSyncCount drains 1 -> 0 -> immediate remote refresh + deliveryFinished.
  const syncing = snapshotLocalSyncState([], { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 1 }, true);
  const drained = snapshotLocalSyncState([], { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0 }, true);
  const syncTr = detectLocalSyncTransition(syncing, drained);
  assert.equal(syncTr.shouldRefreshRemote, true);
  assert.equal(syncTr.deliveryFinished, true);
});

test('P1-E: coalescer merges simultaneous remote refresh triggers without parallel storms', async () => {
  let active = 0;
  let maxConcurrent = 0;
  let calls = 0;
  let releaseFirst;
  const firstPending = new Promise(resolve => {
    releaseFirst = resolve;
  });

  const coalescer = createRemoteRefreshCoalescer(async () => {
    calls++;
    active++;
    maxConcurrent = Math.max(maxConcurrent, active);
    if (calls === 1) {
      await firstPending;
    }
    active--;
  });

  const p1 = coalescer.trigger();
  const p2 = coalescer.trigger();
  const p3 = coalescer.trigger();
  assert.equal(calls, 1);
  releaseFirst();
  await Promise.all([p1, p2, p3]);
  assert.equal(maxConcurrent, 1, 'must never run overlapping fetchRemote requests');
  assert.equal(calls, 2, 'burst during in-flight request should coalesce into at most one follow-up call');
});

test('P1-E: transitional DeskHome view displays syncing delivery cue (never false empty state) and preserves last valid remote state on error', () => {
  const syncingView = deriveDeskHomeSyncView({
    syncingDelivery: true,
    pendingCount: 0,
    hasLocalTasks: false,
    offline: false,
    remoteStale: false,
  });
  assert.equal(syncingView.showDeliverySyncing, true);
  assert.equal(syncingView.showIdleQuickStart, false);
  assert.match(syncingView.subtitle, /任务已结束，正在同步交付/);
  assert.doesNotMatch(syncingView.subtitle, /暂时没有待处理的任务/);

  const validPrev = {
    reachable: true,
    authOk: true,
    user: { id: 1, loginName: 'alice', chineseName: 'Alice' },
    projects: [{ id: 'proj-p', key: 'P', name: 'P' }],
    issues: [{ id: 'iss-1', projectId: 'proj-p', number: 1, title: '桌面与网页协作', status: 'in_review', collabTopicId: 'ct_1' }],
  };
  const onErr = mergeRemoteSnapshotResult(validPrev, { ok: false });
  assert.equal(onErr.stale, true);
  assert.equal(onErr.remote?.issues.length, 1, 'remote fetch error must preserve last valid issues');
  assert.equal(onErr.remote?.issues[0].title, '桌面与网页协作');

  const onUnreachable = mergeRemoteSnapshotResult(validPrev, { ok: true, remote: { reachable: false, authOk: false, projects: [], issues: [] } });
  assert.equal(onUnreachable.stale, true);
  assert.equal(onUnreachable.remote?.issues.length, 1, 'transient unreachable response must preserve last valid issues');
});

test('P1-E: separates normal DeskHome task management modal from quit decision modal and hides internal ct_ IDs', () => {
  const manage = resolveTaskModalPresentation({ entry: 'manage', view: 'manage', hasServerUrl: true, reachable: true, hasLoops: true });
  assert.equal(manage.showBackToQuit, false);
  assert.equal(manage.showQuitWindowButton, false);
  assert.equal(manage.showSwitchToManageButton, false);
  assert.equal(manage.closeButtonLabel, '关闭');
  assert.equal(manage.showInternalTopicId, false);

  const quit = resolveTaskModalPresentation({ entry: 'quit', view: 'quit', hasServerUrl: true, reachable: true, hasLoops: true });
  assert.equal(quit.showBackToQuit, false);
  assert.equal(quit.showQuitWindowButton, true);
  assert.equal(quit.showSwitchToManageButton, true);
  assert.equal(quit.closeButtonLabel, '返回');
  assert.equal(quit.showInternalTopicId, false);

  const quitManage = resolveTaskModalPresentation({ entry: 'quit', view: 'manage', hasServerUrl: true, reachable: true, hasLoops: true });
  assert.equal(quitManage.showBackToQuit, true);
  assert.equal(quitManage.showQuitWindowButton, true);
  assert.equal(quitManage.showInternalTopicId, false);
});

test('R23 Desktop P1 (partial 503): partial /api/issues 503 preserves existing pending tasks and marks stale', () => {
  const validPrev = {
    serverUrl: 'http://127.0.0.1:8080',
    reachable: true,
    authOk: true,
    user: { id: 1, loginName: 'alice', chineseName: 'Alice' },
    projects: [{ id: 'proj-p', key: 'P', name: 'P' }],
    issues: [{ id: 'iss-1', projectId: 'proj-p', number: 1, title: '桌面与网页协作', status: 'in_review', priority: 'medium', collabTopicId: 'ct_1' }],
    reviews: [],
    runs: [],
  };
  // Case A: structured failedSections includes 'issues'
  const partialStructured = mergeRemoteSnapshotResult(validPrev, {
    ok: true,
    remote: {
      serverUrl: 'http://127.0.0.1:8080',
      reachable: true,
      authOk: true,
      user: { id: 1, loginName: 'alice', chineseName: 'Alice' },
      projects: [{ id: 'proj-p', key: 'P', name: 'P' }],
      issues: [],
      reviews: [],
      runs: [],
      failedSections: ['issues'],
      warnings: ['issues: GET /api/issues returned HTTP 503: synthetic outage'],
    },
  });
  assert.equal(partialStructured.stale, true, 'partial issues failure must mark stale');
  assert.equal(partialStructured.remote?.issues.length, 1, 'partial issues 503 must preserve prior pending issues');
  assert.equal(partialStructured.remote?.issues[0].title, '桌面与网页协作');

  // Case B: backward-compatible warnings-only ('issues: ...') without failedSections
  const partialWarnings = mergeRemoteSnapshotResult(validPrev, {
    ok: true,
    remote: {
      serverUrl: 'http://127.0.0.1:8080',
      reachable: true,
      authOk: true,
      user: { id: 1, loginName: 'alice', chineseName: 'Alice' },
      projects: [{ id: 'proj-p', key: 'P', name: 'P' }],
      issues: [],
      reviews: [],
      runs: [],
      warnings: ['issues: GET /api/issues returned HTTP 503: temporary'],
    },
  });
  assert.equal(partialWarnings.stale, true);
  assert.equal(partialWarnings.remote?.issues.length, 1);

  // Case C: healthy empty issues (0 warnings, 0 failedSections) clears accepted tasks normally!
  const recoveredEmpty = mergeRemoteSnapshotResult(validPrev, {
    ok: true,
    remote: {
      serverUrl: 'http://127.0.0.1:8080',
      reachable: true,
      authOk: true,
      user: { id: 1, loginName: 'alice', chineseName: 'Alice' },
      projects: [{ id: 'proj-p', key: 'P', name: 'P' }],
      issues: [],
      reviews: [],
      runs: [],
      warnings: [],
    },
  });
  assert.equal(recoveredEmpty.stale, false);
  assert.equal(recoveredEmpty.remote?.issues.length, 0);
});

test('R23/R24 Desktop P1 (cache & peer): progressive delivery confirm covers >15s stale read and active review refreshes quickly without polling idle clients', () => {
  // Progressive delivery confirmation schedule must span >= 16s total to cover 6s and 15s stale reads.
  let totalMs = 0;
  let steps = 0;
  for (let i = 0; i < 12; i++) {
    const d = nextDeliveryConfirmDelayMs(i);
    if (d === null) break;
    assert.ok(d >= 400 && d <= 4000, 'each step must be bounded');
    totalMs += d;
    steps++;
  }
  assert.ok(steps >= 6 && steps <= 10, `expected 6-10 bounded confirmation retries, got ${steps}`);
  assert.ok(totalMs >= 16000, `expected confirmation window >= 16000ms to cover 15s cache lag, got ${totalMs}ms`);

  // Peer acceptance / degraded recovery refresh cadence: brisk (<=2.5s) while home visible & pending reviews or stale so peer acceptance clears well inside 5s; 60s when idle.
  const activeReviewMs = deriveRemoteRefreshIntervalMs({ home: true, hidden: false, pendingReviewCount: 1, remoteStale: false });
  assert.ok(activeReviewMs !== null && activeReviewMs >= 1500 && activeReviewMs <= 2500);
  const degradedMs = deriveRemoteRefreshIntervalMs({ home: true, hidden: false, pendingReviewCount: 0, remoteStale: true });
  assert.ok(degradedMs !== null && degradedMs >= 1500 && degradedMs <= 2500);
  const idleMs = deriveRemoteRefreshIntervalMs({ home: true, hidden: false, pendingReviewCount: 0, remoteStale: false });
  assert.equal(idleMs, 60000);
  assert.equal(deriveRemoteRefreshIntervalMs({ home: false, hidden: false, pendingReviewCount: 2, remoteStale: true }), null);
  assert.equal(deriveRemoteRefreshIntervalMs({ home: true, hidden: true, pendingReviewCount: 2, remoteStale: true }), null);

  // Transient single/double health check timeout under high load must NOT flip offline or trigger idle reconnect bursts.
  const m1 = advanceHealthReachability(true, 0, false, 3);
  assert.deepEqual(m1, { reachable: true, missStreak: 1 });
  const m2 = advanceHealthReachability(m1.reachable, m1.missStreak, false, 3);
  assert.deepEqual(m2, { reachable: true, missStreak: 2 });
  const recovered = advanceHealthReachability(m2.reachable, m2.missStreak, true, 3);
  assert.deepEqual(recovered, { reachable: true, missStreak: 0 });
  const m3 = advanceHealthReachability(m2.reachable, m2.missStreak, false, 3);
  assert.deepEqual(m3, { reachable: false, missStreak: 3 });
});

test('WExam P1 (e7eb69b6 proxyauto/proxyfast): sub-600ms fast task missed by active poll still triggers deliveryFinished via recentFinishedLoops while idle stays silent', () => {
  const before = snapshotLocalSyncState([], { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0, recentFinishedLoops: [] }, true);
  // Task starts and completes in 40ms between two 600ms polls: activeLoops is 0 in BOTH snapshots!
  const afterFast = snapshotLocalSyncState([], {
    activeLoops: 0,
    waitingLoops: 0,
    pendingSyncCount: 0,
    recentFinishedLoops: [{ topicId: 'ct_fast_1', loopId: 'lp_fast_1', round: 1, status: 'review', finishedAt: '2026-12-23T01:00:00.200Z' }],
  }, true);
  const tr = detectLocalSyncTransition(before, afterFast);
  assert.equal(tr.shouldRefreshRemote, true, 'P1-4 REPRODUCED [proxyfast]: sub-600ms completed task missed activeLoops transition!');
  assert.equal(tr.deliveryFinished, true, 'P1-4 REPRODUCED [proxyfast]: deliveryFinished must start bounded confirmation cadence!');
  assert.deepEqual(tr.finishedTopicIds, ['ct_fast_1']);

  // Subsequent idle poll with the SAME recentFinishedLoops must NOT re-trigger refresh!
  const steadyIdle = detectLocalSyncTransition(afterFast, afterFast);
  assert.equal(steadyIdle.shouldRefreshRemote, false);
  assert.equal(steadyIdle.deliveryFinished, false);
  assert.equal(steadyIdle.reason, 'idle');
});

test('WExam P1 (4f4c1a59 cold/coldme2): initial desktop startup seeing recentFinishedLoops surfaces coldRecentTopicIds so 6s stale /api/issues still confirms promptly without breaking idle', () => {
  const coldSnap = snapshotLocalSyncState([], {
    activeLoops: 0,
    waitingLoops: 0,
    pendingSyncCount: 0,
    recentFinishedLoops: [{ topicId: 'ct_cold_1', loopId: 'lp_cold_1', round: 1, status: 'done', finishedAt: '2026-12-23T06:00:00Z' }],
  }, true);
  const tr = detectLocalSyncTransition(null, coldSnap);
  assert.deepEqual(tr.coldRecentTopicIds, ['ct_cold_1'], 'P1-3 REPRODUCED [cold/coldme2]: initial snapshot dropped recentFinishedLoops and slept 60s!');

  // When topic is already running in a newer active loop, do not enroll it as cold finished.
  const activeNewRound = snapshotLocalSyncState(
    [{ id: 'lp_2', topicId: 'ct_cold_1', status: 'running', round: 2 }],
    {
      activeLoops: 1,
      waitingLoops: 0,
      pendingSyncCount: 0,
      recentFinishedLoops: [{ topicId: 'ct_cold_1', loopId: 'lp_cold_1', round: 1, status: 'done', finishedAt: '2026-12-23T06:00:00Z' }],
    },
    true,
  );
  const trActive = detectLocalSyncTransition(null, activeNewRound);
  assert.deepEqual(trActive.coldRecentTopicIds, []);

  // Reconnect after offline ALSO surfaces recentFinishedLoops for confirmation.
  const offlineSnap = snapshotLocalSyncState([], null, false);
  const trReconn = detectLocalSyncTransition(offlineSnap, coldSnap);
  assert.equal(trReconn.reason, 'reconnected');
  assert.deepEqual(trReconn.coldRecentTopicIds, ['ct_cold_1']);

  // findUnconfirmedRecentFinishedTopics checks each WorkItem individually:
  // 1) Stale WorkItem still showing running -> unconfirmed (keeps syncing!)
  const staleRemote = {
    serverUrl: 'http://127.0.0.1:8080',
    reachable: true,
    authOk: true,
    issues: [],
    workItems: [
      { id: 'ct_old_done', key: 'WI-1', projectId: 'p1', title: '旧已完成', intentMarkdown: '', kind: 'feature', priority: 'medium', status: 'completed', deliveryStage: 'signed_off', contextVersion: 1, decisionRevision: 1, activeRound: 1, policy: {}, createdBy: 'u', updatedBy: 'u', createdAt: '', updatedAt: '' },
      { id: 'ct_cold_1', key: 'WI-2', projectId: 'p1', title: '冷启动任务', intentMarkdown: '', kind: 'feature', priority: 'medium', status: 'active', deliveryStage: 'running', contextVersion: 1, decisionRevision: 1, activeRound: 1, policy: {}, createdBy: 'u', updatedBy: 'u', createdAt: '', updatedAt: '' },
    ],
    reviews: [],
    runs: [],
  };
  assert.deepEqual(
    findUnconfirmedRecentFinishedTopics(['ct_old_done', 'ct_cold_1'], staleRemote, null, { ct_cold_1: 1 }),
    ['ct_cold_1'],
    'must not let an older completed work item mask a stale running work item!',
  );

  // 2) Fresh WorkItem showing awaiting_review (coldcontrol) -> confirmed immediately (0 extra retries!)
  const freshRemote = {
    ...staleRemote,
    workItems: [
      { id: 'ct_cold_1', key: 'WI-2', projectId: 'p1', title: '冷启动任务', intentMarkdown: '', kind: 'feature', priority: 'medium', status: 'awaiting_review', deliveryStage: 'awaiting_review', contextVersion: 1, decisionRevision: 1, activeRound: 1, policy: {}, createdBy: 'u', updatedBy: 'u', createdAt: '', updatedAt: '' },
    ],
  };
  assert.deepEqual(findUnconfirmedRecentFinishedTopics(['ct_cold_1'], freshRemote, null, { ct_cold_1: 1 }), []);

  // 3) Already signed off (completed in workItems) -> confirmed immediately!
  assert.deepEqual(
    findUnconfirmedRecentFinishedTopics(
      ['ct_cold_1'],
      { ...staleRemote, workItems: [] },
      [{ ...staleRemote.workItems[1], status: 'completed', activeRound: 1 }],
      { ct_cold_1: 1 },
    ),
    [],
  );

  // 4) Same work item already entered a newer round (activeRound 2 > finished round 1) -> no stale confirmation loop!
  assert.deepEqual(
    findUnconfirmedRecentFinishedTopics(
      ['ct_cold_1'],
      staleRemote,
      [{ ...staleRemote.workItems[1], status: 'active', activeRound: 2 }],
      { ct_cold_1: 1 },
    ),
    [],
  );

  // 5) Subsequent steady idle polls with unchanged coldSnap stay completely silent!
  const trSteady = detectLocalSyncTransition(coldSnap, coldSnap);
  assert.equal(trSteady.shouldRefreshRemote, false);
  assert.deepEqual(trSteady.coldRecentTopicIds, []);
});

test('P0-3 / Unstarted clarity: brand-new unstarted task, env_blocked, waiting_human, or non-delivery outbox drain NEVER shows 「任务已结束，正在同步交付」', () => {
  // 1) Companion with authoritative recentFinishedLoops=[] drains an outbox ack/env_blocked event (pendingSyncCount 1 -> 0):
  //    Must refresh remote state, but deliveryFinished MUST be false!
  const outboxPending = snapshotLocalSyncState(
    [],
    { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 1, recentFinishedLoops: [] },
    true,
  );
  const outboxDrained = snapshotLocalSyncState(
    [],
    { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0, recentFinishedLoops: [] },
    true,
  );
  const trDrain = detectLocalSyncTransition(outboxPending, outboxDrained);
  assert.equal(trDrain.shouldRefreshRemote, true);
  assert.equal(trDrain.deliveryFinished, false, 'non-delivery outbox drain must NOT trigger delivery syncing cue');

  // 2) Active loop transitions to env_blocked (leaves ListPending, NOT in recentFinishedLoops):
  //    Must refresh remote immediately (loop_changed), but deliveryFinished MUST be false!
  const runningLoop = snapshotLocalSyncState(
    [{ id: 'lp_env_1', topicId: 'ct_env_1', status: 'running', round: 1, updatedAt: '2026-12-23T09:00:00Z' }],
    { activeLoops: 1, waitingLoops: 0, pendingSyncCount: 0, recentFinishedLoops: [] },
    true,
  );
  const envBlockedAfter = snapshotLocalSyncState(
    [],
    { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0, recentFinishedLoops: [] },
    true,
  );
  const trEnvBlocked = detectLocalSyncTransition(runningLoop, envBlockedAfter);
  assert.equal(trEnvBlocked.shouldRefreshRemote, true);
  assert.equal(trEnvBlocked.deliveryFinished, false, 'loop exiting to env_blocked/failed/cancelled must NOT claim task finished');
  assert.deepEqual(trEnvBlocked.finishedTopicIds, []);

  // 3) waiting_human loop disappearing (even without recentFinishedLoops field) MUST NOT trigger deliveryFinished!
  const waitingLoop = snapshotLocalSyncState(
    [{ id: 'lp_w1', topicId: 'ct_wait_1', status: 'waiting_human', round: 1, questionId: 'q_1', updatedAt: '2026-12-23T09:00:00Z' }],
    { activeLoops: 0, waitingLoops: 1, pendingSyncCount: 0 },
    true,
  );
  const afterCancelWait = snapshotLocalSyncState(
    [],
    { activeLoops: 0, waitingLoops: 0, pendingSyncCount: 0 },
    true,
  );
  const trCancelWait = detectLocalSyncTransition(waitingLoop, afterCancelWait);
  assert.equal(trCancelWait.deliveryFinished, false, 'vanishing waiting_human loop must NOT trigger deliveryFinished');

  // 4) Non-delivery status (env_blocked / failed / round 0) accidentally present in recentFinishedLoops is ignored!
  const badWatermark = snapshotLocalSyncState(
    [],
    {
      activeLoops: 0,
      waitingLoops: 0,
      pendingSyncCount: 0,
      recentFinishedLoops: [
        { topicId: 'ct_env_bad', loopId: 'lp_b1', round: 1, status: 'env_blocked', finishedAt: '2026-12-23T09:01:00Z' },
        { topicId: 'ct_unstarted', loopId: 'lp_b2', round: 0, status: 'review', finishedAt: '2026-12-23T09:01:00Z' },
      ],
    },
    true,
  );
  const trBad = detectLocalSyncTransition(null, badWatermark);
  assert.deepEqual(trBad.coldRecentTopicIds, [], 'env_blocked or round-0 entries must never enroll as finished deliveries');

  // 5) findUnconfirmedRecentFinishedTopics MUST skip brand-new unstarted / env_blocked work items!
  const remoteUnstarted = {
    serverUrl: 'http://127.0.0.1:8080',
    reachable: true,
    authOk: true,
    issues: [],
    reviews: [],
    runs: [],
  };
  const unconfirmed = findUnconfirmedRecentFinishedTopics(
    ['ct_new_1', 'ct_blk_1'],
    remoteUnstarted,
    [
      { id: 'ct_new_1', key: 'WI-10', projectId: 'p1', title: '全新未开工', intentMarkdown: '', kind: 'feature', priority: 'medium', status: 'open', deliveryStage: 'waiting_takeover', contextVersion: 1, decisionRevision: 1, activeRound: 0, policy: {}, createdBy: 'u', updatedBy: 'u', createdAt: '', updatedAt: '' },
      { id: 'ct_blk_1', key: 'WI-11', projectId: 'p1', title: '环境受阻', intentMarkdown: '', kind: 'feature', priority: 'medium', status: 'returned', deliveryStage: 'env_blocked', contextVersion: 1, decisionRevision: 1, activeRound: 1, policy: {}, createdBy: 'u', updatedBy: 'u', createdAt: '', updatedAt: '' },
    ],
    { ct_blk_1: 1 },
  );
  assert.deepEqual(unconfirmed, [], 'unstarted waiting_takeover and env_blocked topics must never keep delivery-syncing banner alive');

  // 6) deriveDeskHomeSyncView suppresses 「任务已结束，正在同步交付」 when unstarted tasks exist without confirmed finished topics!
  const unstartedHome = deriveDeskHomeSyncView({
    syncingDelivery: true,
    pendingCount: 0,
    hasLocalTasks: false,
    offline: false,
    remoteStale: false,
    unstartedTaskCount: 1,
    hasConfirmedFinishedTopics: false,
  });
  assert.equal(unstartedHome.showDeliverySyncing, false, 'brand-new unstarted task on DeskHome must NEVER show 任务已结束，正在同步交付');
  assert.equal(unstartedHome.subtitle, '');
});
