/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { Kbd } from "../adapters/ui";
import { XIcon, LoaderIcon, FileTextIcon, ListTodoIcon, SearchIcon } from "lucide-react";
import { Button } from "../adapters/ui";
import { useTaskCards } from "./TaskBoard";
import { plainSummary } from "../state/taskState";
import { Fragment, useEffect, useRef, useState } from "react";
import { detectDesktopOS } from "../../lib/backgroundState";
import {
  webuddyCompanionApi as api,
  type CollabKBSearchItem,
  type CollabTopic,
  type CollabTopicDetail,
} from "../client";
export function CommandPalette({
  base,
  initialQuery,
  projectId,
  topics,
  details,
  onTopic,
  onDocument,
  onCreate,
  onDismiss,
}: {
  base: string;
  initialQuery: string;
  projectId: string;
  topics: CollabTopic[];
  details?: Record<string, CollabTopicDetail>;
  onTopic: (id: string) => void;
  onDocument: (item: CollabKBSearchItem) => void;
  onCreate: (text: string) => void;
  onDismiss: () => void;
}) {
  const [query, setQuery] = useState(initialQuery);
  const [items, setItems] = useState<CollabKBSearchItem[]>([]);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [active, setActive] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- moves DOM focus to the temporary search input and restores its source on unmount
  useEffect(() => {
    const previous = document.activeElement;
    input.current?.focus();
    return () => {
      if (previous instanceof HTMLElement) previous.focus();
    };
  }, []);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- debounces remote knowledge search and discards responses for old queries
  useEffect(() => {
    let alive = true;
    const timer = setTimeout(() => {
      void api
        .searchCollabKB(base, { query, ...(projectId ? { projectId } : {}) })
        .then((result) => {
          if (alive) {
            setItems(result.items);
            setLoading(false);
            setError("");
          }
        })
        .catch((e) => {
          if (alive) {
            setError(String(e).replace(/^Error:\s*/, ""));
            setLoading(false);
          }
        });
    }, 180);
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [base, projectId, query]);
  const matching = topics.filter((t) =>
    `${t.title} ${t.docMarkdown}`.toLowerCase().includes(query.trim().toLowerCase()),
  );
  const byId = new Map(topics.map((topic) => [topic.id, topic]));
  const indexed = new Map(
    items
      .filter((item) => item.kind === "topic_doc" || item.kind === "topic_draft")
      .map((item) => [item.path, item]),
  );
  const seen = new Set(matching.map((t) => t.id));
  const cards = useTaskCards(topics, details ?? {});
  const states = new Map(cards.map((card) => [card.topic.id, card.stateLabel]));
  function topicBadge(t: CollabTopic, result?: CollabKBSearchItem) {
    const liveState = states.get(t.id);
    if (t.status === "resolved") return liveState;
    if (liveState && liveState !== "草稿" && liveState !== "讨论中") return liveState;
    if (result?.kind === "topic_draft") return "文档草稿";
    const decided = details?.[t.id]?.entries.some((entry) => entry.stance === "decision");
    if (t.status === "draft" && !decided) return "文档草稿";
    return result?.kind === "topic_doc" ? "共识" : "事项";
  }
  const rows = matching.map((t) => {
    const result = indexed.get(t.id);
    return {
      id: `task-${t.id}`,
      title: t.title,
      owner: plainSummary(result?.snippet || t.docMarkdown),
      source: topicBadge(t, result),
      verb: "进入",
      open: () => onTopic(t.id),
    };
  });
  const knowledge: typeof rows = [];
  for (const item of items) {
    const isTask = item.kind === "topic_doc" || item.kind === "topic_draft";
    if (isTask && seen.has(item.path)) continue;
    if (isTask) seen.add(item.path);
    const local = isTask ? byId.get(item.path) : undefined;
    (isTask ? rows : knowledge).push({
      id: `kb-${item.id}`,
      title: item.title,
      owner: plainSummary(item.snippet || (!isTask ? item.path : "")),
      source: local
        ? topicBadge(local, item)
        : {
            human_doc: "文档",
            team_rule: "规则",
            code_ref: "代码",
            topic_doc: "共识",
            topic_draft: "草稿",
          }[item.kind],
      verb: local ? "进入" : "阅读",
      open: () => (local ? onTopic(local.id) : onDocument(item)),
    });
  }
  const taskCount = rows.length;
  rows.push(...knowledge);
  const canCreate = !loading && !error && !rows.length && !!query.trim();
  const selected = rows[Math.min(active, Math.max(0, rows.length - 1))];
  const selectedId = selected?.id;
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- keeps the active keyboard result inside the scroll viewport
  useEffect(() => {
    if (selectedId) document.getElementById(selectedId)?.scrollIntoView({ block: "nearest" });
  }, [selectedId]);
  const highlight = (title: string) => {
    const at = query ? title.toLowerCase().indexOf(query.toLowerCase()) : -1;
    return at < 0 ? (
      title
    ) : (
      <>
        {title.slice(0, at)}
        <mark>{title.slice(at, at + query.length)}</mark>
        {title.slice(at + query.length)}
      </>
    );
  };
  const createShortcut = detectDesktopOS() === "darwin" ? "⌘↵" : "Ctrl+↵";
  return (
    <>
      <button
        type="button"
        aria-label="关闭搜索"
        tabIndex={-1}
        data-wb="palette-scrim"
        onClick={onDismiss}
      />
      <section data-wb="palette" role="dialog" aria-modal="true" aria-label="搜索事与知识">
        <div data-wb="search-input">
          <SearchIcon size={18} />
          <input
            ref={input}
            role="combobox"
            aria-label="搜索事、文档、规则或代码"
            aria-expanded="true"
            aria-controls="wb-results"
            aria-activedescendant={selected?.id}
            value={query}
            placeholder="找一件事，或一篇文档…"
            onChange={(e) => {
              setQuery(e.target.value);
              setItems([]);
              setLoading(true);
              setActive(0);
            }}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing) return;
              if (e.key === "Escape") {
                e.stopPropagation();
                onDismiss();
              }
              if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault();
                setActive(
                  Math.max(0, Math.min(rows.length - 1, active + (e.key === "ArrowDown" ? 1 : -1))),
                );
              }
              if (e.key === "Enter") {
                e.preventDefault();
                if (selected) selected.open();
                else if (canCreate && (e.metaKey || e.ctrlKey) && !e.repeat) onCreate(query);
              }
            }}
          />
          <div data-wb="close-search">
            <Button size="icon" variant="ghost" aria-label="关闭面板" onClick={onDismiss}>
              <XIcon />
            </Button>
          </div>
          {loading && rows.length > 0 && <LoaderIcon size={16} aria-label="正在查找知识" />}
        </div>
        <ul id="wb-results" role="listbox" data-wb="results">
          {rows.map((row, position) => (
            <Fragment key={row.id}>
              {(position === 0 || position === taskCount) && (
                <li role="presentation" data-wb="result-group">
                  {position < taskCount ? "事项" : "知识"}
                </li>
              )}
              <li
                id={row.id}
                role="option"
                aria-selected={selected?.id === row.id}
                data-wb="search-row"
                onMouseMove={() => setActive(position)}
                onClick={row.open}
              >
                {row.verb === "进入" ? <ListTodoIcon size={16} /> : <FileTextIcon size={16} />}
                <span>{highlight(row.title)}</span>
                <small>{row.owner.replace(/\bct_[\w-]+/g, "")}</small>
                <span data-wb="source">{row.source}</span>
                <span data-wb="verb">{row.verb}</span>
              </li>
            </Fragment>
          ))}
        </ul>
        {loading && !rows.length && <p role="status">正在查找知识…</p>}
        {error && (
          <p data-wb="inline-alert" role="alert">
            知识搜索不可用：{error}
          </p>
        )}
        {!loading && !error && rows.length === 0 && (
          <div data-wb="no-results">
            <p>没有找到相关事项或文档</p>
            {canCreate && (
              <Button variant="ghost" size="sm" onClick={() => onCreate(query)}>
                {createShortcut} 新建事项
              </Button>
            )}
          </div>
        )}
        <footer>
          <Kbd>↑↓</Kbd> 选择 · <Kbd>↵</Kbd> 打开 · <Kbd>esc</Kbd> 关闭
          {canCreate && (
            <>
              {" "}
              · <Kbd>{createShortcut}</Kbd> 新建
            </>
          )}
        </footer>
      </section>
    </>
  );
}
