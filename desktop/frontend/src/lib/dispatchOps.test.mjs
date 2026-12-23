import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildWorkRequestPayload,
  deriveDeliverySheetPhase,
  formatDispatchStatusMessage,
  recheckCollabTopicEnv,
  resolveDispatchPlan,
} from '../studio/state/unifiedTakeover.ts';
import { taskPresentation } from '../studio/state/taskPresentation.ts';

test('P0-2: initiator (Yimo) with 0 local repo and 0 local CLI can dispatch to colleague, duty device, or team-open without local repo/CLI check', () => {
  const offlineLocalDevice = {
    id: 'local-agent',
    name: '本机 AI',
    label: '本机 AI',
    status: 'offline',
    role: 'local',
  };
  const onlineDutyHub = {
    id: 'dev-duty-hub',
    name: 'WExam 值守主机',
    label: 'WExam 值守主机 · 值守',
    status: 'online',
    role: 'hub',
    cliToolId: 'codex',
  };

  // 1) Assign to colleague Linxi with NO duty device online, NO local repo, NO local CLI -> succeeds (waiting for Linxi takeover)!
  const planColleague = resolveDispatchPlan({
    intent: 'ai',
    projectId: 'proj-wexam',
    text: '考场简答题防拖拽，并增加10个汉字保底分门槛',
    assigneeUserId: 2,
    assigneeName: '林溪',
    reviewerUserId: 3,
    signerUserId: 1,
    currentUserId: 1,
    selectedDevice: offlineLocalDevice,
    devices: [offlineLocalDevice],
    hasLocalWorkspace: false,
    offline: false,
  });
  assert.equal(planColleague.blockedReason, undefined, 'Yimo dispatching to colleague must NOT be blocked for missing local repo/CLI');
  assert.equal(planColleague.requiresLocalWorkspace, false);
  assert.equal(planColleague.requiresLocalCli, false);
  assert.equal(planColleague.mode, 'assignee');
  assert.equal(planColleague.isDispatched, true);
  assert.equal(planColleague.createWorkRequest, true);
  assert.equal(planColleague.openToTeam, false);
  assert.equal(planColleague.shouldDispatchToDevice, false);
  assert.match(planColleague.awaitingActorLabel, /林溪/);
  assert.match(planColleague.statusNotice, /林溪/);
  assert.doesNotMatch(planColleague.statusNotice, /已启动|执行中/);

  // 2) Assign to Linxi when an online shared duty device is available -> routes to duty device without local repo/CLI!
  const planDuty = resolveDispatchPlan({
    intent: 'ai',
    projectId: 'proj-wexam',
    text: '考场简答题防拖拽，并增加10个汉字保底分门槛',
    assigneeUserId: 2,
    assigneeName: '林溪',
    reviewerUserId: 3,
    signerUserId: 1,
    currentUserId: 1,
    selectedDevice: offlineLocalDevice,
    devices: [offlineLocalDevice, onlineDutyHub],
    hasLocalWorkspace: false,
    offline: false,
  });
  assert.equal(planDuty.blockedReason, undefined);
  assert.equal(planDuty.requiresLocalWorkspace, false);
  assert.equal(planDuty.requiresLocalCli, false);
  assert.equal(planDuty.mode, 'auto_duty');
  assert.equal(planDuty.shouldDispatchToDevice, true);
  assert.equal(planDuty.targetDevice?.id, 'dev-duty-hub');
  assert.match(planDuty.statusNotice, /已派发/);

  // 3) Team-open (no assignee, reviewer/signer set or dispatchMode='team_open') -> succeeds without local repo/CLI!
  const planTeamOpen = resolveDispatchPlan({
    intent: 'team',
    projectId: 'proj-wexam',
    text: '开放给团队任一有权限同学接手',
    reviewerUserId: 3,
    signerUserId: 1,
    currentUserId: 1,
    selectedDevice: offlineLocalDevice,
    devices: [offlineLocalDevice],
    hasLocalWorkspace: false,
    offline: false,
  });
  assert.equal(planTeamOpen.blockedReason, undefined);
  assert.equal(planTeamOpen.mode, 'team_open');
  assert.equal(planTeamOpen.openToTeam, true);
  assert.equal(planTeamOpen.requiresLocalWorkspace, false);
  assert.equal(planTeamOpen.requiresLocalCli, false);
  assert.equal(planTeamOpen.createWorkRequest, true);

  // 4) Plain canvas text / team discussion (no roles, intent='team') -> NEVER treated as dispatched!
  const planDiscussion = resolveDispatchPlan({
    intent: 'team',
    projectId: 'proj-wexam',
    text: '先讨论下简答题的防作弊边界条件',
    currentUserId: 1,
    selectedDevice: offlineLocalDevice,
    devices: [offlineLocalDevice],
    hasLocalWorkspace: false,
    offline: false,
  });
  assert.equal(planDiscussion.mode, 'discussion');
  assert.equal(planDiscussion.isDispatched, false);
  assert.equal(planDiscussion.createWorkRequest, false);
  assert.equal(planDiscussion.shouldDispatchToDevice, false);

  // 5) Offline chosen remote/duty device -> keeps task intact, clearly shows awaiting whom, NEVER switches to local or claims started!
  const offlineDutyHub = { ...onlineDutyHub, status: 'offline' };
  const planOfflineDuty = resolveDispatchPlan({
    intent: 'ai',
    dispatchMode: 'auto_duty',
    projectId: 'proj-wexam',
    text: '等值守机上线后执行',
    assigneeUserId: 2,
    assigneeName: '林溪',
    selectedDevice: offlineDutyHub,
    devices: [offlineLocalDevice, offlineDutyHub],
    hasLocalWorkspace: false,
    offline: false,
  });
  assert.equal(planOfflineDuty.blockedReason, undefined, 'offline target device must keep task intact instead of blocking creation');
  assert.equal(planOfflineDuty.createWorkRequest, true);
  assert.equal(planOfflineDuty.shouldDispatchToDevice, false);
  assert.equal(planOfflineDuty.targetDeviceOffline, true);
  assert.match(planOfflineDuty.statusNotice, /林溪/);
  assert.doesNotMatch(planOfflineDuty.statusNotice, /已启动|正在执行/);

  // 6) ONLY explicit local execution checks initiator's local CLI and local workspace!
  const planLocalMissingCli = resolveDispatchPlan({
    intent: 'ai',
    dispatchMode: 'local',
    projectId: 'proj-wexam',
    text: '这台电脑执行',
    currentUserId: 1,
    selectedDevice: offlineLocalDevice,
    devices: [offlineLocalDevice],
    hasLocalWorkspace: false,
    offline: false,
  });
  assert.equal(planLocalMissingCli.requiresLocalWorkspace, true);
  assert.equal(planLocalMissingCli.requiresLocalCli, true);
  assert.ok(planLocalMissingCli.blockedReason, 'local execution with offline CLI must report clear local block');

  const onlineLocalCli = { ...offlineLocalDevice, status: 'online', cliToolId: 'codex' };
  const planLocalMissingRepo = resolveDispatchPlan({
    intent: 'ai',
    dispatchMode: 'local',
    projectId: 'proj-wexam',
    text: '这台电脑执行',
    currentUserId: 1,
    selectedDevice: onlineLocalCli,
    devices: [onlineLocalCli],
    hasLocalWorkspace: false,
    offline: false,
  });
  assert.equal(planLocalMissingRepo.requiresLocalWorkspace, true);
  assert.match(planLocalMissingRepo.blockedReason || '', /本机|目录/);
});

