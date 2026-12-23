import {
  isCompanionHttpError,
  webuddyCompanionApi as api,
  type CollabFormalReviewSummary,
  type CollabTopicDetail,
  type DeliveryCandidateInput,
  type DeliveryCandidateView,
  type DeliveryEnv,
} from '../client.ts';
import { splitThreadSource } from './chatShare.ts';
import { taskState } from './taskState.ts';

export const environments: Record<DeliveryEnv, string> = {
  local_sample: '本地样例',
  staging: '预发环境',
  customer_intranet: '客户内网',
  production: '生产环境',
};

const legacyBases = new Set<string>();

export async function loadTaskDetail(base: string, id: string): Promise<CollabTopicDetail> {
  let detail = await api.fetchCollabTopic(base, id);
  if (!legacyBases.has(base)) {
    try {
      const sheet = await api.fetchDeliverySheet(base, id);
      // Guard against torn snapshots when delivery lands between fetchCollabTopic and fetchDeliverySheet:
      // if deliverySheet already has a delivered current-round candidate while detail.latestRun or
      // workSummary still reports running/queued for that same round, immediately re-fetch detail once.
      const cand = sheet?.currentCandidate;
      const latestRunStatus = detail.latestRun?.status || detail.latestRun?.verdict || '';
      const latestRunRound = detail.latestRun?.round ?? 0;
      const wsState = detail.workSummary?.state || '';
      const candRound = cand?.round ?? 0;
      const tornRunningVsDelivered = Boolean(
        cand &&
          sheet.deliveryStage !== 'returned' &&
          candRound >= latestRunRound &&
          (['queued', 'queued_for_device', 'running', 'verifying'].includes(latestRunStatus) ||
            ['running', 'queued', 'queued_for_device'].includes(wsState)),
      );
      const sheetFormalApproved = Boolean(
        sheet?.formalReview?.valid && sheet?.formalReview?.status === 'approved',
      );
      const sheetAccepted = Boolean(
        sheet?.deliveryStage === 'business_accepted' || cand?.latestStage === 'business_accepted',
      );
      const tornReviewVsSignoff = Boolean(
        (sheetFormalApproved &&
          (wsState === 'waiting_review' ||
            (detail.formalReview && (!detail.formalReview.valid || detail.formalReview.status !== 'approved')))) ||
          (sheetAccepted && wsState !== 'completed' && detail.topic?.status !== 'resolved'),
      );
      if (tornRunningVsDelivered || tornReviewVsSignoff) {
        try {
          detail = await api.fetchCollabTopic(base, id);
        } catch {
          // Keep original detail if refresh fails; taskPresentation still reconciles safely.
        }
      }
      return { ...detail, deliverySheet: sheet };
    } catch (error) {
      if (!(isCompanionHttpError(error) && error.routeMissing)) {
        return { ...detail, deliveryError: error instanceof Error ? error.message : String(error) };
      }
      legacyBases.add(base);
    }
  }
  return { ...detail, deliverySheet: null };
}

export function parseCandidate(text: string) {
  const commitSha = /\b(?=[0-9a-f]*[a-f])(?=[0-9a-f]*\d)[0-9a-f]{7,40}\b/i.exec(text)?.[0];
  const version = /\bv\d+(?:\.\d+)*(?:[-+][\w.]+)?\b|\b\d+\.\d+(?:\.\d+)+\b/i.exec(text)?.[0];
  const environment = text
    .replace(commitSha ?? '', '')
    .replace(version ?? '', '')
    .split(/[/|·,，]/)
    .map((x) => x.trim())
    .filter(Boolean)
    .join(' · ');
  return { commitSha, version, environment: environment || undefined };
}

function environmentOf(text: string): DeliveryEnv {
  if (/内网|intranet/i.test(text)) return 'customer_intranet';
  if (/预发|测试|staging/i.test(text)) return 'staging';
  if (/生产|线上|prod\b|production/i.test(text)) return 'production';
  return 'local_sample';
}

