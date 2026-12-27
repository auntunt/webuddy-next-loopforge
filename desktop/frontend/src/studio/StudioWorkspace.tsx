import { Activity, useEffect, useMemo, useRef, useState } from 'react';
import { ExternalLinkIcon, SearchIcon } from 'lucide-react';
import type { StateResponse } from '../lib/types';
import { resolveDefaultKBProjectScope } from '../lib/kbSelection';
import { Button } from './adapters/ui';
import { isMacPlatform, useStableCallback } from './adapters/utils';
import type { CollabKBSearchItem, CollabTopic } from './client';
import {
  CommandComposer,
  type CommandComposerHandle,
  type CommandDraft,
} from './components/CommandComposer';
import { CommandPalette } from './components/CommandPalette';
import { DropUploads, useDropUploads } from './components/DropUploads';
import { FocusFlowCockpit } from './components/FocusFlowCockpit';
import { InfiniteCanvasView } from './components/InfiniteCanvasView';
import { KnowledgeBaseView, type UnifiedKBBridgeProps } from './components/KnowledgeBaseView';
import { KnowledgeDocView } from './components/KnowledgeDocView';
import { StudioTools } from './components/StudioTools';
import { TaskBoard } from './components/TaskBoard';
import { TaskFocusView } from './components/TaskFocusView';
import { filterTeamCanvasProjects } from './state/canvas';
import { useStudioCanvas, type Mode } from './state/useStudioCanvas';
import {
  resolveStudioNavTransition,
  type TopicOpenRequest,
} from './state/studioFocusHelpers';
import { deriveLocalProjects, useWorkspaceCommands } from './state/useWorkspaceCommands';
import { useWorkspaceData } from './state/useWorkspaceData';
import './webuddy-canvas.css';

type Surface =
  | { kind: 'board' }
  | { kind: 'task'; id: string; seen: Record<string, string> }
  | { kind: 'document'; item: CollabKBSearchItem };

export type UnifiedStudioSection = 'canvas' | 'flow' | 'collab' | 'kb';

