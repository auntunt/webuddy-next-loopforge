import type { PendingCollabLoop, WorkItem } from './types';

export type DeskTopicTone = 'alert' | 'action' | 'review' | 'waiting' | 'running' | 'neutral';

export interface AggregatedDeskWorkItem {
  id: string;
  key: string;
  projectId: string;
  title: string;
  status: string;
  deliveryStage: string;
  assigneeName: string;
  reviewerName: string;
  signerName: string;
  updatedAt: string;
  badge: string;
  state?: string;
  tone: DeskTopicTone;
  headline?: string;
  primaryAction?: string;
  nextActor?: string;
  forMe?: boolean;
  isEnvBlocked?: boolean;
  pinnedAlert?: boolean;
  needsMyTakeover?: boolean;
  sortPriority: number;
}

export type AggregatedDeskTopic = AggregatedDeskWorkItem;

export interface DeskUserIdentityLike {
  id?: number;
  loginName?: string;
  chineseName?: string;
  feishuOpenId?: string;
  feishuUnionId?: string;
  feishuUserId?: string;
  isGuest?: boolean;
}

export function resolveDeskDisplayName(input: {
  user?: DeskUserIdentityLike | null;
  onboardingUserName?: string;
}): string {
  const u = input.user;
  const fromUser = (u?.chineseName || u?.loginName || '').trim();
  if (fromUser) return fromUser;
  const fromOnboarding = (input.onboardingUserName || '').trim();
  if (fromOnboarding) return fromOnboarding;
  return 'Webuddy 用户';
}

export function isCollabOnlyDeskMode(input: {
  worktreeCount?: number;
  hasTeam?: boolean;
  runnerRunning?: boolean;
}): boolean {
  return Boolean(
    input.hasTeam &&
      !input.runnerRunning &&
      Number(input.worktreeCount || 0) === 0,
  );
}

export interface DeskLocalToolsVisibility {
  collabOnly: boolean;
  collapseLocalToolsByDefault: boolean;
  showLocalTerminalInPrimaryNav: boolean;
  showLocalAssistantsExpandedByDefault: boolean;
}

export function deriveDeskLocalToolsVisibility(input: {
  worktreeCount?: number;
  hasTeam?: boolean;
  runnerRunning?: boolean;
}): DeskLocalToolsVisibility {
  const collabOnly = isCollabOnlyDeskMode(input);
  return {
    collabOnly,
    collapseLocalToolsByDefault: collabOnly,
    showLocalTerminalInPrimaryNav: !collabOnly,
    showLocalAssistantsExpandedByDefault: !collabOnly,
  };
}

function matchesViewer(
  targetUserId?: number,
  targetName?: string,
  viewerUserId?: number,
  viewerName?: string,
  viewerLogin?: string,
): boolean {
  if (viewerUserId && targetUserId && viewerUserId === targetUserId) return true;
  const cleanTarget = (targetName || '').trim().toLowerCase();
  if (!cleanTarget) return false;
  const cleanName = (viewerName || '').trim().toLowerCase();
  const cleanLogin = (viewerLogin || '').trim().toLowerCase();
  return Boolean((cleanName && cleanTarget === cleanName) || (cleanLogin && cleanTarget === cleanLogin));
}

