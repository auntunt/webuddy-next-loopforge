import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  applyUnfilteredKBLoad,
  buildGitKBPublishPayload,
  detectKBScopeMismatch,
  emptyKBScope,
  formatWorktreeScopeOptionLabel,
  resolveDefaultKBProjectScope,
  validateKBMountTarget,
} from './kbSelection.ts';
import {
  deriveLocalProjects,
  filterTeamCanvasProjects,
  hasOnlyLocalOnlyWorktrees,
  matchLocalProject,
  resolveWorktreeDispatchBranch,
} from '../studio/state/canvas.ts';
import {
  loadSavedCanvasDevice,
  saveCanvasDevice,
} from '../studio/state/autoSync.ts';
import {
  claimAndDispatchTeamTopic,
  deriveHandoffWidgetState,
  isTopicClaimedOnServer,
  resolveDispatchPlan,
  resolveRetryDevice,
} from '../studio/state/unifiedTakeover.ts';

const __dirname = dirname(fileURLToPath(import.meta.url));

function makeTopic(overrides = {}) {
  return {
    id: 'ct_sim_20261224',
    projectId: 'intel-system',
    slug: 'sim-test',
    title: '全链路仿真回归验证',
    status: 'active',
    docMarkdown: '任务要求',
    createdAt: '2026-12-24T01:00:00Z',
    updatedAt: '2026-12-24T01:05:00Z',
    ...overrides,
  };
}

// =============================================================================
// WB-01: Pure-local worktree isolation & boundWorkspaceId forwarding
// =============================================================================

test('WB-01: deriveLocalProjects preserves localOnly and never lets a localOnly worktree shadow repoPaths', () => {
  const projects = deriveLocalProjects(
    [
      {
        id: 'wt-local-1',
        localOnly: true,
        title: 'personal-lab',
        path: '/tmp/personal-lab',
        branch: 'main',
      },
      {
        id: 'wt-team-1',
        localOnly: false,
        projectId: 'intel-system',
        title: 'intel-system-wt',
        path: '/tmp/worktrees/intel-system',
        branch: 'feat/wb01',
        baseBranch: 'main',
      },
    ],
    {
      'proj-shared': '/tmp/personal-lab',
    },
  );

  const localEntry = projects.find((p) => p.worktreeId === 'wt-local-1');
  const teamEntry = projects.find((p) => p.worktreeId === 'wt-team-1');
  const repoEntry = projects.find((p) => p.projectId === 'proj-shared');

  assert.equal(localEntry?.localOnly, true);
  assert.equal(teamEntry?.localOnly, false);
  assert.equal(teamEntry?.worktreeId, 'wt-team-1');
  assert.equal(teamEntry?.branch, 'feat/wb01');
  assert.equal(teamEntry?.baseBranch, 'main');
  assert.equal(resolveWorktreeDispatchBranch(teamEntry), 'feat/wb01');
  assert.ok(repoEntry, 'localOnly worktree must NOT shadow team repoPaths mapping');
  assert.equal(repoEntry?.localOnly, false);
});

