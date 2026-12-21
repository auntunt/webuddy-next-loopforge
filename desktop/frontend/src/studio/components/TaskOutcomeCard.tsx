/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { useState } from "react";
import { webuddyCompanionApi as api } from "../client";
import type { TaskOutcome } from "../state/taskOutcome";

function FilePreview({ base, topicId, path }: { base: string; topicId: string; path: string }) {
  const [open, setOpen] = useState(false);
  const [content, setContent] = useState("");
  const [error, setError] = useState("");
  async function toggle() {
    setOpen(!open);
    if (open) return;
    setError("");
    setContent("正在读取…");
    try {
      const result = await api.fetchArtifactPreview(base, topicId, path);
      setContent(result.content + (result.truncated ? "\n（仅显示文件开头）" : ""));
    } catch (e) {
      setError("无法预览：" + (e instanceof Error ? e.message : String(e)));
    }
  }
  return (
    <div>
      <button type="button" aria-expanded={open} onClick={() => void toggle()}>
        {path}
      </button>
      {open && (error ? <p role="alert">{error}</p> : <pre>{content}</pre>)}
    </div>
  );
}

export function TaskOutcomeCard({
  variant,
  outcome,
  base,
}: {
  variant: "compact" | "preview" | "detail";
  outcome: TaskOutcome;
  base: string;
}) {
  const { summary, files, checks } = outcome;
  if (variant === "compact")
    return (
      <span data-wb="deck-receipt">
        {summary}
        {files.length > 0 && <b> · {files.length} 个文件</b>}
      </span>
    );
  return (
    <section data-wb="outcome" data-variant={variant}>
      <strong>{outcome.status === "waiting_input" ? "需要你回答" : "做了什么"}</strong>
      <p>{summary}</p>
      {outcome.question && outcome.question !== summary && <p>{outcome.question}</p>}
      {outcome.error && outcome.error !== summary && <p>{outcome.error}</p>}
      {files.length > 0 && (
        <>
          <strong>产出 / 修改文件</strong>
          {files.map((f) => (
            <FilePreview key={f.path} path={f.path} topicId={outcome.topicId} base={base} />
          ))}
        </>
      )}
      {checks.length > 0 && (
        <>
          <strong>检查结果</strong>
          {checks.map((c) => (
            <p key={c.name}>
              {c.status === "passed"
                ? "通过"
                : c.status === "failed"
                  ? "失败"
                  : c.status === "skipped"
                    ? "已跳过"
                    : "未确认"}{" "}
              · {c.name}
            </p>
          ))}
        </>
      )}
    </section>
  );
}