test('P0-2: all 3 intents share ONE payload schema, prompt, role assignment, and stable requestId; queued receipt says 「已派发」', () => {
  const sharedDraft = {
    requestId: 'req-shared-001',
    projectId: 'proj-wexam',
    repositoryId: 'repo-wexam',
    baseBranch: 'vnet',
    title: '简答题防拖拽与10汉字保底分门槛',
    text: '简答题输入框禁止拖拽文字，保底分要求至少10个汉字。',
    acceptanceCriteria: '拖拽被拦截且123456得0分',
    assigneeUserId: 2,
    reviewerUserId: 3,
    signerUserId: 1,
    target: null,
    files: [],
  };

  const pAssignee = buildWorkRequestPayload(sharedDraft, { mode: 'assignee' });
  const pDuty = buildWorkRequestPayload(sharedDraft, { mode: 'auto_duty' });
  const pTeam = buildWorkRequestPayload({ ...sharedDraft, assigneeUserId: undefined }, { mode: 'team_open' });

  assert.equal(pAssignee.requestId, 'req-shared-001');
  assert.equal(pDuty.requestId, 'req-shared-001');
  assert.equal(pAssignee.title, pDuty.title);
  assert.equal(pAssignee.description, pDuty.description);
  assert.equal(pAssignee.assigneeUserId, 2);
  assert.equal(pAssignee.reviewerUserId, 3);
  assert.equal(pAssignee.signerUserId, 1);
  assert.equal(pAssignee.openToTeam, false);
  assert.equal(pTeam.openToTeam, true);
  assert.equal(pTeam.reviewerUserId, 3);
  assert.equal(pTeam.signerUserId, 1);

  const queuedMsg = formatDispatchStatusMessage({
    mode: 'dispatched',
    alreadyActive: false,
    deviceOnline: true,
    deviceLabel: '林溪 MacBook',
    awaitingActor: '林溪',
  });
  assert.match(queuedMsg, /已派发/);
  assert.doesNotMatch(queuedMsg, /已启动本机|进入模型/);

  const offlineMsg = formatDispatchStatusMessage({
    mode: 'dispatched',
    alreadyActive: false,
    deviceOnline: false,
    deviceLabel: '林溪 MacBook',
    awaitingActor: '林溪',
  });
  assert.match(offlineMsg, /林溪/);
  assert.match(offlineMsg, /未启动|等待/);
});

