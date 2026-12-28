import type { ComponentProps, ReactNode } from 'react';
import { displayName } from '../state/canvas';
import { evaluateAmbiguousReviewConfirm } from '../state/reviewConfirm';
import type { useWorkItemDetailController } from '../state/useWorkItemDetailController';
import type { ReviewConfirmSnapshotPanel } from './ReviewConfirmSnapshotPanel';

type QuestionListProps = ReturnType<typeof useWorkItemDetailController>['questionList'] & {
  renderReviewConfirm: (props: ComponentProps<typeof ReviewConfirmSnapshotPanel>) => ReactNode;
};

export function WorkItemQuestionList({
  questions, forMe, busy, offline, questionBusyId, reviewConfirmCtx, confirmErrors,
  replyDrafts, setReply, submitQuestionReply, confirmAmbiguousReview, refreshQuestion,
  renderReviewConfirm,
}: QuestionListProps) {
  return questions.map((q) => {
    const id = q.questionId;
    const replied = q.status === 'replied';
    const draft = replyDrafts[id] ?? '';
    const confirmEval = evaluateAmbiguousReviewConfirm(q, reviewConfirmCtx);
    const qBusy = busy || questionBusyId === id;
    return (
      <div key={id} data-wb="blocking-question">
        <strong>
          {replied
            ? '已答复 · 等待执行端接收'
            : forMe === false && q.assignee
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
            {!!q.options?.length && (
              <div data-wb="question-options">
                {q.options.map((opt) => (
                  <button key={opt} type="button" onClick={() => setReply(id, opt)}>
                    {opt}
                  </button>
                ))}
              </div>
            )}
            {!confirmEval.isAmbiguousReview && confirmErrors[id] && (
              <div role="alert" data-wb="review-confirm-error">
                <p>{confirmErrors[id]}</p>
              </div>
            )}
            <form
              data-wb="session-input"
              onSubmit={(e) => {
                e.preventDefault();
                if (draft.trim()) void submitQuestionReply(q);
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
                onChange={(e) => setReply(id, e.target.value)}
              />
              <button type="submit" disabled={qBusy || offline || !draft.trim()}>
                答复并继续
              </button>
            </form>
            {renderReviewConfirm({
              evalState: confirmEval,
              busy: qBusy,
              offline,
              draft,
              error: confirmErrors[id],
              onConfirm: () => void confirmAmbiguousReview(q),
              onRefresh: () => refreshQuestion(id),
            })}
          </>
        )}
      </div>
    );
  });
}
