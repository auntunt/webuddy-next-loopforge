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
  externalLaunchUrl?: string;
  originIsolated?: boolean;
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
  sourceBranch?: string;
  prUrl?: string;
  prNumber?: number;
  prState?: string;
  duplicateBlocked?: boolean;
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
  hasLocalWorkspace?: boolean;
}): boolean {
  const { topic, detail, currentUser, hasLocalWorkspace } = input;
  if (!topic) return false;
  if (hasLocalWorkspace === false) return false;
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

function absolutePreviewUrl(value?: string): string {
  if (typeof value !== 'string') return '';
  const raw = value.trim();
  if (!/^https?:\/\/[^/\\\s]/i.test(raw)) return '';
  try {
    const url = new URL(raw);
    return url.protocol === 'http:' || url.protocol === 'https:' ? url.href : '';
  } catch {
    return '';
  }
}

export function resolvePreviewLaunchUrl(
  apiBase: string,
  previewState: CandidatePreviewLaunchResponse | null | undefined,
): string {
  if (!previewState || (previewState.state !== 'running' && !previewState.running)) return '';
  const path = previewState.authBootstrapUrl || previewState.authUrl || previewState.previewUrl;
  if (typeof path !== 'string') return '';
  const raw = path.trim();
  if (!raw || raw.startsWith('//') || raw.includes('\\')) return '';
  // Only API paths can be relative. Never turn an unsupported scheme into a path.
  if (/^[a-z][a-z\d+.-]*:/i.test(raw)) return absolutePreviewUrl(raw);
  return absolutePreviewUrl(apiBase.replace(/\/+$/, '') + '/' + raw.replace(/^\//, ''));
}

export function resolvePreviewIframeUrl(
  previewState: CandidatePreviewLaunchResponse | null | undefined,
  previewLaunchUrl: string,
): string {
  if (!previewState || (previewState.state !== 'running' && !previewState.running)) return '';
  const isolated = previewState.originIsolated === true
    ? absolutePreviewUrl(previewState.externalLaunchUrl)
    : '';
  return isolated || absolutePreviewUrl(previewLaunchUrl);
}

export function resolveExternalPreviewUrl(externalUrl: string | undefined, previewUrl: string): string {
  if (externalUrl != null && typeof externalUrl !== 'string') return '';
  const raw = externalUrl?.trim() || previewUrl;
  if (!raw) return '';
  try {
    const url = raw.startsWith('/') ? new URL(raw, previewUrl) : new URL(raw);
    return url.protocol === 'http:' || url.protocol === 'https:' ? url.href : '';
  } catch {
    return '';
  }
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
  const url = `${cleanBase}/api/v1/work-items/${encodeURIComponent(topicId)}/candidates/${encodeURIComponent(candidateId)}/pr-status`;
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

export interface BestEffortLocalFreezeParams {
  apiBase: string;
  topicId: string;
  candidateId?: string | null;
  projectId?: string;
  repositoryId?: string;
  versionLabel?: string;
  targetBranch?: string;
  handoffMarkdown?: string;
  fetchImpl?: FetchLike;
  onFrozen?: () => Promise<unknown> | unknown;
}

export interface BestEffortLocalFreezeResult {
  attempted: boolean;
  frozen: boolean;
}

export function extractCandidateId(
  candidate: { id?: string; candidate?: { id?: string } } | null | undefined,
): string {
  return String(candidate?.id || candidate?.candidate?.id || '').trim();
}

/**
 * Hotfix Point 1c: Best-effort POST .../candidates/:candidateId/local-freeze after
 * manual candidate registration so frozen snapshot & live preview are immediately ready
 * when registered from a device with a local project workspace. Never throws or blocks
 * registration when no local workspace exists or the request fails.
 */
export async function triggerBestEffortLocalFreeze(
  params: BestEffortLocalFreezeParams,
): Promise<BestEffortLocalFreezeResult> {
  const cleanBase = (params.apiBase ?? '').trim().replace(/\/+$/, '');
  const topicId = (params.topicId ?? '').trim();
  const candidateId = (params.candidateId ?? '').trim();
  if (!cleanBase || !topicId || !candidateId) {
    return { attempted: false, frozen: false };
  }
  const fetchImpl = params.fetchImpl ?? (fetch as unknown as FetchLike);
  const url = `${cleanBase}/api/v1/work-items/${encodeURIComponent(topicId)}/candidates/${encodeURIComponent(candidateId)}/local-freeze`;
  const payload: Record<string, string> = {};
  if (params.projectId?.trim()) payload.projectId = params.projectId.trim();
  if (params.repositoryId?.trim()) payload.repositoryId = params.repositoryId.trim();
  if (params.versionLabel?.trim()) payload.versionLabel = params.versionLabel.trim();
  if (params.targetBranch?.trim()) payload.targetBranch = params.targetBranch.trim();
  if (params.handoffMarkdown?.trim()) payload.handoffMarkdown = params.handoffMarkdown.trim();
  try {
    const res = await fetchImpl(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
    if (!res.ok) {
      return { attempted: true, frozen: false };
    }
    const data = (await res.json().catch(() => null)) as { ok?: boolean } | null;
    const frozen = data?.ok !== false;
    if (frozen && params.onFrozen) {
      try {
        await params.onFrozen();
      } catch {
        // Refresh error must never break best-effort local-freeze.
      }
    }
    return { attempted: true, frozen };
  } catch {
    return { attempted: true, frozen: false };
  }
}

export type TopicOpenRequest = {
  id: string;
  nonce: number;
} | null;

export type StudioSurfaceKind =
  | { kind: 'board' }
  | { kind: 'task'; id: string };

/**
 * Hotfix Point 2: Advance monotonic topic open request so repeated clicks on the
 * exact same task ID from DeskHome still trigger TaskFocusView navigation cleanly.
 */
export function nextTopicOpenRequest(
  prev: TopicOpenRequest,
  topicId: string,
  lastNonce = prev?.nonce ?? 0,
): TopicOpenRequest {
  const cleanId = (topicId ?? '').trim();
  if (!cleanId) return prev;
  const baseNonce = Math.max(prev?.nonce ?? 0, lastNonce);
  return { id: cleanId, nonce: baseNonce + 1 };
}

export interface StudioNavTransitionInput<S extends string = string> {
  prevSection: S;
  section: S;
  currentSurface: StudioSurfaceKind;
  topicRequest: TopicOpenRequest;
  lastHandledNonce: number;
}

export interface StudioNavTransitionResult<S extends string = string> {
  nextSection: S;
  nextHandledNonce: number;
  shouldSwitchMode: boolean;
  nextSurface: StudioSurfaceKind;
  openedTopicId: string | null;
}

/**
 * Hotfix Point 2: Unified StudioWorkspace navigation resolver.
 * When entering `collab` with an unhandled TopicOpenRequest, ALWAYS open
 * TaskFocusView directly and NEVER overwrite surface back to `board`.
 */
export function resolveStudioNavTransition<S extends string = string>(
  input: StudioNavTransitionInput<S>,
): StudioNavTransitionResult<S> {
  const { prevSection, section, currentSurface, topicRequest, lastHandledNonce } = input;
  const sectionChanged = prevSection !== section;
  const reqId = (topicRequest?.id ?? '').trim();
  const reqNonce = topicRequest?.nonce ?? 0;
  const hasNewTopicRequest = Boolean(reqId && reqNonce > 0 && reqNonce !== lastHandledNonce);

  if (hasNewTopicRequest && section === 'collab') {
    return {
      nextSection: section,
      nextHandledNonce: reqNonce,
      shouldSwitchMode: sectionChanged,
      nextSurface: { kind: 'task', id: reqId },
      openedTopicId: reqId,
    };
  }

  if (sectionChanged) {
    return {
      nextSection: section,
      nextHandledNonce: lastHandledNonce,
      shouldSwitchMode: true,
      nextSurface: { kind: 'board' },
      openedTopicId: null,
    };
  }

  if (hasNewTopicRequest) {
    return {
      nextSection: section,
      nextHandledNonce: reqNonce,
      shouldSwitchMode: false,
      nextSurface: { kind: 'task', id: reqId },
      openedTopicId: reqId,
    };
  }

  return {
    nextSection: section,
    nextHandledNonce: lastHandledNonce,
    shouldSwitchMode: false,
    nextSurface: currentSurface,
    openedTopicId: null,
  };
}

/**
 * Hotfix Point 4a: Returns `true` ONLY when formal review is required & unapproved AND
 * (if a designated reviewer `reviewerUserId > 0` exists) the current viewer matches
 * `reviewerUserId`. Fails closed for non-reviewers (initiator/signer/executor/unknown).
 */
export function canClickFormalReviewApprove(
  detail: CollabTopicDetail | null | undefined,
  viewerUserIdOverride?: number | null,
): boolean {
  if (!detail) return false;
  const formalReview =
    detail.deliverySheet?.formalReview ??
    detail.formalReview ??
    detail.workSummary?.review ??
    detail.workSummary?.formalReview ??
    null;

  const reviewerUserId = Number(
    detail.deliverySheet?.topic?.reviewerUserId ||
      detail.topic?.reviewerUserId ||
      formalReview?.reviewerUserId ||
      detail.workSummary?.reviewerUserId ||
      0,
  );

  const formalReviewRequired = Boolean(formalReview?.required || reviewerUserId > 0);
  const formalReviewApproved = Boolean(
    formalReview?.valid && formalReview?.status === 'approved',
  );
  if (!formalReviewRequired || formalReviewApproved) {
    return false;
  }

  if (reviewerUserId > 0) {
    const viewerUserId = Number(
      viewerUserIdOverride || detail.deliverySheet?.viewerUserId || 0,
    );
    return viewerUserId > 0 && viewerUserId === reviewerUserId;
  }

  return true;
}
