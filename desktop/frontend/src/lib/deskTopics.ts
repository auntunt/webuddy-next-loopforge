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
