import type { CollabTopic } from '../studio/client';
import type { PendingCollabLoop, RemoteSnapshot } from './types';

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
  needsMyTakeover?: boolean;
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

/**
 * Aggregate standalone collab topics for DeskHome alongside platform issues & pending loops.
 * Deduplicates topics already represented by an in_review issue or an active local loop,
 * skips resolved items and internal canvas-only widgets, highlights topics awaiting the
 * current user's takeover ("你来接手"), and sorts actionable takeover items first.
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
      .filter((i) => i.status === 'in_review' && i.collabTopicId)
      .map((i) => i.collabTopicId as string),
  );
  const reviewIssueIds = new Set(
    input.issues.filter((i) => i.status === 'in_review').map((i) => i.id),
  );
  const hasViewer = Boolean(
    input.currentUserId || input.currentUserName?.trim() || input.currentUserLogin?.trim(),
  );

  const out: AggregatedDeskTopic[] = [];
  for (const t of input.topics || []) {
    if (!t || !t.id) continue;
    if (t.status === 'resolved') continue;
    if (isCanvasWidgetTopic(t)) continue;
    if (loopTopicIds.has(t.id)) continue;
    if (reviewIssueTopicIds.has(t.id)) continue;
    if (t.linkedIssueId && reviewIssueIds.has(t.linkedIssueId)) continue;

    const notYetClaimed = !t.executorDeviceId && !t.activeRunId && t.status !== 'draft';
    const assignedToMe =
      hasViewer &&
      matchesViewer(
        t.assigneeUserId,
        t.assigneeName,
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
    const unassigned = !t.assigneeUserId && !t.assigneeName?.trim();
    const needsMyTakeover = Boolean(
      hasViewer && notYetClaimed && (assignedToMe || (unassigned && !createdByMe)),
    );

    const badge =
      t.status === 'draft'
        ? '草稿'
        : needsMyTakeover
          ? '你来接手'
          : hasViewer && notYetClaimed && unassigned && createdByMe
            ? '待同事接手'
            : hasViewer && notYetClaimed && t.assigneeName
              ? `待 ${t.assigneeName} 接手`
              : t.reviewerName
                ? `复核 · ${t.reviewerName}`
                : t.assigneeName
                  ? `执行 · ${t.assigneeName}`
                  : '协作中';
    out.push({
      id: t.id,
      projectId: t.projectId || '',
      title: t.title || '协作事项',
      status: t.status,
      assigneeName: t.assigneeName,
      reviewerName: t.reviewerName,
      signerName: t.signerName,
      entryCount: Number(t.entryCount || 0),
      updatedAt: t.updatedAt || t.createdAt || '',
      badge,
      ...(needsMyTakeover ? { needsMyTakeover: true } : {}),
    });
  }
  return out.sort((a, b) => {
    const prio = Number(Boolean(b.needsMyTakeover)) - Number(Boolean(a.needsMyTakeover));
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
    const cs = issue.collabSummary;
    const topic = issue.collabTopicId ? topicById.get(issue.collabTopicId) : undefined;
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
