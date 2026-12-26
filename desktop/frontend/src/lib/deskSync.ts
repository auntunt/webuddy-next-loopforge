import type { PendingCollabLoop, RemoteSnapshot, WorkItem } from './types';

export interface RecentFinishedLoopHint {
  topicId: string;
  loopId?: string;
  round?: number;
  status?: string;
  finishedAt?: string;
}

export interface LocalSyncHealth {
  activeLoops?: number;
  waitingLoops?: number;
  needsSyncPoll?: boolean;
  pendingSyncCount?: number;
  recentFinishedLoops?: RecentFinishedLoopHint[];
}

export interface LocalSyncSnapshot {
  reachable: boolean;
  activeCount: number;
  waitingCount: number;
  pendingSyncCount: number;
  topicIds: string[];
  activeTopicIds: string[];
  hasRecentFinishedWatermark: boolean;
  loopStates: Record<string, string>;
  recentFinishedKeys: Record<string, string>;
  recentFinishedRounds: Record<string, number>;
}

export interface LocalSyncTransition {
  shouldRefreshRemote: boolean;
  deliveryFinished: boolean;
  finishedTopicIds: string[];
  coldRecentTopicIds: string[];
  reason: 'idle' | 'delivery_finished' | 'sync_drained' | 'loop_changed' | 'reconnected';
}

function isActiveLoopStatus(status?: string): boolean {
  const st = String(status || '').trim().toLowerCase();
  return !st || st === 'queued' || st === 'running' || st === 'verifying';
}

function isCompletedDeliveryStatus(status?: string): boolean {
  const st = String(status || '').trim().toLowerCase();
  return !st || st === 'review' || st === 'done';
}

export function snapshotLocalSyncState(
  loops: PendingCollabLoop[],
  healthSnap: LocalSyncHealth | null | undefined,
  reachable: boolean,
): LocalSyncSnapshot {
  const loopStates: Record<string, string> = {};
  const topicIds: string[] = [];
  const activeTopicIds: string[] = [];
  let loopActive = 0;
  let loopWaiting = 0;

  for (const lp of loops || []) {
    const tid = String(lp.topicId || lp.id || '').trim();
    if (!tid) continue;
    const isNew = !(tid in loopStates);
    if (isNew) {
      topicIds.push(tid);
    }
    if (lp.status === 'waiting_human') {
      loopWaiting++;
    } else if (isActiveLoopStatus(lp.status)) {
      loopActive++;
      if (isNew) {
        activeTopicIds.push(tid);
      }
    }
    const receiptSig = lp.replyReceipt
      ? `${lp.replyReceipt.questionId || ''}:${lp.replyReceipt.round || 0}`
      : '';
    loopStates[tid] = `${lp.status || ''}|${lp.round || 0}|${lp.questionId || ''}|${lp.forMe === false ? 'other' : 'me'}|${receiptSig}`;
  }
  topicIds.sort();
  activeTopicIds.sort();

  const activeCount = reachable
    ? Math.max(loopActive, healthSnap?.activeLoops ?? 0)
    : loopActive;
  const waitingCount = reachable
    ? Math.max(loopWaiting, healthSnap?.waitingLoops ?? 0)
    : loopWaiting;
  const pendingSyncCount = reachable ? Math.max(0, healthSnap?.pendingSyncCount ?? 0) : 0;
  const hasRecentFinishedWatermark = reachable && Array.isArray(healthSnap?.recentFinishedLoops);
  const recentFinishedKeys: Record<string, string> = {};
  const recentFinishedRounds: Record<string, number> = {};
  if (hasRecentFinishedWatermark) {
    for (const fin of healthSnap!.recentFinishedLoops!) {
      const tid = String(fin?.topicId || '').trim();
      if (!tid) continue;
      if (!isCompletedDeliveryStatus(fin.status)) continue;
      if (fin.round !== undefined && Number(fin.round) <= 0) continue;
      recentFinishedKeys[tid] = `${fin.loopId || ''}|${fin.round || 0}|${fin.status || ''}|${fin.finishedAt || ''}`;
      recentFinishedRounds[tid] = Number(fin.round || 0);
    }
  }

  return {
    reachable,
    activeCount,
    waitingCount,
    pendingSyncCount,
    topicIds,
    activeTopicIds,
    hasRecentFinishedWatermark,
    loopStates,
    recentFinishedKeys,
    recentFinishedRounds,
  };
}

function collectColdRecentTopicIds(snap: LocalSyncSnapshot): string[] {
  if (!snap.reachable) return [];
  const activeSet = new Set(snap.topicIds);
  return Object.keys(snap.recentFinishedKeys || {})
    .filter(tid => Boolean(tid) && !activeSet.has(tid))
    .sort();
}

