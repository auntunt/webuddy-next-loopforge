import type { ReviewConfirmEvaluation } from '../state/reviewConfirm';

export function ReviewConfirmSnapshotPanel({
  evalState,
  busy,
  offline,
  draft,
  error,
  onConfirm,
  onRefresh,
}: {
  evalState: ReviewConfirmEvaluation;
  busy: boolean;
  offline: boolean;
  draft: string;
  error?: string;
  onConfirm: () => void;
  onRefresh: () => void;
}) {
  if (!evalState.isAmbiguousReview) return null;
  const snap = evalState.snapshot;
  const confirmDisabled = busy || offline || !evalState.eligible || !draft.trim();

  return (
    <div data-wb="review-confirm-snapshot">
      <div data-wb="review-confirm-head">
        <strong>待人工确认的自动审查快照</strong>
        <button type="button" data-wb="review-confirm-refresh" disabled={busy || offline} onClick={onRefresh}>
          刷新状态
        </button>
      </div>
      {snap && (
        <>
          <div data-wb="review-confirm-meta">
            <span>轮次：第 {snap.round} 轮</span>
            <span>上下文：v{snap.contextVersion}</span>
            <span>决议：R{snap.decisionRevision}</span>
            <span title={snap.workspaceDigest}>
              工作区指纹：<code>{snap.workspaceDigestShort}</code>
            </span>
            <span title={snap.businessTreeSha}>
              不可变树：<code>{snap.businessTreeShaShort}</code>
            </span>
          </div>
          <div data-wb="review-confirm-files">
            <small>本次暂停捕获的变更范围（与上述指纹/树摘要一致）：</small>
            {snap.changedFiles.length > 0 ? (
              <ul>
                {snap.changedFiles.map((file) => (
                  <li key={file}>
                    <code>{file}</code>
                  </li>
                ))}
              </ul>
            ) : (
              <small>（无脏文件清单，仅按不可变树摘要绑定当前提交态）</small>
            )}
          </div>
        </>
      )}
      {!evalState.eligible && evalState.staleReason && (
        <div role="alert" data-wb="review-confirm-stale">
          <p>{evalState.staleReason}</p>
        </div>
      )}
      {error && (
        <div role="alert" data-wb="review-confirm-error">
          <p>{error}</p>
        </div>
      )}
      {evalState.eligible && (
        <div data-wb="review-confirm-actions">
          <button
            type="button"
            data-wb="confirm-review-delivery"
            disabled={confirmDisabled}
            onClick={onConfirm}
          >
            确认当前快照并交付
          </button>
          <small>
            仅在你已独立核对上方变更与摘要后显式点击；点击「答复并继续」将按普通答复重跑审查，不会直接放行。
          </small>
        </div>
      )}
    </div>
  );
}
