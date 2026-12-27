import { useCallback, useEffect, useState } from 'react';
import { pickRepoFolder } from '../../lib/api';
import { randomUUID } from '../adapters/utils';
import {
  webuddyCompanionApi as api,
  type CollabAssignedProject,
  type CollabDevices,
  type CollabStance,
  type CollabTopic,
  type CollabTopicDetail,
  type CompanionPtySession,
  type CompanionToolInfo,
  type ProjectMember,
  type RemoteSnapshot,
  type RstackSummary,
} from '../client';
import type { CommandDraft } from '../components/CommandComposer';
import {
  ALL_SPACES_SENTINEL,
  loadSavedCanvasDevice,
  loadSavedCanvasSpace,
  saveCanvasDevice,
  saveCanvasSpace,
} from './autoSync';
import {
  INBOX_LABEL,
  INBOX_SPACE,
  LOCAL_AGENT_ID,
  LOCAL_AGENT_LABEL,
  PANEL,
  WIDGET,
  deviceLabel,
  filterTeamCanvasProjects,
  groupByName,
  hasOnlyLocalOnlyWorktrees,
  isRawUuid,
  matchLocalProject,
  metadata,
  metrics,
  resolveWorktreeDispatchBranch,
  uniqueLabels,
} from './canvas';
import { isExecutableCliAgent } from './localAgents';
import { quickTitle, sendCommandDraft } from './sendCommandDraft';
import {
  buildWorkRequestPayload,
  claimAndDispatchTeamTopic,
  formatDispatchStatusMessage,
  recheckCollabTopicEnv,
  resolveDispatchPlan,
  type DispatchIntentMode,
} from './unifiedTakeover';
import {
  ModelUnavailable,
  StartedWithWarning,
  type LocalWorkspaceProject,
  type useWorkspaceCommands,
} from './useWorkspaceCommands';
import type { useWorkspaceData } from './useWorkspaceData';

export type StudioDevice = {
  id: string;
  name: string;
  label: string;
  os: string;
  status: 'online' | 'offline' | 'busy';
  role: 'local' | 'hub' | 'runner' | 'companion';
  model?: string;
  cliToolId?: string;
};

const LOCAL_AGENT: StudioDevice = {
  id: LOCAL_AGENT_ID,
  name: LOCAL_AGENT_LABEL,
  label: LOCAL_AGENT_LABEL,
  os: '本机直连',
  status: 'offline',
  role: 'local',
};

const RANK = { hub: 0, runner: 1, companion: 2 } as const;

function resolveLocalCliTool(chosen: StudioDevice): string {
  if (chosen.cliToolId) return chosen.cliToolId;
  const hint = `${chosen.id} ${chosen.name} ${chosen.label}`.toLowerCase();
  if (hint.includes('claude')) return 'claude';
  if (hint.includes('kimi')) return 'kimi';
  if (hint.includes('gemini')) return 'gemini';
  if (hint.includes('opencode')) return 'opencode';
  if (hint.includes('cursor')) return 'cursor-agent';
  return 'codex';
}

export type LiveWorkspaceMonitor = {
  id: string;
  topicId?: string;
  workItemId?: string;
  ownerName?: string;
  projectId?: string;
  repositoryId?: string;
  worktreeId?: string;
  worktreePath?: string;
  branch?: string;
  toolId?: string;
  dirty?: boolean;
  dirtySummary?: string;
  modifiedFiles?: string[];
  summary?: string;
  recentTurns?: Array<{ role?: string; text?: string; timestamp?: string }>;
  updatedAt?: string;
  localAvailable?: boolean;
};

export type DispatchResult = 'started' | 'handoff-recorded' | 'local-only';
export type Studio = ReturnType<typeof useStudioCanvas>;
export type Mode = 'canvas' | 'flow' | 'board' | 'kb';

