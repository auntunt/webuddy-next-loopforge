import type { CollabBlockingQuestion, CollabCommand, CollabTopic, CollabTopicDetail } from '../client';

export interface RejectedReviewConfirmDraft {
  commandId: string;
  text: string;
  reason: string;
}

export interface ReviewConfirmSnapshot {
  questionId: string;
  round: number;
  contextVersion: number;
  decisionRevision: number;
  workspaceDigest: string;
  workspaceDigestShort: string;
  businessTreeSha: string;
  businessTreeShaShort: string;
  changedFiles: string[];
}

export interface ReviewConfirmContext {
  topicActiveRound?: number;
  topicContextVersion?: number;
  currentDecisionRevision?: number;
  hasCurrentDecisionRevision?: boolean;
}

export interface ReviewConfirmEvaluation {
  isAmbiguousReview: boolean;
  eligible: boolean;
  staleReason: string;
  snapshot: ReviewConfirmSnapshot | null;
}

export interface NormalQuestionReplyPayload {
  reply: string;
  requestId: string;
}

export interface ConfirmReviewDeliveryPayload {
  reply: string;
  requestId: string;
  action: 'confirm_review_delivery';
  round: number;
  contextVersion: number;
  decisionRevision: number;
  workspaceDigest: string;
  businessTreeSha: string;
}

const STALE_CONFIRM_CODES = new Set([
  'workspace_digest_mismatch',
  'business_tree_mismatch',
  'round_mismatch',
  'context_version_mismatch',
  'decision_revision_mismatch',
  'confirm_review_not_allowed',
  'confirm_review_missing_digest',
  'confirm_review_missing_tree',
  'question_stale',
  'question_already_replied',
  'question_closed',
  'run_cancelled',
]);

function shortHash(value: string): string {
  const trimmed = value.trim();
  return trimmed.length > 12 ? trimmed.slice(0, 12) : trimmed;
}

function isPositiveInt(v: unknown): v is number {
  return typeof v === 'number' && Number.isInteger(v) && v > 0;
}

function isNonNegativeInt(v: unknown): v is number {
  return typeof v === 'number' && Number.isInteger(v) && v >= 0;
}

export function extractReviewConfirmContext(
  topic: Pick<CollabTopic, 'activeRound' | 'contextVersion'> | null | undefined,
  detail: CollabTopicDetail | null | undefined,
): ReviewConfirmContext {
  const topicActiveRound = Math.max(
    Number(topic?.activeRound || 0),
    Number(detail?.workSummary?.round || 0),
  );
  const topicContextVersion = Math.max(
    Number(topic?.contextVersion || 0),
    Number(detail?.workSummary?.contextVersion || 0),
  );
  let hasCurrentDecisionRevision = false;
  let currentDecisionRevision = 0;
  const sheetRev = detail?.deliverySheet?.decisionRevision?.revisionNumber;
  const wsRev = detail?.workSummary?.decisionRevision;
  if (isNonNegativeInt(sheetRev)) {
    hasCurrentDecisionRevision = true;
    currentDecisionRevision = sheetRev;
  } else if (isNonNegativeInt(wsRev)) {
    hasCurrentDecisionRevision = true;
    currentDecisionRevision = wsRev;
  }
  return {
    ...(topicActiveRound > 0 ? { topicActiveRound } : {}),
    ...(topicContextVersion > 0 ? { topicContextVersion } : {}),
    ...(hasCurrentDecisionRevision
      ? { currentDecisionRevision, hasCurrentDecisionRevision: true }
      : {}),
  };
}

/**
 * Evaluates whether a blocking question carries a complete, fresh, trusted snapshot
 * eligible for explicit human `confirm_review_delivery`.
 * Strictly fail-closed: any missing binding, non-ambiguous reason, closed/replied status,
 * or round/context/decision drift disables confirmation and returns an explicit stale reason.
 */
