import { useState, type ReactNode } from 'react';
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
  SquareTerminal,
  Sun,
  UsersRound,
  UserRound,
  WifiOff,
  X,
} from 'lucide-react';
import type { BackgroundSummary } from '../lib/backgroundState';
import { hasConfirmedReplyReceipt } from '../lib/backgroundState';
import { deriveDeskHomeSyncView, hasPartialSectionFailure } from '../lib/deskSync';
import {
  aggregateDeskCollabTopics,
  deriveDeskLocalToolsVisibility,
  partitionDeskReviews,
  resolveDeskDisplayName,
} from '../lib/deskTopics';
import { deriveConnectionStatusMatrix, type OnboardingStatus } from '../lib/onboarding';
import type { StateResponse, RemoteSnapshot, PendingCollabLoop, WorkspaceSessionSync } from '../lib/types';
import type { CollabTopic } from '../studio/client';

import './deskHome.css';

export type DeskIssue = RemoteSnapshot['issues'][number];
export type UnifiedNavSection = 'desk' | 'canvas' | 'flow' | 'collab' | 'kb';
type Topic = PendingCollabLoop;
interface HomeProps {
  state: StateResponse | null;
  remote: RemoteSnapshot | null;
  onboarding?: OnboardingStatus | null;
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
  refresh: () => void;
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
    onboardingUser: onboardingVerified ? p.onboarding?.user : null,
    remoteUser: hasTeamData ? r?.user : null,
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
  const teamMissing = !checking && !team && !unbound && (!!r || !!p.onboarding || p.stale);
  const partialDegraded = Boolean(
    hasTeamData && p.stale && r?.reachable && (hasPartialSectionFailure(r, 'issues') || !!r?.warnings?.length),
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
  const { myReviews, peerReviews } =
    hasTeamData && !offline
      ? partitionDeskReviews({
          issues: r?.issues || [],
          topics: p.collabTopics || [],
          linkedTopicIds: linked,
          currentUserId,
          currentUserName,
          currentUserLogin,
        })
      : { myReviews: [], peerReviews: [] };
  const activeCollabTopics =
    hasTeamData && !offline
      ? aggregateDeskCollabTopics({
          topics: p.collabTopics || [],
          issues: r?.issues || [],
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
    <button key={w.id} title={w.path} onClick={() => p.local(w.id)} className="wb-row wb-work">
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
      <ChevronRight size={16} />
    </button>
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
    ...myReviews.map(({ issue: i, waitLabel }) => (
      <button
        key={'r' + i.id}
        className="wb-row"
        onClick={() => p.viewResult(i)}
        title={'网页查看交付 · ' + i.title}
        data-delivery-only="1"
      >
        <span className="wb-tile done">
          <FileCheck2 />
        </span>
        <span className="wb-text">
          <strong>{i.title || '查看交付'}</strong>
          <small>{simple([project(i.projectId), waitLabel, i.number ? '#' + i.number : ''])}</small>
        </span>
        <span className={'wb-cta' + (!pinnedEnvBlocked.length && !questions.length && myReviews[0]?.issue === i ? ' primary' : '')}>
          查看交付 <ArrowUpRight />
        </span>
      </button>
    )),
  ];
  const peerReviewRows = peerReviews.map(({ issue: i, waitLabel }) => (
    <button
      key={'pr' + i.id}
      className="wb-row wb-job"
      onClick={() => p.viewResult(i)}
      title={simple([i.title, project(i.projectId), waitLabel])}
      data-delivery-only="1"
    >
      <span className="wb-micro">
        <FileCheck2 />
      </span>
      <span className="wb-text">
        <strong>{i.title || '查看交付'}</strong>
        <small>{simple([project(i.projectId), waitLabel, i.number ? '#' + i.number : ''])}</small>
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
                                t.versionLabel,
                                t.headline,
                                !t.headline && t.assigneeName ? `执行 ${t.assigneeName}` : undefined,
                                !t.headline && t.reviewerName ? `复核 ${t.reviewerName}` : undefined,
                                !t.headline && t.signerName ? `签收 ${t.signerName}` : undefined,
                                t.entryCount ? `${t.entryCount} 条讨论` : undefined,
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
                          {p.syncingWorkspaces ? '同步中…' : '同步本机'}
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
                            return (
                              <button
                                key={ws.id}
                                className="wb-row wb-job"
                                onClick={() => p.onResumeWorkspace?.(ws)}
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
                                  {isSelf ? '本机已同步' : '拉取继续'}
                                </span>
                                <ChevronRight size={16} />
                              </button>
                            );
                          })}
                        </ShowRows>
                      </div>
                    ) : (
                      <div className="wb-tools">
                        <small>点击「同步本机」可将当前 Git 分支与最近会话摘要同步到云端，在 Mac / Windows / 网页端无缝续接。</small>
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
    </div>
  );
}
