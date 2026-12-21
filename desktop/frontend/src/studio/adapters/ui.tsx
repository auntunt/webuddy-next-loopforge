import {
  Children,
  cloneElement,
  isValidElement,
  type ButtonHTMLAttributes,
  type InputHTMLAttributes,
  type ReactElement,
  type ReactNode,
  type TextareaHTMLAttributes,
} from 'react';
import { cn } from './utils';

export function useGT() {
  return (strings: TemplateStringsArray | string, ...values: unknown[]): string => {
    if (typeof strings === 'string') return strings;
    return strings.reduce((acc, part, idx) => acc + part + (idx < values.length ? String(values[idx] ?? '') : ''), '');
  };
}

export function T({ children }: { children?: ReactNode }) {
  return <>{children}</>;
}

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: 'default' | 'ghost' | 'outline' | 'link' | 'destructive' | 'destructive-outline';
  size?: 'default' | 'sm' | 'xs' | 'icon' | 'icon-micro';
  render?: ReactElement<Record<string, unknown>>;
}

export function Button({
  className,
  variant = 'default',
  size = 'default',
  render,
  type = 'button',
  children,
  ...props
}: ButtonProps) {
  const variantClasses: Record<NonNullable<ButtonProps['variant']>, string> = {
    default: 'bg-[var(--primary)] text-[var(--primary-foreground)] hover:opacity-90 border border-transparent',
    ghost: 'bg-transparent text-inherit hover:bg-black/5 dark:hover:bg-white/10 border border-transparent',
    outline: 'bg-transparent text-inherit border border-[var(--wb-line,var(--border))] hover:bg-black/5 dark:hover:bg-white/10',
    link: 'bg-transparent text-[var(--wb-blue,var(--primary))] underline-offset-4 hover:underline border border-transparent px-1',
    destructive: 'bg-[var(--destructive)] text-white hover:opacity-90 border border-transparent',
    'destructive-outline':
      'bg-transparent text-[var(--wb-warning,var(--destructive))] border border-[var(--wb-warning,var(--destructive))] hover:bg-red-500/10',
  };
  const sizeClasses: Record<NonNullable<ButtonProps['size']>, string> = {
    default: 'h-8 px-3 text-[13px] rounded-lg',
    sm: 'h-7 px-2.5 text-[12px] rounded-md',
    xs: 'h-6 px-2 text-[11px] rounded-md',
    icon: 'h-8 w-8 p-0 rounded-lg',
    'icon-micro': 'h-5 w-5 p-0 rounded',
  };
  const classes = cn(
    'inline-flex items-center justify-center gap-1.5 font-medium transition-colors disabled:opacity-45 disabled:pointer-events-none select-none',
    variantClasses[variant],
    sizeClasses[size],
    className,
  );
  if (render && isValidElement(render)) {
    return cloneElement(render, {
      ...props,
      className: cn(classes, (render.props as { className?: string }).className),
      children,
    });
  }
  return (
    <button type={type} data-variant={variant} className={classes} {...props}>
      {children}
    </button>
  );
}

export function Input({ className, ...props }: InputHTMLAttributes<HTMLInputElement>) {
  return (
    <input
      className={cn(
        'w-full h-8 rounded-md border border-[var(--wb-line,var(--border))] bg-[var(--wb-card,var(--card))] px-2.5 text-[13px] text-[var(--wb-ink,var(--foreground))] outline-none focus:border-[var(--wb-blue,var(--primary))]',
        className,
      )}
      {...props}
    />
  );
}

export function Textarea({ className, ...props }: TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return (
    <textarea
      className={cn(
        'w-full rounded-md border border-[var(--wb-line,var(--border))] bg-[var(--wb-card,var(--card))] px-2.5 py-1.5 text-[13px] text-[var(--wb-ink,var(--foreground))] outline-none focus:border-[var(--wb-blue,var(--primary))] resize-y',
        className,
      )}
      {...props}
    />
  );
}

export function Kbd({ className, children }: { className?: string; children?: ReactNode }) {
  return (
    <kbd
      className={cn(
        'inline-flex items-center rounded border border-[var(--wb-line,var(--border))] bg-[var(--wb-card,var(--card))] px-1.5 py-0.5 text-[11px] font-mono text-[var(--wb-muted,var(--muted-foreground))]',
        className,
      )}
    >
      {children}
    </kbd>
  );
}

// Lightweight Select wrapper backed by a native <select> so WKWebView/WebView2 focus, Escape, and accessibility work 100% natively.
export interface SelectItemOption {
  value: string;
  label: string;
}

