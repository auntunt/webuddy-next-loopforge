import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { FolderOpen, Link2, ShieldCheck, AlertCircle, LogOut, ExternalLink } from 'lucide-react';
import { companionApi, openExternalURL, pickRepoFolder } from '../lib/api';
import { waitingLoopOwnerHint, type BackgroundSummary } from '../lib/backgroundState';
import { resolveTaskModalPresentation } from '../lib/deskSync';
import { inferUniqueAuthorizedProject } from '../lib/kbSelection';
import {
  buildFeishuConnectURL,
  formatOnboardingError,
  resolveFeishuDisplayId,
  validateOnboardingSubmission,
  type OnboardingJoinResult,
  type OnboardingStatus,
} from '../lib/onboarding';
import type { BridgeStatus, ConfigView, PendingCollabLoop, RemoteSnapshot } from '../lib/types';

interface NewWorktreeModalProps {
  open: boolean;
  repoPaths?: Record<string, string>;
  remote?: RemoteSnapshot | null;
  onClose: () => void;
  onCreate: (repoPath: string, branch: string, baseBranch: string, projectId?: string, localOnly?: boolean) => void;
}

export function NewWorktreeModal({ open, repoPaths, remote, onClose, onCreate }: NewWorktreeModalProps) {
  const [repoPath, setRepoPath] = useState('');
  const [branch, setBranch] = useState('');
  const [baseBranch, setBaseBranch] = useState('');
  const [projectId, setProjectId] = useState('');
  const [manualProject, setManualProject] = useState(false);

  const authorizedProjects =
    remote && remote.reachable && remote.authOk && !remote.user?.isGuest ? remote.projects || [] : [];
  const inferred = inferUniqueAuthorizedProject(repoPath, repoPaths, remote);

  useEffect(() => {
    if (!open) {
      setManualProject(false);
      return;
    }
    if (!manualProject) {
      setProjectId(inferred.projectId);
    }
  }, [open, repoPath, inferred.projectId, manualProject]);

  if (!open) return null;

  return (
    <div onClick={onClose} className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 backdrop-blur-sm">
      <div onClick={e => e.stopPropagation()} className="w-[460px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-6 shadow-[var(--shadow-popover)]">
        <h3 className="mb-3.5 text-[17px] font-semibold">新建本地工作区</h3>
        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">本地仓库目录</label>
          <div className="flex gap-1.5">
            <input
              value={repoPath}
              onChange={e => setRepoPath(e.target.value)}
              placeholder="/Users/.../my-repo"
              className="h-8 min-w-0 flex-1 rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
            />
            <button
              onClick={async () => {
                const picked = await pickRepoFolder();
                if (picked) setRepoPath(picked);
              }}
              className="flex h-8 items-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] hover:bg-[var(--accent)]"
            >
              <FolderOpen className="h-3.5 w-3.5" />
              <span>浏览…</span>
            </button>
          </div>
        </div>

        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">工作分支名</label>
          <input
            value={branch}
            onChange={e => setBranch(e.target.value)}
            placeholder="feat/my-task"
            className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
          />
        </div>

        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">基线分支（可选）</label>
          <input
            value={baseBranch}
            onChange={e => setBaseBranch(e.target.value)}
            placeholder="main"
            className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
          />
        </div>

        <div className="mb-4">
          <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">关联团队项目（可选）</label>
          <select
            value={projectId}
            onChange={e => {
              setManualProject(true);
              setProjectId(e.target.value);
            }}
            className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2 text-[12.5px] outline-none focus:border-[var(--primary)]"
          >
            <option value="">纯本地（不关联团队项目）</option>
            {authorizedProjects.map(p => (
              <option key={p.id} value={p.id}>
                {(p.name || p.key || p.id) + ' (' + p.id + ')'}
              </option>
            ))}
          </select>
          {(manualProject || inferred.reason) && (
            <p className="mt-1 text-[11px] text-[var(--muted-foreground)]">
              {manualProject ? (projectId ? '已手动指定关联项目' : '已选择纯本地模式（不加载团队项目规则）') : inferred.reason}
            </p>
          )}
        </div>

        <div className="flex justify-end gap-2">
          <button onClick={onClose} className="h-8 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] hover:bg-[var(--accent)]">
            取消
          </button>
          <button
            onClick={() => onCreate(repoPath.trim(), branch.trim(), baseBranch.trim(), projectId.trim(), !projectId.trim())}
            className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
          >
            创建
          </button>
        </div>
      </div>
    </div>
  );
}

interface SettingsModalProps {
  open: boolean;
  config: ConfigView | null;
  tokenConfigured?: boolean;
  onboarding?: OnboardingStatus | null;
  initialError?: string;
  pendingTopicNotice?: string;
  onClose: () => void;
  onSave: (body: Record<string, unknown>) => Promise<void> | void;
  onJoinInvite?: (req: { serverUrl: string; inviteCode: string; loginName?: string }) => Promise<OnboardingJoinResult | void>;
  onDisconnect?: () => Promise<void> | void;
  onInstallProtocol: () => void;
}

