import React, {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import "../../web/app/git-ssh.js";
import HarnessIcon from "./HarnessIcon";
import SlidingTabs from "./SlidingTabs";
import { api, canChatInProject, canManageProjectRepos, write } from "./api";
import { usePanelPresence } from "./usePanelPresence";
import { EXECUTORS, personalEngineConfigured } from "./engines.js";
import { openCredentialSettings } from "./credentials";
import "./quick-access-wizard.css";

const DEFAULT_SOP_ID = "generic-backend-delivery";
const CREDENTIALS_REQUIRED = "请先添加一个 Git 凭据或执行器。";

// Display names for the models users without their own key may use.
export function sharedModelNames(models, fallback = "") {
  const list = Array.isArray(models) && models.length ? models : fallback ? [fallback] : [];
  return list
    .map((id) => (id === "deepseek-v4.1-flash" ? "Deepseek-V4.1-Flash" : id))
    .join("、");
}

const STEPS = [
  {
    id: "auth",
    title: "凭据与授权",
    desc: "仓库访问与执行器",
  },
  {
    id: "project",
    title: "项目与仓库",
    desc: "选择或新建项目，绑定 Git 仓库",
  },
  {
    id: "workflow",
    title: "默认角色与 SOP",
    desc: "使用平台默认角色与通用交付流程",
  },
  {
    id: "done",
    title: "完成",
    desc: "保存配置，直接开始使用",
  },
];

const FALLBACK_ROLES = [
  {
    id: "loopforge-requirement",
    name: "需求定型",
    description: "澄清需求边界与验收标准",
    prompt: "根据需求输入与代码库现状，确认目标、范围、排除项与验收标准，产出结构化需求说明与执行计划。\n\n任务输入：{{input}}",
    artifactId: "requirement-report",
    artifactPath: "requirement-report.md",
  },
  {
    id: "loopforge-design",
    name: "方案设计",
    description: "产出技术方案与实现计划",
    prompt: "分析受影响模块与调用链，设计接口、数据模型与最小改动方案，明确风险与验证范围。\n\n任务输入：{{input}}",
    artifactId: "tech-design",
    artifactPath: "tech-design.md",
  },
  {
    id: "loopforge-implement",
    name: "代码实现",
    description: "在工作分支实现并自测",
    prompt: "按方案与计划完成代码实现，运行受影响模块的单元测试并记录变更报告。\n\n任务输入：{{input}}",
    artifactId: "change-report",
    artifactPath: "change-report.md",
  },
  {
    id: "loopforge-review",
    name: "独立评审",
    description: "审查改动质量与规范",
    prompt: "独立审查代码改动的正确性、回归风险、安全边界与测试证据，给出评审结论。\n\n任务输入：{{input}}",
    artifactId: "review-report",
    artifactPath: "review-report.md",
  },
  {
    id: "loopforge-test",
    name: "测试验证",
    description: "运行测试并给出验收结论",
    prompt: "按验收标准执行自动化或回归测试，核对每条验收项并输出测试报告。\n\n任务输入：{{input}}",
    artifactId: "test-report",
    artifactPath: "test-report.md",
  },
  {
    id: "loopforge-mr",
    name: "发起 MR",
    description: "推送分支并创建合并请求",
    prompt: "将工作分支推送到代码仓库，创建或更新 Pull Request 并整理变更摘要。\n\n任务输入：{{input}}",
    artifactId: "mr-body",
    artifactPath: "mr-body.md",
  },
  {
    id: "loopforge-summary",
    name: "交付汇总",
    description: "汇总产物与沉淀知识",
    prompt: "汇总本次交付的改动、验证结果与 MR 链接，提炼可复用的项目经验。\n\n任务输入：{{input}}",
    artifactId: "summary-report",
    artifactPath: "summary-report.md",
  },
];

const FALLBACK_NODES = [
  { id: "requirement", name: "需求定型", type: "agent", agentId: "loopforge-requirement", metricStage: "clarification" },
  { id: "design", name: "方案设计", type: "agent", agentId: "loopforge-design", metricStage: "development" },
  { id: "implement", name: "代码实现", type: "agent", agentId: "loopforge-implement", metricStage: "development" },
  { id: "review", name: "独立评审", type: "agent", agentId: "loopforge-review", metricStage: "testing" },
  { id: "test", name: "测试验证", type: "agent", agentId: "loopforge-test", metricStage: "testing" },
  { id: "mr", name: "发起 MR", type: "agent", agentId: "loopforge-mr", metricStage: "development" },
  { id: "summary", name: "交付汇总", type: "agent", agentId: "loopforge-summary", metricStage: "none" },
];

const BRANCH_OPTIONS = [
  { value: "main", label: "main", hint: "GitHub 默认主分支" },
  { value: "master", label: "master", hint: "传统主分支" },
  { value: "preview", label: "preview", hint: "预发验证分支" },
  { value: "develop", label: "develop", hint: "开发集成分支" },
];

let closeActiveSelect = null;

/**
 * HarnessSelect: adapted from Harness UI's AppSelect.vue.
 * Supports searchable filtering, custom typed value, keyboard navigation,
 * animated chevron rotation, and a portal dropdown with presence transition.
 */
export function HarnessSelect({
  value,
  options = [],
  onChange,
  placeholder = "请选择",
  ariaLabel,
  searchable = false,
  searchPlaceholder = "搜索选项…",
  allowCustom = false,
  disabled = false,
}) {
  const selectId = `qa-select-${useId().replaceAll(":", "")}`;
  const listboxId = `${selectId}-listbox`;
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);
  const [position, setPosition] = useState({
    top: 0,
    left: 0,
    width: 240,
    maxHeight: 280,
    placement: "bottom",
  });
  const presence = usePanelPresence(open, 160);
  const triggerRef = useRef(null);
  const panelRef = useRef(null);
  const searchRef = useRef(null);

  const matched = useMemo(
    () => options.find((opt) => opt.value === value),
    [options, value],
  );
  const selectedLabel = matched
    ? matched.label
    : allowCustom && value
      ? value
      : placeholder;
  const isPlaceholder = !matched && !(allowCustom && value);

  const rows = useMemo(() => {
    const q = query.trim().toLowerCase();
    const filtered =
      !q || !searchable
        ? options
        : options.filter(
            (opt) =>
              opt.label.toLowerCase().includes(q) ||
              opt.value.toLowerCase().includes(q) ||
              (opt.hint || "").toLowerCase().includes(q),
          );
    const trimmed = query.trim();
    const canCustom =
      allowCustom &&
      searchable &&
      trimmed &&
      !options.some((opt) => opt.value === trimmed);
    const customRow = canCustom
      ? [
          {
            value: trimmed,
            label: `使用 "${trimmed}"`,
            hint: "自定义",
            custom: true,
          },
        ]
      : [];
    return [...customRow, ...filtered];
  }, [options, query, searchable, allowCustom]);

  const close = useCallback(() => {
    setOpen(false);
    setQuery("");
  }, []);

  const place = useCallback(() => {
    const trig = triggerRef.current;
    if (!trig) return;
    const rect = trig.getBoundingClientRect();
    const margin = 8;
    const gap = 6;
    const maxPanelHeight = 280;
    const panelHeight = Math.min(
      panelRef.current?.offsetHeight || maxPanelHeight,
      maxPanelHeight,
    );
    const below = window.innerHeight - rect.bottom - gap - margin;
    const above = rect.top - gap - margin;
    const flipUp = below < panelHeight && above > below;
    const maxHeight = Math.max(
      120,
      Math.min(maxPanelHeight, flipUp ? above : below),
    );
    const visibleHeight = Math.min(panelHeight, maxHeight);
    const top = flipUp
      ? Math.max(margin, rect.top - gap - visibleHeight)
      : Math.min(rect.bottom + gap, window.innerHeight - margin - visibleHeight);
    const width = Math.max(180, rect.width);
    const left = Math.max(
      margin,
      Math.min(rect.left, window.innerWidth - width - margin),
    );
    setPosition({
      top: Math.round(top),
      left: Math.round(left),
      width: Math.round(width),
      maxHeight: Math.round(maxHeight),
      placement: flipUp ? "top" : "bottom",
    });
  }, []);

  useLayoutEffect(() => {
    if (presence.mounted) place();
  }, [presence.mounted, rows.length, place]);

  useEffect(() => {
    if (!open) return undefined;
    if (closeActiveSelect && closeActiveSelect !== close) closeActiveSelect();
    closeActiveSelect = close;
    const idx = Math.max(
      0,
      options.findIndex((opt) => opt.value === value),
    );
    setActiveIndex(idx);
    const frame = requestAnimationFrame(() => {
      if (searchable) searchRef.current?.focus({ preventScroll: true });
    });
    return () => {
      cancelAnimationFrame(frame);
      if (closeActiveSelect === close) closeActiveSelect = null;
    };
  }, [open, close, options, searchable, value]);

  useEffect(() => {
    if (!presence.mounted) return undefined;
    const onOutside = (event) => {
      if (
        triggerRef.current?.contains(event.target) ||
        panelRef.current?.contains(event.target)
      )
        return;
      close();
    };
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    document.addEventListener("pointerdown", onOutside, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
      document.removeEventListener("pointerdown", onOutside, true);
    };
  }, [presence.mounted, place, close]);

  function choose(nextValue) {
    if (disabled) return;
    onChange?.(nextValue);
    close();
    triggerRef.current?.focus({ preventScroll: true });
  }

  function onKeyDown(event) {
    if (disabled || event.isComposing) return;
    if (!open) {
      if (["ArrowDown", "ArrowUp", "Enter", " "].includes(event.key)) {
        event.preventDefault();
        setOpen(true);
      }
      return;
    }
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      close();
      triggerRef.current?.focus({ preventScroll: true });
      return;
    }
    if (event.key === "Tab") {
      close();
      return;
    }
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (rows.length) setActiveIndex((i) => (i + 1) % rows.length);
      return;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      if (rows.length)
        setActiveIndex((i) => (i - 1 + rows.length) % rows.length);
      return;
    }
    if (event.key === "Enter" || (event.key === " " && !searchable)) {
      event.preventDefault();
      const target = rows[activeIndex];
      if (target) choose(target.value);
    }
  }

  return (
    <div className="qa-select-root">
      <button
        ref={triggerRef}
        type="button"
        className={`qa-select-trigger ${open ? "is-open" : ""}`}
        disabled={disabled}
        role="combobox"
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? listboxId : undefined}
        aria-label={ariaLabel}
        onClick={() => !disabled && setOpen((v) => !v)}
        onKeyDown={onKeyDown}
      >
        <span
          className={`qa-select-value ${isPlaceholder ? "is-placeholder" : ""}`}
        >
          {selectedLabel}
        </span>
        {matched?.hint ? (
          <span className="qa-select-trigger-hint">{matched.hint}</span>
        ) : null}
        <HarnessIcon
          name="chevron-down"
          size={14}
          interactive={false}
          className={`qa-select-chevron ${open ? "is-open" : ""}`}
        />
      </button>

      {presence.mounted
        ? createPortal(
            <div
              ref={panelRef}
              className="qa-select-panel"
              data-phase={presence.phase}
              data-placement={position.placement}
              style={{
                top: position.top,
                left: position.left,
                width: position.width,
                maxHeight: position.maxHeight,
              }}
              onKeyDown={onKeyDown}
            >
              {searchable ? (
                <label className="qa-select-search">
                  <HarnessIcon name="search" size={14} interactive={false} />
                  <input
                    ref={searchRef}
                    type="search"
                    value={query}
                    placeholder={searchPlaceholder}
                    aria-label={searchPlaceholder}
                    onChange={(event) => {
                      setQuery(event.target.value);
                      setActiveIndex(0);
                    }}
                  />
                </label>
              ) : null}
              <div
                id={listboxId}
                role="listbox"
                aria-label={ariaLabel}
                className="qa-select-options"
              >
                {rows.length ? (
                  rows.map((row, index) => {
                    const selected = row.value === value;
                    const active = index === activeIndex;
                    return (
                      <button
                        key={(row.custom ? "custom:" : "opt:") + row.value}
                        type="button"
                        role="option"
                        aria-selected={selected}
                        className={[
                          "qa-select-option",
                          selected && "is-selected",
                          active && "is-active",
                        ]
                          .filter(Boolean)
                          .join(" ")}
                        onMouseEnter={() => setActiveIndex(index)}
                        onClick={() => choose(row.value)}
                      >
                        <span className="qa-select-option-label">
                          {row.label}
                        </span>
                        {row.hint ? (
                          <span className="qa-select-option-hint">
                            {row.hint}
                          </span>
                        ) : null}
                        {selected ? (
                          <HarnessIcon
                            name="check"
                            size={14}
                            interactive={false}
                            className="qa-select-option-check"
                          />
                        ) : null}
                      </button>
                    );
                  })
                ) : (
                  <p className="qa-select-empty">没有匹配的选项</p>
                )}
              </div>
            </div>,
            document.body,
          )
        : null}
    </div>
  );
}

