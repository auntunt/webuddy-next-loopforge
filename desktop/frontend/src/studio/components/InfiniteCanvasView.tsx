/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { TaskOutcomeCard } from "./TaskOutcomeCard";
import { CandidateChip } from "./DeliverySheetPanel";
import {
  GripVerticalIcon,
  LayoutGridIcon,
  Maximize2Icon,
  Minimize2Icon,
  OrbitIcon,
  BookOpenIcon,
  LayersIcon,
  Wand2Icon,
} from "lucide-react";
import { observeResize } from "../adapters/utils";
import { useGT, T } from "../adapters/ui";
import {
  useEffectEvent,
  useEffect,
  useRef,
  useState,
  type MouseEvent,
  type PointerEvent,
} from "react";
import { useTaskCards } from "./TaskBoard";
import { CompactCanvas, useArtifactNodes, type CanvasNode } from "./CanvasArtifacts";
import { CanvasDetail, CanvasMenu, DeleteTopic, menuPoint } from "./CanvasDetail";
import { AgentSwitch } from "./AgentSwitch";
import { TONE, type Tone, PANEL, displayName, groupByName, metadata } from "../state/canvas";
import { shouldShowLocalStart } from "../state/studioFocusHelpers";
import { plainSummary } from "../state/taskState";
import type { Studio } from "../state/useStudioCanvas";
import { useCanvasLayout } from "../state/useCanvasLayout";
import { pickArrangement, tether, CONTROLS, U, type Rects } from "../state/canvasLayout";

type Cards = ReturnType<typeof useTaskCards>;
type Camera = { x: number; y: number; scale: number };

function zoom(camera: Camera, factor: number, x: number, y: number) {
  const scale = Math.min(2.5, Math.max(0.1, camera.scale * factor));
  return {
    scale,
    x: x - ((x - camera.x) * scale) / camera.scale,
    y: y - ((y - camera.y) * scale) / camera.scale,
  };
}