test('P0-3 & No-candidate clarity: deriveDeliverySheetPhase separates env_blocked (executor recovery vs business/reviewer view), waiting_takeover, queued, running, syncing, and discussion', () => {
  const baseTopic = {
    id: 'ct_wexam_p0',
    projectId: 'proj-wexam',
    slug: 'wexam-short-answer',
    title: '简答题防拖拽与保底分门槛',
    status: 'active',
    docMarkdown: '业务需求正文',
    assigneeUserId: 2,
    assigneeName: '林溪',
    reviewerUserId: 3,
    reviewerName: '苏宁',
    signerUserId: 1,
    signerName: '伊默',
    createdAt: '2026-12-23T09:00:00Z',
    updatedAt: '2026-12-23T09:05:00Z',
  };

  // 1) env_blocked seen by executor Linxi -> autoOpen=true, canRecheck=true, diagnostic visible, NO 「纯讨论议题」, NO 「登记首个候选」
  const linxiEnvPhase = deriveDeliverySheetPhase({
    topic: baseTopic,
    sources: [],
    entries: [],
    workSummary: {
      state: 'env_blocked',
      stateLabel: '环境受阻',
      headline: '本机执行环境受阻，需要林溪排查后继续',
      nextActor: '林溪',
      forMe: true,
      allowedActions: ['recheck_env'],
      retryAttempt: 1,
      envBlock: {
        errorClass: 'state_db_readonly',
        summary: '本机 CLI 状态目录只读（state_5.sqlite / os error 30），任务未进入模型执行。',
        diagnostic: 'ERROR state db: Read-only file system (os error 30) state_5.sqlite',
        ownerName: '林溪',
        deviceId: 'dev-linxi',
        deviceName: '林溪 MacBook',
        tool: 'codex',
        canRecheck: true,
      },
      executionTarget: {
        deviceOnline: true,
        cliDetected: true,
        toolInitialized: false,
        modelRunning: false,
        delivered: false,
        executionModeLabel: '林溪接手执行',
      },
    },
  });
  assert.equal(linxiEnvPhase.kind, 'env_blocked');
  assert.equal(linxiEnvPhase.autoOpen, true);
  assert.equal(linxiEnvPhase.showManualRegister, false);
  assert.equal(linxiEnvPhase.envBlock?.canRecheck, true);
  assert.match(linxiEnvPhase.envBlock?.diagnostic || '', /os error 30/);
  assert.equal(linxiEnvPhase.stages.deviceOnline, true);
  assert.equal(linxiEnvPhase.stages.cliDetected, true);
  assert.equal(linxiEnvPhase.stages.toolInitialized, false);
  assert.equal(linxiEnvPhase.stages.modelRunning, false);
  assert.equal(linxiEnvPhase.stages.delivered, false);
  assert.notEqual(linxiEnvPhase.summaryBadge, '纯讨论议题');

  // 2) env_blocked seen by Yimo (business initiator) -> business-safe copy, canRecheck=false, NOT asked to adjust goal!
  const yimoEnvPhase = deriveDeliverySheetPhase({
    topic: baseTopic,
    sources: [],
    entries: [],
    workSummary: {
      state: 'env_blocked',
      stateLabel: '等待执行环境恢复',
      headline: '林溪的电脑暂时无法启动任务，等林溪处理',
      nextActor: '林溪',
      forMe: false,
      allowedActions: [],
      envBlock: {
        errorClass: 'state_db_readonly',
        summary: '林溪的电脑暂时无法启动任务，等林溪处理',
        diagnostic: 'Read-only file system (os error 30)',
        ownerName: '林溪',
        deviceId: 'dev-linxi',
        deviceName: '林溪 MacBook',
        tool: 'codex',
        canRecheck: false,
      },
    },
  });
  assert.equal(yimoEnvPhase.kind, 'env_blocked');
  assert.equal(yimoEnvPhase.envBlock?.canRecheck, false);
  assert.match(yimoEnvPhase.headline, /林溪的电脑暂时无法启动任务，等林溪处理/);
  assert.doesNotMatch(yimoEnvPhase.description, /调整目标|预算/);
  assert.equal(yimoEnvPhase.showManualRegister, false);

  // 3) waiting_takeover seen by reviewer Suning -> shows who is handling it & when notified, NO 「登记首个候选」, NO 「纯讨论议题」!
  const suningWaitPhase = deriveDeliverySheetPhase({
    topic: baseTopic,
    sources: [],
    entries: [],
    takeoverRequest: { status: 'open', assigneeUserId: 2, assigneeName: '林溪' },
    deliverySheet: {
      topic: { id: baseTopic.id, projectId: baseTopic.projectId, title: baseTopic.title, status: 'active', updatedAt: baseTopic.updatedAt },
      decisionRevision: { revisionNumber: 1, openDisagreements: 0, consensusState: 'discussing' },
      deliveryStage: 'not_started',
      candidates: [],
      acceptanceReceipts: [],
      linkedAutoTestRuns: [],
      viewerUserId: 3,
      viewerName: '苏宁',
      nextGap: '尚无交付候选 · 责任人：林溪',
      generatedAt: baseTopic.updatedAt,
    },
    workSummary: {
      state: 'waiting_takeover',
      stateLabel: '待接手',
      assigneeName: '林溪',
      reviewerUserId: 3,
      reviewerName: '苏宁',
      forMe: false,
    },
  });
  assert.equal(suningWaitPhase.kind, 'waiting_takeover');
  assert.equal(suningWaitPhase.summaryBadge, '待接手');
  assert.equal(suningWaitPhase.showManualRegister, false, 'reviewer Suning MUST NOT be told to manually register first candidate');
  assert.match(suningWaitPhase.description, /林溪/);
  assert.match(suningWaitPhase.description, /通知/);

  // 4) queued_for_device -> shows 「已派发」, modelRunning=false, NO 「纯讨论议题」
  const queuedPhase = deriveDeliverySheetPhase({
    topic: { ...baseTopic, executorDeviceId: 'dev-linxi', executorDeviceName: '林溪 MacBook' },
    sources: [],
    entries: [],
    workSummary: {
      state: 'queued_for_device',
      stateLabel: '已派发',
      assigneeName: '林溪',
      reviewerName: '苏宁',
      executionTarget: {
        deviceOnline: true,
        cliDetected: true,
        toolInitialized: false,
        modelRunning: false,
        delivered: false,
        deviceName: '林溪 MacBook',
      },
    },
  });
  assert.equal(queuedPhase.kind, 'queued_for_device');
  assert.equal(queuedPhase.summaryBadge, '已派发');
  assert.equal(queuedPhase.stages.modelRunning, false);
  assert.equal(queuedPhase.showManualRegister, false);

  // 5) Plain discussion (no roles, no takeover, no run) -> discussion (NOT dispatched)
  const discussionPhase = deriveDeliverySheetPhase({
    topic: {
      id: 'ct_chat_only',
      projectId: 'proj-wexam',
      slug: 'chat',
      title: '纯讨论议题',
      status: 'draft',
      docMarkdown: '随便聊聊想法',
      createdAt: '2026-12-23T09:00:00Z',
      updatedAt: '2026-12-23T09:00:00Z',
    },
    sources: [],
    entries: [],
  });
  assert.equal(discussionPhase.kind, 'discussion');
  assert.equal(discussionPhase.summaryBadge, '讨论议题');
});