/**
 * HarnessSwitch: adapted from Harness UI's AppSwitch.vue.
 */
export function HarnessSwitch({ checked, onChange, disabled = false, label }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      disabled={disabled}
      className={`qa-switch ${checked ? "is-on" : ""}`}
      onClick={() => !disabled && onChange?.(!checked)}
    >
      <span className="qa-switch-thumb" aria-hidden="true" />
    </button>
  );
}

/** Pill whose dot pops once each time `ok` flips; alternating keyframe names restart it. */
function StatusPill({ ok, okLabel = "已就绪", needLabel = "待配置" }) {
  const previous = useRef(ok);
  const [pops, setPops] = useState(0);
  useEffect(() => {
    if (previous.current === ok) return;
    previous.current = ok;
    setPops((n) => n + 1);
  }, [ok]);
  return (
    <span
      className={`qa-status-pill ${ok ? "is-ok" : "is-need"}`}
      data-pop={pops ? (pops % 2 ? "a" : "b") : undefined}
    >
      {ok ? okLabel : needLabel}
    </span>
  );
}

function VerifyMessage({ result, okText }) {
  const text = result.valid
    ? okText
    : result.error || `缺少权限：${(result.missing || []).join("、")}`;
  return (
    <p
      key={text}
      className={`qa-verify-msg qa-msg-in ${result.valid ? "is-ok" : "is-err"}`}
    >
      <HarnessIcon
        name={result.valid ? "check" : "info"}
        size={13}
        interactive={false}
      />
      <span>{text}</span>
    </p>
  );
}

