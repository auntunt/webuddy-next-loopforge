/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { CandidateChip } from "./DeliverySheetPanel";
import { createContext, useContext, useState, type ReactNode } from "react";
import {
  AlertTriangleIcon,
  ChartNoAxesColumnIcon,
  CheckCircle2Icon,
  MilestoneIcon,
  CheckIcon,
  Columns2Icon,
  GavelIcon,
  ListChecksIcon,
  PackageOpenIcon,
  ZapIcon,
} from "lucide-react";
import { buildGitKBPublishPayload } from "../../lib/kbSelection";
import { webuddyCompanionApi as api, type CollabTopic } from "../client";
import {
  WIDGET,
  hasOnlyLocalOnlyWorktrees,
  isDegradedTemplate,
  parseTable,
  type WidgetKind,
  metadata,
  openObjections,
} from "../state/canvas";
import { isLatestRunSupersededByDelivery } from "../state/taskPresentation";
import { deliverySheet } from "../state/deliverySheet";
import { shouldShowLocalStart } from "../state/studioFocusHelpers";
import {
  deriveHandoffWidgetState,
  isTopicClaimedOnServer,
  resolveRetryDevice,
} from "../state/unifiedTakeover";
import type { Studio } from "../state/useStudioCanvas";
import type { Item } from "../state/canvasLayout";
import { type useTaskCards, latestDecision } from "./TaskBoard";

