import {
  BrainCircuit,
  Moon,
  Plus,
  RefreshCw,
  Search,
  Settings,
  Sun,
  Terminal,
  Trash2,
  Play,
  Square,
} from 'lucide-react';
import type { BridgeStatus, PendingCollabLoop, RemoteSnapshot, RunnerStatus, WorktreeStatus } from '../lib/types';

interface SidebarProps {
  collapsed: boolean;
  worktrees: WorktreeStatus[];
  selectedWtId: string;
  remote: RemoteSnapshot | null;
  pendingLoops: PendingCollabLoop[];
  bridgeStatus: BridgeStatus | null;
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
  onEjectItem: (item: { title: string; reviewId?: string; ticketId?: string; projectId?: string; repoPath?: string }) => void;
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
    pendingLoops,
    bridgeStatus,
    activeView,
    distillScore,
    dark,
    runner,
  } = props;

  const activeLoopCount = bridgeStatus?.activeLoops || 0;
  const waitingLoopCount = bridgeStatus?.waitingLoops || 0;
  const pendingCount = Math.max(pendingLoops.length, activeLoopCount + waitingLoopCount);
  const hasBackgroundWork =
    pendingCount > 0 || Boolean(bridgeStatus?.needsSyncPoll) || (bridgeStatus?.pendingSyncCount || 0) > 0;

  const remoteItems: Array<{
    key: string;
    badge: string;
    title: string;
    sub: string;
    reviewId?: string;
    ticketId?: string;
    projectId?: string;
    repoPath?: string;
  }> = [];

  if (remote) {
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
          sub: i.status,
          ticketId: i.id,
          projectId: i.projectId,
        }),
      );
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
        <button
          onClick={props.onOpenPalette}
          className="flex w-full items-center justify-between rounded-md border border-[var(--border)] bg-[var(--muted)] px-2.5 py-1.5 text-[12px] text-[var(--sidebar-muted)] transition hover:border-[var(--input)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
        >
          <span className="flex items-center gap-1.5">
            <Search className="h-3.5 w-3.5" />
            <span>搜索工作区或命令…</span>
          </span>
          <kbd className="rounded border border-[var(--border)] bg-[var(--card)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--muted-foreground)]">
            ⌘K
          </kbd>
        </button>
      </div>

      {/* Worktree + Remote Tree */}
      <div className="flex-1 overflow-y-auto px-2 py-1">
        {hasBackgroundWork && (
          <div className="mb-2 mt-1 rounded-lg border border-[var(--success)]/35 bg-[var(--card)] p-2">
            <div className="flex items-center justify-between gap-1 text-[11px] font-semibold text-[var(--foreground)]">
              <span className="flex items-center gap-1.5">
                <span
                  className={`h-2 w-2 shrink-0 rounded-full ${
                    activeLoopCount > 0
                      ? 'bg-[var(--success)] shadow-[0_0_6px_var(--success)]'
                      : 'bg-[var(--warning)]'
                  }`}
                />
                <span>本机协作任务 ({pendingCount || 1})</span>
              </span>
              <button
                type="button"
                onClick={props.onManageLoops}
                className="rounded px-1.5 py-0.5 text-[10.5px] font-normal text-[var(--primary)] hover:bg-[var(--accent)]"
              >
                管理
              </button>
            </div>
            <div className="mt-1 text-[10.5px] leading-snug text-[var(--sidebar-muted)]">
              后台独立执行，关窗或 ⌘Q 后继续运行，可放心离开
            </div>
            {pendingLoops.length > 0 && (
              <div className="mt-1.5 space-y-1">
                {pendingLoops.slice(0, 4).map(lp => (
                  <button
                    key={lp.id}
                    type="button"
                    onClick={props.onManageLoops}
                    className="flex w-full flex-col rounded-md border border-[var(--border)] bg-[var(--background)] px-2 py-1.5 text-left transition hover:bg-[var(--sidebar-row-hover)]"
                  >
                    <div className="flex items-center justify-between gap-1">
                      <span className="truncate text-[11.5px] font-medium text-[var(--foreground)]">
                        {lp.topicTitle || lp.topicId}
                      </span>
                      <span className="shrink-0 rounded bg-[var(--muted)] px-1 py-0.5 text-[9.5px] text-[var(--foreground)]">
                        {lp.status === 'waiting_human' ? '待答复' : '执行中'}
                      </span>
                    </div>
                    <div className="mt-0.5 truncate text-[10px] text-[var(--sidebar-muted)]">
                      第 {Math.max(1, lp.round || 1)} 轮
                      {lp.projectName ? ` · ${lp.projectName}` : ''}
                    </div>
                  </button>
                ))}
              </div>
            )}
          </div>
        )}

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

        <div className="px-1.5 pt-3 pb-1 text-[11px] font-medium text-[var(--sidebar-muted)]">
          远端队列 (Eject)
        </div>
        {remoteItems.length === 0 ? (
          <div className="px-2 py-1.5 text-[11.5px] text-[var(--sidebar-muted)]">
            暂无待接管事项
          </div>
        ) : (
          remoteItems.map(it => (
            <div
              key={it.key}
              onClick={() =>
                props.onEjectItem({
                  title: it.title,
                  reviewId: it.reviewId,
                  ticketId: it.ticketId,
                  projectId: it.projectId,
                  repoPath: it.repoPath,
                })
              }
              title="在本机继续此任务"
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
          ))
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
                  ? `在线 · ${remote.user.chineseName || remote.user.loginName}`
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