test('P0-3: recheckCollabTopicEnv dispatches intent=env_recheck and polls companion commands', async () => {
  const seen = [];
  const topic = {
    id: 'ct_env_recheck_1',
    projectId: 'proj-wexam',
    slug: 'recheck',
    title: '环境恢复测试',
    status: 'active',
    docMarkdown: '需求',
    updatedAt: '2026-12-23T09:00:00Z',
    contextVersion: 2,
    createdAt: '2026-12-23T09:00:00Z',
  };
  const res = await recheckCollabTopicEnv({
    base: 'http://127.0.0.1:4190',
    topic,
    deviceId: 'dev-linxi',
    tool: 'codex',
    requestId: 'req-recheck-1',
    api: {
      dispatchCollabTopic: async (_base, tid, body) => {
        seen.push({ fn: 'dispatch', tid, body });
        return { ok: true, deviceOnline: true, message: '已触发重新检查' };
      },
      pollCollabCommands: async () => {
        seen.push({ fn: 'poll' });
        return { ok: true, applied: 1 };
      },
    },
  });
  assert.equal(res.ok, true);
  assert.equal(seen.length, 2);
  assert.equal(seen[0].fn, 'dispatch');
  assert.equal(seen[0].body.intent, 'env_recheck');
  assert.equal(seen[0].body.deviceId, 'dev-linxi');
  assert.equal(seen[0].body.requestId, 'req-recheck-1');
  assert.equal(seen[1].fn, 'poll');
});

