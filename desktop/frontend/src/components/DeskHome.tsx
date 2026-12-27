import { useEffect, useState, type ReactNode } from 'react';
import {
  ArrowUpRight,
  ArrowRight,
  BookOpen,
  CheckCheck,
  ChevronRight,
  ChevronDown,
  CircleHelp,
  CircleDashed,
  CircleAlert,
  FileCheck2,
  Focus,
  Folder,
  FolderPlus,
  Home,
  MessageCircleMore,
  Monitor,
  Moon,
  Orbit,
  PanelLeft,
  Plus,
  RefreshCw,
  Search,
  Settings2,
  Sparkles,
  SquareTerminal,
  Sun,
  UsersRound,
  UserRound,
  WifiOff,
  X,
} from 'lucide-react';
import { companionApi } from '../lib/api';
import type { BackgroundSummary } from '../lib/backgroundState';
import { hasConfirmedReplyReceipt } from '../lib/backgroundState';
import { deriveDeskHomeSyncView, hasPartialSectionFailure } from '../lib/deskSync';
import {
  aggregateDeskWorkItems,
  deriveDeskLocalToolsVisibility,
  partitionDeskWorkItemReviews,
  resolveDeskDisplayName,
} from '../lib/deskTopics';
import { deriveConnectionStatusMatrix, type OnboardingStatus } from '../lib/onboarding';
import type { StateResponse, RemoteSnapshot, PendingCollabLoop, WorkItem, WorkspaceSessionSync } from '../lib/types';
import type { CollabTopic } from '../studio/client';

import './deskHome.css';

