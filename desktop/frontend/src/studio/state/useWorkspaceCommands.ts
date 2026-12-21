import { useState } from 'react';
import { randomUUID } from '../adapters/utils';
import {
  webuddyCompanionApi as api,
  type CollabKBSearchItem,
  type CollabTopic,
  type CollabTopicDetail,
  type WorktreeStatus,
} from '../client';
import type { CommandDraft } from '../components/CommandComposer';
import { loadTaskDetail } from './deliverySheet';
import { sendCommandDraft } from './sendCommandDraft';
import { taskState } from './taskState';

export interface LocalWorkspaceProject {
  environmentId: string;
  id: string;
  title: string;
  workspaceRoot: string;
  worktreeId?: string;
  projectId?: string;
  repositoryId?: string;
  baseBranch?: string;
}

export class ModelUnavailable extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'ModelUnavailable';
  }
}

export class StartedWithWarning extends Error {
  constructor(message: string, readonly cause?: unknown) {
    super(message);
    this.name = 'StartedWithWarning';
  }
}

export function deriveLocalProjects(
  worktrees: WorktreeStatus[],
  repoPaths?: Record<string, string>,
): LocalWorkspaceProject[] {
  const out: LocalWorkspaceProject[] = [];
  const seenRoots = new Set<string>();
  for (const wt of worktrees) {
    if (!wt.path) continue;
    const key = wt.path.replace(/[\\/]+$/, '');
    if (seenRoots.has(key)) continue;
    seenRoots.add(key);
    out.push({
      environmentId: 'local',
      id: wt.projectId || wt.id,
      title: wt.title || wt.path.split(/[\\/]/).filter(Boolean).at(-1) || wt.id,
      workspaceRoot: wt.path,
      worktreeId: wt.id,
      projectId: wt.projectId,
      baseBranch: wt.baseBranch || wt.branch,
    });
  }
  if (repoPaths) {
    for (const [key, root] of Object.entries(repoPaths)) {
      if (!root) continue;
      const norm = root.replace(/[\\/]+$/, '');
      if (seenRoots.has(norm)) continue;
      seenRoots.add(norm);
      out.push({
        environmentId: 'local',
        id: key,
        title: root.split(/[\\/]/).filter(Boolean).at(-1) || key,
        workspaceRoot: root,
        projectId: key,
      });
    }
  }
  return out;
}

