import { useEffect, useState } from "react";
import { api } from "./api";

const LINK_STORAGE_PREFIX = "webuddy.projectActionLinks.v1:";
const MAX_STORED_LINKS = 80;
const BOOTSTRAP_TTL_MS = 10000;
const ACTIVE_POLL_MS = 4000;
const FOCUS_REFRESH_COOLDOWN_MS = 2000;
const SSE_DEBOUNCE_MS = 180;

const projectStores = new Map();
let bootstrapCache = {
  data: null,
  fetchedAt: 0,
  inFlight: null,
};
let globalListenersBound = false;
let sseDebounceTimers = new Map();

export function normalizeMatchText(value) {
  return String(value || "")
    .trim()
    .toLowerCase()
    .replace(/\s+/g, " ");
}

export function isSopRun(run) {
  if (!run || !run.id) return false;
  if (run.kind === "workspace" || run.workflowId === "conversation-workspace") {
    return false;
  }
  if (run.workflowSnapshot?.collaborationMode === "group") {
    return false;
  }
  return true;
}

export function getRunStatusMeta(run) {
  const raw = String(run?.status || "").toLowerCase();
  if (run?.pauseRequested && (raw === "running" || raw === "queued" || raw === "waiting")) {
    return {
      key: "paused",
      label: "已暂停",
      tone: "warning",
      active: false,
      running: false,
      waiting: false,
    };
  }
  if (raw === "running" || raw === "queued" || raw === "dispatched") {
    return {
      key: raw === "queued" ? "queued" : "running",
      label: raw === "queued" ? "排队中" : "SOP 执行中",
      tone: "running",
      active: true,
      running: true,
      waiting: false,
    };
  }
  if (raw === "waiting" || raw === "waiting_approval") {
    return {
      key: "waiting",
      label: "等待人工确认",
      tone: "warning",
      active: true,
      running: false,
      waiting: true,
    };
  }
  if (raw === "succeeded" || raw === "completed" || raw === "done") {
    return {
      key: "succeeded",
      label: "SOP 已完成",
      tone: "success",
      active: false,
      running: false,
      waiting: false,
    };
  }
  if (raw === "failed" || raw === "error") {
    return {
      key: "failed",
      label: "SOP 执行失败",
      tone: "error",
      active: false,
      running: false,
      waiting: false,
    };
  }
  if (raw === "cancelled" || raw === "canceled") {
    return {
      key: "cancelled",
      label: "SOP 已取消",
      tone: "muted",
      active: false,
      running: false,
      waiting: false,
    };
  }
  return {
    key: raw || "unknown",
    label: raw ? `状态：${raw}` : "已启动",
    tone: "info",
    active: false,
    running: false,
    waiting: false,
  };
}

export function isActiveSopRun(run) {
  return isSopRun(run) && getRunStatusMeta(run).active;
}

export function formatElapsedSeconds(createdAt, nowMs = Date.now()) {
  if (!createdAt) return "";
  const start = Date.parse(createdAt);
  if (!Number.isFinite(start)) return "";
  const sec = Math.max(0, Math.floor((nowMs - start) / 1000));
  if (sec < 60) return `${sec}s`;
  const min = Math.floor(sec / 60);
  const rem = sec % 60;
  if (min < 60) return `${min}m ${rem}s`;
  const hr = Math.floor(min / 60);
  return `${hr}h ${min % 60}m`;
}

function storeKeyFor(projectId) {
  return String(projectId || "").trim() || "__all__";
}

function isDocumentHidden() {
  return typeof document !== "undefined" && Boolean(document.hidden);
}

function readLinkMap(projectId) {
  if (typeof window === "undefined" || !window.localStorage) return {};
  try {
    const raw = window.localStorage.getItem(LINK_STORAGE_PREFIX + storeKeyFor(projectId));
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === "object" ? parsed : {};
  } catch {
    return {};
  }
}

function writeLinkMap(projectId, map) {
  if (typeof window === "undefined" || !window.localStorage) return;
  try {
    const entries = Object.entries(map || {});
    if (entries.length > MAX_STORED_LINKS) {
      entries.sort((a, b) => Number(b[1]?.updatedAt || 0) - Number(a[1]?.updatedAt || 0));
      map = Object.fromEntries(entries.slice(0, MAX_STORED_LINKS));
    }
    window.localStorage.setItem(
      LINK_STORAGE_PREFIX + storeKeyFor(projectId),
      JSON.stringify(map),
    );
  } catch {
    // Ignore storage quota / private mode errors.
  }
}