export function detectLocalSyncTransition(
  prev: LocalSyncSnapshot | null,
  next: LocalSyncSnapshot,
): LocalSyncTransition {
  if (!prev) {
    return {
      shouldRefreshRemote: false,
      deliveryFinished: false,
      finishedTopicIds: [],
      coldRecentTopicIds: collectColdRecentTopicIds(next),
      reason: 'idle',
    };
  }
  if (!next.reachable) {
    return {
      shouldRefreshRemote: false,
      deliveryFinished: false,
      finishedTopicIds: [],
      coldRecentTopicIds: [],
      reason: 'idle',
    };
  }
  if (!prev.reachable && next.reachable) {
    return {
      shouldRefreshRemote: true,
      deliveryFinished: false,
      finishedTopicIds: [],
      coldRecentTopicIds: collectColdRecentTopicIds(next),
      reason: 'reconnected',
    };
  }

  const nextSet = new Set(next.topicIds);
  const prevActiveIds = Array.isArray(prev.activeTopicIds) ? prev.activeTopicIds : prev.topicIds;
  const vanishedActiveTopicIds = prevActiveIds.filter(tid => !nextSet.has(tid));
  const newlyFinishedByWatermark: string[] = [];
  for (const [tid, key] of Object.entries(next.recentFinishedKeys || {})) {
    if (key && prev.recentFinishedKeys?.[tid] !== key) {
      newlyFinishedByWatermark.push(tid);
    }
  }
  const hasWatermark = Boolean(next.hasRecentFinishedWatermark);
  // When Companion exposes authoritative recentFinishedLoops (review/done only),
  // a vanished active loop without a finished watermark exited to env_blocked/failed/cancelled
  // and must NEVER flash 「任务已结束，正在同步交付」.
  const allFinishedTopicIds = hasWatermark
    ? newlyFinishedByWatermark
    : Array.from(new Set([...vanishedActiveTopicIds, ...newlyFinishedByWatermark]));
  const prevTotal = prev.activeCount + prev.waitingCount;
  const nextTotal = next.activeCount + next.waitingCount;
  const activeDropped = !hasWatermark && next.activeCount < prev.activeCount && nextTotal < prevTotal;
  const syncDrained = prev.pendingSyncCount > 0 && next.pendingSyncCount < prev.pendingSyncCount;

  if (allFinishedTopicIds.length > 0 || activeDropped) {
    return {
      shouldRefreshRemote: true,
      deliveryFinished: true,
      finishedTopicIds: allFinishedTopicIds,
      coldRecentTopicIds: [],
      reason: 'delivery_finished',
    };
  }

  if (syncDrained) {
    const allClear = next.activeCount === 0 && next.waitingCount === 0 && next.pendingSyncCount === 0;
    const deliveryFinished = hasWatermark
      ? newlyFinishedByWatermark.length > 0 && allClear
      : allClear;
    return {
      shouldRefreshRemote: true,
      deliveryFinished,
      finishedTopicIds: newlyFinishedByWatermark,
      coldRecentTopicIds: [],
      reason: 'sync_drained',
    };
  }

  let loopChanged = prev.topicIds.length !== next.topicIds.length
    || prev.waitingCount !== next.waitingCount
    || prev.activeCount !== next.activeCount;
  if (!loopChanged) {
    for (const tid of next.topicIds) {
      if (prev.loopStates[tid] !== next.loopStates[tid]) {
        loopChanged = true;
        break;
      }
    }
  }
  if (loopChanged) {
    return {
      shouldRefreshRemote: true,
      deliveryFinished: false,
      finishedTopicIds: [],
      coldRecentTopicIds: [],
      reason: 'loop_changed',
    };
  }

  return {
    shouldRefreshRemote: false,
    deliveryFinished: false,
    finishedTopicIds: [],
    coldRecentTopicIds: [],
    reason: 'idle',
  };
}

export function createRemoteRefreshCoalescer(run: () => Promise<void>) {
  let inFlight: Promise<void> | null = null;
  let queued = false;
  let followUpWaiters: Array<() => void> = [];

  const pump = async (): Promise<void> => {
    try {
      await run();
    } finally {
      if (queued) {
        queued = false;
        const waiters = followUpWaiters;
        followUpWaiters = [];
        const nextRun = pump();
        inFlight = nextRun;
        nextRun.finally(() => {
          for (const resolve of waiters) resolve();
        });
      } else {
        inFlight = null;
      }
    }
  };

  return {
    trigger(): Promise<void> {
      if (!inFlight) {
        const p = pump();
        inFlight = p;
        return p;
      }
      queued = true;
      return new Promise<void>(resolve => {
        followUpWaiters.push(resolve);
      });
    },
    isRunning(): boolean {
      return inFlight !== null;
    },
  };
}

