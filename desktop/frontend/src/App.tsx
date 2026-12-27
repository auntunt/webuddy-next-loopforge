import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { BookOpen, BrainCircuit, ExternalLink, Focus, GitBranch, Orbit, Plus, ShieldCheck, Sun, Settings, Terminal, UsersRound, Zap } from 'lucide-react';
import { DeskHome, type UnifiedNavSection } from './components/DeskHome';
import { Sidebar } from './components/Sidebar';
import { Topbar } from './components/Topbar';
import { TerminalGrid } from './components/TerminalGrid';
import { RightDrawer } from './components/RightDrawer';
import { TasteGraphView } from './components/TasteGraphView';
import { CommandPalette, type PaletteCommand } from './components/CommandPalette';
import { ContextClearModal, ContextConflictModal, ManualTasteModal, NewWorktreeModal, RemoveWorktreeModal, ReusedDaemonQuitModal, SettingsModal } from './components/Modals';
import { ApiError, companionApi, getBridgeURL, resolveDefaultBridgeURL } from './lib/api';
import { StudioWorkspace, type UnifiedStudioSection } from './studio/StudioWorkspace';
import { webuddyCompanionApi, type CollabTopic } from './studio/client';
import { nextTopicOpenRequest, type TopicOpenRequest } from './studio/state/studioFocusHelpers';
import { buildDeliveryURL, buildLoopQuestionURL, deriveBackgroundSummary, hasConfirmedReplyReceipt } from './lib/backgroundState';
import {
  advanceHealthReachability,
  createRemoteRefreshCoalescer,
  deriveRemoteRefreshIntervalMs,
  detectLocalSyncTransition,
  findUnconfirmedRecentFinishedTopics,
  mergeRemoteSnapshotResult,
  nextDeliveryConfirmDelayMs,
  snapshotLocalSyncState,
  type LocalSyncSnapshot,
} from './lib/deskSync';
import {
  adoptKBKeyUpdate,
  applyFilteredKBLoad,
  applyMaterializeMissingError,
  applyUnfilteredKBLoad,
  buildExpectedSnippets,
  buildMaterializePayload,
  emptyKBScope,
  hasKBSelectionDrifted,
  kbScopeKey,
  kbSnippetKey,
  parseWarnedKBSources,
  recordKBWritten,
  removeKBKeys,
  restoreKBScopeFromWritten,
  summarizeKBSelection,
  toggleKBKey,
  validateKBMountTarget,
  type ExpectedSnippetRef,
  type KBScopeState,
} from './lib/kbSelection';
import {
  consumePendingDesktopDeepLinks,
  createPendingTopicStash,
  formatOnboardingError,
  onboardingApi,
  resolveDeepLinkEvent,
  type DeepLinkEventPayload,
  type OnboardingStatus,
  type PendingTopicTarget,
} from './lib/onboarding';
import {
  EMPTY_TERMINAL_RETENTION,
  dismissTerminalSession,
  isAbnormalSessionExit,
  recordSessionExit,
  replacePaneSessionId,
  selectRunningTerminalSessions,
  selectVisibleTerminalSessions,
  syncRetentionWithStateSessions,
  type TerminalRetentionState,
} from './lib/terminalSessions';
import type { BackendHealth, BridgeStatus, ContextSnippet, ContextStaleStatus, DistillationReport, PTYSessionSummary, PendingCollabLoop, RemoteSnapshot, RiskCheckResult, StateResponse, WorkItem, WorkspaceSessionSync } from './lib/types';

const THEME_KEY = 'wb-companion:theme';