export function Select({
  items,
  value,
  disabled,
  onValueChange,
  children,
}: {
  items?: SelectItemOption[];
  value?: string;
  disabled?: boolean;
  onValueChange?: (value: string) => void;
  children?: ReactNode;
}) {
  const extracted: SelectItemOption[] = items ? [...items] : [];
  let ariaLabel = '选择';
  let triggerClass = '';
  let dataWb: string | undefined;

  const walk = (nodes: ReactNode) => {
    Children.forEach(nodes, (child) => {
      if (!isValidElement(child)) return;
      const p = child.props as Record<string, unknown>;
      if (child.type === SelectTrigger) {
        if (typeof p['aria-label'] === 'string') ariaLabel = p['aria-label'];
        if (typeof p.className === 'string') triggerClass = p.className;
        if (typeof p['data-wb'] === 'string') dataWb = p['data-wb'];
      }
      if (!items && child.type === SelectItem && typeof p.value === 'string') {
        const lbl = typeof p.children === 'string' ? p.children : String(p.children ?? p.value);
        extracted.push({ value: p.value, label: lbl });
      }
      if (p.children) walk(p.children as ReactNode);
    });
  };
  walk(children);

  return (
    <select
      aria-label={ariaLabel}
      data-wb={dataWb}
      value={value ?? ''}
      disabled={disabled}
      onChange={(e) => onValueChange?.(e.target.value)}
      className={cn(
        'h-8 rounded-md border border-[var(--wb-line,var(--border))] bg-[var(--wb-card,var(--card))] px-2.5 text-[13px] text-[var(--wb-ink,var(--foreground))] outline-none focus:border-[var(--wb-blue,var(--primary))]',
        triggerClass,
      )}
    >
      {extracted.map((opt) => (
        <option key={opt.value} value={opt.value}>
          {opt.label}
        </option>
      ))}
    </select>
  );
}

export function SelectTrigger({
  children,
}: {
  variant?: string;
  className?: string;
  'aria-label'?: string;
  'data-wb'?: string;
  children?: ReactNode;
}) {
  return <>{children}</>;
}

export function SelectValue() {
  return null;
}

export function SelectPopup({ children }: { children?: ReactNode }) {
  return <>{children}</>;
}

export function SelectItem({ value: _value, children }: { value: string; children?: ReactNode }) {
  return <>{children}</>;
}

export function Tooltip({ children }: { children?: ReactNode }) {
  let titleText = '';
  let triggerNode: ReactElement<Record<string, unknown>> | null = null;
  Children.forEach(children, (child) => {
    if (!isValidElement(child)) return;
    if (child.type === TooltipPopup) {
      const c = (child.props as { children?: ReactNode }).children;
      titleText = typeof c === 'string' ? c : String(c ?? '');
    } else if (child.type === TooltipTrigger) {
      triggerNode = child as ReactElement<Record<string, unknown>>;
    }
  });
  if (triggerNode !== null) {
    const tp = (triggerNode as ReactElement<{ render?: ReactElement<Record<string, unknown>>; children?: ReactNode }>).props;
    if (tp.render && isValidElement(tp.render)) {
      return cloneElement(tp.render, { title: titleText, children: tp.children });
    }
    return <span title={titleText}>{tp.children}</span>;
  }
  return <>{children}</>;
}

export function TooltipTrigger({
  render,
  children,
}: {
  render?: ReactElement<Record<string, unknown>>;
  children?: ReactNode;
}) {
  if (render && isValidElement(render)) {
    return cloneElement(render, { children });
  }
  return <>{children}</>;
}

export function TooltipPopup({ children }: { children?: ReactNode }) {
  return <>{children}</>;
}