test('WB-01-branch: worktree dispatch uses working branch (not fork baseBranch) and respects existing topic.baseBranch', async () => {
  const projects = deriveLocalProjects([
    {
      id: 'wt-wexam-sim-0618',
      localOnly: false,
      projectId: 'wexam-team-sim-20261224-0618',
      title: 'wexam-sim',
      path: '/tmp/wt/wexam-team-sim-20261224-0618',
      branch: 'Webuddy-team-sim-20261224-0618',
      currentBranch: 'Webuddy-team-sim-20261224-0618',
      baseBranch: 'webuddy-simulation-20261224',
    },
    {
      id: 'wt-local-only-branch',
      localOnly: true,
      projectId: 'wexam-team-sim-20261224-0618',
      title: 'pure-local',
      path: '/tmp/wt/pure-local',
      branch: 'local-scratch',
      baseBranch: 'main',
    },
    {
      id: 'wt-detached',
      localOnly: false,
      projectId: 'detached-proj',
      title: 'detached',
      path: '/tmp/wt/detached',
      branch: 'HEAD',
      currentBranch: 'HEAD',
      baseBranch: 'main',
    },
  ]);

  const teamWT = projects.find((p) => p.worktreeId === 'wt-wexam-sim-0618');
  const localWT = projects.find((p) => p.worktreeId === 'wt-local-only-branch');
  const detachedWT = projects.find((p) => p.worktreeId === 'wt-detached');

  assert.equal(teamWT?.branch, 'Webuddy-team-sim-20261224-0618');
  assert.equal(teamWT?.currentBranch, 'Webuddy-team-sim-20261224-0618');
  assert.equal(teamWT?.baseBranch, 'webuddy-simulation-20261224');
  assert.equal(resolveWorktreeDispatchBranch(teamWT), 'Webuddy-team-sim-20261224-0618');
  assert.equal(resolveWorktreeDispatchBranch(localWT), undefined);
  assert.equal(resolveWorktreeDispatchBranch(detachedWT), undefined);
  assert.equal(
    resolveWorktreeDispatchBranch({ branch: '', currentBranch: 'feat/live-only', localOnly: false }),
    'feat/live-only',
  );
  assert.equal(
    resolveWorktreeDispatchBranch({ branch: '', currentBranch: '', localOnly: false }),
    undefined,
  );

  // Dispatching an unbound topic sends the worktree's working branch, NEVER its fork baseBranch.
  const unboundTopic = makeTopic({ projectId: 'wexam-team-sim-20261224-0618' });
  const dispatchBodies = [];
  await claimAndDispatchTeamTopic({
    base: 'http://127.0.0.1:17390',
    topic: unboundTopic,
    detail: { topic: unboundTopic, sources: [], entries: [] },
    targetDeviceId: 'dev-local-1',
    boundWorkspaceId: teamWT?.worktreeId,
    baseBranch: resolveWorktreeDispatchBranch(teamWT),
    tool: 'codex',
    accept: false,
    requestId: 'req-work-branch-1',
    api: {
      acceptTakeover: async () => {
        throw new Error('unexpected acceptTakeover');
      },
      dispatchCollabTopic: async (_base, _tid, body) => {
        dispatchBodies.push(body);
        return { ok: true, deviceOnline: true, alreadyActive: false };
      },
      pollCollabCommands: async () => ({ ok: true, applied: 1 }),
    },
  });
  assert.equal(dispatchBodies.length, 1);
  assert.equal(dispatchBodies[0].boundWorkspaceId, 'wt-wexam-sim-0618');
  assert.equal(dispatchBodies[0].baseBranch, 'Webuddy-team-sim-20261224-0618');
  assert.notEqual(dispatchBodies[0].baseBranch, 'webuddy-simulation-20261224');

  // If the topic already pins an explicit branch on server, claimAndDispatchTeamTopic preserves it.
  const pinnedTopic = makeTopic({
    projectId: 'wexam-team-sim-20261224-0618',
    baseBranch: 'Monthly-Export',
  });
  await claimAndDispatchTeamTopic({
    base: 'http://127.0.0.1:17390',
    topic: pinnedTopic,
    detail: { topic: pinnedTopic, sources: [], entries: [] },
    targetDeviceId: 'dev-local-1',
    boundWorkspaceId: teamWT?.worktreeId,
    baseBranch: resolveWorktreeDispatchBranch(teamWT),
    tool: 'codex',
    accept: false,
    requestId: 'req-work-branch-2',
    api: {
      acceptTakeover: async () => {
        throw new Error('unexpected acceptTakeover');
      },
      dispatchCollabTopic: async (_base, _tid, body) => {
        dispatchBodies.push(body);
        return { ok: true, deviceOnline: true, alreadyActive: false };
      },
      pollCollabCommands: async () => ({ ok: true, applied: 1 }),
    },
  });
  assert.equal(dispatchBodies[1].baseBranch, 'Monthly-Export');
});

