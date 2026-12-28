import type { DeliveryStage } from "../../lib/types";
import type { CollabTopic, CollabTopicDetail } from "../client";

const NON_DISPATCH_EVENT_KINDS = new Set([
  "status",
  "outcome",
  "command_ack",
  "ack",
  "cancel",
  "cancelled",
  "canceled",
  "question",
  "reply",
  "receipt",
  "progress",
  "heartbeat",
  "review",
  "blocked",
  "error",
  "failed",
  "done",
  "completed",
  "env_blocked",
]);

const NON_DISPATCH_STATUSES = new Set([
  "cancelled",
  "canceled",
  "failed",
  "error",
  "done",
  "completed",
  "deferred",
  "rejected",
  "applied",
  "ignored",
  "review",
  "waiting_human",
  "blocked",
  "stopped",
  "exited",
]);

export function isStructuredDispatchEntry(entry: CollabTopicDetail["entries"][number]): boolean {
  if (entry.kind !== "ai_session") return false;
  if (!entry.metaJson) return entry.agentName === "Webuddy Studio";

  let meta: Record<string, unknown>;
  try {
    meta = JSON.parse(entry.metaJson);
  } catch {
    return false;
  }
  if (!meta || typeof meta !== "object" || Array.isArray(meta)) return false;

  const eventFields = [meta.kind, meta.type, meta.event, meta.action].filter(
    (value): value is string => typeof value === "string" && value.trim() !== "",
  );
  if (eventFields.some((value) => NON_DISPATCH_EVENT_KINDS.has(value.trim().toLowerCase()))) {
    return false;
  }
  if (typeof meta.commandId === "string" && meta.commandId.trim() !== "") return false;
  if (typeof meta.source === "string" && meta.source.trim().toLowerCase() === "fix_receipt") {
    return false;
  }
  if (
    typeof meta.status === "string" &&
    NON_DISPATCH_STATUSES.has(meta.status.trim().toLowerCase())
  ) {
    return false;
  }

  const dispatchEvent = eventFields.some((value) =>
    /(^|[._:-])dispatch(ed)?($|[._:-])/i.test(value),
  );
  if (
    dispatchEvent ||
    meta.dispatch === true ||
    meta.dispatched === true ||
    (typeof meta.dispatch === "object" && meta.dispatch !== null && !Array.isArray(meta.dispatch))
  ) {
    return true;
  }

  // Transitional support for structured dispatch payloads emitted before explicit kind="dispatch".
  const hasEventId = typeof meta.eventId === "string" && meta.eventId.trim() !== "";
  if (hasEventId || eventFields.length > 0) return false;
  const hasLegacyLoopDispatch =
    typeof meta.instanceId === "string" &&
    meta.instanceId.trim() !== "" &&
    typeof meta.leaseId === "string" &&
    meta.leaseId.trim() !== "" &&
    typeof meta.status === "string" &&
    meta.status.trim().toLowerCase() === "running";
  if (hasLegacyLoopDispatch) return true;
  const hasLegacyPlatformDispatch =
    typeof meta.round === "number" &&
    Number.isFinite(meta.round) &&
    meta.round > 0 &&
    typeof meta.tool === "string" &&
    meta.tool.trim() !== "" &&
    ("runId" in meta ||
      "targetDeviceId" in meta ||
      "requestId" in meta ||
      "appliedRules" in meta ||
      "appliedRulesHash" in meta);
  return hasLegacyPlatformDispatch;
}

export function taskTimeline(topic: CollabTopic, entries: CollabTopicDetail["entries"]) {
  let decision = -Infinity;
  let disagreement = -Infinity;
  const lastDispatchedAt = Date.parse(topic.viewState?.lastDispatchedAt ?? "");
  let dispatch = Number.isFinite(lastDispatchedAt) ? lastDispatchedAt : -Infinity;
  let receipt = -Infinity;
  for (const entry of entries) {
    const time = Date.parse(entry.createdAt);
    if (!Number.isFinite(time)) continue;
    if (entry.stance === "decision") decision = Math.max(decision, time);
    if (entry.stance === "disagree") disagreement = Math.max(disagreement, time);
    if (entry.kind === "fix_receipt") receipt = Math.max(receipt, time);
    if (isStructuredDispatchEntry(entry)) dispatch = Math.max(dispatch, time);
  }
  // Companion has no resolvedAt. Only fall back to updatedAt for discussions without a decision or receipt.
  const boundary =
    topic.status !== "resolved"
      ? decision
      : decision === -Infinity && receipt === -Infinity
        ? Date.parse(topic.updatedAt)
        : Math.max(decision, receipt);
  return { decision, disagreement, dispatch, receipt, boundary };
}

const topicStages = new Set<string>([
  "not_started", "running", "verifying", "awaiting_review", "awaiting_signoff",
  "returned", "signed_off", "merged", "deployed",
] satisfies DeliveryStage[]);

export function topicDeliveryStage(topic: CollabTopic) {
  const raw = topic.viewState?.stage;
  const stage = typeof raw === "string" ? raw.trim().toLowerCase() : "";
  return stage && topicStages.has(stage) ? stage : (topic.deliveryStage ?? "").trim().toLowerCase();
}

export function taskState(topic: CollabTopic, detail?: CollabTopicDetail, liveLabel?: string) {
  const entries = detail?.entries ?? [];
  const { decision, disagreement, dispatch, receipt, boundary } = taskTimeline(topic, entries);
  if (disagreement > boundary) return "有分歧";
  if (liveLabel === "执行中" || liveLabel === "卡住了") return liveLabel;
  if (liveLabel === "需要你回答" || liveLabel === "没有完成" || liveLabel === "已停止")
    return liveLabel;
  const stage = detail?.deliverySheet?.deliveryStage ?? topicDeliveryStage(topic);
  if (stage === "returned") return "待修改";
  if (stage === "business_accepted") {
    if (topic.status === "resolved") return "已交付";
    const accepted =
      detail?.deliverySheet?.acceptanceReceipts
        ?.filter((e) => e.stage === "business_accepted")
        .map((e) => Date.parse(e.createdAt)) ?? [];
    if (!accepted.length || receipt <= Math.max(...accepted)) return "待修改";
  }
  if (topic.status === "resolved" && detail?.deliverySheet?.currentCandidate) return "已结项";
  if (topic.status === "resolved") return receipt > -Infinity ? "已交付" : "已结项";
  if (receipt > Math.max(dispatch, decision)) return "待验收";
  if (decision > -Infinity) return "已拍板";
  if (topic.status === "draft" && !(detail ? entries.length : topic.entryCount)) return "草稿";
  return "讨论中";
}

export function plainSummary(markdown: string) {
  return markdown
    .replace(/^[ \t]*(?:>[ \t]*)*/gm, "")
    .replace(/^(?:-{3,}|\*{3,}|_{3,}|\x60{3,}.*)[ \t]*$/gm, "")
    .replace(/^(?:#{1,6}|[-*+]|\d+\.)[ \t]+/gm, "")
    .replace(/!?\[([^\]\n]*)\]\([^)\n]*\)/g, "$1")
    .replace(/\*\*|__|\x60/g, "")
    .replace(/\s+/g, " ")
    .trim();
}
