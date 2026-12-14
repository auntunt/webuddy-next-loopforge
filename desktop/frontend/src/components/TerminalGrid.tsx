import { useEffect, useRef } from 'react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { BookOpen, Play, Plus, Terminal as TerminalIcon, X, Zap } from 'lucide-react';
import { getWSBase } from '../lib/api';
import type { PTYSessionSummary, ToolInfo, WorktreeStatus } from '../lib/types';

interface TerminalPaneProps {
  session: PTYSessionSummary;
  active: boolean;
  dark: boolean;
  onFocus: () => void;
  onInject: (sessionId: string) => void;
  onKill: (sessionId: string) => void;
  onExit: () => void;
}

function readTermTheme() {
  const css = getComputedStyle(document.documentElement);
  return {
    background: css.getPropertyValue('--term-bg').trim() || '#000000',
    foreground: css.getPropertyValue('--term-fg').trim() || '#e5e7eb',
    cursor: css.getPropertyValue('--term-cursor').trim() || '#4f7cff',
    selectionBackground: css.getPropertyValue('--term-sel').trim() || 'rgba(79,124,255,0.28)',
  };
}

function TerminalPane({ session, active, dark, onFocus, onInject, onKill, onExit }: TerminalPaneProps) {
  const hostRef = useRef<HTMLDivElement>(null);
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const wsRef = useRef<WebSocket | null>(null);

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;

    const term = new Terminal({
      cursorBlink: true,
      fontSize: 13,
      lineHeight: 1.28,
      fontFamily: 'ui-monospace, "SF Mono", Menlo, Monaco, Consolas, monospace',
      scrollback: 5000,
      theme: readTermTheme(),
    });
    const fitAddon = new FitAddon();
    term.loadAddon(fitAddon);
    term.open(host);
    termRef.current = term;
    fitRef.current = fitAddon;

    let closed = false;
    let ro: ResizeObserver | null = null;

    const sendResize = () => {
      try {
        fitAddon.fit();
        const ws = wsRef.current;
        if (ws && ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
        }
      } catch {
        // ignore transient resize errors
      }
    };

    getWSBase().then(wsBase => {
      if (closed) return;
      const ws = new WebSocket(`${wsBase}/ws/pty/${encodeURIComponent(session.id)}`);
      wsRef.current = ws;

      ws.onopen = () => {
        sendResize();
        if (active) term.focus();
      };
      ws.onmessage = ev => {
        const msg = JSON.parse(ev.data as string) as { type: string; data?: string };
        if (msg.type === 'data' && msg.data) {
          term.write(msg.data);
        } else if (msg.type === 'exit') {
          term.write('\r\n\x1b[90m[session exited]\x1b[0m\r\n');
          onExit();
        }
      };

      const dataDisposable = term.onData(data => {
        if (ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: 'data', data }));
        }
      });

      ro = new ResizeObserver(() => sendResize());
      ro.observe(host);

      ws.onclose = () => dataDisposable.dispose();
    });

    const timer = window.setTimeout(sendResize, 40);

    return () => {
      closed = true;
      window.clearTimeout(timer);
      ro?.disconnect();
      wsRef.current?.close();
      term.dispose();
    };
    // Reconnect only when session.id changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session.id]);

  useEffect(() => {
    if (termRef.current) {
      termRef.current.options.theme = readTermTheme();
    }
  }, [dark]);

  useEffect(() => {
    if (active) {
      fitRef.current?.fit();
      termRef.current?.focus();
    }
  }, [active]);

  const dotClass =
    session.state === 'working'
      ? 'bg-[var(--success)] shadow-[0_0_6px_var(--success)]'
      : session.state === 'needs_input'
        ? 'bg-[var(--warning)]'
        : 'bg-[var(--muted-foreground)] opacity-45';

  return (
    <div
      onClick={onFocus}
      className={`flex min-h-0 min-w-0 flex-col overflow-hidden rounded-lg border bg-[var(--term-bg)] transition ${
        active ? 'border-[var(--input)]' : 'border-[var(--border)]'
      }`}
    >
      <div className="flex h-[30px] shrink-0 items-center justify-between border-b border-[var(--border)] bg-[var(--card)] px-2.5 text-[11.5px]">
        <div className="flex min-w-0 items-center gap-2">
          <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dotClass}`} />
          <span className="font-medium text-[var(--foreground)]">{session.toolId}</span>
          <span className="truncate text-[var(--muted-foreground)]">
            {session.worktreePath.split('/').pop()}
          </span>
        </div>
        <div className="flex items-center gap-1">
          <button
            onClick={e => {
              e.stopPropagation();
              onInject(session.id);
            }}
            title="挂载知识并注入当前会话"
            className="flex h-5 items-center gap-1 rounded px-1.5 text-[11px] text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]"
          >
            <Zap className="h-3 w-3" />
            <span>注入</span>
          </button>
          <button
            onClick={e => {
              e.stopPropagation();
              onKill(session.id);
            }}
            title="关闭会话"
            className="flex h-5 w-5 items-center justify-center rounded text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--destructive)]"
          >
            <X className="h-3 w-3" />
          </button>
        </div>
      </div>
      <div ref={hostRef} className="min-h-0 flex-1 overflow-hidden p-1.5" />
    </div>
  );
}

interface TerminalGridProps {
  sessions: PTYSessionSummary[];
  paneSessionIds: string[];
  activeSessionId: string | null;
  layoutCount: 1 | 2 | 4;
  dark: boolean;
  worktree: WorktreeStatus | null;
  tools: ToolInfo[];
  onSelectSession: (id: string) => void;
  onInjectSession: (id: string) => void;
  onKillSession: (id: string) => void;
  onLaunchTUI: (toolId: string) => void;
  onOpenNewWorktree: () => void;
  onOpenKBDrawer: () => void;
  onExitSession: () => void;
}

export function TerminalGrid(props: TerminalGridProps) {
  const { sessions, paneSessionIds, activeSessionId, layoutCount, dark, worktree, tools } = props;
  // Only the selected worktree's running sessions can occupy panes.
  const orderedIds = new Set([...paneSessionIds, ...sessions.map(s => s.id)]);
  const visible = Array.from(orderedIds)
    .map(id => sessions.find(s => s.id === id))
    .filter((s): s is PTYSessionSummary => Boolean(s))
    .slice(0, layoutCount);
  const activeSession = sessions.find(s => s.id === activeSessionId);
  if (activeSession && !visible.includes(activeSession)) visible[0] = activeSession;

  const availTUIs = tools.filter(t => t.available && t.kind === 'tui');

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {sessions.length > 0 && (
        <div className="flex h-[34px] shrink-0 items-center gap-1 overflow-x-auto border-b border-[var(--border)] bg-[var(--sidebar)] px-3">
          {sessions.map(s => {
            const active = s.id === activeSessionId;
            return (
              <button
                key={s.id}
                onClick={() => props.onSelectSession(s.id)}
                className={`flex h-6 shrink-0 items-center gap-1.5 rounded-md border px-2.5 text-[11.5px] transition ${
                  active
                    ? 'border-[var(--border)] bg-[var(--card)] text-[var(--foreground)]'
                    : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--accent)] hover:text-[var(--foreground)]'
                }`}
              >
                <span
                  className={`h-1.5 w-1.5 rounded-full ${
                    s.state === 'working'
                      ? 'bg-[var(--success)]'
                      : s.state === 'needs_input'
                        ? 'bg-[var(--warning)]'
                        : 'bg-[var(--muted-foreground)] opacity-45'
                  }`}
                />
                <span>{s.toolId}</span>
                <span className="opacity-55">{s.worktreePath.split('/').pop()}</span>
              </button>
            );
          })}
        </div>
      )}

      <div
        className={`grid min-h-0 flex-1 gap-1.5 p-2 ${
          layoutCount === 1
            ? 'grid-cols-1 grid-rows-1'
            : layoutCount === 2
              ? 'grid-cols-2 grid-rows-1'
              : 'grid-cols-2 grid-rows-2'
        }`}
      >
        {visible.length === 0 ? (
          <div className="col-span-full row-span-full flex flex-col items-center justify-center gap-3.5 p-8 text-center">
            <div className="flex h-11 w-11 items-center justify-center rounded-xl border border-[var(--border)] bg-[var(--muted)] text-[var(--foreground)]">
              <TerminalIcon className="h-5 w-5" />
            </div>
            <div className="text-[15px] font-semibold tracking-tight text-[var(--foreground)]">
              {worktree ? `${worktree.title} · ${worktree.branch}` : '选择或新建一个 Worktree，直接唤醒本机 TUI'}
            </div>
            <div className="max-w-[430px] text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
              原生多窗格 @xterm/xterm 终端直连本机 CLI；通过右侧「知识嵌入」免 MCP 挂载 .webuddy/context.md，告别重复推拉消耗。
            </div>
            <div className="flex flex-wrap items-center justify-center gap-2 pt-1">
              {worktree ? (
                availTUIs.map(t => (
                  <button
                    key={t.id}
                    onClick={() => props.onLaunchTUI(t.id)}
                    className={`flex h-8 items-center gap-1.5 rounded-md border px-3 text-[12px] font-medium transition ${
                      t.id === 'claude'
                        ? 'border-[var(--primary)] bg-[var(--primary)] text-[var(--primary-foreground)] hover:brightness-110'
                        : 'border-[var(--border)] bg-[var(--card)] text-[var(--foreground)] hover:bg-[var(--accent)]'
                    }`}
                  >
                    <Play className="h-3 w-3" />
                    <span>启动 {t.name}</span>
                  </button>
                ))
              ) : (
                <button
                  onClick={props.onOpenNewWorktree}
                  className="flex h-8 items-center gap-1.5 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
                >
                  <Plus className="h-3.5 w-3.5" />
                  <span>新建 / 绑定本地 Worktree</span>
                </button>
              )}
              <button
                onClick={props.onOpenKBDrawer}
                className="flex h-8 items-center gap-1.5 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] font-medium text-[var(--foreground)] hover:bg-[var(--accent)]"
              >
                <BookOpen className="h-3.5 w-3.5 text-[var(--muted-foreground)]" />
                <span>打开知识嵌入抽屉</span>
              </button>
            </div>
          </div>
        ) : (
          visible.map(sess => (
            <TerminalPane
              key={sess.id}
              session={sess}
              active={sess.id === activeSessionId}
              dark={dark}
              onFocus={() => props.onSelectSession(sess.id)}
              onInject={props.onInjectSession}
              onKill={props.onKillSession}
              onExit={props.onExitSession}
            />
          ))
        )}
      </div>
    </div>
  );
}
