import { useState } from 'react';
import { randomUUID } from '../adapters/utils';
import {
  buildWorkRequestPayload,
  claimAndDispatchTeamTopic,
  formatDispatchStatusMessage,
  resolveDispatchPlan,
} from './unifiedTakeover';
import {
  webuddyCompanionApi as api,
  type CollabKBSearchItem,
  type CollabTopic,
  type CollabTopicDetail,
} from '../client';
import type { CommandDraft } from '../components/CommandComposer';
import {
  deriveLocalProjects,
  hasOnlyLocalOnlyWorktrees,
  resolveWorktreeDispatchBranch,
  type LocalWorkspaceProject,
} from './canvas';
import { loadTaskDetail } from './deliverySheet';
import { sendCommandDraft } from './sendCommandDraft';

export { deriveLocalProjects, type LocalWorkspaceProject };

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
    const plan = resolveDispatchPlan({
      intent: initial.intent ?? 'team',
      projectId: initial.projectId,
      text: initial.text,
      title: initial.title,
      target: initial.target,
      assigneeUserId: initial.assigneeUserId,
      reviewerUserId: initial.reviewerUserId,
      signerUserId: initial.signerUserId,
    });
    const hasRoles = Boolean(!initial.target && plan.createWorkRequest);
    if (hasRoles) {
      const payload = buildWorkRequestPayload(initial, {
        mode: plan.mode,
        fallbackRequestId: randomUUID(),
      });
      const created = await api.createWorkRequest(base, payload);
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
    setReceipt({
      text: hasRoles ? plan.statusNotice : '已收进这件事（未派发执行）',
      topicId: id,
      sources: [],
    });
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
      if (action === 'deliver') {
        const hasAcceptedCandidate =
          Boolean(current.deliverySheet?.currentCandidate) &&
          current.deliverySheet?.deliveryStage === 'business_accepted';
        if (current.deliveryError || !hasAcceptedCandidate) {
          throw new Error('需先提交交付版本并由指定签收人完成正式验收，不能直接确认通过。');
        }
      }
      await api.updateCollabTopic(base, id, {
        expectedUpdatedAt: current.topic.updatedAt,
        status: action === 'deliver' ? 'resolved' : 'active',
      });
    } else {
      const topicDetail = await api.fetchCollabTopic(base, id);
      const topic = topicDetail.topic;
      const requestedDevice = (opts?.device ?? '').trim();
      const isRemoteDevice = Boolean(
        requestedDevice &&
          requestedDevice !== 'local-agent' &&
          !requestedDevice.startsWith('local-agent:'),
      );
      const teamProjects = projects.filter((p) => !p.localOnly);
      const project =
        (opts?.resolvedProject && !opts.resolvedProject.localOnly
          ? opts.resolvedProject
          : undefined) ??
        teamProjects.find((p) => `${p.environmentId}:${p.id}` === projectId || p.id === projectId);
      if (!isRemoteDevice && !project?.workspaceRoot) {
        const onlyLocal = hasOnlyLocalOnlyWorktrees(projects, topic.projectId || projectId);
        throw new Error(
          onlyLocal
            ? '当前仅有纯本地工作区，不接收团队派发；请为该项目关联本机仓库目录或新建关联项目的团队工作区'
            : '当前选择在本机执行，请先为该项目关联本机仓库目录。',
        );
      }
      const health = isRemoteDevice ? null : await api.fetchHealth(base).catch(() => null);
      const targetDeviceId = isRemoteDevice ? requestedDevice : health?.deviceId;
      const rawTool = (opts?.toolId ?? '').trim().toLowerCase();
      const tool: 'codex' | 'claude' | 'kimi' =
        rawTool === 'claude' ? 'claude' : rawTool === 'kimi' || rawTool === 'kimi-code' ? 'kimi' : 'codex';
      const validTeamWorktreeId =
        project?.worktreeId && !project.localOnly ? project.worktreeId : undefined;
      const validDispatchBranch = resolveWorktreeDispatchBranch(project);
      const result = await claimAndDispatchTeamTopic({
        base,
        topic,
        detail: topicDetail,
        ...(targetDeviceId ? { targetDeviceId } : {}),
        ...(validTeamWorktreeId ? { boundWorkspaceId: validTeamWorktreeId } : {}),
        ...(project?.repositoryId && !project.localOnly
          ? { repositoryId: project.repositoryId }
          : {}),
        ...(validDispatchBranch ? { baseBranch: validDispatchBranch } : {}),
        tool,
        accept: !isRemoteDevice,
        requestId: randomUUID(),
        api,
      });
      options?.onCompanionRefresh?.();
      setReceipt({
        text: formatDispatchStatusMessage({
          mode: result.mode,
          alreadyActive: result.alreadyActive,
          deviceOnline: result.deviceOnline,
          deviceLabel: opts?.agentLabel || tool,
          awaitingActor: topic.assigneeName || opts?.agentLabel || tool,
        }),
        topicId: id,
        sources: [],
        original: topic.docMarkdown || topic.title,
      });
      await refresh(id);
      return;
    }
    await refresh(id);
  };

  return { send, save, act, continueThread, receipt, undo, projects };
}
