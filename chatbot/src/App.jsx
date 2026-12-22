import React, {
  Suspense,
  lazy,
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useChat } from "./useChat";
import NativeApprovalPanel from "./NativeApprovalPanel";
import { AgentBrowserLinks } from "./agent-browser-links.js";
import ActivityTrace, { ReplyTimeline } from "./ActivityTrace";
import MessageInfo from "./MessageInfo";
import MessageHistory from "./MessageHistory";
import GenerationDiagnostics from "./GenerationDiagnostics";
import { fullTime, messageSentAt, messageTimeLabel } from "./message-info.js";
import {
  activityForReply,
  finalReply,
  generationStored,
  hasTextSegments,
  streamingAnswerOpen,
} from "./activity";
import {
  api,
  attachmentURL,
  parseReply,
  collectArtifacts,
  visibleText,
  elapsedSeconds,
  formatElapsed,
  confirmationCaption,
  isProposalTimeout,
  canChatInProject,
  projectPickerOptions,
} from "./api";
import {
  RichContent,
  CopyButton,
  Attachment,
  ArtifactPreview,
  ImageLightbox,
} from "./RichContent";
import { DraftCard } from "./SidePanel";
const ArtifactPanel = lazy(() => import("./ArtifactPanel"));
import { useWorkspaceChanges } from "./useWorkspaceChanges";
import { localId } from "./local-id.js";
import RunAlerts from "./RunAlerts";
import { runProblems, useConversationRuns } from "./runs.js";
import { reconcileOperation, visibleSidebarArtifact } from "./platform.js";
import { isGeneratedArtifact, shouldRevealArtifactPanel } from "./artifact-autoreveal.js";
import { IconButton, Dialog, Menu, SelectMenu, CredentialAction } from "./ui";
import { CLIInstallAction } from "./cli-install.jsx";
import { openCredentialSettings } from "./credentials";
import { groupSessionHistory, scheduledSession, sessionProjectName } from "./session-history.js";
import { runSessionState, sessionReplyStatus, sessionTooltip, sidebarReplyStatus } from "./session-status.js";
import { unreadReply, useReadReplies } from "./session-unread.js";
import MentionPicker from "./MentionPicker";
import Participants, { Avatar, authorFor } from "./Participants";
import { CreateGroupModal, GroupCollabModal, SplitTopicModal, ChildBranchesStrip, hasAIMention } from "./GroupCollab";
import { sessionPath as groupSessionPath, write as writeJSON } from "./api";
import IssueContext from "./IssueContext";
import { mentionAt, insertMention } from "./mentions.js";
import { elementTitle } from "./element-context.js";
import HarnessIcon from "./HarnessIcon";
import QueuedMessages from "./QueuedMessages";
import "./message-queue.css";
import ConversationStatusIcon from "./ConversationStatusIcon";
import { SidebarSection } from "./SidebarPreview";
import {
  splitSidebarSections,
  PROJECT_PREVIEW_LIMIT,
  previewSessions,
} from "./session-sections.js";
import { useLocalConversations } from "./useLocalConversations.js";
import SessionContextMenu from "./SessionContextMenu";
import { usePanelPresence } from "./usePanelPresence";
import HomeWelcome from "./HomeWelcome";
import HomeHandoffBar from "./HomeHandoffBar";
import ModelPicker from "./ModelPicker";
import ModelProviderIcon, { hasProviderLogo } from "./ModelProviderIcon";
import PermissionPicker, { normalizeApprovalMode } from "./PermissionPicker";
import { useComposerOptions } from "./composer-preferences.js";
import { EXECUTORS, conversationEngine, engineBrand } from "./engines.js";
import { effortOptions } from "./effort.js";
const QuickAccessWizard = lazy(() => import("./QuickAccessWizard"));
import HarnessSelect from "./HarnessSelect";
import SandboxPicker from "./SandboxPicker";
import ExecutionMachinePicker from "./ExecutionMachinePicker";
import { shouldRevealTitle, titleRevealTiming } from "./title-reveal.js";
import {
  THEME_KEY,
  readThemePreference,
  resolveTheme,
  writeThemePreference,
} from "./theme.js";

const THEME_OPTIONS = [
  { value: "light", label: "浅色" },
  { value: "dark", label: "深色" },
  { value: "system", label: "跟随系统" },
];
const environmentVisibilityKey = "agentflow.native-chat.environmentVisibility.v1";
const sessionApprovalScope = ({ id, projectId }) => `approval.session:${JSON.stringify([id, projectId || ""])}`;
const draftApprovalScope = (slot, projectId) =>
  slot.startsWith("issue:") ? `approval.${JSON.stringify([slot, projectId])}` : `approval.${slot}`;
const draftSnapshot = ({ text, attachments, references }) => JSON.stringify({ text, attachments, references });
const sidebarWidthKey = "agentflow.sidebarWidth";
const sidebarLayoutKey = "agentflow.sidebarLayoutVersion";
const sidebarLayoutVersion = "grasp-reference-v3";
function sidebarViewport() {
  try {
    // The workbench and settings share the host's desktop breakpoint.
    window.parent.matchMedia("(min-width:1001px)");
    return window.parent;
  } catch {
    return window;
  }
}
function readSidebarWidth() {
  // Also migrate standalone workbench loads, before the first React render.
  if (localStorage.getItem(sidebarLayoutKey) !== sidebarLayoutVersion) {
    localStorage.removeItem(sidebarWidthKey);
    localStorage.setItem(sidebarLayoutKey, sidebarLayoutVersion);
  }
  const saved = Number(localStorage.getItem(sidebarWidthKey));
  return sidebarViewport().matchMedia("(min-width:1001px)").matches && saved
    ? Math.round(Math.min(420, Math.max(220, saved)))
    : 304;
}
function useTitleReveal(sessionId, title, revealId) {
  const lastRevealedId = useRef(null);
  const [reveal, setReveal] = useState(null);
  // A layout effect swaps in the per-character spans before the first paint,
  // so the new title never flashes as plain text first.
  useLayoutEffect(() => {
    const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;
    const play = shouldRevealTitle({
      sessionId,
      revealId,
      lastRevealedId: lastRevealedId.current,
      reducedMotion,
    });
    // Leaving for the home page means the next arrival is a fresh opening.
    lastRevealedId.current = sessionId || null;
    if (!play) return;
    const timing = titleRevealTiming(title);
    setReveal({ id: sessionId, title, timing });
    const timer = setTimeout(() => setReveal(null), timing.total + 30);
    return () => {
      clearTimeout(timer);
      setReveal(null);
    };
  }, [sessionId, title, revealId]);
  return reveal && reveal.id === sessionId && reveal.title === title
    ? reveal.timing
    : null;
}

const homeStarters = [
  {
    id: "quick-access",
    icon: "sparkles",
    tone: "blue",
    title: "快速接入",
    description: "提供最低限度的鉴权与仓库，用默认角色与 SOP 立即开始。",
    steps: ["鉴权", "仓库", "默认 SOP"],
  },
  // New users asked how to hook up a test environment and how roles and SOPs
  // work; these two cards start a guided conversation instead of dropping them
  // on a settings page.
  {
    id: "environment",
    icon: "terminal",
    tone: "violet",
    title: "接入测试环境",
    description: "助手先查执行机器、镜像和沙箱，再按缺口一步步带你配好。",
    steps: ["执行机器", "镜像", "沙箱"],
    prompt:
      "带我一步步接入测试环境：先查看当前项目已有的执行机器、容器镜像、环境脚本和沙箱，告诉我还缺什么、按什么顺序配、每一步在哪里操作；能由你提交的配置，直接起草出来给我。",
  },
  {
    id: "sop",
    icon: "workflow",
    tone: "green",
    title: "选用 SOP 与角色",
    description: "了解产品、前端、后端三套交付 SOP 和其中的角色，按需求推荐一套。",
    steps: ["产品", "前端", "后端"],
    prompt:
      "我准备写需求了。平台内置的产品、前端、后端交付 SOP 分别适合什么场景、好在哪里、里面有哪些角色？请结合当前项目推荐一套，并告诉我怎么绑定和派发第一条需求。我的需求是：",
  },
];

const readJSON = (key, fallback) => {
  try {
    return JSON.parse(localStorage.getItem(key)) ?? fallback;
  } catch {
    return fallback;
  }
};
function MessageTime({ messages, index }) {
  const date = messageSentAt(messages, index);
  if (!date) return null;
  return (
    <time
      className="message-time"
      dateTime={date.toISOString()}
      title={fullTime(date)}
    >
      {messageTimeLabel(date)}
    </time>
  );
}
function copiedReply(message, generation, live) {
  const steps = activityForReply(message, generation, live);
  const text = parseReply(message).message;
  return hasTextSegments(steps) ? finalReply(text, steps) : text;
}
function ReplyHeading({ message, steps }) {
  return (
    <div className="reply-heading">
      <ActivityTrace
        steps={steps}
        startedAt={message.startedAt}
        finishedAt={message.createdAt}
        interrupted={!!message.unfinished}
      />
    </div>
  );
}
const AssistantTurn = memo(function AssistantTurn({ message, steps, assets, projectId, sessionId, local, readOnly, onCLIInstall }) {
  const reply = parseReply(message);
  const answer = hasTextSegments(steps)
    ? finalReply(reply.message, steps)
    : message;
  return (
    <>
      {hasTextSegments(steps) ? (
        <ReplyTimeline
          steps={steps}
          startedAt={message.startedAt}
          finishedAt={message.createdAt}
        />
      ) : (
        <ReplyHeading message={message} steps={steps} />
      )}
      <div className="message-body">
        <RichContent message={answer} assets={assets} projectId={projectId} />
      </div>
      {message.failure && message.generationId && !local ? (
        <GenerationDiagnostics sessionId={sessionId} generationId={message.generationId} failure={message.failure} onCLIInstall={onCLIInstall} readOnly={readOnly} />
      ) : message.unfinished ? (
        <p className="reply-stopped">本轮未完成 · {message.unfinished}</p>
      ) : reply.stopped ? (
        <p className="reply-stopped">已停止，以上是停止前的内容。</p>
      ) : null}
    </>
  );
});
function LiveMessage({ live, generation, projectId = "", finished = false, local = false, readOnly = false }) {
  const steps = live.activity || [];
  const textual = hasTextSegments(steps);
  // A streamed paragraph followed by tool calls stays in the process above;
  // only the paragraph still being written shows as the answer.
  const answer =
    live.draftMessage ||
    (textual
      ? finished || streamingAnswerOpen(steps)
        ? finalReply(live.answer, steps)
        : ""
      : live.answer);
  return (
    <div
      className={`message assistant ${finished ? "interrupted" : "live"}`}
      aria-live="polite"
    >
      {textual ? (
        <ReplyTimeline
          steps={steps}
          startedAt={generation?.startedAt}
          finishedAt={generation?.updatedAt}
          live={!finished}
          interrupted={finished}
        />
      ) : (
        <div className="reply-heading">
          <ActivityTrace
            steps={steps}
            startedAt={generation?.startedAt}
            finishedAt={generation?.updatedAt}
            live={!finished}
            interrupted={finished}
          />
        </div>
      )}
      {answer ? <RichContent message={answer} projectId={projectId} /> : null}
      {!finished && !local && !readOnly && generation?.id ? <GenerationDiagnostics sessionId={generation.sessionId} generationId={generation.id} compact /> : null}
      {finished ? (
        <p className="reply-stopped">
          {generation?.status === "failed" && generation?.error
            ? generation.error
            : "已停止，以上是停止前的内容。"}
        </p>
      ) : null}
    </div>
  );
}

function readIssueMention() {
  const params = new URLSearchParams(location.search);
  const issueId = params.get("mentionIssue") || "";
  return issueId ? { issueId, projectId: params.get("projectId") || "" } : null;
}

