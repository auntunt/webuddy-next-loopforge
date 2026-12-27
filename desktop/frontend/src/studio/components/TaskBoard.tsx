import { useEffect, useState } from 'react';
import {
  BotIcon,
  ChevronRightIcon,
  ClipboardCheckIcon,
  GavelIcon,
  MessageCircleWarningIcon,
  MessageSquareIcon,
  NotebookPenIcon,
  PaperclipIcon,
} from 'lucide-react';
import { Button } from '../adapters/ui';
import type { CollabTopic, CollabTopicDetail, CompanionPtySession } from '../client';
import { isLoopSupersededByDelivery, taskPresentation } from '../state/taskPresentation';
import { plainSummary, taskState } from '../state/taskState';
import type { LiveWorkspaceMonitor } from '../state/useStudioCanvas';
import { RunProgress } from './RunProgress';

const example = '周五前把登录页改版拍板';

export function TaskBoard({
  scoped,
  onShowAll,
  onPrefillComposer,
  onOpenSearch,
  topics,
  details,
  pty,
  wsMonitor,
  busy,
  onFreezeWorkspace,
  onOpenWorkspaceTerminal,
  onOpen,
  onDrop,
}: {
  scoped: boolean;
  onShowAll: () => void;
  onPrefillComposer?: (text: string) => void;
  onOpenSearch?: () => void;
  topics: CollabTopic[];
  details: Record<string, CollabTopicDetail>;
  pty?: (id: string) => CompanionPtySession | undefined;
  wsMonitor?: (topic: CollabTopic) => LiveWorkspaceMonitor | undefined;
  busy?: boolean;
  onFreezeWorkspace?: (topic: CollabTopic, ws: LiveWorkspaceMonitor) => void;
  onOpenWorkspaceTerminal?: (worktreeId?: string, sessionId?: string) => void;
  onOpen: (id: string) => void;
  onDrop: (id: string, files: File[]) => void;
}) {
  const [drag, setDrag] = useState<string | null>(null);
  const now = useRelativeClock();
  const cards = useTaskCards(topics, details, pty, wsMonitor);
  return (
    <section
      data-wb="board"
      onScroll={(e) =>
        e.currentTarget.toggleAttribute('data-scrolled', e.currentTarget.scrollTop > 0)
      }
    >
      {!topics.length && (
        <div data-wb="empty">
          <span>
            <NotebookPenIcon size={32} />
          </span>
          {scoped ? (
            <>
              <h2>这个项目还没有事项</h2>
              <Button variant="link" onClick={onShowAll}>
                查看全部
              </Button>
            </>
          ) : (
            <>
              <h2>记录第一件事</h2>
              <button
                type="button"
                data-wb="empty-action"
                onClick={() => onPrefillComposer?.(example)}
              >
                例：{example}
              </button>
              <button type="button" data-wb="empty-action" onClick={onOpenSearch}>
                <span data-wb="desktop-key">⌘K </span>搜索团队知识
              </button>
            </>
          )}
        </div>
      )}
      {groups.map(({ name, states }) => {
        const rows = cards
          .filter((c) => states.includes(c.stateLabel))
          .sort(
            (a, b) =>
              states.indexOf(a.stateLabel) - states.indexOf(b.stateLabel) ||
              Date.parse(b.topic.updatedAt) - Date.parse(a.topic.updatedAt),
          );
        if (!rows.length) return null;
        const grid = (
          <div data-wb="task-grid">
            {rows.map((card) => (
              <TaskCard
                key={card.topic.id}
                {...card}
                now={now}
                detail={details[card.topic.id]}
                drag={drag}
                busy={busy}
                onDrag={setDrag}
                onOpen={onOpen}
                onDrop={onDrop}
                onFreezeWorkspace={onFreezeWorkspace}
                onOpenWorkspaceTerminal={onOpenWorkspaceTerminal}
              />
            ))}
          </div>
        );
        return name === '已完成' ? (
          <details key={name} data-wb="completed">
            <summary>
              <ChevronRightIcon size={16} />
              {name} · {rows.length}
            </summary>
            {grid}
          </details>
        ) : (
          <section key={name} data-wb="task-group">
            <h2 data-urgent={name === '需要处理'}>
              {name} <small>{rows.length}</small>
            </h2>
            {grid}
          </section>
        );
      })}
    </section>
  );
}

