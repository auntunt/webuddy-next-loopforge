import type { RemoteSnapshot, StateResponse } from './types';

export interface OnboardingUserInfo {
  id: number;
  loginName: string;
  chineseName?: string;
  isGuest?: boolean;
  isAdmin?: boolean;
  feishuOpenId?: string;
  feishuUnionId?: string;
  feishuUserId?: string;
}

export interface OnboardingTeamInfo {
  id: string;
  name: string;
  slug?: string;
  role?: string;
  memberCount?: number;
}

export interface OnboardingProjectInfo {
  id: string;
  key: string;
  name: string;
  description?: string;
  defaultRepositoryId?: string;
  hasRepository?: boolean;
  runnable?: boolean;
  runnableReason?: string;
  onlineRunners?: number;
  onlineCompanions?: number;
}

export interface OnboardingDeviceSummary {
  onlineCount?: number;
  ownOnlineCount?: number;
  teamOnlineCount?: number;
  dutyOnlineCount?: number;
}

export interface OnboardingStatus {
  teamConnected: boolean;
  tokenConfigured: boolean;
  serverUrl: string;
  user?: OnboardingUserInfo;
  team?: OnboardingTeamInfo;
  projects: OnboardingProjectInfo[];
  devices?: OnboardingDeviceSummary;
  deviceOnline: boolean;
  localExecutionEnabled: boolean;
  localToolsCount: number;
  worktreeCount: number;
  runnableProjectCount: number;
  checkedAt?: string;
  code?: string;
  error?: string;
}

export interface OnboardingJoinResult {
  ok: boolean;
  joined: boolean;
  serverUrl: string;
  kind?: string;
  user: OnboardingUserInfo;
  team: OnboardingTeamInfo;
  projects: OnboardingProjectInfo[];
  devices?: OnboardingDeviceSummary;
  topicId?: string;
  projectId?: string;
  status: OnboardingStatus;
}

export interface DeepLinkEventPayload {
  ok?: boolean;
  action?: string;
  readOnly?: boolean;
  topicId?: string;
  topicTitle?: string;
  projectId?: string;
  checkpointId?: string;
  worktreeId?: string;
  worktreePath?: string;
  worktree?: { id?: string; path?: string };
  collabMode?: string;
  serverUrl?: string;
  verified?: boolean;
  located?: boolean;
  requiresPairing?: boolean;
  paired?: boolean;
  user?: OnboardingUserInfo;
  team?: OnboardingTeamInfo;
  projects?: OnboardingProjectInfo[];
  wokeTool?: string;
  code?: string;
  error?: string;
  message?: string;
}

export interface PendingTopicTarget {
  topicId: string;
  projectId?: string;
  serverUrl?: string;
  topicTitle?: string;
  verified?: boolean;
}

export interface OnboardingValidationInput {
  mode: 'invite' | 'token' | 'settings';
  serverUrl: string;
  inviteCode?: string;
  apiToken?: string;
  hasExistingSession: boolean;
}

export interface OnboardingValidationResult {
  ok: boolean;
  code?: string;
  error?: string;
  normalizedServerUrl?: string;
  normalizedInviteCode?: string;
  preserveExistingSession?: boolean;
}

export interface StatusPill {
  state: 'ok' | 'warn' | 'off' | 'checking';
  label: string;
  detail: string;
}

export interface ConnectionStatusMatrix {
  team: StatusPill;
  device: StatusPill;
  project: StatusPill;
  userName: string;
  teamName: string;
  projectNames: string[];
  joined: boolean;
}

export interface DeepLinkResolution {
  kind:
    | 'locate_topic'
    | 'stash_topic_for_pairing'
    | 'stash_topic_for_view_init'
    | 'pair_success'
    | 'pair_error'
    | 'topic_error'
    | 'legacy_action'
    | 'legacy_error'
    | 'continue'
    | 'ignore';
  readOnly: boolean;
  topicId?: string;
  topicTitle?: string;
  projectId?: string;
  checkpointId?: string;
  worktreeId?: string;
  worktreePath?: string;
  serverUrl?: string;
  verified?: boolean;
  openOnboardingModal?: boolean;
  shouldReloadState?: boolean;
  message?: string;
  code?: string;
}

