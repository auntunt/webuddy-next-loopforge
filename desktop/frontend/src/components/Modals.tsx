import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { FolderOpen, Link2 } from 'lucide-react';
import { pickRepoFolder } from '../lib/api';
import type { BridgeStatus, ConfigView, PendingCollabLoop } from '../lib/types';

interface NewWorktreeModalProps {
  open: boolean;
  onClose: () => void;
  onCreate: (repoPath: string, branch: string, baseBranch: string) => void;
}

export function NewWorktreeModal({ open, onClose, onCreate }: NewWorktreeModalProps) {
  const [repoPath, setRepoPath] = useState('');
  const [branch, setBranch] = useState('');
  const [baseBranch, setBaseBranch] = useState('');

  if (!open) return null;

  return (
    <div onClick={onClose} className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 backdrop-blur-sm">
      <div onClick={e => e.stopPropagation()} className="w-[460px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-4.5 shadow-[var(--shadow-popover)]">
        <h3 className="mb-3.5 text-[14.5px] font-semibold">新建 / 绑定隔离 Git Worktree</h3>
        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">本地仓库目录</label>
          <div className="flex gap-1.5">
            <input
              value={repoPath}
              onChange={e => setRepoPath(e.target.value)}
              placeholder="/Users/.../my-repo"
              className="h-8 min-w-0 flex-1 rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
            />
            <button
              onClick={async () => {
                const picked = await pickRepoFolder();
                if (picked) setRepoPath(picked);
              }}
              className="flex h-8 items-center gap-1 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] hover:bg-[var(--accent)]"
            >
              <FolderOpen className="h-3.5 w-3.5" />
              <span>浏览…</span>
            </button>
          </div>
        </div>

        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">工作分支名</label>
          <input
            value={branch}
            onChange={e => setBranch(e.target.value)}
            placeholder="feat/my-task"
            className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
          />
        </div>

        <div className="mb-4">
          <label className="mb-1 block text-[11.5px] font-medium text-[var(--muted-foreground)]">基线分支（可选）</label>
          <input
            value={baseBranch}
            onChange={e => setBaseBranch(e.target.value)}
            placeholder="main"
            className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]"
          />
        </div>

        <div className="flex justify-end gap-2">
          <button onClick={onClose} className="h-8 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] hover:bg-[var(--accent)]">
            取消
          </button>
          <button
            onClick={() => onCreate(repoPath.trim(), branch.trim(), baseBranch.trim())}
            className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
          >
            创建
          </button>
        </div>
      </div>
    </div>
  );
}

interface SettingsModalProps {
  open: boolean;
  config: ConfigView | null;
  onClose: () => void;
  onSave: (body: Record<string, unknown>) => void;
  onInstallProtocol: () => void;
}