export default function App() {
  const realChat = useChat();
  const chat = useLocalConversations(realChat);
  const sessionTitle = chat.session?.displayTitle || chat.session?.title || "新对话";
  const titleReveal = useTitleReveal(
    chat.session?.id,
    sessionTitle,
    chat.revealId,
  );
  const [sidebar, setSidebar] = useState(
      () =>
        sidebarViewport().matchMedia("(min-width:1001px)").matches &&
        window.innerWidth >= 850,
    );
  const [panel, setPanel] = useState(false),
    [panelView, setPanelView] = useState("artifacts"),
    [artifactUnread, setArtifactUnread] = useState(0),
    [sidebarWidth, setSidebarWidth] = useState(readSidebarWidth),
    [selectedArtifact, setSelectedArtifact] = useState(null),
    [menu, setMenu] = useState(null),
    [sessionContext, setSessionContext] = useState(null),
    [dialog, setDialog] = useState(null),
    [issueContextOpen, setIssueContextOpen] = useState(false),
    [query, setQuery] = useState(""),
    [searchIdx, setSearchIdx] = useState(0),
    [archived, setArchived] = useState(false),
    [mineOnly, setMineOnly] = useState(false),
    [collapsedProjects, setCollapsedProjects] = useState({}),
    [expandedProjects, setExpandedProjects] = useState({}),
    [pinnedOpen, setPinnedOpen] = useState(true),
    [pins, setPins] = useState({}),
    [text, setText] = useState(""),
    [attachments, setAttachments] = useState([]),
    [pendingAttachments, setPendingAttachments] = useState([]),
    [imagePreview, setImagePreview] = useState(null),
    [references, setReferences] = useState([]),
    [issueMention, setIssueMention] = useState(readIssueMention),
    [issueDraft, setIssueDraft] = useState(readIssueMention),
    [mention, setMention] = useState(null),
    [repositorySelections, setRepositorySelections] = useState({}),
    [uploading, setUploading] = useState(false),
    [runsRefresh, setRunsRefresh] = useState(0),
    [quickAccessOpen, setQuickAccessOpen] = useState(
      () => new URLSearchParams(location.search).get("quickAccess") === "1",
    ),
    [pendingSkillPrompt, setPendingSkillPrompt] = useState(() => {
      try {
        const raw = sessionStorage.getItem("webuddy.pendingSkillPrompt") || "";
        if (raw) sessionStorage.removeItem("webuddy.pendingSkillPrompt");
        return raw;
      } catch {
        return "";
      }
    }),
    [theme, setTheme] = useState(() => readThemePreference(localStorage)),
    [environmentVisibility, setEnvironmentVisibility] = useState(() => readJSON(environmentVisibilityKey, {}));
  const environmentPreferenceOwner = String(chat.user?.id || "guest");
  const showEnvironmentPicker = environmentVisibility[environmentPreferenceOwner] === true;
  function changeEnvironmentVisibility(visible) {
    const next = { ...readJSON(environmentVisibilityKey, {}), [environmentPreferenceOwner]: visible };
    setEnvironmentVisibility(next);
    try { localStorage.setItem(environmentVisibilityKey, JSON.stringify(next)); } catch {}
  }
  function startNewChat() {
    setIssueDraft(null);
    setIssueMention(null);
    chat.newChat();
  }
  const [groupModalOpen, setGroupModalOpen] = useState(false);
  const [createGroupOpen, setCreateGroupOpen] = useState(false);
  const [splitTarget, setSplitTarget] = useState(null);
  const [noteSending, setNoteSending] = useState(false);
  const collabInbox = chat.local ? null : (chat.collabInbox || null);
  const [collabActionBusy, setCollabActionBusy] = useState("");
  const [collabActionErrors, setCollabActionErrors] = useState({});
  const [handoffForceOpen, setHandoffForceOpen] = useState(false);
  const [handoffDismissedText, setHandoffDismissedText] = useState("");
  const homeActionReqIds = useRef(new Map());
  const nextHomeReqId = (key) => {
    const existing = homeActionReqIds.current.get(key);
    if (existing) return existing;
    const id = `hm_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 8)}`;
    homeActionReqIds.current.set(key, id);
    return id;
  };
  const clearHomeReqId = (key) => {
    homeActionReqIds.current.delete(key);
  };
  const clearCollabCardError = (topicId) => {
    setCollabActionErrors((prev) => {
      if (!prev[topicId]) return prev;
      const next = { ...prev };
      delete next[topicId];
      return next;
    });
  };
  const setCollabCardError = (topicId, msg) => {
    setCollabActionErrors((prev) => ({ ...prev, [topicId]: msg }));
  };
  const handleHomeAcceptTakeover = async (item, deviceId = "") => {
    if (!item?.topicId || collabActionBusy) return;
    const reqKey = `takeover:${item.topicId}:${deviceId || ""}`;
    setCollabActionBusy(item.topicId);
    clearCollabCardError(item.topicId);
    try {
      const payload = {
        requestId: nextHomeReqId(reqKey),
      };
      if (deviceId) payload.deviceId = deviceId;
      if (item.topicUpdatedAt) payload.expectedUpdatedAt = item.topicUpdatedAt;
      if (Number(item.contextVersion || 0) > 0) payload.expectedContextVersion = Number(item.contextVersion);
      await writeJSON(`/api/collab/topics/${encodeURIComponent(item.topicId)}/accept-takeover`, payload);
      clearHomeReqId(reqKey);
      try {
        fetch("http://127.0.0.1:17390/api/collab/commands/poll", {
          method: "POST",
          credentials: "omit",
          redirect: "error",
          signal: typeof AbortSignal !== "undefined" && AbortSignal.timeout ? AbortSignal.timeout(1500) : undefined,
        }).catch(() => null);
      } catch {}
      await chat.refreshCollabInbox?.();
    } catch (err) {
      setCollabCardError(item.topicId, err?.message || "接手失败，请重试");
      await chat.refreshCollabInbox?.();
    } finally {
      setCollabActionBusy("");
    }
  };
  const handleHomeApproveReview = async (item, note = "") => {
    if (!item?.topicId || !item?.candidateId || collabActionBusy) return false;
    const reqKey = `review:${item.topicId}:${item.candidateId}:approved`;
    setCollabActionBusy(item.topicId);
    clearCollabCardError(item.topicId);
    try {
      await writeJSON(`/api/collab/topics/${encodeURIComponent(item.topicId)}/reviews`, {
        requestId: nextHomeReqId(reqKey),
        candidateId: item.candidateId,
        decision: "approved",
        note: String(note || "").trim(),
        expectedContextVersion: Number(item.contextVersion || 0),
        expectedDecisionRevision: Number(item.decisionRevision || 0),
        expectedRound: Number(item.round || 0),
      });
      clearHomeReqId(reqKey);
      await chat.refreshCollabInbox?.();
      return true;
    } catch (err) {
      setCollabCardError(item.topicId, err?.message || "提交复核结论失败，请重试");
      await chat.refreshCollabInbox?.();
      return false;
    } finally {
      setCollabActionBusy("");
    }
  };
  const handleHomeReturnRework = async (item, feedback = "") => {
    const trimmed = String(feedback || "").trim();
    if (!item?.topicId || !trimmed || collabActionBusy) return false;
    const reqKey = `rework:${item.topicId}:${item.candidateId || ""}:${trimmed}`;
    setCollabActionBusy(item.topicId);
    clearCollabCardError(item.topicId);
    try {
      const payload = {
        requestId: nextHomeReqId(reqKey),
        feedback: trimmed,
        candidateId: item.candidateId || "",
        parentEntryId: item.candidateId || "",
      };
      if (item.topicUpdatedAt) payload.expectedUpdatedAt = item.topicUpdatedAt;
      if (Number(item.contextVersion || 0) > 0) payload.expectedContextVersion = Number(item.contextVersion);
      if (Number(item.round || 0) > 0) payload.expectedRound = Number(item.round);
      await writeJSON(`/api/collab/topics/${encodeURIComponent(item.topicId)}/follow-up`, payload);
      clearHomeReqId(reqKey);
      try {
        fetch("http://127.0.0.1:17390/api/collab/commands/poll", {
          method: "POST",
          credentials: "omit",
          redirect: "error",
          signal: typeof AbortSignal !== "undefined" && AbortSignal.timeout ? AbortSignal.timeout(1500) : undefined,
        }).catch(() => null);
      } catch {}
      await chat.refreshCollabInbox?.();
      return true;
    } catch (err) {
      setCollabCardError(item.topicId, err?.message || "退回重做失败，请重试");
      await chat.refreshCollabInbox?.();
      return false;
    } finally {
      setCollabActionBusy("");
    }
  };
  const handleHomeAcceptDelivery = async (item, opts = {}) => {
    if (!item?.topicId || !item?.candidateId || collabActionBusy) return;
    const ignoreLate = opts?.ignorePendingLateFeedback === true;
    const reqKey = `accept:${item.topicId}:${item.candidateId}${ignoreLate ? ":ignore_late" : ""}`;
    setCollabActionBusy(item.topicId);
    clearCollabCardError(item.topicId);
    try {
      const payload = {
        requestId: nextHomeReqId(reqKey),
        candidateId: item.candidateId,
        stage: "business_accepted",
        expectedContextVersion: Number(item.contextVersion || 0),
        expectedDecisionRevision: Number(item.decisionRevision || 0),
        expectedRound: Number(item.round || 0),
      };
      if (ignoreLate) payload.ignorePendingLateFeedback = true;
      await writeJSON(`/api/collab/topics/${encodeURIComponent(item.topicId)}/accept`, payload);
      clearHomeReqId(reqKey);
      await chat.refreshCollabInbox?.();
    } catch (err) {
      setCollabCardError(item.topicId, err?.message || "签收失败，请刷新核对后重试");
      await chat.refreshCollabInbox?.();
    } finally {
      setCollabActionBusy("");
    }
  };
  const [handoffTarget, setHandoffTarget] = useState(null);
  const [handoffSaving, setHandoffSaving] = useState(false);
  const [handoffError, setHandoffError] = useState("");
  const [groupSourceTopics, setGroupSourceTopics] = useState({});
  const [groupSourceRev, setGroupSourceRev] = useState(0);
  useEffect(() => {
    const sid = chat.session?.id;
    const isGroup = Boolean(chat.session?.groupMode);
    if (!sid || !isGroup || chat.local || typeof fetch !== "function") {
      setGroupSourceTopics({});
      return;
    }
    let cancelled = false;
    const pid = chat.session?.projectId || "";
    const load = async () => {
      try {
        const qs = new URLSearchParams();
        if (pid) qs.set("projectId", pid);
        qs.set("prefix", `chat:${sid}#`);
        const res = await fetch(`/api/collab/topics/by-source?${qs.toString()}`, {
          credentials: "same-origin",
          headers: { accept: "application/json" },
        });
        if (!res.ok || cancelled) return;
        const data = await res.json().catch(() => null);
        if (cancelled || !Array.isArray(data?.items)) return;
        const next = {};
        for (const it of data.items) {
          if (it?.sourceRef && it?.topic?.id) next[it.sourceRef] = it;
        }
        setGroupSourceTopics(next);
      } catch {}
    };
    load();
    const onVis = () => { if (!document.hidden) load(); };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      cancelled = true;
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [chat.session?.id, chat.session?.groupMode, chat.session?.projectId, chat.local, groupSourceRev]);
  const input = useRef(),
    issueSourceMetaRef = useRef({}),
    sessionPress = useRef(null),
    sessionPointerDownId = useRef(""),
    sessionClickSuppressed = useRef(null),
    mentionPicker = useRef(),
    projectPicker = useRef(null),
    headerProjectPicker = useRef(null),
    fileInput = useRef(),
    scroll = useRef(),
    follow = useRef(true),
    draftReady = useRef(null),
    draftOrigin = useRef(null),
    savingDraftApproval = useRef(null),
    previousArtifacts = useRef({ id: null, ids: new Set(), baselined: false }),
    dialogInput = useRef(),
    composerPreviews = useRef(new Map());
  // A requirement handed over by the workbench drafts in its own slot so the
  // project's unsent new-conversation draft and attachments stay untouched.
  const newDraftSlot = issueDraft && issueDraft.projectId === chat.projectId ? "issue:" + issueDraft.issueId : "new:" + chat.projectId;
  const draftKeyPrefix = `agentflow.native-chat.draft.${chat.user?.id || "guest"}.`;
  const draftKey = draftKeyPrefix + (chat.activeId || newDraftSlot);
  const visibleDraft = useRef(null);
  visibleDraft.current = { key: draftKey, text, attachments, references };
  const approvalOwner = realChat.user?.isGuest ? "guest" : realChat.user?.id;
  const { readOptions: readApproval, saveOptions: saveApproval } = useComposerOptions(approvalOwner);
  const approvalScope = chat.activeId
    ? chat.session?.id === chat.activeId && sessionApprovalScope(chat.session)
    : draftApprovalScope(newDraftSlot, chat.projectId);
  const approval = normalizeApprovalMode((approvalScope && readApproval(approvalScope).mode) || (!chat.activeId && chat.defaultApproval));
  function setApproval(value) {
    if (!approvalScope) return;
    const mode = normalizeApprovalMode(value);
    const saving = savingDraftApproval.current;
    if (saving?.scope === approvalScope && saving.owner === approvalOwner &&
        draftSnapshot(visibleDraft.current) === saving.snapshot) saving.mode = mode;
    saveApproval(approvalScope, { mode });
  }
  function clearDraftApproval(scope, mode) {
    if (readApproval(scope).mode === mode) saveApproval(scope, null);
  }
  function persistDraft(key, draft) {
    try {
      localStorage.setItem(key, JSON.stringify(draft));
    } catch {
      chat.setError("浏览器存储空间不足，草稿仍保留在当前页面。请移除较大的附件后重试。");
    }
  }
  function clearDraftIfUnchanged(key, snapshot) {
    const visible = visibleDraft.current;
    const inComposer = visible.key === key && draftReady.current === key;
    const stored = readJSON(key, null);
    if ((inComposer && draftSnapshot(visible) !== snapshot) ||
        (stored && draftSnapshot(stored) !== snapshot)) return false;
    try { localStorage.removeItem(key); } catch {}
    if (inComposer) {
      draftOrigin.current = null;
      setMention(null);
      setText("");
      setAttachments([]);
      setReferences([]);
      if (input.current) input.current.style.height = "";
    }
    return true;
  }
  useEffect(() => {
    if (!chat.activeId) return;
    setIssueDraft(null);
    setIssueMention(null);
  }, [chat.activeId]);
  useEffect(() => setMention(null), [draftKey]);
  // The open conversation's reply is reported read; the history list dots
  // the replies the server still counts as unread.
  const readReplies = useReadReplies({
    enabled: realChat.ready,
    sessions: realChat.sessions,
    activeId: realChat.activeId,
    generation: realChat.generation,
  });
  const conversationRuns = useConversationRuns(chat.session, runsRefresh);
  // The workspace of this conversation (opened by workbench_workspace_open).
  // Its git state drives the "改动" view of the side panel.
  // Task conversations keep their workspace on the task run; ordinary
  // conversations bind the temporary workspace opened by Main Bot.
  const workspaceRunId =
    chat.session?.workspaceRunId || chat.session?.runId || "";
  const workspaceChanges = useWorkspaceChanges(workspaceRunId, {
    active: panel && panelView === "changes",
  });
  // A finished turn has changed the workspace; refresh the badge and the diff
  // so the panel never shows the state from before the last edits.
  const generationStatus = chat.generation?.status || "";
  const refreshWorkspaceChanges = workspaceChanges.refresh;
  useEffect(() => {
    if (workspaceRunId && generationStatus && generationStatus !== "running")
      refreshWorkspaceChanges();
  }, [workspaceRunId, generationStatus, refreshWorkspaceChanges]);
  const runAlertKeys = conversationRuns
    .flatMap((run) => runProblems(run).map((p) => p.key))
    .join(",");
  const artifactList = useMemo(
    () =>
      collectArtifacts(chat.session).map((a) =>
        reconcileOperation(a, conversationRuns),
      ),
    [chat.session, conversationRuns],
  );
  const sidebarArtifacts = artifactList.filter(visibleSidebarArtifact);
  useEffect(() => setRepositorySelections({}), [chat.activeId]);
  useEffect(() => setPanelView("artifacts"), [chat.activeId]);
  // Workspace and localhost addresses in replies open in the side panel's
  // Agent browser: the user's own browser cannot reach the execution machine.
  const [browserRequest, setBrowserRequest] = useState(null);
  const pendingQuickIntentRef = useRef("");
  useEffect(() => setBrowserRequest(null), [chat.activeId]);
  const openAgentBrowser = useCallback((url) => {
    setBrowserRequest({ id: `${Date.now()}-${Math.random()}`, url });
    setPanelView("browser");
    setPanel(true);
  }, []);
  const browserRequestHandled = useCallback(
    (id) => setBrowserRequest((current) => (current?.id === id ? null : current)),
    [],
  );
  useEffect(() => setIssueContextOpen(false), [chat.activeId, chat.projectId]);
  const historyReferences = useMemo(
    () => chat.session?.messages?.flatMap((message) => message.references || []) || [],
    [chat.session?.messages],
  );
  const onRepositorySelection = useCallback(
    (id, ids, projectId) =>
      setRepositorySelections((old) => ({ ...old, [id]: { ids, projectId } })),
    [],
  );
  const closeArtifactPanel = useCallback(() => setPanel(false), []);
  const operationContext = useMemo(
    () => ({
      projects: chat.projects,
      projectId: chat.projectId,
      issueId: chat.issueId,
      runId: chat.session?.runId,
      onLinkIssue: chat.linkIssue,
      references: historyReferences,
      repositorySelections,
      onRepositorySelection,
    }),
    [
      chat.projects,
      chat.projectId,
      chat.issueId,
      chat.session?.runId,
      chat.linkIssue,
      historyReferences,
      repositorySelections,
      onRepositorySelection,
    ],
  );
  const pinned =
    pins[chat.user?.id] ||
    readJSON(`agentflow.native-chat.pins.${chat.user?.id}`, []);
  const projectName =
    chat.projects.find((p) => p.id === chat.projectId)?.name ||
    (chat.projectId && (chat.session?.projectName || chat.projectId)) ||
    "个人对话";
  const sessionLoading = !!chat.activeId && chat.session?.id !== chat.activeId;
  const composerLoading = sessionLoading || chat.replyStatePending;
  const hasComposerExecutor = !!chat.executor || chat.local;
  const needsExecutor = chat.ready && chat.user && !chat.user.isGuest && !chat.readOnly &&
    !hasComposerExecutor && !composerLoading && (chat.machinesReady || chat.machineError);
  const canHandoffHomeToCollab =
    !hasComposerExecutor &&
    !chat.activeId &&
    !chat.session?.id &&
    !composerLoading &&
    !!chat.ready &&
    !!chat.user &&
    !chat.user.isGuest &&
    !chat.readOnly;
  const selectedModel = chat.models.find((m) => m.id === chat.model) || (!chat.local ? chat.modelDetails : null);
  const modelLabel =
    (hasComposerExecutor && (selectedModel?.name || chat.model)?.replace(/^Claude-/, "").replace(/^GPT-/, "")) || "模型";
  // The CLI switch is only for a conversation that has not started. A reply
  // in flight, or one already saved, keeps that CLI; another CLI needs a new chat.
  const lockedExecutorId = chat.session
    ? conversationEngine(chat.session.messages, chat.models, chat.session.executor) ||
      (chat.busy ? chat.executor : "")
    : "";
  const pinnedExecutor = lockedExecutorId
    ? EXECUTORS.find((item) => item.id === lockedExecutorId)
    : undefined;
  const projectOptions = projectPickerOptions(
    chat.projects,
    chat.user,
    chat.session,
  );
  const [quickAccessMode, setQuickAccessMode] = useState("auto");
  const projectActions = [
    {
      id: "new-project",
      label: "新建项目",
      icon: "plus",
      onSelect: () => {
        setQuickAccessMode("create");
        setQuickAccessOpen(true);
      },
    },
  ];
  function chooseProject(id) {
    const project = chat.projects.find((p) => p.id === id);
    if (project && !canChatInProject(project, chat.user)) {
      chat.setError(
        `你还不是「${project.name}」的成员，不能在这个项目里对话。请项目 Owner 把你加入项目，或先用「个人对话」。`,
      );
      return;
    }
    void chat.selectProject(id);
  }
  function useStarter(prompt) {
    setText(prompt);
    setMention(null);
    requestAnimationFrame(() => {
      input.current?.focus();
      if (input.current) {
        input.current.style.height = "auto";
        input.current.style.height = `${Math.min(input.current.scrollHeight, 220)}px`;
      }
    });
  }
  function handleStarter(starter) {
    if (starter.id === "quick-access") {
      setQuickAccessOpen(true);
      return;
    }
    if (starter.view) {
      navigate(starter.view);
      return;
    }
    if (starter.prompt) useStarter(starter.prompt);
  }
  function closeQuickAccess() {
    setQuickAccessOpen(false);
    if (window.parent !== window) return;
    const url = new URL(location.href);
    if (!url.searchParams.has("quickAccess")) return;
    url.searchParams.delete("quickAccess");
    history.replaceState(history.state, "", url);
  }
  useEffect(() => {
    const wide = sidebarViewport().matchMedia("(min-width:1001px)");
    const apply = () => {
      setSidebarWidth(readSidebarWidth());
      if (!wide.matches || window.innerWidth < 850) setSidebar(false);
    };
    const onStorage = (event) => {
      if (
        !event.key ||
        event.key === sidebarWidthKey ||
        event.key === sidebarLayoutKey
      ) apply();
    };
    apply();
    wide.addEventListener("change", apply);
    window.addEventListener("resize", apply);
    window.addEventListener("storage", onStorage);
    return () => {
      wide.removeEventListener("change", apply);
      window.removeEventListener("resize", apply);
      window.removeEventListener("storage", onStorage);
    };
  }, []);
  useEffect(() => {
    const media = matchMedia("(prefers-color-scheme: dark)");
    const apply = () => {
      document.documentElement.dataset.theme = resolveTheme(
        theme,
        media.matches,
      );
    };
    apply();
    writeThemePreference(localStorage, theme);
    media.addEventListener("change", apply);
    return () => media.removeEventListener("change", apply);
  }, [theme]);
  useEffect(() => {
    // The host shell writes the same key; storage events only reach the other documents.
    const onStorage = (event) => {
      if (!event.key || event.key === THEME_KEY)
        setTheme(readThemePreference(localStorage));
    };
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, []);
  useEffect(() => {
    if (!chat.user) return;
    const value = readJSON(draftKey, {});
    setText(value.text || "");
    setAttachments(value.attachments || []);
    setReferences(value.references || []);
    draftOrigin.current = value.copiedFrom || null;
    draftReady.current = draftKey;
  }, [draftKey, chat.user?.id]);
  useEffect(() => {
    if (!chat.user || draftReady.current !== draftKey) return;
    persistDraft(draftKey, {
      text, attachments, references,
      ...(draftOrigin.current && { copiedFrom: draftOrigin.current }),
    });
  }, [text, attachments, references, draftKey, chat.user?.id]);
  // A requirement handed over by the workbench ("创建并去对话澄清") opens a
  // new conversation with the requirement already @-mentioned. It waits for
  // the new conversation's draft to load so the draft does not overwrite it.
  const [proMode, setProMode] = useState(() => {
    try {
      const saved = localStorage.getItem("webuddy.uiMode");
      if (saved === "pro") return true;
      if (saved === "simple") return false;
      return typeof window !== "undefined" && window.parent === window;
    } catch {
      return false;
    }
  });
  useEffect(() => {
    const listener = (event) => {
      if (
        event.source !== window.parent ||
        event.origin !== location.origin
      ) return;
      if (event.data?.type === "webuddy-ui-mode") {
        setProMode(event.data.mode === "pro");
        return;
      }
      if (event.data?.type === "agentflow-chat-resume-quick-access") {
        setQuickAccessOpen(true);
        return;
      }
      if (event.data?.type === "agentflow-chat-skill-prompt") {
        const pid = String(event.data.projectId || "");
        const promptText = String(event.data.prompt || "");
        if (pid) chat.startProjectDraft(pid);
        if (promptText) {
          setPendingSkillPrompt(promptText);
          setText(promptText);
          setTimeout(() => input.current?.focus?.(), 100);
        }
        return;
      }
      if (event.data?.type === "agentflow-chat-open-session") {
        const sid = String(event.data.sessionId || "").trim();
        if (sid) {
          try { sessionStorage.removeItem("webuddy.pendingOpenSessionId"); } catch {}
          chat.refreshSessions?.();
          chat.open(sid);
        }
        return;
      }
      if (event.data?.type !== "agentflow-chat-mention-issue") return;
      const issueId = String(event.data.issueId || "");
      const projectId = String(event.data.projectId || "");
      if (!issueId || !projectId) return;
      chat.startProjectDraft(projectId);
      setIssueDraft({ issueId, projectId });
      setIssueMention({ issueId, projectId });
    };
    window.addEventListener("message", listener);
    return () => window.removeEventListener("message", listener);
  }, [chat.startProjectDraft]);
  useEffect(() => {
    const onPublished = (event) => {
      if (event.origin !== location.origin || event.source !== window.parent) return;
      if (event.data?.type !== "webuddy-collab-draft-published") return;
      const pubText = String(event.data.text || "").trim();
      const pubPid = String(event.data.projectId || "").trim();
      const curPid = String(chat.projectId || "").trim();
      if (pubText && (!pubPid || curPid === pubPid)) {
        setText((prev) => (String(prev || "").trim() === pubText ? "" : prev));
      }
      try {
        const hk = `webuddy:chat:last_handoff:v1:${chat.user?.id || 0}`;
        const prev = JSON.parse(sessionStorage.getItem(hk) || "null");
        if (prev && prev.text === pubText && (!pubPid || prev.projectId === pubPid)) {
          sessionStorage.removeItem(hk);
        }
      } catch {}
    };
    window.addEventListener("message", onPublished);
    return () => window.removeEventListener("message", onPublished);
  }, [chat.projectId, chat.user?.id]);
  useEffect(() => {
    if (!chat.user || !chat.ready) return;
    try {
      const sid = sessionStorage.getItem("webuddy.pendingOpenSessionId") || "";
      if (sid) {
        sessionStorage.removeItem("webuddy.pendingOpenSessionId");
        chat.refreshSessions?.();
        chat.open(sid);
      }
    } catch {}
  }, [chat.user, chat.ready]);

  useEffect(() => {
    if (!pendingSkillPrompt || !chat.user || draftReady.current !== draftKey) return;
    setText(pendingSkillPrompt);
    setPendingSkillPrompt("");
    setTimeout(() => input.current?.focus?.(), 60);
  }, [pendingSkillPrompt, chat.user, draftKey]);

  useEffect(() => {
    if (
      !issueMention ||
      !chat.user ||
      chat.activeId ||
      chat.projectId !== issueMention.projectId ||
      newDraftSlot !== "issue:" + issueMention.issueId ||
      draftReady.current !== draftKey
    ) return;
    let current = true;
    const focusBeforeHandoff = document.activeElement;
    api(`/api/issues/${encodeURIComponent(issueMention.issueId)}`)
      .then((data) => {
        if (!current) return;
        const issue = data.issue || data;
        if ((readJSON(draftKey, {}).references || []).some((r) => r.type === "issue" && r.id === issue.id)) return;
        issueSourceMetaRef.current[issue.id] = {
          id: issue.id,
          name: issue.title || issue.id,
          projectId: issue.projectId,
          version: issue.updatedAt || "",
          repositoryId: issue.repositoryId || "",
          assigneeUserId: Number(issue.assigneeUserId || 0) || 0,
        };
        const ref = {
          type: "issue",
          id: issue.id,
          name: issue.title || issue.id,
          projectId: issue.projectId,
        };
        const value = insertMention("", { start: 0, end: 0 }, ref);
        setText(value.text);
        setReferences([ref]);
        setMention(null);
        requestAnimationFrame(() => {
          // Preserve the user’s focus if they interacted during the handoff.
          if (draftReady.current !== draftKey || document.activeElement !== focusBeforeHandoff) return;
          input.current?.focus();
          input.current?.setSelectionRange(value.caret, value.caret);
        });
      })
      .catch((e) => current && chat.setError(e.message))
      .finally(() => {
        if (!current) return;
        setIssueMention(null);
        const url = new URL(location.href);
        url.searchParams.delete("mentionIssue");
        history.replaceState({}, "", url);
      });
    return () => {
      current = false;
    };
  }, [issueMention, chat.user, chat.activeId, chat.projectId, newDraftSlot, draftKey]);
  useEffect(() => {
    let previous = previousArtifacts.current;
    if (previous.id !== chat.activeId) {
      setSelectedArtifact(null);
      setPanel(false);
      setArtifactUnread(0);
      previous = { id: chat.activeId, ids: new Set(), baselined: false };
      previousArtifacts.current = previous;
    }
    if (!chat.activeId || chat.session?.id !== chat.activeId) return;
    const entries = [...sidebarArtifacts, ...conversationRuns];
    const addedEntries = previous.baselined
      ? entries.filter((entry) => !previous.ids.has(entry.id)) : [];
    const addedArtifacts = previous.baselined
      ? sidebarArtifacts.filter(
          (artifact) => isGeneratedArtifact(artifact) && !previous.ids.has(artifact.id),
        ).length
      : 0;
    previousArtifacts.current = {
      id: chat.activeId,
      ids: new Set(entries.map((entry) => entry.id)),
      baselined: true,
    };
    if (panel) {
      setArtifactUnread(0);
      return;
    }
    if (addedEntries.length)
      setArtifactUnread((count) => count + addedEntries.length);
    // A newly generated artifact reveals the drawer by itself so the user does
    // not have to notice the badge. Restored artifacts (the first snapshot of
    // an existing conversation), conversations without artifacts and layouts
    // where the drawer would cover the answer keep the drawer as it was.
    const revealArtifacts = shouldRevealArtifactPanel({
      addedArtifacts,
      panelOpen: panel,
      viewportWidth: window.innerWidth || document.documentElement.clientWidth,
      sidebarOpen: sidebar,
      sidebarWidth,
    });
    if (revealArtifacts) {
      setArtifactUnread(0);
      setPanelView("artifacts");
      setPanel(true);
    }
  }, [
    chat.activeId,
    chat.session?.id,
    artifactList,
    conversationRuns,
    panel,
    sidebar,
    sidebarWidth,
  ]);
  useEffect(() => {
    if (follow.current && scroll.current)
      scroll.current.scrollTop = scroll.current.scrollHeight;
  }, [
    chat.activeId,
    chat.session?.messages?.length,
    chat.live.answer,
    chat.live.thinking,
    chat.busy,
    runAlertKeys,
  ]);
  useEffect(() => {
    const keyboard = (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setDialog({ type: "search" });
        setQuery("");
      }
      if (
        (e.ctrlKey || e.metaKey) &&
        e.shiftKey &&
        e.key.toLowerCase() === "o"
      ) {
        e.preventDefault();
        startNewChat();
      }
      if ((e.ctrlKey || e.metaKey) && e.key === "b") {
        e.preventDefault();
        setSidebar((v) => !v);
      }
      if ((e.ctrlKey || e.metaKey) && e.key === ",") {
        e.preventDefault();
        setDialog({ type: "settings" });
      }
      if (e.key === "Escape") {
        setMenu(null);
      }
    };
    window.addEventListener("keydown", keyboard);
    return () => window.removeEventListener("keydown", keyboard);
  }, [chat.newChat]);
  const closeMenu = () => setMenu(null),
    closeDialog = () => {
      if (dialog?.type === "search") setQuery("");
      setDialog(null);
    };
  function togglePin(id) {
    const updated = pinned.includes(id)
      ? pinned.filter((x) => x !== id)
      : [...pinned, id];
    localStorage.setItem(
      `agentflow.native-chat.pins.${chat.user.id}`,
      JSON.stringify(updated),
    );
    setPins({ ...pins, [chat.user.id]: updated });
    closeMenu();
  }
  function openArtifact(a) {
    setArtifactUnread(0);
    setPanelView("artifacts");
    setPanel(true);
    setSelectedArtifact(a);
  }
  function navigate(view, options = {}) {
    if (window.parent !== window)
      window.parent.postMessage(
        { type: "agentflow-chat-open-view", view, ...options },
        location.origin,
      );
    else if (view === "collab") {
      if (typeof options.draftText === "string" && options.draftText.trim()) {
        try {
          sessionStorage.setItem(
            `webuddy:collab:home_draft:v1:${chat.user?.id || 0}`,
            JSON.stringify({
              text: options.draftText.trim(),
              title: options.draftTitle || "",
              projectId: options.projectId || "",
              sourceIssueId: options.sourceIssueId || "",
              sourceIssueVersion: options.sourceIssueVersion || "",
              assigneeUserId: Number(options.assigneeUserId || 0) || 0,
              hasSkippedAttachments: !!options.hasSkippedAttachments,
              createdAt: new Date().toISOString(),
            }),
          );
        } catch {}
      }
      if (options.topicId) {
        const hp = new URLSearchParams();
        if (options.focus) hp.set("focus", options.focus);
        if (options.prompt) hp.set("prompt", options.prompt);
        if (options.tool) hp.set("tool", options.tool);
        const qs = hp.toString();
        location.href = `/${options.projectId ? "?projectId=" + encodeURIComponent(options.projectId) : ""}#collab:${encodeURIComponent(options.topicId)}${qs ? "?" + qs : ""}`;
      } else {
        location.href = `/${options.projectId ? "?projectId=" + encodeURIComponent(options.projectId) : ""}#/collab`;
      }
    } else location.href = `/${options.projectId ? "?projectId=" + encodeURIComponent(options.projectId) : ""}#/${view}${options.action === "create" ? "/__new__" : ""}`;
    closeDialog();
    closeMenu();
  }
  function openCollabWithHomeDraft() {
    if (!canHandoffHomeToCollab) {
      navigate("collab", { projectId: chat.projectId || "" });
      return;
    }
    const trimmed = text.trim();
    const pid = String(chat.projectId || "").trim();
    const hk = `webuddy:chat:last_handoff:v1:${chat.user?.id || 0}`;
    let transferId = "";
    try {
      const prev = JSON.parse(sessionStorage.getItem(hk) || "null");
      if (prev && prev.projectId === pid && prev.text === trimmed && prev.transferId) {
        transferId = String(prev.transferId);
      }
    } catch {}
    if (!transferId) {
      transferId = "wbt_" + Date.now().toString(36) + "_" + Math.random().toString(36).slice(2, 8);
      try {
        sessionStorage.setItem(hk, JSON.stringify({ projectId: pid, text: trimmed, transferId }));
      } catch {}
    }
    const issueRef = (references || []).find((r) => r && r.type === "issue" && r.id);
    const issueMeta = issueRef?.id ? issueSourceMetaRef.current[issueRef.id] : (issueDraft?.issueId ? issueSourceMetaRef.current[issueDraft.issueId] : null);
    navigate("collab", {
      projectId: pid,
      draftText: trimmed,
      draftTitle: issueRef?.name || issueMeta?.name || "",
      sourceIssueId: issueRef?.id || issueDraft?.issueId || "",
      sourceIssueVersion: issueMeta?.version || "",
      assigneeUserId: Number(issueMeta?.assigneeUserId || 0) || 0,
      hasSkippedAttachments: attachments.length > 0,
      workbenchTransferId: transferId,
    });
  }
  async function sendGroupNote() {
    if (!chat.session?.id || (!text.trim() && !attachments.length) || noteSending) return;
    setNoteSending(true);
    try {
      const updated = await writeJSON(`${groupSessionPath(chat.session.id)}/note`, {
        content: text.trim(),
        attachments: attachments.length ? attachments : undefined,
        references: references.length ? references : undefined,
      });
      chat.setSession(updated);
      chat.refreshSessions?.();
      setText("");
      setAttachments([]);
      setReferences([]);
      clearDraftIfUnchanged(draftKey, draftSnapshot({ text, attachments, references }));
    } catch (err) {
      chat.setError?.(err?.message || "发送讨论消息失败");
    } finally {
      setNoteSending(false);
    }
  }
  async function submit(forceAI = false) {
    if (
      chat.session?.id &&
      chat.session?.groupMode &&
      chat.session?.mentionOnly &&
      forceAI !== true &&
      !hasAIMention(text, chat.users, references) &&
      (text.trim() || attachments.length > 0)
    ) {
      return sendGroupNote();
    }
    if (!conversationStarted && !chat.local && forceAI !== true && text.trim()) {
      const handoffBar = document.querySelector('[data-handoff-bar="true"]');
      const handoffBtn = handoffBar?.querySelector('[data-handoff-submit="true"]');
      if (handoffBtn) {
        if (!handoffBtn.disabled) {
          handoffBtn.click();
        } else {
          const nextControl =
            handoffBar.querySelector(".home-handoff-choice-btn") ||
            handoffBar.querySelector("select");
          nextControl?.focus?.();
        }
        return;
      }
    }
    if (canHandoffHomeToCollab && forceAI !== true && text.trim()) {
      openCollabWithHomeDraft();
      return;
    }
    if (!hasComposerExecutor || uploading || composerLoading || draftReady.current !== draftKey ||
        (!chat.activeId && savingDraftApproval.current)) return;
    follow.current = true;
    const snapshot = draftSnapshot({ text, attachments, references });
    const draftApproval = chat.activeId ? null : { owner: approvalOwner, scope: approvalScope, mode: approval, snapshot };
    const copiedFrom = draftOrigin.current;
    if (draftApproval) savingDraftApproval.current = draftApproval;
    let savedDraftKey, savedApprovalMode;
    const onSessionCreated = draftApproval ? (saved) => {
      savedDraftKey = draftKeyPrefix + saved.id;
      savedApprovalMode = draftApproval.mode;
      saveApproval(sessionApprovalScope(saved), { mode: savedApprovalMode });
    } : undefined;
    const prevText = text;
    const prevAttachments = attachments;
    const prevReferences = references;
    if (visibleDraft.current.key === draftKey) {
      setText("");
      setAttachments([]);
      setReferences([]);
      if (input.current) input.current.style.height = "";
    }
    const ok = await chat.send({
      text: prevText,
      attachments: prevAttachments,
      references: prevReferences,
      approvalMode: approval,
      onSessionCreated,
      isDraftActive: draftApproval ? () => visibleDraft.current.key === draftKey &&
        draftSnapshot(visibleDraft.current) === snapshot : undefined,
    }).finally(() => {
      if (savingDraftApproval.current === draftApproval) savingDraftApproval.current = null;
    });
    if (!ok && visibleDraft.current.key === draftKey && !text) {
      setText(prevText);
      setAttachments(prevAttachments);
      setReferences(prevReferences);
    }
    const visible = visibleDraft.current;
    if (ok) {
      const clearedDraft = clearDraftIfUnchanged(draftKey, snapshot);
      if (clearedDraft && savedDraftKey) clearDraftApproval(draftApproval.scope, savedApprovalMode);
      let clearedVisible = clearedDraft && visible.key === draftKey;
      if (copiedFrom?.snapshot === snapshot && /^(new|issue):/.test(copiedFrom.slot)) {
        const originKey = draftKeyPrefix + copiedFrom.slot;
        if (clearDraftIfUnchanged(originKey, snapshot)) {
          if (copiedFrom.approvalScope) clearDraftApproval(copiedFrom.approvalScope, copiedFrom.mode);
          clearedVisible ||= visible.key === originKey;
        }
      }
      if (!clearedDraft && copiedFrom) {
        // A newer draft can share this slot. Retire the consumed copy's
        // linkage while keeping the newer draft itself.
        const origin = JSON.stringify(copiedFrom);
        if (visible.key === draftKey && JSON.stringify(draftOrigin.current) === origin)
          draftOrigin.current = null;
        const stored = readJSON(draftKey, null);
        if (stored && JSON.stringify(stored.copiedFrom) === origin) {
          const { text, attachments, references } = stored;
          persistDraft(draftKey, { text, attachments, references });
        }
      }
      for (const attachment of attachments) {
        if (clearedVisible || !visible.attachments.some((current) => current.id === attachment.id))
          releaseComposerPreview(attachment.id);
      }
    } else if (visible.key === savedDraftKey && draftReady.current === savedDraftKey &&
        !visible.text && !visible.attachments.length && !visible.references.length) {
      // The session was saved but the first message was rejected. Keep its
      // content in the visible conversation so the user can retry.
      draftOrigin.current = {
        slot: newDraftSlot,
        approvalScope: draftApproval.scope,
        mode: savedApprovalMode,
        snapshot,
      };
      setText(text);
      setAttachments(attachments);
      setReferences(references);
    }
  }
  function editQueued(item) {
    chat.removeQueued(item.id);
    setText((current) =>
      current.trim() ? `${item.text}\n${current}` : item.text,
    );
    setAttachments((old) => [...(item.attachments || []), ...old]);
    setReferences((old) => [
      ...(item.references || []).filter(
        (ref) => !old.some((o) => o.type === ref.type && o.id === ref.id),
      ),
      ...old,
    ]);
    input.current?.focus();
  }
  function composerPreviewURL(a) {
    return (
      composerPreviews.current.get(a.id) ||
      attachmentURL(a, chat.session?.id || chat.activeId || "")
    );
  }
  function releaseComposerPreview(id) {
    const url = composerPreviews.current.get(id);
    if (!url) return;
    URL.revokeObjectURL(url);
    composerPreviews.current.delete(id);
  }
  function removeAttachment(a) {
    releaseComposerPreview(a.id);
    setAttachments((old) => old.filter((x) => x.id !== a.id));
  }
  async function upload(files) {
    if (!files.length) return;
    if (files.length + attachments.length > 8) {
      chat.setError("每轮最多上传 8 个文件。");
      return;
    }
    setUploading(true);
    try {
      const results = [];
      for (const file of files) {
        if (file.size > 10 * 1024 * 1024) throw Error("单个附件不能超过 10 MB");
        // Show the picture as soon as it is pasted or dropped. A filename
        // chip alone leaves people unable to tell which screenshot is queued.
        const previewURL =
          file.type?.startsWith("image/") && !chat.local
            ? URL.createObjectURL(file)
            : "";
        const slot = previewURL
          ? {
              id: localId("pending"),
              name: file.name || "粘贴的图片",
              mimeType: file.type,
              size: file.size,
              previewURL,
            }
          : null;
        if (slot) setPendingAttachments((old) => [...old, slot]);
        try {
          if (chat.local) {
            const localDataUrl = await new Promise((resolve, reject) => {
              const reader = new FileReader();
              reader.onload = () => resolve(reader.result);
              reader.onerror = () =>
                reject(Error("文件读取失败，请重新选择。"));
              reader.readAsDataURL(file);
            });
            results.push({
              id: localId("local-attachment"),
              name: file.name,
              mimeType: file.type || "application/octet-stream",
              size: file.size,
              localDataUrl,
            });
            continue;
          }
          const body = new FormData();
          body.append("file", file);
          body.append("projectId", chat.projectId);
          const uploaded = await api("/api/assistant/attachments", {
            method: "POST",
            body,
          });
          if (previewURL) composerPreviews.current.set(uploaded.id, previewURL);
          results.push(uploaded);
        } catch (err) {
          if (previewURL) URL.revokeObjectURL(previewURL);
          throw err;
        } finally {
          if (slot)
            setPendingAttachments((old) =>
              old.filter((x) => x.id !== slot.id),
            );
        }
      }
      setAttachments((old) => [...old, ...results]);
    } catch (e) {
      chat.setError(e.message);
    } finally {
      setUploading(false);
    }
  }
  function openReferences() {
    const caret = input.current?.selectionStart ?? text.length;
    setMention(
      mentionAt(text, caret, references) || {
        start: caret,
        end: caret,
        query: "",
      },
    );
    closeMenu();
    input.current?.focus();
  }
  // addElementReference takes an element picked in the native preview: it
  // rides along as a reference chip, without a token in the text.
  function addElementReference(ref) {
    if (references.length >= 12) {
      chat.setError("每轮最多引用 12 个对象。");
      return;
    }
    setReferences((old) => [...old, ref]);
    requestAnimationFrame(() => input.current?.focus());
  }
  function addReference(ref) {
    if (
      references.length >= 12 &&
      !references.some((x) => x.type === ref.type && x.id === ref.id)
    ) {
      chat.setError("每轮最多引用 12 个对象。");
      return;
    }
    const value = insertMention(text, mention, ref);
    setText(value.text);
    if (!ref.textOnly) {
      setReferences((old) =>
        old.some((x) => x.type === ref.type && x.id === ref.id)
          ? old
          : [...old, ref],
      );
    }
    setMention(null);
    requestAnimationFrame(() => {
      input.current?.focus();
      input.current?.setSelectionRange(value.caret, value.caret);
    });
  }
  const sidebarSections = splitSidebarSections(chat.sessions, chat.projects, {
    archived,
    mineOnly,
    currentUserId: chat.user?.id,
    query,
    pinned,
    activeId: chat.activeId,
    hideIdleRuns: true,
  });
  const searchGroups = groupSessionHistory(chat.sessions, chat.projects, {
    query,
    pinned,
  });
  useEffect(() => {
    // A search result or project switch should reveal the selected conversation.
    setCollapsedProjects((previous) => ({
      ...previous,
      [chat.projectId]: false,
    }));
  }, [chat.activeId, chat.projectId]);
  const messages = chat.session?.messages || [];
  const conversationStarted = Boolean(
    chat.activeId && chat.session?.id === chat.activeId &&
    (messages.length || chat.busy || sidebarArtifacts.length || conversationRuns.length),
  );
  const artifactPanelVisible = panel && conversationStarted;
  useEffect(() => {
    if (conversationStarted)
      setMenu((current) => (current?.type === "host" || current?.type === "project" ? null : current));
  }, [conversationStarted]);
  const sidebarPresence = usePanelPresence(sidebar);
  const artifactPresence = usePanelPresence(artifactPanelVisible);
  const previousSidebar = useRef(sidebar);
  useEffect(() => {
    if (previousSidebar.current && !sidebar) {
      const navigation = document.getElementById("conversation-navigation");
      if (navigation?.contains(document.activeElement) || document.activeElement === document.body)
        document.querySelector(".sidebar-toggle")?.focus({ preventScroll: true });
      setMenu(null);
      setSessionContext(null);
    }
    previousSidebar.current = sidebar;
  }, [sidebar]);
  function cancelSessionPress() {
    if (sessionPress.current) window.clearTimeout(sessionPress.current.timer);
    sessionPress.current = null;
  }
  useEffect(() => cancelSessionPress, []);
  function openSessionContext(event, session, keyboard = false) {
    event.preventDefault();
    event.stopPropagation();
    cancelSessionPress();
    if (["touch", "pen"].includes(event.nativeEvent?.pointerType))
      sessionClickSuppressed.current = { id: session.id, until: Date.now() + 1200 };
    const anchor = event.currentTarget.matches("button")
      ? event.currentTarget
      : event.currentTarget.querySelector(".session-link");
    const bounds = anchor.getBoundingClientRect();
    setMenu(null);
    setSessionContext({
      id: session.id,
      key: `${session.id}:${performance.now()}`,
      anchor,
      x: keyboard ? bounds.left + 16 : event.clientX,
      y: keyboard ? bounds.bottom + 4 : event.clientY,
    });
  }
  function startSessionPress(event, session) {
    if (!["touch", "pen"].includes(event.pointerType)) return;
    cancelSessionPress();
    const anchor = event.currentTarget;
    const x = event.clientX;
    const y = event.clientY;
    sessionPress.current = {
      x, y,
      timer: window.setTimeout(() => {
        sessionClickSuppressed.current = { id: session.id, until: Date.now() + 1200 };
        setMenu(null);
        setSessionContext({ id: session.id, key: `${session.id}:${performance.now()}`, anchor, x, y });
        sessionPress.current = null;
      }, 550),
    };
  }
  const renderSession = (s, options = {}) => {
    const status = sidebarReplyStatus(
      sessionReplyStatus(s, s.id === chat.activeId ? {
        generation: chat.generation,
        busy: chat.busy,
      } : undefined),
      unreadReply(s, { activeId: chat.activeId, read: readReplies }),
    );
    const runState = runSessionState(s);
    return (
    <div
      key={s.id}
      data-session-id={s.id}
      className={`session-row ${s.id === chat.activeId ? "active" : ""}`}
      onContextMenu={(event) => openSessionContext(event, s)}
    >
      <button
        type="button"
        className="session-link"
        data-session-id={s.id}
        title={sessionTooltip(s, { projectName: options.projectName, replyLabel: status.label })}
        aria-haspopup="menu"
        aria-expanded={sessionContext?.id === s.id}
        aria-controls={sessionContext?.id === s.id ? "session-context-menu" : undefined}
        onKeyDown={(event) => {
          if (event.key === "ContextMenu" || (event.shiftKey && event.key === "F10"))
            openSessionContext(event, s, true);
        }}
        onPointerDown={(event) => {
          if (event.button === 0) sessionPointerDownId.current = s.id;
          startSessionPress(event, s);
        }}
        onPointerMove={(event) => {
          const press = sessionPress.current;
          if (press && Math.hypot(event.clientX - press.x, event.clientY - press.y) > 10) {
            sessionPointerDownId.current = "";
            cancelSessionPress();
          }
        }}
        onPointerUp={cancelSessionPress}
        onPointerCancel={() => {
          sessionPointerDownId.current = "";
          cancelSessionPress();
        }}
        onPointerLeave={cancelSessionPress}
        onClick={(event) => {
          const targetId = (event.detail > 0 && sessionPointerDownId.current) ? sessionPointerDownId.current : s.id;
          sessionPointerDownId.current = "";
          const suppressed = sessionClickSuppressed.current;
          if (suppressed?.id === targetId && Date.now() < suppressed.until) {
            event.preventDefault();
            return;
          }
          setSessionContext(null);
          chat.open(targetId);
          setQuery("");
          if (innerWidth < 850) setSidebar(false);
        }}
      >
        <span>{s.displayTitle || s.title || "新对话"}</span>
        {scheduledSession(s) ? (
          <span className="session-project-tag session-source-tag" title="定时任务产生的会话">
            定时
          </span>
        ) : null}
        {options.projectName ? (
          <span className="session-project-tag">{options.projectName}</span>
        ) : null}
        {runState ? (
          <span
            className="session-run"
            data-run-state={runState.state}
            title={`运行状态：${runState.label}`}
          >
            {runState.label}
          </span>
        ) : null}
        {s.groupMode ? (
          <span
            style={{
              fontSize: 10.5,
              padding: "1px 5px",
              borderRadius: 999,
              background: "rgba(99, 102, 241, 0.12)",
              color: "var(--accent, #4f46e5)",
              fontWeight: 600,
              flexShrink: 0,
            }}
            title={s.mentionOnly ? "项目协作群（仅 @Webuddy 唤醒 AI）" : "项目协作群"}
          >
            群
          </span>
        ) : null}
        <Participants session={s} users={chat.users} compact />
        {pinned.includes(s.id) ? (
          <HarnessIcon name="pin" size={12} className="pin-mark" />
        ) : null}
        {status.icon || status.dot ? (
          <span className="session-status" data-session-status={status.state} role="img" aria-label={status.label} title={status.label}>
            {status.icon ? (
              <HarnessIcon name={status.icon} size={15} motion={status.busy ? "busy" : "idle"} />
            ) : (
              <span className="session-unread-dot" aria-hidden="true" />
            )}
          </span>
        ) : null}
      </button>
      {sessionContext?.id === s.id ? (
        <SessionContextMenu
          key={sessionContext.key}
          x={sessionContext.x}
          y={sessionContext.y}
          anchor={sessionContext.anchor}
          activeSessionId={chat.activeId}
          onClose={() => setSessionContext((current) => current?.key === sessionContext.key ? null : current)}
        >
          <button role="menuitem" onClick={() => togglePin(s.id)}>
            <HarnessIcon name="pin" size={15} />
            {pinned.includes(s.id) ? "取消置顶" : "置顶"}
          </button>
          <button
            role="menuitem"
            onClick={() => {
              setDialog({ type: "rename", session: s, value: s.title || "" });
              closeMenu();
            }}
          >
            <HarnessIcon name="edit" size={15} />
            重命名
          </button>
          {!s.shared ? (
            <>
              <button
                role="menuitem"
                onClick={() => {
                  void chat.archive(s.id, !archived);
                  closeMenu();
                }}
              >
                <HarnessIcon name="history" size={15} />
                {archived ? "恢复会话" : "归档"}
              </button>
              <button
                role="menuitem"
                className="danger"
                onClick={() => {
                  setDialog({ type: "delete", session: s });
                  closeMenu();
                }}
              >
                <HarnessIcon name="trash" size={15} />
                删除
              </button>
            </>
          ) : null}
        </SessionContextMenu>
      ) : null}
    </div>
    );
  };
  return (
    <AgentBrowserLinks.Provider
      value={conversationStarted && workspaceRunId ? openAgentBrowser : null}
    >
    <div
      className={[
        "chat-shell",
        !chat.activeId && "home-shell",
        !sidebar && "sidebar-hidden",
        sidebarPresence.mounted && "sidebar-mounted",
        sidebarPresence.animating && "sidebar-transitioning",
        sidebarPresence.phase === "entering" && "sidebar-entering",
        sidebarPresence.phase === "closing" && "sidebar-closing",
        artifactPresence.mounted && "with-panel",
        artifactPresence.animating && "artifact-transitioning",
        artifactPresence.phase === "entering" && "artifact-entering",
        artifactPresence.phase === "closing" && "artifact-closing",
      ].filter(Boolean).join(" ")}
      style={{ "--sidebar-width": `${sidebarWidth}px` }}
    >
      <header className="brand">
        <button
          className="brand-home"
          onClick={startNewChat}
          aria-label="Webuddy 首页"
          inert={!sidebar}
          aria-hidden={!sidebar || undefined}
        >
          <span className="brand-icon" aria-hidden="true" />
          <strong>Webuddy</strong>
        </button>
        <IconButton
          className="sidebar-toggle"
          data-hover-ink-control=""
          label={sidebar ? "隐藏会话侧边栏" : "显示会话侧边栏"}
          aria-expanded={sidebar}
          aria-controls="conversation-navigation"
          onClick={() => setSidebar(!sidebar)}
        >
          <HarnessIcon name="panel-left" size={16} />
        </IconButton>
      </header>
      <header className="conversation-header">
        <div className="conversation-title">
          {chat.session ? (
            <>
              <ConversationStatusIcon
                status={sessionReplyStatus(chat.session, {
                  generation: chat.generation,
                  busy: chat.busy,
                })}
              />
              <button
                disabled={chat.readOnly}
                title={sessionTitle}
                aria-label={sessionTitle}
                className={titleReveal ? "title-typing" : undefined}
                style={
                  titleReveal
                    ? {
                        "--title-step": `${titleReveal.step}ms`,
                        "--title-fade": `${titleReveal.fade}ms`,
                      }
                    : undefined
                }
                onClick={() =>
                  setDialog({
                    type: "rename",
                    session: chat.session,
                    value: chat.session.title,
                  })
                }
              >
                {titleReveal
                  ? titleReveal.chars.map((char, i) => (
                      <span
                        key={`${chat.session.id}-${i}`}
                        className="title-ch"
                        aria-hidden="true"
                        style={{ "--i": i }}
                      >
                        {char}
                      </span>
                    ))
                  : sessionTitle}
              </button>
              {!chat.readOnly ? (
                <IconButton
                  label="重命名会话"
                  onClick={() =>
                    setDialog({
                      type: "rename",
                      session: chat.session,
                      value: chat.session.title,
                    })
                  }
                >
                  <HarnessIcon name="edit" size={13} />
                </IconButton>
              ) : null}
              {pinnedExecutor ? (
                <span
                  className="conversation-engine"
                  title={`本对话使用 ${pinnedExecutor.label}，对话开始后不能切换 CLI；换 CLI 请新建对话`}
                >
                  <ModelProviderIcon
                    brand={engineBrand(pinnedExecutor.id)}
                    size={12}
                  />
                  {pinnedExecutor.label}
                </span>
              ) : null}
              {chat.local ? <span className="preview-badge">示例</span> : null}
            </>
          ) : null}
        </div>
        <div className="header-actions">
          {chat.session ? (
            <>
              {conversationStarted ? <ExecutionMachinePicker chat={chat} onManage={() => navigate("runners")} /> : null}
              {projectName ? (
                <div className="menu-anchor conversation-project-anchor">
                  {/* The conversation's project; picking another one opens a
                      new chat there (a personal chat is bound in place). */}
                  <button
                    ref={headerProjectPicker}
                    type="button"
                    className="conversation-project"
                    title={`当前项目：${projectName}，点击切换项目`}
                    aria-label={`当前项目：${projectName}，切换项目`}
                    aria-haspopup="listbox"
                    aria-expanded={menu?.type === "header-project"}
                    onClick={() =>
                      setMenu(
                        menu?.type === "header-project"
                          ? null
                          : { type: "header-project" },
                      )
                    }
                  >
                    <HarnessIcon name="folder" size={12} interactive={false} />
                    <span>{projectName}</span>
                    <HarnessIcon name="chevron-down" size={11} interactive={false} />
                  </button>
                  <SelectMenu
                    open={menu?.type === "header-project"}
                    label="切换项目"
                    value={chat.projectId}
                    options={projectOptions}
                    onSelect={chooseProject}
                    onClose={closeMenu}
                    anchorRef={headerProjectPicker}
                    searchable
                    emptyText="没有匹配的项目"
                    actions={projectActions}
                  />
                </div>
              ) : null}
              {showEnvironmentPicker ? <SandboxPicker chat={chat} onCreate={() => navigate("sandboxes", { action: "create", projectId: chat.projectId })} /> : null}
              <Participants session={chat.session} users={chat.users} />
              {chat.session?.parentSessionId ? (
                <button
                  type="button"
                  className="panel-toggle"
                  title="返回拆分前的原对话"
                  onClick={() => chat.open(chat.session.parentSessionId)}
                  style={{ width: "auto", minWidth: "auto", fontSize: 12, padding: "4px 10px", whiteSpace: "nowrap", flexShrink: 0 }}
                >
                  ← 原对话
                </button>
              ) : null}
              {conversationStarted && chat.session?.id && !chat.readOnly ? (
                <button
                  type="button"
                  className={`panel-toggle ${chat.session?.groupMode ? "active" : ""}`}
                  title="多人协作群组、@Webuddy 防打架与只读分享设置"
                  onClick={() => setGroupModalOpen(true)}
                  style={{ width: "auto", minWidth: "auto", fontSize: 12, padding: "4px 10px", whiteSpace: "nowrap", flexShrink: 0 }}
                >
                  {chat.session?.groupMode
                    ? chat.session?.mentionOnly
                      ? "协作群 · 仅@AI"
                      : "协作群"
                    : "协作群 / 分享"}
                </button>
              ) : null}
            </>
          ) : null}
          {conversationStarted && workspaceRunId ? (
            <button
              type="button"
              className={`panel-toggle changes-toggle ${panel && panelView === "changes" ? "active" : ""}`}
              title="查看本次会话的代码改动"
              aria-label={`查看改动，共 ${workspaceChanges.files.length} 个文件`}
              aria-expanded={panel && panelView === "changes"}
              aria-controls="conversation-artifacts"
              onClick={() => {
                if (panel && panelView === "changes") {
                  setPanel(false);
                  return;
                }
                setPanelView("changes");
                setPanel(true);
              }}
            >
              <HarnessIcon name="edit" size={15} />
              <span className="changes-toggle-label">改动</span>
              {workspaceChanges.files.length ? (
                <span className="changes-toggle-count">
                  {workspaceChanges.files.length > 99
                    ? "99+"
                    : workspaceChanges.files.length}
                </span>
              ) : null}
            </button>
          ) : null}
          {conversationStarted ? <button
            type="button"
            className={`panel-toggle ${panel ? "active" : ""}`}
            data-hover-ink-control=""
            aria-label="查看会话产物"
            aria-expanded={panel}
            aria-controls="conversation-artifacts"
            aria-describedby={!panel && artifactUnread ? "artifact-unread-description" : undefined}
            title="查看会话产物"
            onClick={() => {
              setArtifactUnread(0);
              if (panel && panelView === "artifacts") {
                setPanel(false);
                return;
              }
              setPanelView("artifacts");
              setPanel(true);
            }}
          >
            <span className="artifact-toggle-glyph">
              <HarnessIcon name="chat-artifacts" size={16} />
              {!panel && artifactUnread ? (
                <span className="artifact-unread-badge" aria-hidden="true">
                  {artifactUnread > 99 ? "99+" : artifactUnread}
                </span>
              ) : null}
            </span>
            {!panel && artifactUnread ? (
              <span className="sr-only" id="artifact-unread-description">{artifactUnread} 个新产物</span>
            ) : null}
          </button> : null}
        </div>
      </header>
      {sidebarPresence.mounted ? (
        <aside
          id="conversation-navigation"
          className="conversation-sidebar"
          aria-label="会话导航"
          inert={!sidebar}
          aria-hidden={!sidebar || undefined}
        >
          <div className="sidebar-create-row">
            <button className="new-chat-button" onClick={startNewChat} title="新对话 · Ctrl/⌘ ⇧ O">
              <HarnessIcon name="edit" size={17} />
              <span>新对话</span>
            </button>
            <IconButton
              label="搜索会话"
              onClick={() => {
                setDialog({ type: "search" });
                setQuery("");
              }}
            >
              <HarnessIcon name="search" size={16} />
            </IconButton>
            <div className="menu-anchor">
              <IconButton
                label="筛选会话"
                aria-haspopup="menu"
                aria-expanded={menu?.type === "filter"}
                onClick={() =>
                  setMenu(menu?.type === "filter" ? null : { type: "filter" })
                }
              >
                <HarnessIcon name="filter" size={14} />
              </IconButton>
              {menu?.type === "filter" ? (
                <Menu label="筛选会话" className="sidebar-filter-menu" onClose={closeMenu}>
                  <button
                    role="menuitemradio"
                    aria-checked={!archived && !mineOnly}
                    onClick={() => {
                      setArchived(false);
                      setMineOnly(false);
                      closeMenu();
                    }}
                  >
                    最近的会话
                    {!archived && !mineOnly ? <HarnessIcon name="check" size={14} /> : null}
                  </button>
                  <button
                    role="menuitemradio"
                    aria-checked={archived}
                    onClick={() => {
                      setArchived(true);
                      setMineOnly(false);
                      closeMenu();
                    }}
                  >
                    已归档
                    {archived ? <HarnessIcon name="check" size={14} /> : null}
                  </button>
                  <button
                    role="menuitemradio"
                    aria-checked={mineOnly}
                    onClick={() => {
                      setArchived(false);
                      setMineOnly(true);
                      closeMenu();
                    }}
                  >
                    仅我参与的对话
                    {mineOnly ? <HarnessIcon name="check" size={14} /> : null}
                  </button>
                </Menu>
              ) : null}
            </div>
          </div>
          <div className="session-list">
            {archived ? <div className="section-label">已归档</div> : null}
            {!archived && (collabInbox?.needsAction?.length || 0) > 0 ? (() => {
              const needs = collabInbox.needsAction;
              const sum = collabInbox.summary || {};
              const pills = [
                ["待答复", Number(sum.needsReply ?? needs.filter((x) => x.category === "needs_reply").length)],
                ["待验收", Number(sum.readyForAcceptance ?? needs.filter((x) => x.category === "ready_for_acceptance").length)],
                ["待接手", Number(sum.takeoverRequested ?? needs.filter((x) => x.category === "takeover_requested").length)],
                ["待确认停止", Number(sum.stopUnconfirmed ?? needs.filter((x) => x.category === "stop_unconfirmed").length)],
                ["可换机", Number(sum.executorOffline ?? needs.filter((x) => x.category === "executor_offline").length)],
              ].filter(([, n]) => n > 0);
              return (
                <button
                  type="button"
                  className="wb-sidebar-inbox"
                  onClick={() => navigate("collab")}
                  style={{
                    display: "flex",
                    flexDirection: "column",
                    gap: 4,
                    width: "calc(100% - 12px)",
                    margin: "4px 6px 8px",
                    padding: "8px 10px",
                    borderRadius: 10,
                    border: "1px solid var(--line, #cbd5e1)",
                    background: "color-mix(in srgb, var(--accent, #684ce9) 7%, var(--surface, #fff))",
                    color: "var(--text, #191c1f)",
                    textAlign: "left",
                    cursor: "pointer",
                  }}
                >
                  <span style={{ fontSize: 12, fontWeight: 600 }}>协作待办（{needs.length}）</span>
                  <span style={{ display: "flex", flexWrap: "wrap", gap: 4, fontSize: 11, color: "var(--muted, #475569)" }}>
                    {pills.map(([label, n]) => (
                      <span key={label}>{label} {n}</span>
                    ))}
                  </span>
                </button>
              );
            })() : null}
            {!archived ? (() => {
              const groupRooms = (chat.sessions || []).filter((s) => !s.archived && s.groupMode);
              return (
                <div
                  className="wb-sidebar-groups"
                  style={{
                    margin: "4px 6px 10px",
                    padding: "8px 6px 6px",
                    borderRadius: 10,
                    background: "var(--bg-subtle, rgba(148, 163, 184, 0.07))",
                    border: "1px solid var(--line, #e2e8f0)",
                  }}
                >
                  <div
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      padding: "0 6px 6px",
                    }}
                  >
                    <span style={{ fontSize: 12, fontWeight: 600, color: "var(--text, #191c1f)" }}>
                      协作群{groupRooms.length ? ` (${groupRooms.length})` : ""}
                    </span>
                    <button
                      type="button"
                      onClick={() => setCreateGroupOpen(true)}
                      style={{
                        border: "1px solid var(--line, #cbd5e1)",
                        background: "var(--panel, #fff)",
                        color: "var(--accent, #4f46e5)",
                        borderRadius: 6,
                        padding: "2px 8px",
                        fontSize: 11.5,
                        fontWeight: 600,
                        cursor: "pointer",
                      }}
                    >
                      + 新建群
                    </button>
                  </div>
                  {groupRooms.length ? (
                    <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
                      {groupRooms.map((session) =>
                        renderSession(session, {
                          projectName: sessionProjectName(
                            session.projectId,
                            chat.projects,
                          ),
                        }),
                      )}
                    </div>
                  ) : (
                    <button
                      type="button"
                      onClick={() => setCreateGroupOpen(true)}
                      style={{
                        width: "100%",
                        textAlign: "left",
                        border: "none",
                        background: "transparent",
                        color: "var(--muted, #64748b)",
                        fontSize: 12,
                        padding: "4px 6px",
                        cursor: "pointer",
                      }}
                    >
                      暂无协作群，点此新建多人+AI房间 →
                    </button>
                  )}
                </div>
              );
            })() : null}
            {!archived && sidebarSections.pinnedSessions.length ? (
              <SidebarSection
                className="sidebar-pinned"
                title="置顶"
                icon="pin"
                count={sidebarSections.pinnedSessions.length}
                expanded={!!query || pinnedOpen}
                onToggle={() => setPinnedOpen((open) => !open)}
              >
                {sidebarSections.pinnedSessions.map((session) =>
                  renderSession(session, {
                    projectName: sessionProjectName(
                      session.projectId,
                      chat.projects,
                    ),
                  }),
                )}
              </SidebarSection>
            ) : null}
            {sidebarSections.groups.length ? (
              <>
                {sidebarSections.groups.map((group) => {
                  const stored = collapsedProjects[group.projectId];
                  const expanded =
                    !!query ||
                    (stored === undefined
                      ? group.projectId === chat.projectId || !group.projectId
                      : !stored);
                  const nonGroupSessions = archived
                    ? group.sessions
                    : group.sessions.filter((s) => !s.groupMode);
                  if (!nonGroupSessions.length) return null;
                  const showAll = !!query || !!expandedProjects[group.projectId];
                  const sessions = showAll
                    ? nonGroupSessions
                    : previewSessions(
                        nonGroupSessions,
                        PROJECT_PREVIEW_LIMIT,
                        chat.activeId,
                      );
                  const hidden = nonGroupSessions.length - sessions.length;
                  return (
                    <SidebarSection
                      key={group.projectId}
                      title={group.name}
                      icon={group.projectId ? "folder" : "user"}
                      count={group.sessions.length}
                      expanded={expanded}
                      onToggle={() =>
                        setCollapsedProjects((previous) => ({
                          ...previous,
                          [group.projectId]: expanded,
                        }))
                      }
                    >
                      {sessions.map((session) => renderSession(session))}
                      {hidden > 0 ? (
                        <button
                          type="button"
                          className="sidebar-more"
                          onClick={() =>
                            setExpandedProjects((previous) => ({
                              ...previous,
                              [group.projectId]: true,
                            }))
                          }
                        >
                          展开其余 {hidden} 条
                        </button>
                      ) : null}
                      {showAll && group.sessions.length > PROJECT_PREVIEW_LIMIT ? (
                        <button
                          type="button"
                          className="sidebar-more"
                          onClick={() =>
                            setExpandedProjects((previous) => ({
                              ...previous,
                              [group.projectId]: false,
                            }))
                          }
                        >
                          收起
                        </button>
                      ) : null}
                    </SidebarSection>
                  );
                })}
              </>
            ) : null}
            {!sidebarSections.pinnedSessions.length &&
            !sidebarSections.groups.length ? (
              <div className="empty-session-list">
                <p className="end-label">
                  {chat.ready
                    ? archived
                      ? "还没有归档会话"
                      : mineOnly
                        ? "还没有你参与的会话"
                        : "还没有会话"
                    : "正在连接…"}
                </p>
              </div>
            ) : null}
          </div>
        </aside>
      ) : null}
      <main
        className={`conversation-main ${!chat.activeId ? "empty-conversation" : ""}`}
      >
        {chat.activeId ? (
          <MessageHistory
            key={chat.activeId}
            messages={messages}
            scroll={scroll}
            follow={follow}
            loading={!chat.session && !chat.error}
            renderMessage={(message, index) =>
                isProposalTimeout(message, messages[index - 1]) ? null : confirmationCaption(message, messages[index - 1]) ? (
                  <div
                    key={index}
                    className="confirmation-note"
                    data-message-index={index}
                  >
                    <HarnessIcon name="check" size={14} aria-hidden="true" />
                    {confirmationCaption(message, messages[index - 1])}
                  </div>
                ) : (
                  <article
                    key={index}
                    className={`message ${message.role}`}
                    data-message-index={index}
                  >
                    {message.role === "assistant" ? (
                      <AssistantTurn
                        message={message}
                        steps={activityForReply(
                          message,
                          chat.generation,
                          chat.live.activity,
                        )}
                        assets={artifactList}
                        projectId={chat.session?.projectId}
                        sessionId={chat.session?.id}
                        local={chat.local}
                        readOnly={chat.readOnly}
                        onCLIInstall={chat.adoptCLIInstall}
                      />
                    ) : null}
                    {message.role === "user" ? (
                    <div className="message-body">
                        <>
                          <div className="message-author">
                            <Avatar
                              person={authorFor(
                                message,
                                chat.session,
                                chat.users,
                              )}
                            />
                            <span>
                              {
                                authorFor(message, chat.session, chat.users)
                                  .name
                              }
                            </span>
                            <MessageTime messages={messages} index={index} />
                          </div>
                          <div className="user-bubble">{message.content}</div>
                          {message.references?.length ? (
                            <div className="message-references">
                              {message.references.map((ref) => (
                                <span
                                  key={ref.type + ref.id}
                                  title={ref.type === "element" ? elementTitle(ref) : undefined}
                                >
                                  {ref.type === "element" ? (
                                    <HarnessIcon name="crosshair" size={12} />
                                  ) : (
                                    "@"
                                  )}
                                  {ref.name || ref.id}
                                </span>
                              ))}
                            </div>
                          ) : null}
                          <div className="user-actions">
                            {!chat.readOnly ? (
                              <>
                                <IconButton
                                  label="编辑消息"
                                  disabled={chat.busy}
                                  onClick={() =>
                                    setDialog({
                                      type: "edit",
                                      index,
                                      value: message.content,
                                      fork: false,
                                    })
                                  }
                                >
                                  <HarnessIcon name="edit" size={14} />
                                </IconButton>
                                <IconButton
                                  label="从此处创建分支"
                                  disabled={chat.busy}
                                  onClick={() =>
                                    setDialog({
                                      type: "edit",
                                      index,
                                      value: message.content,
                                      fork: true,
                                    })
                                  }
                                >
                                  <HarnessIcon name="branch" size={14} />
                                </IconButton>
                              </>
                            ) : null}
                            {chat.session?.id && chat.session?.groupMode && message.role === "user" && !chat.readOnly ? (
                              <button
                                type="button"
                                disabled={chat.busy || !hasComposerExecutor}
                                onClick={() => {
                                  const prompt = String(message.content || "").trim();
                                  if (!prompt) return;
                                  follow.current = true;
                                  chat.send({ text: prompt, attachments: [], references: [], approvalMode: approval });
                                }}
                                title="让 Webuddy AI 直接回复这条群讨论消息"
                                style={{
                                  border: "1px solid var(--accent, #684ce9)",
                                  background: "color-mix(in srgb, var(--accent, #684ce9) 10%, transparent)",
                                  color: "var(--accent, #4f46e5)",
                                  borderRadius: 6,
                                  padding: "2px 7px",
                                  fontSize: 11.5,
                                  fontWeight: 600,
                                  cursor: "pointer",
                                }}
                              >
                                让 AI 回复
                              </button>
                            ) : null}
                            {chat.session?.id && chat.session?.groupMode && !chat.readOnly ? (() => {
                              const msgSourceRef = `chat:${chat.session.id}#${index}`;
                              const linkedItem = groupSourceTopics[msgSourceRef] || null;
                              const btnLabel = linkedItem
                                ? (linkedItem.stage === "resolved" ? "查看已完成结果" : `查看进度 · ${linkedItem.stageLabel || "处理中"}`)
                                : "交给团队处理";
                              const applyLinked = (base, item, keepEdits = false) => {
                                const t = item?.topic || {};
                                const stage = item?.stage || (t.status === "resolved" ? "resolved" : "draft");
                                const stageLabel = item?.stageLabel || (stage === "resolved" ? "查看已完成结果" : "已有议题");
                                return {
                                  ...base,
                                  existingTopicId: t.id || "",
                                  existingStage: stage,
                                  existingStageLabel: stageLabel,
                                  existingVersion: item?.currentCandidateVersion || "",
                                  origTitle: t.title || "",
                                  origDoc: t.docMarkdown || "",
                                  origCriteria: t.acceptanceCriteria || "",
                                  title: keepEdits ? base.title : (t.title || base.title),
                                  projectId: t.projectId || base.projectId,
                                  docMarkdown: keepEdits ? base.docMarkdown : (t.docMarkdown || base.docMarkdown),
                                  acceptanceCriteria: keepEdits ? base.acceptanceCriteria : (t.acceptanceCriteria || ""),
                                  expectedUpdatedAt: t.updatedAt || "",
                                  expectedContextVersion: t.contextVersion || 0,
                                  sourceConflict: Boolean(item?.conflict),
                                  sourceConflictCount: Number(item?.conflictCount || 0),
                                  conflict: false,
                                };
                              };
                              return (
                              <button
                                type="button"
                                onClick={() => {
                                  const raw = String(
                                    message.role === "user" ? message.content : visibleText(message),
                                  ).trim();
                                  const firstLine =
                                    raw
                                      .split(/\r?\n/)
                                      .map((l) => l.trim())
                                      .find(Boolean) || chat.session.title || "协作任务";
                                  const sourceRef = msgSourceRef;
                                  const attLines = (message.attachments || []).map((a) => {
                                    const name = a.name || a.fileName || a.id || "附件";
                                    const url = attachmentURL(a, chat.session.id);
                                    return url ? `- [${name}](${url})` : `- ${name}`;
                                  });
                                  const docParts = [raw];
                                  if (attLines.length) docParts.push("### 附件\n" + attLines.join("\n"));
                                  docParts.push(`> 来源：项目群「${chat.session.title || "协作群"}」 · \`${sourceRef}\``);
                                  const baseTarget = {
                                    title: firstLine.slice(0, 60),
                                    projectId: chat.session.projectId || chat.projectId || chat.projects?.[0]?.id || "",
                                    docMarkdown: docParts.filter(Boolean).join("\n\n"),
                                    acceptanceCriteria: "",
                                    sourceRef,
                                    tool: "",
                                    existingTopicId: "",
                                    existingStage: "",
                                    existingStageLabel: "",
                                    existingVersion: "",
                                    origTitle: "",
                                    origDoc: "",
                                    origCriteria: "",
                                    expectedUpdatedAt: "",
                                    expectedContextVersion: 0,
                                    reopenMode: false,
                                    reopenReason: "",
                                    dirty: false,
                                    sourceConflict: false,
                                    sourceConflictCount: 0,
                                    conflict: false,
                                  };
                                  setHandoffError("");
                                  setHandoffTarget(linkedItem ? applyLinked(baseTarget, linkedItem) : baseTarget);
                                  if (!chat.local && typeof fetch === "function") {
                                    const qs = new URLSearchParams({ sourceRef });
                                    if (baseTarget.projectId) qs.set("projectId", baseTarget.projectId);
                                    fetch(`/api/collab/topics/by-source?${qs.toString()}`, {
                                      credentials: "same-origin",
                                      headers: { accept: "application/json" },
                                    })
                                      .then((r) => (r.ok ? r.json() : null))
                                      .then((data) => {
                                        const fresh = Array.isArray(data?.items) ? data.items.find((x) => x?.sourceRef === sourceRef) : null;
                                        if (!fresh?.topic?.id) return;
                                        setGroupSourceTopics((prev) => ({ ...prev, [sourceRef]: fresh }));
                                        setHandoffTarget((prev) => {
                                          if (!prev || prev.sourceRef !== sourceRef || prev.dirty) return prev;
                                          return applyLinked(prev, fresh);
                                        });
                                      })
                                      .catch(() => {});
                                  }
                                }}
                                title={linkedItem ? "查看该群消息对应的协作议题进度或更新要求" : "转成协作议题并交给团队或执行端持续处理（复用原文与来源）"}
                                style={{
                                  border: linkedItem?.stage === "resolved" ? "1px solid #359c64" : "1px solid var(--accent, #684ce9)",
                                  background: linkedItem?.stage === "resolved" ? "rgba(53, 156, 100, 0.1)" : "transparent",
                                  color: linkedItem?.stage === "resolved" ? "#217a4b" : "var(--accent, #4f46e5)",
                                  borderRadius: 6,
                                  padding: "2px 7px",
                                  fontSize: 11.5,
                                  fontWeight: 600,
                                  cursor: "pointer",
                                }}
                              >
                                {btnLabel}
                              </button>
                              );
                            })() : null}
                            {chat.session?.id && !chat.readOnly ? (
                              <button
                                type="button"
                                onClick={() =>
                                  setSplitTarget({
                                    index,
                                    snippet: message.role === "user" ? message.content : visibleText(message),
                                  })
                                }
                                title="从此消息拆出独立子话题（群组或私聊）"
                                style={{
                                  border: "1px solid var(--line, #cbd5e1)",
                                  background: "transparent",
                                  color: "var(--muted, #475569)",
                                  borderRadius: 6,
                                  padding: "2px 7px",
                                  fontSize: 11.5,
                                  cursor: "pointer",
                                }}
                              >
                                拆出子话题
                              </button>
                            ) : null}
                            <CopyButton
                              value={message.content}
                              label="复制消息"
                            />
                          </div>
                        </>
                    </div>
                    ) : null}
                    <ChildBranchesStrip
                      branches={(chat.session?.childBranches || []).filter(
                        (b) => b.fromMessageIndex === index,
                      )}
                      onOpenBranch={(sid) => chat.open(sid)}
                    />
                    {message.attachments?.length ? (
                      <div className="message-attachments">
                        {message.attachments.map((a) => (
                          <Attachment
                            key={a.id}
                            attachment={a}
                            sessionId={chat.session.id}
                            onOpen={openArtifact}
                          />
                        ))}
                      </div>
                    ) : null}
                    {message.role === "assistant" ? (
                      <>
                        <div className="message-drafts">
                          {artifactList
                            .filter((a) => a.draft && a.messageIndex === index)
                            .map((a) => (
                              <DraftCard
                                key={a.id}
                                artifact={a}
                                context={operationContext}
                                onApply={chat.readOnly ? null : chat.applyDraft}
                                onDecide={
                                  chat.readOnly
                                    ? null
                                    : (messageIndex, draftIndex, decision) =>
                                        chat.decideProposal(messageIndex, draftIndex, decision, approval)
                                }
                                onPreview={openArtifact}
                              />
                            ))}
                        </div>
                        <div className="message-actions">
                          <MessageTime messages={messages} index={index} />
                          <CopyButton
                            value={copiedReply(
                              message,
                              chat.generation,
                              chat.live.activity,
                            )}
                            label="复制回复"
                          />
                          <MessageInfo message={message} sessionExecutor={chat.session?.executor} />
                          {!chat.local && !chat.readOnly && message.generationId && !message.failure ? <GenerationDiagnostics sessionId={chat.session.id} generationId={message.generationId} compact /> : null}
                        </div>
                      </>
                    ) : null}
                  </article>
                )
            }
          >
              {/* The live reply belongs right under its question. Alerts stay
                  last, so a finished reply does not jump above them. */}
              {chat.busy ? (
                <LiveMessage live={chat.live} generation={chat.generation} projectId={chat.project || ""} local={chat.local} readOnly={chat.readOnly} />
              ) : chat.generation &&
                !generationStored(messages, chat.generation) &&
                !["completed", "running"].includes(chat.generation.status) &&
                !messages.at(-1)?.unfinished &&
                (chat.live.activity?.length || chat.live.answer) ? (
                <LiveMessage
                  live={chat.live}
                  generation={chat.generation}
                  projectId={chat.project || ""}
                  finished
                  local={chat.local}
                  readOnly={chat.readOnly}
                />
              ) : null}
              <NativeApprovalPanel chat={chat} onChange={() => {
                if (follow.current && scroll.current)
                  scroll.current.scrollTop = scroll.current.scrollHeight;
              }} />
              {!chat.local && !chat.busy && chat.generation?.failure && !messages.some((m) => m.generationId === chat.generation.id && m.failure) ? <GenerationDiagnostics sessionId={chat.session?.id} generationId={chat.generation.id} failure={chat.generation.failure} onCLIInstall={chat.adoptCLIInstall} readOnly={chat.readOnly} /> : null}
              {!chat.local && !chat.readOnly && !chat.busy && chat.generation?.id && chat.generation.status === "cancelled" && !chat.generation.failure && !messages.some((m) => m.generationId === chat.generation.id) ? <GenerationDiagnostics sessionId={chat.session?.id} generationId={chat.generation.id} compact /> : null}
              <RunAlerts
                runs={conversationRuns}
                user={chat.user}
                users={chat.users}
                readOnly={chat.readOnly}
                onChanged={() => setRunsRefresh((n) => n + 1)}
                onOpenNode={(run, nodeId) =>
                  openArtifact({
                    kind: "run",
                    id: run.id,
                    runId: run.id,
                    name: run.workflowSnapshot?.name || "SOP 运行",
                    nodeId,
                  })
                }
                onAsk={(item) => {
                  setText(
                    `运行 ${item.runId} 的「${item.nodeName}」节点${item.kind === "failed" ? "失败了" : "在等待人工确认"}，帮我分析具体卡在哪里、原因是什么、需要谁做什么。`,
                  );
                  document
                    .querySelector('textarea[aria-label="消息"]')
                    ?.focus();
                }}
              />
          </MessageHistory>
        ) : (
          <HomeWelcome
            onOpenView={navigate}
            collabInbox={collabInbox}
            workspaceSessions={chat.workspaceSessions || []}
            onNotifyWorkspaceSession={async (ws) => {
              if (!ws?.id) return;
              const key = `ws:${ws.id}`;
              setCollabActionBusy(key);
              setCollabActionErrors((prev) => ({ ...prev, [key]: "" }));
              try {
                await write(`/api/collab/workspace-sessions/${encodeURIComponent(ws.id)}/notify`, {
                  projectId: ws.projectId || "",
                });
                toast("已推送关键工作进展到项目飞书/通知机器人");
              } catch (err) {
                setCollabActionErrors((prev) => ({
                  ...prev,
                  [key]: err?.message || "推送到飞书失败，请检查项目机器人配置",
                }));
              } finally {
                setCollabActionBusy("");
              }
            }}
            collabActionBusy={collabActionBusy}
            collabActionErrors={collabActionErrors}
            onAcceptTakeover={handleHomeAcceptTakeover}
            onApproveReview={handleHomeApproveReview}
            onReturnRework={handleHomeReturnRework}
            onAcceptDelivery={handleHomeAcceptDelivery}
            onStartTask={() => {
              setHandoffForceOpen(true);
              setTimeout(() => {
                const el = input.current;
                if (el) {
                  el.focus?.();
                  const len = el.value?.length || 0;
                  el.setSelectionRange?.(len, len);
                }
              }, 20);
            }}
            hasProjects={(chat.projects || []).length > 0}
            onCreateProject={(intent) => {
              pendingQuickIntentRef.current = typeof intent === "string" ? intent : "";
              setQuickAccessMode("create");
              setQuickAccessOpen(true);
            }}
          />
        )}
        <div className="composer-region" style={{ paddingBottom: 56 }}>
          <div className="composer-column">
            {chat.error && !(chat.generation?.failure && chat.error === chat.generation.error) ? (
              <div role="alert" className="chat-error">
                <span>{chat.error}</span>
                <CredentialAction text={chat.error} />
                <CLIInstallAction text={chat.error} onResult={chat.adoptCLIInstall} />
                <IconButton label="关闭提示" onClick={() => chat.setError("")}>
                  <HarnessIcon name="close" size={15} />
                </IconButton>
              </div>
            ) : null}
            {needsExecutor && (conversationStarted || (chat.machines || []).some((m) => (!m.ownerUserId || m.ownerUserId === chat.user?.id) && (m.runtimes || []).some((rt) => ["codex", "claude-code", "agy"].includes(rt.provider) && rt.authMode !== "personal"))) ? (() => {
              const isPlatformAdmin =
                chat.user?.role === "admin" ||
                !!chat.user?.isPlatformAdmin ||
                !!chat.user?.platformAdmin;
              const selectableMachines = (chat.machines || []).filter(
                (m) =>
                  (!m.ownerUserId || m.ownerUserId === chat.user?.id) &&
                  (m.runtimes || []).some((rt) =>
                    ["codex", "claude-code", "agy"].includes(rt.provider) && rt.authMode !== "personal",
                  ),
              );
              const onlineCompanions = chat.onlineCollabDevices || [];
              const ownOnlineCompanions = onlineCompanions.filter((d) => d && d.ownedByMe === true);
              const knownPeerOnlineCompanions = onlineCompanions.filter(
                (d) => d && d.ownedByMe !== true && Number(d.ownerUserId || 0) > 0,
              );
              const unknownOwnerCompanions = onlineCompanions.filter(
                (d) => d && d.ownedByMe !== true && !(Number(d.ownerUserId || 0) > 0),
              );
              const formatDevNames = (list) =>
                list
                  .slice(0, 2)
                  .map((d) => d.name || d.id)
                  .filter(Boolean)
                  .join("、");
              const ownCompanionNames = formatDevNames(ownOnlineCompanions);
              const peerCompanionNames = formatDevNames(knownPeerOnlineCompanions);
              const unknownOwnerNames = formatDevNames(unknownOwnerCompanions);
              const hasOwnCompanions = selectableMachines.length === 0 && ownOnlineCompanions.length > 0;
              const hasPeerCompanionsOnly =
                selectableMachines.length === 0 && !hasOwnCompanions && knownPeerOnlineCompanions.length > 0;
              const hasUnknownOwnerCompanionsOnly =
                selectableMachines.length === 0 &&
                !hasOwnCompanions &&
                !hasPeerCompanionsOnly &&
                unknownOwnerCompanions.length > 0;
              const companionInfoOnly = selectableMachines.length === 0;
              return (
                <div
                  className="credential-notice"
                  role="status"
                  style={
                    companionInfoOnly
                      ? {
                          flexWrap: "wrap",
                          gap: 8,
                          background: "var(--surface, #f8fafc)",
                          borderColor: "var(--line, #cbd5e1)",
                          color: "var(--text, #191c1f)",
                        }
                      : { flexWrap: "wrap", gap: 8 }
                  }
                >
                  <HarnessIcon name="terminal" size={16} aria-hidden="true" />
                  {selectableMachines.length > 0 ? (
                    <>
                      <span>请选择一个执行器即可开始对话</span>
                      <select
                        aria-label="选择执行器"
                        defaultValue=""
                        onChange={async (e) => {
                          const val = e.target.value;
                          if (!val) return;
                          const [mId, provider] = val.split("::");
                          if (mId && chat.selectMachine) await chat.selectMachine(mId);
                          if (provider && chat.setExecutor) chat.setExecutor(provider);
                        }}
                        style={{
                          padding: "4px 10px",
                          borderRadius: 7,
                          border: "1px solid var(--line, #cbd5e1)",
                          background: "var(--panel, #fff)",
                          color: "var(--text, #191c1f)",
                          fontSize: 12.5,
                          cursor: "pointer",
                        }}
                      >
                        <option value="" disabled>选择执行器…</option>
                        {selectableMachines.flatMap((m) =>
                          (m.runtimes || [])
                            .filter((rt) => ["codex", "claude-code", "agy"].includes(rt.provider) && rt.authMode !== "personal")
                            .map((rt) => (
                              <option key={`${m.id}::${rt.provider}`} value={`${m.id}::${rt.provider}`}>
                                {`${m.name || m.id} · ${rt.provider}`}
                              </option>
                            )),
                        )}
                      </select>
                    </>
                  ) : hasOwnCompanions ? (
                    <>
                      <span>
                        你的执行设备 {ownCompanionNames || `${ownOnlineCompanions.length} 台`} 已在线，可直接发起需求并追踪执行（输入内容将带入协作私有草稿）；自由对话需管理员配置云端执行器。
                      </span>
                      <button
                        type="button"
                        onClick={openCollabWithHomeDraft}
                      >
                        前往协作文档
                      </button>
                      {isPlatformAdmin ? (
                        <button
                          type="button"
                          onClick={() => openCredentialSettings("executors")}
                        >
                          配置执行器
                        </button>
                      ) : null}
                    </>
                  ) : hasPeerCompanionsOnly ? (
                    <>
                      <span>
                        已有同事的执行电脑在线（{peerCompanionNames || `${knownPeerOnlineCompanions.length} 台`}），你当前无本机设备，可直接发起需求并请同事接手；自由对话需管理员配置云端执行器。
                      </span>
                      <button
                        type="button"
                        onClick={openCollabWithHomeDraft}
                      >
                        前往协作文档
                      </button>
                      {isPlatformAdmin ? (
                        <button
                          type="button"
                          onClick={() => openCredentialSettings("executors")}
                        >
                          配置执行器
                        </button>
                      ) : null}
                    </>
                  ) : hasUnknownOwnerCompanionsOnly ? (
                    <>
                      <span>
                        已有在线执行设备（{unknownOwnerNames || `${unknownOwnerCompanions.length} 台`}，归属待确认，暂不视为你的本机），可在「协作文档」查看可用设备或请同事接手；自由对话需管理员配置云端执行器。
                      </span>
                      <button
                        type="button"
                        onClick={openCollabWithHomeDraft}
                      >
                        前往协作文档
                      </button>
                      {isPlatformAdmin ? (
                        <button
                          type="button"
                          onClick={() => openCredentialSettings("executors")}
                        >
                          配置执行器
                        </button>
                      ) : null}
                    </>
                  ) : (
                    <>
                      <span>
                        当前暂无在线执行设备，可先前往「协作文档」起草需求，或在本机启动并登录 Companion 后开始处理；自由对话需管理员配置云端执行器。
                      </span>
                      <button
                        type="button"
                        onClick={openCollabWithHomeDraft}
                      >
                        前往协作文档
                      </button>
                      {isPlatformAdmin ? (
                        <button
                          type="button"
                          onClick={() => openCredentialSettings("executors")}
                        >
                          配置执行器
                        </button>
                      ) : null}
                    </>
                  )}
                </div>
              );
            })() : null}
            {chat.readOnly ? (
              <div className="readonly-notice" role="status">
                <HarnessIcon name="eye" size={16} aria-hidden="true" />
                <span>
                  你不是「{projectName}
                  」的成员，只能查看这个会话。加入项目后可以继续聊。
                </span>
              </div>
            ) : (
              <div
                className="composer-stack"
                onDragOver={(e) => e.preventDefault()}
                onDrop={(e) => {
                  e.preventDefault();
                  void upload([...e.dataTransfer.files]);
                }}
              >
                {!conversationStarted ? (
                <div className="composer-context">
                  {hasComposerExecutor || (chat.machines || []).length > 0 ? (
                    <>
                      <ExecutionMachinePicker chat={chat} onManage={() => navigate("runners")} />
                      <ChevronRightSmall />
                    </>
                  ) : null}
                  <div className="menu-anchor">
                    <button
                      ref={projectPicker}
                      className={`context-pill project-picker${chat.projectId || !chat.activeId ? "" : " is-unset"}`}
                      title="在首页直接说出项目名即可自动匹配；也可手动指定项目"
                      aria-label="选择项目"
                      aria-haspopup="listbox"
                      aria-expanded={menu?.type === "project"}
                      onClick={() =>
                        setMenu(
                          menu?.type === "project" ? null : { type: "project" },
                        )
                      }
                    >
                      <HarnessIcon name="folder" size={14} />
                      <span>
                        {chat.projectId
                          ? projectName
                          : chat.activeId
                            ? "绑定项目"
                            : "自动匹配项目"}
                      </span>
                      <HarnessIcon name="chevron-down" size={12} />
                    </button>
                    <SelectMenu
                      open={menu?.type === "project"}
                      label="项目"
                      value={chat.projectId}
                      options={projectOptions}
                      onSelect={chooseProject}
                      onClose={closeMenu}
                      anchorRef={projectPicker}
                      searchable
                      emptyText="没有匹配的项目"
                      actions={projectActions}
                    />
                  </div>
                  {showEnvironmentPicker && chat.projectId ? <ChevronRightSmall /> : null}
                  {showEnvironmentPicker ? <SandboxPicker chat={chat} onCreate={() => navigate("sandboxes", { action: "create", projectId: chat.projectId })} /> : null}
                </div>
                ) : null}
                <QueuedMessages
                  items={chat.queue}
                  steering={chat.steering}
                  held={chat.queueHeld}
                  busy={chat.busy}
                  readOnly={chat.readOnly}
                  onEdit={editQueued}
                  onRemove={chat.removeQueued}
                  onResume={chat.resumeQueue}
                  onSendNow={chat.sendNow}
                />
                {!conversationStarted && !chat.local && (handoffForceOpen || (text.trim() && text.trim() !== handoffDismissedText)) ? (
                  <HomeHandoffBar
                    text={text}
                    projects={chat.projects}
                    users={chat.users}
                    currentUser={chat.user}
                    activeProjectId={chat.projectId}
                    sourceIssue={(() => {
                      const ref = (references || []).find((r) => r && r.type === "issue" && r.id);
                      const id = ref?.id || issueDraft?.issueId || "";
                      return id ? (issueSourceMetaRef.current[id] || { id }) : null;
                    })()}
                    forceOpen={handoffForceOpen}
                    onDismiss={() => {
                      setHandoffForceOpen(false);
                      setHandoffDismissedText(text.trim());
                    }}
                    onSubmitted={() => {
                      setHandoffForceOpen(false);
                      setHandoffDismissedText("");
                      setText("");
                      setAttachments([]);
                      setReferences([]);
                      clearDraftIfUnchanged(draftKey, draftSnapshot({ text, attachments, references }));
                      if (input.current) input.current.style.height = "";
                      void chat.refreshCollabInbox?.();
                    }}
                  />
                ) : null}
                <div className="composer">
                  <MentionPicker
                    ref={mentionPicker}
                    key={chat.projectId}
                    projectId={chat.projectId}
                    trigger={mention}
                    editor={input}
                    users={chat.users}
                    onSelect={addReference}
                    onClose={() => setMention(null)}
                    issueId={chat.issueId}
                    canManageIssue={!!chat.projectId && !chat.busy && (!chat.activeId || !!chat.session) && !chat.session?.shared && !chat.readOnly}
                    onManageIssue={() => {
                      setMention(null);
                      setIssueContextOpen(true);
                    }}
                  />
                  {attachments.length || pendingAttachments.length || references.length ? (
                    <div className="composer-attachments">
                      {pendingAttachments.map((a) => (
                        <span
                          key={a.id}
                          className="composer-attachment-thumb is-uploading"
                          title={`正在上传 ${a.name}`}
                        >
                          <span className="composer-attachment-preview">
                            <img src={a.previewURL} alt={a.name} />
                          </span>
                          <span className="composer-attachment-progress" />
                        </span>
                      ))}
                      {attachments.map((a) => {
                        const image = a.mimeType?.startsWith("image/");
                        const url = composerPreviewURL(a);
                        return image ? (
                          <span key={a.id} className="composer-attachment-thumb">
                            <button
                              type="button"
                              className="composer-attachment-preview"
                              title={`${a.name} · 点击查看大图`}
                              aria-label={`查看图片 ${a.name}`}
                              onClick={() =>
                                setImagePreview({ src: url, name: a.name })
                              }
                            >
                              <img src={url} alt={a.name} />
                            </button>
                            <button
                              type="button"
                              className="composer-attachment-remove"
                              aria-label={`移除 ${a.name}`}
                              title={`移除 ${a.name}`}
                              onClick={() => removeAttachment(a)}
                            >
                              <HarnessIcon name="close" size={11} />
                            </button>
                          </span>
                        ) : (
                          <span
                            key={a.id}
                            className="composer-attachment-file"
                          >
                            <HarnessIcon name="paperclip" size={13} />
                            <span className="composer-attachment-name">
                              {a.name}
                            </span>
                            {a.size ? (
                              <small>{formatFileSize(a.size)}</small>
                            ) : null}
                            <button
                              aria-label={`移除 ${a.name}`}
                              onClick={() => removeAttachment(a)}
                            >
                              <HarnessIcon name="close" size={13} />
                            </button>
                          </span>
                        );
                      })}
                      {references.map((ref) => (
                        <span
                          key={ref.type + ref.id}
                          className={`composer-attachment-file${ref.type === "element" ? " is-element" : ""}`}
                          title={ref.type === "element" ? elementTitle(ref) : undefined}
                        >
                          {ref.type === "element" ? (
                            <HarnessIcon name="crosshair" size={13} />
                          ) : (
                            "@"
                          )}
                          {ref.name || ref.id}
                          <button
                            aria-label={`移除引用 ${ref.name || ref.id}`}
                            onClick={() => {
                              setReferences((old) =>
                                old.filter(
                                  (x) => x.id !== ref.id || x.type !== ref.type,
                                ),
                              );
                              setText((old) =>
                                old.replace(`@${ref.name || ref.id} `, ""),
                              );
                              setMention(null);
                            }}
                          >
                            <HarnessIcon name="close" size={13} />
                          </button>
                        </span>
                      ))}
                    </div>
                  ) : null}
                  <textarea
                    ref={input}
                    aria-label="消息"
                    rows={2}
                    placeholder={
                      chat.activeId
                        ? "告诉我接下来想做点什么"
                        : "直接输入要交给同事的事（说出项目、执行人和复核人即可自动识别，无需先选项目）"
                    }
                    value={text}
                    aria-expanded={!!mention}
                    onChange={(e) => {
                      setText(e.target.value);
                      if (handoffDismissedText && e.target.value.trim() !== handoffDismissedText) {
                        setHandoffDismissedText("");
                      }
                      setReferences((old) =>
                        old.filter(
                          (ref) =>
                            !text.includes(`@${ref.name || ref.id}`) ||
                            e.target.value.includes(`@${ref.name || ref.id}`),
                        ),
                      );
                      setMention(
                        e.nativeEvent.isComposing
                          ? null
                          : mentionAt(
                              e.target.value,
                              e.target.selectionStart,
                              references,
                            ),
                      );
                      e.target.style.height = "auto";
                      e.target.style.height =
                        Math.min(e.target.scrollHeight, 220) + "px";
                    }}
                    onCompositionEnd={(e) =>
                      setMention(
                        mentionAt(
                          e.target.value,
                          e.target.selectionStart,
                          references,
                        ),
                      )
                    }
                    onClick={(e) =>
                      setMention(
                        mentionAt(
                          e.target.value,
                          e.target.selectionStart,
                          references,
                        ),
                      )
                    }
                    onPaste={(e) => {
                      const files = [...e.clipboardData.items]
                        .filter((i) => i.kind === "file")
                        .map((i) => i.getAsFile())
                        .filter(Boolean);
                      if (files.length) {
                        e.preventDefault();
                        void upload(files);
                      }
                    }}
                    onKeyDown={(e) => {
                      if (mention && mentionPicker.current?.keyDown(e)) return;
                      if (
                        e.key === "Enter" &&
                        !e.shiftKey &&
                        !e.nativeEvent.isComposing
                      ) {
                        e.preventDefault();
                        void submit();
                      }
                    }}
                  />
                  <footer className="composer-toolbar">
                    <div className="menu-anchor">
                      <IconButton
                        label="添加"
                        disabled={uploading}
                        aria-haspopup="menu"
                        aria-expanded={menu?.type === "add"}
                        onClick={() =>
                          setMenu(menu?.type === "add" ? null : { type: "add" })
                        }
                      >
                        <HarnessIcon name="plus" size={20} />
                      </IconButton>
                      {menu?.type === "add" ? (
                        <Menu
                          label="添加到消息"
                          className="above"
                          onClose={closeMenu}
                        >
                          <button
                            role="menuitem"
                            onClick={() => {
                              fileInput.current.click();
                              closeMenu();
                            }}
                          >
                            <HarnessIcon name="paperclip" size={15} />
                            上传图片或文件
                          </button>
                          <button role="menuitem" onClick={openReferences}>
                            <HarnessIcon name="connector" size={15} />
                            引用项目资产
                          </button>
                          <button role="menuitem" onClick={() => {
                            closeMenu();
                            setDialog({ type: "advanced" });
                          }}>
                            <HarnessIcon name="settings" size={15} />
                            高级设置
                          </button>
                        </Menu>
                      ) : null}
                    </div>
                    <input
                      ref={fileInput}
                      type="file"
                      multiple
                      hidden
                      onChange={(e) => {
                        void upload([...e.target.files]);
                        e.target.value = "";
                      }}
                    />
                    {hasComposerExecutor && chat.executors.length > 0 && !pinnedExecutor && !chat.submitting ? (
                      <PermissionPicker
                        label="CLI"
                        disabled={composerLoading}
                        options={chat.executors.map((executor) => {
                          const brand = engineBrand(executor.id);
                          return {
                            ...executor,
                            glyph: hasProviderLogo(brand)
                              ? <ModelProviderIcon brand={brand} size={16} />
                              : null,
                          };
                        })}
                        value={chat.executor}
                        onSelect={(id) => {
                          chat.setExecutor(id);
                          input.current?.focus();
                        }}
                        open={menu?.type === "executor"}
                        onOpenChange={(open) => setMenu(open ? { type: "executor" } : null)}
                      />
                    ) : null}
                    <ModelPicker
                      models={hasComposerExecutor ? chat.models : []}
                      disabled={composerLoading || !hasComposerExecutor}
                      value={chat.model}
                      label={modelLabel}
                      open={menu?.type === "model"}
                      onOpenChange={(open) => setMenu(open ? { type: "model" } : null)}
                      onSelect={(id) => {
                        chat.setModel(id);
                        input.current?.focus();
                      }}
                    />
                    {proMode ? (
                      <>
                        <PermissionPicker
                          label="思考强度"
                          disabled={composerLoading || !hasComposerExecutor}
                          options={effortOptions(selectedModel)}
                          value={chat.effort}
                          onSelect={chat.setEffort}
                          open={menu?.type === "effort"}
                          onOpenChange={(open) => setMenu(open ? { type: "effort" } : null)}
                        />
                        <PermissionPicker
                          disabled={sessionLoading}
                          value={approval}
                          onSelect={setApproval}
                          open={menu?.type === "approval"}
                          onOpenChange={(open) => setMenu(open ? { type: "approval" } : null)}
                        />
                      </>
                    ) : null}
                    <span className="toolbar-spacer" />
                    {uploading ? (
                      <span className="upload-status">上传中…</span>
                    ) : null}
                    {chat.busy ? (
                      <button
                        className="send-button stop"
                        aria-label="停止生成"
                        title="停止并保留已经生成的内容；排队的消息会暂停发送"
                        disabled={
                          chat.submitting || chat.stopping || chat.generation?.status !== "running"
                        }
                        onClick={chat.stop}
                      >
                        <HarnessIcon name="chat-stop" size={14} />
                      </button>
                    ) : null}
                    {proMode && chat.session?.groupMode && chat.session?.mentionOnly && !chat.readOnly ? (
                      <button
                        type="button"
                        disabled={!text.trim() || !hasComposerExecutor || chat.submitting || composerLoading || uploading}
                        onClick={() => submit(true)}
                        title={
                          hasAIMention(text, chat.users, references) || attachments.length > 0
                            ? "已附带文件或 @AI/角色，发送后将交由 AI 处理"
                            : "平时直接发送仅团队讨论；点击此处立即唤醒 AI 执行"
                        }
                        style={{
                          padding: "4px 9px",
                          borderRadius: 7,
                          border: "1px solid var(--accent, #684ce9)",
                          background: hasAIMention(text, chat.users, references) || attachments.length > 0
                            ? "var(--accent, #684ce9)"
                            : "color-mix(in srgb, var(--accent, #684ce9) 12%, transparent)",
                          color: hasAIMention(text, chat.users, references) || attachments.length > 0
                            ? "#fff"
                            : "var(--accent, #4f46e5)",
                          fontSize: 12,
                          fontWeight: 600,
                          whiteSpace: "nowrap",
                          flexShrink: 0,
                          cursor: "pointer",
                        }}
                      >
                        @AI 执行
                      </button>
                    ) : null}
                    {!chat.busy || text.trim() || attachments.length ? (
                      <button
                        className="send-button"
                        aria-label={chat.busy ? "排队发送" : "发送消息"}
                        title={
                          chat.busy
                            ? "当前回复结束后自动发送"
                            : canHandoffHomeToCollab
                              ? "发送（已识别同事与项目时直接发起协作）"
                              : undefined
                        }
                        disabled={
                          noteSending ||
                          !chat.ready ||
                          (!chat.session?.mentionOnly && !hasComposerExecutor && !canHandoffHomeToCollab) ||
                          chat.submitting ||
                          chat.machineSaving ||
                          composerLoading ||
                          (!text.trim() && !attachments.length) ||
                          (canHandoffHomeToCollab && !text.trim()) ||
                          uploading
                        }
                        onClick={() => submit(false)}
                      >
                        <HarnessIcon name="chat-send" size={20} />
                      </button>
                    ) : null}
                  </footer>
                </div>
              </div>
            )}
          </div>
        </div>
      </main>
      {artifactPresence.mounted ? (
        <Suspense fallback={null}>
        <ArtifactPanel
          open={artifactPanelVisible}
          operationContext={operationContext}
          artifacts={artifactList}
          runs={conversationRuns}
          selected={
            artifactList.find((a) => a.id === selectedArtifact?.id) ||
            selectedArtifact
          }
          setSelected={setSelectedArtifact}
          chat={chat}
          view={panelView}
          onViewChange={setPanelView}
          workspaceChanges={workspaceChanges}
          workspaceRunId={workspaceRunId}
          browserRequest={browserRequest}
          onBrowserRequestHandled={browserRequestHandled}
          onAddElement={chat.readOnly ? null : addElementReference}
          onClose={closeArtifactPanel}
        />
        </Suspense>
      ) : null}
      <IssueContext
        chat={chat}
        open={issueContextOpen}
        onClose={() => {
          setIssueContextOpen(false);
          requestAnimationFrame(() => input.current?.focus());
        }}
        hideTrigger
      />
      {dialog ? (
        <Dialog
          title={
            {
              search: "搜索会话",
              rename: "重命名会话",
              delete: "删除会话",
              edit: dialog.fork ? "创建分支" : "编辑消息",
              settings: "设置",
              advanced: "高级设置",
            }[dialog.type]
          }
          onClose={closeDialog}
          footer={
            ["rename", "edit", "delete"].includes(dialog.type) ? (
              <>
                <button className="quiet-button" onClick={closeDialog}>
                  取消
                </button>
                <button
                  className={
                    dialog.type === "delete"
                      ? "danger-button"
                      : "primary-button"
                  }
                  onClick={async () => {
                    if (dialog.type === "delete") {
                      await chat.remove(dialog.session.id);
                      closeDialog();
                    } else if (dialog.type === "rename") {
                      if (
                        await chat.rename(
                          dialog.session.id,
                          dialog.value.trim(),
                        )
                      )
                        closeDialog();
                    } else {
                      const stored = await chat.edit(
                        dialog.index,
                        dialog.value,
                        dialog.fork,
                      );
                      if (stored) {
                        closeDialog();
                        const mode = normalizeApprovalMode(readApproval(sessionApprovalScope(stored)).mode);
                        await chat.regenerate(stored, mode);
                      }
                    }
                  }}
                  disabled={dialog.type !== "delete" && !dialog.value?.trim()}
                >
                  {dialog.type === "delete"
                    ? "删除"
                    : dialog.type === "rename"
                      ? "保存"
                      : dialog.fork
                        ? "创建并继续"
                        : "保存并重新生成"}
                </button>
              </>
            ) : dialog.type === "advanced" ? (
              <button className="primary-button" onClick={closeDialog}>完成</button>
            ) : null
          }
        >
          {dialog.type === "search" ? (() => {
            const flatResults = searchGroups.flatMap((g) => g.sessions);
            const activeFlatIdx = flatResults.length ? Math.min(searchIdx, flatResults.length - 1) : -1;
            const activeSessionId = activeFlatIdx >= 0 ? flatResults[activeFlatIdx]?.id : null;
            return (
            <>
              <label className="dialog-search">
                <HarnessIcon name="search" size={17} />
                <input
                  autoFocus
                  aria-label="搜索会话名称"
                  placeholder="搜索会话名称或项目（↑↓ 选择，Enter 打开）"
                  value={query}
                  onChange={(e) => { setQuery(e.target.value); setSearchIdx(0); }}
                  onKeyDown={(e) => {
                    if (!flatResults.length) return;
                    if (e.key === "ArrowDown") {
                      e.preventDefault();
                      setSearchIdx((i) => (i + 1) % flatResults.length);
                    } else if (e.key === "ArrowUp") {
                      e.preventDefault();
                      setSearchIdx((i) => (i - 1 + flatResults.length) % flatResults.length);
                    } else if (e.key === "Enter" && activeSessionId) {
                      e.preventDefault();
                      chat.open(activeSessionId);
                      closeDialog();
                      setQuery("");
                    }
                  }}
                />
              </label>
              <div className="search-results">
                {searchGroups.map((group) => (
                  <section
                    key={group.projectId}
                    aria-label={`${group.name}的搜索结果`}
                  >
                    <div className="date-label">{group.name}</div>
                    {group.sessions.map((s) => (
                      <button
                        key={s.id}
                        className={s.id === activeSessionId ? "active" : undefined}
                        style={s.id === activeSessionId ? { background: "var(--surface-hover, rgba(99,102,241,0.10))" } : undefined}
                        onClick={() => {
                          chat.open(s.id);
                          closeDialog();
                          setQuery("");
                        }}
                      >
                        <HarnessIcon name="new-request" size={16} />
                        <span>
                          {s.displayTitle || s.title}
                          <small>
                            {sessionProjectName(s.projectId, chat.projects)}
                            {s.archived ? " · 已归档" : ""}
                          </small>
                        </span>
                      </button>
                    ))}
                  </section>
                ))}
                {!searchGroups.length ? (
                  <p className="end-label">没有匹配的会话</p>
                ) : null}
              </div>
            </>
            );
          })() : dialog.type === "rename" ? (
            <label className="field">
              会话名称
              <input
                autoFocus
                value={dialog.value}
                onChange={(e) =>
                  setDialog({ ...dialog, value: e.target.value })
                }
                onKeyDown={async (e) => {
                  if (
                    e.key === "Enter" &&
                    dialog.value.trim() &&
                    (await chat.rename(dialog.session.id, dialog.value.trim()))
                  )
                    closeDialog();
                }}
              />
            </label>
          ) : dialog.type === "delete" ? (
            <p>
              删除“{dialog.session.title}”的聊天记录？本对话里还没提交 MR
              的需求单会一并删除，已提交 MR 的需求和已保存的 SOP 会保留。
            </p>
          ) : dialog.type === "edit" ? (
            <>
              <textarea
                className="edit-message"
                autoFocus
                value={dialog.value}
                onChange={(e) =>
                  setDialog({ ...dialog, value: e.target.value })
                }
              />
              <p className="muted">
                {dialog.fork
                  ? "创建独立分支，保留原会话。"
                  : "这条消息之后的对话会重新生成，已执行的平台操作不会因此撤回。"}
              </p>
            </>
          ) : dialog.type === "advanced" ? (
            <>
              <p className="muted">默认自动使用项目配置的环境，无需选择。以下设置只影响你的界面。</p>
              <label className="settings-row">
                <span>显示运行环境选择</span>
                <HarnessSelect
                  ariaLabel="高级环境选项"
                  value={showEnvironmentPicker ? "show" : "hide"}
                  onChange={(e) => changeEnvironmentVisibility(e.target.value === "show")}
                  options={[{ value: "hide", label: "隐藏（默认）" }, { value: "show", label: "显示" }]}
                />
              </label>
              <p className="muted">开启后，可在项目旁调整对话的运行环境。隐藏入口不会改变已选环境或已有工作区。</p>
            </>
          ) : dialog.type === "settings" ? (
            <>
              <label className="settings-row">
                <span>外观</span>
                <HarnessSelect
                  value={theme}
                  ariaLabel="外观"
                  onChange={(e) => setTheme(e.target.value)}
                  options={THEME_OPTIONS}
                />
              </label>
              <button
                className="settings-row"
                onClick={() => navigate("settings")}
              >
                <span>个人配置与模型凭据</span>
                <ChevronRightSmall />
              </button>
              <button
                className="settings-row"
                onClick={() => navigate("runners")}
              >
                <span>执行机器</span>
                <ChevronRightSmall />
              </button>
              <small className="muted">
                {chat.user?.chineseName || chat.user?.loginName}
              </small>
            </>
          ) : null}
        </Dialog>
      ) : null}
      {imagePreview ? (
        <ImageLightbox
          src={imagePreview.src}
          alt={imagePreview.name}
          onClose={() => setImagePreview(null)}
        />
      ) : null}
      {quickAccessOpen ? (
        <Suspense fallback={null}>
          <QuickAccessWizard
            open={quickAccessOpen}
            initialProjectMode={quickAccessMode}
            runners={chat.runners}
            user={chat.user}
            projects={chat.projects}
            projectId={chat.projectId}
            defaultModel={chat.model}
            sponsoredModel={chat.sponsoredModel}
            sponsoredModels={chat.sponsoredModels}
            onClose={() => {
              setQuickAccessMode("auto");
              closeQuickAccess();
            }}
            onOpenView={(view) => navigate(view)}
            onCredentialsSaved={chat.refreshCredentials}
            onCompleted={async (nextProjectId) => {
              const savedIntent = pendingQuickIntentRef.current;
              pendingQuickIntentRef.current = "";
              await chat.refresh();
              if (nextProjectId) await chat.selectProject(nextProjectId);
              if (savedIntent && savedIntent !== "start-task") {
                navigate(savedIntent, nextProjectId ? { projectId: nextProjectId } : {});
              } else if (savedIntent === "start-task") {
                setTimeout(() => input.current?.focus?.(), 80);
              }
            }}
          />
        </Suspense>
      ) : null}
      {createGroupOpen ? (
        <CreateGroupModal
          open={createGroupOpen}
          projects={chat.projects}
          defaultProjectId={chat.projectId}
          users={chat.users}
          onClose={() => setCreateGroupOpen(false)}
          onCreated={(created) => {
            if (created?.id) {
              chat.refreshSessions?.();
              chat.open(created.id);
            }
          }}
        />
      ) : null}
      {groupModalOpen ? (
        <GroupCollabModal
          open={groupModalOpen}
          session={chat.session}
          projectId={chat.projectId}
          users={chat.users}
          onClose={() => setGroupModalOpen(false)}
          onUpdated={(next) => {
            chat.setSession(next);
            chat.refreshSessions?.();
          }}
        />
      ) : null}
      {handoffTarget ? (() => {
        const isExisting = Boolean(handoffTarget.existingTopicId);
        const isResolved = isExisting && handoffTarget.existingStage === "resolved";
        const titleChanged = isExisting && handoffTarget.title.trim() !== String(handoffTarget.origTitle || "").trim();
        const docChanged = isExisting && handoffTarget.docMarkdown !== String(handoffTarget.origDoc || "");
        const critChanged = isExisting && handoffTarget.acceptanceCriteria !== String(handoffTarget.origCriteria || "");
        const hasChanges = titleChanged || docChanged || critChanged;
        const projName = (chat.projects || []).find((p) => p.id === handoffTarget.projectId)?.name || handoffTarget.projectId;
        const toolOptions = [
          { value: "", label: "自动匹配（默认）" },
          { value: "codex", label: "Codex" },
          { value: "claude", label: "Claude Code" },
        ];
        const refreshExisting = async () => {
          if (!handoffTarget.sourceRef) return;
          setHandoffSaving(true);
          setHandoffError("");
          try {
            const qs = new URLSearchParams({ sourceRef: handoffTarget.sourceRef });
            if (handoffTarget.projectId) qs.set("projectId", handoffTarget.projectId);
            const r = await fetch(`/api/collab/topics/by-source?${qs.toString()}`, {
              credentials: "same-origin",
              headers: { accept: "application/json" },
            });
            const data = await r.json().catch(() => null);
            const fresh = Array.isArray(data?.items) ? data.items.find((x) => x?.sourceRef === handoffTarget.sourceRef) : null;
            if (fresh?.topic?.id) {
              const t = fresh.topic;
              setGroupSourceTopics((prev) => ({ ...prev, [handoffTarget.sourceRef]: fresh }));
              setHandoffTarget((prev) => prev ? {
                ...prev,
                existingTopicId: t.id,
                existingStage: fresh.stage || (t.status === "resolved" ? "resolved" : "draft"),
                existingStageLabel: fresh.stageLabel || "已有议题",
                existingVersion: fresh.currentCandidateVersion || "",
                origTitle: t.title || "",
                origDoc: t.docMarkdown || "",
                origCriteria: t.acceptanceCriteria || "",
                title: t.title || prev.title,
                docMarkdown: t.docMarkdown || "",
                acceptanceCriteria: t.acceptanceCriteria || "",
                expectedUpdatedAt: t.updatedAt || "",
                expectedContextVersion: t.contextVersion || 0,
                dirty: false,
                sourceConflict: Boolean(fresh?.conflict),
                sourceConflictCount: Number(fresh?.conflictCount || 0),
                conflict: false,
              } : prev);
            }
          } catch (err) {
            setHandoffError(err?.message || "刷新最新内容失败");
          } finally {
            setHandoffSaving(false);
          }
        };
        return (
        <div
          role="dialog"
          aria-modal="true"
          aria-label={isResolved ? "已完成的协作任务" : (isExisting ? "已有协作议题" : "交给团队处理")}
          onClick={(e) => {
            if (e.target === e.currentTarget && !handoffSaving) setHandoffTarget(null);
          }}
          style={{
            position: "fixed",
            inset: 0,
            zIndex: 60,
            background: "rgba(15, 23, 42, 0.42)",
            display: "flex",
            alignItems: "center",
            justifyContent: "center",
            padding: 16,
          }}
        >
          <div
            style={{
              width: "100%",
              maxWidth: 540,
              maxHeight: "90vh",
              overflowY: "auto",
              borderRadius: 14,
              border: "1px solid var(--line, #e2e8f0)",
              background: "var(--surface, #fff)",
              color: "var(--text, #191c1f)",
              padding: 18,
              display: "flex",
              flexDirection: "column",
              gap: 10,
              boxSizing: "border-box",
            }}
          >
            <strong style={{ fontSize: 15 }}>
              {isResolved ? "已完成的协作任务" : (isExisting ? "已有协作议题 · 查看或更新" : "交给团队处理")}
            </strong>
            {isResolved ? (
              <>
                <div style={{ fontSize: 12, padding: "8px 10px", borderRadius: 8, background: "rgba(53, 156, 100, 0.12)", color: "#1d6f42", border: "1px solid rgba(53, 156, 100, 0.35)" }}>
                  已完成并验收{handoffTarget.existingVersion ? `（${handoffTarget.existingVersion}）` : ""} · 议题已关闭，重复进入不会自动重跑。
                </div>
                {handoffTarget.sourceConflict && handoffTarget.sourceConflictCount > 1 ? (
                  <div style={{ fontSize: 12, padding: "7px 10px", borderRadius: 8, background: "rgba(217, 119, 6, 0.12)", color: "#92400e", border: "1px solid rgba(217, 119, 6, 0.35)" }}>
                    检测到历史上有 {handoffTarget.sourceConflictCount} 条议题曾引用同一消息，当前打开最早创建的一条，请核对。
                  </div>
                ) : null}
                <div style={{ fontSize: 12.5 }}><strong>标题：</strong>{handoffTarget.title}</div>
                {projName ? <div style={{ fontSize: 12, color: "var(--muted, #5f6368)" }}>所属项目：{projName}</div> : null}
                {handoffTarget.acceptanceCriteria ? (
                  <div style={{ fontSize: 12, padding: "6px 9px", borderRadius: 8, background: "var(--surface-2, #f8fafc)", border: "1px solid var(--line, #e2e8f0)" }}>
                    <strong>验收约定：</strong>{handoffTarget.acceptanceCriteria}
                  </div>
                ) : null}
                {handoffTarget.reopenMode ? (
                  <>
                    <label style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                      新开一轮修改要求（必填）
                      <textarea
                        rows={3}
                        aria-label="新开一轮修改要求"
                        placeholder="请说明本轮需要修改或补充的具体要求"
                        value={handoffTarget.reopenReason}
                        onChange={(e) => setHandoffTarget((prev) => prev ? { ...prev, reopenReason: e.target.value } : prev)}
                        style={{ padding: "7px 10px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "var(--surface, #fff)", color: "var(--text, #191c1f)", font: "inherit", resize: "vertical" }}
                      />
                    </label>
                    <label style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                      执行工具
                      <HarnessSelect
                        ariaLabel="执行工具"
                        value={handoffTarget.tool || ""}
                        onChange={(e) => setHandoffTarget((prev) => prev ? { ...prev, tool: e.target.value } : prev)}
                        options={toolOptions}
                      />
                    </label>
                  </>
                ) : null}
              </>
            ) : (
              <>
                {isExisting ? (
                  <>
                    <div style={{ fontSize: 12, padding: "8px 10px", borderRadius: 8, background: "color-mix(in srgb, var(--accent, #684ce9) 10%, var(--surface, #fff))", border: "1px solid color-mix(in srgb, var(--accent, #684ce9) 35%, var(--line, #e2e8f0))" }}>
                      当前进度：{handoffTarget.existingStageLabel || "已有议题"}{handoffTarget.expectedContextVersion ? ` · v${handoffTarget.expectedContextVersion}` : ""}。如需补充要求，修改后点击「更新本次要求」，不会重复创建议题。
                    </div>
                    {handoffTarget.sourceConflict && handoffTarget.sourceConflictCount > 1 ? (
                      <div style={{ fontSize: 12, padding: "7px 10px", borderRadius: 8, background: "rgba(217, 119, 6, 0.12)", color: "#92400e", border: "1px solid rgba(217, 119, 6, 0.35)" }}>
                        检测到历史上有 {handoffTarget.sourceConflictCount} 条议题曾引用同一消息，当前打开最早创建的一条，请核对。
                      </div>
                    ) : null}
                  </>
                ) : (
                  <div style={{ fontSize: 12, color: "var(--muted, #5f6368)" }}>
                    将此群消息转为协作议题并保留原文与来源；若无可用设备，会直接引导你请同事接手。同一条消息重复提交会关联同一议题。
                  </div>
                )}
                <label style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                  议题标题
                  <input
                    type="text"
                    value={handoffTarget.title}
                    onChange={(e) => setHandoffTarget((prev) => prev ? { ...prev, title: e.target.value, dirty: true } : prev)}
                    style={{ padding: "7px 10px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "var(--surface, #fff)", color: "var(--text, #191c1f)", font: "inherit" }}
                  />
                </label>
                {isExisting ? (
                  projName ? <div style={{ fontSize: 12, color: "var(--muted, #5f6368)" }}>所属项目：{projName}</div> : null
                ) : ((chat.projects || []).length > 0 ? (
                  <label style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                    所属项目
                    <HarnessSelect
                      ariaLabel="所属项目"
                      value={handoffTarget.projectId}
                      onChange={(e) => setHandoffTarget((prev) => prev ? { ...prev, projectId: e.target.value } : prev)}
                      options={(chat.projects || []).map((p) => ({ value: p.id, label: p.name }))}
                    />
                  </label>
                ) : null)}
                {!isExisting ? (
                  <label style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                    执行工具
                    <HarnessSelect
                      ariaLabel="执行工具"
                      value={handoffTarget.tool || ""}
                      onChange={(e) => setHandoffTarget((prev) => prev ? { ...prev, tool: e.target.value } : prev)}
                      options={toolOptions}
                    />
                  </label>
                ) : null}
                <label style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                  需求正文（含原文与来源）
                  <textarea
                    rows={4}
                    value={handoffTarget.docMarkdown}
                    onChange={(e) => setHandoffTarget((prev) => prev ? { ...prev, docMarkdown: e.target.value, dirty: true } : prev)}
                    style={{ padding: "7px 10px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "var(--surface, #fff)", color: "var(--text, #191c1f)", font: "inherit", resize: "vertical" }}
                  />
                </label>
                <label style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                  验收约定（可选）
                  <textarea
                    rows={2}
                    aria-label="验收约定"
                    placeholder="如：含表头，仅导出已核验记录"
                    value={handoffTarget.acceptanceCriteria}
                    onChange={(e) => setHandoffTarget((prev) => prev ? { ...prev, acceptanceCriteria: e.target.value, dirty: true } : prev)}
                    style={{ padding: "7px 10px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "var(--surface, #fff)", color: "var(--text, #191c1f)", font: "inherit", resize: "vertical" }}
                  />
                </label>
                {hasChanges ? (
                  <div style={{ fontSize: 11.5, padding: "8px 10px", borderRadius: 8, background: "rgba(217, 155, 38, 0.1)", border: "1px solid rgba(217, 155, 38, 0.4)", display: "flex", flexDirection: "column", gap: 4 }}>
                    <strong>变更差异（尚未保存）</strong>
                    {titleChanged ? <div>标题：{handoffTarget.origTitle || "（空）"} → {handoffTarget.title.trim()}</div> : null}
                    {critChanged ? <div>验收约定：{handoffTarget.origCriteria || "（空）"} → {handoffTarget.acceptanceCriteria || "（空）"}</div> : null}
                    {docChanged ? <div>需求正文已修改（保存后将同步更新上下文版本）</div> : null}
                  </div>
                ) : null}
              </>
            )}
            {handoffError ? (
              <div role="alert" style={{ fontSize: 12, color: "#dc2626", display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap" }}>
                <span>{handoffError}</span>
                {handoffTarget.conflict ? (
                  <button
                    type="button"
                    disabled={handoffSaving}
                    onClick={refreshExisting}
                    style={{ padding: "4px 8px", borderRadius: 6, border: "1px solid #dc2626", background: "transparent", color: "#dc2626", cursor: "pointer", fontSize: 11.5 }}
                  >
                    刷新最新内容
                  </button>
                ) : null}
              </div>
            ) : null}
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8, marginTop: 4, flexWrap: "wrap" }}>
              <button
                type="button"
                disabled={handoffSaving}
                onClick={() => setHandoffTarget(null)}
                style={{ padding: "7px 12px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "transparent", color: "var(--text, #191c1f)", cursor: "pointer", fontSize: 12.5 }}
              >
                取消
              </button>
              {isResolved ? (
                handoffTarget.reopenMode ? (
                  <>
                    <button
                      type="button"
                      disabled={handoffSaving}
                      onClick={() => setHandoffTarget((prev) => prev ? { ...prev, reopenMode: false } : prev)}
                      style={{ padding: "7px 12px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "transparent", color: "var(--text, #191c1f)", cursor: "pointer", fontSize: 12.5 }}
                    >
                      返回
                    </button>
                    <button
                      type="button"
                      disabled={handoffSaving || !handoffTarget.reopenReason.trim()}
                      onClick={async () => {
                        if (handoffSaving || !handoffTarget.reopenReason.trim()) return;
                        setHandoffSaving(true);
                        setHandoffError("");
                        try {
                          const resp = await fetch(`/api/collab/topics/${encodeURIComponent(handoffTarget.existingTopicId)}/dispatch`, {
                            method: "POST",
                            credentials: "same-origin",
                            headers: { "content-type": "application/json", accept: "application/json" },
                            body: JSON.stringify({
                              requestId: `reopen-${handoffTarget.sourceRef}-${Date.now()}`,
                              tool: handoffTarget.tool || "",
                              intent: "new_round",
                              reopenReason: handoffTarget.reopenReason.trim(),
                              expectedContextVersion: handoffTarget.expectedContextVersion || 0,
                              sourceRef: handoffTarget.sourceRef,
                            }),
                          });
                          const body = await resp.json().catch(() => null);
                          if (resp.status === 409 && (body?.code === "no_available_device" || body?.code === "device_required" || body?.code === "tool_not_supported")) {
                            const tid = handoffTarget.existingTopicId;
                            const pid = handoffTarget.projectId || "";
                            const chosenTool = handoffTarget.tool || "";
                            setHandoffTarget(null);
                            navigate("collab", { topicId: tid, projectId: pid, prompt: "takeover", tool: chosenTool });
                            return;
                          }
                          if (!resp.ok) throw new Error(body?.error || "新开一轮失败");
                          const tid = handoffTarget.existingTopicId;
                          const pid = handoffTarget.projectId || "";
                          setGroupSourceRev((n) => n + 1);
                          setHandoffTarget(null);
                          navigate("collab", { topicId: tid, projectId: pid });
                        } catch (err) {
                          setHandoffError(err?.message || "新开一轮失败");
                        } finally {
                          setHandoffSaving(false);
                        }
                      }}
                      style={{ padding: "7px 14px", borderRadius: 8, border: "none", background: "var(--accent, #684ce9)", color: "var(--on-accent, #fff)", cursor: "pointer", fontSize: 12.5, fontWeight: 600 }}
                    >
                      {handoffSaving ? "提交中…" : "确认新开一轮"}
                    </button>
                  </>
                ) : (
                  <>
                    <button
                      type="button"
                      disabled={handoffSaving}
                      onClick={() => setHandoffTarget((prev) => prev ? { ...prev, reopenMode: true } : prev)}
                      style={{ padding: "7px 12px", borderRadius: 8, border: "1px solid var(--accent, #684ce9)", background: "transparent", color: "var(--accent, #4f46e5)", cursor: "pointer", fontSize: 12.5, fontWeight: 600 }}
                    >
                      新开一轮
                    </button>
                    <button
                      type="button"
                      disabled={handoffSaving}
                      onClick={() => {
                        const tid = handoffTarget.existingTopicId;
                        const pid = handoffTarget.projectId || "";
                        setHandoffTarget(null);
                        navigate("collab", { topicId: tid, projectId: pid, focus: "result" });
                      }}
                      style={{ padding: "7px 14px", borderRadius: 8, border: "none", background: "#217a4b", color: "#fff", cursor: "pointer", fontSize: 12.5, fontWeight: 600 }}
                    >
                      查看已完成结果
                    </button>
                  </>
                )
              ) : isExisting && !hasChanges ? (
                <button
                  type="button"
                  disabled={handoffSaving}
                  onClick={() => {
                    const tid = handoffTarget.existingTopicId;
                    const pid = handoffTarget.projectId || "";
                    setHandoffTarget(null);
                    navigate("collab", { topicId: tid, projectId: pid });
                  }}
                  style={{ padding: "7px 14px", borderRadius: 8, border: "none", background: "var(--accent, #684ce9)", color: "var(--on-accent, #fff)", cursor: "pointer", fontSize: 12.5, fontWeight: 600 }}
                >
                  打开已有进度
                </button>
              ) : isExisting && hasChanges ? (
                <>
                  <button
                    type="button"
                    disabled={handoffSaving}
                    onClick={() => {
                      const tid = handoffTarget.existingTopicId;
                      const pid = handoffTarget.projectId || "";
                      setHandoffTarget(null);
                      navigate("collab", { topicId: tid, projectId: pid });
                    }}
                    style={{ padding: "7px 12px", borderRadius: 8, border: "1px solid var(--line, #cbd5e1)", background: "transparent", color: "var(--text, #191c1f)", cursor: "pointer", fontSize: 12.5 }}
                  >
                    不保存直接打开
                  </button>
                  <button
                    type="button"
                    disabled={handoffSaving || !handoffTarget.title.trim()}
                    onClick={async () => {
                      if (handoffSaving) return;
                      setHandoffSaving(true);
                      setHandoffError("");
                      try {
                        const resp = await fetch(`/api/collab/topics/${encodeURIComponent(handoffTarget.existingTopicId)}`, {
                          method: "PUT",
                          credentials: "same-origin",
                          headers: { "content-type": "application/json", accept: "application/json" },
                          body: JSON.stringify({
                            title: handoffTarget.title.trim(),
                            docMarkdown: handoffTarget.docMarkdown,
                            acceptanceCriteria: handoffTarget.acceptanceCriteria,
                            expectedUpdatedAt: handoffTarget.expectedUpdatedAt || undefined,
                            expectedContextVersion: handoffTarget.expectedContextVersion || undefined,
                          }),
                        });
                        const body = await resp.json().catch(() => null);
                        if (resp.status === 409) {
                          setHandoffTarget((prev) => prev ? { ...prev, conflict: true } : prev);
                          setHandoffError(body?.error || "议题已被其他协作者更新，请刷新核对后再保存（你的输入已保留）");
                          return;
                        }
                        if (!resp.ok) throw new Error(body?.error || "更新本次要求失败");
                        const tid = body?.id || handoffTarget.existingTopicId;
                        const pid = body?.projectId || handoffTarget.projectId || "";
                        setGroupSourceRev((n) => n + 1);
                        setHandoffTarget(null);
                        navigate("collab", { topicId: tid, projectId: pid });
                      } catch (err) {
                        setHandoffError(err?.message || "更新本次要求失败");
                      } finally {
                        setHandoffSaving(false);
                      }
                    }}
                    style={{ padding: "7px 14px", borderRadius: 8, border: "none", background: "var(--accent, #684ce9)", color: "var(--on-accent, #fff)", cursor: "pointer", fontSize: 12.5, fontWeight: 600 }}
                  >
                    {handoffSaving ? "更新中…" : "更新本次要求"}
                  </button>
                </>
              ) : (
                <button
                  type="button"
                  disabled={handoffSaving || !handoffTarget.title.trim()}
                  onClick={async () => {
                    if (!handoffTarget || handoffSaving) return;
                    setHandoffSaving(true);
                    setHandoffError("");
                    try {
                      const createResp = await fetch("/api/collab/topics", {
                        method: "POST",
                        credentials: "same-origin",
                        headers: { "content-type": "application/json", accept: "application/json" },
                        body: JSON.stringify({
                          title: handoffTarget.title.trim(),
                          projectId: handoffTarget.projectId,
                          docMarkdown: handoffTarget.docMarkdown,
                          acceptanceCriteria: handoffTarget.acceptanceCriteria,
                          sourceRef: handoffTarget.sourceRef,
                        }),
                      });
                      const topic = await createResp.json().catch(() => null);
                      if (!createResp.ok || !topic?.id) {
                        throw new Error(topic?.error || "创建协作议题失败");
                      }
                      const reused = createResp.status === 200 || createResp.headers.get("X-Webuddy-Topic-Reused") === "1";
                      const targetPid = topic.projectId || handoffTarget.projectId || "";
                      if (reused) {
                        setGroupSourceRev((n) => n + 1);
                        if (topic.status === "resolved") {
                          setHandoffTarget((prev) => prev ? {
                            ...prev,
                            existingTopicId: topic.id,
                            existingStage: "resolved",
                            existingStageLabel: "查看已完成结果",
                            origTitle: topic.title || "",
                            origDoc: topic.docMarkdown || "",
                            origCriteria: topic.acceptanceCriteria || "",
                            title: topic.title || prev.title,
                            docMarkdown: topic.docMarkdown || "",
                            acceptanceCriteria: topic.acceptanceCriteria || "",
                            expectedUpdatedAt: topic.updatedAt || "",
                            expectedContextVersion: topic.contextVersion || 0,
                          } : prev);
                          setHandoffError("该消息对应的议题已完成并验收，不会自动重跑；如需返修请点击「新开一轮」。");
                          return;
                        }
                        const differs = handoffTarget.title.trim() !== String(topic.title || "").trim()
                          || handoffTarget.acceptanceCriteria !== String(topic.acceptanceCriteria || "");
                        if (differs) {
                          setHandoffTarget((prev) => prev ? {
                            ...prev,
                            existingTopicId: topic.id,
                            existingStage: "running",
                            existingStageLabel: "已有议题",
                            origTitle: topic.title || "",
                            origDoc: topic.docMarkdown || "",
                            origCriteria: topic.acceptanceCriteria || "",
                            expectedUpdatedAt: topic.updatedAt || "",
                            expectedContextVersion: topic.contextVersion || 0,
                          } : prev);
                          setHandoffError("该消息已有协作议题，你的新要求尚未保存；请核对差异后点击「更新本次要求」。");
                          return;
                        }
                        setHandoffTarget(null);
                        navigate("collab", { topicId: topic.id, projectId: targetPid });
                        return;
                      }
                      let prompt = "";
                      const chosenTool = handoffTarget.tool || "";
                      try {
                        const resp = await fetch(`/api/collab/topics/${encodeURIComponent(topic.id)}/dispatch`, {
                          method: "POST",
                          credentials: "same-origin",
                          headers: { "content-type": "application/json", accept: "application/json" },
                          body: JSON.stringify({
                            requestId: `grp-${handoffTarget.sourceRef}-${Date.now()}`,
                            tool: chosenTool,
                            sourceRef: handoffTarget.sourceRef,
                          }),
                        });
                        const body = await resp.json().catch(() => null);
                        if (resp.status === 409 && (body?.code === "no_available_device" || body?.code === "device_required" || body?.code === "tool_not_supported")) {
                          prompt = "takeover";
                        }
                      } catch {}
                      setGroupSourceRev((n) => n + 1);
                      setHandoffTarget(null);
                      navigate("collab", { topicId: topic.id, projectId: targetPid, prompt, tool: chosenTool });
                    } catch (err) {
                      setHandoffError(err?.message || "创建协作议题失败");
                    } finally {
                      setHandoffSaving(false);
                    }
                  }}
                  style={{ padding: "7px 14px", borderRadius: 8, border: "none", background: "var(--accent, #684ce9)", color: "var(--on-accent, #fff)", cursor: "pointer", fontSize: 12.5, fontWeight: 600 }}
                >
                  {handoffSaving ? "提交中…" : "创建并交办"}
                </button>
              )}
            </div>
          </div>
        </div>
        );
      })() : null}
      {splitTarget ? (
        <SplitTopicModal
          open={!!splitTarget}
          session={chat.session}
          messageIndex={splitTarget?.index ?? 0}
          snippet={splitTarget?.snippet || ""}
          onClose={() => setSplitTarget(null)}
          onCreated={(res) => {
            if (res?.branch?.id) {
              chat.refreshSessions?.();
              chat.open(res.branch.id);
            }
          }}
        />
      ) : null}
    </div>
    </AgentBrowserLinks.Provider>
  );
}
function ChevronRightSmall() {
  return (
    <HarnessIcon name="chevron-right" size={14} className="small-chevron" />
  );
}
function formatFileSize(size) {
  const n = Number(size) || 0;
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${Math.max(1, Math.round(n / 1024))} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}
