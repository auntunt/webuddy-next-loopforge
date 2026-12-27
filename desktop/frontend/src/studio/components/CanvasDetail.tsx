import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type MouseEvent,
  type ReactNode,
} from 'react';
import { SquareTerminalIcon, XIcon } from 'lucide-react';
import {
  clearCanvasDetailDraft,
  loadCanvasDetailDraft,
  saveCanvasDetailDraft,
} from '../../lib/inAppEntry';
import { randomUUID } from '../adapters/utils';
import {
  buildCancelLoopGuardFromState,
  webuddyCompanionApi as api,
  type CollabBlockingQuestion,
  type CollabLoopState,
  type CollabTopic,
} from '../client';
import { displayName, hasOnlyLocalOnlyWorktrees, metadata } from '../state/canvas';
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
import { shouldShowLocalStart } from '../state/studioFocusHelpers';
import { isLoopSupersededByDelivery, taskPresentation } from '../state/taskPresentation';
import { taskRun } from '../state/taskRun';
import { resolveRetryDevice } from '../state/unifiedTakeover';
import type { Studio } from '../state/useStudioCanvas';
import { AgentPill } from './AgentSwitch';
import { CandidateAcceptanceCard } from './CandidateAcceptanceCard';
import { fileSize } from './CommandComposer';
import { DeliverySheetPanel } from './DeliverySheetPanel';
import { Stance } from './EvidenceTrail';
import { ReviewConfirmSnapshotPanel } from './ReviewConfirmSnapshotPanel';
import { TaskOutcomeCard } from './TaskOutcomeCard';

function toolDisplayName(toolId: string): string {
  const k = (toolId || '').toLowerCase();
  if (k === 'claude') return 'Claude Code';
  if (k === 'codex') return 'Codex';
  if (k === 'gemini') return 'Gemini CLI';
  if (k === 'kimi') return 'Kimi CLI';
  if (k === 'cursor-agent') return 'Cursor CLI';
  if (k === 'opencode') return 'OpenCode';
  return toolId || 'AI CLI';
}

function Preview({
  name,
  type,
  url,
  file,
}: {
  name: string;
  type: string;
  url?: string;
  file?: File;
}) {
  const bind = (
    node: HTMLImageElement | HTMLMediaElement | HTMLIFrameElement | HTMLAnchorElement | null,
  ) => {
    if (!file || !node) return;
    const src = URL.createObjectURL(file);
    if (node instanceof HTMLAnchorElement) node.href = src;
    else node.src = src;
    return () => URL.revokeObjectURL(src);
  };
  return (
    <div data-wb="preview">
      {type.startsWith('image') ? (
        <img ref={bind} src={url} alt={name} />
      ) : type.startsWith('video') ? (
        <video controls preload="metadata" ref={bind} src={url} />
      ) : type.startsWith('audio') ? (
        <audio controls ref={bind} src={url} />
      ) : type.includes('pdf') || /\.pdf$/i.test(name) ? (
        <iframe aria-label={name} ref={bind} sandbox="allow-same-origin" src={url} />
      ) : null}
      <a ref={bind} href={url} download={name}>
        {name}
        {file && ' · ' + fileSize(file.size)} ↗
      </a>
    </div>
  );
}

export function menuPoint(event: MouseEvent) {
  event.preventDefault();
  const rect = event.currentTarget.getBoundingClientRect();
  return event.type === 'contextmenu'
    ? { x: event.clientX, y: event.clientY }
    : { x: rect.left, y: rect.bottom + 4 };
}

export function CanvasMenu({
  point,
  close,
  children,
}: {
  point: { x: number; y: number };
  close: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const menu = ref.current;
    if (!menu) return;
    try {
      menu.showPopover();
    } catch {
      // fallback if popover unsupported
    }
    menu.style.left =
      Math.max(4, Math.min(point.x, window.innerWidth - menu.offsetWidth - 6)) + 'px';
    menu.style.top =
      Math.max(4, Math.min(point.y, window.innerHeight - menu.offsetHeight - 6)) + 'px';
    const hide = () => {
      try {
        menu.hidePopover();
      } catch {
        close();
      }
    };
    window.addEventListener('wheel', hide, true);
    return () => window.removeEventListener('wheel', hide, true);
  }, [point, close]);

  return (
    <div
      data-wb="context-menu"
      ref={ref}
      popover="auto"
      onToggle={(e) => {
        if ((e as unknown as { newState?: string }).newState === 'closed') close();
      }}
      onClick={close}
    >
      {children}
    </div>
  );
}

export function DeleteTopic({
  s,
  topic,
  board = false,
}: {
  s: Studio;
  topic: CollabTopic;
  board?: boolean;
}) {
  const label = board ? '删除画板' : '删除任务';
  return (
    <button
      type="button"
      data-wb="delete-topic"
      disabled={s.busy}
      onClick={() => {
        const scope = s.local[topic.id] ? '本地' : '团队共享';
        const warning = taskRun(topic)
          ? '不会停止独立线程，也不会删除本地 Git 目录。'
          : '不会删除本地 Git 目录。';
        if (
          window.confirm(
            `确认删除${scope}${board ? '画板及对应事项' : '事项'}「${topic.title}」？\n${warning}`,
          )
        ) {
          void s.perform(() => s.remove(topic));
        }
      }}
    >
      {label}
    </button>
  );
}

