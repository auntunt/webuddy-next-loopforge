import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildDeliveryURL,
  deriveBackgroundSummary,
  detectDesktopOS,
  sortPendingLoops,
} from './backgroundState.ts';

test('detectDesktopOS respects bridge platform and userAgent', () => {
  assert.equal(detectDesktopOS({ platform: 'linux' }), 'linux');
  assert.equal(detectDesktopOS({ platform: 'windows' }), 'windows');
  assert.equal(detectDesktopOS({ platform: 'darwin' }), 'darwin');
  assert.equal(detectDesktopOS(null, { platform: 'Linux x86_64', userAgent: 'Mozilla/5.0 X11; Linux' }), 'linux');
  assert.equal(detectDesktopOS(null, { platform: 'Win32', userAgent: 'Mozilla/5.0 Windows NT 10.0' }), 'windows');
});

test('deriveBackgroundSummary revokes safe-leave claims when backend unreachable while reporting truthful last-known states', () => {
  const s = deriveBackgroundSummary({
    pendingLoops: [
      { id: 'lp-run', topicId: 'tp-run', status: 'running', round: 1, updatedAt: '2026-12-18T10:00:00Z' },
      { id: 'lp-wait', topicId: 'tp-wait', status: 'waiting_human', round: 2, questionId: 'q-2', updatedAt: '2026-12-18T09:59:00Z' },
    ],
    bridgeStatus: {
      bridgeUrl: 'http://127.0.0.1:17390',
      platform: 'darwin',
      ownsDaemon: true,
      canStopDaemon: true,
      daemonMode: 'owned',
      activeLoops: 0,
      waitingLoops: 0,
      needsSyncPoll: false,
      pendingSyncCount: 0,
      healthReachable: false,
    },
    backendHealth: {
      reachable: false,
      lastReachableAt: '2026-12-18T10:00:05Z',
    },
  });
  assert.equal(s.reachable, false);
  assert.equal(s.canSafeLeave, false);
  assert.match(s.headline, /^上次同步时有 1 个问题待确认。去网页查看最新进度。$/);
  assert.doesNotMatch(
    s.headline + s.topbarLabel + s.topbarTitle + s.leaveDescription + s.badgeText + s.quitShortHint + s.paletteTitle,
    /答复已保存|可放心关窗离开|可关窗离开|后台继续运行|关窗\/⌘Q/,
  );
  assert.equal(s.sortedLoops[0].id, 'lp-wait');
  assert.ok(s.lastReachableLabel.length > 0);
});

test('deriveBackgroundSummary reports running status (never 答复已保存) when running task disconnects with zero questions', () => {
  const s = deriveBackgroundSummary({
    pendingLoops: [
      { id: 'lp-run', topicId: 'tp-run', status: 'running', round: 1, updatedAt: '2026-12-18T10:00:00Z' },
    ],
    backendHealth: { reachable: false, lastReachableAt: '2026-12-18T10:00:05Z' },
    replyReceipts: [{ topicId: 'tp-other', round: 1, questionId: 'q-other' }],
  });
  assert.equal(s.canSafeLeave, false);
  assert.equal(s.headline, '暂时联系不上执行电脑。上次同步时仍在运行。');
  assert.doesNotMatch(s.headline + s.topbarLabel + s.leaveDescription + s.paletteTitle, /答复已保存/);
});

test('deriveBackgroundSummary shows 答复已保存 only when exact topic/round/questionId receipt matches', () => {
  const mismatch = deriveBackgroundSummary({
    pendingLoops: [
      { id: 'lp-wait', topicId: 'tp-wait', status: 'waiting_human', round: 2, questionId: 'q-2', updatedAt: '2026-12-18T10:00:00Z' },
    ],
    backendHealth: { reachable: false },
    replyReceipts: [
      { topicId: 'tp-wait', round: 1, questionId: 'q-2' },
      { topicId: 'tp-wait', round: 2, questionId: 'q-other' },
      { topicId: 'tp-other', round: 2, questionId: 'q-2' },
    ],
  });
  assert.equal(mismatch.headline, '上次同步时有 1 个问题待确认。去网页查看最新进度。');
  assert.doesNotMatch(mismatch.headline + mismatch.leaveDescription, /答复已保存/);

  const matched = deriveBackgroundSummary({
    pendingLoops: [
      { id: 'lp-wait', topicId: 'tp-wait', status: 'waiting_human', round: 2, questionId: 'q-2', updatedAt: '2026-12-18T10:00:00Z' },
    ],
    backendHealth: { reachable: false },
    replyReceipts: [{ topicId: 'tp-wait', round: 2, questionId: 'q-2' }],
  });
  assert.equal(matched.headline, '答复已保存，等执行电脑恢复后继续。');
  assert.equal(matched.canSafeLeave, false);
});