export type DeskIssue = RemoteSnapshot['issues'][number];
export type UnifiedNavSection = 'desk' | 'canvas' | 'flow' | 'collab' | 'kb';
type Topic = PendingCollabLoop;
interface HomeProps {
  state: StateResponse | null;
  remote: RemoteSnapshot | null;
  onboarding?: OnboardingStatus | null;
  workItems?: WorkItem[];
  collabTopics?: CollabTopic[];
  summary: BackgroundSummary;
  checked: boolean;
  stale: boolean;
  refreshing: boolean;
  syncingDelivery?: boolean;
  dark: boolean;
  compact: boolean;
  activeSection?: UnifiedNavSection;
  onSelectSection?: (section: UnifiedNavSection) => void;
  onOpenTopic?: (topicId: string) => void;
  studioSlot?: ReactNode;
  collapse: () => void;
  toggleDark: () => void;
  refresh: () => Promise<void> | void;
  search: () => void;
  settings: () => void;
  create: () => void;
  local: (id?: string) => void;
  manage: () => void;
  openWeb: (page: 'collab' | 'knowledgebase' | 'collaboration') => void;
  viewResult: (issue: DeskIssue) => void;
  viewQuestion: (topic: Topic) => void;
  syncedSessions?: WorkspaceSessionSync[];
  currentDeviceId?: string;
  syncingWorkspaces?: boolean;
  onSyncWorkspaces?: () => void;
  onResumeWorkspace?: (item: WorkspaceSessionSync) => void;
  now?: Date;
}
function Wordmark() {
  return (
    <span className="wb-wordmark">
      <svg width="34" height="30" viewBox="0 0 38 30" fill="none" aria-hidden="true">
        <path
          d="M4 6.5 10.3 22c.7 1.7 3.1 1.7 3.8 0L21 6"
          stroke="currentColor"
          strokeWidth="6.7"
          strokeLinecap="round"
        />
        <path
          d="M18.1 13.3 22 22c.8 1.8 3.3 1.8 4.1 0L34 4.5"
          stroke="currentColor"
          strokeWidth="6.7"
          strokeLinecap="round"
        />
        <path
          d="M20.1 17.3 22 22c.8 1.8 3.3 1.8 4.1 0L34 4.5"
          stroke="var(--wb-mark)"
          strokeWidth="6.7"
          strokeLinecap="round"
        />
      </svg>
      Webuddy
    </span>
  );
}
function Section({
  title,
  count,
  more,
  children,
}: {
  title: string;
  count?: number;
  more?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="wb-block">
      <div className="wb-section-title">
        <h2>{title}</h2>
        {count !== undefined && <span className="wb-total">{count}</span>}
        {more}
      </div>
      {children}
    </section>
  );
}
function ShowRows({ children, limit = 3 }: { children: ReactNode[]; limit?: number }) {
  const [expanded, setExpanded] = useState(false);
  return (
    <>
      {expanded ? children : children.slice(0, limit)}
      {children.length > limit && (
        <button className="wb-expand" onClick={() => setExpanded(!expanded)} aria-expanded={expanded}>
          {expanded ? '收起' : '再看 ' + (children.length - limit) + ' 项'} <ChevronDown size={14} />
        </button>
      )}
    </>
  );
}
export function DeskHome(p: HomeProps) {
  const { remote: r, summary: b, state: s, compact } = p;
  const activeSection: UnifiedNavSection = p.activeSection ?? 'desk';
  const [panel, setPanel] = useState<'main' | 'work'>('main');
  const [localRailExpanded, setLocalRailExpanded] = useState(false);
  const [localAssistantsExpanded, setLocalAssistantsExpanded] = useState(false);
  const [assignedCps, setAssignedCps] = useState<Array<Record<string, unknown>>>([]);
  const [cpBusyId, setCpBusyId] = useState('');
  const [cpNotice, setCpNotice] = useState('');
  const [handoffTarget, setHandoffTarget] = useState<{
    worktreeId: string;
    worktreePath: string;
    projectId: string;
    title: string;
  } | null>(null);
  const [handoffGoal, setHandoffGoal] = useState('');
  const [handoffCompleted, setHandoffCompleted] = useState('');
  const [handoffRemaining, setHandoffRemaining] = useState('');
  const [handoffMode, setHandoffMode] = useState<'handoff' | 'co_work'>('handoff');
  const [handoffAssigneeId, setHandoffAssigneeId] = useState<number>(0);
  const [handoffMembers, setHandoffMembers] = useState<Array<{ userId: number; label: string }>>([]);
  const [handoffMembersLoading, setHandoffMembersLoading] = useState(false);
  const [handoffSubmitting, setHandoffSubmitting] = useState(false);
  const [handoffError, setHandoffError] = useState('');
  const [handoffLink, setHandoffLink] = useState('');
  const [handoffCopied, setHandoffCopied] = useState(false);
  const [smartInput, setSmartInput] = useState('');
  const [smartCreating, setSmartCreating] = useState(false);
  const [smartError, setSmartError] = useState('');
  const inStudioSection = activeSection !== 'desk';
  const selectNav = (sec: UnifiedNavSection) => {
    setPanel('main');
    if (p.onSelectSection) p.onSelectSection(sec);
  };
  const date = p.now || new Date();
  const greeting =
    date.getHours() < 5
      ? '夜深了'
      : date.getHours() < 12
        ? '上午好'
        : date.getHours() < 18
          ? '下午好'
          : '晚上好';
  const localReady = p.checked && b.reachable;
  const connMatrix = deriveConnectionStatusMatrix({
    checked: p.checked,
    backendReachable: b.reachable,
    state: s,
    remote: r,
    onboarding: p.onboarding ?? null,
    stale: p.stale,
  });
  const onboardingVerified = Boolean(p.onboarding?.teamConnected && p.onboarding?.user && !p.onboarding.user.isGuest);
  const hasTeamData = !!(
    s &&
    (onboardingVerified || (r?.authOk && !r.user?.isGuest && (r.reachable || p.stale)))
  );
  const team = !!(hasTeamData && (onboardingVerified || (r?.reachable && !p.stale)));
  const name = resolveDeskDisplayName({
    user: onboardingVerified ? p.onboarding?.user : (hasTeamData ? r?.user : null),
    onboardingUserName: onboardingVerified
      ? (p.onboarding?.user?.chineseName || p.onboarding?.user?.loginName || '').trim() || undefined
      : undefined,
  });
  const currentUserId =
    (onboardingVerified ? p.onboarding?.user?.id : undefined) ??
    (hasTeamData ? r?.user?.id : undefined);
  const currentUserName =
    (onboardingVerified ? (p.onboarding?.user?.chineseName || '').trim() : '') ||
    (hasTeamData ? (r?.user?.chineseName || '').trim() : '') ||
    undefined;
  const currentUserLogin =
    (onboardingVerified ? (p.onboarding?.user?.loginName || '').trim() : '') ||
    (hasTeamData ? (r?.user?.loginName || '').trim() : '') ||
    undefined;
  const teamName = connMatrix.teamName;
  const unbound = !!s && !s.tokenConfigured && !hasTeamData;
  const offline = p.checked && !b.reachable;
  const checking = !p.checked || (!s && !offline);

  useEffect(() => {
    if (offline || !team) return;
    let alive = true;
    void companionApi.listCheckpoints('assigned_to_me').then((res) => {
      if (alive && Array.isArray(res.items)) setAssignedCps(res.items);
    }).catch(() => {});
    return () => { alive = false; };
  }, [offline, team, p.refreshing]);

  const handleContinueCheckpoint = async (cpId: string, collabMode: 'handoff' | 'co_work') => {
    setCpBusyId(cpId);
    setCpNotice('');
    try {
      const res = await companionApi.continueCheckpoint(cpId, { collabMode, wake: false });
      const result = (res.result || {}) as Record<string, unknown>;
      const wt = (result.worktree || {}) as Record<string, unknown>;
      const wtId = String(result.worktreeId || wt.id || '').trim();
      const wiId = String(result.workItemId || '').trim();
      const st = String(result.status || '');
      const msg = String(result.message || '已处理接手请求');
      setCpNotice(msg);
      void companionApi.listCheckpoints('assigned_to_me').then((listRes) => {
        if (Array.isArray(listRes.items)) setAssignedCps(listRes.items);
      }).catch(() => {});
      await Promise.resolve(p.refresh());
      if (st === 'restored' && wtId) {
        p.local(wtId);
      } else if (st === 'discussion_only' && wiId) {
        p.onOpenTopic?.(wiId);
      }
    } catch (e) {
      setCpNotice(e instanceof Error ? e.message : '接手失败');
    } finally {
      setCpBusyId('');
    }
  };

  const openHandoffDialog = (w: { id: string; path: string; projectId?: string; localOnly?: boolean; title?: string; branch?: string }) => {
    const resolvedPid = (w.projectId || '').trim();
    if (w.localOnly || !resolvedPid) return;
    setHandoffTarget({
      worktreeId: w.id,
      worktreePath: w.path,
      projectId: resolvedPid,
      title: w.title || w.branch || w.path,
    });
    setHandoffGoal(w.title || w.branch || '');
    setHandoffCompleted('');
    setHandoffRemaining('');
    setHandoffMode('handoff');
    setHandoffAssigneeId(0);
    setHandoffMembers([]);
    setHandoffError('');
    setHandoffLink('');
    setHandoffCopied(false);
    if (resolvedPid) {
      setHandoffMembersLoading(true);
      void companionApi.fetchProjectMembers(resolvedPid).then((res) => {
        const rawList = Array.isArray(res.members) ? res.members : Array.isArray(res.items) ? res.items : [];
        const mapped = rawList
          .filter((m) => typeof m.userId === 'number' && m.userId > 0)
          .map((m) => {
            const base = (m.chineseName || m.displayName || m.loginName || `成员#${m.userId}`).trim();
            return {
              userId: m.userId,
              label: m.userId === currentUserId ? `${base}（我）` : base,
            };
          });
        setHandoffMembers(mapped);
      }).catch(() => {
        setHandoffMembers([]);
      }).finally(() => {
        setHandoffMembersLoading(false);
      });
    }
  };

  const submitHandoff = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!handoffTarget || handoffSubmitting) return;
    const goal = handoffGoal.trim();
    if (!goal) {
      setHandoffError('请填写当前目标');
      return;
    }
    if (!handoffTarget.projectId) {
      setHandoffError('当前工作区未绑定团队项目，不能打包上传代码交接');
      return;
    }
    setHandoffSubmitting(true);
    setHandoffError('');
    try {
      const splitLines = (text: string) =>
        text.split('\n').map((x) => x.trim()).filter(Boolean);
      const selectedMember = handoffMembers.find((m) => m.userId === handoffAssigneeId);
      const res = await companionApi.createCheckpoint({
        worktreeId: handoffTarget.worktreeId,
        worktreePath: handoffTarget.worktreePath,
        projectId: handoffTarget.projectId,
        collabMode: handoffMode,
        targetUserId: handoffAssigneeId > 0 ? handoffAssigneeId : undefined,
        targetUserName: selectedMember ? selectedMember.label.replace(/（我）$/, '') : undefined,
        goal,
        completed: splitLines(handoffCompleted),
        remaining: splitLines(handoffRemaining),
        visibility: 'project',
      });
      setHandoffLink(res.deepLink || '');
      p.refresh();
    } catch (err) {
      setHandoffError(err instanceof Error ? err.message : '生成交接失败');
    } finally {
      setHandoffSubmitting(false);
    }
  };

  const copyHandoffLink = async () => {
    if (!handoffLink) return;
    try {
      await navigator.clipboard.writeText(handoffLink);
      setHandoffCopied(true);
      setTimeout(() => setHandoffCopied(false), 2000);
    } catch {
      setHandoffError('复制失败，请手动选中链接复制');
    }
  };
  const teamMissing = !checking && !team && !unbound && (!!r || !!p.onboarding || p.stale);
  const partialDegraded = Boolean(
    hasTeamData &&
      p.stale &&
      r?.reachable &&
      (hasPartialSectionFailure(r, 'workItems') ||
        hasPartialSectionFailure(r, 'issues') ||
        !!r?.warnings?.length),
  );
  const teamUnavailable = teamMissing && (p.stale || r?.reachable === false || p.onboarding?.code === 'server_unreachable');
  const workspaces = s?.worktrees || [];
  const tools = s?.tools.filter((t) => t.available && t.kind === 'tui' && t.id !== 'shell') || [];
  const localToolsVis = deriveDeskLocalToolsVisibility({
    worktreeCount: workspaces.length,
    hasTeam: hasTeamData,
    runnerRunning: Boolean(s?.runner?.running),
  });
  const projectList = onboardingVerified
    ? p.onboarding?.projects || []
    : (hasTeamData && r?.projects) || [];
  const projects = new Map(projectList.map((x) => [x.id, x.name || x.key]));
  const project = (id?: string, fallback?: string) => (id && projects.get(id)) || fallback || id || '团队协作';
  const simple = (xs: Array<string | undefined>) => xs.filter(Boolean).join('  ·  ');
  const linked = new Set(b.sortedLoops.map((l) => l.topicId));
  const isQuestion = (l: Topic) => l.status === 'waiting_human' && !hasConfirmedReplyReceipt(l);
  const questions = b.sortedLoops.filter((l) => isQuestion(l) && l.forMe !== false);
  const background = b.sortedLoops.filter((l) => !questions.includes(l));
  const effectiveWorkItems = p.workItems?.length ? p.workItems : r?.workItems || [];
  const defaultProjectId =
    projectList.find((x) => Boolean(x?.id))?.id ||
    workspaces.find((w) => !w.localOnly && w.projectId)?.projectId ||
    '';
  const submitSmartEntry = async (e: React.FormEvent) => {
    e.preventDefault();
    const text = smartInput.trim();
    if (!text || smartCreating) return;
    if (!defaultProjectId) {
      setSmartError('请先在设置中关联团队项目后再快速创建工作项');
      return;
    }
    setSmartCreating(true);
    setSmartError('');
    try {
      const res = await companionApi.smartEntryWorkItem({
        projectId: defaultProjectId,
        prompt: text,
        autoDispatch: false,
      });
      setSmartInput('');
      p.refresh();
      if (res.workItem?.id && p.onOpenTopic) {
        p.onOpenTopic(res.workItem.id);
      }
    } catch (err) {
      setSmartError((err as Error).message || '创建工作项失败');
    } finally {
      setSmartCreating(false);
    }
  };
  const { myReviews, peerReviews } =
    hasTeamData && !offline
      ? partitionDeskWorkItemReviews({
          workItems: effectiveWorkItems,
          activeLoopIds: linked,
          currentUserId,
          currentUserName,
          currentUserLogin,
        })
      : { myReviews: [], peerReviews: [] };
  const activeCollabTopics =
    hasTeamData && !offline
      ? aggregateDeskWorkItems({
          workItems: effectiveWorkItems,
          loops: b.sortedLoops,
          currentUserId,
          currentUserName,
          currentUserLogin,
        })
      : [];
  const pinnedEnvBlocked = activeCollabTopics.filter((t) => t.pinnedAlert && t.isEnvBlocked);
  const remainingCollabTopics = activeCollabTopics.filter((t) => !(t.pinnedAlert && t.isEnvBlocked));
  const takeoverCount = remainingCollabTopics.filter((t) => t.needsMyTakeover).length;
  const pending = pinnedEnvBlocked.length + questions.length + myReviews.length;
  const working = b.activeCount;
  const unlisted = Math.max(0, b.totalCount - b.sortedLoops.length);
  const syncView = deriveDeskHomeSyncView({
    syncingDelivery: Boolean(p.syncingDelivery),
    pendingCount: pending,
    hasLocalTasks: b.hasTasks,
    offline,
    remoteStale: p.stale,
    unstartedTaskCount: takeoverCount,
  });
  const first =
    unbound &&
    !b.hasTasks &&
    !offline &&
    !workspaces.length &&
    !activeCollabTopics.length &&
    !syncView.showDeliverySyncing;
  const status = checking ? '连接本机中' : offline ? '本机离线' : '本机在线';
  const action = (page: 'collab' | 'knowledgebase' | 'collaboration') => {
    if (unbound || !s?.config.serverUrl) p.settings();
    else if (p.onSelectSection) {
      selectNav(page === 'knowledgebase' ? 'kb' : page === 'collaboration' ? 'canvas' : 'collab');
    } else p.openWeb(page);
  };
  const messages = [
    pinnedEnvBlocked.length ? `有 ${pinnedEnvBlocked.length} 项任务执行环境受阻，需你处理` : '',
    questions.length ? `有 ${questions.length} 个问题待确认` : '',
    myReviews.length ? `${myReviews.length} 份交付待验收` : '',
    takeoverCount ? `${takeoverCount} 项任务等你接手` : '',
    working ? `${working} 项任务在后台执行` : '',
    !pinnedEnvBlocked.length && !questions.length && !myReviews.length && !takeoverCount && !working && peerReviews.length
      ? `${peerReviews.length} 份交付${peerReviews[0].waitLabel}`
      : '',
    !pinnedEnvBlocked.length && !questions.length && !myReviews.length && !takeoverCount && !working && !peerReviews.length && remainingCollabTopics.length
      ? `${remainingCollabTopics.length} 项团队协作进行中`
      : '',
  ].filter(Boolean);
  const title = checking
    ? '正在连接本机'
    : offline
      ? '本机暂时离线'
      : first
        ? '欢迎使用 Webuddy'
        : name
          ? greeting + '，' + name
          : '我的工作台';
  const line = checking
    ? '正在同步本机的任务进度。'
    : offline
      ? b.headline
      : first
        ? '输入短期邀请码加入团队即可开始协作；无需网页令牌、Git 或 CLI。'
        : messages.length
          ? messages.join('，') + '。'
          : syncView.showDeliverySyncing
            ? syncView.subtitle
            : b.isSyncOnly
              ? '正在同步任务进度。'
              : b.hasTasks
                ? '可以在这里跟进团队任务。'
                : team
                  ? r?.warnings?.length
                    ? '部分团队信息暂时无法更新。'
                    : connMatrix.projectNames.length
                      ? `已加入${teamName ? `「${teamName}」` : '团队'}，当前可访问项目：${connMatrix.projectNames.join('、')}。`
                      : '已加入团队，暂时没有待处理的任务。'
                  : hasTeamData && p.stale
                    ? '团队连接暂不可用，当前显示上次同步记录。'
                    : unbound
                      ? '输入短期邀请码即可加入团队并查看项目。'
                      : '本地工作区可用，团队信息暂未同步。';
  const list = workspaces.map((w) => (
    <div key={w.id} title={w.path} className="wb-row wb-work" style={{ alignItems: 'center' }}>
      <button
        type="button"
        onClick={() => p.local(w.id)}
        style={{
          display: 'flex',
          alignItems: 'center',
          gap: '12px',
          flex: '1 1 auto',
          minWidth: 0,
          background: 'transparent',
          border: 'none',
          padding: 0,
          textAlign: 'left',
          color: 'inherit',
          cursor: 'pointer',
        }}
      >
        <span className="wb-tile">
          <Folder />
        </span>
        <span className="wb-text">
          <strong>{w.title || w.branch}</strong>
          <small>
            {simple([
              w.projectId && project(w.projectId),
              w.branch,
              w.dirtyCount ? w.dirtyCount + ' 处改动' : '',
            ])}
          </small>
        </span>
      </button>
      {!offline && team && !w.localOnly && Boolean((w.projectId || '').trim()) && (
        <button
          type="button"
          className="wb-more"
          data-testid={`handoff-btn-${w.id}`}
          onClick={(e) => {
            e.stopPropagation();
            openHandoffDialog(w);
          }}
        >
          交给同事
        </button>
      )}
      <button
        type="button"
        aria-label="打开工作区"
        onClick={() => p.local(w.id)}
        style={{ background: 'transparent', border: 'none', color: 'inherit', padding: '4px', cursor: 'pointer' }}
      >
        <ChevronRight size={16} />
      </button>
    </div>
  ));
  const actionRows = [
    ...pinnedEnvBlocked.map((t) => {
      const detail = simple([
        project(t.projectId),
        t.headline || '执行环境受阻，请修复后重新检查并继续',
      ]);
      return (
        <button
          key={'eb:' + t.id}
          className="wb-row wb-row-blocked"
          data-testid="desk-env-blocked-pin"
          data-topic-id={t.id}
          data-topic-state="env_blocked"
          onClick={() => (p.onOpenTopic ? p.onOpenTopic(t.id) : selectNav('collab'))}
          title={simple([t.title, t.badge, detail])}
        >
          <span className="wb-tile blocked">
            <CircleAlert />
          </span>
          <span className="wb-text">
            <span className="wb-row-headline">
              <strong>{t.title}</strong>
              <span className="wb-phase blocked">{t.badge}</span>
            </span>
            <small>{detail}</small>
          </span>
          <span className="wb-cta alert">
            {t.primaryAction || '重新检查并继续'} <ArrowUpRight />
          </span>
        </button>
      );
    }),
    ...questions.map((l) => {
      const text = l.humanQuestion || l.topicTitle || '查看待确认的问题';
      const detail = simple([
        project(l.projectId, l.projectName),
        l.humanQuestion ? l.topicTitle : '',
        l.forMe == null ? '待确认' : undefined,
      ]);
      return (
        <button
          key={'q' + l.id}
          className="wb-row"
          onClick={() => p.viewQuestion(l)}
          title={text + ' · ' + detail}
        >
          <span className="wb-tile question">
            <MessageCircleMore />
          </span>
          <span className="wb-text">
            <strong>{text}</strong>
            <small>{detail}</small>
          </span>
          <span className={'wb-cta' + (!pinnedEnvBlocked.length && l === questions[0] && !offline ? ' primary' : '')}>
            {offline ? '看进度' : '去答复'} <ArrowUpRight />
          </span>
        </button>
      );
    }),
    ...myReviews.map(({ workItem: wi, waitLabel }) => (
      <button
        key={'r' + wi.id}
        className="wb-row"
        onClick={() => (p.onOpenTopic ? p.onOpenTopic(wi.id) : selectNav('collab'))}
        title={'查看交付 · ' + wi.title}
        data-delivery-only="1"
      >
        <span className="wb-tile done">
          <FileCheck2 />
        </span>
        <span className="wb-text">
          <strong>{wi.title || '查看交付'}</strong>
          <small>{simple([project(wi.projectId), waitLabel, wi.key ? '#' + wi.key : ''])}</small>
        </span>
        <span className={'wb-cta' + (!pinnedEnvBlocked.length && !questions.length && myReviews[0]?.workItem === wi ? ' primary' : '')}>
          查看交付 <ArrowUpRight />
        </span>
      </button>
    )),
  ];
  const peerReviewRows = peerReviews.map(({ workItem: wi, waitLabel }) => (
    <button
      key={'pr' + wi.id}
      className="wb-row wb-job"
      onClick={() => (p.onOpenTopic ? p.onOpenTopic(wi.id) : selectNav('collab'))}
      title={simple([wi.title, project(wi.projectId), waitLabel])}
      data-delivery-only="1"
    >
      <span className="wb-micro">
        <FileCheck2 />
      </span>
      <span className="wb-text">
        <strong>{wi.title || '查看交付'}</strong>
        <small>{simple([project(wi.projectId), waitLabel, wi.key ? '#' + wi.key : ''])}</small>
      </span>
      <span className="wb-phase">{waitLabel}</span>
      <ArrowUpRight size={15} />
    </button>
  ));
  const jobs = background.map((l) => {
    const wait = l.status === 'waiting_human';
    const confirmed = hasConfirmedReplyReceipt(l);
    const label =
      (offline ? '上次' : '') +
      (confirmed ? '已答复' : wait ? (l.assignee ? '等 ' + l.assignee + ' 确认' : '等同事确认') : '执行中');
    const desc = simple([
      project(l.projectId, l.projectName),
      '第 ' + Math.max(l.round || 1, 1) + ' 轮',
      wait ? l.humanQuestion : '',
    ]);
    return (
      <button
        key={l.id}
        className="wb-row wb-job"
        onClick={() => (wait ? p.viewQuestion(l) : p.manage())}
        title={simple([l.topicTitle, desc, label])}
      >
        <span className={'wb-micro' + (wait ? ' pause' : !confirmed ? ' spin' : '')}>
          {confirmed ? <CheckCheck /> : wait ? <CircleHelp /> : <CircleDashed />}
        </span>
        <span className="wb-text">
          <strong>{l.topicTitle || '协作任务'}</strong>
          <small>{desc}</small>
        </span>
        <span className={'wb-phase' + (wait ? ' pause' : '')}>{label}</span>
        {wait ? <ArrowUpRight size={15} /> : <ChevronRight size={16} />}
      </button>
    );
  });
  const normalTools = (
    <Section title="本机助手" count={tools.length}>
      <div className="wb-tools">
        {tools.length ? (
          tools.map((t) => (
            <span key={t.id} title={t.path}>
              <i />
              {t.name}
            </span>
          ))
        ) : (
          <small>尚未检测到 AI 助手，仍可使用本机终端。</small>
        )}
      </div>
    </Section>
  );
  const quickStart = (
    <Section title={first ? '从这里开始' : '开始工作'}>
      <div className="wb-sheet">
        <button className="wb-row" data-testid="desk-connect-team-btn" onClick={() => action('collaboration')}>
          <span className="wb-tile">
            <UsersRound />
          </span>
          <span className="wb-text">
            <strong>{unbound ? '连接团队' : '发起团队协作'}</strong>
            <small>
              {unbound
                ? '输入管理员发放的短期一次性邀请码即可加入团队，无需网页令牌、Git 或 CLI。'
                : '在无限画布或协作清单提出需求，直接派给同事或值班设备，和团队一起跟进交付。'}
            </small>
          </span>
          <span className="wb-cta primary">
            {unbound ? '输入邀请码' : '进入协作'}
            <ArrowRight />
          </span>
        </button>
        {!localToolsVis.collabOnly && (
          <button className="wb-row" onClick={p.create}>
            <span className="wb-tile done">
              <FolderPlus />
            </span>
            <span className="wb-text">
              <strong>让这台电脑执行任务（可选）</strong>
              <small>仅在需要本机运行代码任务时配置 Git 仓库与本地工作区；发起需求、复核和签收无需配置。</small>
            </span>
            <span className="wb-cta">
              新建工作区 <Plus />
            </span>
          </button>
        )}
      </div>
    </Section>
  );
  return (
    <div
      className={'wb-desk' + (compact ? ' compact' : '') + (offline ? ' offline' : '')}
      data-testid="desk-home"
    >
      {!compact && (
        <aside className="wb-rail">
          <div className={'wb-brand wails-drag' + (b.os === 'darwin' ? ' mac' : '')}>
            <Wordmark />
          </div>
          <div className="wb-overview">
            <button className="wb-search" onClick={p.search}>
              <Search size={16} />
              搜索或输入命令<kbd>{b.os === 'darwin' ? '⌘ K' : 'Ctrl K'}</kbd>
            </button>
            <nav aria-label="常用功能">
              <button
                className={'wb-link' + (activeSection === 'desk' && panel === 'main' ? ' selected' : '')}
                aria-current={activeSection === 'desk' && panel === 'main' ? 'page' : undefined}
                onClick={() => selectNav('desk')}
              >
                <Home />
                工作台{!!pending && <em>{pending}</em>}
              </button>
              <button
                className={'wb-link' + (activeSection === 'canvas' ? ' selected' : '')}
                aria-current={activeSection === 'canvas' ? 'page' : undefined}
                onClick={() => selectNav('canvas')}
              >
                <Orbit />
                无限画布
              </button>
              <button
                className={'wb-link' + (activeSection === 'flow' ? ' selected' : '')}
                aria-current={activeSection === 'flow' ? 'page' : undefined}
                onClick={() => selectNav('flow')}
              >
                <Focus />
                专注心流舱
              </button>
              <button
                className={'wb-link' + (activeSection === 'collab' ? ' selected' : '')}
                aria-current={activeSection === 'collab' ? 'page' : undefined}
                onClick={() => (unbound ? p.settings() : selectNav('collab'))}
              >
                <UsersRound />
                团队协作{!!activeCollabTopics.length && <em>{activeCollabTopics.length}</em>}
              </button>
              <button
                className={'wb-link' + (activeSection === 'kb' ? ' selected' : '')}
                aria-current={activeSection === 'kb' ? 'page' : undefined}
                onClick={() => (unbound ? p.settings() : selectNav('kb'))}
              >
                <BookOpen />
                团队知识库
              </button>
              {localToolsVis.showLocalTerminalInPrimaryNav && (
                <button className="wb-link" onClick={() => p.local()}>
                  <SquareTerminal />
                  本地终端
                </button>
              )}
            </nav>
          </div>
          {localToolsVis.collapseLocalToolsByDefault ? (
            <div className="wb-scope wb-scope-collab">
              <button
                type="button"
                className="wb-local-toggle"
                data-testid="desk-local-tools-toggle"
                aria-expanded={localRailExpanded}
                onClick={() => setLocalRailExpanded((v) => !v)}
              >
                <span>本地开发工具</span>
                {localRailExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
              </button>
              {localRailExpanded && (
                <div className="wb-folders" data-testid="desk-local-tools-panel">
                  <button className="wb-link" onClick={() => p.local()}>
                    <SquareTerminal />
                    本地终端
                  </button>
                  <button
                    className="wb-link"
                    onClick={() => {
                      selectNav('desk');
                      setPanel('work');
                    }}
                  >
                    <Monitor />
                    本机助手{tools.length ? ` (${tools.length})` : ''}
                  </button>
                  <button className="wb-link wb-invite" onClick={p.create}>
                    <FolderPlus />
                    添加工作区
                  </button>
                </div>
              )}
            </div>
          ) : (
            <div className="wb-scope">
              <div className="wb-scopehead">
                <button
                  className={activeSection === 'desk' && panel === 'work' ? 'active' : ''}
                  onClick={() => {
                    selectNav('desk');
                    setPanel('work');
                  }}
                >
                  本地工作区
                </button>
                <button className="wb-icon" title="新建本地工作区" aria-label="新建本地工作区" onClick={p.create}>
                  <Plus size={16} />
                </button>
              </div>
              <div className="wb-folders">
                {workspaces.map((w) => (
                  <button
                    className="wb-link"
                    key={w.id}
                    onClick={() => p.local(w.id)}
                    title={simple([w.title, w.branch, w.path])}
                  >
                    <Folder size={16} />
                    <span>{w.title || w.branch}</span>
                    {w.dirtyCount > 0 && (
                      <em style={{ marginLeft: 'auto', fontSize: '10.5px', color: '#059669', fontStyle: 'normal', fontWeight: 600 }}>
                        {w.dirtyCount} 改动
                      </em>
                    )}
                    {w.activeSessions > 0 && <i className="wb-live" aria-label="有活动会话" />}
                  </button>
                ))}
                {!workspaces.length && (
                  <button className="wb-link wb-invite" onClick={p.create}>
                    <FolderPlus />
                    添加工作区
                  </button>
                )}
              </div>
            </div>
          )}
          <div className="wb-identity">
            <button onClick={p.settings} className="wb-user" title="团队连接与设置">
              <span className="wb-initial">
                {name ? Array.from(name)[0].toUpperCase() : <UserRound size={18} />}
              </span>
              <span className="wb-text">
                <strong>{name || (unbound ? '本地用户' : 'Webuddy')}</strong>
                <small>
                  {checking
                    ? '正在连接'
                    : team
                      ? teamName
                        ? `已连接 · ${teamName}`
                        : '已连接团队'
                      : unbound
                        ? '尚未加入团队'
                        : partialDegraded
                          ? '部分同步受限'
                          : teamUnavailable
                            ? '团队离线'
                            : '检查团队连接'}
                </small>
              </span>
              <Settings2 size={17} />
            </button>
          </div>
        </aside>
      )}
      <main className="wb-canvas">
        <header className={'wb-toolsbar wails-drag' + (compact && b.os === 'darwin' ? ' mac' : '')}>
          <button
            onClick={p.collapse}
            className="wb-icon wails-no-drag"
            title={compact ? '展开侧栏' : '收起侧栏'}
            aria-label="切换侧栏"
          >
            <PanelLeft size={17} />
          </button>
          <span className="wb-bar-title">
            {inStudioSection
              ? {
                  canvas: '无限画布',
                  flow: '专注心流舱',
                  collab: '团队协作',
                  kb: '团队知识库',
                }[activeSection]
              : panel === 'work'
                ? '本地工作区'
                : '工作台'}
          </span>
          <div className="wb-access wails-no-drag">
            <button
              className={checking ? 'wb-health checking' : 'wb-health'}
              onClick={checking ? p.refresh : offline || b.hasTasks ? p.manage : p.settings}
              title={b.topbarTitle || '连接与设置'}
            >
              <i />
              {status}
            </button>
            <button
              onClick={p.refresh}
              aria-label="刷新"
              title="刷新"
              className={'wb-icon' + (p.refreshing ? ' wb-sync' : '')}
            >
              <RefreshCw size={16} />
            </button>
            <button
              className="wb-icon"
              onClick={p.toggleDark}
              aria-label={p.dark ? '浅色模式' : '深色模式'}
              title={p.dark ? '浅色模式' : '深色模式'}
            >
              {p.dark ? <Sun size={17} /> : <Moon size={16} />}
            </button>
          </div>
        </header>
        {p.studioSlot && (
          <div className={inStudioSection ? 'flex min-h-0 flex-1 flex-col overflow-hidden' : 'hidden'}>
            {p.studioSlot}
          </div>
        )}
        <div className={inStudioSection ? 'hidden' : 'wb-scroll'} key={panel}>
          <div className="wb-content">
            {panel === 'work' ? (
              <>
                <div className="wb-worktitle">
                  <h1>本地工作区</h1>
                  <button className="wb-cta" onClick={() => setPanel('main')}>
                    <X />
                    返回工作台
                  </button>
                </div>
                {list.length ? (
                  <Section
                    title="全部工作区"
                    count={list.length}
                    more={
                      <button className="wb-more" onClick={p.create}>
                        <Plus />
                        新建
                      </button>
                    }
                  >
                    <div className="wb-sheet">{list}</div>
                  </Section>
                ) : (
                  quickStart
                )}
                {normalTools}
              </>
            ) : (
              <>
                <div className="wb-welcome">
                  <div className="wb-coast" aria-hidden="true" />
                  <div className="wb-hello">
                    <div className="wb-date">
                      {date.getMonth() + 1} 月 {date.getDate()} 日<span />
                      星期{'日一二三四五六'[date.getDay()]}
                    </div>
                    <h1 title={title}>{title}</h1>
                    <p>{line}</p>
                    <div
                      data-testid="connection-status-strip"
                      style={{
                        display: 'flex',
                        flexWrap: 'wrap',
                        gap: '8px',
                        marginTop: '12px',
                      }}
                    >
                      {[
                        {
                          key: 'team',
                          pill:
                            connMatrix.team.state === 'ok' && name
                              ? { ...connMatrix.team, detail: `当前成员：${name}` }
                              : connMatrix.team,
                          onClick: p.settings,
                        },
                        { key: 'device', pill: connMatrix.device, onClick: offline ? p.refresh : p.settings },
                        {
                          key: 'project',
                          pill: connMatrix.project,
                          onClick: () => action('collaboration'),
                        },
                      ].map(({ key, pill, onClick }) => {
                        const dotColor =
                          pill.state === 'ok'
                            ? 'var(--dot)'
                            : pill.state === 'warn'
                              ? 'var(--ochre)'
                              : pill.state === 'checking'
                                ? 'var(--accent)'
                                : 'var(--soft)';
                        return (
                          <button
                            key={key}
                            type="button"
                            data-testid={`status-pill-${key}`}
                            data-state={pill.state}
                            title={pill.detail}
                            onClick={onClick}
                            style={{
                              display: 'inline-flex',
                              alignItems: 'center',
                              gap: '6px',
                              padding: '4px 10px',
                              borderRadius: '999px',
                              border: '1px solid var(--hair)',
                              background: 'var(--chip)',
                              color: 'var(--copy)',
                              fontSize: '12px',
                              lineHeight: '1.3',
                            }}
                          >
                            <span
                              aria-hidden="true"
                              style={{
                                width: '7px',
                                height: '7px',
                                borderRadius: '999px',
                                background: dotColor,
                                display: 'inline-block',
                              }}
                            />
                            <span>{pill.label}</span>
                          </button>
                        );
                      })}
                    </div>
                  </div>
                </div>
                {hasTeamData && !offline && (
                  <form
                    onSubmit={(e) => void submitSmartEntry(e)}
                    data-testid="desk-smart-entry"
                    style={{
                      display: 'flex',
                      flexWrap: 'wrap',
                      alignItems: 'center',
                      gap: '8px',
                      marginBottom: '16px',
                      padding: '10px 12px',
                      borderRadius: '12px',
                      border: '1px solid var(--hair)',
                      background: 'var(--chip)',
                    }}
                  >
                    <Sparkles size={15} style={{ color: 'var(--accent)', flexShrink: 0 }} />
                    <input
                      type="text"
                      value={smartInput}
                      onChange={(e) => setSmartInput(e.target.value)}
                      placeholder="一句话发起 WorkItem（例如：修复登录态过期未跳转、补充审计日志…）"
                      disabled={smartCreating}
                      style={{
                        flex: '1 1 260px',
                        minWidth: '180px',
                        background: 'transparent',
                        border: 'none',
                        outline: 'none',
                        color: 'var(--copy)',
                        fontSize: '13px',
                      }}
                    />
                    <button
                      type="submit"
                      disabled={smartCreating || !smartInput.trim()}
                      className="wb-cta primary"
                      style={{ padding: '5px 12px', fontSize: '12px' }}
                    >
                      {smartCreating ? '解析中…' : '智能创建'}
                    </button>
                    {smartError && (
                      <div style={{ width: '100%', fontSize: '11.5px', color: 'var(--destructive)' }}>
                        {smartError}
                      </div>
                    )}
                  </form>
                )}
                {offline && (
                  <button className="wb-alert" onClick={p.refresh}>
                    <WifiOff />
                    <span>
                      当前为上次同步记录{b.lastReachableLabel ? ' · ' + b.lastReachableLabel : ''}
                      ，暂时无法确认后台状态。
                    </span>
                    重试 <RefreshCw />
                  </button>
                )}
                {!offline && (teamMissing || (team && !!r?.warnings?.length)) && (
                  <button className="wb-alert" onClick={teamUnavailable || team ? p.refresh : p.settings}>
                    <CircleAlert />
                    <span>
                      {team
                        ? '部分团队数据未能同步。'
                        : partialDegraded
                          ? '部分团队任务暂时无法更新，当前保留上次同步记录。'
                          : teamUnavailable
                            ? (hasTeamData ? '团队连接暂不可用，当前显示上次同步记录。' : '团队连接暂不可用。')
                            : !r
                              ? '正在同步团队信息…'
                              : '团队授权需要更新。'}
                    </span>
                    {teamUnavailable || team ? '重试' : '设置'}
                    <ChevronRight />
                  </button>
                )}
                {pending > 0 && (
                  <Section title={offline ? '上次待确认' : '待处理'} count={pending}>
                    <div className="wb-sheet">
                      <ShowRows>{actionRows}</ShowRows>
                    </div>
                  </Section>
                )}
                {peerReviewRows.length > 0 && (
                  <Section title="团队跟进" count={peerReviewRows.length}>
                    <div className="wb-joblist">
                      <ShowRows>{peerReviewRows}</ShowRows>
                    </div>
                  </Section>
                )}
                {remainingCollabTopics.length > 0 && (
                  <Section
                    title="团队协作事项"
                    count={remainingCollabTopics.length}
                    more={
                      <button className="wb-more" onClick={() => selectNav('canvas')}>
                        在无限画布查看 <ChevronRight />
                      </button>
                    }
                  >
                    <div className="wb-joblist">
                      <ShowRows limit={4}>
                        {remainingCollabTopics.map((t) => {
                          const phaseClass =
                            'wb-phase' +
                            (t.tone === 'alert'
                              ? ' blocked'
                              : t.tone === 'action' || t.needsMyTakeover
                                ? ' takeover'
                                : t.tone === 'review'
                                  ? ' review'
                                  : t.tone === 'waiting'
                                    ? ' pause'
                                    : '');
                          const metaLine = t.isEnvBlocked
                            ? simple([project(t.projectId), '执行环境受阻', t.headline])
                            : simple([
                                project(t.projectId),
                                t.deliveryStage && t.deliveryStage !== 'not_started' ? t.deliveryStage : undefined,
                                t.headline,
                                !t.headline && t.assigneeName ? `执行 ${t.assigneeName}` : undefined,
                                !t.headline && t.reviewerName ? `复核 ${t.reviewerName}` : undefined,
                                !t.headline && t.signerName ? `签收 ${t.signerName}` : undefined,
                              ]);
                          return (
                            <button
                              key={'ct:' + t.id}
                              className="wb-row wb-job"
                              data-topic-id={t.id}
                              data-topic-state={t.state || ''}
                              onClick={() => (p.onOpenTopic ? p.onOpenTopic(t.id) : selectNav('collab'))}
                              title={simple([t.title, project(t.projectId), t.badge, t.headline])}
                            >
                              <span className={'wb-micro' + (t.isEnvBlocked ? ' pause' : '')}>
                                {t.isEnvBlocked ? <CircleAlert /> : <UsersRound />}
                              </span>
                              <span className="wb-text">
                                <strong>{t.title}</strong>
                                <small>{metaLine}</small>
                              </span>
                              <span className={phaseClass}>
                                {t.badge}
                              </span>
                              <ChevronRight size={16} />
                            </button>
                          );
                        })}
                      </ShowRows>
                    </div>
                  </Section>
                )}
                {(jobs.length > 0 || unlisted > 0 || b.isSyncOnly) && (
                  <Section
                    title={offline ? '上次的后台任务' : '后台任务'}
                    count={jobs.length + unlisted || undefined}
                    more={
                      <button className="wb-more" onClick={p.manage}>
                        管理任务 <ChevronRight />
                      </button>
                    }
                  >
                    <div className="wb-joblist">
                      <ShowRows limit={4}>{jobs}</ShowRows>
                      {unlisted > 0 && (
                        <button className="wb-row" onClick={p.manage}>
                          <CircleDashed /> 还有 {unlisted} 项任务正在同步 <ChevronRight />
                        </button>
                      )}
                      {b.isSyncOnly && (
                        <button className="wb-row" onClick={p.manage}>
                          <RefreshCw /> 正在同步任务进度 <ChevronRight />
                        </button>
                      )}
                    </div>
                  </Section>
                )}
                {localReady && b.canSafeLeave && (
                  <button className="wb-note" title={b.leaveDescription} onClick={p.manage}>
                    <Monitor />
                    {!working && questions.length
                      ? b.quitShortHint.replace('任务继续', '收到答复后会自动继续')
                      : b.quitShortHint}
                    <ChevronRight />
                  </button>
                )}
                {syncView.showDeliverySyncing && (
                  <Section title="交付同步中">
                    <div className="wb-joblist">
                      <button className="wb-row" onClick={p.refresh} data-testid="delivery-syncing-cue">
                        <RefreshCw className="wb-sync" />
                        <span className="wb-text">
                          <strong>任务已结束，正在同步交付</strong>
                          <small>正在获取最新验收状态，确认后会自动显示查看入口。</small>
                        </span>
                        <ChevronRight size={16} />
                      </button>
                    </div>
                  </Section>
                )}
                {!checking && syncView.showIdleQuickStart && (
                  <>
                    {quickStart}
                    {list.length ? (
                      <Section
                        title="本地工作区"
                        count={list.length}
                        more={
                          <button className="wb-more" onClick={() => setPanel('work')}>
                            查看全部 <ChevronRight />
                          </button>
                        }
                      >
                        <div className="wb-joblist">{list.slice(0, 3)}</div>
                      </Section>
                    ) : localToolsVis.showLocalAssistantsExpandedByDefault ? (
                      normalTools
                    ) : (
                      <div className="wb-local-collapse">
                        <button
                          type="button"
                          className="wb-local-collapse-btn"
                          data-testid="desk-local-assistants-toggle"
                          aria-expanded={localAssistantsExpanded}
                          onClick={() => setLocalAssistantsExpanded((v) => !v)}
                        >
                          <span>本地开发工具（本机助手 / 本地终端）</span>
                          {localAssistantsExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                        </button>
                        {localAssistantsExpanded && (
                          <div className="wb-local-collapse-body" data-testid="desk-local-assistants-panel">
                            {normalTools}
                            <div className="wb-local-collapse-actions">
                              <button type="button" className="wb-more" onClick={() => p.local()}>
                                <SquareTerminal size={14} />
                                打开本地终端
                              </button>
                              <button type="button" className="wb-more" onClick={p.create}>
                                <FolderPlus size={14} />
                                新建本地工作区
                              </button>
                            </div>
                          </div>
                        )}
                      </div>
                    )}
                  </>
                )}
                {!offline && team && assignedCps.length > 0 && (
                  <Section title="待我接手" count={assignedCps.length}>
                    <div className="wb-joblist">
                      {assignedCps.slice(0, 4).map((cp) => {
                        const cpId = String(cp.id || '');
                        const goal = String(cp.goal || '工作现场交接');
                        const fromName = String(cp.createdByName || '同事');
                        const hasSnap = Boolean(cp.hasCodeSnapshot);
                        return (
                          <div key={cpId} className="wb-row wb-job" style={{ alignItems: 'center' }}>
                            <span className="wb-micro"><UsersRound /></span>
                            <span className="wb-text">
                              <strong>{goal}</strong>
                              <small>{fromName} 交给你 · {hasSnap ? '含代码快照' : '纯讨论'}</small>
                            </span>
                            <button
                              type="button"
                              className="wb-phase"
                              disabled={cpBusyId === cpId}
                              onClick={() => void handleContinueCheckpoint(cpId, 'handoff')}
                            >
                              {cpBusyId === cpId ? '恢复中…' : '接着做'}
                            </button>
                            <button
                              type="button"
                              className="wb-more"
                              disabled={cpBusyId === cpId}
                              onClick={() => void handleContinueCheckpoint(cpId, 'co_work')}
                            >
                              一起做
                            </button>
                          </div>
                        );
                      })}
                      {cpNotice && <div className="wb-tools"><small>{cpNotice}</small></div>}
                    </div>
                  </Section>
                )}
                {!offline && team && (Boolean(p.syncedSessions?.length) || (!localToolsVis.collabOnly && Boolean(p.onSyncWorkspaces))) && (
                  <Section
                    title="跨设备会话与工作区"
                    count={p.syncedSessions?.length || undefined}
                    more={
                      p.onSyncWorkspaces ? (
                        <button
                          className="wb-more"
                          onClick={p.onSyncWorkspaces}
                          disabled={p.syncingWorkspaces}
                        >
                          <RefreshCw className={p.syncingWorkspaces ? 'wb-sync' : ''} />
                          {p.syncingWorkspaces ? '保存中…' : '保存跨机草稿'}
                        </button>
                      ) : undefined
                    }
                  >
                    {p.syncedSessions?.length ? (
                      <div className="wb-joblist">
                        <ShowRows limit={3}>
                          {p.syncedSessions.map((ws) => {
                            const isSelf = !!p.currentDeviceId && ws.deviceId === p.currentDeviceId;
                            const osLabel =
                              ws.deviceOs === 'darwin'
                                ? 'macOS'
                                : ws.deviceOs === 'windows'
                                  ? 'Windows'
                                  : ws.deviceOs || '';
                            const desc = simple([
                              ws.deviceName ? `${ws.deviceName}${osLabel ? ` (${osLabel})` : ''}` : osLabel,
                              ws.repoName,
                              ws.branch,
                              ws.dirtySummary,
                            ]);
                            const cpId = (ws.checkpointId || '').trim();
                            return (
                              <button
                                key={ws.id}
                                className="wb-row wb-job"
                                disabled={Boolean(cpId && cpBusyId === cpId)}
                                onClick={() => {
                                  if (cpId) {
                                    void handleContinueCheckpoint(cpId, 'handoff');
                                  } else {
                                    p.onResumeWorkspace?.(ws);
                                  }
                                }}
                                title={simple([ws.title, desc, ws.summary])}
                              >
                                <span className="wb-micro">
                                  <Monitor />
                                </span>
                                <span className="wb-text">
                                  <strong>{ws.title || ws.repoName || '工作区会话'}</strong>
                                  <small>{desc || ws.summary || '已同步跨设备上下文'}</small>
                                </span>
                                <span className="wb-phase">
                                  {cpId
                                    ? cpBusyId === cpId
                                      ? '恢复中…'
                                      : '接着做'
                                    : isSelf
                                      ? '本机草稿（仅自己）'
                                      : '恢复草稿'}
                                </span>
                                <ChevronRight size={16} />
                              </button>
                            );
                          })}
                        </ShowRows>
                      </div>
                    ) : (
                      <div className="wb-tools">
                        <small>保存后的跨机草稿仅自己可见，不会自动分享给同事；如需交接请使用「交给同事」。</small>
                      </div>
                    )}
                  </Section>
                )}
                {offline && !pending && !b.hasTasks && (
                  <Section title="继续协作">
                    <div className="wb-sheet">
                      <button className="wb-row" onClick={() => action('collaboration')}>
                        <span className="wb-tile">
                          <UsersRound />
                        </span>
                        <span className="wb-text">
                          <strong>在网页查看最新进度</strong>
                          <small>本机恢复连接后会自动同步。</small>
                        </span>
                        <ArrowUpRight />
                      </button>
                    </div>
                  </Section>
                )}
              </>
            )}
          </div>
        </div>
      </main>
      {handoffTarget && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label="交给同事"
          data-testid="desk-handoff-modal"
          style={{
            position: 'fixed',
            inset: 0,
            zIndex: 80,
            background: 'rgba(15, 23, 42, 0.45)',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            padding: '16px',
          }}
          onClick={() => !handoffSubmitting && setHandoffTarget(null)}
        >
          <form
            onSubmit={(e) => void submitHandoff(e)}
            onClick={(e) => e.stopPropagation()}
            style={{
              width: '100%',
              maxWidth: '460px',
              borderRadius: '14px',
              border: '1px solid var(--hair)',
              background: 'var(--paper, var(--card))',
              color: 'var(--copy)',
              padding: '20px',
              boxShadow: '0 20px 50px rgba(0, 0, 0, 0.25)',
              display: 'flex',
              flexDirection: 'column',
              gap: '12px',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '8px' }}>
              <strong style={{ fontSize: '15px' }}>交给同事：{handoffTarget.title}</strong>
              <button
                type="button"
                className="wb-icon"
                aria-label="关闭"
                onClick={() => setHandoffTarget(null)}
              >
                <X size={16} />
              </button>
            </div>
            {handoffLink ? (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '10px', fontSize: '13px' }}>
                <div>已打包当前工作区快照并生成交接链接，发给同事即可一键恢复到相同代码版本：</div>
                <code
                  style={{
                    display: 'block',
                    padding: '8px 10px',
                    borderRadius: '8px',
                    border: '1px solid var(--hair)',
                    background: 'var(--chip)',
                    wordBreak: 'break-all',
                    fontSize: '12px',
                  }}
                >
                  {handoffLink}
                </code>
                <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '8px' }}>
                  <button type="button" className="wb-cta" onClick={() => void copyHandoffLink()}>
                    {handoffCopied ? '已复制' : '复制交接链接'}
                  </button>
                  <button type="button" className="wb-cta primary" onClick={() => setHandoffTarget(null)}>
                    完成
                  </button>
                </div>
              </div>
            ) : (
              <>
                <label style={{ display: 'flex', flexDirection: 'column', gap: '4px', fontSize: '12.5px' }}>
                  <span>当前目标 *</span>
                  <input
                    type="text"
                    required
                    value={handoffGoal}
                    onChange={(e) => setHandoffGoal(e.target.value)}
                    placeholder="例如：修复导出报表金额精度问题"
                    style={{ padding: '7px 10px', borderRadius: '8px', border: '1px solid var(--hair)', background: 'var(--chip)', color: 'inherit' }}
                  />
                </label>
                <label style={{ display: 'flex', flexDirection: 'column', gap: '4px', fontSize: '12.5px' }}>
                  <span>已完成内容（每行一条，选填）</span>
                  <textarea
                    rows={2}
                    value={handoffCompleted}
                    onChange={(e) => setHandoffCompleted(e.target.value)}
                    placeholder="已修改核心计算逻辑&#10;已补本地单测"
                    style={{ padding: '7px 10px', borderRadius: '8px', border: '1px solid var(--hair)', background: 'var(--chip)', color: 'inherit' }}
                  />
                </label>
                <label style={{ display: 'flex', flexDirection: 'column', gap: '4px', fontSize: '12.5px' }}>
                  <span>接下来待做（每行一条，选填）</span>
                  <textarea
                    rows={2}
                    value={handoffRemaining}
                    onChange={(e) => setHandoffRemaining(e.target.value)}
                    placeholder="补充边界用例&#10;在预览环境复核"
                    style={{ padding: '7px 10px', borderRadius: '8px', border: '1px solid var(--hair)', background: 'var(--chip)', color: 'inherit' }}
                  />
                </label>
                <div style={{ display: 'flex', gap: '10px', fontSize: '12.5px' }}>
                  <label style={{ display: 'flex', flexDirection: 'column', gap: '4px', flex: 1 }}>
                    <span>协作方式</span>
                    <select
                      value={handoffMode}
                      onChange={(e) => setHandoffMode(e.target.value as 'handoff' | 'co_work')}
                      style={{ padding: '7px 10px', borderRadius: '8px', border: '1px solid var(--hair)', background: 'var(--chip)', color: 'inherit' }}
                    >
                      <option value="handoff">交给同事接着做</option>
                      <option value="co_work">拉同事一起做</option>
                    </select>
                  </label>
                  <label style={{ display: 'flex', flexDirection: 'column', gap: '4px', flex: 1 }}>
                    <span>指定同事（选填）</span>
                    <select
                      value={handoffAssigneeId}
                      onChange={(e) => setHandoffAssigneeId(Number(e.target.value) || 0)}
                      disabled={handoffMembersLoading}
                      style={{ padding: '7px 10px', borderRadius: '8px', border: '1px solid var(--hair)', background: 'var(--chip)', color: 'inherit' }}
                    >
                      <option value={0}>
                        {handoffMembersLoading ? '正在加载项目成员…' : '不指定（仅生成交接链接）'}
                      </option>
                      {handoffMembers.map((m) => (
                        <option key={m.userId} value={m.userId}>
                          {m.label}
                        </option>
                      ))}
                    </select>
                  </label>
                </div>
                {handoffError && (
                  <div style={{ fontSize: '12px', color: 'var(--destructive, #dc2626)' }}>{handoffError}</div>
                )}
                <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '8px', marginTop: '4px' }}>
                  <button type="button" className="wb-cta" onClick={() => setHandoffTarget(null)} disabled={handoffSubmitting}>
                    取消
                  </button>
                  <button type="submit" className="wb-cta primary" disabled={handoffSubmitting || !handoffGoal.trim()}>
                    {handoffSubmitting ? '正在打包快照…' : '生成交接链接'}
                  </button>
                </div>
              </>
            )}
          </form>
        </div>
      )}
    </div>
  );
}