export function SettingsModal({
  open,
  config,
  tokenConfigured,
  onboarding,
  initialError,
  pendingTopicNotice,
  onClose,
  onSave,
  onJoinInvite,
  onDisconnect,
  onInstallProtocol,
}: SettingsModalProps) {
  const [serverUrl, setServerUrl] = useState(() => config?.serverUrl || onboarding?.serverUrl || '');
  const [inviteCode, setInviteCode] = useState('');
  const [apiToken, setApiToken] = useState('');
  const [wtRoot, setWtRoot] = useState('');
  const [repoPaths, setRepoPaths] = useState('{}');
  const [runnerToken, setRunnerToken] = useState('');
  const [errorMsg, setErrorMsg] = useState('');
  const [busy, setBusy] = useState(false);

  const hasExistingSession = Boolean(tokenConfigured || onboarding?.tokenConfigured);
  const verifiedConnected = Boolean(onboarding?.teamConnected && onboarding?.user && !onboarding.user.isGuest);
  const feishuDisplayId = resolveFeishuDisplayId(onboarding?.user);

  const wasOpenRef = useRef(false);
  useLayoutEffect(() => {
    const opening = open && !wasOpenRef.current;
    wasOpenRef.current = open;
    if (opening) {
      setServerUrl(config?.serverUrl || onboarding?.serverUrl || '');
      setInviteCode('');
      setApiToken('');
      setWtRoot(config?.worktreeRoot || '');
      setRepoPaths(JSON.stringify(config?.repoPaths || {}, null, 2));
      setRunnerToken('');
      setErrorMsg(initialError || '');
      setBusy(false);
    }
  }, [open, config, onboarding?.serverUrl, initialError]);

  useEffect(() => {
    if (open && initialError) {
      setErrorMsg(initialError);
    }
  }, [open, initialError]);

  const [ghBusy, setGhBusy] = useState(false);
  const [ghMsg, setGhMsg] = useState('');
  const [ghStatus, setGhStatus] = useState<{
    localInstalled: boolean;
    localAuth: boolean;
    localLogin?: string;
    localError?: string;
    teamFullAccess?: boolean;
    cloudConnected?: boolean;
    cloudLabel?: string;
    cloudSource?: string;
    gitKbRepoUrl?: string;
    gitKbBranch?: string;
  } | null>(null);

  const loadGhStatus = async () => {
    try {
      const res = await companionApi.fetchLocalGitHubStatus();
      setGhStatus({
        localInstalled: Boolean(res.localGh?.installed),
        localAuth: Boolean(res.localGh?.authenticated),
        localLogin: res.localGh?.login,
        localError: res.localGh?.error,
        teamFullAccess: Boolean(res.cloudAccount?.teamFullAccess),
        cloudConnected: Boolean(res.cloudAccount?.github?.connected),
        cloudLabel: res.cloudAccount?.github?.accountLabel,
        cloudSource: res.cloudAccount?.github?.source,
        gitKbRepoUrl: res.gitKbRepoUrl,
        gitKbBranch: res.gitKbBranch || 'main',
      });
    } catch {
      setGhStatus(null);
    }
  };

  useEffect(() => {
    if (open && verifiedConnected) {
      setGhMsg('');
      void loadGhStatus();
    }
  }, [open, verifiedConnected]);

  if (!open) return null;

  const handleFeishuConnect = () => {
    if (busy) return;
    const url = buildFeishuConnectURL(serverUrl);
    if (!url) {
      setErrorMsg(formatOnboardingError('invalid_server_url'));
      return;
    }
    setErrorMsg('');
    openExternalURL(url);
  };

  const handleJoinInvite = async () => {
    if (busy) return;
    const check = validateOnboardingSubmission({
      mode: 'invite',
      serverUrl,
      inviteCode,
      hasExistingSession,
    });
    if (!check.ok) {
      setErrorMsg(check.error || formatOnboardingError(check.code));
      return;
    }
    if (!onJoinInvite) {
      setErrorMsg('当前版本暂不支持邀请码加入，请联系管理员');
      return;
    }
    setErrorMsg('');
    setBusy(true);
    try {
      await onJoinInvite({
        serverUrl: check.normalizedServerUrl!,
        inviteCode: check.normalizedInviteCode!,
      });
      setInviteCode('');
    } catch (e) {
      const err = e as { code?: string; message?: string };
      setErrorMsg(formatOnboardingError(err?.code, err?.message));
    } finally {
      setBusy(false);
    }
  };

  const handleSaveAdvancedOrSettings = async () => {
    if (busy) return;
    const check = validateOnboardingSubmission({
      mode: hasExistingSession ? 'settings' : 'token',
      serverUrl,
      apiToken,
      hasExistingSession,
    });
    if (!check.ok) {
      setErrorMsg(check.error || formatOnboardingError(check.code));
      return;
    }
    let parsedRepoPaths: Record<string, string> = {};
    try {
      const parsed = JSON.parse(repoPaths || '{}');
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        throw new Error('仓库本地路径映射必须是 JSON 对象');
      }
      parsedRepoPaths = parsed as Record<string, string>;
    } catch (e) {
      setErrorMsg(`仓库本地路径映射 JSON 格式有误：${(e as Error).message}`);
      return;
    }

    const body: Record<string, unknown> = {
      serverUrl: check.normalizedServerUrl,
      worktreeRoot: wtRoot,
      repoPaths: parsedRepoPaths,
      requireAuth: !hasExistingSession,
      verifyAuth: Boolean(apiToken.trim()),
    };
    // Preserve existing valid session when left blank on an already-connected client.
    if (apiToken.trim()) {
      body.apiToken = apiToken.trim();
    }
    if (runnerToken.trim()) {
      body.runner = { bootstrapToken: runnerToken.trim(), enabled: true };
    }

    setErrorMsg('');
    setBusy(true);
    try {
      await onSave(body);
    } catch (e) {
      const err = e as { code?: string; message?: string };
      setErrorMsg(formatOnboardingError(err?.code, err?.message));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div onClick={() => !busy && onClose()} className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 backdrop-blur-sm">
      <div
        onClick={e => e.stopPropagation()}
        data-testid="onboarding-modal"
        className="max-h-[92vh] w-[500px] max-w-[94vw] overflow-y-auto rounded-xl bg-[var(--popover)] p-6 shadow-[var(--shadow-popover)]"
      >
        <div className="mb-3">
          <h3 className="text-[17px] font-semibold">
            {verifiedConnected ? '团队连接与设备设置' : '加入团队'}
          </h3>
          <p className="mt-1 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
            {verifiedConnected
              ? '您已加入团队，可直接查看和协作项目。下方「让这台电脑执行任务」仅在需要本机运行代码时选填。'
              : '输入管理员发放的短期一次性邀请码即可加入团队，无需去网页复制长期 API Token，也无需配置 Git 或 CLI。'}
          </p>
        </div>

        {pendingTopicNotice && !verifiedConnected && (
          <div
            data-testid="pending-topic-banner"
            className="mb-3 rounded-lg border border-[var(--primary)]/30 bg-[var(--primary)]/10 px-3 py-2 text-[12px] text-[var(--foreground)]"
          >
            {pendingTopicNotice}
          </div>
        )}

        {verifiedConnected && onboarding?.user && (
          <div
            data-testid="onboarding-verified-summary"
            className="mb-4 rounded-lg border border-emerald-500/30 bg-emerald-500/10 p-3 text-[12px]"
          >
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-1.5 font-medium text-emerald-700 dark:text-emerald-300">
                <ShieldCheck className="h-4 w-4" />
                <span>
                  {onboarding.user.chineseName || onboarding.user.loginName}
                  {onboarding.team?.name ? ` · ${onboarding.team.name}` : ''}
                </span>
              </div>
              {onDisconnect && (
                <button
                  type="button"
                  disabled={busy}
                  onClick={async () => {
                    setBusy(true);
                    setErrorMsg('');
                    try {
                      await onDisconnect();
                    } catch (e) {
                      setErrorMsg((e as Error).message || '退出团队连接失败');
                    } finally {
                      setBusy(false);
                    }
                  }}
                  className="inline-flex items-center gap-1 rounded px-2 py-0.5 text-[11px] text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
                >
                  <LogOut className="h-3 w-3" />
                  <span>退出团队</span>
                </button>
              )}
            </div>
            <div className="mt-1.5 flex flex-wrap gap-2 text-[11.5px] text-[var(--muted-foreground)]">
              <span>团队已连接</span>
              <span>·</span>
              <span>{onboarding.localExecutionEnabled ? '本机在线（可本地执行）' : '本机在线（仅协作）'}</span>
              <span>·</span>
              <span>
                可访问项目：
                {onboarding.projects?.length
                  ? onboarding.projects.map(p => p.name || p.key || p.id).join('、')
                  : '暂无'}
                {onboarding.runnableProjectCount > 0 ? `（${onboarding.runnableProjectCount} 个可接单）` : ''}
              </span>
            </div>
            {feishuDisplayId && (
              <div
                data-testid="onboarding-feishu-id"
                className="mt-1.5 flex items-center gap-1.5 text-[11.5px] text-[var(--muted-foreground)]"
              >
                <span>飞书 ID：</span>
                <code className="rounded bg-[var(--background)]/70 px-1.5 py-0.5 font-mono text-[11px] text-[var(--foreground)] select-all">
                  {feishuDisplayId}
                </code>
              </div>
            )}
          </div>
        )}

        {verifiedConnected && (
          <div
            data-testid="github-account-card"
            className="mb-4 rounded-lg border border-[var(--border)] bg-[var(--background)]/60 p-3 text-[12px]"
          >
            <div className="flex items-center justify-between gap-2">
              <div className="font-medium text-[var(--foreground)]">账户权限与公司 GitHub 连接</div>
              {ghStatus?.teamFullAccess && (
                <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10.5px] font-medium text-emerald-700 dark:text-emerald-300">
                  团队初期全权限已开启
                </span>
              )}
            </div>
            <div className="mt-1.5 flex flex-wrap gap-x-3 gap-y-1 text-[11.5px] text-[var(--muted-foreground)]">
              <span>
                本机 gh：
                {ghStatus?.localAuth
                  ? `@${ghStatus.localLogin || '已登录'}`
                  : (ghStatus?.localError || (ghStatus ? '未登录' : '检测中…'))}
              </span>
              <span>
                团队 GitHub：
                {ghStatus?.cloudConnected
                  ? `${ghStatus.cloudLabel || '已连接'}${ghStatus.cloudSource === 'team_shared' ? '（团队共享）' : ''}`
                  : '未连接'}
              </span>
              <span>
                团队知识库 GitHub：
                {ghStatus?.gitKbRepoUrl
                  ? `${ghStatus.gitKbRepoUrl.replace(/^https?:\/\/github\.com\//i, '').replace(/\.git$/i, '')} (${ghStatus.gitKbBranch || 'main'})`
                  : '未绑定'}
              </span>
            </div>
            {ghMsg && (
              <div className="mt-1.5 text-[11.5px] text-emerald-700 dark:text-emerald-300">{ghMsg}</div>
            )}
            <div className="mt-2.5 flex flex-wrap items-center gap-2">
              <button
                type="button"
                data-testid="sync-local-gh-btn"
                disabled={ghBusy || !ghStatus?.localAuth}
                onClick={async () => {
                  setGhBusy(true);
                  setGhMsg('');
                  setErrorMsg('');
                  try {
                    const res = await companionApi.syncLocalGitHubToTeam();
                    setGhMsg(`已同步 @${res.login || ''} 到团队（全员可共享拉取仓库）`);
                    await loadGhStatus();
                  } catch (e) {
                    setErrorMsg((e as Error).message || '同步本机 gh 失败');
                  } finally {
                    setGhBusy(false);
                  }
                }}
                className="h-7 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-2.5 text-[11.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-50"
              >
                {ghBusy ? '正在同步…' : '同步本机 gh 到团队'}
              </button>
              <button
                type="button"
                onClick={() => {
                  const base = (serverUrl || onboarding?.serverUrl || '').replace(/\/$/, '');
                  if (base) openExternalURL(`${base}/hub#/account`);
                }}
                className="h-7 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[11.5px] hover:bg-[var(--accent)]"
              >
                打开网页管理仓库
              </button>
            </div>
          </div>
        )}

        {errorMsg && (
          <div
            role="alert"
            data-testid="onboarding-error"
            className="mb-3 flex items-start gap-2 rounded-lg border border-red-500/35 bg-red-500/10 px-3 py-2 text-[12px] text-red-700 dark:text-red-300"
          >
            <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>{errorMsg}</span>
          </div>
        )}

        <form
          onSubmit={e => {
            e.preventDefault();
            if (!verifiedConnected || inviteCode.trim()) {
              void handleJoinInvite();
            } else {
              void handleSaveAdvancedOrSettings();
            }
          }}
        >
          <div className="mb-2.5">
            <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">团队服务器地址</label>
            <input
              data-testid="onboarding-server-url"
              value={serverUrl}
              disabled={busy}
              onChange={e => {
                setServerUrl(e.target.value);
                if (errorMsg) setErrorMsg('');
              }}
              placeholder="http://127.0.0.1:8080 或 https://buddy.example.com"
              className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
            />
          </div>

          <div className="mb-3.5 rounded-lg border border-[#3370ff]/35 bg-[#3370ff]/8 p-3">
            <button
              type="button"
              data-testid="feishu-login-connect-btn"
              disabled={busy || !serverUrl.trim()}
              onClick={handleFeishuConnect}
              className="flex h-9 w-full items-center justify-center gap-2 rounded-md bg-[#3370ff] px-3.5 text-[12.5px] font-medium text-white shadow-sm transition hover:bg-[#2860e8] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <span>飞书一键登录并连接</span>
              <ExternalLink className="h-3.5 w-3.5" />
            </button>
            <p className="mt-1.5 text-[11px] leading-relaxed text-[var(--muted-foreground)]">
              将在浏览器中打开飞书登录，完成后自动带回您的账号与一次性配对码并连接本机桌面端。
            </p>
          </div>

          <div className="mb-3.5">
            <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">
              {verifiedConnected ? '使用新短期邀请码切换/重连（留空保留当前有效会话）' : '短期一次性邀请码'}
            </label>
            <input
              data-testid="onboarding-invite-code"
              type="text"
              autoFocus={!verifiedConnected}
              autoComplete="off"
              spellCheck={false}
              disabled={busy}
              value={inviteCode}
              onChange={e => {
                setInviteCode(e.target.value);
                if (errorMsg) setErrorMsg('');
              }}
              placeholder="例如 WB-XXXX-XXXX-XXXX（由管理员发放，单次有效）"
              className="h-9 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 font-mono text-[13px] tracking-wide outline-none focus:border-[var(--primary)]"
            />
          </div>

          <div className="mb-4 flex items-center justify-end gap-2">
            <button
              type="button"
              disabled={busy}
              onClick={onClose}
              className="h-8 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] hover:bg-[var(--accent)]"
            >
              取消
            </button>
            {!verifiedConnected ? (
              <button
                type="submit"
                disabled={busy}
                data-testid="onboarding-join-submit"
                className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3.5 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-60"
              >
                {busy ? '正在验证团队与项目…' : '确认加入'}
              </button>
            ) : inviteCode.trim() ? (
              <button
                type="submit"
                disabled={busy}
                data-testid="onboarding-join-submit"
                className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3.5 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-60"
              >
                {busy ? '正在切换账号…' : '使用邀请码重新加入'}
              </button>
            ) : (
              <button
                type="button"
                disabled={busy}
                data-testid="onboarding-save-settings"
                onClick={() => void handleSaveAdvancedOrSettings()}
                className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3.5 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-60"
              >
                {busy ? '正在保存…' : '保存设置'}
              </button>
            )}
          </div>
        </form>

        <details className="rounded-lg border border-[var(--border)]/70 bg-[var(--background)]/40 p-3">
          <summary className="cursor-pointer text-[12px] font-medium text-[var(--muted-foreground)]">
            让这台电脑执行任务（可选） · 本地工作区、仓库映射与高级设置
          </summary>
          <p className="mt-2 mb-3 text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
            仅发起需求、复核和签收无需填写以下内容；如需让这台电脑本地运行开发任务或使用高级令牌排障，再展开配置。
          </p>
          <div className="mb-2.5">
            <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">本地工作区根目录</label>
            <input
              value={wtRoot}
              disabled={busy}
              onChange={e => setWtRoot(e.target.value)}
              className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
            />
          </div>
          <details className="mb-2.5 rounded border border-[var(--border)]/60 bg-[var(--background)]/30 p-2">
            <summary className="cursor-pointer text-[11px] text-[var(--muted-foreground)]">
              内部路径缓存（自动维护，无需手填）
            </summary>
            <textarea
              rows={3}
              value={repoPaths}
              disabled={busy}
              onChange={e => setRepoPaths(e.target.value)}
              className="mt-1.5 w-full rounded-md border border-[var(--border)] bg-[var(--background)] p-2 font-mono text-[11.5px] outline-none focus:border-[var(--primary)]"
            />
          </details>
          <div className="mb-2.5">
            <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">Runner Bootstrap Token（可选）</label>
            <input
              type="password"
              value={runnerToken}
              disabled={busy}
              onChange={e => setRunnerToken(e.target.value)}
              className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
            />
          </div>
          <div className="mb-3">
            <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">
              {hasExistingSession ? '高级访问令牌（留空将保留当前有效会话）' : '高级访问令牌（仅管理员排障备用，普通入组请使用上方邀请码）'}
            </label>
            <input
              data-testid="onboarding-advanced-token"
              type="password"
              value={apiToken}
              disabled={busy}
              onChange={e => {
                setApiToken(e.target.value);
                if (errorMsg) setErrorMsg('');
              }}
              placeholder={hasExistingSession ? '留空则保持当前登录态不变' : '仅高级排障时填写，日常加入请用上方短期邀请码'}
              className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
            />
          </div>
          <div className="flex items-center justify-between gap-2 pt-1">
            <button
              type="button"
              onClick={onInstallProtocol}
              className="flex h-7 items-center gap-1.5 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[11.5px] hover:bg-[var(--accent)]"
            >
              <Link2 className="h-3.5 w-3.5" />
              <span>注册 webuddy:// 协议</span>
            </button>
            <button
              type="button"
              disabled={busy}
              data-testid="onboarding-save-advanced"
              onClick={() => void handleSaveAdvancedOrSettings()}
              className="h-7 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[11.5px] font-medium hover:bg-[var(--accent)] disabled:opacity-60"
            >
              {hasExistingSession ? '保存本地执行设置' : '使用高级配置连接'}
            </button>
          </div>
        </details>
      </div>
    </div>
  );
}

