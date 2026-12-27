import type { CollabTopic, CollabTopicDetail, WorkRequestInput, webuddyCompanionApi } from '../client.ts';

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

export type DispatchIntentMode =
  | 'auto_duty'
  | 'assignee'
  | 'team_open'
  | 'local'
  | 'discussion';

export interface DispatchDeviceCandidate {
  id: string;
  name: string;
  label: string;
  status: 'online' | 'offline' | 'busy';
  role: 'local' | 'hub' | 'runner' | 'companion';
  cliToolId?: string;
  model?: string;
}

export interface DispatchPlanInput {
  intent?: 'ai' | 'team';
  dispatchMode?: DispatchIntentMode;
  projectId?: string;
  text: string;
  title?: string;
  target?: string | null;
  assigneeUserId?: number;
  assigneeName?: string;
  reviewerUserId?: number;
  signerUserId?: number;
  currentUserId?: number;
  selectedDevice?: DispatchDeviceCandidate | null;
  devices?: DispatchDeviceCandidate[];
  hasLocalWorkspace?: boolean;
  onlyLocalWorktrees?: boolean;
  offline?: boolean;
}

export interface DispatchPlan {
  mode: DispatchIntentMode;
  isDispatched: boolean;
  createWorkRequest: boolean;
  openToTeam: boolean;
  requiresLocalWorkspace: boolean;
  requiresLocalCli: boolean;
  shouldDispatchToDevice: boolean;
  targetDevice?: DispatchDeviceCandidate;
  targetDeviceOffline: boolean;
  awaitingActorLabel: string;
  blockedReason?: string;
  statusNotice: string;
}

export interface WorkRequestDraftInput {
  requestId?: string;
  projectId: string;
  repositoryId?: string;
  baseBranch?: string;
  title?: string;
  text: string;
  acceptanceCriteria?: string;
  assigneeUserId?: number;
  reviewerUserId?: number;
  signerUserId?: number;
  files?: Array<{ name?: string }>;
}

export interface CollabEnvBlockView {
  errorClass?: string;
  summary?: string;
  diagnostic?: string;
  ownerName?: string;
  ownerUserId?: number;
  deviceId?: string;
  deviceName?: string;
  tool?: string;
  canRecheck?: boolean;
  status?: string;
}

export interface CollabExecutionTargetView {
  deviceId?: string;
  deviceName?: string;
  deviceOnline?: boolean;
  tool?: string;
  model?: string;
  executionMode?: string;
  executionModeLabel?: string;
  dispatchStage?: string;
  dispatchStageLabel?: string;
  cliDetected?: boolean;
  toolInitialized?: boolean;
  modelRunning?: boolean;
  delivered?: boolean;
}

export type DeliveryNoCandidateKind =
  | 'has_candidate'
  | 'env_blocked'
  | 'waiting_takeover'
  | 'queued_for_device'
  | 'running'
  | 'syncing_delivery'
  | 'needs_reply'
  | 'discussion';

export interface DeliverySheetPhase {
  kind: DeliveryNoCandidateKind;
  summaryBadge: string;
  headline: string;
  description: string;
  responsibleActor: string;
  executionModeLabel: string;
  showManualRegister: boolean;
  autoOpen: boolean;
  stages: {
    deviceOnline: boolean;
    cliDetected: boolean;
    toolInitialized: boolean;
    modelRunning: boolean;
    delivered: boolean;
  };
  envBlock?: {
    errorClass: string;
    summary: string;
    diagnostic: string;
    ownerName: string;
    deviceId: string;
    deviceName: string;
    tool: string;
    canRecheck: boolean;
    retryAttempt: number;
  };
  deliveryVersionLabel: string;
  retryAttempt: number;
}