export function SettingsModal({ open, config, onClose, onSave, onInstallProtocol }: SettingsModalProps) {
  const [serverUrl, setServerUrl] = useState('');
  const [apiToken, setApiToken] = useState('');
  const [wtRoot, setWtRoot] = useState('');
  const [repoPaths, setRepoPaths] = useState('{}');
  const [runnerToken, setRunnerToken] = useState('');

  const wasOpenRef = useRef(false);
  useLayoutEffect(() => {
    const opening = open && !wasOpenRef.current;
    wasOpenRef.current = open;
    if (opening) {
      setServerUrl(config?.serverUrl || '');
      setApiToken('');
      setWtRoot(config?.worktreeRoot || '');
      setRepoPaths(JSON.stringify(config?.repoPaths || {}, null, 2));
      setRunnerToken('');
    }
  }, [open, config]);

  if (!open) return null;

  return (
    <div onClick={onClose} className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 backdrop-blur-sm">
      <div onClick={e => e.stopPropagation()} className="w-[480px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-4.5 shadow-[var(--shadow-popover)]">
        <h3 className="mb-3.5 text-[14.5px] font-semibold">Companion 连接与本地映射</h3>
        <div className="mb-2.5">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">Webuddy 控制面 URL</label>
          <input value={serverUrl} onChange={e => setServerUrl(e.target.value)} className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="mb-2.5">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">API Bearer Token（留空保持不变）</label>
          <input type="password" value={apiToken} onChange={e => setApiToken(e.target.value)} placeholder="个人设置 -> API Tokens" className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="mb-2.5">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">Worktree 根目录</label>
          <input value={wtRoot} onChange={e => setWtRoot(e.target.value)} className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="mb-2.5">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">仓库本地路径映射 JSON</label>
          <textarea rows={3} value={repoPaths} onChange={e => setRepoPaths(e.target.value)} className="w-full rounded-md border border-[var(--border)] bg-[var(--background)] p-2 font-mono text-[11.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="mb-4">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">Runner Bootstrap Token（可选）</label>
          <input type="password" value={runnerToken} onChange={e => setRunnerToken(e.target.value)} className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>

        <div className="flex items-center justify-between">
          <button onClick={onInstallProtocol} className="flex h-7 items-center gap-1.5 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 text-[11.5px] hover:bg-[var(--accent)]">
            <Link2 className="h-3.5 w-3.5" />
            <span>注册 webuddy:// 协议</span>
          </button>
          <div className="flex gap-2">
            <button onClick={onClose} className="h-8 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] hover:bg-[var(--accent)]">
              取消
            </button>
            <button
              onClick={() => {
                const body: Record<string, unknown> = {
                  serverUrl,
                  worktreeRoot: wtRoot,
                  repoPaths: JSON.parse(repoPaths || '{}'),
                };
                if (apiToken.trim()) body.apiToken = apiToken.trim();
                if (runnerToken.trim()) body.runner = { bootstrapToken: runnerToken.trim(), enabled: true };
                onSave(body);
              }}
              className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
            >
              保存
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

interface ManualTasteModalProps {
  open: boolean;
  onClose: () => void;
  onSave: (dim: string, title: string, rule: string) => void;
}

export function ManualTasteModal({ open, onClose, onSave }: ManualTasteModalProps) {
  const [dim, setDim] = useState('architecture');
  const [title, setTitle] = useState('');
  const [rule, setRule] = useState('');

  if (!open) return null;

  return (
    <div onClick={onClose} className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 backdrop-blur-sm">
      <div onClick={e => e.stopPropagation()} className="w-[460px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-4.5 shadow-[var(--shadow-popover)]">
        <h3 className="mb-3.5 text-[14.5px] font-semibold">补充个人工程品味 / 约束</h3>
        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">所属维度</label>
          <select value={dim} onChange={e => setDim(e.target.value)} className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2 text-[12.5px] outline-none">
            <option value="architecture">架构边界与分层</option>
            <option value="coding_taste">编码品味与风格</option>
            <option value="anti_pattern">避坑红线与纠偏</option>
            <option value="workflow">研发协作与流程</option>
            <option value="domain_rule">业务规则与约束</option>
            <option value="tooling">工具链与环境约定</option>
          </select>
        </div>
        <div className="mb-3">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">标题</label>
          <input value={title} onChange={e => setTitle(e.target.value)} placeholder="简短清晰的标题" className="h-8 w-full rounded-md border border-[var(--border)] bg-[var(--background)] px-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="mb-4">
          <label className="mb-1 block text-[11.5px] text-[var(--muted-foreground)]">规则正文</label>
          <textarea rows={4} value={rule} onChange={e => setRule(e.target.value)} placeholder="明确做法、约束与判断标准…" className="w-full rounded-md border border-[var(--border)] bg-[var(--background)] p-2.5 text-[12.5px] outline-none focus:border-[var(--primary)]" />
        </div>
        <div className="flex justify-end gap-2">
          <button onClick={onClose} className="h-8 rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] hover:bg-[var(--accent)]">
            取消
          </button>
          <button
            onClick={() => {
              if (!rule.trim()) return;
              onSave(dim, title.trim(), rule.trim());
              setTitle('');
              setRule('');
            }}
            className="h-8 rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 text-[12px] font-medium text-[var(--primary-foreground)] hover:brightness-110"
          >
            保存
          </button>
        </div>
      </div>
    </div>
  );
}

interface RemoveWorktreeModalProps {
  path: string;
  dirtyFiles?: string[];
  busy: boolean;
  onClose: () => void;
  onRemove: (mode: 'keep' | 'delete' | 'force') => void;
}

export function RemoveWorktreeModal({ path, dirtyFiles, busy, onClose, onRemove }: RemoveWorktreeModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const el = dialog.current!;
    el.showModal();
    return () => el.close();
  }, []);

  return (
    <dialog ref={dialog} aria-labelledby="remove-title" onCancel={e => {
      e.preventDefault();
      if (!busy) onClose();
    }} className="m-auto w-[480px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50">
      <h3 id="remove-title" className="text-[15px] font-semibold">{dirtyFiles ? '强制删除会丢失以下未提交修改' : '移除工作区'}</h3>
      <p className="my-3 break-all">{path}</p>
      {dirtyFiles && (
        <pre className="mb-3 max-h-[36vh] overflow-auto rounded bg-[var(--background)] p-2">{dirtyFiles.join('\n')}</pre>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        <button disabled={busy} className="rounded-md px-2 py-2 hover:bg-[var(--accent)]" onClick={onClose}>取消</button>
        <button disabled={busy} className="rounded-md border border-[var(--border)] px-2 py-2 hover:bg-[var(--accent)]" onClick={() => onRemove('keep')}>仅从列表移除（保留本地文件）</button>
        <button key={dirtyFiles ? 'force' : 'delete'} disabled={busy} className="rounded-md px-2 py-2 text-[var(--destructive)] hover:bg-[var(--accent)]" onClick={() => onRemove(dirtyFiles ? 'force' : 'delete')}>
          {dirtyFiles ? '强制删除并丢弃修改' : '删除本地工作区'}
        </button>
      </div>
    </dialog>
  );
}

interface ContextConflictModalProps {
  clearMode: boolean;
  reason?: string;
  message: string;
  existingPreview?: string;
  resolvedPreview?: string;
  allowedModes?: string[];
  markerCount?: number;
  busy: boolean;
  onClose: () => void;
  onResolve: (mode: 'backup_and_replace' | 'append' | 'preserve_and_replace') => void;
}

export function ContextConflictModal({
  clearMode,
  reason,
  message,
  existingPreview,
  resolvedPreview,
  allowedModes,
  markerCount,
  busy,
  onClose,
  onResolve,
}: ContextConflictModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [previewTab, setPreviewTab] = useState<'existing' | 'resolved'>('existing');

  useEffect(() => {
    const el = dialog.current!;
    el.showModal();
    return () => el.close();
  }, []);

  useEffect(() => {
    setPreviewTab('existing');
  }, [existingPreview, resolvedPreview]);

  const reasonHint =
    reason === 'managed_block_modified'
      ? '生成区块内存在人工改写，自动覆盖会丢失这些修改。'
      : reason === 'malformed_markers' || reason === 'append_would_duplicate_markers'
        ? `文件中的 Webuddy 区块标记${markerCount && markerCount > 1 ? `有 ${markerCount} 组重复或` : ''}不完整，已自动保护原文件。`
        : '现有文件包含未标记的本地内容，已自动保护原文件。';

  const canAppend = !clearMode && (allowedModes ? allowedModes.includes('append') : reason === 'unmarked_existing_file');
  const canPreserve = !clearMode && (allowedModes ? allowedModes.includes('preserve_and_replace') : reason !== 'unmarked_existing_file');
  const shownPreview = previewTab === 'resolved' && resolvedPreview ? resolvedPreview : existingPreview;

  return (
    <dialog
      ref={dialog}
      aria-labelledby="ctx-conflict-title"
      onCancel={e => {
        e.preventDefault();
        if (!busy) onClose();
      }}
      className="m-auto w-[500px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50"
    >
      <h3 id="ctx-conflict-title" className="text-[15px] font-semibold">
        无法安全合并现有 .webuddy/context.md
      </h3>
      <p className="mt-2 text-[12px] text-[var(--muted-foreground)]">{message || reasonHint}</p>
      {resolvedPreview && (
        <div className="mt-2 flex gap-1.5 text-[11px]">
          <button
            type="button"
            disabled={busy}
            onClick={() => setPreviewTab('existing')}
            className={`rounded border px-2 py-0.5 ${
              previewTab === 'existing'
                ? 'border-[var(--primary)] bg-[var(--primary-soft)] font-medium text-[var(--foreground)]'
                : 'border-[var(--border)] text-[var(--muted-foreground)] hover:bg-[var(--accent)]'
            }`}
          >
            当前文件
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => setPreviewTab('resolved')}
            className={`rounded border px-2 py-0.5 ${
              previewTab === 'resolved'
                ? 'border-[var(--primary)] bg-[var(--primary-soft)] font-medium text-[var(--foreground)]'
                : 'border-[var(--border)] text-[var(--muted-foreground)] hover:bg-[var(--accent)]'
            }`}
          >
            重建后预览
          </button>
        </div>
      )}
      {shownPreview && (
        <pre
          className={`${resolvedPreview ? 'my-2 max-h-[30vh]' : 'my-3 max-h-[34vh]'} overflow-auto rounded border border-[var(--border)] bg-[var(--background)] p-2.5 font-mono text-[11px] leading-relaxed`}
        >
          {shownPreview}
        </pre>
      )}
      <div className="mt-3 flex flex-wrap justify-end gap-2">
        <button disabled={busy} className="rounded-md px-3 py-1.5 hover:bg-[var(--accent)]" onClick={onClose}>
          取消（保留原文件）
        </button>
        {canAppend ? (
          <button
            disabled={busy}
            className="rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]"
            onClick={() => onResolve('append')}
          >
            追加到文件末尾
          </button>
        ) : canPreserve ? (
          <button
            disabled={busy}
            className="rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]"
            onClick={() => onResolve('preserve_and_replace')}
          >
            保留人工改动并重建
          </button>
        ) : null}
        <button
          disabled={busy}
          className="rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 py-1.5 font-medium text-[var(--primary-foreground)] hover:brightness-110"
          onClick={() => onResolve('backup_and_replace')}
        >
          {clearMode ? '备份并清空' : '备份并覆盖'}
        </button>
      </div>
    </dialog>
  );
}

interface ContextClearModalProps {
  open: boolean;
  busy: boolean;
  onClose: () => void;
  onConfirm: () => void;
}

export function ContextClearModal({ open, busy, onClose, onConfirm }: ContextClearModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const el = dialog.current;
    if (!el) return;
    if (open && !el.open) el.showModal();
    if (!open && el.open) el.close();
  }, [open]);

  if (!open) return null;

  return (
    <dialog
      ref={dialog}
      aria-labelledby="ctx-clear-title"
      onCancel={e => {
        e.preventDefault();
        if (!busy) onClose();
      }}
      className="m-auto w-[440px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50"
    >
      <h3 id="ctx-clear-title" className="text-[15px] font-semibold">
        清空 .webuddy/context.md 的生成区
      </h3>
      <p className="mt-2 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
        将移除 Webuddy 自动生成的知识区块；区块之外手写的本地备注会原样保留。若无任何手写内容，则会移除该文件。
      </p>
      <div className="mt-4 flex justify-end gap-2">
        <button disabled={busy} className="rounded-md px-3 py-1.5 hover:bg-[var(--accent)]" onClick={onClose}>
          取消
        </button>
        <button
          disabled={busy}
          className="rounded-md border border-[var(--destructive)] px-3 py-1.5 font-medium text-[var(--destructive)] hover:bg-[var(--accent)]"
          onClick={onConfirm}
        >
          确认清空
        </button>
      </div>
    </dialog>
  );
}

