import { useEffect, useImperativeHandle, useRef, useState, type Ref } from 'react';
import {
  BookMarkedIcon,
  CheckCircle2Icon,
  ChevronRightIcon,
  RefreshCwIcon,
  ShieldCheckIcon,
  TriangleAlertIcon,
} from 'lucide-react';
import {
  Button,
  Input,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Textarea,
} from '../adapters/ui';
import { randomUUID } from '../adapters/utils';
import { webuddyCompanionApi as api, type CollabTopicDetail, type DeliveryEnv } from '../client';
import type { TMHImpactReport, TraceReplayRow, WorkItemConfirmChallenge, WorkItemPolicy, WorkItemROI } from '../../lib/types';
import {
  candidateChip,
  deliverySheet,
  environments,
  legacyAcceptance,
  registerCandidate,
  stagesOf,
  type Candidate,
} from '../state/deliverySheet';
import {
  canClickFormalReviewApprove,
  extractCandidateId,
  triggerBestEffortLocalFreeze,
} from '../state/studioFocusHelpers';
import { deriveDeliverySheetPhase, recheckCollabTopicEnv } from '../state/unifiedTakeover';

export function CandidateChip({ detail }: { detail: CollabTopicDetail | undefined }) {
  const view = deliverySheet(detail);
  const text = candidateChip(view);
  return text ? (
    <span
      data-wb="candidate-chip"
      data-tone={view.returned || view.formalReviewBlocked ? 'warn' : view.signed ? 'done' : 'pending'}
    >
      {text}
    </span>
  ) : null;
}

const receiptLabel = {
  tech_ready: '技术就绪',
  returned: '退回返工',
  business_accepted: '确认通过',
};

const verificationLabel = {
  passed: '通过',
  failed: '未通过',
  unverified: '未验证',
  accepted_with_exception: '带例外',
};

function Evidence({
  candidate: c,
  history = false,
  entryIds,
}: {
  candidate: Candidate;
  history?: boolean;
  entryIds: ReadonlySet<string>;
}) {
  return (
    <div data-wb="candidate-evidence">
      <div data-wb="candidate-badge">
        <strong>{c.versionLabel}</strong>
        <code>{c.commitOrRef}</code>
        <span>{c.legacyEnv ?? environments[c.targetEnv]}</span>
        {history && !c.legacyEnv && <span>{verificationLabel[c.verificationStatus]}</span>}
        {(c.needsReverify || c.stale) && <b>需复验</b>}
      </div>
      {c.evidenceSummary && <p>{c.evidenceSummary}</p>}
      {(c.artifactsTotal ?? 0) > 0 && (
        <span data-wb="artifact-completeness">
          {c.artifactsComplete
            ? c.artifactsOmittedCount && c.patchDownloadUrl
              ? `文件取回：已单独上传 ${c.artifactsDownloadable ?? 0}/${c.artifactsTotal} 个，另附完整变更补丁`
              : `文件取回：全部 ${c.artifactsDownloadable ?? c.artifactsTotal}/${c.artifactsTotal} 个改动文件可下载`
            : `文件取回：已单独上传 ${c.artifactsDownloadable ?? 0}/${c.artifactsTotal} 个（其余 ${c.artifactsOmittedCount ?? 0} 个超限未单独上传${c.gitFetchHint ? ` · ${c.gitFetchHint}` : ''}）`}
          {c.patchDownloadUrl && (
            <>
              {' · '}
              <a href={c.patchDownloadUrl} download="changes.patch">
                下载完整补丁 ↗
              </a>
            </>
          )}
        </span>
      )}
      {(c.appliedRules?.length ?? 0) > 0 && (
        <details>
          <summary>已应用 {c.appliedRules!.length} 条已批准规则（点击展开来源）</summary>
          {c.appliedRules!.map((r) => (
            <span key={`${r.id}@${r.version}`}>
              <code>
                {r.id}@v{r.version || 1}
              </code>{' '}
              {r.title}
              {r.approvedBy ? ` · 审批人：${r.approvedBy}` : ''}
            </span>
          ))}
        </details>
      )}
      {entryIds.has(c.id) && (
        <a
          href={`#entry-${c.id}`}
          onClick={(event) => {
            event.preventDefault();
            const target = event.currentTarget.ownerDocument.getElementById(`entry-${c.id}`);
            const discussion = target?.closest('details');
            if (discussion) discussion.open = true;
            target?.focus();
          }}
        >
          {c.legacyEnv ? '查看回执' : '查看登记记录'}
        </a>
      )}
      {(c.reverifyReason || c.invalidationReason) && (
        <span>{c.reverifyReason || c.invalidationReason}</span>
      )}
      {c.reverifyItems?.map((item) => (
        <span key={item.previousCandidateId + ':' + item.item}>
          {item.resolved ? '已复验' : '待复验'} · {item.item} · {item.reason}
        </span>
      ))}
      {c.autoTestRuns?.map((run) => (
        <span key={run.id}>
          {run.caseTitle || run.caseId} · {run.status}
        </span>
      ))}
      {c.receipts?.map((r) => (
        <span key={r.id}>
          {receiptLabel[r.stage]} · {r.actorName}
          {!c.legacyEnv && ' · ' + environments[r.env]}
          {r.note && ' · ' + r.note}
        </span>
      ))}
      {history && c.codeReview?.warning && <span>{c.codeReview.warning}</span>}
    </div>
  );
}