type Cards = ReturnType<typeof useTaskCards>;
export type CanvasNode = Item & {
  title: string;
  body: ReactNode;
  topicIds?: string[];
  focal?: number;
  createdAt?: string;
  fresh?: boolean;
};
const TITLE: Record<string, string> = {
  ...Object.fromEntries(Object.entries(WIDGET).map(([kind, w]) => [kind, w.title])),
  delivery: "交付回执",
};
const estimates: Record<WidgetKind, number> = {
  poll: 232,
  handoff: 208,
  slider: 236,
  checklist: 220,
  metric_matrix: 236,
  timeline: 148,
};
const stages = [
  ["讨论", "草稿", "讨论中", "有分歧"],
  ["拍板", "已拍板"],
  ["执行", "执行中", "需要你回答", "没有完成", "待修改", "已停止"],
  ["验收", "待验收"],
  ["交付", "已交付", "已结项"],
] as const;
function Timeline({ cards, s }: { cards: Cards; s: Studio }) {
  const groups = stages.map(([label, ...states]) => ({
    label,
    items: cards.filter((c) => states.some((state) => state === c.stateLabel)),
  }));
  const last = groups.findLastIndex((g) => g.items.length);
  return (
    <div data-wb="timeline">
      {groups.map(({ label, items }, i) => {
        const tone = items.some((c) => c.stateLabel === "有分歧" || c.presentation.priority < 3)
          ? "urgent"
          : items.length
            ? "active"
            : i < last
              ? "done"
              : "draft";
        return (
          <button
            type="button"
            key={label}
            data-tone={tone}
            data-current={last === i}
            disabled={!items.length}
            onClick={() => s.setDetailId(items[0]!.topic.id)}
          >
            <i>{tone === "done" && <CheckIcon size={10} />}</i>
            {label}
            <b>{items.length}</b>
          </button>
        );
      })}
    </div>
  );
}
function Matrix({ cards, s, result }: { cards: Cards; s: Studio; result: string }) {
  const { head, rows } = parseTable(result);
  const delivered = cards.filter((c) => ["已交付", "已结项"].includes(c.stateLabel)).length;
  const tiles = rows.length
    ? rows
    : [
        [
          "讨论条数",
          String(
            s.topics.reduce(
              (sum, t) => sum + (s.details[t.id]?.entries.length ?? t.entryCount ?? 0),
              0,
            ),
          ),
        ],
        [
          "附件",
          String(
            s.topics.reduce(
              (sum, t) =>
                sum +
                (s.files[t.id]?.length ?? s.details[t.id]?.sources.length ?? t.sourceCount ?? 0),
              0,
            ),
          ),
        ],
        ["在线 AI", String(s.agents)],
        ["交付率", cards.length ? Math.round((100 * delivered) / cards.length) + "%" : "暂无"],
      ];
  const seen = new Map<string, number>();
  return (
    <>
      <small>{rows.length ? head.slice(1).join(" / ") : "实时协同指标 · 暂无成本数据"}</small>
      <div data-wb="matrix">
        {tiles.map(([label = "", a = "", b = ""]) => {
          const x = parseFloat(a),
            y = parseFloat(b),
            max = Math.max(x, y);
          const occurrence = (seen.get(label) ?? 0) + 1;
          seen.set(label, occurrence);
          return (
            <div key={label + ":" + occurrence}>
              <small>{label}</small>
              <strong>
                {a}
                {b && " / " + b}
              </strong>
              {Number.isFinite(max) && x >= 0 && y >= 0 && (
                <>
                  <i style={{ width: (100 * x) / (max || 1) + "%" }} />
                  <i style={{ width: (100 * y) / (max || 1) + "%" }} />
                </>
              )}
            </div>
          );
        })}
      </div>
    </>
  );
}
function Comparison({ before, after }: { before: string; after: string }) {
  return (
    <div data-wb="split">
      <p>
        <strong>原需求</strong>
        {before}
      </p>
      <p>
        <strong>AI 建议</strong>
        {after}
      </p>
    </div>
  );
}
export const CompactCanvas = createContext(false);
function MicroBody({ children }: { children: ReactNode }) {
  const compact = useContext(CompactCanvas);
  return compact ? (
    <details>
      <summary>展开查看</summary>
      {children}
    </details>
  ) : (
    children
  );
}
const icons: Record<string, typeof PackageOpenIcon> = {
  timeline: MilestoneIcon,
  metric_matrix: ChartNoAxesColumnIcon,
  poll: GavelIcon,
  slider: Columns2Icon,
  checklist: ListChecksIcon,
};
function Widget({
  s,
  topic,
  kind,
  custom,
  cards,
  checkedIds,
}: {
  checkedIds: ReadonlySet<string>;
  s: Studio;
  topic: CollabTopic;
  kind: string;
  custom: boolean;
  cards: Cards;
}) {
  const [localSigned, setLocalSigned] = useState("");
  const [signing, setSigning] = useState(false);
  const [handoffError, setHandoffError] = useState("");
  const detail = s.details[topic.id];
  const entries = detail?.entries ?? [];
  const meta = metadata(topic);
  const sheet = deliverySheet(detail);
  const acceptEntry = entries.findLast((e) => e.summary === "接手任务" || e.summary === "签收接单");
  const businessAccepted = topic.status === "resolved";
  const serverClaimed = isTopicClaimedOnServer(topic, detail);
  const runActive = Boolean(
    detail?.latestRun &&
      ["queued", "queued_for_device", "running", "verifying"].includes(
        detail.latestRun.status ?? "",
      ) &&
      !isLatestRunSupersededByDelivery(detail),
  );
  const handoffState = deriveHandoffWidgetState(topic, detail, {
    hasOpenObjections: openObjections(detail).length > 0,
    hasAcceptEntry: Boolean(acceptEntry),
  });
  const isTerminalOrBlocked =
    handoffState.kind === "env_blocked" ||
    handoffState.kind === "failed" ||
    handoffState.kind === "cancelled";
  const accepted =
    !isTerminalOrBlocked &&
    (Boolean(acceptEntry) || serverClaimed || businessAccepted || Boolean(localSigned));
  const claimedLabel =
    detail?.takeoverRequest?.acceptedBy ||
    topic.assigneeName ||
    topic.executorDeviceName ||
    "";
  const hasLocalWorkspace = Boolean(
    s.resolveTopicProject(topic)?.workspaceRoot ||
      s.projects.some((p) => !p.localOnly && Boolean(p.workspaceRoot)),
  );
  const onlyLocalWorktrees =
    !hasLocalWorkspace && hasOnlyLocalOnlyWorktrees(s.projects, topic.projectId);
  const canStartLocally = shouldShowLocalStart({
    topic,
    detail,
    currentUser: s.currentUser,
    hasLocalWorkspace,
  });
  const retryDevice = resolveRetryDevice(topic, detail, s.devices, s.device);
  const designatedAssigneeName = (
    detail?.deliverySheet?.topic?.assigneeName ||
    detail?.topic?.assigneeName ||
    topic.assigneeName ||
    detail?.workSummary?.assigneeName ||
    detail?.takeoverRequest?.assigneeName ||
    ""
  ).trim();
  const votes = entries.filter((e) => e.summary === "画布投票");
  const decision = latestDecision(detail);
  const isHandoffKind = kind === "handoff" || kind === "delivery";
  const Icon = isHandoffKind
    ? isTerminalOrBlocked
      ? AlertTriangleIcon
      : accepted
        ? CheckCircle2Icon
        : (icons[kind] ?? PackageOpenIcon)
    : (icons[kind] ?? PackageOpenIcon);
  const sameTitle = custom && topic.title === TITLE[kind];
  const tasks = kind === "checklist" ? cards.map((c) => c.topic) : [];
  const rows = tasks.length ? tasks : [topic];
  const checked = rows.filter((t) => checkedIds.has(t.id)).length;
  const result = entries.findLast((e) => e.kind === "orchestrator_note")?.bodyMarkdown;
  const headerTitle = isHandoffKind
    ? isTerminalOrBlocked
      ? handoffState.title
      : businessAccepted
        ? "已验收交付"
        : accepted
          ? "已接手"
          : openObjections(detail).length > 0
            ? "待拍板交接"
            : (TITLE[kind] ?? TITLE.handoff)
    : (TITLE[kind] ?? TITLE.handoff);
  const runSignAndDispatch = () => {
    setHandoffError("");
    setSigning(true);
    void s
      .dispatch(topic, s.device.id, true)
      .then((result) => {
        setLocalSigned(
          result === "started"
            ? `已接手并交给 ${s.device.label}`
            : result === "local-only"
              ? "仅在本地记录接手"
              : "已接手，交接待执行",
        );
      })
      .catch((e) => {
        const msg = e instanceof Error ? e.message : String(e);
        setHandoffError(msg);
        s.notify(msg);
      })
      .finally(() => setSigning(false));
  };
  const runSignOnly = () => {
    setHandoffError("");
    setSigning(true);
    const op = s.local[topic.id]
      ? s.entry(topic, "接手任务 · 人工接手", undefined, "接手任务").then(() => {
          setLocalSigned("接手任务 · 人工接手");
          s.notify("已接手");
        })
      : s.dispatch(topic, s.device.id, true).then((result) => {
          setLocalSigned(
            result === "started"
              ? `已认领并交给 ${s.device.label}`
              : "已认领，交接待执行",
          );
        });
    void op
      .catch((e) => {
        const msg = e instanceof Error ? e.message : String(e);
        setHandoffError(msg);
        s.notify(msg);
      })
      .finally(() => setSigning(false));
  };
  return (
    <>
      <h3 data-drag="">
        <Icon size={17} />
        {sameTitle ? (
          <button type="button" onClick={() => s.setDetailId(topic.id)}>
            {topic.title} ↗
          </button>
        ) : (
          headerTitle
        )}
        <small>
          {kind === "poll"
            ? votes.length + " 票"
            : kind === "checklist"
              ? checked + " / " + rows.length
              : !isHandoffKind
                ? null
                : isTerminalOrBlocked
                  ? handoffState.badge
                  : businessAccepted
                    ? "已验收"
                    : accepted
                      ? "已接手"
                      : openObjections(detail).length > 0
                        ? "有分歧"
                        : "待接手"}
        </small>
      </h3>
      {!sameTitle && (custom || kind !== "checklist") && (
        <button type="button" data-wb="artifact-title" onClick={() => s.setDetailId(topic.id)}>
          {topic.title} ↗
        </button>
      )}
      {(kind === "handoff" || kind === "delivery") && <CandidateChip detail={detail} />}
      {kind === "poll" && (
        <>
          {["同意当前方案", "需要调整"].map((option) => {
            const count = votes.filter((e) => e.bodyMarkdown === option).length;
            const pct = votes.length ? Math.round((count / votes.length) * 100) : 0;
            return (
              <button
                key={option}
                data-wb="vote"
                type="button"
                disabled={s.busy}
                onClick={() => void s.perform(() => s.entry(topic, option, undefined, "画布投票"))}
              >
                <span>{option}</span>
                <b>
                  {pct}% · {count} 票
                </b>
                <progress max={100} value={pct} />
              </button>
            );
          })}
        </>
      )}
      {kind === "timeline" && <Timeline cards={cards} s={s} />}
      {kind === "metric_matrix" && <Matrix cards={cards} s={s} result={result ?? ""} />}
      {kind === "slider" && (
        <Comparison
          before={meta.rawSpoken || topic.title}
          after={
            result ||
            meta.polishedPrompt ||
            decision?.bodyMarkdown ||
            topic.docMarkdown ||
            "等待修订"
          }
        />
      )}
      {kind === "checklist" && (
        <div data-wb="artifact-list">
          {rows.map((t) => (
            <div key={t.id}>
              <input
                type="checkbox"
                aria-label={t.title}
                disabled={s.busy}
                checked={checkedIds.has(t.id)}
                onChange={(e) => {
                  const deliveryChecked = e.target.checked;
                  void s.perform(() => s.patch(t, { deliveryChecked }));
                }}
              />
              <button type="button" onClick={() => s.setDetailId(t.id)}>
                {t.title}
              </button>
            </div>
          ))}
        </div>
      )}
      {isHandoffKind &&
        (isTerminalOrBlocked ? (
          <div data-wb="handoff-done" data-tone={handoffState.tone}>
            <p data-wb="handoff-error">
              <AlertTriangleIcon size={14} />
              <span>{handoffState.headline}</span>
            </p>
            <div data-wb="handoff-after">
              <button type="button" onClick={() => s.setDetailId(topic.id)}>
                查看详情 ↗
              </button>
              {canStartLocally && (
                <button
                  type="button"
                  disabled={
                    s.busy ||
                    signing ||
                    (handoffState.kind !== "env_blocked" && retryDevice.status === "offline")
                  }
                  onClick={() =>
                    void s.perform(async () => {
                      setHandoffError("");
                      if (handoffState.kind === "env_blocked") {
                        await s.recheckTopicEnv(topic);
                      } else {
                        await s.dispatch(topic, retryDevice.id, false);
                      }
                    })
                  }
                >
                  {handoffState.kind === "env_blocked"
                    ? "重新检查并继续"
                    : `用 ${retryDevice.label} 重试`}
                </button>
              )}
            </div>
          </div>
        ) : accepted ? (
          <div data-wb="handoff-done">
            <p data-wb="handoff-receipt">
              <CheckCircle2Icon size={14} />
              <span>
                {businessAccepted
                  ? `已完成业务验收${sheet.current?.versionLabel ? ` · ${sheet.current.versionLabel}` : ""}`
                  : runActive
                    ? `执行中${claimedLabel ? ` · ${claimedLabel}` : ""}`
                    : claimedLabel
                      ? `已由 ${claimedLabel} 接手`
                      : acceptEntry?.bodyMarkdown.split("\n")[0] || localSigned}
              </span>
            </p>
            <div data-wb="handoff-after">
              <button type="button" onClick={() => s.setDetailId(topic.id)}>
                查看详情 ↗
              </button>
              {!(businessAccepted && !sheet.awaitingNextEnv) &&
                !runActive &&
                !serverClaimed &&
                canStartLocally && (
                <button
                  type="button"
                  disabled={s.busy || signing || s.device.status === "offline"}
                  onClick={() =>
                    void s.perform(async () => {
                      setHandoffError("");
                      await s.dispatch(topic, s.device.id, false);
                    })
                  }
                >
                  继续交给 {s.device.label}
                </button>
              )}
            </div>
          </div>
        ) : openObjections(detail).length > 0 ? (
          <button type="button" data-wb="tool-item" onClick={() => s.setDetailId(topic.id)}>
            先查看分歧并拍板
            <small>{openObjections(detail).length} 条未解决 →</small>
          </button>
        ) : !canStartLocally ? (
          <div data-wb="handoff-done">
            <p data-wb="handoff-receipt">
              <span>
                {designatedAssigneeName
                  ? `已指派给 ${designatedAssigneeName}，等待其接手执行`
                  : !hasLocalWorkspace
                    ? onlyLocalWorktrees
                      ? "当前仅有纯本地工作区，不接收团队派发；请为该项目关联本机仓库目录或新建关联项目的团队工作区"
                      : "当前设备未绑定本地仓库，请在执行设备上接手"
                    : "等待执行人接手"}
              </span>
            </p>
            <div data-wb="handoff-after">
              <button type="button" onClick={() => s.setDetailId(topic.id)}>
                查看详情 ↗
              </button>
              {!hasLocalWorkspace && topic.projectId && (
                <button
                  type="button"
                  disabled={s.busy}
                  onClick={() =>
                    void s.perform(async () => {
                      await s.pickLocalFolderForProject(topic.projectId!);
                    })
                  }
                >
                  关联本机仓库目录
                </button>
              )}
            </div>
          </div>
        ) : (
          <>
            {handoffError && <p data-wb="handoff-error">{handoffError}</p>}
            <div data-wb="handoff-actions">
              <button
                type="button"
                data-wb="ink"
                disabled={s.busy || signing || s.device.status === "offline"}
                onClick={runSignAndDispatch}
              >
                {signing ? "接手并启动中…" : `接手并交给 ${s.device.label}`}
              </button>
              <button
                type="button"
                data-wb="handoff-secondary"
                disabled={s.busy || signing}
                onClick={runSignOnly}
              >
                接手任务
              </button>
            </div>
          </>
        ))}
    </>
  );
}
export function useArtifactNodes(
  s: Studio,
  checkedIds: ReadonlySet<string>,
  cards: Cards,
  bento: boolean,
) {
  const [trial, setTrial] = useState(false);
  const [adopted, setAdopted] = useState("");
  const topics = s.topics;
  const first = topics[0];
  const custom = topics.filter((t) => metadata(t).widget);
  const basic = topics.filter((t) => !metadata(t).widget);
  const objections = topics.flatMap((t) => openObjections(s.details[t.id]));
  const disputed = topics.find((t) => openObjections(s.details[t.id]).length);
  const suggested = s.rstack?.suggestedRules?.find(
    (r) => r.count >= 2 && topics.some((t) => t.id === r.topicId),
  );
  const target = topics.find((t) => t.id === suggested?.topicId) ?? disputed ?? first;
  const saved =
    target && metadata(target).rule
      ? target
      : !disputed && !suggested
        ? topics.find((t) => metadata(t).rule)
        : undefined;
  const rule =
    suggested?.draftRule ||
    `「${target?.title ?? "团队协作"}」出现分歧时，先记录双方依据，由负责人拍板后再派发。`;
  const active = (adopted === rule ? adopted : "") || (saved && metadata(saved).rule);
  const decision = topics
    .map((t) => latestDecision(s.details[t.id]))
    .filter((e) => !!e)
    .sort((a, b) => b.createdAt.localeCompare(a.createdAt))[0];
  const tasks = cards.filter((c) => !metadata(c.topic).widget);
  const nodes: CanvasNode[] = [];
  const isStaleDegradedWidget = (topic: CollabTopic) => {
    if (topic.id === s.fresh) return false;
    const detail = s.details[topic.id];
    const note = detail?.entries.findLast((e) => e.kind === "orchestrator_note")?.bodyMarkdown;
    return isDegradedTemplate(note) || isDegradedTemplate(metadata(topic).polishedPrompt);
  };
  const activeCustom = custom.filter((t) => !isStaleDegradedWidget(t));
  const kinds = new Set(activeCustom.map((t) => metadata(t).widget));
  function add(kind: string, topic: CollabTopic | undefined, manual = false) {
    if (!topic || (!manual && kinds.has(kind))) return;
    const detail = s.details[topic.id];
    const isHandoffNode = kind === "handoff" || kind === "delivery";
    const handoffState = isHandoffNode
      ? deriveHandoffWidgetState(topic, detail, {
          hasOpenObjections: openObjections(detail).length > 0,
          hasAcceptEntry: Boolean(
            detail?.entries.some((e) => e.summary === "接手任务" || e.summary === "签收接单"),
          ),
        })
      : null;
    const handoffUrgent =
      handoffState?.kind === "failed" || handoffState?.kind === "env_blocked";
    const urgent = (kind === "poll" && openObjections(detail).length > 0) || handoffUrgent;
    const accepted =
      !handoffUrgent &&
      handoffState?.kind !== "cancelled" &&
      (detail?.entries.some((e) => e.summary === "接手任务" || e.summary === "签收接单") ||
        isTopicClaimedOnServer(topic, detail) ||
        topic.status === "resolved");
    const fresh = manual && topic.id === s.fresh;
    const collective = ["checklist", "timeline", "metric_matrix"].includes(kind);
    const focal = fresh
      ? 100
      : urgent
        ? 90
        : kind === "handoff" && !accepted
          ? 80
          : kind === "checklist" &&
              tasks.some((c) => c.stateLabel === "待验收" && !checkedIds.has(c.topic.id))
            ? 70
            : kind === "metric_matrix"
              ? 60
              : kind === "timeline"
                ? 55
                : kind === "slider"
                  ? 50
                  : 40;
    nodes.push({
      id: manual ? "w:" + topic.id : "auto:" + kind,
      kind: "artifact",
      title: isHandoffNode && handoffState ? handoffState.title : (TITLE[kind] ?? WIDGET.handoff.title),
      h: estimates[kind as WidgetKind] ?? 208,
      tone: urgent
        ? "urgent"
        : handoffState?.kind === "cancelled"
          ? "draft"
          : kind === "handoff" ||
              kind === "delivery" ||
              (kind === "checklist" && tasks.length && tasks.every((c) => checkedIds.has(c.topic.id)))
            ? "done"
            : "active",
      ...(kind === "timeline" ? { span: "wide" } : {}),
      createdAt: topic.createdAt,
      focal,
      fresh,
      topicIds: collective ? [topic.id, ...basic.map((t) => t.id)] : [topic.id],
      body: (
        <section data-wb="artifact" data-kind={kind}>
          <Widget
            key={topic.id}
            s={s}
            kind={kind}
            custom={manual}
            checkedIds={checkedIds}
            cards={tasks}
            topic={topic}
          />
        </section>
      ),
    });
  }
  for (const topic of activeCustom)
    if (!(s.pending && topic.id === s.fresh && metadata(topic).widget === s.pending))
      add(metadata(topic).widget, topic, true);
  const count = nodes.length;
  add(
    "poll",
    basic.find((t) => openObjections(s.details[t.id]).length),
  );
  if (!kinds.has("handoff") && !kinds.has("delivery")) {
    add(
      "handoff",
      basic.find(
        (t) =>
          !s.details[t.id]?.entries.some(
            (e) => e.summary === "接手任务" || e.summary === "签收接单",
          ) && t.status === "active",
      ),
    );
  }
  if (basic.length >= 2) add("checklist", basic[0]);
  add(
    "slider",
    basic.find(
      (t) =>
        metadata(t).polishedPrompt &&
        !isDegradedTemplate(metadata(t).polishedPrompt) &&
        !isDegradedTemplate(
          s.details[t.id]?.entries.findLast((e) => e.kind === "orchestrator_note")?.bodyMarkdown,
        ),
    ),
  );
  if (basic.length >= 3) add("timeline", basic[0]);
  if (nodes.length === count) add("handoff", basic[0]);
  if (s.pending)
    nodes.push({
      id: "pending:" + s.pending,
      kind: "pending",
      title: "AI 正在生成…",
      tone: "active",
      h: 160,
      focal: 110,
      body: (
        <section data-wb="artifact" data-kind="pending" role="status">
          AI 正在生成…
        </section>
      ),
    });
  nodes.sort(
    (a, b) =>
      (b.focal ?? 0) - (a.focal ?? 0) || (b.createdAt ?? "").localeCompare(a.createdAt ?? ""),
  );
  if (active || trial || suggested || objections.length >= 2)
    nodes.push({
      id: "rule",
      topicIds: target ? [target.id] : [],
      kind: "micro",
      title: active ? "已采纳的团队规则" : "AI 建议的团队规则",
      tone: active ? "done" : "urgent",
      h: 96,
      body: (
        <section data-wb="artifact" data-kind={active ? "active" : "rule"}>
          <h3 data-drag="">
            {active ? "已采纳的团队规则" : "AI 建议的团队规则"}
            <small>
              {active
                ? "生效中"
                : trial
                  ? "试用"
                  : Math.max(objections.length, suggested?.count ?? 0) + " 次分歧"}
            </small>
          </h3>
          <MicroBody>
            <p>{active || rule}</p>
            {!active && (
              <button
                type="button"
                data-wb="ink"
                disabled={s.busy}
                onClick={() =>
                  void s.perform(async () => {
                    if (!s.offline && !s.local[target?.id ?? ""]) {
                      const publishProjectId = target?.projectId || s.projectId || "";
                      const { result } = await api.publishGitKB(
                        s.base,
                        buildGitKBPublishPayload({
                          title: suggested?.title || "分歧处理约定",
                          content: rule,
                          category: "rules",
                          projectId: publishProjectId,
                          scope: publishProjectId ? "project" : "org",
                          commit: true,
                          push: true,
                        }),
                      );
                      if (!result.pushed) {
                        s.notify("已写入本地 Git，尚未推送");
                        return;
                      }
                      setAdopted(rule);
                      if (target) await s.patch(target, { adoptedRule: rule });
                      s.notify("已写入团队知识库（需在目标工作区手动挂载）");
                    } else {
                      setAdopted(rule);
                      s.notify("仅本次离线画布采纳", () => setAdopted(""));
                    }
                  })
                }
              >
                采纳并写入团队知识库
              </button>
            )}
          </MicroBody>
        </section>
      ),
    });
  if (decision)
    nodes.push({
      id: "decision",
      topicIds: [decision.topicId],
      kind: "micro",
      title: "最新共识",
      tone: "active",
      h: 96,
      body: (
        <section data-wb="artifact">
          <h3 data-drag="">最新共识</h3>
          <MicroBody>
            <button type="button" onClick={() => s.setDetailId(decision.topicId)}>
              {decision.bodyMarkdown}
            </button>
          </MicroBody>
        </section>
      ),
    });
  function spawn(kind: WidgetKind) {
    const { title, prompt } = WIDGET[kind];
    void s.perform(() =>
      s.create(
        { text: prompt, title, projectId: s.projectId, target: null, files: [] },
        () => {},
        kind,
      ),
    );
  }
  const pills = (
    <details data-wb="add-board">
      <summary>+ 添加看板</summary>
      <div data-wb="spawn">
        {(Object.keys(WIDGET) as WidgetKind[]).map((kind) => (
          <button key={kind} type="button" disabled={s.busy} onClick={() => spawn(kind)}>
            <b>+</b>
            {WIDGET[kind].pill.slice(1)}
          </button>
        ))}
      </div>
    </details>
  );
  return {
    nodes,
    pills,
    header: (
      <>
        <hgroup>
          <h2>{bento ? "团队与项目 · " : ""}最新成果</h2>
        </hgroup>
        <button type="button" onClick={() => setTrial(true)}>
          <ZapIcon size={14} />
          提炼团队规则
        </button>
      </>
    ),
  };
}