interface ExtendedWorkSummary {
  state?: string;
  stateLabel?: string;
  headline?: string;
  nextActor?: string;
  assigneeUserId?: number;
  assigneeName?: string;
  reviewerUserId?: number;
  reviewerName?: string;
  signerUserId?: number;
  signerName?: string;
  forMe?: boolean;
  allowedActions?: string[];
  round?: number;
  retryAttempt?: number;
  envBlock?: CollabEnvBlockView | null;
  executionTarget?: CollabExecutionTargetView | null;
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
 * P0-2: Recipient-first dispatch planner.
 * Never checks initiator's local repo or local CLI unless the user explicitly chooses
 * local execution on this machine. Keeps all 3 team dispatch intents (`auto_duty`,
 * `assignee`, `team_open`) cleanly separated from plain discussion and local execution.
 */
export function resolveDispatchPlan(input: DispatchPlanInput): DispatchPlan {
  const projectId = (input.projectId ?? '').trim();
  const hasAnyRole = Boolean(
    input.assigneeUserId || input.reviewerUserId || input.signerUserId,
  );
  const assignedToColleague = Boolean(
    input.assigneeUserId &&
      (!input.currentUserId || input.assigneeUserId !== input.currentUserId),
  );
  const devices = input.devices ?? [];
  const selected = input.selectedDevice ?? undefined;
  const selectedRemote = selected && selected.role !== 'local' ? selected : undefined;
  const onlineDutyDevice =
    (selectedRemote && selectedRemote.status !== 'offline' ? selectedRemote : undefined) ??
    devices.find((d) => (d.role === 'hub' || d.role === 'runner') && d.status !== 'offline');
  const assigneeLabel = (input.assigneeName ?? '').trim() || '指定执行人';

  let mode: DispatchIntentMode;
  if (input.dispatchMode) {
    mode = input.dispatchMode;
  } else if (input.intent === 'team') {
    if (input.assigneeUserId) {
      mode = 'assignee';
    } else if (hasAnyRole) {
      mode = 'team_open';
    } else {
      mode = 'discussion';
    }
  } else {
    if (selectedRemote) {
      mode = 'auto_duty';
    } else if (assignedToColleague) {
      mode = onlineDutyDevice ? 'auto_duty' : 'assignee';
    } else if (hasAnyRole && !input.assigneeUserId) {
      mode = onlineDutyDevice ? 'auto_duty' : 'team_open';
    } else {
      mode = 'local';
    }
  }

  if (mode === 'discussion') {
    return {
      mode,
      isDispatched: false,
      createWorkRequest: false,
      openToTeam: false,
      requiresLocalWorkspace: false,
      requiresLocalCli: false,
      shouldDispatchToDevice: false,
      targetDeviceOffline: false,
      awaitingActorLabel: '',
      statusNotice: '已加入讨论（未派发执行）',
    };
  }

  if (mode === 'assignee') {
    return {
      mode,
      isDispatched: true,
      createWorkRequest: Boolean(projectId),
      openToTeam: false,
      requiresLocalWorkspace: false,
      requiresLocalCli: false,
      shouldDispatchToDevice: false,
      targetDeviceOffline: false,
      awaitingActorLabel: assigneeLabel,
      ...(input.offline
        ? { blockedReason: '当前与团队服务断开，请先重连后再派发任务' }
        : {}),
      statusNotice: `任务已派发给 ${assigneeLabel}，等待 ${assigneeLabel} 接手`,
    };
  }

  if (mode === 'team_open') {
    return {
      mode,
      isDispatched: true,
      createWorkRequest: Boolean(projectId),
      openToTeam: true,
      requiresLocalWorkspace: false,
      requiresLocalCli: false,
      shouldDispatchToDevice: false,
      targetDeviceOffline: false,
      awaitingActorLabel: '项目团队成员',
      ...(input.offline
        ? { blockedReason: '当前与团队服务断开，请先重连后再发给团队' }
        : {}),
      statusNotice: '任务已发给团队，等待有权限同事接手',
    };
  }

  if (mode === 'auto_duty') {
    const chosenDuty = selectedRemote ?? onlineDutyDevice;
    const dutyOnline = Boolean(chosenDuty && chosenDuty.status !== 'offline');
    const awaiting = input.assigneeUserId
      ? assigneeLabel
      : chosenDuty?.label || '值守设备';
    return {
      mode,
      isDispatched: true,
      createWorkRequest: Boolean(projectId && (hasAnyRole || Boolean(input.dispatchMode) || Boolean(selectedRemote))),
      openToTeam: !input.assigneeUserId,
      requiresLocalWorkspace: false,
      requiresLocalCli: false,
      shouldDispatchToDevice: dutyOnline,
      ...(chosenDuty ? { targetDevice: chosenDuty } : {}),
      targetDeviceOffline: !dutyOnline,
      awaitingActorLabel: awaiting,
      ...(input.offline
        ? { blockedReason: '当前与团队服务断开，请先重连后再派发任务' }
        : {}),
      statusNotice: dutyOnline && chosenDuty
        ? `已派发至值守设备 ${chosenDuty.label}（等待接收）`
        : input.assigneeUserId
          ? `任务已保存并指定由 ${assigneeLabel} 负责，值守设备暂离线，等待设备恢复或 ${assigneeLabel} 接手（未启动）`
          : `任务已保存，等待 ${awaiting} 恢复后再执行（未启动）`,
    };
  }

  // mode === 'local': ONLY here do we check initiator's local CLI and local workspace.
  const localDevice = selected && selected.role === 'local'
    ? selected
    : devices.find((d) => d.role === 'local' && d.status !== 'offline') ?? selected;
  const localCliOnline = Boolean(localDevice && localDevice.status !== 'offline');
  let blockedReason: string | undefined;
  if (input.offline) {
    blockedReason = '当前与团队服务断开，请先连接团队后再在本机执行';
  } else if (!localCliOnline) {
    blockedReason = '本机尚未检测到可用 CLI 执行工具；请先安装，或直接改派给同事/值守设备执行';
  } else if (!input.hasLocalWorkspace) {
    blockedReason = input.onlyLocalWorktrees
      ? '当前仅有纯本地工作区，不接收团队派发；请为该项目关联本机仓库目录或新建关联项目的团队工作区'
      : '当前选择在这台电脑执行，请先为该项目关联本机仓库目录（或改派给同事/值守设备）';
  }
  return {
    mode: 'local',
    isDispatched: true,
    createWorkRequest: Boolean(projectId && hasAnyRole),
    openToTeam: !input.assigneeUserId,
    requiresLocalWorkspace: true,
    requiresLocalCli: true,
    shouldDispatchToDevice: !blockedReason,
    ...(localDevice ? { targetDevice: localDevice } : {}),
    targetDeviceOffline: !localCliOnline,
    awaitingActorLabel: localDevice?.label || '本机执行端',
    ...(blockedReason ? { blockedReason } : {}),
    statusNotice: localDevice
      ? `已派发至本机 ${localDevice.label}（等待接收）`
      : '已派发至本机执行（等待接收）',
  };
}

/**
 * P0-2: Canonical WorkRequest payload shared across all 3 intents (`auto_duty`,
 * `assignee`, `team_open`) so prompt, roles, and idempotency `requestId` stay identical.
 */
export function buildWorkRequestPayload(
  draft: WorkRequestDraftInput,
  opts: { mode: DispatchIntentMode; fallbackRequestId?: string },
): WorkRequestInput {
  const rawText = (draft.text ?? '').trim();
  const title =
    (draft.title ?? '').trim() ||
    rawText.split('\n')[0]?.trim().slice(0, 80) ||
    draft.files?.[0]?.name ||
    '新协作任务';
  const requestId = (draft.requestId ?? '').trim() || opts.fallbackRequestId;
  const openToTeam = opts.mode === 'team_open' || !draft.assigneeUserId;
  return {
    ...(requestId ? { requestId } : {}),
    projectId: draft.projectId,
    ...(draft.repositoryId ? { repositoryId: draft.repositoryId } : {}),
    ...(draft.baseBranch ? { baseBranch: draft.baseBranch } : {}),
    title,
    description: rawText,
    ...(draft.acceptanceCriteria ? { acceptanceCriteria: draft.acceptanceCriteria } : {}),
    ...(draft.assigneeUserId ? { assigneeUserId: draft.assigneeUserId } : {}),
    ...(draft.reviewerUserId ? { reviewerUserId: draft.reviewerUserId } : {}),
    ...(draft.signerUserId ? { signerUserId: draft.signerUserId } : {}),
    openToTeam,
  };
}

/**
 * P0-2 & P0-3: Honest queued vs awaiting copy.
 * Queuing a command must report 「已派发」, never falsely claiming model execution already started.
 */
export function formatDispatchStatusMessage(params: {
  mode: 'accepted_takeover' | 'dispatched';
  alreadyActive: boolean;
  deviceOnline: boolean;
  deviceLabel: string;
  awaitingActor?: string;
}): string {
  if (params.alreadyActive) {
    return '当前已有进行中的执行轮次；新决议将在下一安全阶段采纳';
  }
  const label = params.deviceLabel || '执行设备';
  const waiter = (params.awaitingActor ?? '').trim() || label;
  if (params.mode === 'accepted_takeover') {
    return params.deviceOnline
      ? `已认领并派发至 ${label}（已排队，等待执行端接收）`
      : `已认领任务，${label} 暂离线，等待恢复后自动继续（未启动）`;
  }
  return params.deviceOnline
    ? `已派发至 ${label}（等待执行端接收）`
    : `任务已保存，等待 ${waiter} 设备上线后再执行（未启动）`;
}

/**
 * P0-3 & No-candidate clarity: Separates `env_blocked`, `waiting_takeover`,
 * `queued_for_device`, `running`, `needs_reply`, `syncing_delivery`, and true `discussion`.
 */
export function deriveDeliverySheetPhase(detail: CollabTopicDetail): DeliverySheetPhase {
  const ws = (detail.workSummary ?? null) as ExtendedWorkSummary | null;
  const currentCandidate = detail.deliverySheet?.currentCandidate;
  const execTarget = ws?.executionTarget ?? null;
  const rawEnvBlock = ws?.envBlock ?? null;
  const wsState = String(ws?.state ?? '').trim().toLowerCase();
  const latestRunStatus = String(detail.latestRun?.status ?? '').trim().toLowerCase();
  const allowedActions = Array.isArray(ws?.allowedActions) ? ws!.allowedActions : [];
  const reviewerId = ws?.reviewerUserId || detail.topic.reviewerUserId || 0;
  const viewerId = detail.deliverySheet?.viewerUserId || 0;
  const assigneeId = ws?.assigneeUserId || detail.topic.assigneeUserId || 0;
  const signerId = ws?.signerUserId || detail.topic.signerUserId || 0;
  const isReviewerOnly =
    Boolean(reviewerId && viewerId && reviewerId === viewerId && viewerId !== assigneeId && viewerId !== signerId);
  const responsibleActor =
    (ws?.assigneeName || detail.topic.assigneeName || detail.takeoverRequest?.assigneeName || ws?.nextActor || '').trim() ||
    '项目值班人';
  const reviewerName = (ws?.reviewerName || detail.topic.reviewerName || '').trim();
  const executionModeLabel =
    (execTarget?.executionModeLabel ?? '').trim() ||
    (detail.topic.executorDeviceName ? `由 ${detail.topic.executorDeviceName} 执行` : '');
  const retryAttempt = Math.max(
    0,
    Number(ws?.retryAttempt || detail.latestRun?.attempt || 0),
  );
  const deliveryVersionLabel = currentCandidate?.versionLabel || '';

  const isEnvBlocked =
    wsState === 'env_blocked' ||
    latestRunStatus === 'env_blocked' ||
    Boolean(rawEnvBlock && rawEnvBlock.status !== 'resolved');

  if (isEnvBlocked) {
    const ownerName =
      (rawEnvBlock?.ownerName || ws?.nextActor || responsibleActor || '执行人').trim();
    const canRecheck = Boolean(
      rawEnvBlock?.canRecheck ||
        (ws?.forMe && allowedActions.includes('recheck_env')),
    );
    const errorClass = (rawEnvBlock?.errorClass || 'tool_init_failed').trim();
    const diagnostic = (rawEnvBlock?.diagnostic || detail.latestRun?.lastError || '').trim();
    const defaultBizHeadline = `${ownerName}的电脑暂时无法启动任务，等${ownerName}处理`;
    const summaryText = canRecheck
      ? (rawEnvBlock?.summary || '本机执行环境初始化受阻，任务尚未进入模型执行。修复后点击「重新检查并继续」。')
      : defaultBizHeadline;
    return {
      kind: 'env_blocked',
      summaryBadge: '环境受阻',
      headline: canRecheck
        ? '本机执行环境受阻，排查恢复后可继续原任务'
        : (ws?.headline && ws.headline.includes('无法启动') ? ws.headline : defaultBizHeadline),
      description: canRecheck
        ? summaryText
        : isReviewerOnly
          ? `当前由 ${ownerName} 排查执行环境故障，恢复并产出交付候选后会自动通知你复核。`
          : `属于执行端环境故障，无需修改业务目标；${ownerName} 修复后将自动恢复原任务。`,
      responsibleActor: ownerName,
      executionModeLabel: executionModeLabel || `${ownerName}执行设备`,
      showManualRegister: false,
      autoOpen: true,
      stages: {
        deviceOnline: execTarget?.deviceOnline ?? true,
        cliDetected: execTarget?.cliDetected ?? errorClass !== 'missing_tool',
        toolInitialized: false,
        modelRunning: false,
        delivered: Boolean(currentCandidate),
      },
      envBlock: {
        errorClass,
        summary: summaryText,
        diagnostic,
        ownerName,
        deviceId: (rawEnvBlock?.deviceId || execTarget?.deviceId || detail.topic.executorDeviceId || '').trim(),
        deviceName: (rawEnvBlock?.deviceName || execTarget?.deviceName || detail.topic.executorDeviceName || '').trim(),
        tool: (rawEnvBlock?.tool || execTarget?.tool || detail.topic.executorTool || 'codex').trim(),
        canRecheck,
        retryAttempt,
      },
      deliveryVersionLabel,
      retryAttempt,
    };
  }

  if (currentCandidate) {
    return {
      kind: 'has_candidate',
      summaryBadge: currentCandidate.versionLabel || '已交付',
      headline: `当前候选 ${currentCandidate.versionLabel}`,
      description: currentCandidate.evidenceSummary || '',
      responsibleActor,
      executionModeLabel,
      showManualRegister: !isReviewerOnly,
      autoOpen: false,
      stages: {
        deviceOnline: execTarget?.deviceOnline ?? true,
        cliDetected: execTarget?.cliDetected ?? true,
        toolInitialized: execTarget?.toolInitialized ?? true,
        modelRunning: false,
        delivered: true,
      },
      deliveryVersionLabel,
      retryAttempt,
    };
  }

  const hasOpenTakeover =
    wsState === 'waiting_takeover' || detail.takeoverRequest?.status === 'open';
  if (hasOpenTakeover) {
    return {
      kind: 'waiting_takeover',
      summaryBadge: '待接手',
      headline: `等待 ${responsibleActor} 接手`,
      description: isReviewerOnly
        ? `当前由 ${responsibleActor} 负责接手执行，生成交付候选后会自动通知你复核。`
        : `任务已派发给 ${responsibleActor}，尚未在执行设备开始执行。`,
      responsibleActor,
      executionModeLabel: executionModeLabel || `等待 ${responsibleActor} 接手`,
      showManualRegister: false,
      autoOpen: false,
      stages: {
        deviceOnline: Boolean(execTarget?.deviceOnline),
        cliDetected: Boolean(execTarget?.cliDetected),
        toolInitialized: false,
        modelRunning: false,
        delivered: false,
      },
      deliveryVersionLabel: '',
      retryAttempt,
    };
  }

  const hasQueuedCmd = (detail.commands ?? []).some(
    (c) => (c.kind === 'start' || c.kind === 'continue') && c.status === 'queued',
  );
  if (wsState === 'queued_for_device' || (hasQueuedCmd && latestRunStatus !== 'running')) {
    const devOnline = execTarget?.deviceOnline ?? true;
    const devName = (execTarget?.deviceName || detail.topic.executorDeviceName || responsibleActor).trim();
    return {
      kind: 'queued_for_device',
      summaryBadge: devOnline ? '已派发' : '待设备就绪',
      headline: devOnline
        ? `已派发至 ${devName}，等待执行端接收`
        : `已派发，等待 ${devName} 上线后开始`,
      description: isReviewerOnly
        ? `已派发给 ${responsibleActor}（${devName}），交付候选生成后会自动通知你复核。`
        : `执行指令已排队，尚未进入模型执行${reviewerName ? `；交付后将通知 ${reviewerName} 复核` : ''}。`,
      responsibleActor,
      executionModeLabel: executionModeLabel || (devOnline ? `已派发 · ${devName}` : `等待设备 · ${devName}`),
      showManualRegister: false,
      autoOpen: false,
      stages: {
        deviceOnline: devOnline,
        cliDetected: execTarget?.cliDetected ?? devOnline,
        toolInitialized: Boolean(execTarget?.toolInitialized),
        modelRunning: false,
        delivered: false,
      },
      deliveryVersionLabel: '',
      retryAttempt,
    };
  }

  const hasOpenQuestion = (detail.questions ?? []).some((q) => q.status === 'open');
  if (wsState === 'needs_reply' || hasOpenQuestion) {
    const waiter = (ws?.nextActor || detail.questions?.find((q) => q.status === 'open')?.assignee || '发起人').trim();
    return {
      kind: 'needs_reply',
      summaryBadge: '待确认',
      headline: `等待 ${waiter} 确认业务问题`,
      description: isReviewerOnly
        ? `当前等待 ${waiter} 确认业务问题，恢复执行并产出交付候选后会自动通知你复核。`
        : `收到 ${waiter} 的答复后将自动继续原任务并生成交付候选。`,
      responsibleActor,
      executionModeLabel,
      showManualRegister: false,
      autoOpen: false,
      stages: {
        deviceOnline: execTarget?.deviceOnline ?? true,
        cliDetected: execTarget?.cliDetected ?? true,
        toolInitialized: execTarget?.toolInitialized ?? true,
        modelRunning: false,
        delivered: false,
      },
      deliveryVersionLabel: '',
      retryAttempt,
    };
  }

  if (wsState === 'running' || latestRunStatus === 'running') {
    return {
      kind: 'running',
      summaryBadge: '执行中',
      headline: `${responsibleActor} 正在处理中`,
      description: isReviewerOnly
        ? `当前由 ${responsibleActor} 执行中，生成交付候选后会自动通知你复核。`
        : '执行端已进入模型执行，完成后会自动生成交付候选。',
      responsibleActor,
      executionModeLabel: executionModeLabel || `${responsibleActor}执行中`,
      showManualRegister: false,
      autoOpen: false,
      stages: {
        deviceOnline: execTarget?.deviceOnline ?? true,
        cliDetected: execTarget?.cliDetected ?? true,
        toolInitialized: execTarget?.toolInitialized ?? true,
        modelRunning: true,
        delivered: false,
      },
      deliveryVersionLabel: '',
      retryAttempt,
    };
  }

  if (
    latestRunStatus === 'review' ||
    latestRunStatus === 'done' ||
    wsState === 'waiting_review' ||
    wsState === 'waiting_signoff'
  ) {
    return {
      kind: 'syncing_delivery',
      summaryBadge: '交付待同步',
      headline: '执行已完成，交付候选待同步',
      description: isReviewerOnly
        ? `已由 ${responsibleActor} 完成执行，交付候选同步完成后会自动通知你复核。`
        : '正在同步最新交付候选与验收记录，请稍候刷新。',
      responsibleActor,
      executionModeLabel,
      showManualRegister: false,
      autoOpen: false,
      stages: {
        deviceOnline: true,
        cliDetected: true,
        toolInitialized: true,
        modelRunning: false,
        delivered: false,
      },
      deliveryVersionLabel: '',
      retryAttempt,
    };
  }

  const hasTaskAssignment = Boolean(
    detail.topic.assigneeUserId ||
      detail.topic.reviewerUserId ||
      detail.topic.signerUserId ||
      detail.topic.linkedIssueId ||
      detail.topic.executorDeviceId,
  );
  if (hasTaskAssignment) {
    return {
      kind: 'waiting_takeover',
      summaryBadge: '待接手',
      headline: `等待 ${responsibleActor} 接手任务`,
      description: isReviewerOnly
        ? `当前由 ${responsibleActor} 负责处理，生成交付候选后会自动通知你复核。`
        : `任务已分配给 ${responsibleActor}，尚未开始执行。`,
      responsibleActor,
      executionModeLabel,
      showManualRegister: false,
      autoOpen: false,
      stages: {
        deviceOnline: Boolean(execTarget?.deviceOnline),
        cliDetected: Boolean(execTarget?.cliDetected),
        toolInitialized: false,
        modelRunning: false,
        delivered: false,
      },
      deliveryVersionLabel: '',
      retryAttempt,
    };
  }

  return {
    kind: 'discussion',
    summaryBadge: '讨论议题',
    headline: '讨论议题（尚未派发执行）',
    description: '纯讨论内容不会自动触发执行；如需推进请先派发给同事或值守设备。',
    responsibleActor: '',
    executionModeLabel: '讨论议题',
    showManualRegister: !isReviewerOnly,
    autoOpen: false,
    stages: {
      deviceOnline: false,
      cliDetected: false,
      toolInitialized: false,
      modelRunning: false,
      delivered: false,
    },
    deliveryVersionLabel: '',
    retryAttempt,
  };
}

/**
 * P0-3: Executor-side 「重新检查并继续」 recovery helper.
 * Sends `intent: 'env_recheck'` to POST /api/collab/topics/:id/dispatch without consuming
 * a new budget round, then nudges local command poll immediately.
 */
export async function recheckCollabTopicEnv(params: {
  base: string;
  topic: CollabTopic;
  deviceId?: string;
  tool?: string;
  requestId: string;
  api: Pick<UnifiedTakeoverApi, 'dispatchCollabTopic' | 'pollCollabCommands'>;
}) {
  const { base, topic, deviceId, tool, requestId, api } = params;
  const payload = {
    intent: 'env_recheck',
    requestId,
    ...(deviceId ? { deviceId } : {}),
    ...(tool ? { tool } : {}),
    ...(topic.repositoryId ? { repositoryId: topic.repositoryId } : {}),
    ...(topic.boundWorkspaceId ? { boundWorkspaceId: topic.boundWorkspaceId } : {}),
    ...(topic.baseBranch ? { baseBranch: topic.baseBranch } : {}),
    ...(topic.headCommitSha ? { headCommitSha: topic.headCommitSha } : {}),
    ...(topic.updatedAt ? { expectedUpdatedAt: topic.updatedAt } : {}),
    ...(topic.contextVersion ? { expectedContextVersion: topic.contextVersion } : {}),
  } as Parameters<typeof api.dispatchCollabTopic>[2];
  const res = await api.dispatchCollabTopic(base, topic.id, payload);
  void api.pollCollabCommands(base).catch(() => {});
  return res;
}

const UNCLAIMED_OR_TERMINAL_WS_STATES = new Set([
  'waiting_takeover',
  'draft',
  'open',
  'failed',
  'env_blocked',
  'cancelled',
]);

const TERMINAL_UNCLAIMED_STATUSES = new Set(['failed', 'env_blocked', 'cancelled']);

/**
 * Authoritative check for whether a server team topic has already been claimed/started.
 * Replaces legacy comment-only checks so Canvas, Board, and Inbox share one lifecycle.
 * Terminal failure / env_blocked / cancelled states NEVER count as claimed/accepted.
 */
export function isTopicClaimedOnServer(
  topic: CollabTopic,
  detail?: CollabTopicDetail,
): boolean {
  if (topic.status === 'resolved') return true;
  const ws = (detail?.workSummary?.state ?? topic.workSummary?.state ?? '').trim().toLowerCase();
  const latestRunStatus = (detail?.latestRun?.status ?? '').trim().toLowerCase();
  if (ws && TERMINAL_UNCLAIMED_STATUSES.has(ws)) return false;
  if (latestRunStatus && TERMINAL_UNCLAIMED_STATUSES.has(latestRunStatus)) return false;
  if (detail?.takeoverRequest?.status === 'accepted') return true;
  if (detail?.latestRun && !TERMINAL_UNCLAIMED_STATUSES.has(latestRunStatus)) return true;
  if (topic.executorDeviceId && !UNCLAIMED_OR_TERMINAL_WS_STATES.has(ws)) return true;
  if (ws && !UNCLAIMED_OR_TERMINAL_WS_STATES.has(ws)) {
    return true;
  }
  return false;
}

export interface HandoffWidgetState {
  kind:
    | 'business_accepted'
    | 'env_blocked'
    | 'failed'
    | 'cancelled'
    | 'accepted'
    | 'disputed'
    | 'pending';
  title: string;
  badge: string;
  tone: 'done' | 'urgent' | 'warn' | 'active';
  canvasTone: 'done' | 'urgent' | 'active' | 'draft';
  icon: 'check' | 'warning' | 'package';
  headline: string;
}

/**
 * WB-02: Derive truthful handoff card/widget state from authoritative workSummary / latestRun.
 * Ensures failed, env_blocked, and cancelled topics NEVER display green 「已接手」.
 */
export function deriveHandoffWidgetState(
  topic: CollabTopic,
  detail?: CollabTopicDetail | null,
  opts?: { hasOpenObjections?: boolean; hasAcceptEntry?: boolean },
): HandoffWidgetState {
  if (topic.status === 'resolved') {
    const ver = detail?.deliverySheet?.currentCandidate?.versionLabel;
    return {
      kind: 'business_accepted',
      title: '已验收交付',
      badge: '已验收',
      tone: 'done',
      canvasTone: 'done',
      icon: 'check',
      headline: `已完成业务验收${ver ? ` · ${ver}` : ''}`,
    };
  }
  const ws = (detail?.workSummary?.state ?? topic.workSummary?.state ?? '').trim().toLowerCase();
  const latestRunStatus = (detail?.latestRun?.status ?? '').trim().toLowerCase();
  const loopStatus = (detail?.loop?.status ?? '').trim().toLowerCase();
  const wsHeadline = (detail?.workSummary?.headline ?? topic.workSummary?.headline ?? '').trim();
  const runError = (detail?.latestRun?.lastError ?? detail?.loop?.lastError ?? '').trim();
  const activeWs = [
    'running',
    'queued',
    'queued_for_device',
    'verifying',
    'waiting_review',
    'waiting_signoff',
    'completed',
    'done',
  ].includes(ws);

  if (ws === 'env_blocked' || latestRunStatus === 'env_blocked') {
    return {
      kind: 'env_blocked',
      title: '执行环境受阻',
      badge: '执行环境受阻',
      tone: 'urgent',
      canvasTone: 'urgent',
      icon: 'warning',
      headline: wsHeadline || runError || '执行环境受阻，排查恢复后可继续原任务',
    };
  }
  if (ws === 'failed' || latestRunStatus === 'failed' || (loopStatus === 'failed' && !activeWs)) {
    return {
      kind: 'failed',
      title: '没有完成',
      badge: '没有完成',
      tone: 'urgent',
      canvasTone: 'urgent',
      icon: 'warning',
      headline: wsHeadline || runError || '上次执行未能完成，请查看详情后重试',
    };
  }
  if (
    ws === 'cancelled' ||
    latestRunStatus === 'cancelled' ||
    (loopStatus === 'cancelled' && !activeWs)
  ) {
    return {
      kind: 'cancelled',
      title: '已停止',
      badge: '已停止',
      tone: 'warn',
      canvasTone: 'draft',
      icon: 'warning',
      headline: wsHeadline || runError || '本次执行已停止',
    };
  }
  if (isTopicClaimedOnServer(topic, detail ?? undefined) || opts?.hasAcceptEntry) {
    return {
      kind: 'accepted',
      title: '已接手',
      badge: '已接手',
      tone: 'done',
      canvasTone: 'done',
      icon: 'check',
      headline: wsHeadline || '',
    };
  }
  if (opts?.hasOpenObjections) {
    return {
      kind: 'disputed',
      title: '待拍板交接',
      badge: '有分歧',
      tone: 'urgent',
      canvasTone: 'urgent',
      icon: 'package',
      headline: '',
    };
  }
  return {
    kind: 'pending',
    title: '待接手任务',
    badge: '待接手',
    tone: 'active',
    canvasTone: 'done',
    icon: 'package',
    headline: '',
  };
}

function normalizeRetryToolHint(raw: string): string {
  const s = raw.trim().toLowerCase();
  if (!s) return '';
  if (s.includes('codex')) return 'codex';
  if (s.includes('claude')) return 'claude';
  if (s.includes('gemini')) return 'gemini';
  if (s.includes('kimi')) return 'kimi';
  if (s.includes('opencode')) return 'opencode';
  if (s.includes('cursor')) return 'cursor-agent';
  return s;
}

/**
 * WB-05: Resolve which execution device should be used when retrying a topic.
 * - If the user explicitly selected an override device on the retry UI, honor it.
 * - Otherwise prefer the topic's prior CLI tool (`topic.executorTool || detail?.latestRun?.builderModel`)
 *   when that tool is available online in `devices`, instead of silently reverting to `currentDevice`
 *   (e.g. `Claude Code` when the topic was previously run on `Codex CLI`).
 * - Falls back to `currentDevice` when no prior tool hint matches an online device.
 */
export function resolveRetryDevice<T extends DispatchDeviceCandidate>(
  topic: Pick<CollabTopic, 'executorTool' | 'executorDeviceId'> | null | undefined,
  detail: Pick<CollabTopicDetail, 'latestRun' | 'loop' | 'workSummary'> | null | undefined,
  devices: ReadonlyArray<T>,
  currentDevice: T,
  explicitOverrideId?: string | null,
): T {
  const override = (explicitOverrideId ?? '').trim();
  if (override) {
    const chosen = devices.find((d) => d.id === override && d.status !== 'offline');
    if (chosen) return chosen;
  }
  const ws = detail?.workSummary as ExtendedWorkSummary | null | undefined;
  const rawTool = (
    topic?.executorTool ||
    detail?.latestRun?.builderModel ||
    detail?.loop?.tool ||
    ws?.envBlock?.tool ||
    ws?.executionTarget?.tool ||
    ''
  ).trim();
  const toolKey = normalizeRetryToolHint(rawTool);
  if (toolKey) {
    const exactLocalId = `local-agent:cli:${toolKey}`;
    const online = devices.filter((d) => d.status !== 'offline');
    const byLocalId = online.find((d) => d.id.toLowerCase() === exactLocalId);
    if (byLocalId) return byLocalId;
    const byCliTool = online.find(
      (d) => d.role === 'local' && normalizeRetryToolHint(d.cliToolId || '') === toolKey,
    );
    if (byCliTool) return byCliTool;
    const byLocalName = online.find(
      (d) =>
        d.role === 'local' &&
        normalizeRetryToolHint(`${d.id} ${d.name} ${d.label}`) === toolKey,
    );
    if (byLocalName) return byLocalName;
    const byAnyDevice = online.find(
      (d) =>
        normalizeRetryToolHint(d.cliToolId || '') === toolKey ||
        normalizeRetryToolHint(`${d.id} ${d.name} ${d.label}`) === toolKey,
    );
    if (byAnyDevice) return byAnyDevice;
  }
  return currentDevice;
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
  boundWorkspaceId?: string;
  repositoryId?: string;
  baseBranch?: string;
  tool: 'codex' | 'claude' | 'kimi';
  accept: boolean;
  requestId: string;
  api: UnifiedTakeoverApi;
}): Promise<ClaimAndDispatchResult> {
  const {
    base,
    topic,
    detail,
    targetDeviceId,
    boundWorkspaceId,
    repositoryId,
    baseBranch,
    tool,
    accept,
    requestId,
    api,
  } = params;
  const wsState = detail?.workSummary?.state ?? '';
  const hasOpenTakeover =
    detail?.takeoverRequest?.status === 'open' || wsState === 'waiting_takeover';
  const shouldAcceptTakeover = accept || hasOpenTakeover;

  const effectiveRepositoryId =
    (topic.repositoryId ?? '').trim() || (repositoryId ?? '').trim();
  const effectiveBoundWorkspaceId =
    (topic.boundWorkspaceId ?? '').trim() || (boundWorkspaceId ?? '').trim();
  const effectiveBaseBranch =
    (topic.baseBranch ?? '').trim() || (baseBranch ?? '').trim();

  if (shouldAcceptTakeover) {
    try {
      const accepted = await api.acceptTakeover(base, topic.id, {
        requestId,
        ...(targetDeviceId ? { deviceId: targetDeviceId } : {}),
        ...(effectiveRepositoryId ? { repositoryId: effectiveRepositoryId } : {}),
        ...(effectiveBoundWorkspaceId ? { boundWorkspaceId: effectiveBoundWorkspaceId } : {}),
        ...(effectiveBaseBranch ? { baseBranch: effectiveBaseBranch } : {}),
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
    ...(effectiveRepositoryId ? { repositoryId: effectiveRepositoryId } : {}),
    ...(effectiveBoundWorkspaceId ? { boundWorkspaceId: effectiveBoundWorkspaceId } : {}),
    ...(effectiveBaseBranch ? { baseBranch: effectiveBaseBranch } : {}),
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