export function evaluateAmbiguousReviewConfirm(
  q: CollabBlockingQuestion | null | undefined,
  ctx: ReviewConfirmContext = {},
): ReviewConfirmEvaluation {
  if (!q || String(q.reason || '').trim() !== 'auto_review_ambiguous') {
    return { isAmbiguousReview: false, eligible: false, staleReason: '', snapshot: null };
  }
  const status = String(q.status || 'open').trim();
  const round = isPositiveInt(q.round) ? q.round : 0;
  const contextVersion = isPositiveInt(q.contextVersion) ? q.contextVersion : 0;
  const hasDecisionRevision = q.hasDecisionRevision === true && isNonNegativeInt(q.decisionRevision);
  const decisionRevision = hasDecisionRevision ? (q.decisionRevision as number) : -1;
  const workspaceDigest = typeof q.workspaceDigest === 'string' ? q.workspaceDigest.trim() : '';
  const businessTreeSha = typeof q.businessTreeSha === 'string' ? q.businessTreeSha.trim() : '';
  const changedFiles = Array.isArray(q.changedFiles)
    ? q.changedFiles.map((f) => String(f || '').trim()).filter(Boolean)
    : [];

  const hasAllBindings =
    Boolean(String(q.questionId || '').trim()) &&
    round > 0 &&
    contextVersion > 0 &&
    hasDecisionRevision &&
    workspaceDigest.length > 0 &&
    businessTreeSha.length > 0;

  const snapshot: ReviewConfirmSnapshot | null = hasAllBindings
    ? {
        questionId: String(q.questionId).trim(),
        round,
        contextVersion,
        decisionRevision,
        workspaceDigest,
        workspaceDigestShort: shortHash(workspaceDigest),
        businessTreeSha,
        businessTreeShaShort: shortHash(businessTreeSha),
        changedFiles,
      }
    : null;

  if (status !== 'open') {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: '该阻塞问题已答复或已关闭，不能重复确认；请刷新查看最新进展。',
      snapshot,
    };
  }
  if (!snapshot) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason:
        '当前暂停记录缺少完整快照指纹、不可变树摘要或版本绑定，已禁止直接放行；请刷新或使用「答复并继续」重新审查。',
      snapshot: null,
    };
  }
  if (isPositiveInt(ctx.topicActiveRound) && ctx.topicActiveRound !== snapshot.round) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: `任务当前已处于第 ${ctx.topicActiveRound} 轮（本快照属于第 ${snapshot.round} 轮），旧确认已失效，请刷新核对最新状态。`,
      snapshot,
    };
  }
  if (isPositiveInt(ctx.topicContextVersion) && ctx.topicContextVersion !== snapshot.contextVersion) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: `议题上下文已更新至 v${ctx.topicContextVersion}（本快照基于 v${snapshot.contextVersion}），旧确认已失效，请刷新后重新核验。`,
      snapshot,
    };
  }
  if (
    ctx.hasCurrentDecisionRevision &&
    isNonNegativeInt(ctx.currentDecisionRevision) &&
    ctx.currentDecisionRevision !== snapshot.decisionRevision
  ) {
    return {
      isAmbiguousReview: true,
      eligible: false,
      staleReason: `议题正式决议已更新至 R${ctx.currentDecisionRevision}（本快照基于 R${snapshot.decisionRevision}），旧确认已失效，请刷新后重新核验。`,
      snapshot,
    };
  }
  return {
    isAmbiguousReview: true,
    eligible: true,
    staleReason: '',
    snapshot,
  };
}

/**
 * Normal reply payload builder. NEVER includes `action: "confirm_review_delivery"` or
 * snapshot confirmation bindings regardless of user reply text.
 */
export function buildNormalQuestionReplyPayload(
  replyText: string,
  requestId: string,
): NormalQuestionReplyPayload | null {
  const reply = String(replyText || '').trim();
  const reqId = String(requestId || '').trim();
  if (!reply || !reqId) return null;
  return { reply, requestId: reqId };
}

/**
 * Explicit human confirmation payload builder. Derives every bound field directly from
 * the same evaluated trusted snapshot shown in the UI and returns null on any failure.
 */
export function buildConfirmReviewDeliveryPayload(
  q: CollabBlockingQuestion | null | undefined,
  ctx: ReviewConfirmContext,
  replyText: string,
  requestId: string,
): ConfirmReviewDeliveryPayload | null {
  const reply = String(replyText || '').trim();
  const reqId = String(requestId || '').trim();
  if (!reply || !reqId) return null;
  const evalState = evaluateAmbiguousReviewConfirm(q, ctx);
  if (!evalState.eligible || !evalState.snapshot) return null;
  return {
    reply,
    requestId: reqId,
    action: 'confirm_review_delivery',
    round: evalState.snapshot.round,
    contextVersion: evalState.snapshot.contextVersion,
    decisionRevision: evalState.snapshot.decisionRevision,
    workspaceDigest: evalState.snapshot.workspaceDigest,
    businessTreeSha: evalState.snapshot.businessTreeSha,
  };
}

export function isReviewConfirmStaleError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false;
  const e = err as { status?: number; code?: string };
  if (typeof e.code === 'string' && STALE_CONFIRM_CODES.has(e.code)) return true;
  if (e.status === 409) return true;
  return false;
}

export function formatReviewConfirmErrorMessage(err: unknown): string {
  const raw =
    err && typeof err === 'object' && 'message' in err && typeof (err as { message?: unknown }).message === 'string'
      ? (err as { message: string }).message.trim()
      : String(err || '').replace(/^Error:\s*/, '').trim();
  if (isReviewConfirmStaleError(err)) {
    const detail = raw || '当前审查快照已变更或确认已失效';
    return `${detail}（已阻止放行，请刷新核对最新变更与审查状态）`;
  }
  return raw || '人工确认提交失败，请刷新确认当前状态后再决定。';
}

export function findRejectedReviewConfirmDraft(
  q: CollabBlockingQuestion | null | undefined,
  commands: readonly CollabCommand[] | null | undefined,
): RejectedReviewConfirmDraft | null {
  if (!q || String(q.status || 'open').trim() !== 'open') return null;
  const cmdId = String(q.commandId || '').trim();
  if (!cmdId || !Array.isArray(commands)) return null;
  const cmd = commands.find((c) => c && c.id === cmdId && c.status === 'rejected');
  if (!cmd) return null;
  let replyAction = '';
  try {
    const parsed = cmd.metaJson ? (JSON.parse(cmd.metaJson) as { replyAction?: string }) : null;
    replyAction = String(parsed?.replyAction || '').trim();
  } catch {
    replyAction = '';
  }
  if (replyAction !== 'confirm_review_delivery') return null;
  return {
    commandId: cmdId,
    text: String(cmd.payloadMarkdown || q.reply || '').trim(),
    reason: String(cmd.rejectReason || '').trim(),
  };
}

export async function executeQuestionActionOnce<T>(
  inFlight: Set<string>,
  key: string,
  fn: () => Promise<T>,
): Promise<{ executed: boolean; value?: T }> {
  if (!key || inFlight.has(key)) {
    return { executed: false };
  }
  inFlight.add(key);
  try {
    const value = await fn();
    return { executed: true, value };
  } finally {
    inFlight.delete(key);
  }
}
