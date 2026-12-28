import { useCallback, useEffect, useRef, useState } from 'react';
import { ExternalLinkIcon, Maximize2Icon, Minimize2Icon } from 'lucide-react';
import { openExternalURL } from '../../lib/api';
import { deriveReusableRuleCandidate } from '../../lib/inAppEntry';
import {
  webuddyCompanionApi as api,
  type CollabTopic,
  type CollabTopicDetail,
} from '../client';
import type { deliverySheet } from '../state/deliverySheet';
import {
  fetchCandidatePRStatus,
  resolveExternalPreviewUrl,
  resolvePreviewIframeUrl,
  resolvePreviewLaunchUrl,
  type CandidatePRProgressResponse,
  type CandidatePRProgressStatus,
  type CandidatePreviewLaunchResponse,
} from '../state/studioFocusHelpers';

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

export interface CandidateAcceptanceCardProps {
  base: string;
  topic: CollabTopic;
  detail?: CollabTopicDetail;
  candidate: NonNullable<ReturnType<typeof deliverySheet>['current']>;
  outcomeSummary?: string;
  signed: boolean;
  canSign: boolean;
  returned: boolean;
  disabled: boolean;
  busy?: boolean;
  prStatusRevision?: number;
  onGiveFeedback: () => void;
  onOpenSignoff: () => void;
  onRefreshTopic: () => Promise<unknown>;
  onNotify?: (message: string) => void;
  onPreviewOpenChange?: (open: boolean) => void;
}

