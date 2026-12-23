import type { CollabTopic } from '../studio/client';
import type { PendingCollabLoop, RemoteSnapshot } from './types';

export type DeskTopicTone = 'alert' | 'action' | 'review' | 'waiting' | 'running' | 'neutral';

export interface AggregatedDeskTopic {
  id: string;
  projectId: string;
  title: string;
  status: string;
  assigneeName?: string;
  reviewerName?: string;
  signerName?: string;
  entryCount: number;
  updatedAt: string;
  badge: string;
  state?: string;
  tone?: DeskTopicTone;
  headline?: string;
  primaryAction?: string;
  nextActor?: string;
  versionLabel?: string;
  forMe?: boolean;
  isEnvBlocked?: boolean;
  pinnedAlert?: boolean;
  needsMyTakeover?: boolean;
  sortPriority?: number;
}

export interface DeskUserIdentityLike {
  id?: number;
  loginName?: string;
  chineseName?: string;
  isGuest?: boolean;
}

/**
 * Resolves the user display name for DeskHome & Sidebar, strictly preferring
 * non-empty `chineseName` across onboarding and remote payloads before falling
 * back to `loginName`.
 */
export function resolveDeskDisplayName(input: {
  onboardingUser?: DeskUserIdentityLike | null;
  remoteUser?: DeskUserIdentityLike | null;
}): string {
  const ou = input.onboardingUser && !input.onboardingUser.isGuest ? input.onboardingUser : undefined;
  const ru = input.remoteUser && !input.remoteUser.isGuest ? input.remoteUser : undefined;
  const cn = (ou?.chineseName || '').trim() || (ru?.chineseName || '').trim();
  if (cn) return cn;
  return (ou?.loginName || '').trim() || (ru?.loginName || '').trim();
}

/**
 * Returns true when the desktop app is operating in collab-only mode (team user
 * with zero bound local worktrees and no active local runner), e.g. business
 * initiators or QA reviewers who should not be cluttered by local dev tools.
 */
export function isCollabOnlyDeskMode(input: {
  worktreeCount?: number;
  hasTeam?: boolean;
  runnerRunning?: boolean;
}): boolean {
  const worktrees = Number(input.worktreeCount || 0);
  if (worktrees > 0) return false;
  if (input.runnerRunning) return false;
  return input.hasTeam !== false;
}

export interface DeskLocalToolsVisibility {
  collabOnly: boolean;
  collapseLocalToolsByDefault: boolean;
  showLocalTerminalInPrimaryNav: boolean;
  showLocalAssistantsExpandedByDefault: boolean;
}

/**
 * Derives default visibility of local dev affordances (`本地终端` and `本机助手`)
 * on DeskHome so collab-only members start with a clean, denoised workspace while
 * retaining an expandable toggle if they ever need local tools.
 */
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

function isCanvasWidgetTopic(topic: CollabTopic): boolean {
  if (!topic.metricsJson) return false;
  try {
    const parsed = JSON.parse(topic.metricsJson) as { widget?: string };
    return typeof parsed?.widget === 'string' && parsed.widget.trim() !== '';
  } catch {
    return false;
  }
}

function matchesViewer(
  uid: number | undefined,
  name: string | undefined,
  viewerId?: number,
  viewerName?: string,
  viewerLogin?: string,
): boolean {
  if (viewerId && uid && uid === viewerId) return true;
  const target = (name || '').trim().toLowerCase();
  if (!target) return false;
  const vn = (viewerName || '').trim().toLowerCase();
  const vl = (viewerLogin || '').trim().toLowerCase();
  return Boolean((vn && target === vn) || (vl && target === vl));
}

function topicHasAuthoritativeEnvBlock(topic: CollabTopic | undefined): boolean {
  if (!topic) return false;
  const wsState = (topic.workSummary?.state || '').trim().toLowerCase();
  if (wsState === 'env_blocked') return true;
  const blk = topic.workSummary?.envBlock ?? topic.envBlock;
  return Boolean(blk && (!blk.status || blk.status === 'open'));
}

