import type {
  CollabLoopState,
  CollabTopic,
  CollabTopicDetail,
  CompanionPtySession,
} from '../client.ts';
import { latestOutcome } from './taskOutcome.ts';
import { taskState, taskTimeline } from './taskState.ts';
import type { StudioThreadShell } from './taskRun.ts';

export function runLabel(thread?: StudioThreadShell | null) {
  if (thread?.hasPendingApprovals || thread?.hasPendingUserInput) return '需要你回答';
  const status = thread?.latestRun?.status;
  if (status === 'failed') return '没有完成';
  if (status && ['cancelled', 'interrupted', 'rolled_back'].includes(status)) return '已停止';
  if (status && ['preparing', 'starting', 'running', 'queued', 'waiting'].includes(status)) {
    return '执行中';
  }
  return undefined;
}

const priority = {
  需要你回答: 0,
  执行环境受阻: 1,
  等你确认: 1,
  待复核: 1,
  没有完成: 2,
  已停止: 2,
  等待执行端: 2,
  正在做: 3,
  未开始: 4,
  讨论中: 4,
  已完成: 5,
};

const labels = {
  running: '正在做',
  waiting_input: '需要你回答',
  review: '等你确认',
  failed: '没有完成',
  stopped: '已停止',
} as const;

function hasPendingCommandNewerThanCandidate(
  detail?: CollabTopicDetail,
  kinds: string[] = ['continue', 'start', 'reply'],
): boolean {
  const cand = detail?.deliverySheet?.currentCandidate;
  const hasDeliveredCand = Boolean(cand && detail?.deliverySheet?.deliveryStage !== 'returned');
  const candRound = cand?.round ?? 0;
  const candTime = cand?.createdAt ? Date.parse(cand.createdAt) : NaN;
  const pendingCmds = (detail?.commands ?? []).filter(
    (c) => (c.status === 'queued' || c.status === 'claimed') && kinds.includes(c.kind),
  );
  return pendingCmds.some((c) => {
    if (c.kind === 'reply') return true;
    if (!hasDeliveredCand) return true;
    const cmdRound = c.round ?? c.targetRound ?? 0;
    if (candRound > 0 && cmdRound > 0) {
      if (cmdRound > candRound) return true;
      if (cmdRound < candRound) return false;
      // Same round: only treat as newer if created strictly after the candidate (e.g. follow-up before round increment).
      const cmdTime = c.createdAt ? Date.parse(c.createdAt) : NaN;
      if (Number.isFinite(candTime) && Number.isFinite(cmdTime)) {
        return cmdTime > candTime;
      }
      return false;
    }
    if (Number.isFinite(candTime) && c.createdAt) {
      const cmdTime = Date.parse(c.createdAt);
      if (Number.isFinite(cmdTime)) return cmdTime > candTime;
    }
    return false;
  });
}

export function isLatestRunSupersededByDelivery(detail?: CollabTopicDetail): boolean {
  if (
    detail?.workSummary?.state === 'env_blocked' ||
    detail?.latestRun?.status === 'env_blocked'
  ) {
    return false;
  }
  const cand = detail?.deliverySheet?.currentCandidate;
  if (!cand || detail?.deliverySheet?.deliveryStage === 'returned' || cand.verificationStatus === 'failed') {
    return false;
  }
  const latestRunRound = detail?.latestRun?.round ?? 0;
  if ((cand.round ?? 0) < latestRunRound) {
    return false;
  }
  const allQuestions = detail?.questions ?? [];
  const repliedQuestions = allQuestions.filter((q) => q.status === 'replied');
  const pendingCmds = (detail?.commands ?? []).filter(
    (c) => c.status === 'queued' || c.status === 'claimed',
  );
  const pendingReply = repliedQuestions.length > 0 || pendingCmds.some((c) => c.kind === 'reply');
  const pendingContinue = hasPendingCommandNewerThanCandidate(detail, ['continue', 'start']);
  if (pendingContinue || pendingReply) {
    return false;
  }
  return (
    detail?.deliverySheet?.deliveryStage === 'tech_ready' ||
    detail?.deliverySheet?.deliveryStage === 'business_accepted' ||
    cand.verificationStatus === 'passed' ||
    ['waiting_review', 'waiting_signoff', 'completed'].includes(detail?.workSummary?.state || '')
  );
}