function pulse(el: SVGAnimationElement | null) {
  if (el && !window.matchMedia("(prefers-reduced-motion: reduce)").matches) el.beginElement();
}
function connections(nodes: CanvasNode[], rects: Rects, focus: string, hero: string | undefined) {
  const linked = new Set(["core", focus]);
  const edges: { from: string; to: string; tone: Tone; hot: boolean }[] = [];
  let urgent = 0;
  for (const n of nodes) {
    if (["head", "label", "core"].includes(n.kind)) continue;
    const hot = focus === "core" || focus === n.id;
    if (hot) linked.add(n.id);
    if (hot || n.id === hero || (n.kind === "cluster" && n.tone === "urgent" && urgent++ < 3))
      edges.push({ from: "core", to: n.id, tone: n.tone, hot });
  }
  const target = nodes.find((n) => n.id === focus);
  if (target?.topicIds) {
    const ids = new Set(target.topicIds);
    for (const n of nodes) {
      if (
        !(
          (n.kind === "cluster" && target.kind === "artifact") ||
          (n.kind === "artifact" && target.kind === "cluster")
        ) ||
        !n.topicIds?.some((id) => ids.has(id))
      )
        continue;
      linked.add(n.id);
      edges.push({ from: focus, to: n.id, tone: n.tone, hot: true });
    }
  }
  const links = edges
    .sort((a, b) => Number(b.hot) - Number(a.hot))
    .slice(0, 8)
    .flatMap((e) => {
      const path = tether(rects[e.from]!, rects[e.to]!);
      return path ? [{ ...path, ...e, id: JSON.stringify([e.from, e.to]) }] : [];
    });
  return { links, linked };
}
type Drag = {
  id: string;
  pointer: number;
  sx: number;
  sy: number;
  ox: number;
  oy: number;
  active: boolean;
  camera: Camera;
};
function Viewport({
  nodes,
  layout,
  detail,
  hero,
  boardMenu,
  onNodeMoved,
}: {
  boardMenu: (event: MouseEvent, node: CanvasNode) => void;
  nodes: CanvasNode[];
  layout: ReturnType<typeof useCanvasLayout>;
  detail: string;
  hero: string | undefined;
  onNodeMoved?: (id: string, x: number, y: number) => void;
}) {
  const gt = useGT();
  const viewport = useRef<HTMLDivElement>(null),
    world = useRef<HTMLDivElement>(null);
  const drag = useRef<Drag | null>(null),
    frame = useRef(0),
    timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const [moving, setMoving] = useState<{ id: string; x: number; y: number; camera: Camera } | null>(
    null,
  );
  const [hover, setHover] = useState("");
  const [camera, setCamera] = useState<Camera | null>(null);
  const [animate, setAnimate] = useState(false);
  const [size, setSize] = useState<{
    w: number;
    h: number;
    desktop: boolean;
    heights: Record<string, number>;
  }>({
    w: 0,
    h: 0,
    heights: {},
    desktop: false,
  });
  const ids = nodes.map((n) => n.id).join("|");
  const { mode, pos } = layout.state;
  const free = mode === "free";
  const measured = nodes.map((n) => ({ ...n, h: size.heights[n.id] ?? n.h }));
  const {
    rects,
    box,
    k,
    camera: initial,
  } = pickArrangement(mode, measured, size.w, size.h, pos, size.desktop, layout.state.tracks);
  // A density change can itself shrink the board past the exit threshold.
  const [compactAt, setCompactAt] = useState("");
  const densityKey = JSON.stringify([size.w, size.h, mode, ids]);
  const compact = !!compactAt;
  if (size.w && !moving) {
    if (!compact && initial.fit < 0.6) setCompactAt(densityKey);
    if (compact && compactAt !== densityKey && initial.fit >= 0.66) setCompactAt("");
  }
  const current = moving?.camera ?? camera ?? initial;
  const focus =
    moving?.id ||
    (nodes.some((n) => n.id === hover) ? hover : "") ||
    nodes.find((n) => n.topicIds?.includes(detail))?.id ||
    "";
  const live =
    moving && rects[moving.id]
      ? { ...rects, [moving.id]: { ...rects[moving.id]!, x: moving.x, y: moving.y } }
      : rects;
  const { links, linked } = connections(nodes, live, focus, hero);
  function transition() {
    setAnimate(true);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setAnimate(false), 360);
  }
  function refit() {
    setCamera(null);
    transition();
  }
  function cancel() {
    drag.current = null;
    cancelAnimationFrame(frame.current);
    setMoving(null);
  }
  const onEscape = useEffectEvent((event: KeyboardEvent) => {
    if (event.key === "Escape" && drag.current) {
      event.preventDefault();
      cancel();
    }
  });
  const pan = useEffectEvent((dx: number, dy: number) => {
    if (!drag.current) setCamera({ ...current, x: current.x - dx, y: current.y - dy });
  });
  const wheelZoom = useEffectEvent((factor: number, x: number, y: number) => {
    if (!drag.current) setCamera(zoom(current, factor, x, y));
  });
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- measure slot sizes for layout and fit
  useEffect(() => {
    const el = viewport.current,
      scene = world.current;
    if (!el || !scene || !ids) return;
    const slots = Array.from(scene.querySelectorAll<HTMLElement>(":scope > [data-slot]"));
    const measure = () => {
      const w = Math.min(
          el.clientWidth,
          document.documentElement.clientWidth - Math.max(0, el.getBoundingClientRect().left),
        ),
        h = el.clientHeight;
      if (w <= 0 || h <= 0) return;
      const desktop = document.documentElement.clientWidth >= 1120;
      const heights = Object.fromEntries(
        slots.map((slot) => [slot.dataset.slot!, slot.offsetHeight]),
      );
      setSize((old) =>
        old.desktop === desktop &&
        old.w === w &&
        old.h === h &&
        Object.keys(heights).every((id) => old.heights[id] === heights[id])
          ? old
          : { w, h, heights, desktop },
      );
    };
    measure();
    return observeResize([el, ...slots], measure);
  }, [ids]);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- intercept canvas wheel gestures and keyboard shortcuts
  useEffect(() => {
    const el = viewport.current;
    if (!el) return;
    const wheel = (e: WheelEvent) => {
      if (!e.ctrlKey && !e.metaKey) {
        if (
          e.target instanceof Element &&
          e.target.closest('[data-wb="artifact-list"],[data-wb="split"]')
        )
          return;
        e.preventDefault();
        pan(e.deltaX, e.deltaY);
        return;
      }
      e.preventDefault();
      const rect = el.getBoundingClientRect();
      wheelZoom(Math.exp(-e.deltaY * 0.002), e.clientX - rect.left, e.clientY - rect.top);
    };
    const key = (event: KeyboardEvent) => {
      if (
        event.key.toLowerCase() === "f" &&
        !document.querySelector('[data-wb="canvas-detail"]') &&
        !event.ctrlKey &&
        !event.metaKey &&
        !event.altKey &&
        !(
          event.target instanceof Element &&
          event.target.closest("input,select,textarea,[contenteditable]")
        )
      ) {
        document.querySelector<HTMLElement>('[data-wb="context-menu"]:popover-open')?.hidePopover();
        if (!drag.current) setCamera(null);
      }
      onEscape(event);
    };
    window.addEventListener("keydown", key, true);
    el.addEventListener("wheel", wheel, { passive: false });
    return () => {
      window.removeEventListener("keydown", key, true);
      el.removeEventListener("wheel", wheel);
      cancelAnimationFrame(frame.current);
      clearTimeout(timer.current);
    };
  }, []);
  const change = (factor: number) =>
    setCamera(zoom(current, factor, size.w / 2, (size.h - CONTROLS) / 2));
  function point(e: PointerEvent, d: Drag) {
    return {
      id: d.id,
      x: d.ox + (e.clientX - d.sx) / d.camera.scale,
      y: d.oy + (e.clientY - d.sy) / d.camera.scale,
      camera: d.camera,
    };
  }
  return (
    <div
      ref={viewport}
      data-wb="canvas-viewport"
      style={{
        backgroundPosition: `${current.x}px ${current.y}px, center, center`,
        backgroundSize: `${24 * current.scale}px ${24 * current.scale}px, cover, cover`,
      }}
      onPointerDown={(e) => {
        if (
          e.button !== 0 ||
          !e.isPrimary ||
          !(e.target instanceof Element) ||
          e.target.closest("button,input,select,a,textarea,summary")
        )
          return;
        const slot = e.target.closest<HTMLElement>('[data-wb="slot"]');
        const id = slot?.dataset.slot ?? "";
        if (e.target.closest("[data-node]") && (!free || !id || !e.target.closest("[data-drag]")))
          return;
        const rect = rects[id];
        drag.current = {
          id,
          pointer: e.pointerId,
          sx: e.clientX,
          sy: e.clientY,
          ox: rect?.x ?? current.x,
          oy: rect?.y ?? current.y,
          active: false,
          camera: current,
        };
        if (!id) e.currentTarget.setPointerCapture(e.pointerId);
      }}
      onPointerMove={(e) => {
        const d = drag.current;
        if (!d || d.pointer !== e.pointerId) return;
        if (!d.id) {
          setCamera({ ...d.camera, x: d.ox + e.clientX - d.sx, y: d.oy + e.clientY - d.sy });
          return;
        }
        if (!d.active) {
          if (Math.hypot(e.clientX - d.sx, e.clientY - d.sy) < 4) return;
          d.active = true;
          e.currentTarget.setPointerCapture(e.pointerId);
        }
        const next = point(e, d);
        cancelAnimationFrame(frame.current);
        frame.current = requestAnimationFrame(() => setMoving(next));
      }}
      onPointerUp={(e) => {
        const d = drag.current;
        if (!d || d.pointer !== e.pointerId) return;
        if (d.active) {
          const { x, y } = point(e, d);
          layout.move(d.id, x, y, rects, k);
          onNodeMoved?.(d.id, x, y);
        }
        cancel();
      }}
      onPointerCancel={cancel}
      onLostPointerCapture={cancel}
    >
      <div
        ref={world}
        data-wb="canvas-world"
        data-mode={mode}
        data-tracks={k}
        data-density={compact ? "compact" : "normal"}
        data-animate={animate}
        style={{
          visibility: size.w ? "visible" : "hidden",
          width: box.w,
          height: box.h,
          transform: `translate(${current.x + box.x * current.scale}px,${current.y + box.y * current.scale}px) scale(${current.scale})`,
        }}
      >
        <svg
          data-wb="canvas-links"
          aria-hidden="true"
          viewBox={`${box.x} ${box.y} ${box.w} ${box.h}`}
        >
          {links.map((l, i) => (
            <g key={l.id} data-hot={l.hot} opacity={l.hot ? 1 : focus ? 0.18 : 0.32}>
              <defs>
                <linearGradient
                  id={`wb-link-${i}`}
                  gradientUnits="userSpaceOnUse"
                  x1={l.x1}
                  y1={l.y1}
                  x2={l.x2}
                  y2={l.y2}
                >
                  <stop offset="0" style={{ stopColor: "var(--iris)", stopOpacity: 0.5 }} />
                  <stop offset="1" style={{ stopColor: TONE[l.tone], stopOpacity: 0.95 }} />
                </linearGradient>
              </defs>
              <path
                data-wb="link-glow"
                d={l.d}
                style={{ stroke: TONE[l.tone] }}
                vectorEffect="non-scaling-stroke"
              />
              <path
                data-wb="link-line"
                d={l.d}
                stroke={`url(#wb-link-${i})`}
                vectorEffect="non-scaling-stroke"
              />
              <circle cx={l.x2} cy={l.y2} r="3.25" style={{ fill: TONE[l.tone] }} />
              {hover && l.hot && !moving && (
                <circle data-wb="pulse" r="3" style={{ fill: TONE[l.tone] }} opacity="0">
                  <animate
                    ref={pulse}
                    begin="indefinite"
                    attributeName="opacity"
                    values="0;1;1;0"
                    dur="1s"
                    repeatCount="1"
                  />
                  <animateMotion
                    ref={pulse}
                    begin="indefinite"
                    path={l.d}
                    dur="1s"
                    repeatCount="1"
                  />
                </circle>
              )}
            </g>
          ))}
        </svg>
        <CompactCanvas value={compact}>
          {nodes.map((n) => {
            const r = live[n.id]!;
            const artifact = n.kind === "artifact" || n.kind === "micro";
            const draggable = free && (artifact || n.kind === "cluster");
            const wide = n.span === "wide";
            return (
              <div
                key={n.id}
                data-wb="slot"
                data-node=""
                onContextMenu={artifact ? (e) => boardMenu(e, n) : undefined}
                data-slot={n.id}
                data-tone={n.tone}
                data-type={n.kind}
                data-span={n.span}
                data-fresh={n.fresh}
                data-dragging={moving?.id === n.id}
                data-dimmed={!!focus && (artifact || n.kind === "cluster") && !linked.has(n.id)}
                onMouseEnter={() => {
                  if (!moving && n.kind !== "head" && n.kind !== "label") setHover(n.id);
                }}
                onMouseLeave={() => setHover("")}
                style={{
                  width: r.w,
                  transform: `translate3d(${r.x - box.x}px,${r.y - box.y}px,0)`,
                }}
              >
                {n.body}
                {(draggable || artifact) && (
                  <div data-wb="chrome">
                    {draggable && (
                      <span
                        data-drag=""
                        role="button"
                        tabIndex={0}
                        aria-roledescription="可拖动卡片"
                        aria-label={"拖动 " + n.title}
                        onKeyDown={(e) => {
                          const step = e.shiftKey ? 40 : U;
                          const dx =
                            e.key === "ArrowRight" ? step : e.key === "ArrowLeft" ? -step : 0;
                          const dy = e.key === "ArrowDown" ? step : e.key === "ArrowUp" ? -step : 0;
                          if (dx || dy) {
                            e.preventDefault();
                            layout.move(n.id, r.x + dx, r.y + dy, rects, k);
                            onNodeMoved?.(n.id, r.x + dx, r.y + dy);
                          }
                        }}
                      >
                        <GripVerticalIcon size={14} />
                      </span>
                    )}
                    {artifact && (
                      <>
                        <button
                          type="button"
                          aria-label={wide ? "设为窄卡" : "设为宽卡"}
                          onClick={() => {
                            transition();
                            layout.resize(n.id, wide ? "compact" : "wide");
                          }}
                        >
                          {wide ? <Minimize2Icon size={14} /> : <Maximize2Icon size={14} />}
                        </button>
                        <button
                          type="button"
                          aria-label={"画板操作 " + n.title}
                          onClick={(e) => boardMenu(e, n)}
                        >
                          ···
                        </button>
                      </>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </CompactCanvas>
      </div>
      <div data-wb="canvas-controls" data-node="">
        <button
          type="button"
          aria-label="自由布局"
          aria-pressed={free}
          onClick={() => {
            layout.mode("free");
            refit();
          }}
        >
          <OrbitIcon size={15} />
          <span>自由布局</span>
        </button>
        <button
          type="button"
          aria-label="网格布局"
          aria-pressed={!free}
          onClick={() => {
            layout.mode("bento");
            refit();
          }}
        >
          <LayoutGridIcon size={15} />
          <span>网格布局</span>
        </button>
        <button type="button" aria-label="一键整理" onClick={() => layout.tidy(refit)}>
          <Wand2Icon size={15} />
          <span>一键整理</span>
        </button>
        <i />
        <button type="button" aria-label={gt`缩小`} onClick={() => change(1 / 1.15)}>
          −
        </button>
        <button
          type="button"
          aria-label={gt`恢复原始大小`}
          onClick={() => change(1 / current.scale)}
        >
          {Math.round(current.scale * 100)}%
        </button>
        <button type="button" aria-label={gt`放大`} onClick={() => change(1.15)}>
          +
        </button>
        <button
          type="button"
          onClick={() => {
            setCamera(null);
          }}
        >
          <T>全景</T>
        </button>
      </div>
    </div>
  );
}

function waiting(cards: Cards) {
  return cards.some((c) => c.presentation.forMe && (c.stateLabel === "有分歧" || c.presentation.priority < 3));
}
function toneOf(items: Cards): Tone {
  if (!items.length || items.every((c) => c.stateLabel === "草稿")) return "draft";
  if (waiting(items)) return "urgent";
  if (items.every((c) => c.presentation.label === "已完成")) return "done";
  return "active";
}
function members(cards: Cards) {
  return groupByName(
    cards,
    (c) => displayName(c.topic.createdBy || metadata(c.topic).device || "") || "团队",
  );
}
function Deck({
  name,
  byInitiator,
  memberMenu,
  cards,
  s,
  onDrop,
}: {
  name: string;
  byInitiator?: boolean;
  memberMenu: (event: MouseEvent, id: string) => void;
  cards: Cards;
  s: Studio;
  onDrop: (id: string, files: File[]) => void;
}) {
  const [open, setOpen] = useState(false);
  const runningCount = cards.filter((c) => c.presentation.label === "正在做").length;
  const blockedCount = cards.filter((c) => c.presentation.priority < 3).length;
  const headingLabel = byInitiator && name !== "团队" ? `${name}发起` : name;
  return (
    <>
      <button
        type="button"
        data-wb="stack-head"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        <b data-wb="monogram">{name[0]}</b>
        <strong>{headingLabel}</strong>
        {runningCount > 0 ? (
          <span data-wb="work-badge" data-work="running">
            <i />
            工作中 · {runningCount}
          </span>
        ) : blockedCount > 0 ? (
          <span data-wb="work-badge" data-work="blocked">
            <i />
            {byInitiator ? `${blockedCount} 项待推进` : `待处理 · ${blockedCount}`}
          </span>
        ) : (
          <span data-wb="work-badge" data-work="idle">
            <i />
            暂无执行
          </span>
        )}
        {waiting(cards) && <small data-wb="raised">✋ 待拍板</small>}
        <small>{cards.length} 张</small>
      </button>
      <div data-wb="deck" data-folded={!open && cards.length > 1}>
        {!open && cards.length > 2 && <span data-wb="peek-2" />}
        {!open && cards[1] && (
          <button type="button" data-wb="peek-1" onClick={() => setOpen(true)}>
            <span>{cards[1].topic.title}</span>
            <b>+{cards.length - 1} 展开</b>
          </button>
        )}
        {(open ? cards : cards.slice(0, 1)).map(({ topic, presentation }) => {
          const { label, displayLabel, tone, outcome } = presentation;
          return (
            <div key={topic.id} data-wb="deck-item" onContextMenu={(e) => memberMenu(e, topic.id)}>
              <button
                type="button"
                data-wb="deck-card"
                onClick={() => s.setDetailId(topic.id)}
                onDrop={(e) => {
                  if (!s.local[topic.id] && e.dataTransfer.files.length) {
                    e.preventDefault();
                    e.stopPropagation();
                    onDrop(topic.id, Array.from(e.dataTransfer.files));
                  }
                }}
              >
                <span data-wb="deck-status-row">
                  <span data-wb="work-badge" data-work={tone}>
                    <i />
                    {displayLabel}
                  </span>
                </span>
                <strong>{topic.title}</strong>
                {outcome ? (
                  <TaskOutcomeCard variant="compact" outcome={outcome} base={s.base} />
                ) : (
                  <p>{plainSummary(metadata(topic).rawSpoken || topic.docMarkdown)}</p>
                )}
                <small>
                  {s.details[topic.id]?.entries.length ?? topic.entryCount ?? 0} 条讨论 ·{" "}
                  {s.files[topic.id]?.length ??
                    s.details[topic.id]?.sources.length ??
                    topic.sourceCount ??
                    0}{" "}
                  个附件
                </small>
                {(() => {
                  const ws = s.topicWorkspaceSession(topic);
                  if (!ws) return null;
                  const topFiles = (ws.modifiedFiles ?? []).slice(0, 2).join("、");
                  return (
                    <div
                      data-wb="live-ws-monitor"
                      className="mt-1 rounded border border-emerald-500/35 bg-emerald-500/10 px-2 py-1 text-[10.5px] leading-snug text-emerald-800 dark:text-emerald-200"
                    >
                      <span className="font-medium">
                        ● {ws.ownerName || "本机"} · {ws.toolId || "工作区"}
                      </span>
                      {" · "}
                      {ws.dirtySummary || (ws.dirty ? "有未提交改动" : "已就绪")}
                      {topFiles ? `（${topFiles}${(ws.modifiedFiles?.length ?? 0) > 2 ? " 等" : ""}）` : ""}
                    </div>
                  );
                })()}
                <CandidateChip detail={s.details[topic.id]} />
              </button>
              {(() => {
                const ws = s.topicWorkspaceSession(topic);
                const hasUnreturned = Boolean(
                  s.details[topic.id]?.deliverySheet?.currentCandidate &&
                    s.details[topic.id]?.deliverySheet?.deliveryStage !== "returned",
                );
                if (
                  !ws ||
                  ws.localAvailable === false ||
                  !ws.worktreePath ||
                  !ws.dirty ||
                  hasUnreturned ||
                  topic.status === "resolved"
                ) {
                  return null;
                }
                return (
                  <button
                    type="button"
                    data-wb="canvas-ws-freeze-btn"
                    disabled={s.busy || s.offline || !!s.local[topic.id]}
                    onClick={() =>
                      void s.perform(async () => {
                        await s.freezeTopicWorkspace(topic, ws.worktreePath);
                        s.setDetailId(topic.id);
                      })
                    }
                    className="mt-1 w-full rounded border border-emerald-600 bg-emerald-600 px-2.5 py-1 text-[11px] font-medium text-white hover:bg-emerald-700 disabled:opacity-50"
                  >
                    ↑ 一键封版并提交候选版
                  </button>
                );
              })()}
              {label === "未开始" &&
                shouldShowLocalStart({
                  topic,
                  detail: s.details[topic.id],
                  currentUser: s.currentUser,
                }) && (
                  <button
                    type="button"
                    data-wb="quick-start"
                    disabled={s.busy || s.offline || !!s.local[topic.id]}
                    onClick={() =>
                      void s.perform(async () => {
                        if ((await s.dispatch(topic, s.device.id)) === "started")
                          s.setDetailId(topic.id);
                      })
                    }
                  >
                    ▶ 让 {s.device.label} 开始做
                  </button>
                )}
              <button
                type="button"
                data-wb="card-more"
                aria-label={"事项操作 " + topic.title}
                onClick={(e) => memberMenu(e, topic.id)}
              >
                ···
              </button>
            </div>
          );
        })}
        {open && (
          <button type="button" onClick={() => setOpen(false)}>
            收起 ↑
          </button>
        )}
      </div>
    </>
  );
}
function Stage({
  s,
  onDrop,
  onPrefill,
}: {
  s: Studio;
  onDrop: (id: string, files: File[]) => void;
  onPrefill: (text: string) => void;
}) {
  const layout = useCanvasLayout(s.dimension + "|" + (s.space || "*"), s.notify);
  const { mode, hidden, span } = layout.state;
  const cards = useTaskCards(s.topics, s.details, s.topicPtySession).sort(
    (a, b) => a.presentation.priority - b.presentation.priority,
  );
  const tasks = cards.filter((c) => !metadata(c.topic).widget);
  const first = tasks.find((c) => c.presentation.priority < 3 && c.presentation.forMe);
  const latest = tasks
    .filter((c) => c.presentation.outcome?.status === "review")
    .sort(
      (a, b) =>
        Date.parse(b.presentation.outcome!.createdAt) -
        Date.parse(a.presentation.outcome!.createdAt),
    )[0];
  const [menu, setMenu] = useState<{
    point: ReturnType<typeof menuPoint>;
    id: string;
    boardId?: string;
  } | null>(null);
  const checkedIds = new Set(
    cards.filter((c) => metadata(c.topic, c.stateLabel).checked).map((c) => c.topic.id),
  );
  const byId = new Map(cards.map((c) => [c.topic.id, c]));
  const rows = s.current
    ? Array.from(members(cards), ([name, items]) => ({ name, id: name, items }))
    : s.spaces
        .filter((p) => p.topics.length || !s.all.length)
        .map((p) => ({
          name: p.name,
          id: p.id,
          items: p.topics.map((t) => byId.get(t.id)!),
        }));

  const { nodes: boards, pills, header } = useArtifactNodes(s, checkedIds, cards, mode === "bento");
  const artifacts = [...boards];
  if (latest?.presentation.outcome)
    artifacts.unshift({
      id: "result:" + latest.topic.id,
      kind: "artifact",
      title: latest.topic.title,
      h: 236,
      tone: "active",
      focal: 110,
      topicIds: [latest.topic.id],
      body: (
        <section data-wb="artifact">
          <button
            type="button"
            data-wb="artifact-title"
            onClick={() => s.setDetailId(latest.topic.id)}
          >
            {latest.topic.title} →
          </button>
          <TaskOutcomeCard
            key={latest.presentation.outcome.eventId}
            base={s.base}
            variant="preview"
            outcome={latest.presentation.outcome}
          />
        </section>
      ),
    });
  const closed = artifacts.filter((n) => hidden.includes(n.id));
  const visible = artifacts.filter((n) => !hidden.includes(n.id));
  const hero = visible.find((n) => n.kind === "artifact" || n.kind === "pending")?.id;
  const nodes: CanvasNode[] = [
    {
      id: "head",
      kind: "head",
      title: "最新成果",
      tone: "active",
      h: 80,
      body: (
        <div data-wb="canvas-dynamic">
          <header>
            {header}
            {closed.length > 0 && (
              <details>
                <summary>已收起 {closed.length}</summary>
                <div data-wb="restore">
                  {closed.map((n) => (
                    <button type="button" key={n.id} onClick={() => layout.restore(n.id)}>
                      {n.title} · 恢复
                    </button>
                  ))}
                  <button type="button" onClick={() => layout.restore()}>
                    全部恢复
                  </button>
                </div>
              </details>
            )}
          </header>
          {pills}
        </div>
      ),
    },
    {
      id: "core",
      kind: "core",
      title: "需要你处理",
      tone: "active",
      h: 216,
      body: (
        <section data-wb="canvas-core" data-node="">
          <i data-wb="core-aura" />
          <div data-wb="island">
            <span data-wb="core-chip">
              <OrbitIcon size={24} />
              <i data-online={s.device.status !== "offline"} />
            </span>
            <hgroup>
              <h2>需要你处理</h2>
              {!first && (
                <p data-wb="core-sub">
                  {tasks.length ? "暂时没有需要你处理的任务" : "说一件事，让 AI 帮你做"}
                </p>
              )}
            </hgroup>
          </div>
          <AgentSwitch s={s} />
          <dl>
            {(["等你确认", "需要你回答", "正在做"] as const).map((label) => (
              <div key={label}>
                <dt>{label}</dt>
                <dd>
                  {
                    tasks.filter(
                      (c) =>
                        c.presentation.label === label &&
                        (label === "正在做" || c.presentation.forMe),
                    ).length
                  }
                </dd>
              </div>
            ))}
          </dl>
          <div data-wb="core-actions">
            {first ? (
              <button type="button" onClick={() => s.setDetailId(first.topic.id)}>
                查看第一件 →
              </button>
            ) : (
              !tasks.length && (
                <button
                  type="button"
                  onClick={() => onPrefill("整理项目的主要功能，生成一份新手使用指南")}
                >
                  <Wand2Icon size={16} />
                  试试整理项目
                </button>
              )
            )}
            <button type="button" onClick={() => s.setPanel(PANEL.kb)}>
              <BookOpenIcon size={16} />
              团队资料
            </button>
          </div>
        </section>
      ),
    },
  ];
  if (mode === "free")
    nodes.push({
      id: "label",
      kind: "label",
      title: "团队与项目",
      tone: "active",
      h: 40,
      body: (
        <header data-wb="column-head">
          <hgroup>
            <small>{s.current ? "成员" : s.dimension === "项目" ? "项目空间" : "部门"}</small>
            <h2>{s.current?.name ?? "团队与项目"}</h2>
          </hgroup>
        </header>
      ),
    });
  if (!rows.length)
    nodes.push({
      id: "empty",
      kind: "cluster",
      tone: "draft",
      title: "我的卡片",
      h: 110,
      body: (
        <section data-wb="artifact">
          <h3>我的卡片</h3>
          <button type="button" onClick={() => onPrefill("帮我梳理本周的发布计划")}>
            记录第一件事 ↗
          </button>
        </section>
      ),
    });
  for (const { id, name, items } of rows) {
    const actualTasks = items.filter((c) => !metadata(c.topic).widget);
    const done = actualTasks.filter((c) => c.presentation.label === "已完成").length;
    const tone = toneOf(items);
    nodes.push({
      id: "c:" + id,
      title: name,
      kind: "cluster",
      topicIds: items.map((c) => c.topic.id),
      tone,
      h: s.current ? 196 : 148,
      body: (
        <section data-wb="canvas-stack" data-tone={tone} data-drag="">
          {s.current ? (
            <Deck
              byInitiator
              memberMenu={(e, id) => setMenu({ point: menuPoint(e), id })}
              name={name}
              cards={items}
              s={s}
              onDrop={onDrop}
            />
          ) : (
            <button
              type="button"
              data-wb="space-box"
              onClick={() => {
                s.select(id);
              }}
            >
              <span>
                <LayersIcon size={18} />
                <strong>{name}</strong>
                <b>进入 →</b>
              </span>
              <span>
                <progress max={actualTasks.length || 1} value={done} />
                <small>
                  {done}/{actualTasks.length}
                </small>
              </span>
              <span>
                {Array.from(members(items), ([member, list]) => (
                  <span key={member} data-wb="member">
                    <i>{member[0]}</i>
                    {member} · {list.length}
                    {waiting(list) && <b data-wb="raised">✋ 待拍板</b>}
                  </span>
                ))}
              </span>
            </button>
          )}
        </section>
      ),
    });
  }
  for (const n of visible)
    nodes.push({ ...n, span: span[n.id] ?? (hero === n.id ? "wide" : (n.span ?? "compact")) });
  const board = visible.find((n) => n.id === menu?.boardId);
  const topic = menu && byId.get(menu.id)?.topic;
  const manual = board?.id.startsWith("w:");
  return (
    <>
      <Viewport
        nodes={nodes}
        layout={layout}
        detail={s.detailId}
        hero={hero}
        boardMenu={(e, n) =>
          setMenu({ point: menuPoint(e), id: n.topicIds?.[0] ?? "", boardId: n.id })
        }
        onNodeMoved={(id, x, y) => {
          const moved = nodes.find((n) => n.id === id);
          const tid = moved?.topicIds?.length === 1 ? moved.topicIds[0] : "";
          const topic = tid ? byId.get(tid)?.topic : undefined;
          if (topic) {
            void s.patch(topic, { canvasLayout: { x: Math.round(x), y: Math.round(y) } }).catch(() => {});
          }
        }}
      />
      {menu && (
        <CanvasMenu point={menu.point} close={() => setMenu(null)}>
          {topic && (
            <button type="button" onClick={() => s.setDetailId(topic.id)}>
              {board && !manual ? "查看关联对话" : "打开对话"}
            </button>
          )}
          {!menu.boardId &&
            topic &&
            shouldShowLocalStart({
              topic,
              detail: s.details[topic.id],
              currentUser: s.currentUser,
            }) && (
              <>
                <button
                  type="button"
                  disabled={s.busy}
                  onClick={() =>
                    void s.perform(async () => {
                      const result = await s.dispatch(topic, s.device.id);
                      if (result === "started") s.setDetailId(topic.id);
                    })
                  }
                >
                  交给 {s.device.label}
                </button>
              </>
            )}
          {board && (
            <button type="button" onClick={() => layout.dismiss(board.id, board.title)}>
              从画布隐藏
            </button>
          )}
          {topic && (!menu.boardId || manual) && (
            <DeleteTopic s={s} topic={topic} board={!!manual} />
          )}
        </CanvasMenu>
      )}
    </>
  );
}
export function InfiniteCanvasView({
  s,
  onOpen,
  onDrop,
  onPrefill,
  onAttach,
}: {
  s: Studio;
  onOpen: (id: string) => void;
  onDrop: (id: string, files: File[]) => void;
  onPrefill: (text: string) => void;
  onAttach: (files: File[]) => void;
}) {
  const [drag, setDrag] = useState(false);
  const selected = s.all.find((t) => t.id === s.detailId);
  return (
    <div
      data-wb="canvas-shell"
      onDragOver={(e) => {
        if (e.dataTransfer.types.includes("Files")) {
          e.preventDefault();
          setDrag(true);
        }
      }}
      onDragLeave={(e) => {
        if (!(e.relatedTarget instanceof Node && e.currentTarget.contains(e.relatedTarget)))
          setDrag(false);
      }}
      onDropCapture={() => setDrag(false)}
      onDrop={(e) => {
        e.preventDefault();
        onAttach(Array.from(e.dataTransfer.files));
      }}
    >
      <Stage key={s.dimension + "|" + s.space} s={s} onDrop={onDrop} onPrefill={onPrefill} />
      {drag && <div data-wb="drop-zone">松开放入指令栏，拖到任务卡可直接上传</div>}
      {selected && <CanvasDetail key={selected.id} topic={selected} s={s} onOpen={onOpen} />}
    </div>
  );
}
