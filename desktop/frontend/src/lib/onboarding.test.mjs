import test from 'node:test';
import assert from 'node:assert/strict';
import {
  createPendingTopicStash,
  deriveConnectionStatusMatrix,
  formatOnboardingError,
  redactSensitiveText,
  resolveDeepLinkEvent,
  validateOnboardingSubmission,
} from './onboarding.ts';

test('P0-1: rejects blank invite code / blank token on unconfigured client, preserves existing session when already connected', () => {
  // Fresh unconfigured client clicking Join with blank invite code -> REJECTED!
  const blankInvite = validateOnboardingSubmission({
    mode: 'invite',
    serverUrl: 'http://127.0.0.1:18080',
    inviteCode: '   ',
    hasExistingSession: false,
  });
  assert.equal(blankInvite.ok, false);
  assert.equal(blankInvite.code, 'invite_code_required');

  // Fresh unconfigured client submitting blank token -> REJECTED (never "配置已保存" or falsely connected)!
  const blankTokenUnconfigured = validateOnboardingSubmission({
    mode: 'token',
    serverUrl: 'http://127.0.0.1:18080',
    apiToken: '',
    hasExistingSession: false,
  });
  assert.equal(blankTokenUnconfigured.ok, false);
  assert.equal(blankTokenUnconfigured.code, 'credential_required');

  const blankSettingsUnconfigured = validateOnboardingSubmission({
    mode: 'settings',
    serverUrl: 'http://127.0.0.1:18080',
    apiToken: '',
    hasExistingSession: false,
  });
  assert.equal(blankSettingsUnconfigured.ok, false);
  assert.equal(blankSettingsUnconfigured.code, 'credential_required');

  // Already connected client submitting blank token/settings -> MUST preserve existing valid session!
  const blankConnected = validateOnboardingSubmission({
    mode: 'settings',
    serverUrl: 'http://127.0.0.1:18080/',
    apiToken: '',
    hasExistingSession: true,
  });
  assert.equal(blankConnected.ok, true);
  assert.equal(blankConnected.preserveExistingSession, true);
  assert.equal(blankConnected.normalizedServerUrl, 'http://127.0.0.1:18080');

  // Invalid server URL rejected clearly.
  const badUrl = validateOnboardingSubmission({
    mode: 'invite',
    serverUrl: 'ftp://bad-host',
    inviteCode: 'WB-1234-5678-ABCD',
    hasExistingSession: false,
  });
  assert.equal(badUrl.ok, false);
  assert.equal(badUrl.code, 'invalid_server_url');
});

test('Section 1: separates team connected, device online, and project runnable for non-CLI members (Yimo/Suning)', () => {
  const matrix = deriveConnectionStatusMatrix({
    checked: true,
    backendReachable: true,
    stale: false,
    state: {
      config: { serverUrl: 'http://127.0.0.1:18080', worktreeRoot: '/tmp/wt', listenAddr: '127.0.0.1:17390', repoPaths: {} },
      tokenConfigured: true,
      tools: [], // Zero local CLIs!
      worktrees: [], // Zero local Git worktrees!
      sessions: [],
      runner: { running: false },
      protocolInstalled: true,
      tmhAvailable: false,
    },
    remote: null,
    onboarding: {
      teamConnected: true,
      tokenConfigured: true,
      serverUrl: 'http://127.0.0.1:18080',
      user: { id: 11, loginName: 'yimo', chineseName: '伊默', isGuest: false },
      team: { id: 'tenant-wexam', name: 'WExam 协作组', role: 'member', memberCount: 3 },
      projects: [{ id: 'proj-wexam', key: 'WEXAM', name: 'WExam', runnable: true, onlineRunners: 1 }],
      deviceOnline: true,
      localExecutionEnabled: false,
      localToolsCount: 0,
      worktreeCount: 0,
      runnableProjectCount: 1,
    },
  });

  assert.equal(matrix.joined, true);
  assert.equal(matrix.userName, '伊默');
  assert.equal(matrix.teamName, 'WExam 协作组');
  assert.deepEqual(matrix.projectNames, ['WExam']);
  assert.equal(matrix.team.state, 'ok');
  assert.match(matrix.team.label, /WExam 协作组/);
  assert.equal(matrix.device.state, 'ok');
  assert.match(matrix.device.label, /仅协作模式/);
  assert.equal(matrix.project.state, 'ok');
  assert.match(matrix.project.label, /项目可接单.*WExam/);
});