function TeamChat({
  s,
  topic,
  onStarted,
}: {
  s: Studio;
  topic: CollabTopic;
  onStarted: () => void;
}) {
  const [text, setText] = useState(() => loadCanvasDetailDraft(topic.id).teamChatText);
  const [target, setTarget] = useState('');
  const messages = useRef<HTMLDivElement>(null);
  const [error, setError] = useState('');
  const detail = s.details[topic.id];
  const rawEntries = [...(detail?.entries ?? [])].sort(
    (a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt),
  );
  const isSystemDispatchNote = (e: (typeof rawEntries)[number]) =>
    e.kind === 'ai_session' &&
    e.agentName === 'Webuddy Studio' &&
    /^(已发起第\s*\d+\s*轮执行派发|本机执行器\s+.+已开始)/.test((e.bodyMarkdown || '').trim());
  const entries = rawEntries.reduce<Array<(typeof rawEntries)[number] & { _repeatCount?: number }>>(
    (acc, cur) => {
      const prev = acc[acc.length - 1];
      if (
        prev &&
        isSystemDispatchNote(prev) &&
        isSystemDispatchNote(cur) &&
        (prev.bodyMarkdown || '').trim() === (cur.bodyMarkdown || '').trim()
      ) {
        acc[acc.length - 1] = { ...cur, _repeatCount: (prev._repeatCount ?? 1) + 1 };
        return acc;
      }
      acc.push(cur);
      return acc;
    },
    [],
  );

  useEffect(() => {
    setText(loadCanvasDetailDraft(topic.id).teamChatText);
  }, [topic.id]);

  const updateChatText = (next: string) => {
    setText(next);
    saveCanvasDetailDraft(topic.id, { teamChatText: next });
  };

  const send = () => {
    const message = text.trim();
    if (!message || s.busy) return;
    if (target) {
      const dest = s.devices.find((d) => d.id === target);
      if (!dest || dest.status === 'offline') {
        setError('所选 AI 当前离线或不可用，请重新选择。');
        return;
      }
    }
    setError('');
    void s.perform(async () => {
      try {
        if (target) {
          if ((await s.dispatch(topic, target, false, message)) === 'started') onStarted();
        } else await s.entry(topic, message);
        updateChatText('');
        requestAnimationFrame(() => {
          if (messages.current) messages.current.scrollTop = messages.current.scrollHeight;
        });
      } catch (e) {
        setError(e instanceof Error ? e.message : String(e));
      }
    });
  };

  return (
    <div data-wb="team-chat">
      <div ref={messages} data-wb="messages">
        <article data-wb="bubble" data-original="">
          <small>{displayName(topic.createdBy || '')}</small>
          <p>{metadata(topic).rawSpoken || topic.docMarkdown}</p>
          {detail?.sources.map((src) => (
            <Preview
              key={src.id}
              name={src.fileName}
              type={src.mediaKind === 'file' ? src.mimeType : src.mediaKind || src.mimeType}
              url={
                src.downloadUrl ||
                s.base.replace(/\/$/, '') +
                  '/api/v1/work-items/' +
                  encodeURIComponent(topic.id) +
                  '/artifact-preview?path=' +
                  encodeURIComponent(src.repoRelativePath || src.fileName)
              }
            />
          ))}
          {s.files[topic.id]?.map((file) => (
            <Preview
              key={file.name + file.size + file.lastModified}
              file={file}
              name={file.name}
              type={file.type}
            />
          ))}
        </article>
        {entries.map((e) =>
          isSystemDispatchNote(e) ? (
            <div
              key={e.id}
              id={`entry-${e.id}`}
              className="mx-auto my-1 w-fit rounded-full bg-[var(--muted)]/70 px-3 py-1 text-[11px] text-[var(--muted-foreground)]"
            >
              {(e.bodyMarkdown || '').trim()}
              {e._repeatCount && e._repeatCount > 1 ? ` ×${e._repeatCount}` : ''}
            </div>
          ) : (
            <article key={e.id} data-wb="bubble" id={`entry-${e.id}`} tabIndex={-1}>
              <small>
                {displayName(e.authorName || e.agentName || '')}{' '}
                {e.stance && <Stance stance={e.stance} />}
              </small>
              <p>{e.bodyMarkdown}</p>
              {(e.stance === 'decision' || e.kind === 'acceptance_receipt') &&
                !s.offline &&
                !s.local[topic.id] &&
                topic.projectId && (
                  <button
                    type="button"
                    data-wb="promote-entry-btn"
                    disabled={s.busy}
                    onClick={() =>
                      void s.perform(async () => {
                        const res = await api.promoteCollabTopicRule(s.base, topic.id, {
                          sourceEntryId: e.id,
                          scope: 'project',
                          approve: true,
                        });
                        await s.refresh(topic.id);
                        s.notify(`已沉淀并批准项目规则（v${res.item.version || 1}）`);
                      })
                    }
                  >
                    沉淀为规则
                  </button>
                )}
            </article>
          ),
        )}
      </div>
      {error && (
        <p role="alert" data-wb="handoff-error">
          {error}
        </p>
      )}
      <div data-wb="session-input">
        <select
          aria-label="发送给"
          value={target}
          disabled={s.busy}
          onChange={(e) => {
            const next = e.target.value;
            setTarget(next);
            if (next) s.setDeviceId(next);
            setError('');
          }}
        >
          <option value="">团队留言</option>
          <optgroup label="本机 Agent">
            {s.localAgents.map((d) => (
              <option key={d.id} value={d.id} disabled={d.status === 'offline'}>
                交给 {d.label}
                {d.model ? ` · ${d.model}` : d.status === 'offline' ? ' · 未就绪' : ''}
              </option>
            ))}
          </optgroup>
          {s.remoteDevices.length > 0 && (
            <optgroup label="远程设备">
              {s.remoteDevices.map((d) => (
                <option key={d.id} value={d.id} disabled={d.status === 'offline'}>
                  交给 {d.label}
                  {d.status === 'offline' ? ' · 离线' : d.status === 'busy' ? ' · 忙碌' : ''}
                </option>
              ))}
            </optgroup>
          )}
        </select>
        <textarea
          aria-label="消息"
          placeholder="说点什么…"
          rows={1}
          value={text}
          readOnly={s.busy}
          onChange={(e) => updateChatText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
              e.preventDefault();
              send();
            }
          }}
        />
        <button type="button" disabled={s.busy || !text.trim()} onClick={send}>
          发送
        </button>
      </div>
    </div>
  );
}

