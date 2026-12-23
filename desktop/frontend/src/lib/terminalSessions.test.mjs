import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  EMPTY_TERMINAL_RETENTION,
  applyRetrySuccess,
  captureOutputTail,
  dismissTerminalSession,
  isAbnormalSessionExit,
  isNormalSessionExit,
  recordSessionExit,
  replacePaneSessionId,
  selectVisibleTerminalSessions,
  syncRetentionWithStateSessions,
} from './terminalSessions.ts';

const __dirname = dirname(fileURLToPath(import.meta.url));

const WT = { id: 'wt-wexam', path: '/Users/linxi/worktrees/wexam-fix' };
const OTHER_WT = { id: 'wt-other', path: '/Users/linxi/worktrees/other' };

function makeSession(overrides = {}) {
  return {
    id: 'pty-1',
    worktreeId: WT.id,
    worktreePath: WT.path,
    toolId: 'claude',
    command: 'claude',
    state: 'working',
    startedAt: '2026-12-23T10:00:00Z',
    ...overrides,
  };
}

test('Item 6: distinguishes running, normal exit (0), and abnormal exit (non-zero)', () => {
  const running = makeSession({ state: 'working' });
  const needsInput = makeSession({ state: 'needs_input' });
  const normalExit = makeSession({ state: 'exited', exitCode: 0 });
  const normalExitMissingCode = makeSession({ state: 'exited' });
  const failedExit1 = makeSession({ state: 'exited', exitCode: 1 });
  const failedExit127 = makeSession({ state: 'exited', exitCode: 127 });

  assert.equal(isAbnormalSessionExit(running), false);
  assert.equal(isAbnormalSessionExit(needsInput), false);
  assert.equal(isAbnormalSessionExit(normalExit), false);
  assert.equal(isAbnormalSessionExit(normalExitMissingCode), false);
  assert.equal(isNormalSessionExit(normalExit), true);
  assert.equal(isNormalSessionExit(normalExitMissingCode), true);

  assert.equal(isAbnormalSessionExit(failedExit1), true);
  assert.equal(isAbnormalSessionExit(failedExit127), true);
  assert.equal(isNormalSessionExit(failedExit1), false);
});

test('Item 6: running sessions stay visible and normal exit (0) cleans up cleanly', () => {
  const running = makeSession({ id: 'pty-run', state: 'working', startedAt: '2026-12-23T10:01:00Z' });
  const normal = makeSession({ id: 'pty-ok', state: 'exited', exitCode: 0, startedAt: '2026-12-23T10:02:00Z' });
  const otherWt = makeSession({
    id: 'pty-other',
    worktreeId: OTHER_WT.id,
    worktreePath: OTHER_WT.path,
    state: 'working',
  });

  const retention = recordSessionExit(EMPTY_TERMINAL_RETENTION, normal, 'done\n');
  assert.deepEqual(retention.retainedFailed, {});

  const visible = selectVisibleTerminalSessions({
    sessions: [running, normal, otherWt],
    worktree: WT,
    retention,
  });
  assert.deepEqual(
    visible.map(s => s.id),
    ['pty-run'],
  );
});

test('Item 6: non-zero exit is preserved across /api/state refreshes even if backend drops the exited session', () => {
  const failed = makeSession({
    id: 'pty-fail-1',
    toolId: 'claude',
    state: 'exited',
    exitCode: 1,
    startedAt: '2026-12-23T10:05:00Z',
  });
  const rawErr = 'Error: ANTHROPIC_API_KEY invalid or CLI failed to initialize\r\n';

  // 1. Captured via WebSocket exit event
  let retention = recordSessionExit(EMPTY_TERMINAL_RETENTION, failed, rawErr, '2026-12-23T10:05:02Z');
  assert.equal(retention.retainedFailed['pty-fail-1']?.exitCode, 1);
  assert.equal(retention.retainedFailed['pty-fail-1']?.outputTail, rawErr);

  // 2. Visible when backend still lists the exited session
  let visible = selectVisibleTerminalSessions({
    sessions: [failed],
    worktree: WT,
    retention,
  });
  assert.equal(visible.length, 1);
  assert.equal(visible[0].id, 'pty-fail-1');
  assert.equal(visible[0].state, 'exited');
  assert.equal(visible[0].exitCode, 1);

  // 3. STILL visible with fallback exitCode & outputTail even if backend drops it from /api/state
  retention = syncRetentionWithStateSessions(retention, []);
  visible = selectVisibleTerminalSessions({
    sessions: [],
    worktree: WT,
    retention,
  });
  assert.equal(visible.length, 1);
  assert.equal(visible[0].id, 'pty-fail-1');
  assert.equal(visible[0].exitCode, 1);
  assert.equal(retention.retainedFailed['pty-fail-1']?.outputTail, rawErr);

  // 4. Backend-first abnormal exit (before WS exit arrived) is also auto-snapshotted on /api/state sync
  const fastFail = makeSession({
    id: 'pty-fast-127',
    toolId: 'codex',
    state: 'exited',
    exitCode: 127,
    startedAt: '2026-12-23T10:06:00Z',
  });
  const synced = syncRetentionWithStateSessions(EMPTY_TERMINAL_RETENTION, [fastFail], {
    'pty-fast-127': 'zsh: command not found: codex\r\n',
  });
  assert.equal(synced.retainedFailed['pty-fast-127']?.exitCode, 127);
  assert.match(synced.retainedFailed['pty-fast-127']?.outputTail || '', /command not found/);
});

