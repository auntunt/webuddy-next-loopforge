import type {
  ADEPreviewContract,
  CancelLoopGuard,
  CancelLoopResult,
  Candidate,
  CanvasPos,
  TasteAtom,
  TasteReport,
  TMHImpactReport,
  TraceReplayRow,
  WorkItem,
  WorkItemConfirmChallenge,
  WorkItemDeliverySheet,
  WorkItemDetail,
  WorkItemEntry,
  WorkItemPolicy,
  WorkItemROI,
  WorkItemSmartEntryResult,
  WorkItemViewState,
} from '../lib/types';

export type {
  ADEPreviewContract,
  Candidate,
  CanvasPos,
  TasteAtom,
  TasteReport,
  TMHImpactReport,
  TraceReplayRow,
  WorkItem,
  WorkItemConfirmChallenge,
  WorkItemDeliverySheet,
  WorkItemDetail,
  WorkItemEntry,
  WorkItemPolicy,
  WorkItemROI,
  WorkItemSmartEntryResult,
  WorkItemViewState,
};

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
  viewState?: WorkItemViewState;
  hasCandidate?: boolean;
  key?: string;
  kind?: string;
  priority?: string;
  labels?: string[];
  parentId?: string;
  intentMarkdown?: string;
  backlogOrder?: number;
  policy?: WorkItemPolicy;
  canvasLayout?: CanvasPos;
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
  treeSha?: string;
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
  challenge?: Pick<WorkItemConfirmChallenge, 'nonce' | 'treeSha' | 'contextVersion' | 'decisionRevision' | 'round'>;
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
  decision: 'approved' | 'returned';
  note?: string;
  expectedContextVersion?: number;
  expectedDecisionRevision?: number;
  expectedRound?: number;
  challenge?: Pick<WorkItemConfirmChallenge, 'nonce' | 'treeSha' | 'contextVersion' | 'decisionRevision' | 'round'>;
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
  workItem?: WorkItem;
  subtasks?: WorkItem[];
  candidates?: Candidate[];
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

function mapWorkItemStatusToTopicStatus(status?: string): 'draft' | 'active' | 'resolved' {
  switch ((status || '').toLowerCase()) {
    case 'completed':
    case 'archived':
      return 'resolved';
    case 'open':
      return 'draft';
    default:
      return 'active';
  }
}

function mapTopicStatusToWorkItemStatus(status?: string): string | undefined {
  if (!status) return undefined;
  switch (status.toLowerCase()) {
    case 'resolved':
      return 'completed';
    case 'draft':
      return 'open';
    default:
      return status;
  }
}

export function workItemToCollabTopic(wi: WorkItem): CollabTopic {
  const layoutJson = wi.canvasLayout ? JSON.stringify({ canvasPos: wi.canvasLayout }) : undefined;
  return {
    id: wi.id,
    key: wi.key,
    projectId: wi.projectId,
    slug: wi.key || wi.id,
    title: wi.title,
    status: mapWorkItemStatusToTopicStatus(wi.status),
    docMarkdown: wi.intentMarkdown || '',
    intentMarkdown: wi.intentMarkdown || '',
    acceptanceCriteria: wi.acceptanceCriteria || '',
    kind: wi.kind,
    priority: wi.priority,
    labels: wi.labels,
    parentId: wi.parentId,
    backlogOrder: wi.backlogOrder,
    repositoryId: wi.repositoryId,
    baseBranch: wi.baseBranch,
    headCommitSha: wi.headCommitSha,
    boundWorkspaceId: wi.boundWorkspaceId,
    contextVersion: wi.contextVersion,
    activeRound: wi.activeRound,
    activeRunId: wi.activeRunId,
    assigneeUserId: wi.assigneeUserId,
    assigneeName: wi.assigneeName,
    reviewerUserId: wi.reviewerUserId,
    reviewerName: wi.reviewerName,
    signerUserId: wi.signerUserId,
    signerName: wi.signerName,
    deliveryStage: wi.deliveryStage,
    viewState: wi.viewState,
    hasCandidate: Boolean(wi.currentCandidateId),
    policy: wi.policy,
    canvasLayout: wi.canvasLayout,
    metricsJson: layoutJson,
    createdBy: wi.createdBy,
    createdAt: wi.createdAt,
    updatedAt: wi.updatedAt,
  };
}

