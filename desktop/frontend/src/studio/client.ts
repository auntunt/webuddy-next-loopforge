import type { CancelLoopGuard, CancelLoopResult } from '../lib/types';

export interface CompanionStudioConfig {
  webuddyServerUrl: string;
  companionUrl: string;
}

export interface WorktreeStatus {
  id: string;
  localOnly?: boolean;
  projectId?: string;
  repoId?: string;
  ticketId?: string;
  title: string;
  repoPath: string;
  path: string;
  branch: string;
  currentBranch?: string;
  baseBranch?: string;
  dirtyCount: number;
  sessionState: string;
}

export interface CompanionState {
  config: {
    serverUrl: string;
    worktreeRoot: string;
    gitKbRepoUrl?: string;
    gitKbBranch?: string;
    gitKbLocalPath?: string;
    repoPaths?: Record<string, string>;
  };
  tokenConfigured: boolean;
  worktrees: WorktreeStatus[];
  runner: {
    running: boolean;
    concurrency?: number;
  };
  tmhAvailable: boolean;
}

export interface CompanionPtySession {
  id: string;
  topicId?: string;
  worktreeId?: string;
  worktreePath: string;
  toolId: string;
  command: string;
  state: 'working' | 'needs_input' | 'exited';
  startedAt: string;
  lastOutputAt?: string;
  exitCode?: number | null;
}

export interface CollabLoopState {
  id: string;
  topicId: string;
  requestId?: string;
  workspacePath: string;
  tool: string;
  threadId?: string;
  goalPrompt?: string;
  status: 'queued' | 'running' | 'verifying' | 'done' | 'waiting_human' | 'failed' | 'cancelled';
  round?: number;
  attempt: number;
  maxAttempts: number;
  stateVersion?: number;
  guardToken?: string;
  questionId?: string;
  lastEvidence?: string;
  lastError?: string;
  humanQuestion?: string;
  updatedAt?: string;
}

export interface CollabAssignedProject {
  id: string;
  name: string;
  description?: string;
  source: 'platform_project' | 'repository' | 'collab_topic';
  repoFullName?: string;
  cloneUrl?: string;
  webUrl?: string;
  provider?: string;
  defaultBranch?: string;
  localPath?: string;
  topicCount: number;
}

export interface ProjectMember {
  userId: number;
  loginName: string;
  chineseName?: string;
  displayName?: string;
  role?: string;
  canWrite?: boolean;
}