export function CandidateAcceptanceCard({
  base,
  topic,
  detail,
  candidate,
  outcomeSummary,
  signed,
  canSign,
  returned,
  disabled,
  busy = false,
  prStatusRevision = 0,
  onGiveFeedback,
  onOpenSignoff,
  onRefreshTopic,
  onNotify,
  onPreviewOpenChange,
}: CandidateAcceptanceCardProps) {
  const extended = candidate as typeof candidate & {
    frozenCommitSha?: string;
    frozenTreeSha?: string;
    expectedBranch?: string;
    branch?: string;
  };
  const apiBase = base.replace(/\/+$/, '');
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewFullscreen, setPreviewFullscreen] = useState(false);
  const [previewBusy, setPreviewBusy] = useState(false);
  const [previewState, setPreviewState] = useState<CandidatePreviewLaunchResponse | null>(null);
  const [previewEntryPath, setPreviewEntryPath] = useState('/');
  const [previewNonce, setPreviewNonce] = useState(0);
  const [previewError, setPreviewError] = useState('');
  const [previewNotice, setPreviewNotice] = useState('');
  const [prStatus, setPrStatus] = useState<CandidatePRProgressStatus | null>(null);
  const [prVerifyBusy, setPrVerifyBusy] = useState(false);
  const [prCreateBusy, setPrCreateBusy] = useState(false);
  const [prVerifyMsg, setPrVerifyMsg] = useState('');
  const [prVerifyErr, setPrVerifyErr] = useState('');
  const [takeoverBusy, setTakeoverBusy] = useState(false);
  const [takeoverState, setTakeoverState] = useState<LocalTakeoverResponse | null>(null);
  const [takeoverError, setTakeoverError] = useState('');
  const [skippedRuleKey, setSkippedRuleKey] = useState('');
  const [ruleBusy, setRuleBusy] = useState(false);
  const [ruleMsg, setRuleMsg] = useState('');
  const [ruleErr, setRuleErr] = useState('');

  const onPreviewOpenChangeRef = useRef(onPreviewOpenChange);
  onPreviewOpenChangeRef.current = onPreviewOpenChange;

  const updatePreviewOpen = useCallback((next: boolean) => {
    setPreviewOpen(next);
    if (!next) setPreviewFullscreen(false);
    onPreviewOpenChangeRef.current?.(next);
  }, []);

  // Reset per-candidate transient UI state ONLY when topic.id or candidate.id changes.
  useEffect(() => {
    setPreviewOpen(false);
    setPreviewFullscreen(false);
    onPreviewOpenChangeRef.current?.(false);
    setPreviewState(null);
    setPreviewError('');
    setPreviewNotice('');
    setPrStatus(null);
    setPrVerifyMsg('');
    setPrVerifyErr('');
    setTakeoverState(null);
    setTakeoverError('');
    setRuleMsg('');
    setRuleErr('');
  }, [topic.id, candidate.id]);

  // Escape exits preview fullscreen cleanly without closing the parent TaskFocusView / CanvasDetail.
  useEffect(() => {
    if (!previewFullscreen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.isComposing) {
        event.preventDefault();
        event.stopPropagation();
        setPreviewFullscreen(false);
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [previewFullscreen]);

  // Item 4③: Re-fetch `pr-status` on mount, candidate change, AND immediately after
  // signoff/review/receipt changes or explicit `prStatusRevision` bump!
  const receiptCount = candidate.receipts?.length ?? 0;
  useEffect(() => {
    if (!apiBase || !topic.id || !candidate.id || disabled) return;
    let cancelled = false;
    void fetchCandidatePRStatus(apiBase, topic.id, candidate.id)
      .then((status) => {
        if (!cancelled && status) setPrStatus(status);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [
    apiBase,
    topic.id,
    candidate.id,
    disabled,
    signed,
    returned,
    candidate.latestStage,
    receiptCount,
    prStatusRevision,
  ]);

  const requestPreviewLaunch = async (entryPath = previewEntryPath) => {
    const res = await fetch(
      `${apiBase}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/preview/launch`,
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
    return data;
  };

  const launchPreview = async (entryPath = previewEntryPath) => {
    if (previewBusy || disabled) return;
    setPreviewBusy(true);
    setPreviewError('');
    setPreviewNotice('');
    try {
      const data = await requestPreviewLaunch(entryPath);
      setPreviewEntryPath(entryPath);
      setPreviewState(data);
      updatePreviewOpen(true);
      setPreviewNonce((n) => n + 1);
      if (data.message) setPreviewNotice(data.message);
    } catch (err) {
      setPreviewError(err instanceof Error ? err.message : String(err));
      updatePreviewOpen(true);
    } finally {
      setPreviewBusy(false);
    }
  };

  const openPreviewInBrowser = async () => {
    if (previewBusy || disabled) return;
    setPreviewBusy(true);
    setPreviewError('');
    try {
      // Request a fresh one-time auth code so opening externally never replays the iframe's consumed code.
      const data = await requestPreviewLaunch(previewEntryPath);
      const freshPreviewUrl = resolvePreviewLaunchUrl(apiBase, data);
      const freshExternalUrl = resolveExternalPreviewUrl(data.externalLaunchUrl, freshPreviewUrl);
      if (!freshExternalUrl) {
        throw new Error('未能获取有效的浏览器体验链接');
      }
      await openExternalURL(freshExternalUrl);
    } catch (err) {
      setPreviewError(err instanceof Error ? err.message : String(err));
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
        `${apiBase}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/preview/reset`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
        },
      );
      const data = (await res.json().catch(() => ({}))) as { message?: string; error?: string };
      if (!res.ok) throw new Error(data.error || '重置体验数据失败');
      setPreviewNotice(data.message || '已仅重置您本人在当前版本的体验数据');
      // Re-issue a fresh short-lived one-time code so the iframe reloads cleanly via HTTP 302.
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
        `${apiBase}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/preview/stop`,
        { method: 'POST' },
      );
      updatePreviewOpen(false);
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
        `${apiBase}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/local-takeover`,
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
        onNotify?.('已核对 V1 文件树并准备本机工作区');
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
        `${apiBase}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/pr-verify`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            ...(targetBranch ? { targetBranch } : {}),
          }),
        },
      );
      const data = (await res.json().catch(() => ({}))) as CandidatePRProgressResponse;
      if (data.status) setPrStatus(data.status);
      if (!res.ok || !data.ok) {
        throw new Error(data.error || `冻结版本核验失败 (HTTP ${res.status})`);
      }
      const st = data.status;
      const msg = st?.remoteStepVerified
        ? `已核验 PR 目标分支 ${st.prBaseBranch || targetBranch} 与冻结提交 ${st.prHeadSha?.slice(0, 8) || ''}`
        : `本地冻结版本已核验（目标分支 ${st?.prBaseBranch || targetBranch || '-'} · commit ${st?.prHeadSha?.slice(0, 8) || ''} · tree ${st?.prTreeSha?.slice(0, 8) || ''}，远端步骤未验）`;
      setPrVerifyMsg(msg);
      onNotify?.(msg);
    } catch (err) {
      setPrVerifyErr(err instanceof Error ? err.message : String(err));
    } finally {
      setPrVerifyBusy(false);
    }
  };

  const createGitHubPR = async () => {
    if (prCreateBusy || disabled) return;
    setPrCreateBusy(true);
    setPrVerifyErr('');
    setPrVerifyMsg('');
    try {
      const res = await fetch(
        `${apiBase}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/${encodeURIComponent(candidate.id)}/pr-verify`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            createRemotePr: true,
            ...(targetBranch ? { targetBranch } : {}),
          }),
        },
      );
      const data = (await res.json().catch(() => ({}))) as CandidatePRProgressResponse;
      if (data.status) setPrStatus(data.status);
      if (!res.ok || !data.ok) {
        throw new Error(data.error || `推送分支并创建 GitHub PR 失败 (HTTP ${res.status})`);
      }
      const st = data.status;
      const prLabel = st?.prNumber ? `PR #${st.prNumber}` : 'GitHub PR';
      const msg = st?.duplicateBlocked
        ? `已关联现有 ${prLabel}（${st.sourceBranch || ''} → ${st.prBaseBranch || targetBranch} · commit ${st.prHeadSha?.slice(0, 8) || ''}）`
        : `已推送冻结分支并创建 ${prLabel}（${st?.sourceBranch || ''} → ${st?.prBaseBranch || targetBranch} · commit ${st?.prHeadSha?.slice(0, 8) || ''}）`;
      setPrVerifyMsg(msg);
      onNotify?.(msg);
      await onRefreshTopic().catch(() => {});
    } catch (err) {
      setPrVerifyErr(err instanceof Error ? err.message : String(err));
    } finally {
      setPrCreateBusy(false);
    }
  };

  const whatChanged =
    candidate.evidenceSummary?.trim() ||
    outcomeSummary?.trim() ||
    '本轮候选版本已提交，可点击立即体验核对效果。';
  const howToTry =
    (topic as CollabTopic & { acceptanceCriteria?: string }).acceptanceCriteria?.trim() ||
    '点击「立即体验」在隔离应用环境中操作首屏、翻页、刷新、提交与重置，验证原问题已解决且正常流程可用。';
  const isSuperseded = Boolean(candidate.invalidatedByCandidateId);
  const previewLaunchUrl = resolvePreviewLaunchUrl(apiBase, previewState);
  const iframePreviewUrl = resolvePreviewIframeUrl(previewState, previewLaunchUrl);
  const externalPreviewUrl =
    previewState?.state === 'running' || previewState?.running
      ? resolveExternalPreviewUrl(previewState.externalLaunchUrl, previewLaunchUrl)
      : '';
  const fullscreen = previewFullscreen && !!iframePreviewUrl;

  const ruleCandidate = detail
    ? deriveReusableRuleCandidate({
        topicTitle: topic.title,
        candidateCount: detail.deliverySheet?.candidates?.length ?? 1,
        currentVersionLabel: candidate.versionLabel,
        currentEvidenceSummary: candidate.evidenceSummary,
        receipts: detail.deliverySheet?.acceptanceReceipts ?? candidate.receipts,
        entries: detail.entries,
      })
    : null;
  const ruleKey = `${topic.id}:${candidate.id}:${ruleCandidate?.sourceEntryId || ''}`;
  const showRuleCandidate = Boolean(
    ruleCandidate?.eligible && skippedRuleKey !== ruleKey && !disabled && topic.projectId,
  );

  const approveRuleCandidate = async () => {
    if (!ruleCandidate?.eligible || ruleBusy || busy || disabled) return;
    setRuleBusy(true);
    setRuleErr('');
    setRuleMsg('');
    try {
      const res = await api.promoteCollabTopicRule(base, topic.id, {
        ...(ruleCandidate.sourceEntryId ? { sourceEntryId: ruleCandidate.sourceEntryId } : {}),
        scope: 'project',
        title: ruleCandidate.suggestedTitle,
        content: ruleCandidate.suggestedContent,
        approve: true,
      });
      setSkippedRuleKey(ruleKey);
      await onRefreshTopic().catch(() => {});
      const msg = `已由授权成员确认沉淀为团队规则（v${res.item?.version || 1}），可在团队知识库查看来源`;
      setRuleMsg(msg);
      onNotify?.(msg);
    } catch (err) {
      setRuleErr(err instanceof Error ? err.message : String(err));
    } finally {
      setRuleBusy(false);
    }
  };

  return (
    <section
      data-wb="business-acceptance-card"
      data-preview-open={previewOpen ? 'true' : 'false'}
      className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-3"
    >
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
          <span
            data-wb="delivery-progress-badge"
            className="rounded bg-[var(--muted)] px-2 py-0.5 text-[11px] font-medium"
          >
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
        <div
          data-wb="delivery-progress-steps"
          className="mt-2 flex flex-wrap items-center gap-1.5 text-[11px]"
        >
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

      <div data-wb="acceptance-actions" className="mt-2.5 flex flex-wrap items-center gap-2">
        <button
          type="button"
          data-wb="launch-candidate-preview"
          disabled={disabled || previewBusy}
          onClick={() => void launchPreview(previewEntryPath)}
        >
          {previewBusy
            ? '正在准备隔离体验…'
            : previewOpen && previewState?.running
              ? '重新进入体验'
              : '▶ 立即体验'}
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
          disabled={disabled || isSuperseded}
          onClick={onOpenSignoff}
          title={isSuperseded ? '旧版本卡片不可签收当前新版' : undefined}
        >
          {signed
            ? '查看签收记录'
            : returned
              ? '已退回 · 查看交付单'
              : canSign
                ? '签收当前版'
                : '查看复核与签收'}
        </button>
        {prStatus?.prUrl ? (
          <button
            type="button"
            data-wb="open-github-pr-btn"
            onClick={() => openExternalURL(prStatus.prUrl!)}
            className="inline-flex items-center gap-1 rounded border border-[var(--success)]/60 bg-[var(--success)]/15 px-2 py-0.5 font-medium"
          >
            <ExternalLinkIcon size={12} />
            查看 GitHub PR{prStatus.prNumber ? ` #${prStatus.prNumber}` : ''}
          </button>
        ) : (
          !isSuperseded && (signed || Boolean(extended.frozenCommitSha)) && (
            <button
              type="button"
              data-wb="create-github-pr-btn"
              disabled={disabled || prCreateBusy || prVerifyBusy}
              onClick={() => void createGitHubPR()}
              className={
                signed
                  ? 'rounded border border-[var(--primary)] bg-[var(--primary)] px-2 py-0.5 font-medium text-[var(--primary-foreground)]'
                  : undefined
              }
            >
              {prCreateBusy ? '正在推送分支并创建 PR…' : '一键推送 GitHub 并创建 PR'}
            </button>
          )
        )}
        {signed && (
          <button
            type="button"
            data-wb="verify-frozen-pr-btn"
            disabled={disabled || prVerifyBusy || prCreateBusy}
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
            工作区：
            <code>{takeoverState.worktree?.path || takeoverState.verification.worktreePath}</code>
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

      {(takeoverError ||
        (takeoverState?.verification && !takeoverState.verification.canStartV2)) && (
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
          {prStatus?.prUrl && (
            <>
              {' · '}
              <button
                type="button"
                className="underline"
                onClick={() => openExternalURL(prStatus.prUrl!)}
              >
                {prStatus.prUrl}
              </button>
            </>
          )}
        </p>
      )}
      {prVerifyErr && (
        <p
          role="alert"
          data-wb="pr-verify-err"
          className="mt-2 text-[11.5px] text-[var(--destructive)]"
        >
          GitHub PR 操作未通过：{prVerifyErr}
        </p>
      )}

      {previewNotice && (
        <p data-wb="preview-notice" className="mt-2 text-[11.5px] opacity-80">
          {previewNotice}
        </p>
      )}
      {previewError && (
        <p
          role="alert"
          data-wb="preview-error"
          className="mt-2 text-[12px] text-[var(--destructive)]"
        >
          隔离预览受阻：{previewError}（不会自动跳转到系统浏览器冒充通过）
        </p>
      )}

      {previewOpen && previewState?.state === 'queued' && (
        <div
          data-wb="preview-queue-notice"
          className="mt-2.5 rounded border border-[var(--warning)]/50 p-2.5 text-[12px]"
        >
          <p>
            当前设备预览名额已满（活跃预览：
            <code>{previewState.activeCandidateId || '其他版本'}</code>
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

      {previewOpen && (iframePreviewUrl || externalPreviewUrl) && (
        <>
          {fullscreen && (
            <button
              type="button"
              aria-label="退出预览全屏"
              data-wb="preview-fullscreen-backdrop"
              onClick={() => setPreviewFullscreen(false)}
            />
          )}
          <div
            data-wb="isolated-app-preview"
            data-fullscreen={fullscreen ? 'true' : 'false'}
            className="mt-2.5 overflow-hidden rounded-lg border border-[var(--border)]"
          >
            <div
              data-wb="preview-toolbar"
              className="flex flex-wrap items-center justify-between gap-1.5 border-b border-[var(--border)] bg-[var(--muted)]/50 px-2.5 py-1.5 text-[11.5px]"
            >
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
              <div className="flex flex-wrap items-center gap-1">
                <button
                  type="button"
                  data-wb="preview-open-external"
                  disabled={previewBusy || !externalPreviewUrl}
                  onClick={() => void openPreviewInBrowser()}
                >
                  在浏览器打开体验 ↗
                </button>
                {iframePreviewUrl && (
                  <button
                    type="button"
                    data-wb="preview-fullscreen-toggle"
                    onClick={() => setPreviewFullscreen((v) => !v)}
                    className="inline-flex items-center gap-1"
                  >
                    {previewFullscreen ? (
                      <>
                        <Minimize2Icon size={12} />
                        退出全屏
                      </>
                    ) : (
                      <>
                        <Maximize2Icon size={12} />
                        展开全屏
                      </>
                    )}
                  </button>
                )}
                <button
                  type="button"
                  disabled={previewBusy}
                  onClick={() => void launchPreview(previewEntryPath)}
                >
                  刷新
                </button>
                <button
                  type="button"
                  disabled={previewBusy}
                  onClick={() => void resetMyPreviewData()}
                >
                  重置我的体验数据
                </button>
                <button type="button" disabled={previewBusy} onClick={() => void stopPreview()}>
                  释放名额
                </button>
                <button type="button" onClick={() => updatePreviewOpen(false)}>
                  收起
                </button>
              </div>
            </div>
            {iframePreviewUrl && (
              <div data-wb="preview-stage">
                <iframe
                  key={`${candidate.id}:${previewNonce}`}
                  title={`隔离应用预览 · ${candidate.versionLabel}`}
                  data-wb="isolated-app-preview-frame"
                  src={iframePreviewUrl}
                  sandbox="allow-scripts allow-forms allow-same-origin"
                  referrerPolicy="no-referrer"
                />
              </div>
            )}
          </div>
        </>
      )}

      {showRuleCandidate && ruleCandidate && (
        <div
          data-wb="skippable-rule-candidate"
          className="mt-2.5 rounded-lg border border-[var(--border)] bg-[var(--muted)]/40 p-2.5 text-[12px]"
        >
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
              disabled={busy || ruleBusy}
              onClick={() => void approveRuleCandidate()}
            >
              {ruleBusy ? '正在沉淀…' : '确认沉淀为团队规则'}
            </button>
            <button type="button" onClick={() => setSkippedRuleKey(ruleKey)}>
              暂不沉淀（跳过）
            </button>
          </div>
        </div>
      )}
      {ruleMsg && (
        <p role="status" data-wb="rule-promote-ok" className="mt-2 text-[11.5px] text-[var(--success)]">
          ✓ {ruleMsg}
        </p>
      )}
      {ruleErr && (
        <p role="alert" data-wb="rule-promote-err" className="mt-2 text-[11.5px] text-[var(--destructive)]">
          沉淀规则失败：{ruleErr}
        </p>
      )}
    </section>
  );
}