export function CanvasDetail({
  s,
  topic,
  onOpen,
}: {
  s: Studio;
  topic: CollabTopic;
  onOpen: (id: string) => void;
}) {
  const [menu, setMenu] = useState<ReturnType<typeof menuPoint> | null>(null);
  const [section, setSection] = useState('');
  const [activeView, setActiveView] = useState<'auto' | 'pty' | 'team'>('auto');
  const [loop, setLoop] = useState<CollabLoopState | null>(s.details[topic.id]?.loop ?? null);
  const initialDraft = loadCanvasDetailDraft(topic.id);
  const [editing, setEditing] = useState(initialDraft.editing);
  const [loopFeedback, setLoopFeedback] = useState(initialDraft.loopFeedback);
  const [replyDrafts, setReplyDrafts] = useState<Record<string, string>>(initialDraft.replyDrafts);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [prStatusRevision, setPrStatusRevision] = useState(0);
  const [retryDeviceOverride, setRetryDeviceOverride] = useState<string | null>(null);

  useEffect(() => {
    const restored = loadCanvasDetailDraft(topic.id);
    setEditing(restored.editing);
    setLoopFeedback(restored.loopFeedback);
    setReplyDrafts(restored.replyDrafts);
    setRetryDeviceOverride(null);
  }, [topic.id]);

  const setEditingPersisted = (next: boolean) => {
    setEditing(next);
    saveCanvasDetailDraft(topic.id, { editing: next });
  };
  const setLoopFeedbackPersisted = (next: string) => {
    setLoopFeedback(next);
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

  const toggle = (key: string) => setSection(section === key ? '' : key);
  const close = () => s.setDetailId('');
  const detail = s.details[topic.id];
  const meta = metadata(topic);
  const ptySession = s.topicPtySession?.(topic.id);
  const ptyRunning = Boolean(ptySession && ptySession.state !== 'exited');
  const loopSuperseded = isLoopSupersededByDelivery(detail, loop);
  const loopActive = Boolean(
    loop && ['queued', 'running', 'verifying'].includes(loop.status) && !loopSuperseded,
  );
  const resolvedView: 'pty' | 'team' =
    activeView === 'pty' && ptySession
      ? 'pty'
      : activeView === 'team'
        ? 'team'
        : ptyRunning
          ? 'pty'
          : 'team';

  useEffect(() => {
    if (s.offline || s.local[topic.id]) return;
    let stopped = false;
    const poll = () => {
      void api
        .getCollabLoop(s.base, topic.id)
        .then((res) => {
          if (!stopped) setLoop(res.loop ?? null);
        })
        .catch(() => {});
      void s.refreshPtySessions?.();
    };
    poll();
    const intervalMs = ptyRunning || loopActive ? 1500 : 4000;
    const id = setInterval(poll, intervalMs);
    return () => {
      stopped = true;
      clearInterval(id);
    };
  }, [s.base, s.offline, s.local, topic.id, ptyRunning, loopActive, s.refreshPtySessions]);

  useEffect(() => {
    const incoming = detail?.loop;
    if (!incoming) return;
    setLoop((cur) => {
      if (!cur) return incoming;
      const curActive = ['queued', 'running', 'verifying'].includes(cur.status);
      const incActive = ['queued', 'running', 'verifying'].includes(incoming.status);
      if ((incoming.round ?? 0) >= (cur.round ?? 0) && curActive && !incActive) return incoming;
      if (Date.parse(incoming.updatedAt ?? '') > Date.parse(cur.updatedAt ?? '')) return incoming;
      return cur;
    });
  }, [detail?.loop]);

  const prevLoopStatus = useRef(loop?.status);
  useEffect(() => {
    const wasActive = Boolean(
      prevLoopStatus.current && ['queued', 'running', 'verifying'].includes(prevLoopStatus.current),
    );
    const nowActive = Boolean(loop?.status && ['queued', 'running', 'verifying'].includes(loop.status));
    if (wasActive && !nowActive) {
      void s.refresh(topic.id).catch(() => {});
    }
    prevLoopStatus.current = loop?.status;
  }, [loop?.status, s, topic.id]);

  const prevPtyState = useRef(ptySession?.state);
  useEffect(() => {
    if (prevPtyState.current && prevPtyState.current !== 'exited' && ptySession?.state === 'exited') {
      void s.refresh(topic.id).catch(() => {});
    }
    prevPtyState.current = ptySession?.state;
  }, [ptySession?.state, s, topic.id]);

  const {
    label: status,
    displayLabel: statusDisplay,
    forMe: statusForMe,
    replyAssigneePending,
    tone,
    outcome,
    openQuestions,
    repliedQuestions,
    pendingReply,
    pendingContinue,
  } = taskPresentation(topic, detail, null, ptySession, loop);

  useEffect(() => {
    if (!replyAssigneePending) return;
    void s.refresh(topic.id).catch(() => {});
    const id = window.setInterval(() => {
      void s.refresh(topic.id).catch(() => {});
    }, 1000);
    return () => window.clearInterval(id);
  }, [replyAssigneePending, s, topic.id]);
  const sheet = deliverySheet(detail);
  const candidate = sheet.current;
  const count = detail?.entries.length ?? 0;
  const showProgress = () => setActiveView('auto');
  const teamChatView = <TeamChat s={s} topic={topic} onStarted={showProgress} />;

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
    if (!payload) return;
    const key = `${topic.id}:${q.questionId}`;
    await executeQuestionActionOnce(inFlightQuestionsRef.current, key, async () => {
      setQuestionBusyId(q.questionId);
      setConfirmErrors((old) => {
        if (!old[q.questionId]) return old;
        const next = { ...old };
        delete next[q.questionId];
        return next;
      });
      try {
        const res = await api.replyCollabQuestion(s.base, topic.id, q.questionId, payload);
        updateReplyDraftsPersisted((old) => {
          const next = { ...old };
          delete next[q.questionId];
          return next;
        });
        void api.pollCollabCommands(s.base).catch(() => {});
        await s.refresh(topic.id);
        s.notify(
          res.deviceOnline ? '已答复，等待执行端接收' : '已答复。执行设备恢复后将继续，无需重复提交',
        );
      } finally {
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
    if (!payload) {
      const check = evaluateAmbiguousReviewConfirm(q, reviewConfirmCtx);
      if (check.isAmbiguousReview && !check.eligible && check.staleReason) {
        setConfirmErrors((old) => ({ ...old, [q.questionId]: check.staleReason }));
      }
      return;
    }
    const key = `${topic.id}:${q.questionId}`;
    await executeQuestionActionOnce(inFlightQuestionsRef.current, key, async () => {
      setQuestionBusyId(q.questionId);
      setConfirmErrors((old) => {
        if (!old[q.questionId]) return old;
        const next = { ...old };
        delete next[q.questionId];
        return next;
      });
      try {
        const res = await api.replyCollabQuestion(s.base, topic.id, q.questionId, payload);
        updateReplyDraftsPersisted((old) => {
          const next = { ...old };
          delete next[q.questionId];
          return next;
        });
        void api.pollCollabCommands(s.base).catch(() => {});
        await s.refresh(topic.id);
        s.notify(
          res.deviceOnline
            ? '已提交人工审查确认，等待执行端核验快照并交付'
            : '已保存人工审查确认；执行设备恢复后将核验快照一致性再交付',
        );
      } catch (e) {
        const msg = formatReviewConfirmErrorMessage(e);
        setConfirmErrors((old) => ({ ...old, [q.questionId]: msg }));
        if (isReviewConfirmStaleError(e)) {
          await s.refresh(topic.id).catch(() => {});
        }
      } finally {
        setQuestionBusyId('');
      }
    });
  };

  const start = async (text = '', targetDeviceId?: string) => {
    const trimmed = text.trim();
    const shouldQueueFollowUp = Boolean(
      trimmed &&
        !s.local[topic.id] &&
        (candidate || topic.executorDeviceId || detail?.latestRun || loop),
    );
    if (shouldQueueFollowUp) {
      try {
        const res = await api.followUpCollabTopic(s.base, topic.id, {
          feedback: trimmed,
          ...(candidate ? { candidateId: candidate.id, parentEntryId: candidate.id } : {}),
          requestId: randomUUID(),
        });
        void api.pollCollabCommands(s.base).catch(() => {});
        await s.refresh(topic.id);
        const targetName =
          res.targetDeviceName || displayName(topic.executorDeviceName || '') || '执行设备';
        s.notify(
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
        setEditingPersisted(false);
        setLoopFeedbackPersisted('');
        clearCanvasDetailDraft(topic.id);
        showProgress();
        return;
      } catch (err) {
        const httpErr = err as { routeMissing?: boolean };
        if (!httpErr?.routeMissing) throw err;
      }
    }
    if (
      loop &&
      loop.status !== 'cancelled' &&
      (loopActive || loop.status === 'waiting_human' || outcome?.source === 'loop')
    ) {
      const res = await api.continueCollabLoop(s.base, topic.id, {
        feedback: trimmed || meta.rawSpoken || topic.docMarkdown || topic.title,
      });
      setLoop(res.loop);
    } else if ((await s.dispatch(topic, targetDeviceId || s.device.id, false, trimmed)) !== 'started') {
      return;
    }
    setEditingPersisted(false);
    setLoopFeedbackPersisted('');
    clearCanvasDetailDraft(topic.id);
    showProgress();
  };

  const confirm = () => {
    if (!candidate) {
      setSection('delivery');
      return;
    }
    if (!sheet.signed) {
      if (!sheet.canSign) {
        setSection('delivery');
        return;
      }
      setSection('sign');
      return;
    }
    void s.perform(() => s.act(topic.id, 'deliver', ''));
  };

  const unavailable = s.busy || s.offline || !!s.local[topic.id];
  const initial = status === '未开始' || status === '讨论中';
  const canStartLocally = shouldShowLocalStart({
    topic,
    detail,
    currentUser: s.currentUser,
  });
  const retryDevice = resolveRetryDevice(
    topic,
    detail,
    s.devices,
    s.device,
    retryDeviceOverride,
  );
  const onlyLocalWorktrees =
    !s.resolveTopicProject(topic)?.workspaceRoot &&
    hasOnlyLocalOnlyWorktrees(s.projects, topic.projectId);
  const designatedAssigneeName = (
    topic.assigneeName ||
    detail?.workSummary?.assigneeName ||
    detail?.takeoverRequest?.assigneeName ||
    ''
  ).trim();

  const review = async () => {
    const project = s.resolveTopicProject(topic);
    if (!project?.workspaceRoot) throw new Error('请先在本地工作区关联对应仓库，再检查代码。');
    const res = await api.astraReview(s.base, topic.id, {
      workspacePath: project.workspaceRoot,
      uncommitted: true,
    });
    await s.refresh(topic.id);
    s.notify(`检查代码已回写（${res.mode || 'uncommitted'}）`);
  };

  return (
    <>
      <button type="button" aria-label="关闭浮层" data-wb="session-veil" onClick={close} />
      <section
        data-wb="canvas-detail"
        data-dock="true"
        data-preview-open={previewOpen ? 'true' : undefined}
        role="dialog"
        aria-label={topic.title}
        onDragOver={(e) => {
          e.stopPropagation();
          e.preventDefault();
        }}
        onDrop={(e) => {
          e.stopPropagation();
          e.preventDefault();
        }}
      >
        <header data-wb="session-head">
          <div>
            <h2>{topic.title}</h2>
            <span data-wb="work-badge" data-work={tone}>
              <i />
              {statusDisplay}
            </span>
          </div>
          <button
            type="button"
            aria-label="更多操作"
            aria-expanded={!!menu}
            onClick={(e) => setMenu(menu ? null : menuPoint(e))}
          >
            ···
          </button>
          <button type="button" aria-label="关闭详情" onClick={close}>
            <XIcon size={17} />
          </button>
        </header>
        {menu && (
          <CanvasMenu point={menu} close={() => setMenu(null)}>
            <button
              type="button"
              disabled={s.busy || s.offline || !!s.local[topic.id]}
              onClick={() => void s.perform(() => s.wakeTopicTerminal(topic))}
            >
              在系统终端打开
            </button>
            <button
              type="button"
              disabled={s.busy || s.offline || !!s.local[topic.id]}
              onClick={() =>
                void s.perform(async () => {
                  const next = await s.startTopicLoop(topic);
                  setLoop(next);
                })
              }
            >
              后台持续执行
            </button>
            <button type="button" disabled={!detail} onClick={() => toggle('delivery')}>
              版本与验收
            </button>
            <button
              type="button"
              disabled={s.busy || s.offline || !!s.local[topic.id]}
              onClick={() => void s.perform(review)}
            >
              检查代码
            </button>
            <button type="button" onClick={() => toggle('prompt')}>
              查看发送给 AI 的内容
            </button>
            <button
              type="button"
              disabled={!!s.local[topic.id]}
              onClick={() => {
                close();
                onOpen(topic.id);
              }}
            >
              打开完整任务视图
            </button>
            <DeleteTopic s={s} topic={topic} />
          </CanvasMenu>
        )}
        <div data-wb="task-top" data-preview-open={previewOpen ? 'true' : undefined}>
          {(topic.assigneeName || topic.reviewerName || topic.signerName) && (
            <div data-wb="role-chips">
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
            </div>
          )}
          {detail && (
            <div data-wb="continuity-meta">
              {topic.executorDeviceName && (
                <span>执行端：{displayName(topic.executorDeviceName)}</span>
              )}
              {detail.linkedIssue?.key && (
                <span>
                  需求 {detail.linkedIssue.key}（
                  {status === '没有完成' && detail.linkedIssue.status === 'in_progress'
                    ? '执行失败'
                    : (
                        {
                          todo: '待开始',
                          in_progress: '进行中',
                          in_review: '待验收',
                          blocked: '已阻塞',
                          done: '已完成',
                          cancelled: '已取消',
                        }[detail.linkedIssue.status] ?? detail.linkedIssue.status
                      )}
                  ）
                </span>
              )}
              {(detail.rules?.length ?? 0) > 0 && <span>已生效规则 {detail.rules!.length} 条</span>}
              {detail.notificationConfigured === false && <span>未配置通知通道</span>}
            </div>
          )}
          {detail?.pendingDecisionAdoption && (
            <p data-wb="handoff-receipt">
              运行中有新决议（R{detail.pendingDecisionAdoption.revisionNumber}
              ），将在下一安全阶段采纳
            </p>
          )}
          {[...openQuestions, ...repliedQuestions].map((q) => {
            const replied = q.status === 'replied';
            const draft = replyDrafts[q.questionId] ?? '';
            const confirmEval = evaluateAmbiguousReviewConfirm(q, reviewConfirmCtx);
            const qBusy = s.busy || questionBusyId === q.questionId;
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
                        if (draft.trim()) void s.perform(() => submitQuestionReply(q));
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
                        value={draft}
                        onChange={(e) =>
                          updateReplyDraftsPersisted((old) => ({ ...old, [q.questionId]: e.target.value }))
                        }
                      />
                      <button type="submit" disabled={unavailable || qBusy || !draft.trim()}>
                        答复并继续
                      </button>
                    </form>
                    <ReviewConfirmSnapshotPanel
                      evalState={confirmEval}
                      busy={qBusy}
                      offline={s.offline || !!s.local[topic.id]}
                      draft={draft}
                      error={confirmErrors[q.questionId]}
                      onConfirm={() => void s.perform(() => confirmAmbiguousReview(q))}
                      onRefresh={() => {
                        setConfirmErrors((old) => {
                          if (!old[q.questionId]) return old;
                          const next = { ...old };
                          delete next[q.questionId];
                          return next;
                        });
                        void s.refresh(topic.id);
                      }}
                    />
                  </>
                )}
              </div>
            );
          })}
          {status === '等待执行端' && openQuestions.length === 0 && (
            <p>
              {pendingReply
                ? `答复已保存，等待 ${displayName(topic.executorDeviceName || '') || '执行设备'} 接收后继续。`
                : pendingContinue
                  ? `修改已保存。${displayName(topic.executorDeviceName || '') || '执行设备'}恢复后继续，无需再次提交。`
                  : `任务已排队，等待 ${displayName(topic.executorDeviceName || '') || '执行设备'} 接收。`}
            </p>
          )}
          {candidate && (
            <CandidateAcceptanceCard
              base={s.base}
              topic={topic}
              detail={detail}
              candidate={candidate}
              outcomeSummary={outcome?.summary}
              signed={sheet.signed}
              canSign={sheet.canSign}
              returned={sheet.returned}
              disabled={unavailable}
              busy={s.busy}
              prStatusRevision={prStatusRevision}
              onGiveFeedback={() => setEditingPersisted(true)}
              onOpenSignoff={confirm}
              onRefreshTopic={() => s.refresh(topic.id)}
              onNotify={s.notify}
              onPreviewOpenChange={setPreviewOpen}
            />
          )}
          {outcome ? (
            <details data-wb="dev-details">
              <summary>研发明细（变更文件、冻结版本与验证日志）</summary>
              <TaskOutcomeCard key={outcome.eventId} outcome={outcome} base={s.base} variant="detail" />
            </details>
          ) : initial ? (
            <p>
              {canStartLocally
                ? 'AI 还没开始。可以直接使用这条任务的要求。'
                : designatedAssigneeName
                  ? `已指派给 ${designatedAssigneeName}，等待其接手执行。`
                  : '任务尚未开始执行。'}
            </p>
          ) : null}
          {((candidate?.appliedRules?.length ?? 0) > 0 || (detail?.rules?.length ?? 0) > 0) && (
            <details data-wb="rules-details">
              <summary>
                已应用{' '}
                {(candidate?.appliedRules?.length ? candidate.appliedRules : detail!.rules!).length}{' '}
                条已批准规则（点击展开来源）
              </summary>
              <ul>
                {(candidate?.appliedRules?.length ? candidate.appliedRules : detail!.rules!).map(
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
          {canStartLocally && onlyLocalWorktrees && (
            <p data-wb="handoff-error">
              <span>
                当前仅有纯本地工作区，不接收团队派发；请为该项目关联本机仓库目录或新建关联项目的团队工作区。
              </span>
              {topic.projectId && (
                <button
                  type="button"
                  disabled={s.busy}
                  onClick={() =>
                    void s.perform(async () => {
                      await s.pickLocalFolderForProject(topic.projectId!);
                    })
                  }
                >
                  关联本机仓库目录
                </button>
              )}
            </p>
          )}
          <div data-wb="task-actions">
            {initial ? (
              canStartLocally ? (
                <>
                  <button
                    type="button"
                    disabled={unavailable}
                    onClick={() => void s.perform(() => start())}
                  >
                    ▶ 让 {s.device.label} 开始做
                  </button>
                  <AgentPill s={s} />
                </>
              ) : null
            ) : status === '待复核' ? (
              <>
                <button type="button" onClick={() => setSection('delivery')}>
                  打开交付单并复核
                </button>
                <button type="button" aria-expanded={editing} onClick={() => setEditingPersisted(!editing)}>
                  退回/接着改
                </button>
              </>
            ) : status === '等你确认' ? (
              <>
                <button
                  type="button"
                  disabled={
                    unavailable ||
                    !!detail?.deliveryError ||
                    (!!candidate && !sheet.canSign)
                  }
                  onClick={confirm}
                >
                  {!candidate
                    ? '打开交付单登记候选'
                    : sheet.returned
                      ? '已退回，等待新版本'
                      : sheet.formalReviewBlocked
                        ? `待 ${topic.reviewerName || '复核人'} 复核`
                        : sheet.signerBlocked
                          ? `待 ${topic.signerName || detail?.workSummary?.signerName || '指定签收人'} 签收`
                          : candidate.stale || candidate.needsReverify
                            ? '需按新决议复验'
                            : sheet.incomplete
                              ? '证据待补齐'
                              : sheet.awaitingNextEnv
                                ? '记录下一环境验收'
                                : '✓ 确认通过'}
                </button>
                <button type="button" aria-expanded={editing} onClick={() => setEditingPersisted(!editing)}>
                  接着改
                </button>
              </>
            ) : status === '需要你回答' ? (
              openQuestions.length === 0 ? (
                ptyRunning ? (
                  <button type="button" onClick={() => setActiveView('pty')}>
                    去回答
                  </button>
                ) : replyAssigneePending ? (
                  <button type="button" disabled>
                    正在确认答复人…
                  </button>
                ) : statusForMe ? (
                  <button type="button" onClick={() => setEditingPersisted(true)}>
                    去回答
                  </button>
                ) : null
              ) : null
            ) : status === '等待执行端' ? (
              <button type="button" onClick={() => setActiveView('team')}>
                查看修改要求
              </button>
            ) : status === '已完成' ? (
              <button
                type="button"
                disabled={unavailable}
                onClick={() =>
                  void s.perform(async () => {
                    await s.act(topic.id, 'reopen', '');
                    setEditingPersisted(true);
                  })
                }
              >
                重新打开并继续改
              </button>
            ) : status === '正在做' ? (
              <>
                {(ptySession?.worktreePath || s.resolveTopicProject(topic)?.workspaceRoot) && (
                  <button
                    type="button"
                    data-wb="freeze-running-candidate-btn"
                    disabled={unavailable}
                    onClick={() =>
                      void s.perform(async () => {
                        const wtPath =
                          ptySession?.worktreePath || s.resolveTopicProject(topic)?.workspaceRoot || '';
                        const url = `${s.base.replace(/\/+$/, '')}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/cand_local/local-freeze`;
                        const resp = await fetch(url, {
                          method: 'POST',
                          headers: { 'Content-Type': 'application/json' },
                          body: JSON.stringify({
                            worktreePath: wtPath,
                            projectId: topic.projectId || '',
                            repositoryId: topic.repositoryId || '',
                          }),
                        });
                        const data = (await resp.json().catch(() => ({}))) as {
                          ok?: boolean;
                          error?: string;
                          manifest?: { versionLabel?: string };
                        };
                        if (!resp.ok || !data.ok) {
                          throw new Error(data.error || `提交候选版失败 (HTTP ${resp.status})`);
                        }
                        await s.refresh(topic.id);
                        setSection('delivery');
                        s.notify(`已提交候选版 ${data.manifest?.versionLabel || ''}，可立即体验或邀请验收`);
                      })
                    }
                  >
                    ↑ 提交本机改动为候选版
                  </button>
                )}
                {ptySession && s.openLocalTerminal && (
                  <button
                    type="button"
                    onClick={() => {
                      close();
                      s.openLocalTerminal?.(ptySession.worktreeId, ptySession.id);
                    }}
                  >
                    切到本地终端 →
                  </button>
                )}
                {!loopActive && !ptyRunning && canStartLocally && (
                  <button
                    type="button"
                    disabled={unavailable || retryDevice.status === 'offline'}
                    onClick={() => void s.perform(() => start('', retryDevice.id))}
                  >
                    用 {retryDevice.label} 启动执行
                  </button>
                )}
              </>
            ) : (
              canStartLocally && (
                <>
                  <button
                    type="button"
                    disabled={unavailable || retryDevice.status === 'offline'}
                    onClick={() => void s.perform(() => start('', retryDevice.id))}
                  >
                    用 {retryDevice.label} 重新开始
                  </button>
                  <AgentPill
                    s={s}
                    value={retryDevice.id}
                    onChange={(nextId) => {
                      setRetryDeviceOverride(nextId);
                      s.setDeviceId(nextId);
                    }}
                  />
                </>
              )
            )}
          </div>
          {editing && (
            <form
              data-wb="session-input"
              onSubmit={(e) => {
                e.preventDefault();
                if (loopFeedback.trim()) void s.perform(() => start(loopFeedback.trim()));
              }}
            >
              <textarea
                aria-label="补充要求"
                placeholder="想让 AI 继续做什么？"
                value={loopFeedback}
                onChange={(e) => setLoopFeedbackPersisted(e.target.value)}
              />
              <button type="submit" disabled={unavailable || !loopFeedback.trim()}>
                发送给 AI
              </button>
            </form>
          )}
        </div>
        {(() => {
          const ws = s.topicWorkspaceSession(topic);
          if (!ws) return null;
          const files = ws.modifiedFiles ?? [];
          const lastTime = ws.updatedAt
            ? new Date(ws.updatedAt).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' })
            : '';
          return (
            <div
              data-wb="drawer-live-ws-monitor"
              className="mx-3 mt-2 rounded-lg border border-emerald-500/35 bg-emerald-500/10 px-3 py-2 text-[11.5px]"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-emerald-800 dark:text-emerald-200">
                  ● 实时施工监测 · {ws.ownerName || '本机'} · {ws.toolId || 'CLI'}
                  {ws.branch ? ` (${ws.branch})` : ''}
                </span>
                {lastTime && (
                  <span className="text-[10.5px] opacity-75">最近活跃 {lastTime}</span>
                )}
              </div>
              <div className="mt-1 opacity-90">
                {ws.dirtySummary || (ws.dirty ? '检测到未提交改动' : '当前工作区干净')}
                {files.length > 0 && (
                  <span className="ml-1 font-mono text-[11px]">
                    {files.slice(0, 5).join('、')}
                    {files.length > 5 ? ` 等 ${files.length} 个文件` : ''}
                  </span>
                )}
              </div>
              {ws.worktreePath && !s.offline && !s.local[topic.id] && (
                <div className="mt-2 flex flex-wrap gap-2">
                  <button
                    type="button"
                    data-wb="ws-freeze-candidate-btn"
                    disabled={unavailable}
                    onClick={() =>
                      void s.perform(async () => {
                        const url = `${s.base.replace(/\/+$/, '')}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/cand_local/local-freeze`;
                        const resp = await fetch(url, {
                          method: 'POST',
                          headers: { 'Content-Type': 'application/json' },
                          body: JSON.stringify({
                            worktreePath: ws.worktreePath,
                            projectId: topic.projectId || '',
                            repositoryId: topic.repositoryId || '',
                          }),
                        });
                        const data = (await resp.json().catch(() => ({}))) as {
                          ok?: boolean;
                          error?: string;
                          manifest?: { versionLabel?: string };
                        };
                        if (!resp.ok || !data.ok) {
                          throw new Error(data.error || `封版同步失败 (HTTP ${resp.status})`);
                        }
                        await s.refresh(topic.id);
                        setSection('delivery');
                        s.notify(`已封版并同步候选版 ${data.manifest?.versionLabel || ''}`);
                      })
                    }
                    className="rounded border border-[var(--primary)] bg-[var(--primary)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-50"
                  >
                    ↑ 封版并同步为候选版
                  </button>
                </div>
              )}
            </div>
          );
        })()}
        <div data-wb="session-tabs">
          {ptySession && (
            <button
              type="button"
              aria-pressed={resolvedView === 'pty'}
              onClick={() => setActiveView('pty')}
            >
              终端过程
            </button>
          )}
          <button
            type="button"
            data-wb="team-tab"
            aria-pressed={resolvedView === 'team'}
            onClick={() => setActiveView('team')}
          >
            团队讨论 ({count})
          </button>
          {candidate && (
            <button
              type="button"
              aria-expanded={section === 'delivery'}
              onClick={() => toggle('delivery')}
            >
              交付单 · {candidate.versionLabel}
            </button>
          )}
          {section === 'prompt' && (
            <button type="button" onClick={() => setSection('')}>
              收起上下文 ×
            </button>
          )}
        </div>
        {loop && (
          <div data-wb="loop-strip" data-status={loopSuperseded ? 'done' : loop.status}>
            <div data-wb="loop-head">
              <strong>
                后台持续推进 · {toolDisplayName(loop.tool)} · 第 {loop.round || candidate?.round || 1}{' '}
                轮 · 第 {loop.attempt}/{loop.maxAttempts} 次尝试 · {statusDisplay}
              </strong>
              {loopActive && (
                <button
                  type="button"
                  disabled={s.busy}
                  onClick={() =>
                    void s.perform(async () => {
                      const res = await api.cancelCollabLoop(
                        s.base,
                        topic.id,
                        buildCancelLoopGuardFromState(loop),
                      );
                      setLoop(res.loop);
                      s.notify('已取消后台持续推进');
                    })
                  }
                >
                  取消
                </button>
              )}
            </div>
            {loop.humanQuestion && <p>{loop.humanQuestion}</p>}
            {!loop.humanQuestion && loop.lastEvidence && <p>{loop.lastEvidence}</p>}
            {!loop.humanQuestion && loop.lastError && <p>{loop.lastError}</p>}
            {loop.status !== 'cancelled' && !editing && (
              <button type="button" onClick={() => setEditingPersisted(true)}>
                补充修改意见
              </button>
            )}
          </div>
        )}
        {(section === 'delivery' || section === 'sign') && detail && (
          <div data-wb="session-extra">
            <DeliverySheetPanel
              key={section}
              signOnOpen={section === 'sign'}
              defaultOpen
              base={s.base}
              detail={detail}
              offline={s.offline || !!s.local[topic.id]}
              onChanged={async () => {
                await s.refresh(topic.id);
                setPrStatusRevision((n) => n + 1);
                setSection('delivery');
              }}
              onSignoffSuccess={() => {
                setPrStatusRevision((n) => n + 1);
              }}
            />
          </div>
        )}
        {section === 'prompt' && (
          <pre data-wb="session-extra">
            {meta.polishedPrompt ||
              detail?.entries.findLast(
                (e) => e.kind === 'ai_session' && e.bodyMarkdown.startsWith('执行项目：'),
              )?.bodyMarkdown ||
              meta.rawSpoken ||
              topic.docMarkdown}
          </pre>
        )}
        {resolvedView === 'pty' && ptySession ? (
          <div data-wb="pty-bridge-card">
            <div className="flex items-center justify-between gap-2">
              <strong className="inline-flex items-center gap-1.5 text-[13.5px]">
                <SquareTerminalIcon size={16} />
                {toolDisplayName(ptySession.toolId)} ·{' '}
                {ptySession.state === 'exited'
                  ? ptySession.exitCode
                    ? `执行失败 (退出码 ${ptySession.exitCode})`
                    : '已退出 (0)'
                  : status === '没有完成'
                    ? '执行失败'
                    : status === '已停止'
                      ? '已停止'
                      : status === '已完成'
                        ? '已完成'
                        : ptySession.state === 'needs_input'
                          ? '等待确认'
                          : '运行中'}
              </strong>
              <small>{ptySession.worktreePath}</small>
            </div>
            <div className="flex flex-wrap gap-2">
              {s.openLocalTerminal && (
                <button
                  type="button"
                  data-wb="ink"
                  onClick={() => {
                    close();
                    s.openLocalTerminal?.(ptySession.worktreeId, ptySession.id);
                  }}
                >
                  切到本地终端交互 →
                </button>
              )}
              <button
                type="button"
                data-wb="freeze-worktree-candidate-btn"
                disabled={s.busy || s.offline || !!s.local[topic.id]}
                onClick={() =>
                  void s.perform(async () => {
                    const url = `${s.base.replace(/\/+$/, '')}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/cand_local/local-freeze`;
                    const resp = await fetch(url, {
                      method: 'POST',
                      headers: { 'Content-Type': 'application/json' },
                      body: JSON.stringify({
                        worktreePath: ptySession.worktreePath,
                        projectId: topic.projectId || '',
                        repositoryId: topic.repositoryId || '',
                      }),
                    });
                    const data = (await resp.json().catch(() => ({}))) as { ok?: boolean; error?: string };
                    if (!resp.ok || !data.ok) {
                      throw new Error(data.error || `提交候选版失败 (HTTP ${resp.status})`);
                    }
                    await s.refresh(topic.id);
                    setSection('delivery');
                    s.notify('已冻结工作区并提交候选版');
                  })
                }
              >
                提交当前工作区为候选版
              </button>
              <button
                type="button"
                disabled={s.busy}
                onClick={() =>
                  void s.perform(async () => {
                    const next = await s.startTopicLoop(topic);
                    setLoop(next);
                  })
                }
              >
                转为后台持续推进
              </button>
              {ptySession.state !== 'exited' &&
              status !== '没有完成' &&
              status !== '已停止' &&
              status !== '已完成' ? (
                <button
                  type="button"
                  disabled={s.busy}
                  onClick={() => void s.perform(() => s.stopTopicPty(ptySession.id))}
                >
                  停止会话
                </button>
              ) : (
                <button
                  type="button"
                  disabled={s.busy}
                  onClick={() => void s.perform(async () => { await s.dispatch(topic, s.device.id, false); })}
                >
                  重新启动
                </button>
              )}
            </div>
          </div>
        ) : (
          teamChatView
        )}
      </section>
    </>
  );
}
