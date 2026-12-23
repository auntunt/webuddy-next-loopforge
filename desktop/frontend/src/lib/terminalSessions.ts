import type { PTYSessionSummary } from './types.ts';

export interface WorktreeRef {
  id: string;
  path: string;
}

export interface FailedSessionSnapshot {
  session: PTYSessionSummary;
  exitCode: number;
  outputTail: string;
  failedAt: string;
}

export interface TerminalRetentionState {
  retainedFailed: Record<string, FailedSessionSnapshot>;
  dismissedIds: string[];
}

export const EMPTY_TERMINAL_RETENTION: TerminalRetentionState = {
  retainedFailed: {},
  dismissedIds: [],
};

const DEFAULT_MAX_OUTPUT_TAIL_CHARS = 16000;

export function isAbnormalSessionExit(
  session: Pick<PTYSessionSummary, 'state' | 'exitCode'> | null | undefined,
): boolean {
  if (!session) return false;
  return session.state === 'exited' && (session.exitCode ?? 0) !== 0;
}

export function isNormalSessionExit(
  session: Pick<PTYSessionSummary, 'state' | 'exitCode'> | null | undefined,
): boolean {
  if (!session) return false;
  return session.state === 'exited' && (session.exitCode ?? 0) === 0;
}

export function captureOutputTail(
  prev: string,
  chunk: string,
  maxChars = DEFAULT_MAX_OUTPUT_TAIL_CHARS,
): string {
  if (!chunk) return prev;
  const combined = prev + chunk;
  if (combined.length <= maxChars) return combined;
  return combined.slice(combined.length - maxChars);
}

function sessionMatchesWorktree(session: PTYSessionSummary, wt: WorktreeRef): boolean {
  return session.worktreePath === wt.path && (!session.worktreeId || session.worktreeId === wt.id);
}

/**
 * Record an exited session in retention state ONLY when it exited abnormally (non-zero exitCode)
 * and has not already been explicitly dismissed by the user. Normal exits (exitCode === 0) are
 * never retained.
 */
export function recordSessionExit(
  state: TerminalRetentionState,
  session: PTYSessionSummary,
  outputTail = '',
  now = new Date().toISOString(),
): TerminalRetentionState {
  if (!isAbnormalSessionExit(session)) {
    // Normal exit (0): clean up any stale entry for this id.
    if (!state.retainedFailed[session.id]) return state;
    const nextFailed = { ...state.retainedFailed };
    delete nextFailed[session.id];
    return { ...state, retainedFailed: nextFailed };
  }
  if (state.dismissedIds.includes(session.id)) {
    return state;
  }
  const existing = state.retainedFailed[session.id];
  const exitCode = session.exitCode ?? 1;
  return {
    ...state,
    retainedFailed: {
      ...state.retainedFailed,
      [session.id]: {
        session: { ...session, state: 'exited', exitCode },
        exitCode,
        outputTail: outputTail || existing?.outputTail || '',
        failedAt: existing?.failedAt || now,
      },
    },
  };
}

/**
 * Explicitly dismiss a failed session (user clicked "关闭" or retry succeeded).
 * Adds the id to `dismissedIds` so subsequent `/api/state` polls never resurrect it.
 */
export function dismissTerminalSession(
  state: TerminalRetentionState,
  sessionId: string,
): TerminalRetentionState {
  const id = (sessionId || '').trim();
  if (!id) return state;
  const nextFailed = { ...state.retainedFailed };
  delete nextFailed[id];
  const dismissedIds = state.dismissedIds.includes(id)
    ? state.dismissedIds
    : [...state.dismissedIds, id];
  return {
    retainedFailed: nextFailed,
    dismissedIds,
  };
}

/**
 * Reconcile a newly fetched `/api/state` sessions list with retained failed snapshots:
 * - Automatically snapshots any newly observed non-zero exited sessions not dismissed by user.
 * - Preserves previously retained failed snapshots even if the backend drops them from `/api/state`.
 */
