import { useEffect, useState } from 'react';
import { ShieldCheck } from 'lucide-react';
import { companionApi } from '../lib/api';
import { isKBSnippetExecutable, kbSnippetKey, type KBPendingChange, type KBSelectionSummary, type KBWriteRecord } from '../lib/kbSelection';
import type { ContextSnippet, ContextStaleStatus, RiskCheckResult } from '../lib/types';

interface RightDrawerProps {
  open: boolean;
  tab: 'kb' | 'inspect';
  onChangeTab: (t: 'kb' | 'inspect') => void;
  snippets: ContextSnippet[];
  selectedKeySet: Set<string>;
  pendingChangedByKey?: Record<string, KBPendingChange>;
  summary: KBSelectionSummary;
  contextStale?: ContextStaleStatus | null;
  staleDismissed?: boolean;
  onDismissStale?: () => void;
  onSyncStale?: () => void;
  onClearStale?: () => void;
  lastWritten: KBWriteRecord | null;
  kbQuery: string;
  kbLoading: boolean;
  kbWriting: boolean;
  kbError: string;
  hasWorktree: boolean;
  worktreePath?: string;
  onChangeKbQuery: (q: string) => void;
  onClearQuery: () => void;
  onReloadKB: () => void;
  onToggleKbSnippet: (s: ContextSnippet) => void;
  onAdoptKbUpdate?: (key: string) => void;
  onRemoveMissing: () => void;
  onRequestClear: () => void;
  onWriteContext: () => void;
  onInjectActive: () => void;
  riskResult: RiskCheckResult | null;
  riskLoading: boolean;
  onRunRiskCheck: () => void;
  diffText: string;
  handoffText: string;
}

const sourceBadgeClass = (s: ContextSnippet['source']) => {
  if (s === 'taste') return 'bg-[var(--purple-soft)] text-[var(--purple)]';
  if (s === 'shared_kb') return 'bg-[var(--success-soft)] text-[var(--success)]';
  if (s === 'project_kb') return 'bg-[var(--primary-soft)] text-[var(--primary)]';
  return 'bg-[var(--warning-soft)] text-[var(--warning)]';
};