export const ConnectTeamModal = SettingsModal;

interface ManualTasteModalProps {
  open: boolean;
  onClose: () => void;
  onSave: (dim: string, title: string, rule: string) => void;
}

export function ManualTasteModal({ open, onClose, onSave }: ManualTasteModalProps) {
  const [dim, setDim] = useState('architecture');
  const [title, setTitle] = useState('');
  const [rule, setRule] = useState('');

  if (!open) return null;

  return (
    <div onClick={onClose} className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 backdrop-blur-sm">
      <div onClick={e => e.stopPropagation()} className="w-[460px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-4.5 shadow-[var(--shadow-popover)]">
        <h3 className="mb-3.5 text-[14.5px] font-semibold">补充项目经验 / 规范</h3>
        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">所属维度</label>
          <select value={dim} onChange={e => setDim(e.target.value)} className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2 text-[12.5px] outline-none">
            <option value="architecture">架构边界与分层</option>
            <option value="coding_taste">编码习惯与规范</option>
            <option value="anti_pattern">避坑红线与纠偏</option>
            <option value="workflow">研发协作与流程</option>
            <option value="domain_rule">业务规则与约束</option>
            <option value="tooling">工具链与环境约定</option>
          </select>
        </div>
        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">标题</label>
          <input value={title} onChange={e => setTitle(e.target.value)} placeholder="简短清晰的标题" className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="mb-4">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">规则正文</label>
          <textarea rows={4} value={rule} onChange={e => setRule(e.target.value)} placeholder="明确做法、约束与判断标准…" className="w-full rounded-md border border-[var(--border)] bg-[var(--background)] p-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="flex justify-end gap-2">
          <button onClick={onClose} className="h-8 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] hover:bg-[var(--accent)]">
            取消
          </button>
          <button
            onClick={() => {
              if (!rule.trim()) return;
              onSave(dim, title.trim(), rule.trim());
              setTitle('');
              setRule('');
            }}
            className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
          >
            保存
          </button>
        </div>
      </div>
    </div>
  );
}

