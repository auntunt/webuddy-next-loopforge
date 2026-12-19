import test from 'node:test';
import assert from 'node:assert/strict';
import {
  createRemoteRefreshCoalescer,
  deriveDeskHomeSyncView,
  detectLocalSyncTransition,
  mergeRemoteSnapshotResult,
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
