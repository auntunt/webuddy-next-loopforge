export interface ScopedThreadRef {
  environmentId: string;
  threadId: string;
}

export function threadSource(ref: ScopedThreadRef) {
  return `[打开原对话](/${encodeURIComponent(ref.environmentId)}/${encodeURIComponent(ref.threadId)})`;
}
export function splitThreadSource(text: string) {
  const match = /\n\n\[打开原对话\]\((\/[^/\s)]+\/[^/\s)]+)\)$/.exec(text);
  return { conclusion: match ? text.slice(0, match.index) : text, href: match?.[1] };
}
export function shareBody(conclusion: string, ref: ScopedThreadRef) {
  return `${conclusion.trim()}\n\n${threadSource(ref)}`;
}
export function receiptBody(
  summary: string,
  verification: string,
  candidate: string,
  ref: ScopedThreadRef,
) {
  const parts = [summary.trim()];
  if (candidate.trim()) parts.push(`候选与环境：${candidate.trim()}`);
  parts.push(`验证说明：${verification.trim()}`);
  return shareBody(parts.join("\n\n"), ref);
}
export function recentTranscript(messages: Array<{ role: "user" | "assistant"; text: string }>) {
  let rounds = 0;
  let start = 0;
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i]?.role === "user" && ++rounds === 6) {
      start = i;
      break;
    }
  }
  return messages
    .slice(start)
    .map((m) => `${m.role === "user" ? "人" : "AI"}：${m.text.trim()}`)
    .join("\n\n");
}
