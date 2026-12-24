import type {
  BridgeStatus,
  CancelLoopGuard,
  CancelLoopResult,
  ContextSnippet,
  ContextStaleStatus,
  DistillationReport,
  MaterializeResult,
  PTYSessionSummary,
  PendingCollabLoop,
  QuitResult,
  RemoteSnapshot,
  RiskCheckResult,
  StateResponse,
  TasteAtom,
  WorkspaceSessionSync,
} from './types';
export type { OnboardingStatus as OnboardingSessionStatus, OnboardingUserInfo } from './onboarding';

declare global {
  interface Window {
    go?: {
      main?: {
        App?: {
          GetBridgeURL: () => Promise<string>;
          PickRepoFolder: () => Promise<string>;
          OpenExternalURL: (url: string) => Promise<void>;
          HandleDeepLink: (url: string) => Promise<void>;
          QuitAndStopDaemon?: () => Promise<void>;
          GetBridgeStatus?: () => Promise<BridgeStatus>;
          RequestQuit?: (stopDaemon: boolean) => Promise<QuitResult>;
        };
      };
    };
    runtime?: {
      EventsOn?: (eventName: string, cb: (...args: unknown[]) => void) => () => void;
    };
  }
}

let cachedBridgeURL = '';

export async function getBridgeURL(): Promise<string> {
  if (cachedBridgeURL) return cachedBridgeURL;
  try {
    const url = await window.go?.main?.App?.GetBridgeURL();
    if (url) {
      cachedBridgeURL = url.replace(/\/$/, '');
      return cachedBridgeURL;
    }
  } catch {
    // fallback in browser dev preview
  }
  cachedBridgeURL = 'http://127.0.0.1:17390';
  return cachedBridgeURL;
}

export async function getWSBase(): Promise<string> {
  const httpURL = await getBridgeURL();
  return httpURL.replace(/^http/i, 'ws');
}

export async function pickRepoFolder(): Promise<string> {
  if (window.go?.main?.App?.PickRepoFolder) {
    return await window.go.main.App.PickRepoFolder();
  }
  return '';
}

export function openExternalURL(url: string): void {
  if (typeof window === 'undefined') return;
  if (window.go?.main?.App?.OpenExternalURL) {
    void window.go.main.App.OpenExternalURL(url);
    return;
  }
  window.open(url, '_blank', 'noopener,noreferrer');
}

export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;
  readonly dirtyFiles?: string[];
  readonly data?: Record<string, unknown>;
  constructor(
    message: string,
    status: number,
    code?: string,
    dirtyFiles?: string[],
    data?: Record<string, unknown>,
  ) {
    super(message);
    this.status = status;
    this.code = code;
    this.dirtyFiles = dirtyFiles;
    this.data = data;
  }
}

export function isValidStateResponse(v: unknown): v is StateResponse {
  if (!v || typeof v !== 'object') return false;
  const obj = v as Record<string, unknown>;
  return Array.isArray(obj.worktrees);
}

async function req<T>(path: string, opts: RequestInit & { timeoutMs?: number } = {}): Promise<T> {
  const { timeoutMs, ...fetchOpts } = opts;
  const base = await getBridgeURL();
  const ac = !fetchOpts.signal && timeoutMs && timeoutMs > 0 ? new AbortController() : null;
  const timer = ac ? window.setTimeout(() => ac.abort(new Error('Companion 请求超时')), timeoutMs) : 0;
  try {
    const res = await fetch(base + path, {
      headers: { 'Content-Type': 'application/json', ...(fetchOpts.headers || {}) },
      ...fetchOpts,
      signal: fetchOpts.signal ?? ac?.signal,
    });
    if (!res.ok) {
      const errData = (await res.json().catch(() => ({}))) as Record<string, unknown>;
      const errMsg = typeof errData.error === 'string' && errData.error ? errData.error : `HTTP ${res.status}`;
      const code = typeof errData.code === 'string' ? errData.code : undefined;
      const dirtyFiles = Array.isArray(errData.dirtyFiles) ? (errData.dirtyFiles as string[]) : undefined;
      throw new ApiError(errMsg, res.status, code, dirtyFiles, errData);
    }
    if (res.status === 204) {
      return {} as T;
    }
    // P1-2 (statelag): NEVER swallow AbortError or truncated JSON body reads on HTTP 200 responses
    // as `{}` — throwing preserves the previous valid React state instead of crashing on undefined fields.
    let data: unknown;
    try {
      data = await res.json();
    } catch (err) {
      if (ac?.signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
        throw new ApiError('Companion 响应正文读取超时', 408, 'body_timeout');
      }
      throw new ApiError(
        err instanceof Error ? `Companion 响应解析失败: ${err.message}` : 'Companion 响应解析失败',
        res.status,
        'invalid_json',
      );
    }
    return data as T;
  } finally {
    if (timer) window.clearTimeout(timer);
  }
}