/**
 * Aggregate standalone collab topics for DeskHome alongside platform issues & pending loops.
 * Uses authoritative server `workSummary` / `envBlock` / candidate metadata whenever available
 * instead of guessing from `executorDeviceId === ''`.
 *
 * Key invariants:
 * - `env_blocked`: pins & highlights at the very top for the executor/device owner (`forMe: true`)
 *   with `执行环境受阻 · 需你处理`; shows accurate non-technical status (`等 <executor> 处理` /
 *   `执行环境受阻`) for non-executors, NEVER `复核 · <reviewer>`.
 * - `waiting_review` / `waiting_signoff` (or existing candidate): displays `待 <reviewer> 复核` /
 *   `待你复核` / `待 <signer> 签收` / `待你签收`, NEVER `待 <assignee> 接手` even when
 *   `executorDeviceId` is empty.
 */
export function aggregateDeskCollabTopics(input: {
  topics: CollabTopic[];
  issues: RemoteSnapshot['issues'];
  loops: PendingCollabLoop[];
  currentUserId?: number;
  currentUserName?: string;
  currentUserLogin?: string;
}): AggregatedDeskTopic[] {
  const loopTopicIds = new Set(input.loops.map((l) => l.topicId).filter(Boolean));
  const reviewIssueTopicIds = new Set(
    input.issues
      .filter(
        (i) =>
          i.status === 'in_review' &&
          i.collabTopicId &&
          (i.collabSummary?.state || '').trim().toLowerCase() !== 'env_blocked',
      )
      .map((i) => i.collabTopicId as string),
  );
  const reviewIssueIds = new Set(
    input.issues
      .filter(
        (i) =>
          i.status === 'in_review' &&
          (i.collabSummary?.state || '').trim().toLowerCase() !== 'env_blocked',
      )
      .map((i) => i.id),
  );
  const hasViewer = Boolean(
    input.currentUserId || input.currentUserName?.trim() || input.currentUserLogin?.trim(),
  );

  const out: AggregatedDeskTopic[] = [];
  for (const t of input.topics || []) {
    if (!t || !t.id) continue;
    if (t.status === 'resolved') continue;
    if (isCanvasWidgetTopic(t)) continue;

    const ws = t.workSummary ?? undefined;
    const envBlock = ws?.envBlock ?? t.envBlock ?? undefined;
    const wsState = (ws?.state || '').trim().toLowerCase();
    const isEnvBlocked = topicHasAuthoritativeEnvBlock(t);

    if (wsState === 'completed') continue;
    if (loopTopicIds.has(t.id) && !isEnvBlocked) continue;
    if (!isEnvBlocked && reviewIssueTopicIds.has(t.id)) continue;
    if (!isEnvBlocked && t.linkedIssueId && reviewIssueIds.has(t.linkedIssueId)) continue;

    const assigneeName = (ws?.assigneeName || t.assigneeName || '').trim() || undefined;
    const reviewerName = (ws?.reviewerName || t.reviewerName || '').trim() || undefined;
    const signerName = (ws?.signerName || t.signerName || '').trim() || undefined;
    const assigneeUserId = ws?.assigneeUserId || t.assigneeUserId;
    const reviewerUserId = ws?.reviewerUserId || t.reviewerUserId;
    const signerUserId = ws?.signerUserId || t.signerUserId;
    const nextActor = (ws?.nextActor || '').trim() || undefined;
    const nextActorUserId = ws?.nextActorUserId;
    const versionLabel = (ws?.versionLabel || '').trim() || undefined;
    const deliveryStage = (ws?.deliveryStage || t.deliveryStage || '').trim().toLowerCase();
    const hasCandidate = Boolean(
      t.hasCandidate ||
        ws?.hasCandidate ||
        ws?.candidateId ||
        versionLabel ||
        (deliveryStage && deliveryStage !== 'not_started'),
    );

    const assignedToMe =
      hasViewer &&
      matchesViewer(
        assigneeUserId,
        assigneeName,
        input.currentUserId,
        input.currentUserName,
        input.currentUserLogin,
      );
    const reviewerIsMe =
      hasViewer &&
      matchesViewer(
        reviewerUserId,
        reviewerName,
        input.currentUserId,
        input.currentUserName,
        input.currentUserLogin,
      );
    const signerIsMe =
      hasViewer &&
      matchesViewer(
        signerUserId,
        signerName,
        input.currentUserId,
        input.currentUserName,
        input.currentUserLogin,
      );
    const createdByMe =
      hasViewer &&
      matchesViewer(
        undefined,
        t.createdBy,
        input.currentUserId,
        input.currentUserName,
        input.currentUserLogin,
      );
    const unassigned = !assigneeUserId && !assigneeName;

    let badge = '协作中';
    let tone: DeskTopicTone = 'neutral';
    let headline: string | undefined = (ws?.headline || '').trim() || undefined;
    let primaryAction: string | undefined = (ws?.primaryAction || '').trim() || undefined;
    let forMe = typeof ws?.forMe === 'boolean' ? ws.forMe : false;
    let pinnedAlert = false;
    let needsMyTakeover = false;
    let sortPriority = 15;
    let effectiveState = wsState || (isEnvBlocked ? 'env_blocked' : undefined);

    if (isEnvBlocked) {
      effectiveState = 'env_blocked';
      const envOwnerName = (envBlock?.ownerName || nextActor || assigneeName || '').trim();
      const envOwnerUid = envBlock?.ownerUserId || nextActorUserId || assigneeUserId;
      forMe =
        typeof ws?.forMe === 'boolean'
          ? ws.forMe
          : typeof envBlock?.canRecheck === 'boolean'
            ? envBlock.canRecheck
            : hasViewer
              ? matchesViewer(
                  envOwnerUid,
                  envOwnerName,
                  input.currentUserId,
                  input.currentUserName,
                  input.currentUserLogin,
                )
              : false;
      if (forMe) {
        badge = '执行环境受阻 · 需你处理';
        tone = 'alert';
        pinnedAlert = true;
        primaryAction = primaryAction || '重新检查并继续';
        headline = headline || (envBlock?.summary || '').trim() || '执行环境受阻，请修复后重新检查并继续';
        sortPriority = 100;
      } else {
        badge = envOwnerName ? `等 ${envOwnerName} 处理` : '执行环境受阻';
        tone = 'waiting';
        pinnedAlert = false;
        primaryAction = '查看详情';
        // Never leak raw technical error details to non-executors when headline isn't provided.
        headline =
          headline ||
          (envOwnerName
            ? `${envOwnerName}的电脑暂时无法启动任务，等${envOwnerName}处理`
            : '执行环境受阻，等待执行人处理');
        sortPriority = 40;
      }
    } else if (wsState === 'waiting_review') {
      const actor = (nextActor || reviewerName || '').trim();
      forMe =
        typeof ws?.forMe === 'boolean'
          ? ws.forMe
          : hasViewer
            ? matchesViewer(
                nextActorUserId || reviewerUserId,
                actor,
                input.currentUserId,
                input.currentUserName,
                input.currentUserLogin,
              )
            : false;
      if (forMe) {
        badge = '待你复核';
        tone = 'review';
        primaryAction = primaryAction || '复核通过';
        headline = headline || (versionLabel ? `${versionLabel} 待你复核` : '已有交付候选，待你复核');
        sortPriority = 85;
      } else {
        badge = actor ? `待 ${actor} 复核` : (ws?.stateLabel || '待复核');
        tone = 'waiting';
        primaryAction = primaryAction || '查看结果';
        headline = headline || (actor ? `等 ${actor} 复核${versionLabel ? ` ${versionLabel}` : ''}` : '等待复核');
        sortPriority = 50;
      }
    } else if (wsState === 'waiting_signoff') {
      const actor = (nextActor || signerName || '').trim();
      forMe =
        typeof ws?.forMe === 'boolean'
          ? ws.forMe
          : hasViewer
            ? matchesViewer(
                nextActorUserId || signerUserId,
                actor,
                input.currentUserId,
                input.currentUserName,
                input.currentUserLogin,
              )
            : false;
      if (forMe) {
        badge = '待你签收';
        tone = 'review';
        primaryAction = primaryAction || (versionLabel ? `签收 ${versionLabel}` : '去签收');
        headline = headline || (versionLabel ? `${versionLabel} 待你签收` : '已有交付候选，待你签收');
        sortPriority = 85;
      } else {
        badge = actor ? `待 ${actor} 签收` : (ws?.stateLabel || '待签收');
        tone = 'waiting';
        primaryAction = primaryAction || '查看结果';
        headline = headline || (actor ? `等 ${actor} 签收${versionLabel ? ` ${versionLabel}` : ''}` : '等待签收');
        sortPriority = 50;
      }
    } else if (wsState === 'stop_unconfirmed') {
      badge = forMe ? '待你确认停止' : ((ws?.stateLabel || '').trim() || '待确认停止');
      tone = forMe ? 'alert' : 'waiting';
      primaryAction = primaryAction || '查看并确认接管';
      sortPriority = forMe ? 92 : 45;
    } else if (wsState === 'needs_reply') {
      const actor = (nextActor || '').trim();
      badge = forMe ? '待你答复' : (actor ? `等 ${actor} 答复` : ((ws?.stateLabel || '').trim() || '待答复'));
      tone = forMe ? 'action' : 'waiting';
      primaryAction = primaryAction || (forMe ? '答复并继续' : '查看详情');
      sortPriority = forMe ? 90 : 45;
    } else if (wsState === 'executor_offline') {
      badge = forMe ? '原设备离线 · 可换机' : ((ws?.stateLabel || '').trim() || '执行设备离线');
      tone = forMe ? 'alert' : 'waiting';
      primaryAction = primaryAction || (forMe ? '切换设备' : '查看详情');
      sortPriority = forMe ? 80 : 40;
    } else if (wsState === 'failed') {
      badge = (ws?.stateLabel || '').trim() || (forMe ? '处理失败 · 需检查' : '处理失败');
      tone = forMe ? 'alert' : 'waiting';
      primaryAction = primaryAction || '查看详情';
      sortPriority = forMe ? 75 : 35;
    } else if (wsState === 'needs_reverify') {
      badge = forMe ? '待你复验' : ((ws?.stateLabel || '').trim() || '待复验');
      tone = forMe ? 'action' : 'waiting';
      primaryAction = primaryAction || '查看结果';
      sortPriority = forMe ? 75 : 35;
    } else if (wsState === 'waiting_takeover') {
      const actor = (nextActor || assigneeName || '').trim();
      forMe =
        typeof ws?.forMe === 'boolean'
          ? ws.forMe
          : Boolean(hasViewer && (assignedToMe || (unassigned && !createdByMe)));
      if (forMe) {
        badge = '你来接手';
        needsMyTakeover = true;
        tone = 'action';
        primaryAction = primaryAction || '接手并开始';
        sortPriority = 70;
      } else {
        badge = actor ? `待 ${actor} 接手` : '待同事接手';
        tone = 'waiting';
        sortPriority = 30;
      }
    } else if (wsState === 'queued_for_device') {
      badge = (ws?.stateLabel || '').trim() || '已派发';
      tone = 'running';
      sortPriority = 25;
    } else if (wsState === 'running') {
      badge = assigneeName ? `执行中 · ${assigneeName}` : ((ws?.stateLabel || '').trim() || '执行中');
      tone = 'running';
      sortPriority = 25;
    } else if (wsState === 'returned') {
      badge = (ws?.stateLabel || '').trim() || (assigneeName ? `已退回 · ${assigneeName}` : '已退回');
      tone = 'waiting';
      sortPriority = 30;
    } else if (wsState === 'draft' && !hasCandidate) {
      if (t.status === 'draft') {
        badge = '草稿';
        tone = 'neutral';
        sortPriority = 10;
      } else if (hasViewer && (assignedToMe || (unassigned && !createdByMe))) {
        badge = '你来接手';
        needsMyTakeover = true;
        forMe = true;
        tone = 'action';
        sortPriority = 70;
      } else if (hasViewer && unassigned && createdByMe) {
        badge = '待同事接手';
        tone = 'waiting';
        sortPriority = 20;
      } else if (assigneeName) {
        badge = `待 ${assigneeName} 接手`;
        tone = 'waiting';
        sortPriority = 20;
      } else {
        badge = (ws?.stateLabel || '').trim() || '待开始';
        tone = 'neutral';
        sortPriority = 15;
      }
    } else if (hasCandidate) {
      // Candidate already exists (even if workSummary.state was omitted): NEVER treat as unstarted takeover!
      if (deliveryStage === 'returned') {
        badge = assigneeName ? `已退回 · ${assigneeName}` : '已退回';
        tone = 'waiting';
        sortPriority = 30;
      } else if (deliveryStage === 'needs_reverify') {
        badge = '待复验';
        tone = 'waiting';
        sortPriority = 35;
      } else if (reviewerName) {
        if (reviewerIsMe) {
          badge = '待你复核';
          forMe = true;
          tone = 'review';
          sortPriority = 85;
        } else {
          badge = `待 ${reviewerName} 复核`;
          tone = 'waiting';
          sortPriority = 50;
        }
      } else if (signerName) {
        if (signerIsMe) {
          badge = '待你签收';
          forMe = true;
          tone = 'review';
          sortPriority = 85;
        } else {
          badge = `待 ${signerName} 签收`;
          tone = 'waiting';
          sortPriority = 50;
        }
      } else {
        badge = '待验收';
        tone = 'waiting';
        sortPriority = 45;
      }
    } else {
      // Legacy fallback when server payload omits workSummary & candidate metadata.
      const notYetClaimed = !t.executorDeviceId && !t.activeRunId && t.status !== 'draft';
      needsMyTakeover = Boolean(
        hasViewer && notYetClaimed && (assignedToMe || (unassigned && !createdByMe)),
      );
      if (t.status === 'draft') {
        badge = '草稿';
        tone = 'neutral';
        sortPriority = 10;
      } else if (needsMyTakeover) {
        badge = '你来接手';
        forMe = true;
        tone = 'action';
        sortPriority = 70;
      } else if (hasViewer && notYetClaimed && unassigned && createdByMe) {
        badge = '待同事接手';
        tone = 'waiting';
        sortPriority = 20;
      } else if (hasViewer && notYetClaimed && assigneeName) {
        badge = `待 ${assigneeName} 接手`;
        tone = 'waiting';
        sortPriority = 20;
      } else if (reviewerName) {
        badge = `复核 · ${reviewerName}`;
        tone = 'neutral';
        sortPriority = 15;
      } else if (assigneeName) {
        badge = `执行 · ${assigneeName}`;
        tone = 'neutral';
        sortPriority = 15;
      } else {
        badge = '协作中';
        tone = 'neutral';
        sortPriority = 15;
      }
    }

    out.push({
      id: t.id,
      projectId: t.projectId || '',
      title: t.title || '协作事项',
      status: t.status,
      assigneeName,
      reviewerName,
      signerName,
      entryCount: Number(t.entryCount || 0),
      updatedAt: t.updatedAt || t.createdAt || '',
      badge,
      ...(effectiveState ? { state: effectiveState } : {}),
      tone,
      ...(headline ? { headline } : {}),
      ...(primaryAction ? { primaryAction } : {}),
      ...(nextActor ? { nextActor } : {}),
      ...(versionLabel ? { versionLabel } : {}),
      ...(forMe ? { forMe: true } : {}),
      ...(isEnvBlocked ? { isEnvBlocked: true } : {}),
      ...(pinnedAlert ? { pinnedAlert: true } : {}),
      ...(needsMyTakeover ? { needsMyTakeover: true } : {}),
      sortPriority,
    });
  }

  return out.sort((a, b) => {
    const prio = (b.sortPriority ?? 0) - (a.sortPriority ?? 0);
    if (prio !== 0) return prio;
    return b.updatedAt.localeCompare(a.updatedAt);
  });
}