export function getProjectCardLink(projectId, cardKey) {
  if (!cardKey) return null;
  const map = readLinkMap(projectId);
  return map[cardKey] || null;
}

export function saveProjectCardLink(projectId, cardKey, patch) {
  if (!cardKey || !patch) return;
  const map = readLinkMap(projectId);
  map[cardKey] = {
    ...(map[cardKey] || {}),
    ...patch,
    updatedAt: Date.now(),
  };
  writeLinkMap(projectId, map);
}

export function notifyParentTasksChanged(projectId = "") {
  if (typeof window === "undefined") return;
  try {
    window.dispatchEvent(new CustomEvent("webuddy:tasks-changed", { detail: { projectId } }));
  } catch {
    // ignore
  }
  try {
    if (window.parent && window.parent !== window) {
      window.parent.postMessage(
        { type: "webuddy-tasks-changed", projectId },
        window.location.origin,
      );
    }
  } catch {
    // ignore
  }
}

function getOrCreateEntry(projectId) {
  const key = storeKeyFor(projectId);
  let entry = projectStores.get(key);
  if (!entry) {
    entry = {
      key,
      projectId: String(projectId || "").trim(),
      loaded: false,
      loading: false,
      workflows: [],
      repositories: [],
      issues: [],
      runs: [],
      fetchedAt: 0,
      inFlight: null,
      listeners: new Set(),
      pollTimer: null,
      version: 0,
    };
    projectStores.set(key, entry);
  }
  return entry;
}

function snapshotOf(entry) {
  return {
    projectId: entry.projectId,
    loaded: entry.loaded,
    loading: entry.loading,
    workflows: entry.workflows,
    repositories: entry.repositories,
    issues: entry.issues,
    runs: entry.runs,
    fetchedAt: entry.fetchedAt,
    version: entry.version,
  };
}

function emitEntry(entry) {
  entry.version += 1;
  const snap = snapshotOf(entry);
  entry.listeners.forEach((fn) => {
    try {
      fn(snap);
    } catch {
      // keep store resilient to listener exceptions
    }
  });
}

function clearEntryPoll(entry) {
  if (entry.pollTimer) {
    clearTimeout(entry.pollTimer);
    entry.pollTimer = null;
  }
}

function scheduleEntryPoll(entry) {
  clearEntryPoll(entry);
  if (entry.listeners.size === 0 || isDocumentHidden()) {
    return;
  }
  const hasActive = entry.runs.some(isActiveSopRun);
  if (!hasActive) {
    return;
  }
  entry.pollTimer = setTimeout(() => {
    entry.pollTimer = null;
    if (entry.listeners.size === 0 || isDocumentHidden()) return;
    void refreshProjectActionState(entry.projectId, { includeBootstrap: false });
  }, ACTIVE_POLL_MS);
}

async function fetchBootstrap(force = false) {
  const now = Date.now();
  if (!force && bootstrapCache.data && now - bootstrapCache.fetchedAt < BOOTSTRAP_TTL_MS) {
    return bootstrapCache.data;
  }
  if (bootstrapCache.inFlight) {
    return bootstrapCache.inFlight;
  }
  bootstrapCache.inFlight = Promise.resolve(api("/api/bootstrap"))
    .then((data) => {
      bootstrapCache.data = data || {};
      bootstrapCache.fetchedAt = Date.now();
      return bootstrapCache.data;
    })
    .catch(() => bootstrapCache.data || {})
    .finally(() => {
      bootstrapCache.inFlight = null;
    });
  return bootstrapCache.inFlight;
}

function filterProjectWorkflows(allWfs, projectId) {
  return (Array.isArray(allWfs) ? allWfs : []).filter(
    (w) =>
      w &&
      (w.status === "published" || !w.status) &&
      (w.generic || w.shared || !projectId || w.projectId === projectId),
  );
}

function filterProjectRepositories(allRepos, projectId) {
  const list = Array.isArray(allRepos) ? allRepos : [];
  if (!projectId) return list;
  return list.filter((r) => r && r.projectId === projectId);
}

