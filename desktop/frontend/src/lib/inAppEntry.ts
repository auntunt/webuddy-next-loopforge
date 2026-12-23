export type InAppTopicFocus = 'questions' | 'result' | 'detail';

export type InAppEntryResolution =
  | {
      kind: 'in_app_topic';
      topicId: string;
      focus: InAppTopicFocus;
    }
  | {
      kind: 'missing_link';
      title: string;
      recoveryHint: string;
    };

export function resolveInAppTopicEntry(item: {
  topicId?: string;
  collabTopicId?: string;
  title?: string;
  status?: string;
  questionId?: string;
}): InAppEntryResolution {
  const topicId = (item.topicId || item.collabTopicId || '').trim();
  if (topicId) {
    let focus: InAppTopicFocus = 'detail';
    if (item.status === 'waiting_human' || item.questionId) {
      focus = 'questions';
    } else if (item.status === 'in_review') {
      focus = 'result';
    }
    return { kind: 'in_app_topic', topicId, focus };
  }
  return {
    kind: 'missing_link',
    title: (item.title || '未关联事项').trim(),
    recoveryHint: '缺少议题关联标识，请先在客户端内搜索或刷新同步恢复，不自动跳转外部浏览器。',
  };
}

export interface CanvasDetailDraft {
  loopFeedback: string;
  replyDrafts: Record<string, string>;
  teamChatText: string;
  editing: boolean;
}

const EMPTY_DRAFT: CanvasDetailDraft = {
  loopFeedback: '',
  replyDrafts: {},
  teamChatText: '',
  editing: false,
};

const memoryDrafts = new Map<string, CanvasDetailDraft>();
const DRAFT_STORAGE_PREFIX = 'wb-canvas-detail-draft:';

function readStorage(): Storage | null {
  try {
    return typeof window !== 'undefined' && window.sessionStorage ? window.sessionStorage : null;
  } catch {
    return null;
  }
}

export function loadCanvasDetailDraft(topicId: string): CanvasDetailDraft {
  const key = (topicId || '').trim();
  if (!key) return { ...EMPTY_DRAFT, replyDrafts: {} };
  const cached = memoryDrafts.get(key);
  if (cached) {
    return { ...cached, replyDrafts: { ...cached.replyDrafts } };
  }
  const storage = readStorage();
  if (storage) {
    try {
      const raw = storage.getItem(DRAFT_STORAGE_PREFIX + key);
      if (raw) {
        const parsed = JSON.parse(raw) as Partial<CanvasDetailDraft>;
        const hydrated: CanvasDetailDraft = {
          loopFeedback: typeof parsed.loopFeedback === 'string' ? parsed.loopFeedback : '',
          replyDrafts:
            parsed.replyDrafts && typeof parsed.replyDrafts === 'object'
              ? { ...parsed.replyDrafts }
              : {},
          teamChatText: typeof parsed.teamChatText === 'string' ? parsed.teamChatText : '',
          editing: Boolean(parsed.editing),
        };
        memoryDrafts.set(key, hydrated);
        return { ...hydrated, replyDrafts: { ...hydrated.replyDrafts } };
      }
    } catch {
      // ignore malformed storage
    }
  }
  return { ...EMPTY_DRAFT, replyDrafts: {} };
}

export function saveCanvasDetailDraft(topicId: string, patch: Partial<CanvasDetailDraft>): CanvasDetailDraft {
  const key = (topicId || '').trim();
  const prev = loadCanvasDetailDraft(key);
  const next: CanvasDetailDraft = {
    loopFeedback: patch.loopFeedback !== undefined ? patch.loopFeedback : prev.loopFeedback,
    replyDrafts: patch.replyDrafts !== undefined ? { ...patch.replyDrafts } : { ...prev.replyDrafts },
    teamChatText: patch.teamChatText !== undefined ? patch.teamChatText : prev.teamChatText,
    editing: patch.editing !== undefined ? patch.editing : prev.editing,
  };
  if (!key) return next;
  const hasContent =
    Boolean(next.loopFeedback.trim()) ||
    Boolean(next.teamChatText.trim()) ||
    Object.values(next.replyDrafts).some(v => Boolean((v || '').trim())) ||
    next.editing;
  if (!hasContent) {
    memoryDrafts.delete(key);
    try {
      readStorage()?.removeItem(DRAFT_STORAGE_PREFIX + key);
    } catch {
      // ignore
    }
    return next;
  }
  memoryDrafts.set(key, next);
  try {
    readStorage()?.setItem(DRAFT_STORAGE_PREFIX + key, JSON.stringify(next));
  } catch {
    // ignore quota errors
  }
  return next;
}

export function clearCanvasDetailDraft(topicId: string): void {
  const key = (topicId || '').trim();
  if (!key) return;
  memoryDrafts.delete(key);
  try {
    readStorage()?.removeItem(DRAFT_STORAGE_PREFIX + key);
  } catch {
    // ignore
  }
}

export interface ReusableRuleCandidate {
  eligible: boolean;
  reason: string;
  suggestedTitle: string;
  suggestedContent: string;
  sourceEntryId?: string;
  sourceKind: 'rework_conclusion' | 'none';
}

export function deriveReusableRuleCandidate(input: {
  topicTitle?: string;
  candidateCount?: number;
  currentVersionLabel?: string;
  currentEvidenceSummary?: string;
  receipts?: Array<{ id?: string; stage?: string; note?: string; actorName?: string }>;
  entries?: Array<{ id?: string; kind?: string; stance?: string; bodyMarkdown?: string }>;
}): ReusableRuleCandidate {
  const receipts = input.receipts || [];
  const entries = input.entries || [];
  const returnedReceipts = receipts.filter(r => r.stage === 'returned' && (r.note || '').trim());
  const decisions = entries.filter(e => e.stance === 'decision' && (e.bodyMarkdown || '').trim());
  const hasMultiRoundRework = (input.candidateCount || 0) >= 2;

  if (!hasMultiRoundRework && returnedReceipts.length === 0) {
    return {
      eligible: false,
      reason: '当前无返修结论，不展示候选规则',
      suggestedTitle: '',
      suggestedContent: '',
      sourceKind: 'none',
    };
  }

  const latestReturn = returnedReceipts[returnedReceipts.length - 1];
  const latestDecision = decisions[decisions.length - 1];
  const titleBase = (input.topicTitle || '返修规范').trim();
  const contentParts: string[] = [];
  if (latestReturn?.note) {
    contentParts.push(`返修要点：${latestReturn.note.trim()}`);
  }
  if (latestDecision?.bodyMarkdown) {
    contentParts.push(`收敛结论：${latestDecision.bodyMarkdown.trim()}`);
  } else if (input.currentEvidenceSummary?.trim()) {
    contentParts.push(`验证落地（${input.currentVersionLabel || '当前版'}）：${input.currentEvidenceSummary.trim()}`);
  }
  const suggestedContent = contentParts.join('\n').trim();
  if (!suggestedContent) {
    return {
      eligible: false,
      reason: '返修记录缺少可复用结论正文',
      suggestedTitle: '',
      suggestedContent: '',
      sourceKind: 'none',
    };
  }

  return {
    eligible: true,
    reason: returnedReceipts.length > 0 ? '检测到返修退回后的收敛结论，可选择沉淀为团队规则或跳过' : '检测到多轮返修迭代结论，可选择沉淀为团队规则或跳过',
    suggestedTitle: `${titleBase} · 返修经验规则`,
    suggestedContent,
    sourceEntryId: latestDecision?.id || latestReturn?.id,
    sourceKind: 'rework_conclusion',
  };
}
