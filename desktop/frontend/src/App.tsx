import { useCallback, useEffect, useRef, useState } from 'react';
import { BookOpen, BrainCircuit, ExternalLink, GitBranch, Plus, ShieldCheck, Sun, Settings, Terminal, Zap } from 'lucide-react';
import { Sidebar } from './components/Sidebar';
import { Topbar } from './components/Topbar';
import { TerminalGrid } from './components/TerminalGrid';
import { RightDrawer } from './components/RightDrawer';
import { TasteGraphView } from './components/TasteGraphView';
import { CommandPalette, type PaletteCommand } from './components/CommandPalette';
import { ManualTasteModal, NewWorktreeModal, RemoveWorktreeModal, SettingsModal } from './components/Modals';
import { ApiError, companionApi } from './lib/api';
import type { ContextSnippet, DistillationReport, PTYSessionSummary, RemoteSnapshot, RiskCheckResult, StateResponse } from './lib/types';

const THEME_KEY = 'wb-companion:theme';

function runningSessions(sessions: PTYSessionSummary[], wt: { id: string; path: string } | null) {
  if (!wt) return [];
  return sessions.filter(s => s.state !== 'exited' && s.worktreePath === wt.path && (!s.worktreeId || s.worktreeId === wt.id))
    .sort((a, b) => b.startedAt.localeCompare(a.startedAt) || b.id.localeCompare(a.id));
}