interface RemoveWorktreeModalProps {
  path: string;
  dirtyFiles?: string[];
  busy: boolean;
  onClose: () => void;
  onRemove: (mode: 'keep' | 'delete' | 'force') => void;
}

export function RemoveWorktreeModal({ path, dirtyFiles, busy, onClose, onRemove }: RemoveWorktreeModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const el = dialog.current!;
    el.showModal();
    return () => el.close();
  }, []);

  return (
    <dialog ref={dialog} aria-labelledby="remove-title" onCancel={e => {
      e.preventDefault();
      if (!busy) onClose();
    }} className="m-auto w-[480px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50">
      <h3 id="remove-title" className="text-[15px] font-semibold">{dirtyFiles ? '强制删除会丢失以下未提交修改' : '移除工作区'}</h3>
      <p className="my-3 break-all">{path}</p>
      {dirtyFiles && (
        <pre className="mb-3 max-h-[36vh] overflow-auto rounded bg-[var(--background)] p-2">{dirtyFiles.join('\n')}</pre>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        <button disabled={busy} className="rounded-md px-2 py-2 hover:bg-[var(--accent)]" onClick={onClose}>取消</button>
        <button disabled={busy} className="rounded-md border border-[var(--border)] px-2 py-2 hover:bg-[var(--accent)]" onClick={() => onRemove('keep')}>仅从列表移除（保留本地文件）</button>
        <button key={dirtyFiles ? 'force' : 'delete'} disabled={busy} className="rounded-md px-2 py-2 text-[var(--destructive)] hover:bg-[var(--accent)]" onClick={() => onRemove(dirtyFiles ? 'force' : 'delete')}>
          {dirtyFiles ? '强制删除并丢弃修改' : '删除本地工作区'}
        </button>
      </div>
    </dialog>
  );
}

interface ContextConflictModalProps {
  clearMode: boolean;
  reason?: string;
  message: string;
  existingPreview?: string;
  resolvedPreview?: string;
  allowedModes?: string[];
  markerCount?: number;
  busy: boolean;
  onClose: () => void;
  onResolve: (mode: 'backup_and_replace' | 'append' | 'preserve_and_replace' | 'clear_managed_only') => void;
}

export function ContextConflictModal({
  clearMode,
  reason,
  message,
  existingPreview,
  resolvedPreview,
  allowedModes,
  markerCount,
  busy,
  onClose,
  onResolve,
}: ContextConflictModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  const cancelBtnRef = useRef<HTMLButtonElement>(null);
  const [previewTab, setPreviewTab] = useState<'existing' | 'resolved'>('existing');

  useEffect(() => {
    const el = dialog.current!;
    el.showModal();
    if (clearMode || reason === 'context_file_changed_since_preview') {
      requestAnimationFrame(() => cancelBtnRef.current?.focus());
    }
    return () => el.close();
  }, []);

  useEffect(() => {
    if (reason === 'context_file_changed_since_preview') {
      requestAnimationFrame(() => cancelBtnRef.current?.focus());
    }
  }, [reason, existingPreview]);

  useEffect(() => {
    setPreviewTab('existing');
  }, [existingPreview, resolvedPreview]);

  const reasonHint =
    reason === 'context_file_changed_since_preview'
      ? '预览期间 .webuddy/context.md 已被外部修改，已自动刷新最新内容，请核对后再操作。'
      : reason === 'unbounded_markers_for_clear'
        ? '文件中的区块标记未成对闭合或存在嵌套，无法安全识别并仅清空生成区；仅支持备份并移走整份文件。'
        : reason === 'managed_block_modified'
          ? '生成区块内存在人工改写，自动覆盖会丢失这些修改。'
          : reason === 'malformed_markers' || reason === 'append_would_duplicate_markers'
            ? `文件中的 Webuddy 区块标记${markerCount && markerCount > 1 ? `有 ${markerCount} 组重复或` : ''}不完整，已自动保护原文件。`
            : '现有文件包含未标记的本地内容，已自动保护原文件。';

  const canClearOnly = clearMode && (allowedModes ? allowedModes.includes('clear_managed_only') : false);
  const canAppend = !clearMode && (allowedModes ? allowedModes.includes('append') : reason === 'unmarked_existing_file');
  const canPreserve = !clearMode && (allowedModes ? allowedModes.includes('preserve_and_replace') : reason !== 'unmarked_existing_file');
  const shownPreview = previewTab === 'resolved' && resolvedPreview ? resolvedPreview : existingPreview;

  return (
    <dialog
      ref={dialog}
      aria-labelledby="ctx-conflict-title"
      onCancel={e => {
        e.preventDefault();
        if (!busy) onClose();
      }}
      className="m-auto w-[500px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50"
    >
      <h3 id="ctx-conflict-title" className="text-[15px] font-semibold">
        {clearMode ? '清空 .webuddy/context.md 前需要确认' : '无法安全合并现有 .webuddy/context.md'}
      </h3>
      <p className="mt-2 text-[12px] text-[var(--muted-foreground)]">{message || reasonHint}</p>
      {resolvedPreview && (
        <div className="mt-2 flex gap-1.5 text-[11px]">
          <button
            type="button"
            disabled={busy}
            onClick={() => setPreviewTab('existing')}
            className={`rounded border px-2 py-0.5 ${
              previewTab === 'existing'
                ? 'border-[var(--primary)] bg-[var(--primary-soft)] font-medium text-[var(--foreground)]'
                : 'border-[var(--border)] text-[var(--muted-foreground)] hover:bg-[var(--accent)]'
            }`}
          >
            当前文件
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => setPreviewTab('resolved')}
            className={`rounded border px-2 py-0.5 ${
              previewTab === 'resolved'
                ? 'border-[var(--primary)] bg-[var(--primary-soft)] font-medium text-[var(--foreground)]'
                : 'border-[var(--border)] text-[var(--muted-foreground)] hover:bg-[var(--accent)]'
            }`}
          >
            {clearMode ? '清空后预览' : '重建后预览'}
          </button>
        </div>
      )}
      {shownPreview && (
        <pre
          className={`${resolvedPreview ? 'my-2 max-h-[30vh]' : 'my-3 max-h-[34vh]'} overflow-auto rounded border border-[var(--border)] bg-[var(--background)] p-2.5 font-mono text-[11px] leading-relaxed`}
        >
          {shownPreview}
        </pre>
      )}
      <div className="mt-3 flex flex-wrap justify-end gap-2">
        <button ref={cancelBtnRef} disabled={busy} className="rounded-md px-3 py-1.5 hover:bg-[var(--accent)]" onClick={onClose}>
          取消（保留原文件）
        </button>
        {canClearOnly && (
          <button
            disabled={busy}
            className="rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 py-1.5 font-medium text-[var(--primary-foreground)] hover:brightness-110"
            onClick={() => onResolve('clear_managed_only')}
          >
            备份并仅清空生成区
          </button>
        )}
        {canAppend ? (
          <button
            disabled={busy}
            className="rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]"
            onClick={() => onResolve('append')}
          >
            追加到文件末尾
          </button>
        ) : canPreserve ? (
          <button
            disabled={busy}
            className="rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]"
            onClick={() => onResolve('preserve_and_replace')}
          >
            保留人工改动并重建
          </button>
        ) : null}
        <button
          disabled={busy}
          className={
            clearMode
              ? 'rounded-md border border-[var(--destructive)] px-3 py-1.5 font-medium text-[var(--destructive)] hover:bg-[var(--accent)]'
              : 'rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 py-1.5 font-medium text-[var(--primary-foreground)] hover:brightness-110'
          }
          onClick={() => onResolve('backup_and_replace')}
        >
          {clearMode ? '备份并移走整份文件' : '备份并覆盖'}
        </button>
      </div>
    </dialog>
  );
}

