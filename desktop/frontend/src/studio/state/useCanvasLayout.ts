import { useRef, useState } from "react";
import { snap, type Mode, type Span, type Positions, type Rects } from "./canvasLayout";
import type { Studio } from "./useStudioCanvas";

const KEY = "webuddy:canvas:layout";
type Scoped = {
  t: number;
  mode: Mode;
  pos: Positions;
  tracks?: number;
  span: Record<string, Span>;
  hidden: string[];
};
const initial: Scoped = { t: 0, mode: "free", pos: {}, span: {}, hidden: [] };
function record(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}
function valid(value: unknown): value is Scoped {
  return (
    record(value) &&
    Number.isFinite(value.t) &&
    (value.mode === "free" || value.mode === "bento") &&
    (value.tracks === undefined || value.tracks === 2 || value.tracks === 3) &&
    record(value.pos) &&
    Object.values(value.pos).every(
      (p) => Array.isArray(p) && p.length === 2 && p.every(Number.isFinite),
    ) &&
    record(value.span) &&
    Object.values(value.span).every((s) => s === "wide" || s === "compact") &&
    Array.isArray(value.hidden) &&
    value.hidden.every((id) => typeof id === "string")
  );
}
function read(): Record<string, Scoped> {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(KEY) ?? "null");
    if (
      record(saved) &&
      saved.v === 1 &&
      record(saved.scopes) &&
      Object.values(saved.scopes).every(valid)
    )
      return saved.scopes as Record<string, Scoped>;
  } catch {
    /* Storage is optional. */
  }
  return {};
}
export function useCanvasLayout(scope: string, notify: Studio["notify"]) {
  const [state, setState] = useState(() => read()[scope] ?? initial);
  const latest = useRef(state);
  const warned = useRef(false);
  function save(change: Partial<Scoped>) {
    const next = { ...latest.current, ...change, t: Date.now() };
    latest.current = next;
    setState(next);
    try {
      const others = Object.entries(read())
        .filter(([key]) => key !== scope)
        .sort((a, b) => b[1].t - a[1].t)
        .slice(0, 23);
      localStorage.setItem(
        KEY,
        JSON.stringify({ v: 1, scopes: { ...Object.fromEntries(others), [scope]: next } }),
      );
    } catch {
      if (!warned.current) notify("浏览器无法保存画布布局，仅本次有效");
      warned.current = true;
    }
  }
  function move(id: string, x: number, y: number, rects: Rects, tracks: number) {
    const pos: Positions = { [id]: [snap(x), snap(y)] };
    for (const [key, r] of Object.entries(rects)) if (!pos[key]) pos[key] = [r.x, r.y];
    for (const [key, xy] of Object.entries(state.pos)) if (!pos[key]) pos[key] = xy;
    save({ tracks, pos: Object.fromEntries(Object.entries(pos).slice(0, 200)) });
  }
  function restore(id?: string) {
    save({ hidden: id ? latest.current.hidden.filter((key) => key !== id) : [] });
  }
  function dismiss(id: string, title: string) {
    notify(`已收起「${title}」`, () => restore(id));
    save({ hidden: [...state.hidden, id] });
  }
  function tidy(refit: () => void) {
    notify("已整理为黄金比例布局", () => {
      save(state);
      refit();
    });
    save({ mode: "free", pos: {}, span: {} });
    refit();
  }
  return {
    state,
    move,
    restore,
    dismiss,
    tidy,
    mode: (mode: Mode) => save({ mode }),
    resize: (id: string, span: Span) => save({ span: { ...state.span, [id]: span } }),
  };
}
