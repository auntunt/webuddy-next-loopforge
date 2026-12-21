/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { ChevronLeftIcon } from "lucide-react";
import { useEffect, useState } from "react";
import ChatMarkdown from "../adapters/ui";
import { Button } from "../adapters/ui";
import { webuddyCompanionApi as api, type CollabKBSearchItem } from "../client";
export function KnowledgeDocView({
  base,
  item,
  projectId,
  onBack,
}: {
  base: string;
  item: CollabKBSearchItem;
  projectId: string;
  onBack: () => void;
}) {
  const [doc, setDoc] = useState<{ title: string; content: string } | null>(null);
  const [error, setError] = useState("");
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- fetches the complete selected knowledge document, ignoring stale responses
  useEffect(() => {
    let active = true;
    void api
      .fetchCollabDocument(base, {
        source: item.source,
        path: item.path,
        ...(projectId ? { projectId } : {}),
      })
      .then((result) => {
        if (active) setDoc(result);
      })
      .catch((e) => {
        if (active) setError(String(e).replace(/^Error:\s*/, ""));
      });
    return () => {
      active = false;
    };
  }, [base, item.source, item.path, projectId]);
  const content = doc?.content ?? "";
  const firstHeading = /^(?:[ \t]*\r?\n)* {0,3}#[ \t]+([^\r\n]*)(?:\r?\n|$)/.exec(content);
  const body =
    firstHeading && firstHeading[1]?.replace(/[ \t]+#+[ \t]*$/, "").trim() === doc?.title.trim()
      ? content.slice(firstHeading[0].length)
      : content;
  return (
    <section data-wb="reading">
      <Button variant="ghost" onClick={onBack}>
        <ChevronLeftIcon />
        返回
      </Button>
      <article data-wb="prose">
        <h1>{doc?.title || item.title}</h1>
        {error ? (
          <p data-wb="inline-alert" role="alert">
            {error}
          </p>
        ) : doc ? (
          <ChatMarkdown text={body} cwd={undefined} />
        ) : (
          <p role="status">正在读取全文…</p>
        )}
      </article>
    </section>
  );
}