test('WB-01: localOnly worktrees are excluded from Canvas spaces and team dispatch resolution', () => {
  const localOnlyProjects = deriveLocalProjects([
    {
      id: 'wt-local-only',
      localOnly: true,
      projectId: 'intel-system',
      title: 'intel-system',
      path: '/tmp/local-only-intel',
      branch: 'scratch',
    },
  ]);

  assert.deepEqual(filterTeamCanvasProjects(localOnlyProjects), []);
  assert.equal(matchLocalProject(localOnlyProjects, 'intel-system'), undefined);
  assert.equal(matchLocalProject(localOnlyProjects, undefined), undefined);
  assert.equal(hasOnlyLocalOnlyWorktrees(localOnlyProjects, 'intel-system'), true);

  // Composer local plan surfaces exact actionable pure-local block message
  const codexDev = {
    id: 'local-agent:cli:codex',
    name: 'Codex CLI',
    label: 'Codex CLI',
    status: 'online',
    role: 'local',
    cliToolId: 'codex',
  };
  const plan = resolveDispatchPlan({
    intent: 'ai',
    dispatchMode: 'local',
    projectId: 'intel-system',
    text: '修复列表筛选',
    selectedDevice: codexDev,
    devices: [codexDev],
    hasLocalWorkspace: false,
    onlyLocalWorktrees: true,
    offline: false,
  });
  assert.equal(plan.shouldDispatchToDevice, false);
  assert.equal(
    plan.blockedReason,
    '当前仅有纯本地工作区，不接收团队派发；请为该项目关联本机仓库目录或新建关联项目的团队工作区',
  );

  // Mixed device: team worktree IS eligible and resolves cleanly while localOnly stays excluded
  const mixed = deriveLocalProjects([
    {
      id: 'wt-local-only',
      localOnly: true,
      title: 'scratch-lab',
      path: '/tmp/scratch-lab',
      branch: 'main',
    },
    {
      id: 'wt-intel-team',
      localOnly: false,
      projectId: 'intel-system',
      title: 'intel-system',
      path: '/tmp/wt/intel-system',
      branch: 'feat/task',
      baseBranch: 'main',
    },
  ]);
  const canvasProjects = filterTeamCanvasProjects(mixed);
  assert.equal(canvasProjects.length, 1);
  assert.equal(canvasProjects[0].worktreeId, 'wt-intel-team');
  const matched = matchLocalProject(mixed, 'intel-system');
  assert.equal(matched?.worktreeId, 'wt-intel-team');
  assert.equal(matched?.localOnly, false);
  assert.equal(hasOnlyLocalOnlyWorktrees(mixed, 'intel-system'), false);
});

test('WB-01: claimAndDispatchTeamTopic forwards boundWorkspaceId, repositoryId, and baseBranch to POST /dispatch', async () => {
  const topic = makeTopic();
  const dispatchCalls = [];
  const res = await claimAndDispatchTeamTopic({
    base: 'http://127.0.0.1:17390',
    topic,
    detail: { topic, sources: [], entries: [] },
    targetDeviceId: 'dev-local-1',
    boundWorkspaceId: 'wt-intel-team',
    repositoryId: 'repo-intel',
    baseBranch: 'main',
    tool: 'codex',
    accept: false,
    requestId: 'req-wb01',
    api: {
      acceptTakeover: async () => {
        throw new Error('should not call acceptTakeover when accept=false and no open takeover');
      },
      dispatchCollabTopic: async (_base, tid, body) => {
        dispatchCalls.push({ tid, body });
        return { ok: true, deviceOnline: true, alreadyActive: false };
      },
      pollCollabCommands: async () => ({ ok: true, applied: 1 }),
    },
  });

  assert.equal(res.mode, 'dispatched');
  assert.equal(dispatchCalls.length, 1);
  assert.equal(dispatchCalls[0].body.boundWorkspaceId, 'wt-intel-team');
  assert.equal(dispatchCalls[0].body.repositoryId, 'repo-intel');
  assert.equal(dispatchCalls[0].body.baseBranch, 'main');
  assert.equal(dispatchCalls[0].body.tool, 'codex');

  // Also verify acceptTakeover forwards boundWorkspaceId, repositoryId, and baseBranch to POST /accept-takeover
  const takeoverCalls = [];
  const takeRes = await claimAndDispatchTeamTopic({
    base: 'http://127.0.0.1:17390',
    topic,
    detail: { topic, sources: [], entries: [], workSummary: { state: 'waiting_takeover' } },
    targetDeviceId: 'dev-local-1',
    boundWorkspaceId: 'wt-intel-team',
    repositoryId: 'repo-intel',
    baseBranch: 'main',
    tool: 'codex',
    accept: true,
    requestId: 'req-wb01-takeover',
    api: {
      acceptTakeover: async (_base, tid, body) => {
        takeoverCalls.push({ tid, body });
        return { ok: true, deviceOnline: true, topic };
      },
      dispatchCollabTopic: async () => {
        throw new Error('should not fall back to dispatch when acceptTakeover succeeds');
      },
      pollCollabCommands: async () => ({ ok: true, applied: 1 }),
    },
  });
  assert.equal(takeRes.mode, 'accepted_takeover');
  assert.equal(takeoverCalls.length, 1);
  assert.equal(takeoverCalls[0].body.boundWorkspaceId, 'wt-intel-team');
  assert.equal(takeoverCalls[0].body.repositoryId, 'repo-intel');
  assert.equal(takeoverCalls[0].body.baseBranch, 'main');
  assert.equal(takeoverCalls[0].body.tool, 'codex');
});

