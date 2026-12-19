import type { BackendHealth, BridgeStatus, LoopReplyReceipt, PendingCollabLoop } from './types';

export function hasConfirmedReplyReceipt(
  loop: Pick<PendingCollabLoop, 'topicId' | 'status' | 'round' | 'questionId' | 'replyReceipt'>,
  receipts?: LoopReplyReceipt[] | null,
): boolean {
  if (loop.status !== 'waiting_human') return false;
  const qid = (loop.questionId || '').trim();
  const tid = (loop.topicId || '').trim();
  if (!qid || !tid) return false;
  const round = Math.max(1, loop.round || 1);
  const matches = (r?: LoopReplyReceipt | null) =>
    Boolean(
      r &&
        (r.topicId || '').trim() === tid &&
        (r.questionId || '').trim() === qid &&
        Math.max(1, r.round || 1) === round,
    );
  if (matches(loop.replyReceipt)) return true;
  if (Array.isArray(receipts)) {
    return receipts.some(r => matches(r));
  }
  return false;
}

export type DesktopOS = 'darwin' | 'linux' | 'windows';

export interface BackgroundSummary {
  os: DesktopOS;
  reachable: boolean;
  canSafeLeave: boolean;
  hasTasks: boolean;
  isSyncOnly: boolean;
  activeCount: number;
  waitingCount: number;
  totalCount: number;
  sortedLoops: PendingCollabLoop[];
  lastReachableLabel: string;
  headline: string;
  topbarLabel: string;
  topbarTitle: string;
  badgeText: string;
  leaveDescription: string;
  quitShortHint: string;
  paletteTitle: string;
}

export function detectDesktopOS(
  bridgeStatus?: Pick<BridgeStatus, 'platform'> | null,
  env?: { platform?: string; userAgent?: string },
): DesktopOS {
  const goPlat = (bridgeStatus?.platform || '').toLowerCase();
  if (goPlat === 'darwin') return 'darwin';
  if (goPlat === 'windows') return 'windows';
  if (goPlat === 'linux') return 'linux';

  const navPlat = (env?.platform ?? (typeof navigator !== 'undefined' ? navigator.platform : '') ?? '').toLowerCase();
  const navUA = (env?.userAgent ?? (typeof navigator !== 'undefined' ? navigator.userAgent : '') ?? '').toLowerCase();
  const combined = `${navPlat} ${navUA}`;
  if (combined.includes('win')) return 'windows';
  if (combined.includes('mac') || combined.includes('darwin')) return 'darwin';
  if (combined.includes('linux') || combined.includes('x11')) return 'linux';
  return 'darwin';
}

export function backgroundQuitShortHint(os: DesktopOS): string {
  if (os === 'darwin') return '保持电脑唤醒，关窗或按 ⌘Q 后任务继续';
  if (os === 'windows') return '保持电脑唤醒，关闭窗口或退出后任务继续';
  return '保持电脑唤醒，关闭窗口后任务继续';
}

export function backgroundQuitDescription(os: DesktopOS): string {
  if (os === 'darwin') {
    return '现在可以直接关闭窗口或按 ⌘Q 退出桌面界面——Webuddy Companion 后台会保持独立运行，继续处理网页端派发与同事答复，无需停留在此窗口。';
  }
  if (os === 'windows') {
    return '现在可以直接关闭窗口或退出桌面程序——Webuddy Companion 后台服务会保持独立运行，继续处理网页端派发与同事答复，无需停留在此窗口。';
  }
  return '现在可以直接关闭窗口或退出桌面界面——Webuddy Companion 后台服务会保持独立运行，继续处理网页端派发与同事答复，无需停留在此窗口。';
}

export function sortPendingLoops(loops: PendingCollabLoop[]): PendingCollabLoop[] {
  return [...loops].sort((a, b) => {
    const aw = a.status === 'waiting_human' ? 0 : 1;
    const bw = b.status === 'waiting_human' ? 0 : 1;
    if (aw !== bw) return aw - bw;
    return String(b.updatedAt || '').localeCompare(String(a.updatedAt || ''));
  });
}