test('Section 1: webuddy:// read-only topic locate vs pairing callback, stash once, and never claims locate on raw receipt', () => {
  const stash = createPendingTopicStash();

  // 1. Read-only topic link arrives BEFORE pairing -> stashed, opens onboarding modal, does NOT locate!
  const beforePair = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'topic',
      readOnly: true,
      topicId: 'ct_wexam_1',
      projectId: 'proj-wexam',
      requiresPairing: true,
      verified: false,
      located: false,
    },
    { isPaired: false, viewReady: true },
  );
  assert.equal(beforePair.kind, 'stash_topic_for_pairing');
  assert.equal(beforePair.readOnly, true);
  assert.equal(beforePair.openOnboardingModal, true);

  stash.stash({ topicId: beforePair.topicId, projectId: beforePair.projectId });
  assert.equal(stash.peek()?.topicId, 'ct_wexam_1');

  // 2. Unverified topic event even when paired MUST NOT claim locate success!
  const unverified = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'topic',
      readOnly: true,
      topicId: 'ct_wexam_1',
      verified: false,
    },
    { isPaired: true, viewReady: true },
  );
  assert.equal(unverified.kind, 'topic_error');

  // 3. Verified topic link arriving on cold start BEFORE frontend isPaired / viewReady hydrate ->
  // MUST NOT open SettingsModal or treat as unpaired; waits cleanly for view init and locates once!
  const coldStartBeforeHydrate = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'topic',
      readOnly: true,
      topicId: 'ct_wexam_1',
      topicTitle: '统一提示',
      verified: true,
      requiresPairing: false,
    },
    { isPaired: false, viewReady: false },
  );
  assert.equal(coldStartBeforeHydrate.kind, 'stash_topic_for_view_init');
  assert.notEqual(coldStartBeforeHydrate.openOnboardingModal, true);

  const coldStartViewReadyBeforeIsPaired = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'topic',
      readOnly: true,
      topicId: 'ct_wexam_1',
      topicTitle: '统一提示',
      verified: true,
      requiresPairing: false,
    },
    { isPaired: false, viewReady: true },
  );
  assert.equal(coldStartViewReadyBeforeIsPaired.kind, 'locate_topic');
  assert.notEqual(coldStartViewReadyBeforeIsPaired.openOnboardingModal, true);

  // 4. Verified topic link when view is ready and paired -> locate_topic (read-only)!
  const located = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'topic',
      readOnly: true,
      topicId: 'ct_wexam_1',
      topicTitle: '统一提示',
      verified: true,
    },
    { isPaired: true, viewReady: true },
  );
  assert.equal(located.kind, 'locate_topic');
  assert.equal(located.readOnly, true);
  assert.equal(located.topicId, 'ct_wexam_1');

  // 5. Pairing callback succeeds -> triggers reload; stashed topic consumed ONCE and only ONCE!
  const paired = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'pair',
      readOnly: true,
      paired: true,
      user: { id: 11, loginName: 'yimo', chineseName: '伊默' },
      team: { id: 'tenant-wexam', name: 'WExam 协作组' },
      projects: [{ id: 'proj-wexam', key: 'WEXAM', name: 'WExam' }],
    },
    { isPaired: false, viewReady: true },
  );
  assert.equal(paired.kind, 'pair_success');
  assert.equal(paired.shouldReloadState, true);
  const firstOpen = stash.consumeOnce();
  assert.equal(firstOpen?.topicId, 'ct_wexam_1');
  const secondOpen = stash.consumeOnce();
  assert.equal(secondOpen, null);

  // 6. Expired pairing callback opens modal for in-place retry.
  const pairExpired = resolveDeepLinkEvent(
    { ok: false, action: 'pair', code: 'invite_expired', error: '该邀请码已过期' },
    { isPaired: false, viewReady: true },
  );
  assert.equal(pairExpired.kind, 'pair_error');
  assert.equal(pairExpired.openOnboardingModal, true);
  assert.match(pairExpired.message || '', /过期/);

  // 7. Legacy eject/open/wake behavior preserved!
  for (const act of ['eject', 'open', 'wake']) {
    const legacy = resolveDeepLinkEvent(
      { ok: true, action: act, message: `done ${act}` },
      { isPaired: true, viewReady: true },
    );
    assert.equal(legacy.kind, 'legacy_action');
    assert.equal(legacy.shouldReloadState, true);
  }

  // 8. Verified checkpoint continue deep link restores context and triggers state reload.
  const contOk = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'continue',
      checkpointId: 'cp_abc123',
      projectId: 'proj-wexam',
      worktreeId: 'wt_restored_1',
      verified: true,
      message: '已恢复交接现场',
    },
    { isPaired: true, viewReady: true },
  );
  assert.equal(contOk.kind, 'continue');
  assert.equal(contOk.checkpointId, 'cp_abc123');
  assert.equal(contOk.worktreeId, 'wt_restored_1');
  assert.equal(contOk.verified, true);
  assert.equal(contOk.shouldReloadState, true);

  const contNested = resolveDeepLinkEvent(
    {
      ok: true,
      action: 'continue',
      checkpointId: 'cp_nested_1',
      projectId: 'proj-wexam',
      worktree: { id: 'wt_nested_1', path: '/tmp/wt1' },
      verified: true,
      message: '已恢复交接现场',
    },
    { isPaired: true, viewReady: true },
  );
  assert.equal(contNested.kind, 'continue');
  assert.equal(contNested.worktreeId, 'wt_nested_1');
  assert.equal(contNested.worktreePath, '/tmp/wt1');
  assert.equal(contNested.verified, true);
  assert.equal(contNested.shouldReloadState, true);

  const contErr = resolveDeepLinkEvent(
    {
      ok: false,
      action: 'continue',
      checkpointId: 'cp_missing',
      code: 'snapshot_missing',
      error: '缺少代码快照，无法安全恢复',
    },
    { isPaired: true, viewReady: true },
  );
  assert.equal(contErr.kind, 'legacy_error');
  assert.match(contErr.message || '', /快照/);
});

test('Security: redacts invite codes, pairing codes, and long-lived tokens from errors', () => {
  const raw = 'failed webuddy://pair?code=WBP-ABCD-1234-5678&token=afp_supersecret999 with WB-TEST-9988-7766';
  const safe = redactSensitiveText(raw);
  assert.ok(!safe.includes('WBP-ABCD-1234-5678'), safe);
  assert.ok(!safe.includes('WB-TEST-9988-7766'), safe);
  assert.ok(!safe.includes('afp_supersecret999'), safe);
  assert.match(formatOnboardingError('invite_already_used'), /已被使用/);
  assert.match(formatOnboardingError('server_unreachable'), /无法连接/);
});
