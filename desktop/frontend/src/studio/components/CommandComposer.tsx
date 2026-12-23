import { useImperativeHandle, useRef, useState, type ReactNode, type Ref } from 'react';
import { ArrowUpIcon, CheckIcon, FileIcon, PaperclipIcon, ShieldCheckIcon, UserCheckIcon, XIcon } from 'lucide-react';
import { Button } from '../adapters/ui';
import { autoGrowTextarea, randomUUID, useMediaQuery } from '../adapters/utils';
import type { ProjectMember } from '../client';
import {
  deriveComposerSubmitLabel,
  formatProjectMemberName,
} from '../state/studioFocusHelpers';
import type { Studio } from '../state/useStudioCanvas';
import { AgentPill } from './AgentSwitch';

export interface CommandDraft {
  intent?: 'ai' | 'team';
  title?: string;
  text: string;
  target: string | null;
  projectId: string;
  repositoryId?: string;
  baseBranch?: string;
  acceptanceCriteria?: string;
  assigneeUserId?: number;
  reviewerUserId?: number;
  signerUserId?: number;
  files: File[];
  uploaded?: File[];
  sentText?: string;
}

export type CommandComposerHandle = {
  attach: (files: File[]) => void;
  prefill: (text: string) => void;
};

export function CommandComposer({
  ref,
  canvas,
  target,
  targetLabel,
  projectName,
  projectId,
  members = [],
  hidden,
  receipt,
  onSend,
  onSearch,
  onLater,
  laterCount,
}: {
  canvas?: Studio | undefined;
  target: string | null;
  ref?: Ref<CommandComposerHandle>;
  targetLabel: string;
  projectName: string;
  projectId: string;
  members?: ProjectMember[];
  hidden: boolean;
  receipt: ReactNode;
  onSearch: (query: string) => void;
  onSend: (draft: CommandDraft, progress: (next: CommandDraft) => void) => Promise<void>;
  onLater: (draft: CommandDraft, progress: (next: CommandDraft) => void) => Promise<void>;
  laterCount: number;
}) {
  const [draft, setDraft] = useState<CommandDraft | null>(null);
  const [expanded, setExpanded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [label, setLabel] = useState('');
  const [attachments, setAttachments] = useState<Array<{ id: string; file: File }>>([]);
  const narrow = useMediaQuery('max-sm');
  const fileInput = useRef<HTMLInputElement>(null);
  const textarea = useRef<HTMLTextAreaElement>(null);

  const lock = () => {
    if (!draft) setLabel(targetLabel);
    return draft ?? { text: '', target, projectId, files: [] };
  };

  const attach = (files: File[]) => {
    const current = lock();
    setDraft({ ...current, files: [...current.files, ...files] });
    setAttachments((old) => [...old, ...files.map((file) => ({ id: randomUUID(), file }))]);
  };

  useImperativeHandle(ref, () => ({
    attach(files) {
      if (!busy) attach(files);
    },
    prefill(text) {
      if (busy) return;
      if (!draft?.text.trim()) setDraft({ ...lock(), text });
      textarea.current?.focus();
    },
  }));

  const canCreate = !(draft ? draft.target : target);
  const ready = !!draft && (!!draft.text.trim() || !!draft.files.length || !!draft.title?.trim());
  const [intent, setIntent] = useState<'ai' | 'team'>('ai');

  const send = async (later = false) => {
    if (!draft || busy || !ready) return;
    setBusy(true);
    setError('');
    try {
      const current = canCreate && !target ? { ...draft, projectId } : draft;
      if (later) await onLater(current, setDraft);
      else await onSend(canvas ? { ...current, intent } : current, setDraft);
      setExpanded(false);
      setDraft(null);
      setAttachments([]);
      if (textarea.current) textarea.current.style.height = '';
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
    setBusy(false);
  };

  const currentUserId = canvas?.currentUser?.id;
  const assignedToColleague = Boolean(
    draft?.assigneeUserId && (!currentUserId || draft.assigneeUserId !== currentUserId),
  );
  const submitLabel = deriveComposerSubmitLabel({
    canvas: Boolean(canvas),
    intent,
    expanded,
    assigneeUserId: draft?.assigneeUserId,
    currentUserId,
    members,
  });
  const showRoleBar = canCreate && members.length > 0;
  const memberLabel = (m: ProjectMember) => formatProjectMemberName(m);

  return (
    <footer data-wb="composer-wrap" hidden={hidden}>
      {receipt}
      {error && (
        <p data-wb="inline-alert" role="alert">
          {error}
        </p>
      )}
      <form
        data-wb="composer"
        data-expanded={expanded}
        data-compact={!canvas && !expanded && canCreate && !ready && !target && !showRoleBar}
        onSubmit={(e) => {
          e.preventDefault();
          void send();
        }}
      >
        {(draft || canCreate) && (
          <div data-wb="draft-target">
            {canvas && (
              <>
                <div role="group" aria-label="发送方式" data-wb="intent">
                  {(['ai', 'team'] as const).map((mode) => (
                    <button
                      key={mode}
                      type="button"
                      disabled={busy}
                      aria-pressed={intent === mode}
                      onClick={() => setIntent(mode)}
                    >
                      {mode === 'ai' ? '让 AI 做' : '团队讨论'}
                    </button>
                  ))}
                </div>
                {intent === 'ai' && !assignedToColleague && <AgentPill s={canvas} />}
              </>
            )}

            {!canvas && (ready || expanded || target || showRoleBar) && (
              <small>
                {canCreate && !target ? '发到全队 · ' + (projectName || '未指定项目') : label}
              </small>
            )}
            {canCreate && (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                disabled={busy}
                aria-expanded={expanded}
                onClick={() => setExpanded(!expanded)}
              >
                {expanded ? '收起' : draft?.title || '写需求'}
              </Button>
            )}
          </div>
        )}
        {expanded && canCreate && (
          <div data-wb="requirement-title">
            <input
              aria-label="标题"
              placeholder="需求标题"
              disabled={busy}
              value={draft?.title ?? ''}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
                  e.preventDefault();
                  if (e.metaKey || e.ctrlKey) void send();
                }
              }}
              onChange={(e) => setDraft({ ...lock(), title: e.target.value })}
            />
          </div>
        )}
        {showRoleBar && (
          <div data-wb="role-assign-bar" aria-label="指派执行人与复核人">
            <label data-selected={draft?.assigneeUserId ? 'true' : 'false'}>
              <UserCheckIcon size={12} aria-hidden="true" />
              <span>执行人</span>
              <select
                aria-label="指定执行人"
                disabled={busy}
                value={draft?.assigneeUserId ? String(draft.assigneeUserId) : ''}
                onChange={(e) =>
                  setDraft({
                    ...lock(),
                    assigneeUserId: e.target.value ? Number(e.target.value) : undefined,
                  })
                }
              >
                <option value="">待认领</option>
                {members.map((m) => (
                  <option key={m.userId} value={String(m.userId)}>
                    {memberLabel(m)}
                  </option>
                ))}
              </select>
              {draft?.assigneeUserId && (
                <button
                  type="button"
                  data-wb="role-clear"
                  aria-label="清除执行人"
                  disabled={busy}
                  onClick={(e) => {
                    e.preventDefault();
                    setDraft({ ...lock(), assigneeUserId: undefined });
                  }}
                >
                  <XIcon size={11} />
                </button>
              )}
            </label>
            <label data-selected={draft?.reviewerUserId ? 'true' : 'false'}>
              <ShieldCheckIcon size={12} aria-hidden="true" />
              <span>复核人</span>
              <select
                aria-label="指定正式复核人"
                disabled={busy}
                value={draft?.reviewerUserId ? String(draft.reviewerUserId) : ''}
                onChange={(e) =>
                  setDraft({
                    ...lock(),
                    reviewerUserId: e.target.value ? Number(e.target.value) : undefined,
                  })
                }
              >
                <option value="">不强制复核</option>
                {members.map((m) => (
                  <option key={m.userId} value={String(m.userId)}>
                    {memberLabel(m)}
                  </option>
                ))}
              </select>
              {draft?.reviewerUserId && (
                <button
                  type="button"
                  data-wb="role-clear"
                  aria-label="清除复核人"
                  disabled={busy}
                  onClick={(e) => {
                    e.preventDefault();
                    setDraft({ ...lock(), reviewerUserId: undefined });
                  }}
                >
                  <XIcon size={11} />
                </button>
              )}
            </label>
            <label data-selected={draft?.signerUserId ? 'true' : 'false'}>
              <span>签收人</span>
              <select
                aria-label="指定最终签收人"
                disabled={busy}
                value={draft?.signerUserId ? String(draft.signerUserId) : ''}
                onChange={(e) =>
                  setDraft({
                    ...lock(),
                    signerUserId: e.target.value ? Number(e.target.value) : undefined,
                  })
                }
              >
                <option value="">默认发起人</option>
                {members.map((m) => (
                  <option key={m.userId} value={String(m.userId)}>
                    {memberLabel(m)}
                  </option>
                ))}
              </select>
              {draft?.signerUserId && (
                <button
                  type="button"
                  data-wb="role-clear"
                  aria-label="清除签收人"
                  disabled={busy}
                  onClick={(e) => {
                    e.preventDefault();
                    setDraft({ ...lock(), signerUserId: undefined });
                  }}
                >
                  <XIcon size={11} />
                </button>
              )}
            </label>
          </div>
        )}
        <textarea
          ref={textarea}
          aria-label={expanded ? '正文' : '说点什么'}
          rows={expanded ? 5 : 1}
          disabled={busy}
          value={draft?.text ?? ''}
          placeholder={
            canvas
              ? intent === 'ai'
                ? '想让 AI 帮你做什么？'
                : '想和团队讨论什么？'
              : expanded
                ? '描述目标与完成标准…'
                : canCreate
                  ? narrow
                    ? '说一句新的事…'
                    : '说一句新的事，⌘K 搜索'
                  : '补充到《' + (draft ? label : targetLabel) + '》…'
          }
          onChange={(e) => {
            const value = e.target.value;
            if (!expanded) autoGrowTextarea(e.currentTarget, 28, 160);
            if (
              !canvas &&
              !expanded &&
              !draft?.title &&
              !draft?.assigneeUserId &&
              !draft?.reviewerUserId &&
              !draft?.signerUserId &&
              value.startsWith('找 ') &&
              !draft?.files.length
            ) {
              setDraft(null);
              onSearch(value.slice(2));
            } else setDraft({ ...lock(), text: value });
          }}
          onKeyDown={(e) => {
            if (
              e.key === 'Enter' &&
              (!expanded || e.metaKey || e.ctrlKey) &&
              !e.shiftKey &&
              !e.nativeEvent.isComposing
            ) {
              e.preventDefault();
              void send(e.altKey);
            }
          }}
          onPaste={(e) => {
            const files = Array.from(e.clipboardData.files);
            if (files.length) {
              e.preventDefault();
              attach(files);
            }
          }}
        />
        <input
          ref={fileInput}
          type="file"
          multiple
          hidden
          onChange={(e) => {
            attach(Array.from(e.target.files ?? []));
            e.target.value = '';
          }}
        />
        <Button
          type="button"
          variant="ghost"
          size={canvas ? 'sm' : 'icon'}
          aria-label="添加附件"
          disabled={busy}
          onClick={() => fileInput.current?.click()}
        >
          <PaperclipIcon size={15} />
          {canvas && '文件'}
        </Button>
        <Button
          type="submit"
          variant={ready ? 'default' : 'ghost'}
          size={canvas || expanded || assignedToColleague ? 'default' : 'icon'}
          data-text-submit={canvas || expanded || assignedToColleague ? 'true' : undefined}
          aria-label={submitLabel}
          disabled={busy || !ready}
        >
          {canvas || expanded || assignedToColleague ? submitLabel : <ArrowUpIcon size={16} />}
        </Button>
        {!!draft?.files.length && (
          <div data-wb="attachment-list">
            {attachments.map(({ id, file }) => (
              <span key={id}>
                {file.type.startsWith('image/') ? (
                  <img
                    alt=""
                    width={20}
                    height={20}
                    ref={(node) => {
                      if (!node) return;
                      const url = URL.createObjectURL(file);
                      node.src = url;
                      return () => URL.revokeObjectURL(url);
                    }}
                  />
                ) : (
                  <FileIcon size={14} />
                )}
                <span>{file.name}</span>
                <small>{fileSize(file.size)}</small>
                {draft?.uploaded?.includes(file) ? (
                  <CheckIcon aria-label="已上传" size={12} />
                ) : (
                  <Button
                    type="button"
                    size="icon-micro"
                    variant="ghost"
                    aria-label={`移除 ${file.name}`}
                    disabled={busy}
                    onClick={() => {
                      setAttachments((old) => old.filter((item) => item.id !== id));
                      setDraft((old) =>
                        old ? { ...old, files: old.files.filter((f) => f !== file) } : old,
                      );
                    }}
                  >
                    <XIcon size={12} />
                  </Button>
                )}
              </span>
            ))}
          </div>
        )}
        {ready && (
          <small data-wb="shortcuts">{expanded ? '⌘↵ 提交' : '↵ 发送 · ⇧↵ 换行 · ⌥↵ 稍后'}</small>
        )}
      </form>
      {laterCount > 0 && (
        <Button variant="link" size="sm" onClick={() => onSearch('稍后')}>
          稍后 {laterCount}
        </Button>
      )}
    </footer>
  );
}

export function fileSize(bytes: number) {
  return bytes >= 1048576 ? (bytes / 1048576).toFixed(1) + ' MB' : Math.ceil(bytes / 1024) + ' KB';
}