export function aggregateDeskWorkItems(input: {
  workItems?: WorkItem[] | null;
  loops?: PendingCollabLoop[] | null;
  currentUserId?: number;
  currentUserName?: string;
  currentUserLogin?: string;
}): AggregatedDeskWorkItem[] {
  const activeLoopIds = new Set(
    (input.loops || [])
      .filter((lp) => lp.status === 'queued' || lp.status === 'running' || lp.status === 'verifying' || lp.status === 'waiting_human' || lp.status === 'env_blocked')
      .map((lp) => lp.topicId),
  );
  const hasViewer = Boolean(
    input.currentUserId || input.currentUserName?.trim() || input.currentUserLogin?.trim(),
  );

  const out: AggregatedDeskWorkItem[] = [];
  for (const wi of input.workItems || []) {
    if (!wi || !wi.id) continue;
    if (wi.status === 'completed' || wi.status === 'archived') continue;
    if (activeLoopIds.has(wi.id)) continue;

    const assigneeName = (wi.assigneeName || '').trim();
    const reviewerName = (wi.reviewerName || '').trim();
    const signerName = (wi.signerName || '').trim();

    const assignedToMe = matchesViewer(
      wi.assigneeUserId,
      assigneeName,
      input.currentUserId,
      input.currentUserName,
      input.currentUserLogin,
    );
    const reviewerIsMe = matchesViewer(
      wi.reviewerUserId,
      reviewerName,
      input.currentUserId,
      input.currentUserName,
      input.currentUserLogin,
    );
    const signerIsMe = matchesViewer(
      wi.signerUserId,
      signerName,
      input.currentUserId,
      input.currentUserName,
      input.currentUserLogin,
    );
    const createdByMe = matchesViewer(
      wi.createdByUserId,
      wi.createdBy,
      input.currentUserId,
      input.currentUserName,
      input.currentUserLogin,
    );
    const unassigned = !wi.assigneeUserId && !assigneeName;

    const stage = (wi.deliveryStage || '').trim().toLowerCase();
    const status = (wi.status || '').trim().toLowerCase();

    let badge = '协作中';
    let tone: DeskTopicTone = 'neutral';
    let forMe = false;
    let isEnvBlocked = false;
    let pinnedAlert = false;
    let needsMyTakeover = false;
    let primaryAction = '';
    let nextActor = '';
    let sortPriority = 15;

    if (stage === 'env_blocked') {
      isEnvBlocked = true;
      forMe = assignedToMe || (!assigneeName && createdByMe);
      pinnedAlert = true;
      badge = forMe ? '本机环境阻塞' : (assigneeName ? `${assigneeName} 环境阻塞` : '执行环境阻塞');
      tone = 'alert';
      primaryAction = '检查环境';
      sortPriority = forMe ? 100 : 85;
    } else if (status === 'awaiting_review' || stage === 'awaiting_review') {
      nextActor = reviewerName;
      forMe = Boolean(reviewerIsMe || (!reviewerName && hasViewer && !createdByMe && !assignedToMe));
      badge = forMe ? '待你复核' : (reviewerName ? `待 ${reviewerName} 复核` : '待复核');
      tone = forMe ? 'review' : 'waiting';
      primaryAction = forMe ? '进入复核' : '查看进展';
      sortPriority = forMe ? 90 : 50;
    } else if (status === 'awaiting_signoff' || stage === 'awaiting_signoff') {
      nextActor = signerName;
      forMe = Boolean(signerIsMe || (!signerName && hasViewer && createdByMe && !assignedToMe));
      badge = forMe ? '待你签收' : (signerName ? `待 ${signerName} 签收` : '待签收');
      tone = forMe ? 'review' : 'waiting';
      primaryAction = forMe ? '核对并签收' : '查看进展';
      sortPriority = forMe ? 88 : 50;
    } else if (status === 'returned' || stage === 'returned') {
      forMe = assignedToMe;
      nextActor = assigneeName;
      badge = forMe ? '已退回待你重做' : (assigneeName ? `已退回 · ${assigneeName}` : '已退回');
      tone = forMe ? 'action' : 'waiting';
      primaryAction = forMe ? '处理退回' : '查看详情';
      sortPriority = forMe ? 82 : 35;
    } else if (status === 'active' || stage === 'running' || stage === 'verifying') {
      badge = assigneeName ? `执行中 · ${assigneeName}` : '执行中';
      tone = 'running';
      sortPriority = 25;
    } else if (!wi.activeRunId && !wi.currentCandidateId) {
      needsMyTakeover = Boolean(hasViewer && (assignedToMe || (unassigned && !createdByMe)));
      if (needsMyTakeover) {
        forMe = true;
        badge = '你来接手';
        tone = 'action';
        primaryAction = '接手并开始';
        sortPriority = 70;
      } else if (assigneeName) {
        badge = `待 ${assigneeName} 接手`;
        tone = 'waiting';
        sortPriority = 20;
      } else if (hasViewer && unassigned && createdByMe) {
        badge = '待同事接手';
        tone = 'waiting';
        sortPriority = 20;
      } else {
        badge = '待开始';
        tone = 'neutral';
        sortPriority = 15;
      }
    } else if (reviewerName) {
      badge = `复核 · ${reviewerName}`;
    } else if (assigneeName) {
      badge = `执行 · ${assigneeName}`;
    }

    out.push({
      id: wi.id,
      key: wi.key || wi.id,
      projectId: wi.projectId || '',
      title: wi.title || '工作项',
      status: wi.status,
      deliveryStage: wi.deliveryStage,
      assigneeName,
      reviewerName,
      signerName,
      updatedAt: wi.updatedAt || wi.createdAt || '',
      badge,
      state: stage || status,
      tone,
      ...(primaryAction ? { primaryAction } : {}),
      ...(nextActor ? { nextActor } : {}),
      ...(forMe ? { forMe: true } : {}),
      ...(isEnvBlocked ? { isEnvBlocked: true } : {}),
      ...(pinnedAlert ? { pinnedAlert: true } : {}),
      ...(needsMyTakeover ? { needsMyTakeover: true } : {}),
      sortPriority,
    });
  }

  return out.sort((a, b) => {
    const prio = b.sortPriority - a.sortPriority;
    if (prio !== 0) return prio;
    return b.updatedAt.localeCompare(a.updatedAt);
  });
}

