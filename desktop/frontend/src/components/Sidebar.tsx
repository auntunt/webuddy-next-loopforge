import { useState } from 'react';
import {
  BookOpen,
  BrainCircuit,
  ChevronDown,
  ChevronRight,
  ExternalLink,
  Home,
  Moon,
  Orbit,
  Plus,
  RefreshCw,
  Search,
  Settings,
  Sun,
  Terminal,
  Trash2,
  UsersRound,
  Play,
  Square,
} from 'lucide-react';
import { waitingLoopOwnerHint, type BackgroundSummary } from '../lib/backgroundState';
import { isCollabOnlyDeskMode, resolveDeskDisplayName } from '../lib/deskTopics';
import { resolveInAppTopicEntry, type InAppTopicFocus } from '../lib/inAppEntry';
import type { PendingCollabLoop, RemoteSnapshot, RunnerStatus, WorktreeStatus } from '../lib/types';

interface SidebarProps {
  onHome: () => void;
  onOpenSection?: (section: 'canvas' | 'flow' | 'collab' | 'kb') => void;
  onOpenInAppTopic?: (topicId: string, focus?: InAppTopicFocus) => void;
  collapsed: boolean;
  worktrees: WorktreeStatus[];
  selectedWtId: string;
  remote: RemoteSnapshot | null;
  bgSummary: BackgroundSummary;
  activeView: 'tui' | 'distill';
  distillScore: number | null;
  dark: boolean;
  runner: RunnerStatus | null;
  onSelectWorktree: (id: string) => void;
  onDeleteWorktree: (id: string) => void;
  onOpenNewWorktree: () => void;
  onRefresh: () => void;
  onOpenPalette: () => void;
  onManageLoops: () => void;
  onOpenLoopLink?: (loop: PendingCollabLoop) => void;
  onOpenDelivery: (item: { title: string; ticketId?: string; projectId?: string; status?: string; collabTopicId?: string }) => void;
  onEjectItem: (item: { title: string; reviewId?: string; ticketId?: string; projectId?: string; repositoryId?: string; repoPath?: string }) => void;
  onSwitchView: (v: 'tui' | 'distill') => void;
  onToggleTheme: () => void;
  onOpenSettings: () => void;
  onToggleRunner: () => void;
}

const dotColor = (s: WorktreeStatus['sessionState']) => {
  if (s === 'working') return 'bg-[var(--success)] shadow-[0_0_6px_var(--success)]';
  if (s === 'needs_input') return 'bg-[var(--warning)]';
  if (s === 'ready') return 'bg-[var(--primary)]';
  return 'bg-[var(--muted-foreground)] opacity-40';
};