export function syncRetentionWithStateSessions(
  state: TerminalRetentionState,
  backendSessions: PTYSessionSummary[],
  outputTailsBySessionId: Record<string, string> = {},
  now = new Date().toISOString(),
): TerminalRetentionState {
  let next = state;
  for (const s of backendSessions) {
    if (isAbnormalSessionExit(s) && !next.dismissedIds.includes(s.id)) {
      const existing = next.retainedFailed[s.id];
      const tail = outputTailsBySessionId[s.id] || existing?.outputTail || '';
      if (
        !existing ||
        existing.exitCode !== (s.exitCode ?? 1) ||
        (tail && tail !== existing.outputTail)
      ) {
        next = recordSessionExit(next, s, tail, now);
      }
    }
  }
  return next;
}

/**
 * Select ONLY currently running (non-exited) sessions for a worktree — used when looking for
 * an active agent session to reuse for handoff/continue.
 */
export function selectRunningTerminalSessions(
  sessions: PTYSessionSummary[],
  worktree: WorktreeRef | null,
): PTYSessionSummary[] {
  if (!worktree) return [];
  return sessions
    .filter((s) => s.state !== 'exited' && sessionMatchesWorktree(s, worktree))
    .sort((a, b) => b.startedAt.localeCompare(a.startedAt) || b.id.localeCompare(a.id));
}

/**
 * Select sessions to display in the TerminalGrid for the given worktree:
 * - Always keeps running (`state !== 'exited'`) sessions for this worktree.
 * - Keeps non-zero exited (`state === 'exited' && exitCode !== 0`) sessions until user dismisses
 *   them or retries successfully.
 * - Falls back to `retainedFailed` snapshots if the backend has already pruned the exited session
 *   from `/api/state`.
 * - Excludes normal exits (`exitCode === 0`) and explicitly dismissed sessions.
 */
export function selectVisibleTerminalSessions(params: {
  sessions: PTYSessionSummary[];
  worktree: WorktreeRef | null;
  retention?: TerminalRetentionState;
}): PTYSessionSummary[] {
  const { sessions, worktree, retention = EMPTY_TERMINAL_RETENTION } = params;
  if (!worktree) return [];

  const dismissed = new Set(retention.dismissedIds);
  const byId = new Map<string, PTYSessionSummary>();

  for (const s of sessions) {
    if (!sessionMatchesWorktree(s, worktree)) continue;
    if (s.state !== 'exited') {
      byId.set(s.id, s);
    } else if (isAbnormalSessionExit(s) && !dismissed.has(s.id)) {
      byId.set(s.id, s);
    }
  }

  for (const [id, snap] of Object.entries(retention.retainedFailed)) {
    if (dismissed.has(id)) continue;
    if (byId.has(id)) continue;
    if (!sessionMatchesWorktree(snap.session, worktree)) continue;
    byId.set(id, { ...snap.session, state: 'exited', exitCode: snap.exitCode });
  }

  return Array.from(byId.values()).sort(
    (a, b) => b.startedAt.localeCompare(a.startedAt) || b.id.localeCompare(a.id),
  );
}

/**
 * Replace an old failed session ID in-place inside `paneSessionIds` with the newly launched
 * retry session ID (or prepend it if the old ID was not pinned).
 */
export function replacePaneSessionId(
  paneSessionIds: string[],
  oldSessionId: string,
  newSessionId: string,
  layoutCount: number,
): string[] {
  const withoutNew = paneSessionIds.filter((id) => id !== newSessionId);
  const idx = withoutNew.indexOf(oldSessionId);
  if (idx >= 0) {
    const next = [...withoutNew];
    next[idx] = newSessionId;
    return next.slice(0, layoutCount);
  }
  return [newSessionId, ...withoutNew.filter((id) => id !== oldSessionId)].slice(0, layoutCount);
}

/**
 * Complete a retry transition: ONLY call after `startPTY` succeeds.
 * Dismisses the failed session and swaps the new running session into its pane slot.
 */
export function applyRetrySuccess(params: {
  retention: TerminalRetentionState;
  paneSessionIds: string[];
  failedSessionId: string;
  newSessionId: string;
  layoutCount: number;
}): {
  retention: TerminalRetentionState;
  paneSessionIds: string[];
  preferredSessionId: string;
} {
  const { retention, paneSessionIds, failedSessionId, newSessionId, layoutCount } = params;
  return {
    retention: dismissTerminalSession(retention, failedSessionId),
    paneSessionIds: replacePaneSessionId(paneSessionIds, failedSessionId, newSessionId, layoutCount),
    preferredSessionId: newSessionId,
  };
}
