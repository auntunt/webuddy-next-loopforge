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
  workItems?: WorkItem[];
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
  rationale?: string;
  evidenceQuote?: string;
  sourceTool: string;
  sourceSessionId?: string;
  sourceWorkItemId?: string;
  project?: string;
  projectId?: string;
  frequency: number;
  confidence: number;
  status: 'candidate' | 'approved' | 'published' | 'dismissed';
  sharedKbId?: string;
  ruleId?: string;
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
  visibility?: string;
  checkpointId?: string;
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

// ============================================================================
// Unified 4-Pillar ADE Domain Types (/api/v1/*)
// ============================================================================

export type WorkItemStatus =
  | 'open'
  | 'active'
  | 'awaiting_review'
  | 'awaiting_signoff'
  | 'returned'
  | 'completed'
  | 'archived';

export type DeliveryStage =
  | 'not_started'
  | 'running'
  | 'verifying'
  | 'awaiting_review'
  | 'awaiting_signoff'
  | 'returned'
  | 'signed_off'
  | 'merged'
  | 'deployed';

export interface CanvasPos {
  x: number;
  y: number;
  width?: number;
  height?: number;
  collapsed?: boolean;
}

export interface WorkItemPolicy {
  sopMode?: string; // none | attached | scheduled
  workflowId?: string;
  scheduleJobId?: string;
  scheduleCron?: string;
  scheduleEnabled?: boolean;
  sandboxId?: string;
  runnerId?: string;
  executorTool?: string;
  verifyCmd?: string;
  previewTier?: string; // auto | l1_contract | l2_preset | static
  requireHeteroAi?: boolean;
  requireHumanReview?: boolean;
  maxAttempts?: number;
  maxDurationSec?: number;
}

export interface WorkItemViewState {
  stage?: string;
  displayLabel?: string;
  tone?: 'draft' | 'active' | 'urgent' | 'done' | string;
  nextActor?: string;
  isRunning?: boolean;
  lastDispatchedAt?: string;
}

export interface WorkItem {
  id: string;
  key: string;
  projectId: string;
  repositoryId?: string;
  parentId?: string;
  title: string;
  intentMarkdown: string;
  acceptanceCriteria?: string;
  kind: 'feature' | 'bug' | 'chore' | 'sop_task' | 'question' | string;
  priority: 'low' | 'medium' | 'high' | 'urgent' | string;
  labels?: string[];
  status: WorkItemStatus | string;
  deliveryStage: DeliveryStage | string;
  viewState?: WorkItemViewState;
  backlogOrder?: number;
  baseBranch?: string;
  headCommitSha?: string;
  boundWorkspaceId?: string;
  contextVersion: number;
  decisionRevision: number;
  activeRound: number;
  activeRunId?: string;
  currentCandidateId?: string;
  assigneeUserId?: number;
  assigneeName?: string;
  reviewerUserId?: number;
  reviewerName?: string;
  signerUserId?: number;
  signerName?: string;
  policy: WorkItemPolicy;
  canvasLayout?: CanvasPos;
  createdByUserId?: number;
  createdBy: string;
  updatedBy: string;
  createdAt: string;
  updatedAt: string;
}

export interface WorkItemEntry {
  id: string;
  workItemId: string;
  candidateId?: string;
  parentEntryId?: string;
  kind: 'comment' | 'decision' | 'question' | 'audit' | 'handoff' | 'candidate' | 'review' | 'signoff' | string;
  stance?: string;
  authorUserId?: number;
  authorName: string;
  metaJson?: string;
  bodyMarkdown: string;
  createdAt: string;
  updatedAt: string;
}

export interface Candidate {
  id: string;
  workItemId: string;
  versionLabel: string;
  round: number;
  runId?: string;
  writerKind: 'human' | 'agent' | string;
  writerId: string;
  writerModel?: string;
  writerFamily?: string;
  repositoryId?: string;
  baseBranch?: string;
  baselineCommitSha?: string;
  commitSha: string;
  treeSha: string;
  artifactsDigest: string;
  keyFileDigests?: Record<string, string>;
  changedFiles?: string[];
  snapshotArchiveSha256?: string;
  contextVersion: number;
  decisionRevision: number;
  appliedRulesHash?: string;
  targetEnv: 'local_sample' | 'staging' | 'customer_intranet' | 'production' | string;
  verificationStatus: 'unverified' | 'passed' | 'failed' | 'accepted_with_exception' | string;
  evidenceSummary?: string;
  supersedesCandidateId?: string;
  supersededById?: string;
  invalidationReason?: string;
  createdAt: string;
}

export interface WorkItemReview {
  id: string;
  workItemId: string;
  candidateId: string;
  treeSha: string;
  requestId: string;
  reviewKind: 'formal_human' | 'automated_ai' | string;
  decision: 'approved' | 'returned' | string;
  reviewerUserId?: number;
  reviewerId: string;
  reviewerName?: string;
  reviewerFamily?: string;
  writerId?: string;
  contextVersion: number;
  decisionRevision: number;
  artifactsDigest?: string;
  appliedRulesHash?: string;
  challengeNonce?: string;
  valid: boolean;
  invalidReason?: string;
  note?: string;
  codeReviewId?: string;
  createdAt: string;
}