const DELIVERY_CONFIRM_DELAYS_MS = [600, 1200, 1800, 2400, 3000, 3600, 4000, 4000];

export function nextDeliveryConfirmDelayMs(attempt: number): number | null {
  if (!Number.isInteger(attempt) || attempt < 0 || attempt >= DELIVERY_CONFIRM_DELAYS_MS.length) {
    return null;
  }
  return DELIVERY_CONFIRM_DELAYS_MS[attempt];
}

export function advanceHealthReachability(
  prevReachable: boolean,
  prevMissStreak: number,
  healthOk: boolean,
  offlineThreshold = 3,
): { reachable: boolean; missStreak: number } {
  if (healthOk) {
    return { reachable: true, missStreak: 0 };
  }
  const missStreak = Math.max(0, prevMissStreak) + 1;
  const threshold = Math.max(1, offlineThreshold);
  if (prevReachable && missStreak < threshold) {
    return { reachable: true, missStreak };
  }
  return { reachable: false, missStreak };
}

export function deriveRemoteRefreshIntervalMs(opts: {
  home: boolean;
  hidden: boolean;
  pendingReviewCount: number;
  remoteStale: boolean;
}): number | null {
  if (!opts.home || opts.hidden) return null;
  if (opts.pendingReviewCount > 0 || opts.remoteStale) {
    return 1800;
  }
  return 60000;
}

export function hasPartialSectionFailure(
  remote: RemoteSnapshot | null | undefined,
  section: string,
): boolean {
  if (!remote) return false;
  const target = section.trim().toLowerCase();
  if (!target) return false;
  if (Array.isArray(remote.failedSections) && remote.failedSections.some(s => String(s).trim().toLowerCase() === target)) {
    return true;
  }
  if (Array.isArray(remote.warnings)) {
    const prefix = target + ':';
    return remote.warnings.some(w => String(w || '').trim().toLowerCase().startsWith(prefix));
  }
  return false;
}

export function mergeRemoteSnapshotResult(
  prev: RemoteSnapshot | null,
  outcome: { ok: true; remote: RemoteSnapshot } | { ok: false },
): { remote: RemoteSnapshot | null; stale: boolean } {
  const prevValid = Boolean(prev && prev.reachable && prev.authOk && !prev.user?.isGuest);
  if (!outcome.ok) {
    return { remote: prev, stale: true };
  }
  const next = outcome.remote;
  if (next.reachable === false) {
    return {
      remote: prevValid ? prev : next,
      stale: true,
    };
  }
  const authFailed = hasPartialSectionFailure(next, 'auth');
  const workItemsFailed = hasPartialSectionFailure(next, 'workItems');
  const issuesFailed = hasPartialSectionFailure(next, 'issues');
  const projectsFailed = hasPartialSectionFailure(next, 'projects');
  const reposFailed = hasPartialSectionFailure(next, 'repositories');
  const reviewsFailed = hasPartialSectionFailure(next, 'reviews');
  const runsFailed = hasPartialSectionFailure(next, 'runs');
  const anyPartialFailure = authFailed || workItemsFailed || issuesFailed || projectsFailed || reposFailed || reviewsFailed || runsFailed;

  if (anyPartialFailure) {
    const merged: RemoteSnapshot = {
      ...next,
      authOk: authFailed && prevValid ? Boolean(prev?.authOk) : next.authOk,
      user: authFailed && prevValid ? prev?.user : next.user,
      projects: projectsFailed && prevValid ? (prev?.projects || next.projects) : next.projects,
      repositories: reposFailed && prevValid ? (prev?.repositories || next.repositories) : next.repositories,
      workItems: workItemsFailed && prevValid ? (prev?.workItems || next.workItems) : next.workItems,
      issues: issuesFailed && prevValid ? (prev?.issues || next.issues) : next.issues,
      reviews: reviewsFailed && prevValid ? (prev?.reviews || next.reviews) : next.reviews,
      runs: runsFailed && prevValid ? (prev?.runs || next.runs) : next.runs,
    };
    return {
      remote: merged,
      stale: true,
    };
  }
  return {
    remote: next,
    stale: false,
  };
}

const CONFIRMED_DELIVERY_STAGES = new Set([
  'awaiting_review',
  'awaiting_signoff',
  'signed_off',
  'merged',
  'deployed',
]);