export interface RemoteSnapshot {
  serverUrl: string;
  reachable: boolean;
  authOk: boolean;
  user?: {
    id: number;
    loginName: string;
    chineseName?: string;
  };
  projects?: Array<{
    id: string;
    name: string;
    key?: string;
    repoUrl?: string;
    defaultBranch?: string;
  }>;
  repositories?: Array<{
    id: string;
    name: string;
    cloneUrl?: string;
    projectId?: string;
  }>;
  issues: Array<{
    id: string;
    projectId: string;
    number: number;
    title: string;
    status: string;
    priority: string;
    collabTopicId?: string;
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
  source: 'git_kb' | 'taste' | 'shared_kb' | 'project_kb' | 'rule';
  category?: string;
  title: string;
  summary?: string;
  content: string;
  tags?: string[];
  version?: number;
  contentSha256?: string;
  scope?: string;
  approvalStatus?: string;
  executable?: boolean;
}

export interface MaterializeResult {
  contextFilePath: string;
  snippetCount: number;
  estimatedTokens: number;
  mcpBaselineTokens: number;
}

export interface RiskCheckResult {
  engine: string;
  tier: string;
  summary: string;
}

export interface CollabTopicEnvBlock {
  eventId?: string;
  runId?: string;
  round?: number;
  attempt?: number;
  reason: string;
  errorClass?: string;
  summary: string;
  diagnostic?: string;
  deviceId?: string;
  deviceName?: string;
  tool?: string;
  ownerUserId?: number;
  ownerName?: string;
  status: string;
  canRecheck?: boolean;
  createdAt?: string;
  resolvedAt?: string;
}

export interface CollabTopicWorkSummary {
  state: string;
  stateLabel?: string;
  headline?: string;
  primaryAction?: string;
  nextActor?: string;
  nextActorUserId?: number;
  assigneeUserId?: number;
  assigneeName?: string;
  reviewerUserId?: number;
  reviewerName?: string;
  signerUserId?: number;
  signerName?: string;
  forMe?: boolean;
  round?: number;
  candidateId?: string;
  versionLabel?: string;
  hasCandidate?: boolean;
  deliveryStage?: string;
  allowedActions?: string[];
  envBlock?: CollabTopicEnvBlock | null;
  progressPct?: number;
}

export interface CollabTopic {
  id: string;
  projectId?: string;
  repositoryId?: string;
  boundWorkspaceId?: string;
  slug: string;
  title: string;
  status: 'draft' | 'active' | 'resolved';
  docMarkdown: string;
  baseBranch?: string;
  headCommitSha?: string;
  docRepoPath?: string;
  metricsJson?: string;
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  sourceCount?: number;
  entryCount?: number;
  auditCount?: number;
  linkedIssueId?: string;
  assigneeUserId?: number;
  assigneeName?: string;
  reviewerUserId?: number;
  reviewerName?: string;
  signerUserId?: number;
  signerName?: string;
  executorDeviceId?: string;
  executorDeviceName?: string;
  executorTool?: string;
  activeRunId?: string;
  activeRound?: number;
  contextVersion?: number;
  acceptanceCriteria?: string;
  verifyCmd?: string;
  maxAttempts?: number;
  maxDurationSec?: number;
  deliveryStage?: string;
  hasCandidate?: boolean;
  workSummary?: CollabTopicWorkSummary | null;
  envBlock?: CollabTopicEnvBlock | null;
}

export interface CollabSource {
  id: string;
  topicId: string;
  fileName: string;
  mimeType: string;
  mediaKind?: 'image' | 'video' | 'audio' | 'pdf' | 'markdown' | 'file';
  status?: 'uploaded' | 'processing' | 'ready' | 'failed';
  derivedText?: string;
  sha256?: string;
  sizeBytes: number;
  repoRelativePath: string;
  caption?: string;
  uploadedBy?: string;
  createdAt: string;
  downloadUrl?: string;
}

export interface RstackSuggestedRule {
  gapTag: string;
  count: number;
  topicId: string;
  title: string;
  draftRule: string;
}

export interface RstackSummary {
  ok: true;
  totalRuns: number;
  firstPassCount: number;
  heterogeneousCount: number;
  interventionCount: number;
  suggestedRules: RstackSuggestedRule[];
}

export interface CollabAuditItem {
  id: string;
  text: string;
  category?: 'bug' | 'nit' | 'pre_existing';
  severity?: 'high' | 'medium' | 'low';
  filePath?: string;
  verifierStatus?: 'verified' | 'unverified';
  checked: boolean;
  dismissed: boolean;
  humanNote?: string;
}

export type CollabEntryKind =
  | 'comment'
  | 'ai_audit'
  | 'ai_session'
  | 'delivery_candidate'
  | 'acceptance_receipt'
  | 'formal_review'
  | 'fix_receipt'
  | 'debate_reply'
  | 'orchestrator_note';

export type CollabStance = 'agree' | 'disagree' | 'question' | 'proposal' | 'decision';

export interface CollabEntry {
  id: string;
  topicId: string;
  parentEntryId?: string;
  stance?: CollabStance;
  kind: CollabEntryKind;
  metaJson?: string;
  authorName: string;
  authorKind: 'human' | 'ai' | 'agent' | 'system';
  agentName?: string;
  commitSha?: string;
  summary: string;
  bodyMarkdown: string;
  sessionTranscript?: string;
  items?: CollabAuditItem[];
  droppedAt?: string;
  droppedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export type DeliveryEnv = 'local_sample' | 'staging' | 'customer_intranet' | 'production';
export type VerificationStatus = 'unverified' | 'passed' | 'failed' | 'accepted_with_exception';
export type AcceptanceStage = 'tech_ready' | 'business_accepted' | 'returned';

export interface BlindSpotItem {
  id: string;
  kind: string;
  title: string;
  file?: string;
  line?: number;
  anchor?: string;
  description: string;
  status: string;
  ackedBy?: string;
  ackNote?: string;
  ackAction?: string;
  verifier?: string;
  ackedAt?: string;
}

export interface DeliveryArtifact {
  path: string;
  change?: string;
  evidence?: string;
  url?: string;
  preview?: string;
  sizeBytes?: number;
}

export interface DeliveryCheck {
  name: string;
  status: string;
  detail?: string;
}

export interface CollabRuleRef {
  id: string;
  version: number;
  scope?: string;
  title: string;
  content?: string;
  acceptanceCheck?: string;
  sourceTopicId?: string;
  sourceEntryId?: string;
  approvedBy?: string;
  contentHash?: string;
}

export interface CollabRuleConflict {
  ruleAId: string;
  ruleBId?: string;
  reason: string;
}

export interface CollabLinkedIssue {
  id: string;
  key: string;
  number?: number;
  title: string;
  status: string;
  url: string;
}

export interface CollabCommand {
  id: string;
  topicId: string;
  requestId: string;
  kind: 'start' | 'continue' | 'reply' | 'cancel';
  status: 'queued' | 'claimed' | 'applied' | 'rejected' | 'superseded';
  targetDeviceId?: string;
  targetRunId?: string;
  round?: number;
  targetRound?: number;
  questionId?: string;
  candidateId?: string;
  payloadMarkdown?: string;
  metaJson?: string;
  rejectReason?: string;
  createdBy?: string;
  createdAt?: string;
  appliedAt?: string;
}

export interface CollabBlockingQuestion {
  eventId?: string;
  questionId: string;
  runId?: string;
  leaseId?: string;
  round?: number;
  contextVersion?: number;
  decisionRevision?: number;
  hasDecisionRevision?: boolean;
  reason?: string;
  workspaceDigest?: string;
  businessTreeSha?: string;
  changedFiles?: string[];
  prompt: string;
  options?: string[];
  impact?: string;
  assignee?: string;
  assigneeUserId?: number;
  forMe?: boolean;
  status?: 'open' | 'replied' | 'resolved' | 'closed' | 'superseded';
  reply?: string;
  repliedBy?: string;
  repliedAt?: string;
  commandId?: string;
  appliedAt?: string;
}

export interface CollabDispatchRunSummary {
  id: string;
  instanceId?: string;
  leaseId?: string;
  round?: number;
  attempt?: number;
  status?: string;
  verdict?: string;
  builderModel?: string;
  targetDevice?: string;
  targetDeviceName?: string;
  contextVersion?: number;
  adoptedContextVersion?: number;
  lastError?: string;
  humanQuestion?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface CollabPendingDecisionAdoption {
  decisionEntryId?: string;
  revisionNumber: number;
  summary?: string;
  message?: string;
}

export interface CollabFormalReviewSummary {
  id?: string;
  candidateId?: string;
  versionLabel?: string;
  round?: number;
  status: 'pending' | 'approved' | 'returned' | 'invalidated' | string;
  reviewerUserId?: number;
  reviewerName?: string;
  note?: string;
  fileDigest?: string;
  valid: boolean;
  invalidReason?: string;
  reviewedAt?: string;
  required: boolean;
}

export interface DeliveryCandidate {
  id: string;
  round?: number;
  sourceKind?: string;
  evidenceComplete?: boolean;
  artifactsComplete?: boolean;
  artifactsDownloadable?: number;
  artifactsTotal?: number;
  artifactsOmittedCount?: number;
  patchDownloadUrl?: string;
  gitFetchHint?: string;
  artifacts?: DeliveryArtifact[];
  checks?: DeliveryCheck[];
  appliedRules?: CollabRuleRef[];
  versionLabel: string;
  commitOrRef: string;
  reviewId?: string;
  targetEnv: DeliveryEnv;
  requiredTargetEnv?: DeliveryEnv;
  verificationStatus: VerificationStatus;
  evidenceSummary: string;
  ownerName?: string;
  affectedItems?: string[];
  autoTestRunIds?: string[];
  supersedesCandidateId?: string;
  createdBy: string;
  createdAt: string;
  invalidatedByCandidateId?: string;
  invalidationReason?: string;
}

export interface AcceptanceReceipt {
  id: string;
  candidateId: string;
  stage: AcceptanceStage;
  actorName: string;
  env: DeliveryEnv;
  note: string;
  nextOwner?: string;
  createdAt: string;
  preservedFromSuperseded?: boolean;
}

export interface DeliveryTopicSummary {
  id: string;
  projectId: string;
  repositoryId?: string;
  title: string;
  status: string;
  baseBranch?: string;
  headCommitSha?: string;
  assigneeUserId?: number;
  assigneeName?: string;
  reviewerUserId?: number;
  reviewerName?: string;
  signerUserId?: number;
  signerName?: string;
  createdBy?: string;
  updatedBy?: string;
  updatedAt: string;
}

export interface DeliveryDecisionRevision {
  revisionNumber: number;
  decisionEntryId?: string;
  summary?: string;
  authorName?: string;
  decidedAt?: string;
  openDisagreements: number;
  consensusState: 'discussing' | 'disputed' | 'decided' | 'resolved';
}

export interface ReverifyItem {
  item: string;
  previousCandidateId: string;
  previousVersionLabel: string;
  previousStatus: string;
  previousEnv: string;
  reason: string;
  resolved: boolean;
}

export interface DeliveryCodeReviewSummary {
  reviewId: string;
  found: boolean;
  title?: string;
  verdict?: string;
  riskTier?: string;
  headCommit?: string;
  round?: number;
  businessSignoffStatus?: string;
  blindSpotTotal: number;
  blindSpotUnacknowledged: number;
  blindSpotManualVerified: number;
  blindSpotSpotChecked: number;
  spotCheckOnly: boolean;
  endorsement?: string;
  warning?: string;
  blindSpots?: BlindSpotItem[];
}

export interface DeliveryAutoTestSummary {
  id: string;
  candidateId: string;
  caseId: string;
  caseTitle?: string;
  status: string;
  mode?: string;
  reviewId?: string;
  commitSha?: string;
  durationMs?: number;
  finishedAt?: string;
}

export interface DeliveryCandidateView extends DeliveryCandidate {
  isCurrent: boolean;
  stale: boolean;
  needsReverify: boolean;
  reverifyReason?: string;
  reverifyItems?: ReverifyItem[];
  latestStage?: AcceptanceStage;
  receipts: AcceptanceReceipt[];
  codeReview?: DeliveryCodeReviewSummary;
  autoTestRuns: DeliveryAutoTestSummary[];
}

export interface UnifiedDeliverySheet {
  topic: DeliveryTopicSummary;
  decisionRevision: DeliveryDecisionRevision;
  deliveryStage:
    | 'not_started'
    | 'in_verification'
    | 'awaiting_target_env'
    | 'needs_reverify'
    | 'returned'
    | 'tech_ready'
    | 'business_accepted';
  currentCandidateId?: string;
  currentCandidate?: DeliveryCandidateView;
  candidates: DeliveryCandidateView[];
  acceptanceReceipts: AcceptanceReceipt[];
  linkedCodeReview?: DeliveryCodeReviewSummary;
  linkedAutoTestRuns: DeliveryAutoTestSummary[];
  formalReview?: CollabFormalReviewSummary | null;
  viewerUserId?: number;
  viewerName?: string;
  nextOwner?: string;
  nextGap: string;
  generatedAt: string;
}

export interface DeliveryCandidateInput {
  versionLabel?: string;
  commitOrRef: string;
  reviewId?: string;
  targetEnv: DeliveryEnv;
  requiredTargetEnv?: DeliveryEnv;
  verificationStatus?: VerificationStatus;
  evidenceSummary?: string;
  ownerName?: string;
  affectedItems?: string[];
  autoTestRunIds?: string[];
  invalidationReason?: string;
  createdBy?: string;
  supersedePrevious?: boolean;
}

export interface DeliveryAcceptanceInput {
  candidateId: string;
  stage: AcceptanceStage;
  actorName?: string;
  env?: DeliveryEnv;
  note?: string;
  nextOwner?: string;
}

export interface WorkRequestInput {
  requestId?: string;
  projectId: string;
  repositoryId?: string;
  baseBranch?: string;
  title: string;
  description?: string;
  acceptanceCriteria?: string;
  assigneeUserId?: number;
  reviewerUserId?: number;
  signerUserId?: number;
  requestedTool?: string;
  toolExplicit?: boolean;
  openToTeam?: boolean;
}

export interface FormalReviewInput {
  requestId?: string;
  candidateId: string;
  decision: 'approved';
  note?: string;
  expectedContextVersion?: number;
  expectedDecisionRevision?: number;
  expectedRound?: number;
}

export interface CollabTopicDetail {
  loop?: CollabLoopState | null;
  deliverySheet?: UnifiedDeliverySheet | null;
  deliveryError?: string;
  linkedIssue?: CollabLinkedIssue | null;
  commands?: CollabCommand[];
  questions?: CollabBlockingQuestion[];
  rules?: CollabRuleRef[];
  ruleConflicts?: CollabRuleConflict[];
  latestRun?: CollabDispatchRunSummary | null;
  formalReview?: CollabFormalReviewSummary | null;
  takeoverRequest?: {
    id?: string;
    status?: 'open' | 'accepted' | 'cancelled' | string;
    assigneeUserId?: number;
    assigneeName?: string;
    acceptedBy?: string;
    acceptedByUserId?: number;
    acceptedDeviceId?: string;
    requestedTool?: string;
    toolExplicit?: boolean;
  } | null;
  workSummary?: {
    review?: CollabFormalReviewSummary | null;
    formalReview?: CollabFormalReviewSummary | null;
    state?: string;
    stateLabel?: string;
    headline?: string;
    primaryAction?: string;
    nextActor?: string;
    nextActorUserId?: number;
    assigneeUserId?: number;
    assigneeName?: string;
    reviewerUserId?: number;
    reviewerName?: string;
    signerUserId?: number;
    signerName?: string;
    forMe?: boolean;
    allowedActions?: string[];
    envBlock?: CollabTopicEnvBlock | null;
    versionLabel?: string;
    lateFeedbackCount?: number;
    round?: number;
    contextVersion?: number;
    decisionRevision?: number;
  } | null;
  envBlock?: CollabTopicEnvBlock | null;
  notificationConfigured?: boolean;
  pendingDecisionAdoption?: CollabPendingDecisionAdoption | null;
  topic: CollabTopic;
  sources: CollabSource[];
  entries: CollabEntry[];
}

export interface CollabKBSearchItem {
  id: string;
  title: string;
  kind: 'human_doc' | 'team_rule' | 'code_ref' | 'topic_doc' | 'topic_draft';
  audience: 'human' | 'both' | 'agent';
  source: string;
  path: string;
  snippet: string;
  reason: string;
  updatedAt?: string;
}

export interface CollabDevices {
  ok: boolean;
  columns: Array<{ id: string; label: string; external: boolean }>;
  devices: Array<{
    id: string;
    name: string;
    os: string;
    arch: string;
    status: 'online' | 'offline' | 'busy';
    role: 'hub' | 'runner' | 'companion';
    runtimes?: string[];
    lastSeenAt?: string;
    cells: Record<string, { state: 'allowed' | 'conditional' | 'denied' | 'unknown'; explanation: string }>;
  }>;
  updatedAt: string;
}

export interface CollabDropResult {
  topicId: string;
  topicSlug: string;
  entryId?: string;
  workspacePath: string;
  dropFilePath: string;
  docFilePath?: string;
  syncedSources: string[];
  promptText: string;
  workspaceHeadSha?: string;
  headMatches?: boolean;
}

export interface GitKBSyncResult {
  repoUrl: string;
  branch: string;
  localPath: string;
  snippetCount: number;
  headSha: string;
  syncedAt: string;
  snippets: ContextSnippet[];
}

export interface GitKBPublishResult {
  filePath: string;
  relativePath: string;
  branch: string;
  commitSha: string;
  pushed: boolean;
  projectId?: string;
  scope?: 'project' | 'org';
}

export type CompanionToolInfo = {
  id: string;
  name: string;
  kind: string;
  available: boolean;
  path?: string;
  hint?: string;
  activeModel?: string;
  proxied?: boolean;
};

export class CompanionHttpError extends Error {
  readonly status: number;
  readonly code?: string;
  readonly routeMissing: boolean;

