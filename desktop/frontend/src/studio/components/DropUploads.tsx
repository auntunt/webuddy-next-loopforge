/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { useState } from "react";
import { randomUUID } from "../adapters/utils";
import { Button } from "../adapters/ui";
import type { CommandDraft } from "./CommandComposer";
export function useDropUploads(
  send: (draft: CommandDraft, progress: (draft: CommandDraft) => void) => Promise<void>,
) {
  const [uploads, setUploads] = useState<Array<{ id: string; draft: CommandDraft; error: string }>>(
    [],
  );
  const run = async (id: string, draft: CommandDraft) => {
    setUploads((old) => old.map((item) => (item.id === id ? { ...item, error: "" } : item)));
    try {
      await send(draft, (next) =>
        setUploads((old) => old.map((item) => (item.id === id ? { ...item, draft: next } : item))),
      );
      setUploads((old) => old.filter((item) => item.id !== id));
    } catch (e) {
      setUploads((old) =>
        old.map((item) => (item.id === id ? { ...item, error: String(e) } : item)),
      );
    }
  };
  const add = (target: string, files: File[]) => {
    if (!files.length) return;
    const id = randomUUID();
    const draft = { target, files, text: "", projectId: "" };
    setUploads((old) => [...old, { id, draft, error: "" }]);
    void run(id, draft);
  };
  return { uploads, add, run };
}
export function DropUploads({ queue }: { queue: ReturnType<typeof useDropUploads> }) {
  return (
    <>
      {queue.uploads.map((upload) => (
        <div key={upload.id} data-wb="receipt" role="status">
          {upload.error ? (
            <>
              <span>{upload.error} · 附件仍保留</span>
              <Button
                variant="link"
                size="sm"
                onClick={() => void queue.run(upload.id, upload.draft)}
              >
                重试上传
              </Button>
            </>
          ) : (
            <span>正在上传 {upload.draft.files.map((f) => f.name).join("、")}</span>
          )}
        </div>
      ))}
    </>
  );
}