test('deriveBackgroundSummary separates mixed waiting and active counts cleanly', () => {
  const s = deriveBackgroundSummary({
    pendingLoops: [
      { id: 'lp-run', topicId: 'tp-run', status: 'running', round: 1, updatedAt: '2026-12-18T10:01:00Z' },
      { id: 'lp-wait', topicId: 'tp-wait', status: 'waiting_human', round: 1, updatedAt: '2026-12-18T10:00:00Z' },
    ],
    backendHealth: { reachable: true, lastReachableAt: '2026-12-18T10:02:00Z' },
    healthSnapshot: { activeLoops: 1, waitingLoops: 1 },
    osOverride: 'linux',
  });
  assert.equal(s.reachable, true);
  assert.equal(s.canSafeLeave, true);
  assert.equal(s.headline, '1 项待答，1 项执行中');
  assert.equal(s.sortedLoops[0].status, 'waiting_human');
  assert.doesNotMatch(s.topbarLabel + s.leaveDescription, /⌘Q|红色按钮/);
});

test('deriveBackgroundSummary distinguishes sync-only contrast', () => {
  const s = deriveBackgroundSummary({
    pendingLoops: [],
    backendHealth: { reachable: true },
    healthSnapshot: { activeLoops: 0, waitingLoops: 0, needsSyncPoll: true, pendingSyncCount: 1 },
  });
  assert.equal(s.isSyncOnly, true);
  assert.equal(s.headline, '后台同步中（暂无执行中任务）');
  assert.match(s.topbarLabel, /^后台同步中/);
});

test('buildDeliveryURL targets collab result tab when collabTopicId is present', () => {
  assert.equal(
    buildDeliveryURL('https://hub.example.com/', { status: 'in_review', collabTopicId: 'topic-42', ticketId: 'iss-1' }),
    'https://hub.example.com/#collab:topic-42?focus=result',
  );
  assert.equal(
    buildDeliveryURL('https://hub.example.com/', { status: 'in_review', ticketId: 'iss-1' }),
    'https://hub.example.com/#/issues',
  );
});

test('sortPendingLoops puts waiting_human first', () => {
  const sorted = sortPendingLoops([
    { id: '1', topicId: 't1', status: 'running', round: 1, updatedAt: '2026-12-18T10:05:00Z' },
    { id: '2', topicId: 't2', status: 'waiting_human', round: 1, updatedAt: '2026-12-18T10:00:00Z' },
  ]);
  assert.deepEqual(sorted.map(x => x.id), ['2', '1']);
});

test('buildLoopQuestionURL targets question anchor when waiting_human or questionId present', async () => {
  const { buildLoopQuestionURL, waitingLoopOwnerHint } = await import('./backgroundState.ts');
  assert.equal(
    buildLoopQuestionURL('https://hub.example.com/', { topicId: 'tp-9', questionId: 'q-3', status: 'waiting_human' }),
    'https://hub.example.com/#collab:tp-9?focus=questions&question=q-3',
  );
  assert.equal(waitingLoopOwnerHint({ forMe: true, assignee: '甲' }), '等你确认，其他成员也可协助');
  assert.equal(waitingLoopOwnerHint({ forMe: false, assignee: '甲' }), '等 甲 确认，你也可协助');
});

test('P2-03: macOS quitShortHint clarifies wake requirement without Linux/Windows mismatch', async () => {
  const { backgroundQuitShortHint } = await import('./backgroundState.ts');
  assert.equal(backgroundQuitShortHint('darwin'), '保持电脑唤醒，关窗或按 ⌘Q 后任务继续');
  assert.doesNotMatch(backgroundQuitShortHint('linux'), /⌘Q/);
});
