import type { CollabTopic, CollabTopicDetail } from "../client";

export function taskTimeline(topic: CollabTopic, entries: CollabTopicDetail["entries"]) {
  let decision = -Infinity;
  let disagreement = -Infinity;
  let dispatch = -Infinity;
  let receipt = -Infinity;
  for (const entry of entries) {
    const time = Date.parse(entry.createdAt);
    if (entry.stance === "decision") decision = Math.max(decision, time);
    if (entry.stance === "disagree") disagreement = Math.max(disagreement, time);
    if (entry.kind === "fix_receipt") receipt = Math.max(receipt, time);
    if (
      entry.kind === "ai_session" &&
      ((!entry.metaJson && entry.agentName === "Webuddy Studio") ||
        (entry.summary?.startsWith("已交给 ") && entry.bodyMarkdown?.startsWith("执行项目：")) ||
        entry.bodyMarkdown?.startsWith("已发起第") ||
        entry.bodyMarkdown?.startsWith("本机执行器"))
    )
      dispatch = Math.max(dispatch, time);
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

export function taskState(topic: CollabTopic, detail?: CollabTopicDetail, liveLabel?: string) {
  const entries = detail?.entries ?? [];
  const { decision, disagreement, dispatch, receipt, boundary } = taskTimeline(topic, entries);
  if (disagreement > boundary) return "有分歧";
  if (liveLabel === "执行中" || liveLabel === "卡住了") return liveLabel;
  if (liveLabel === "需要你回答" || liveLabel === "没有完成" || liveLabel === "已停止")
    return liveLabel;
  const stage = detail?.deliverySheet?.deliveryStage ?? topic.deliveryStage;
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