// Clean, safe Markdown renderer for collab docs, receipts, and KB articles.
function renderInline(line: string): ReactNode[] {
  const tokens: ReactNode[] = [];
  const regex = /(\*\*[^*]+\*\*|`[^`]+`|\[([^\]]+)\]\((https?:\/\/[^)]+)\))/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  let key = 0;
  while ((match = regex.exec(line)) !== null) {
    if (match.index > lastIndex) {
      tokens.push(line.slice(lastIndex, match.index));
    }
    const raw = match[0];
    if (raw.startsWith('**') && raw.endsWith('**')) {
      tokens.push(<strong key={key++}>{raw.slice(2, -2)}</strong>);
    } else if (raw.startsWith('`') && raw.endsWith('`')) {
      tokens.push(
        <code
          key={key++}
          className="rounded bg-black/5 dark:bg-white/10 px-1 py-0.5 font-mono text-[0.9em]"
        >
          {raw.slice(1, -1)}
        </code>,
      );
    } else if (match[2] && match[3]) {
      tokens.push(
        <a key={key++} href={match[3]} target="_blank" rel="noreferrer" className="underline">
          {match[2]}
        </a>,
      );
    } else {
      tokens.push(raw);
    }
    lastIndex = regex.lastIndex;
  }
  if (lastIndex < line.length) tokens.push(line.slice(lastIndex));
  return tokens;
}

export default function ChatMarkdown({ text }: { text: string; cwd?: string }) {
  const blocks: ReactNode[] = [];
  const lines = (text || '').replace(/\r\n/g, '\n').split('\n');
  let i = 0;
  let key = 0;
  while (i < lines.length) {
    const line = lines[i]!;
    if (line.trim().startsWith('```')) {
      const codeLines: string[] = [];
      i++;
      while (i < lines.length && !lines[i]!.trim().startsWith('```')) {
        codeLines.push(lines[i]!);
        i++;
      }
      i++;
      blocks.push(
        <pre
          key={key++}
          className="my-2 overflow-x-auto rounded-lg border border-[var(--wb-line,var(--border))] bg-black/[0.03] dark:bg-white/[0.04] p-3 font-mono text-[12px] leading-relaxed"
        >
          <code>{codeLines.join('\n')}</code>
        </pre>,
      );
      continue;
    }
    const heading = /^(#{1,4})\s+(.+)$/.exec(line.trim());
    if (heading) {
      const level = heading[1]!.length;
      const content = renderInline(heading[2]!);
      if (level === 1) blocks.push(<h1 key={key++} className="mt-4 mb-2 text-lg font-semibold">{content}</h1>);
      else if (level === 2) blocks.push(<h2 key={key++} className="mt-3 mb-1.5 text-base font-semibold">{content}</h2>);
      else blocks.push(<h3 key={key++} className="mt-2.5 mb-1 text-sm font-semibold">{content}</h3>);
      i++;
      continue;
    }
    if (/^\s*[-*]\s+/.test(line)) {
      const items: ReactNode[] = [];
      while (i < lines.length && /^\s*[-*]\s+/.test(lines[i]!)) {
        items.push(<li key={items.length}>{renderInline(lines[i]!.replace(/^\s*[-*]\s+/, ''))}</li>);
        i++;
      }
      blocks.push(<ul key={key++} className="my-1.5 list-disc pl-5 space-y-0.5">{items}</ul>);
      continue;
    }
    if (/^\s*\d+\.\s+/.test(line)) {
      const items: ReactNode[] = [];
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i]!)) {
        items.push(<li key={items.length}>{renderInline(lines[i]!.replace(/^\s*\d+\.\s+/, ''))}</li>);
        i++;
      }
      blocks.push(<ol key={key++} className="my-1.5 list-decimal pl-5 space-y-0.5">{items}</ol>);
      continue;
    }
    if (line.trim().startsWith('>')) {
      const quoteLines: string[] = [];
      while (i < lines.length && lines[i]!.trim().startsWith('>')) {
        quoteLines.push(lines[i]!.replace(/^\s*>\s?/, ''));
        i++;
      }
      blocks.push(
        <blockquote
          key={key++}
          className="my-2 border-l-2 border-[var(--wb-blue,var(--primary))] pl-3 text-[var(--wb-muted,var(--muted-foreground))]"
        >
          {renderInline(quoteLines.join(' '))}
        </blockquote>,
      );
      continue;
    }
    if (line.trim() === '') {
      i++;
      continue;
    }
    const para: string[] = [];
    while (
      i < lines.length &&
      lines[i]!.trim() !== '' &&
      !lines[i]!.trim().startsWith('```') &&
      !/^#{1,4}\s+/.test(lines[i]!.trim()) &&
      !/^\s*[-*]\s+/.test(lines[i]!) &&
      !/^\s*\d+\.\s+/.test(lines[i]!) &&
      !lines[i]!.trim().startsWith('>')
    ) {
      para.push(lines[i]!);
      i++;
    }
    blocks.push(
      <p key={key++} className="my-1.5 leading-relaxed">
        {renderInline(para.join('\n'))}
      </p>,
    );
  }
  return <div className="wb-markdown space-y-1 text-[13.5px]">{blocks}</div>;
}
