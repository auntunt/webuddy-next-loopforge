import { useCallback, useEffect, useRef, useState } from 'react';
import {
  clearCanvasDetailDraft,
  loadCanvasDetailDraft,
  saveCanvasDetailDraft,
} from '../../lib/inAppEntry';
import { randomUUID } from '../adapters/utils';
import {
  webuddyCompanionApi as api,
  type CollabBlockingQuestion,
  type CollabLoopState,
  type CollabTopic,
  type CollabTopicDetail,
  type CompanionPtySession,
} from '../client';
import { displayName } from './canvas';
import { deliverySheet } from './deliverySheet';
import {
  evaluateAmbiguousReviewConfirm,
  extractReviewConfirmContext,
  formatReviewConfirmErrorMessage,
  isReviewConfirmStaleError,
} from './reviewConfirm';
import { shouldShowLocalStart, type ViewerIdentity } from './studioFocusHelpers';
import { taskPresentation } from './taskPresentation';
import { resolveRetryDevice as pickRetryDevice, type DispatchDeviceCandidate } from './unifiedTakeover';

interface DetailOptions {
  base: string;
  topic: CollabTopic;
  detail?: CollabTopicDetail;
  loop?: CollabLoopState | null;
  ptySession?: CompanionPtySession;
  currentUser?: ViewerIdentity | null;
  busy: boolean;
  offline: boolean;
  perform: (action: () => Promise<void>) => Promise<void>;
  onRefresh: () => Promise<unknown>;
  notify: (message: string) => void;
  onSelectDevice?: (deviceId: string) => void;
  review: Pick<
    typeof import('./reviewConfirm'),
    | 'buildNormalQuestionReplyPayload'
    | 'buildConfirmReviewDeliveryPayload'
    | 'executeQuestionActionOnce'
    | 'findRejectedReviewConfirmDraft'
  >;
}

type QuestionText = Record<string, string>;

