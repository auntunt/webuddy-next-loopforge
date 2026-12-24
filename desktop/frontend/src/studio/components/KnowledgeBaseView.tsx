import { useEffect, useState } from 'react';
import {
  AlertTriangleIcon,
  BookOpenIcon,
  CheckIcon,
  FileCode2Icon,
  FolderGit2Icon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  ZapIcon,
} from 'lucide-react';
import type { ContextSnippet, ContextStaleStatus, WorktreeStatus } from '../../lib/types';
import {
  buildGitKBPublishPayload,
  detectKBScopeMismatch,
  formatWorktreeScopeOptionLabel,
  isKBSnippetExecutable,
  kbSnippetKey,
  validateKBMountTarget,
  type KBPendingChange,
} from '../../lib/kbSelection';
import ChatMarkdown, { Button, Input, Textarea } from '../adapters/ui';
import { webuddyCompanionApi as api, type CollabKBSearchItem } from '../client';

export interface UnifiedKBBridgeProps {
  worktrees: WorktreeStatus[];
  selectedWtId: string;
  activeWorktree?: WorktreeStatus | null;
  activeWorktreeProjectId?: string;
  activeWorktreeLocalOnly?: boolean;
  onSelectWorktree: (id: string) => void;
  snippets: ContextSnippet[];
  selectedKeySet: Set<string>;
  kbLoading: boolean;
  kbWriting: boolean;
  kbError: string;
  contextStale: ContextStaleStatus | null;
  pendingChangedByKey: Record<string, KBPendingChange>;
  onToggleSnippet: (snippet: ContextSnippet) => void;
  onAdoptKbUpdate: (key: string) => void;
  onReloadKB: () => void;
  onWriteContext: () => void;
  onInjectActive: () => void;
  hasActiveSession: boolean;
}

const KIND_LABELS: Record<string, string> = {
  all: '全部',
  team_rule: '团队规则',
  human_doc: '文档',
  topic_doc: '事项共识',
  code_ref: '代码索引',
};