function focusDrawer(node: HTMLFormElement | null) {
  node?.querySelector<HTMLElement>('input:not([type=hidden]),textarea,button')?.focus();
}

const envOptions = Object.entries(environments).map(([value, label]) => ({ value, label }));
type Drawer = 'register' | 'return' | 'signoff' | 'sample' | 'target' | 'formal_review' | 'promote_rule';
export type SheetHandle = {
  openSignoff: () => void;
  openDelivery: () => void;
};

export function DeliverySheetPanel({
  base,
  detail,
  offline,
  defaultOpen = false,
  signOnOpen = false,
  onChanged,
  onSignoffSuccess,
  ref,
}: {
  base: string;
  detail: CollabTopicDetail;
  offline: boolean;
  defaultOpen?: boolean;
  signOnOpen?: boolean;
  onChanged: () => Promise<unknown>;
  onSignoffSuccess?: (candidateId?: string) => void;
  ref?: Ref<SheetHandle>;
}) {
  const view = deliverySheet(detail);
  const phase = deriveDeliverySheetPhase(detail);
  const {
    current,
    history,
    active,
    returned,
    legacy,
    review,
    formalReview,
    formalReviewRequired,
    formalReviewApproved,
    formalReviewBlocked,
    canSign,
  } = view;
  const canFormalReview = canClickFormalReviewApprove(detail);
  const entryIds = new Set(detail.entries.map((entry) => entry.id));
  const stages = current && stagesOf(current);
  const [open, setOpen] = useState(defaultOpen || phase.autoOpen);
  const panel = useRef<HTMLDetailsElement>(null);
  const [drawer, setDrawer] = useState<{ kind: Drawer; id: string | undefined } | null>(
    signOnOpen && canSign ? { kind: 'signoff', id: current?.id } : null,
  );
  const [busy, setBusy] = useState(false);
  const [recheckingEnv, setRecheckingEnv] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [env, setEnv] = useState<DeliveryEnv>(signOnOpen && stages ? stages.env : 'local_sample');
  const [ruleScope, setRuleScope] = useState<'project' | 'org'>('project');
  const [adeBusy, setAdeBusy] = useState(false);
  const [tmhReport, setTmhReport] = useState<TMHImpactReport | null>(null);
  const [traceRows, setTraceRows] = useState<TraceReplayRow[] | null>(null);
  const [roiReport, setRoiReport] = useState<WorkItemROI | null>(null);
  const [vscodeInfo, setVscodeInfo] = useState<{ readOnly: boolean; url: string } | null>(null);
  const [abaPending, setAbaPending] = useState<{
    action: 'review_approve' | 'review_return' | 'signoff_accept' | 'signoff_return';
    candidateId: string;
    versionLabel: string;
    challenge: WorkItemConfirmChallenge;
    env: DeliveryEnv;
    stage: 'tech_ready' | 'business_accepted' | 'returned';
    note: string;
  } | null>(null);

  const curPolicy: WorkItemPolicy = {
    ...(detail.topic.policy || {}),
  };

  const togglePolicy = async (key: 'requireHumanReview' | 'requireHeteroAi' | 'scheduleEnabled') => {
    if (adeBusy || offline) return;
    setAdeBusy(true);
    setError('');
    try {
      await api.updateWorkItemPolicy(base, detail.topic.id, {
        ...curPolicy,
        [key]: !curPolicy[key],
      });
      setNotice('工作项策略已更新');
      await onChanged();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setAdeBusy(false);
    }
  };

  const confirmAndSubmitABA = async () => {
    if (busy || !abaPending) return;
    setBusy(true);
    setError('');
    try {
      if (abaPending.action === 'review_approve' || abaPending.action === 'review_return') {
        await api.recordFormalReview(base, detail.topic.id, {
          requestId: randomUUID(),
          candidateId: abaPending.candidateId,
          decision: abaPending.action === 'review_approve' ? 'approved' : 'returned',
          note: abaPending.note || (abaPending.action === 'review_approve' ? '复核通过' : '复核退回'),
          expectedContextVersion: abaPending.challenge.contextVersion,
          expectedDecisionRevision: abaPending.challenge.decisionRevision,
          expectedRound: abaPending.challenge.round,
          challenge: abaPending.challenge,
        });
        setNotice(
          abaPending.action === 'review_approve'
            ? `已完成 ${abaPending.versionLabel} 正式复核通过`
            : `已退回 ${abaPending.versionLabel} 复核意见`,
        );
      } else {
        await api.submitDeliveryAcceptance(base, detail.topic.id, {
          candidateId: abaPending.candidateId,
          stage: abaPending.stage,
          env: abaPending.env,
          note: abaPending.note,
          challenge: abaPending.challenge,
        });
        if (abaPending.action === 'signoff_return') {
          setNotice(`已退回 ${abaPending.versionLabel}`);
          void api.pollCollabCommands(base).catch(() => {});
        }
      }
      const cid = abaPending.candidateId;
      setAbaPending(null);
      setDrawer(null);
      try {
        await onChanged();
      } catch {
        setError('已保存，刷新失败，请重新读取交付单。');
      } finally {
        onSignoffSuccess?.(cid);
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  useEffect(() => {
    if (phase.autoOpen) setOpen(true);
  }, [phase.autoOpen, detail.topic.id]);

  const handleRecheckEnv = async () => {
    if (busy || recheckingEnv || offline || !phase.envBlock?.canRecheck) return;
    setRecheckingEnv(true);
    setError('');
    setNotice('');
    try {
      const res = await recheckCollabTopicEnv({
        base,
        topic: detail.topic,
        deviceId: phase.envBlock.deviceId || undefined,
        tool: phase.envBlock.tool || undefined,
        requestId: randomUUID(),
        api,
      });
      setNotice(
        res.message ||
          (res.deviceOnline
            ? '已触发执行环境重新检查，恢复后将仅续跑原任务一次（不消耗新预算）'
            : '执行设备暂未在线，设备上线后请重新检查'),
      );
      await onChanged().catch(() => {});
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRecheckingEnv(false);
    }
  };

  const kind = drawer?.kind;
  const verifying = kind === 'sample' || kind === 'target';
  const register = kind === 'register';
  const blocked = offline || !!detail.deliveryError;

  const start = (action: Drawer) => {
    setOpen(true);
    setError('');
    setNotice('');
    setDrawer({ kind: action, id: current?.id });
    setEnv(
      action === 'sample'
        ? 'local_sample'
        : action === 'register' || action === 'return'
          ? (current?.targetEnv ?? 'local_sample')
          : (stages?.env ?? 'local_sample'),
    );
  };

  useImperativeHandle(ref, () => ({
    openSignoff() {
      if (!busy && !blocked && canSign && !drawer) start('signoff');
      else if (!busy && !blocked && active && canFormalReview && !drawer) {
        start('formal_review');
      } else setOpen(true);
      panel.current?.scrollIntoView({ block: 'nearest' });
    },
    openDelivery() {
      setOpen(true);
      if (!busy && !blocked && active && canFormalReview && !drawer) {
        start('formal_review');
      }
      panel.current?.scrollIntoView({ block: 'nearest' });
    },
  }));

  const submit = async (form: HTMLFormElement, failed: boolean) => {
    if (busy || blocked || !drawer) return;
    if (
      kind !== 'promote_rule' &&
      (drawer.id !== current?.id ||
        (!register && !active) ||
        (kind === 'signoff' && !canSign) ||
        (kind === 'formal_review' && !canFormalReview))
    ) {
      setError('当前候选已更新，请取消后重新核对。');
      return;
    }
    const data = new FormData(form);
    const field = (key: string) => String(data.get(key) ?? '').trim();
    const note = field('note');
    const returning = kind === 'return' || failed;

    if (kind === 'promote_rule') {
      const ruleTitle = field('ruleTitle') || detail.topic.title;
      const ruleContent = field('ruleContent') || current?.evidenceSummary || detail.topic.docMarkdown;
      if (!ruleTitle || !ruleContent) {
        setError('请填写规则标题与规则正文');
        return;
      }
      setBusy(true);
      setError('');
      try {
        const res = await api.promoteCollabTopicRule(base, detail.topic.id, {
          scope: ruleScope,
          title: ruleTitle,
          content: ruleContent,
          acceptanceCheck: field('acceptanceCheck') || undefined,
          approve: true,
        });
        setDrawer(null);
        setNotice(`已沉淀并批准团队规则「${res.item?.title || ruleTitle}」(v${res.item?.version || 1})`);
        await onChanged().catch(() => {});
      } catch (e) {
        setError(e instanceof Error ? e.message : String(e));
      }
      setBusy(false);
      return;
    }

    if ((returning || register) && !note) {
      setError(register ? '请填写变更摘要' : '请填写退回原因');
      return;
    }
    if (register && !field('ref')) {
      setError('请填写 Commit 或版本引用');
      return;
    }
    if (register && !legacy && !field('treeSha')) {
      setError('请填写 Tree SHA（可通过 git rev-parse HEAD^{tree} 获取）');
      return;
    }

    setBusy(true);
    setError('');
    setNotice('');
    try {
      if (register) {
        const created = await registerCandidate(base, detail.topic.id, {
          commitOrRef: field('ref'),
          treeSha: field('treeSha') || undefined,
          versionLabel: field('version') || undefined,
          targetEnv: env,
          evidenceSummary: note,
          reviewId: field('review') || undefined,
        });
        const createdId = extractCandidateId(created);
        if (createdId && base) {
          void triggerBestEffortLocalFreeze({
            apiBase: base,
            topicId: detail.topic.id,
            candidateId: createdId,
            projectId: detail.topic.projectId || detail.deliverySheet?.topic?.projectId,
            repositoryId: detail.topic.repositoryId || detail.deliverySheet?.topic?.repositoryId,
            versionLabel: created?.versionLabel || field('version') || undefined,
            targetBranch: detail.topic.baseBranch || detail.deliverySheet?.topic?.baseBranch,
            handoffMarkdown: note,
            onFrozen: () => onChanged(),
          });
        }
      } else if (kind === 'formal_review' && current) {
        const reviewAction = failed ? 'review_return' : 'review_approve';
        if (reviewAction === 'review_return' && !note) {
          setError('退回复核时请填写修改说明');
          setBusy(false);
          return;
        }
        const challenge = await api.createConfirmChallenge(base, detail.topic.id, current.id, reviewAction);
        setAbaPending({
          action: reviewAction,
          candidateId: current.id,
          versionLabel: current.versionLabel || current.id,
          challenge,
          env,
          stage: 'returned',
          note: note || (reviewAction === 'review_approve' ? '复核通过' : ''),
        });
        setBusy(false);
        return;
      } else if (current) {
        if (legacy) {
          await legacyAcceptance(base, detail.topic.id, current.id, returning, note);
        } else if (returning) {
          const challenge = await api.createConfirmChallenge(base, detail.topic.id, current.id, 'signoff_return');
          setAbaPending({
            action: 'signoff_return',
            candidateId: current.id,
            versionLabel: current.versionLabel || current.id,
            challenge,
            env,
            stage: 'returned',
            note,
          });
          setBusy(false);
          return;
        } else {
          const challenge = await api.createConfirmChallenge(base, detail.topic.id, current.id, 'signoff_accept');
          setAbaPending({
            action: 'signoff_accept',
            candidateId: current.id,
            versionLabel: current.versionLabel || current.id,
            challenge,
            env,
            stage: verifying ? 'tech_ready' : 'business_accepted',
            note,
          });
          setBusy(false);
          return;
        }
      } else if (returning) {
        await api.followUpCollabTopic(base, detail.topic.id, {
          feedback: note,
          requestId: randomUUID(),
        });
        void api.pollCollabCommands(base).catch(() => {});
      }
      setDrawer(null);
      const notifySignoff =
        kind === 'signoff' ||
        kind === 'formal_review' ||
        kind === 'sample' ||
        kind === 'target' ||
        kind === 'return';
      try {
        await onChanged();
      } catch {
        setError('已保存，刷新失败，请重新读取交付单。');
      } finally {
        if (notifySignoff) {
          onSignoffSuccess?.(current?.id);
        }
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
    setBusy(false);
  };

  const sampled = review?.spotCheckOnly || !!review?.blindSpotSpotChecked;
  const warning = review?.blindSpotUnacknowledged
    ? review.warning || '存在还没有人检查的风险，暂不能确认通过'
    : formalReviewBlocked
      ? formalReview?.invalidReason ||
        `当前任务已指定正式复核人（${formalReview?.reviewerName || detail.topic.reviewerName || '复核人'}），需先复核通过后再签收`
      : sampled
        ? ['关联评审为抽查', review?.warning, review?.endorsement].filter(Boolean).join(' · ')
        : review?.warning ||
          (!legacy &&
          kind === 'signoff' &&
          (!stages?.sample.startsWith('通过') || !stages.target.startsWith('通过'))
            ? '样例或目标环境尚未标记通过，确认通过即认可当前版本'
            : '');

  const ready = stages?.sample.startsWith('通过') && stages.target.startsWith('通过');
  const canVerify = active && !legacy && !blocked && !drawer && !busy;

  return (
    <details
      data-wb="delivery-sheet"
      ref={panel}
      open={open}
      onToggle={(e) => setOpen(e.currentTarget.open)}
      onKeyDown={(e) => {
        if (e.key === 'Escape' && drawer && !e.nativeEvent.isComposing) {
          e.preventDefault();
          if (!busy) {
            setDrawer(null);
            setError('');
          }
        }
      }}
    >
      <summary>
        <ChevronRightIcon size={15} />
        交付单
        {phase.kind === 'env_blocked' && (
          <small data-wb="env-blocked-badge">{phase.summaryBadge}</small>
        )}
        {current ? (
          <CandidateChip detail={detail} />
        ) : (
          phase.kind !== 'env_blocked' && (
            <small>
              {offline ? '离线画布' : detail.deliveryError ? '暂不可用' : phase.summaryBadge}
            </small>
          )
        )}
      </summary>
      <div data-wb="sheet-body">
        {!offline && !detail.deliveryError && phase.kind === 'env_blocked' && phase.envBlock && (
          <div
            data-wb="env-blocked-panel"
            role="status"
            className="rounded-md border border-[var(--wb-warning)]/40 bg-[var(--wb-warning)]/5 p-2.5 text-[12.5px]"
          >
            <div className="flex items-center gap-1.5 font-medium text-[var(--wb-warning)]">
              <TriangleAlertIcon size={14} />
              <span>
                {phase.envBlock.canRecheck
                  ? `执行环境诊断 · ${phase.envBlock.errorClass}${
                      phase.envBlock.deviceName ? ` · ${phase.envBlock.deviceName}` : ''
                    }`
                  : phase.headline}
              </span>
            </div>
            <p className="mt-1 mb-0">
              {phase.envBlock.canRecheck ? phase.envBlock.summary : phase.description}
            </p>
            {phase.envBlock.canRecheck && phase.envBlock.diagnostic && (
              <pre
                data-wb="env-diagnostic"
                className="mt-1.5 max-h-28 overflow-auto whitespace-pre-wrap break-all rounded bg-black/5 p-2 text-[11.5px] font-mono"
              >
                {phase.envBlock.diagnostic}
              </pre>
            )}
            {phase.envBlock.canRecheck && (
              <div className="mt-2 flex items-center gap-2">
                <Button
                  size="sm"
                  variant="default"
                  data-wb="env-recheck-btn"
                  disabled={busy || recheckingEnv}
                  onClick={() => void handleRecheckEnv()}
                >
                  <RefreshCwIcon size={14} className={recheckingEnv ? 'animate-spin' : ''} />
                  {recheckingEnv ? '正在重新检查…' : '重新检查并继续'}
                </Button>
                <small className="opacity-75">
                  仅在环境恢复后续跑原任务一次，未恢复不消耗新轮次预算
                </small>
              </div>
            )}
          </div>
        )}
        {offline ? (
          <span>离线画布 · 联网后可同步任务与交付状态</span>
        ) : detail.deliveryError ? (
          <span role="alert">{detail.deliveryError}</span>
        ) : (
          !current && (
            <div data-wb="delivery-empty-status" data-phase={phase.kind}>
              {phase.kind !== 'env_blocked' && (
                <>
                  <div className="flex flex-wrap items-center gap-2 text-[13px] font-medium">
                    <span>{phase.headline}</span>
                    {phase.executionModeLabel && (
                      <small className="opacity-75">· {phase.executionModeLabel}</small>
                    )}
                    {phase.retryAttempt > 0 && (
                      <small className="opacity-75">· 执行尝试 {phase.retryAttempt} 次（未产出交付版本）</small>
                    )}
                  </div>
                  <p className="m-0 text-[12.5px] opacity-85">{phase.description}</p>
                </>
              )}
              {phase.kind !== 'discussion' && (
                <div
                  data-wb="dispatch-stages"
                  className="mt-1.5 flex flex-wrap gap-1.5 text-[11.5px]"
                >
                  {(
                    [
                      ['设备在线', phase.stages.deviceOnline],
                      ['检测到 CLI', phase.stages.cliDetected],
                      ['工具已初始化', phase.stages.toolInitialized],
                      ['模型执行中', phase.stages.modelRunning],
                      ['已交付', phase.stages.delivered],
                    ] as const
                  ).map(([label, ok]) => (
                    <span
                      key={label}
                      data-stage-ok={ok ? 'true' : 'false'}
                      className="rounded border border-[var(--wb-line)] px-1.5 py-0.5"
                    >
                      {ok ? '✓' : '·'} {label}
                    </span>
                  ))}
                </div>
              )}
            </div>
          )
        )}
        {current && stages && (
          <>
            <Evidence candidate={current} entryIds={entryIds} />
            {(formalReviewRequired || formalReview) && (
              <div
                data-wb="formal-review"
                data-status={
                  formalReviewApproved
                    ? 'approved'
                    : formalReview?.status === 'invalidated'
                      ? 'invalidated'
                      : formalReview?.status || 'pending'
                }
              >
                <div data-wb="formal-review-head">
                  <span className="inline-flex items-center gap-1.5 font-medium">
                    {formalReviewApproved ? (
                      <CheckCircle2Icon size={15} />
                    ) : (
                      <ShieldCheckIcon size={15} />
                    )}
                    正式复核 · {formalReview?.reviewerName || detail.topic.reviewerName || '复核人'}
                  </span>
                  <small>
                    {formalReviewApproved
                      ? `已复核通过${formalReview?.versionLabel ? ` (${formalReview.versionLabel})` : ''}`
                      : formalReview?.status === 'invalidated'
                        ? '已失效 · 需重审'
                        : '待复核'}
                  </small>
                </div>
                {formalReview?.note && <p className="text-[12.5px] m-0">{formalReview.note}</p>}
                {formalReview?.invalidReason && (
                  <small className="text-[var(--wb-warning)]">{formalReview.invalidReason}</small>
                )}
              </div>
            )}
            <div data-wb="verification-strip">
              {(['sample', 'target', 'signoff'] as const).map((step) => {
                const value =
                  step === 'signoff'
                    ? view.signed
                      ? '已确认通过'
                      : returned
                        ? '已退回'
                        : formalReviewBlocked
                          ? '等待复核通过'
                          : '待确认通过'
                    : stages[step];
                const enabled =
                  canVerify &&
                  step !== 'signoff' &&
                  (!value.startsWith('通过') || current.needsReverify) &&
                  (step === 'sample' ||
                    current.targetEnv !== 'local_sample' ||
                    stages.sample.startsWith('通过'));
                return (
                  <button
                    key={step}
                    type="button"
                    disabled={!enabled}
                    data-state={
                      value.startsWith('通过') || value === '已确认通过'
                        ? 'pass'
                        : value === '未通过' || value === '已退回'
                          ? 'fail'
                          : 'pending'
                    }
                    onClick={() => start(step)}
                  >
                    {step === 'sample' ? '样例' : step === 'target' ? '目标环境' : '确认通过'}
                    <span>{value}</span>
                  </button>
                );
              })}
            </div>
            {view.gap && <span data-wb="delivery-gap">{view.gap}</span>}
            {warning && (
              <div data-wb="sheet-warning">
                <TriangleAlertIcon size={14} />
                {warning}
              </div>
            )}
          </>
        )}
        {!offline && (
          <div data-wb="sheet-actions">
            {detail.deliveryError || (error && !drawer) ? (
              <Button
                size="sm"
                variant="ghost"
                onClick={() =>
                  void onChanged()
                    .then(() => setError(''))
                    .catch((e) => setError(String(e)))
                }
              >
                重新读取
              </Button>
            ) : (
              !drawer && (
                <>
                  {(current || phase.showManualRegister) && (
                    <Button
                      size="sm"
                      variant={returned ? 'default' : 'ghost'}
                      disabled={busy}
                      onClick={() => start('register')}
                    >
                      {current ? '登记新候选' : '登记首个候选'}
                    </Button>
                  )}
                  {active && canFormalReview && (
                    <Button
                      size="sm"
                      variant="default"
                      disabled={busy}
                      onClick={() => start('formal_review')}
                    >
                      <ShieldCheckIcon size={14} />
                      复核通过
                    </Button>
                  )}
                  {active && (
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={busy}
                      onClick={() => start('return')}
                    >
                      退回返工
                    </Button>
                  )}
                  {!!review?.blindSpotUnacknowledged && (
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={busy}
                      onClick={() => void onChanged().catch((e) => setError(String(e)))}
                    >
                      刷新评审
                    </Button>
                  )}
                  {active && !review?.blindSpotUnacknowledged && (
                    <Button
                      size="sm"
                      variant={ready && canSign ? 'default' : 'ghost'}
                      disabled={busy || !canSign}
                      onClick={() => start('signoff')}
                    >
                      {view.awaitingNextEnv ? '记录下一环境验收' : '确认通过'}
                    </Button>
                  )}
                  {(view.signed || current) && (
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={busy}
                      onClick={() => start('promote_rule')}
                    >
                      <BookMarkedIcon size={14} />
                      沉淀为团队规则
                    </Button>
                  )}
                </>
              )
            )}
          </div>
        )}
        {drawer && !blocked && (
          <form
            data-wb="sheet-form"
            key={kind}
            ref={focusDrawer}
            onSubmit={(e) => {
              e.preventDefault();
              void submit(
                e.currentTarget,
                e.nativeEvent.submitter?.getAttribute('value') === 'fail',
              );
            }}
          >
            {kind === 'promote_rule' ? (
              <>
                <label>
                  规则标题
                  <Input name="ruleTitle" defaultValue={`${detail.topic.title} · 团队规范`} required disabled={busy} />
                </label>
                <label>
                  规则作用范围
                  <select
                    aria-label="规则范围"
                    value={ruleScope}
                    onChange={(e) => setRuleScope(e.target.value === 'org' ? 'org' : 'project')}
                    className="h-8 rounded-md border border-[var(--wb-line)] bg-[var(--wb-card)] px-2 text-[13px]"
                  >
                    <option value="project">本项目生效（立即批准）</option>
                    <option value="org">组织级通用规则（立即批准）</option>
                  </select>
                </label>
                <label>
                  规则正文（将自动注入后续同项目任务）
                  <Textarea
                    rows={3}
                    name="ruleContent"
                    defaultValue={current?.evidenceSummary || detail.topic.docMarkdown}
                    required
                    disabled={busy}
                  />
                </label>
                <label>
                  验收检查项（可选）
                  <Input name="acceptanceCheck" placeholder="例：发布前必须附带单测结果与回滚说明" disabled={busy} />
                </label>
              </>
            ) : (
              <>
                {register && (
                  <>
                    <label>
                      Commit 或版本引用
                      <Input name="ref" required disabled={busy} />
                    </label>
                    {!legacy && (
                      <label>
                        Tree SHA（40 位 Git 树摘要）
                        <Input
                          name="treeSha"
                          required
                          placeholder="git rev-parse HEAD^{tree}"
                          disabled={busy}
                        />
                      </label>
                    )}
                    <label>
                      版本号
                      <Input name="version" placeholder="自动编号" disabled={busy} />
                    </label>
                    {!legacy && (
                      <label>
                        关联评审 ID（可选）
                        <Input name="review" disabled={busy} />
                      </label>
                    )}
                  </>
                )}
                {register ? (
                  <Select
                    items={envOptions}
                    value={env}
                    disabled={busy}
                    onValueChange={(v) => {
                      if (v) setEnv(v as DeliveryEnv);
                    }}
                  >
                    <SelectTrigger aria-label="环境">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectPopup>
                      {envOptions.map((o) => (
                        <SelectItem key={o.value} value={o.value}>
                          {o.label}
                        </SelectItem>
                      ))}
                    </SelectPopup>
                  </Select>
                ) : (
                  !legacy && (
                    <span>
                      {current?.versionLabel} · {environments[env]}
                    </span>
                  )
                )}
                {!(legacy && kind === 'signoff') && (
                  <label>
                    {register
                      ? '变更摘要'
                      : kind === 'return'
                        ? '退回原因'
                        : kind === 'formal_review'
                          ? '正式复核意见'
                          : verifying
                            ? '验证备注（未通过时必填）'
                            : '确认通过说明（可选）'}
                    <Textarea rows={2} name="note" disabled={busy} />
                  </label>
                )}
              </>
            )}
            <div data-wb="sheet-actions">
              <Button
                size="sm"
                type="submit"
                variant={kind === 'return' ? 'destructive-outline' : 'default'}
                disabled={busy}
              >
                {busy
                  ? '提交中…'
                  : kind === 'promote_rule'
                    ? '保存并立即生效'
                    : kind === 'formal_review'
                      ? `复核通过 ${current?.versionLabel ?? ''}`
                      : register
                        ? '确认登记'
                        : kind === 'return'
                          ? '退回 ' + current?.versionLabel
                          : verifying
                            ? '通过'
                            : '确认通过'}
              </Button>
              {(verifying || kind === 'formal_review') && (
                <Button size="sm" type="submit" value="fail" variant="outline" disabled={busy}>
                  {kind === 'formal_review' ? '退回复核' : '未通过并退回'}
                </Button>
              )}
              <Button
                size="sm"
                type="button"
                variant="ghost"
                disabled={busy}
                onClick={() => {
                  setAbaPending(null);
                  setDrawer(null);
                  setError('');
                }}
              >
                取消
              </Button>
            </div>
          </form>
        )}
        {abaPending && (
          <div
            data-wb="aba-confirm-panel"
            role="dialog"
            aria-label="ABA 不可变快照确认"
            className="mt-2 rounded-md border border-[var(--wb-accent)]/40 bg-[var(--wb-accent)]/5 p-3 text-[12px]"
          >
            <div className="font-semibold">
              请核对并确认：{abaPending.action === 'review_approve'
                ? '正式复核通过'
                : abaPending.action === 'review_return'
                  ? '正式复核退回'
                  : abaPending.action === 'signoff_return'
                    ? '签收退回'
                    : '确认签收通过'}
            </div>
            <div className="mt-1 space-y-0.5 font-mono text-[11.5px] opacity-90">
              <div>Candidate：{abaPending.versionLabel} ({abaPending.candidateId})</div>
              <div>TreeSHA：{abaPending.challenge.treeSha || '—'}</div>
              <div>
                Context：v{abaPending.challenge.contextVersion} · Decision：r{abaPending.challenge.decisionRevision} · Round：{abaPending.challenge.round}
              </div>
              <div>Nonce：{abaPending.challenge.nonce}</div>
            </div>
            <div className="mt-2 flex gap-2">
              <Button
                size="sm"
                type="button"
                data-wb="aba-confirm-submit"
                variant={abaPending.action.endsWith('return') ? 'destructive-outline' : 'default'}
                disabled={busy}
                onClick={() => void confirmAndSubmitABA()}
              >
                {busy ? '提交中…' : '确认并提交'}
              </Button>
              <Button
                size="sm"
                type="button"
                variant="ghost"
                disabled={busy}
                onClick={() => setAbaPending(null)}
              >
                取消
              </Button>
            </div>
          </div>
        )}
        {notice && <span className="text-[12.5px] text-[var(--wb-st-run)]">{notice}</span>}
        {error && <span role="alert">{error}</span>}
        <details data-wb="ade-pillars">
          <summary>ADE 工程治理 · 策略 / TMH 影响面 / Trace 回放 / ROI / 只读代码</summary>
          <div className="mt-2 flex flex-col gap-2 text-[12px]">
            <div className="flex flex-wrap gap-2">
              {([
                ['requireHumanReview', '要求人工复核'],
                ['requireHeteroAi', '异构 AI 交叉审查'],
                ['scheduleEnabled', '定时 SOP 调度'],
              ] as const).map(([key, label]) => (
                <label key={key} className="inline-flex cursor-pointer items-center gap-1 rounded border border-[var(--border)] px-2 py-0.5">
                  <input
                    type="checkbox"
                    disabled={adeBusy || offline}
                    checked={Boolean(curPolicy[key])}
                    onChange={() => void togglePolicy(key)}
                  />
                  <span>{label}</span>
                </label>
              ))}
              {curPolicy.executorTool && (
                <span className="rounded border border-[var(--border)] px-2 py-0.5">
                  执行器: {curPolicy.executorTool}
                </span>
              )}
              {curPolicy.previewTier && (
                <span className="rounded border border-[var(--border)] px-2 py-0.5">
                  预览等级: {curPolicy.previewTier}
                </span>
              )}
            </div>
            <div className="flex flex-wrap gap-1.5">
              {current && (
                <>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={adeBusy || offline}
                    onClick={() =>
                      void (async () => {
                        setAdeBusy(true);
                        setError('');
                        try {
                          const res = await api.fetchTMHImpact(base, detail.topic.id, current.id);
                          setTmhReport(res);
                        } catch (e) {
                          setError(e instanceof Error ? e.message : String(e));
                        } finally {
                          setAdeBusy(false);
                        }
                      })()
                    }
                  >
                    TMH 影响面
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={adeBusy || offline}
                    onClick={() =>
                      void (async () => {
                        setAdeBusy(true);
                        setError('');
                        try {
                          await api.runAutoTest(base, detail.topic.id, current.id);
                          setNotice('已触发 AutoTest 自动验证');
                          await onChanged();
                        } catch (e) {
                          setError(e instanceof Error ? e.message : String(e));
                        } finally {
                          setAdeBusy(false);
                        }
                      })()
                    }
                  >
                    运行 AutoTest
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={adeBusy || offline}
                    onClick={() =>
                      void (async () => {
                        setAdeBusy(true);
                        setError('');
                        try {
                          const res = await api.fetchTraceReplay(base, detail.topic.id, current.id);
                          setTraceRows(res.rows || []);
                        } catch (e) {
                          setError(e instanceof Error ? e.message : String(e));
                        } finally {
                          setAdeBusy(false);
                        }
                      })()
                    }
                  >
                    Trace 回放
                  </Button>
                </>
              )}
              <Button
                size="sm"
                variant="outline"
                disabled={adeBusy || offline}
                onClick={() =>
                  void (async () => {
                    setAdeBusy(true);
                    setError('');
                    try {
                      const res = await api.fetchWorkItemROI(base, detail.topic.id);
                      setRoiReport(res);
                    } catch (e) {
                      setError(e instanceof Error ? e.message : String(e));
                    } finally {
                      setAdeBusy(false);
                    }
                  })()
                }
              >
                ROI 账本
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={adeBusy || offline}
                onClick={() =>
                  void (async () => {
                    setAdeBusy(true);
                    setError('');
                    try {
                      const res = await api.fetchVSCodeDescriptor(base, detail.topic.id);
                      setVscodeInfo({ readOnly: res.readOnly, url: res.url });
                    } catch (e) {
                      setError(e instanceof Error ? e.message : String(e));
                    } finally {
                      setAdeBusy(false);
                    }
                  })()
                }
              >
                只读代码视图
              </Button>
            </div>
            {tmhReport && (
              <div className="rounded border border-[var(--border)] p-2">
                <div>
                  变更文件 {tmhReport.codeMap?.stats?.changedFiles ?? 0} · 上游关联 {tmhReport.codeMap?.stats?.upstreamFiles ?? 0} · 受影响入口 {tmhReport.codeMap?.stats?.affectedEntrypoints ?? 0} · 受影响流程 {tmhReport.codeMap?.stats?.affectedFlows ?? 0}
                </div>
                {(tmhReport.highRiskHits?.length || 0) > 0 && (
                  <div className="text-[var(--wb-warning)]">
                    高风险命中：{tmhReport.highRiskHits!.slice(0, 4).join(', ')}
                  </div>
                )}
                {(tmhReport.blindSpots?.length || 0) > 0 && (
                  <div className="text-[var(--muted-foreground)]">
                    盲点：{tmhReport.blindSpots!.map((b) => b.title).slice(0, 3).join(' · ')}
                  </div>
                )}
              </div>
            )}
            {traceRows && (
              <div className="rounded border border-[var(--border)] p-2">
                {traceRows.length === 0 ? (
                  <span className="text-[var(--muted-foreground)]">暂无 Trace 记录</span>
                ) : (
                  traceRows.slice(0, 5).map((tr) => (
                    <div key={tr.id} className="flex items-center justify-between gap-2 py-0.5">
                      <span>
                        [{tr.pinned ? '已钉选' : '回放'}] {tr.scene}：{tr.beforeText} → {tr.afterText}
                      </span>
                      {current && !tr.pinned && (
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={adeBusy}
                          onClick={() =>
                            void (async () => {
                              setAdeBusy(true);
                              try {
                                const next = await api.pinTraceReplayGuardrail(base, detail.topic.id, current.id, {
                                  rowId: tr.id,
                                  title: tr.scene,
                                  beforeText: tr.beforeText,
                                  afterText: tr.afterText,
                                });
                                setNotice('已钉选为回归护栏');
                                if (next.rows) setTraceRows(next.rows);
                                else {
                                  const refreshed = await api.fetchTraceReplay(base, detail.topic.id, current.id);
                                  setTraceRows(refreshed.rows || []);
                                }
                              } catch (e) {
                                setError(e instanceof Error ? e.message : String(e));
                              } finally {
                                setAdeBusy(false);
                              }
                            })()
                          }
                        >
                          钉选护栏
                        </Button>
                      )}
                    </div>
                  ))
                )}
              </div>
            )}
            {roiReport && (
              <div className="rounded border border-[var(--border)] p-2">
                执行 {roiReport.executionMinutes.toFixed(1)} 分钟 · 预计节省人工 {roiReport.estimatedManualHoursSaved.toFixed(1)} 小时 · 拦截缺陷 {roiReport.blockingDefectsCaught} · 确认盲点 {roiReport.blindSpotsAcknowledged} · Tokens {roiReport.tokensUsed} (${roiReport.costUsd.toFixed(4)})
              </div>
            )}
            {vscodeInfo && (
              <div className="rounded border border-[var(--border)] p-2">
                只读 VSCode 代码树（readOnly={String(vscodeInfo.readOnly)}）：{vscodeInfo.url}
              </div>
            )}
          </div>
        </details>
        {history.length > 0 && (
          <details data-wb="sheet-history">
            <summary>历史候选与退回记录 · {history.length}</summary>
            {history.map((c) => (
              <Evidence key={c.id} candidate={c} history entryIds={entryIds} />
            ))}
          </details>
        )}
      </div>
    </details>
  );
}