function normalizeIssuesResponse(res, projectId) {
  const list = Array.isArray(res)
    ? res
    : Array.isArray(res?.items)
      ? res.items
      : [];
  if (!projectId) return list.filter(Boolean);
  return list.filter((it) => it && (!it.projectId || it.projectId === projectId));
}

function normalizeRunsResponse(res, projectId, issues) {
  const list = Array.isArray(res)
    ? res
    : Array.isArray(res?.runs)
      ? res.runs
      : [];
  const issueIds = new Set((issues || []).map((it) => it?.id).filter(Boolean));
  return list
    .filter((r) => {
      if (!isSopRun(r)) return false;
      if (!projectId) return true;
      const runPid = String(
        r.projectId ||
          r.executionContext?.projectId ||
          r.workflowSnapshot?.projectId ||
          "",
      ).trim();
      if (runPid) return runPid === projectId;
      const linkedIssueId = String(r.executionContext?.issueId || "").trim();
      return Boolean(linkedIssueId && issueIds.has(linkedIssueId));
    })
    .sort((a, b) => {
      const ta = Date.parse(a?.createdAt || a?.updatedAt || 0) || 0;
      const tb = Date.parse(b?.createdAt || b?.updatedAt || 0) || 0;
      return tb - ta;
    });
}

export function refreshProjectActionState(
  projectId,
  { includeBootstrap = false, forceBootstrap = false } = {},
) {
  const entry = getOrCreateEntry(projectId);
  if (entry.inFlight) {
    return entry.inFlight;
  }
  const pid = entry.projectId;
  const needBootstrap = includeBootstrap || forceBootstrap || !entry.loaded || !bootstrapCache.data;
  entry.loading = true;
  if (!entry.loaded) {
    emitEntry(entry);
  }
  const issueUrl = pid
    ? `/api/issues?projectId=${encodeURIComponent(pid)}`
    : "/api/issues";
  const runsUrl = pid
    ? `/api/runs?projectId=${encodeURIComponent(pid)}`
    : "/api/runs";

  entry.inFlight = Promise.all([
    needBootstrap ? fetchBootstrap(forceBootstrap) : Promise.resolve(bootstrapCache.data),
    Promise.resolve(api(issueUrl)).catch(() => null),
    Promise.resolve(api(runsUrl)).catch(() => null),
  ])
    .then(([boot, issuesRes, runsRes]) => {
      if (boot && typeof boot === "object") {
        entry.workflows = filterProjectWorkflows(boot.workflows, pid);
        entry.repositories = filterProjectRepositories(boot.repositories, pid);
      }
      if (issuesRes !== null) {
        entry.issues = normalizeIssuesResponse(issuesRes, pid);
      }
      if (runsRes !== null) {
        entry.runs = normalizeRunsResponse(runsRes, pid, entry.issues);
      }
      entry.loaded = true;
      entry.loading = false;
      entry.fetchedAt = Date.now();
      emitEntry(entry);
      scheduleEntryPoll(entry);
      return snapshotOf(entry);
    })
    .catch(() => {
      entry.loaded = true;
      entry.loading = false;
      emitEntry(entry);
      scheduleEntryPoll(entry);
      return snapshotOf(entry);
    })
    .finally(() => {
      entry.inFlight = null;
    });

  return entry.inFlight;
}

function scheduleDebouncedProjectRefresh(projectId, opts = {}) {
  const key = storeKeyFor(projectId);
  if (sseDebounceTimers.has(key)) {
    clearTimeout(sseDebounceTimers.get(key));
  }
  const timer = setTimeout(() => {
    sseDebounceTimers.delete(key);
    if (isDocumentHidden()) return;
    if (key === "__all__") {
      projectStores.forEach((entry) => {
        if (entry.listeners.size > 0) {
          void refreshProjectActionState(entry.projectId, opts);
        }
      });
      return;
    }
    const entry = projectStores.get(key);
    if (entry && entry.listeners.size > 0) {
      void refreshProjectActionState(entry.projectId, opts);
    }
  }, SSE_DEBOUNCE_MS);
  sseDebounceTimers.set(key, timer);
}