function workItemEntryToCollabEntry(e: WorkItemEntry): CollabEntry {
  const kindMap: Record<string, CollabEntryKind> = {
    comment: 'comment',
    decision: 'orchestrator_note',
    question: 'orchestrator_note',
    audit: 'ai_audit',
    handoff: 'fix_receipt',
    candidate: 'delivery_candidate',
    review: 'formal_review',
    signoff: 'acceptance_receipt',
  };
  let meta: Record<string, unknown> | null = null;
  if (e.metaJson) {
    try {
      const parsed = JSON.parse(e.metaJson) as unknown;
      if (parsed && typeof parsed === 'object') {
        meta = parsed as Record<string, unknown>;
      }
    } catch {
      meta = null;
    }
  }
  const isOutcomeReceipt =
    e.kind === 'handoff' &&
    Boolean(meta && (meta.kind === 'outcome' || meta.status === 'review' || meta.source === 'fix_receipt'));
  const isSystemDispatch =
    e.kind === 'handoff' && !isOutcomeReceipt;
  const mappedKind: CollabEntryKind = isSystemDispatch
    ? 'ai_session'
    : kindMap[e.kind] || 'comment';
  return {
    id: e.id,
    topicId: e.workItemId,
    parentEntryId: e.parentEntryId,
    kind: mappedKind,
    stance: e.stance as CollabStance | undefined,
    authorKind: isSystemDispatch ? 'agent' : 'human',
    authorName: isSystemDispatch ? 'Webuddy Studio' : e.authorName,
    agentName: isSystemDispatch ? 'Webuddy Studio' : undefined,
    summary: e.bodyMarkdown.slice(0, 120),
    bodyMarkdown: e.bodyMarkdown,
    metaJson: e.metaJson,
    createdAt: e.createdAt,
    updatedAt: e.createdAt,
  };
}

function workItemDeliverySheetToUnifiedSheet(s: WorkItemDeliverySheet): UnifiedDeliverySheet {
  const currentId = s.currentCandidate?.id || s.candidates?.[s.candidates.length - 1]?.id;
  const mapCandidate = (c: Candidate): DeliveryCandidateView => ({
    id: c.id,
    versionLabel: c.versionLabel,
    round: c.round,
    sourceKind: 'loop',
    commitOrRef: c.commitSha,
    targetEnv: (c.targetEnv || 'local_sample') as DeliveryEnv,
    verificationStatus: (c.verificationStatus || 'unverified') as VerificationStatus,
    evidenceSummary: c.evidenceSummary || '',
    ownerName: c.writerId,
    artifacts: [],
    checks: [],
    createdBy: c.writerId,
    createdAt: c.createdAt,
    isCurrent: c.id === currentId,
    stale: false,
    needsReverify: false,
    receipts: [],
    autoTestRuns: [],
  });
  const candidates = (s.candidates || []).map(mapCandidate);
  const currentCandidate = s.currentCandidate ? mapCandidate(s.currentCandidate) : candidates[candidates.length - 1];
  const formalReview: CollabFormalReviewSummary | undefined = s.formalReview
    ? {
        id: s.formalReview.review?.id || 'fr_' + (s.formalReview.candidateId || currentCandidate?.id || s.workItem.id),
        candidateId: s.formalReview.candidateId || currentCandidate?.id || '',
        versionLabel: currentCandidate?.versionLabel,
        round: currentCandidate?.round,
        status: s.formalReview.status || 'pending',
        reviewerName: s.formalReview.reviewerName ?? s.workItem.reviewerName,
        reviewerUserId: s.formalReview.reviewerUserId ?? s.workItem.reviewerUserId,
        note: s.formalReview.review?.note,
        fileDigest: s.formalReview.treeSha || s.formalReview.review?.treeSha,
        valid: Boolean(s.formalReview.valid),
        invalidReason: s.formalReview.invalidReason,
        reviewedAt: s.formalReview.review?.createdAt,
        required: Boolean(s.formalReview.required),
      }
    : undefined;
  const stageMap: Record<string, UnifiedDeliverySheet['deliveryStage']> = {
    not_started: 'not_started',
    running: 'in_verification',
    verifying: 'in_verification',
    awaiting_review: 'awaiting_target_env',
    awaiting_signoff: 'tech_ready',
    returned: 'returned',
    signed_off: 'business_accepted',
    merged: 'business_accepted',
    deployed: 'business_accepted',
  };
  return {
    deliveryStage: stageMap[(s.workItem.deliveryStage || '').toLowerCase()] || 'not_started',
    nextGap: s.nextGap || '',
    decisionRevision: {
      revisionNumber: s.workItem.decisionRevision || 1,
      openDisagreements: 0,
      consensusState: 'decided',
    },
    topic: {
      id: s.workItem.id,
      projectId: s.workItem.projectId,
      title: s.workItem.title,
      status: s.workItem.status,
      repositoryId: s.workItem.repositoryId,
      baseBranch: s.workItem.baseBranch,
      headCommitSha: s.workItem.headCommitSha,
      assigneeUserId: s.workItem.assigneeUserId,
      assigneeName: s.workItem.assigneeName,
      reviewerUserId: s.workItem.reviewerUserId,
      reviewerName: s.workItem.reviewerName,
      signerUserId: s.workItem.signerUserId,
      signerName: s.workItem.signerName,
      createdBy: s.workItem.createdBy,
      updatedBy: s.workItem.updatedBy,
      updatedAt: s.workItem.updatedAt,
    },
    currentCandidateId: currentCandidate?.id,
    currentCandidate,
    candidates,
    acceptanceReceipts: (s.signoffs || []).map((sf) => ({
      id: sf.id,
      candidateId: sf.candidateId,
      stage: sf.stage as AcceptanceStage,
      actorName: sf.signerName || '',
      env: sf.env as DeliveryEnv,
      note: sf.note || '',
      createdAt: sf.createdAt,
    })),
    linkedAutoTestRuns: [],
    formalReview,
    generatedAt: s.workItem.updatedAt || new Date().toISOString(),
  };
}