export function formatSyncTimestamp(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const ss = String(d.getSeconds()).padStart(2, '0');
  return `${hh}:${mm}:${ss}`;
}

export function deriveBackgroundSummary(opts: {
  pendingLoops: PendingCollabLoop[];
  bridgeStatus?: BridgeStatus | null;
  backendHealth: BackendHealth;
  replyReceipts?: LoopReplyReceipt[];
  healthSnapshot?: {
    activeLoops?: number;
    waitingLoops?: number;
    needsSyncPoll?: boolean;
    pendingSyncCount?: number;
  } | null;
  osOverride?: DesktopOS;
}): BackgroundSummary {
  const os = opts.osOverride ?? detectDesktopOS(opts.bridgeStatus);
  const sortedLoops = sortPendingLoops(opts.pendingLoops);
  const bridgeDown = Boolean(opts.bridgeStatus && opts.bridgeStatus.healthReachable === false);
  const reachable = Boolean(opts.backendHealth.reachable && !bridgeDown);

  const loopWaiting = sortedLoops.filter(lp => lp.status === 'waiting_human').length;
  const loopActive = sortedLoops.filter(lp => lp.status !== 'waiting_human').length;

  const waitingCount = reachable
    ? Math.max(loopWaiting, opts.healthSnapshot?.waitingLoops ?? opts.bridgeStatus?.waitingLoops ?? 0)
    : loopWaiting;
  const activeCount = reachable
    ? Math.max(loopActive, opts.healthSnapshot?.activeLoops ?? opts.bridgeStatus?.activeLoops ?? 0)
    : loopActive;
  const totalCount = Math.max(sortedLoops.length, activeCount + waitingCount);

  const needsSyncPoll = reachable
    ? Boolean(opts.healthSnapshot?.needsSyncPoll || opts.bridgeStatus?.needsSyncPoll)
    : false;
  const pendingSyncCount = reachable
    ? Math.max(opts.healthSnapshot?.pendingSyncCount ?? 0, opts.bridgeStatus?.pendingSyncCount ?? 0)
    : 0;
  const isSyncOnly = reachable && activeCount === 0 && waitingCount === 0 && (needsSyncPoll || pendingSyncCount > 0);
  const hasTasks = totalCount > 0 || isSyncOnly;
  const canSafeLeave = reachable && hasTasks;
  const lastReachableLabel = formatSyncTimestamp(opts.backendHealth.lastReachableAt);
  const quitShortHint = backgroundQuitShortHint(os);

  if (!reachable) {
    const waitingLoopsList = sortedLoops.filter(lp => lp.status === 'waiting_human');
    const answeredWaitingCount = waitingLoopsList.filter(lp => hasConfirmedReplyReceipt(lp, opts.replyReceipts)).length;
    const unansweredWaitingCount = waitingLoopsList.length - answeredWaitingCount;

    let headline = '暂时联系不上本地执行设备，恢复后将自动重连';
    let topbarLabel = '执行设备离线';
    let badgeText = '执行电脑离线';
    if (unansweredWaitingCount > 0) {
      headline = `上次同步时有 ${unansweredWaitingCount} 个问题待确认。去网页查看最新进度。`;
      topbarLabel = '执行设备离线 · 上次有待确认问题';
    } else if (answeredWaitingCount > 0 && activeCount === 0) {
      headline = '答复已保存，等执行电脑恢复后继续。';
      topbarLabel = '执行设备离线 · 答复已保存';
      badgeText = '等待电脑恢复';
    } else if (activeCount > 0) {
      headline = '暂时联系不上执行电脑。上次同步时仍在运行。';
      topbarLabel = '执行设备离线 · 上次仍在运行';
    }

    return {
      os,
      reachable: false,
      canSafeLeave: false,
      hasTasks,
      isSyncOnly: false,
      activeCount,
      waitingCount,
      totalCount,
      sortedLoops,
      lastReachableLabel,
      headline,
      topbarLabel,
      topbarTitle: `${headline}${lastReachableLabel ? `（上次同步 ${lastReachableLabel}）` : ''}`,
      badgeText,
      leaveDescription: `${headline}当前展示的是上次同步的进度${lastReachableLabel ? `（${lastReachableLabel}）` : ''}，请先启动或恢复 Companion 后台后再关闭窗口。`,
      quitShortHint: '暂时无法确认后台状态',
      paletteTitle: `${headline}${lastReachableLabel ? ` · 上次同步 ${lastReachableLabel}` : ''}`,
    };
  }

  let headline = '本机后台正在同步协作进度';
  let topbarLabel = `后台同步中 · ${quitShortHint}`;
  let paletteTitle = '后台同步中（暂无执行中任务）';

  if (waitingCount > 0 && activeCount > 0) {
    headline = `${waitingCount} 项待答，${activeCount} 项执行中`;
    topbarLabel = `${waitingCount} 项待答，${activeCount} 项执行中 · ${quitShortHint}`;
    paletteTitle = `${waitingCount} 项待答，${activeCount} 项执行中`;
  } else if (waitingCount > 0) {
    headline = `等待网页答复 (${waitingCount})`;
    topbarLabel = `等待网页答复 (${waitingCount}) · ${quitShortHint}`;
    paletteTitle = `等待网页答复 · ${waitingCount} 项任务`;
  } else if (activeCount > 0) {
    headline = `后台执行中 (${totalCount})`;
    topbarLabel = `后台执行中 (${totalCount}) · ${quitShortHint}`;
    paletteTitle = `后台执行中 · ${totalCount} 项任务`;
  } else if (isSyncOnly) {
    headline = '后台同步中（暂无执行中任务）';
    topbarLabel = `后台同步中 · ${quitShortHint}`;
    paletteTitle = '后台同步中（暂无执行中任务）';
  }

  return {
    os,
    reachable: true,
    canSafeLeave,
    hasTasks,
    isSyncOnly,
    activeCount,
    waitingCount,
    totalCount,
    sortedLoops,
    lastReachableLabel,
    headline,
    topbarLabel,
    topbarTitle: '后台协作任务独立运行中，可关窗离开',
    badgeText: '可放心关窗离开',
    leaveDescription: isSyncOnly
      ? '后台正在同步协作进度，当前暂无执行中任务；关闭窗口后 Companion 后台仍会保持同步。'
      : backgroundQuitDescription(os),
    quitShortHint,
    paletteTitle,
  };
}