// =============================================================================
// WB-02: Failed / env_blocked / cancelled never show green 「已接手」
// =============================================================================

test('WB-02: isTopicClaimedOnServer returns false for failed, env_blocked, and cancelled even when executorDeviceId or prior takeover exists', () => {
  const topicWithExec = makeTopic({
    executorDeviceId: 'dev-mac-1',
    executorDeviceName: 'MacBook',
  });

  for (const terminal of ['failed', 'env_blocked', 'cancelled']) {
    // 1) workSummary.state terminal + executorDeviceId + prior accepted takeover
    assert.equal(
      isTopicClaimedOnServer(topicWithExec, {
        topic: topicWithExec,
        sources: [],
        entries: [],
        takeoverRequest: { status: 'accepted', acceptedBy: '林溪' },
        workSummary: { state: terminal },
      }),
      false,
      `workSummary.state=${terminal} must NOT be marked claimed`,
    );

    // 2) latestRun.status terminal + executorDeviceId even without workSummary
    assert.equal(
      isTopicClaimedOnServer(topicWithExec, {
        topic: topicWithExec,
        sources: [],
        entries: [],
        latestRun: { id: 'run-1', status: terminal, lastError: 'boom' },
      }),
      false,
      `latestRun.status=${terminal} must NOT be marked claimed`,
    );
  }

  // Unclaimed states with stale executorDeviceId also remain false
  for (const openState of ['waiting_takeover', 'draft', 'open']) {
    assert.equal(
      isTopicClaimedOnServer(topicWithExec, {
        topic: topicWithExec,
        sources: [],
        entries: [],
        workSummary: { state: openState },
      }),
      false,
      `workSummary.state=${openState} must NOT be marked claimed by executorDeviceId alone`,
    );
  }

  // Genuinely active running topic remains true
  assert.equal(
    isTopicClaimedOnServer(topicWithExec, {
      topic: topicWithExec,
      sources: [],
      entries: [],
      latestRun: { id: 'run-2', status: 'running' },
      workSummary: { state: 'running' },
    }),
    true,
  );
});

test('WB-02: deriveHandoffWidgetState maps failed/env_blocked/cancelled truthfully and never renders green 已接手', () => {
  const topic = makeTopic({ executorDeviceId: 'dev-mac-1' });

  const failedState = deriveHandoffWidgetState(
    topic,
    {
      topic,
      sources: [],
      entries: [],
      latestRun: { id: 'r1', status: 'failed', lastError: 'exit status 1: build failed' },
      workSummary: { state: 'failed', headline: '本轮构建失败，请排查日志后重试' },
    },
    { hasAcceptEntry: true },
  );
  assert.equal(failedState.kind, 'failed');
  assert.equal(failedState.title, '没有完成');
  assert.equal(failedState.badge, '没有完成');
  assert.equal(failedState.tone, 'urgent');
  assert.equal(failedState.canvasTone, 'urgent');
  assert.equal(failedState.icon, 'warning');
  assert.equal(failedState.headline, '本轮构建失败，请排查日志后重试');
  assert.notEqual(failedState.title, '已接手');

  // Fallback to latestRun.lastError when workSummary.headline is empty
  const failedFallback = deriveHandoffWidgetState(topic, {
    topic,
    sources: [],
    entries: [],
    latestRun: { id: 'r2', status: 'failed', lastError: 'codex exited with code 1' },
  });
  assert.equal(failedFallback.title, '没有完成');
  assert.equal(failedFallback.tone, 'urgent');
  assert.equal(failedFallback.headline, 'codex exited with code 1');

  // env_blocked
  const envBlocked = deriveHandoffWidgetState(
    topic,
    {
      topic,
      sources: [],
      entries: [],
      latestRun: { id: 'r3', status: 'env_blocked', lastError: 'state_5.sqlite readonly' },
      workSummary: { state: 'env_blocked', headline: '本机执行环境受阻，请修复后重检' },
    },
    { hasAcceptEntry: true },
  );
  assert.equal(envBlocked.kind, 'env_blocked');
  assert.equal(envBlocked.title, '执行环境受阻');
  assert.equal(envBlocked.badge, '执行环境受阻');
  assert.equal(envBlocked.tone, 'urgent');
  assert.equal(envBlocked.canvasTone, 'urgent');
  assert.equal(envBlocked.icon, 'warning');
  assert.equal(envBlocked.headline, '本机执行环境受阻，请修复后重检');

  // cancelled
  const cancelled = deriveHandoffWidgetState(
    topic,
    {
      topic,
      sources: [],
      entries: [],
      latestRun: { id: 'r4', status: 'cancelled' },
      workSummary: { state: 'cancelled' },
    },
    { hasAcceptEntry: true },
  );
  assert.equal(cancelled.kind, 'cancelled');
  assert.equal(cancelled.title, '已停止');
  assert.equal(cancelled.badge, '已停止');
  assert.equal(cancelled.tone, 'warn');
  assert.equal(cancelled.icon, 'warning');
});