export interface DeskReviewItem {
  issue: RemoteSnapshot['issues'][number];
  forMe: boolean;
  waitLabel: string;
}

/**
 * Splits in_review issues not already represented by an active local loop into:
 * - `myReviews`: reviews/signoffs waiting directly on the current user (counts in personal pending badge)
 * - `peerReviews`: reviews/signoffs waiting on a colleague (e.g. "等周悦签收"), shown in team follow-up
 *   so personal pending count stays accurate while retaining fast visibility & auto-clear on signoff.
 *
 * Issues whose authoritative state is `env_blocked` are excluded so they surface as environment
 * alerts instead of misleading review items.
 */
export function partitionDeskReviews(input: {
  issues: RemoteSnapshot['issues'];
  topics?: CollabTopic[];
  linkedTopicIds: Set<string>;
  currentUserId?: number;
  currentUserName?: string;
  currentUserLogin?: string;
}): { myReviews: DeskReviewItem[]; peerReviews: DeskReviewItem[] } {
  const topicById = new Map<string, CollabTopic>();
  for (const t of input.topics || []) {
    if (t?.id) topicById.set(t.id, t);
  }
  const hasViewer = Boolean(
    input.currentUserId || input.currentUserName?.trim() || input.currentUserLogin?.trim(),
  );
  const myReviews: DeskReviewItem[] = [];
  const peerReviews: DeskReviewItem[] = [];
  for (const issue of input.issues || []) {
    if (issue.status !== 'in_review') continue;
    if (issue.collabTopicId && input.linkedTopicIds.has(issue.collabTopicId)) continue;
    const topic = issue.collabTopicId ? topicById.get(issue.collabTopicId) : undefined;
    if (
      (issue.collabSummary?.state || '').trim().toLowerCase() === 'env_blocked' ||
      topicHasAuthoritativeEnvBlock(topic)
    ) {
      continue;
    }
    const cs = issue.collabSummary ?? topic?.workSummary ?? undefined;
    let forMe = true;
    let waitLabel = '待验收';
    if (cs && typeof cs.forMe === 'boolean') {
      forMe = cs.forMe;
      if (!forMe) {
        const actor = (cs.nextActor || cs.signerName || cs.reviewerName || '').trim();
        if (cs.state === 'waiting_review') {
          waitLabel = actor ? `等${actor}复核` : (cs.stateLabel || '等同事复核');
        } else if (cs.state === 'waiting_signoff') {
          waitLabel = actor ? `等${actor}签收` : (cs.stateLabel || '等同事签收');
        } else {
          waitLabel = cs.stateLabel || (actor ? `等${actor}确认` : '等同事确认');
        }
      } else if (cs.state === 'waiting_review') {
        waitLabel = '待你复核';
      } else if (cs.state === 'waiting_signoff') {
        waitLabel = '待你签收';
      }
    } else if (hasViewer && topic) {
      const signerSet = Boolean(topic.signerUserId || topic.signerName?.trim());
      const reviewerSet = Boolean(topic.reviewerUserId || topic.reviewerName?.trim());
      if (signerSet || reviewerSet) {
        const isSigner =
          signerSet &&
          matchesViewer(
            topic.signerUserId,
            topic.signerName,
            input.currentUserId,
            input.currentUserName,
            input.currentUserLogin,
          );
        const isReviewer =
          reviewerSet &&
          matchesViewer(
            topic.reviewerUserId,
            topic.reviewerName,
            input.currentUserId,
            input.currentUserName,
            input.currentUserLogin,
          );
        if (!isSigner && !isReviewer) {
          forMe = false;
          const actor = (topic.signerName || topic.reviewerName || '').trim();
          waitLabel = topic.signerName
            ? `等${topic.signerName}签收`
            : actor
              ? `等${actor}复核`
              : '等同事确认';
        }
      }
    }
    if (forMe) {
      myReviews.push({ issue, forMe: true, waitLabel });
    } else {
      peerReviews.push({ issue, forMe: false, waitLabel });
    }
  }
  return { myReviews, peerReviews };
}