export default function App() {
  const [dark, setDark] = useState(() => {
    const mode = localStorage.getItem(THEME_KEY);
    return mode ? mode === 'dark' : !!window.matchMedia?.('(prefers-color-scheme: dark)').matches;
  });
  // Keep the terminal subtree alive when returning to the desk or switching unified studio views.
  const [surface, setSurface] = useState<'start' | 'desk' | 'canvas' | 'flow' | 'collab' | 'kb' | 'local'>('start');
  const [bridgeBase, setBridgeBase] = useState(() => resolveDefaultBridgeURL());
  const [studioMounted, setStudioMounted] = useState(false);
  const [studioTopicRequest, setStudioTopicRequest] = useState<TopicOpenRequest>(null);
  const studioTopicNonceRef = useRef(0);
  const [collabTopics, setCollabTopics] = useState<CollabTopic[]>([]);
  const collabTopicsRef = useRef<CollabTopic[]>([]);
  collabTopicsRef.current = collabTopics;
  const [workItems, setWorkItems] = useState<WorkItem[]>([]);
  const workItemsRef = useRef<WorkItem[]>([]);
  workItemsRef.current = workItems;
  const loadDistillRef = useRef<(() => Promise<void>) | null>(null);
  const recentFinishedRoundsRef = useRef<Record<string, number>>({});
  const home = surface !== 'local';
  const deskSection: UnifiedNavSection =
    surface === 'canvas' || surface === 'flow' || surface === 'collab' || surface === 'kb'
      ? surface
      : 'desk';
  const openSection = useCallback((sec: UnifiedNavSection) => {
    if (sec !== 'desk') setStudioMounted(true);
    setStudioTopicRequest(null);
    setSurface(sec);
  }, []);
  const openInAppTopic = useCallback((topicId: string) => {
    const next = nextTopicOpenRequest(null, topicId, studioTopicNonceRef.current);
    if (!next) return;
    studioTopicNonceRef.current = next.nonce;
    setStudioTopicRequest(next);
    setStudioMounted(true);
    setSurface('collab');
  }, []);
  const [remoteStale, setRemoteStale] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [syncingDelivery, setSyncingDelivery] = useState(false);
  const remoteRequest = useRef(0);
  const remoteDataRef = useRef<RemoteSnapshot | null>(null);
  const localSyncSnapRef = useRef<LocalSyncSnapshot | null>(null);
  const pendingFinishedTopicsRef = useRef<string[]>([]);
  const deliveryConfirmAttemptsRef = useRef(0);
  const deliveryConfirmTimerRef = useRef<number | null>(null);
  const pendingLoopsRef = useRef<PendingCollabLoop[]>([]);
  const toggleTheme = () => {
    localStorage.setItem(THEME_KEY, dark ? 'light' : 'dark');
    setDark(!dark);
  };
  const [sidebarCollapsed, setSidebarCollapsed] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerTab, setDrawerTab] = useState<'kb' | 'inspect'>('kb');
  const [activeView, setLocalView] = useState<'tui' | 'distill'>('tui');
  const setActiveView = useCallback((view: 'tui' | 'distill') => {
    setSurface('local');
    setLocalView(view);
  }, []);

  const [stateData, setStateData] = useState<StateResponse | null>(null);
  const [remoteData, setRemoteData] = useState<RemoteSnapshot | null>(null);
  remoteDataRef.current = remoteData;
  const [selectedWtId, setSelectedWtId] = useState('');
  const selectedWtIdRef = useRef('');
  selectedWtIdRef.current = selectedWtId;
  const [layoutCount, setLayoutCount] = useState<1 | 2 | 4>(1);
  const [paneSessionIds, setPaneSessionIds] = useState<string[]>([]);
  const [preferredSessionId, setPreferredSessionId] = useState('');
  const [terminalRetention, setTerminalRetention] = useState<TerminalRetentionState>(EMPTY_TERMINAL_RETENTION);
  const [retryingSessionId, setRetryingSessionId] = useState<string | null>(null);
  const sessionOutputTailsRef = useRef<Record<string, string>>({});
  const [removal, setRemoval] = useState<{ id: string; path: string; dirtyFiles?: string[] } | null>(null);
  const [removing, setRemoving] = useState(false);
  const stateRequest = useRef(0);
  const diffRequest = useRef(0);
  const continuing = useRef(false);

  const [kbSnippets, setKbSnippets] = useState<ContextSnippet[]>([]);
  const [kbScopes, setKbScopes] = useState<Record<string, KBScopeState>>({});
  const [kbQuery, setKbQuery] = useState('');
  const [kbLoading, setKbLoading] = useState(false);
  const [kbWriting, setKbWriting] = useState(false);
  const [kbError, setKbError] = useState('');
  const [kbConflict, setKbConflict] = useState<{
    worktreeId: string;
    projectId: string;
    selectedKeys: string[];
    chosenSnippets: ContextSnippet[];
    injectSessionId: string;
    clearMode: boolean;
    reason?: string;
    message: string;
    existingPreview?: string;
    resolvedPreview?: string;
    existingSha256?: string;
    existingExists?: boolean;
    allowedModes?: string[];
    markerCount?: number;
    expectedSnippets?: ExpectedSnippetRef[];
    snapshotByKey?: Record<string, ContextSnippet>;
  } | null>(null);
  const [kbClearOpen, setKbClearOpen] = useState(false);
  const [kbStaleByScope, setKbStaleByScope] = useState<Record<string, ContextStaleStatus | null>>({});
  const [kbStaleDismissed, setKbStaleDismissed] = useState<Record<string, string>>({});
  const kbRequestSeq = useRef(0);
  const kbAbortRef = useRef<AbortController | null>(null);
  const kbScopeKeyRef = useRef('');
  const kbQueryRef = useRef('');
  const kbScopesRef = useRef(kbScopes);
  kbScopesRef.current = kbScopes;
  kbQueryRef.current = kbQuery;

  const [diffText, setDiffText] = useState('');
  const [handoffText, setHandoffText] = useState('');
  const [riskResult, setRiskResult] = useState<RiskCheckResult | null>(null);
  const [riskLoading, setRiskLoading] = useState(false);

  const [distillReport, setDistillReport] = useState<DistillationReport | null>(null);
  const [distillLoading, setDistillLoading] = useState(false);

  const [paletteOpen, setPaletteOpen] = useState(false);
  const [newWtOpen, setNewWtOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [syncCandidateBusy, setSyncCandidateBusy] = useState(false);

  const handleSyncWorktreeToCanvas = async () => {
    if (!currentWorktree || syncCandidateBusy) return;
    setSyncCandidateBusy(true);
    try {
      const base = (await getBridgeURL()).replace(/\/+$/, '');
      let targetTopicId = (currentWorktree.ticketId || '').trim();
      if (!targetTopicId && currentWorktree.projectId) {
        const resp = await fetch(`${base}/api/v1/work-items?projectId=${encodeURIComponent(currentWorktree.projectId)}`);
        const data = (await resp.json().catch(() => ({}))) as {
          items?: Array<{ id: string; status?: string; updatedAt?: string }>;
          workItems?: Array<{ id: string; status?: string; updatedAt?: string }>;
        };
        const list = data.items || data.workItems || [];
        const active = list
          .filter(it => it.status !== 'resolved')
          .sort((a, b) => Date.parse(b.updatedAt || '') - Date.parse(a.updatedAt || ''));
        if (active.length === 0) {
          throw new Error('当前项目暂无进行中的协作事项，请先在画布创建事项后再同步候选版');
        }
        targetTopicId = active[0].id;
      }
      if (!targetTopicId) {
        throw new Error('当前工作区未绑定协作事项或项目');
      }
      const freezeResp = await fetch(
        `${base}/api/v1/work-items/${encodeURIComponent(targetTopicId)}/candidates/cand_local/local-freeze`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            worktreePath: currentWorktree.path,
            projectId: currentWorktree.projectId || '',
            repositoryId: (currentWorktree as typeof currentWorktree & { repoId?: string }).repoId || '',
          }),
        },
      );
      const freezeData = (await freezeResp.json().catch(() => ({}))) as { ok?: boolean; error?: string; manifest?: { versionLabel?: string } };
      if (!freezeResp.ok || !freezeData.ok) {
        throw new Error(freezeData.error || `同步候选版失败 (HTTP ${freezeResp.status})`);
      }
      loadState();
      notify(`已同步为候选版 ${freezeData.manifest?.versionLabel || ''}，可在「协作画布」或网页端立即体验`, 'ok');
    } catch (e) {
      notify((e as Error).message || '同步到协作画布失败', 'err');
    } finally {
      setSyncCandidateBusy(false);
    }
  };
  const [settingsInitialError, setSettingsInitialError] = useState('');
  const [onboardingStatus, setOnboardingStatus] = useState<OnboardingStatus | null>(null);
  const onboardingStatusRef = useRef<OnboardingStatus | null>(null);
  onboardingStatusRef.current = onboardingStatus;
  const [viewInitialized, setViewInitialized] = useState(false);
  const viewInitializedRef = useRef(false);
  viewInitializedRef.current = viewInitialized;
  const pendingTopicStashRef = useRef(createPendingTopicStash());
  const [pendingTopicNotice, setPendingTopicNotice] = useState('');
  const [pendingTopicVersion, setPendingTopicVersion] = useState(0);
  const [manualTasteOpen, setManualTasteOpen] = useState(false);
  const [bridgeStatus, setBridgeStatus] = useState<BridgeStatus | null>(null);
  const [backendHealth, setBackendHealth] = useState<BackendHealth>({ reachable: true });
  const backendReachableRef = useRef(true);
  const healthMissStreakRef = useRef(0);
  const [healthSnap, setHealthSnap] = useState<{
    activeLoops?: number;
    waitingLoops?: number;
    needsSyncPoll?: boolean;
    pendingSyncCount?: number;
  } | null>(null);
  const [reusedQuitOpen, setReusedQuitOpen] = useState(false);
  const [reusedQuitMode, setReusedQuitMode] = useState<'quit' | 'manage'>('quit');
  const [reusedQuitEntry, setReusedQuitEntry] = useState<'quit' | 'manage'>('quit');
  const [reusedQuitRefreshing, setReusedQuitRefreshing] = useState(false);
  const [syncedSessions, setSyncedSessions] = useState<WorkspaceSessionSync[]>([]);
  const [syncCurrentDeviceId, setSyncCurrentDeviceId] = useState('');
  const [syncingWorkspaces, setSyncingWorkspaces] = useState(false);
  const [pendingLoops, setPendingLoops] = useState<PendingCollabLoop[]>([]);
  pendingLoopsRef.current = pendingLoops;
  const [cancelingTopicId, setCancelingTopicId] = useState('');
  const [quitBusy, setQuitBusy] = useState(false);
  const [toasts, setToasts] = useState<Array<{ id: number; kind: 'info' | 'ok' | 'err'; msg: string }>>([]);

  const notify = useCallback((msg: string, kind: 'info' | 'ok' | 'err' = 'info') => {
    const id = Date.now() + Math.random();
    setToasts(prev => [...prev, { id, kind, msg }]);
    window.setTimeout(() => setToasts(prev => prev.filter(t => t.id !== id)), 3500);
  }, []);

  useEffect(() => {
    document.documentElement.classList.toggle('dark', dark);
  }, [dark]);

  useEffect(() => {
    void getBridgeURL().then(setBridgeBase);
  }, []);

  const loadCollabTopics = useCallback(async () => {
    try {
      const base = await getBridgeURL();
      const res = await webuddyCompanionApi.fetchCollabTopics(base);
      if (Array.isArray(res.topics)) {
        collabTopicsRef.current = res.topics;
        setCollabTopics(res.topics);
      }
      if (Array.isArray(res.workItems)) {
        workItemsRef.current = res.workItems;
        setWorkItems(res.workItems);
      }
    } catch {
      // non-blocking when offline or not signed in
    }
  }, []);

  const refreshBridgeStatus = useCallback(async (): Promise<BridgeStatus | null> => {
    const fn = window.go?.main?.App?.GetBridgeStatus;
    if (!fn) return null;
    try {
      const st = await fn();
      setBridgeStatus(st);
      return st;
    } catch {
      return null;
    }
  }, []);

  const clearDeliveryConfirmTimer = useCallback(() => {
    if (deliveryConfirmTimerRef.current !== null) {
      window.clearTimeout(deliveryConfirmTimerRef.current);
      deliveryConfirmTimerRef.current = null;
    }
  }, []);

  const fetchRemoteOnce = useCallback(async () => {
    const request = ++remoteRequest.current;
    setRefreshing(true);
    try {
      const remote = await companionApi.fetchRemote();
      if (request === remoteRequest.current) {
        const merged = mergeRemoteSnapshotResult(remoteDataRef.current, { ok: true, remote });
        remoteDataRef.current = merged.remote;
        setRemoteData(merged.remote);
        setRemoteStale(merged.stale);
        const pendingTopics = pendingFinishedTopicsRef.current;
        if (pendingTopics.length > 0) {
          const remaining = merged.stale
            ? pendingTopics
            : findUnconfirmedRecentFinishedTopics(
                pendingTopics,
                merged.remote,
                workItemsRef.current.length ? workItemsRef.current : merged.remote?.workItems,
                recentFinishedRoundsRef.current,
              );
          const confirmed = !merged.stale && remaining.length === 0;
          const nextDelay = nextDeliveryConfirmDelayMs(deliveryConfirmAttemptsRef.current);
          if (confirmed || nextDelay === null) {
            pendingFinishedTopicsRef.current = [];
            deliveryConfirmAttemptsRef.current = 0;
            clearDeliveryConfirmTimer();
            setSyncingDelivery(false);
            if (confirmed) void loadCollabTopics();
          } else {
            pendingFinishedTopicsRef.current = remaining;
            setSyncingDelivery(true);
            deliveryConfirmAttemptsRef.current += 1;
            clearDeliveryConfirmTimer();
            deliveryConfirmTimerRef.current = window.setTimeout(() => {
              deliveryConfirmTimerRef.current = null;
              void remoteCoalescerRef.current?.trigger();
            }, nextDelay);
          }
        } else {
          setSyncingDelivery(false);
        }
      }
    } catch {
      if (request === remoteRequest.current) {
        const merged = mergeRemoteSnapshotResult(remoteDataRef.current, { ok: false });
        remoteDataRef.current = merged.remote;
        setRemoteData(merged.remote);
        setRemoteStale(merged.stale);
        pendingFinishedTopicsRef.current = [];
        deliveryConfirmAttemptsRef.current = 0;
        clearDeliveryConfirmTimer();
        setSyncingDelivery(false);
      }
    } finally {
      if (request === remoteRequest.current) setRefreshing(false);
    }
  }, [clearDeliveryConfirmTimer, loadCollabTopics]);

  const remoteCoalescerRef = useRef<ReturnType<typeof createRemoteRefreshCoalescer> | null>(null);
  if (!remoteCoalescerRef.current) {
    remoteCoalescerRef.current = createRemoteRefreshCoalescer(() => fetchRemoteOnce());
  }

  const loadRemote = useCallback(async () => {
    if (!remoteCoalescerRef.current) {
      remoteCoalescerRef.current = createRemoteRefreshCoalescer(() => fetchRemoteOnce());
    }
    return remoteCoalescerRef.current.trigger();
  }, [fetchRemoteOnce]);

  useEffect(() => () => clearDeliveryConfirmTimer(), [clearDeliveryConfirmTimer]);

  const refreshPendingLoops = useCallback(async (): Promise<PendingCollabLoop[] | null> => {
    const now = new Date().toISOString();
    const [hRes, lRes] = await Promise.allSettled([
      companionApi.fetchHealth(2500),
      companionApi.fetchPendingLoops(),
    ]);
    const healthOk = hRes.status === 'fulfilled' && Boolean(hRes.value?.ok);
    const nextReach = advanceHealthReachability(
      backendReachableRef.current,
      healthMissStreakRef.current,
      healthOk,
      3,
    );
    backendReachableRef.current = nextReach.reachable;
    healthMissStreakRef.current = nextReach.missStreak;
    const nextHealthSnap = healthOk ? hRes.value : null;
    if (healthOk) {
      setHealthSnap(hRes.value);
      setBackendHealth({
        reachable: true,
        lastCheckedAt: now,
        lastReachableAt: now,
      });
    } else if (!nextReach.reachable) {
      const reason =
        hRes.status === 'rejected'
          ? (hRes.reason as Error)?.message || 'unreachable'
          : 'health check returned ok=false';
      setBackendHealth(prev => ({
        reachable: false,
        lastCheckedAt: now,
        lastReachableAt: prev.lastReachableAt,
        reason,
      }));
    }
    const nextList = lRes.status === 'fulfilled'
      ? (Array.isArray(lRes.value.loops) ? lRes.value.loops : [])
      : pendingLoopsRef.current;
    if (lRes.status === 'fulfilled') {
      pendingLoopsRef.current = nextList;
      setPendingLoops(nextList);
    }
    const nextSnap = snapshotLocalSyncState(nextList, nextHealthSnap, nextReach.reachable);
    recentFinishedRoundsRef.current = nextSnap.recentFinishedRounds;
    const transition = detectLocalSyncTransition(localSyncSnapRef.current, nextSnap);
    localSyncSnapRef.current = nextSnap;
    let shouldTriggerRemote = transition.shouldRefreshRemote;
    if (transition.deliveryFinished) {
      if (transition.finishedTopicIds.length > 0) {
        const mergedTopics = new Set([...pendingFinishedTopicsRef.current, ...transition.finishedTopicIds]);
        pendingFinishedTopicsRef.current = Array.from(mergedTopics);
      }
      deliveryConfirmAttemptsRef.current = 0;
      clearDeliveryConfirmTimer();
      setSyncingDelivery(true);
    } else if (transition.coldRecentTopicIds.length > 0) {
      const unconfirmed = findUnconfirmedRecentFinishedTopics(
        transition.coldRecentTopicIds,
        remoteDataRef.current,
        workItemsRef.current.length ? workItemsRef.current : remoteDataRef.current?.workItems,
        nextSnap.recentFinishedRounds,
      );
      if (unconfirmed.length > 0) {
        const mergedTopics = new Set([...pendingFinishedTopicsRef.current, ...unconfirmed]);
        pendingFinishedTopicsRef.current = Array.from(mergedTopics);
        deliveryConfirmAttemptsRef.current = 0;
        clearDeliveryConfirmTimer();
        if (remoteDataRef.current !== null) {
          setSyncingDelivery(true);
          if (!shouldTriggerRemote) {
            const firstDelay = nextDeliveryConfirmDelayMs(0) ?? 600;
            deliveryConfirmTimerRef.current = window.setTimeout(() => {
              deliveryConfirmTimerRef.current = null;
              void remoteCoalescerRef.current?.trigger();
            }, firstDelay);
          }
        }
      }
    }
    if (shouldTriggerRemote) {
      void loadRemote();
      void loadCollabTopics();
    }
    return lRes.status === 'fulfilled' ? nextList : null;
  }, [clearDeliveryConfirmTimer, loadRemote, loadCollabTopics]);

  const openTaskModal = useCallback(async (modalMode: 'quit' | 'manage', preloadedStatus?: BridgeStatus | null) => {
    const [loops, st] = await Promise.all([
      refreshPendingLoops(),
      preloadedStatus ? Promise.resolve(preloadedStatus) : refreshBridgeStatus(),
    ]);
    if (loops !== null) setPendingLoops(loops);
    if (st) setBridgeStatus(st);
    setReusedQuitEntry(modalMode);
    setReusedQuitMode(modalMode);
    setReusedQuitOpen(true);
  }, [refreshBridgeStatus, refreshPendingLoops]);

  const openCollabWeb = useCallback((loop?: PendingCollabLoop) => {
    const base = stateData?.config?.serverUrl;
    if (!base) return;
    const url = loop ? buildLoopQuestionURL(base, loop) : base;
    if (window.go?.main?.App?.OpenExternalURL) {
      void window.go.main.App.OpenExternalURL(url);
    } else {
      window.open(url, '_blank', 'noopener,noreferrer');
    }
  }, [stateData?.config?.serverUrl]);

  const loadOnboardingStatus = useCallback(async () => {
    try {
      const st = await onboardingApi.fetchStatus();
      onboardingStatusRef.current = st;
      setOnboardingStatus(st);
      return st;
    } catch {
      return null;
    }
  }, []);

  const loadState = useCallback(async () => {
    const request = ++stateRequest.current;
    try {
      const s = await companionApi.fetchState();
      if (!s || !Array.isArray(s.worktrees)) {
        return;
      }
      if (request === stateRequest.current) {
        setStateData(s);
        setTerminalRetention(prev =>
          syncRetentionWithStateSessions(prev, s.sessions || [], sessionOutputTailsRef.current),
        );
        setSelectedWtId(cur => (s.worktrees.some(w => w.id === cur) ? cur : s.worktrees[0]?.id || ''));
        if (!viewInitializedRef.current) {
          viewInitializedRef.current = true;
          setViewInitialized(true);
        }
      }
      void refreshBridgeStatus();
      return s;
    } catch {
      // bridge starting up or transient response body timeout — keep last valid state intact
    }
  }, [refreshBridgeStatus]);

  const loadWorkspaceSessions = useCallback(async () => {
    try {
      const res = await companionApi.fetchWorkspaceSessions('mine');
      if (Array.isArray(res.items)) {
        setSyncedSessions(res.items);
      }
      if (res.currentDeviceId) {
        setSyncCurrentDeviceId(res.currentDeviceId);
      }
    } catch {
      // non-blocking when offline or server not yet configured
    }
  }, []);

  useEffect(() => {
    if (remoteData?.authOk && remoteData?.reachable && !remoteData?.user?.isGuest) {
      void loadWorkspaceSessions();
    }
  }, [remoteData?.authOk, remoteData?.reachable, remoteData?.user?.isGuest, loadWorkspaceSessions]);

  const pendingReviewCount =
    remoteData && remoteData.authOk && !remoteData.user?.isGuest && (remoteData.reachable || remoteStale)
      ? (workItems.length > 0 ? workItems : remoteData.workItems || []).filter(
          wi => wi.status === 'awaiting_review' || wi.status === 'awaiting_signoff',
        ).length || (remoteData.issues || []).filter(i => i.status === 'in_review').length
      : 0;

  useEffect(() => {
    const wake = () => {
      if (home && !document.hidden) {
        void loadRemote();
        void loadCollabTopics();
      }
    };
    const onVisibility = () => { if (!document.hidden) wake(); };
    window.addEventListener('focus', wake);
    document.addEventListener('visibilitychange', onVisibility);
    const intervalMs = deriveRemoteRefreshIntervalMs({
      home,
      hidden: false,
      pendingReviewCount,
      remoteStale,
    });
    const interval = intervalMs !== null ? window.setInterval(wake, intervalMs) : undefined;
    return () => {
      window.removeEventListener('focus', wake);
      document.removeEventListener('visibilitychange', onVisibility);
      if (interval !== undefined) window.clearInterval(interval);
    };
  }, [home, pendingReviewCount, remoteStale, loadRemote, loadCollabTopics]);

  // Subscribe to real-time server invalidation hints via Companion SSE proxy so
  // Feishu-created demands & peer updates appear on DeskHome within <1s without extra idle polling.
  useEffect(() => {
    if (!bridgeBase || !remoteData?.authOk || !remoteData?.reachable || remoteData?.user?.isGuest) return;
    if (typeof EventSource === 'undefined') return;
    let debounceTimer: number | null = null;
    const scheduleSync = (ev?: MessageEvent) => {
      // If a server-side WorkItem/Candidate/Review SSE event arrives before the cached snapshot
      // catches up, enroll it in the bounded progressive confirmation schedule.
      if (ev?.data && typeof ev.data === 'string') {
        try {
          const parsed = JSON.parse(ev.data) as { type?: string; entityId?: string; id?: string };
          const eid = String(parsed?.entityId || parsed?.id || '').trim();
          const kind = String(parsed?.type || ev.type || '').trim();
          if (kind === 'taste_changed') {
            void loadDistillRef.current?.();
          }
          if (
            eid &&
            (kind === 'work_item_changed' || kind === 'candidate_changed' || kind === 'review_changed')
          ) {
            const curItems = workItemsRef.current.length
              ? workItemsRef.current
              : remoteDataRef.current?.workItems || [];
            const item = curItems.find(wi => wi.id === eid);
            if (
              !item ||
              (item.status !== 'awaiting_review' &&
                item.status !== 'awaiting_signoff' &&
                item.status !== 'completed')
            ) {
              const mergedTopics = new Set([...pendingFinishedTopicsRef.current, eid]);
              pendingFinishedTopicsRef.current = Array.from(mergedTopics);
              deliveryConfirmAttemptsRef.current = 0;
              clearDeliveryConfirmTimer();
            }
          }
        } catch {
          // ignore non-JSON ping payloads
        }
      }
      if (debounceTimer !== null) return;
      debounceTimer = window.setTimeout(() => {
        debounceTimer = null;
        void loadRemote();
        void loadCollabTopics();
      }, 250);
    };
    const es = new EventSource(`${bridgeBase}/api/v1/events`);
    es.addEventListener('work_item_changed', scheduleSync as EventListener);
    es.addEventListener('candidate_changed', scheduleSync as EventListener);
    es.addEventListener('review_changed', scheduleSync as EventListener);
    es.addEventListener('preview_changed', scheduleSync as EventListener);
    es.addEventListener('run_changed', scheduleSync as EventListener);
    es.addEventListener('taste_changed', scheduleSync as EventListener);
    return () => {
      if (debounceTimer !== null) window.clearTimeout(debounceTimer);
      es.close();
    };
  }, [bridgeBase, remoteData?.authOk, remoteData?.reachable, remoteData?.user?.isGuest, clearDeliveryConfirmTimer, loadRemote, loadCollabTopics]);

  const backHome = () => { setStudioTopicRequest(null); setSurface('desk'); void loadRemote(); void loadCollabTopics(); void refreshPendingLoops(); };

  const currentWorktree = (stateData?.worktrees || []).find(w => w.id === selectedWtId) || null;
  const currentScopeLocalOnly = Boolean(currentWorktree?.localOnly);
  const currentScopePid = currentScopeLocalOnly ? '' : (currentWorktree?.projectId || '');
  const currentScopeWtId = currentWorktree?.id || '';
  const currentScopeKey = kbScopeKey(currentScopePid, currentScopeWtId);
  kbScopeKeyRef.current = currentScopeKey;
  const currentKBScope = kbScopes[currentScopeKey] ?? emptyKBScope();
  const currentKBStale = kbStaleByScope[currentScopeKey] ?? null;
  const currentStaleSig = currentKBStale
    ? [
        currentKBStale.status || '',
        ...(currentKBStale.staleKeys || []),
        ...(currentKBStale.unreachableKeys || []),
        currentKBStale.unverifiedLegacy ? 'legacy' : '',
      ]
        .filter(Boolean)
        .join('|')
    : '';
  const currentStaleDismissed = Boolean(currentStaleSig && kbStaleDismissed[currentScopeKey] === currentStaleSig);
  const kbSummary = summarizeKBSelection(currentKBScope, kbSnippets);
  const selectedKeySet = new Set(currentKBScope.selectedKeys);

  const sessions = useMemo(
    () =>
      selectVisibleTerminalSessions({
        sessions: stateData?.sessions || [],
        worktree: currentWorktree,
        retention: terminalRetention,
      }),
    [stateData?.sessions, currentWorktree, terminalRetention],
  );
  const failedOutputTails = useMemo(() => {
    const out: Record<string, string> = {};
    for (const [id, snap] of Object.entries(terminalRetention.retainedFailed)) {
      if (snap.outputTail) out[id] = snap.outputTail;
    }
    return out;
  }, [terminalRetention.retainedFailed]);
  const activeSessionId = sessions.find(s => s.id === preferredSessionId)?.id ?? sessions[0]?.id ?? null;

  const loadKB = useCallback(async (opts?: { query?: string; scopeKey?: string; projectId?: string; worktreeId?: string; localOnly?: boolean; alsoRefreshCatalog?: boolean; restoreFromWritten?: boolean }) => {
    const scopeKey = opts?.scopeKey ?? kbScopeKeyRef.current;
    const localOnly = opts?.localOnly ?? currentScopeLocalOnly;
    const pid = localOnly ? '' : (opts?.projectId ?? currentScopePid);
    const wtId = opts?.worktreeId ?? currentScopeWtId;
    const q = opts?.query ?? kbQueryRef.current;
    kbAbortRef.current?.abort();
    const controller = new AbortController();
    kbAbortRef.current = controller;
    const reqId = ++kbRequestSeq.current;
    setKbLoading(true);
    setKbError('');

    try {
      const res = await companionApi.fetchKB(pid, q, controller.signal, wtId);
      if (reqId !== kbRequestSeq.current || scopeKey !== kbScopeKeyRef.current || controller.signal.aborted) {
        return;
      }
      const nextSnippets = res.snippets || [];
      const warnings = res.warnings || [];
      setKbSnippets(nextSnippets);
      if (q.trim() === '') {
        setKbStaleByScope(prev => ({ ...prev, [scopeKey]: res.contextStale ?? null }));
        setKbConflict(cur => {
          if (!cur || !cur.expectedSnippets?.length) return cur;
          const drift = hasKBSelectionDrifted(cur.expectedSnippets, cur.snapshotByKey || {}, nextSnippets);
          if (drift.drifted) {
            notify('知识库内容已更新，旧预览已失效，请重新检查并写入。', 'err');
            return null;
          }
          return cur;
        });
      } else {
        setKbConflict(cur => {
          if (!cur || !cur.expectedSnippets?.length) return cur;
          const matchedRefs = cur.expectedSnippets.filter(ref =>
            nextSnippets.some(sn => kbSnippetKey(sn) === ref.key),
          );
          if (!matchedRefs.length) return cur;
          const drift = hasKBSelectionDrifted(matchedRefs, cur.snapshotByKey || {}, nextSnippets);
          if (drift.drifted) {
            notify('知识库内容已更新，旧预览已失效，请重新检查并写入。', 'err');
            return null;
          }
          return cur;
        });
      }
      setKbScopes(prev => {
        const base = prev[scopeKey] ?? emptyKBScope();
        const updated = q.trim() === ''
          ? (opts?.restoreFromWritten
            ? restoreKBScopeFromWritten(base, nextSnippets, warnings, res.contextStale ?? null, { localOnly })
            : applyUnfilteredKBLoad(base, nextSnippets, warnings, res.contextStale ?? null, { localOnly }))
          : applyFilteredKBLoad(base, nextSnippets, warnings);
        return { ...prev, [scopeKey]: updated };
      });
      if (opts?.alsoRefreshCatalog && q.trim() !== '') {
        void companionApi.fetchKB(pid, '', undefined, wtId).then(full => {
          if (scopeKey !== kbScopeKeyRef.current) return;
          const fullSnippets = full.snippets || [];
          setKbStaleByScope(prev => ({ ...prev, [scopeKey]: full.contextStale ?? null }));
          setKbConflict(cur => {
            if (!cur || !cur.expectedSnippets?.length) return cur;
            const drift = hasKBSelectionDrifted(cur.expectedSnippets, cur.snapshotByKey || {}, fullSnippets);
            if (drift.drifted) {
              notify('知识库内容已更新，旧预览已失效，请重新检查并写入。', 'err');
              return null;
            }
            return cur;
          });
          setKbScopes(prev => {
            const base = prev[scopeKey] ?? emptyKBScope();
            const updated = opts?.restoreFromWritten
              ? restoreKBScopeFromWritten(base, fullSnippets, full.warnings || [], full.contextStale ?? null, { localOnly })
              : applyUnfilteredKBLoad(base, fullSnippets, full.warnings || [], full.contextStale ?? null, { localOnly });
            return { ...prev, [scopeKey]: updated };
          });
        }).catch(() => {});
      }
    } catch (e) {
      if ((e as Error).name === 'AbortError' || controller.signal.aborted) return;
      if (reqId === kbRequestSeq.current && scopeKey === kbScopeKeyRef.current) {
        setKbError('知识列表加载失败，已保留当前勾选');
      }
    } finally {
      if (reqId === kbRequestSeq.current) {
        setKbLoading(false);
      }
    }
  }, [currentScopeLocalOnly, currentScopePid, currentScopeWtId, notify]);

  const loadDiff = useCallback(async (wtId: string) => {
    const request = ++diffRequest.current;
    if (!wtId || wtId !== selectedWtIdRef.current) return;
    try {
      const res = await companionApi.fetchDiff(wtId);
      if (request !== diffRequest.current || wtId !== selectedWtIdRef.current) return;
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
  loadDistillRef.current = loadDistill;

  useEffect(() => {
    loadState();
    loadRemote();
    void loadOnboardingStatus();
    void loadCollabTopics();
    void refreshBridgeStatus();
    void refreshPendingLoops();
  }, [loadState, loadRemote, loadOnboardingStatus, loadCollabTopics, refreshBridgeStatus, refreshPendingLoops]);

  useEffect(() => {
    if (paletteOpen) {
      void refreshBridgeStatus();
      void refreshPendingLoops();
    }
  }, [paletteOpen, refreshBridgeStatus, refreshPendingLoops]);

  // Continuously poll background collab loops & bridge status every 600ms and
  // immediately on window focus so the Mac desktop window always shows accepted
  // tasks and safe-to-close cues without lag when switching back from the browser.
  useEffect(() => {
    let cancelled = false;
    let pollInFlight = false;
    const tick = async () => {
      if (pollInFlight) return;
      pollInFlight = true;
      try {
        const [loops, st] = await Promise.all([refreshPendingLoops(), refreshBridgeStatus()]);
        if (!cancelled) {
          if (st) {
            setBridgeStatus(st);
            if (st.healthReachable === false && !backendReachableRef.current) {
              const now = new Date().toISOString();
              setBackendHealth(prev => ({
                reachable: false,
                lastCheckedAt: now,
                lastReachableAt: prev.lastReachableAt,
                reason: st.reason || 'bridge unreachable',
              }));
            }
          }
          void loops;
        }
      } catch {
        // ignore transient poll errors while bridge starts up
      } finally {
        pollInFlight = false;
      }
    };
    const onWake = () => {
      if (!document.hidden) void tick();
    };
    const timer = window.setInterval(() => void tick(), 600);
    window.addEventListener('focus', onWake);
    document.addEventListener('visibilitychange', onWake);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
      window.removeEventListener('focus', onWake);
      document.removeEventListener('visibilitychange', onWake);
    };
  }, [refreshBridgeStatus, refreshPendingLoops]);

  useEffect(() => {
    const timer = window.setInterval(() => {
      loadState();
      loadDiff(selectedWtId);
    }, 8000);
    return () => window.clearInterval(timer);
  }, [loadState, loadDiff, selectedWtId]);

  useEffect(() => {
    kbAbortRef.current?.abort();
    kbRequestSeq.current++;
    setKbQuery('');
    kbQueryRef.current = '';
    setKbSnippets([]);
    setKbError('');
    setKbConflict(null);
    setKbClearOpen(false);
    void loadKB({
      query: '',
      scopeKey: currentScopeKey,
      projectId: currentScopePid,
      worktreeId: currentScopeWtId,
      localOnly: currentScopeLocalOnly,
    });
  }, [currentScopeKey, currentScopePid, currentScopeWtId, currentScopeLocalOnly, loadKB]);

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

  const isPairedSession = Boolean(
    onboardingStatus?.teamConnected ||
      (stateData?.tokenConfigured && remoteData?.authOk && !remoteData?.user?.isGuest),
  );
  const isPairedSessionRef = useRef(isPairedSession);
  isPairedSessionRef.current = isPairedSession;

  const openVerifiedPendingTopicOnce = useCallback(
    async (explicitTarget?: PendingTopicTarget | null) => {
      const target = explicitTarget || pendingTopicStashRef.current.consumeOnce();
      if (!target?.topicId) return;
      if (explicitTarget) {
        pendingTopicStashRef.current.clear();
      }
      setPendingTopicNotice('');
      try {
        let verifiedTopicId = target.topicId;
        let topicTitle = target.topicTitle || '';
        if (!target.verified) {
          const check = await onboardingApi.verifyReadOnlyTopic({
            topicId: target.topicId,
            projectId: target.projectId,
            serverUrl: target.serverUrl,
          });
          if (check.requiresPairing) {
            pendingTopicStashRef.current.stash(target);
            setPendingTopicNotice('完成加入后，将自动在应用内只读打开目标议题。');
            setSettingsOpen(true);
            return;
          }
          if (!check.verified || !check.topicId) {
            notify(formatOnboardingError(check.code, check.error || '未能校验议题访问权限'), 'err');
            return;
          }
          verifiedTopicId = check.topicId;
          topicTitle = check.topicTitle || topicTitle;
        }
        setSettingsInitialError('');
        setSettingsOpen(false);
        openInAppTopic(verifiedTopicId);
        notify(`已在应用内只读打开议题「${topicTitle || verifiedTopicId}」`, 'ok');
      } catch (e) {
        const err = e as { code?: string; message?: string };
        notify(formatOnboardingError(err?.code, err?.message), 'err');
      }
    },
    [notify, openInAppTopic],
  );

  // When pairing completes (or Companion already verified the cold-start topic) and view has initialized,
  // open any stashed read-only topicId ONCE.
  useEffect(() => {
    const peeked = pendingTopicStashRef.current.peek();
    if (!viewInitialized || !peeked) return;
    if (!isPairedSession && !peeked.verified) return;
    void openVerifiedPendingTopicOnce();
  }, [viewInitialized, isPairedSession, pendingTopicVersion, openVerifiedPendingTopicOnce]);

  const handleDeepLinkEvent = useCallback(
    (rawPayload: unknown) => {
      const payload = (rawPayload && typeof rawPayload === 'object' ? rawPayload : null) as DeepLinkEventPayload | null;
      const res = resolveDeepLinkEvent(payload, {
        isPaired: isPairedSessionRef.current,
        viewReady: viewInitializedRef.current,
      });
      switch (res.kind) {
        case 'locate_topic':
          if (res.topicId) {
            pendingTopicStashRef.current.clear();
            setPendingTopicNotice('');
            setSettingsInitialError('');
            setSettingsOpen(false);
            openInAppTopic(res.topicId);
            if (res.message) notify(res.message, 'ok');
          }
          break;
        case 'stash_topic_for_view_init':
          if (res.topicId) {
            pendingTopicStashRef.current.stash({
              topicId: res.topicId,
              topicTitle: res.topicTitle,
              projectId: res.projectId,
              serverUrl: res.serverUrl,
              verified: true,
            });
            setPendingTopicVersion(v => v + 1);
          }
          break;
        case 'stash_topic_for_pairing':
          if (res.topicId) {
            pendingTopicStashRef.current.stash({
              topicId: res.topicId,
              projectId: res.projectId,
              serverUrl: res.serverUrl,
              verified: false,
            });
            setPendingTopicNotice('完成加入后，将自动在应用内只读打开目标议题。');
            setSettingsInitialError('');
            setSettingsOpen(true);
            setPendingTopicVersion(v => v + 1);
            if (res.message) notify(res.message, 'info');
          }
          break;
        case 'pair_success':
          setSettingsInitialError('');
          setSettingsOpen(false);
          if (res.message) notify(res.message, 'ok');
          void Promise.all([loadState(), loadRemote(), loadOnboardingStatus(), loadCollabTopics()]).then(() => {
            if (res.topicId) {
              if (viewInitializedRef.current && res.verified) {
                pendingTopicStashRef.current.clear();
                setPendingTopicNotice('');
                openInAppTopic(res.topicId);
                notify(`已在应用内只读打开议题「${res.topicTitle || res.topicId}」`, 'ok');
              } else {
                pendingTopicStashRef.current.stash({
                  topicId: res.topicId,
                  topicTitle: res.topicTitle,
                  projectId: res.projectId,
                  serverUrl: res.serverUrl,
                  verified: Boolean(res.verified),
                });
                setPendingTopicVersion(v => v + 1);
              }
            } else if (pendingTopicStashRef.current.peek()) {
              setPendingTopicVersion(v => v + 1);
            }
          });
          break;
        case 'pair_error':
          setSettingsInitialError(res.message || '配对失败，请在当前窗口重试');
          setSettingsOpen(true);
          break;
        case 'topic_error':
          if (res.message) notify(res.message, 'err');
          break;
        case 'continue':
          notify(res.message || '已恢复交接工作现场', res.verified ? 'ok' : 'info');
          if (res.shouldReloadState) {
            void Promise.all([loadState(), loadRemote(), loadCollabTopics()]).then(() => {
              if (res.worktreeId) {
                setSelectedWtId(res.worktreeId);
                setActiveView('tui');
              } else if (res.topicId) {
                openInAppTopic(res.topicId);
              }
            });
          } else if (res.worktreeId) {
            setSelectedWtId(res.worktreeId);
            setActiveView('tui');
          } else if (res.topicId) {
            openInAppTopic(res.topicId);
          }
          break;
        case 'legacy_action':
          if (res.message) notify(res.message, 'ok');
          if (res.shouldReloadState) void loadState();
          break;
        case 'legacy_error':
          if (res.message) notify(res.message, 'err');
          break;
        default:
          break;
      }
    },
    [loadCollabTopics, loadOnboardingStatus, loadRemote, loadState, notify, openInAppTopic],
  );

  // Listen to native Wails deep-link events, drain cold-start deep links once, & bind keyboard shortcuts
  useEffect(() => {
    const offLink = window.runtime?.EventsOn?.('companion:deeplink', (payload: unknown) => {
      handleDeepLinkEvent(payload);
    });
    const offToast = window.runtime?.EventsOn?.('companion:toast', (payload: unknown) => {
      const p = payload as { kind?: 'info' | 'ok' | 'err'; message?: string };
      if (p?.message) notify(p.message, p.kind || 'info');
    });

    void consumePendingDesktopDeepLinks()
      .then(queued => {
        for (const item of queued) {
          handleDeepLinkEvent(item);
        }
      })
      .catch(() => {
        // non-Wails browser dev preview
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
        if (home) {
          setActiveView('tui');
          setDrawerTab('kb');
          setDrawerOpen(true);
        } else setDrawerOpen(d => !d);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => {
      offLink?.();
      offToast?.();
      window.removeEventListener('keydown', onKey);
    };
  }, [handleDeepLinkEvent, notify, home, setActiveView]);

  const selectSession = (sid: string) => {
    setPreferredSessionId(sid);
    setActiveView('tui');
    setPaneSessionIds(prev => {
      if (prev.slice(0, layoutCount).includes(sid)) return prev;
      return [sid, ...prev.filter(id => id !== sid)].slice(0, layoutCount);
    });
  };

  const dismissFailedSession = useCallback(async (sid: string) => {
    setTerminalRetention(prev => dismissTerminalSession(prev, sid));
    setPaneSessionIds(prev => prev.filter(id => id !== sid));
    delete sessionOutputTailsRef.current[sid];
    await companionApi.killPTY(sid).catch(() => {});
    await loadState();
  }, [loadState]);

  const handleSessionExit = useCallback((exited: PTYSessionSummary, outputTail: string) => {
    if (outputTail) {
      sessionOutputTailsRef.current[exited.id] = outputTail;
    }
    if (isAbnormalSessionExit(exited)) {
      setTerminalRetention(prev => recordSessionExit(prev, exited, outputTail));
      setStateData(prev => {
        if (!prev) return prev;
        const exists = prev.sessions.some(s => s.id === exited.id);
        return {
          ...prev,
          sessions: exists
            ? prev.sessions.map(s => (s.id === exited.id ? { ...s, ...exited, state: 'exited' } : s))
            : [...prev.sessions, { ...exited, state: 'exited' }],
        };
      });
      return;
    }
    if (exited.exitCode === 0) {
      // Normal exit (exitCode === 0): clean up cleanly as before.
      setTerminalRetention(prev => recordSessionExit(prev, exited, outputTail));
      setPaneSessionIds(prev => prev.filter(id => id !== exited.id));
      delete sessionOutputTailsRef.current[exited.id];
    }
    void loadState();
  }, [loadState]);

  const retryFailedSession = async (failed: PTYSessionSummary) => {
    const targetWorktree =
      (stateData?.worktrees || []).find(
        w => (failed.worktreeId && w.id === failed.worktreeId) || w.path === failed.worktreePath,
      ) ?? currentWorktree;
    if (!targetWorktree) {
      notify('未找到对应 Worktree，无法重试启动', 'err');
      return;
    }
    setRetryingSessionId(failed.id);
    try {
      const boundTopicId =
        targetWorktree.ticketId?.startsWith('wi_') || targetWorktree.ticketId?.startsWith('ct_')
          ? targetWorktree.ticketId
          : undefined;
      const res = await companionApi.startPTY({
        worktreeId: targetWorktree.id,
        tool: failed.toolId,
        topicId: boundTopicId,
        cols: 110,
        rows: 32,
      });
      if (res.contextStale && typeof res.contextStale.status === 'string' && res.contextStale.status.trim() !== '') {
        const launchScopeKey = kbScopeKey(targetWorktree.projectId, targetWorktree.id);
        setKbStaleByScope(prev => ({ ...prev, [launchScopeKey]: res.contextStale ?? null }));
        setKbStaleDismissed(prev => {
          const next = { ...prev };
          delete next[launchScopeKey];
          return next;
        });
      }
      if (res.contextWarning) {
        notify(res.contextWarning, 'info');
      }
      // Clear the failed session ONLY after retry succeeds.
      setTerminalRetention(prev => dismissTerminalSession(prev, failed.id));
      setPaneSessionIds(prev => replacePaneSessionId(prev, failed.id, res.session.id, layoutCount));
      setPreferredSessionId(res.session.id);
      setActiveView('tui');
      delete sessionOutputTailsRef.current[failed.id];
      void companionApi.killPTY(failed.id).catch(() => {});
      await loadState();
    } catch (e) {
      notify((e as Error).message, 'err');
    } finally {
      setRetryingSessionId(cur => (cur === failed.id ? null : cur));
    }
  };

  const launchTUI = async (tool: string) => {
    if (!currentWorktree) {
      notify('请先选择或创建一个 Worktree', 'err');
      return;
    }
    try {
      const boundTopicId =
        currentWorktree.ticketId?.startsWith('wi_') || currentWorktree.ticketId?.startsWith('ct_')
          ? currentWorktree.ticketId
          : undefined;
      const res = await companionApi.startPTY({ worktreeId: currentWorktree.id, tool, topicId: boundTopicId, cols: 110, rows: 32 });
      if (res.contextStale && typeof res.contextStale.status === 'string' && res.contextStale.status.trim() !== '') {
        const launchScopeKey = kbScopeKey(currentWorktree.projectId, currentWorktree.id);
        setKbStaleByScope(prev => ({ ...prev, [launchScopeKey]: res.contextStale ?? null }));
        setKbStaleDismissed(prev => {
          const next = { ...prev };
          delete next[launchScopeKey];
          return next;
        });
      }
      if (res.contextWarning) {
        notify(res.contextWarning, 'info');
      }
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
      const removedId = removal.id;
      await companionApi.removeWorktree(removedId, { keepFiles: mode === 'keep', force: mode === 'force' });
      setRemoval(null);
      setKbScopes(prev => {
        const next: Record<string, KBScopeState> = {};
        for (const [k, v] of Object.entries(prev)) {
          if (!k.endsWith(`\x00${removedId}`)) next[k] = v;
        }
        return next;
      });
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

  const materializeKB = async (
    injectSessionId = '',
    mode: 'safe' | 'append' | 'preserve_and_replace' | 'backup_and_replace' | 'clear_managed_only' | 'replace' = 'safe',
    clear = false,
    expectedExistingSha256 = '',
    expectedExistingExists?: boolean,
    frozenConflict?: NonNullable<typeof kbConflict> | null,
  ) => {
    if (!currentWorktree) {
      notify('请先选择一个 Worktree', 'err');
      return;
    }
    if (frozenConflict && frozenConflict.worktreeId !== currentWorktree.id) {
      setKbConflict(null);
      notify('当前工作区已切换，旧预览已失效，请重新检查并写入。', 'err');
      return;
    }
    const useFrozen = Boolean(frozenConflict);
    const scopeKey = currentScopeKey;
    const scope = kbScopesRef.current[scopeKey] ?? emptyKBScope();
    let payloadSnippets: ContextSnippet[] = [];
    let selectedKeys: string[] = [];

    if (!clear) {
      if (useFrozen && frozenConflict) {
        if (kbWriting) {
          notify('正在写入 .webuddy/context.md，请稍候', 'err');
          return;
        }
        payloadSnippets = frozenConflict.chosenSnippets.map(s => ({ ...s }));
        selectedKeys = [...frozenConflict.selectedKeys];
      } else {
        const check = buildMaterializePayload(scope, {
          loading: kbLoading,
          writing: kbWriting,
          worktreeId: currentWorktree.id,
        });
        if (!check.ok) {
          notify(check.message, 'err');
          return;
        }
        payloadSnippets = check.snippets;
        selectedKeys = check.selectedKeys;
      }
      const mountGuard = validateKBMountTarget(payloadSnippets, currentWorktree);
      if (!mountGuard.allowed) {
        if (mountGuard.action === 'block') {
          notify(mountGuard.message || '所选规则与当前目标工作区项目不匹配，已阻止挂载。', 'err');
          return;
        }
        if (mountGuard.action === 'confirm' && !useFrozen) {
          const ok = window.confirm(
            mountGuard.message || '当前目标工作区为纯本地工作区，确认手动挂载团队知识规则？',
          );
          if (!ok) return;
        }
      }
    } else if (kbWriting) {
      notify('正在写入 .webuddy/context.md，请稍候', 'err');
      return;
    }

    const targetWorktreeId = useFrozen && frozenConflict ? frozenConflict.worktreeId : currentWorktree.id;
    const targetProjectId = currentWorktree.localOnly
      ? ''
      : (useFrozen && frozenConflict ? frozenConflict.projectId : (currentWorktree.projectId || ''));
    const expectedSnippets = clear
      ? undefined
      : (useFrozen && frozenConflict?.expectedSnippets
        ? frozenConflict.expectedSnippets.map(r => ({ ...r }))
        : buildExpectedSnippets(payloadSnippets));
    const snapshotByKey: Record<string, ContextSnippet> = {};
    if (useFrozen && frozenConflict?.snapshotByKey) {
      for (const [k, v] of Object.entries(frozenConflict.snapshotByKey)) {
        snapshotByKey[k] = { ...v };
      }
    } else {
      for (const sn of payloadSnippets) snapshotByKey[kbSnippetKey(sn)] = { ...sn };
    }
    const sendExistingSha = (useFrozen && frozenConflict?.existingSha256) || expectedExistingSha256;
    const sendExistingExists =
      useFrozen && typeof frozenConflict?.existingExists === 'boolean'
        ? frozenConflict.existingExists
        : expectedExistingExists;

    setKbWriting(true);
    try {
      const res = await companionApi.materializeContext({
        worktreeId: targetWorktreeId,
        projectId: targetProjectId,
        snippets: payloadSnippets,
        selectedKeys: clear ? undefined : selectedKeys,
        expectedSnippets,
        verifyCatalog: !clear,
        mode,
        clear,
        expectedExistingSha256: sendExistingSha || undefined,
        expectedExistingExists: sendExistingExists,
        injectSessionId: clear ? '' : injectSessionId,
      });
      const r = res.result;
      setKbConflict(null);
      setKbClearOpen(false);
      if (r.fileModified !== false) {
        setKbStaleByScope(prev => ({ ...prev, [scopeKey]: null }));
        setKbScopes(prev => {
          const cur = prev[scopeKey] ?? emptyKBScope();
          return {
            ...prev,
            [scopeKey]: recordKBWritten(cur, {
              snippetCount: r.snippetCount,
              requestedCount: r.requestedCount ?? selectedKeys.length,
              omittedCount: r.omittedCount ?? 0,
              writtenKeys: clear ? [] : selectedKeys,
              at: r.updatedAt || new Date().toISOString(),
              cleared: clear,
            }),
          };
        });
      }
      if (clear) {
        let msg: string;
        if (r.noManagedBlock) {
          msg = '当前 .webuddy/context.md 不含 Webuddy 自动生成区，未作任何修改';
        } else if (mode === 'backup_and_replace') {
          msg = '已备份并移走整份 .webuddy/context.md';
        } else if (r.preservedManual) {
          msg = '已清空生成区，区外手写备注已保留';
        } else {
          msg = '已清空 .webuddy/context.md 中的自动生成区';
        }
        if (r.backupPath) {
          msg += `（备份：${r.backupPath}；可复制回 .webuddy/context.md 恢复）`;
        }
        notify(msg, 'ok');
      } else {
        const extras: string[] = [];
        if (r.preservedManual) extras.push('已保留人工备注');
        if (r.backupPath) extras.push(`已备份至 ${r.backupPath}`);
        if ((r.omittedCount ?? 0) > 0) extras.push(`另有 ${r.omittedCount} 条超预算未挂载`);
        if (r.injectedSessionId) extras.push('并注入会话');
        notify(
          `已写入 ${r.snippetCount} 条到 .webuddy/context.md（约 ${r.estimatedTokens} tokens）` +
            (extras.length ? ` · ${extras.join('，')}` : ''),
          'ok',
        );
      }
    } catch (e) {
      if (
        e instanceof ApiError &&
        e.status === 409 &&
        (e.code === 'context_manual_edit_conflict' ||
          e.code === 'append_would_duplicate_markers' ||
          e.code === 'context_file_changed_since_preview')
      ) {
        const data = e.data || {};
        setKbClearOpen(false);
        const allowedModes = Array.isArray(data.allowedModes) ? (data.allowedModes as string[]) : [];
        const goneOrEmpty = e.code === 'context_file_changed_since_preview' && (
          data.existingExists === false ||
          data.reason === 'context_file_deleted_since_preview' ||
          data.reason === 'context_file_emptied_since_preview' ||
          allowedModes.length === 0
        );
        if (goneOrEmpty) {
          setKbConflict(null);
          notify(e.message || '文件已在别处变化，本次未修改；请重新发起操作。', 'err');
          return;
        }
        setKbConflict({
          worktreeId: targetWorktreeId,
          projectId: targetProjectId,
          selectedKeys,
          chosenSnippets: payloadSnippets.map(s => ({ ...s })),
          injectSessionId,
          clearMode: clear,
          reason: typeof data.reason === 'string' ? data.reason : undefined,
          message: e.message,
          existingPreview: typeof data.existingPreview === 'string' ? data.existingPreview : undefined,
          resolvedPreview: typeof data.resolvedPreview === 'string' ? data.resolvedPreview : undefined,
          existingSha256: typeof data.existingSha256 === 'string' ? data.existingSha256 : undefined,
          existingExists: typeof data.existingExists === 'boolean' ? data.existingExists : true,
          allowedModes,
          markerCount: typeof data.markerCount === 'number' ? data.markerCount : undefined,
          expectedSnippets,
          snapshotByKey,
        });
        if (e.code === 'context_file_changed_since_preview') {
          notify(e.message || '预览期间文件已被外部修改，已刷新最新内容', 'err');
        }
      } else if (
        e instanceof ApiError &&
        e.status === 409 &&
        e.code === 'context_selection_changed_since_preview'
      ) {
        setKbConflict(null);
        setKbClearOpen(false);
        void loadKB({ alsoRefreshCatalog: true });
        notify(e.message || '所选知识内容或版本在确认前已更新，已取消本次写入并刷新最新列表。', 'err');
      } else if (
        e instanceof ApiError &&
        e.status === 409 &&
        e.code === 'worktree_project_mismatch'
      ) {
        setKbConflict(null);
        setKbClearOpen(false);
        void loadKB({
          query: '',
          scopeKey,
          projectId: currentScopePid,
          worktreeId: currentScopeWtId,
          localOnly: currentScopeLocalOnly,
        });
        notify(
          e.message || '当前工作区与所选知识库项目作用域不匹配，已中止写入 .webuddy/context.md。',
          'err',
        );
      } else if (
        e instanceof ApiError &&
        e.status === 409 &&
        (e.code === 'context_selection_unavailable' || e.code === 'incomplete_context_selection')
      ) {
        const data = e.data || {};
        const confirmed = Array.isArray(data.confirmedMissingKeys) ? (data.confirmedMissingKeys as string[]) : undefined;
        const transient = Array.isArray(data.transientUnavailableKeys) ? (data.transientUnavailableKeys as string[]) : undefined;
        const missingKeys = Array.isArray(data.missingKeys) ? (data.missingKeys as string[]) : [];
        const warnings = Array.isArray(data.warnings) ? (data.warnings as string[]) : undefined;
        if (missingKeys.length > 0 || (confirmed && confirmed.length > 0) || (transient && transient.length > 0)) {
          const warned = parseWarnedKBSources(warnings);
          const confirmedList =
            confirmed ??
            (transient
              ? missingKeys.filter(k => !transient.includes(k))
              : missingKeys.filter(k => !warned.has(k.split(':')[0] || '')));
          const dropSet = new Set(confirmedList);
          if (dropSet.size > 0) {
            setKbSnippets(prev => prev.filter(s => !dropSet.has(kbSnippetKey(s))));
          }
          setKbScopes(prev => {
            const cur = prev[scopeKey] ?? emptyKBScope();
            return {
              ...prev,
              [scopeKey]: applyMaterializeMissingError(cur, {
                confirmedMissingKeys: confirmed,
                transientUnavailableKeys: transient,
                missingKeys,
                warnings,
              }),
            };
          });
        }
        notify(e.message, 'err');
      } else {
        notify((e as Error).message, 'err');
      }
    } finally {
      setKbWriting(false);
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

  const bgSummary = deriveBackgroundSummary({
    pendingLoops,
    bridgeStatus,
    backendHealth,
    healthSnapshot: healthSnap,
  });
  const canStopDaemon = bridgeStatus?.canStopDaemon === true;

  const paletteHeaderBanner = bgSummary.hasTasks || !bgSummary.reachable ? (
    <div className="flex items-center justify-between gap-2" data-bg-reachable={bgSummary.reachable ? '1' : '0'}>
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
        <span className="truncate font-medium">
          {bgSummary.paletteTitle}
          {bgSummary.sortedLoops[0] ? `（${bgSummary.sortedLoops[0].topicTitle || bgSummary.sortedLoops[0].topicId} · 第 ${Math.max(1, bgSummary.sortedLoops[0].round || 1)} 轮）` : ''}
        </span>
      </span>
      <span className="shrink-0 text-[10.5px] text-[var(--muted-foreground)]">{bgSummary.quitShortHint}</span>
    </div>
  ) : null;

  const liveTaskPaletteItems: PaletteCommand[] = [
    ...bgSummary.sortedLoops.map(lp => ({
      id: 'loop:' + lp.id,
      label: `${lp.status === 'waiting_human' ? '等待网页答复' : '后台执行中'}：${lp.topicTitle || lp.topicId}（第 ${Math.max(1, lp.round || 1)} 轮）`,
      hint: bgSummary.reachable
        ? '管理'
        : hasConfirmedReplyReceipt(lp)
          ? '答复已保存 · 待恢复'
          : lp.status === 'waiting_human'
            ? '上次有待确认 · 设备离线'
            : '上次仍在运行 · 设备离线',
      icon: <Zap className={`h-3.5 w-3.5 ${!bgSummary.reachable ? 'text-[var(--destructive)]' : 'text-[var(--success)]'}`} />,
      run: () => void openTaskModal('manage'),
    })),
    ...(bgSummary.hasTasks || !bgSummary.reachable
      ? [
          {
            id: 'act:manage-tasks',
            label: `管理或取消进行中的后台任务（共 ${bgSummary.totalCount || 1} 项）`,
            hint: 'Tasks',
            icon: <Terminal className="h-3.5 w-3.5" />,
            run: () => void openTaskModal('manage'),
          },
          ...(window.go?.main?.App?.RequestQuit || window.go?.main?.App?.GetBridgeStatus
            ? [
                {
                  id: 'act:quit-window',
                  label: !bgSummary.reachable
                    ? '暂时联系不上后台 · 检查后离开'
                    : bgSummary.isSyncOnly
                      ? '关闭窗口，保持同步'
                      : `关闭窗口，继续任务（${bgSummary.totalCount || 1} 项）`,
                  hint: bgSummary.reachable ? '安全离开' : '设备离线',
                  icon: <Terminal className="h-3.5 w-3.5" />,
                  run: async () => {
                    const fresh = (await refreshBridgeStatus()) ?? bridgeStatus;
                    const loops = await refreshPendingLoops();
                    const freshSummary = deriveBackgroundSummary({
                      pendingLoops: loops !== null ? loops : pendingLoops,
                      bridgeStatus: fresh,
                      backendHealth,
                      healthSnapshot: healthSnap,
                    });
                    if (!freshSummary.reachable || freshSummary.hasTasks) {
                      await openTaskModal('quit', fresh);
                      return;
                    }
                    const res = await window.go?.main?.App?.RequestQuit?.(false);
                    if (res) notify(res.message, res.willQuit ? 'ok' : 'err');
                  },
                },
              ]
            : []),
        ]
      : []),
  ];

  const paletteItems: PaletteCommand[] = [
    ...liveTaskPaletteItems,
    ...(home ? [] : [{id: 'act:desk', label: '返回工作台', hint: 'Home', icon: <Sun className="h-4 w-4"/>, run: backHome}]),
    { id: 'act:canvas', label: '打开无限画布（星图 · Bento）', hint: 'Canvas', icon: <Orbit className="h-3.5 w-3.5" />, run: () => openSection('canvas') },
    { id: 'act:flow', label: '进入专注心流舱', hint: 'Flow', icon: <Focus className="h-3.5 w-3.5" />, run: () => openSection('flow') },
    { id: 'act:collab', label: '打开团队协作清单', hint: 'Collab', icon: <UsersRound className="h-3.5 w-3.5" />, run: () => openSection('collab') },
    { id: 'act:kb', label: '打开团队知识库', hint: 'KB', icon: <BookOpen className="h-3.5 w-3.5" />, run: () => openSection('kb') },
    { id: 'act:local', label: '切换到本地终端工作区', hint: 'PTY', icon: <Terminal className="h-3.5 w-3.5" />, run: () => setActiveView('tui') },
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
      run: toggleTheme,
    },
    {
      id: 'act:settings',
      label: '打开 Companion 设置',
      hint: 'Config',
      icon: <Settings className="h-3.5 w-3.5" />,
      run: () => setSettingsOpen(true),
    },
    ...(window.go?.main?.App?.RequestQuit || window.go?.main?.App?.GetBridgeStatus
      ? (() => {
          if (canStopDaemon) {
            return [{
              id: 'act:quit-stop',
              label: '停止后台并退出',
              icon: <Terminal className="h-3.5 w-3.5" />,
              run: async () => {
                const res = await window.go?.main?.App?.RequestQuit?.(true);
                if (res) {
                  notify(res.message, res.willQuit ? 'ok' : 'err');
                }
                void refreshBridgeStatus();
              },
            }];
          }
          if (bgSummary.hasTasks || !bgSummary.reachable) return [];
          return [{
            id: 'act:quit-window',
            label: '关闭窗口，继续任务',
            icon: <Terminal className="h-3.5 w-3.5" />,
            run: async () => {
              const fresh = (await refreshBridgeStatus()) ?? bridgeStatus;
              if (fresh?.canStopDaemon) {
                const res = await window.go?.main?.App?.RequestQuit?.(true);
                if (res) notify(res.message, res.willQuit ? 'ok' : 'err');
                return;
              }
              const freshHasPending =
                (fresh?.activeLoops || 0) + (fresh?.waitingLoops || 0) > 0 ||
                Boolean(fresh?.needsSyncPoll) ||
                (fresh?.pendingSyncCount || 0) > 0 ||
                fresh?.healthReachable === false ||
                !backendHealth.reachable;
              if (freshHasPending) {
                await openTaskModal('quit', fresh);
                return;
              }
              const res = await window.go?.main?.App?.RequestQuit?.(false);
              if (res) notify(res.message, res.willQuit ? 'ok' : 'err');
            },
          }];
        })()
      : []),
  ];

  function openInBrowser(url: string) {
    if (!/^https?:\/\//i.test(url)) {
      notify('请先检查团队地址', 'err');
      setSettingsOpen(true);
      return;
    }
    if (window.go?.main?.App?.OpenExternalURL) void window.go.main.App.OpenExternalURL(url);
    else window.open(url, '_blank', 'noopener,noreferrer');
  }

  const kbBridge = useMemo(
    () => ({
      worktrees: stateData?.worktrees || [],
      selectedWtId,
      activeWorktree: currentWorktree,
      activeWorktreeProjectId: currentWorktree?.projectId || '',
      activeWorktreeLocalOnly: Boolean(currentWorktree?.localOnly),
      onSelectWorktree: (id: string) => setSelectedWtId(id),
      snippets: kbSnippets,
      selectedKeySet,
      kbLoading,
      kbWriting,
      kbError,
      contextStale: currentKBStale,
      pendingChangedByKey: currentKBScope.pendingChangedByKey,
      onToggleSnippet: (s: ContextSnippet) =>
        setKbScopes(prev => {
          const cur = prev[currentScopeKey] ?? emptyKBScope();
          return { ...prev, [currentScopeKey]: toggleKBKey(cur, s) };
        }),
      onAdoptKbUpdate: (key: string) =>
        setKbScopes(prev => {
          const cur = prev[currentScopeKey] ?? emptyKBScope();
          return { ...prev, [currentScopeKey]: adoptKBKeyUpdate(cur, key) };
        }),
      onReloadKB: () => void loadKB({ alsoRefreshCatalog: true }),
      onWriteContext: () => void materializeKB(''),
      onInjectActive: () => {
        if (!activeSessionId) {
          notify('请先启动至少一个 TUI 会话', 'err');
          return;
        }
        void materializeKB(activeSessionId);
      },
      hasActiveSession: Boolean(activeSessionId),
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [stateData?.worktrees, selectedWtId, currentWorktree, kbSnippets, currentKBScope, kbLoading, kbWriting, kbError, currentKBStale, currentScopeKey, activeSessionId],
  );

  const studioSection: UnifiedStudioSection =
    deskSection === 'desk' ? 'canvas' : deskSection;

  return (
    <div className="flex h-screen w-screen overflow-hidden bg-[var(--background)] text-[var(--foreground)]">
      {home && <DeskHome
        state={stateData} remote={remoteData} onboarding={onboardingStatus} workItems={workItems} collabTopics={collabTopics} summary={bgSummary}
        checked={!!backendHealth.lastCheckedAt} stale={remoteStale} refreshing={refreshing}
        syncingDelivery={syncingDelivery}
        dark={dark} compact={sidebarCollapsed}
        activeSection={deskSection}
        onSelectSection={openSection}
        onOpenTopic={openInAppTopic}
        studioSlot={
          studioMounted ? (
            <StudioWorkspace
              base={bridgeBase}
              section={studioSection}
              initialTopicRequest={studioTopicRequest}
              stateData={stateData}
              kbBridge={kbBridge}
              onSelectSection={sec => openSection(sec)}
              onOpenLocalTerminal={(wtId, sid) => {
                if (wtId) setSelectedWtId(wtId);
                if (sid) selectSession(sid);
                else setActiveView('tui');
              }}
              onOpenSettings={() => setSettingsOpen(true)}
              onOpenExternalWeb={page => {
                const base = (stateData?.config.serverUrl || '').trim().replace(/\/+$/, '');
                openInBrowser(base + '/#/' + page);
              }}
              onCompanionRefresh={() => {
                void loadState();
                void refreshPendingLoops();
              }}
              onTopicsSnapshot={setCollabTopics}
            />
          ) : null
        }
        collapse={() => setSidebarCollapsed(c => !c)}
        toggleDark={toggleTheme}
        refresh={() => Promise.all([loadState(), loadRemote(), loadOnboardingStatus(), loadCollabTopics(), refreshPendingLoops(), loadWorkspaceSessions()]).then(() => undefined)}
        search={() => setPaletteOpen(true)} settings={() => setSettingsOpen(true)}
        create={() => setNewWtOpen(true)}
        local={id => { if (id) setSelectedWtId(id); setActiveView('tui'); }}
        manage={() => void openTaskModal('manage')}
        openWeb={page => {
          const base = (stateData?.config.serverUrl || '').trim().replace(/\/+$/, '');
          openInBrowser(base + '/#/' + page);
        }}
        viewQuestion={loop => {
          if (loop.topicId) openInAppTopic(loop.topicId);
          else openInBrowser(buildLoopQuestionURL(stateData?.config.serverUrl, loop));
        }}
        viewResult={i => {
          if (i.collabTopicId) openInAppTopic(i.collabTopicId);
          else openInBrowser(buildDeliveryURL(stateData?.config.serverUrl,{...i, ticketId:i.id}));
        }}
        syncedSessions={syncedSessions}
        currentDeviceId={syncCurrentDeviceId}
        syncingWorkspaces={syncingWorkspaces}
        onSyncWorkspaces={async () => {
          setSyncingWorkspaces(true);
          try {
            const res = await companionApi.pushWorkspaceSessions({ keyWork: true });
            notify(`已同步 ${res.items?.length || 0} 个本机工作区到云端`, 'ok');
            await loadWorkspaceSessions();
          } catch (err) {
            notify(err instanceof Error ? err.message : '同步本机工作区失败', 'err');
          } finally {
            setSyncingWorkspaces(false);
          }
        }}
        onResumeWorkspace={async (item) => {
          setSyncingWorkspaces(true);
          try {
            const res = await companionApi.resumeWorkspaceSession({ syncId: item.id, wake: false });
            await loadState();
            const wtId = res.result?.worktree?.id;
            if (wtId) {
              setSelectedWtId(wtId);
              setActiveView('tui');
            }
            notify(`已拉取「${item.title || item.repoName}」到本机并生成会话交接文件`, 'ok');
          } catch (err) {
            notify(err instanceof Error ? err.message : '拉取跨设备工作区失败', 'err');
          } finally {
            setSyncingWorkspaces(false);
          }
        }}
      />}
      {surface !== 'start' && <div className={home ? 'hidden' : 'flex min-w-0 flex-1'}>
      <Sidebar
        onHome={backHome}
        onOpenSection={openSection}
        onOpenInAppTopic={openInAppTopic}
        collapsed={sidebarCollapsed}
        worktrees={stateData?.worktrees || []}
        selectedWtId={selectedWtId}
        remote={remoteData}
        bgSummary={bgSummary}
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
          void refreshPendingLoops();
        }}
        onOpenPalette={() => setPaletteOpen(true)}
        onManageLoops={() => void openTaskModal('manage')}
        onOpenLoopLink={loop => {
          if (loop?.topicId) openInAppTopic(loop.topicId);
          else openCollabWeb(loop);
        }}
        onOpenDelivery={item => {
          if (item.collabTopicId) {
            openInAppTopic(item.collabTopicId);
            return;
          }
          const url = buildDeliveryURL(stateData?.config?.serverUrl, item);
          if (!url) {
            notify('尚未配置 Webuddy 服务器地址', 'err');
            return;
          }
          if (window.go?.main?.App?.OpenExternalURL) {
            void window.go.main.App.OpenExternalURL(url);
          } else {
            window.open(url, '_blank', 'noopener,noreferrer');
          }
        }}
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
            const runningAgents = selectRunningTerminalSessions(snapshot.sessions, worktree)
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
        onToggleTheme={toggleTheme}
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
          onHome={backHome}
          sidebarCollapsed={sidebarCollapsed}
          drawerOpen={drawerOpen}
          worktree={currentWorktree}
          tools={stateData?.tools || []}
          layoutCount={layoutCount}
          bgSummary={bgSummary}
          onToggleSidebar={() => setSidebarCollapsed(c => !c)}
          onToggleDrawer={() => setDrawerOpen(o => !o)}
          onManageLoops={() => void openTaskModal('manage')}
          onLaunchTUI={launchTUI}
          onWakeDesktop={wakeDesktop}
          onChangeLayout={setLayoutCount}
          syncBusy={syncCandidateBusy}
          onSyncCandidate={() => void handleSyncWorktreeToCanvas()}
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
                bgSummary={bgSummary}
                serverUrl={stateData?.config?.serverUrl}
                retryingSessionId={retryingSessionId}
                failedOutputTails={failedOutputTails}
                onSelectSession={selectSession}
                onInjectSession={sid => materializeKB(sid)}
                onKillSession={async sid => {
                  setTerminalRetention(prev => dismissTerminalSession(prev, sid));
                  setPaneSessionIds(prev => prev.filter(id => id !== sid));
                  delete sessionOutputTailsRef.current[sid];
                  await companionApi.killPTY(sid).catch(() => {});
                  await loadState();
                }}
                onDismissFailedSession={sid => void dismissFailedSession(sid)}
                onRetrySession={sess => void retryFailedSession(sess)}
                onOutputTail={(sid, tail) => {
                  sessionOutputTailsRef.current[sid] = tail;
                }}
                onLaunchTUI={launchTUI}
                onOpenNewWorktree={() => setNewWtOpen(true)}
                onOpenKBDrawer={() => {
                  setDrawerTab('kb');
                  setDrawerOpen(true);
                }}
                onManageLoops={() => void openTaskModal('manage')}
                onOpenInAppTopic={openInAppTopic}
                onOpenInAppCollab={() => openSection('collab')}
                onOpenPalette={() => setPaletteOpen(true)}
                onOpenCollabWeb={openCollabWeb}
                onExitSession={handleSessionExit}
              />
            ) : (
              <TasteGraphView
                report={distillReport}
                loading={distillLoading}
                onScan={loadDistill}
                onAddManual={() => setManualTasteOpen(true)}
                onDistillWorkItem={async workItemId => {
                  try {
                    await companionApi.distillFromWorkItem(workItemId);
                    notify('已从工作项提炼品味原子', 'ok');
                    await loadDistill();
                  } catch (e) {
                    notify((e as Error).message, 'err');
                  }
                }}
                onAction={async (action, atom, opts) => {
                  try {
                    if (action === 'approve' || action === 'dismiss') {
                      await companionApi.saveTasteAtom({
                        ...atom,
                        status: action === 'approve' ? 'approved' : 'dismissed',
                      });
                      notify(action === 'approve' ? '已确认为个人工程品味' : '已忽略', 'ok');
                    } else if (action === 'publish') {
                      await companionApi.publishTasteAtom(
                        atom,
                        currentWorktree?.projectId || atom.projectId || '',
                        { promoteAsRule: opts?.promoteAsRule ?? true },
                      );
                      notify('已同步至 Webuddy 团队共享知识库', 'ok');
                    }
                    await loadDistill();
                    void loadKB({ alsoRefreshCatalog: true });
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
            worktreePath={currentWorktree?.path || ''}
            snippets={kbSnippets}
            selectedKeySet={selectedKeySet}
            summary={kbSummary}
            contextStale={currentKBStale}
            staleDismissed={currentStaleDismissed}
            onDismissStale={() => {
              if (!currentStaleSig) return;
              setKbStaleDismissed(prev => ({ ...prev, [currentScopeKey]: currentStaleSig }));
            }}
            onSyncStale={() => {
              setKbConflict(null);
              void loadKB({ alsoRefreshCatalog: true, restoreFromWritten: true });
              notify('已按工作区原记录核对并更新最新目录；请确认勾选后点击「写入 .webuddy/context.md」同步。', 'info');
            }}
            onClearStale={() => setKbClearOpen(true)}
            lastWritten={currentKBScope.lastWritten}
            kbQuery={kbQuery}
            kbLoading={kbLoading}
            kbWriting={kbWriting}
            kbError={kbError}
            hasWorktree={Boolean(currentWorktree)}
            onChangeKbQuery={q => {
              setKbQuery(q);
              void loadKB({ query: q });
            }}
            onClearQuery={() => {
              setKbQuery('');
              void loadKB({ query: '' });
            }}
            onReloadKB={() => void loadKB({ alsoRefreshCatalog: true })}
            pendingChangedByKey={currentKBScope.pendingChangedByKey}
            onAdoptKbUpdate={key =>
              setKbScopes(prev => {
                const cur = prev[currentScopeKey] ?? emptyKBScope();
                return { ...prev, [currentScopeKey]: adoptKBKeyUpdate(cur, key) };
              })
            }
            onToggleKbSnippet={s =>
              setKbScopes(prev => {
                const cur = prev[currentScopeKey] ?? emptyKBScope();
                return { ...prev, [currentScopeKey]: toggleKBKey(cur, s) };
              })
            }
            onRemoveMissing={() =>
              setKbScopes(prev => {
                const cur = prev[currentScopeKey] ?? emptyKBScope();
                return { ...prev, [currentScopeKey]: removeKBKeys(cur, cur.missingKeys) };
              })
            }
            onRequestClear={() => setKbClearOpen(true)}
            onWriteContext={() => void materializeKB('')}
            onInjectActive={() => {
              const targetSess = sessions.find(s => s.id === activeSessionId);
              if (!targetSess) {
                notify('请先启动至少一个 TUI 会话', 'err');
                return;
              }
              if (targetSess.state === 'exited') {
                notify('当前终端会话已退出，请先点击「重试启动」后再注入', 'err');
                return;
              }
              void materializeKB(targetSess.id);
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

      </div>}

      <CommandPalette
        open={paletteOpen}
        items={home ? paletteItems.filter(item => !['act:inject','act:drawer','act:risk'].includes(item.id)
          && !item.id.startsWith('tui:') && !item.id.startsWith('desk:')) : paletteItems}
        headerBanner={paletteHeaderBanner}
        onClose={() => setPaletteOpen(false)}
      />

      <NewWorktreeModal
        open={newWtOpen}
        repoPaths={stateData?.config.repoPaths}
        remote={remoteData}
        onClose={() => setNewWtOpen(false)}
        onCreate={async (repoPath, branch, baseBranch, projectId, localOnly) => {
          try {
            const res = await companionApi.createWorktree({ repoPath, branch, baseBranch, projectId, localOnly });
            setNewWtOpen(false);
            notify('Worktree 已就绪', 'ok');
            await loadState();
            if (res.worktree?.id) {
              setSelectedWtId(res.worktree.id);
              setActiveView('tui');
            }
          } catch (e) {
            notify((e as Error).message, 'err');
          }
        }}
      />

      {removal && (
        <RemoveWorktreeModal {...removal} busy={removing} onClose={() => setRemoval(null)} onRemove={removeWorktree} />
      )}

      {kbConflict && (
        <ContextConflictModal
          clearMode={kbConflict.clearMode}
          reason={kbConflict.reason}
          message={kbConflict.message}
          existingPreview={kbConflict.existingPreview}
          resolvedPreview={kbConflict.resolvedPreview}
          allowedModes={kbConflict.allowedModes}
          markerCount={kbConflict.markerCount}
          busy={kbWriting}
          onClose={() => setKbConflict(null)}
          onResolve={resMode => {
            void materializeKB(
              kbConflict.injectSessionId,
              resMode,
              kbConflict.clearMode,
              kbConflict.existingSha256 || '',
              kbConflict.existingExists,
              kbConflict,
            );
          }}
        />
      )}

      <ContextClearModal
        open={kbClearOpen}
        busy={kbWriting}
        onClose={() => setKbClearOpen(false)}
        onConfirm={() => void materializeKB('', 'safe', true)}
      />

      <ReusedDaemonQuitModal
        open={reusedQuitOpen}
        mode={reusedQuitMode}
        entry={reusedQuitEntry}
        status={bridgeStatus}
        loops={pendingLoops}
        bgSummary={bgSummary}
        serverUrl={stateData?.config?.serverUrl}
        cancelingTopicId={cancelingTopicId}
        refreshing={reusedQuitRefreshing}
        busy={quitBusy}
        onChangeMode={setReusedQuitMode}
        onRefresh={async () => {
          setReusedQuitRefreshing(true);
          try {
            const [loops, st] = await Promise.all([refreshPendingLoops(), refreshBridgeStatus()]);
            if (loops !== null) setPendingLoops(loops);
            if (st) setBridgeStatus(st);
          } finally {
            setReusedQuitRefreshing(false);
          }
        }}
        onClose={() => setReusedQuitOpen(false)}
        onCancelLoop={async lp => {
          setCancelingTopicId(lp.topicId);
          try {
            const res = await companionApi.cancelCollabLoop(lp.topicId, {
              expectedGuard: lp.guardToken,
              expectedStateVersion: lp.stateVersion,
              expectedLoopId: lp.id,
              expectedRound: lp.round,
              expectedStatus: lp.status,
              expectedQuestionId: lp.questionId ?? '',
            });
            const label = lp.topicTitle || lp.topicId;
            if (res.outcome === 'cancelled' || (res.ok && res.loop?.status === 'cancelled')) {
              pendingFinishedTopicsRef.current = pendingFinishedTopicsRef.current.filter(id => id !== lp.topicId);
              if (pendingFinishedTopicsRef.current.length === 0) setSyncingDelivery(false);
              notify(`已取消本机任务：${label}`, 'ok');
            } else if (res.outcome === 'already_done') {
              notify(`该任务已完成交付，未执行取消：${label}`, 'err');
            } else if (res.outcome === 'already_cancelled') {
              notify(`该任务此前已取消，无需重复操作：${label}`, 'err');
            } else if (res.outcome === 'stale_state') {
              notify('任务进度已变化（已进入新问题或新轮次），未执行取消，已刷新最新状态', 'err');
            } else {
              notify(res.error || '未能取消该任务', 'err');
            }
          } catch (e) {
            if (e instanceof ApiError) {
              const outcome = typeof e.data?.outcome === 'string' ? e.data.outcome : '';
              const label = lp.topicTitle || lp.topicId;
              if (outcome === 'already_done' || e.code === 'loop_already_done') {
                notify(`该任务已完成交付，未执行取消：${label}`, 'err');
              } else if (outcome === 'already_cancelled' || e.code === 'loop_already_cancelled') {
                notify(`该任务此前已取消，无需重复操作：${label}`, 'err');
              } else if (outcome === 'stale_state' || e.code === 'loop_state_changed') {
                notify('任务进度已变化（已进入新问题或新轮次），未执行取消，已刷新最新状态', 'err');
              } else {
                notify(e.message || '取消任务失败', 'err');
              }
            } else {
              notify((e as Error).message, 'err');
            }
          } finally {
            try {
              const [res] = await Promise.all([companionApi.fetchPendingLoops(), refreshBridgeStatus()]);
              setPendingLoops(res.loops || []);
            } catch {
              // ignore refresh error
            }
            setCancelingTopicId('');
          }
        }}
        onOpenCollabWeb={openCollabWeb}
        onConfirmQuitWindow={async () => {
          setQuitBusy(true);
          try {
            const res = await window.go?.main?.App?.RequestQuit?.(false);
            setReusedQuitOpen(false);
            if (res) notify(res.message, res.willQuit ? 'ok' : 'err');
          } finally {
            setQuitBusy(false);
          }
        }}
      />

      <SettingsModal
        open={settingsOpen}
        config={stateData?.config || null}
        tokenConfigured={Boolean(stateData?.tokenConfigured)}
        onboarding={onboardingStatus}
        initialError={settingsInitialError}
        pendingTopicNotice={pendingTopicNotice}
        onClose={() => {
          setSettingsInitialError('');
          setSettingsOpen(false);
        }}
        onJoinInvite={async ({ serverUrl, inviteCode, loginName }) => {
          const res = await onboardingApi.joinWithInviteCode({ serverUrl, inviteCode, loginName });
          setSettingsInitialError('');
          setOnboardingStatus(res.status);
          onboardingStatusRef.current = res.status;
          setRemoteData(null);
          setSettingsOpen(false);
          const who = res.user?.chineseName || res.user?.loginName || '';
          const teamLabel = res.team?.name || res.team?.id || '团队';
          const projCount = Array.isArray(res.projects) ? res.projects.length : 0;
          notify(`已加入「${teamLabel}」${who ? `（${who}）` : ''} · 已加载 ${projCount} 个项目`, 'ok');
          void loadState();
          void loadRemote();
          void loadCollabTopics();
          void loadKB();
          if (res.topicId) {
            void openVerifiedPendingTopicOnce({
              topicId: res.topicId,
              projectId: res.projectId,
              serverUrl: res.serverUrl,
              verified: false,
            });
          } else if (pendingTopicStashRef.current.peek()) {
            void openVerifiedPendingTopicOnce();
          }
          return res;
        }}
        onDisconnect={async () => {
          await onboardingApi.disconnect();
          setRemoteData(null);
          setSettingsInitialError('');
          await Promise.all([loadState(), loadOnboardingStatus()]);
          notify('已退出当前团队连接', 'info');
        }}
        onSave={async body => {
          await companionApi.updateConfig(body);
          setRemoteData(null);
          setSettingsInitialError('');
          setSettingsOpen(false);
          const refreshed = await loadOnboardingStatus();
          notify(refreshed?.teamConnected ? '设置已保存，团队会话保持有效' : '本地执行设置已保存', 'ok');
          void loadState();
          void loadRemote();
          void loadKB();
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
