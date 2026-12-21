import { taskTimeline, type taskState } from "./taskState";
import type { CollabTopic, CollabTopicDetail } from "../client";

function widget(title: string, pill: string, prompt: string) {
  return { title, pill: "+ " + pill, prompt };
}
export const WIDGET = {
  metric_matrix: widget(
    "成本与协同对比",
    "成本对比",
    "@AI 生成成本与协同对比卡：用 Markdown 表格输出（指标 | 方案A | 方案B），最多 4 行",
  ),
  poll: widget("团队拍板投票", "团队投票", "@AI 发起团队拍板投票"),
  slider: widget("方案对比", "方案对比", "@AI 画个方案对比"),
  timeline: widget("推进里程碑", "推进里程碑", "@AI 整理推进里程碑"),
  checklist: widget("检查清单", "检查清单", "@AI 生成检查清单"),
  handoff: widget("待接手任务", "任务交接", "@AI 生成待接手任务"),
} as const;
export type WidgetKind = keyof typeof WIDGET;
export function parseTable(md: string) {
  const cells = (line: string) =>
    line
      .trim()
      .replace(/^\||(?<!\\)\|$/g, "")
      .split(/(?<!\\)\|/)
      .map((c) => c.trim().replaceAll("\\|", "|"));
  const lines = md.split(/\r?\n/);
  for (let i = 1; i < lines.length; i++) {
    const divider = cells(lines[i]!);
    if (divider.length < 2 || !divider.every((c) => /^:?-+:?$/.test(c))) continue;
    const head = cells(lines[i - 1]!);
    if (head.length !== divider.length) continue;
    const rows: string[][] = [];
    for (const line of lines.slice(i + 1)) {
      if (!line.includes("|") || rows.length === 4) break;
      rows.push(cells(line).slice(0, Math.min(head.length, 3)));
    }
    return { head: head.slice(0, 3), rows };
  }
  return { head: [], rows: [] };
}
export function metrics(topic: CollabTopic): Record<string, unknown> {
  const value: unknown = JSON.parse(topic.metricsJson || "{}");
  if (!value || typeof value !== "object" || Array.isArray(value))
    throw new Error("无法读取原有记录，未覆盖数据");
  return { ...value };
}
export function metadata(topic: CollabTopic, state?: ReturnType<typeof taskState>) {
  let data: Record<string, unknown> = {};
  try {
    data = metrics(topic);
  } catch {
    /* Preserve unreadable records on the server. */
  }
  const field = (name: string) => (typeof data[name] === "string" ? data[name] : "");
  return {
    department: field("department") || "未分配部门",
    rawSpoken: field("rawSpoken"),
    polishedPrompt: field("polishedPrompt"),
    device: field("device"),
    widget: field("widget"),
    checked: typeof data.deliveryChecked === "boolean" ? data.deliveryChecked : state === "已交付",
    rule: field("adoptedRule"),
  };
}
export function openObjections(detail?: CollabTopicDetail) {
  if (!detail) return [];
  const { boundary } = taskTimeline(detail.topic, detail.entries);
  return detail.entries.filter(
    (e) => e.stance === "disagree" && Date.parse(e.createdAt) > boundary,
  );
}
export function groupByName<T>(items: T[], by: (item: T) => string) {
  const result = new Map<string, T[]>();
  for (const item of items) {
    const name = by(item);
    const list = result.get(name);
    if (list) list.push(item);
    else result.set(name, [item]);
  }
  return result;
}

export const LOCAL_AGENT_LABEL = "本机 Agent";
export const LOCAL_AGENT_ID = "local-agent";
/** Internal space id for topics without projectId. Keep the value: it is used as a key, not shown. */
export const INBOX_SPACE = "未分配项目";
export const INBOX_LABEL = "未分类";

const RAW_UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const DEGRADED_TEMPLATE_RE =
  /未启用模型推理|讨论\s*0\s*条\s*[-·]\s*未解决反对意见\s*0\s*条|模型未返回有效内容/;

export function isRawUuid(raw: string | undefined): boolean {
  return Boolean(raw && RAW_UUID_RE.test(raw.trim()));
}

