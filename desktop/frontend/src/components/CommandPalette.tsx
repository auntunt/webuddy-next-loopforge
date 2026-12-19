import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Search } from 'lucide-react';

export interface PaletteCommand {
  id: string;
  label: string;
  hint?: string;
  icon: ReactNode;
  run: () => void;
}

interface CommandPaletteProps {
  open: boolean;
  items: PaletteCommand[];
  headerBanner?: ReactNode;
  onClose: () => void;
}

export function CommandPalette({ open, items, headerBanner, onClose }: CommandPaletteProps) {
  const [query, setQuery] = useState('');
  const [cursor, setCursor] = useState(0);
  const inputRef = useRef<HTMLInputElement>(null);

  const q = query.trim().toLowerCase();
  const filtered = q
    ? items.filter(it => `${it.label} ${it.hint || ''}`.toLowerCase().includes(q))
    : items;

  useEffect(() => {
    if (!open) return;
    setQuery('');
    setCursor(0);
    inputRef.current?.focus();
    const timer = setTimeout(() => inputRef.current?.focus(), 15);
    return () => clearTimeout(timer);
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.removeEventListener('keydown', onKeyDown);
    };
  }, [open, onClose]);

  if (!open) return null;

  return (
    <div
      onClick={onClose}
      className="fixed inset-0 z-50 flex items-start justify-center bg-black/50 pt-[12vh] backdrop-blur-sm"
    >
      <div
        onClick={e => e.stopPropagation()}
        className="w-[520px] max-w-[92vw] overflow-hidden rounded-xl bg-[var(--popover)] shadow-[var(--shadow-popover)]"
      >
        <div className="flex items-center gap-2 border-b border-[var(--border)] px-3.5 py-2.5">
          <Search className="h-4 w-4 text-[var(--muted-foreground)]" />
          <input
            ref={inputRef}
            value={query}
            onChange={e => {
              setQuery(e.target.value);
              setCursor(0);
            }}
            onKeyDown={e => {
              if (e.key === 'Escape') {
                e.preventDefault();
                onClose();
              } else if (e.key === 'ArrowDown' && filtered.length) {
                e.preventDefault();
                setCursor(c => (c + 1) % filtered.length);
              } else if (e.key === 'ArrowUp' && filtered.length) {
                e.preventDefault();
                setCursor(c => (c - 1 + filtered.length) % filtered.length);
              } else if (e.key === 'Enter') {
                e.preventDefault();
                const hit = filtered[cursor];
                if (hit) {
                  onClose();
                  hit.run();
                }
              }
            }}
            placeholder="输入命令、Worktree、TUI 或 IDE…"
            className="flex-1 bg-transparent text-[13px] text-[var(--foreground)] outline-none placeholder:text-[var(--muted-foreground)]"
          />
          <kbd className="rounded border border-[var(--border)] bg-[var(--card)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--muted-foreground)]">
            ESC
          </kbd>
        </div>

        {headerBanner && (
          <div className="border-b border-[var(--border)] bg-[var(--muted)]/60 px-3.5 py-2 text-[11.5px] leading-snug text-[var(--foreground)]">
            {headerBanner}
          </div>
        )}

        <div className="max-h-[340px] overflow-y-auto p-1.5">
          {filtered.length === 0 ? (
            <div className="py-6 text-center text-[12px] text-[var(--muted-foreground)]">无匹配命令</div>
          ) : (
            filtered.map((item, idx) => (
              <button
                key={item.id}
                onClick={() => {
                  onClose();
                  item.run();
                }}
                onMouseEnter={() => setCursor(idx)}
                className={`flex w-full items-center justify-between gap-3 rounded-md px-2.5 py-2 text-left text-[12.5px] ${
                  idx === cursor ? 'bg-[var(--accent)] text-[var(--foreground)]' : 'text-[var(--foreground)]'
                }`}
              >
                <span className="flex min-w-0 items-center gap-2.5">
                  <span className="text-[var(--muted-foreground)]">{item.icon}</span>
                  <span className="truncate">{item.label}</span>
                </span>
                {item.hint && (
                  <span className="shrink-0 text-[11px] text-[var(--muted-foreground)]">{item.hint}</span>
                )}
              </button>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