export function KnowledgeBaseView({
  base,
  projectId,
  projectName,
  kbBridge,
  onNotify,
}: {
  base: string;
  projectId: string;
  projectName: string;
  kbBridge: UnifiedKBBridgeProps;
  onNotify: (msg: string) => void;
}) {
  const [query, setQuery] = useState('');
  const [kindFilter, setKindFilter] = useState<string>('all');
  const [items, setItems] = useState<CollabKBSearchItem[]>([]);
  const [totalIndexed, setTotalIndexed] = useState(0);
  const [searching, setSearching] = useState(false);
  const [searchError, setSearchError] = useState('');
  const [activeItem, setActiveItem] = useState<CollabKBSearchItem | null>(null);
  const [docContent, setDocContent] = useState<{ title: string; content: string } | null>(null);
  const [docLoading, setDocLoading] = useState(false);
  const [syncingGit, setSyncingGit] = useState(false);
  const [creatingRule, setCreatingRule] = useState(false);
  const [ruleTitle, setRuleTitle] = useState('');
  const [ruleContent, setRuleContent] = useState('');
  const [ruleScope, setRuleScope] = useState<'project' | 'org'>(() => (projectId ? 'project' : 'org'));
  const [publishing, setPublishing] = useState(false);

  useEffect(() => {
    setRuleScope(projectId ? 'project' : 'org');
  }, [projectId, creatingRule]);

  const runSearch = async (q: string) => {
    if (!base) return;
    setSearching(true);
    setSearchError('');
    try {
      const res = await api.searchCollabKB(base, {
        query: q.trim() || '团队规则',
        ...(projectId ? { projectId } : {}),
        limit: 40,
      });
      setItems(res.items || []);
      setTotalIndexed(res.totalIndexed || 0);
    } catch (e) {
      setSearchError(e instanceof Error ? e.message : String(e));
    } finally {
      setSearching(false);
    }
  };

  useEffect(() => {
    const timer = setTimeout(() => void runSearch(query), 180);
    return () => clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [base, projectId, query]);

  useEffect(() => {
    if (!activeItem || !base) {
      setDocContent(null);
      return;
    }
    let stopped = false;
    setDocLoading(true);
    void api
      .fetchCollabDocument(base, {
        source: activeItem.source,
        path: activeItem.path,
        ...(projectId ? { projectId } : {}),
      })
      .then((res) => {
        if (!stopped) setDocContent({ title: res.title || activeItem.title, content: res.content });
      })
      .catch(() => {
        if (!stopped) setDocContent({ title: activeItem.title, content: activeItem.snippet });
      })
      .finally(() => {
        if (!stopped) setDocLoading(false);
      });
    return () => {
      stopped = true;
    };
  }, [activeItem, base, projectId]);

  const filteredItems =
    kindFilter === 'all' ? items : items.filter((item) => item.kind === kindFilter);

  const handleSyncGit = async () => {
    setSyncingGit(true);
    try {
      const { result } = await api.syncGitKB(base);
      onNotify(`已从共享 Git 同步 ${result.snippetCount} 条团队知识`);
      kbBridge.onReloadKB();
      await runSearch(query);
    } catch (e) {
      onNotify(e instanceof Error ? e.message : 'Git 知识库同步失败');
    } finally {
      setSyncingGit(false);
    }
  };

  const handlePublishRule = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!ruleTitle.trim() || !ruleContent.trim()) return;
    setPublishing(true);
    try {
      const payload = buildGitKBPublishPayload({
        title: ruleTitle,
        content: ruleContent,
        category: 'rules',
        projectId,
        scope: ruleScope,
        commit: true,
        push: true,
      });
      const { result } = await api.publishGitKB(base, payload);
      onNotify(
        result.pushed
          ? '新规则已写入团队知识库（需在目标工作区手动挂载后生效）'
          : '新规则已保存到本地知识仓库',
      );
      setRuleTitle('');
      setRuleContent('');
      setCreatingRule(false);
      kbBridge.onReloadKB();
      await runSearch(query);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : '发布规则失败');
    } finally {
      setPublishing(false);
    }
  };

  const pendingChanges = Object.values(kbBridge.pendingChangedByKey);
  const targetWorktree =
    kbBridge.worktrees.find((wt) => wt.id === kbBridge.selectedWtId) ??
    kbBridge.activeWorktree ??
    null;
  const scopeMismatch = detectKBScopeMismatch(projectId, targetWorktree);
  const selectedSnippets = kbBridge.snippets.filter((sn) =>
    kbBridge.selectedKeySet.has(kbSnippetKey(sn)),
  );
  const mountGuard = validateKBMountTarget(selectedSnippets, targetWorktree);

  return (
    <div data-wb="kb-workspace" data-testid="unified-kb-view">
      {/* Left column: Search + Results + Executable Snippets */}
      <div data-wb="kb-col">
        <div data-wb="kb-card">
          <div className="flex flex-wrap items-center justify-between gap-2 mb-3">
            <div className="flex items-center gap-2 min-w-0 flex-1">
              <BookOpenIcon size={16} className="shrink-0" />
              <strong className="truncate text-[14px]">
                团队知识库{projectName ? ` · ${projectName}` : ''}
              </strong>
              <small className="whitespace-nowrap shrink-0">已索引 {totalIndexed}</small>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="sm" variant="ghost" className="whitespace-nowrap shrink-0" disabled={syncingGit} onClick={() => void handleSyncGit()}>
                <RefreshCwIcon size={13} className={syncingGit ? 'animate-spin' : ''} />
                同步 Git
              </Button>
              <Button size="sm" variant="default" className="whitespace-nowrap shrink-0" onClick={() => setCreatingRule((v) => !v)}>
                <PlusIcon size={13} />
                新建规则
              </Button>
            </div>
          </div>

          <div className="relative mb-2.5">
            <SearchIcon
              size={14}
              className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 opacity-55"
            />
            <Input
              aria-label="搜索团队知识与规则"
              placeholder="搜索团队规范、历史决策、项目文档…"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              className="pl-8"
            />
          </div>

          <div className="flex flex-wrap gap-1.5">
            {Object.entries(KIND_LABELS).map(([key, label]) => (
              <Button
                key={key}
                size="xs"
                variant={kindFilter === key ? 'default' : 'ghost'}
                onClick={() => setKindFilter(key)}
              >
                {label}
              </Button>
            ))}
          </div>
        </div>

        {creatingRule && (
          <form data-wb="kb-card" className="flex flex-col gap-2.5" onSubmit={(e) => void handlePublishRule(e)}>
            <strong className="text-[13px]">发布新团队规则（写入团队知识库，需在目标工作区手动挂载）</strong>
            <div className="flex flex-wrap items-center gap-1.5 text-[12px]" role="group" aria-label="规则适用范围">
              <span className="opacity-75">适用范围：</span>
              <Button
                type="button"
                size="xs"
                variant={ruleScope === 'project' ? 'default' : 'ghost'}
                disabled={publishing || !projectId}
                title={!projectId ? '当前为全部项目浏览模式，请先选择项目再发布项目级规则' : undefined}
                onClick={() => setRuleScope('project')}
              >
                当前项目{projectName ? `（${projectName}）` : ''}
              </Button>
              <Button
                type="button"
                size="xs"
                variant={ruleScope === 'org' ? 'default' : 'ghost'}
                disabled={publishing}
                onClick={() => setRuleScope('org')}
              >
                全团队共享
              </Button>
            </div>
            <Input
              placeholder="规则标题（如：API 金额必须使用分整型）"
              value={ruleTitle}
              onChange={(e) => setRuleTitle(e.target.value)}
              required
              disabled={publishing}
            />
            <Textarea
              rows={4}
              placeholder="详细约定、适用范围与验证要求…"
              value={ruleContent}
              onChange={(e) => setRuleContent(e.target.value)}
              required
              disabled={publishing}
            />
            <div className="flex justify-end gap-2">
              <Button size="sm" variant="ghost" onClick={() => setCreatingRule(false)} disabled={publishing}>
                取消
              </Button>
              <Button size="sm" type="submit" disabled={publishing}>
                {publishing ? '发布中…' : '发布到知识库'}
              </Button>
            </div>
          </form>
        )}

        <div className="flex flex-col gap-2">
          {searchError && (
            <p data-wb="inline-alert" role="alert">
              {searchError}
            </p>
          )}
          {searching && !filteredItems.length && <small className="px-1">正在检索团队知识…</small>}
          {filteredItems.map((item) => {
            const isSelected = activeItem?.id === item.id;
            return (
              <button
                key={item.id}
                type="button"
                data-wb="kb-list-item"
                data-active={isSelected}
                onClick={() => setActiveItem(item)}
              >
                <div className="flex items-center justify-between gap-2 w-full">
                  <strong className="text-[13.5px] truncate">{item.title}</strong>
                  <small className="shrink-0">{KIND_LABELS[item.kind] ?? item.kind}</small>
                </div>
                <p className="m-0 text-[12px] text-[var(--wb-muted)] line-clamp-2">{item.snippet}</p>
                <small className="truncate opacity-75">{item.reason || item.path}</small>
              </button>
            );
          })}
          {!searching && !filteredItems.length && (
            <div data-wb="kb-card" className="text-center py-6">
              <small>未找到匹配的知识条目，换个关键词或点击「新建规则」。</small>
            </div>
          )}
        </div>
      </div>

      {/* Right column: Full document reader + Worktree Context Injection (SHA-256 guarded) */}
      <div data-wb="kb-col">
        {activeItem ? (
          <article data-wb="kb-card" className="flex flex-col gap-2">
            <div className="flex items-center justify-between gap-2 border-b border-[var(--wb-line)] pb-2">
              <div>
                <h2 className="m-0 text-[16px] font-semibold">{docContent?.title || activeItem.title}</h2>
                <small>{activeItem.path}</small>
              </div>
              <Button size="sm" variant="ghost" onClick={() => setActiveItem(null)}>
                关闭正文
              </Button>
            </div>
            {docLoading ? (
              <small>正在读取全文…</small>
            ) : (
              <ChatMarkdown text={docContent?.content || activeItem.snippet} />
            )}
          </article>
        ) : (
          <div data-wb="kb-card" className="flex flex-col gap-1">
            <strong className="text-[14px]">点击左侧任意知识条目可阅读全文</strong>
            <small>
              下方可直接勾选当前项目已批准的执行规则，安全写入工作区的 <code>.webuddy/context.md</code> 并一键注入 AI 终端。
            </small>
          </div>
        )}

        {/* Executable Knowledge Injection Panel (reuses App.tsx SHA-256 conflict-guarded state) */}
        <section data-wb="kb-card" className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <FolderGit2Icon size={16} />
              <strong className="text-[14px]">工作区执行知识挂载（.webuddy/context.md）</strong>
            </div>
            <div className="flex items-center gap-2">
              {kbBridge.worktrees.length > 0 && (
                <select
                  aria-label="目标本地工作区"
                  value={kbBridge.selectedWtId}
                  onChange={(e) => kbBridge.onSelectWorktree(e.target.value)}
                  className="h-7 rounded-md border border-[var(--wb-line)] bg-[var(--wb-card)] px-2 text-[12px]"
                >
                  {kbBridge.worktrees.map((wt) => (
                    <option key={wt.id} value={wt.id}>
                      {formatWorktreeScopeOptionLabel(wt)}
                    </option>
                  ))}
                </select>
              )}
              <Button size="xs" variant="ghost" onClick={kbBridge.onReloadKB} disabled={kbBridge.kbLoading}>
                <RefreshCwIcon size={12} className={kbBridge.kbLoading ? 'animate-spin' : ''} />
                刷新目录
              </Button>
            </div>
          </div>

          {scopeMismatch.mismatch && (
            <div
              data-wb="kb-scope-banner"
              data-reason={scopeMismatch.reason}
              className="flex items-start gap-2 rounded-md border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-[12px]"
            >
              <AlertTriangleIcon size={14} className="shrink-0 mt-0.5 text-[var(--wb-warning)]" />
              <div className="min-w-0">
                <strong className="block">{scopeMismatch.bannerTitle}</strong>
                <span className="opacity-90">{scopeMismatch.bannerDetail}</span>
              </div>
            </div>
          )}

          {mountGuard.action === 'block' && mountGuard.message && (
            <div
              role="alert"
              className="flex items-start gap-2 rounded-md border border-red-500/30 bg-red-500/10 px-3 py-2 text-[12px] text-red-700 dark:text-red-300"
            >
              <AlertTriangleIcon size={14} className="shrink-0 mt-0.5" />
              <span>{mountGuard.message}</span>
            </div>
          )}

          {kbBridge.kbError && <small className="text-[var(--wb-warning)]">{kbBridge.kbError}</small>}

          {kbBridge.contextStale?.hasStale && (
            <div className="flex items-center gap-2 rounded-md bg-amber-500/10 px-3 py-2 text-[12px] text-[var(--wb-warning)]">
              <AlertTriangleIcon size={14} />
              <span>
                工作区已有 {kbBridge.contextStale.staleCount} 条知识规则发生变更，请确认更新后再写入。
              </span>
            </div>
          )}

          {pendingChanges.length > 0 && (
            <div className="flex flex-col gap-1.5 rounded-md border border-[var(--wb-warning)]/30 bg-amber-500/5 p-2.5 text-[12px]">
              <strong>待确认的新版规则变化（{pendingChanges.length} 条）</strong>
              {pendingChanges.map((chg) => (
                <div key={chg.key} className="flex items-start justify-between gap-2 border-t border-[var(--wb-line)] pt-1.5">
                  <div className="min-w-0">
                    <div className="font-medium">{chg.latest.title}</div>
                    {chg.removedExcerpt && <div className="text-red-600 dark:text-red-400">− {chg.removedExcerpt}</div>}
                    {chg.addedExcerpt && <div className="text-emerald-600 dark:text-emerald-400">+ {chg.addedExcerpt}</div>}
                  </div>
                  <Button size="xs" variant="default" onClick={() => kbBridge.onAdoptKbUpdate(chg.key)}>
                    确认采用新版
                  </Button>
                </div>
              ))}
            </div>
          )}

          <div className="flex flex-col gap-1.5 max-h-[260px] overflow-y-auto">
            {kbBridge.snippets.map((sn) => {
              const key = kbSnippetKey(sn);
              const checked = kbBridge.selectedKeySet.has(key);
              const executable = isKBSnippetExecutable(sn);
              return (
                <label
                  key={key}
                  className="flex items-start gap-2 rounded-md border border-[var(--wb-line)]/70 px-2.5 py-2 text-[12.5px] cursor-pointer"
                >
                  <input
                    type="checkbox"
                    checked={checked}
                    disabled={!executable}
                    onChange={() => kbBridge.onToggleSnippet(sn)}
                    className="mt-0.5"
                  />
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className="font-medium truncate">{sn.title}</span>
                      <small className="opacity-70">{sn.source}</small>
                      {!executable && <small className="text-[var(--wb-warning)]">仅可读 · 未批准执行</small>}
                    </div>
                    <p className="m-0 text-[11.5px] text-[var(--wb-muted)] line-clamp-2">
                      {sn.summary || sn.content}
                    </p>
                  </div>
                  {checked && <CheckIcon size={13} className="shrink-0 text-emerald-600 mt-0.5" />}
                </label>
              );
            })}
            {!kbBridge.snippets.length && !kbBridge.kbLoading && (
              <small>当前工作区暂无可挂载的知识条目。</small>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2 pt-1">
            <Button
              size="sm"
              variant="default"
              disabled={
                !kbBridge.selectedWtId ||
                kbBridge.kbWriting ||
                pendingChanges.length > 0 ||
                mountGuard.action === 'block'
              }
              onClick={kbBridge.onWriteContext}
            >
              <FileCode2Icon size={14} />
              {kbBridge.kbWriting ? '写入中…' : `写入 .webuddy/context.md（已选 ${kbBridge.selectedKeySet.size} 条）`}
            </Button>
            {kbBridge.hasActiveSession && (
              <Button
                size="sm"
                variant="outline"
                disabled={
                  !kbBridge.selectedWtId ||
                  kbBridge.kbWriting ||
                  pendingChanges.length > 0 ||
                  mountGuard.action === 'block'
                }
                onClick={kbBridge.onInjectActive}
              >
                <ZapIcon size={14} />
                写入并注入当前终端
              </Button>
            )}
          </div>
        </section>
      </div>
    </div>
  );
}
