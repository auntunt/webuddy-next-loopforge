import { useEffect, useRef, useState } from 'react';
import {
  BotIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  ClipboardCheckIcon,
  FileIcon,
  FileTextIcon,
} from 'lucide-react';
import ChatMarkdown, {
  Button,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Tooltip,
  TooltipPopup,
  TooltipTrigger,
} from '../adapters/ui';
import { useStableCallback } from '../adapters/utils';
import type { CollabTopic, CollabTopicDetail } from '../client';
import { matchLocalProject } from '../state/canvas';
import { splitThreadSource } from '../state/chatShare';
import { deliverySheet } from '../state/deliverySheet';
import { taskPresentation } from '../state/taskPresentation';
import { taskState } from '../state/taskState';
import { fileSize } from './CommandComposer';
import { DeliverySheetPanel, type SheetHandle } from './DeliverySheetPanel';
import { EvidenceTrail, Stance } from './EvidenceTrail';
import { RunProgress, useTaskRun } from './RunProgress';
import { Avatar, latestDecision, relativeTime, taskUpdatedAt, useRelativeClock } from './TaskBoard';

export function TaskFocusView({
  base,
  topic,
  detail,
  draft,
  onDraft,
  onSave,
  onRebase,
  onAction,
  offline,
  onRefresh,
  onBack,
  outside,
  projects,
}: {
  base: string;
  topic: CollabTopic;
  detail: CollabTopicDetail | undefined;
  draft: string | undefined;
  onDraft: (text: string) => void;
  onSave: (text: string) => Promise<void>;
  onRebase: () => void;
  onAction: (
    action: 'review' | 'decide' | 'start' | 'deliver' | 'reopen',
    project: string,
  ) => Promise<void>;
  offline: boolean;
  onRefresh: () => Promise<unknown>;
  onBack: () => void;
  outside: number;
  projects: Array<{ id: string; name: string; projectId: string; environmentId: string }>;
}) {
  const now = useRelativeClock();
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    heading.current?.focus({ preventScroll: true });
  }, []);

  const [past, setPast] = useState(false);
  const [editing, setEditing] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const run = useTaskRun(topic);
  const [project, setProject] = useState(
    matchLocalProject(projects, topic.projectId)?.id ?? projects[0]?.id ?? '',
  );

  const queue = useRef(Promise.resolve());
  const save = useStableCallback(async (text: string) => {
    const pending = queue.current.catch(() => {}).then(() => onSave(text));
    queue.current = pending;
    await pending;
  });

  useEffect(() => {
    if (draft === undefined || draft === topic.docMarkdown) return;
    const timer = setTimeout(() => {
      void save(draft).catch((e) => setError(String(e).replace(/^Error:\s*/, '')));
    }, 700);
    return () => clearTimeout(timer);
  }, [draft, topic.docMarkdown, save]);

  const state = taskState(topic, detail, run.label);
  const sheetRef = useRef<SheetHandle>(null);
  const sheet = deliverySheet(detail);
  const action =
    state === '已交付' || state === '已结项'
      ? 'reopen'
      : state === '草稿'
        ? 'review'
        : state === '待验收'
          ? 'deliver'
          : state === '已拍板' || state === '待修改' || state === '没有完成' || state === '已停止'
            ? 'start'
            : 'decide';

  const act = async () => {
    setBusy(true);
    setError('');
    try {
      if (draft !== undefined && draft !== topic.docMarkdown) await save(draft);
      await onAction(action, project);
    } catch (e) {
      setError(String(e).replace(/^Error:\s*/, ''));
    }
    setBusy(false);
  };

  const back = () => {
    if (draft !== undefined) {
      void save(draft).catch((e) => setError(String(e).replace(/^Error:\s*/, '')));
    }
    onBack();
  };

  const decision = latestDecision(detail);
  const updatedAt = taskUpdatedAt(topic, detail);
  const receipt = detail?.entries
    .filter((entry) => entry.kind === 'fix_receipt')
    .sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt))[0];
  const delivery =
    receipt && state === '待验收'
      ? splitThreadSource(receipt.bodyMarkdown || receipt.summary || '')
      : null;

  const attachments = !!detail?.sources.length && (
    <section aria-label="附件" data-wb="attachments">
      {detail.sources.map((source) => {
        const url = `${base.replace(/\/$/, '')}/api/collab/topics/${encodeURIComponent(topic.id)}/sources/${encodeURIComponent(source.id)}/raw`;
        const pdf = source.mimeType === 'application/pdf';
        const Icon = pdf || source.mimeType.startsWith('text/') ? FileTextIcon : FileIcon;
        const file = (
          <span data-wb="file">
            <Icon size={15} />
            <span>{source.fileName}</span>
            {source.sizeBytes != null && <small>{fileSize(source.sizeBytes)}</small>}
          </span>
        );
        return (
          <figure key={source.id} data-wb="media">
            {source.mimeType.startsWith('video/') ? (
              <video src={url} controls preload="metadata" />
            ) : source.mimeType.startsWith('audio/') ? (
              <audio src={url} controls preload="metadata" />
            ) : source.mimeType.startsWith('image/') ? (
              <a href={url} target="_blank" rel="noreferrer">
                <img src={url} alt={source.caption || source.fileName} loading="lazy" />
              </a>
            ) : pdf ? (
              <details>
                <summary>{file}</summary>
                <iframe src={url} sandbox="allow-same-origin" aria-label={source.fileName} />
                <a href={url} download={source.fileName}>
                  下载原件
                </a>
              </details>
            ) : null}
            <figcaption>
              {!pdf && (
                <a href={url} download={source.fileName}>
                  {file}
                </a>
              )}
              {source.caption && <p>{source.caption}</p>}
            </figcaption>
          </figure>
        );
      })}
    </section>
  );

  const options = [
    { value: '', label: '请选择项目' },
    ...projects.map((p) => ({ value: p.id, label: p.name })),
  ];

  return (
    <section
      data-wb="focus"
      onScroll={(e) => {
        const title = heading.current;
        if (title) {
          setPast(
            title.getBoundingClientRect().bottom <=
              e.currentTarget.getBoundingClientRect().top + 56,
          );
        }
      }}
    >
      <header data-wb="focus-header">
        <div data-wb="back">
          <Button variant="ghost" onClick={back}>
            <ChevronLeftIcon size={16} />
            返回列表
          </Button>
          {outside > 0 && (
            <Button variant="link" size="sm" onClick={back}>
              外面 {outside} 条更新
            </Button>
          )}
        </div>
        <div data-wb="focus-title">
          <span data-wb="task-state" data-state={state}>
            {taskPresentation(topic, detail, null, undefined, detail?.loop).displayLabel}
          </span>
          {past && <strong>{topic.title}</strong>}
        </div>
        <div data-wb="primary-action">
          {action === 'start' && (
            <Select items={options} value={project} onValueChange={(value) => setProject(value ?? '')}>
              <SelectTrigger variant="ghost" data-wb="scope-trigger" aria-label="执行项目">
                <SelectValue />
              </SelectTrigger>
              <SelectPopup>
                {options.map((p) => (
                  <SelectItem key={p.value} value={p.value}>
                    {p.label}
                  </SelectItem>
                ))}
              </SelectPopup>
            </Select>
          )}
          {action === 'deliver' && !sheet.signed ? (
            <Button
              disabled={offline || (!!sheet.current && !sheet.canSign)}
              onClick={() => sheetRef.current?.openSignoff()}
            >
              {!sheet.current
                ? '登记交付候选'
                : sheet.formalReviewBlocked
                  ? '等待复核通过'
                  : sheet.signerBlocked
                    ? `待 ${topic.signerName || detail?.workSummary?.signerName || '指定签收人'} 签收`
                    : '确认通过'}
            </Button>
          ) : (
            <Button
              disabled={
                busy ||
                (action === 'deliver' && (offline || !!detail?.deliveryError)) ||
                !detail ||
                (action === 'start' && !project)
              }
              onClick={() => void act()}
            >
              {busy
                ? '处理中…'
                : {
                    review: '提交评审',
                    decide: '确认拍板',
                    start: '交给 AI 执行',
                    deliver: sheet.signed ? '结项' : '确认通过',
                    reopen: '重新打开',
                  }[action]}
            </Button>
          )}
        </div>
      </header>
      {error && (
        <div role="alert" data-wb="inline-alert">
          <p>{error}</p>
          {draft !== undefined && (
            <details>
              <summary>核对服务器当前结论</summary>
              <pre>{topic.docMarkdown}</pre>
              <Button
                variant="ghost"
                onClick={() => {
                  onRebase();
                  setEditing(true);
                  setError('');
                }}
              >
                保留草稿，继续合并
              </Button>
            </details>
          )}
        </div>
      )}
      <article data-wb="prose">
        <h1 ref={heading} tabIndex={-1}>
          {topic.title}
        </h1>
        <p data-wb="focus-meta">
          {topic.createdBy && <span>发起：{topic.createdBy}</span>}
          {topic.assigneeName && <span>执行：{topic.assigneeName}</span>}
          {topic.reviewerName && <span>复核：{topic.reviewerName}</span>}
          {topic.signerName && <span>签收：{topic.signerName}</span>}
          {decision?.authorName && <span>拍板：{decision.authorName}</span>}
          <time dateTime={updatedAt}>{relativeTime(now, updatedAt)}</time>
        </p>

        {detail?.loop && (() => {
          const runRound = detail.latestRun?.round ?? 0;
          const loopRound = detail.loop.round ?? 0;
          const effectiveLoopStatus =
            detail.latestRun &&
            runRound >= loopRound &&
            ['failed', 'cancelled', 'done'].includes(detail.latestRun.status || '')
              ? detail.latestRun.status
              : detail.loop.status;
          const phaseText =
            ({
              queued: '排队中',
              running: '运行中',
              verifying: '验证中',
              waiting_human: '等待答复',
              failed: '执行失败',
              done: '已完成',
              cancelled: '已取消',
            } as Record<string, string>)[effectiveLoopStatus || ''] ?? effectiveLoopStatus;
          return (
            <p data-wb="session">
              <BotIcon size={16} />
              <RunProgress phase={phaseText} />
              <span>
                后台执行 · {detail.loop.tool} · 第 {detail.loop.attempt}/{detail.loop.maxAttempts} 轮
              </span>
            </p>
          );
        })()}
        <section data-wb="conclusion">
          <div data-wb="conclusion-heading">
            <h2>
              {action === 'decide' ? '待拍板的结论' : state === '草稿' ? '结论草稿' : '当前结论'}
            </h2>
            <Button
              size="sm"
              variant="ghost"
              onClick={() => {
                if (editing && draft !== undefined) {
                  void save(draft).catch((e) => setError(String(e).replace(/^Error:\s*/, '')));
                }
                setEditing(!editing);
              }}
            >
              {editing ? '完成' : '编辑'}
            </Button>
          </div>
          {editing ? (
            <textarea
              data-wb="conclusion-editor"
              aria-label="当前结论"
              value={draft ?? topic.docMarkdown}
              rows={8}
              onChange={(e) => onDraft(e.target.value)}
            />
          ) : (
            <ChatMarkdown text={(draft ?? topic.docMarkdown) || '暂无结论'} />
          )}
          {delivery && receipt && (
            <section data-wb="delivery">
              <header>
                <ClipboardCheckIcon size={16} />
                <strong>交付回执</strong>
                <small>
                  {receipt.authorName} · {relativeTime(now, receipt.createdAt)}
                </small>
              </header>
              <ChatMarkdown text={delivery.conclusion} />
              {attachments && (
                <details data-wb="verify-files">
                  <summary>
                    <ChevronRightIcon size={14} />
                    核对事项附件 · {detail?.sources.length}
                  </summary>
                  {attachments}
                </details>
              )}
            </section>
          )}
          {action === 'decide' && (
            <p data-wb="next-step">
              <BotIcon size={15} />
              拍板后可选择项目，交给 AI 执行
            </p>
          )}
        </section>
        {detail && (
          <DeliverySheetPanel
            ref={sheetRef}
            base={base}
            detail={detail}
            offline={offline}
            onChanged={onRefresh}
            defaultOpen={
              !!sheet.current && !sheet.signed && (state === '待验收' || state === '有分歧' || sheet.formalReviewBlocked)
            }
          />
        )}
        <EvidenceTrail entries={detail?.entries ?? []} />
        {!detail && (
          <div role="status" data-wb="skeleton" aria-label="正在读取讨论与附件">
            <span />
            <span />
          </div>
        )}
        {!delivery && attachments}
        {detail && (
          <details data-wb="discussion" open={!delivery}>
            <summary>
              <ChevronRightIcon size={16} />
              讨论 · {detail.entries.length}
            </summary>
            {detail.entries.map((entry) => (
              <section
                key={entry.id}
                id={`entry-${entry.id}`}
                tabIndex={-1}
                data-wb="entry"
                data-receipt={entry.kind === 'fix_receipt'}
              >
                <Avatar name={entry.authorName || '团队'} />
                <div>
                  <header>
                    <strong>{entry.authorName}</strong>
                    {entry.stance && <Stance stance={entry.stance} />}
                    {entry.kind === 'fix_receipt' && (
                      <span data-wb="task-state" data-state="已交付">
                        {state === '有分歧' ? '交付回执 · 仍有分歧' : '交付回执'}
                      </span>
                    )}
                    <Tooltip>
                      <TooltipTrigger render={<time dateTime={entry.createdAt} />}>
                        {relativeTime(now, entry.createdAt)}
                      </TooltipTrigger>
                      <TooltipPopup>
                        {new Date(entry.createdAt).toLocaleString('zh-CN')}
                      </TooltipPopup>
                    </Tooltip>
                  </header>
                  <ChatMarkdown
                    text={splitThreadSource(entry.bodyMarkdown || entry.summary || '').conclusion}
                  />
                  {entry.sessionTranscript && (
                    <details>
                      <summary>展开对话过程</summary>
                      <pre>{entry.sessionTranscript}</pre>
                    </details>
                  )}
                </div>
              </section>
            ))}
          </details>
        )}
      </article>
    </section>
  );
}