function handleHostMessage(ev) {
  if (typeof window === "undefined") return;
  if (ev.origin && ev.origin !== window.location.origin) return;
  if (ev.data?.type !== "webuddy-sse-event") return;
  const event = ev.data?.event || {};
  const kind = String(event.type || "");
  if (
    kind !== "run_changed" &&
    kind !== "issue_changed" &&
    kind !== "approval_changed" &&
    kind !== "workflow_changed"
  ) {
    return;
  }
  const pid = String(event.projectId || "").trim();
  const forceBootstrap = kind === "workflow_changed";
  if (pid) {
    scheduleDebouncedProjectRefresh(pid, { includeBootstrap: forceBootstrap, forceBootstrap });
  } else {
    scheduleDebouncedProjectRefresh("", { includeBootstrap: forceBootstrap, forceBootstrap });
  }
}

function handleVisibilityChange() {
  if (isDocumentHidden()) {
    projectStores.forEach((entry) => clearEntryPoll(entry));
    return;
  }
  projectStores.forEach((entry) => {
    if (entry.listeners.size > 0) {
      void refreshProjectActionState(entry.projectId, { includeBootstrap: false });
    }
  });
}

function handleWindowFocus() {
  if (isDocumentHidden()) return;
  const now = Date.now();
  projectStores.forEach((entry) => {
    if (entry.listeners.size > 0 && now - entry.fetchedAt >= FOCUS_REFRESH_COOLDOWN_MS) {
      void refreshProjectActionState(entry.projectId, { includeBootstrap: false });
    }
  });
}

function handleCustomSyncEvent(ev) {
  const pid = String(ev?.detail?.projectId || "").trim();
  const forceBootstrap = Boolean(ev?.detail?.forceBootstrap);
  if (pid) {
    const entry = projectStores.get(storeKeyFor(pid));
    if (entry && entry.listeners.size > 0) {
      void refreshProjectActionState(pid, { includeBootstrap: forceBootstrap, forceBootstrap });
    }
    return;
  }
  projectStores.forEach((entry) => {
    if (entry.listeners.size > 0) {
      void refreshProjectActionState(entry.projectId, { includeBootstrap: forceBootstrap, forceBootstrap });
    }
  });
}

function ensureGlobalListeners() {
  if (globalListenersBound || typeof window === "undefined") return;
  globalListenersBound = true;
  window.addEventListener("message", handleHostMessage);
  window.addEventListener("focus", handleWindowFocus);
  window.addEventListener("webuddy:project-sync", handleCustomSyncEvent);
  if (typeof document !== "undefined" && document.addEventListener) {
    document.addEventListener("visibilitychange", handleVisibilityChange);
  }
}

export function recordProjectIssue(projectId, issue, cardKey = "") {
  if (!issue || !issue.id) return;
  const pid = String(projectId || issue.projectId || "").trim();
  if (cardKey) {
    saveProjectCardLink(pid, cardKey, { issueId: issue.id });
  }
  const entry = getOrCreateEntry(pid);
  const idx = entry.issues.findIndex((it) => it && it.id === issue.id);
  if (idx >= 0) {
    entry.issues = entry.issues.map((it, i) => (i === idx ? { ...it, ...issue } : it));
  } else {
    entry.issues = [issue, ...entry.issues];
  }
  entry.loaded = true;
  entry.fetchedAt = Date.now();
  emitEntry(entry);
  notifyParentTasksChanged(pid);
}

export function recordProjectRun(projectId, runLike, cardKey = "", issueId = "") {
  const runId = String(runLike?.id || runLike?.runId || "").trim();
  if (!runId) return;
  const pid = String(projectId || runLike?.projectId || runLike?.executionContext?.projectId || "").trim();
  const normalizedRun = {
    ...(runLike?.run && typeof runLike.run === "object" ? runLike.run : runLike),
    id: runId,
    status: runLike?.run?.status || runLike?.status || "running",
    workflowId: runLike?.run?.workflowId || runLike?.workflowId || "",
    createdAt: runLike?.run?.createdAt || runLike?.createdAt || new Date().toISOString(),
    executionContext: {
      ...(runLike?.run?.executionContext || runLike?.executionContext || {}),
      projectId: pid || runLike?.executionContext?.projectId || "",
      issueId: issueId || runLike?.issueId || runLike?.executionContext?.issueId || "",
      taskId: runLike?.runId && runLike?.id && runLike.id !== runId
        ? runLike.id
        : (runLike?.executionContext?.taskId || ""),
    },
  };
  if (cardKey) {
    saveProjectCardLink(pid, cardKey, {
      runId,
      ...(issueId ? { issueId } : {}),
    });
  }
  const entry = getOrCreateEntry(pid);
  if (issueId && normalizedRun.executionContext.taskId) {
    entry.issues = entry.issues.map((it) =>
      it && it.id === issueId
        ? { ...it, latestTaskId: normalizedRun.executionContext.taskId }
        : it,
    );
  }
  const idx = entry.runs.findIndex((r) => r && r.id === runId);
  if (idx >= 0) {
    entry.runs = entry.runs.map((r, i) => (i === idx ? { ...r, ...normalizedRun } : r));
  } else {
    entry.runs = [normalizedRun, ...entry.runs];
  }
  entry.loaded = true;
  entry.fetchedAt = Date.now();
  emitEntry(entry);
  scheduleEntryPoll(entry);
  notifyParentTasksChanged(pid);
  // Follow up with authoritative refresh to pick up full snapshot & workflow name.
  scheduleDebouncedProjectRefresh(pid, { includeBootstrap: false });
}

