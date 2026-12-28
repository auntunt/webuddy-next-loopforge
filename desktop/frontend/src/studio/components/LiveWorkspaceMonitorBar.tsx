import { clsx } from 'clsx';
import type { LiveWorkspaceMonitor } from '../state/useStudioCanvas';

const variants = {
  card: {
    name: 'live-ws-bar',
    freeze: 'task-card-freeze-btn',
    terminal: 'task-card-terminal-btn',
    limit: 4,
    classes: 'mt-1 rounded-md px-2.5 py-2 text-[11.5px] leading-snug text-emerald-900 dark:text-emerald-100',
  },
  bar: {
    name: 'focus-live-ws-monitor',
    freeze: 'focus-ws-freeze-btn',
    terminal: 'focus-ws-terminal-btn',
    limit: 6,
    classes: 'mx-auto mt-3 flex w-[min(100%-32px,860px)] flex-wrap items-center justify-between gap-2 rounded-lg px-3.5 py-2.5 text-[12.5px] text-emerald-900 dark:text-emerald-100',
  },
  compact: {
    name: 'flow-live-ws-monitor',
    freeze: 'flow-ws-freeze-btn',
    limit: 5,
    classes: 'mb-3 rounded-lg px-3 py-2 text-[12px] text-emerald-900 dark:text-emerald-100',
  },
  pill: {
    name: 'live-ws-monitor',
    freeze: 'canvas-ws-freeze-btn',
    limit: 2,
    classes: 'mt-1 rounded px-2 py-1 text-[10.5px] leading-snug text-emerald-800 dark:text-emerald-200',
  },
  drawer: {
    name: 'drawer-live-ws-monitor',
    freeze: 'ws-freeze-candidate-btn',
    terminal: 'ws-open-terminal-btn',
    limit: 5,
    classes: 'mx-3 mt-2 rounded-lg px-3 py-2 text-[11.5px]',
  },
};

interface MonitorProps {
  variant: keyof typeof variants;
  ws: LiveWorkspaceMonitor;
  busy?: boolean;
  onFreeze?: (path: string) => void;
  onOpenTerminal?: (worktreeId: string) => void;
}

// The canvas summary is inside a card button, so its actions must be siblings.
export function WorkspaceMonitorActions({ variant, ws, busy, onFreeze, onOpenTerminal }: MonitorProps) {
  if (ws.localAvailable === false) return null;
  const style = variants[variant];
  const { worktreePath, worktreeId } = ws;
  const freeze = worktreePath && (ws.dirty || variant === 'drawer') && onFreeze && (
    <button
      type="button"
      data-wb={style.freeze}
      data-wb-btn="ws-freeze"
      disabled={busy}
      className={variant === 'pill' ? 'mt-1.5 w-full' : undefined}
      onClick={() => onFreeze(worktreePath)}
    >
      ↑ 一键封版并提交候选版
    </button>
  );
  if (variant === 'pill') return freeze || null;
  const terminal = 'terminal' in style && worktreeId && onOpenTerminal && (
    <button
      type="button"
      data-wb={style.terminal}
      data-wb-btn="ws-terminal"
      onClick={() => onOpenTerminal(worktreeId)}
    >
      {'>_'} 查看本地终端
    </button>
  );
  if (!freeze && !terminal) return null;
  return (
    <div
      className={clsx(
        'flex flex-wrap',
        variant !== 'bar' && 'mt-2',
        variant === 'card' ? 'gap-1.5' : 'gap-2',
      )}
    >
      {freeze}
      {terminal}
    </div>
  );
}

export function LiveWorkspaceMonitorBar(props: MonitorProps) {
  const { variant, ws } = props;
  const { name, limit, classes } = variants[variant];
  const files = ws.modifiedFiles ?? [];
  const fileList = files.slice(0, limit).join('、');
  const owner = ws.ownerName || '本机';
  const cleanLabel = variant === 'pill' ? '已就绪' : '施工中';
  const summary = ws.dirtySummary || (ws.dirty ? '有未提交改动' : cleanLabel);
  const className = clsx('border border-emerald-500/35 bg-emerald-500/10', classes);

  if (variant === 'pill') {
    return (
      <span data-wb={name} className={className}>
        <span className="font-medium">● {owner} · {ws.toolId || '工作区'}</span>
        {' · '}{summary}
        {fileList && `（${fileList}${files.length > limit ? ' 等' : ''}）`}
      </span>
    );
  }

  const drawer = variant === 'drawer';
  const branch = ws.branch && (drawer || variant === 'bar') ? ws.branch : '';
  const title = (
    <span
      className={drawer
        ? 'font-medium text-emerald-800 dark:text-emerald-200'
        : 'font-semibold text-emerald-700 dark:text-emerald-300'}
    >
      ● 实时施工监测{drawer ? ' · ' : '：'}{owner} · {ws.toolId || 'CLI'}
      {branch && (drawer ? ` (${branch})` : `（${branch}）`)}
      {variant !== 'card' && !drawer && ` · ${summary}`}
    </span>
  );
  const modified = files.length > 0 && (
    <span
      className={clsx(
        'font-mono',
        drawer ? 'ml-1' : 'mt-0.5 block opacity-85',
        variant === 'card' ? 'truncate text-[10.5px]' : variant === 'bar' ? 'text-[11.5px]' : 'text-[11px]',
      )}
    >
      {fileList}
      {files.length > limit && variant !== 'compact' && ` 等 ${files.length} 个文件`}
    </span>
  );

  return (
    <div
      data-wb={name}
      className={className}
      onClick={variant === 'card' ? (event) => event.stopPropagation() : undefined}
    >
      {drawer ? (
        <>
          <div className="flex flex-wrap items-center justify-between gap-2">
            {title}
            {ws.updatedAt && (
              <span className="text-[10.5px] opacity-75">
                最近活跃 {new Date(ws.updatedAt).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' })}
              </span>
            )}
          </div>
          <div className="mt-1 opacity-90">
            {ws.dirtySummary || (ws.dirty ? '检测到未提交改动' : '当前工作区干净')}
            {modified}
          </div>
        </>
      ) : (
        <div className="min-w-0">
          {title}
          {variant === 'card' && ` · ${summary}`}
          {modified}
        </div>
      )}
      <WorkspaceMonitorActions {...props} />
    </div>
  );
}