function staleBannerMessage(st: ContextStaleStatus): string {
  const missingN = st.missingCount || 0;
  const revisedN = st.revisedCount || 0;
  const unreachN = st.unreachableCount || 0;
  if (st.status === 'unreachable' || (unreachN > 0 && missingN === 0 && revisedN === 0)) {
    return `暂时无法核验 .webuddy/context.md 中的 ${unreachN || 1} 条规则（来源不可达），启动助手时将跳过自动引用；请恢复连接后点击「刷新检查」。`;
  }
  if (st.status === 'unverified' || (st.unverifiedLegacy && missingN === 0 && revisedN === 0)) {
    return '当前工作区 .webuddy/context.md 尚未核验（旧版记录或自动同步区域存在手工改动），启动助手时将跳过自动引用；为保护手写备注，不会自动改写文件。';
  }
  if (missingN > 0 && revisedN > 0) {
    return `当前工作区 .webuddy/context.md 包含 ${missingN} 条已撤销或失效规则、${revisedN} 条已在团队侧更新的规则。为保护手写备注，不会自动改写文件。`;
  }
  if (revisedN > 0) {
    return `当前工作区 .webuddy/context.md 包含 ${revisedN} 条已在团队侧更新的旧版本规则。为保护手写备注，不会自动改写文件；请「核对并更新」以同步最新版本。`;
  }
  return `当前工作区 .webuddy/context.md 包含 ${st.staleCount || missingN} 条已撤销或失效的旧规则。为保护手写备注，不会自动改写文件；请核对后重置自动同步区域或重新更新。`;
}
export function RightDrawer(props: RightDrawerProps) {
  const {
    open,
    tab,
    snippets,
    selectedKeySet,
    summary,
    lastWritten,
    kbQuery,
    kbLoading,
    kbWriting,
    kbError,
    hasWorktree,
    riskResult,
    riskLoading,
    diffText,
    handoffText,
  } = props;

  const trimmedQuery = kbQuery.trim();
  const [notesText, setNotesText] = useState('');
  const [notesSaving, setNotesSaving] = useState(false);
  const [notesMsg, setNotesMsg] = useState('');

  useEffect(() => {
    const wt = (props.worktreePath || '').trim();
    if (!open || tab !== 'kb' || !wt) {
      setNotesText('');
      setNotesMsg('');
      return;
    }
    let alive = true;
    void companionApi.getWorktreeNotes(wt).then((res) => {
      if (alive) setNotesText(res.content || '');
    }).catch(() => {});
    return () => { alive = false; };
  }, [open, tab, props.worktreePath]);

  const handleSaveNotes = async () => {
    const wt = (props.worktreePath || '').trim();
    if (!wt) return;
    setNotesSaving(true);
    setNotesMsg('');
    try {
      await companionApi.saveWorktreeNotes(wt, notesText);
      setNotesMsg('已保存个人备注（与团队规范分离，不会被覆盖）');
    } catch (e) {
      setNotesMsg(e instanceof Error ? e.message : '保存备注失败');
    } finally {
      setNotesSaving(false);
    }
  };
  const stale = props.contextStale;
  const showStale = Boolean(stale && (stale.hasStale || stale.status === 'unreachable' || stale.status === 'unverified') && !props.staleDismissed);
  const staleActive = stale?.activeWrittenCount || 0;
  const staleMissing = stale?.missingCount || 0;
  const staleRevised = stale?.revisedCount || 0;
  const showStaleSync = staleActive > 0 || (staleRevised > 0 && staleMissing === 0);
  const showStaleClearOnly = staleActive === 0 && (staleMissing > 0 || Boolean(stale?.unverifiedLegacy));
  const pendingChangedCount = summary.pendingChanged ?? 0;
  const writeBlocked = kbLoading || kbWriting || !hasWorktree || summary.total === 0 || summary.missing > 0 || summary.unavailable > 0 || pendingChangedCount > 0;
  const writeBlockedTitle = !hasWorktree
    ? '请先在左侧选择或创建工作区'
    : kbLoading
      ? '知识列表正在刷新，请稍候'
      : kbWriting
        ? '正在写入中…'
        : summary.missing > 0
          ? '存在已失效或无权限的已选知识，请先移除或重试刷新'
          : summary.unavailable > 0
            ? '部分已选知识来源暂时不可达，请先重试刷新'
            : pendingChangedCount > 0
              ? '部分已选知识已有更新，请先核对变化内容并点击「采用新版」确认'
              : summary.total === 0
                ? '未勾选任何知识或规则；如需清空请点击「清空生成区」'
                : '';

  return (
    <aside
      className="flex shrink-0 flex-col overflow-hidden border-l border-[var(--border)] bg-[var(--sidebar)] transition-[width,opacity] duration-200 ease-[var(--ease-drawer)]"
      style={{
        width: open ? 320 : 0,
        opacity: open ? 1 : 0,
        borderLeftWidth: open ? 1 : 0,
        pointerEvents: open ? 'auto' : 'none',
      }}
    >
      <div className="border-b border-[var(--border)] p-2">
        <div className="flex rounded-md border border-[var(--border)] bg-[var(--muted)] p-0.5">
          <button
            onClick={() => props.onChangeTab('kb')}
            className={`h-6 flex-1 rounded text-[11.5px] font-medium transition ${
              tab === 'kb' ? 'bg-[var(--card)] text-[var(--foreground)] shadow-sm' : 'text-[var(--muted-foreground)]'
            }`}
          >
            项目规范（自动应用）
          </button>
          <button
            onClick={() => props.onChangeTab('inspect')}
            className={`h-6 flex-1 rounded text-[11.5px] font-medium transition ${
              tab === 'inspect' ? 'bg-[var(--card)] text-[var(--foreground)] shadow-sm' : 'text-[var(--muted-foreground)]'
            }`}
          >
            预检 & Diff
          </button>
        </div>
      </div>

      {tab === 'kb' ? (
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="border-b border-[var(--border)] bg-[var(--card)]/60 p-2.5 text-[11px] leading-relaxed text-[var(--muted-foreground)]">
            <div className="font-medium text-[var(--foreground)]">项目已生效规范会在启动任务时自动应用</div>
            <div>无需手动勾选挂载；个人手写备注独立保存于 .webuddy/notes.md。</div>
            {props.worktreePath ? (
              <div className="mt-2 space-y-1.5">
                <textarea
                  rows={2}
                  value={notesText}
                  onChange={e => setNotesText(e.target.value)}
                  placeholder="在这里写仅自己保留的个人工作备注…"
                  className="w-full rounded border border-[var(--border)] bg-[var(--background)] px-2 py-1 text-[11.5px] text-[var(--foreground)] outline-none focus:border-[var(--primary)]"
                />
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate text-[10.5px] text-[var(--muted-foreground)]">{notesMsg || '自动分离存储，永不被团队规范覆盖'}</span>
                  <button
                    type="button"
                    disabled={notesSaving}
                    onClick={() => void handleSaveNotes()}
                    className="shrink-0 rounded border border-[var(--border)] bg-[var(--card)] px-2 py-0.5 text-[10.5px] font-medium text-[var(--foreground)] hover:bg-[var(--accent)] disabled:opacity-50"
                  >
                    {notesSaving ? '保存中…' : '保存备注'}
                  </button>
                </div>
              </div>
            ) : null}
          </div>
          <div className="flex gap-1.5 border-b border-[var(--border)] p-2.5">
            <input
              value={kbQuery}
              onChange={e => props.onChangeKbQuery(e.target.value)}
              onKeyDown={e => e.key === 'Enter' && props.onReloadKB()}
              placeholder="搜索项目规范或参考资料…"
              className="h-7 min-w-0 flex-1 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] outline-none focus:border-[var(--primary)]"
            />
            <button
              onClick={props.onReloadKB}
              className="h-7 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[11.5px] font-medium hover:bg-[var(--accent)]"
            >
              刷新
            </button>
          </div>

          <div className="flex-1 overflow-y-auto p-2.5">
            {kbLoading && snippets.length === 0 ? (
              <div className="px-1 py-4 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                正在加载知识列表…
              </div>
            ) : snippets.length === 0 ? (
              trimmedQuery ? (
                <div className="px-1 py-4 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                  <div>
                    没有匹配「{trimmedQuery}」的知识。
                    {summary.total > 0
                      ? `仍有 ${summary.total} 条已勾选（已隐藏），写入时会一并包含。`
                      : '当前未勾选任何知识。'}
                  </div>
                  <button
                    onClick={props.onClearQuery}
                    className="mt-2 rounded border border-[var(--border)] bg-[var(--card)] px-2 py-1 text-[11px] font-medium text-[var(--foreground)] hover:bg-[var(--accent)]"
                  >
                    清空搜索
                  </button>
                </div>
              ) : (
                <div className="px-1 py-4 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                  暂无项目经验或规范。可在「项目经验」页分享经验，项目成员下次启动任务将自动应用。
                </div>
              )
            ) : (
              snippets.map(s => {
                const key = kbSnippetKey(s);
                const executable = isKBSnippetExecutable(s);
                const pendingChange = executable ? props.pendingChangedByKey?.[key] : undefined;
                const bodyText = pendingChange ? (pendingChange.previous.content || pendingChange.previous.summary) : (s.content || s.summary);
                return (
                  <label
                    key={key}
                    data-kb-card={key}
                    className={`mb-1.5 flex items-start gap-2 rounded-md border bg-[var(--card)] p-2 ${
                      executable ? 'cursor-pointer hover:border-[var(--input)]' : 'cursor-not-allowed opacity-75'
                    } ${
                      pendingChange ? 'border-[var(--warning)]/60' : 'border-[var(--border)]'
                    }`}
                  >
                    <input
                      type="checkbox"
                      checked={executable && selectedKeySet.has(key)}
                      disabled={!executable}
                      onChange={() => executable && props.onToggleKbSnippet(s)}
                      className="mt-0.5"
                    />
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className={`rounded px-1.5 py-0.5 text-[10px] font-medium ${sourceBadgeClass(s.source)}`}>
                          {s.source}
                        </span>
                        <span className="text-[12px] font-semibold text-[var(--foreground)]">{s.title}</span>
                        {!executable && (
                          <span className="rounded bg-[var(--warning-soft)] px-1.5 py-0.5 text-[10px] font-semibold text-[var(--warning)]">
                            待审批 · 仅可读
                          </span>
                        )}
                        {pendingChange && (
                          <span className="rounded bg-[var(--warning-soft)] px-1.5 py-0.5 text-[10px] font-semibold text-[var(--warning)]">
                            规则已更新 · 待确认
                          </span>
                        )}
                      </div>
                      {pendingChange ? (
                        <div className="mt-1.5 space-y-1 rounded border border-[var(--warning)]/40 bg-[var(--warning-soft)] p-1.5 text-[11px] leading-relaxed text-[var(--foreground)]">
                          {pendingChange.diskVersion ? (
                            <div className="text-[10px] font-medium text-[var(--muted-foreground)]">
                              当前文件 v{pendingChange.diskVersion}
                            </div>
                          ) : null}
                          <div className="whitespace-pre-wrap break-words text-[var(--muted-foreground)]">
                            <span className="font-semibold">
                              {pendingChange.diskVersion && pendingChange.previous.version
                                ? `上次选择 v${pendingChange.previous.version}，尚未写入：`
                                : '原：'}
                            </span>
                            {pendingChange.removedExcerpt}
                          </div>
                          <div className="whitespace-pre-wrap break-words font-medium text-[var(--foreground)]">
                            <span className="font-semibold text-[var(--warning)]">新：</span>
                            {pendingChange.addedExcerpt}
                          </div>
                          {props.onAdoptKbUpdate && (
                            <div className="pt-0.5">
                              <button
                                type="button"
                                data-adopt-kb-key={key}
                                onClick={e => {
                                  e.preventDefault();
                                  e.stopPropagation();
                                  props.onAdoptKbUpdate?.(key);
                                }}
                                className="rounded border border-[var(--primary)] bg-[var(--primary)] px-2 py-0.5 text-[10.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
                              >
                                采用新版
                              </button>
                            </div>
                          )}
                        </div>
                      ) : (
                        <div className="mt-1 line-clamp-2 text-[11px] leading-relaxed text-[var(--muted-foreground)]">
                          {bodyText}
                        </div>
                      )}
                    </div>
                  </label>
                );
              })
            )}
          </div>

          <div className="flex flex-col gap-2 border-t border-[var(--border)] bg-[var(--card)] p-2.5">
            {stale?.hasManagedFile && !stale?.hasWrittenHistory && summary.total === 0 && (
              <div className="rounded border border-[var(--border)] bg-[var(--muted)] px-2 py-1.5 text-[11px] text-[var(--foreground)]">
                当前工作区已有知识文件但缺少历史勾选记录，已清空默认预选；请手动勾选需要嵌入的知识条目。
              </div>
            )}
            {showStale && stale && (
              <div className="rounded border border-[var(--warning)]/50 bg-[var(--warning-soft)] px-2 py-1.5 text-[11px] text-[var(--foreground)]">
                <div>{staleBannerMessage(stale)}</div>
                <div className="mt-1 flex flex-wrap gap-2">
                  {showStaleSync && props.onSyncStale && (
                    <button onClick={props.onSyncStale} className="font-semibold text-[var(--primary)] underline hover:opacity-80">
                      核对并更新
                    </button>
                  )}
                  {showStaleClearOnly && props.onClearStale && (
                    <button onClick={props.onClearStale} className="font-semibold text-[var(--danger)] underline hover:opacity-80">
                      仅清空生成区
                    </button>
                  )}
                  <button onClick={props.onReloadKB} className="font-medium underline hover:opacity-80">
                    刷新检查
                  </button>
                  {props.onDismissStale && (
                    <button onClick={props.onDismissStale} className="font-medium underline hover:opacity-80">
                      忽略提示
                    </button>
                  )}
                </div>
              </div>
            )}

            {pendingChangedCount > 0 && (
              <div
                data-kb-pending-changes="1"
                className="rounded border border-[var(--warning)]/55 bg-[var(--warning-soft)] px-2 py-1.5 text-[11px] text-[var(--foreground)]"
              >
                <div className="font-semibold">
                  有 {pendingChangedCount} 条已选知识在团队侧已更新，未确认前已阻止盲写：
                </div>
                <div className="mt-1 space-y-1">
                  {summary.pendingChangedItems.map(item => (
                    <div key={item.key} className="rounded border border-[var(--border)] bg-[var(--card)] p-1.5">
                      <div className="flex items-center gap-1.5 font-medium">
                        <span>{item.latest.title || item.key}</span>
                        {item.diskVersion ? (
                          <span className="rounded bg-[var(--muted)] px-1 py-0.5 text-[9.5px] font-normal text-[var(--muted-foreground)]">
                            当前文件 v{item.diskVersion}
                          </span>
                        ) : null}
                      </div>
                      <div className="whitespace-pre-wrap break-words text-[10.5px] text-[var(--muted-foreground)]">
                        {item.diskVersion && item.previous.version
                          ? `上次选择 v${item.previous.version}，尚未写入：`
                          : '原：'}
                        {item.removedExcerpt}
                      </div>
                      <div className="whitespace-pre-wrap break-words text-[10.5px] font-medium text-[var(--foreground)]">
                        新：{item.addedExcerpt}
                      </div>
                      {props.onAdoptKbUpdate && (
                        <button
                          type="button"
                          onClick={() => props.onAdoptKbUpdate?.(item.key)}
                          className="mt-1 rounded border border-[var(--primary)] bg-[var(--primary)] px-2 py-0.5 text-[10.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
                        >
                          采用新版
                        </button>
                      )}
                    </div>
                  ))}
                </div>
              </div>
            )}

            {summary.missing > 0 && (
              <div className="rounded border border-[var(--warning)]/40 bg-[var(--warning-soft)] px-2 py-1.5 text-[11px] text-[var(--foreground)]">
                <div>
                  有 {summary.missing} 条已选知识已失效或无权限（{summary.missingItems.map(i => i.title).join('、')}），已阻止写入。
                </div>
                <div className="mt-1 flex gap-2">
                  <button
                    onClick={props.onRemoveMissing}
                    className="font-medium underline hover:opacity-80"
                  >
                    移除失效项
                  </button>
                  <button
                    onClick={props.onReloadKB}
                    className="font-medium underline hover:opacity-80"
                  >
                    重试刷新
                  </button>
                </div>
              </div>
            )}

            {summary.unavailable > 0 && (
              <div className="rounded border border-[var(--border)] bg-[var(--muted)] px-2 py-1.5 text-[11px] text-[var(--foreground)]">
                <div>
                  有 {summary.unavailable} 条已选知识来源暂时不可达，已暂停写入以保留勾选。
                </div>
                <div className="mt-1 flex gap-2">
                  <button
                    onClick={props.onReloadKB}
                    className="font-medium underline hover:opacity-80"
                  >
                    重试刷新
                  </button>
                </div>
              </div>
            )}

            {kbError && (
              <div className="flex items-center justify-between gap-2 text-[11px] text-[var(--destructive)]">
                <span className="min-w-0 truncate">{kbError}</span>
                <button onClick={props.onReloadKB} className="shrink-0 underline">
                  重试
                </button>
              </div>
            )}

            <div className="flex items-center justify-between gap-2 text-[11px] text-[var(--muted-foreground)]">
              <span className="min-w-0 truncate">
                {summary.missing > 0
                  ? `已选 ${summary.valid} 条有效（${summary.missing} 条已失效，当前显示 ${summary.visible} 条）· ~${summary.estTok} tokens`
                  : summary.hidden > 0
                    ? `已选 ${summary.total} 条（当前显示 ${summary.visible} 条）· ~${summary.estTok} tokens`
                    : `已选 ${summary.total} 条 · ~${summary.estTok} tokens（省 ~${summary.savedTok}）`}
              </span>
              {hasWorktree && (
                <button
                  onClick={props.onRequestClear}
                  disabled={kbLoading || kbWriting}
                  className="shrink-0 text-[10.5px] text-[var(--muted-foreground)] underline hover:text-[var(--foreground)] disabled:opacity-50"
                >
                  清空生成区
                </button>
              )}
            </div>

            {(lastWritten || kbLoading) && (
              <div className="text-[10.5px] leading-tight text-[var(--muted-foreground)]">
                {lastWritten
                  ? lastWritten.cleared
                    ? '上次操作：已清空生成区'
                    : `上次已写入 ${lastWritten.snippetCount} 条${lastWritten.omittedCount > 0 ? `（另有 ${lastWritten.omittedCount} 条超预算）` : ''}`
                  : ''}
                {lastWritten && summary.dirtySinceWrite ? ' · 与当前勾选有差异' : ''}
                {kbLoading ? `${lastWritten ? ' · ' : ''}筛选刷新中…` : ''}
              </div>
            )}

            <div className="flex gap-1.5">
              <button
                onClick={props.onWriteContext}
                disabled={writeBlocked}
                title={writeBlockedTitle}
                className="h-7 flex-1 rounded-md border border-[var(--border)] bg-[var(--card)] text-[11.5px] font-medium hover:bg-[var(--accent)] disabled:cursor-not-allowed disabled:opacity-50"
              >
                写入 context.md
              </button>
              <button
                onClick={props.onInjectActive}
                disabled={writeBlocked}
                title={writeBlockedTitle}
                className="h-7 flex-1 rounded-md border border-[var(--primary)] bg-[var(--primary)] text-[11.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-50"
              >
                写入并注入 TUI
              </button>
            </div>
          </div>
        </div>
      ) : (
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="flex items-center justify-between border-b border-[var(--border)] px-3 py-2">
            <span className="text-[11.5px] text-[var(--muted-foreground)]">TMH 0-Token 安全线检查</span>
            <button
              onClick={props.onRunRiskCheck}
              disabled={riskLoading}
              className="flex h-7 items-center gap-1 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-2.5 text-[11.5px] font-medium text-[var(--primary-foreground)] hover:brightness-110 disabled:opacity-50"
            >
              <ShieldCheck className="h-3.5 w-3.5" />
              <span>{riskLoading ? '检查中…' : '运行预检'}</span>
            </button>
          </div>
          <div className="flex-1 overflow-y-auto p-2.5">
            <div className="mb-2 rounded-md border border-[var(--border)] bg-[var(--card)] p-2.5">
              <div className="mb-1 text-[11px] font-semibold text-[var(--muted-foreground)]">风险分级</div>
              {riskResult ? (
                <div className="text-[12px]">
                  <span className="font-semibold text-[var(--foreground)]">
                    [{riskResult.engine}] {riskResult.tier}
                  </span>
                  <div className="mt-1 text-[var(--muted-foreground)]">{riskResult.summary}</div>
                </div>
              ) : (
                <div className="text-[12px] text-[var(--muted-foreground)]">尚未检查</div>
              )}
            </div>

            <div className="mb-2 rounded-md border border-[var(--border)] bg-[var(--card)] p-2.5">
              <div className="mb-1 text-[11px] font-semibold text-[var(--muted-foreground)]">Git 改动摘要</div>
              <pre className="max-h-[190px] overflow-y-auto whitespace-pre-wrap break-words font-mono text-[11px] text-[var(--foreground)]">
                {diffText || '工作区干净'}
              </pre>
            </div>

            <div className="rounded-md border border-[var(--border)] bg-[var(--card)] p-2.5">
              <div className="mb-1 text-[11px] font-semibold text-[var(--muted-foreground)]">
                交接上下文 (.webuddy-handoff.md)
              </div>
              <pre className="max-h-[190px] overflow-y-auto whitespace-pre-wrap break-words font-mono text-[11px] text-[var(--foreground)]">
                {handoffText || '无交接记录'}
              </pre>
            </div>
          </div>
        </div>
      )}
    </aside>
  );
}