// =============================================================================
// WB-03: KB pure-local isolation, default scope, mismatch banner & mount guard
// =============================================================================

test('WB-03: applyUnfilteredKBLoad with localOnly=true never auto-prechecks non-taste team snippets', () => {
  const tasteSnippet = {
    id: 't-1',
    source: 'taste',
    title: '个人品味：优先纯函数',
    content: 'Prefer pure helpers',
    version: 1,
    executable: true,
  };
  const teamRule = {
    id: 'r-intel',
    source: 'rule',
    title: 'Intel-System 团队规则',
    content: 'Team rule content',
    version: 1,
    sourceProjectId: 'intel-system',
    executable: true,
  };
  const gitKb = {
    id: 'g-1',
    source: 'git_kb',
    title: 'Git KB 团队规范',
    content: 'Git KB content',
    version: 1,
    executable: true,
  };
  const sharedKb = {
    id: 's-1',
    source: 'shared_kb',
    title: 'Shared KB 规范',
    content: 'Shared KB content',
    version: 1,
    executable: true,
  };

  // Pure-local worktree with ONLY team snippets -> 0 prechecked!
  const localOnlyTeamOnly = applyUnfilteredKBLoad(
    emptyKBScope(),
    [teamRule, gitKb, sharedKb],
    [],
    { hasStale: false, staleCount: 0, staleKeys: [], hasManagedFile: false },
    { localOnly: true },
  );
  assert.deepEqual(localOnlyTeamOnly.selectedKeys, []);

  // Pure-local worktree with mix of taste + team snippets -> ONLY taste prechecked!
  const localOnlyMixed = applyUnfilteredKBLoad(
    emptyKBScope(),
    [teamRule, gitKb, tasteSnippet, sharedKb],
    [],
    { hasStale: false, staleCount: 0, staleKeys: [], hasManagedFile: false },
    { localOnly: true },
  );
  assert.deepEqual(localOnlyMixed.selectedKeys, ['taste:t-1']);

  // Non-localOnly team worktree preserves existing default precheck behavior
  const teamWorktree = applyUnfilteredKBLoad(
    emptyKBScope(),
    [teamRule, tasteSnippet],
    [],
    { hasStale: false, staleCount: 0, staleKeys: [], hasManagedFile: false },
    { localOnly: false },
  );
  assert.deepEqual(teamWorktree.selectedKeys, ['rule:r-intel', 'taste:t-1']);
});