test('P0-3 (V2 env_blocked after V1 exists): deriveDeliverySheetPhase and taskPresentation surface env_blocked recovery UI & header badge even when V1 candidate is present', () => {
  const topic = {
    id: 'ct_v1_then_v2_env_blocked',
    projectId: 'proj-wexam',
    slug: 'v2-env-blocked',
    title: '简答题防拖拽与保底分门槛',
    status: 'active',
    activeRound: 2,
    docMarkdown: '业务需求正文',
    assigneeUserId: 2,
    assigneeName: '林溪',
    reviewerUserId: 3,
    reviewerName: '苏宁',
    signerUserId: 1,
    signerName: '伊默',
    executorDeviceId: 'dev-linxi',
    executorDeviceName: '林溪 MacBook',
    createdAt: '2026-12-23T09:00:00Z',
    updatedAt: '2026-12-23T09:20:00Z',
  };

  const v1DeliverySheet = {
    topic: {
      id: topic.id,
      projectId: topic.projectId,
      title: topic.title,
      status: 'active',
      assigneeUserId: 2,
      assigneeName: '林溪',
      reviewerUserId: 3,
      reviewerName: '苏宁',
      signerUserId: 1,
      signerName: '伊默',
      updatedAt: topic.updatedAt,
    },
    decisionRevision: { revisionNumber: 1, openDisagreements: 0, consensusState: 'decided' },
    deliveryStage: 'in_verification',
    currentCandidateId: 'cand_v1',
    currentCandidate: {
      id: 'cand_v1',
      round: 1,
      versionLabel: 'V1',
      commitOrRef: '269d7192',
      targetEnv: 'local_sample',
      verificationStatus: 'passed',
      evidenceSummary: 'V1 值守机初版交付',
      createdBy: '值守机',
      createdAt: '2026-12-23T09:10:00Z',
      isCurrent: true,
      stale: false,
      needsReverify: false,
      receipts: [],
      autoTestRuns: [],
    },
    candidates: [],
    acceptanceReceipts: [],
    linkedAutoTestRuns: [],
    formalReview: {
      status: 'pending',
      reviewerUserId: 3,
      reviewerName: '苏宁',
      valid: false,
      required: true,
    },
    nextGap: '',
    generatedAt: topic.updatedAt,
  };

  const linxiDetail = {
    topic,
    sources: [],
    entries: [],
    deliverySheet: { ...v1DeliverySheet, viewerUserId: 2, viewerName: '林溪' },
    latestRun: {
      id: 'run_r2',
      round: 2,
      attempt: 0,
      status: 'env_blocked',
      lastError: 'Read-only file system (os error 30): state_5.sqlite',
    },
    workSummary: {
      state: 'env_blocked',
      stateLabel: '执行环境受阻',
      headline: '本机执行环境受阻，排查恢复后点击「重新检查并继续」',
      nextActor: '林溪',
      assigneeUserId: 2,
      assigneeName: '林溪',
      reviewerUserId: 3,
      reviewerName: '苏宁',
      signerUserId: 1,
      signerName: '伊默',
      forMe: true,
      allowedActions: ['recheck_env'],
      round: 2,
      envBlock: {
        errorClass: 'state_db_unwritable',
        summary: '本机 CLI 状态目录只读（state_5.sqlite / os error 30）',
        diagnostic: 'ERROR state db: Read-only file system (os error 30) state_5.sqlite',
        ownerName: '林溪',
        deviceId: 'dev-linxi',
        deviceName: '林溪 MacBook',
        tool: 'codex',
        canRecheck: true,
        status: 'open',
      },
      executionTarget: {
        deviceOnline: true,
        cliDetected: true,
        toolInitialized: false,
        modelRunning: false,
        delivered: true,
      },
    },
  };

  const linxiPhase = deriveDeliverySheetPhase(linxiDetail);
  assert.equal(linxiPhase.kind, 'env_blocked', 'V2 env_blocked MUST NOT be masked by existing V1 candidate');
  assert.equal(linxiPhase.autoOpen, true);
  assert.equal(linxiPhase.envBlock?.canRecheck, true);
  assert.match(linxiPhase.envBlock?.diagnostic || '', /os error 30/);
  assert.equal(linxiPhase.deliveryVersionLabel, 'V1');

  const linxiPres = taskPresentation(topic, linxiDetail, null, undefined, null);
  assert.equal(linxiPres.label, '执行环境受阻');
  assert.equal(linxiPres.displayLabel, '执行环境受阻');
  assert.equal(linxiPres.tone, 'blocked');
  assert.equal(linxiPres.forMe, true);

  const yimoDetail = {
    ...linxiDetail,
    deliverySheet: { ...v1DeliverySheet, viewerUserId: 1, viewerName: '伊默' },
    workSummary: {
      ...linxiDetail.workSummary,
      headline: '林溪的电脑暂时无法启动任务，等林溪处理',
      forMe: false,
      allowedActions: [],
      envBlock: {
        ...linxiDetail.workSummary.envBlock,
        summary: '林溪的电脑暂时无法启动任务，等林溪处理',
        canRecheck: false,
      },
    },
  };

  const yimoPhase = deriveDeliverySheetPhase(yimoDetail);
  assert.equal(yimoPhase.kind, 'env_blocked');
  assert.equal(yimoPhase.envBlock?.canRecheck, false);
  assert.match(yimoPhase.headline, /林溪的电脑暂时无法启动任务，等林溪处理/);

  const yimoPres = taskPresentation(topic, yimoDetail, null, undefined, null);
  assert.equal(yimoPres.label, '执行环境受阻');
  assert.equal(yimoPres.displayLabel, '等林溪处理', 'must show 等林溪处理 rather than falling through to 等林溪复核');
  assert.equal(yimoPres.tone, 'blocked');
  assert.equal(yimoPres.forMe, false);
});