export function useWorkItemDetailController({
  base, topic, detail, loop, ptySession, currentUser, busy, offline,
  perform, onRefresh, notify, onSelectDevice, review,
}: DetailOptions) {
  const presentation = taskPresentation(topic, detail, null, ptySession, loop);
  const sheet = deliverySheet(detail);
  const candidate = sheet.current;
  const canStartLocally = shouldShowLocalStart({ topic, detail, currentUser });
  const [previewOpen, setPreviewOpen] = useState(false);
  const [prStatusRevision, setPrStatusRevision] = useState(0);
  const [retryDeviceOverride, setRetryDeviceOverride] = useState<string | null>(null);
  const [draft, setDraft] = useState(() => loadCanvasDetailDraft(topic.id));
  const replies = useRef(draft.replyDrafts);

  useEffect(() => {
    const restored = loadCanvasDetailDraft(topic.id);
    replies.current = restored.replyDrafts;
    setDraft(restored);
    setRetryDeviceOverride(null);
  }, [topic.id]);

  function setFeedbackOpen(editing: boolean) {
    setDraft((old) => ({ ...old, editing }));
    saveCanvasDetailDraft(topic.id, { editing });
  }

  function setFeedbackText(loopFeedback: string) {
    setDraft((old) => ({ ...old, loopFeedback }));
    saveCanvasDetailDraft(topic.id, { loopFeedback });
  }

  function clearFeedback() {
    setDraft((old) => ({ ...old, editing: false, loopFeedback: '' }));
    clearCanvasDetailDraft(topic.id);
  }

  function resolveRetryDevice(devices: DispatchDeviceCandidate[], current: DispatchDeviceCandidate) {
    return pickRetryDevice(topic, detail, devices, current, retryDeviceOverride);
  }

  function selectRetryDevice(id: string) {
    setRetryDeviceOverride(id);
    onSelectDevice?.(id);
  }

  const handleSignoffSuccess = useCallback(() => {
    setPrStatusRevision((n) => n + 1);
  }, []);

  const handleSheetChanged = useCallback(async () => {
    const result = await onRefresh();
    handleSignoffSuccess();
    return result;
  }, [onRefresh, handleSignoffSuccess]);

  // The two views have different fallbacks when follow-up is unavailable.
  async function queueFollowUp(feedback: string, refresh = onRefresh) {
    try {
      const res = await api.followUpCollabTopic(base, topic.id, {
        feedback,
        ...(candidate ? { candidateId: candidate.id, parentEntryId: candidate.id } : {}),
        requestId: randomUUID(),
      });
      void api.pollCollabCommands(base).catch(() => {});
      await refresh();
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
      return true;
    } catch (err) {
      if ((err as { routeMissing?: boolean })?.routeMissing) return false;
      throw err;
    }
  }

  const inFlightQuestions = useRef(new Set<string>());
  const hydratedRejected = useRef(new Set<string>());
  const [confirmErrors, setConfirmErrors] = useState<QuestionText>({});
  const [questionBusyId, setQuestionBusyId] = useState('');
  const reviewConfirmCtx = extractReviewConfirmContext(topic, detail);

  const updateReplies = useCallback((update: (old: QuestionText) => QuestionText) => {
    // Several rejected confirmations can arrive together. Persist each edit before React batches renders.
    const replyDrafts = update(replies.current);
    replies.current = replyDrafts;
    saveCanvasDetailDraft(topic.id, { replyDrafts });
    setDraft((old) => ({ ...old, replyDrafts }));
  }, [topic.id]);

  const { findRejectedReviewConfirmDraft } = review;
  useEffect(() => {
    for (const q of detail?.questions ?? []) {
      const rej = findRejectedReviewConfirmDraft(q, detail?.commands);
      if (!rej) continue;
      const key = `${topic.id}:${rej.commandId}`;
      if (hydratedRejected.current.has(key)) continue;
      hydratedRejected.current.add(key);
      if (rej.text) {
        updateReplies((old) =>
          (old[q.questionId] || '').trim() ? old : { ...old, [q.questionId]: rej.text },
        );
      }
      setConfirmErrors((old) => ({
        ...old,
        [q.questionId]: `旧审查确认已被执行端拒绝：${rej.reason || '工作区或审查快照已发生变化'}。原快照已作废且未生成交付候选，已为你恢复刚才输入的说明，可修改后点击「答复并继续」重新执行审查。`,
      }));
    }
  }, [topic.id, detail?.questions, detail?.commands, findRejectedReviewConfirmDraft, updateReplies]);

  function clearConfirmError(id: string) {
    setConfirmErrors((old) => {
      if (!old[id]) return old;
      const next = { ...old };
      delete next[id];
      return next;
    });
  }

  function answer(q: CollabBlockingQuestion, action: 'reply' | 'confirm') {
    if (busy || offline) return;
    const id = q.questionId;
    const text = draft.replyDrafts[id] ?? '';
    const payload = action === 'confirm'
      ? review.buildConfirmReviewDeliveryPayload(q, reviewConfirmCtx, text, randomUUID())
      : review.buildNormalQuestionReplyPayload(text, randomUUID());
    if (!payload) {
      if (action === 'confirm') {
        const check = evaluateAmbiguousReviewConfirm(q, reviewConfirmCtx);
        if (check.isAmbiguousReview && !check.eligible && check.staleReason) {
          setConfirmErrors((old) => ({ ...old, [id]: check.staleReason }));
        }
      }
      return;
    }
    return review.executeQuestionActionOnce(inFlightQuestions.current, `${topic.id}:${id}`, () =>
      perform(async () => {
        setQuestionBusyId(id);
        clearConfirmError(id);
        try {
          const res = await api.replyCollabQuestion(base, topic.id, id, payload);
          updateReplies((old) => {
            const next = { ...old };
            delete next[id];
            return next;
          });
          void api.pollCollabCommands(base).catch(() => {});
          await onRefresh();
          if (action === 'confirm') {
            notify(
              res.deviceOnline
                ? '已提交人工审查确认，等待执行端核验快照并交付'
                : '已保存人工审查确认；执行设备恢复后将核验快照一致性再交付',
            );
          } else {
            notify(
              res.deviceOnline ? '已答复，等待执行端接收' : '已答复。执行设备恢复后将继续，无需重复提交',
            );
          }
        } catch (e) {
          if (action === 'reply') throw e;
          const msg = formatReviewConfirmErrorMessage(e);
          setConfirmErrors((old) => ({ ...old, [id]: msg }));
          if (isReviewConfirmStaleError(e)) await onRefresh().catch(() => {});
        } finally {
          setQuestionBusyId('');
        }
      }),
    );
  }

  return {
    presentation, sheet, candidate, canStartLocally,
    previewOpen, setPreviewOpen, prStatusRevision, handleSheetChanged, handleSignoffSuccess,
    resolveRetryDevice, selectRetryDevice,
    feedbackOpen: draft.editing, feedbackText: draft.loopFeedback,
    setFeedbackOpen, setFeedbackText, clearFeedback, queueFollowUp,
    questionList: {
      questions: [...presentation.openQuestions, ...presentation.repliedQuestions],
      forMe: detail?.workSummary?.forMe,
      busy, offline, questionBusyId, reviewConfirmCtx, confirmErrors,
      replyDrafts: draft.replyDrafts,
      setReply: (id: string, text: string) => updateReplies((old) => ({ ...old, [id]: text })),
      submitQuestionReply: (q: CollabBlockingQuestion) => answer(q, 'reply'),
      confirmAmbiguousReview: (q: CollabBlockingQuestion) => answer(q, 'confirm'),
      refreshQuestion: (id: string) => {
        clearConfirmError(id);
        void onRefresh();
      },
    },
  };
}
