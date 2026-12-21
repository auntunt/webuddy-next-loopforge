import { clsx, type ClassValue } from 'clsx';
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';

export function cn(...inputs: ClassValue[]) {
  return clsx(inputs);
}

export function randomUUID(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    const v = c === 'x' ? r : (r & 0x3) | 0x8;
    return v.toString(16);
  });
}

export function isMacPlatform(platform = typeof navigator !== 'undefined' ? navigator.platform : ''): boolean {
  return /mac/i.test(platform);
}

// Keep callback reference stable across renders without stale closures.
export function useStableCallback<T extends (...args: never[]) => unknown>(fn: T): T {
  const ref = useRef(fn);
  useLayoutEffect(() => {
    ref.current = fn;
  });
  return useCallback(((...args: never[]) => ref.current(...args)) as T, []);
}

export function useMediaQuery(query: string): boolean {
  const mediaQuery =
    query === 'max-sm' ? '(max-width: 639px)' : query === 'max-md' ? '(max-width: 767px)' : query;
  const [matches, setMatches] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia(mediaQuery).matches
      : false,
  );
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
    const mql = window.matchMedia(mediaQuery);
    setMatches(mql.matches);
    const handler = (e: MediaQueryListEvent) => setMatches(e.matches);
    mql.addEventListener('change', handler);
    return () => mql.removeEventListener('change', handler);
  }, [mediaQuery]);
  return matches;
}

export function observeResize(elements: Array<Element | null | undefined>, callback: () => void): () => void {
  if (typeof ResizeObserver === 'undefined') return () => {};
  const observer = new ResizeObserver(() => callback());
  for (const el of elements) {
    if (el) observer.observe(el);
  }
  return () => observer.disconnect();
}

export function autoGrowTextarea(el: HTMLTextAreaElement | null, minHeight = 28, maxHeight = 220) {
  if (!el) return;
  el.style.height = 'auto';
  const next = Math.max(minHeight, Math.min(el.scrollHeight, maxHeight));
  el.style.height = `${next}px`;
}
