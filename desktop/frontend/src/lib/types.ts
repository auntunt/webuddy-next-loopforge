export interface ConfigView {
  serverUrl: string;
  apiToken?: string;
  worktreeRoot: string;
  repoCacheRoot?: string;
  repoPaths?: Record<string, string>;
  defaultTui?: string;
  defaultDesktop?: string;
  listenAddr: string;
  tmhRoot?: string;
  runner?: {
    enabled: boolean;
    bootstrapToken?: string;
    name?: string;
    concurrency?: number;
  };
}

export interface ToolInfo {
  id: string;
  name: string;
  kind: 'tui' | 'desktop' | 'terminal';
  available: boolean;
  path?: string;
  hint?: string;
}

export interface WorktreeStatus {
  id: string;
  localOnly?: boolean;
  projectId?: string;
  ticketId?: string;
  reviewId?: string;
  title: string;
  repoPath: string;
  path: string;
  branch: string;
  baseBranch?: string;
  handoffPath?: string;
  exists: boolean;
  currentBranch?: string;
  dirtyCount: number;
  changedFiles?: string[];
  lastCommit?: string;
  sessionState: 'working' | 'needs_input' | 'ready' | 'idle';
  activeSessions: number;
}

export interface PTYSessionSummary {
  id: string;
  worktreeId?: string;
  worktreePath: string;
  toolId: string;
  command: string;
  state: 'working' | 'needs_input' | 'exited';
  startedAt: string;
  lastOutputAt?: string;
  exitCode?: number;
}

export interface RunnerStatus {
  running: boolean;
  serverUrl?: string;
  concurrency?: number;
  version?: string;
  lastError?: string;
}

export interface StateResponse {
  config: ConfigView;
  tokenConfigured: boolean;
  tools: ToolInfo[];
  worktrees: WorktreeStatus[];
  sessions: PTYSessionSummary[];
  runner: RunnerStatus;
  protocolInstalled: boolean;
  tmhAvailable: boolean;
}

export interface RemoteSnapshot {
  projects?: Array<{ id: string; key: string; name: string }>;
  repositories?: Array<{ id: string; projectId?: string; name?: string; cloneUrl?: string }>;
  warnings?: string[];
  failedSections?: string[];
  serverUrl: string;
  reachable: boolean;
  authOk: boolean;
  user?: {
    id: number;
    loginName: string;
    isGuest?: boolean;
    chineseName?: string;
    feishuOpenId?: string;
    feishuUnionId?: string;
    feishuUserId?: string;
  };
  issues: Array<{
    id: string;
    projectId: string;
    number: number;
    title: string;
    status: string;
    priority: string;
    repositoryId?: string;
    repositoryIds?: string[];
    collabTopicId?: string;
    collabSummary?: {
      state?: string;
      stateLabel?: string;
      headline?: string;
      primaryAction?: string;
      nextActor?: string;
      nextActorUserId?: number;
      forMe?: boolean;
      signerName?: string;
      reviewerName?: string;
    };
  }>;
  reviews: Array<{
    id: string;
    projectId: string;
    issueId?: string;
    title: string;
    status: string;
    verdict?: string;
    riskTier?: string;
    repoPath?: string;
  }>;
  runs: Array<{
    id: string;
    projectId?: string;
    issueId?: string;
    status: string;
    title?: string;
    branch?: string;
  }>;
}

export interface ContextSnippet {
  id: string;
  source: 'taste' | 'shared_kb' | 'project_kb' | 'rule' | 'git_kb';
  category?: string;
  title: string;
  summary?: string;
  content: string;
  tags?: string[];
  version?: number;
  contentSha256?: string;
  scope?: string;
  sourceProjectId?: string;
  approvalStatus?: string;
  executable?: boolean;
}

export interface ContextRevisedItem {
  key: string;
  source?: string;
  id?: string;
  title?: string;
  previousTitle?: string;
  previousSummary?: string;
  previousContent?: string;
  previousVersion?: number;
  previousSha256?: string;
  currentVersion?: number;
  currentSha256?: string;
}

export interface ContextStaleStatus {
  hasStale: boolean;
  staleCount: number;
  staleKeys: string[];
  status?: 'none' | 'manual_only' | 'empty' | 'fresh' | 'stale' | 'unreachable' | 'unverified' | string;
  safeToAutoReference?: boolean;
  hasManagedFile?: boolean;
  hasWrittenHistory?: boolean;
  writtenKeys?: string[];
  missingKeys?: string[];
  missingCount?: number;
  revisedKeys?: string[];
  revisedCount?: number;
  revisedItems?: ContextRevisedItem[];
  unreachableKeys?: string[];
  unreachableCount?: number;
  unverifiedLegacy?: boolean;
  activeWrittenCount?: number;
}

