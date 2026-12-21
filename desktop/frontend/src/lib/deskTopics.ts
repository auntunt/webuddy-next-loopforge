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

/**
 * Aggregate standalone collab topics for DeskHome alongside platform issues & pending loops.
 * Deduplicates topics already represented by an in_review issue or an active local loop,
 * skips resolved items and internal canvas-only widgets, and sorts newest first.
 */
export function aggregateDeskCollabTopics(input: {
  topics: CollabTopic[];
  issues: RemoteSnapshot['issues'];
  loops: PendingCollabLoop[];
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

  const out: AggregatedDeskTopic[] = [];
  for (const t of input.topics || []) {
    if (!t || !t.id) continue;
    if (t.status === 'resolved') continue;
    if (isCanvasWidgetTopic(t)) continue;
    if (loopTopicIds.has(t.id)) continue;
    if (reviewIssueTopicIds.has(t.id)) continue;
    if (t.linkedIssueId && reviewIssueIds.has(t.linkedIssueId)) continue;

    const badge =
      t.status === 'draft'
        ? '草稿'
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
    });
  }
  return out.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
}