const groups = [
  {
    name: '需要处理',
    states: ['有分歧', '待验收', '卡住了', '待修改', '需要你回答', '没有完成', '已停止'],
  },
  { name: '正在推进', states: ['已拍板', '执行中'] },
  { name: '草稿与讨论', states: ['草稿', '讨论中'] },
  { name: '已完成', states: ['已交付', '已结项'] },
];

export function useRelativeClock() {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 60000);
    return () => clearInterval(timer);
  }, []);
  return now;
}

export function relativeTime(now: number, date: string) {
  const minutes = Math.floor((now - Date.parse(date)) / 60000);
  if (!Number.isFinite(minutes)) return '';
  if (minutes < 1) return '刚刚';
  if (minutes < 60) return `${minutes} 分钟前`;
  if (minutes < 1440) return `${Math.floor(minutes / 60)} 小时前`;
  if (now - Date.parse(date) > 7 * 86400000) {
    const time = new Date(date);
    const day = [time.getMonth() + 1, time.getDate()]
      .map((n) => String(n).padStart(2, '0'))
      .join('-');
    const year = time.getFullYear();
    return now > time.setFullYear(year + 1) ? year + '-' + day : day;
  }
  return `${Math.floor(minutes / 1440)} 天前`;
}

export function taskUpdatedAt(topic: CollabTopic, detail: CollabTopicDetail | undefined) {
  return (
    detail?.entries.reduce(
      (latest, e) => (Date.parse(e.updatedAt) > Date.parse(latest) ? e.updatedAt : latest),
      topic.updatedAt,
    ) ?? topic.updatedAt
  );
}

export function latestDecision(detail: CollabTopicDetail | undefined) {
  return detail?.entries.reduce<CollabTopicDetail['entries'][number] | undefined>(
    (latest, entry) =>
      entry.stance === 'decision' &&
      (!latest || Date.parse(entry.createdAt) > Date.parse(latest.createdAt))
        ? entry
        : latest,
    undefined,
  );
}

export function useTaskCards(
  topics: CollabTopic[],
  details: Record<string, CollabTopicDetail>,
  pty?: (id: string) => CompanionPtySession | undefined,
  wsMonitor?: (topic: CollabTopic) => LiveWorkspaceMonitor | undefined,
) {
  return topics.map((topic) => {
    const detail = details[topic.id];
    const loop = detail?.loop;
    const ptySess = pty?.(topic.id);
    const ws = wsMonitor?.(topic);
    const hasUnreturnedCandidate = Boolean(
      detail?.deliverySheet?.currentCandidate &&
        detail.deliverySheet.deliveryStage !== 'returned',
    );
    const isLocallyActive =
      topic.status !== 'resolved' &&
      !hasUnreturnedCandidate &&
      ((topic.deliveryStage ?? '').toLowerCase() === 'running' ||
        (topic.deliveryStage ?? '').toLowerCase() === 'verifying' ||
        Boolean(ws && (ws.dirty || ws.localAvailable)));
    const live =
      ptySess?.state === 'needs_input'
        ? '需要你回答'
        : ptySess?.state === 'working' ||
            (loop &&
              ['queued', 'running', 'verifying'].includes(loop.status) &&
              !isLoopSupersededByDelivery(detail, loop)) ||
            isLocallyActive
          ? '执行中'
          : undefined;
    return {
      topic,
      ws,
      presentation: taskPresentation(topic, detail, null, ptySess, loop),
      stateLabel: taskState(topic, detail, live),
      phase: loop?.status ?? ptySess?.state ?? (isLocallyActive ? 'running' : undefined),
      model: loop?.tool ?? ptySess?.toolId ?? ws?.toolId ?? topic.executorTool,
      blocked:
        loop?.status === 'waiting_human' || ptySess?.state === 'needs_input'
          ? '等待回复'
          : undefined,
    } as const;
  });
}