export async function registerCandidate(
  base: string,
  id: string,
  input: DeliveryCandidateInput,
  receiptSent = false,
) {
  if (!legacyBases.has(base)) {
    try {
      return await api.createDeliveryCandidate(base, id, input);
    } catch (error) {
      if (!(isCompanionHttpError(error) && error.routeMissing)) throw error;
      legacyBases.add(base);
    }
  }
  if (!receiptSent) {
    const line = [input.versionLabel, input.commitOrRef, environments[input.targetEnv]]
      .filter(Boolean)
      .join(' / ');
    await api.createCollabEntry(base, id, {
      kind: 'fix_receipt',
      summary: input.evidenceSummary,
      bodyMarkdown: `${input.evidenceSummary ?? ''}\n\n候选与环境：${line}`,
    });
  }
  return null;
}

export async function legacyAcceptance(
  base: string,
  id: string,
  candidateId: string,
  returning: boolean,
  note: string,
) {
  const detail = await api.fetchCollabTopic(base, id);
  const current = legacyCandidates(detail).at(-1);
  if (
    current?.id !== candidateId ||
    current.latestStage ||
    (!returning && taskState(detail.topic, detail) !== '待验收')
  ) {
    throw new Error('事项状态已更新，请重新核对交付回执。');
  }
  if (returning) {
    await api.createCollabEntry(base, id, {
      kind: 'comment',
      stance: 'disagree',
      parentEntryId: candidateId,
      summary: '退回返工 · ' + current.versionLabel,
      bodyMarkdown: note,
    });
  } else {
    await api.updateCollabTopic(base, id, {
      status: 'resolved',
      expectedUpdatedAt: detail.topic.updatedAt,
    });
  }
}

export type Candidate = DeliveryCandidateView & {
  legacyEnv?: string;
  threadHref?: string | undefined;
};

function legacyCandidates(detail: CollabTopicDetail) {
  const list: Candidate[] = [];
  const sorted = [...detail.entries].sort((a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt));
  for (const entry of sorted) {
    const last = list.at(-1);
    if (entry.kind === 'fix_receipt') {
      const { conclusion, href } = splitThreadSource(entry.bodyMarkdown || entry.summary || '');
      const line = /^候选与环境：(.+)$/m.exec(conclusion)?.[1]?.trim();
      if (!line) continue;
      const { commitSha, version, environment } = parseCandidate(line);
      if (last) last.isCurrent = false;
      list.push({
        id: entry.id,
        versionLabel: 'V' + (list.length + 1),
        commitOrRef: commitSha || version || line,
        legacyEnv: environment || '环境未记录',
        targetEnv: environmentOf(line),
        verificationStatus: 'unverified',
        evidenceSummary: conclusion,
        threadHref: href,
        createdBy: entry.authorName,
        createdAt: entry.createdAt,
        isCurrent: true,
        stale: false,
        needsReverify: false,
        receipts: [],
        autoTestRuns: [],
      });
    } else if (entry.stance === 'disagree' && last && !last.latestStage) {
      last.latestStage = 'returned';
      last.receipts.push({
        id: entry.id,
        candidateId: last.id,
        stage: 'returned',
        actorName: entry.authorName,
        env: last.targetEnv,
        note: entry.bodyMarkdown || entry.summary,
        createdAt: entry.createdAt,
      });
    }
  }
  const last = list.at(-1);
  if (last && !last.latestStage && detail.topic.status === 'resolved') {
    last.latestStage = 'business_accepted';
  }
  return list;
}

