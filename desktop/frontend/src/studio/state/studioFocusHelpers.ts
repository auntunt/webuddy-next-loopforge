import type { CollabTopic, CollabTopicDetail, ProjectMember } from '../client.ts';
import { taskTimeline } from './taskState.ts';

export interface ViewerIdentity {
  id?: number;
  loginName?: string;
  chineseName?: string;
  displayName?: string;
}

export interface CandidatePreviewLaunchResponse {
  ok?: boolean;
  state?: 'running' | 'queued' | 'stopped';
  running?: boolean;
  queued?: boolean;
  queuePosition?: number;
  activeCandidateId?: string;
  candidateId?: string;
  authBootstrapUrl?: string;
  authUrl?: string;
  previewUrl?: string;
  previewBaseUrl?: string;
  quickPaths?: string[];
  frozenCommitSha?: string;
  frozenTreeSha?: string;
  message?: string;
  error?: string;
}

export interface CandidatePRProgressStep {
  key: string;
  label: string;
  reached: boolean;
  detail?: string;
}

export interface CandidatePRProgressStatus {
  targetBranch?: string;
  prUrl?: string;
  prBaseBranch?: string;
  prHeadSha?: string;
  prTreeSha?: string;
  verified?: boolean;
  remoteStepVerified?: boolean;
  signedOff?: boolean;
  signedOffAt?: string;
  currentStage?: string;
  currentStageLabel?: string;
  steps?: CandidatePRProgressStep[];
}

export interface CandidatePRProgressResponse {
  ok?: boolean;
  status?: CandidatePRProgressStatus;
  error?: string;
}

const DISPATCHED_WORK_SUMMARY_STATES = new Set([
  'waiting_takeover',
  'queued_for_device',
  'running',
  'verifying',
  'needs_reply',
  'env_blocked',
  'waiting_review',
  'waiting_signoff',
  'completed',
  'done',
  'failed',
  'cancelled',
]);

const EXECUTION_ENTRY_KINDS = new Set([
  'ai_session',
  'fix_receipt',
  'delivery_candidate',
  'acceptance_receipt',
  'formal_review',
]);

/**
 * Item 1: Returns `true` ONLY for a pure undecided discussion topic.
 * Must return `false` once any delivery candidate exists, the topic has already been
 * dispatched/assigned, has an active or completed run/loop/command, is resolved, or is a draft.
 */
export function shouldShowConfirmDecision(
  topic: Pick<
    CollabTopic,
    | 'status'
    | 'updatedAt'
    | 'executorDeviceId'
    | 'activeRunId'
    | 'activeRound'
    | 'linkedIssueId'
    | 'assigneeUserId'
    | 'assigneeName'
  >,
  detail?: CollabTopicDetail | null,
): boolean {
  if (!topic) return false;
  if (topic.status === 'resolved' || topic.status === 'draft') return false;

  // Topic-level dispatch / execution indicators
  if (topic.executorDeviceId?.trim()) return false;
  if (topic.activeRunId?.trim()) return false;
  if ((topic.activeRound ?? 0) > 0) return false;
  if (topic.linkedIssueId?.trim()) return false;
  if ((topic.assigneeUserId ?? 0) > 0 || Boolean(topic.assigneeName?.trim())) return false;

  if (!detail) return true;

  // Delivery candidates already exist or delivery pipeline has started
  const sheet = detail.deliverySheet;
  if (sheet?.currentCandidate) return false;
  if ((sheet?.candidates?.length ?? 0) > 0) return false;
  if (sheet?.deliveryStage && sheet.deliveryStage !== 'not_started') return false;
  if ((sheet?.acceptanceReceipts?.length ?? 0) > 0) return false;

  // Dispatched / running / completed run / loop / takeover / command / blocking question
  if (detail.latestRun) return false;
  if (detail.loop) return false;
  if (detail.linkedIssue?.id) return false;
  if (detail.takeoverRequest && detail.takeoverRequest.status !== 'cancelled') return false;
  if ((detail.commands ?? []).some((c) => c.kind === 'start' || c.kind === 'continue')) return false;
  if ((detail.questions?.length ?? 0) > 0) return false;

  const wsState = (detail.workSummary?.state ?? '').trim().toLowerCase();
  if (wsState && DISPATCHED_WORK_SUMMARY_STATES.has(wsState)) return false;
  if ((detail.workSummary?.assigneeUserId ?? 0) > 0 || Boolean(detail.workSummary?.assigneeName?.trim())) {
    return false;
  }

  const entries = detail.entries ?? [];
  if (entries.some((e) => EXECUTION_ENTRY_KINDS.has(e.kind))) return false;

  // Already decided (with no newer disagreement)
  const { decision, disagreement } = taskTimeline(topic as CollabTopic, entries);
  if (decision > -Infinity && !(disagreement > decision)) return false;

  return true;
}

/**
 * Item 4①: Determines whether the local executor CTA (`▶ 让 <本机 CLI> 开始做`) may be shown.
 * When a topic designates an executor (`assigneeUserId > 0` or non-empty `assigneeName`) and
 * the current logged-in user is NOT that designated executor (or identity cannot be verified),
 * returns `false`. Returns `true` for the designated executor or an unassigned topic.
 */