export function isDegradedTemplate(text: string | undefined): boolean {
  return Boolean(text && DEGRADED_TEMPLATE_RE.test(text));
}
export const PANEL = {
  kb: "团队资料",
  agent: "AI 与设备",
  inbox: "稍后再看",
  space: "切换空间",
} as const;

export type Tone = "urgent" | "active" | "done" | "draft";
export const TONE: Record<Tone, string> = {
  urgent: "var(--st-split-dot)", // warm terracotta: 有分歧 / 待拍板 / 卡住了
  active: "var(--st-slate-dot)", // indigo: 进行中
  done: "var(--st-run-dot)", // emerald: 已交付 / 交接
  draft: "var(--st-stone-dot)", // muted stone: 草稿 / 空
};
const HOSTNAME = /\.local\b|mac[ -]?mini|macbook|imac|desktop-|laptop-|windows|总控|中枢/i;
/** "cloudwaveaiMac-Mini.local（总控与知识中枢）" -> "Mac mini 中枢" */
export function deviceLabel(raw: string, role?: string) {
  if (/^本机/.test(raw)) return LOCAL_AGENT_LABEL;
  const host = raw
    .replace(/[（(][^）)]*[）)]/g, "")
    .trim()
    .replace(/\.local$/i, "")
    .trim();
  const base = /mac[ -]?mini/i.test(host)
    ? "Mac mini"
    : /macbook/i.test(host)
      ? "MacBook"
      : /imac/i.test(host)
        ? "iMac"
        : /^(desktop-|laptop-)|windows/i.test(host)
          ? "Windows 电脑"
          : host.replace(/\s*中枢$/, "") || raw;
  return role === "hub" || /总控|中枢/.test(raw) ? `${base} 中枢` : base;
}
/** Use for any free-text author/device field: only rewrites strings that look like hostnames. */
export function displayName(raw: string) {
  return HOSTNAME.test(raw) || /^本机/.test(raw) ? deviceLabel(raw) : raw;
}
export function uniqueLabels<T extends { label: string }>(list: T[]) {
  const groups = groupByName(list, (d) => d.label);
  return list.map((d) => {
    const group = groups.get(d.label)!;
    return group.length > 1 ? { ...d, label: d.label + " · " + (group.indexOf(d) + 1) } : d;
  });
}

export type LocalProjectLike = {
  id: string;
  title?: string;
  name?: string;
  workspaceRoot?: string;
  projectId?: string;
};

function repoSlug(raw: string | undefined) {
  if (!raw) return "";
  return raw
    .trim()
    .replace(/[\\/]+$/, "")
    .replace(/\.git$/i, "")
    .replace(/^.*[:/\\]/, "")
    .toLowerCase();
}

/**
 * Resolve a topic's projectId (or Hub project metadata) to a local workspace project.
 * Never silently falls back to an unrelated project when projectId is explicitly set.
 */
export function matchLocalProject<T extends LocalProjectLike>(
  projects: ReadonlyArray<T>,
  projectId: string | undefined,
  hubHint?: { name?: string; repoUrl?: string },
): T | undefined {
  const id = (projectId ?? "").trim();
  if (!id || id === INBOX_SPACE) {
    return projects.length === 1 ? projects[0] : undefined;
  }
  const candidates = [id, hubHint?.name, hubHint?.repoUrl]
    .map((v) => (v ?? "").trim())
    .filter(Boolean);
  const exact = new Set(candidates.map((v) => v.toLowerCase()));
  const slugs = new Set(candidates.map(repoSlug).filter(Boolean));
  const matches = (field?: string) => !!field && exact.has(field.trim().toLowerCase());
  const ids = projects.filter((p) => p.id === id || p.projectId === id);
  if (ids.length) return ids.length === 1 ? ids[0] : undefined;
  const names = projects.filter((p) => [p.title, p.name, p.workspaceRoot].some(matches));
  if (names.length) return names.length === 1 ? names[0] : undefined;
  const repos = projects.filter((p) =>
    [p.workspaceRoot, p.title, p.name, p.id, p.projectId].some((field) =>
      slugs.has(repoSlug(field)),
    ),
  );
  return repos.length === 1 ? repos[0] : undefined;
}