export function useStudioCanvas(
  base: string,
  data: ReturnType<typeof useWorkspaceData>,
  commands: ReturnType<typeof useWorkspaceCommands>,
  opts?: {
    initialMode?: Mode;
    initialSpace?: string;
    onOpenLocalTerminal?: (worktreeId?: string, sessionId?: string) => void;
    onOpenSettings?: () => void;
    onCompanionRefresh?: () => void;
    localWorktrees?: Array<{
      id: string;
      path?: string;
      branch?: string;
      projectId?: string;
      repoId?: string;
      ticketId?: string;
      dirtyCount?: number;
      changedFiles?: string[];
      localOnly?: boolean;
      exists?: boolean;
    }>;
  },
) {
  const initialSpace = opts?.initialSpace;
  const [mode, setMode] = useState<Mode>(opts?.initialMode ?? 'canvas');
  const [dimension, setDimension] = useState<'项目' | '部门'>('项目');
  const [pending, setPending] = useState('');
  const [fresh, setFresh] = useState('');
  const [spaceChoice, setSpaceChoice] = useState<string | null>(() =>
    initialSpace ? initialSpace : loadSavedCanvasSpace(),
  );
  const [appliedLinkSpace, setAppliedLinkSpace] = useState(initialSpace ?? '');
  if ((initialSpace ?? '') !== appliedLinkSpace) {
    setAppliedLinkSpace(initialSpace ?? '');
    if (initialSpace) {
      setSpaceChoice(initialSpace);
      saveCanvasSpace(initialSpace);
    }
  }
  const [deviceId, setDeviceIdState] = useState<string>(() => loadSavedCanvasDevice());
  const setDeviceId = useCallback((nextId: string) => {
    setDeviceIdState(nextId);
    saveCanvasDevice(nextId);
  }, []);
  const [localDeviceId, setLocalDeviceId] = useState('');
  const [fleet, setFleet] = useState<CollabDevices | null>(null);
  const [localTools, setLocalTools] = useState<CompanionToolInfo[]>([]);
  const [ptySessions, setPtySessions] = useState<CompanionPtySession[]>([]);
  const [workspaceSessions, setWorkspaceSessions] = useState<LiveWorkspaceMonitor[]>([]);
  const [remoteHub, setRemoteHub] = useState<RemoteSnapshot | null>(null);
  const [assignedProjects, setAssignedProjects] = useState<CollabAssignedProject[]>([]);
  const [membersByProject, setMembersByProject] = useState<Record<string, ProjectMember[]>>({});
  const [rstack, setRstack] = useState<RstackSummary | null>(null);
  const [polish, setPolish] = useState(true);
  const [local, setLocal] = useState<Record<string, CollabTopicDetail>>({});
  const [files, setFiles] = useState<Record<string, File[]>>({});
  const [panel, setPanel] = useState('');
  const [detailId, setDetailId] = useState('');
  const [bindings, setBindings] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [toast, setToast] = useState<{
    id: string;
    text: string;
    undo?: () => void;
    commit?: () => void;
  } | null>(null);
  const [inbox, setInbox] = useState<CollabTopic[]>([]);
  const [previous, setPrevious] = useState(data.topics);

  if (previous !== data.topics) {
    setPrevious(data.topics);
    if (mode === 'flow' && !data.loading) {
      const old = new Map(previous.map((t) => [t.id, t]));
      const incoming = data.topics.filter((t) => {
        const p = old.get(t.id);
        return (
          !p ||
          p.updatedAt !== t.updatedAt ||
          p.entryCount !== t.entryCount ||
          p.sourceCount !== t.sourceCount
        );
      });
      if (incoming.length) {
        setInbox([...incoming, ...inbox.filter((t) => !incoming.some((i) => i.id === t.id))]);
      }
    }
  }

  const refreshPtySessions = useCallback(async () => {
    if (!base) return;
    await api
      .listPtySessions(base)
      .then((v) => {
        if (Array.isArray(v?.sessions)) setPtySessions(v.sessions);
      })
      .catch(() => {});
  }, [base]);

  const loadProjectMembers = useCallback(
    async (pid: string) => {
      if (!base || !pid || pid === INBOX_SPACE) return;
      try {
        const res = await api.fetchProjectMembers(base, pid);
        const list = Array.isArray(res.members)
          ? res.members
          : Array.isArray(res.items)
            ? res.items
            : [];
        setMembersByProject((old) => ({ ...old, [pid]: list }));
      } catch {
        // non-blocking
      }
    },
    [base],
  );

  useEffect(() => {
    if (!base) return;
    let stopped = false;
    const load = () => {
      void api
        .fetchHealth(base)
        .then((v) => {
          if (!stopped && v?.deviceId) setLocalDeviceId(v.deviceId);
        })
        .catch(() => {});
      void api
        .fetchLocalTools(base)
        .then((v) => {
          if (!stopped && Array.isArray(v?.tools)) setLocalTools(v.tools);
        })
        .catch(() => {
          if (!stopped) setLocalTools([]);
        });
      void api
        .listPtySessions(base)
        .then((v) => {
          if (!stopped && Array.isArray(v?.sessions)) setPtySessions(v.sessions);
        })
        .catch(() => {});
      void api
        .fetchRemote(base)
        .then((v) => {
          if (!stopped) setRemoteHub(v);
        })
        .catch(() => {
          if (!stopped) setRemoteHub(null);
        });
      void api
        .fetchAssignedProjects(base)
        .then((v) => {
          if (!stopped && Array.isArray(v?.projects)) setAssignedProjects(v.projects);
        })
        .catch(() => {
          if (!stopped) setAssignedProjects([]);
        });
      void api
        .fetchCollabDevices(base)
        .then((v) => {
          if (!stopped) setFleet(v);
        })
        .catch(() => {
          if (!stopped) setFleet(null);
        });
      void api
        .fetchRstackSummary(base)
        .then((v) => {
          if (!stopped) setRstack(v);
        })
        .catch(() => {
          if (!stopped) setRstack(null);
        });
    };
    load();
    const timer = setInterval(load, 25000);
    return () => {
      stopped = true;
      clearInterval(timer);
    };
  }, [base]);

  const hasLivePty = ptySessions.some((s) => s.state !== 'exited');
  useEffect(() => {
    if (!base || (!hasLivePty && !detailId)) return;
    let stopped = false;
    const poll = () => {
      if (stopped) return;
      void api
        .listPtySessions(base)
        .then((v) => {
          if (!stopped && Array.isArray(v?.sessions)) setPtySessions(v.sessions);
        })
        .catch(() => {});
    };
    const timer = setInterval(poll, 1500);
    return () => {
      stopped = true;
      clearInterval(timer);
    };
  }, [base, hasLivePty, detailId]);

  useEffect(() => {
    if (!base) return;
    let stopped = false;
    const pollWS = () => {
      if (stopped) return;
      fetch(`${base.replace(/\/+$/, '')}/api/v1/workspace-sessions`)
        .then((r) => (r.ok ? r.json() : null))
        .then((d: { items?: typeof workspaceSessions } | null) => {
          if (!stopped && d && Array.isArray(d.items)) {
            setWorkspaceSessions(d.items);
          }
        })
        .catch(() => {});
    };
    pollWS();
    const timer = setInterval(pollWS, 4000);
    return () => {
      stopped = true;
      clearInterval(timer);
    };
  }, [base]);

  useEffect(() => {
    if (!base || typeof EventSource === 'undefined') return;
    let stopped = false;
    let es: EventSource | null = null;
    try {
      es = new EventSource(`${base.replace(/\/$/, '')}/api/v1/events`);
      const onChanged = () => {
        if (stopped) return;
        void refreshPtySessions();
        if (detailId && !local[detailId]) {
          void data.refresh(detailId).catch(() => {});
        }
      };
      es.addEventListener('work_item_changed', onChanged);
      es.addEventListener('candidate_changed', onChanged);
      es.addEventListener('review_changed', onChanged);
      es.addEventListener('preview_changed', onChanged);
      es.addEventListener('run_changed', onChanged);
      es.addEventListener('taste_changed', onChanged);
    } catch {
      es = null;
    }
    return () => {
      stopped = true;
      if (es) es.close();
    };
  }, [base, detailId, local, refreshPtySessions, data.refresh]);

  const remote = uniqueLabels(
    (fleet?.devices ?? [])
      .map((d) => ({
        id: d.id,
        name: d.name,
        label: deviceLabel(d.name, d.role),
        os: d.os,
        status: d.status,
        role: d.role,
      }))
      .sort(
        (a, b) =>
          Number(a.status === 'offline') - Number(b.status === 'offline') ||
          RANK[a.role] - RANK[b.role],
      ),
  );

  const discoveredLocals: StudioDevice[] = uniqueLabels(
    localTools
      .filter((t) => isExecutableCliAgent(t))
      .map((t): StudioDevice => {
        const liveModel = t.activeModel?.trim();
        const proxyTag = t.proxied ? ' (代理)' : '';
        return {
          id: `${LOCAL_AGENT_ID}:cli:${t.id}`,
          name: t.name,
          label: t.name,
          os: liveModel ? `本机 CLI · ${liveModel}${proxyTag}` : '本机标准 CLI',
          status: 'online',
          role: 'local',
          cliToolId: t.id,
          ...(liveModel ? { model: liveModel } : {}),
        };
      }),
  );

  const localAgents = discoveredLocals.length > 0 ? discoveredLocals : [LOCAL_AGENT];
  const defaultLocal = localAgents.find((d) => d.status !== 'offline') ?? localAgents[0]!;
  const devices: StudioDevice[] = [...localAgents, ...remote];
  const device =
    devices.find((d) => d.id === deviceId && d.status !== 'offline') ??
    (deviceId === LOCAL_AGENT_ID ? defaultLocal : undefined) ??
    devices.find((d) => d.status !== 'offline') ??
    defaultLocal;
  const hub = remote.find((d) => d.role === 'hub');
  const agents = devices.filter((d) => d.status !== 'offline').length;

  const offline = !!data.error;
  const all = [...Object.values(local).map((d) => d.topic), ...data.topics].sort((a, b) =>
    b.createdAt.localeCompare(a.createdAt),
  );
  const details = { ...data.details, ...local };
  const hubProjects = remoteHub?.projects ?? [];

  const assignedFor = (id: string) => {
    const exact = assignedProjects.find((p) => p.id === id);
    if (exact) return exact;
    const matches = assignedProjects.filter((p) => p.name === id || p.repoFullName === id);
    return matches.length === 1 ? matches[0] : undefined;
  };

  const hubHintFor = (id: string) => {
    const ap = assignedFor(id);
    const hp = hubProjects.find((p) => p.id === id || p.name === id);
    const repo = remoteHub?.repositories?.find(
      (r) => r.projectId === id || r.id === id || r.name === id,
    );
    const name = ap?.name || hp?.name || repo?.name;
    const repoUrl = ap?.cloneUrl || ap?.repoFullName || hp?.repoUrl || repo?.cloneUrl;
    return name || repoUrl
      ? { ...(name ? { name } : {}), ...(repoUrl ? { repoUrl } : {}) }
      : undefined;
  };

  const isMappedProject = (id: string) => {
    if (!isRawUuid(id)) return true;
    return Boolean(
      assignedFor(id) ||
        hubProjects.some((p) => p.id === id) ||
        remoteHub?.repositories?.some((r) => r.projectId === id || r.id === id) ||
        matchLocalProject(commands.projects, id),
    );
  };

  const projectName = (id: string) => {
    if (!id || id === INBOX_SPACE) return INBOX_LABEL;
    const ap = assignedFor(id);
    if (ap?.name) return ap.name;
    const hp = hubProjects.find((p) => p.id === id);
    if (hp?.name) return hp.name;
    return matchLocalProject(commands.projects, id, hubHintFor(id))?.title ?? id;
  };

  const keyOf = (t: CollabTopic) => {
    if (dimension === '部门') return metadata(t).department;
    const pid = (t.projectId ?? '').trim();
    if (!pid || pid === INBOX_SPACE) return INBOX_SPACE;
    return isMappedProject(pid) ? pid : INBOX_SPACE;
  };

  const groups = groupByName(all, keyOf);
  if (dimension === '项目') {
    for (const hp of hubProjects) if (!groups.has(hp.id)) groups.set(hp.id, []);
    for (const p of filterTeamCanvasProjects(commands.projects)) {
      const alreadyCovered = Array.from(groups.keys()).some(
        (k) => k !== INBOX_SPACE && matchLocalProject(commands.projects, k, hubHintFor(k)) === p,
      );
      if (!alreadyCovered && !groups.has(p.id)) groups.set(p.id, []);
    }
  }

  const spaces = Array.from(groups, ([id, topics]) => ({
    id,
    name: dimension === '部门' ? (id === '未分配部门' ? '未归部门' : id) : projectName(id),
    topics,
  })).sort(
    (a, b) =>
      Number(a.id === INBOX_SPACE || a.id === '未分配部门') -
      Number(b.id === INBOX_SPACE || b.id === '未分配部门'),
  );

  const findSpace = (key: string) => {
    const clean = key.trim().toLowerCase();
    if (!clean) return undefined;
    return spaces.find(
      (s) =>
        s.id.toLowerCase() === clean ||
        s.name.toLowerCase() === clean ||
        (dimension === '项目' &&
          matchLocalProject(commands.projects, s.id, hubHintFor(s.id))?.title.toLowerCase() ===
            clean),
    );
  };

  const autoFocusSpace =
    dimension === '项目'
      ? (spaces.find(
          (s) =>
            s.id !== INBOX_SPACE &&
            s.topics.length > 0 &&
            Boolean(matchLocalProject(commands.projects, s.id, hubHintFor(s.id))),
        )?.id ??
        spaces.find(
          (s) => s.id !== INBOX_SPACE && s.topics.length > 0 && Boolean(assignedFor(s.id)),
        )?.id ??
        '')
      : '';

  const space =
    spaceChoice === ALL_SPACES_SENTINEL
      ? ''
      : spaceChoice
        ? (findSpace(spaceChoice)?.id ?? '')
        : autoFocusSpace;
  const current = spaces.find((s) => s.id === space);
  const topics = current?.topics ?? all;
  const projectId = dimension === '项目' && space !== INBOX_SPACE ? space : '';
  const department = dimension === '部门' ? space : '';

  useEffect(() => {
    if (projectId && !membersByProject[projectId]) {
      void loadProjectMembers(projectId);
    }
  }, [projectId, membersByProject, loadProjectMembers]);

  const select = (id: string) => {
    setSpaceChoice(id ? id : ALL_SPACES_SENTINEL);
    if (dimension === '项目') saveCanvasSpace(id);
    setDetailId('');
    setPanel('');
  };

  const switchMode = (next: Mode) => {
    setPanel('');
    setMode(next);
    setDetailId('');
  };

  function notify(text: string, undo?: () => void) {
    const id = randomUUID();
    setToast((old) =>
      old?.commit
        ? old
        : {
            id,
            text,
            ...(undo
              ? {
                  undo: () => {
                    undo();
                    setToast(null);
                  },
                }
              : {}),
          },
    );
    setTimeout(() => setToast((old) => (old?.id === id ? null : old)), 5000);
  }

  async function perform(fn: () => Promise<void>) {
    if (busy) return;
    setBusy(true);
    await fn().catch((e) => notify(e instanceof Error ? e.message : String(e)));
    setBusy(false);
  }

  async function patch(topic: CollabTopic, values: Record<string, unknown>) {
    const metricsJson = JSON.stringify({ ...metrics(topic), ...values });
    const canvasLayout = (values.canvasLayout ?? values.canvasPos) as CollabTopic['canvasLayout'] | undefined;
    if (local[topic.id]) {
      setLocal((old) => ({
        ...old,
        [topic.id]: {
          ...old[topic.id]!,
          topic: { ...topic, metricsJson, ...(canvasLayout ? { canvasLayout } : {}) },
        },
      }));
      return;
    }
    await api.updateCollabTopic(base, topic.id, {
      metricsJson,
      ...(canvasLayout ? { canvasLayout } : {}),
      expectedUpdatedAt: topic.updatedAt,
    });
    await data.refresh(topic.id);
  }

  async function entry(topic: CollabTopic, text: string, stance?: CollabStance, summary = '') {
    if (local[topic.id]) {
      const now = new Date().toISOString();
      const item = {
        id: randomUUID(),
        createdAt: now,
        updatedAt: now,
        topicId: topic.id,
        authorName: device.name,
        authorKind: 'human' as const,
        kind: 'comment' as const,
        summary,
        bodyMarkdown: text,
        ...(stance ? { stance } : {}),
      };
      setLocal((old) => {
        const d = old[topic.id]!;
        return { ...old, [topic.id]: { ...d, entries: [...d.entries, item] } };
      });
      return;
    }
    await api.createCollabEntry(base, topic.id, {
      kind: stance ? 'debate_reply' : 'comment',
      stance,
      bodyMarkdown: text,
      summary,
    });
    await data.refresh(topic.id);
  }

  function discardLocal(id: string) {
    setLocal(({ [id]: _removed, ...rest }) => rest);
    setFiles(({ [id]: _removed, ...rest }) => rest);
    setDetailId((cur) => (cur === id ? '' : cur));
  }

  async function remove(topic: CollabTopic) {
    if (local[topic.id]) discardLocal(topic.id);
    else {
      await api.deleteCollabTopic(base, topic.id);
      data.forget(topic.id);
      setInbox((old) => old.filter((t) => t.id !== topic.id));
      setDetailId((cur) => (cur === topic.id ? '' : cur));
    }
    notify('已删除事项');
  }

  async function create(draft: CommandDraft, progress: (draft: CommandDraft) => void, kind = '') {
    const widget = kind;
    if (!Object.hasOwn(WIDGET, widget)) {
      await createTopic(draft, progress, kind);
      return;
    }
    setFresh('');
    setPending(widget);
    await createTopic(draft, progress, kind).finally(() => setPending(''));
  }

  function resolveMemberName(pid: string, userId?: number): string {
    if (!userId) return '';
    const list = membersByProject[pid] ?? Object.values(membersByProject).flat();
    const found = list.find((m) => m.userId === userId);
    return found ? (found.displayName || found.chineseName || found.loginName || '') : '';
  }

  async function createTopic(
    draft: CommandDraft,
    progress: (draft: CommandDraft) => void,
    kind = '',
    dispatchMode?: DispatchIntentMode,
  ) {
    if (draft.files.some((f) => f.size > 200 * 1024 * 1024)) {
      throw new Error('每个附件最大 200 MB，原文件未作处理。');
    }
    const rawSpoken = draft.text.trim();
    const widget = kind === 'thought' ? '' : kind;
    let created: CollabTopic;
    const title = draft.title?.trim() || quickTitle(rawSpoken) || draft.files[0]?.name || '新事项';
    const docMarkdown = rawSpoken;
    const metricsJson = JSON.stringify({
      rawSpoken,
      device: device.name,
      department,
      widget,
    });
    const targetSpace =
      dimension === '部门' ? department || '未分配部门' : draft.projectId || INBOX_SPACE;

    if (offline && !draft.target) {
      const id = randomUUID();
      const now = new Date().toISOString();
      const topic: CollabTopic = {
        id,
        slug: id,
        title,
        projectId: draft.projectId,
        status: 'draft',
        createdAt: now,
        updatedAt: now,
        createdBy: device.name,
        docMarkdown,
        metricsJson,
      };
      created = topic;
      if (Object.hasOwn(WIDGET, widget)) setFresh(id);
      setLocal((old) => ({ [id]: { topic, sources: [], entries: [] }, ...old }));
      if (draft.files.length) setFiles((old) => ({ ...old, [id]: draft.files }));
      notify('已加入本次离线画布', () => discardLocal(id));
    } else {
      let id = draft.target;
      const hasRoles = Boolean(
        !id &&
          !widget &&
          draft.projectId &&
          (draft.assigneeUserId ||
            draft.reviewerUserId ||
            draft.signerUserId ||
            dispatchMode === 'auto_duty' ||
            dispatchMode === 'team_open' ||
            dispatchMode === 'assignee'),
      );
      if (!id) {
        if (hasRoles) {
          const effectiveMode: DispatchIntentMode =
            dispatchMode ?? (draft.assigneeUserId ? 'assignee' : 'team_open');
          const localWorkBranch =
            effectiveMode === 'local' && !draft.baseBranch
              ? resolveWorktreeDispatchBranch(resolveProject(draft.projectId))
              : undefined;
          const payload = buildWorkRequestPayload(
            {
              ...draft,
              ...(localWorkBranch ? { baseBranch: localWorkBranch } : {}),
              title,
              text: docMarkdown,
            },
            {
              mode: effectiveMode,
              fallbackRequestId: randomUUID(),
            },
          );
          const wr = await api.createWorkRequest(base, payload);
          const tid = wr.topic?.id || wr.workSummary?.topicId;
          if (!tid) throw new Error('未能创建协作任务');
          id = tid;
        } else {
          const { topic } = await api.createCollabTopic(base, {
            title,
            docMarkdown,
            metricsJson,
            ...(draft.projectId ? { projectId: draft.projectId } : {}),
          });
          id = topic.id;
        }
        progress({ ...draft, target: id, sentText: draft.text });
      }
      await sendCommandDraft(
        base,
        { ...draft, target: id, sentText: draft.sentText ?? draft.text },
        progress,
      );
      created = (await data.refresh(id)).topic;
      if (Object.hasOwn(WIDGET, widget)) {
        setFresh(id);
        await api
          .orchestrateCollab(base, { topicId: id, command: rawSpoken, mode: 'synthesize' })
          .then(() => data.refresh(id))
          .catch(() => notify('已放上画板，AI 整理未完成'));
      }
    }
    if (!widget) select(targetSpace);
    return created;
  }

  function resolveProject(tid: string): LocalWorkspaceProject | undefined {
    if (tid && tid !== INBOX_SPACE) {
      const boundProject = bindings[`project:${tid}`];
      if (boundProject) {
        const found = commands.projects.find(
          (p) => !p.localOnly && `${p.environmentId}:${p.id}` === boundProject,
        );
        if (found) return found;
      }
      return matchLocalProject(commands.projects, tid, hubHintFor(tid));
    }
    const bound = bindings[device.id] || bindings[LOCAL_AGENT_ID];
    if (bound) {
      const found = commands.projects.find(
        (p) => !p.localOnly && `${p.environmentId}:${p.id}` === bound,
      );
      if (found) return found;
    }
    return matchLocalProject(commands.projects, undefined);
  }

  function resolveTopicProject(topic: CollabTopic): LocalWorkspaceProject | undefined {
    if (topic.boundWorkspaceId) {
      const byWt = commands.projects.find(
        (p) => !p.localOnly && p.worktreeId === topic.boundWorkspaceId,
      );
      if (byWt) return byWt;
    }
    return resolveProject((topic.projectId ?? '').trim());
  }

  function projectKey(id: string) {
    const p = resolveProject(id);
    return p && p.environmentId + ':' + p.id;
  }

  const topicPtySession = (tid: string): CompanionPtySession | undefined => {
    const matches = ptySessions.filter((s) => s.topicId === tid);
    const direct = matches.find((s) => s.state !== 'exited') ?? matches[0];
    if (direct) return direct;
    const topic = topics.find((t) => t.id === tid);
    if (!topic) return undefined;
    const proj = resolveTopicProject(topic);
    if (!proj?.worktreeId) return undefined;
    return ptySessions.find(
      (s) => s.worktreeId === proj.worktreeId && s.state !== 'exited',
    );
  };

  const topicWorkspaceSession = (topic: CollabTopic): LiveWorkspaceMonitor | undefined => {
    const normPath = (p?: string) => (p ?? '').replace(/[\\/]+$/, '');
    const localIds = new Set<string>();
    const localPaths = new Set<string>();
    for (const p of commands.projects) {
      if (p.worktreeId) localIds.add(p.worktreeId);
      if (p.workspaceRoot) localPaths.add(normPath(p.workspaceRoot));
    }
    for (const wt of opts?.localWorktrees ?? []) {
      if (wt.exists === false) continue;
      if (wt.id) localIds.add(wt.id);
      if (wt.path) localPaths.add(normPath(wt.path));
    }
    const isLocalAvailable = (ws: LiveWorkspaceMonitor) =>
      Boolean(
        (ws.worktreeId && localIds.has(ws.worktreeId)) ||
          (ws.worktreePath && localPaths.has(normPath(ws.worktreePath))),
      );
    const annotate = (ws: LiveWorkspaceMonitor): LiveWorkspaceMonitor => ({
      ...ws,
      localAvailable: isLocalAvailable(ws),
    });
    const sortByLocalAndTime = (list: LiveWorkspaceMonitor[]) =>
      [...list].sort((a, b) => {
        const la = isLocalAvailable(a) ? 1 : 0;
        const lb = isLocalAvailable(b) ? 1 : 0;
        if (la !== lb) return lb - la;
        return Date.parse(b.updatedAt || '') - Date.parse(a.updatedAt || '');
      });

    const exact = workspaceSessions.filter(
      (ws) =>
        ws.topicId === topic.id ||
        ws.workItemId === topic.id ||
        (topic.boundWorkspaceId && ws.worktreeId === topic.boundWorkspaceId) ||
        (ws.branch && ws.branch.includes(topic.id)) ||
        (ws.worktreeId && ws.worktreeId.includes(topic.id)),
    );
    if (exact.length > 0) return annotate(sortByLocalAndTime(exact)[0]!);

    // Fallback to live localWorktrees before first 4s poll returns.
    const directLocalWt = (opts?.localWorktrees ?? []).find(
      (wt) =>
        wt.exists !== false &&
        !wt.localOnly &&
        (wt.ticketId === topic.id ||
          (topic.boundWorkspaceId && wt.id === topic.boundWorkspaceId) ||
          (wt.branch && wt.branch.includes(topic.id)) ||
          (wt.id && wt.id.includes(topic.id))),
    );
    if (directLocalWt) {
      const dirtyCount = directLocalWt.dirtyCount ?? 0;
      return {
        id: `local:${directLocalWt.id}`,
        topicId: topic.id,
        workItemId: topic.id,
        projectId: directLocalWt.projectId || topic.projectId,
        repositoryId: directLocalWt.repoId || topic.repositoryId,
        worktreeId: directLocalWt.id,
        worktreePath: directLocalWt.path,
        branch: directLocalWt.branch,
        dirty: dirtyCount > 0,
        dirtySummary: dirtyCount > 0 ? `${dirtyCount} 个未提交改动` : '当前工作区干净',
        modifiedFiles: directLocalWt.changedFiles ?? [],
        localAvailable: true,
      };
    }

    const directProject = commands.projects.find(
      (p) =>
        !p.localOnly &&
        p.worktreeId &&
        ((topic.boundWorkspaceId && p.worktreeId === topic.boundWorkspaceId) ||
          (p.branch && p.branch.includes(topic.id)) ||
          p.worktreeId.includes(topic.id)),
    );
    if (directProject && directProject.worktreeId) {
      return {
        id: `local:${directProject.worktreeId}`,
        topicId: topic.id,
        workItemId: topic.id,
        projectId: directProject.projectId || topic.projectId,
        repositoryId: directProject.repositoryId || topic.repositoryId,
        worktreeId: directProject.worktreeId,
        worktreePath: directProject.workspaceRoot,
        branch: directProject.branch,
        localAvailable: true,
      };
    }

    if (!topic.projectId) return undefined;
    const activeInProj = topics.filter(
      (t) => t.projectId === topic.projectId && t.status !== 'resolved',
    );
    if (activeInProj.length === 1) {
      const candidates = sortByLocalAndTime(
        workspaceSessions.filter((ws) => ws.projectId === topic.projectId && ws.dirty),
      );
      if (candidates.length > 0) return annotate(candidates[0]!);
    }
    return undefined;
  };

  const freezeTopicWorkspace = async (topic: CollabTopic, worktreePathOverride?: string) => {
    const ws = topicWorkspaceSession(topic);
    const wtPath =
      (worktreePathOverride ?? '').trim() ||
      (ws?.localAvailable !== false ? (ws?.worktreePath ?? '').trim() : '') ||
      (topicPtySession(topic.id)?.worktreePath ?? '').trim() ||
      (resolveTopicProject(topic)?.workspaceRoot ?? '').trim();
    if (!wtPath) {
      throw new Error('未找到当前任务对应的本机工作区路径');
    }
    const url = `${base.replace(/\/+$/, '')}/api/v1/work-items/${encodeURIComponent(topic.id)}/candidates/cand_local/local-freeze`;
    const resp = await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        worktreePath: wtPath,
        projectId: topic.projectId || ws?.projectId || '',
        repositoryId: topic.repositoryId || ws?.repositoryId || '',
      }),
    });
    const resData = (await resp.json().catch(() => ({}))) as {
      ok?: boolean;
      error?: string;
      manifest?: { versionLabel?: string };
    };
    if (!resp.ok || !resData.ok) {
      throw new Error(resData.error || `封版同步失败 (HTTP ${resp.status})`);
    }
    await data.refresh(topic.id);
    opts?.onCompanionRefresh?.();
    notify(`已封版并同步候选版 ${resData.manifest?.versionLabel || ''}，可立即体验或邀请签收`);
  };

  const stopTopicPty = async (sessionId: string) => {
    await api.killPtySession(base, sessionId);
    await refreshPtySessions();
    opts?.onCompanionRefresh?.();
    notify('已停止本机 Agent 会话');
  };

  async function resolveTopicWorkspacePath(topic: CollabTopic, chosen: StudioDevice) {
    const existing = resolveTopicProject(topic);
    if (existing?.workspaceRoot && !existing.localOnly) {
      return { workspacePath: existing.workspaceRoot, project: existing };
    }
    const tid = (topic.projectId ?? '').trim();
    const matched = tid && tid !== INBOX_SPACE ? assignedFor(tid) : undefined;
    if (matched?.localPath) return { workspacePath: matched.localPath, project: undefined };
    if (tid && tid !== INBOX_SPACE) return { workspacePath: '', project: undefined };
    const bound = bindings[chosen.id] || bindings[LOCAL_AGENT_ID];
    if (bound) {
      const found = commands.projects.find(
        (p) => !p.localOnly && `${p.environmentId}:${p.id}` === bound,
      );
      if (found?.workspaceRoot) return { workspacePath: found.workspaceRoot, project: found };
    }
    return { workspacePath: '', project: undefined };
  }

  async function pickLocalFolderForProject(pid: string) {
    const chosen = await pickRepoFolder();
    if (!chosen) return '';
    const state = await api.fetchState(base).catch(() => null);
    const repoPaths = { ...(state?.config?.repoPaths ?? {}), [pid]: chosen };
    await fetch(base.replace(/\/$/, '') + '/api/config', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ repoPaths }),
    });
    opts?.onCompanionRefresh?.();
    notify(`已关联本机目录：${chosen}`);
    return chosen;
  }

  async function wakeTopicTerminal(topic: CollabTopic, prompt = '') {
    const chosen = device.role === 'local' ? device : defaultLocal;
    const { workspacePath } = await resolveTopicWorkspacePath(topic, chosen);
    if (!workspacePath) {
      throw new Error('尚未关联该项目的本地目录，请先在设置或本地工作区绑定 Git 仓库。');
    }
    const tool = resolveLocalCliTool(chosen);
    await api
      .dropCollabTopic(base, topic.id, { workspacePath, syncDoc: true, syncSources: true })
      .catch(() => {});
    await api.wakeLocalTerminal(base, {
      path: workspacePath,
      tool,
      prompt: prompt || metadata(topic).rawSpoken || topic.docMarkdown || topic.title,
      inTerminal: true,
    });
    notify(`已在系统终端打开本机 ${chosen.label}`);
  }

  async function startTopicLoop(topic: CollabTopic, goalPrompt = '') {
    const chosen = device.role === 'local' ? device : defaultLocal;
    const { workspacePath, project } = await resolveTopicWorkspacePath(topic, chosen);
    if (!workspacePath) {
      throw new Error('尚未关联该项目的本地目录，请先绑定工作区后再启动后台持续推进。');
    }
    const tool = resolveLocalCliTool(chosen) === 'claude' ? 'claude' : 'codex';
    const requestId = randomUUID();
    const validDispatchBranch =
      (topic.baseBranch ?? '').trim() || resolveWorktreeDispatchBranch(project);
    let frozen: Awaited<ReturnType<typeof api.dispatchCollabTopic>> | null = null;
    try {
      frozen = await api.dispatchCollabTopic(base, topic.id, {
        requestId,
        tool,
        ...(topic.repositoryId ? { repositoryId: topic.repositoryId } : {}),
        ...(topic.boundWorkspaceId || project?.worktreeId
          ? { boundWorkspaceId: topic.boundWorkspaceId || project?.worktreeId }
          : {}),
        ...(validDispatchBranch ? { baseBranch: validDispatchBranch } : {}),
        ...(topic.headCommitSha ? { headCommitSha: topic.headCommitSha } : {}),
        expectedUpdatedAt: topic.updatedAt,
        ...(topic.contextVersion ? { expectedContextVersion: topic.contextVersion } : {}),
      });
    } catch (err) {
      const httpErr = err as { routeMissing?: boolean; status?: number; code?: string };
      if (!httpErr?.routeMissing) {
        if (httpErr?.status === 409 || httpErr?.code === 'topic_conflict') {
          await data.refresh(topic.id).catch(() => {});
        }
        throw err;
      }
    }
    if (frozen?.alreadyActive) {
      await data.refresh(topic.id).catch(() => {});
      notify(
        frozen.pendingAdoption
          ? '当前已有进行中的执行轮次；新决议将在下一安全阶段采纳'
          : '当前已有进行中的执行轮次',
      );
      const existing = await api.getCollabLoop(base, topic.id).catch(() => ({ loop: null }));
      if (existing.loop) return existing.loop;
      throw new Error('当前已有进行中的执行轮次');
    }
    const res = await api.startCollabLoop(base, topic.id, {
      workspacePath,
      ...(project?.worktreeId ? { worktreeId: project.worktreeId } : {}),
      ...(topic.repositoryId ? { repositoryId: topic.repositoryId } : {}),
      ...(validDispatchBranch ? { baseBranch: validDispatchBranch } : {}),
      ...(topic.headCommitSha ? { headCommitSha: topic.headCommitSha } : {}),
      tool,
      requestId,
      goalPrompt:
        frozen?.promptMarkdown ||
        goalPrompt ||
        metadata(topic).rawSpoken ||
        topic.docMarkdown ||
        topic.title,
      ...(frozen?.command?.id ? { commandId: frozen.command.id } : {}),
      ...(frozen?.run?.round ? { round: frozen.run.round } : {}),
      ...(frozen?.contextVersion ? { contextVersion: frozen.contextVersion } : {}),
      ...(frozen?.linkedIssue?.id ? { linkedIssueId: frozen.linkedIssue.id } : {}),
      ...(frozen?.ruleRefs?.length ? { ruleRefs: frozen.ruleRefs } : {}),
      ...(topic.verifyCmd ? { verifyCmd: topic.verifyCmd } : {}),
      ...(topic.maxAttempts ? { maxAttempts: topic.maxAttempts } : {}),
    });
    void data.refresh(topic.id).catch(() => {});
    opts?.onCompanionRefresh?.();
    notify(`已启动后台持续推进（${res.loop.tool} · 最多 ${res.loop.maxAttempts} 轮）`);
    return res.loop;
  }

  async function resolveLocalDeviceId(): Promise<string> {
    if (localDeviceId) return localDeviceId;
    const health = await api.fetchHealth(base).catch(() => null);
    const id = health?.deviceId?.trim() ?? '';
    if (id) setLocalDeviceId(id);
    return id;
  }

  async function dispatch(
    topic: CollabTopic,
    target: string,
    accept = false,
    outline = '',
  ): Promise<DispatchResult> {
    const existing = topicPtySession(topic.id);
    if (existing && existing.state !== 'exited') {
      throw new Error('已有终端正在执行，请在原终端继续');
    }
    const dest =
      devices.find((d) => d.id === target) ??
      (target === LOCAL_AGENT_ID ? defaultLocal : undefined);
    if (!dest || dest.status === 'offline') throw new Error('所选 AI 已离线或未就绪');
    const command = outline || metadata(topic).rawSpoken || topic.docMarkdown || topic.title;
    const summary = accept ? '接手任务' : '跨设备派发';
    if (local[topic.id]) {
      await entry(topic, `${summary} · ${dest.label}（仅本地记录）\n${command}`, undefined, summary);
      notify('仅在本地记录，未启动 Agent');
      return 'local-only';
    }
    const isLocalTarget = dest.role === 'local';
    let resolvedProject: LocalWorkspaceProject | undefined;
    if (isLocalTarget) {
      let resolved = await resolveTopicWorkspacePath(topic, dest);
      resolvedProject = resolved.project;
      const tid = (topic.projectId ?? '').trim();
      const hasTeamProjectId = Boolean(tid && tid !== INBOX_SPACE);
      if (!resolved.workspacePath) {
        const onlyLocal = hasOnlyLocalOnlyWorktrees(
          commands.projects,
          tid,
          hasTeamProjectId ? hubHintFor(tid) : undefined,
        );
        if (hasTeamProjectId) {
          const picked = await pickLocalFolderForProject(tid).catch(() => '');
          if (picked) {
            resolved = {
              workspacePath: picked,
              project: {
                environmentId: 'local',
                id: tid,
                title: picked.split(/[\\/]/).filter(Boolean).at(-1) || tid,
                workspaceRoot: picked,
                projectId: tid,
                localOnly: false,
              },
            };
            resolvedProject = resolved.project;
          }
        }
        if (!resolved.workspacePath) {
          setDeviceId(dest.id);
          if (!detailId) setPanel(PANEL.agent);
          throw new Error(
            onlyLocal
              ? '当前仅有纯本地工作区，不接收团队派发；请为该项目关联本机仓库目录或新建关联项目的团队工作区'
              : `先在「AI 与设备」或「本地工作区」为 ${dest.label} 关联目标目录`,
          );
        }
      }
    }
    const targetDeviceId = isLocalTarget ? await resolveLocalDeviceId() : dest.id;
    const resolvedTool = resolveLocalCliTool(dest);
    const serverTool: 'codex' | 'claude' | 'kimi' =
      resolvedTool === 'claude' ? 'claude' : resolvedTool === 'kimi' || resolvedTool === 'kimi-code' ? 'kimi' : 'codex';
    const trimmedOutline = outline.trim();
    const baseText = (metadata(topic).rawSpoken || topic.docMarkdown || topic.title || '').trim();
    if (trimmedOutline && trimmedOutline !== baseText) {
      await entry(topic, trimmedOutline, undefined, '补充执行指示').catch(() => {});
    }
    const validTeamWorktreeId =
      resolvedProject?.worktreeId && !resolvedProject.localOnly
        ? resolvedProject.worktreeId
        : undefined;
    const validRepositoryId =
      resolvedProject && !resolvedProject.localOnly ? resolvedProject.repositoryId : undefined;
    const validDispatchBranch = resolveWorktreeDispatchBranch(resolvedProject);
    let result;
    try {
      result = await claimAndDispatchTeamTopic({
        base,
        topic,
        detail: details[topic.id],
        ...(targetDeviceId ? { targetDeviceId } : {}),
        ...(validTeamWorktreeId ? { boundWorkspaceId: validTeamWorktreeId } : {}),
        ...(validRepositoryId ? { repositoryId: validRepositoryId } : {}),
        ...(validDispatchBranch ? { baseBranch: validDispatchBranch } : {}),
        tool: serverTool,
        accept,
        requestId: randomUUID(),
        api,
      });
    } catch (err) {
      await data.refresh(topic.id).catch(() => {});
      opts?.onCompanionRefresh?.();
      throw err;
    }
    await data.refresh(topic.id).catch(() => {});
    void refreshPtySessions();
    opts?.onCompanionRefresh?.();
    setDetailId(topic.id);
    if (result.alreadyActive) {
      notify(
        formatDispatchStatusMessage({
          mode: result.mode,
          alreadyActive: true,
          deviceOnline: result.deviceOnline,
          deviceLabel: dest.label,
          awaitingActor: topic.assigneeName || dest.label,
        }),
      );
      return 'handoff-recorded';
    }
    notify(
      formatDispatchStatusMessage({
        mode: result.mode,
        alreadyActive: false,
        deviceOnline: result.deviceOnline,
        deviceLabel: dest.label,
        awaitingActor: topic.assigneeName || dest.label,
      }),
    );
    return isLocalTarget ? 'started' : 'handoff-recorded';
  }

  async function recheckTopicEnv(
    topic: CollabTopic,
    targetOpts?: { deviceId?: string; tool?: string },
  ) {
    const res = await recheckCollabTopicEnv({
      base,
      topic,
      deviceId: targetOpts?.deviceId || topic.executorDeviceId || undefined,
      tool: targetOpts?.tool || topic.executorTool || undefined,
      requestId: randomUUID(),
      api,
    });
    await data.refresh(topic.id).catch(() => {});
    opts?.onCompanionRefresh?.();
    notify(
      res.message ||
        (res.deviceOnline
          ? '已触发执行环境重新检查，恢复后将续跑原任务一次'
          : '执行设备暂离线，上线后请重新检查'),
    );
    return res;
  }

  async function send(draft: CommandDraft, progress: (next: CommandDraft) => void) {
    const tid = draft.projectId;
    const hasLocalWorkspace = Boolean(
      resolveProject(tid)?.workspaceRoot || (tid && assignedFor(tid)?.localPath),
    );
    const onlyLocalWorktrees =
      !hasLocalWorkspace &&
      hasOnlyLocalOnlyWorktrees(
        commands.projects,
        tid,
        tid && tid !== INBOX_SPACE ? hubHintFor(tid) : undefined,
      );
    const plan = resolveDispatchPlan({
      intent: draft.intent,
      projectId: tid,
      text: draft.text,
      title: draft.title,
      target: draft.target,
      assigneeUserId: draft.assigneeUserId,
      assigneeName: resolveMemberName(tid, draft.assigneeUserId),
      reviewerUserId: draft.reviewerUserId,
      signerUserId: draft.signerUserId,
      currentUserId: remoteHub?.user?.id,
      selectedDevice: device,
      devices,
      hasLocalWorkspace,
      onlyLocalWorktrees,
      offline,
    });

    if (plan.blockedReason) {
      throw new Error(plan.blockedReason);
    }

    const topic = await createTopic(draft, progress, '', plan.mode);
    if (!plan.shouldDispatchToDevice || !plan.targetDevice) {
      if (plan.isDispatched) {
        setDetailId(topic.id);
        notify(plan.statusNotice);
      }
      return;
    }

    try {
      const dispatchRes = await dispatch(topic, plan.targetDevice.id, false, draft.text);
      if (dispatchRes !== 'started' && dispatchRes !== 'handoff-recorded') {
        throw new Error('执行端暂未就绪');
      }
      setDetailId(topic.id);
    } catch (error) {
      if (error instanceof StartedWithWarning || error instanceof ModelUnavailable) {
        notify(error.message);
        return;
      }
      if (plan.mode === 'auto_duty') {
        // Keep the work request intact and clearly report who is awaited; never fail creation or falsely claim started.
        setDetailId(topic.id);
        notify(
          `任务已保存，暂未派发至值守设备（${
            error instanceof Error ? error.message : String(error)
          }），等待 ${plan.awaitingActorLabel} 接手`,
        );
        return;
      }
      throw new Error(
        '任务已保存，执行派发失败：' +
          (error instanceof Error ? error.message : String(error)) +
          '。可重试或改派给同事执行',
      );
    }
  }

  return {
    base,
    mode,
    switchMode,
    dimension,
    setDimension,
    pending,
    fresh,
    space,
    select,
    spaces,
    current,
    topics,
    all,
    details,
    local,
    files,
    projectId,
    offline,
    devices,
    localAgents,
    remoteDevices: remote,
    hub,
    agents,
    remove,
    device,
    setDeviceId,
    fleet,
    rstack,
    polish,
    setPolish,
    panel,
    setPanel,
    detailId,
    setDetailId,
    inbox,
    setInbox,
    toast,
    notify,
    busy,
    perform,
    act: commands.act,
    continueThread: commands.continueThread,
    refresh: data.refresh,
    patch,
    entry,
    create,
    send,
    dispatch,
    recheckTopicEnv,
    bindings,
    setBindings,
    resolveTopicProject,
    projectKey,
    ptySessions,
    workspaceSessions,
    topicPtySession,
    topicWorkspaceSession,
    freezeTopicWorkspace,
    stopTopicPty,
    refreshPtySessions,
    wakeTopicTerminal,
    startTopicLoop,
    projects: commands.projects,
    membersByProject,
    loadProjectMembers,
    pickLocalFolderForProject,
    openLocalTerminal: opts?.onOpenLocalTerminal,
    openSettings: opts?.onOpenSettings,
    currentUser: remoteHub?.user ?? null,
    remoteHub,
  };
}