export interface WorkItemSignoff {
  id: string;
  workItemId: string;
  candidateId: string;
  treeSha: string;
  requestId?: string;
  stage: 'tech_ready' | 'business_accepted' | 'returned' | string;
  env: string;
  signerUserId?: number;
  signerName?: string;
  challengeNonce?: string;
  note?: string;
  createdAt: string;
}

export interface WorkItemConfirmChallenge {
  ok?: boolean;
  nonce: string;
  workItemId: string;
  candidateId: string;
  treeSha: string;
  contextVersion: number;
  decisionRevision: number;
  round: number;
  action: 'review_approve' | 'review_return' | 'signoff_accept' | 'signoff_return' | string;
  actorUserId?: number;
  expiresAt: string;
}

export interface TMHImpactStats {
  changedFiles: number;
  upstreamFiles: number;
  affectedEntrypoints: number;
  touchedTables: number;
  affectedFlows: number;
}

export interface TMHCodeMap {
  available: boolean;
  scanned?: boolean;
  files?: Array<{ path?: string; role?: string; risk?: string }>;
  flows?: Array<{ name: string; domain?: string; trigger?: string; file?: string; line?: number; tables?: string[] }>;
  statecharts?: Array<{ title?: string; domain?: string; status?: string; rule: string; where?: string }>;
  stats: TMHImpactStats;
}

export interface TMHImpactReport {
  ok?: boolean;
  candidateId: string;
  treeSha: string;
  codeMap?: TMHCodeMap;
  highRiskHits?: string[];
  blindSpots?: Array<{
    id: string;
    kind: string;
    title: string;
    file?: string;
    description: string;
    status: string;
  }>;
}

export interface TraceReplayRow {
  id: string;
  ticketNo: string;
  scene: string;
  beforeText: string;
  afterText: string;
  changed: boolean;
  summary?: string;
  pinned?: boolean;
}

export interface WorkItemROI {
  ok?: boolean;
  workItemId: string;
  key?: string;
  title?: string;
  projectId?: string;
  tokensUsed: number;
  costUsd: number;
  costCny?: number;
  executionMinutes: number;
  estimatedManualHoursSaved: number;
  blockingDefectsCaught: number;
  blindSpotsAcknowledged: number;
  newGuardrailsPinned?: number;
  autoTestPassed?: number;
  autoTestHealed?: number;
  deliveryMode?: string;
  deliveredPr?: string;
  roiMultiple?: number;
  generatedAt?: string;
}

export interface FormalReviewSummary {
  required: boolean;
  status: 'pending' | 'approved' | 'returned' | 'invalidated' | string;
  valid: boolean;
  invalidReason?: string;
  candidateId?: string;
  treeSha?: string;
  reviewerUserId?: number;
  reviewerName?: string;
  review?: WorkItemReview;
}

export interface WorkItemDeliverySheet {
  workItem: WorkItem;
  currentCandidate?: Candidate;
  candidates: Candidate[];
  entries?: WorkItemEntry[];
  subtasks?: WorkItem[];
  reviews?: WorkItemReview[];
  signoffs?: WorkItemSignoff[];
  formalReview?: FormalReviewSummary;
  formalReviewHistory?: WorkItemReview[];
  tmhImpact?: TMHCodeMap;
  highRiskHits?: string[];
  blindSpots?: Array<{ id: string; kind: string; title: string; file?: string; description: string; status: string }>;
  traceReplayRows?: TraceReplayRow[];
  roi?: WorkItemROI;
  nextGap: string;
  allowedActions?: string[];
}

export interface WorkItemDetail {
  ok?: boolean;
  workItem: WorkItem;
  subtasks?: WorkItem[];
  entries: WorkItemEntry[];
  candidates: Candidate[];
  reviews: WorkItemReview[];
  signoffs: WorkItemSignoff[];
  deliverySheet?: WorkItemDeliverySheet;
}

export interface WorkItemSmartEntryResult {
  ok: boolean;
  workItem: WorkItem;
  subtasks?: WorkItem[];
  run?: { id: string; status: string };
}

export interface ADEPreviewContract {
  id: string;
  repositoryId: string;
  previewKind: string;
  devCommand?: string;
  port?: number;
  healthPath?: string;
  envSchema?: Array<{ key: string; required?: boolean; description?: string }>;
  verified?: boolean;
  updatedAt?: string;
}

export interface TasteReport {
  generatedAt: string;
  projectId?: string;
  overallScore: number;
  dimensions: DimensionCoverage[];
  atoms: TasteAtom[];
  nodes?: Array<{ id: string; label: string; kind: string; saturation?: number; status?: string }>;
  edges?: Array<{ from: string; to: string; kind?: string }>;
  blindSpotAdvice: string[];
}
