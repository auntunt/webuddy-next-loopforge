import type { Tone } from "./canvas";

export type Mode = "free" | "bento";
export type Span = "compact" | "wide";
type Rect = { x: number; y: number; w: number; h: number };
export type Positions = Record<string, [number, number]>;
export type Item = {
  id: string;
  kind: "label" | "head" | "core" | "cluster" | "artifact" | "micro" | "pending";
  tone: Tone;
  span?: Span;
  h: number;
  forcedCol?: number;
};
export type Rects = Record<string, Rect>;
export const U = 8,
  CONTROLS = 52;
const TRACK = 288,
  GUTTER = 20,
  MIN_FIT = 0.42;
const CORE = { x: 344, y: 24, w: 272 },
  BENTO_X0 = 660;
export const snap = (n: number) => Math.round(n / U) * U;
const up = (n: number) => Math.ceil(n / U) * U;
const width = (k: number) => k * TRACK + (k - 1) * GUTTER;
const order = { urgent: 0, active: 1, draft: 2, done: 3 };
export function skyline(items: Item[], k: number, x0 = 0, y0 = 0) {
  const cols = Array<number>(k).fill(y0);
  const queue = [...items],
    rects: Rects = {};
  const span = (item: Item) => (item.span === "wide" ? Math.min(2, k) : 1);
  const best = (n: number) => {
    const tops = cols.slice(0, k - n + 1).map((_, i) => Math.max(...cols.slice(i, i + n)));
    return tops.indexOf(Math.min(...tops));
  };
  while (queue.length) {
    const next = queue[0]!;
    let index = 0;
    if (span(next) === 2 && next.forcedCol === undefined) {
      const j = best(2);
      if (Math.abs(cols[j]! - cols[j + 1]!) > 48)
        index = Math.max(
          0,
          queue.findIndex((q) => span(q) === 1),
        );
    }
    const it = queue.splice(index, 1)[0]!;
    const n = span(it),
      j = it.forcedCol ?? best(n);
    const y = up(Math.max(...cols.slice(j, j + n)));
    rects[it.id] = { x: snap(x0 + j * (TRACK + GUTTER)), y, w: width(n), h: it.h };
    cols.fill(y + it.h + GUTTER, j, j + n);
  }
  return rects;
}
export function constellation(nodes: Item[], k: number) {
  const core = nodes.find((n) => n.kind === "core")!,
    head = nodes.find((n) => n.kind === "head")!;
  const label = nodes.find((n) => n.kind === "label");
  const rects: Rects = {
    core: { ...CORE, h: core.h },
    head: { x: BENTO_X0, y: 0, w: width(k), h: head.h },
  };
  if (label) rects.label = { x: 0, y: 0, w: 232, h: label.h };
  let a = Math.max(56, (label?.h ?? 0) + 16),
    b = CORE.y + core.h + 36;
  const clusters = nodes
    .filter((n) => n.kind === "cluster")
    .sort((l, r) => order[l.tone] - order[r.tone]);
  const useTwoClusterCols = clusters.length >= 4;
  for (const item of clusters) {
    const second = useTwoClusterCols && b <= a + 72;
    const y = up(second ? b : a);
    rects[item.id] = { x: second ? snap(252) : 0, y, w: 232, h: item.h };
    if (second) b = y + item.h + GUTTER;
    else a = y + item.h + GUTTER;
  }
  return {
    ...rects,
    ...skyline(
      nodes.filter((n) => ["artifact", "micro", "pending"].includes(n.kind)),
      k,
      BENTO_X0,
      head.h + 16,
    ),
  };
}
function bento(nodes: Item[], k: number): Rects {
  const head = nodes.find((n) => n.kind === "head")!,
    core = nodes.find((n) => n.kind === "core")!;
  const [hero, ...rest] = nodes.filter((n) => n.kind === "artifact" || n.kind === "pending");
  const clusters = nodes
    .filter((n) => n.kind === "cluster")
    .sort((a, b) => order[a.tone] - order[b.tone]);
  return {
    head: { x: 0, y: 0, w: width(k), h: head.h },
    ...skyline(
      [
        { ...core, forcedCol: 0 },
        ...(hero ? [{ ...hero, forcedCol: 1 }] : []),
        ...clusters.filter((n) => n.tone === "urgent"),
        ...rest,
        ...clusters.filter((n) => n.tone !== "urgent"),
        ...nodes.filter((n) => n.kind === "micro"),
      ],
      k,
      0,
      head.h + 16,
    ),
  };
}
export function intersects(a: Rect, b: Rect, pad = 0) {
  return (
    a.x < b.x + b.w + pad && b.x < a.x + a.w + pad && a.y < b.y + b.h + pad && b.y < a.y + a.h + pad
  );
}
export function placeNear(anchor: Rect, occupied: Rect[]) {
  for (let r = 0; ; r++) {
    for (let i = -r; i <= r; i++) {
      for (const [dx, dy] of [
        [i, r],
        [i, -r],
        [r, i],
        [-r, i],
      ] as const) {
        const rect = { ...anchor, x: snap(anchor.x) + dx * 24, y: up(anchor.y) + dy * 24 };
        if (!occupied.some((o) => intersects(o, rect, GUTTER))) return rect;
      }
    }
  }
}
function snapshot(rects: Rects, pos: Positions, nodes: Item[]) {
  const result: Rects = {};
  for (const [id, r] of Object.entries(rects)) {
    const xy = pos[id];
    if (xy) result[id] = { ...r, x: xy[0], y: xy[1] };
  }
  for (const n of nodes) {
    if (result[n.id]) continue;
    const cluster = n.kind === "cluster";
    const bottom = Math.max(
      0,
      ...nodes
        .filter((o) => (cluster ? o.kind === "cluster" || o.kind === "core" : o.kind !== "cluster"))
        .map((o) => {
          const r = result[o.id];
          return r ? r.y + r.h : 0;
        }),
    );
    result[n.id] = placeNear(
      { ...rects[n.id]!, x: cluster ? snap(252) : BENTO_X0, y: bottom + GUTTER },
      Object.values(result),
    );
  }
  return result;
}
export function bounds(rects: Rects) {
  const values = Object.values(rects);
  const x = Math.min(...values.map((r) => r.x)),
    y = Math.min(...values.map((r) => r.y));
  return {
    x,
    y,
    w: Math.max(...values.map((r) => r.x + r.w)) - x,
    h: Math.max(...values.map((r) => r.y + r.h)) - y,
  };
}
export function fitCamera(box: Rect, w: number, h: number, overview = false) {
  const available = h - CONTROLS;
  const fit = Math.min(1, (w - 80) / box.w, (available - 80) / box.h);
  const readable = fit < MIN_FIT && (!overview || fit <= 0);
  const scale = readable ? 0.72 : fit;
  return {
    fit,
    scale,
    x: (readable ? 16 : (w - box.w * scale) / 2) - box.x * scale,
    y: (readable ? 16 : (available - box.h * scale) / 2) - box.y * scale,
  };
}
export function pickArrangement(
  mode: Mode,
  nodes: Item[],
  w: number,
  h: number,
  pos: Positions = {},
  overview = false,
  tracks = 2,
) {
  const frozen = mode === "free" && Object.keys(pos).length > 0;
  function candidate(k: number) {
    const auto = mode === "free" ? constellation(nodes, k) : bento(nodes, k);
    const rects = frozen ? snapshot(auto, pos, nodes) : auto;
    const box = bounds(rects);
    return { rects, box, k, camera: fitCamera(box, w, h, overview) };
  }
  if (frozen) return candidate(tracks);
  const small = candidate(mode === "free" ? 2 : 3);
  const large = candidate(small.k + 1);
  return large.camera.fit > small.camera.fit + 0.04 ? large : small;
}
export function tether(a: Rect, b: Rect) {
  if (intersects(a, b)) return null;
  const ax = a.x + a.w / 2,
    ay = a.y + a.h / 2,
    bx = b.x + b.w / 2,
    by = b.y + b.h / 2;
  const horizontal = Math.abs(bx - ax) / (a.w + b.w) >= Math.abs(by - ay) / (a.h + b.h);
  const nx = horizontal ? Math.sign(bx - ax) : 0,
    ny = horizontal ? 0 : Math.sign(by - ay);
  const inset = (v: number, start: number, size: number) =>
    size < 48 ? start + size / 2 : Math.min(start + size - 24, Math.max(start + 24, v));
  const x1 = horizontal ? ax + (nx * a.w) / 2 : inset(bx, a.x, a.w),
    y1 = horizontal ? inset(by, a.y, a.h) : ay + (ny * a.h) / 2;
  const x2 = horizontal ? bx - (nx * b.w) / 2 : inset(ax, b.x, b.w),
    y2 = horizontal ? inset(ay, b.y, b.h) : by - (ny * b.h) / 2;
  const k = Math.min(160, Math.max(36, 0.42 * Math.hypot(x2 - x1, y2 - y1)));
  return {
    x1,
    y1,
    x2,
    y2,
    d: `M${x1} ${y1} C${x1 + nx * k} ${y1 + ny * k} ${x2 - nx * k} ${y2 - ny * k} ${x2} ${y2}`,
  };
}