export function isLoopSupersededByDelivery(
  detail?: CollabTopicDetail,
  loop?: CollabLoopState | null,
): boolean {
  if (!loop || !['queued', 'running', 'verifying'].includes(loop.status)) return false;
  const loopRound = loop.round ?? 0;
  if (hasPendingCommandNewerThanCandidate(detail, ['continue', 'start', 'reply'])) return false;
  const latestRun = detail?.latestRun;
  const latestRunRound = latestRun?.round ?? 0;
  const latestRunStatus = latestRun?.status || latestRun?.verdict || '';
  if (
    latestRun &&
    latestRunRound >= loopRound &&
    ['review', 'done', 'waiting_human', 'env_blocked', 'failed', 'cancelled'].includes(latestRunStatus)
  ) {
    return true;
  }
  const cand = detail?.deliverySheet?.currentCandidate;
  if (
    cand &&
    detail?.deliverySheet?.deliveryStage !== 'returned' &&
    (cand.round ?? 0) >= loopRound &&
    !(latestRun && latestRunRound > (cand.round ?? 0) && ['queued', 'queued_for_device', 'running', 'verifying', 'env_blocked'].includes(latestRunStatus))
  ) {
    return true;
  }
  const wsState = detail?.workSummary?.state || '';
  if (
    ['waiting_review', 'waiting_signoff', 'completed', 'needs_reply', 'env_blocked', 'failed'].includes(wsState) &&
    (detail?.workSummary?.round ?? 0) >= loopRound
  ) {
    return true;
  }
  return false;
}