const NON_DELIVERY_SYNC_STATES = new Set([
  'waiting_takeover',
  'queued_for_device',
  'env_blocked',
  'failed',
  'cancelled',
]);

export function remoteShowsFinishedTopics(
  remote: RemoteSnapshot | null,
  workItemIds: string[],
): boolean {
  if (!remote || workItemIds.length === 0) return false;
  const want = new Set(workItemIds);
  const workItems = Array.isArray(remote.workItems) ? remote.workItems : [];
  return workItems.some(
    wi => want.has(wi.id)
      && (wi.status === 'awaiting_review' || wi.status === 'awaiting_signoff' || wi.status === 'completed' || CONFIRMED_DELIVERY_STAGES.has(wi.deliveryStage)),
  );
}

export function findUnconfirmedRecentFinishedTopics(
  workItemIds: string[],
  remote: RemoteSnapshot | null,
  workItems?: WorkItem[] | null,
  recentFinishedRounds?: Record<string, number> | null,
): string[] {
  if (!workItemIds.length) return [];
  const itemById = new Map<string, WorkItem>();
  for (const wi of workItems || remote?.workItems || []) {
    if (wi?.id) itemById.set(wi.id, wi);
  }
  const unconfirmed: string[] = [];
  for (const rawId of workItemIds) {
    const id = String(rawId || '').trim();
    if (!id) continue;
    const wi = itemById.get(id);
    if (wi?.status === 'completed' || wi?.status === 'archived') continue;
    const stage = String(wi?.deliveryStage || '').trim().toLowerCase();
    if (stage && NON_DELIVERY_SYNC_STATES.has(stage)) continue;
    const finRound = Number(recentFinishedRounds?.[id] || 0);
    if (
      wi &&
      !wi.activeRunId &&
      !wi.currentCandidateId &&
      Number(wi.activeRound || 0) <= 0 &&
      finRound <= 0
    ) {
      continue;
    }
    if (finRound > 0 && Number(wi?.activeRound || 0) > finRound) continue;
    if (!remote && !wi) {
      unconfirmed.push(id);
      continue;
    }
    if (wi && (wi.status === 'awaiting_review' || wi.status === 'awaiting_signoff' || CONFIRMED_DELIVERY_STAGES.has(stage))) {
      continue;
    }
    if (wi && finRound <= 0 && wi.status === 'open') {
      continue;
    }
    unconfirmed.push(id);
  }
  return unconfirmed;
}

export function deriveDeskHomeSyncView(opts: {
  syncingDelivery: boolean;
  pendingCount: number;
  hasLocalTasks: boolean;
  offline: boolean;
  remoteStale: boolean;
  unstartedTaskCount?: number;
  hasConfirmedFinishedTopics?: boolean;
}): {
  showDeliverySyncing: boolean;
  showIdleQuickStart: boolean;
  subtitle: string;
} {
  const blockedByUnstarted =
    Number(opts.unstartedTaskCount || 0) > 0 && !opts.hasConfirmedFinishedTopics;
  const showDeliverySyncing = Boolean(
    opts.syncingDelivery &&
      !opts.offline &&
      opts.pendingCount === 0 &&
      !opts.hasLocalTasks &&
      !blockedByUnstarted,
  );
  const showIdleQuickStart = !opts.offline
    && !opts.hasLocalTasks
    && opts.pendingCount === 0
    && !showDeliverySyncing;
  return {
    showDeliverySyncing,
    showIdleQuickStart,
    subtitle: showDeliverySyncing ? '任务已结束，正在同步交付。' : '',
  };
}

export function resolveTaskModalPresentation(opts: {
  entry: 'manage' | 'quit';
  view: 'manage' | 'quit';
  hasServerUrl: boolean;
  reachable: boolean;
  hasLoops: boolean;
}): {
  title: string;
  showBackToQuit: boolean;
  showQuitWindowButton: boolean;
  showSwitchToManageButton: boolean;
  showOpenWebButton: boolean;
  closeButtonLabel: string;
  showInternalTopicId: boolean;
} {
  const isQuitFlow = opts.entry === 'quit';
  return {
    title: opts.view === 'quit'
      ? (!opts.reachable ? '暂时联系不上本地执行设备' : '仅退出窗口，后台继续运行')
      : '管理后台任务',
    showBackToQuit: isQuitFlow && opts.view === 'manage',
    showQuitWindowButton: isQuitFlow,
    showSwitchToManageButton: isQuitFlow && opts.view === 'quit' && opts.hasLoops,
    showOpenWebButton: opts.hasServerUrl,
    closeButtonLabel: isQuitFlow ? '返回' : '关闭',
    showInternalTopicId: false,
  };
}