export interface DeskWorkItemReview {
  workItem: WorkItem;
  forMe: boolean;
  waitLabel: string;
}

export function partitionDeskWorkItemReviews(input: {
  workItems?: WorkItem[] | null;
  activeLoopIds: Set<string>;
  currentUserId?: number;
  currentUserName?: string;
  currentUserLogin?: string;
}): { myReviews: DeskWorkItemReview[]; peerReviews: DeskWorkItemReview[] } {
  const hasViewer = Boolean(
    input.currentUserId || input.currentUserName?.trim() || input.currentUserLogin?.trim(),
  );
  const myReviews: DeskWorkItemReview[] = [];
  const peerReviews: DeskWorkItemReview[] = [];

  for (const wi of input.workItems || []) {
    if (!wi || !wi.id) continue;
    if (input.activeLoopIds.has(wi.id)) continue;
    const status = (wi.status || '').toLowerCase();
    const stage = (wi.deliveryStage || '').toLowerCase();
    if (stage === 'env_blocked') continue;
    const isReview = status === 'awaiting_review' || stage === 'awaiting_review';
    const isSignoff = status === 'awaiting_signoff' || stage === 'awaiting_signoff';
    if (!isReview && !isSignoff) continue;

    let forMe = true;
    let waitLabel = isSignoff ? '待签收' : '待复核';

    if (isReview && hasViewer && (wi.reviewerUserId || wi.reviewerName?.trim())) {
      const isRev = matchesViewer(
        wi.reviewerUserId,
        wi.reviewerName,
        input.currentUserId,
        input.currentUserName,
        input.currentUserLogin,
      );
      forMe = isRev;
      waitLabel = isRev ? '待你复核' : `等${(wi.reviewerName || '同事').trim()}复核`;
    } else if (isSignoff && hasViewer && (wi.signerUserId || wi.signerName?.trim())) {
      const isSig = matchesViewer(
        wi.signerUserId,
        wi.signerName,
        input.currentUserId,
        input.currentUserName,
        input.currentUserLogin,
      );
      forMe = isSig;
      waitLabel = isSig ? '待你签收' : `等${(wi.signerName || '同事').trim()}签收`;
    }

    if (forMe) {
      myReviews.push({ workItem: wi, forMe: true, waitLabel });
    } else {
      peerReviews.push({ workItem: wi, forMe: false, waitLabel });
    }
  }
  return { myReviews, peerReviews };
}