export function useWorkspaceCommands(
  base: string,
  apply: (detail: CollabTopicDetail) => void,
  refresh: (id: string) => Promise<CollabTopicDetail>,
  projects: LocalWorkspaceProject[],
  options?: {
    onOpenLocalTerminal?: (worktreeId?: string, sessionId?: string) => void;
    onCompanionRefresh?: () => void;
  },
) {
  const [receipt, setReceipt] = useState<{
    text: string;
    topicId: string;
    sources: CollabKBSearchItem[];
    original?: string;
    polished?: string;
    undo?: { content: string; expectedUpdatedAt: string };
  } | null>(null);

  const send = async (initial: CommandDraft, progress: (next: CommandDraft) => void) => {
    let id: string;
    const hasRoles = Boolean(
      !initial.target &&
        initial.projectId &&
        (initial.assigneeUserId || initial.reviewerUserId || initial.signerUserId),
    );
    if (hasRoles) {
      const title =
        initial.title?.trim() ||
        initial.text.trim().split('\n')[0]?.slice(0, 80) ||
        initial.files[0]?.name ||
        '新协作任务';
      const created = await api.createWorkRequest(base, {
        requestId: randomUUID(),
        projectId: initial.projectId,
        ...(initial.repositoryId ? { repositoryId: initial.repositoryId } : {}),
        ...(initial.baseBranch ? { baseBranch: initial.baseBranch } : {}),
        title,
        description: initial.text.trim(),
        ...(initial.acceptanceCriteria ? { acceptanceCriteria: initial.acceptanceCriteria } : {}),
        ...(initial.assigneeUserId ? { assigneeUserId: initial.assigneeUserId } : {}),
        ...(initial.reviewerUserId ? { reviewerUserId: initial.reviewerUserId } : {}),
        ...(initial.signerUserId ? { signerUserId: initial.signerUserId } : {}),
        openToTeam: true,
      });
      const tid = created.topic?.id || created.workSummary?.topicId;
      if (!tid) throw new Error('未能创建协作任务');
      id = tid;
      progress({ ...initial, target: id, sentText: initial.text });
      if (initial.files.length > 0) {
        await sendCommandDraft(base, { ...initial, target: id, sentText: initial.text }, progress);
      }
    } else {
      id = await sendCommandDraft(base, initial, progress);
    }
    const detail = await refresh(id);
    setReceipt({ text: hasRoles ? '已发起协作任务' : '已收进这件事', topicId: id, sources: [] });
    if (
      !hasRoles &&
      detail.topic.status !== 'draft' &&
      !detail.entries.some((entry) => entry.stance === 'decision')
    ) {
      void api
        .orchestrateCollab(base, {
          topicId: id,
          mode: 'synthesize',
          command: '根据本次讨论和附件更新当前结论，保留原始约束与人工内容。',
        })
        .then(() => refresh(id))
        .catch(() => setReceipt({ text: '内容已保存，自动整理未完成', topicId: id, sources: [] }));
    }
  };

  const save = async (id: string, text: string, baseline: CollabTopic) => {
    const current = await loadTaskDetail(base, id);
    if (current.topic.docMarkdown === text) return current.topic;
    if (current.topic.docMarkdown !== baseline.docMarkdown) {
      apply(current);
      throw new Error('当前结论已被他人更新。你的草稿仍保留，请核对新结论后再保存。');
    }
    const { topic } = await api.updateCollabTopic(base, id, {
      docMarkdown: text,
      expectedUpdatedAt: current.topic.updatedAt,
    });
    apply({ ...current, topic });
    setReceipt({
      text: '当前结论已保存',
      topicId: id,
      sources: [],
      original: current.topic.docMarkdown,
      polished: text,
      undo: { content: current.topic.docMarkdown, expectedUpdatedAt: topic.updatedAt },
    });
    return topic;
  };

  const undo = async () => {
    if (!receipt?.undo) return;
    await api.updateCollabTopic(base, receipt.topicId, {
      docMarkdown: receipt.undo.content,
      expectedUpdatedAt: receipt.undo.expectedUpdatedAt,
    });
    await refresh(receipt.topicId);
    setReceipt(null);
  };

  const continueThread = async (topic: CollabTopic, text: string) => {
    await api.followUpCollabTopic(base, topic.id, {
      feedback: text,
      requestId: randomUUID(),
    });
    void api.pollCollabCommands(base).catch(() => {});
    await refresh(topic.id);
  };

  const act = async (
    id: string,
    action: 'review' | 'decide' | 'start' | 'deliver' | 'reopen',
    projectId: string,
    opts?: {
      background?: boolean;
      polish?: boolean;
      device?: string;
      outline?: string;
      toolId?: string;
      agentLabel?: string;
      resolvedProject?: LocalWorkspaceProject;
    },
  ) => {
    if (action === 'review') {
      await api.updateCollabTopic(base, id, { status: 'active' });
    } else if (action === 'decide') {
      await api.createCollabEntry(base, id, {
        kind: 'debate_reply',
        stance: 'decision',
        bodyMarkdown: '定了，按当前结论推进。',
      });
    } else if (action === 'deliver' || action === 'reopen') {
      const current = await refresh(id);
      if (
        action === 'deliver' &&
        (taskState(current.topic, current) !== '待验收' ||
          current.deliveryError ||
          (current.deliverySheet?.currentCandidate &&
            current.deliverySheet.deliveryStage !== 'business_accepted'))
      ) {
        throw new Error('事项状态已更新，请重新核对交付回执。');
      }
      await api.updateCollabTopic(base, id, {
        expectedUpdatedAt: current.topic.updatedAt,
        status: action === 'deliver' ? 'resolved' : 'active',
      });
    } else {
      const topicDetail = await api.fetchCollabTopic(base, id);
      const topic = topicDetail.topic;
      const project =
        opts?.resolvedProject ??
        projects.find((p) => `${p.environmentId}:${p.id}` === projectId || p.id === projectId);
      if (!project?.workspaceRoot) throw new Error('请选择这件事的本机执行项目目录。');
      const { result } = await api.dropCollabTopic(base, id, {
        workspacePath: project.workspaceRoot,
        syncDoc: true,
        syncSources: true,
        expectedUpdatedAt: topic.updatedAt,
        ...(topic.contextVersion ? { expectedContextVersion: topic.contextVersion } : {}),
      });
      const rawText = opts?.outline ? `${opts.outline}\n\n${result.promptText}` : result.promptText;
      const polishRes =
        opts?.polish === false
          ? null
          : await api
              .polishCollabPrompt(base, {
                topicId: id,
                rawText,
                targetDevice: opts?.device,
              })
              .catch(() => null);
      const polished = polishRes?.polishedPrompt?.trim() ? polishRes : null;
      const prompt = polished?.polishedPrompt ?? rawText;
      const tool = opts?.toolId || 'codex';
      const { session } = await api.startPtySession(base, {
        topicId: id,
        ...(project.worktreeId ? { worktreeId: project.worktreeId } : {}),
        path: project.workspaceRoot,
        tool,
        prompt,
        syncDrop: true,
      });
      options?.onCompanionRefresh?.();
      if (!opts?.background && session?.id) {
        options?.onOpenLocalTerminal?.(session.worktreeId || project.worktreeId, session.id);
      }
      setReceipt({
        text: polished
          ? `已整理指令 · 引用 ${polished.matchedSources?.length ?? polished.kbHits?.length ?? 0} 条知识 · 启动 ${opts?.agentLabel || tool}`
          : `已启动 ${opts?.agentLabel || tool} 执行`,
        topicId: id,
        sources: polished?.matchedSources ?? [],
        original: result.promptText,
        ...(polished ? { polished: prompt } : {}),
      });
      await refresh(id);
      return;
    }
    await refresh(id);
  };

  return { send, save, act, continueThread, receipt, undo, projects };
}