export function buildDeliveryURL(serverUrl: string | undefined, item: { collabTopicId?: string; ticketId?: string; status?: string }): string {
  const base = (serverUrl || '').trim().replace(/\/+$/, '');
  if (!base) return '';
  if (item.collabTopicId) {
    const focus = item.status === 'in_review' ? '?focus=result' : '';
    return `${base}/#collab:${encodeURIComponent(item.collabTopicId)}${focus}`;
  }
  return `${base}/#/issues`;
}

export function buildLoopQuestionURL(serverUrl: string | undefined, loop: { topicId?: string; questionId?: string; status?: string }): string {
  const base = (serverUrl || '').trim().replace(/\/+$/, '');
  if (!base || !loop.topicId) return base || '';
  if (loop.status === 'waiting_human' || loop.questionId) {
    const q = loop.questionId ? `&question=${encodeURIComponent(loop.questionId)}` : '';
    return `${base}/#collab:${encodeURIComponent(loop.topicId)}?focus=questions${q}`;
  }
  return `${base}/#collab:${encodeURIComponent(loop.topicId)}`;
}

export function waitingLoopOwnerHint(loop: { assignee?: string; forMe?: boolean }): string {
  if (loop.forMe === false && loop.assignee) {
    return `等 ${loop.assignee} 确认，你也可协助`;
  }
  return '等你确认，其他成员也可协助';
}