interface ContextClearModalProps {
  open: boolean;
  busy: boolean;
  onClose: () => void;
  onConfirm: () => void;
}

export function ContextClearModal({ open, busy, onClose, onConfirm }: ContextClearModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  const cancelBtnRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const el = dialog.current;
    if (!el) return;
    if (open && !el.open) {
      el.showModal();
      requestAnimationFrame(() => cancelBtnRef.current?.focus());
    }
    if (!open && el.open) el.close();
  }, [open]);

  if (!open) return null;

  return (
    <dialog
      ref={dialog}
      aria-labelledby="ctx-clear-title"
      onCancel={e => {
        e.preventDefault();
        if (!busy) onClose();
      }}
      className="m-auto w-[440px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50"
    >
      <h3 id="ctx-clear-title" className="text-[15px] font-semibold">
        清空 .webuddy/context.md 的生成区
      </h3>
      <p className="mt-2 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
        将移除 Webuddy 自动生成的知识区块；区块之外手写的本地备注会原样保留。若无任何手写内容，则会移除该文件。
      </p>
      <div className="mt-4 flex justify-end gap-2">
        <button ref={cancelBtnRef} disabled={busy} className="rounded-md px-3 py-1.5 hover:bg-[var(--accent)]" onClick={onClose}>
          取消
        </button>
        <button
          disabled={busy}
          className="rounded-md border border-[var(--destructive)] px-3 py-1.5 font-medium text-[var(--destructive)] hover:bg-[var(--accent)]"
          onClick={onConfirm}
        >
          确认清空
        </button>
      </div>
    </dialog>
  );
}