export const companionApi = {
  fetchHealth: (timeoutMs = 1200) =>
    req<{
      ok: boolean;
      activeLoops?: number;
      waitingLoops?: number;
      needsSyncPoll?: boolean;
      pendingSyncCount?: number;
      recentFinishedLoops?: Array<{
        topicId: string;
        loopId?: string;
        round?: number;
        status?: string;
        finishedAt?: string;
      }>;
    }>('/api/health', { timeoutMs }),
  fetchState: async () => {
    const data = await req<StateResponse>('/api/state', { timeoutMs: 3000 });
    if (!isValidStateResponse(data)) {
      throw new ApiError('Companion 状态快照不完整（缺少 worktrees）', 502, 'incomplete_state');
    }
    return data;
  },
  fetchRemote: (projectId = '') =>
    req<RemoteSnapshot>('/api/remote' + (projectId ? `?projectId=${encodeURIComponent(projectId)}` : '')),
  fetchKB: (projectId = '', q = '', signal?: AbortSignal, worktreeId = '') =>
    req<{ ok: boolean; snippets: ContextSnippet[]; warnings?: string[]; contextStale?: ContextStaleStatus }>(
      `/api/kb?projectId=${encodeURIComponent(projectId)}&worktreeId=${encodeURIComponent(worktreeId)}&q=${encodeURIComponent(q)}`,
      { signal },
    ),
  materializeContext: (body: {
    worktreeId: string;
    projectId?: string;
    snippets: ContextSnippet[];
    selectedKeys?: string[];
    expectedSnippets?: Array<{ key: string; version?: number; contentSha256?: string }>;
    verifyCatalog?: boolean;
    mode?: 'safe' | 'append' | 'preserve_and_replace' | 'backup_and_replace' | 'clear_managed_only' | 'replace';
    clear?: boolean;
    expectedExistingSha256?: string;
    expectedExistingExists?: boolean;
    injectSessionId?: string;
    extraNote?: string;
  }) => req<{ ok: boolean; result: MaterializeResult }>('/api/context/materialize', { method: 'POST', body: JSON.stringify(body) }),
  createWorktree: (body: { repoPath: string; branch: string; baseBranch?: string; projectId?: string; localOnly?: boolean }) =>
    req<{ ok: boolean; worktree: { id: string } }>('/api/worktrees', { method: 'POST', body: JSON.stringify(body) }),
  removeWorktree: (id: string, opts?: { force?: boolean; keepFiles?: boolean }) => {
    const query = opts?.keepFiles ? '?keepFiles=1' : opts?.force ? '?force=1' : '';
    return req<{ ok: boolean }>(`/api/worktrees/${encodeURIComponent(id)}${query}`, { method: 'DELETE' });
  },
  fetchDiff: (id: string) =>
    req<{ diff: { diffStat: string; statusShort: string }; handoff: string }>(`/api/worktrees/${encodeURIComponent(id)}/diff`),
  runRiskCheck: (id: string) =>
    req<RiskCheckResult>(`/api/worktrees/${encodeURIComponent(id)}/risk-check`, { method: 'POST' }),
  ejectRemote: (body: { reviewId?: string; ticketId?: string; projectId?: string; repositoryId?: string; repoPath?: string; prompt?: string; noWake?: boolean }) =>
    req<{ worktree?: { id: string; path: string } }>('/api/eject', { method: 'POST', body: JSON.stringify(body) }),
  wakeDesktop: (body: { worktreeId: string; tool?: string; inTerminal?: boolean }) =>
    req<{ ok: boolean }>('/api/wake', { method: 'POST', body: JSON.stringify(body) }),
  startPTY: (body: { worktreeId: string; tool: string; prompt?: string; topicId?: string; cols: number; rows: number }) =>
    req<{
      ok: boolean;
      session: PTYSessionSummary;
      contextSkipped?: boolean;
      contextStale?: ContextStaleStatus;
      contextWarning?: string;
    }>('/api/pty/sessions', { method: 'POST', body: JSON.stringify(body) }),
  killPTY: (id: string) => req<{ ok: boolean }>(`/api/pty/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  fetchDistillReport: () => req<{ ok: boolean; report: DistillationReport }>('/api/distill/report?refresh=1'),
  fetchWorkspaceSessions: (scope: 'mine' | 'team' = 'mine', projectId = '') =>
    req<{ ok: boolean; items: WorkspaceSessionSync[]; currentDeviceId?: string }>(
      `/api/workspace-sessions?scope=${encodeURIComponent(scope)}${projectId ? `&projectId=${encodeURIComponent(projectId)}` : ''}`,
      { timeoutMs: 4000 },
    ),
  pushWorkspaceSessions: (body: { worktreeId?: string; projectId?: string; summary?: string; keyWork?: boolean; notifyTeam?: boolean } = {}) =>
    req<{ ok: boolean; items: WorkspaceSessionSync[]; notified?: number }>('/api/workspace-sessions/push', {
      method: 'POST',
      body: JSON.stringify(body),
      timeoutMs: 12000,
    }),
  resumeWorkspaceSession: (body: { syncId: string; toolId?: string; wake?: boolean }) =>
    req<{ ok: boolean; result: { worktree?: { id: string; path: string }; handoffPath?: string; session?: PTYSessionSummary } }>(
      '/api/workspace-sessions/resume',
      { method: 'POST', body: JSON.stringify(body), timeoutMs: 30000 },
    ),
  notifyWorkspaceSession: (id: string, body: { projectId?: string; note?: string } = {}) =>
    req<{ ok: boolean; queued: number }>(`/api/workspace-sessions/${encodeURIComponent(id)}/notify`, {
      method: 'POST',
      body: JSON.stringify(body),
      timeoutMs: 8000,
    }),
  saveTasteAtom: (atom: Partial<TasteAtom>) =>
    req<{ ok: boolean; atom: TasteAtom }>('/api/distill/atoms', { method: 'POST', body: JSON.stringify(atom) }),
  publishTasteAtom: (atom: TasteAtom, projectId = '') =>
    req<{ ok: boolean; atom: TasteAtom }>('/api/distill/publish', { method: 'POST', body: JSON.stringify({ atom, projectId }) }),
  updateConfig: (body: Record<string, unknown>) =>
    req<{ ok: boolean }>('/api/config', { method: 'PUT', body: JSON.stringify(body) }),
  toggleRunner: (running: boolean) =>
    req<{ ok: boolean }>(running ? '/api/runner/stop' : '/api/runner/start', { method: 'POST' }),
  installProtocol: () => req<{ ok: boolean; path: string }>('/api/install-protocol', { method: 'POST', body: '{}' }),
  fetchPendingLoops: () => req<{ ok: boolean; loops: PendingCollabLoop[] }>('/api/collab/loops', { timeoutMs: 1500 }),
  cancelCollabLoop: (topicId: string, guard: CancelLoopGuard) =>
    req<CancelLoopResult>(`/api/collab/topics/${encodeURIComponent(topicId)}/loop/cancel`, {
      method: 'POST',
      body: JSON.stringify(guard),
    }),
};