export function workItemDetailToCollabDetail(d: WorkItemDetail): { ok: true } & CollabTopicDetail {
  const topic = workItemToCollabTopic(d.workItem);
  const sheet = d.deliverySheet ? workItemDeliverySheetToUnifiedSheet(d.deliverySheet) : undefined;
  return {
    ok: true,
    workItem: d.workItem,
    subtasks: d.subtasks,
    candidates: d.candidates,
    topic,
    sources: [],
    entries: (d.entries || []).map(workItemEntryToCollabEntry),
    deliverySheet: sheet ?? null,
    formalReview: sheet?.formalReview ?? null,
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
      `/api/v1/work-items/${encodeURIComponent(topicId)}/astra-review`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  fetchCollabDevices: async (_base: string): Promise<CollabDevices> => ({
    ok: true,
    columns: [],
    devices: [],
    updatedAt: new Date().toISOString(),
  }),
  fetchProjectMembers: (base: string, projectId: string) =>
    req<{ ok?: boolean; members?: ProjectMember[]; items?: ProjectMember[] }>(
      base,
      `/api/v1/projects/${encodeURIComponent(projectId)}/members`,
    ),
  smartEntryWorkItem: (
    base: string,
    body: {
      projectId: string;
      prompt?: string;
      title?: string;
      repositoryId?: string;
      baseBranch?: string;
      autoDispatch?: boolean;
      assigneeUserId?: number;
      reviewerUserId?: number;
      signerUserId?: number;
    },
  ) =>
    req<WorkItemSmartEntryResult>(base, '/api/v1/work-items/smart-entry', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  createWorkRequest: async (base: string, body: WorkRequestInput) => {
    const res = await req<WorkItemSmartEntryResult>(base, '/api/v1/work-items/smart-entry', {
      method: 'POST',
      body: JSON.stringify({
        requestId: body.requestId,
        projectId: body.projectId,
        prompt: body.description || body.title || '新建工作项',
        title: body.title,
        acceptanceCriteria: body.acceptanceCriteria,
        repositoryId: body.repositoryId,
        baseBranch: body.baseBranch,
        assigneeUserId: body.assigneeUserId,
        reviewerUserId: body.reviewerUserId,
        signerUserId: body.signerUserId,
        autoDispatch: false,
      }),
    });
    return {
      ok: true,
      topic: workItemToCollabTopic(res.workItem),
      workItem: res.workItem,
      workSummary: { topicId: res.workItem.id },
    };
  },
  createConfirmChallenge: (
    base: string,
    workItemId: string,
    candidateId: string,
    action: 'review_approve' | 'review_return' | 'signoff_accept' | 'signoff_return' | string,
  ) =>
    req<WorkItemConfirmChallenge>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/candidates/${encodeURIComponent(candidateId)}/confirm-challenge`,
      { method: 'POST', body: JSON.stringify({ action }) },
    ),
  recordFormalReview: async (base: string, topicId: string, body: FormalReviewInput) => {
    let candidateId = body.candidateId || '';
    if (!candidateId) {
      const sheet = await req<WorkItemDeliverySheet>(
        base,
        `/api/v1/work-items/${encodeURIComponent(topicId)}/delivery-sheet`,
      );
      candidateId = sheet.currentCandidate?.id || sheet.candidates?.[sheet.candidates.length - 1]?.id || '';
    }
    if (!candidateId) {
      throw new CompanionHttpError({
        status: 422,
        code: 'missing_candidate',
        message: '缺少可复核的候选交付版本 (Candidate)',
        routeMissing: false,
      });
    }
    const action = body.decision === 'approved' ? 'review_approve' : 'review_return';
    const challenge =
      body.challenge ??
      (await req<WorkItemConfirmChallenge>(
        base,
        `/api/v1/work-items/${encodeURIComponent(topicId)}/candidates/${encodeURIComponent(candidateId)}/confirm-challenge`,
        { method: 'POST', body: JSON.stringify({ action }) },
      ));
    return req<{
      ok?: boolean;
      review?: CollabFormalReviewSummary;
      formalReview?: CollabFormalReviewSummary;
      replayed?: boolean;
    }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/candidates/${encodeURIComponent(candidateId)}/reviews`,
      {
        method: 'POST',
        body: JSON.stringify({
          requestId: body.requestId,
          decision: body.decision,
          note: body.note || '',
          challengeNonce: challenge.nonce,
          expectedTreeSha: challenge.treeSha,
          expectedContextVersion: challenge.contextVersion,
          expectedDecisionRevision: challenge.decisionRevision,
          expectedRound: challenge.round,
        }),
      },
    );
  },
  requestTakeover: (base: string, topicId: string, body: { requestId?: string; targetUserId?: number; note?: string }) =>
    req<{ ok?: boolean }>(base, `/api/v1/work-items/${encodeURIComponent(topicId)}/entries`, {
      method: 'POST',
      body: JSON.stringify({
        kind: 'handoff',
        bodyMarkdown: body.note || '请求接手当前工作项',
        metaJson: JSON.stringify({ requestId: body.requestId, targetUserId: body.targetUserId }),
      }),
    }),
  acceptTakeover: async (
    base: string,
    topicId: string,
    body: {
      requestId?: string;
      deviceId?: string;
      boundWorkspaceId?: string;
      repositoryId?: string;
      baseBranch?: string;
      tool?: 'codex' | 'claude' | 'kimi';
      note?: string;
      expectedUpdatedAt?: string;
      expectedContextVersion?: number;
      confirmToolSwitch?: boolean;
    },
  ) => {
    const res = await req<{ workItem: WorkItem }>(base, `/api/v1/work-items/${encodeURIComponent(topicId)}`, {
      method: 'PATCH',
      body: JSON.stringify({
        ...(body.boundWorkspaceId ? { boundWorkspaceId: body.boundWorkspaceId } : {}),
        ...(body.repositoryId ? { repositoryId: body.repositoryId } : {}),
        ...(body.baseBranch ? { baseBranch: body.baseBranch } : {}),
      }),
    });
    const dispatched = await req<{ ok?: boolean; run?: CollabDispatchRunSummary; deviceOnline?: boolean }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/dispatch`,
      {
        method: 'POST',
        body: JSON.stringify({
          ...(body.tool ? { executorTool: body.tool, tool: body.tool } : {}),
          ...(body.deviceId ? { deviceId: body.deviceId } : {}),
          ...(body.requestId ? { requestId: body.requestId } : {}),
          ...(body.repositoryId ? { repositoryId: body.repositoryId } : {}),
          ...(body.boundWorkspaceId ? { boundWorkspaceId: body.boundWorkspaceId } : {}),
          ...(body.baseBranch ? { baseBranch: body.baseBranch } : {}),
          ...(body.note ? { note: body.note } : {}),
        }),
      },
    );
    return {
      ok: true,
      topic: workItemToCollabTopic(res.workItem),
      run: dispatched.run,
      deviceOnline: dispatched.deviceOnline ?? true,
      targetDeviceId: body.deviceId,
    };
  },
  searchCollabKB: (
    base: string,
    body: { query: string; projectId?: string; repoPath?: string; limit?: number },
  ) =>
    req<{ ok: boolean; query: string; items: CollabKBSearchItem[]; totalIndexed: number }>(
      base,
      '/api/v1/kb/search',
      { method: 'POST', body: JSON.stringify(body) },
    ),
  fetchCollabDocument: (base: string, input: { source: string; path: string; projectId?: string }) =>
    req<{ ok: boolean; source: string; path: string; title: string; content: string }>(
      base,
      `/api/v1/kb/document?${new URLSearchParams(input)}`,
    ),
  fetchWorkItems: (base: string, params: { projectId?: string; view?: string; status?: string; q?: string } = {}) => {
    const qs = new URLSearchParams();
    if (params.projectId) qs.set('projectId', params.projectId);
    if (params.view) qs.set('view', params.view);
    if (params.status) qs.set('status', params.status);
    if (params.q) qs.set('q', params.q);
    const suffix = qs.toString();
    return req<{ items: WorkItem[]; total: number }>(base, `/api/v1/work-items${suffix ? `?${suffix}` : ''}`);
  },
  fetchCollabTopics: async (base: string, projectId?: string): Promise<{ ok: true; topics: CollabTopic[]; workItems: WorkItem[] }> => {
    const qs = new URLSearchParams({ view: 'all' });
    if (projectId) qs.set('projectId', projectId);
    const res = await req<{ items?: WorkItem[]; total?: number }>(
      base,
      `/api/v1/work-items?${qs.toString()}`,
    );
    const workItems = res.items || [];
    return {
      ok: true,
      topics: workItems.map(workItemToCollabTopic),
      workItems,
    };
  },
  fetchDeliverySheet: async (base: string, topicId: string): Promise<UnifiedDeliverySheet> => {
    const sheet = await req<WorkItemDeliverySheet>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/delivery-sheet`,
    );
    return workItemDeliverySheetToUnifiedSheet(sheet);
  },
  createDeliveryCandidate: (base: string, topicId: string, payload: DeliveryCandidateInput) =>
    req<DeliveryCandidate>(base, `/api/v1/work-items/${encodeURIComponent(topicId)}/candidates`, {
      method: 'POST',
      body: JSON.stringify({
        versionLabel: payload.versionLabel,
        commitSha: payload.commitOrRef,
        treeSha: payload.treeSha || '',
        targetEnv: payload.targetEnv || 'local_sample',
        requiredTargetEnv: payload.requiredTargetEnv,
        evidenceSummary: payload.evidenceSummary || '',
        verificationStatus: payload.verificationStatus || 'unverified',
      }),
    }),
  submitDeliveryAcceptance: async (base: string, topicId: string, payload: DeliveryAcceptanceInput) => {
    const action = payload.stage === 'returned' ? 'signoff_return' : 'signoff_accept';
    const challenge =
      payload.challenge ??
      (await req<WorkItemConfirmChallenge>(
        base,
        `/api/v1/work-items/${encodeURIComponent(topicId)}/candidates/${encodeURIComponent(payload.candidateId)}/confirm-challenge`,
        { method: 'POST', body: JSON.stringify({ action }) },
      ));
    return req<AcceptanceReceipt>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/candidates/${encodeURIComponent(payload.candidateId)}/signoffs`,
      {
        method: 'POST',
        body: JSON.stringify({
          stage: payload.stage,
          env: payload.env || 'local_sample',
          note: payload.note || '',
          challengeNonce: challenge.nonce,
          expectedTreeSha: challenge.treeSha,
          expectedContextVersion: challenge.contextVersion,
          expectedDecisionRevision: challenge.decisionRevision,
          expectedRound: challenge.round,
        }),
      },
    );
  },
  fetchCollabTopic: async (base: string, topicId: string) => {
    const detail = await req<WorkItemDetail>(base, '/api/v1/work-items/' + encodeURIComponent(topicId));
    return workItemDetailToCollabDetail(detail);
  },
  createCollabTopic: async (
    base: string,
    body: {
      title: string;
      status?: string;
      docMarkdown?: string;
      projectId?: string;
      repositoryId?: string;
      baseBranch?: string;
      metricsJson?: string;
      canvasLayout?: CanvasPos;
    },
  ) => {
    let canvasLayout = body.canvasLayout;
    if (!canvasLayout && body.metricsJson) {
      try {
        const parsed = JSON.parse(body.metricsJson) as { canvasPos?: CanvasPos };
        if (parsed?.canvasPos) canvasLayout = parsed.canvasPos;
      } catch {
        // ignore non-layout metricsJson
      }
    }
    const res = await req<{ workItem: WorkItem }>(base, '/api/v1/work-items', {
      method: 'POST',
      body: JSON.stringify({
        title: body.title,
        intentMarkdown: body.docMarkdown || '',
        projectId: body.projectId || '',
        repositoryId: body.repositoryId || '',
        baseBranch: body.baseBranch || '',
        status: mapTopicStatusToWorkItemStatus(body.status) || 'open',
        ...(canvasLayout ? { canvasLayout } : {}),
      }),
    });
    return { ok: true as const, topic: workItemToCollabTopic(res.workItem) };
  },
  patchWorkItem: (base: string, workItemId: string, patch: Record<string, unknown>) =>
    req<{ workItem: WorkItem }>(base, `/api/v1/work-items/${encodeURIComponent(workItemId)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    }),
  updateWorkItemPolicy: (base: string, workItemId: string, policy: Partial<WorkItemPolicy>) =>
    req<{ workItem: WorkItem }>(base, `/api/v1/work-items/${encodeURIComponent(workItemId)}/policy`, {
      method: 'PUT',
      body: JSON.stringify(policy),
    }),
  createWorkItemSubtask: (
    base: string,
    parentId: string,
    body: { title: string; intentMarkdown?: string; kind?: string; priority?: string },
  ) =>
    req<{ workItem: WorkItem }>(base, `/api/v1/work-items/${encodeURIComponent(parentId)}/subtasks`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateCollabTopic: async (
    base: string,
    topicId: string,
    body: {
      title?: string;
      status?: string;
      docMarkdown?: string;
      baseBranch?: string;
      headCommitSha?: string;
      metricsJson?: string;
      canvasLayout?: CanvasPos;
      expectedUpdatedAt?: string;
    },
  ) => {
    let canvasLayout = body.canvasLayout;
    if (!canvasLayout && body.metricsJson) {
      try {
        const parsed = JSON.parse(body.metricsJson) as { canvasPos?: CanvasPos };
        if (parsed?.canvasPos) canvasLayout = parsed.canvasPos;
      } catch {
        // ignore non-layout metricsJson
      }
    }
    const patch: Record<string, unknown> = {};
    if (body.title !== undefined) patch.title = body.title;
    if (body.status !== undefined) patch.status = mapTopicStatusToWorkItemStatus(body.status);
    if (body.docMarkdown !== undefined) patch.intentMarkdown = body.docMarkdown;
    if (body.baseBranch !== undefined) patch.baseBranch = body.baseBranch;
    if (body.headCommitSha !== undefined) patch.headCommitSha = body.headCommitSha;
    if (canvasLayout) patch.canvasLayout = canvasLayout;
    const res = await req<{ workItem: WorkItem }>(base, '/api/v1/work-items/' + encodeURIComponent(topicId), {
      method: 'PATCH',
      body: JSON.stringify(patch),
    });
    return { ok: true as const, topic: workItemToCollabTopic(res.workItem) };
  },
  deleteCollabTopic: (base: string, topicId: string) =>
    req<{ ok: true }>(base, '/api/v1/work-items/' + encodeURIComponent(topicId), {
      method: 'DELETE',
    }),
  uploadCollabSourceMultipart: async (
    base: string,
    topicId: string,
    file: File,
    caption = '',
  ): Promise<{ ok: true; source: CollabSource }> => {
    const entryRes = await req<{ ok: true; entry: WorkItemEntry }>(
      base,
      '/api/v1/work-items/' + encodeURIComponent(topicId) + '/entries',
      {
        method: 'POST',
        body: JSON.stringify({
          kind: 'comment',
          bodyMarkdown: `${caption ? caption + '：' : ''}${file.name} (${file.size} bytes)`,
        }),
      },
    );
    return {
      ok: true,
      source: {
        id: entryRes.entry.id,
        topicId,
        fileName: file.name,
        mimeType: file.type,
        sizeBytes: file.size,
        repoRelativePath: '',
        caption,
        uploadedBy: entryRes.entry.authorName,
        createdAt: entryRes.entry.createdAt,
        downloadUrl: '',
      },
    };
  },
  fetchRstackSummary: async (_base: string, _topicId = ''): Promise<RstackSummary> => ({
    ok: true,
    totalRuns: 0,
    firstPassCount: 0,
    heterogeneousCount: 0,
    interventionCount: 0,
    suggestedRules: [],
  }),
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
    req<{ ok: true }>(base, `/api/v1/work-items/${encodeURIComponent(body.topicId)}/entries`, {
      method: 'POST',
      body: JSON.stringify({
        kind: 'audit',
        bodyMarkdown: `Dispatch run (${body.verdict || 'pending'}) · ${body.builderModel || ''}`,
        metaJson: JSON.stringify(body),
      }),
    }),
  fetchArtifactPreview: (base: string, topicId: string, path: string, workspacePath?: string) => {
    const query = new URLSearchParams({ path });
    if (workspacePath) query.set('workspacePath', workspacePath);
    return req<{ content: string; truncated: boolean; path: string; name: string; size: number }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/artifact-preview?${query}`,
    );
  },
  createCollabEntry: async (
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
  ) => {
    const kindMap: Record<string, string> = {
      comment: 'comment',
      decision: 'decision',
      ai_question: 'question',
      ai_audit: 'audit',
      fix_receipt: 'handoff',
      ai_review: 'review',
      acceptance: 'signoff',
      debate_reply: 'comment',
    };
    const res = await req<{ ok: true; entry: WorkItemEntry }>(
      base,
      '/api/v1/work-items/' + encodeURIComponent(topicId) + '/entries',
      {
        method: 'POST',
        body: JSON.stringify({
          kind: kindMap[body.kind] || 'comment',
          parentEntryId: body.parentEntryId,
          stance: body.stance,
          bodyMarkdown: body.bodyMarkdown,
          metaJson: body.metaJson,
        }),
      },
    );
    return { ok: true as const, entry: workItemEntryToCollabEntry(res.entry) };
  },
  orchestrateCollab: async (
    base: string,
    body: {
      topicId?: string;
      command: string;
      mode?: 'synthesize' | 'resolve_debate';
      targetEntryId?: string;
    },
  ) => {
    const topicId = body.topicId || '';
    const entryRes = await req<{ ok: true; entry: WorkItemEntry }>(
      base,
      '/api/v1/work-items/' + encodeURIComponent(topicId) + '/entries',
      {
        method: 'POST',
        body: JSON.stringify({
          kind: 'decision',
          parentEntryId: body.targetEntryId,
          bodyMarkdown: body.command,
        }),
      },
    );
    const detail = await req<WorkItemDetail>(base, '/api/v1/work-items/' + encodeURIComponent(topicId));
    return {
      ok: true as const,
      mode: 'structured' as const,
      topic: workItemToCollabTopic(detail.workItem),
      entry: workItemEntryToCollabEntry(entryRes.entry),
      openDebates: 0,
    };
  },
  polishCollabPrompt: async (
    _base: string,
    body: {
      rawText: string;
      topicId?: string;
      targetDevice?: string;
      kbSnippets?: string[];
      totalKbCount?: number;
    },
  ) => ({
    ok: true as const,
    mode: 'structured' as const,
    rawText: body.rawText,
    polishedPrompt: body.rawText.trim(),
    kbHits: body.kbSnippets || [],
    totalKbCount: body.totalKbCount || 0,
    savedPct: 0,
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
      '/api/v1/work-items/' + encodeURIComponent(topicId) + '/drop',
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
    req<{ ok: boolean; projects: CollabAssignedProject[] }>(base, '/api/v1/projects'),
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
      `/api/v1/work-items/${encodeURIComponent(topicId)}/loop`,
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
      `/api/v1/work-items/${encodeURIComponent(topicId)}/loop/start`,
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
    }>(base, `/api/v1/work-items/${encodeURIComponent(topicId)}/dispatch`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  followUpCollabTopic: async (
    base: string,
    topicId: string,
    body: { feedback: string; candidateId?: string; parentEntryId?: string; requestId?: string },
  ) => {
    await req<{ ok: true; entry: WorkItemEntry }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/entries`,
      {
        method: 'POST',
        body: JSON.stringify({
          kind: 'comment',
          stance: 'disagree',
          candidateId: body.candidateId,
          parentEntryId: body.parentEntryId,
          bodyMarkdown: body.feedback,
        }),
      },
    );
    let deliveryState: 'dispatched' | 'pending_next_round' | 'waiting_rule_fix' | 'unassigned' = 'pending_next_round';
    try {
      await req<{ ok?: boolean }>(
        base,
        `/api/v1/work-items/${encodeURIComponent(topicId)}/dispatch`,
        {
          method: 'POST',
          body: JSON.stringify({
            nextRound: true,
            note: body.feedback,
            ...(body.requestId ? { requestId: body.requestId } : {}),
          }),
        },
      );
      deliveryState = 'dispatched';
    } catch {
      // Keep the submitted disagreement comment intact if local dispatch cannot start yet.
      deliveryState = 'pending_next_round';
    }
    return {
      ok: true as const,
      deliveryState: deliveryState as 'dispatched' | 'pending_next_round' | 'waiting_rule_fix' | 'unassigned',
      pendingNextRound: deliveryState === 'pending_next_round',
      deviceOnline: true,
      targetDeviceName: undefined as string | undefined,
      message: undefined as string | undefined,
    };
  },
  replyCollabQuestion: async (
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
  ) => {
    await req<{ ok: true; entry: WorkItemEntry }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/entries`,
      {
        method: 'POST',
        body: JSON.stringify({
          kind: 'comment',
          parentEntryId: questionId,
          bodyMarkdown: body.reply,
          metaJson: JSON.stringify({
            action: body.action,
            round: body.round,
            contextVersion: body.contextVersion,
            decisionRevision: body.decisionRevision,
            workspaceDigest: body.workspaceDigest,
            businessTreeSha: body.businessTreeSha,
          }),
        }),
      },
    );
    await req<{ ok: boolean; loop: CollabLoopState }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/loop/continue`,
      {
        method: 'POST',
        body: JSON.stringify({
          feedback: body.reply,
          requestId: body.requestId,
          action: body.action,
          round: body.round,
          contextVersion: body.contextVersion,
          decisionRevision: body.decisionRevision,
          workspaceDigest: body.workspaceDigest,
          businessTreeSha: body.businessTreeSha,
        }),
      },
    ).catch(() => null);
    return {
      ok: true as const,
      question: {
        questionId,
        round: body.round || 1,
        prompt: '',
        status: 'replied' as const,
      },
      deliveryState: 'waiting_device_ack',
      deviceOnline: true,
    };
  },
  promoteCollabTopicRule: async (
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
  ) => {
    const distilled = await req<{ ok: boolean; distilled?: TasteAtom[]; atom?: TasteAtom; count?: number }>(
      base,
      '/api/v1/taste/distill-from-work-item',
      {
        method: 'POST',
        body: JSON.stringify({
          workItemId: topicId,
          note: body.content || body.title || '',
        }),
      },
    );
    let targetAtom = distilled.distilled?.[0] ?? distilled.atom;
    if (!targetAtom) {
      const saved = await req<{ ok: boolean; atom?: TasteAtom }>(base, '/api/v1/taste/atoms', {
        method: 'POST',
        body: JSON.stringify({
          dimension: 'workflow',
          title: body.title || '工作项沉淀规则',
          rule: body.content || body.acceptanceCheck || body.title || '工作项沉淀规则',
          sourceTool: 'work_item',
          sourceWorkItemId: topicId,
          status: 'approved',
        }),
      });
      targetAtom = saved.atom;
    }
    const pub = await req<{ ok: boolean; knowledgeItem?: { id: string; title?: string }; ruleId?: string }>(
      base,
      '/api/v1/taste/publish',
      {
        method: 'POST',
        body: JSON.stringify({
          atomId: targetAtom?.id,
          atom: targetAtom,
          scope: body.scope || 'project',
          mandatory: Boolean(body.approve),
          promoteAsRule: true,
        }),
      },
    );
    return {
      ok: true as const,
      item: {
        id: pub.ruleId || pub.knowledgeItem?.id || targetAtom?.id || topicId,
        version: 1,
        title: body.title || targetAtom?.title || '工作项沉淀规则',
      },
    };
  },
  pollCollabCommands: (base: string) =>
    req<{ ok: true; deviceId?: string; applied?: number; pendingSyncCount?: number }>(
      base,
      '/api/v1/commands/poll',
      { method: 'POST' },
    ),
  continueCollabLoop: (
    base: string,
    topicId: string,
    body: { feedback: string; candidateId?: string; requestId?: string },
  ) =>
    req<{ ok: boolean; loop: CollabLoopState }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/loop/continue`,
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
        `/api/v1/work-items/${encodeURIComponent(topicId)}/loop`,
      ).catch(() => ({ ok: false, loop: null }));
      payload = { ...buildCancelLoopGuardFromState(fresh.loop), ...payload };
    }
    const res = await req<CancelLoopResult & { loop?: CollabLoopState | null }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(topicId)}/loop/cancel`,
      { method: 'POST', body: JSON.stringify(payload) },
    );
    return { ok: res.ok, loop: (res.loop as CollabLoopState | null) ?? null, result: res };
  },

  // --- Direct ADE 4-Pillar Verification / ROI / Preview Contract / Taste APIs ---
  runAutomatedReview: (base: string, workItemId: string, candId: string, body: Record<string, unknown> = {}) =>
    req<{ ok: boolean; blindSpots?: BlindSpotItem[] }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/candidates/${encodeURIComponent(candId)}/reviews/run`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  ackBlindSpots: (base: string, workItemId: string, candId: string, blindSpotIds: string[]) =>
    req<{ ok: boolean }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/candidates/${encodeURIComponent(candId)}/blindspots/ack`,
      { method: 'POST', body: JSON.stringify({ blindSpotIds }) },
    ),
  fetchTMHImpact: (base: string, workItemId: string, candId: string) =>
    req<TMHImpactReport>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/candidates/${encodeURIComponent(candId)}/tmh-impact`,
    ),
  runAutoTest: (base: string, workItemId: string, candId: string, body: Record<string, unknown> = {}) =>
    req<{ ok: boolean; status: string; passed: number; failed: number }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/candidates/${encodeURIComponent(candId)}/autotest/run`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  fetchTraceReplay: (base: string, workItemId: string, candId: string) =>
    req<{ rows: TraceReplayRow[] }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/candidates/${encodeURIComponent(candId)}/trace-replay`,
    ),
  pinTraceReplayGuardrail: (
    base: string,
    workItemId: string,
    candId: string,
    input: string | { rowId?: string; title?: string; beforeText?: string; afterText?: string },
  ) =>
    req<{ ok: boolean; rows?: TraceReplayRow[] }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/candidates/${encodeURIComponent(candId)}/trace-replay/pin`,
      {
        method: 'POST',
        body: JSON.stringify(typeof input === 'string' ? { rowId: input } : input),
      },
    ),
  fetchWorkItemROI: (base: string, workItemId: string) =>
    req<WorkItemROI>(base, `/api/v1/work-items/${encodeURIComponent(workItemId)}/roi`),
  fetchVSCodeDescriptor: (base: string, workItemId: string) =>
    req<{
      readOnly: boolean;
      workItemId: string;
      candidateId?: string;
      treeSha?: string;
      commitSha?: string;
      url: string;
    }>(
      base,
      `/api/v1/work-items/${encodeURIComponent(workItemId)}/vscode`,
    ),
  fetchRepoADEContract: (base: string, repoId: string) =>
    req<{ contract: ADEPreviewContract }>(base, `/api/v1/repositories/${encodeURIComponent(repoId)}/ade-contract`),
  generateRepoADEContract: (base: string, repoId: string) =>
    req<{ contract: ADEPreviewContract }>(
      base,
      `/api/v1/repositories/${encodeURIComponent(repoId)}/ade-contract/generate`,
      { method: 'POST', body: '{}' },
    ),
  fetchPendingLoops: (base: string) =>
    req<{ ok: boolean; loops: CollabLoopState[] }>(base, '/api/v1/loops'),
};
