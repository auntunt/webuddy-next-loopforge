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
  deriveReusableRuleCandidate,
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
import { displayName, metadata } from '../state/canvas';
import { deliverySheet } from '../state/deliverySheet';
import { isLoopSupersededByDelivery, taskPresentation } from '../state/taskPresentation';
import { taskRun } from '../state/taskRun';
import type { Studio } from '../state/useStudioCanvas';
import { AgentPill } from './AgentSwitch';
import { fileSize } from './CommandComposer';
import { DeliverySheetPanel } from './DeliverySheetPanel';
import { Stance } from './EvidenceTrail';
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
  const entries = [...(detail?.entries ?? [])].sort(
    (a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt),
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
                s.base.replace(/\/$/, '') +
                '/api/collab/topics/' +
                encodeURIComponent(topic.id) +
                '/sources/' +
                encodeURIComponent(src.id) +
                '/raw'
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
        {entries.map((e) => (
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
        ))}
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

interface CandidatePreviewLaunchResponse {
  ok?: boolean;
  state?: 'running' | 'queued' | 'stopped';
  running?: boolean;
  queued?: boolean;
  queuePosition?: number;
  activeCandidateId?: string;
  candidateId?: string;
  authBootstrapUrl?: string;
  previewBaseUrl?: string;
  quickPaths?: string[];
  frozenCommitSha?: string;
  frozenTreeSha?: string;
  message?: string;
  error?: string;
}

interface CandidatePRProgressResponse {
  ok?: boolean;
  status?: {
    targetBranch?: string;
    prUrl?: string;
    prBaseBranch?: string;
    prHeadSha?: string;
    prTreeSha?: string;
    verified?: boolean;
    remoteStepVerified?: boolean;
    currentStage?: string;
    currentStageLabel?: string;
    steps?: Array<{
      key: string;
      label: string;
      reached: boolean;
      detail?: string;
    }>;
  };
}

interface LocalTakeoverResponse {
  ok?: boolean;
  error?: string;
  transferUsed?: string;
  handoffTriggered?: boolean;
  worktree?: {
    id?: string;
    path?: string;
    branch?: string;
  };
  verification?: {
    status?: string;
    displayLabel?: string;
    canStartV2?: boolean;
    treeMatched?: boolean;
    expectedTreeSha?: string;
    actualTreeSha?: string;
    missingFiles?: string[];
    mismatchedFiles?: string[];
    refetchAvailable?: boolean;
    refetchReason?: string;
    message?: string;
    worktreePath?: string;
    handoffPath?: string;
    modelCallsMade?: number;
  };
}

function CandidateAcceptanceCard({
  base,
  topic,
  candidate,
  outcomeSummary,
  signed,
  canSign,
  returned,
  disabled,
  onGiveFeedback,
  onOpenSignoff,
  onRefreshTopic,
}: {
  base: string;
  topic: CollabTopic;
  candidate: NonNullable<ReturnType<typeof deliverySheet>['current']>;
  outcomeSummary?: string;
  signed: boolean;
  canSign: boolean;
  returned: boolean;
  disabled: boolean;
  onGiveFeedback: () => void;
  onOpenSignoff: () => void;
  onRefreshTopic: () => Promise<unknown>;
}) {
  const extended = candidate as typeof candidate & {
    frozenCommitSha?: string;
    frozenTreeSha?: string;
    expectedBranch?: string;
    branch?: string;
  };
  const apiBase = base.replace(/\/+$/, '');
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewBusy, setPreviewBusy] = useState(false);
  const [previewState, setPreviewState] = useState<CandidatePreviewLaunchResponse | null>(null);
  const [previewEntryPath, setPreviewEntryPath] = useState('/');
  const [previewNonce, setPreviewNonce] = useState(0);
  const [previewError, setPreviewError] = useState('');
  const [previewNotice, setPreviewNotice] = useState('');
  const [prStatus, setPrStatus] = useState<CandidatePRProgressResponse['status'] | null>(null);
  const [prVerifyBusy, setPrVerifyBusy] = useState(false);
  const [prVerifyMsg, setPrVerifyMsg] = useState('');
  const [prVerifyErr, setPrVerifyErr] = useState('');
  const [takeoverBusy, setTakeoverBusy] = useState(false);
  const [takeoverState, setTakeoverState] = useState<LocalTakeoverResponse | null>(null);
  const [takeoverError, setTakeoverError] = useState('');

  useEffect(() => {
    setPreviewOpen(false);
    setPreviewState(null);
    setPreviewError('');
    setPreviewNotice('');
    setPrStatus(null);
    setPrVerifyMsg('');
    setPrVerifyErr('');
    setTakeoverState(null);
    setTakeoverError('');
    if (!apiBase || !topic.id || !candidate.id || disabled) return;
    let cancelled = false;
    void fetch(
      `${apiBase}/api/collab/topics/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/pr-status`,
    )
      .then((r) => (r.ok ? r.json() : null))
      .then((data: CandidatePRProgressResponse | null) => {
        if (!cancelled && data?.ok && data.status) setPrStatus(data.status);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [apiBase, topic.id, candidate.id, disabled]);

  const launchPreview = async (entryPath = previewEntryPath) => {
    if (previewBusy || disabled) return;
    setPreviewBusy(true);
    setPreviewError('');
    setPreviewNotice('');
    try {
      const res = await fetch(
        `${apiBase}/api/webuddy/preview/candidates/${encodeURIComponent(candidate.id)}/launch`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            projectId: topic.projectId,
            topicId: topic.id,
            entryPath,
            frozenCommitSha: extended.frozenCommitSha || '',
            frozenTreeSha: extended.frozenTreeSha || '',
          }),
        },
      );
      const data = (await res.json().catch(() => ({}))) as CandidatePreviewLaunchResponse;
      if (!res.ok && res.status !== 202) {
        throw new Error(data.error || `启动隔离体验失败 (HTTP ${res.status})`);
      }
      setPreviewEntryPath(entryPath);
      setPreviewState(data);
      setPreviewOpen(true);
      setPreviewNonce((n) => n + 1);
      if (data.message) setPreviewNotice(data.message);
    } catch (err) {
      setPreviewError(err instanceof Error ? err.message : String(err));
      setPreviewOpen(true);
    } finally {
      setPreviewBusy(false);
    }
  };

  const resetMyPreviewData = async () => {
    if (previewBusy) return;
    setPreviewBusy(true);
    setPreviewError('');
    try {
      const res = await fetch(
        `${apiBase}/api/webuddy/preview/candidates/${encodeURIComponent(candidate.id)}/reset`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
        },
      );
      const data = (await res.json().catch(() => ({}))) as { message?: string; error?: string };
      if (!res.ok) throw new Error(data.error || '重置体验数据失败');
      setPreviewNotice(data.message || '已仅重置您本人在当前版本的体验数据');
      // Re-issue a fresh short-lived one-time code so the iframe reloads cleanly.
      await launchPreview(previewEntryPath);
    } catch (err) {
      setPreviewError(err instanceof Error ? err.message : String(err));
      setPreviewBusy(false);
    }
  };

  const stopPreview = async () => {
    setPreviewBusy(true);
    setPreviewError('');
    try {
      await fetch(
        `${apiBase}/api/webuddy/preview/candidates/${encodeURIComponent(candidate.id)}/stop`,
        { method: 'POST' },
      );
      setPreviewOpen(false);
      setPreviewState(null);
      setPreviewNotice('已释放预览名额，当前版本快照已保留');
    } catch (err) {
      setPreviewError(err instanceof Error ? err.message : String(err));
    } finally {
      setPreviewBusy(false);
    }
  };

  const runLocalTakeover = async () => {
    if (takeoverBusy || disabled) return;
    setTakeoverBusy(true);
    setTakeoverError('');
    try {
      const res = await fetch(
        `${apiBase}/api/collab/topics/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/local-takeover`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ handoff: true }),
        },
      );
      const data = (await res.json().catch(() => ({}))) as LocalTakeoverResponse;
      setTakeoverState(data);
      if (!res.ok || !data.ok || !data.verification?.canStartV2) {
        setTakeoverError(
          data.verification?.message || data.error || '尚未取齐 V1：文件树核对未通过，未启动 V2',
        );
      } else {
        await onRefreshTopic().catch(() => {});
      }
    } catch (err) {
      setTakeoverError(err instanceof Error ? err.message : String(err));
    } finally {
      setTakeoverBusy(false);
    }
  };

  const targetBranch = extended.expectedBranch || topic.baseBranch || prStatus?.targetBranch || '';

  const verifyFrozenVersion = async () => {
    if (prVerifyBusy || disabled) return;
    setPrVerifyBusy(true);
    setPrVerifyErr('');
    setPrVerifyMsg('');
    try {
      const res = await fetch(
        `${apiBase}/api/collab/topics/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/pr-verify`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            ...(targetBranch ? { targetBranch } : {}),
          }),
        },
      );
      const data = (await res.json().catch(() => ({}))) as CandidatePRProgressResponse & {
        error?: string;
      };
      if (data.status) setPrStatus(data.status);
      if (!res.ok || !data.ok) {
        throw new Error(data.error || `冻结版本核验失败 (HTTP ${res.status})`);
      }
      const st = data.status;
      setPrVerifyMsg(
        st?.remoteStepVerified
          ? `已核验 PR 目标分支 ${st.prBaseBranch || targetBranch} 与冻结提交 ${st.prHeadSha?.slice(0, 8) || ''}`
          : `本地冻结版本已核验（目标分支 ${st?.prBaseBranch || targetBranch || '-'} · commit ${st?.prHeadSha?.slice(0, 8) || ''} · tree ${st?.prTreeSha?.slice(0, 8) || ''}，远端步骤未验）`,
      );
    } catch (err) {
      setPrVerifyErr(err instanceof Error ? err.message : String(err));
    } finally {
      setPrVerifyBusy(false);
    }
  };

  const whatChanged = candidate.evidenceSummary?.trim() || outcomeSummary?.trim() || '本轮候选版本已提交，可点击立即体验核对效果。';
  const howToTry =
    (topic as CollabTopic & { acceptanceCriteria?: string }).acceptanceCriteria?.trim() ||
    '点击「立即体验」在隔离应用环境中操作首屏、翻页、刷新、提交与重置，验证原问题已解决且正常流程可用。';
  const isSuperseded = Boolean(candidate.invalidatedByCandidateId);
  const iframeSrc =
    previewState?.state === 'running' && previewState.authBootstrapUrl
      ? `${apiBase}${previewState.authBootstrapUrl}`
      : '';

  return (
    <section data-wb="business-acceptance-card" className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5">
          <strong>{candidate.versionLabel || '当前候选'}</strong>
          {targetBranch && (
            <span className="rounded bg-[var(--muted)] px-1.5 py-0.5 text-[10.5px] text-[var(--muted-foreground)]">
              目标分支：{targetBranch}
            </span>
          )}
          {extended.frozenCommitSha && (
            <code className="rounded bg-[var(--muted)] px-1.5 py-0.5 text-[10px]">
              冻结 {extended.frozenCommitSha.slice(0, 8)}
              {extended.frozenTreeSha ? ` · tree ${extended.frozenTreeSha.slice(0, 8)}` : ''}
            </code>
          )}
          {isSuperseded && (
            <span className="rounded bg-[var(--warning)]/20 px-1.5 py-0.5 text-[10.5px]">
              旧版本（不可签收新版）
            </span>
          )}
        </div>
        {prStatus?.currentStageLabel && (
          <span data-wb="delivery-progress-badge" className="rounded bg-[var(--muted)] px-2 py-0.5 text-[11px] font-medium">
            进度：{prStatus.currentStageLabel}
          </span>
        )}
      </div>

      <div className="mt-2 space-y-1.5 text-[12.5px]">
        <div>
          <strong>改了什么：</strong>
          <span>{whatChanged}</span>
        </div>
        <div>
          <strong>怎么试：</strong>
          <span>{howToTry}</span>
        </div>
      </div>

      {prStatus?.steps && prStatus.steps.length > 0 && (
        <div data-wb="delivery-progress-steps" className="mt-2 flex flex-wrap items-center gap-1.5 text-[11px]">
          {prStatus.steps.map((st) => (
            <span
              key={st.key}
              data-reached={st.reached ? '1' : '0'}
              className={`rounded px-1.5 py-0.5 ${
                st.reached ? 'bg-[var(--success)]/20 font-medium' : 'bg-[var(--muted)] opacity-60'
              }`}
              title={st.detail || st.label}
            >
              {st.reached ? '✓ ' : '○ '}
              {st.label}
            </span>
          ))}
        </div>
      )}

      <div className="mt-2.5 flex flex-wrap items-center gap-2">
        <button
          type="button"
          data-wb="launch-candidate-preview"
          disabled={disabled || previewBusy}
          onClick={() => void launchPreview(previewEntryPath)}
        >
          {previewBusy ? '正在准备隔离体验…' : previewOpen && previewState?.running ? '重新进入体验' : '▶ 立即体验'}
        </button>
        <button
          type="button"
          data-wb="local-takeover-btn"
          disabled={disabled || takeoverBusy}
          onClick={() => void runLocalTakeover()}
        >
          {takeoverBusy ? '正在核对并拉取 V1…' : '在我的电脑继续'}
        </button>
        <button type="button" disabled={disabled} onClick={onGiveFeedback}>
          提意见
        </button>
        <button
          type="button"
          disabled={disabled || isSuperseded || (!canSign && !signed)}
          onClick={onOpenSignoff}
          title={isSuperseded ? '旧版本卡片不可签收当前新版' : undefined}
        >
          {signed ? '查看签收记录' : returned ? '已退回 · 查看交付单' : canSign ? '签收当前版' : '查看复核与签收'}
        </button>
        {signed && (
          <button
            type="button"
            data-wb="verify-frozen-pr-btn"
            disabled={disabled || prVerifyBusy}
            onClick={() => void verifyFrozenVersion()}
          >
            {prVerifyBusy ? '正在核验冻结版本…' : '核验冻结版本'}
          </button>
        )}
      </div>

      {takeoverState?.verification?.canStartV2 && (
        <div
          role="status"
          data-wb="local-takeover-verified"
          className="mt-2 rounded border border-[var(--success)]/50 bg-[var(--success)]/10 px-2.5 py-2 text-[11.5px]"
        >
          <strong>{takeoverState.verification.displayLabel || '已核对 V1 文件树'}</strong>
          <div>
            工作区：<code>{takeoverState.worktree?.path || takeoverState.verification.worktreePath}</code>
            {takeoverState.worktree?.branch ? ` · 分支 ${takeoverState.worktree.branch}` : ''}
          </div>
          {takeoverState.verification.actualTreeSha && (
            <div>
              tree SHA：<code>{takeoverState.verification.actualTreeSha.slice(0, 12)}</code>
              {takeoverState.handoffTriggered ? ' · 已交接至本机继续 V2' : ''}
            </div>
          )}
        </div>
      )}

      {(takeoverError || (takeoverState?.verification && !takeoverState.verification.canStartV2)) && (
        <div
          role="alert"
          data-wb="local-takeover-incomplete"
          className="mt-2 rounded border border-[var(--warning)]/60 bg-[var(--warning)]/10 px-2.5 py-2 text-[11.5px]"
        >
          <strong>{takeoverState?.verification?.displayLabel || '尚未取齐 V1'}</strong>
          <p className="mt-0.5">{takeoverError || takeoverState?.verification?.message}</p>
          {(takeoverState?.verification?.missingFiles?.length ?? 0) > 0 && (
            <p className="mt-0.5">
              缺少文件：{takeoverState!.verification!.missingFiles!.join('、')}
            </p>
          )}
          <div className="mt-1.5 flex items-center gap-2">
            <button
              type="button"
              data-wb="local-takeover-refetch"
              disabled={takeoverBusy}
              onClick={() => void runLocalTakeover()}
            >
              重新获取
            </button>
            <span className="opacity-75">
              V2 模型调用数：{takeoverState?.verification?.modelCallsMade ?? 0}
            </span>
          </div>
        </div>
      )}

      {prVerifyMsg && (
        <p role="status" data-wb="pr-verify-ok" className="mt-2 text-[11.5px] text-[var(--success)]">
          ✓ {prVerifyMsg}
        </p>
      )}
      {prVerifyErr && (
        <p role="alert" data-wb="pr-verify-err" className="mt-2 text-[11.5px] text-[var(--destructive)]">
          冻结版本核验未通过：{prVerifyErr}
        </p>
      )}

      {previewNotice && (
        <p data-wb="preview-notice" className="mt-2 text-[11.5px] opacity-80">
          {previewNotice}
        </p>
      )}
      {previewError && (
        <p role="alert" data-wb="preview-error" className="mt-2 text-[12px] text-[var(--destructive)]">
          隔离预览受阻：{previewError}（不会自动跳转到系统浏览器冒充通过）
        </p>
      )}

      {previewOpen && previewState?.state === 'queued' && (
        <div data-wb="preview-queue-notice" className="mt-2.5 rounded border border-[var(--warning)]/50 p-2.5 text-[12px]">
          <p>
            当前设备预览名额已满（活跃预览：<code>{previewState.activeCandidateId || '其他版本'}</code>
            ），已加入排队第 <strong>{previewState.queuePosition || 1}</strong> 位，不会中断正在操作的预览。
          </p>
          <button
            type="button"
            disabled={previewBusy}
            className="mt-1.5"
            onClick={() => void launchPreview(previewEntryPath)}
          >
            重新检查并进入
          </button>
        </div>
      )}

      {previewOpen && iframeSrc && (
        <div data-wb="isolated-app-preview" className="mt-2.5 overflow-hidden rounded-lg border border-[var(--border)]">
          <div className="flex flex-wrap items-center justify-between gap-1.5 border-b border-[var(--border)] bg-[var(--muted)]/50 px-2.5 py-1.5 text-[11.5px]">
            <div className="flex flex-wrap items-center gap-1">
              <span>隔离应用预览 · {candidate.versionLabel}（无宿主权限）</span>
              {(previewState?.quickPaths || ['/']).slice(0, 5).map((qp) => (
                <button
                  key={qp}
                  type="button"
                  disabled={previewBusy}
                  onClick={() => void launchPreview(qp)}
                  className="rounded border border-[var(--border)] bg-[var(--background)] px-1.5 py-0.5 text-[10.5px]"
                >
                  {qp}
                </button>
              ))}
            </div>
            <div className="flex items-center gap-1">
              <button type="button" disabled={previewBusy} onClick={() => void launchPreview(previewEntryPath)}>
                刷新
              </button>
              <button type="button" disabled={previewBusy} onClick={() => void resetMyPreviewData()}>
                重置我的体验数据
              </button>
              <button type="button" disabled={previewBusy} onClick={() => void stopPreview()}>
                释放名额
              </button>
              <button type="button" onClick={() => setPreviewOpen(false)}>
                收起
              </button>
            </div>
          </div>
          <iframe
            key={`${candidate.id}:${previewNonce}`}
            title={`隔离应用预览 · ${candidate.versionLabel}`}
            data-wb="isolated-app-preview-frame"
            src={iframeSrc}
            sandbox="allow-scripts allow-forms allow-same-origin"
            referrerPolicy="no-referrer"
            style={{ width: '100%', height: '460px', border: 0, background: '#fff' }}
          />
        </div>
      )}
    </section>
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
  const [skippedRuleKey, setSkippedRuleKey] = useState('');

  useEffect(() => {
    const restored = loadCanvasDetailDraft(topic.id);
    setEditing(restored.editing);
    setLoopFeedback(restored.loopFeedback);
    setReplyDrafts(restored.replyDrafts);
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

  const submitQuestionReply = async (q: CollabBlockingQuestion) => {
    const reply = (replyDrafts[q.questionId] ?? '').trim();
    if (!reply) return;
    const res = await api.replyCollabQuestion(s.base, topic.id, q.questionId, {
      reply,
      requestId: randomUUID(),
    });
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
  };

  const start = async (text = '') => {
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
    } else if ((await s.dispatch(topic, s.device.id, false, trimmed)) !== 'started') {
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
        <div data-wb="task-top">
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
                    <form
                      data-wb="session-input"
                      onSubmit={(e) => {
                        e.preventDefault();
                        if (draft.trim()) void s.perform(() => submitQuestionReply(q));
                      }}
                    >
                      <textarea
                        aria-label={`答复 ${q.prompt}`}
                        placeholder="输入决定（仅用于本次任务，不会自动升级为全员规则）"
                        rows={2}
                        value={draft}
                        onChange={(e) =>
                          updateReplyDraftsPersisted((old) => ({ ...old, [q.questionId]: e.target.value }))
                        }
                      />
                      <button type="submit" disabled={unavailable || !draft.trim()}>
                        答复并继续
                      </button>
                    </form>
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
              candidate={candidate}
              outcomeSummary={outcome?.summary}
              signed={sheet.signed}
              canSign={sheet.canSign}
              returned={sheet.returned}
              disabled={unavailable}
              onGiveFeedback={() => setEditingPersisted(true)}
              onOpenSignoff={confirm}
              onRefreshTopic={() => s.refresh(topic.id)}
            />
          )}
          {outcome ? (
            <details data-wb="dev-details">
              <summary>研发明细（变更文件、冻结版本与验证日志）</summary>
              <TaskOutcomeCard key={outcome.eventId} outcome={outcome} base={s.base} variant="detail" />
            </details>
          ) : initial ? (
            <p>AI 还没开始。可以直接使用这条任务的要求。</p>
          ) : null}
          {(() => {
            const ruleCandidate = deriveReusableRuleCandidate({
              topicTitle: topic.title,
              candidateCount: detail?.deliverySheet?.candidates?.length ?? (candidate ? 1 : 0),
              currentVersionLabel: candidate?.versionLabel,
              currentEvidenceSummary: candidate?.evidenceSummary,
              receipts: detail?.deliverySheet?.acceptanceReceipts ?? candidate?.receipts,
              entries: detail?.entries,
            });
            const ruleKey = `${topic.id}:${candidate?.id || ''}:${ruleCandidate.sourceEntryId || ''}`;
            if (!ruleCandidate.eligible || skippedRuleKey === ruleKey || unavailable || !topic.projectId) {
              return null;
            }
            return (
              <div data-wb="skippable-rule-candidate" className="rounded-lg border border-[var(--border)] bg-[var(--muted)]/40 p-2.5 text-[12px]">
                <div className="flex items-center justify-between gap-2">
                  <strong>候选团队规则（可跳过 · 独立于个人经验与签收凭条）</strong>
                  <button
                    type="button"
                    data-wb="skip-rule-candidate"
                    onClick={() => setSkippedRuleKey(ruleKey)}
                  >
                    跳过
                  </button>
                </div>
                <p className="mt-1 opacity-80">{ruleCandidate.reason}</p>
                <p className="mt-1 whitespace-pre-wrap">{ruleCandidate.suggestedContent}</p>
                <div className="mt-2 flex items-center gap-2">
                  <button
                    type="button"
                    data-wb="approve-rule-candidate"
                    disabled={s.busy}
                    onClick={() =>
                      void s.perform(async () => {
                        const res = await api.promoteCollabTopicRule(s.base, topic.id, {
                          ...(ruleCandidate.sourceEntryId ? { sourceEntryId: ruleCandidate.sourceEntryId } : {}),
                          scope: 'project',
                          title: ruleCandidate.suggestedTitle,
                          content: ruleCandidate.suggestedContent,
                          approve: true,
                        });
                        setSkippedRuleKey(ruleKey);
                        await s.refresh(topic.id);
                        s.notify(`已由授权成员确认沉淀为团队规则（v${res.item?.version || 1}），可在团队知识库查看来源`);
                      })
                    }
                  >
                    确认沉淀为团队规则
                  </button>
                  <button type="button" onClick={() => setSkippedRuleKey(ruleKey)}>
                    暂不沉淀（跳过）
                  </button>
                </div>
              </div>
            );
          })()}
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
          <div data-wb="task-actions">
            {initial ? (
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
            ) : (
              status !== '正在做' && (
                <button
                  type="button"
                  disabled={unavailable}
                  onClick={() => void s.perform(() => start())}
                >
                  重新开始
                </button>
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
                setSection('delivery');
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
