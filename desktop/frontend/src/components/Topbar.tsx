import { useEffect, useRef, useState } from 'react';
import { Home, ChevronDown, ExternalLink, GitBranch, PanelLeft, PanelRight, Terminal, UploadCloud } from 'lucide-react';
import type { BackgroundSummary } from '../lib/backgroundState';
import type { ToolInfo, WorktreeStatus } from '../lib/types';

interface TopbarProps {
  onHome: () => void;
  sidebarCollapsed: boolean;
  drawerOpen: boolean;
  worktree: WorktreeStatus | null;
  tools: ToolInfo[];
  layoutCount: 1 | 2 | 4;
  bgSummary: BackgroundSummary;
  onToggleSidebar: () => void;
  onToggleDrawer: () => void;
  onManageLoops: () => void;
  onLaunchTUI: (toolId: string) => void;
  onWakeDesktop: (toolId: string, inTerminal?: boolean) => void;
  onChangeLayout: (n: 1 | 2 | 4) => void;
  onSyncCandidate?: () => void;
  syncBusy?: boolean;
}

export function Topbar(props: TopbarProps) {
  const { sidebarCollapsed, drawerOpen, worktree, tools, layoutCount, bgSummary } = props;
  const hasBgWork = bgSummary.hasTasks || !bgSummary.reachable;
  const [ideOpen, setIdeOpen] = useState(false);
  const menuRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const close = (e: MouseEvent) => {
      if (menuRef.current && !menuRef.current.contains(e.target as Node)) {
        setIdeOpen(false);
      }
    };
    window.addEventListener('click', close);
    return () => window.removeEventListener('click', close);
  }, []);

  const availTUIs = tools.filter(t => t.available && t.kind === 'tui');
  const availDesks = tools.filter(t => t.available && (t.kind === 'desktop' || t.kind === 'terminal'));

  return (
    <header
      className={`wails-drag flex h-[46px] shrink-0 items-center justify-between border-b border-[var(--border)] bg-[var(--background)] pr-3 ${
        sidebarCollapsed ? 'pl-[88px]' : 'pl-3'
      }`}
    >
      {/* Left: Sidebar toggle + Breadcrumb */}
      <div className="wails-no-drag flex min-w-0 items-center gap-2">
        <button
          onClick={props.onToggleSidebar}
          title={bgSummary.os === 'darwin' ? '切换侧栏 (⌘B)' : '切换侧栏 (Ctrl+B)'}
          className="flex h-7 w-7 items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
        >
          <PanelLeft className="h-4 w-4" />
        </button>

        {sidebarCollapsed && <button type="button" onClick={props.onHome} aria-label="返回工作台" title="返回工作台" className="rounded-md p-1 hover:bg-[var(--accent)]"><Home size={15}/></button>}
        <div className="flex min-w-0 items-center gap-2">
          <span className="max-w-[180px] truncate text-[13px] font-semibold tracking-tight text-[var(--foreground)]">
            {worktree ? worktree.title || 'Workspace' : 'Webuddy Companion'}
          </span>
          {worktree && (
            <span className="inline-flex max-w-[200px] items-center gap-1 truncate rounded-full border border-[var(--border)] bg-[var(--muted)] px-2 py-0.5 font-mono text-[11px] text-[var(--muted-foreground)]">
              <GitBranch className="h-3 w-3 shrink-0" />
              <span className="truncate">{worktree.branch}</span>
            </span>
          )}
          {hasBgWork && (
            <button
              type="button"
              onClick={props.onManageLoops}
              title={bgSummary.topbarTitle}
              data-bg-reachable={bgSummary.reachable ? '1' : '0'}
              className={`inline-flex max-w-[320px] items-center gap-1.5 truncate rounded-full border bg-[var(--muted)] px-2.5 py-0.5 text-[11px] font-medium text-[var(--foreground)] transition hover:bg-[var(--accent)] ${
                !bgSummary.reachable
                  ? 'border-[var(--destructive)]/50'
                  : 'border-[var(--success)]/40'
              }`}
            >
              <span
                className={`h-1.5 w-1.5 shrink-0 rounded-full ${
                  !bgSummary.reachable
                    ? 'bg-[var(--destructive)]'
                    : bgSummary.activeCount > 0
                      ? 'bg-[var(--success)] shadow-[0_0_6px_var(--success)]'
                      : 'bg-[var(--warning)]'
                }`}
              />
              <span className="truncate">{bgSummary.topbarLabel}</span>
            </button>
          )}
        </div>
      </div>

      {/* Right: Sync-to-Canvas + Quiet TUI launchers + IDE dropdown + 1/2/4 layout + Drawer toggle */}
      <div className="wails-no-drag flex items-center gap-1.5">
        {worktree && !worktree.localOnly && (worktree.projectId || worktree.ticketId) && props.onSyncCandidate && (
          <button
            type="button"
            data-testid="topbar-sync-candidate-btn"
            disabled={props.syncBusy}
            onClick={props.onSyncCandidate}
            title="将当前工作区改动冻结为候选版，同步到协作画布与网页端供体验验收"
            className="flex h-7 items-center gap-1 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-2.5 text-[12px] font-medium text-[var(--primary-foreground)] transition hover:brightness-110 disabled:opacity-60"
          >
            <UploadCloud className="h-3.5 w-3.5" />
            <span>
              {props.syncBusy
                ? '正在同步候选版…'
                : (worktree.dirtyCount ?? 0) > 0
                  ? `同步到协作 (${worktree.dirtyCount} 改动)`
                  : '同步到协作画布'}
            </span>
          </button>
        )}
        <div className="hidden items-center gap-1 sm:flex">
          {availTUIs.map(t => (
            <button
              key={t.id}
              onClick={() => props.onLaunchTUI(t.id)}
              className="flex h-7 items-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] font-medium text-[var(--foreground)] transition hover:border-[var(--input)] hover:bg-[var(--accent)]"
            >
              <Terminal className="h-3 w-3 text-[var(--muted-foreground)]" />
              <span>{t.name.split(' ')[0]}</span>
            </button>
          ))}
        </div>

        <div ref={menuRef} className="relative">
          <button
            onClick={e => {
              e.stopPropagation();
              setIdeOpen(o => !o);
            }}
            className="flex h-7 items-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] font-medium text-[var(--foreground)] hover:border-[var(--input)] hover:bg-[var(--accent)]"
          >
            <span>打开 IDE</span>
            <ChevronDown className="h-3 w-3 text-[var(--muted-foreground)]" />
          </button>

          {ideOpen && (
            <div className="absolute right-0 top-[calc(100%+6px)] z-40 flex min-w-[172px] flex-col gap-0.5 rounded-lg bg-[var(--popover)] p-1 shadow-[var(--shadow-popover)]">
              {availDesks.map(d => (
                <button
                  key={d.id}
                  onClick={() => {
                    setIdeOpen(false);
                    props.onWakeDesktop(d.id, false);
                  }}
                  className="flex items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-[12px] text-[var(--popover-foreground)] hover:bg-[var(--accent)]"
                >
                  <ExternalLink className="h-3.5 w-3.5 text-[var(--muted-foreground)]" />
                  <span>{d.name}</span>
                </button>
              ))}
              <button
                onClick={() => {
                  setIdeOpen(false);
                  props.onWakeDesktop('', true);
                }}
                className="flex items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-[12px] text-[var(--popover-foreground)] hover:bg-[var(--accent)]"
              >
                <Terminal className="h-3.5 w-3.5 text-[var(--muted-foreground)]" />
                <span>弹出到系统终端</span>
              </button>
            </div>
          )}
        </div>

        <div className="flex items-center gap-0.5 rounded-md border border-[var(--border)] bg-[var(--muted)] p-0.5">
          {([1, 2, 4] as const).map(n => (
            <button
              key={n}
              onClick={() => props.onChangeLayout(n)}
              title={`${n} 分屏`}
              className={`h-[22px] rounded px-2 text-[11px] font-medium transition ${
                layoutCount === n
                  ? 'bg-[var(--card)] text-[var(--foreground)] shadow-sm'
                  : 'text-[var(--muted-foreground)] hover:text-[var(--foreground)]'
              }`}
            >
              {n}
            </button>
          ))}
        </div>

        <button
          onClick={props.onToggleDrawer}
          title="知识嵌入与预检抽屉 (⌘.)"
          className={`flex h-7 w-7 items-center justify-center rounded-md border transition ${
            drawerOpen
              ? 'border-[var(--input)] bg-[var(--accent)] text-[var(--foreground)]'
              : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]'
          }`}
        >
          <PanelRight className="h-4 w-4" />
        </button>
      </div>
    </header>
  );
}