export default function App() {
  const [dark, setDark] = useState<boolean>(() => localStorage.getItem(THEME_KEY) !== 'light');
  const [sidebarCollapsed, setSidebarCollapsed] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerTab, setDrawerTab] = useState<'kb' | 'inspect'>('kb');
  const [activeView, setActiveView] = useState<'tui' | 'distill'>('tui');

  const [stateData, setStateData] = useState<StateResponse | null>(null);
  const [remoteData, setRemoteData] = useState<RemoteSnapshot | null>(null);
  const [selectedWtId, setSelectedWtId] = useState('');
  const [layoutCount, setLayoutCount] = useState<1 | 2 | 4>(1);
  const [paneSessionIds, setPaneSessionIds] = useState<string[]>([]);
  const [preferredSessionId, setPreferredSessionId] = useState('');
  const [removal, setRemoval] = useState<{ id: string; path: string; dirtyFiles?: string[] } | null>(null);
  const [removing, setRemoving] = useState(false);
  const stateRequest = useRef(0);
  const diffRequest = useRef(0);
  const continuing = useRef(false);

  const [kbSnippets, setKbSnippets] = useState<ContextSnippet[]>([]);
  const [selectedKbIds, setSelectedKbIds] = useState<Set<string>>(new Set());
  const [kbQuery, setKbQuery] = useState('');

  const [diffText, setDiffText] = useState('');
  const [handoffText, setHandoffText] = useState('');
  const [riskResult, setRiskResult] = useState<RiskCheckResult | null>(null);
  const [riskLoading, setRiskLoading] = useState(false);

  const [distillReport, setDistillReport] = useState<DistillationReport | null>(null);
  const [distillLoading, setDistillLoading] = useState(false);

  const [paletteOpen, setPaletteOpen] = useState(false);
  const [newWtOpen, setNewWtOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [manualTasteOpen, setManualTasteOpen] = useState(false);
  const [toasts, setToasts] = useState<Array<{ id: number; kind: 'info' | 'ok' | 'err'; msg: string }>>([]);

  const notify = useCallback((msg: string, kind: 'info' | 'ok' | 'err' = 'info') => {
    const id = Date.now() + Math.random();
    setToasts(prev => [...prev, { id, kind, msg }]);
    window.setTimeout(() => setToasts(prev => prev.filter(t => t.id !== id)), 3500);
  }, []);

  useEffect(() => {
    document.documentElement.classList.toggle('dark', dark);
    localStorage.setItem(THEME_KEY, dark ? 'dark' : 'light');
  }, [dark]);

  const loadState = useCallback(async () => {
    const request = ++stateRequest.current;
    try {
      const s = await companionApi.fetchState();
      if (request === stateRequest.current) {
        setStateData(s);
        setSelectedWtId(cur => s.worktrees.some(w => w.id === cur) ? cur : s.worktrees[0]?.id || '');
      }
      return s;
    } catch {
      // bridge starting up
    }
  }, []);

  const loadRemote = useCallback(async () => {
    try {
      setRemoteData(await companionApi.fetchRemote());
    } catch {
      // offline mode
    }
  }, []);

  const currentWorktree = (stateData?.worktrees || []).find(w => w.id === selectedWtId) || null;

  const sessions = runningSessions(stateData?.sessions || [], currentWorktree);
  const activeSessionId = sessions.find(s => s.id === preferredSessionId)?.id ?? sessions[0]?.id ?? null;

  const loadKB = useCallback(async () => {
    try {
      const pid = currentWorktree?.projectId || '';
      const res = await companionApi.fetchKB(pid, kbQuery);
      setKbSnippets(res.snippets || []);
      setSelectedKbIds(prev => {
        if (prev.size > 0 || !res.snippets?.length) return prev;
        return new Set(res.snippets.slice(0, 6).map(x => x.id));
      });
    } catch {
      // ignore
    }
  }, [currentWorktree?.projectId, kbQuery]);

  const loadDiff = useCallback(async (wtId: string) => {
    const request = ++diffRequest.current;
    if (!wtId) return;
    try {
      const res = await companionApi.fetchDiff(wtId);
      if (request !== diffRequest.current) return;
      setDiffText([res.diff.statusShort, res.diff.diffStat].filter(Boolean).join('\n') || '工作区干净');
      setHandoffText(res.handoff || '');
    } catch {
      // ignore
    }
  }, []);

  const loadDistill = useCallback(async () => {
    setDistillLoading(true);
    try {
      const res = await companionApi.fetchDistillReport();
      setDistillReport(res.report);
    } catch (e) {
      notify((e as Error).message, 'err');
    } finally {
      setDistillLoading(false);
    }
  }, [notify]);

  useEffect(() => {
    loadState();
    loadRemote();
  }, [loadState, loadRemote]);

  useEffect(() => {
    const timer = window.setInterval(() => {
      loadState();
      loadDiff(selectedWtId);
    }, 8000);
    return () => window.clearInterval(timer);
  }, [loadState, loadDiff, selectedWtId]);

  useEffect(() => {
    loadKB();
  }, [loadKB]);

  useEffect(() => {
    setRiskResult(null);
    setDiffText('');
    setHandoffText('');
    loadDiff(selectedWtId);
  }, [selectedWtId, loadDiff]);

  useEffect(() => {
    if (activeView === 'distill' && !distillReport) {
      loadDistill();
    }
  }, [activeView, distillReport, loadDistill]);

  // Listen to native Wails deep-link events & keyboard shortcuts
  useEffect(() => {
    const offLink = window.runtime?.EventsOn?.('companion:deeplink', () => {
      notify('已接收 webuddy:// 唤醒任务并同步工作区', 'ok');
      loadState();
    });
    const offToast = window.runtime?.EventsOn?.('companion:toast', (payload: unknown) => {
      const p = payload as { kind?: 'info' | 'ok' | 'err'; message?: string };
      if (p?.message) notify(p.message, p.kind || 'info');
    });

    const onKey = (ev: KeyboardEvent) => {
      if (!(ev.metaKey || ev.ctrlKey)) return;
      const k = ev.key.toLowerCase();
      if (k === 'k') {
        ev.preventDefault();
        setPaletteOpen(p => !p);
      } else if (k === 'b') {
        ev.preventDefault();
        setSidebarCollapsed(c => !c);
      } else if (k === '.') {
        ev.preventDefault();
        setDrawerOpen(d => !d);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => {
      offLink?.();
      offToast?.();
      window.removeEventListener('keydown', onKey);
    };
  }, [loadState, notify]);

  const selectSession = (sid: string) => {
    setPreferredSessionId(sid);
    setActiveView('tui');
    setPaneSessionIds(prev => {
      if (prev.slice(0, layoutCount).includes(sid)) return prev;
      return [sid, ...prev.filter(id => id !== sid)].slice(0, layoutCount);
    });
  };

  const launchTUI = async (tool: string) => {
    if (!currentWorktree) {
      notify('请先选择或创建一个 Worktree', 'err');
      return;
    }
    try {
      const boundTopicId = currentWorktree.ticketId?.startsWith('ct_') ? currentWorktree.ticketId : undefined;
      const res = await companionApi.startPTY({ worktreeId: currentWorktree.id, tool, topicId: boundTopicId, cols: 110, rows: 32 });
      if (sessions.length >= layoutCount && layoutCount < 4) {
        setLayoutCount(layoutCount === 1 ? 2 : 4);
      }
      selectSession(res.session.id);
      await loadState();
    } catch (e) {
      notify((e as Error).message, 'err');
    }
  };

  const removeWorktree = async (mode: 'keep' | 'delete' | 'force') => {
    if (!removal || removing || (mode === 'force' && !removal.dirtyFiles)) return;
    setRemoving(true);
    try {
      await companionApi.removeWorktree(removal.id, { keepFiles: mode === 'keep', force: mode === 'force' });
      setRemoval(null);
      notify(mode === 'keep' ? '已移出列表，本地文件已保留' : '已删除本地工作区', 'ok');
      await loadState();
    } catch (e) {
      if (e instanceof ApiError && e.status === 409 && e.code === 'worktree_dirty') {
        setRemoval({ ...removal, dirtyFiles: e.dirtyFiles || [] });
      } else {
        setRemoval(null);
        notify((e as Error).message, 'err');
      }
    } finally {
      setRemoving(false);
    }
  };

  const materializeKB = async (injectSessionId = '') => {
    if (!currentWorktree) {
      notify('请先选择一个 Worktree', 'err');
      return;
    }
    const chosen = kbSnippets.filter(s => selectedKbIds.has(s.id));
    try {
      const res = await companionApi.materializeContext({
        worktreeId: currentWorktree.id,
        snippets: chosen,
        injectSessionId,
      });
      notify(
        `已写入 .webuddy/context.md（约 ${res.result.estimatedTokens} tokens）` +
          (res.result.injectedSessionId ? ' 并注入会话' : ''),
        'ok',
      );
    } catch (e) {
      notify((e as Error).message, 'err');
    }
  };

  const wakeDesktop = async (tool: string, inTerminal = false) => {
    if (!currentWorktree) {
      notify('请先选择一个 Worktree', 'err');
      return;
    }
    try {
      await companionApi.wakeDesktop({ worktreeId: currentWorktree.id, tool, inTerminal });
      notify(`已唤醒 ${tool || '系统终端'}`, 'ok');
    } catch (e) {
      notify((e as Error).message, 'err');
    }
  };

  const paletteItems: PaletteCommand[] = [
    ...(stateData?.worktrees || []).map(wt => ({
      id: 'wt:' + wt.id,
      label: `切换工作区：${wt.title}`,
      hint: wt.branch,
      icon: <GitBranch className="h-3.5 w-3.5" />,
      run: () => {
        setSelectedWtId(wt.id);
        setActiveView('tui');
      },
    })),
    ...(stateData?.tools || [])
      .filter(t => t.available && t.kind === 'tui')
      .map(t => ({
        id: 'tui:' + t.id,
        label: `启动 ${t.name}`,
        hint: 'TUI 分屏',
        icon: <Terminal className="h-3.5 w-3.5" />,
        run: () => launchTUI(t.id),
      })),
    ...(stateData?.tools || [])
      .filter(t => t.available && t.kind === 'desktop')
      .map(t => ({
        id: 'desk:' + t.id,
        label: `在 ${t.name} 中打开`,
        hint: 'Desktop IDE',
        icon: <ExternalLink className="h-3.5 w-3.5" />,
        run: () => wakeDesktop(t.id, false),
      })),
    {
      id: 'act:inject',
      label: '写入 .webuddy/context.md 并注入活跃 TUI',
      hint: '零 MCP',
      icon: <Zap className="h-3.5 w-3.5" />,
      run: () => activeSessionId ? materializeKB(activeSessionId) : notify('请先启动当前工作区的终端', 'err'),
    },
    {
      id: 'act:distill',
      label: '打开自我蒸馏知识图谱（Taste）',
      hint: 'View',
      icon: <BrainCircuit className="h-3.5 w-3.5" />,
      run: () => setActiveView('distill'),
    },
    {
      id: 'act:drawer',
      label: '展开 / 收起右侧抽屉',
      hint: '⌘.',
      icon: <BookOpen className="h-3.5 w-3.5" />,
      run: () => setDrawerOpen(o => !o),
    },
    {
      id: 'act:risk',
      label: '运行 TMH 0-Token 风险预检',
      hint: 'Preflight',
      icon: <ShieldCheck className="h-3.5 w-3.5" />,
      run: () => {
        setDrawerTab('inspect');
        setDrawerOpen(true);
      },
    },
    {
      id: 'act:new-wt',
      label: '新建 / 绑定隔离 Git Worktree',
      hint: 'Workspace',
      icon: <Plus className="h-3.5 w-3.5" />,
      run: () => setNewWtOpen(true),
    },
    {
      id: 'act:theme',
      label: '切换深色 / 浅色外观',
      hint: 'Theme',
      icon: <Sun className="h-3.5 w-3.5" />,
      run: () => setDark(d => !d),
    },
    {
      id: 'act:settings',
      label: '打开 Companion 设置',
      hint: 'Config',
      icon: <Settings className="h-3.5 w-3.5" />,
      run: () => setSettingsOpen(true),
    },
    ...(window.go?.main?.App?.QuitAndStopDaemon
      ? [{
          id: 'act:quit-stop',
          label: '退出并停止本地后台',
          hint: 'Quit',
          icon: <Terminal className="h-3.5 w-3.5" />,
          run: () => {
            void window.go?.main?.App?.QuitAndStopDaemon?.();
          },
        }]
      : []),
  ];

  return (
    <div className="flex h-screen w-screen overflow-hidden bg-[var(--background)] text-[var(--foreground)]">
      <Sidebar
        collapsed={sidebarCollapsed}
        worktrees={stateData?.worktrees || []}
        selectedWtId={selectedWtId}
        remote={remoteData}
        activeView={activeView}
        distillScore={distillReport ? distillReport.overallScore : null}
        dark={dark}
        runner={stateData?.runner || null}
        onSelectWorktree={id => {
          setSelectedWtId(id);
          setActiveView('tui');
        }}
        onDeleteWorktree={id => {
          const wt = stateData?.worktrees.find(w => w.id === id);
          if (wt) setRemoval({ id, path: wt.path });
        }}
        onOpenNewWorktree={() => setNewWtOpen(true)}
        onRefresh={() => {
          loadDiff(selectedWtId);
          loadState();
          loadRemote();
          loadKB();
        }}
        onOpenPalette={() => setPaletteOpen(true)}
        onEjectItem={async ({ title, ...item }) => {
          if (continuing.current) return;
          continuing.current = true;
          notify('正在准备本地工作区…');
          try {
            const { worktree } = await companionApi.ejectRemote({ ...item, prompt: title, noWake: true });
            if (!worktree) throw new Error('未能获取本地工作区');
            const snapshot = await loadState();
            setSelectedWtId(worktree.id);
            setActiveView('tui');
            if (!snapshot) throw new Error('工作区已准备好，请刷新后启动助手');
            const agents = snapshot.tools.filter(t => t.available && t.kind === 'tui' && t.id !== 'shell');
            const runningAgents = runningSessions(snapshot.sessions, worktree)
              .filter(s => agents.some(t => t.id === s.toolId));
            const existing = runningAgents.find(s => s.id === activeSessionId) ?? runningAgents[0];
            const agent = agents.find(t => t.id === existing?.toolId)
              ?? agents.find(t => t.id === snapshot.config.defaultTui) ?? agents[0];
            if (!agent) throw new Error('工作区已准备好，未检测到可用的 AI 助手');
            if (existing) {
              selectSession(existing.id);
              notify(`已切换到 ${agent.name}，任务交接文件已更新`, 'ok');
            } else {
              const { session } = await companionApi.startPTY({
                worktreeId: worktree.id, tool: agent.id, cols: 110, rows: 32,
                prompt: '请阅读 .webuddy-handoff.md，继续执行其中的任务并验证结果。',
              });
              selectSession(session.id);
              await loadState();
              notify(`任务已交给 ${agent.name}`, 'ok');
            }
          } catch (e) {
            notify((e as Error).message, 'err');
          } finally {
            continuing.current = false;
          }
        }}
        onSwitchView={setActiveView}
        onToggleTheme={() => setDark(d => !d)}
        onOpenSettings={() => setSettingsOpen(true)}
        onToggleRunner={async () => {
          try {
            await companionApi.toggleRunner(Boolean(stateData?.runner?.running));
            loadState();
          } catch (e) {
            notify((e as Error).message, 'err');
          }
        }}
      />

      <div className="flex min-w-0 flex-1 flex-col">
        <Topbar
          sidebarCollapsed={sidebarCollapsed}
          drawerOpen={drawerOpen}
          worktree={currentWorktree}
          tools={stateData?.tools || []}
          layoutCount={layoutCount}
          onToggleSidebar={() => setSidebarCollapsed(c => !c)}
          onToggleDrawer={() => setDrawerOpen(o => !o)}
          onLaunchTUI={launchTUI}
          onWakeDesktop={wakeDesktop}
          onChangeLayout={setLayoutCount}
        />

        <div className="flex min-h-0 flex-1 overflow-hidden">
          <main className="flex min-w-0 flex-1 flex-col">
            {activeView === 'tui' ? (
              <TerminalGrid
                sessions={sessions}
                paneSessionIds={paneSessionIds}
                activeSessionId={activeSessionId}
                layoutCount={layoutCount}
                dark={dark}
                worktree={currentWorktree}
                tools={stateData?.tools || []}
                onSelectSession={selectSession}
                onInjectSession={sid => materializeKB(sid)}
                onKillSession={async sid => {
                  await companionApi.killPTY(sid);
                  loadState();
                }}
                onLaunchTUI={launchTUI}
                onOpenNewWorktree={() => setNewWtOpen(true)}
                onOpenKBDrawer={() => {
                  setDrawerTab('kb');
                  setDrawerOpen(true);
                }}
                onExitSession={() => loadState()}
              />
            ) : (
              <TasteGraphView
                report={distillReport}
                loading={distillLoading}
                onScan={loadDistill}
                onAddManual={() => setManualTasteOpen(true)}
                onAction={async (action, atom) => {
                  try {
                    if (action === 'approve' || action === 'dismiss') {
                      await companionApi.saveTasteAtom({
                        ...atom,
                        status: action === 'approve' ? 'approved' : 'dismissed',
                      });
                      notify(action === 'approve' ? '已确认为个人工程品味' : '已忽略', 'ok');
                    } else if (action === 'publish') {
                      await companionApi.publishTasteAtom(atom, currentWorktree?.projectId || '');
                      notify('已同步至 Webuddy 团队共享知识库', 'ok');
                    }
                    await loadDistill();
                    loadKB();
                  } catch (e) {
                    notify((e as Error).message, 'err');
                  }
                }}
              />
            )}
          </main>

          <RightDrawer
            open={drawerOpen}
            tab={drawerTab}
            onChangeTab={setDrawerTab}
            snippets={kbSnippets}
            selectedKbIds={selectedKbIds}
            kbQuery={kbQuery}
            onChangeKbQuery={setKbQuery}
            onReloadKB={loadKB}
            onToggleKbId={id =>
              setSelectedKbIds(prev => {
                const next = new Set(prev);
                if (next.has(id)) next.delete(id);
                else next.add(id);
                return next;
              })
            }
            onWriteContext={() => materializeKB('')}
            onInjectActive={() => {
              if (!activeSessionId) {
                notify('请先启动至少一个 TUI 会话', 'err');
                return;
              }
              materializeKB(activeSessionId);
            }}
            riskResult={riskResult}
            riskLoading={riskLoading}
            onRunRiskCheck={async () => {
              if (!currentWorktree) return;
              setRiskLoading(true);
              try {
                setRiskResult(await companionApi.runRiskCheck(currentWorktree.id));
              } catch (e) {
                notify((e as Error).message, 'err');
              } finally {
                setRiskLoading(false);
              }
            }}
            diffText={diffText}
            handoffText={handoffText}
          />
        </div>
      </div>

      <CommandPalette open={paletteOpen} items={paletteItems} onClose={() => setPaletteOpen(false)} />

      <NewWorktreeModal
        open={newWtOpen}
        onClose={() => setNewWtOpen(false)}
        onCreate={async (repoPath, branch, baseBranch) => {
          try {
            const res = await companionApi.createWorktree({ repoPath, branch, baseBranch });
            setNewWtOpen(false);
            notify('Worktree 已就绪', 'ok');
            await loadState();
            if (res.worktree?.id) setSelectedWtId(res.worktree.id);
          } catch (e) {
            notify((e as Error).message, 'err');
          }
        }}
      />

      {removal && (
        <RemoveWorktreeModal {...removal} busy={removing} onClose={() => setRemoval(null)} onRemove={removeWorktree} />
      )}

      <SettingsModal
        open={settingsOpen}
        config={stateData?.config || null}
        onClose={() => setSettingsOpen(false)}
        onSave={async body => {
          try {
            await companionApi.updateConfig(body);
            setSettingsOpen(false);
            notify('配置已保存', 'ok');
            loadState();
            loadRemote();
            loadKB();
          } catch (e) {
            notify((e as Error).message, 'err');
          }
        }}
        onInstallProtocol={async () => {
          try {
            const res = await companionApi.installProtocol();
            notify(`已注册 webuddy:// 协议: ${res.path}`, 'ok');
          } catch (e) {
            notify((e as Error).message, 'err');
          }
        }}
      />

      <ManualTasteModal
        open={manualTasteOpen}
        onClose={() => setManualTasteOpen(false)}
        onSave={async (dimension, title, rule) => {
          try {
            await companionApi.saveTasteAtom({ dimension, title, rule, sourceTool: 'manual', status: 'approved' });
            setManualTasteOpen(false);
            notify('已保存为个人工程品味', 'ok');
            await loadDistill();
            loadKB();
          } catch (e) {
            notify((e as Error).message, 'err');
          }
        }}
      />

      {/* Toasts */}
      <div className="pointer-events-none fixed right-4 bottom-4 z-50 flex flex-col gap-2">
        {toasts.map(t => (
          <div
            key={t.id}
            className={`pointer-events-auto max-w-[360px] rounded-lg border-l-2 bg-[var(--popover)] px-3 py-2 text-[12px] shadow-[var(--shadow-popover)] ${
              t.kind === 'err'
                ? 'border-l-[var(--destructive)]'
                : t.kind === 'ok'
                  ? 'border-l-[var(--success)]'
                  : 'border-l-[var(--primary)]'
            }`}
          >
            {t.msg}
          </div>
        ))}
      </div>
    </div>
  );
}
