import { useCallback, useEffect, useRef, useState } from 'react';
import {
  BotIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  ClipboardCheckIcon,
  FileIcon,
  FileTextIcon,
} from 'lucide-react';
import {
  clearCanvasDetailDraft,
  loadCanvasDetailDraft,
  saveCanvasDetailDraft,
} from '../../lib/inAppEntry';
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
import { randomUUID, useStableCallback } from '../adapters/utils';
import {
  webuddyCompanionApi as api,
  type CollabBlockingQuestion,
  type CollabTopic,
  type CollabTopicDetail,
} from '../client';
import { displayName, matchLocalProject } from '../state/canvas';
import { splitThreadSource } from '../state/chatShare';
import { deliverySheet } from '../state/deliverySheet';
import {
  buildConfirmReviewDeliveryPayload,
  buildNormalQuestionReplyPayload,
  evaluateAmbiguousReviewConfirm,
  executeQuestionActionOnce,
  extractReviewConfirmContext,
  findRejectedReviewConfirmDraft,
  formatReviewConfirmErrorMessage,
  isReviewConfirmStaleError,
} from '../state/reviewConfirm';
import {
  shouldShowConfirmDecision,
  shouldShowLocalStart,
  type ViewerIdentity,
} from '../state/studioFocusHelpers';
import { taskPresentation } from '../state/taskPresentation';
import { taskState } from '../state/taskState';
import { resolveRetryDevice, type DispatchDeviceCandidate } from '../state/unifiedTakeover';
import type { LiveWorkspaceMonitor } from '../state/useStudioCanvas';
import { CandidateAcceptanceCard } from './CandidateAcceptanceCard';
import { fileSize } from './CommandComposer';
import { DeliverySheetPanel, type SheetHandle } from './DeliverySheetPanel';
import { EvidenceTrail, Stance } from './EvidenceTrail';
import { ReviewConfirmSnapshotPanel } from './ReviewConfirmSnapshotPanel';
import { RunProgress, useTaskRun } from './RunProgress';
import { Avatar, latestDecision, relativeTime, taskUpdatedAt, useRelativeClock } from './TaskBoard';
import { TaskOutcomeCard } from './TaskOutcomeCard';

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
  devices,
  currentDevice,
  onSelectDevice,
  onNotify,
  currentUser,
  wsMonitor,
  onFreezeWorkspace,
  onOpenWorkspaceTerminal,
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
    device?: DispatchDeviceCandidate,
  ) => Promise<void>;
  offline: boolean;
  onRefresh: () => Promise<unknown>;
  onBack: () => void;
  outside: number;
  projects: Array<{ id: string; name: string; projectId: string; environmentId: string }>;
  devices?: DispatchDeviceCandidate[];
  currentDevice?: DispatchDeviceCandidate;
  onSelectDevice?: (deviceId: string) => void;
  onNotify?: (message: string) => void;
  currentUser?: ViewerIdentity | null;
  wsMonitor?: LiveWorkspaceMonitor;
  onFreezeWorkspace?: (worktreePath?: string) => Promise<unknown>;
  onOpenWorkspaceTerminal?: (worktreeId?: string, sessionId?: string) => void;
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
  const [notice, setNotice] = useState('');
  const [previewOpen, setPreviewOpen] = useState(false);
  const [prStatusRevision, setPrStatusRevision] = useState(0);
  const [fetchedUser, setFetchedUser] = useState<ViewerIdentity | null>(null);
  const initialDraft = loadCanvasDetailDraft(topic.id);
  const [feedbackOpen, setFeedbackOpen] = useState(initialDraft.editing);
  const [feedbackText, setFeedbackText] = useState(initialDraft.loopFeedback);
  const [replyDrafts, setReplyDrafts] = useState<Record<string, string>>(initialDraft.replyDrafts);

  const run = useTaskRun(topic);
  const [project, setProject] = useState(
    matchLocalProject(projects, topic.projectId)?.id ?? projects[0]?.id ?? '',
  );
  const [retryDeviceOverride, setRetryDeviceOverride] = useState<string | null>(null);

  useEffect(() => {
    const restored = loadCanvasDetailDraft(topic.id);
    setFeedbackOpen(restored.editing);
    setFeedbackText(restored.loopFeedback);
    setReplyDrafts(restored.replyDrafts);
    setRetryDeviceOverride(null);
  }, [topic.id]);

  // Resolve logged-in viewer identity if neither prop nor deliverySheet provides it yet.
  useEffect(() => {
    if (currentUser?.id || detail?.deliverySheet?.viewerUserId || !base || offline) return;
    let cancelled = false;
    void api
      .fetchRemote(base)
      .then((res) => {
        if (!cancelled && res?.user) setFetchedUser(res.user);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [base, offline, currentUser?.id, detail?.deliverySheet?.viewerUserId]);

  const effectiveUser = currentUser ?? fetchedUser;

  const noticeTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const notify = useCallback(
    (msg: string) => {
      setNotice(msg);
      onNotify?.(msg);
      if (noticeTimer.current) clearTimeout(noticeTimer.current);
      noticeTimer.current = setTimeout(() => setNotice(''), 5000);
    },
    [onNotify],
  );
  useEffect(() => {
    return () => {
      if (noticeTimer.current) clearTimeout(noticeTimer.current);
    };
  }, []);

  const setFeedbackOpenPersisted = (next: boolean) => {
    setFeedbackOpen(next);
    saveCanvasDetailDraft(topic.id, { editing: next });
  };
  const setFeedbackTextPersisted = (next: string) => {
    setFeedbackText(next);
    saveCanvasDetailDraft(topic.id, { loopFeedback: next });
  };
  const updateReplyDraftsPersisted = (
    updater: (old: Record<string, string>) => Record<string, string>,
  ) => {
    setReplyDrafts((old) => {
      const next = updater(old);
      saveCanvasDetailDraft(topic.id, { replyDrafts: next });
      return next;
    });
  };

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
  const presentation = taskPresentation(topic, detail, null, undefined, detail?.loop);
  const sheetRef = useRef<SheetHandle>(null);
  const sheet = deliverySheet(detail);
  const candidate = sheet.current;
  const hasCandidate = Boolean(candidate || (detail?.deliverySheet?.candidates?.length ?? 0) > 0);
  const showConfirmDecision = Boolean(detail) && shouldShowConfirmDecision(topic, detail);
  const canStartLocally = shouldShowLocalStart({
    topic,
    detail,
    currentUser: effectiveUser,
  });

  const action: 'review' | 'decide' | 'start' | 'deliver' | 'reopen' | null =
    topic.status === 'resolved' || state === '已交付' || state === '已结项'
      ? 'reopen'
      : sheet.signed
        ? 'deliver'
        : candidate
          ? 'deliver'
          : state === '草稿'
            ? 'review'
            : showConfirmDecision
              ? 'decide'
              : (state === '已拍板' || state === '待修改' || state === '没有完成' || state === '已停止') &&
                  !hasCandidate &&
                  canStartLocally &&
                  ![
                    '正在做',
                    '等待执行端',
                    '执行环境受阻',
                    '需要你回答',
                    '待复核',
                    '等你确认',
                  ].includes(presentation.label)
                ? 'start'
                : null;

  const isRetryState = state === '没有完成' || state === '已停止';
  const retryDevice =
    devices && devices.length > 0 && currentDevice
      ? resolveRetryDevice(topic, detail, devices, currentDevice, retryDeviceOverride)
      : currentDevice;

  const act = async () => {
    if (!action) return;
    setBusy(true);
    setError('');
    try {
      if (draft !== undefined && draft !== topic.docMarkdown) await save(draft);
      await onAction(action, project, action === 'start' ? retryDevice : undefined);
      if (action === 'deliver' || action === 'reopen') {
        setPrStatusRevision((n) => n + 1);
      }
    } catch (e) {
      setError(String(e).replace(/^Error:\s*/, ''));
    }
    setBusy(false);
  };

  const handleSheetChanged = useCallback(async () => {
    const res = await onRefresh();
    setPrStatusRevision((n) => n + 1);
    return res;
  }, [onRefresh]);

  const handleSignoffSuccess = useCallback(() => {
    setPrStatusRevision((n) => n + 1);
  }, []);

  const submitFeedback = async () => {
    const trimmed = feedbackText.trim();
    if (!trimmed || busy || offline) return;
    setBusy(true);
    setError('');
    try {
      try {
        const res = await api.followUpCollabTopic(base, topic.id, {
          feedback: trimmed,
          ...(candidate ? { candidateId: candidate.id, parentEntryId: candidate.id } : {}),
          requestId: randomUUID(),
        });
        void api.pollCollabCommands(base).catch(() => {});
        await onRefresh();
        setPrStatusRevision((n) => n + 1);
        const targetName =
          res.targetDeviceName || displayName(topic.executorDeviceName || '') || '执行设备';
        notify(
          res.deliveryState === 'pending_next_round' || res.pendingNextRound
            ? res.message || '这条意见已保存。当前一轮已开始，签收人可将它加入下一轮或选择忽略。'
            : res.deliveryState === 'waiting_rule_fix'
              ? res.message || '修改要求已保存，等待规则精简'
              : res.deliveryState === 'unassigned'
                ? '修改已保存并加入待处理队列，待执行设备领取或手动启动'
                : res.deviceOnline
                  ? `修改已保存，正在送达 ${targetName}（等待接收）`
                  : `修改已保存。${targetName}恢复后继续，无需再次提交`,
        );
      } catch (err) {
        const httpErr = err as { routeMissing?: boolean };
        if (!httpErr?.routeMissing) throw err;
        await api.createCollabEntry(base, topic.id, {
          kind: 'comment',
          bodyMarkdown: trimmed,
          summary: '验收意见',
        });
        await onRefresh();
        notify('验收意见已保存到讨论记录');
      }
      setFeedbackOpenPersisted(false);
      setFeedbackTextPersisted('');
      clearCanvasDetailDraft(topic.id);
    } catch (e) {
      setError(String(e).replace(/^Error:\s*/, ''));
    } finally {
      setBusy(false);
    }
  };

  const inFlightQuestionsRef = useRef(new Set<string>());
  const hydratedRejectedConfirmRef = useRef(new Set<string>());
  const [confirmErrors, setConfirmErrors] = useState<Record<string, string>>({});
  const [questionBusyId, setQuestionBusyId] = useState('');

  const reviewConfirmCtx = extractReviewConfirmContext(topic, detail);

  useEffect(() => {
    const qs = detail?.questions || [];
    const cmds = detail?.commands || [];
    for (const q of qs) {
      const rej = findRejectedReviewConfirmDraft(q, cmds);
      if (!rej) continue;
      const key = `${topic.id}:${rej.commandId}`;
      if (hydratedRejectedConfirmRef.current.has(key)) continue;
      hydratedRejectedConfirmRef.current.add(key);
      if (rej.text) {
        updateReplyDraftsPersisted((old) =>
          (old[q.questionId] || '').trim() ? old : { ...old, [q.questionId]: rej.text },
        );
      }
      setConfirmErrors((old) => ({
        ...old,
        [q.questionId]: `旧审查确认已被执行端拒绝：${rej.reason || '工作区或审查快照已发生变化'}。原快照已作废且未生成交付候选，已为你恢复刚才输入的说明，可修改后点击「答复并继续」重新执行审查。`,
      }));
    }
  }, [topic.id, detail?.questions, detail?.commands]);

  const submitQuestionReply = async (q: CollabBlockingQuestion) => {
    const payload = buildNormalQuestionReplyPayload(replyDrafts[q.questionId] ?? '', randomUUID());
    if (!payload || busy || offline) return;
    const key = `${topic.id}:${q.questionId}`;
    await executeQuestionActionOnce(inFlightQuestionsRef.current, key, async () => {
      setBusy(true);
      setQuestionBusyId(q.questionId);
      setError('');
      setConfirmErrors((old) => {
        if (!old[q.questionId]) return old;
        const next = { ...old };
        delete next[q.questionId];
        return next;
      });
      try {
        const res = await api.replyCollabQuestion(base, topic.id, q.questionId, payload);
        updateReplyDraftsPersisted((old) => {
          const next = { ...old };
          delete next[q.questionId];
          return next;
        });
        void api.pollCollabCommands(base).catch(() => {});
        await onRefresh();
        notify(
          res.deviceOnline ? '已答复，等待执行端接收' : '已答复。执行设备恢复后将继续，无需重复提交',
        );
      } catch (e) {
        setError(String(e).replace(/^Error:\s*/, ''));
      } finally {
        setBusy(false);
        setQuestionBusyId('');
      }
    });
  };

  const confirmAmbiguousReview = async (q: CollabBlockingQuestion) => {
    const payload = buildConfirmReviewDeliveryPayload(
      q,
      reviewConfirmCtx,
      replyDrafts[q.questionId] ?? '',
      randomUUID(),
    );
    if (!payload || busy || offline) {
      const check = evaluateAmbiguousReviewConfirm(q, reviewConfirmCtx);
      if (check.isAmbiguousReview && !check.eligible && check.staleReason) {
        setConfirmErrors((old) => ({ ...old, [q.questionId]: check.staleReason }));
      }
      return;
    }
    const key = `${topic.id}:${q.questionId}`;
    await executeQuestionActionOnce(inFlightQuestionsRef.current, key, async () => {
      setBusy(true);
      setQuestionBusyId(q.questionId);
      setError('');
      setConfirmErrors((old) => {
        if (!old[q.questionId]) return old;
        const next = { ...old };
        delete next[q.questionId];
        return next;
      });
      try {
        const res = await api.replyCollabQuestion(base, topic.id, q.questionId, payload);
        updateReplyDraftsPersisted((old) => {
          const next = { ...old };
          delete next[q.questionId];
          return next;
        });
        void api.pollCollabCommands(base).catch(() => {});
        await onRefresh();
        notify(
          res.deviceOnline
            ? '已提交人工审查确认，等待执行端核验快照并交付'
            : '已保存人工审查确认；执行设备恢复后将核验快照一致性再交付',
        );
      } catch (e) {
        const msg = formatReviewConfirmErrorMessage(e);
        setConfirmErrors((old) => ({ ...old, [q.questionId]: msg }));
        if (isReviewConfirmStaleError(e)) {
          await onRefresh().catch(() => {});
        }
      } finally {
        setBusy(false);
        setQuestionBusyId('');
      }
    });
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
        const url = source.downloadUrl || `${base.replace(/\/$/, '')}/api/v1/work-items/${encodeURIComponent(topic.id)}/artifact-preview?path=${encodeURIComponent(source.repoRelativePath || source.fileName)}`;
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

  const questions = [...presentation.openQuestions, ...presentation.repliedQuestions];

  return (
    <section
      data-wb="focus"
      data-preview-open={previewOpen ? 'true' : undefined}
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
            {presentation.displayLabel}
          </span>
          {past && <strong>{topic.title}</strong>}
        </div>
        <div data-wb="primary-action">
          {action === 'start' && (
            <>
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
              {devices && devices.length > 0 && retryDevice && (
                <select
                  aria-label="选择重试执行 Agent"
                  data-wb="field"
                  value={retryDevice.id}
                  onChange={(e) => {
                    const nextId = e.target.value;
                    setRetryDeviceOverride(nextId);
                    onSelectDevice?.(nextId);
                  }}
                >
                  {devices.map((d) => (
                    <option key={d.id} value={d.id} disabled={d.status === 'offline'}>
                      {d.label}
                      {d.status === 'offline' ? ' · 离线' : ''}
                    </option>
                  ))}
                </select>
              )}
            </>
          )}
          {action === 'deliver' && !sheet.signed ? (
            <Button
              disabled={
                offline ||
                (!!candidate &&
                  !sheet.canSign &&
                  !sheet.formalReviewBlocked &&
                  (sheet.returned || sheet.signerBlocked))
              }
              onClick={() =>
                sheet.formalReviewBlocked
                  ? sheetRef.current?.openDelivery()
                  : sheetRef.current?.openSignoff()
              }
            >
              {!candidate
                ? '登记交付候选'
                : sheet.returned
                  ? '已退回，等待新版本'
                  : sheet.formalReviewBlocked
                    ? `待 ${topic.reviewerName || '复核人'} 复核`
                    : sheet.signerBlocked
                      ? `待 ${topic.signerName || detail?.workSummary?.signerName || '指定签收人'} 签收`
                      : sheet.canSign
                        ? '确认通过'
                        : '查看交付单'}
            </Button>
          ) : action ? (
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
                    start:
                      isRetryState && retryDevice
                        ? `用 ${retryDevice.label} 重新开始`
                        : '交给 AI 执行',
                    deliver: sheet.signed ? '结项' : '确认通过',
                    reopen: '重新打开',
                  }[action]}
            </Button>
          ) : null}
        </div>
      </header>
      {wsMonitor && (!hasCandidate || sheet.returned) && topic.status !== 'resolved' && (
        <div
          data-wb="focus-live-ws-monitor"
          className="mx-auto mt-3 flex w-[min(100%-32px,860px)] flex-wrap items-center justify-between gap-2 rounded-lg border border-emerald-500/35 bg-emerald-500/10 px-3.5 py-2.5 text-[12.5px] text-emerald-900 dark:text-emerald-100"
        >
          <div className="min-w-0">
            <div className="font-semibold text-emerald-700 dark:text-emerald-300">
              ● 实时施工监测：{wsMonitor.ownerName || '本机'} · {wsMonitor.toolId || 'CLI'}
              {wsMonitor.branch ? `（${wsMonitor.branch}）` : ''} ·{' '}
              {wsMonitor.dirtySummary || (wsMonitor.dirty ? '有未提交改动' : '施工中')}
            </div>
            {(wsMonitor.modifiedFiles?.length ?? 0) > 0 && (
              <div className="mt-0.5 font-mono text-[11.5px] opacity-85">
                {wsMonitor.modifiedFiles!.slice(0, 6).join('、')}
                {wsMonitor.modifiedFiles!.length > 6
                  ? ` 等 ${wsMonitor.modifiedFiles!.length} 个文件`
                  : ''}
              </div>
            )}
          </div>
          <div className="flex flex-wrap gap-2">
            {wsMonitor.localAvailable !== false &&
              wsMonitor.worktreePath &&
              wsMonitor.dirty &&
              onFreezeWorkspace && (
                <button
                  type="button"
                  data-wb="focus-ws-freeze-btn"
                  disabled={busy || offline}
                  onClick={() => void onFreezeWorkspace(wsMonitor.worktreePath)}
                  className="rounded border border-emerald-600 bg-emerald-600 px-3 py-1.5 text-[12px] font-medium text-white hover:bg-emerald-700 disabled:opacity-50"
                >
                  ↑ 一键封版并提交候选版
                </button>
              )}
            {wsMonitor.localAvailable !== false && wsMonitor.worktreeId && onOpenWorkspaceTerminal && (
              <button
                type="button"
                data-wb="focus-ws-terminal-btn"
                onClick={() => onOpenWorkspaceTerminal(wsMonitor.worktreeId)}
                className="rounded border border-emerald-500/40 bg-white/80 px-2.5 py-1.5 text-[12px] font-medium text-emerald-800 hover:bg-white dark:bg-black/25 dark:text-emerald-200"
              >
                {'>_'} 查看本地终端
              </button>
            )}
          </div>
        </div>
      )}
      {notice && (
        <div role="status" data-wb="focus-notice">
          {notice}
        </div>
      )}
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

        {questions.map((q) => {
          const replied = q.status === 'replied';
          const qDraft = replyDrafts[q.questionId] ?? '';
          const confirmEval = evaluateAmbiguousReviewConfirm(q, reviewConfirmCtx);
          const qBusy = busy || questionBusyId === q.questionId;
          return (
            <div key={q.questionId} data-wb="blocking-question">
              <strong>
                {replied
                  ? '已答复 · 等待执行端接收'
                  : detail?.workSummary?.forMe === false && q.assignee
                    ? `等待 ${displayName(q.assignee)} 决定`
                    : '需要你决定'}
                {q.round ? ` · 第 ${q.round} 轮` : ''}
                {q.assignee ? ` · 负责确认：${displayName(q.assignee)}` : ''}
              </strong>
              <p>{q.prompt}</p>
              {q.impact && <small>影响：{q.impact}</small>}
              {replied ? (
                <small>
                  已提交答复：{q.reply || ''}（执行设备确认接收后才会恢复为「正在做」）
                </small>
              ) : (
                <>
                  {(q.options?.length ?? 0) > 0 && (
                    <div data-wb="question-options">
                      {q.options!.map((opt) => (
                        <button
                          key={opt}
                          type="button"
                          onClick={() =>
                            updateReplyDraftsPersisted((old) => ({ ...old, [q.questionId]: opt }))
                          }
                        >
                          {opt}
                        </button>
                      ))}
                    </div>
                  )}
                  {!confirmEval.isAmbiguousReview && confirmErrors[q.questionId] && (
                    <div role="alert" data-wb="review-confirm-error">
                      <p>{confirmErrors[q.questionId]}</p>
                    </div>
                  )}
                  <form
                    data-wb="session-input"
                    onSubmit={(e) => {
                      e.preventDefault();
                      if (qDraft.trim()) void submitQuestionReply(q);
                    }}
                  >
                    <textarea
                      aria-label={`答复 ${q.prompt}`}
                      placeholder={
                        confirmEval.isAmbiguousReview
                          ? '输入普通答复（重跑审查），或填写人工核对说明后再显式点击下方「确认当前快照并交付」'
                          : '输入决定（仅用于本次任务，不会自动升级为全员规则）'
                      }
                      rows={2}
                      value={qDraft}
                      onChange={(e) =>
                        updateReplyDraftsPersisted((old) => ({
                          ...old,
                          [q.questionId]: e.target.value,
                        }))
                      }
                    />
                    <button type="submit" disabled={qBusy || offline || !qDraft.trim()}>
                      答复并继续
                    </button>
                  </form>
                  <ReviewConfirmSnapshotPanel
                    evalState={confirmEval}
                    busy={qBusy}
                    offline={offline}
                    draft={qDraft}
                    error={confirmErrors[q.questionId]}
                    onConfirm={() => void confirmAmbiguousReview(q)}
                    onRefresh={() => {
                      setConfirmErrors((old) => {
                        if (!old[q.questionId]) return old;
                        const next = { ...old };
                        delete next[q.questionId];
                        return next;
                      });
                      void onRefresh();
                    }}
                  />
                </>
              )}
            </div>
          );
        })}

        {candidate && (
          <div data-wb="focus-acceptance">
            <CandidateAcceptanceCard
              base={base}
              topic={topic}
              detail={detail}
              candidate={candidate}
              outcomeSummary={presentation.outcome?.summary}
              signed={sheet.signed}
              canSign={sheet.canSign}
              returned={sheet.returned}
              disabled={offline}
              busy={busy}
              prStatusRevision={prStatusRevision}
              onGiveFeedback={() => setFeedbackOpenPersisted(true)}
              onOpenSignoff={() =>
                sheet.canSign
                  ? sheetRef.current?.openSignoff()
                  : sheetRef.current?.openDelivery()
              }
              onRefreshTopic={handleSheetChanged}
              onNotify={notify}
              onPreviewOpenChange={setPreviewOpen}
            />
            {feedbackOpen && (
              <form
                data-wb="session-input"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submitFeedback();
                }}
              >
                <textarea
                  aria-label="补充验收意见"
                  placeholder="写下你的修改意见或验收反馈…"
                  rows={2}
                  value={feedbackText}
                  onChange={(e) => setFeedbackTextPersisted(e.target.value)}
                />
                <button type="submit" disabled={busy || offline || !feedbackText.trim()}>
                  {busy ? '提交中…' : '提交意见'}
                </button>
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => setFeedbackOpenPersisted(false)}
                >
                  收起
                </button>
              </form>
            )}
            {presentation.outcome && (
              <details data-wb="dev-details">
                <summary>研发明细（变更文件、冻结版本与验证日志）</summary>
                <TaskOutcomeCard
                  key={presentation.outcome.eventId}
                  outcome={presentation.outcome}
                  base={base}
                  variant="detail"
                />
              </details>
            )}
            {((candidate.appliedRules?.length ?? 0) > 0 || (detail?.rules?.length ?? 0) > 0) && (
              <details data-wb="rules-details">
                <summary>
                  已应用{' '}
                  {(candidate.appliedRules?.length ? candidate.appliedRules : detail!.rules!).length}{' '}
                  条已批准规则（点击展开来源）
                </summary>
                <ul>
                  {(candidate.appliedRules?.length ? candidate.appliedRules : detail!.rules!).map(
                    (r) => (
                      <li key={`${r.id}@${r.version}`}>
                        <code>
                          {r.id}@v{r.version || 1}
                        </code>{' '}
                        {r.title}
                        {r.approvedBy ? ` · 审批人：${displayName(r.approvedBy)}` : ''}
                      </li>
                    ),
                  )}
                </ul>
              </details>
            )}
          </div>
        )}

        <section data-wb="conclusion">
          <div data-wb="conclusion-heading">
            <h2>
              {showConfirmDecision ? '待拍板的结论' : state === '草稿' ? '结论草稿' : '当前结论'}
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
          {showConfirmDecision && (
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
            onChanged={handleSheetChanged}
            onSignoffSuccess={handleSignoffSuccess}
            defaultOpen={
              !!sheet.current &&
              !sheet.signed &&
              (state === '待验收' ||
                state === '有分歧' ||
                sheet.formalReviewBlocked ||
                presentation.label === '待复核' ||
                presentation.label === '等你确认')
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