  constructor(opts: { status: number; code?: string; message: string; routeMissing: boolean }) {
    super(opts.message);
    this.name = 'CompanionHttpError';
    this.status = opts.status;
    this.code = opts.code;
    this.routeMissing = opts.routeMissing;
  }
}

export function isCompanionHttpError(err: unknown): err is CompanionHttpError {
  return err instanceof CompanionHttpError;
}

async function req<T>(baseUrl: string, path: string, opts: RequestInit = {}): Promise<T> {
  const res = await fetch(baseUrl.replace(/\/$/, '') + path, {
    headers: { 'Content-Type': 'application/json', ...opts.headers },
    ...opts,
  });
  const data = (await res.json().catch(() => ({}))) as T & {
    error?: string;
    code?: string;
    ok?: boolean;
  };
  if (!res.ok || data.ok === false) {
    throw new CompanionHttpError({
      status: res.status,
      ...(data.code ? { code: data.code } : {}),
      message: data.error || `HTTP ${res.status}`,
      routeMissing: (res.status === 404 || res.status === 405) && !data.error,
    });
  }
  return data;
}

export function buildCancelLoopGuardFromState(loop: CollabLoopState | null | undefined): CancelLoopGuard {
  if (!loop) return {};
  return {
    ...(loop.guardToken ? { expectedGuard: loop.guardToken } : {}),
    ...(typeof loop.stateVersion === 'number' ? { expectedStateVersion: loop.stateVersion } : {}),
    ...(loop.id ? { expectedLoopId: loop.id } : {}),
    ...(typeof loop.round === 'number' && loop.round > 0 ? { expectedRound: loop.round } : {}),
    ...(loop.status ? { expectedStatus: loop.status } : {}),
    ...(loop.questionId ? { expectedQuestionId: loop.questionId } : {}),
  };
}

export const webuddyCompanionApi = {
  fetchHealth: (base: string) =>
    req<{ ok?: boolean; deviceId?: string; deviceName?: string }>(base, '/api/health'),
  fetchLocalTools: (base: string) =>
    req<{ ok: boolean; tools: CompanionToolInfo[] }>(base, '/api/tools'),
  astraReview: (
    base: string,
    topicId: string,
    body: {
      worktreeId?: string;
      workspacePath?: string;
      baseBranch?: string;
      commit?: string;
      uncommitted?: boolean;
      prompt?: string;
    },
  ) =>
    req<{ ok: boolean; reviewMarkdown: string; mode: string; entry?: CollabEntry }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/astra-review`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  fetchCollabDevices: (base: string) => req<CollabDevices>(base, '/api/collab/devices'),
  fetchProjectMembers: (base: string, projectId: string) =>
    req<{ ok?: boolean; members?: ProjectMember[]; items?: ProjectMember[] }>(
      base,
      `/api/collab/projects/${encodeURIComponent(projectId)}/members`,
    ),
  createWorkRequest: (base: string, body: WorkRequestInput) =>
    req<{
      ok?: boolean;
      topic?: CollabTopic;
      workSummary?: { topicId?: string };
      replayed?: boolean;
    }>(base, '/api/collab/work-requests', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  recordFormalReview: (base: string, topicId: string, body: FormalReviewInput) =>
    req<{
      ok?: boolean;
      review?: CollabFormalReviewSummary;
      formalReview?: CollabFormalReviewSummary;
      replayed?: boolean;
    }>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/reviews`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  requestTakeover: (base: string, topicId: string, body: { requestId?: string; targetUserId?: number; note?: string }) =>
    req<{ ok?: boolean }>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/request-takeover`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  acceptTakeover: (
    base: string,
    topicId: string,
    body: {
      requestId?: string;
      deviceId?: string;
      boundWorkspaceId?: string;
      repositoryId?: string;
      baseBranch?: string;
      tool?: 'codex' | 'claude';
      note?: string;
      expectedUpdatedAt?: string;
      expectedContextVersion?: number;
      confirmToolSwitch?: boolean;
    },
  ) =>
    req<{
      ok?: boolean;
      replay?: boolean;
      topic?: CollabTopic;
      run?: CollabDispatchRunSummary;
      command?: CollabCommand;
      deviceOnline?: boolean;
      targetDeviceId?: string;
      targetDeviceName?: string;
    }>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/accept-takeover`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  searchCollabKB: (
    base: string,
    body: { query: string; projectId?: string; repoPath?: string; limit?: number },
  ) =>
    req<{ ok: boolean; query: string; items: CollabKBSearchItem[]; totalIndexed: number }>(
      base,
      '/api/collab/kb/search',
      { method: 'POST', body: JSON.stringify(body) },
    ),
  fetchCollabDocument: (base: string, input: { source: string; path: string; projectId?: string }) =>
    req<{ ok: boolean; source: string; path: string; title: string; content: string }>(
      base,
      `/api/collab/kb/document?${new URLSearchParams(input)}`,
    ),
  fetchCollabTopics: (base: string, projectId?: string) =>
    req<{ ok: true; topics: CollabTopic[] }>(
      base,
      '/api/collab/topics' + (projectId ? '?projectId=' + encodeURIComponent(projectId) : ''),
    ),
  fetchDeliverySheet: (base: string, topicId: string) =>
    req<UnifiedDeliverySheet>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/delivery-sheet`),
  createDeliveryCandidate: (base: string, topicId: string, payload: DeliveryCandidateInput) =>
    req<DeliveryCandidate>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/candidates`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  submitDeliveryAcceptance: (base: string, topicId: string, payload: DeliveryAcceptanceInput) =>
    req<AcceptanceReceipt>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/accept`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  fetchCollabTopic: (base: string, topicId: string) =>
    req<{ ok: true } & CollabTopicDetail>(base, '/api/collab/topics/' + encodeURIComponent(topicId)),
  createCollabTopic: (
    base: string,
    body: {
      title: string;
      status?: string;
      docMarkdown?: string;
      projectId?: string;
      repositoryId?: string;
      baseBranch?: string;
      metricsJson?: string;
    },
  ) =>
    req<{ ok: true; topic: CollabTopic }>(base, '/api/collab/topics', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateCollabTopic: (
    base: string,
    topicId: string,
    body: {
      title?: string;
      status?: string;
      docMarkdown?: string;
      baseBranch?: string;
      headCommitSha?: string;
      metricsJson?: string;
      expectedUpdatedAt?: string;
    },
  ) =>
    req<{ ok: true; topic: CollabTopic }>(base, '/api/collab/topics/' + encodeURIComponent(topicId), {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteCollabTopic: (base: string, topicId: string) =>
    req<{ ok: true }>(base, '/api/collab/topics/' + encodeURIComponent(topicId), {
      method: 'DELETE',
    }),
  uploadCollabSourceMultipart: async (
    base: string,
    topicId: string,
    file: File,
    caption = '',
  ): Promise<{ ok: true; source: CollabSource }> => {
    const form = new FormData();
    form.append('file', file, file.name);
    if (caption) form.append('caption', caption);
    const res = await fetch(
      base.replace(/\/$/, '') + '/api/collab/topics/' + encodeURIComponent(topicId) + '/sources',
      { method: 'POST', body: form },
    );
    const data = (await res.json().catch(() => ({}))) as {
      ok?: boolean;
      source?: CollabSource;
      error?: string;
    };
    if (!res.ok || !data.source) {
      throw new Error(data.error || `HTTP ${res.status}`);
    }
    return { ok: true, source: data.source };
  },
  fetchRstackSummary: (base: string, topicId = '') =>
    req<RstackSummary>(
      base,
      '/api/collab/rstack-summary' + (topicId ? '?topicId=' + encodeURIComponent(topicId) : ''),
    ),
  recordDispatchRun: (
    base: string,
    body: {
      topicId: string;
      builderModel?: string;
      reviewerModel?: string;
      verdict?: 'pending' | 'passed' | 'rework';
      gapTag?: string;
    },
  ) =>
    req<{ ok: true }>(base, '/api/collab/dispatch-runs', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  fetchArtifactPreview: (base: string, topicId: string, path: string, workspacePath?: string) => {
    const query = new URLSearchParams({ path });
    if (workspacePath) query.set('workspacePath', workspacePath);
    return req<{ content: string; truncated: boolean; path: string; name: string; size: number }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/artifact-preview?${query}`,
    );
  },
  createCollabEntry: (
    base: string,
    topicId: string,
    body: {
      kind: CollabEntryKind;
      metaJson?: string;
      authorKind?: 'human' | 'agent' | 'system';
      parentEntryId?: string;
      stance?: CollabStance;
      agentName?: string;
      commitSha?: string;
      summary?: string;
      bodyMarkdown: string;
      sessionTranscript?: string;
    },
  ) =>
    req<{ ok: true; entry: CollabEntry }>(
      base,
      '/api/collab/topics/' + encodeURIComponent(topicId) + '/entries',
      { method: 'POST', body: JSON.stringify(body) },
    ),
  orchestrateCollab: (
    base: string,
    body: {
      topicId?: string;
      command: string;
      mode?: 'synthesize' | 'resolve_debate';
      targetEntryId?: string;
    },
  ) =>
    req<{
      ok: true;
      mode: 'llm' | 'structured';
      topic: CollabTopic;
      entry: CollabEntry;
      openDebates: number;
    }>(base, '/api/collab/orchestrate', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  polishCollabPrompt: (
    base: string,
    body: {
      rawText: string;
      topicId?: string;
      targetDevice?: string;
      kbSnippets?: string[];
      totalKbCount?: number;
    },
  ) =>
    req<{
      ok: true;
      mode: 'llm' | 'structured';
      rawText: string;
      polishedPrompt: string;
      kbHits: string[];
      matchedSources?: CollabKBSearchItem[];
      totalKbCount: number;
      savedPct: number;
    }>(base, '/api/collab/polish-prompt', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  dropCollabTopic: (
    base: string,
    topicId: string,
    body: {
      workspacePath: string;
      entryId?: string;
      syncDoc?: boolean;
      syncSources?: boolean;
      expectedUpdatedAt?: string;
      expectedContextVersion?: number;
    },
  ) =>
    req<{ ok: true; result: CollabDropResult }>(
      base,
      '/api/collab/topics/' + encodeURIComponent(topicId) + '/drop',
      { method: 'POST', body: JSON.stringify(body) },
    ),
  syncGitKB: (base: string) => req<{ ok: true; result: GitKBSyncResult }>(base, '/api/kb/git/sync', { method: 'POST' }),
  publishGitKB: (
    base: string,
    body: {
      title: string;
      category?: string;
      content: string;
      summary?: string;
      tags?: string[];
      projectId?: string;
      scope?: 'project' | 'org';
      commit?: boolean;
      createBranch?: boolean;
      push?: boolean;
    },
  ) =>
    req<{ ok: true; result: GitKBPublishResult }>(base, '/api/kb/git/publish', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  fetchState: (base: string) => req<CompanionState>(base, '/api/state'),
  fetchRemote: (base: string, projectId = '') =>
    req<RemoteSnapshot>(base, '/api/remote' + (projectId ? `?projectId=${encodeURIComponent(projectId)}` : '')),
  fetchAssignedProjects: (base: string) =>
    req<{ ok: boolean; projects: CollabAssignedProject[] }>(base, '/api/collab/projects'),
  listPtySessions: (base: string, topicId = '') =>
    req<{ ok: boolean; sessions: CompanionPtySession[] }>(
      base,
      '/api/pty/sessions' + (topicId ? `?topicId=${encodeURIComponent(topicId)}` : ''),
    ),
  startPtySession: (
    base: string,
    body: {
      topicId?: string;
      worktreeId?: string;
      path?: string;
      tool?: string;
      prompt?: string;
      syncDrop?: boolean;
      approveForMe?: boolean;
      cols?: number;
      rows?: number;
    },
  ) =>
    req<{ ok: boolean; session: CompanionPtySession }>(base, '/api/pty/sessions', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  killPtySession: (base: string, sessionId: string) =>
    req<{ ok: boolean }>(base, '/api/pty/sessions/' + encodeURIComponent(sessionId), {
      method: 'DELETE',
    }),
  wakeLocalTerminal: (
    base: string,
    body: { path: string; tool?: string; prompt?: string; inTerminal?: boolean },
  ) =>
    req<{ ok: boolean; path: string; tool?: string }>(base, '/api/wake', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  getCollabLoop: (base: string, topicId: string) =>
    req<{ ok: boolean; loop: CollabLoopState | null }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/loop`,
    ),
  startCollabLoop: (
    base: string,
    topicId: string,
    body: {
      workspacePath?: string;
      worktreeId?: string;
      repositoryId?: string;
      baseBranch?: string;
      headCommitSha?: string;
      tool?: string;
      goalPrompt?: string;
      verifyCmd?: string;
      maxAttempts?: number;
      requestId?: string;
      commandId?: string;
      round?: number;
      contextVersion?: number;
      linkedIssueId?: string;
      ruleRefs?: CollabRuleRef[];
    },
  ) =>
    req<{ ok: boolean; loop: CollabLoopState }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/loop/start`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  dispatchCollabTopic: (
    base: string,
    topicId: string,
    body: {
      requestId?: string;
      tool?: string;
      deviceId?: string;
      repositoryId?: string;
      boundWorkspaceId?: string;
      baseBranch?: string;
      headCommitSha?: string;
      expectedUpdatedAt?: string;
      expectedContextVersion?: number;
      verifyCmd?: string;
      acceptanceCriteria?: string;
      blockOnRuleConflict?: boolean;
    },
  ) =>
    req<{
      ok: true;
      replay?: boolean;
      alreadyActive?: boolean;
      pendingAdoption?: boolean;
      message?: string;
      run?: CollabDispatchRunSummary;
      command?: CollabCommand;
      linkedIssue?: CollabLinkedIssue | null;
      contextVersion?: number;
      ruleRefs?: CollabRuleRef[];
      ruleConflicts?: CollabRuleConflict[];
      promptMarkdown?: string;
      targetDeviceId?: string;
      targetDeviceName?: string;
      deviceOnline?: boolean;
      notificationConfigured?: boolean;
    }>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/dispatch`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  followUpCollabTopic: (
    base: string,
    topicId: string,
    body: { feedback: string; candidateId?: string; parentEntryId?: string; requestId?: string },
  ) =>
    req<{
      ok: true;
      replay?: boolean;
      command?: CollabCommand;
      receipt?: AcceptanceReceipt | null;
      targetDeviceId?: string;
      targetDeviceName?: string;
      deviceOnline?: boolean;
      lateFeedback?: boolean;
      pendingNextRound?: boolean;
      message?: string;
      deliveryState:
        | 'waiting_device_ack'
        | 'queued_for_offline_device'
        | 'unassigned'
        | 'pending_next_round'
        | 'waiting_rule_fix';
    }>(base, `/api/collab/topics/${encodeURIComponent(topicId)}/follow-up`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  replyCollabQuestion: (
    base: string,
    topicId: string,
    questionId: string,
    body: {
      reply: string;
      requestId?: string;
      action?: 'reply' | 'confirm_review_delivery';
      round?: number;
      contextVersion?: number;
      decisionRevision?: number;
      workspaceDigest?: string;
      businessTreeSha?: string;
    },
  ) =>
    req<{
      ok: true;
      replay?: boolean;
      question: CollabBlockingQuestion;
      command?: CollabCommand;
      deviceOnline?: boolean;
      deliveryState: string;
    }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/questions/${encodeURIComponent(questionId)}/reply`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  promoteCollabTopicRule: (
    base: string,
    topicId: string,
    body: {
      sourceEntryId?: string;
      scope?: 'project' | 'org';
      title?: string;
      content?: string;
      acceptanceCheck?: string;
      approve?: boolean;
    },
  ) =>
    req<{ ok: true; item: { id: string; version: number; title: string } }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/rules/promote`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  pollCollabCommands: (base: string) =>
    req<{ ok: true; deviceId?: string; applied?: number; pendingSyncCount?: number }>(
      base,
      '/api/collab/commands/poll',
      { method: 'POST' },
    ),
  continueCollabLoop: (
    base: string,
    topicId: string,
    body: { feedback: string; candidateId?: string; requestId?: string },
  ) =>
    req<{ ok: boolean; loop: CollabLoopState }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/loop/continue`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  // Guarded cancel: always forwards CancelLoopGuard required by latest Go Companion CancelLoopGuarded.
  cancelCollabLoop: async (
    base: string,
    topicId: string,
    guard?: CancelLoopGuard,
  ): Promise<{ ok: boolean; loop: CollabLoopState | null; result?: CancelLoopResult }> => {
    let payload: CancelLoopGuard = guard ?? {};
    if (!payload.expectedGuard && payload.expectedStateVersion === undefined) {
      const fresh = await req<{ ok: boolean; loop: CollabLoopState | null }>(
        base,
        `/api/collab/topics/${encodeURIComponent(topicId)}/loop`,
      ).catch(() => ({ ok: false, loop: null }));
      payload = { ...buildCancelLoopGuardFromState(fresh.loop), ...payload };
    }
    const res = await req<CancelLoopResult & { loop?: CollabLoopState | null }>(
      base,
      `/api/collab/topics/${encodeURIComponent(topicId)}/loop/cancel`,
      { method: 'POST', body: JSON.stringify(payload) },
    );
    return { ok: res.ok, loop: (res.loop as CollabLoopState | null) ?? null, result: res };
  },
};
