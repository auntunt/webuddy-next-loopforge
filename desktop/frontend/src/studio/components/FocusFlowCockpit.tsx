/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { useEffect, useState } from "react";
import {
  BellOffIcon,
  ClockIcon,
  Code2Icon,
  PresentationIcon,
  ClapperboardIcon,
  XIcon,
} from "lucide-react";
import { randomUUID } from "../adapters/utils";
import type { Studio } from "../state/useStudioCanvas";
import { useTaskCards } from "./TaskBoard";
import { RunProgress } from "./RunProgress";
const tabs = ["① 思路构建", "② 代码编写", "③ 演示文稿大纲", "④ 视频分镜草稿", "⑤ 检查工作"];
const stages = [
  { name: "代码", Icon: Code2Icon, tab: 1 },
  { name: "演示文稿大纲", Icon: PresentationIcon, tab: 2 },
  { name: "视频分镜草稿", Icon: ClapperboardIcon, tab: 3 },
];
type Thought = { id: string; text: string };
function load(key: string): Thought[] {
  try {
    const list: unknown = JSON.parse(localStorage.getItem(key) || "[]");
    if (Array.isArray(list))
      return list.filter((t) => typeof t?.text === "string" && typeof t?.id === "string");
  } catch {
    /* Storage can be disabled. */
  }
  return [];
}
function Timer() {
  const [seconds, setSeconds] = useState(0);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- count only time spent in the visible cockpit
  useEffect(() => {
    const start = Date.now();
    const tick = setInterval(() => setSeconds(Math.floor((Date.now() - start) / 1000)), 1000);
    return () => clearInterval(tick);
  }, []);
  return (
    <time>
      <ClockIcon size={15} />
      {String(Math.floor(seconds / 60)).padStart(2, "0")}:{String(seconds % 60).padStart(2, "0")}
    </time>
  );
}
export function FocusFlowCockpit({ s }: { s: Studio }) {
  const key = "webuddy:thoughts:" + s.base;
  const [thoughts, setThoughts] = useState(() => load(key));
  const [idea, setIdea] = useState("");
  const [stage, setStage] = useState(0);
  const [slide, setSlide] = useState("封面");
  const [revision, setRevision] = useState("");
  const [selection, setSelection] = useState<Record<string, string>>({});
  const scope = JSON.stringify([s.dimension, s.space]);
  const cards = useTaskCards(s.topics, s.details, s.topicPtySession, s.topicWorkspaceSession);
  const chosen = selection[scope];
  const card = cards.find((c) => c.topic.id === chosen) ?? cards[0];
  const id = card?.topic.id ?? scope;
  const [drafts, setDrafts] = useState<
    Record<
      string,
      { outline?: string; notes?: Record<string, string>; checks?: Record<string, boolean> }
    >
  >({});
  const { outline, notes = {}, checks = {} } = drafts[id] ?? {};
  function update(changes: Partial<(typeof drafts)[string]>) {
    setSelection((old) => ({ ...old, [scope]: id }));
    setDrafts((old) => ({ ...old, [id]: { ...old[id], ...changes } }));
  }
  const setChecks = (checks: Record<string, boolean>) => update({ checks });
  const setNotes = (notes: Record<string, string>) => update({ notes });
  const title = card?.topic.title || s.current?.name || "我的交付计划";
  const plan =
    outline ??
    (card?.topic.docMarkdown ||
      s.topics.map((t) => t.title).join("\n") ||
      "明确要解决的问题\n列出方案和关键步骤\n确定验收标准与交接人");
  const lines = plan.split("\n").filter(Boolean);
  const slides = ["封面", "目标", "方案", "交付"];
  const pages: Record<string, string> = {
    封面: title,
    目标: lines[0] || title,
    方案: lines.slice(1, -1).join("\n") || plan,
    交付: lines.at(-1) || title,
    ...notes,
  };
  const scenes = ["00:04", "00:12", "00:26"];
  function save(next: Thought[]) {
    setThoughts(next);
    try {
      localStorage.setItem(key, JSON.stringify(next));
    } catch {
      s.notify("浏览器无法保存灵感，仅本次可用");
    }
  }
  const flush = async () => {
    let remaining = thoughts;
    for (const t of thoughts) {
      await s.create(
        { text: t.text, title: t.text, files: [], projectId: s.projectId, target: null },
        () => {},
        "thought",
      );
      remaining = remaining.filter((i) => i.id !== t.id);
      save(remaining);
    }
    s.switchMode("canvas");
  };
  const ship = async () => {
    const report = [
      plan,
      "代码 · " + (card?.phase || card?.stateLabel || "未启动"),
      ...slides.map((n) => n + " · " + pages[n]),
      ...scenes.map(
        (time, i) => time + " · " + pages[slides[i + 1]!] + (checks[time] ? " ✓" : " 待确认"),
      ),
      ...stages.map((t) => t.name + (checks[t.name] ? " ✓" : " 待复核")),
    ].join("\n\n");
    await s.create(
      {
        title: "工作记录 · " + title,
        text: report,
        target: null,
        projectId: s.projectId,
        files: [],
      },
      () => {},
      "thought",
    );
    s.switchMode("canvas");
  };
  return (
    <div data-wb="cockpit">
      <section data-wb="workbench">
        <header>
          <span>
            <BellOffIcon size={16} />
            外部消息已静音 · {s.inbox.length}
          </span>
          <Timer />
          <button
            type="button"
            data-wb="ink"
            disabled={s.busy}
            onClick={() => void s.perform(ship)}
          >
            保存工作记录并返回 →
          </button>
        </header>
        <nav data-wb="tool-row">
          {tabs.map((tab, i) => (
            <button type="button" key={tab} aria-pressed={i === stage} onClick={() => setStage(i)}>
              {tab}
            </button>
          ))}
        </nav>
        <article data-wb="sheet">
          {cards.length ? (
            <select
              aria-label="专注事项"
              value={card?.topic.id}
              onChange={(e) => {
                setSelection({ ...selection, [scope]: e.target.value });
                setRevision("");
              }}
            >
              {cards.map((c) => (
                <option key={c.topic.id} value={c.topic.id}>
                  {c.topic.title}
                </option>
              ))}
            </select>
          ) : (
            <h2>{title}</h2>
          )}
          {stage === 0 && (
            <>
              <h3>主线思路大纲</h3>
              <textarea
                aria-label="主线思路大纲"
                value={plan}
                onChange={(e) => update({ outline: e.target.value })}
              />
              <div data-wb="derive">
                {stages.map(({ name, Icon, tab }) => (
                  <button type="button" key={name} onClick={() => setStage(tab)}>
                    <Icon size={24} />
                    {name} <span>↗</span>
                  </button>
                ))}
              </div>
            </>
          )}
          {stage === 1 && (
            <>
              <h3>AI 执行状态</h3>
              {card?.ws && (
                <div
                  data-wb="flow-live-ws-monitor"
                  className="mb-3 rounded-lg border border-emerald-500/35 bg-emerald-500/10 px-3 py-2 text-[12px] text-emerald-900 dark:text-emerald-100"
                >
                  <div className="font-semibold text-emerald-700 dark:text-emerald-300">
                    ● 实时施工监测：{card.ws.ownerName || "本机"} · {card.ws.toolId || "CLI"} ·{" "}
                    {card.ws.dirtySummary || (card.ws.dirty ? "有未提交改动" : "施工中")}
                  </div>
                  {(card.ws.modifiedFiles?.length ?? 0) > 0 && (
                    <div className="mt-0.5 font-mono text-[11px] opacity-85">
                      {card.ws.modifiedFiles!.slice(0, 5).join("、")}
                    </div>
                  )}
                  {card.ws.localAvailable !== false && card.ws.worktreePath && card.ws.dirty && (
                    <button
                      type="button"
                      data-wb="flow-ws-freeze-btn"
                      disabled={s.busy || s.offline}
                      onClick={() =>
                        void s.perform(() => s.freezeTopicWorkspace(card.topic, card.ws!.worktreePath))
                      }
                      className="mt-2 rounded border border-emerald-600 bg-emerald-600 px-3 py-1 text-[11.5px] font-medium text-white hover:bg-emerald-700 disabled:opacity-50"
                    >
                      ↑ 一键封版并提交候选版
                    </button>
                  )}
                </div>
              )}
              <p role="status">
                {card?.model || s.device.label} · {card?.blocked || card?.phase || "尚未启动"}{" "}
                <RunProgress phase={card?.phase} />
              </p>
              <p>{plan}</p>
              {card && (
                <button
                  type="button"
                  data-wb="ink"
                  disabled={s.busy}
                  onClick={() =>
                    void s.perform(async () => {
                      await s.dispatch(card.topic, s.device.id, false, plan);
                    })
                  }
                >
                  交给 {s.device.label}
                </button>
              )}
            </>
          )}
          {stage === 2 && (
            <>
              <div data-wb="tool-row">
                {slides.map((name, i) => (
                  <button
                    type="button"
                    key={name}
                    aria-pressed={slide === name}
                    onClick={() => {
                      setSlide(name);
                      setRevision("");
                    }}
                  >
                    P{i + 1} · {name}
                  </button>
                ))}
              </div>
              <div data-wb="slide">{pages[slide]}</div>
              <form
                data-wb="tool-row"
                onSubmit={(e) => {
                  e.preventDefault();
                  setNotes({ ...notes, [slide]: revision });
                  setRevision("");
                }}
              >
                <input
                  data-wb="field"
                  placeholder="用一句话改写本页"
                  value={revision}
                  onChange={(e) => setRevision(e.target.value)}
                />
                <button type="submit" disabled={!revision.trim()}>
                  更新本页
                </button>
              </form>
            </>
          )}
          {stage === 3 &&
            scenes.map((time, i) => (
              <button
                type="button"
                data-wb="tool-item"
                key={time}
                aria-pressed={!!checks[time]}
                onClick={() => setChecks({ ...checks, [time]: !checks[time] })}
              >
                <b>{time}</b>
                {pages[slides[i + 1]!]}
                <small>{checks[time] ? "✓ 已确认" : "确认本幕"}</small>
              </button>
            ))}
          {stage === 4 && (
            <>
              <h3>交付自检</h3>
              {stages.map(({ name }) => (
                <label data-wb="tool-item" key={name}>
                  <input
                    type="checkbox"
                    checked={!!checks[name]}
                    onChange={() => setChecks({ ...checks, [name]: !checks[name] })}
                  />
                  {name} 已复核
                </label>
              ))}
              <button
                type="button"
                data-wb="ink"
                disabled={s.busy || !stages.every((t) => checks[t.name])}
                onClick={() => void s.perform(ship)}
              >
                保存工作记录并返回
              </button>
            </>
          )}
        </article>
      </section>
      <aside data-wb="catcher">
        <h2>🫧 灵感暂存槽</h2>
        <form
          data-wb="tool-row"
          onSubmit={(e) => {
            e.preventDefault();
            if (!idea.trim()) return;
            save([{ id: randomUUID(), text: idea.trim() }, ...thoughts]);
            setIdea("");
          }}
        >
          <input
            data-wb="field"
            placeholder="回车记下灵感…"
            value={idea}
            onChange={(e) => setIdea(e.target.value)}
            disabled={s.busy}
          />
          <button type="submit" disabled={s.busy}>
            记下
          </button>
        </form>
        {thoughts.map((t) => (
          <div data-wb="tool-item" key={t.id}>
            {t.text}
            <button
              type="button"
              disabled={s.busy}
              aria-label="移除灵感"
              onClick={() => save(thoughts.filter((i) => i.id !== t.id))}
            >
              <XIcon size={15} />
            </button>
          </div>
        ))}
        <button
          type="button"
          data-wb="ink"
          disabled={!thoughts.length || s.busy}
          onClick={() => void s.perform(flush)}
        >
          一键转成画布卡片并切回
        </button>
      </aside>
    </div>
  );
}