export function TaskCard({
  now,
  presentation,
  stateLabel,
  phase,
  model,
  blocked,
  topic,
  detail,
  ws,
  busy,
  drag,
  onDrag,
  onOpen,
  onDrop,
  onFreezeWorkspace,
  onOpenWorkspaceTerminal,
}: {
  now: number;
  presentation: ReturnType<typeof taskPresentation>;
  stateLabel: string;
  phase: string | undefined;
  model: string | undefined;
  blocked: string | undefined;
  topic: CollabTopic;
  detail: CollabTopicDetail | undefined;
  ws?: LiveWorkspaceMonitor;
  busy?: boolean;
  drag: string | null;
  onDrag: (id: string | null) => void;
  onOpen: (id: string) => void;
  onDrop: (id: string, files: File[]) => void;
  onFreezeWorkspace?: (topic: CollabTopic, ws: LiveWorkspaceMonitor) => void;
  onOpenWorkspaceTerminal?: (worktreeId?: string, sessionId?: string) => void;
}) {
  const summary = plainSummary(topic.docMarkdown);
  const names = [
    ...new Set(
      [
        topic.createdBy,
        topic.assigneeName,
        topic.reviewerName,
        ...(detail?.entries.map((e) => e.authorName) ?? []),
      ].filter((name): name is string => !!name),
    ),
  ];
  const updatedAt = taskUpdatedAt(topic, detail);
  const speaker = detail?.entries.reduce<CollabTopicDetail['entries'][number] | undefined>(
    (latest, e) =>
      e.authorName && (!latest || Date.parse(e.createdAt) > Date.parse(latest.createdAt))
        ? e
        : latest,
    undefined,
  )?.authorName;
  const decision = stateLabel === '待验收' ? latestDecision(detail) : undefined;
  const member = speaker ?? topic.createdBy;
  const discussions = detail?.entries.length ?? topic.entryCount ?? 0;
  const files = detail?.sources.length ?? topic.sourceCount ?? 0;
  const hasUnreturnedCandidate = Boolean(
    detail?.deliverySheet?.currentCandidate &&
      detail.deliverySheet.deliveryStage !== 'returned',
  );
  const showWsBar = Boolean(ws && !hasUnreturnedCandidate && topic.status !== 'resolved');
  const wsFiles = ws?.modifiedFiles ?? [];
  const wsContent = showWsBar && ws && (
    <div
      data-wb="live-ws-bar"
      className="mt-1 rounded-md border border-emerald-500/35 bg-emerald-500/10 px-2.5 py-2 text-[11.5px] leading-snug text-emerald-900 dark:text-emerald-100"
      onClick={(e) => e.stopPropagation()}
    >
      <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
        <span className="font-semibold text-emerald-700 dark:text-emerald-300">
          ● 实时施工监测：{ws.ownerName || '本机'} · {ws.toolId || 'CLI'}
        </span>
        <span>·</span>
        <span>{ws.dirtySummary || (ws.dirty ? '有未提交改动' : '施工中')}</span>
      </div>
      {wsFiles.length > 0 && (
        <div className="mt-0.5 truncate font-mono text-[10.5px] opacity-85">
          {wsFiles.slice(0, 4).join('、')}
          {wsFiles.length > 4 ? ` 等 ${wsFiles.length} 个文件` : ''}
        </div>
      )}
      <div className="mt-2 flex flex-wrap gap-1.5">
        {ws.localAvailable !== false && ws.worktreePath && ws.dirty && onFreezeWorkspace && (
          <button
            type="button"
            data-wb="task-card-freeze-btn"
            disabled={busy}
            onClick={(e) => {
              e.stopPropagation();
              onFreezeWorkspace(topic, ws);
            }}
            className="rounded border border-emerald-600 bg-emerald-600 px-2.5 py-1 text-[11px] font-medium text-white hover:bg-emerald-700 disabled:opacity-50"
          >
            ↑ 一键封版并提交候选版
          </button>
        )}
        {ws.localAvailable !== false && ws.worktreeId && onOpenWorkspaceTerminal && (
          <button
            type="button"
            data-wb="task-card-terminal-btn"
            onClick={(e) => {
              e.stopPropagation();
              onOpenWorkspaceTerminal(ws.worktreeId);
            }}
            className="rounded border border-emerald-500/40 bg-white/70 px-2 py-1 text-[11px] font-medium text-emerald-800 hover:bg-white dark:bg-black/25 dark:text-emerald-200 dark:hover:bg-black/40"
          >
            {'>_'} 查看本地终端
          </button>
        )}
      </div>
    </div>
  );
  const cardInner = (
    <>
      <span data-wb="card-head">
        <span data-wb="task-state" data-state={stateLabel}>
          {stateLabel === '执行中' && presentation.label !== '正在做'
            ? '正在做'
            : presentation.displayLabel}
          {stateLabel === '执行中' && <RunProgress phase={phase} />}
        </span>
        {presentation.label === '待复核' ? (
          <span data-wb="handoff">
            <ClipboardCheckIcon size={14} />
            <span>待 {topic.reviewerName || '复核人'} 复核</span>
          </span>
        ) : stateLabel === '执行中' || stateLabel === '需要你回答' ? (
          <span data-wb="handoff">
            <BotIcon size={14} />
            <span>{model || 'AI'}</span> ·{' '}
            {blocked ?? (stateLabel === '需要你回答' ? '去回答' : '查看进度')}
          </span>
        ) : stateLabel === '已拍板' ? (
          <span data-wb="handoff">
            <BotIcon size={14} />
            交给 AI 执行
          </span>
        ) : stateLabel === '待验收' ? (
          <span data-wb="handoff">
            <ClipboardCheckIcon size={14} />
            <span>
              {topic.signerName
                ? `待 ${topic.signerName} 签收`
                : decision?.authorName
                  ? `待 ${decision.authorName} 验收`
                  : '核对交付回执'}
            </span>
          </span>
        ) : stateLabel === '有分歧' ? (
          <span data-wb="handoff">
            <MessageCircleWarningIcon size={14} />
            <span>待拍板</span>
          </span>
        ) : stateLabel === '讨论中' ? (
          <span data-wb="handoff">
            <GavelIcon size={14} />
            <span>等待拍板</span>
          </span>
        ) : null}
      </span>
      <strong>{topic.title}</strong>
      {summary && summary !== topic.title.trim() && <p>{summary}</p>}
      {wsContent}
      {(topic.assigneeName || topic.reviewerName || topic.signerName) && (
        <span data-wb="role-chips">
          {topic.assigneeName && (
            <span>
              执行 <strong>{topic.assigneeName}</strong>
            </span>
          )}
          {topic.reviewerName && (
            <span>
              复核 <strong>{topic.reviewerName}</strong>
            </span>
          )}
          {topic.signerName && (
            <span>
              签收 <strong>{topic.signerName}</strong>
            </span>
          )}
        </span>
      )}
      {drag === topic.id && <span data-wb="drop-hint">松开即添加附件</span>}
      <span data-wb="metadata">
        <time dateTime={updatedAt}>{relativeTime(now, updatedAt)}</time>
        {discussions > 0 && (
          <span aria-label="讨论">
            <MessageSquareIcon size={13} />
            {discussions}
          </span>
        )}
        {files > 0 && (
          <span aria-label="附件">
            <PaperclipIcon size={13} />
            {files}
          </span>
        )}
        {member && (
          <span
            data-wb="member"
            aria-label={`${speaker ? '最近发言' : '创建'}：${member}${names.length > 1 ? '，参与者：' + names.join('、') : ''}`}
          >
            <Avatar name={member} />
            <span>{member}</span>
            {names.length > 1 && <small>+{names.length - 1}</small>}
          </span>
        )}
      </span>
    </>
  );
  const commonProps = {
    'data-wb': 'task-card',
    'data-drag': drag === topic.id,
    onClick: () => onOpen(topic.id),
    onDragOver: (e: React.DragEvent) => {
      e.preventDefault();
      onDrag(topic.id);
    },
    onDragLeave: () => onDrag(null),
    onDrop: (e: React.DragEvent) => {
      e.preventDefault();
      onDrag(null);
      onDrop(topic.id, Array.from(e.dataTransfer.files));
    },
  };
  if (showWsBar) {
    return (
      <div
        key={topic.id}
        role="button"
        tabIndex={0}
        onKeyDown={(e) => {
          if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
            e.preventDefault();
            onOpen(topic.id);
          }
        }}
        {...commonProps}
      >
        {cardInner}
      </div>
    );
  }
  return (
    <button key={topic.id} type="button" {...commonProps}>
      {cardInner}
    </button>
  );
}

export function Avatar({ name }: { name: string }) {
  return (
    <span
      data-wb="avatar"
      aria-hidden="true"
      data-color={Array.from(name).reduce((n, c) => (n * 31 + c.charCodeAt(0)) % 5, 0)}
    >
      {Array.from(name)[0]}
    </span>
  );
}