const SENSITIVE_PATTERNS = [
  /\bafp_[A-Za-z0-9_-]{6,}\b/g,
  /\bWB[P]?-[A-Z0-9]{3,}(?:-[A-Z0-9]{3,}){1,4}\b/gi,
  /([?&](?:code|pairCode|pair_code|inviteCode|invite_code|token|apiToken|api_token|sessionToken|secret|password)=)[^&#\s]+/gi,
];

/** Redacts tokens, invite codes, and pairing codes so secrets never appear in logs, toasts, or screenshots. */
export function redactSensitiveText(input: string): string {
  let out = String(input || '');
  out = out.replace(SENSITIVE_PATTERNS[0], '[REDACTED_TOKEN]');
  out = out.replace(SENSITIVE_PATTERNS[1], '[REDACTED_CODE]');
  out = out.replace(SENSITIVE_PATTERNS[2], '$1[REDACTED]');
  return out;
}

/** Validates http/https team server URL. */
export function normalizeServerUrl(raw: string): string | null {
  const trimmed = String(raw || '').trim().replace(/\/+$/, '');
  if (!trimmed) return null;
  try {
    const u = new URL(trimmed);
    if ((u.protocol !== 'http:' && u.protocol !== 'https:') || !u.hostname) {
      return null;
    }
    return trimmed;
  } catch {
    return null;
  }
}

/** Builds the browser Feishu OAuth login URL that redirects back to /start?auto_pair=1 for desktop pairing. */
export function buildFeishuConnectURL(serverUrl: string): string | null {
  const normalized = normalizeServerUrl(serverUrl);
  if (!normalized) return null;
  return `${normalized}/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1`;
}

/** Picks the primary Feishu identifier for UI display (prefers OpenID, falls back to UnionID / UserID). */
export function resolveFeishuDisplayId(user?: OnboardingUserInfo | null): string {
  if (!user) return '';
  return (
    String(user.feishuOpenId || '').trim() ||
    String(user.feishuUnionId || '').trim() ||
    String(user.feishuUserId || '').trim()
  );
}

/**
 * Enforces P0-1 onboarding validation rules before calling Companion APIs:
 * - Unconfigured client submitting blank invite code or blank token MUST be rejected.
 * - Already connected client submitting blank token/code in settings mode MUST preserve the existing session.
 */
export function validateOnboardingSubmission(input: OnboardingValidationInput): OnboardingValidationResult {
  const normalizedServerUrl = normalizeServerUrl(input.serverUrl);
  if (!normalizedServerUrl) {
    return {
      ok: false,
      code: 'invalid_server_url',
      error: '请输入有效的团队服务器地址（需以 http:// 或 https:// 开头）',
    };
  }

  const trimmedInvite = String(input.inviteCode || '').trim();
  const trimmedToken = String(input.apiToken || '').trim();

  if (input.mode === 'invite') {
    if (!trimmedInvite) {
      return {
        ok: false,
        code: 'invite_code_required',
        error: '请输入管理员发放的短期一次性邀请码后再加入团队',
      };
    }
    return {
      ok: true,
      normalizedServerUrl,
      normalizedInviteCode: trimmedInvite,
    };
  }

  if (input.mode === 'token') {
    if (!trimmedToken) {
      if (!input.hasExistingSession) {
        return {
          ok: false,
          code: 'credential_required',
          error: '尚未连接团队，请输入短期邀请码或有效凭证后再连接（留空不能完成入组）',
        };
      }
      return {
        ok: true,
        normalizedServerUrl,
        preserveExistingSession: true,
      };
    }
    return {
      ok: true,
      normalizedServerUrl,
      preserveExistingSession: false,
    };
  }

  // mode === 'settings'
  if (!input.hasExistingSession && !trimmedToken) {
    return {
      ok: false,
      code: 'credential_required',
      error: '当前尚未加入团队，请先输入短期邀请码加入，或填写有效凭证',
    };
  }
  return {
    ok: true,
    normalizedServerUrl,
    preserveExistingSession: input.hasExistingSession && !trimmedToken,
  };
}

/** Maps backend onboarding & deep-link error codes to clear, retryable Chinese messages without leaking secrets. */
export function formatOnboardingError(code?: string, fallback?: string): string {
  switch (String(code || '').trim()) {
    case 'invite_code_required':
      return '请输入管理员发放的短期一次性邀请码后再加入团队';
    case 'credential_required':
      return '尚未连接团队，请输入短期邀请码或有效凭证后再连接';
    case 'invalid_server_url':
      return '请输入有效的团队服务器地址（需以 http:// 或 https:// 开头）';
    case 'invite_invalid':
      return '邀请码无效，请核对后在当前窗口重新输入';
    case 'invite_expired':
      return '该邀请码已过期，请联系管理员重新生成后重试';
    case 'invite_already_used':
      return '该邀请码已被使用，每个邀请码仅可使用一次，请向管理员获取新邀请码';
    case 'invite_revoked':
      return '该邀请码已被取消，请联系管理员重新发放';
    case 'server_unreachable':
      return '无法连接到团队服务器，请检查服务器地址或网络后重试';
    case 'verification_incomplete':
      return '未能从目标服务器确认当前成员、所属团队与可访问项目，暂未标记为已入组，请重试';
    case 'unauthorized':
      return '团队会话无效或已过期，请输入新的短期邀请码重新加入';
    case 'topic_forbidden':
      return '当前账号无权访问该议题或所属项目';
    case 'topic_project_mismatch':
      return '议题所属项目与链接声明的项目不一致，已拒绝打开';
    case 'topic_not_found':
      return '未找到对应议题，请核对链接是否有效';
    case 'credential_in_url_forbidden':
      return '安全拦截：禁止在 webuddy:// 链接中传递长期凭据，请使用短期一次性邀请码或配对码';
    default:
      return redactSensitiveText(fallback || '连接失败，请核对团队地址与邀请码后重试');
  }
}

/**
 * Computes three clearly separated status indicators:
 * 1. Team connected (who I am + which team I belong to)
 * 2. Device online (this computer's local companion daemon & optional local execution state)
 * 3. Project runnable (accessible projects & whether duty/team execution capacity is ready)
 */
export function deriveConnectionStatusMatrix(input: {
  checked: boolean;
  backendReachable: boolean;
  state: StateResponse | null;
  remote: RemoteSnapshot | null;
  onboarding: OnboardingStatus | null;
  stale: boolean;
}): ConnectionStatusMatrix {
  const { checked, backendReachable, state, remote, onboarding, stale } = input;
  const offline = checked && !backendReachable;
  const checking = !checked || (!state && !offline);

  const remoteVerified = Boolean(remote && remote.authOk && !remote.user?.isGuest && (remote.reachable || stale));
  const onboardingVerified = Boolean(onboarding?.teamConnected && onboarding?.user && !onboarding.user.isGuest);
  const joined = !offline && (onboardingVerified || (remoteVerified && !stale));

  const user = onboardingVerified ? onboarding?.user : remoteVerified ? remote?.user : undefined;
  const userName = (user?.chineseName || user?.loginName || '').trim();
  const teamName = (onboarding?.team?.name || (joined ? '默认团队空间' : '')).trim();

  const rawProjects = onboardingVerified
    ? onboarding?.projects || []
    : remoteVerified
      ? (remote?.projects || []).map(p => ({ id: p.id, key: p.key, name: p.name, runnable: undefined }))
      : [];
  const projectNames = rawProjects.map(p => (p.name || p.key || p.id).trim()).filter(Boolean);
  const runnableCount = onboardingVerified
    ? onboarding?.runnableProjectCount ?? rawProjects.filter(p => p.runnable).length
    : 0;

  let team: StatusPill;
  if (checking) {
    team = { state: 'checking', label: '团队连接检查中', detail: '正在校验团队会话' };
  } else if (offline) {
    team = { state: 'off', label: '团队暂不可同步', detail: '本机后台未连接' };
  } else if (joined) {
    team = {
      state: 'ok',
      label: teamName ? `团队已连接 · ${teamName}` : '团队已连接',
      detail: userName ? `当前成员：${userName}` : '已验证成员身份',
    };
  } else if (state?.tokenConfigured) {
    team = {
      state: 'warn',
      label: '团队连接异常',
      detail: onboarding?.error || '凭证需重新验证或团队服务暂不可达',
    };
  } else {
    team = {
      state: 'off',
      label: '尚未加入团队',
      detail: '输入短期邀请码即可加入，无需网页令牌',
    };
  }

  let device: StatusPill;
  if (checking) {
    device = { state: 'checking', label: '设备连接中', detail: '正在连接本机后台' };
  } else if (offline) {
    device = { state: 'off', label: '本机设备离线', detail: '等待恢复本地连接' };
  } else {
    const localExec = Boolean(
      onboarding?.localExecutionEnabled ||
        state?.runner?.running ||
        (state?.worktrees?.length || 0) > 0 ||
        Object.keys(state?.config?.repoPaths || {}).length > 0,
    );
    device = {
      state: 'ok',
      label: localExec ? '本机在线 · 可本地执行' : '本机在线 · 仅协作模式',
      detail: localExec
        ? '本机已开启本地工作区/执行能力'
        : '无需安装 CLI 或绑定 Git 目录即可发起需求、复核与签收',
    };
  }

  let project: StatusPill;
  if (!joined) {
    project = {
      state: 'off',
      label: '项目未加载',
      detail: '加入团队后自动加载有权限的项目',
    };
  } else if (projectNames.length === 0) {
    project = {
      state: 'warn',
      label: '暂无可访问项目',
      detail: '请联系管理员为您分配团队项目权限',
    };
  } else if (runnableCount > 0) {
    const preview = projectNames.slice(0, 2).join('、') + (projectNames.length > 2 ? ` 等 ${projectNames.length} 个` : '');
    project = {
      state: 'ok',
      label: `项目可接单 · ${preview}`,
      detail: `可访问 ${projectNames.length} 个项目，其中 ${runnableCount} 个已有在线值班机/执行设备可接单`,
    };
  } else {
    const preview = projectNames.slice(0, 2).join('、') + (projectNames.length > 2 ? ` 等 ${projectNames.length} 个` : '');
    project = {
      state: 'warn',
      label: `已加入项目 · ${preview}`,
      detail: `已加载 ${projectNames.length} 个项目（可发起协作与复核；暂未检测到在线执行设备）`,
    };
  }

  return {
    team,
    device,
    project,
    userName,
    teamName,
    projectNames,
    joined,
  };
}

/**
 * Pure deep-link event router separating:
 * - read-only `topic` locate (verifies auth & project membership, waits for view init, stashes when unpaired, NEVER creates worktree/PTY/model)
 * - one-time `pair` callback (completes pairing, opens stashed topic ONCE)
 * - preserved legacy `eject` / `open` / `wake` actions
 */
export function resolveDeepLinkEvent(
  raw: DeepLinkEventPayload | null | undefined,
  ctx: { isPaired: boolean; viewReady: boolean },
): DeepLinkResolution {
  if (!raw || typeof raw !== 'object') {
    return { kind: 'ignore', readOnly: true };
  }
  const action = String(raw.action || '').trim().toLowerCase();
  const topicId = String(raw.topicId || '').trim();
  const projectId = String(raw.projectId || '').trim();
  const serverUrl = String(raw.serverUrl || '').trim();
  const topicTitle = String(raw.topicTitle || '').trim();

  if (action === 'topic' || action === 'locate') {
    if (raw.ok === false) {
      return {
        kind: 'topic_error',
        readOnly: true,
        topicId,
        projectId,
        code: raw.code,
        message: formatOnboardingError(raw.code, raw.error || raw.message || '只读打开议题失败'),
      };
    }
    const companionVerified = raw.verified === true && !raw.requiresPairing;
    if (raw.requiresPairing || (!ctx.isPaired && !companionVerified)) {
      if (!topicId) {
        return {
          kind: 'topic_error',
          readOnly: true,
          code: 'topic_id_required',
          message: '议题链接缺少 topicId',
        };
      }
      return {
        kind: 'stash_topic_for_pairing',
        readOnly: true,
        topicId,
        projectId,
        serverUrl,
        verified: false,
        openOnboardingModal: true,
        message: '请先输入短期邀请码加入团队，完成后将自动在应用内只读打开该议题',
      };
    }
    if (!raw.verified || !topicId) {
      return {
        kind: 'topic_error',
        readOnly: true,
        topicId,
        projectId,
        code: raw.code || 'topic_unverified',
        message: formatOnboardingError(raw.code, raw.error || raw.message || '未能校验议题访问权限，未定位到议题'),
      };
    }
    if (!ctx.viewReady) {
      return {
        kind: 'stash_topic_for_view_init',
        readOnly: true,
        topicId,
        topicTitle,
        projectId,
        serverUrl,
        verified: true,
      };
    }
    return {
      kind: 'locate_topic',
      readOnly: true,
      topicId,
      topicTitle,
      projectId,
      serverUrl,
      verified: true,
      message: `已在应用内只读打开议题「${topicTitle || topicId}」`,
    };
  }

  if (action === 'pair' || action === 'join') {
    if (raw.ok === false || !raw.paired) {
      return {
        kind: 'pair_error',
        readOnly: true,
        topicId,
        projectId,
        serverUrl,
        openOnboardingModal: true,
        code: raw.code,
        message: formatOnboardingError(raw.code, raw.error || raw.message || '配对失败，请重新输入邀请码'),
      };
    }
    const who = (raw.user?.chineseName || raw.user?.loginName || '').trim();
    const team = (raw.team?.name || raw.team?.id || '').trim();
    const count = Array.isArray(raw.projects) ? raw.projects.length : 0;
    const summary = team
      ? `已加入团队「${team}」${who ? `（${who}）` : ''}${count > 0 ? ` · 已加载 ${count} 个项目` : ''}`
      : raw.message || '已完成团队配对';
    return {
      kind: 'pair_success',
      readOnly: true,
      topicId,
      topicTitle,
      projectId,
      serverUrl,
      verified: Boolean(raw.verified),
      shouldReloadState: true,
      message: summary,
    };
  }

  // Preserved legacy actions: eject / open / wake.
  if (action === 'eject' || action === 'open' || action === 'wake') {
    if (raw.ok === false) {
      return {
        kind: 'legacy_error',
        readOnly: false,
        code: raw.code,
        message: redactSensitiveText(raw.error || raw.message || '深链执行失败'),
      };
    }
    return {
      kind: 'legacy_action',
      readOnly: false,
      shouldReloadState: true,
      message: redactSensitiveText(raw.message || `已执行 webuddy://${action}`),
    };
  }

  if (action === 'continue') {
    const cpId = String(raw.checkpointId || '').trim();
    const wtId = String(raw.worktreeId || raw.worktree?.id || '').trim();
    const wtPath = String(raw.worktreePath || raw.worktree?.path || '').trim();
    if (raw.ok === false) {
      return {
        kind: 'legacy_error',
        readOnly: false,
        checkpointId: cpId,
        projectId,
        code: raw.code,
        message: redactSensitiveText(raw.error || raw.message || '恢复交接工作现场失败'),
      };
    }
    return {
      kind: 'continue',
      readOnly: false,
      checkpointId: cpId,
      topicId,
      projectId,
      worktreeId: wtId,
      worktreePath: wtPath,
      verified: Boolean(raw.verified),
      shouldReloadState: true,
      code: raw.code,
      message: redactSensitiveText(raw.message || '已恢复交接工作现场'),
    };
  }
  if (raw.ok === false) {
    return {
      kind: 'legacy_error',
      readOnly: true,
      code: raw.code,
      message: redactSensitiveText(raw.error || raw.message || '深链处理失败'),
    };
  }
  return { kind: 'ignore', readOnly: true };
}

/**
 * Single-use stash manager ensuring a pending read-only topicId opened before pairing
 * or before view initialization is passed to openInAppTopic AT MOST ONCE.
 */
export function createPendingTopicStash() {
  let pending: PendingTopicTarget | null = null;
  return {
    stash(target: PendingTopicTarget) {
      const tid = String(target.topicId || '').trim();
      if (!tid) return;
      pending = {
        topicId: tid,
        projectId: target.projectId?.trim() || undefined,
        serverUrl: target.serverUrl?.trim() || undefined,
        topicTitle: target.topicTitle?.trim() || undefined,
        verified: Boolean(target.verified),
      };
    },
    peek(): PendingTopicTarget | null {
      return pending ? { ...pending } : null;
    },
    consumeOnce(): PendingTopicTarget | null {
      if (!pending) return null;
      const out = { ...pending };
      pending = null;
      return out;
    },
    clear() {
      pending = null;
    },
  };
}

// --- Companion HTTP client helpers (uses Wails bridge URL without modifying api.ts) ---

interface WailsOnboardingBridge {
  go?: {
    main?: {
      App?: {
        GetBridgeURL?: () => Promise<string>;
        ConsumePendingDeepLinks?: () => Promise<DeepLinkEventPayload[]>;
      };
    };
  };
}

function getWailsAppBridge() {
  if (typeof window === 'undefined') return undefined;
  return (window as unknown as WailsOnboardingBridge).go?.main?.App;
}

export async function consumePendingDesktopDeepLinks(): Promise<DeepLinkEventPayload[]> {
  try {
    const list = await getWailsAppBridge()?.ConsumePendingDeepLinks?.();
    return Array.isArray(list) ? list : [];
  } catch {
    return [];
  }
}

async function resolveBridgeBase(): Promise<string> {
  try {
    const url = await getWailsAppBridge()?.GetBridgeURL?.();
    if (url) return url.replace(/\/+$/, '');
  } catch {
    // fallback in dev preview
  }
  if (typeof window !== 'undefined' && window.location) {
    try {
      const explicit = new URLSearchParams(window.location.search).get('bridge');
      if (explicit) {
        const parsed = new URL(explicit);
        if (
          (parsed.protocol === 'http:' || parsed.protocol === 'https:') &&
          (parsed.hostname === '127.0.0.1' || parsed.hostname === 'localhost')
        ) {
          return parsed.origin;
        }
      }
    } catch {
      // ignore invalid bridge query param
    }
    const { protocol, hostname, port, origin } = window.location;
    if (
      (protocol === 'http:' || protocol === 'https:') &&
      (hostname === '127.0.0.1' || hostname === 'localhost') &&
      port &&
      port !== '5173'
    ) {
      return origin;
    }
  }
  return 'http://127.0.0.1:17390';
}

export class OnboardingApiError extends Error {
  readonly status: number;
  readonly code?: string;
  constructor(message: string, status: number, code?: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function onboardingReq<T>(path: string, init: RequestInit = {}): Promise<T> {
  const base = await resolveBridgeBase();
  const res = await fetch(base + path, {
    headers: { 'Content-Type': 'application/json', ...(init.headers || {}) },
    ...init,
  });
  const data = (await res.json().catch(() => ({}))) as Record<string, unknown>;
  if (!res.ok) {
    const code = typeof data.code === 'string' ? data.code : undefined;
    const rawMsg = typeof data.error === 'string' ? data.error : `HTTP ${res.status}`;
    throw new OnboardingApiError(formatOnboardingError(code, rawMsg), res.status, code);
  }
  return data as T;
}

export const onboardingApi = {
  fetchStatus: () => onboardingReq<OnboardingStatus>('/api/onboarding/status'),
  joinWithInviteCode: (body: { serverUrl: string; inviteCode: string; loginName?: string; deviceName?: string }) =>
    onboardingReq<OnboardingJoinResult>('/api/onboarding/join', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  disconnect: () =>
    onboardingReq<{ ok: boolean; tokenConfigured: boolean }>('/api/onboarding/disconnect', {
      method: 'POST',
      body: '{}',
    }),
  verifyReadOnlyTopic: (body: { topicId: string; projectId?: string; serverUrl?: string }) =>
    onboardingReq<DeepLinkEventPayload>('/api/onboarding/verify-topic', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
};