export function Sidebar(props: SidebarProps) {
  const {
    collapsed,
    worktrees,
    selectedWtId,
    remote,
    bgSummary,
    activeView,
    distillScore,
    dark,
    runner,
  } = props;

  const [missingLinkNotice, setMissingLinkNotice] = useState<{
    title: string;
    hint: string;
    onExternal?: () => void;
  } | null>(null);
  const [localWorkExpanded, setLocalWorkExpanded] = useState(false);

  const hasTeamSession = Boolean(remote?.authOk && remote.user && !remote.user.isGuest);
  const collabOnly = isCollabOnlyDeskMode({
    worktreeCount: worktrees.length,
    hasTeam: hasTeamSession,
    runnerRunning: Boolean(runner?.running),
  });
  const displayName = resolveDeskDisplayName({ user: remote?.user });

  const openLoopInApp = (lp: PendingCollabLoop) => {
    const resolved = resolveInAppTopicEntry({
      topicId: lp.topicId,
      title: lp.topicTitle,
      status: lp.status,
      questionId: lp.questionId,
    });
    if (resolved.kind === 'in_app_topic') {
      setMissingLinkNotice(null);
      if (props.onOpenInAppTopic) {
        props.onOpenInAppTopic(resolved.topicId, resolved.focus);
      } else {
        window.dispatchEvent(
          new CustomEvent('webuddy:open-in-app-topic', {
            detail: { topicId: resolved.topicId, focus: resolved.focus },
          }),
        );
        if (props.onOpenSection) props.onOpenSection('collab');
        else props.onManageLoops();
      }
      return;
    }
    setMissingLinkNotice({
      title: resolved.title,
      hint: resolved.recoveryHint,
      onExternal: props.onOpenLoopLink ? () => props.onOpenLoopLink?.(lp) : undefined,
    });
  };

  const openDeliveryInApp = (it: {
    title: string;
    ticketId?: string;
    projectId?: string;
    status?: string;
    collabTopicId?: string;
  }) => {
    const resolved = resolveInAppTopicEntry({
      collabTopicId: it.collabTopicId,
      title: it.title,
      status: it.status,
    });
    if (resolved.kind === 'in_app_topic') {
      setMissingLinkNotice(null);
      if (props.onOpenInAppTopic) {
        props.onOpenInAppTopic(resolved.topicId, resolved.focus);
      } else {
        window.dispatchEvent(
          new CustomEvent('webuddy:open-in-app-topic', {
            detail: { topicId: resolved.topicId, focus: resolved.focus },
          }),
        );
        if (props.onOpenSection) props.onOpenSection('collab');
        else props.onOpenDelivery(it);
      }
      return;
    }
    setMissingLinkNotice({
      title: resolved.title,
      hint: resolved.recoveryHint,
      onExternal: () => props.onOpenDelivery(it),
    });
  };

  const hasBackgroundWork = bgSummary.hasTasks || !bgSummary.reachable;

  const remoteItems: Array<{
    key: string;
    badge: string;
    title: string;
    sub: string;
    status?: string;
    collabTopicId?: string;
    isDeliveryOnly?: boolean;
    reviewId?: string;
    ticketId?: string;
    projectId?: string;
    repositoryId?: string;
    repoPath?: string;
  }> = [];

  if (remote) {
    const workItems = remote.workItems || [];
    if (workItems.length > 0) {
      workItems
        .filter(wi => !['completed', 'archived'].includes(wi.status))
        .slice(0, 6)
        .forEach(wi =>
          remoteItems.push({
            key: 'wi:' + wi.id,
            badge: wi.key || wi.kind.toUpperCase().slice(0, 3),
            title: wi.title,
            sub:
              wi.status === 'awaiting_review' || wi.status === 'awaiting_signoff'
                ? '待验收 · 点击查看交付'
                : wi.status,
            status: wi.status,
            collabTopicId: wi.id,
            isDeliveryOnly: wi.status === 'awaiting_review' || wi.status === 'awaiting_signoff',
            ticketId: wi.id,
            projectId: wi.projectId,
            repositoryId: wi.repositoryId || '',
          }),
        );
    } else {
      remote.reviews.slice(0, 6).forEach(r =>
        remoteItems.push({
          key: 'rev:' + r.id,
          badge: 'CR',
          title: r.title || r.id,
          sub: r.verdict || r.status,
          reviewId: r.id,
          ticketId: r.issueId || r.id,
          projectId: r.projectId,
          repoPath: r.repoPath,
        }),
      );
      remote.issues
        .filter(i => !['done', 'closed', 'cancelled'].includes(i.status))
        .slice(0, 6)
        .forEach(i =>
          remoteItems.push({
            key: 'iss:' + i.id,
            badge: '#' + i.number,
            title: i.title,
            sub: i.status === 'in_review' ? '待验收 · 点击查看交付' : i.status,
            status: i.status,
            collabTopicId: i.collabTopicId,
            isDeliveryOnly: i.status === 'in_review',
            ticketId: i.id,
            projectId: i.projectId,
            repositoryId: i.repositoryId || i.repositoryIds?.[0] || '',
          }),
        );
    }
  }

  return (
    <aside
      className="flex shrink-0 flex-col overflow-hidden border-r border-[var(--border)] bg-[var(--sidebar)] transition-[width,opacity] duration-200 ease-[var(--ease-drawer)]"
      style={{
        width: collapsed ? 0 : 256,
        opacity: collapsed ? 0 : 1,
        borderRightWidth: collapsed ? 0 : 1,
        pointerEvents: collapsed ? 'none' : 'auto',
      }}
    >
      {/* Top macOS traffic-light clearance bar (88px left padding for Sequoia/Tahoe clearance) */}
      <div className="wails-drag flex h-[46px] shrink-0 items-center justify-between border-b border-[var(--border)] pl-[88px] pr-2.5">
        <div className="flex items-center gap-1.5 text-[12.5px] font-semibold tracking-tight text-[var(--foreground)]">
          <span className="h-1.5 w-1.5 rounded-full bg-[var(--primary)]" />
          <span>Webuddy</span>
        </div>
        <div className="wails-no-drag flex items-center gap-0.5">
          <button
            onClick={props.onRefresh}
            title="同步远端与工作区"
            className="flex h-6 w-6 items-center justify-center rounded-md text-[var(--sidebar-muted)] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]"
          >
            <RefreshCw className="h-3.5 w-3.5" />
          </button>
          <button
            onClick={props.onOpenNewWorktree}
            title="新建 Worktree"
            className="flex h-6 w-6 items-center justify-center rounded-md text-[var(--sidebar-muted)] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]"
          >
            <Plus className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {/* Cmd+K Search Trigger */}
      <div className="px-2 pt-2 pb-1">
        <button onClick={props.onHome} className="mb-1.5 flex h-8 w-full items-center gap-2 rounded-md px-2 text-[13px] font-medium text-[var(--foreground)] hover:bg-[var(--accent)]">
          <Home size={15}/> 返回工作台
        </button>
        {props.onOpenSection && (
          <div className="mb-2 grid grid-cols-3 gap-1">
            <button
              onClick={() => props.onOpenSection?.('canvas')}
              className="flex items-center justify-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] py-1 text-[11px] text-[var(--sidebar-muted)] hover:border-[var(--primary)] hover:text-[var(--foreground)]"
            >
              <Orbit size={12} /> 画布
            </button>
            <button
              onClick={() => props.onOpenSection?.('collab')}
              className="flex items-center justify-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] py-1 text-[11px] text-[var(--sidebar-muted)] hover:border-[var(--primary)] hover:text-[var(--foreground)]"
            >
              <UsersRound size={12} /> 协作
            </button>
            <button
              onClick={() => props.onOpenSection?.('kb')}
              className="flex items-center justify-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] py-1 text-[11px] text-[var(--sidebar-muted)] hover:border-[var(--primary)] hover:text-[var(--foreground)]"
            >
              <BookOpen size={12} /> 知识
            </button>
          </div>
        )}
        <button
          onClick={props.onOpenPalette}
          className="flex w-full items-center justify-between rounded-md border border-[var(--border)] bg-[var(--muted)] px-2.5 py-1.5 text-[12px] text-[var(--sidebar-muted)] transition hover:border-[var(--input)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
        >
          <span className="flex items-center gap-1.5">
            <Search className="h-3.5 w-3.5" />
            <span>搜索工作区或命令…</span>
          </span>
          <kbd className="rounded border border-[var(--border)] bg-[var(--card)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--muted-foreground)]">
            {bgSummary.os === 'darwin' ? '⌘K' : 'Ctrl+K'}
          </kbd>
        </button>
      </div>

      {/* Worktree + Remote Tree */}
      <div className="flex-1 overflow-y-auto px-2 py-1">
        {missingLinkNotice && (
          <div
            role="status"
            data-wb="sidebar-missing-link"
            className="mb-2 rounded-lg border border-[var(--warning)]/50 bg-[var(--card)] p-2 text-[11px] text-[var(--foreground)]"
          >
            <div className="font-medium">「{missingLinkNotice.title}」缺少议题标识</div>
            <p className="mt-0.5 text-[10.5px] leading-snug text-[var(--sidebar-muted)]">
              {missingLinkNotice.hint}
            </p>
            <div className="mt-1.5 flex flex-wrap items-center gap-1">
              <button
                type="button"
                onClick={() => {
                  setMissingLinkNotice(null);
                  props.onOpenPalette();
                }}
                className="rounded border border-[var(--border)] bg-[var(--background)] px-1.5 py-0.5 text-[10px] hover:bg-[var(--accent)]"
              >
                客户端内查找
              </button>
              <button
                type="button"
                onClick={() => {
                  setMissingLinkNotice(null);
                  props.onRefresh();
                }}
                className="rounded border border-[var(--border)] bg-[var(--background)] px-1.5 py-0.5 text-[10px] hover:bg-[var(--accent)]"
              >
                刷新恢复
              </button>
              {missingLinkNotice.onExternal && (
                <button
                  type="button"
                  onClick={() => {
                    const fn = missingLinkNotice.onExternal;
                    setMissingLinkNotice(null);
                    fn?.();
                  }}
                  className="rounded border border-[var(--border)] bg-[var(--background)] px-1.5 py-0.5 text-[10px] text-[var(--sidebar-muted)] hover:bg-[var(--accent)]"
                >
                  在浏览器中打开
                </button>
              )}
              <button
                type="button"
                onClick={() => setMissingLinkNotice(null)}
                className="ml-auto px-1 text-[10px] text-[var(--sidebar-muted)] hover:text-[var(--foreground)]"
              >
                关闭
              </button>
            </div>
          </div>
        )}
        {hasBackgroundWork && (
          <div
            data-bg-card="sidebar"
            data-bg-reachable={bgSummary.reachable ? '1' : '0'}
            className={`mb-2 mt-1 rounded-lg border bg-[var(--card)] p-2 ${
              !bgSummary.reachable ? 'border-[var(--destructive)]/45' : 'border-[var(--success)]/35'
            }`}
          >
            <div className="flex items-center justify-between gap-1 text-[11px] font-semibold text-[var(--foreground)]">
              <span className="flex min-w-0 items-center gap-1.5">
                <span
                  className={`h-2 w-2 shrink-0 rounded-full ${
                    !bgSummary.reachable
                      ? 'bg-[var(--destructive)]'
                      : bgSummary.activeCount > 0
                        ? 'bg-[var(--success)] shadow-[0_0_6px_var(--success)]'
                        : 'bg-[var(--warning)]'
                  }`}
                />
                <span className="truncate">
                  {bgSummary.totalCount > 0
                    ? `本机协作任务 (${bgSummary.totalCount})`
                    : bgSummary.isSyncOnly
                      ? '本机后台同步'
                      : '本地执行设备状态'}
                </span>
              </span>
              <button
                type="button"
                onClick={props.onManageLoops}
                className="shrink-0 rounded px-1.5 py-0.5 text-[10.5px] font-normal text-[var(--primary)] hover:bg-[var(--accent)]"
              >
                管理
              </button>
            </div>
            <div className="mt-1 text-[10.5px] leading-snug text-[var(--sidebar-muted)]">
              {bgSummary.reachable ? (
                <span>
                  {bgSummary.headline} · {bgSummary.quitShortHint}
                </span>
              ) : (
                <span>
                  {bgSummary.headline}
                  {bgSummary.lastReachableLabel ? `（上次同步 ${bgSummary.lastReachableLabel}）` : ''}
                </span>
              )}
            </div>
            {bgSummary.sortedLoops.length > 0 && (
              <div className="mt-1.5 space-y-1">
                {bgSummary.sortedLoops.slice(0, 4).map(lp => (
                  <div
                    key={lp.id}
                    className="flex items-stretch gap-1 rounded-md border border-[var(--border)] bg-[var(--background)] transition hover:bg-[var(--sidebar-row-hover)]"
                  >
                    <button
                      type="button"
                      onClick={() => openLoopInApp(lp)}
                      title={lp.status === 'waiting_human' ? '在应用内直达此确认项' : '在应用内查看该议题'}
                      className="flex min-w-0 flex-1 flex-col px-2 py-1.5 text-left"
                    >
                      <div className="flex items-center justify-between gap-1">
                        <span className="truncate text-[11.5px] font-medium text-[var(--foreground)]">
                          {lp.topicTitle || lp.topicId}
                        </span>
                        <span className="shrink-0 rounded bg-[var(--muted)] px-1 py-0.5 text-[9.5px] text-[var(--foreground)]">
                          {lp.status === 'waiting_human' ? (lp.forMe === false ? '等同事确认' : '等你确认') : '执行中'}
                        </span>
                      </div>
                      <div className="mt-0.5 truncate text-[10px] text-[var(--sidebar-muted)]">
                        {lp.status === 'waiting_human'
                          ? waitingLoopOwnerHint(lp)
                          : `第 ${Math.max(1, lp.round || 1)} 轮${lp.projectName ? ` · ${lp.projectName}` : ''}`}
                      </div>
                    </button>
                    {props.onOpenLoopLink && (
                      <button
                        type="button"
                        onClick={e => {
                          e.stopPropagation();
                          props.onOpenLoopLink?.(lp);
                        }}
                        title="在浏览器中打开"
                        aria-label="在浏览器中打开"
                        className="flex w-6 shrink-0 items-center justify-center border-l border-[var(--border)] text-[var(--sidebar-muted)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
                      >
                        <ExternalLink className="h-3 w-3" />
                      </button>
                    )}
                  </div>
                ))}
              </div>
            )}
          </div>
        )}

        {collabOnly ? (
          <div className="pt-2">
            <button
              type="button"
              data-testid="sidebar-local-tools-toggle"
              aria-expanded={localWorkExpanded}
              onClick={() => setLocalWorkExpanded(v => !v)}
              className="flex w-full items-center justify-between rounded-md px-1.5 py-1 text-[11px] font-medium text-[var(--sidebar-muted)] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]"
            >
              <span>本地开发工具（工作区 / 终端）</span>
              {localWorkExpanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
            </button>
            {localWorkExpanded && (
              <div className="mt-1 px-2 py-1 text-[11.5px] text-[var(--sidebar-muted)]">
                暂无工作区，点击右上 + 新建
              </div>
            )}
          </div>
        ) : (
          <>
            <div className="px-1.5 pt-2 pb-1 text-[11px] font-medium text-[var(--sidebar-muted)]">
              工作区 ({worktrees.length})
            </div>
            {worktrees.length === 0 ? (
              <div className="px-2 py-2 text-[11.5px] text-[var(--sidebar-muted)]">
                暂无工作区，点击右上 + 新建
              </div>
            ) : (
              worktrees.map(wt => {
                const active = wt.id === selectedWtId;
                return (
                  <div
                    key={wt.id}
                    onClick={() => props.onSelectWorktree(wt.id)}
                    className={`group mb-0.5 flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 transition ${
                      active
                        ? 'bg-[var(--sidebar-row-active)] shadow-[0_0_0_1px_var(--border)]'
                        : 'hover:bg-[var(--sidebar-row-hover)]'
                    }`}
                  >
                    <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dotColor(wt.sessionState)}`} />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-[12.5px] font-medium text-[var(--foreground)]">
                        {wt.title || wt.branch}
                      </div>
                      <div className="truncate text-[11px] text-[var(--sidebar-muted)]">
                        {wt.branch} · {wt.dirtyCount > 0 ? `${wt.dirtyCount} 改动` : 'clean'}
                      </div>
                    </div>
                    <button
                      onClick={e => {
                        e.stopPropagation();
                        props.onDeleteWorktree(wt.id);
                      }}
                      title="移除工作区…" aria-label={`移除工作区 ${wt.title || wt.branch}`}
                      className="hidden h-5 w-5 shrink-0 items-center justify-center rounded text-[var(--sidebar-muted)] hover:bg-[var(--accent)] hover:text-[var(--destructive)] group-hover:flex"
                    >
                      <Trash2 className="h-3 w-3" />
                    </button>
                  </div>
                );
              })
            )}
          </>
        )}

        <div className="px-1.5 pt-3 pb-1 text-[11px] font-medium text-[var(--sidebar-muted)]">
          远端队列 (Eject)
        </div>
        {remoteItems.length === 0 ? (
          <div className="px-2 py-1.5 text-[11.5px] text-[var(--sidebar-muted)]">
            暂无待接管事项
          </div>
        ) : (
          remoteItems.map(it =>
            it.isDeliveryOnly ? (
              <div
                key={it.key}
                data-remote-item={it.key}
                data-delivery-only="1"
                className="mb-0.5 flex items-center gap-1.5 rounded-md px-2 py-1.5 hover:bg-[var(--sidebar-row-hover)]"
              >
                <button
                  type="button"
                  onClick={() =>
                    openDeliveryInApp({
                      title: it.title,
                      ticketId: it.ticketId,
                      projectId: it.projectId,
                      status: it.status,
                      collabTopicId: it.collabTopicId,
                    })
                  }
                  title="在应用内查看交付与验收结果（不创建工作区或启动助手）"
                  className="flex min-w-0 flex-1 items-center gap-2 text-left"
                >
                  <span className="shrink-0 rounded border border-[var(--border)] bg-[var(--muted)] px-1 py-0.5 font-mono text-[10px] text-[var(--sidebar-muted)]">
                    {it.badge}
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-[12px] text-[var(--foreground)]">{it.title}</div>
                    <div className="truncate text-[10.5px] text-[var(--sidebar-muted)]">{it.sub}</div>
                  </div>
                </button>
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation();
                    props.onOpenDelivery({
                      title: it.title,
                      ticketId: it.ticketId,
                      projectId: it.projectId,
                      status: it.status,
                      collabTopicId: it.collabTopicId,
                    });
                  }}
                  title="在浏览器中打开"
                  aria-label="在浏览器中打开"
                  className="flex h-6 w-6 shrink-0 items-center justify-center rounded border border-transparent text-[var(--sidebar-muted)] hover:border-[var(--border)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
                >
                  <ExternalLink className="h-3 w-3" />
                </button>
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation();
                    props.onEjectItem({
                      title: it.title,
                      reviewId: it.reviewId,
                      ticketId: it.ticketId,
                      projectId: it.projectId,
                      repositoryId: it.repositoryId,
                      repoPath: it.repoPath,
                    });
                  }}
                  title="点击后会在本机准备隔离工作区并启动本地助手继续处理该事项"
                  className="shrink-0 rounded border border-[var(--border)] bg-[var(--background)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--foreground)] hover:bg-[var(--accent)]"
                >
                  在本机继续
                </button>
              </div>
            ) : (
              <div
                key={it.key}
                data-remote-item={it.key}
                onClick={() =>
                  props.onEjectItem({
                    title: it.title,
                    reviewId: it.reviewId,
                    ticketId: it.ticketId,
                    projectId: it.projectId,
                    repositoryId: it.repositoryId,
                    repoPath: it.repoPath,
                  })
                }
                title="点击后会在本机准备隔离工作区并启动助手继续处理"
                className="mb-0.5 flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 hover:bg-[var(--sidebar-row-hover)]"
              >
                <span className="shrink-0 rounded border border-[var(--border)] bg-[var(--muted)] px-1 py-0.5 font-mono text-[10px] text-[var(--sidebar-muted)]">
                  {it.badge}
                </span>
                <div className="min-w-0 flex-1">
                  <div className="truncate text-[12px] text-[var(--foreground)]">{it.title}</div>
                  <div className="truncate text-[10.5px] text-[var(--sidebar-muted)]">{it.sub}</div>
                </div>
              </div>
            ),
          )
        )}
      </div>

      {/* Footer Navigation & Controls */}
      <div className="border-t border-[var(--border)] p-2">
        <button
          onClick={() => props.onSwitchView('tui')}
          className={`mb-0.5 flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-[12px] font-medium transition ${
            activeView === 'tui'
              ? 'bg-[var(--sidebar-row-active)] text-[var(--foreground)] shadow-[0_0_0_1px_var(--border)]'
              : 'text-[var(--sidebar-muted)] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]'
          }`}
        >
          <Terminal className="h-3.5 w-3.5" />
          <span>TUI 指挥台</span>
        </button>

        <button
          onClick={() => props.onSwitchView('distill')}
          className={`mb-1.5 flex w-full items-center justify-between rounded-md px-2 py-1.5 text-[12px] font-medium transition ${
            activeView === 'distill'
              ? 'bg-[var(--sidebar-row-active)] text-[var(--foreground)] shadow-[0_0_0_1px_var(--border)]'
              : 'text-[var(--sidebar-muted)] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]'
          }`}
        >
          <span className="flex items-center gap-2">
            <BrainCircuit className="h-3.5 w-3.5" />
            <span>自我蒸馏图谱</span>
          </span>
          {distillScore !== null && (
            <span className="font-mono text-[10.5px] text-[var(--muted-foreground)]">{distillScore}%</span>
          )}
        </button>

        <div className="flex items-center gap-1 border-t border-[var(--border)] pt-1.5">
          <button
            onClick={props.onToggleTheme}
            className="flex flex-1 items-center gap-1.5 rounded-md px-2 py-1 text-[11.5px] text-[var(--sidebar-muted)] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]"
          >
            {dark ? <Sun className="h-3.5 w-3.5" /> : <Moon className="h-3.5 w-3.5" />}
            <span>{dark ? '浅色' : '深色'}</span>
          </button>
          <button
            onClick={props.onOpenSettings}
            className="flex flex-1 items-center gap-1.5 rounded-md px-2 py-1 text-[11.5px] text-[var(--sidebar-muted)] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]"
          >
            <Settings className="h-3.5 w-3.5" />
            <span>设置</span>
          </button>
        </div>

        <div className="mt-1 flex items-center justify-between px-2 text-[11px] text-[var(--sidebar-muted)]">
          <span className="truncate">
            {!remote
              ? '本地模式'
              : !remote.reachable
                ? '远端离线'
                : remote.authOk && remote.user
                  ? `在线 · ${displayName || remote.user.loginName}`
                  : '远端可达 (访客)'}
          </span>
          <button
            onClick={props.onToggleRunner}
            className="flex items-center gap-1 rounded px-1.5 py-0.5 text-[10.5px] hover:bg-[var(--sidebar-row-hover)] hover:text-[var(--foreground)]"
          >
            {runner?.running ? (
              <>
                <Square className="h-2.5 w-2.5 text-[var(--success)]" />
                <span>Runner</span>
              </>
            ) : (
              <>
                <Play className="h-2.5 w-2.5" />
                <span>Runner</span>
              </>
            )}
          </button>
        </div>
      </div>
    </aside>
  );
}
