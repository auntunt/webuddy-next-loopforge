/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration errors */
import { webuddyCompanionApi as api } from "../client";
import type { CommandDraft } from "../components/CommandComposer";

export function quickTitle(text: string) {
  return Array.from(text.trim().split(/\r?\n/, 1)[0] ?? "")
    .slice(0, 48)
    .join("")
    .trim();
}

export async function sendCommandDraft(
  base: string,
  initial: CommandDraft,
  progress: (draft: CommandDraft) => void,
) {
  let draft = initial;
  if (draft.files.some((file) => file.size > 200 * 1024 * 1024))
    throw new Error("每个附件最大 200 MB，原文件未作处理。");
  if (!draft.target) {
    const { topic } = await api.createCollabTopic(base, {
      title: draft.title?.trim() || quickTitle(draft.text) || draft.files[0]?.name || "新的一件事",
      docMarkdown: draft.text,
      status: "draft",
      ...(draft.projectId ? { projectId: draft.projectId } : {}),
    });
    draft = { ...draft, target: topic.id, sentText: draft.text };
    progress(draft);
  }
  const id = draft.target;
  if (!id) throw new Error("没有可用的任务目标。");
  if (draft.text.trim() && draft.sentText !== draft.text) {
    await api.createCollabEntry(base, id, { kind: "comment", bodyMarkdown: draft.text });
    draft = { ...draft, sentText: draft.text };
    progress(draft);
  }
  for (const file of draft.files) {
    if (draft.uploaded?.includes(file)) continue;
    await api.uploadCollabSourceMultipart(base, id, file);
    draft = { ...draft, uploaded: [...(draft.uploaded ?? []), file] };
    progress(draft);
  }

  return id;
}
