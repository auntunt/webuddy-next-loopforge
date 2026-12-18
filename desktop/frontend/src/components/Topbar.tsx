import { useEffect, useRef, useState } from 'react';
import { ChevronDown, ExternalLink, GitBranch, PanelLeft, PanelRight, Terminal } from 'lucide-react';
import type { BridgeStatus, PendingCollabLoop, ToolInfo, WorktreeStatus } from '../lib/types';

interface TopbarProps {
  sidebarCollapsed: boolean;
  drawerOpen: boolean;
  worktree: WorktreeStatus | null;
  tools: ToolInfo[];
  layoutCount: 1 | 2 | 4;
  pendingLoops: PendingCollabLoop[];
  bridgeStatus: BridgeStatus | null;
  onToggleSidebar: () => void;
  onToggleDrawer: () => void;
  onManageLoops: () => void;
  onLaunchTUI: (toolId: string) => void;
  onWakeDesktop: (toolId: string, inTerminal?: boolean) => void;
  onChangeLayout: (n: 1 | 2 | 4) => void;
}

export function Topbar(props: TopbarProps) {
  const { sidebarCollapsed, drawerOpen, worktree, tools, layoutCount, pendingLoops, bridgeStatus } = props;
  const activeCount = bridgeStatus?.activeLoops || 0;
  const waitingCount = bridgeStatus?.waitingLoops || 0;
  const loopTotal = Math.max(pendingLoops.length, activeCount + waitingCount);
  const hasBgWork = loopTotal > 0 || Boolean(bridgeStatus?.needsSyncPoll) || (bridgeStatus?.pendingSyncCount || 0) > 0;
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
          title="切换侧栏 (⌘B)"
          className="flex h-7 w-7 items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
        >
          <PanelLeft className="h-4 w-4" />
        </button>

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
              title="后台协作任务独立运行中，关闭窗口或 ⌘Q 不会中断"
              className="inline-flex max-w-[260px] items-center gap-1.5 truncate rounded-full border border-[var(--success)]/40 bg-[var(--muted)] px-2.5 py-0.5 text-[11px] font-medium text-[var(--foreground)] transition hover:bg-[var(--accent)]"
            >
              <span
                className={`h-1.5 w-1.5 shrink-0 rounded-full ${
                  activeCount > 0 ? 'bg-[var(--success)] shadow-[0_0_6px_var(--success)]' : 'bg-[var(--warning)]'
                }`}
              />
              <span className="truncate">
                {activeCount > 0
                  ? `后台执行中 (${loopTotal || activeCount}) · 可关窗离开`
                  : waitingCount > 0
                    ? `等待网页答复 (${waitingCount}) · 可关窗离开`
                    : '后台同步中 · 可关窗离开'}
              </span>
            </button>
          )}
        </div>
      </div>

      {/* Right: Quiet TUI launchers + IDE dropdown + 1/2/4 layout + Drawer toggle */}
      <div className="wails-no-drag flex items-center gap-1.5">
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