test('Item 6: explicit user dismiss removes failed pane and prevents /api/state resurrection', () => {
  const failed = makeSession({ id: 'pty-fail-dismiss', state: 'exited', exitCode: 2 });
  let retention = recordSessionExit(EMPTY_TERMINAL_RETENTION, failed, 'fatal: auth failed\n');

  // Dismissed by user clicking 「关闭」
  retention = dismissTerminalSession(retention, 'pty-fail-dismiss');
  assert.equal(retention.retainedFailed['pty-fail-dismiss'], undefined);
  assert.ok(retention.dismissedIds.includes('pty-fail-dismiss'));

  // Even if backend /api/state still returns the exited session, it MUST stay dismissed
  retention = syncRetentionWithStateSessions(retention, [failed]);
  const visible = selectVisibleTerminalSessions({
    sessions: [failed],
    worktree: WT,
    retention,
  });
  assert.deepEqual(visible, []);
});

test('Item 6: retry success clears failed session and replaces pane slot; failed retry preserves failure context', () => {
  const failed = makeSession({ id: 'pty-fail-retry', state: 'exited', exitCode: 1 });
  const other = makeSession({ id: 'pty-alive', state: 'working' });
  const retention = recordSessionExit(EMPTY_TERMINAL_RETENTION, failed, 'stderr: rate limit\n');
  const paneSessionIds = ['pty-alive', 'pty-fail-retry'];

  // Before retry succeeds (or if retry throws), retention is untouched and failed pane stays visible
  const beforeVisible = selectVisibleTerminalSessions({
    sessions: [other, failed],
    worktree: WT,
    retention,
  });
  assert.deepEqual(
    beforeVisible.map(s => s.id).sort(),
    ['pty-alive', 'pty-fail-retry'],
  );

  // Once retry succeeds with new session 'pty-new-2', failed session is cleared and swapped in-place
  const next = applyRetrySuccess({
    retention,
    paneSessionIds,
    failedSessionId: 'pty-fail-retry',
    newSessionId: 'pty-new-2',
    layoutCount: 2,
  });
  assert.equal(next.preferredSessionId, 'pty-new-2');
  assert.deepEqual(next.paneSessionIds, ['pty-alive', 'pty-new-2']);
  assert.equal(next.retention.retainedFailed['pty-fail-retry'], undefined);
  assert.ok(next.retention.dismissedIds.includes('pty-fail-retry'));

  const restarted = makeSession({ id: 'pty-new-2', state: 'working', startedAt: '2026-12-23T10:10:00Z' });
  const afterVisible = selectVisibleTerminalSessions({
    sessions: [other, failed, restarted],
    worktree: WT,
    retention: next.retention,
  });
  assert.deepEqual(
    afterVisible.map(s => s.id),
    ['pty-new-2', 'pty-alive'],
  );

  // replacePaneSessionId prepends if old session wasn't pinned
  assert.deepEqual(replacePaneSessionId(['pty-alive'], 'pty-missing', 'pty-new-3', 2), [
    'pty-new-3',
    'pty-alive',
  ]);
});

test('Item 6: captureOutputTail bounds memory while keeping latest raw error output', () => {
  const head = 'a'.repeat(100);
  const tail = 'ERROR: authentication failed (exit 1)\n';
  const bounded = captureOutputTail(head, tail, 50);
  assert.equal(bounded.length, 50);
  assert.ok(bounded.endsWith(tail));
});

test('Item 6 structural guard: TerminalGrid renders failure badge, 重试启动, 关闭, and App preserves non-zero exits', () => {
  const gridSrc = readFileSync(resolve(__dirname, '../components/TerminalGrid.tsx'), 'utf8');
  const appSrc = readFileSync(resolve(__dirname, '../App.tsx'), 'utf8');

  assert.match(gridSrc, /data-wb="pty-exit-badge"/);
  assert.match(gridSrc, /启动失败 · 退出码/);
  assert.match(gridSrc, /data-wb="pty-retry-btn"/);
  assert.match(gridSrc, /重试启动/);
  assert.match(gridSrc, /data-wb="pty-close-failed-btn"/);
  assert.match(gridSrc, /关闭/);
  assert.match(appSrc, /selectVisibleTerminalSessions/);
  assert.match(appSrc, /syncRetentionWithStateSessions/);
  assert.match(appSrc, /retryFailedSession/);
  assert.match(appSrc, /dismissFailedSession/);
});
