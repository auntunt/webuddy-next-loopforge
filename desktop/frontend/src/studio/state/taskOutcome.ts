import type { CollabTopicDetail } from "../client.ts";
import { extractMentionedFiles, extractAutoSyncSummary } from "./autoSync.ts";

export interface TaskOutcome {
  schemaVersion: 1;
  topicId: string;
  runId: string;
  eventId: string;
  source: "chat" | "loop" | "pty" | "manual";
  status: "running" | "waiting_input" | "review" | "failed" | "stopped";
  summary: string;
  files: { path: string; change?: string; evidence?: string }[];
  checks: { name: string; status: string }[];
  question?: string;
  error?: string;
  createdAt: string;
}

export function latestOutcome(detail?: CollabTopicDetail): TaskOutcome | undefined {
  if (!detail) return;
  for (const e of detail.entries.toSorted(
    (a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt),
  )) {
    if (e.metaJson) {
      try {
        const o = JSON.parse(e.metaJson) as TaskOutcome;
        if (
          o?.schemaVersion === 1 &&
          o.topicId === detail.topic.id &&
          typeof o.summary === "string" &&
          ["running", "waiting_input", "review", "failed", "stopped"].includes(o.status)
        ) {
          return {
            ...o,
            createdAt: e.createdAt,
            question: typeof o.question === "string" ? o.question : "",
            error: typeof o.error === "string" ? o.error : "",
            files: Array.isArray(o.files) ? o.files.filter((f) => typeof f?.path === "string") : [],
            checks: Array.isArray(o.checks)
              ? o.checks.filter((c) => typeof c?.name === "string" && typeof c.status === "string")
              : [],
          };
        }
      } catch {
        /* Older entries may contain free-form metadata. */
      }
    }
    if (e.kind === "fix_receipt")
      return {
        schemaVersion: 1,
        topicId: e.topicId,
        runId: e.id,
        eventId: e.id,
        source: "manual",
        status: "review",
        summary: e.summary || extractAutoSyncSummary(e.bodyMarkdown),
        createdAt: e.createdAt,
        files: extractMentionedFiles(e.bodyMarkdown).map((path) => ({ path })),
        checks: [],
      };
  }
}
