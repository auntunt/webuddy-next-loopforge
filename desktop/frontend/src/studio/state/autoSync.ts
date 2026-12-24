import type { ScopedThreadRef } from "./chatShare.ts";
import type { TaskOutcome } from "./taskOutcome.ts";
import { shareBody } from "./chatShare.ts";
import { plainSummary } from "./taskState.ts";

const SYNCED_TURNS_KEY = "webuddy.auto-synced-turns.v1";
const LAST_SPACE_KEY = "webuddy.last-space.v1";
const LAST_DEVICE_KEY = "webuddy.last-device.v1";
const MAX_SYNCED_KEYS = 120;
export const ALL_SPACES_SENTINEL = "__ALL__";

function readSyncedSet(): string[] {
  try {
    const raw = localStorage.getItem(SYNCED_TURNS_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed.filter((v): v is string => typeof v === "string") : [];
  } catch {
    return [];
  }
}

export function hasAutoSyncedTurn(key: string): boolean {
  if (!key) return false;
  return readSyncedSet().includes(key);
}

export function markAutoSyncedTurn(key: string): void {
  if (!key) return;
  const list = readSyncedSet().filter((k) => k !== key);
  list.push(key);
  try {
    localStorage.setItem(SYNCED_TURNS_KEY, JSON.stringify(list.slice(-MAX_SYNCED_KEYS)));
  } catch {
    // ignore storage errors
  }
}

export function loadSavedCanvasSpace(): string | null {
  try {
    return localStorage.getItem(LAST_SPACE_KEY);
  } catch {
    return null;
  }
}

export function saveCanvasSpace(spaceId: string): void {
  try {
    localStorage.setItem(LAST_SPACE_KEY, spaceId ? spaceId : ALL_SPACES_SENTINEL);
  } catch {
    // ignore storage errors
  }
}

export function loadSavedCanvasDevice(): string {
  try {
    return localStorage.getItem(LAST_DEVICE_KEY) ?? "";
  } catch {
    return "";
  }
}

export function saveCanvasDevice(deviceId: string): void {
  try {
    const clean = (deviceId || "").trim();
    if (clean) localStorage.setItem(LAST_DEVICE_KEY, clean);
    else localStorage.removeItem(LAST_DEVICE_KEY);
  } catch {
    // ignore storage errors
  }
}

const FILE_EXT_RE =
  /(?:^|[\s`(["'（【])((?:[\w\u4e00-\u9fa5.-]+\/)*[\w\u4e00-\u9fa5.-]+\.(?:docx|xlsx|pptx|pdf|png|jpg|jpeg|webp|gif|mp4|mov|csv|zip|md|tsx?|jsx?|py|go|rs|json|ya?ml|css|html|sh|sql))(?=[\s`)\]"'）】,:;，。]|$)/gi;

/** Extract up to 10 distinct repo-relative documentation / source files mentioned in an Agent turn. */
export function extractMentionedFiles(markdown: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const match of markdown.matchAll(FILE_EXT_RE)) {
    const raw = (match[1] ?? "").replace(/^\.\//, "").trim();
    if (!raw || raw.startsWith("http") || raw.length > 120) continue;
    const key = raw.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(raw);
    if (out.length >= 10) break;
  }
  return out;
}

const checkPattern =
  /测试(?:全部)?通过|验证结果|检查通过|测试失败|未运行测试|(?:test|lint|typecheck|检查|验证).*(?:通过|失败|passed|failed)|\b\d+\s+passed\b/i;
const donePattern =
  /已(?:产出|完成|更新|修复|生成|实现|整理|提交|新增|修改)|结论[：:]|完成了|修复了|生成了|交付了/;
export function isQuestionOrIncomplete(markdown: string) {
  const text = plainSummary(markdown);
  return (
    /请提供|请补充|还需要你|请问|你希望采用哪种|能否提供|请确认|[?？]$/.test(text.slice(-200)) &&
    !donePattern.test(text) &&
    !extractMentionedFiles(markdown).length
  );
}
function sentences(text: string) {
  return text
    .split(/\r?\n|(?<=[。；！])|[，,](?=测试|验证|检查)/)
    .map(plainSummary)
    .filter(Boolean);
}
export function extractAutoSyncSummary(markdown: string) {
  const lines = sentences(markdown);
  return (
    lines.find((l) => donePattern.test(l) && !checkPattern.test(l)) ??
    lines.find((l) => !checkPattern.test(l) && !/^[-|:\s]+$/.test(l)) ??
    "本轮仅提供了检查结果"
  );
}
export function chatOutcome(
  topicId: string,
  runId: string,
  eventId: string,
  markdown: string,
): TaskOutcome {
  const waiting = isQuestionOrIncomplete(markdown);
  return {
    schemaVersion: 1,
    topicId,
    runId,
    eventId,
    source: "chat",
    status: waiting ? "waiting_input" : "review",
    summary: extractAutoSyncSummary(markdown),
    files: extractMentionedFiles(markdown).map((path) => ({ path, evidence: "mentioned" })),
    checks: sentences(markdown)
      .filter((l) => checkPattern.test(l))
      .map((name) => ({
        name,
        status: /失败|failed/i.test(name)
          ? "failed"
          : /跳过|未运行/.test(name)
            ? "skipped"
            : /通过|passed/i.test(name)
              ? "passed"
              : "unknown",
      })),
    ...(waiting ? { question: markdown.trim() } : {}),
    createdAt: new Date().toISOString(),
  };
}

export function buildAutoSyncBody(
  markdown: string,
  files: ReadonlyArray<string>,
  threadRef: ScopedThreadRef,
): string {
  const excerpt = markdown.trim();
  const parts: string[] = [];
  if (files.length > 0) {
    parts.push(`产出与涉及文件：${files.map((f) => `\`${f}\``).join("、")}`);
  }
  parts.push(excerpt);
  return shareBody(parts.join("\n\n"), threadRef);
}