export function recordProjectWorkflow(projectId, workflow, cardKey = "") {
  if (!workflow || !workflow.id) return;
  const pid = String(projectId || workflow.projectId || "").trim();
  if (cardKey) {
    saveProjectCardLink(pid, cardKey, { workflowId: workflow.id });
  }
  if (bootstrapCache.data && Array.isArray(bootstrapCache.data.workflows)) {
    const exists = bootstrapCache.data.workflows.some((w) => w && w.id === workflow.id);
    if (!exists) {
      bootstrapCache.data = {
        ...bootstrapCache.data,
        workflows: [workflow, ...bootstrapCache.data.workflows],
      };
    }
  }
  const entry = getOrCreateEntry(pid);
  const idx = entry.workflows.findIndex((w) => w && w.id === workflow.id);
  if (idx >= 0) {
    entry.workflows = entry.workflows.map((w, i) => (i === idx ? { ...w, ...workflow } : w));
  } else {
    entry.workflows = [workflow, ...entry.workflows];
  }
  entry.loaded = true;
  entry.fetchedAt = Date.now();
  emitEntry(entry);
}

export function useProjectActionState(projectId) {
  const pid = String(projectId || "").trim();
  const [snap, setSnap] = useState(() => snapshotOf(getOrCreateEntry(pid)));

  useEffect(() => {
    ensureGlobalListeners();
    const entry = getOrCreateEntry(pid);
    const onUpdate = (nextSnap) => setSnap(nextSnap);
    entry.listeners.add(onUpdate);
    setSnap(snapshotOf(entry));

    const stale = !entry.loaded || Date.now() - entry.fetchedAt > 5000;
    if (stale) {
      void refreshProjectActionState(pid, { includeBootstrap: !entry.loaded });
    } else {
      scheduleEntryPoll(entry);
    }

    return () => {
      entry.listeners.delete(onUpdate);
      if (entry.listeners.size === 0) {
        clearEntryPoll(entry);
      }
    };
  }, [pid]);

  return snap;
}

