export const referenceTypes = [
  { type: "ai", label: "@Webuddy", hint: "唤醒 AI 查代码、改代码或跑验证", direct: true, textOnly: true, id: "webuddy", name: "Webuddy" },
  { type: "member", label: "群成员", hint: "提醒群内同事（仅团队讨论，不触发 AI）" },
  { type: "sop", label: "场景 Skill（SOP）", hint: "按内化 Pstack 场景流程与脚本执行" },
  { type: "issue", label: "需求", hint: "关联需求单与验收标准" },
  { type: "repository", label: "仓库", hint: "添加代码仓库上下文" },
  { type: "agent", label: "执行角色", hint: "指定由某个专业角色处理" },
  { type: "run", label: "运行记录", hint: "引用历史执行与产物" },
];
export function mentionAt(text, caret, references = []) {
  const before = text.slice(0, caret);
  const match = before.match(/@([^@\n]*)$/);
  if (!match || /[a-z0-9_.+-]/i.test(before[match.index - 1] || ""))
    return null;
  if (references.some((ref) => match[1].startsWith((ref.name || ref.id) + " ")))
    return null;
  return { start: match.index, end: caret, query: match[1] };
}
export function insertMention(text, range, reference) {
  const token = `@${reference.name || reference.id} `;
  return {
    text: text.slice(0, range.start) + token + text.slice(range.end),
    caret: range.start + token.length,
  };
}