test('WB-03: KB default scope, option labels, scope mismatch detector, and mount target guard', () => {
  const localWt = { id: 'wt-loc', title: 'my-scratch', branch: 'main', localOnly: true, projectId: 'intel-system' };
  const unboundWt = { id: 'wt-unb', title: 'unbound', branch: 'main', localOnly: false, projectId: '' };
  const teamWt = { id: 'wt-wexam', title: 'wexam-feat', branch: 'feat/a', localOnly: false, projectId: 'proj-wexam' };

  // Default KB project filter
  assert.equal(resolveDefaultKBProjectScope(localWt), '');
  assert.equal(resolveDefaultKBProjectScope(unboundWt), '');
  assert.equal(resolveDefaultKBProjectScope(null), '');
  assert.equal(resolveDefaultKBProjectScope(teamWt), 'proj-wexam');

  // Option labels
  assert.equal(formatWorktreeScopeOptionLabel(localWt), 'my-scratch (main) · 纯本地');
  assert.equal(formatWorktreeScopeOptionLabel(teamWt), 'wexam-feat (feat/a) · 项目 proj-wexam');

  // Scope mismatch detector
  const mLocalBrowseAll = detectKBScopeMismatch('', localWt);
  assert.equal(mLocalBrowseAll.mismatch, true);
  assert.equal(mLocalBrowseAll.reason, 'local_only');
  assert.match(mLocalBrowseAll.bannerDetail, /纯本地/);

  const mLocalBrowseProject = detectKBScopeMismatch('intel-system', localWt);
  assert.equal(mLocalBrowseProject.mismatch, true);
  assert.equal(mLocalBrowseProject.reason, 'local_only');
  assert.match(mLocalBrowseProject.bannerDetail, /intel-system/);

  const mCrossProject = detectKBScopeMismatch('intel-system', teamWt);
  assert.equal(mCrossProject.mismatch, true);
  assert.equal(mCrossProject.reason, 'cross_project');
  assert.match(mCrossProject.bannerDetail, /intel-system/);
  assert.match(mCrossProject.bannerDetail, /proj-wexam/);

  const mAligned = detectKBScopeMismatch('proj-wexam', teamWt);
  assert.equal(mAligned.mismatch, false);
  assert.equal(mAligned.reason, 'none');

  // Mount target guard
  const intelRule = {
    id: 'r-intel',
    source: 'project_kb',
    title: 'Intel 专属规则',
    content: 'only intel',
    sourceProjectId: 'intel-system',
  };
  const orgRule = {
    id: 'r-org',
    source: 'git_kb',
    title: '全团队规范',
    content: 'org wide',
  };
  const tasteAtom = {
    id: 't-1',
    source: 'taste',
    title: '个人偏好',
    content: 'local taste',
  };

  const blockCrossOnTeam = validateKBMountTarget([intelRule], teamWt);
  assert.equal(blockCrossOnTeam.allowed, false);
  assert.equal(blockCrossOnTeam.action, 'block');

  const blockProjectRuleOnLocal = validateKBMountTarget([intelRule], localWt);
  assert.equal(blockProjectRuleOnLocal.allowed, false);
  assert.equal(blockProjectRuleOnLocal.action, 'block');

  const blockTeamOnLocal = validateKBMountTarget([orgRule], localWt);
  assert.equal(blockTeamOnLocal.allowed, false);
  assert.equal(blockTeamOnLocal.action, 'block');
  assert.equal(blockTeamOnLocal.reason, 'local_only_team_rules');

  const allowTasteOnLocal = validateKBMountTarget([tasteAtom], localWt);
  assert.equal(allowTasteOnLocal.allowed, true);
  assert.equal(allowTasteOnLocal.action, 'allow');

  const allowMatchingTeam = validateKBMountTarget(
    [
      { ...intelRule, sourceProjectId: 'PROJ-WEXAM' },
      { ...intelRule, id: 'r-org-tagged', scope: 'org', sourceProjectId: 'intel-system' },
      orgRule,
    ],
    teamWt,
  );
  assert.equal(allowMatchingTeam.allowed, true);
});

// =============================================================================
// WB-04: Scoped publishGitKB payload & accurate copy
// =============================================================================

test('WB-04: buildGitKBPublishPayload sends projectId+scope=project when project selected and scope=org when org/all', () => {
  const projPayload = buildGitKBPublishPayload({
    title: '  金额使用分整型  ',
    content: '  所有接口金额以分为单位  ',
    projectId: 'proj-wexam',
    scope: 'project',
  });
  assert.deepEqual(projPayload, {
    title: '金额使用分整型',
    content: '所有接口金额以分为单位',
    category: 'rules',
    scope: 'project',
    projectId: 'proj-wexam',
    commit: true,
    push: true,
  });

  // Explicit org scope omits projectId
  const orgExplicit = buildGitKBPublishPayload({
    title: '全团队提交规范',
    content: '使用 Conventional Commits',
    projectId: 'proj-wexam',
    scope: 'org',
  });
  assert.equal(orgExplicit.scope, 'org');
  assert.equal('projectId' in orgExplicit, false);

  // Empty projectId (all projects browsing) defaults to org
  const allProjects = buildGitKBPublishPayload({
    title: '全团队提交规范',
    content: '使用 Conventional Commits',
    projectId: '',
  });
  assert.equal(allProjects.scope, 'org');
  assert.equal('projectId' in allProjects, false);
});

