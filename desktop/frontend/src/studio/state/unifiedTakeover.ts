import type { CollabTopic, CollabTopicDetail, webuddyCompanionApi } from '../client.ts';

export interface UnifiedTakeoverApi {
  acceptTakeover: typeof webuddyCompanionApi.acceptTakeover;
  dispatchCollabTopic: typeof webuddyCompanionApi.dispatchCollabTopic;
  pollCollabCommands: typeof webuddyCompanionApi.pollCollabCommands;
}

export interface ClaimAndDispatchResult {
  mode: 'accepted_takeover' | 'dispatched';
  alreadyActive: boolean;
  deviceOnline: boolean;
  topic?: CollabTopic;
}

function getErrStatusAndCode(err: unknown): { status?: number; code?: string } {
  if (!err || typeof err !== 'object') return {};
  const rec = err as { status?: unknown; code?: unknown };
  return {
    ...(typeof rec.status === 'number' ? { status: rec.status } : {}),
    ...(typeof rec.code === 'string' ? { code: rec.code } : {}),
  };
}

/**
 * Authoritative check for whether a server team topic has already been claimed/started.
 * Replaces legacy comment-only checks so Canvas, Board, and Inbox share one lifecycle.
 */
export function isTopicClaimedOnServer(
  topic: CollabTopic,
  detail?: CollabTopicDetail,
): boolean {
  if (topic.status === 'resolved') return true;
  if (detail?.takeoverRequest?.status === 'accepted') return true;
  if (detail?.latestRun && detail.latestRun.status !== 'failed') return true;
  if (topic.executorDeviceId && detail?.workSummary?.state !== 'waiting_takeover') return true;
  const ws = detail?.workSummary?.state ?? '';
  if (
    ws &&
    !['waiting_takeover', 'draft', 'open', 'failed'].includes(ws)
  ) {
    return true;
  }
  return false;
}

/**
 * Unified server claim + dispatch flow for ALL team topics (Canvas, FocusFlow, Board).
 * Atomically claims open takeover requests via POST /accept-takeover (never falling back
 * to a rogue local PTY when another colleague already claimed the task). Only falls back
 * to POST /dispatch when the server explicitly responds 404 takeover_not_found.
 */
export async function claimAndDispatchTeamTopic(params: {
  base: string;
  topic: CollabTopic;
  detail?: CollabTopicDetail;
  targetDeviceId?: string;
  tool: 'codex' | 'claude';
  accept: boolean;
  requestId: string;
  api: UnifiedTakeoverApi;
}): Promise<ClaimAndDispatchResult> {
  const { base, topic, detail, targetDeviceId, tool, accept, requestId, api } = params;
  const wsState = detail?.workSummary?.state ?? '';
  const hasOpenTakeover =
    detail?.takeoverRequest?.status === 'open' || wsState === 'waiting_takeover';
  const shouldAcceptTakeover = accept || hasOpenTakeover;

  if (shouldAcceptTakeover) {
    try {
      const accepted = await api.acceptTakeover(base, topic.id, {
        requestId,
        ...(targetDeviceId ? { deviceId: targetDeviceId } : {}),
        tool,
        ...(topic.updatedAt ? { expectedUpdatedAt: topic.updatedAt } : {}),
        ...(topic.contextVersion ? { expectedContextVersion: topic.contextVersion } : {}),
      });
      void api.pollCollabCommands(base).catch(() => {});
      return {
        mode: 'accepted_takeover',
        alreadyActive: false,
        deviceOnline: accepted.deviceOnline ?? true,
        ...(accepted.topic ? { topic: accepted.topic } : {}),
      };
    } catch (err) {
      const { status, code } = getErrStatusAndCode(err);
      const noTakeoverRequest = status === 404 && code === 'takeover_not_found';
      if (!noTakeoverRequest) {
        throw err;
      }
      // Topic was not created with an open takeover_request; proceed to atomic /dispatch.
    }
  }

  const queued = await api.dispatchCollabTopic(base, topic.id, {
    requestId,
    tool,
    ...(targetDeviceId ? { deviceId: targetDeviceId } : {}),
    ...(topic.repositoryId ? { repositoryId: topic.repositoryId } : {}),
    ...(topic.boundWorkspaceId ? { boundWorkspaceId: topic.boundWorkspaceId } : {}),
    ...(topic.baseBranch ? { baseBranch: topic.baseBranch } : {}),
    ...(topic.headCommitSha ? { headCommitSha: topic.headCommitSha } : {}),
    ...(topic.updatedAt ? { expectedUpdatedAt: topic.updatedAt } : {}),
    ...(topic.contextVersion ? { expectedContextVersion: topic.contextVersion } : {}),
  });
  if (!queued.alreadyActive) {
    void api.pollCollabCommands(base).catch(() => {});
  }
  return {
    mode: 'dispatched',
    alreadyActive: Boolean(queued.alreadyActive),
    deviceOnline: Boolean(queued.deviceOnline),
  };
}