export function taskPresentation(
  topic: CollabTopic,
  detail?: CollabTopicDetail,
  thread?: StudioThreadShell | null,
  pty?: CompanionPtySession,
  loop?: CollabLoopState | null,
) {
  const live = runLabel(thread);
  const state = taskState(topic, detail, live);
  const outcome = latestOutcome(detail);
  const time = outcome ? Date.parse(outcome.createdAt) : -Infinity;
  const { dispatch, decision } = taskTimeline(topic, detail?.entries ?? []);
  const allQuestions = detail?.questions ?? [];
  const openQuestions = allQuestions.filter((q) => !q.status || q.status === 'open');
  const repliedQuestions = allQuestions.filter((q) => q.status === 'replied');
  const pendingCmds = (detail?.commands ?? []).filter(
    (c) => c.status === 'queued' || c.status === 'claimed',
  );
  const pendingReply = repliedQuestions.length > 0 || pendingCmds.some((c) => c.kind === 'reply');
  const pendingContinue = hasPendingCommandNewerThanCandidate(detail, ['continue', 'start']);
  const loopSuperseded = isLoopSupersededByDelivery(detail, loop);
  const deliveredCand = detail?.deliverySheet?.currentCandidate;
  const ptySupersededByDelivery = Boolean(
    pty?.state === 'working' &&
      loopSuperseded &&
      deliveredCand &&
      detail?.deliverySheet?.deliveryStage !== 'returned' &&
      (!deliveredCand.createdAt || !pty.startedAt || Date.parse(pty.startedAt) <= Date.parse(deliveredCand.createdAt)),
  );
  const latestRunStatus = detail?.latestRun?.status || detail?.latestRun?.verdict || '';
  const formalReview =
    detail?.deliverySheet?.formalReview ??
    detail?.formalReview ??
    detail?.workSummary?.review ??
    detail?.workSummary?.formalReview ??
    null;

  const latestRunRound = detail?.latestRun?.round ?? 0;
  const loopRound = loop?.round ?? 0;
  const authoritativeRunTerminated = Boolean(
    detail?.latestRun &&
      latestRunRound >= loopRound &&
      ['failed', 'cancelled'].includes(latestRunStatus),
  );
  const ptyTimestamp = pty
    ? Math.max(Date.parse(pty.lastOutputAt ?? '') || 0, Date.parse(pty.startedAt) || 0)
    : 0;
  const latestRunTimestamp = detail?.latestRun
    ? Math.max(
        Date.parse(detail.latestRun.updatedAt ?? '') || 0,
        Date.parse(detail.latestRun.createdAt ?? '') || 0,
      )
    : 0;
  const loopTimestamp = loop ? Date.parse(loop.updatedAt ?? '') || 0 : 0;
  const ptyExitedAndLatest = Boolean(
    pty &&
      pty.state === 'exited' &&
      !(loop && ['queued', 'running', 'verifying'].includes(loop.status) && loopTimestamp > ptyTimestamp) &&
      !(['queued', 'running', 'verifying'].includes(latestRunStatus) && latestRunTimestamp > ptyTimestamp) &&
      (ptyTimestamp >= time || time === -Infinity),
  );

  function derive(): keyof typeof priority {
    if (pty?.state === 'needs_input' || live === '需要你回答' || openQuestions.length > 0) {
      return '需要你回答';
    }
    if (pendingReply) return '等待执行端';
    if (
      detail?.workSummary?.state === 'env_blocked' ||
      (latestRunStatus === 'env_blocked' && !pendingContinue)
    ) {
      return '执行环境受阻';
    }
    if (authoritativeRunTerminated) {
      return latestRunStatus === 'cancelled' ? '已停止' : '没有完成';
    }
    if (
      (pty?.state === 'working' && !ptySupersededByDelivery) ||
      live === '执行中' ||
      (loop &&
        ['queued', 'running', 'verifying'].includes(loop.status) &&
        !loopSuperseded)
    ) {
      return '正在做';
    }
    if (pendingContinue) return '等待执行端';
    if (latestRunStatus === 'queued_for_device') return '等待执行端';
    if (
      state === '已交付' ||
      state === '已结项' ||
      detail?.deliverySheet?.deliveryStage === 'business_accepted' ||
      detail?.deliverySheet?.currentCandidate?.latestStage === 'business_accepted'
    ) {
      return '已完成';
    }
    if (ptyExitedAndLatest && pty?.exitCode) {
      return '没有完成';
    }
    if (
      (loop?.status === 'waiting_human' || latestRunStatus === 'waiting_human') &&
      !(
        outcome?.source === 'loop' &&
        (!loop || outcome.runId === loop.id) &&
        outcome.status === 'review' &&
        !loop?.lastError
      )
    ) {
      return '需要你回答';
    }
    if (ptyExitedAndLatest && pty) {
      return pty.exitCode ? '没有完成' : '已停止';
    }
    const latestRunSupersededByDelivery = isLatestRunSupersededByDelivery(detail);
    if (['queued', 'running', 'verifying'].includes(latestRunStatus) && !latestRunSupersededByDelivery) {
      return '正在做';
    }
    if (live === '没有完成' || live === '已停止') return live;
    if (state === '待修改' && outcome?.status !== 'waiting_input') return '没有完成';
    if (loop && Date.parse(loop.updatedAt ?? '') > time) {
      if (loop.status === 'failed') return '没有完成';
      if (loop.status === 'cancelled') return '已停止';
    }
    if (pty && Date.parse(pty.startedAt) > time) return pty.exitCode ? '没有完成' : '已停止';
    if (
      detail?.deliverySheet?.currentCandidate &&
      detail.deliverySheet.deliveryStage !== 'returned' &&
      formalReview?.required &&
      !formalReview.valid
    ) {
      return '待复核';
    }
    if (outcome && time > Math.max(dispatch, decision) && state !== '有分歧') {
      return labels[outcome.status];
    }
    const hasCurrentCandidate = Boolean(detail?.deliverySheet?.currentCandidate);
    const topicStage = (topic.deliveryStage ?? '').toLowerCase();
    const sheetStage = detail?.deliverySheet?.deliveryStage ?? '';
    if (
      !hasCurrentCandidate &&
      (topicStage === 'running' ||
        topicStage === 'verifying' ||
        (!topicStage && sheetStage === 'in_verification'))
    ) {
      return '正在做';
    }
    if (state === '待验收' || detail?.deliverySheet?.deliveryStage === 'tech_ready') {
      return '等你确认';
    }
    if (state === '有分歧' || detail?.entries.length) return '讨论中';
    return '未开始';
  }

  const label = derive();
  const ptyNeedsInput = pty?.state === 'needs_input';
  const serverConfirmedNeedsReply =
    openQuestions.length > 0 || detail?.workSummary?.state === 'needs_reply';
  // P2 (slowreply): When a local loop enters waiting_human before the server's needs_reply detail
  // arrives, NEVER combine the stale "running" workSummary.nextActor (executor) with "等...回答"
  // or render "去回答". Show "正在确认答复人" until openQuestions / needs_reply detail loads.
  const replyAssigneePending = Boolean(
    label === '需要你回答' && !ptyNeedsInput && !serverConfirmedNeedsReply,
  );
  // P1 (teamcache, owndirect, teamself, teamonce): When deliverySheet has already landed V1+
  // OR formalReview has already been approved while detail.workSummary is still cached at an
  // earlier phase (running/queued/waiting_review), workSummary.nextActor and workSummary.forMe
  // belong to the OLD phase, NOT the newly active review/signoff phase!
  const wsState = detail?.workSummary?.state || '';
  const sheetFormalApproved = Boolean(
    detail?.deliverySheet?.formalReview?.valid &&
      detail?.deliverySheet?.formalReview?.status === 'approved',
  );
  const detailBehindDelivery = Boolean(
    (isLatestRunSupersededByDelivery(detail) &&
      ['running', 'queued', 'queued_for_device', 'waiting_takeover', ''].includes(wsState)) ||
      (wsState === 'waiting_review' && sheetFormalApproved) ||
      (detail?.deliverySheet?.deliveryStage === 'business_accepted' && wsState !== 'completed'),
  );
  const viewerUID = detail?.deliverySheet?.viewerUserId || 0;
  const viewerName = (detail?.deliverySheet?.viewerName || '').trim();
  const assigneeUID =
    detail?.deliverySheet?.topic?.assigneeUserId ||
    detail?.topic?.assigneeUserId ||
    topic.assigneeUserId ||
    detail?.workSummary?.assigneeUserId ||
    0;
  const assigneeName = (
    detail?.deliverySheet?.topic?.assigneeName ||
    detail?.topic?.assigneeName ||
    topic.assigneeName ||
    detail?.workSummary?.assigneeName ||
    ''
  ).trim();
  const authReviewerUID =
    formalReview?.reviewerUserId ||
    detail?.deliverySheet?.topic?.reviewerUserId ||
    detail?.topic?.reviewerUserId ||
    topic.reviewerUserId ||
    detail?.workSummary?.reviewerUserId ||
    0;
  const authReviewerName = (
    formalReview?.reviewerName ||
    detail?.deliverySheet?.topic?.reviewerName ||
    detail?.topic?.reviewerName ||
    topic.reviewerName ||
    detail?.workSummary?.reviewerName ||
    ''
  ).trim();
  const authSignerUID =
    detail?.deliverySheet?.topic?.signerUserId ||
    detail?.topic?.signerUserId ||
    topic.signerUserId ||
    detail?.workSummary?.signerUserId ||
    0;
  const authSignerName = (
    detail?.deliverySheet?.topic?.signerName ||
    detail?.topic?.signerName ||
    topic.signerName ||
    detail?.workSummary?.signerName ||
    detail?.deliverySheet?.topic?.createdBy ||
    topic.createdBy ||
    ''
  ).trim();

  let nextActor = (detail?.workSummary?.nextActor || '').trim();
  let forMe = replyAssigneePending
    ? false
    : ptyNeedsInput
      ? true
      : detail?.workSummary?.forMe !== false;
  let deliveryRolePending = false;

  if (detailBehindDelivery) {
    if (label === '待复核') {
      nextActor = authReviewerName;
      if (!authReviewerName) {
        forMe = false;
        deliveryRolePending = true;
      } else if (viewerUID > 0 && authReviewerUID > 0) {
        forMe = viewerUID === authReviewerUID;
      } else if (viewerName) {
        forMe = viewerName === authReviewerName;
      } else {
        forMe = false;
      }
    } else if (label === '等你确认') {
      nextActor = authSignerName;
      if (viewerUID > 0 && authSignerUID > 0) {
        forMe = viewerUID === authSignerUID;
      } else if (viewerName && authSignerName) {
        forMe = viewerName === authSignerName;
      } else if (authSignerUID > 0 && assigneeUID > 0 && authSignerUID === assigneeUID) {
        forMe = true;
      } else if (authSignerName && assigneeName && authSignerName === assigneeName) {
        forMe = true;
      } else if (!authSignerName) {
        forMe = false;
        deliveryRolePending = true;
      } else {
        forMe = false;
      }
    }
  }

  const forOther = !forMe && Boolean(nextActor);
  const displayLabel =
    label === '执行环境受阻' || wsState === 'env_blocked'
      ? forMe
        ? '执行环境受阻'
        : nextActor
          ? `等${nextActor}处理`
          : '执行环境受阻'
      : replyAssigneePending
        ? '正在确认答复人'
        : deliveryRolePending
          ? label === '待复核'
            ? '正在确认复核人'
            : '确认交付状态中'
          : forOther
            ? label === '等你确认'
              ? `等${nextActor}确认`
              : label === '需要你回答'
                ? `等${nextActor}回答`
                : label === '待复核'
                  ? `等${nextActor}复核`
                  : label
            : label;
  const tone =
    label === '执行环境受阻' || wsState === 'env_blocked'
      ? 'blocked'
      : label === '正在做'
        ? 'running'
        : label === '已完成'
          ? 'done'
          : label === '没有完成'
            ? 'blocked'
            : priority[label] < 2 || label === '等待执行端'
              ? 'review'
              : 'idle';
  return {
    label,
    displayLabel,
    forMe,
    replyAssigneePending,
    priority: priority[label],
    tone,
    outcome,
    openQuestions,
    repliedQuestions,
    pendingCmds,
    pendingReply,
    pendingContinue,
  };
}