export function deliverySheet(detail: CollabTopicDetail | undefined) {
  const sheet = detail?.deliverySheet;
  const legacy = sheet === null;
  const candidates: Candidate[] =
    legacy && detail ? legacyCandidates(detail) : (sheet?.candidates ?? []);
  const current: Candidate | undefined = legacy
    ? candidates.at(-1)
    : (sheet?.currentCandidate ??
      candidates.find((c) => c.id === sheet?.currentCandidateId || c.isCurrent));
  const review = current?.codeReview ?? sheet?.linkedCodeReview;
  const formalReview: CollabFormalReviewSummary | null =
    sheet?.formalReview ??
    detail?.formalReview ??
    detail?.workSummary?.review ??
    detail?.workSummary?.formalReview ??
    null;
  const formalReviewRequired = Boolean(
    formalReview?.required || (detail?.topic?.reviewerUserId && detail.topic.reviewerUserId > 0),
  );
  const formalReviewApproved = Boolean(formalReview?.valid && formalReview?.status === 'approved');
  const formalReviewBlocked = formalReviewRequired && !formalReviewApproved;
  const returned = current?.latestStage === 'returned' || sheet?.deliveryStage === 'returned';
  const lastAcceptedEnv =
    [...(current?.receipts ?? [])].reverse().find((r) => r.stage === 'business_accepted')?.env ??
    current?.targetEnv;
  const awaitingNextEnv = Boolean(
    current?.latestStage === 'business_accepted' &&
      current.requiredTargetEnv &&
      current.requiredTargetEnv !== lastAcceptedEnv,
  );
  const signed =
    (current?.latestStage === 'business_accepted' && !awaitingNextEnv) ||
    sheet?.deliveryStage === 'business_accepted';
  const incomplete = Boolean(
    current?.sourceKind === 'loop_verified' &&
      current.verificationStatus === 'unverified' &&
      !current.evidenceComplete,
  );
  const blockedByCandidate = Boolean(
    !current ||
      !current.isCurrent ||
      returned ||
      signed ||
      current.invalidatedByCandidateId ||
      current.verificationStatus === 'failed' ||
      current.stale ||
      current.needsReverify ||
      incomplete,
  );
  const ws = detail?.workSummary;
  const signerBlocked = Boolean(
    ws &&
      ws.state === 'waiting_signoff' &&
      ((Array.isArray(ws.allowedActions) && !ws.allowedActions.includes('accept_delivery')) ||
        ws.forMe === false),
  );
  const active = !!current && !returned && !signed && !current.invalidatedByCandidateId;
  return {
    legacy,
    current,
    review,
    formalReview,
    formalReviewRequired,
    formalReviewApproved,
    formalReviewBlocked,
    signerBlocked,
    returned,
    signed,
    awaitingNextEnv,
    incomplete,
    active,
    history: candidates.filter((c) => c.id !== current?.id).reverse(),
    gap: sheet?.nextGap?.trim(),
    canSign:
      !blockedByCandidate &&
      !formalReviewBlocked &&
      !signerBlocked &&
      !review?.blindSpotUnacknowledged &&
      (!legacy || (!!detail && taskState(detail.topic, detail) === '待验收')),
  };
}

export function candidateChip(view: ReturnType<typeof deliverySheet>) {
  const { current, gap, returned, signed, formalReviewRequired, formalReviewApproved, formalReview } = view;
  if (!current) return view.gap && !view.gap.startsWith('尚无交付候选') ? view.gap : '';
  const env = current.legacyEnv;
  const status = returned
    ? '已退回 · 待返工'
    : signed
      ? '已确认通过'
      : formalReviewRequired && !formalReviewApproved
        ? formalReview?.status === 'invalidated'
          ? '复核已失效 · 待重审'
          : `待 ${formalReview?.reviewerName || '复核人'} 复核`
        : env
          ? `${env} · 待验收`
          : current.needsReverify
            ? '待复验'
            : '待验证';
  if (formalReviewRequired && !formalReviewApproved && !returned && !signed) {
    return `${current.versionLabel} · ${status}`;
  }
  return gap?.startsWith(current.versionLabel + ' ') ? gap : `${current.versionLabel} · ${gap || status}`;
}

export function stagesOf(c: Candidate) {
  const target =
    c.requiredTargetEnv ?? (c.targetEnv === 'local_sample' ? 'customer_intranet' : c.targetEnv);
  function result(env: DeliveryEnv) {
    if (c.legacyEnv) return '未记录';
    const receipt = [...(c.receipts ?? [])]
      .reverse()
      .find((r) => r.env === env && r.stage === 'tech_ready');
    if (receipt) return '通过 · ' + receipt.actorName;
    if (c.targetEnv !== env) return '待验证';
    return {
      passed: '通过',
      failed: '未通过',
      unverified: '待验证',
      accepted_with_exception: '带例外',
    }[c.verificationStatus];
  }
  return { sample: result('local_sample'), target: result(target), env: target };
}