export function shouldShowLocalStart(input: {
  topic: Pick<
    CollabTopic,
    'status' | 'assigneeUserId' | 'assigneeName' | 'executorDeviceId' | 'activeRunId'
  >;
  detail?: CollabTopicDetail | null;
  currentUser?: ViewerIdentity | null;
}): boolean {
  const { topic, detail, currentUser } = input;
  if (!topic) return false;
  if (topic.status === 'resolved') return false;
  if (detail?.deliverySheet?.currentCandidate || (detail?.deliverySheet?.candidates?.length ?? 0) > 0) {
    return false;
  }

  const assigneeUserId =
    detail?.deliverySheet?.topic?.assigneeUserId ||
    detail?.topic?.assigneeUserId ||
    topic.assigneeUserId ||
    detail?.workSummary?.assigneeUserId ||
    detail?.takeoverRequest?.assigneeUserId ||
    0;

  const assigneeName = (
    detail?.deliverySheet?.topic?.assigneeName ||
    detail?.topic?.assigneeName ||
    topic.assigneeName ||
    detail?.workSummary?.assigneeName ||
    detail?.takeoverRequest?.assigneeName ||
    ''
  ).trim();

  const hasDesignatedAssignee = assigneeUserId > 0 || assigneeName.length > 0;
  if (!hasDesignatedAssignee) {
    return true;
  }

  const viewerUserId = currentUser?.id || detail?.deliverySheet?.viewerUserId || 0;
  const viewerNames = [
    currentUser?.chineseName,
    currentUser?.displayName,
    currentUser?.loginName,
    detail?.deliverySheet?.viewerName,
  ]
    .map((v) => (v ?? '').trim().toLowerCase())
    .filter(Boolean);

  if (assigneeUserId > 0) {
    if (viewerUserId > 0) {
      return viewerUserId === assigneeUserId;
    }
    if (assigneeName && viewerNames.length > 0) {
      return viewerNames.includes(assigneeName.toLowerCase());
    }
    // Fail closed: assignee is designated, viewer identity is unknown.
    return false;
  }

  if (viewerNames.length > 0) {
    return viewerNames.includes(assigneeName.toLowerCase());
  }
  return false;
}

/**
 * Item 4①: Prefer clear Chinese display name in CommandComposer member pickers.
 */
export function formatProjectMemberName(member: Pick<ProjectMember, 'chineseName' | 'displayName' | 'loginName'>): string {
  return member.chineseName?.trim() || member.displayName?.trim() || member.loginName?.trim() || '';
}

/**
 * Item 4①: Derive a clear, intuitive submit button label for CommandComposer.
 */
export function deriveComposerSubmitLabel(input: {
  canvas: boolean;
  intent: 'ai' | 'team';
  expanded: boolean;
  assigneeUserId?: number;
  currentUserId?: number;
  members?: ProjectMember[];
}): string {
  const { canvas, intent, expanded, assigneeUserId, currentUserId, members = [] } = input;
  if (assigneeUserId && (!currentUserId || assigneeUserId !== currentUserId)) {
    const member = members.find((m) => m.userId === assigneeUserId);
    const name = member ? formatProjectMemberName(member) : '';
    return name ? `派给 ${name}` : '派发任务';
  }
  if (canvas) {
    return intent === 'ai' ? '开始做' : '发给团队';
  }
  return expanded ? '提交需求' : '发送';
}

/**
 * Item 3 (Frontend): Resolve the native HTTP redirect URL for the isolated preview iframe.
 * Always targets `/app-preview/_cand/:id/_auth?code=...` (which 302-redirects to `/app-preview/_s/<sid>/...`),
 * with zero `document.write`.
 */
export function resolvePreviewLaunchUrl(
  apiBase: string,
  previewState: CandidatePreviewLaunchResponse | null | undefined,
): string {
  if (!previewState || (previewState.state !== 'running' && !previewState.running)) {
    return '';
  }
  const raw = (
    previewState.authBootstrapUrl ||
    previewState.authUrl ||
    previewState.previewUrl ||
    ''
  ).trim();
  if (!raw) return '';
  if (/^https?:\/\//i.test(raw)) return raw;
  const cleanBase = apiBase.replace(/\/+$/, '');
  const cleanPath = raw.startsWith('/') ? raw : `/${raw}`;
  return `${cleanBase}${cleanPath}`;
}

export type FetchLike = (input: string, init?: RequestInit) => Promise<{
  ok: boolean;
  json: () => Promise<unknown>;
}>;

/**
 * Item 4③: Fetch authoritative `GET .../pr-status` for a delivery candidate.
 */
export async function fetchCandidatePRStatus(
  apiBase: string,
  topicId: string,
  candidateId: string,
  fetchImpl: FetchLike = fetch as unknown as FetchLike,
): Promise<CandidatePRProgressStatus | null> {
  const cleanBase = apiBase.replace(/\/+$/, '');
  if (!cleanBase || !topicId || !candidateId) return null;
  const url = `${cleanBase}/api/collab/topics/${encodeURIComponent(topicId)}/candidates/${encodeURIComponent(candidateId)}/pr-status`;
  const res = await fetchImpl(url, { cache: 'no-store' });
  if (!res.ok) return null;
  const data = (await res.json().catch(() => null)) as CandidatePRProgressResponse | null;
  if (data?.ok && data.status) {
    return data.status;
  }
  return null;
}

/**
 * Item 4③: Immediately refresh both topic detail/deliverySheet AND `GET .../pr-status`
 * right after signoff succeeds so the `✓ 已签收 / 已提 PR / 已合入 / 已上线` stepper
 * updates immediately without manual reload.
 */
export async function refreshCandidatePRStatusAfterSignoff(params: {
  apiBase: string;
  topicId: string;
  candidateId: string;
  onRefreshTopic?: () => Promise<unknown>;
  fetchImpl?: FetchLike;
}): Promise<CandidatePRProgressStatus | null> {
  const { apiBase, topicId, candidateId, onRefreshTopic, fetchImpl } = params;
  const [, status] = await Promise.all([
    onRefreshTopic ? onRefreshTopic().catch(() => null) : Promise.resolve(null),
    fetchCandidatePRStatus(apiBase, topicId, candidateId, fetchImpl).catch(() => null),
  ]);
  return status;
}