export function findSyncedIssueState(
  state,
  { spec = null, currentTitle = "", workflowId = "", link = null } = {},
) {
  const issues = Array.isArray(state?.issues) ? state.issues : [];
  const runs = Array.isArray(state?.runs) ? state.runs : [];

  let matchedIssue = null;
  const specIssueId = String(spec?.issueId || "").trim();
  if (specIssueId) {
    matchedIssue = issues.find((it) => it && it.id === specIssueId) || null;
  }
  if (!matchedIssue && link?.issueId) {
    matchedIssue = issues.find((it) => it && it.id === link.issueId) || null;
  }
  if (!matchedIssue) {
    const candidateTitles = [
      normalizeMatchText(spec?.title),
      normalizeMatchText(currentTitle),
    ].filter(Boolean);
    if (candidateTitles.length > 0) {
      const matching = issues.filter((it) => {
        const t = normalizeMatchText(it?.title);
        return t && candidateTitles.includes(t);
      });
      if (matching.length > 0) {
        matching.sort((a, b) => {
          const aCancelled = String(a?.status || "").toLowerCase() === "cancelled" ? 1 : 0;
          const bCancelled = String(b?.status || "").toLowerCase() === "cancelled" ? 1 : 0;
          if (aCancelled !== bCancelled) return aCancelled - bCancelled;
          const ta = Date.parse(a?.updatedAt || a?.createdAt || 0) || 0;
          const tb = Date.parse(b?.updatedAt || b?.createdAt || 0) || 0;
          return tb - ta;
        });
        matchedIssue = matching[0];
      }
    }
  }

  let matchedRun = null;
  if (link?.runId) {
    matchedRun = runs.find((r) => r && r.id === link.runId) || null;
  }
  if (!matchedRun && matchedIssue) {
    matchedRun =
      runs.find((r) => r && r.executionContext?.issueId === matchedIssue.id) ||
      null;
    if (!matchedRun && matchedIssue.latestTaskId) {
      matchedRun =
        runs.find(
          (r) => r && r.executionContext?.taskId === matchedIssue.latestTaskId,
        ) || null;
    }
  }
  if (!matchedRun) {
    const normTitle = normalizeMatchText(spec?.title || currentTitle);
    if (normTitle.length >= 4) {
      matchedRun =
        runs.find((r) => {
          const normInput = normalizeMatchText(r?.input);
          if (!normInput || !normInput.includes(normTitle)) return false;
          if (workflowId && r.workflowId && r.workflowId !== workflowId) {
            return isActiveSopRun(r);
          }
          return true;
        }) || null;
    }
  }

  const activeRuns = runs.filter(isActiveSopRun);
  const activeProjectRun =
    (workflowId && activeRuns.find((r) => r.workflowId === workflowId)) ||
    activeRuns[0] ||
    null;

  return {
    issue: matchedIssue,
    run: matchedRun,
    activeProjectRun,
  };
}

export function findSyncedSopState(
  state,
  { spec = null, mode = "create", name = "", selectedSopId = "", runInput = "", link = null } = {},
) {
  const workflows = Array.isArray(state?.workflows) ? state.workflows : [];
  const runs = Array.isArray(state?.runs) ? state.runs : [];

  let matchedWorkflow = null;
  if (link?.workflowId) {
    matchedWorkflow = workflows.find((w) => w && w.id === link.workflowId) || null;
  }
  if (!matchedWorkflow && mode === "create") {
    const candidateNames = [
      normalizeMatchText(spec?.name || spec?.title),
      normalizeMatchText(name),
    ].filter(Boolean);
    if (candidateNames.length > 0) {
      const candidates = workflows.filter((w) =>
        candidateNames.includes(normalizeMatchText(w?.name)),
      );
      if (candidates.length > 0) {
        matchedWorkflow =
          candidates.find((w) => w.projectId && w.projectId === state?.projectId) ||
          candidates[0];
      }
    }
  }

  const targetWfId = matchedWorkflow?.id || selectedSopId || spec?.sopId || "";
  let matchedRun = null;
  if (link?.runId) {
    matchedRun = runs.find((r) => r && r.id === link.runId) || null;
  }
  if (!matchedRun && targetWfId) {
    const normInput = normalizeMatchText(spec?.input || runInput);
    if (normInput.length >= 4) {
      matchedRun =
        runs.find((r) => {
          if (r.workflowId !== targetWfId) return false;
          const ri = normalizeMatchText(r.input);
          return Boolean(ri && (ri === normInput || ri.includes(normInput)));
        }) || null;
    }
    if (!matchedRun && mode === "run") {
      matchedRun =
        runs.find((r) => r.workflowId === targetWfId && isActiveSopRun(r)) || null;
    }
  }

  const activeRuns = runs.filter(isActiveSopRun);
  const activeProjectRun =
    (targetWfId && activeRuns.find((r) => r.workflowId === targetWfId)) ||
    activeRuns[0] ||
    null;

  return {
    workflow: matchedWorkflow,
    run: matchedRun,
    activeProjectRun,
  };
}

export function resetProjectActionSyncForTests() {
  projectStores.forEach((entry) => clearEntryPoll(entry));
  projectStores.clear();
  sseDebounceTimers.forEach((timer) => clearTimeout(timer));
  sseDebounceTimers.clear();
  bootstrapCache = { data: null, fetchedAt: 0, inFlight: null };
  if (globalListenersBound && typeof window !== "undefined") {
    window.removeEventListener("message", handleHostMessage);
    window.removeEventListener("focus", handleWindowFocus);
    window.removeEventListener("webuddy:project-sync", handleCustomSyncEvent);
    if (typeof document !== "undefined" && document.removeEventListener) {
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    }
  }
  globalListenersBound = false;
}