/** Both labels share one grid cell so the button keeps its widest width while busy. */
function BusyLabel({ busy, busyLabel, children }) {
  return (
    <span className="qa-btn-label">
      <span className="qa-btn-label-cell" aria-hidden={busy || undefined}>
        {children}
      </span>
      <span className="qa-btn-label-cell" aria-hidden={!busy || undefined}>
        <HarnessIcon
          name="arc-spinner"
          size={14}
          motion={busy ? "busy" : "idle"}
          interactive={false}
        />
        {busyLabel}
      </span>
    </span>
  );
}

function parseGitHubRepo(raw) {
  let value = String(raw || "")
    .trim()
    .replace(/^['"]+|['"]+$/g, "")
    .replace(/^git\s+clone\s+/i, "")
    .replace(/^github:/i, "https://github.com/")
    .replace(/^(?:git@github\.com:|ssh:\/\/git@github\.com(?::22)?\/)/i, "https://github.com/");
  if (/^github\.com\//i.test(value)) value = `https://${value}`;
  let url;
  try {
    url = new URL(value);
  } catch {
    return null;
  }
  if (
    url.hostname !== "github.com" ||
    url.username ||
    url.password ||
    !["http:", "https:"].includes(url.protocol)
  )
    return null;
  const [owner = "", rawName = ""] = url.pathname.split("/").filter(Boolean);
  const name = rawName.replace(/\.git$/i, "");
  const valid = (seg) =>
    /^[A-Za-z0-9_.-]+$/.test(seg) && seg !== "." && seg !== "..";
  if (!valid(owner) || !valid(name)) return null;
  return {
    project: `github:${owner}/${name}`,
    provider: "github",
    name,
    webUrl: `https://github.com/${owner}/${name}`,
    cloneUrl: `https://github.com/${owner}/${name}.git`,
  };
}

// Explicit SSH keeps its transport. Managed HTTPS links use the configured host.
export function parseGongfengRepo(raw, host = "") {
  return globalThis.LoopForgeGitSSH(raw) ||
    globalThis.LoopForgeGongfengRepository(raw, host) ||
    globalThis.LoopForgeGitHTTPS(raw) ||
    parseGitHubRepo(raw);
}

function slugifyProjectId(value) {
  return String(value || "")
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9-_]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
}

function deriveProjectKey(value) {
  const clean = String(value || "")
    .toUpperCase()
    .replace(/[^A-Z0-9]+/g, "")
    .slice(0, 8);
  return clean || "PROJ";
}

async function provisionFallbackProjectSOP(projectId, workflowId, owner) {
  const sandboxId = `local-${projectId}`.slice(0, 60);
  await write(
    "/api/sandboxes",
    {
      id: sandboxId,
      name: "本地开发沙箱",
      projectId,
      driver: "local",
      shared: false,
    },
    "PUT",
  );

  const agentIdMap = {};
  for (const role of FALLBACK_ROLES) {
    const agentId = `${role.id}-${projectId}`.slice(0, 60);
    agentIdMap[role.id] = agentId;
    await write(
      "/api/agents",
      {
        id: agentId,
        name: role.name,
        projectId,
        version: 1,
        executorId: "codebuddy",
        description: role.description,
        prompt: role.prompt,
        artifactOutputs: [
          {
            name: role.artifactId,
            path: role.artifactPath,
            mediaType: "text/markdown",
            required: true,
          },
        ],
      },
      "PUT",
    );
  }

  const nodes = FALLBACK_NODES.map((node, index) => ({
    id: node.id,
    name: node.name,
    type: "agent",
    agentId: agentIdMap[node.agentId] || node.agentId,
    metricStage: node.metricStage || "development",
    maxAttempts: 1,
    maxReworks: 1,
    position: { x: 80 + index * 220, y: 200 },
    artifactOutputs: [
      {
        name: `${node.id}-report`,
        path: `${node.id}-report.md`,
        mediaType: "text/markdown",
        required: true,
      },
    ],
  }));

  const edges = nodes.slice(1).map((node, index) => ({
    id: `e-${nodes[index].id}-${node.id}`,
    source: nodes[index].id,
    target: node.id,
    when: "success",
  }));

  const draft = await write(
    "/api/workflows",
    {
      id: workflowId,
      name: "后端交付 SOP",
      projectId,
      owner,
      status: "draft",
      version: 1,
      revision: 0,
      sopLane: "backend",
      sandboxProfileId: sandboxId,
      tags: ["快速接入", `generic-source:${DEFAULT_SOP_ID}`],
      description:
        "从需求定型、方案设计、代码实现、独立评审、测试验证到发起 MR 的标准交付流程。",
      nodes,
      edges,
    },
    "PUT",
  );
  return write(
    `/api/workflows/${encodeURIComponent(draft.id)}/publish`,
    {},
  ).catch(() => draft);
}

export default function QuickAccessWizard({
  open,
  initialProjectMode = "auto",
  runners = [],
  user,
  projects = [],
  projectId = "",
  sponsoredModel = "",
  sponsoredModels = [],
  onClose,
  onCompleted,
  onCredentialsSaved,
  onOpenView,
}) {
  const [step, setStep] = useState(0);
  const [phase, setPhase] = useState("wizard");
  const [credentialUser, setCredentialUser] = useState(null);
  const storedUser = credentialUser?.id === user?.id ? credentialUser || user : user;
  const { id: userId, loginName, chineseName, isPlatformAdmin, platformRole, isGuest } = user || {};
  const [credentialsPending, setCredentialsPending] = useState(false);
  const [gitHttpHosts, setGitHttpHosts] = useState([]);
  const [gongfengHost, setGongfengHost] = useState("");
  const [sshCredentials, setSSHCredentials] = useState({ userId: null, keys: null, error: false });
  const [catalogProjects, setCatalogProjects] = useState(projects);
  const [repositories, setRepositories] = useState([]);
  const [workflows, setWorkflows] = useState([]);
  const [projectAgents, setProjectAgents] = useState([]);
  const [templateAgents, setTemplateAgents] = useState([]);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [gitToken, setGitToken] = useState("");
  const [verifyingGit, setVerifyingGit] = useState(false);
  const [gitVerify, setGitVerify] = useState(null);
  const [projectMode, setProjectMode] = useState("existing");
  const [selectedProjectId, setSelectedProjectId] = useState(projectId);
  const [newProjectName, setNewProjectName] = useState("");
  const [newProjectId, setNewProjectId] = useState("");
  const [newProjectKey, setNewProjectKey] = useState("");
  const [idTouched, setIdTouched] = useState(false);
  const [keyTouched, setKeyTouched] = useState(false);
  const [repoUrl, setRepoUrl] = useState("");
  const [repoBranch, setRepoBranch] = useState("main");
  const [bindRepoNow, setBindRepoNow] = useState(true);
  const [makeDefaultRepo, setMakeDefaultRepo] = useState(true);
  const [sourceKind, setSourceKind] = useState("git"); // "git" | "archive"
  const [archiveFile, setArchiveFile] = useState(null);
  const [archiveName, setArchiveName] = useState("");
  const [archiveDragging, setArchiveDragging] = useState(false);
  const [uploadingArchive, setUploadingArchive] = useState(false);
  const archiveInputRef = useRef(null);
  const [selectedWorkflowId, setSelectedWorkflowId] =
    useState(DEFAULT_SOP_ID);
  const [previewTab, setPreviewTab] = useState("stages");
  const [completedSummary, setCompletedSummary] = useState(null);
  const [direction, setDirection] = useState("forward");
  const [stepAnimated, setStepAnimated] = useState(false);
  const headingRef = useRef(null);
  const bodyRef = useRef(null);
  const presence = usePanelPresence(open, 300);
  const reopenedWhileClosing = presence.phase === "closing";

  const editableProjects = useMemo(
    () =>
      (catalogProjects || []).filter((project) =>
        canChatInProject(project, storedUser || user),
      ),
    [catalogProjects, storedUser, user],
  );

  const projectSelectOptions = useMemo(
    () =>
      editableProjects.map((project) => ({
        value: project.id,
        label: project.name,
        hint: project.key || project.id,
      })),
    [editableProjects],
  );

  const genericWorkflows = useMemo(() => {
    const rows = (workflows || []).filter((workflow) => workflow.generic);
    return rows.length
      ? rows
      : [
          {
            id: DEFAULT_SOP_ID,
            name: "通用后端交付 SOP",
            description:
              "从需求定型、方案设计、代码实现、独立评审、测试验证到发起 MR 的标准交付链路。",
            generic: true,
            nodes: FALLBACK_NODES,
          },
        ];
  }, [workflows]);

  const currentProject = useMemo(
    () =>
      editableProjects.find((project) => project.id === selectedProjectId) ||
      editableProjects[0] ||
      null,
    [editableProjects, selectedProjectId],
  );

  // A member can work in a shared project (e.g. the welcome project) without
  // owning it; binding a repository there would only fail at the last step.
  const repoBindBlocked =
    projectMode === "existing" &&
    Boolean(currentProject) &&
    !canManageProjectRepos(currentProject, storedUser || user);

  const projectRepos = useMemo(
    () =>
      currentProject
        ? (repositories || []).filter(
            (repo) => repo.projectId === currentProject.id,
          )
        : [],
    [currentProject, repositories],
  );

  const defaultRepo = useMemo(() => {
    if (!currentProject) return null;
    return (
      projectRepos.find(
        (repo) => repo.id === currentProject.defaultRepositoryId,
      ) ||
      projectRepos[0] ||
      null
    );
  }, [currentProject, projectRepos]);

  const availableWorkflows = useMemo(() => {
    const projectIdTarget =
      projectMode === "existing" ? currentProject?.id : "";
    const ownedOrShared = (workflows || []).filter(
      (workflow) =>
        !workflow.generic &&
        ((projectIdTarget && workflow.projectId === projectIdTarget) ||
          workflow.shared),
    );
    const seen = new Set(ownedOrShared.map((item) => item.id));
    const merged = [...ownedOrShared];
    for (const generic of genericWorkflows) {
      if (!seen.has(generic.id)) merged.push(generic);
    }
    return merged;
  }, [workflows, genericWorkflows, projectMode, currentProject]);

  const sopSelectOptions = useMemo(
    () =>
      availableWorkflows.map((workflow) => {
        const stageCount = (workflow.nodes || FALLBACK_NODES).filter(
          (n) => n.type === "agent",
        ).length;
        const scopeLabel = workflow.generic
          ? "平台默认模板"
          : projectMode === "existing" &&
              workflow.projectId === currentProject?.id
            ? "本项目已有 SOP（直接复用）"
            : "共享 SOP";
        return {
          value: workflow.id,
          label: workflow.name,
          hint: `${stageCount} 个阶段 · ${scopeLabel}`,
        };
      }),
    [availableWorkflows, currentProject, projectMode],
  );

  const activeWorkflow = useMemo(
    () =>
      availableWorkflows.find(
        (workflow) => workflow.id === selectedWorkflowId,
      ) || availableWorkflows[0],
    [availableWorkflows, selectedWorkflowId],
  );

  const parsedRepo = useMemo(() => parseGongfengRepo(repoUrl, gongfengHost), [repoUrl, gongfengHost]);
  useEffect(() => {
    if (!open) return;
    let current = true;
    api("/api/auth/gongfeng").then(status => {
      if (current) setGongfengHost(status?.host || "");
    }).catch(() => {});
    return () => { current = false; };
  }, [open]);

  // Reopening during the exit transition reverses it onto the same content.
  useEffect(() => {
    if (!open || reopenedWhileClosing) return;
    const alreadyHasGit = Boolean(
      user?.gitHubCredentialConfigured ||
      user?.gitTokenOAuth ||
      user?.gitSshKeyConfigured ||
      user?.gitHttpCredentialsConfigured,
    );
    setStep(initialProjectMode === "create" || alreadyHasGit ? 1 : 0);
    setDirection("forward");
    setStepAnimated(false);
    setPhase("wizard");
    setError("");
    setGitToken("");
    setGitVerify(null);
    setCredentialUser(null);
    setCredentialsPending(false);
    setGitHttpHosts([]);
    setCompletedSummary(null);
    setBindRepoNow(true);
    setSourceKind("git");
    setArchiveFile(null);
    setArchiveName("");
    setArchiveDragging(false);
    setUploadingArchive(false);
    setPreviewTab("stages");
    setIdTouched(false);
    setKeyTouched(false);
  }, [open, initialProjectMode]);

  useEffect(() => {
    if (!open) return undefined;
    let active = true;
    async function load() {
      setLoading(true);
      try {
        const [projectsRes, reposRes, workflowsRes, agentsRes] =
          await Promise.all([
            api("/api/projects").catch(() => projects),
            api("/api/repositories").catch(() => []),
            api("/api/workflows").catch(() => []),
            api("/api/agents").catch(() => []),
          ]);
        if (!active) return;
        const nextProjects = Array.isArray(projectsRes)
          ? projectsRes
          : projects;
        setCatalogProjects(nextProjects);
        setRepositories(Array.isArray(reposRes) ? reposRes : []);
        const nextWorkflows = Array.isArray(workflowsRes) ? workflowsRes : [];
        setWorkflows(nextWorkflows);
        setProjectAgents(Array.isArray(agentsRes) ? agentsRes : []);
        const actor = userId == null ? null : { id: userId, isPlatformAdmin, platformRole };
        const mine = nextProjects.filter((project) => canChatInProject(project, actor));
        const preferred =
          mine.find((project) => project.id === projectId) || mine[0] || null;
        if (initialProjectMode !== "create" && preferred) {
          setProjectMode("existing");
          setSelectedProjectId(preferred.id);
          const ownedSop = nextWorkflows.find(
            (w) =>
              !w.generic &&
              w.projectId === preferred.id &&
              (w.id === preferred.workflowId || w.status === "published"),
          );
          if (ownedSop) setSelectedWorkflowId(ownedSop.id);
          else if (preferred.workflowId)
            setSelectedWorkflowId(preferred.workflowId);
        } else {
          setProjectMode("create");
          const login = loginName || "team";
          const suggestedName = `${chineseName || login} 的项目`;
          setNewProjectName(suggestedName);
          setNewProjectId(slugifyProjectId(`${login}-project`) || "my-project");
          setNewProjectKey(deriveProjectKey(login));
        }
      } finally {
        if (active) setLoading(false);
      }
    }
    void load();
    return () => {
      active = false;
    };
  }, [open, projectId, projects, userId, loginName, chineseName, isPlatformAdmin, platformRole]);

  useEffect(() => {
    if (!open || !userId || isGuest) return undefined;
    let active = true;
    let generation = 0;
    const refresh = () => {
      const version = ++generation;
      const current = () => active && version === generation;
      api("/api/users")
        .then(async rows => {
          const fresh = rows?.find(item => Number(item.id) === Number(userId));
          if (!current() || !fresh) return;
          setCredentialUser(fresh);
          const http = fresh.gitHttpCredentialsConfigured
            ? await api(`/api/users/${encodeURIComponent(userId)}/git-http-credentials`).catch(() => [])
            : [];
          if (current()) setGitHttpHosts(http.map(item => item.host));
        })
        .catch(() => {})
        .finally(() => { if (current()) setCredentialsPending(false); });
      api(`/api/users/${encodeURIComponent(userId)}/git-ssh-keys`)
        .then((keys) => {
          if (current()) setSSHCredentials({ userId, keys: Array.isArray(keys) ? keys : [], error: false });
        })
        .catch(() => {
          if (current()) setSSHCredentials({ userId, keys: [], error: true });
        });
    };
    const credentialsChanged = (event) => {
      if (event.source !== window.parent || event.origin !== location.origin) return;
      if (event.data?.type === "agentflow-chat-resume-quick-access") {
        headingRef.current?.focus({ preventScroll: true });
        refresh();
        return;
      }
      if (event.data?.type !== "agentflow-credentials-changed") return;
      setCredentialsPending(true);
      setError(previous => previous === CREDENTIALS_REQUIRED ? "" : previous);
      refresh();
    };
    refresh();
    window.addEventListener("focus", refresh);
    window.addEventListener("message", credentialsChanged);
    return () => {
      active = false;
      window.removeEventListener("focus", refresh);
      window.removeEventListener("message", credentialsChanged);
    };
  }, [open, userId, isGuest]);

  useEffect(() => {
    if (!open || !selectedWorkflowId) return undefined;
    // Only platform templates have template roles; a project SOP would 404.
    const known = (workflows || []).find((w) => w.id === selectedWorkflowId);
    if (known && !known.generic) {
      setTemplateAgents([]);
      return undefined;
    }
    let active = true;
    api(`/api/workflows/${encodeURIComponent(selectedWorkflowId)}/agents`)
      .then((rows) => {
        if (active && Array.isArray(rows) && rows.length)
          setTemplateAgents(rows);
      })
      .catch(() => {
        if (active) setTemplateAgents([]);
      });
    return () => {
      active = false;
    };
  }, [open, selectedWorkflowId, workflows]);

  useEffect(() => {
    if (!open) return;
    if (bodyRef.current) bodyRef.current.scrollTop = 0;
    headingRef.current?.focus({ preventScroll: true });
  }, [open, step, phase]);

  useEffect(() => {
    if (!open) return undefined;
    const onKeyDown = (event) => {
      if (event.key === "Escape" && !saving && !verifyingGit && !closeActiveSelect) onClose?.();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, saving, verifyingGit, onClose]);

  useEffect(() => {
    if (projectMode !== "create" || !parsedRepo) return;
    if (!newProjectName.trim()) setNewProjectName(parsedRepo.name);
    if (!idTouched)
      setNewProjectId(slugifyProjectId(parsedRepo.name) || "my-project");
    if (!keyTouched) setNewProjectKey(deriveProjectKey(parsedRepo.name));
  }, [parsedRepo, projectMode, newProjectName, idTouched, keyTouched]);

  useEffect(() => {
    if (!open || projectMode !== "existing" || !currentProject) return;
    const ownedSop = (workflows || []).find(
      (w) =>
        !w.generic &&
        w.projectId === currentProject.id &&
        (w.id === currentProject.workflowId || w.status === "published"),
    );
    if (ownedSop) setSelectedWorkflowId(ownedSop.id);
    else if (currentProject.workflowId)
      setSelectedWorkflowId(currentProject.workflowId);
    else setSelectedWorkflowId(DEFAULT_SOP_ID);
  }, [open, projectMode, currentProject?.id]);

  // A new project starts from the platform template; the SOP picked for the
  // previously selected project belongs to that project and is not offered.
  useEffect(() => {
    if (open && projectMode === "create") setSelectedWorkflowId(DEFAULT_SOP_ID);
  }, [open, projectMode]);

  const roles = useMemo(() => {
    if (activeWorkflow && !activeWorkflow.generic) {
      const boundIds = new Set(
        (activeWorkflow.nodes || []).map((n) => n.agentId).filter(Boolean),
      );
      const matched = (projectAgents || []).filter(
        (a) =>
          boundIds.has(a.id) ||
          a.projectId === (activeWorkflow.projectId || currentProject?.id),
      );
      if (matched.length) return matched;
    }
    return templateAgents.length ? templateAgents : FALLBACK_ROLES;
  }, [activeWorkflow, projectAgents, currentProject?.id, templateAgents]);

  if (!presence.mounted) return null;

  const closing = presence.phase === "closing";
  const activeStepIndex = phase === "success" ? STEPS.length - 1 : step;
  const activeStep = STEPS[activeStepIndex] || STEPS[0];
  const wizardStepCount = STEPS.length - 1;
  const gitHubReady = Boolean(storedUser?.gitHubCredentialConfigured);
  const gongfengReady = Boolean(storedUser?.gitTokenOAuth);
  const hasGit = gitHubReady || gongfengReady || Boolean(storedUser?.gitSshKeyConfigured || storedUser?.gitHttpCredentialsConfigured);
  const sshKeysLoaded = sshCredentials.userId === user?.id && sshCredentials.keys !== null;
  const hasSSHKey = (remote) => sshKeysLoaded && !sshCredentials.error && sshCredentials.keys.some(
    (key) => globalThis.LoopForgeGitSSHHost(key.host) === remote?.host,
  );
  const gitAccess = (repo) => {
    if (repo?.provider === "ssh") return { label: "Git SSH", ready: hasSSHKey(repo) };
    if (repo?.provider === "https") return { label: "Git HTTPS", ready: gitHttpHosts.includes(repo.host) };
    if (repo?.provider === "github") return { label: "GitHub", ready: gitHubReady };
    if (repo?.provider === "gongfeng") return { label: "工蜂", ready: gongfengReady };
    return { label: "Git", ready: hasGit };
  };
  const selectedRepo = (bindRepoNow && parsedRepo) || parseGongfengRepo(defaultRepo?.cloneUrl, gongfengHost);
  const repoAccess = gitAccess(selectedRepo);
  const readyCLIs = EXECUTORS.filter(cli => personalEngineConfigured(storedUser, cli.id));
  const hasOnlineRunner = Array.isArray(runners) && runners.some(r => r && (r.online || r.status === "online"));
  const cliReady = readyCLIs.length > 0 || Boolean(sponsoredModel) || (Array.isArray(sponsoredModels) && sponsoredModels.length > 0) || hasOnlineRunner;
  const nodes =
    activeWorkflow?.nodes?.filter((node) => node.type === "agent") ||
    FALLBACK_NODES;

  function goToStep(next) {
    setDirection(next < step ? "back" : "forward");
    setStepAnimated(true);
    setStep(next);
  }

  async function verifyGit() {
    if (!userId || verifyingGit) return false;
    const secret = gitToken.trim();
    const userPath = `/api/users/${encodeURIComponent(userId)}`;
    setVerifyingGit(true);
    setGitVerify(null);
    setError("");
    try {
      const result = secret
        ? await write(`${userPath}/git-token/verify`, { token: secret })
        : await api(`${userPath}/git-token/verify`);
      if (result.valid && secret) {
        const endpoint = `${userPath}/git-http-credentials`;
        const credentials = await api(endpoint);
        const existing = credentials.find(credential => credential.host === "github.com");
        await write(endpoint, {
          ...(existing ? { id: existing.id } : {}),
          host: "github.com", platform: "github", name: "GitHub", username: "x-access-token", token: secret,
        }, "PUT");
        setCredentialUser({ ...storedUser, id: userId, gitHubCredentialConfigured: true, gitHttpCredentialsConfigured: true });
        setGitToken("");
        onCredentialsSaved?.();
        if (window.parent !== window) {
          window.parent.postMessage({ type: "agentflow-credentials-changed" }, location.origin);
        }
      }
      setGitVerify(result);
      return result.valid;
    } catch (failure) {
      setGitVerify({ valid: false, error: failure.message });
      return false;
    } finally {
      setVerifyingGit(false);
    }
  }

  async function nextStep() {
    if (saving || verifyingGit) return;
    setError("");
    if (activeStep.id === "auth") {
      if (gitToken.trim()) {
        if (!(await verifyGit())) {
          setError("GitHub 令牌未保存，请检查校验结果。");
          return;
        }
      } else if (!hasGit && !cliReady) {
        setError(CREDENTIALS_REQUIRED);
        return;
      }
      goToStep(1);
      return;
    }
    if (activeStep.id === "project") {
      if (projectMode === "create") {
        const id = slugifyProjectId(newProjectId || newProjectName);
        if (!id || !newProjectName.trim()) {
          setError("请填写项目名称和项目标识。");
          return;
        }
        // Saving a project with an existing id replaces it (members, TAPD
        // settings), so "new project" must never land on an existing one.
        if (catalogProjects.some((item) => item.id === id)) {
          setError(
            `项目标识「${id}」已被现有项目使用。请换一个标识，或切换到「选择已有项目」。`,
          );
          return;
        }
      } else if (!currentProject) {
        setError("请选择一个项目，或切换到新建项目。");
        return;
      }
      if (bindRepoNow && repoUrl.trim() && repoBindBlocked) {
        setError(
          `你不是「${currentProject?.name || "该项目"}」的 Owner，不能为它绑定仓库。请新建自己的项目并绑定，或关闭「绑定仓库」继续体验。`,
        );
        return;
      }
      if (bindRepoNow && repoUrl.trim() && !parsedRepo) {
        setError(
          "请输入 Git HTTPS 仓库链接或 Git SSH 克隆地址。",
        );
        return;
      }
      goToStep(2);
      return;
    }
    if (activeStep.id === "workflow") {
      await finishSetup();
    }
  }

  async function finishSetup() {
    setSaving(true);
    setError("");
    try {
      let targetProject = currentProject;
      // Save the SOP the page shows; a stale id hidden by the current
      // filter must never be bound to the project.
      const sopId = activeWorkflow?.id || DEFAULT_SOP_ID;
      if (projectMode === "create") {
        const id = slugifyProjectId(newProjectId || newProjectName);
        const key = deriveProjectKey(newProjectKey || id);
        if (catalogProjects.some((item) => item.id === id))
          throw new Error(
            `项目标识「${id}」已被现有项目使用，请换一个标识。`,
          );
        targetProject = await write(
          "/api/projects",
          {
            id,
            key,
            name: newProjectName.trim(),
            description: "",
            color: "#536dfe",
            ownerId: Number(user?.id) || 0,
            workflowId: sopId,
            members: [],
          },
          "POST",
        );
      } else if (
        targetProject &&
        targetProject.workflowId !== sopId &&
        Number(targetProject.ownerId) === Number(user?.id)
      ) {
        targetProject = await write(
          "/api/projects",
          { ...targetProject, workflowId: sopId },
          "PUT",
        );
      }

      let boundRepo = defaultRepo;
      if (bindRepoNow && parsedRepo && targetProject?.id && !repoBindBlocked) {
        const existingRepo = (repositories || []).find(
          (repo) =>
            repo.projectId === targetProject.id &&
            (["ssh", "https"].includes(parsedRepo.provider)
              ? repo.cloneUrl === parsedRepo.cloneUrl
              : repo.gongfengProjectId === parsedRepo.project ||
                repo.webUrl === parsedRepo.webUrl),
        );
        if (existingRepo) {
          boundRepo = await write(
            "/api/repositories",
            {
              ...existingRepo,
              provider: parsedRepo.provider,
              name: parsedRepo.name,
              gongfengProjectId: parsedRepo.project,
              webUrl: parsedRepo.webUrl || existingRepo.webUrl,
              cloneUrl: parsedRepo.cloneUrl,
              defaultBranch: repoBranch.trim() || "main",
              repoUrl: repoUrl.trim(),
            },
            "PUT",
          );
        } else {
          boundRepo = await write("/api/repositories", {
            projectId: targetProject.id,
            provider: parsedRepo.provider || "gongfeng",
            name: parsedRepo.name,
            gongfengProjectId: parsedRepo.project,
            webUrl: parsedRepo.webUrl,
            cloneUrl: parsedRepo.cloneUrl,
            defaultBranch: repoBranch.trim() || "main",
            repoUrl: repoUrl.trim(),
          });
        }
      }

      let provisionedWorkflow = activeWorkflow;
      if (targetProject?.id) {
        const selectedConcrete = (workflows || []).find(
          (item) => item.id === sopId && !item.generic,
        );
        const existingProjectSop =
          selectedConcrete ||
          (workflows || []).find(
            (item) =>
              !item.generic &&
              item.projectId === targetProject.id &&
              ((item.tags || []).includes(`generic-source:${sopId}`) ||
                item.id === `${sopId}-${targetProject.id}` ||
                item.name === (activeWorkflow?.name || "通用后端交付 SOP")),
          );
        if (existingProjectSop) {
          provisionedWorkflow = existingProjectSop;
        } else {
          const hasStoredGeneric = (workflows || []).some(
            (item) => item.id === sopId && item.generic,
          );
          const cloneId = `${sopId}-${targetProject.id}`.slice(0, 60);
          const ownerName =
            user?.chineseName || user?.loginName || "平台";
          if (hasStoredGeneric) {
            try {
              const cloned = await write(
                `/api/workflows/${encodeURIComponent(sopId)}/clone`,
                {
                  id: cloneId,
                  name: (activeWorkflow?.name || "通用后端交付 SOP").replace(
                    /^通用/,
                    "",
                  ),
                  owner: ownerName,
                  projectId: targetProject.id,
                },
              );
              provisionedWorkflow = await write(
                `/api/workflows/${encodeURIComponent(cloned.id)}/publish`,
                {},
              ).catch(() => cloned);
            } catch {
              provisionedWorkflow = await provisionFallbackProjectSOP(
                targetProject.id,
                cloneId,
                ownerName,
              );
            }
          } else {
            provisionedWorkflow = await provisionFallbackProjectSOP(
              targetProject.id,
              cloneId,
              ownerName,
            );
          }
        }

        if (
          Number(targetProject.ownerId) === Number(user?.id) &&
          (boundRepo?.id || provisionedWorkflow?.id)
        ) {
          const nextDefaultRepoId =
            boundRepo?.id &&
            (projectMode === "create" ||
              !targetProject.defaultRepositoryId ||
              makeDefaultRepo)
              ? boundRepo.id
              : targetProject.defaultRepositoryId || "";
          targetProject = await write(
            "/api/projects",
            {
              ...targetProject,
              workflowId:
                provisionedWorkflow?.id || targetProject.workflowId || sopId,
              defaultRepositoryId: nextDefaultRepoId,
            },
            "PUT",
          );
        }
      }

      window.parent !== window &&
        window.parent.postMessage(
          {
            type: "agentflow-quick-access-completed",
            projectId: targetProject?.id || "",
          },
          location.origin,
        );

      setCompletedSummary({
        project: targetProject,
        repository: boundRepo,
        workflow: provisionedWorkflow || activeWorkflow,
        rolesCount: roles.length,
        gitAccess: gitAccess(parseGongfengRepo(boundRepo?.cloneUrl, gongfengHost)),
        cliNames: EXECUTORS.filter(cli => personalEngineConfigured(storedUser, cli.id)).map(cli => cli.label),
      });
      setPhase("success");
      await onCompleted?.(targetProject?.id || "");
    } catch (err) {
      setError(err.message || "保存快速接入配置失败");
    } finally {
      setSaving(false);
    }
  }

  function pickArchiveFile(file) {
    if (!file) return;
    const lower = String(file.name || "").toLowerCase();
    if (!lower.endsWith(".zip") && !lower.endsWith(".tar.gz") && !lower.endsWith(".tgz")) {
      setError("请上传 .zip、.tar.gz 或 .tgz 格式的代码压缩包");
      return;
    }
    setError("");
    setArchiveFile(file);
    const stripped = String(file.name || "")
      .replace(/\.(tar\.gz|tgz|zip)$/i, "")
      .trim();
    if (stripped) setArchiveName(stripped);
  }

  async function handleUploadArchive() {
    if (!archiveFile || uploadingArchive) return;
    setUploadingArchive(true);
    setError("");
    try {
      const fd = new FormData();
      fd.append("file", archiveFile);
      if (archiveName.trim()) fd.append("name", archiveName.trim());
      const res = await fetch("/api/webuddy/kb/import-archive", {
        method: "POST",
        credentials: "same-origin",
        body: fd,
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        throw new Error(data.error || `上传失败 (${res.status})`);
      }
      await onCompleted?.(data.project?.id || "");
      onClose?.();
    } catch (err) {
      setError(err.message || "上传代码压缩包失败");
    } finally {
      setUploadingArchive(false);
    }
  }

  async function handleCreateGitProject() {
    if (saving) return;
    const rawUrl = repoUrl.trim();
    const parsed = parseGongfengRepo(rawUrl, gongfengHost);
    if (!rawUrl || !parsed) {
      setError("请输入有效的 Git 仓库地址（如 https://github.com/owner/repo 或 git@gitlab.com:group/repo.git）");
      return;
    }
    const name = (newProjectName || parsed.name || "").trim();
    if (!name) {
      setError("请填写项目名称");
      return;
    }
    setSaving(true);
    setError("");
    try {
      const baseSlug = slugifyProjectId(name) || slugifyProjectId(parsed.name) || "project";
      const pid = `${baseSlug}-${Date.now().toString(36).slice(-4)}`;
      const key = deriveProjectKey(name);
      const created = await write("/api/projects", {
        id: pid,
        name,
        key,
        description: `Git 仓库：${parsed.webUrl || parsed.cloneUrl}`,
        color: "#684ce9",
        workflowId: DEFAULT_SOP_ID,
      });
      const boundRepo = await write("/api/repositories", {
        projectId: created.id,
        provider: parsed.provider || "github",
        name: parsed.name || name,
        gongfengProjectId: parsed.project || "",
        webUrl: parsed.webUrl || "",
        cloneUrl: parsed.cloneUrl || rawUrl,
        defaultBranch: repoBranch.trim() || "main",
        repoUrl: rawUrl,
      });
      if (boundRepo?.id) {
        await write(
          "/api/projects",
          { ...created, defaultRepositoryId: boundRepo.id },
          "PUT",
        ).catch(() => {});
      }
      await onCompleted?.(created.id);
      onClose?.();
    } catch (err) {
      setError(err.message || "添加项目失败，请检查仓库地址或 Git 授权");
    } finally {
      setSaving(false);
    }
  }

  return (
    <div
      className="qa-backdrop"
      role="presentation"
      data-phase={presence.phase}
      inert={closing}
      aria-hidden={closing || undefined}
      onClick={(event) => {
        if (event.target === event.currentTarget && !saving && !uploadingArchive && !closing)
          onClose?.();
      }}
    >
      <div
        className="qa-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="qa-wizard-title"
        style={{
          gridTemplateColumns: "1fr",
          width: "min(560px, calc(100vw - 32px))",
          maxWidth: 560,
          minHeight: "auto",
          height: "auto",
          maxHeight: "min(680px, calc(100vh - 48px))",
        }}
      >
        <div className="qa-main" style={{ padding: "24px 26px 22px", overflowY: "auto" }}>
          <button
            type="button"
            className="qa-close"
            aria-label="关闭添加项目"
            disabled={saving || uploadingArchive}
            onClick={onClose}
          >
            <HarnessIcon name="close" size={16} />
          </button>

          <div style={{ marginBottom: 18, paddingRight: 32 }}>
            <h2
              id="qa-wizard-title"
              ref={headingRef}
              tabIndex={-1}
              style={{ margin: 0, fontSize: 19, fontWeight: 700, color: "var(--text, #191c1f)" }}
            >
              添加项目
            </h2>
            <p style={{ margin: "6px 0 0", fontSize: 13, color: "var(--muted, #5f6368)" }}>
              添加 Git 仓库或直接拖入代码压缩包，系统会自动分析架构并准备好工作台。
            </p>
          </div>

          {error ? (
            <p key={error} className="qa-note is-err" role="alert" style={{ marginBottom: 14 }}>
              <HarnessIcon name="info" size={14} interactive={false} />
              <span>{error}</span>
            </p>
          ) : null}

          <div
            role="tablist"
            aria-label="添加项目方式"
            style={{
              display: "grid",
              gridTemplateColumns: "1fr 1fr",
              gap: 10,
              marginBottom: 18,
            }}
          >
            <button
              type="button"
              role="tab"
              aria-selected={sourceKind === "git"}
              onClick={() => { setSourceKind("git"); setError(""); }}
              style={{
                textAlign: "left",
                padding: "12px 14px",
                borderRadius: 12,
                border: sourceKind === "git" ? "1.5px solid var(--accent, #684ce9)" : "1px solid var(--border, #e2e8f0)",
                background: sourceKind === "git" ? "color-mix(in srgb, var(--accent, #684ce9) 8%, var(--surface, #fff))" : "var(--surface, #fff)",
                color: "var(--text, #191c1f)",
                cursor: "pointer",
              }}
            >
              <div style={{ fontWeight: 700, fontSize: 14, marginBottom: 3 }}>🔗 添加 Git 仓库</div>
              <div style={{ fontSize: 12, color: "var(--muted, #5f6368)" }}>
                粘贴 GitHub / GitLab / SSH 地址
              </div>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={sourceKind === "archive"}
              onClick={() => { setSourceKind("archive"); setError(""); }}
              style={{
                textAlign: "left",
                padding: "12px 14px",
                borderRadius: 12,
                border: sourceKind === "archive" ? "1.5px solid var(--accent, #684ce9)" : "1px solid var(--border, #e2e8f0)",
                background: sourceKind === "archive" ? "color-mix(in srgb, var(--accent, #684ce9) 8%, var(--surface, #fff))" : "var(--surface, #fff)",
                color: "var(--text, #191c1f)",
                cursor: "pointer",
              }}
            >
              <div style={{ fontWeight: 700, fontSize: 14, marginBottom: 3 }}>📦 拖入代码压缩包</div>
              <div style={{ fontSize: 12, color: "var(--muted, #5f6368)" }}>
                直接上传 .zip / .tar.gz 代码包
              </div>
            </button>
          </div>

          {sourceKind === "archive" ? (
            <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
              <div
                role="button"
                tabIndex={0}
                aria-label="拖拽或点击选择代码压缩包"
                onClick={() => archiveInputRef.current?.click()}
                onKeyDown={(e) => {
                  if (e.key === "Enter" || e.key === " ") {
                    e.preventDefault();
                    archiveInputRef.current?.click();
                  }
                }}
                onDragOver={(e) => {
                  e.preventDefault();
                  setArchiveDragging(true);
                }}
                onDragLeave={() => setArchiveDragging(false)}
                onDrop={(e) => {
                  e.preventDefault();
                  setArchiveDragging(false);
                  const f = e.dataTransfer?.files?.[0];
                  if (f) pickArchiveFile(f);
                }}
                style={{
                  border: archiveDragging
                    ? "2px dashed var(--accent, #684ce9)"
                    : "1.5px dashed var(--border, #cbd5e1)",
                  borderRadius: 12,
                  padding: "30px 18px",
                  textAlign: "center",
                  cursor: "pointer",
                  background: archiveDragging
                    ? "color-mix(in srgb, var(--accent, #684ce9) 7%, var(--surface, #fff))"
                    : "var(--bg-subtle, rgba(148,163,184,0.06))",
                }}
              >
                <input
                  ref={archiveInputRef}
                  type="file"
                  accept=".zip,.tar.gz,.tgz"
                  style={{ display: "none" }}
                  onChange={(e) => {
                    const f = e.target.files?.[0];
                    if (f) pickArchiveFile(f);
                  }}
                />
                <div style={{ fontSize: 30, marginBottom: 6 }}>📦</div>
                <div style={{ fontWeight: 600, fontSize: 14, color: "var(--text, #191c1f)" }}>
                  {archiveFile
                    ? `已选择：${archiveFile.name} (${(archiveFile.size / (1024 * 1024)).toFixed(2)} MB)`
                    : "把 .zip 或 .tar.gz 代码压缩包直接拖到这里"}
                </div>
                <div style={{ fontSize: 12, color: "var(--muted, #5f6368)", marginTop: 4 }}>
                  {archiveFile ? "点击可重新选择文件" : "或点击从本地选择（最大 150MB）"}
                </div>
              </div>

              <label className="qa-field">
                <span className="qa-label">项目名称</span>
                <input
                  className="qa-input"
                  value={archiveName}
                  onChange={(e) => setArchiveName(e.target.value)}
                  placeholder="留空自动使用压缩包名称"
                />
              </label>

              <div style={{ display: "flex", justifyContent: "flex-end", gap: 10, marginTop: 6 }}>
                <button type="button" className="qa-btn qa-btn-outline" disabled={uploadingArchive} onClick={onClose}>
                  取消
                </button>
                <button
                  type="button"
                  className="qa-btn qa-btn-primary"
                  disabled={!archiveFile || uploadingArchive}
                  onClick={handleUploadArchive}
                >
                  {uploadingArchive ? "正在解压并创建…" : "上传并添加项目"}
                </button>
              </div>
            </div>
          ) : (
            <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
              <label className="qa-field">
                <span className="qa-label">Git 仓库地址 <em>*</em></span>
                <input
                  className="qa-input qa-mono"
                  value={repoUrl}
                  onChange={(e) => {
                    const val = e.target.value;
                    setRepoUrl(val);
                    const p = parseGongfengRepo(val.trim(), gongfengHost);
                    if (p?.name && !idTouched) {
                      setNewProjectName(p.name);
                    }
                  }}
                  placeholder="https://github.com/owner/repo 或 git@gitlab.com:group/repo.git"
                  autoFocus
                />
              </label>

              <div style={{ display: "grid", gridTemplateColumns: "1fr 140px", gap: 10 }}>
                <label className="qa-field">
                  <span className="qa-label">项目名称</span>
                  <input
                    className="qa-input"
                    value={newProjectName}
                    onChange={(e) => {
                      setIdTouched(true);
                      setNewProjectName(e.target.value);
                    }}
                    placeholder="自动从仓库名识别，可修改"
                  />
                </label>
                <label className="qa-field">
                  <span className="qa-label">默认分支</span>
                  <input
                    className="qa-input qa-mono"
                    value={repoBranch}
                    onChange={(e) => setRepoBranch(e.target.value)}
                    placeholder="main"
                  />
                </label>
              </div>

              <div style={{ fontSize: 12, color: "var(--muted, #5f6368)", display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                <span>私有仓库需授权？</span>
                <button type="button" className="qa-link-btn" onClick={() => openCredentialSettings("gitToken", undefined, { returnToQuickAccess: true })}>
                  {gitHubReady ? "GitHub 已授权" : "连接 GitHub"}
                </button>
                <span>·</span>
                <button type="button" className="qa-link-btn" onClick={() => openCredentialSettings("gitSshKey", undefined, { returnToQuickAccess: true })}>
                  SSH 密钥
                </button>
                <span>·</span>
                <button type="button" className="qa-link-btn" onClick={() => openCredentialSettings("gitHttpCredentials", undefined, { returnToQuickAccess: true })}>
                  HTTPS 令牌
                </button>
              </div>

              <div style={{ display: "flex", justifyContent: "flex-end", gap: 10, marginTop: 6 }}>
                <button type="button" className="qa-btn qa-btn-outline" disabled={saving} onClick={onClose}>
                  取消
                </button>
                <button
                  type="button"
                  className="qa-btn qa-btn-primary"
                  disabled={!repoUrl.trim() || saving}
                  onClick={handleCreateGitProject}
                >
                  {saving ? "正在添加项目…" : "添加项目"}
                </button>
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