// =============================================================================
// WB-05: Device persistence & sticky retry device resolution
// =============================================================================

test('WB-05: resolveRetryDevice keeps Codex on a Codex topic even when global currentDevice is Claude Code, and honors explicit override', () => {
  const claudeDev = {
    id: 'local-agent:cli:claude',
    name: 'Claude Code',
    label: 'Claude Code',
    status: 'online',
    role: 'local',
    cliToolId: 'claude',
  };
  const codexDev = {
    id: 'local-agent:cli:codex',
    name: 'Codex CLI',
    label: 'Codex CLI',
    status: 'online',
    role: 'local',
    cliToolId: 'codex',
  };
  const devices = [claudeDev, codexDev];

  // Topic ran on Codex (via topic.executorTool), global currentDevice drifted to Claude Code
  const retryFromTopicTool = resolveRetryDevice(
    makeTopic({ executorTool: 'codex' }),
    undefined,
    devices,
    claudeDev,
  );
  assert.equal(retryFromTopicTool.id, 'local-agent:cli:codex');
  assert.equal(retryFromTopicTool.label, 'Codex CLI');

  // Topic ran on Codex (via detail.latestRun.builderModel)
  const retryFromLatestRun = resolveRetryDevice(
    makeTopic(),
    { topic: makeTopic(), sources: [], entries: [], latestRun: { id: 'r1', status: 'failed', builderModel: 'codex' } },
    devices,
    claudeDev,
  );
  assert.equal(retryFromLatestRun.id, 'local-agent:cli:codex');

  // Explicit user override switches to Claude Code cleanly
  const retryWithOverride = resolveRetryDevice(
    makeTopic({ executorTool: 'codex' }),
    undefined,
    devices,
    claudeDev,
    'local-agent:cli:claude',
  );
  assert.equal(retryWithOverride.id, 'local-agent:cli:claude');

  // Offline prior tool falls back to currentDevice
  const retryWhenCodexOffline = resolveRetryDevice(
    makeTopic({ executorTool: 'codex' }),
    undefined,
    [claudeDev, { ...codexDev, status: 'offline' }],
    claudeDev,
  );
  assert.equal(retryWhenCodexOffline.id, 'local-agent:cli:claude');

  // Topic without prior tool hint uses currentDevice
  const retryNoHint = resolveRetryDevice(makeTopic(), undefined, devices, claudeDev);
  assert.equal(retryNoHint.id, 'local-agent:cli:claude');
});

test('WB-05: saveCanvasDevice and loadSavedCanvasDevice persist deviceId in localStorage across remounts', () => {
  const store = new Map();
  const prevStorage = globalThis.localStorage;
  globalThis.localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => {
      store.set(k, String(v));
    },
    removeItem: (k) => {
      store.delete(k);
    },
    clear: () => store.clear(),
  };
  try {
    assert.equal(loadSavedCanvasDevice(), '');
    saveCanvasDevice('local-agent:cli:codex');
    assert.equal(loadSavedCanvasDevice(), 'local-agent:cli:codex');
    assert.equal(store.get('webuddy.last-device.v1'), 'local-agent:cli:codex');

    saveCanvasDevice('');
    assert.equal(loadSavedCanvasDevice(), '');
  } finally {
    if (prevStorage === undefined) delete globalThis.localStorage;
    else globalThis.localStorage = prevStorage;
  }
});

// =============================================================================
// Structural wiring & copy regression guard (WB-01 .. WB-05)
// =============================================================================