interface ReusedDaemonQuitModalProps {
  open: boolean;
  mode: 'quit' | 'manage';
  entry?: 'quit' | 'manage';
  status: BridgeStatus | null;
  loops: PendingCollabLoop[];
  bgSummary: BackgroundSummary;
  serverUrl?: string;
  cancelingTopicId: string;
  refreshing?: boolean;
  busy: boolean;
  onChangeMode: (mode: 'quit' | 'manage') => void;
  onRefresh: () => void;
  onClose: () => void;
  onCancelLoop: (loop: PendingCollabLoop) => Promise<void> | void;
  onOpenCollabWeb: (loop?: PendingCollabLoop) => void;
  onConfirmQuitWindow: () => void;
}

export function ReusedDaemonQuitModal({
  open,
  mode,
  entry,
  status,
  loops: _loops,
  bgSummary,
  serverUrl,
  cancelingTopicId,
  refreshing,
  busy,
  onChangeMode,
  onRefresh,
  onClose,
  onCancelLoop,
  onOpenCollabWeb,
  onConfirmQuitWindow,
}: ReusedDaemonQuitModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  const confirmQuitBtnRef = useRef<HTMLButtonElement>(null);
  const manageBackBtnRef = useRef<HTMLButtonElement>(null);
  const cancelConfirmBackRef = useRef<HTMLButtonElement>(null);
  const [confirmTarget, setConfirmTarget] = useState<PendingCollabLoop | null>(null);

  useEffect(() => {
    const el = dialog.current;
    if (!open) {
      setConfirmTarget(null);
      if (el?.open) el.close();
      return;
    }
    if (!el) return;
    if (!el.open) {
      el.showModal();
      requestAnimationFrame(() => {
        if (mode === 'quit') confirmQuitBtnRef.current?.focus();
        else manageBackBtnRef.current?.focus();
      });
    }
  }, [open, mode]);

  useEffect(() => {
    if (!open) return;
    if (confirmTarget) {
      requestAnimationFrame(() => cancelConfirmBackRef.current?.focus());
    } else if (mode === 'quit') {
      requestAnimationFrame(() => confirmQuitBtnRef.current?.focus());
    } else {
      requestAnimationFrame(() => manageBackBtnRef.current?.focus());
    }
  }, [confirmTarget, mode, open]);

  if (!open) return null;

  const activeCount = bgSummary.activeCount;
  const waitingCount = bgSummary.waitingCount;
  const displayLoops = bgSummary.sortedLoops;
  const hasServerUrl = Boolean(serverUrl && /^https?:\/\//i.test(serverUrl));
  const effectiveEntry = entry ?? mode;
  const modalUI = resolveTaskModalPresentation({
    entry: effectiveEntry,
    view: mode,
    hasServerUrl,
    reachable: bgSummary.reachable,
    hasLoops: displayLoops.length > 0,
  });
  const liveTarget = confirmTarget ? displayLoops.find(lp => lp.topicId === confirmTarget.topicId) : undefined;
  const targetStale = Boolean(
    confirmTarget && (!liveTarget || (confirmTarget.guardToken && liveTarget.guardToken !== confirmTarget.guardToken)),
  );

  return (
    <dialog
      ref={dialog}
      aria-labelledby="reused-quit-title"
      onCancel={e => {
        e.preventDefault();
        if (busy || cancelingTopicId !== '') return;
        if (confirmTarget) setConfirmTarget(null);
        else onClose();
      }}
      className="m-auto w-[540px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50"
    >
      {confirmTarget ? (
        <>
          <h3 id="reused-quit-title" className="text-[15px] font-semibold text-[var(--destructive)]">
            确认取消此本机任务？
          </h3>
          <div className="mt-2.5 space-y-2 rounded-lg border border-[var(--border)] bg-[var(--card)] p-3 text-[12px]">
            <div className="flex flex-wrap items-center gap-1.5 font-medium">
              {confirmTarget.projectName && (
                <span className="rounded bg-[var(--muted)] px-1.5 py-0.5 text-[10.5px]">
                  {confirmTarget.projectName}
                </span>
              )}
              <span>{confirmTarget.topicTitle || confirmTarget.topicId}</span>
            </div>
            <div className="text-[11px] text-[var(--muted-foreground)]">
              第 {Math.max(1, confirmTarget.round || 1)} 轮 ·{' '}
              {confirmTarget.status === 'waiting_human' ? '等待答复' : '运行中'}
            </div>
            {confirmTarget.humanQuestion && (
              <div className="rounded border border-[var(--border)] bg-[var(--background)] p-2 text-[11.5px]">
                当前问题：{confirmTarget.humanQuestion}
              </div>
            )}
            <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
              影响范围：将立即停止本机当前执行并同步关闭当前待答问题，同事将无法继续答复此问题；如需继续需在协作页重新开始。共享后台进程将继续运行，不会影响其他任务。
            </p>
            {targetStale && (
              <div className="rounded border border-[var(--warning)]/50 bg-[var(--warning-soft)] px-2.5 py-1.5 text-[11.5px]">
                该任务进度刚刚已变化（{liveTarget ? `已更新为第 ${liveTarget.round} 轮 · ${liveTarget.humanQuestion || liveTarget.status}` : '已不在待处理列表'}），为防误取消，已锁定当前旧弹窗，请返回核对最新进度。
              </div>
            )}
          </div>
          <div className="mt-4 flex justify-end gap-2">
            <button
              ref={cancelConfirmBackRef}
              disabled={busy || cancelingTopicId !== ''}
              className="rounded-md border border-[var(--border)] px-3 py-1.5 font-medium hover:bg-[var(--accent)]"
              onClick={() => setConfirmTarget(null)}
            >
              返回
            </button>
            <button
              disabled={busy || cancelingTopicId !== '' || targetStale}
              onClick={async () => {
                const snap = confirmTarget;
                await onCancelLoop(snap);
                setConfirmTarget(null);
              }}
              className="rounded-md border border-[var(--destructive)] bg-[var(--destructive)] px-3 py-1.5 font-medium text-white hover:brightness-110 disabled:opacity-50"
            >
              {cancelingTopicId === confirmTarget.topicId ? '取消中…' : '确认取消此任务'}
            </button>
          </div>
        </>
      ) : (
        <>
          <div className="flex items-start justify-between gap-2">
            <h3 id="reused-quit-title" className="text-[15px] font-semibold">
              {mode === 'quit'
                ? !bgSummary.reachable
                  ? '暂时联系不上本地执行设备'
                  : bgSummary.isSyncOnly
                    ? '仅退出窗口，后台保持同步'
                    : '仅退出窗口，后台继续运行'
                : modalUI.title}
            </h3>
            {mode === 'manage' && (
              <button
                type="button"
                disabled={refreshing || busy}
                onClick={onRefresh}
                className="rounded border border-[var(--border)] px-2 py-0.5 text-[11px] hover:bg-[var(--accent)] disabled:opacity-50"
              >
                {refreshing ? '刷新中…' : '刷新状态'}
              </button>
            )}
          </div>
          <p className="mt-2 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
            {mode === 'quit'
              ? !bgSummary.reachable
                ? bgSummary.leaveDescription
                : bgSummary.isSyncOnly
                  ? '当前暂无执行中任务，Companion 后台正在同步协作进度；仅关闭窗口后仍会保持同步。'
                  : status?.ownsDaemon
                    ? `当前共有 ${waitingCount} 项等待答复、${activeCount} 项执行中；${bgSummary.leaveDescription}`
                    : `当前窗口复用已有本地后台进程，无法在此直接停止该共享进程。当前共有 ${waitingCount} 项等待答复、${activeCount} 项执行中；${bgSummary.leaveDescription}`
              : !bgSummary.reachable
                ? `${bgSummary.headline}${bgSummary.lastReachableLabel ? `（上次同步 ${bgSummary.lastReachableLabel}）` : ''}。恢复连接前暂无法确认或取消远端/后台最新状态。`
                : `当前共检测到 ${displayLoops.length} 项进行中或等待答复的协作任务。取消前会显示任务详情与影响范围，并核对最新状态版本，避免误伤新进度。`}
          </p>

          {displayLoops.length > 0 && (
            <div className="my-3 max-h-[32vh] space-y-2 overflow-y-auto rounded border border-[var(--border)] bg-[var(--background)] p-2.5">
              {displayLoops.map(lp => (
                <div key={lp.id} className="flex items-start justify-between gap-2 rounded border border-[var(--border)] bg-[var(--card)] p-2">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] font-medium">
                      <span className="rounded bg-[var(--muted)] px-1.5 py-0.5 text-[10px]">
                        {lp.status === 'waiting_human' ? (lp.forMe === false ? '等同事确认' : '等你确认') : '运行中'}
                      </span>
                      <span className="rounded bg-[var(--muted)] px-1.5 py-0.5 text-[10px]">
                        第 {Math.max(1, lp.round || 1)} 轮
                      </span>
                      {lp.projectName && (
                        <span className="rounded border border-[var(--border)] px-1.5 py-0.5 text-[10px] text-[var(--muted-foreground)]">
                          {lp.projectName}
                        </span>
                      )}
                      <span className="truncate font-semibold">{lp.topicTitle || '协作任务'}</span>
                    </div>
                    {lp.status === 'waiting_human' && (
                      <div className="mt-0.5 text-[10.5px] font-medium text-[var(--foreground)]">
                        {waitingLoopOwnerHint(lp)}
                      </div>
                    )}
                    {lp.humanQuestion && (
                      <div className="mt-1 line-clamp-2 text-[11px] text-[var(--muted-foreground)]">{lp.humanQuestion}</div>
                    )}
                    {hasServerUrl && lp.topicId && (
                      <button
                        type="button"
                        onClick={() => onOpenCollabWeb(lp)}
                        className="mt-1 text-[10.5px] font-medium text-[var(--primary)] underline hover:opacity-80"
                      >
                        {lp.status === 'waiting_human' ? '直达此确认项' : '打开该议题'}
                      </button>
                    )}
                  </div>
                  {mode === 'manage' && (
                    <button
                      type="button"
                      disabled={busy || cancelingTopicId === lp.topicId || !bgSummary.reachable}
                      onClick={() => setConfirmTarget({ ...lp })}
                      className="shrink-0 rounded border border-[var(--destructive)] px-2 py-1 text-[11px] font-medium text-[var(--destructive)] hover:bg-[var(--accent)] disabled:opacity-50"
                    >
                      {cancelingTopicId === lp.topicId ? '取消中…' : '取消此任务'}
                    </button>
                  )}
                </div>
              ))}
            </div>
          )}

          {mode === 'manage' && displayLoops.length === 0 && (
            <div className="my-3 rounded border border-[var(--border)] bg-[var(--background)] px-3 py-4 text-center text-[12px] text-[var(--muted-foreground)]">
              当前没有正在运行或等待答复的协作任务。
            </div>
          )}

          <div className="mt-4 flex flex-wrap justify-end gap-2">
            {modalUI.showBackToQuit ? (
              <button
                ref={manageBackBtnRef}
                disabled={busy}
                className="rounded-md px-3 py-1.5 hover:bg-[var(--accent)]"
                onClick={() => onChangeMode('quit')}
              >
                返回退出选项
              </button>
            ) : (
              <button
                ref={manageBackBtnRef}
                disabled={busy}
                className={
                  modalUI.showQuitWindowButton
                    ? 'rounded-md px-3 py-1.5 hover:bg-[var(--accent)]'
                    : 'rounded-md border border-[var(--border)] px-3 py-1.5 font-medium hover:bg-[var(--accent)]'
                }
                onClick={onClose}
              >
                {modalUI.closeButtonLabel}
              </button>
            )}
            {modalUI.showSwitchToManageButton && (
              <button
                type="button"
                disabled={busy}
                className="rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]"
                onClick={() => onChangeMode('manage')}
              >
                管理/取消任务…
              </button>
            )}
            {modalUI.showOpenWebButton && (
              <button
                disabled={busy}
                className="rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]"
                onClick={() => onOpenCollabWeb()}
              >
                打开协作网页
              </button>
            )}
            {modalUI.showQuitWindowButton && (
              <button
                ref={confirmQuitBtnRef}
                disabled={busy}
                className={
                  !bgSummary.reachable
                    ? 'rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]'
                    : 'rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 py-1.5 font-medium text-[var(--primary-foreground)] hover:brightness-110'
                }
                onClick={onConfirmQuitWindow}
              >
                {!bgSummary.reachable ? '仍要仅关闭窗口' : '确认仅退出窗口'}
              </button>
            )}
          </div>
        </>
      )}
    </dialog>
  );
}