export function StudioWorkspace({
  base,
  section,
  initialTopicRequest,
  stateData,
  kbBridge,
  onSelectSection,
  onOpenLocalTerminal,
  onOpenSettings,
  onOpenExternalWeb,
  onCompanionRefresh,
  onTopicsSnapshot,
}: {
  base: string;
  section: UnifiedStudioSection;
  initialTopicRequest?: TopicOpenRequest;
  stateData: StateResponse | null;
  kbBridge: UnifiedKBBridgeProps;
  onSelectSection: (section: UnifiedStudioSection) => void;
  onOpenLocalTerminal: (worktreeId?: string, sessionId?: string) => void;
  onOpenSettings: () => void;
  onOpenExternalWeb?: (path: string) => void;
  onCompanionRefresh: () => void;
  onTopicsSnapshot?: (topics: CollabTopic[]) => void;
}) {
  const data = useWorkspaceData(base);
  useEffect(() => {
    onTopicsSnapshot?.(data.topics);
  }, [data.topics, onTopicsSnapshot]);

  const localProjects = useMemo(
    () => deriveLocalProjects(stateData?.worktrees || [], stateData?.config?.repoPaths),
    [stateData?.worktrees, stateData?.config?.repoPaths],
  );

  const commands = useWorkspaceCommands(base, data.apply, data.refresh, localProjects, {
    onOpenLocalTerminal,
    onCompanionRefresh,
  });
  const uploads = useDropUploads(commands.send);

  const sectionToMode = (sec: UnifiedStudioSection): Mode =>
    sec === 'collab' ? 'board' : sec;

  const studio = useStudioCanvas(base, data, commands, {
    initialMode: sectionToMode(section),
    onOpenLocalTerminal,
    onOpenSettings,
    onCompanionRefresh,
    localWorktrees: stateData?.worktrees,
  });

  // Propagate internal mode changes (e.g. FocusFlow "一键转成画布卡片并切回") back to unified nav rail
  const prevSectionRef = useRef(section);
  const handleModeSwitch = useStableCallback((next: Mode) => {
    studio.switchMode(next);
    const mapped: UnifiedStudioSection = next === 'board' ? 'collab' : next;
    prevSectionRef.current = mapped;
    onSelectSection(mapped);
  });

  const initialTaskId =
    section === 'collab' && initialTopicRequest?.id?.trim()
      ? initialTopicRequest.id.trim()
      : '';
  const [surface, setSurface] = useState<Surface>(
    initialTaskId ? { kind: 'task', id: initialTaskId, seen: {} } : { kind: 'board' },
  );
  const surfaceRef = useRef(surface);
  surfaceRef.current = surface;
  const lastHandledTopicNonceRef = useRef(initialTaskId ? (initialTopicRequest?.nonce ?? 0) : 0);

  const viewMode = studio.mode;
  const scope = studio.projectId;
  const canvas = surface.kind === 'board' && viewMode === 'canvas';
  const flow = surface.kind === 'board' && viewMode === 'flow';
  const kbView = surface.kind === 'board' && viewMode === 'kb';

  const [kbManualProjectId, setKbManualProjectId] = useState<string | null>(null);
  const [wasKbView, setWasKbView] = useState(kbView);
  if (kbView !== wasKbView) {
    setWasKbView(kbView);
    if (kbView) {
      setKbManualProjectId(null);
    }
  }
  const activeKbWorktree =
    kbBridge.activeWorktree ??
    kbBridge.worktrees.find((wt) => wt.id === kbBridge.selectedWtId) ??
    null;
  const defaultKbProjectId = resolveDefaultKBProjectScope({
    projectId: kbBridge.activeWorktreeProjectId ?? activeKbWorktree?.projectId,
    localOnly: kbBridge.activeWorktreeLocalOnly ?? activeKbWorktree?.localOnly,
  });
  const effectiveKbProjectId =
    kbManualProjectId !== null ? kbManualProjectId : defaultKbProjectId;
  const effectiveKbProjectName = effectiveKbProjectId
    ? (studio.spaces.find((sp) => sp.id === effectiveKbProjectId)?.name ?? effectiveKbProjectId)
    : '';
  const studioForTools = useMemo(
    () =>
      kbView
        ? {
            ...studio,
            space: effectiveKbProjectId,
            projectId: effectiveKbProjectId,
            current: effectiveKbProjectId
              ? (studio.spaces.find((sp) => sp.id === effectiveKbProjectId) ?? {
                  id: effectiveKbProjectId,
                  name: effectiveKbProjectName,
                  topics: [],
                })
              : undefined,
            select: (id: string) => {
              setKbManualProjectId(id);
              studio.setPanel('');
            },
          }
        : studio,
    [kbView, studio, effectiveKbProjectId, effectiveKbProjectName],
  );

  const closePanel = useStableCallback(() => {
    studio.setPanel('');
    studio.setDetailId('');
  });
  const overlay = !!(studio.panel || studio.detailId);
  const [search, setSearch] = useState(false);
  const [receiptDetail, setReceiptDetail] = useState(false);
  const [notice, setNotice] = useState('');
  const [creationDraft, setCreationDraft] = useState<CommandDraft | null>(null);
  const [drafts, setDrafts] = useState<Record<string, { text: string; baseline: CollabTopic }>>({});
  const [searchQuery, setSearchQuery] = useState('');
  const composer = useRef<CommandComposerHandle>(null);

  const switchStudioMode = useStableCallback((next: Mode) => {
    if (studio.mode !== next) {
      studio.switchMode(next);
    }
  });

  // Sync external unified rail navigation & DeskHome topic open requests atomically so
  // switching from desk -> collab with an explicit topic request ALWAYS opens TaskFocusView
  // directly (even on repeated clicks of the same topic ID) instead of clobbering to board.
  useEffect(() => {
    const cur = surfaceRef.current;
    const transition = resolveStudioNavTransition({
      prevSection: prevSectionRef.current,
      section,
      currentSurface: cur.kind === 'task' ? { kind: 'task', id: cur.id } : { kind: 'board' },
      topicRequest: initialTopicRequest ?? null,
      lastHandledNonce: lastHandledTopicNonceRef.current,
    });
    prevSectionRef.current = transition.nextSection;
    lastHandledTopicNonceRef.current = transition.nextHandledNonce;
    if (transition.shouldSwitchMode) {
      switchStudioMode(sectionToMode(section));
    }
    if (transition.openedTopicId) {
      setReceiptDetail(false);
      setSearch(false);
      setSurface({ kind: 'task', id: transition.openedTopicId, seen: {} });
      void data.refresh(transition.openedTopicId).catch(() => {});
    } else if (transition.shouldSwitchMode) {
      setSurface({ kind: 'board' });
    }
  }, [
    section,
    initialTopicRequest?.id,
    initialTopicRequest?.nonce,
    switchStudioMode,
    data.refresh,
  ]);

  const openSearch = (query = '') => {
    studio.setPanel('');
    setSearchQuery(query);
    setSearch(true);
  };

  const back = useStableCallback(() => {
    setReceiptDetail(false);
    setSurface({ kind: 'board' });
  });

  const open = (id: string) => {
    setReceiptDetail(false);
    setSurface({
      kind: 'task',
      id,
      seen: Object.fromEntries(
        data.topics.map((topic) => [
          topic.id,
          `${topic.updatedAt}:${topic.entryCount}:${topic.sourceCount}`,
        ]),
      ),
    });
    setSearch(false);
  };

  useEffect(() => {
    const key = (event: KeyboardEvent) => {
      if (event.isComposing || event.defaultPrevented) return;
      if (event.key === 'Escape') {
        if (
          document.querySelector(
            ':popover-open, [role="menu"], [role="listbox"], [role="dialog"]:not([data-wb])',
          )
        ) {
          return;
        }
        if (search) setSearch(false);
        else if (overlay) closePanel();
        else if (receiptDetail) setReceiptDetail(false);
        else if (surface.kind !== 'board') back();
      }
    };
    window.addEventListener('keydown', key);
    return () => window.removeEventListener('keydown', key);
  }, [search, receiptDetail, back, overlay, closePanel, surface.kind]);

  const selected =
    surface.kind === 'task' ? data.topics.find((t) => t.id === surface.id) : undefined;
  const visible = studio.topics.filter((t) => !studio.local[t.id]);
  const outside =
    surface.kind === 'task' && Object.keys(surface.seen).length > 0
      ? data.topics.filter(
          (t) =>
            t.id !== surface.id &&
            surface.seen[t.id] !== `${t.updatedAt}:${t.entryCount}:${t.sourceCount}`,
        ).length
      : 0;

  const activeProjectId = selected?.projectId ?? scope;
  const activeMembers = activeProjectId ? (studio.membersByProject[activeProjectId] ?? []) : [];

  return (
    <div
      data-wb="studio"
      data-mac={isMacPlatform()}
      data-focus={surface.kind !== 'board' || flow}
      data-testid="studio-unified-workspace"
    >
      {surface.kind === 'board' && (
        <header data-wb="header" inert={search}>
          <StudioTools
            s={studioForTools}
            search={() => openSearch()}
            onOpenFullKB={() => handleModeSwitch('kb')}
          />
          <div data-wb="view-switch" role="group" aria-label="视图">
            <button
              type="button"
              aria-pressed={viewMode === 'canvas'}
              onClick={() => handleModeSwitch('canvas')}
            >
              无限画布
            </button>
            <button
              type="button"
              aria-pressed={flow}
              onClick={() => handleModeSwitch('flow')}
            >
              专注心流舱
            </button>
            <button
              type="button"
              aria-pressed={viewMode === 'board'}
              onClick={() => handleModeSwitch('board')}
            >
              清单视图
            </button>
            <button
              type="button"
              aria-pressed={kbView}
              onClick={() => handleModeSwitch('kb')}
            >
              知识库
            </button>
          </div>
          <Button variant="ghost" aria-label="搜索事与知识" onClick={() => openSearch()}>
            <SearchIcon size={15} />
            <span>搜索事与知识</span>
          </Button>
          {onOpenExternalWeb && (
            <Button
              variant="ghost"
              size="icon"
              title="在浏览器打开网页版（可选）"
              aria-label="在浏览器打开网页版"
              onClick={() => onOpenExternalWeb(kbView ? 'knowledgebase' : 'collab')}
            >
              <ExternalLinkIcon size={15} />
            </Button>
          )}
        </header>
      )}
      {data.error && !flow && (
        <p data-wb="connection-error" role="alert">
          离线 · 正在重连，临时卡片仅保留在当前页面。
        </p>
      )}
      {notice && (
        <p data-wb="inline-alert" role="alert">
          {notice}
        </p>
      )}
      <main data-wb="main" inert={search}>
        {receiptDetail &&
          commands.receipt &&
          (commands.receipt.original ||
            commands.receipt.polished ||
            commands.receipt.sources.length > 0) && (
            <section data-wb="receipt-detail">
              <Button variant="ghost" onClick={() => setReceiptDetail(false)}>
                收起回执
              </Button>
              {commands.receipt.original && (
                <details open>
                  <summary>原始指令</summary>
                  <pre>{commands.receipt.original}</pre>
                </details>
              )}
              {commands.receipt.polished && (
                <details open>
                  <summary>整理后的指令</summary>
                  <pre>{commands.receipt.polished}</pre>
                </details>
              )}
              {commands.receipt.sources.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  data-wb="document-link"
                  onClick={() => {
                    setReceiptDetail(false);
                    setSurface({ kind: 'document', item });
                  }}
                >
                  {item.title}
                  <small>{item.reason}</small>
                </button>
              ))}
            </section>
          )}
        {(!data.loading || visible.length > 0) && (
          <Activity mode={canvas ? 'visible' : 'hidden'}>
            <InfiniteCanvasView
              s={studio}
              onOpen={open}
              onDrop={uploads.add}
              onPrefill={(text) => composer.current?.prefill(text)}
              onAttach={(files) => composer.current?.attach(files)}
            />
          </Activity>
        )}
        <Activity mode={flow ? 'visible' : 'hidden'}>
          <FocusFlowCockpit s={{ ...studio, switchMode: handleModeSwitch }} />
        </Activity>
        {surface.kind === 'board' && kbView && (
          <KnowledgeBaseView
            base={base}
            projectId={effectiveKbProjectId}
            projectName={effectiveKbProjectName}
            kbBridge={kbBridge}
            onNotify={(msg) => studio.notify(msg)}
          />
        )}
        {surface.kind === 'board' && viewMode === 'board' && (
          <>
            {data.loading && !visible.length && (
              <div data-wb="skeleton-board" role="status" aria-label="正在读取团队的事">
                <div />
                <div />
                <div />
              </div>
            )}
            {(!data.loading || visible.length > 0) && (
              <TaskBoard
                scoped={!!studio.space && data.topics.length > 0}
                onShowAll={() => studio.select('')}
                onPrefillComposer={(text) => composer.current?.prefill(text)}
                onOpenSearch={() => openSearch()}
                topics={visible}
                details={data.details}
                pty={studio.topicPtySession}
                wsMonitor={studio.topicWorkspaceSession}
                busy={studio.busy}
                onFreezeWorkspace={(t, ws) =>
                  void studio.perform(() => studio.freezeTopicWorkspace(t, ws.worktreePath))
                }
                onOpenWorkspaceTerminal={studio.openLocalTerminal}
                onOpen={open}
                onDrop={uploads.add}
              />
            )}
          </>
        )}
        {surface.kind === 'task' && !selected && (
          <p role="status" className="p-6">
            {data.loading ? '正在打开这件事…' : '这件事不存在或暂时无法读取。'}
            <Button variant="link" onClick={back}>
              返回列表
            </Button>
          </p>
        )}
        {selected && surface.kind === 'task' && (
          <TaskFocusView
            key={selected.id}
            base={base}
            topic={selected}
            offline={studio.offline}
            onRefresh={() => data.refresh(selected.id)}
            detail={data.details[selected.id]}
            draft={drafts[selected.id]?.text}
            onDraft={(text) =>
              setDrafts((old) => ({
                ...old,
                [selected.id]: { text, baseline: old[selected.id]?.baseline ?? selected },
              }))
            }
            onSave={async (text) => {
              const saved = await commands.save(
                selected.id,
                text,
                drafts[selected.id]?.baseline ?? selected,
              );
              setDrafts((old) => {
                if (old[selected.id]?.text !== text) {
                  return {
                    ...old,
                    [selected.id]: { text: old[selected.id]?.text ?? text, baseline: saved },
                  };
                }
                const next = { ...old };
                delete next[selected.id];
                return next;
              });
            }}
            onRebase={() =>
              setDrafts((old) => ({
                ...old,
                [selected.id]: {
                  text: old[selected.id]?.text ?? selected.docMarkdown,
                  baseline: selected,
                },
              }))
            }
            onAction={(action, project, chosenDevice) => {
              const effectiveDevice = chosenDevice ?? studio.device;
              const toolId =
                effectiveDevice.cliToolId ||
                (effectiveDevice.id.toLowerCase().includes('claude') ? 'claude' : 'codex');
              return commands.act(selected.id, action, project, {
                device: effectiveDevice.id,
                toolId,
                agentLabel: effectiveDevice.label,
              });
            }}
            onBack={back}
            outside={outside}
            devices={studio.devices}
            currentDevice={studio.device}
            onSelectDevice={studio.setDeviceId}
            currentUser={studio.currentUser}
            wsMonitor={studio.topicWorkspaceSession(selected)}
            onFreezeWorkspace={(wtPath) =>
              studio.perform(() => studio.freezeTopicWorkspace(selected, wtPath))
            }
            onOpenWorkspaceTerminal={studio.openLocalTerminal}
            projects={filterTeamCanvasProjects(commands.projects).map((p) => ({
              id: `${p.environmentId}:${p.id}`,
              projectId: p.id,
              name: p.title,
              environmentId: p.environmentId,
            }))}
          />
        )}
        {surface.kind === 'document' && (
          <KnowledgeDocView
            key={`${surface.item.source}:${surface.item.path}`}
            base={base}
            item={surface.item}
            projectId={scope}
            onBack={back}
          />
        )}
      </main>
      {search && (
        <CommandPalette
          base={base}
          initialQuery={searchQuery}
          projectId={scope}
          topics={visible}
          details={data.details}
          onTopic={open}
          onDocument={(item) => {
            setSurface({ kind: 'document', item });
            setSearch(false);
          }}
          onDismiss={() => setSearch(false)}
          onCreate={(text) => {
            let pending =
              creationDraft?.text === text && creationDraft.projectId === scope
                ? creationDraft
                : { text, target: null, projectId: scope, files: [] };
            void commands
              .send(pending, (next) => {
                pending = next;
                setCreationDraft(next);
              })
              .then(() => {
                setCreationDraft(null);
                if (pending.target) open(pending.target);
              })
              .catch((e) => setNotice(String(e).replace(/^Error:\s*/, '')));
          }}
        />
      )}
      {studio.toast && (
        <div data-wb="canvas-toast" role="status">
          {studio.toast.text}
          {studio.toast.commit && (
            <button type="button" onClick={studio.toast.commit}>
              立即发送
            </button>
          )}
          {studio.toast.undo && (
            <button
              type="button"
              onClick={() => {
                studio.toast?.undo?.();
              }}
            >
              撤销
            </button>
          )}
        </div>
      )}
      <DropUploads queue={uploads} />
      <CommandComposer
        ref={composer}
        target={selected?.id ?? null}
        projectName={studio.current?.name ?? ''}
        targetLabel={selected?.title ?? '新的一件事'}
        projectId={activeProjectId}
        members={activeMembers}
        canvas={canvas ? studio : undefined}
        hidden={flow || kbView || search || surface.kind === 'document'}
        onSearch={openSearch}
        onSend={async (draft, progress) => {
          if (canvas) await studio.send(draft, progress);
          else await commands.send(draft, progress);
        }}
        onLater={async (draft, progress) => {
          await commands.send(
            {
              ...draft,
              target: draft.sentText ? draft.target : null,
              text:
                draft.sentText || draft.text.trimStart().startsWith('稍后')
                  ? draft.text
                  : `稍后 · ${draft.text}`,
            },
            progress,
          );
        }}
        laterCount={
          data.topics.filter(
            (topic) => topic.title.startsWith('稍后') && topic.status !== 'resolved',
          ).length
        }
        receipt={
          !canvas &&
          commands.receipt && (
            <div data-wb="receipt">
              <span>{commands.receipt.text}</span>
              <Button
                variant="link"
                size="sm"
                aria-expanded={receiptDetail}
                onClick={() => {
                  const r = commands.receipt;
                  if (!r) return;
                  if (
                    selected?.id !== r.topicId ||
                    (!r.original && !r.polished && !r.sources.length)
                  ) {
                    open(r.topicId);
                  } else setReceiptDetail((v) => !v);
                }}
              >
                查看
              </Button>
              {commands.receipt.undo && (
                <Button
                  variant="link"
                  size="sm"
                  onClick={() =>
                    void commands
                      .undo()
                      .catch((e) => setNotice(String(e).replace(/^Error:\s*/, '')))
                  }
                >
                  撤销
                </Button>
              )}
            </div>
          )
        }
      />
    </div>
  );
}