interface ReusedDaemonQuitModalProps {
  open: boolean;
  status: BridgeStatus | null;
  loops: PendingCollabLoop[];
  serverUrl?: string;
  cancelingTopicId: string;
  busy: boolean;
  onClose: () => void;
  onCancelLoop: (topicId: string) => void;
  onOpenCollabWeb: () => void;
  onConfirmQuitWindow: () => void;
}

export function ReusedDaemonQuitModal({
  open,
  status,
  loops,
  serverUrl,
  cancelingTopicId,
  busy,
  onClose,
  onCancelLoop,
  onOpenCollabWeb,
  onConfirmQuitWindow,
}: ReusedDaemonQuitModalProps) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const el = dialog.current;
    if (!el) return;
    if (open && !el.open) el.showModal();
    if (!open && el.open) el.close();
  }, [open]);

  if (!open) return null;

  const activeCount = status?.activeLoops || 0;
  const waitingCount = status?.waitingLoops || 0;
  const hasServerUrl = Boolean(serverUrl && /^https?:\/\//i.test(serverUrl));

  return (
    <dialog
      ref={dialog}
      aria-labelledby="reused-quit-title"
      onCancel={e => {
        e.preventDefault();
        if (!busy) onClose();
      }}
      className="m-auto w-[520px] max-w-[94vw] rounded-xl bg-[var(--popover)] p-5 text-[13px] text-[var(--foreground)] shadow-[var(--shadow-popover)] backdrop:bg-black/50"
    >
      <h3 id="reused-quit-title" className="text-[15px] font-semibold">
        仅退出窗口，后台继续运行
      </h3>
      <p className="mt-2 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
        当前窗口复用已有本地后台进程，无法在此直接停止该共享进程。当前共有 {activeCount} 项运行中、{waitingCount} 项等待答复；仅关闭窗口后后台会继续运行。
      </p>

      {loops.length > 0 && (
        <div className="my-3 max-h-[32vh] space-y-2 overflow-y-auto rounded border border-[var(--border)] bg-[var(--background)] p-2.5">
          {loops.map(lp => (
            <div key={lp.id} className="flex items-start justify-between gap-2 rounded border border-[var(--border)] bg-[var(--card)] p-2">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-1.5 text-[11.5px] font-medium">
                  <span className="rounded bg-[var(--muted)] px-1.5 py-0.5 text-[10px]">
                    {lp.status === 'waiting_human' ? '等待答复' : '运行中'}
                  </span>
                  <span className="truncate font-mono">{lp.topicId}</span>
                </div>
                {lp.humanQuestion && (
                  <div className="mt-1 line-clamp-2 text-[11px] text-[var(--muted-foreground)]">{lp.humanQuestion}</div>
                )}
              </div>
              <button
                disabled={busy || cancelingTopicId === lp.topicId}
                onClick={() => onCancelLoop(lp.topicId)}
                className="shrink-0 rounded border border-[var(--destructive)] px-2 py-1 text-[11px] font-medium text-[var(--destructive)] hover:bg-[var(--accent)] disabled:opacity-50"
              >
                {cancelingTopicId === lp.topicId ? '取消中…' : '取消此任务'}
              </button>
            </div>
          ))}
        </div>
      )}

      <div className="mt-4 flex flex-wrap justify-end gap-2">
        <button disabled={busy} className="rounded-md px-3 py-1.5 hover:bg-[var(--accent)]" onClick={onClose}>
          返回
        </button>
        {hasServerUrl && (
          <button
            disabled={busy}
            className="rounded-md border border-[var(--border)] px-3 py-1.5 hover:bg-[var(--accent)]"
            onClick={onOpenCollabWeb}
          >
            打开协作网页
          </button>
        )}
        <button
          disabled={busy}
          className="rounded-md border border-[var(--primary)] bg-[var(--primary)] px-3 py-1.5 font-medium text-[var(--primary-foreground)] hover:brightness-110"
          onClick={onConfirmQuitWindow}
        >
          确认仅退出窗口
        </button>
      </div>
    </dialog>
  );
}