test('Structural regression guard: WB-01..WB-05 UI wiring, accurate copy, and client payload contracts', () => {
  const studioCanvasSrc = readFileSync(
    resolve(__dirname, '../studio/state/useStudioCanvas.ts'),
    'utf8',
  );
  const canvasArtifactsSrc = readFileSync(
    resolve(__dirname, '../studio/components/CanvasArtifacts.tsx'),
    'utf8',
  );
  const canvasDetailSrc = readFileSync(
    resolve(__dirname, '../studio/components/CanvasDetail.tsx'),
    'utf8',
  );
  const kbViewSrc = readFileSync(
    resolve(__dirname, '../studio/components/KnowledgeBaseView.tsx'),
    'utf8',
  );
  const studioToolsSrc = readFileSync(
    resolve(__dirname, '../studio/components/StudioTools.tsx'),
    'utf8',
  );
  const clientSrc = readFileSync(resolve(__dirname, '../studio/client.ts'), 'utf8');
  const workspaceCommandsSrc = readFileSync(
    resolve(__dirname, '../studio/state/useWorkspaceCommands.ts'),
    'utf8',
  );
  const appSrc = readFileSync(resolve(__dirname, '../App.tsx'), 'utf8');
  const workspaceSrc = readFileSync(resolve(__dirname, '../studio/StudioWorkspace.tsx'), 'utf8');

  // WB-01 wiring
  assert.match(studioCanvasSrc, /filterTeamCanvasProjects\(commands\.projects\)/);
  assert.match(studioCanvasSrc, /hasOnlyLocalOnlyWorktrees\(/);
  assert.match(
    studioCanvasSrc,
    /当前仅有纯本地工作区，不接收团队派发；请为该项目关联本机仓库目录或新建关联项目的团队工作区/,
  );
  assert.match(studioCanvasSrc, /boundWorkspaceId:\s*validTeamWorktreeId/);
  assert.match(studioCanvasSrc, /resolveWorktreeDispatchBranch\(resolvedProject\)/);
  assert.doesNotMatch(studioCanvasSrc, /resolvedProject\.baseBranch/);
  assert.match(workspaceCommandsSrc, /resolveWorktreeDispatchBranch\(project\)/);
  assert.doesNotMatch(workspaceCommandsSrc, /project\?\.baseBranch/);

  // WB-02 wiring
  assert.match(canvasArtifactsSrc, /deriveHandoffWidgetState\(/);
  assert.match(canvasArtifactsSrc, /handoffUrgent/);

  // WB-03 wiring
  assert.match(appSrc, /applyUnfilteredKBLoad\([^)]*\{\s*localOnly\s*\}/);
  assert.match(appSrc, /validateKBMountTarget\(/);
  assert.match(appSrc, /e\.code === 'worktree_project_mismatch'/);
  assert.match(workspaceSrc, /resolveDefaultKBProjectScope\(/);
  assert.match(kbViewSrc, /formatWorktreeScopeOptionLabel\(/);
  assert.match(kbViewSrc, /detectKBScopeMismatch\(/);
  assert.match(kbViewSrc, /data-wb="kb-scope-banner"/);

  // WB-01 acceptTakeover contract alignment
  assert.match(
    clientSrc,
    /acceptTakeover:[\s\S]*?boundWorkspaceId\?: string;[\s\S]*?repositoryId\?: string;[\s\S]*?baseBranch\?: string;/,
  );

  // WB-04 copy & scoped publish contract
  assert.match(
    kbViewSrc,
    /发布新项目经验规则（写入知识库后，新启动的工作区会自动应用；已有手写配置保持不变）/,
  );
  assert.match(kbViewSrc, /发布到知识库/);
  assert.match(kbViewSrc, /当前项目/);
  assert.match(kbViewSrc, /全团队共享/);
  assert.match(kbViewSrc, /buildGitKBPublishPayload\(/);
  assert.doesNotMatch(kbViewSrc, /自动同步所有 AI 工作区/);
  assert.doesNotMatch(kbViewSrc, /保存并同步/);

  assert.match(canvasArtifactsSrc, /采纳并写入团队知识库/);
  assert.doesNotMatch(canvasArtifactsSrc, /采纳并同步给所有 AI/);

  assert.match(studioToolsSrc, /拉取团队知识库/);
  assert.doesNotMatch(studioToolsSrc, /同步团队规则到所有 AI/);

  assert.match(clientSrc, /publishGitKB:[\s\S]*?projectId\?: string;[\s\S]*?scope\?: 'project' \| 'org';/);

  // WB-05 wiring
  assert.match(studioCanvasSrc, /loadSavedCanvasDevice\(\)/);
  assert.match(studioCanvasSrc, /saveCanvasDevice\(/);
  assert.match(canvasDetailSrc, /resolveRetryDevice\(/);
  assert.match(canvasDetailSrc, /用 \{retryDevice\.label\} 重新开始/);
});