export interface MaterializeResult {
  contextFilePath: string;
  snippetCount: number;
  requestedCount?: number;
  omittedCount?: number;
  charCount: number;
  estimatedTokens: number;
  mcpBaselineTokens: number;
  preservedManual?: boolean;
  backupPath?: string;
  cleared?: boolean;
  noManagedBlock?: boolean;
  fileModified?: boolean;
  updatedAt?: string;
  injectedSessionId?: string;
  injectPrompt?: string;
}

export interface RiskCheckResult {
  engine: string;
  tier: string;
  changedFiles?: string[];
  reasons?: string[];
  summary: string;
}

export interface TasteAtom {
  id: string;
  dimension: string;
  title: string;
  rule: string;
  evidenceQuote?: string;
  sourceTool: string;
  sourceSessionId?: string;
  project?: string;
  frequency: number;
  confidence: number;
  status: 'candidate' | 'approved' | 'published' | 'dismissed';
  sharedKbId?: string;
  updatedAt?: string;
}

export interface DimensionCoverage {
  id: string;
  label: string;
  description: string;
  distilledCount: number;
  candidateCount: number;
  remoteKbCount: number;
  saturation: number;
  status: 'distilled' | 'partial' | 'blindspot';
}

export interface DistillationReport {
  generatedAt: string;
  overallScore: number;
  sessionCounts: Record<string, number>;
  totalMessages: number;
  dimensions: DimensionCoverage[];
  atoms: TasteAtom[];
  blindSpotAdvice: string[];
}

export interface BridgeStatus {
  bridgeUrl: string;
  platform?: string;
  ownsDaemon: boolean;
  canStopDaemon: boolean;
  daemonMode: 'owned' | 'reused' | 'disconnected';
  activeLoops: number;
  waitingLoops: number;
  needsSyncPoll: boolean;
  pendingSyncCount: number;
  healthReachable: boolean;
  reason?: string;
}

export interface BackendHealth {
  reachable: boolean;
  lastCheckedAt?: string;
  lastReachableAt?: string;
  reason?: string;
}

export interface QuitResult {
  willQuit: boolean;
  canStopDaemon: boolean;
  daemonStopped: boolean;
  status: 'stopped_daemon' | 'window_only_reused' | 'cannot_stop_reused' | 'window_only' | 'stop_failed';
  message: string;
}

export interface WorkspaceSessionTurn {
  role: 'user' | 'assistant' | 'system';
  text: string;
  timestamp?: string;
}

export interface WorkspaceSessionSync {
  id: string;
  ownerUserId?: number;
  ownerName?: string;
  projectId?: string;
  projectName?: string;
  repositoryId?: string;
  repoName?: string;
  repoUrl?: string;
  topicId?: string;
  issueId?: string;
  issueKey?: string;
  deviceId: string;
  deviceName?: string;
  deviceOs?: string;
  worktreeId?: string;
  worktreePath?: string;
  branch?: string;
  headSha?: string;
  dirty?: boolean;
  dirtySummary?: string;
  modifiedFiles?: string[];
  toolId?: string;
  externalSessionId?: string;
  title?: string;
  summary?: string;
  recentTurns?: WorkspaceSessionTurn[];
  handoffMarkdown?: string;
  keyWork?: boolean;
  status?: string;
  syncedAt?: string;
  updatedAt?: string;
}

export interface LoopReplyReceipt {
  topicId: string;
  round: number;
  questionId: string;
  savedAt?: string;
}

export interface PendingCollabLoop {
  id: string;
  topicId: string;
  topicTitle?: string;
  projectId?: string;
  projectName?: string;
  status: string;
  round: number;
  questionId?: string;
  humanQuestion?: string;
  assignee?: string;
  assigneeUserId?: number;
  forMe?: boolean;
  stateVersion?: number;
  guardToken?: string;
  replyReceipt?: LoopReplyReceipt | null;
  updatedAt: string;
}

export interface CancelLoopGuard {
  expectedGuard?: string;
  expectedStateVersion?: number;
  expectedLoopId?: string;
  expectedRound?: number;
  expectedStatus?: string;
  expectedQuestionId?: string;
}

export interface CancelLoopResult {
  ok: boolean;
  outcome: 'cancelled' | 'guard_required' | 'not_found' | 'already_done' | 'already_cancelled' | 'already_terminal' | 'stale_state' | 'failed';
  code?: string;
  error?: string;
  loop?: PendingCollabLoop;
}
