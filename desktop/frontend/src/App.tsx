import { useCallback, useEffect, useState } from 'react';
import { BookOpen, BrainCircuit, ExternalLink, GitBranch, Plus, ShieldCheck, Sun, Settings, Terminal, Zap } from 'lucide-react';
import { Sidebar } from './components/Sidebar';
import { Topbar } from './components/Topbar';
import { TerminalGrid } from './components/TerminalGrid';
import { RightDrawer } from './components/RightDrawer';
import { TasteGraphView } from './components/TasteGraphView';
import { CommandPalette, type PaletteCommand } from './components/CommandPalette';
import { ManualTasteModal, NewWorktreeModal, SettingsModal } from './components/Modals';
import { companionApi } from './lib/api';
import type { ContextSnippet, DistillationReport, RemoteSnapshot, RiskCheckResult, StateResponse } from './lib/types';

const THEME_KEY = 'wb-companion:theme';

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
  const [activeSessionId, setActiveSessionId] = useState('');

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
    try {
      const s = await companionApi.fetchState();
      setStateData(s);
      setSelectedWtId(cur => cur || s.worktrees[0]?.id || '');

      const validIds = new Set((s.sessions || []).map(x => x.id));
      setPaneSessionIds(prev => {
        const kept = prev.filter(id => validIds.has(id));
        if (kept.length === 0 && s.sessions.length > 0) return [s.sessions[0].id];
        return kept;
      });
      setActiveSessionId(cur => (cur && validIds.has(cur) ? cur : s.sessions[0]?.id || ''));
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
    if (!wtId) return;
    try {
      const res = await companionApi.fetchDiff(wtId);
      setDiffText(res.diff.diffStat || res.diff.statusShort || '工作区干净');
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
    const timer = window.setInterval(() => loadState(), 8000);
    return () => window.clearInterval(timer);
  }, [loadState, loadRemote]);

  useEffect(() => {
    loadKB();
  }, [loadKB]);

  useEffect(() => {
    if (selectedWtId) {
      setRiskResult(null);
      loadDiff(selectedWtId);
    }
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
    setActiveSessionId(sid);
    setPaneSessionIds(prev => {
      if (prev.includes(sid)) return prev;
      if (prev.length < layoutCount) return [...prev, sid];
      return [sid, ...prev.slice(1)];
    });
  };

  const launchTUI = async (tool: string) => {
    if (!currentWorktree) {
      notify('请先选择或创建一个 Worktree', 'err');
      return;
    }
    try {
      const res = await companionApi.startPTY({ worktreeId: currentWorktree.id, tool, cols: 110, rows: 32 });
      setActiveView('tui');
      await loadState();
      if (paneSessionIds.length >= layoutCount && layoutCount < 4) {
        setLayoutCount(layoutCount === 1 ? 2 : 4);
      }
      selectSession(res.session.id);
    } catch (e) {
      notify((e as Error).message, 'err');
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
      run: () => materializeKB(activeSessionId),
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
        onDeleteWorktree={async id => {
          try {
            await companionApi.removeWorktree(id);
            if (selectedWtId === id) setSelectedWtId('');
            notify('已移除 Worktree', 'ok');
            loadState();
          } catch (e) {
            notify((e as Error).message, 'err');
          }
        }}
        onOpenNewWorktree={() => setNewWtOpen(true)}
        onRefresh={() => {
          loadState();
          loadRemote();
          loadKB();
        }}
        onOpenPalette={() => setPaletteOpen(true)}
        onEjectItem={async item => {
          try {
            const res = await companionApi.ejectRemote({ ...item, noWake: true });
            notify('已检出到本地 Worktree', 'ok');
            await loadState();
            if (res.worktree?.id) {
              setSelectedWtId(res.worktree.id);
              setActiveView('tui');
            }
          } catch (e) {
            notify((e as Error).message, 'err');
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
                sessions={stateData?.sessions || []}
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
