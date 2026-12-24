export interface ApiResult {
  ok: boolean;
  message?: string;
  error?: string;
  final?: boolean;
}

export interface ApiPasses {
  every: string;
  everyMs: number;
  last: string;
  lastAgo: string;
  took: string;
  tookMs: number;
  running: boolean;
  errors: string[];
  tasks: boolean;
  untaken: string;
}

export interface ApiQueueEntry {
  taskId: string;
  since: string;
  seen: string;
  sinceAgo: string;
}

export interface ApiQueue {
  paused: boolean;
  pending: ApiQueueEntry[];
  claimed: ApiQueueEntry[];
  done: ApiQueueEntry[];
}

export interface ApiTicket {
  source: string;
  key: string;
  title: string;
  url: string;
}

export interface ApiPRReview {
  status: string;
  unbackedThreads: number;
}

export interface ApiRowActions {
  retry: boolean;
  reset: boolean;
  continue: boolean;
  approve: boolean;
  model: boolean;
  pauseRecord: boolean;
  cancel: boolean;
  drop: boolean;
  adopt: boolean;
  retryRepro?: boolean;
  skipRepro?: boolean;
}

export interface ApiReviewStats {
  cliReviews: number;
  prReviews: number;
  total: number;
  critical: number;
  major: number;
  minor: number;
  nitpick: number;
  accepted: number;
  rejected: number;
  escalated: number;
}

export interface ApiUsage {
  input: number;
  output: number;
  thinking: number;
  cacheRead: number;
  tokens: number;
  cacheHitPct: number;
  hasCacheHit: boolean;
}

export interface ApiRow {
  id: string;
  state: string;
  displayState: string;
  displayStateClass: string;
  glyph: string;
  repo: string;
  repoFullName: string;
  accountId: string;
  accountOwner: string;
  ticket: ApiTicket;
  source: string;
  kind: string;
  risk: string;
  reason: string;
  noPr: boolean;
  pr: number;
  prUrl: string;
  prReview?: ApiPRReview;
  created: string;
  updated: string;
  updatedAgo: string;
  running: boolean;
  done: boolean;
  doneTaskId: string;
  spinning: boolean;
  modelActive: boolean;
  modelWaiting: boolean;
  approvedPending: boolean;
  passLive: boolean;
  waiting: number;
  retryIn: string;
  continuable: boolean;
  pruned: boolean;
  hasPlan: boolean;
  hasWorkerRun: boolean;
  approvalStamp: string;
  approvedLocally: boolean;
  model: string;
  modelWhy: string;
  liveActive: boolean;
  liveText: string;
  liveBudget: string;
  liveDetail: string;
  progressProblem: string;
  runsCount: number;
  stageRunsCount: number;
  displayTokens: number;
  displayReviewStats: ApiReviewStats;
  actions: ApiRowActions;
}

export interface ApiBoardResponse {
  passes: ApiPasses;
  queue: ApiQueue;
  untaken: string;
  problems: string[];
  needs: ApiRow[];
  working: ApiRow[];
  open: ApiRow[];
  done: ApiRow[];
  doneRecentTotal: number;
  doneTotal: number;
  hasSetup: boolean;
  liveRefresh: boolean;
  now: string;
}

export interface ApiArchiveResponse {
  doneTotal: number;
  count7d: number;
  count30d: number;
  countAll: number;
  window: "7d" | "30d" | "all";
  state: "all" | "merged" | "closed" | "declined";
  query: string;
  rows: ApiRow[];
  matchingTotal: number;
  page: number;
  totalPages: number;
  pageSize: number;
  problems: string[];
  now: string;
}

export interface ApiUsageLine {
  key: string;
  runs: number;
  rounds: number;
  usage: ApiUsage;
  reviewStats: ApiReviewStats;
  agentSeconds: number;
  checkSeconds: number;
  reproSeconds?: number;
  verifySeconds?: number;
  reviewSeconds: number;
}

export interface ApiPRCounts {
  repo: string;
  total: number;
  merged: number;
  open: number;
  closed: number;
}

export interface ApiPRSummary {
  total: number;
  merged: number;
  open: number;
  closed: number;
  byRepo: ApiPRCounts[];
}

export interface ApiPRWindow {
  repo: string;
  opened: number;
  merged: number;
}

export interface ApiRecordCounts {
  repo: string;
  total: number;
  done: number;
  merged: number;
  closed: number;
  declined: number;
  openPr: number;
  active: number;
}

export interface ApiRecordSummary {
  total: number;
  done: number;
  merged: number;
  closed: number;
  declined: number;
  openPr: number;
  active: number;
  byRepo: ApiRecordCounts[];
}

export interface ApiRecordWindow {
  repo: string;
  finished: number;
  merged: number;
  closed: number;
  declined: number;
}

export interface ApiUsageWindow {
  days: number;
  all: ApiUsageLine;
  byModel: ApiUsageLine[];
  byRepo: ApiUsageLine[];
  byStage: ApiUsageLine[];
  pr: ApiPRWindow;
  prByRepo: ApiPRWindow[];
  records: ApiRecordWindow;
  recordsByRepo: ApiRecordWindow[];
}

export interface ApiUsageResponse {
  windows: ApiUsageWindow[];
  allTime: ApiUsageLine;
  allTimeByModel: ApiUsageLine[];
  allTimeByRepo: ApiUsageLine[];
  allTimeByStage: ApiUsageLine[];
  pr: ApiPRSummary;
  records: ApiRecordSummary;
  problem: string;
  now: string;
}

export type ActionKind =
  | "retry"
  | "reset"
  | "continue"
  | "approve"
  | "model"
  | "pause-record"
  | "cancel"
  | "adopt"
  | "drop"
  | "pause"
  | "resume"
  | "retry-repro"
  | "skip-repro";

export interface SSEEventPayload {
  rev: number;
  live: boolean;
  recordId?: string;
  now: string;
}

export interface ApiRun {
  taskId: string;
  stage: string;
  mode: string;
  finishedAt: string;
  inProgress: boolean;
  outcome: string;
  modelId: string;
  modelLabel: string;
  modelEffort: string;
  why: string;
  rounds: number;
  usage: ApiUsage;
  reviewStats: ApiReviewStats;
  agentSeconds: number;
  checkSeconds: number;
  reproSeconds?: number;
  verifySeconds?: number;
  reviewSeconds: number;
}

export interface ApiTotal {
  runs: number;
  rounds: number;
  usage: ApiUsage;
  reviewStats: ApiReviewStats;
  agentSeconds: number;
  checkSeconds: number;
  reproSeconds?: number;
  verifySeconds?: number;
  reviewSeconds: number;
}

export interface ApiRecordRow extends ApiRow {
  plan: string;
  questions: string[];
  discussion: string[];
  runs: ApiRun[];
  total: ApiTotal;
}

export interface ApiEvent {
  at: string;
  ago: string;
  from: string;
  to: string;
  why: string;
}

export interface ApiAddressingItem {
  kind: string;
  severity: string;
  where: string;
  summary: string;
  detail: string;
  disclosureKey: string;
}

export type WorkflowStageKind = "llm" | "go" | "cli" | "human";
export type WorkflowStageState = "done" | "active" | "need" | "skipped" | "todo";
export type WorkflowCycleState = "unused" | "active" | "warn" | "used";

export interface ApiWorkflowStage {
  id: string;
  label: string;
  group: string;
  moduleId: string;
  moduleLabel: string;
  kind: WorkflowStageKind;
  kindLabel: string;
  state: WorkflowStageState;
  stateLabel: string;
  tone: string;
  icon: string;
  caption: string;
  href: string;
  external: boolean;
  ariaLabel: string;
}

export interface ApiWorkflowModule {
  id: string;
  label: string;
  state: "fail" | "need" | "active" | "done" | "todo" | string;
  stageIds: string[];
}

export interface ApiWorkflowConnector {
  id: string;
  label: string;
  state: "unused" | "active" | "done" | "warn" | string;
}

export interface ApiWorkflowHydrator {
  label: string;
  triggers: string;
  state: string;
  dockModuleId: string;
  native: ApiWorkflowStage;
  mcp: ApiWorkflowStage;
  connectors: ApiWorkflowConnector[];
  ariaLabel: string;
}

export interface ApiWorkflowVerifier {
  label: string;
  triggers: string;
  state: string;
  dockModuleId: string;
  repro: ApiWorkflowStage;
  verify: ApiWorkflowStage;
  connectors: ApiWorkflowConnector[];
  ariaLabel: string;
}

export interface ApiWorkflowLegendItem {
  kind: WorkflowStageKind;
  label: string;
  count: number;
}

export interface ApiWorkflowCycle {
  id: string;
  label: string;
  from: string;
  to: string;
  track: "top" | "bottom" | string;
  depth: number;
  state: WorkflowCycleState;
  count: number;
  cap: number;
  badge: string;
  ariaLabel: string;
}

export interface ApiWorkflow {
  stages: ApiWorkflowStage[];
  modules: ApiWorkflowModule[];
  hydrator: ApiWorkflowHydrator;
  verifier?: ApiWorkflowVerifier;
  legend: ApiWorkflowLegendItem[];
  cycles: ApiWorkflowCycle[];
  summary: string;
}

export interface ApiActiveBanner {
  title: string;
  mode: string;
  stage: string;
  step: string;
  elapsed: string;
  roundTokens: string;
}

export interface ApiGauge {
  label: string;
  text: string;
  sub: string;
  level: string;
  value: number;
  cap: number;
  hasCap: boolean;
}

export interface ApiRoundRow {
  n: number;
  status: string;
  checks: string;
  review: string;
  input: string;
  output: string;
  cacheReads: string;
  took: string;
  verdict: string;
  active: boolean;
}

export interface ApiLeftCheck {
  name: string;
  ok: boolean;
  took: string;
  tookMs: number;
}

export interface ApiFindingRow {
  severityClass: string;
  severityLabel: string;
  where: string;
  title: string;
}

export interface ApiLiveView {
  taskId: string;
  stage: string;
  mode: string;
  round: number;
  maxRounds: number;
  elapsed: string;
  sourceLabel: string;
  hasStep: boolean;
  stepNum: number;
  stepTool: string;
  stepTarget: string;
  stepBreadcrumb: string;
  agentReason: string;
  lastStep: string;
  queueNote: string;
  rateLimitWait: string;
  currentCheck: string;
  checkIndex: number;
  checkTotal: number;
  reviewAttempt: number;
  activeLog: string;
  activeLogAt: string;
  activeTail: string;
  activeTailCut: boolean;
  usage: ApiUsage;
  roundUsage: ApiUsage;
  gauges: ApiGauge[];
  roundRows: ApiRoundRow[];
  roundChecks: ApiLeftCheck[];
  reviewFindings: ApiFindingRow[];
  addressingRows: ApiAddressingItem[];
}

export interface ApiPlanView {
  recordId: string;
  stage: string;
  elapsed: string;
  hasStep: boolean;
  stepNum: number;
  stepTool: string;
  stepBreadcrumb: string;
  steps: string;
  stepsAt: string;
}

export interface ApiCheckRound {
  n: number;
  disclosureKey: string;
  statusClass: string;
  statusLabel: string;
  summary: string;
  checks: ApiLeftCheck[];
  failed: string;
  tail: string;
  tailAt: string;
  logPrefix: string;
}

export interface ApiCheckHistory {
  countLabel: string;
  earlier: ApiCheckRound[];
  latest: ApiCheckRound;
}

export interface ApiReviewRound {
  n: number;
  disclosureKey: string;
  statusClass: string;
  statusLabel: string;
  summary: string;
  incomplete: string;
  findings: ApiFindingRow[];
}

export interface ApiReviewHistory {
  countLabel: string;
  earlier: ApiReviewRound[];
  latest: ApiReviewRound;
}

export interface ApiDiffLine {
  kind: string;
  text: string;
}

export interface ApiPatchStats {
  files: number;
  added: number;
  deleted: number;
  hasStats: boolean;
  disclosureKey: string;
}

export interface ApiRunLeft {
  taskId: string;
  mode: string;
  startedAt: string;
  finishedAt: string;
  outcome: string;
  reason: string;
  reviewSkippedReason: string;
  summary: string;
  tokens: string;
  roundsMeta: string;
  rounds: ApiRoundRow[];
  steps: string;
  stepsAt: string;
  patch: string;
  patchLines: ApiDiffLine[];
  patchCut: boolean;
  patchAt: string;
  missing: string[];
  fromArchive: boolean;
}

export interface ApiPassSummaryItem {
  label: string;
  mode: string;
  taskId: string;
  outcome: string;
  rounds: string;
  took: string;
  tokens: string;
  active: boolean;
}

export interface ApiMultiPass {
  totalPasses: number;
  stagePasses: number;
  workerPasses: number;
  totalRounds: number;
  totalDuration: string;
  totalTokens: string;
  items: ApiPassSummaryItem[];
}

export interface ApiPastPass {
  number: number;
  title: string;
  disclosureKey: string;
  taskId: string;
  mode: string;
  outcome: string;
  reason: string;
  summary: string;
  finishedAt: string;
  took: string;
  tokens: string;
  rounds: ApiRoundRow[];
  checkHistory?: ApiCheckHistory;
  steps: string;
  stepsAt: string;
  reviewHistory?: ApiReviewHistory;
  missing: string[];
}

export interface ApiVerificationScenario {
  id: string;
  title: string;
  kind: string;
  preconditions: string[];
  steps: string[];
  expected: string[];
}

export interface ApiVerificationPlan {
  summary: string;
  scenarios: ApiVerificationScenario[];
  notes: string[];
}

export interface ApiVerificationCriterion {
  id: string;
  status: string;
  observed: string;
  deviation: string;
  evidenceFiles: string[];
  executedFlow: string;
}

export interface ApiVerificationScreenshot {
  path: string;
  url: string;
  label: string;
  capturedBy: string;
  bytes: number;
}

export interface ApiVerificationFlow {
  path: string;
  url: string;
}

export interface ApiVerificationResult {
  provider: string;
  platform: string;
  phase: string;
  status: string;
  summary: string;
  modelId: string;
  elapsedSeconds: number;
  reproReplayStatus?: string;
  reproReplaySummary?: string;
  warnings: string[];
  criteria: ApiVerificationCriterion[];
  videoUrl: string;
  videoBytes: number;
  screenshots: ApiVerificationScreenshot[];
  flows: ApiVerificationFlow[];
}

export interface ApiVerificationView {
  plan?: ApiVerificationPlan;
  result?: ApiVerificationResult;
}

export interface ApiReproView {
  needed: boolean;
  status: string;
  baseSha: string;
  summary: string;
  observed: string;
  stepsTried: string[];
  videoUrl: string;
  videoBytes: number;
  screenshots: ApiVerificationScreenshot[];
  flowPath: string;
  flowUrl: string;
  attempts: number;
  skipped: boolean;
  reproSeconds: number;
}

export interface ApiRecordResponse {
  row: ApiRecordRow;
  history: ApiEvent[];
  addressing: ApiAddressingItem[];
  workflow: ApiWorkflow;
  activeBanner?: ApiActiveBanner;
  live?: ApiLiveView;
  livePlan?: ApiPlanView;
  left?: ApiRunLeft;
  multiPass?: ApiMultiPass;
  pastPasses: ApiPastPass[];
  checkHistory?: ApiCheckHistory;
  reviewHistory?: ApiReviewHistory;
  patchStats?: ApiPatchStats;
  verification?: ApiVerificationView;
  repro?: ApiReproView;
  problem: string;
  progressProblem: string;
  liveRefresh: boolean;
  hasSetup: boolean;
  now: string;
}

export interface ApiAgyModel {
  id: string;
  label: string;
}

export interface ApiModelsResponse {
  ok: boolean;
  models: ApiAgyModel[];
  error?: string;
}

export interface ApiGitHubAccount {
  id: string;
  authMode: string;
  modeLabel: string;
  owner: string;
  clientId: string;
  commitAuthor: string;
  api: string;
  web: string;
  reviewBotsMode: string;
  reviewBots: string;
  maxRounds: string;
  capLabel: string;
  login: string;
  health: string;
  statusLabel: string;
  statusClass: string;
  notOwner: boolean;
  expired: boolean;
  wrongTokenType: boolean;
  hasRepoCache: boolean;
  renews: string;
  lasts: string;
  boundRepos: number;
  problem: string;
}

export interface ApiGitHubDefaults {
  reviewBots: string;
  maxRounds: string;
  capLabel: string;
  defaultMaxRounds: number;
  defaultCapLabel: string;
  problem: string;
}

export interface ApiJiraProjectOption {
  key: string;
  name: string;
  selected: boolean;
  manual: boolean;
}

export interface ApiJiraState {
  site: string;
  email: string;
  cloudId: string;
  projects: string;
  addProjects: string;
  projectOptions: ApiJiraProjectOption[];
  hasSelected: boolean;
  active: boolean;
  preview: boolean;
  previewId: string;
  hasToken: boolean;
  off: boolean;
}

export interface ApiTeamsState {
  hasWebhook: boolean;
  off: boolean;
}

export interface ApiRepoCounts {
  total: number;
  setUp: number;
  starred: number;
  needsAccount: number;
}

export interface ApiRepoState {
  order: number;
  name: string;
  cloneUrl: string;
  base: string;
  account: string;
  accountOwner: string;
  fullName: string;
  ambiguous: boolean;
  needsAccount: boolean;
  setUp: boolean;
  otherSetUp: boolean;
  baseSetUp: boolean;
  model: string;
  limits: string;
  maxCheckFixes: string;
  minorThreshold: string;
  maxTokens: string;
  maxDuration: string;
  spendTokens: string;
  spendReviews: string;
  checks: string[];
  reviewers: string[];
  ignoreChecks: string[];
  tickets: boolean;
  sandboxed: boolean;
  reviewProvider?: string;
  codeRabbitOff: boolean;
  codeRabbitDeepOff: boolean;
  codeRabbitPrOff?: boolean;
  codeRabbitMinSeverity?: string;
  codeRabbitVerify: boolean;
  customBase: boolean;
  configured: boolean;
  starred: boolean;
  problem: string;
  sourcesLabel: string;
  sourcesClass: string;
  intakeSummary: string;
  codeRabbitLabel: string;
  codeRabbitClass: string;
  reviewLabel?: string;
  reviewClass?: string;
  uiVerify?: ApiRepoUIVerify;
}

export interface ApiRepoUIVerify {
  enabled: boolean;
  provider: string;
  platform: string;
  mode: string;
  appId: string;
  url: string;
  allowedOrigins?: string;
  viewport?: string;
  device: string;
  mcpServer: string;
  build: string;
  install: string;
  start: string;
  readyCheck: string;
  teardown: string;
  recordVideo: string;
  strictDeviations: boolean;
  reproduceBugs?: boolean;
  maxVerifyFixes: string;
  timeout: string;
  model: string;
}

export interface ApiAgentModelState {
  default: string;
  route?: string;
  triage?: string;
  plan: string;
  review?: string;
  hydrator: string;
  verify?: string;
  builtin: string;
  builtinRoute?: string;
  builtinTriage?: string;
  builtinPlan: string;
  builtinReview?: string;
  builtinHydrator: string;
  builtinVerify?: string;
  rules: string;
}

export interface ApiVerifierProviderState {
  name: string;
  label: string;
  mcpServer: string;
  defaultMcpServer: string;
  allowedTools: string;
  defaultTools: string[];
  usingDefaultTools: boolean;
}

export interface ApiVerifierState {
  mcpServer: string;
  defaultMcpServer: string;
  allowedTools: string;
  defaultTools: string[];
  usingDefaultTools: boolean;
  providers?: Record<string, ApiVerifierProviderState>;
  recordVideo: boolean;
  defaultMode: string;
  maxVideoMb: string;
  maxScreenshotMb: string;
  maxScreenshots: string;
  defaultTimeout: string;
  defaultMaxVideoMb: number;
  defaultMaxShotMb: number;
  defaultMaxShots: number;
  defaultTimeoutLabel: string;
}

export interface ApiHydratorMCPTool {
  id: string;
  spec: string;
  server: string;
  name: string;
  description: string;
  readOnlyHint: boolean;
  enabled: boolean;
}

export interface ApiHydratorMCPServer {
  name: string;
  source: string;
  plugin: string;
  transport: string;
  status: string;
  badge: string;
  cached: boolean;
  needsAttention: boolean;
  attentionLabel: string;
  enabledCount: number;
  totalCount: number;
  readTools: ApiHydratorMCPTool[];
  writeTools: ApiHydratorMCPTool[];
  writeEnabledCount: number;
}

export interface ApiHydratorMCPState {
  synced: boolean;
  syncedAt: string;
  enabledCount: number;
  totalTools: number;
  standaloneCount: number;
  pluginCount: number;
  staleCacheDirs: number;
  warnings: string[];
  problem: string;
  servers: ApiHydratorMCPServer[];
  unlistedEnabled: ApiHydratorMCPTool[];
}

export interface ApiHydratorState {
  maxFileMb: string;
  maxTotalMb: string;
  maxFiles: string;
  maxTokens: string;
  defaultFileMb: number;
  defaultTotalMb: number;
  defaultFiles: number;
  defaultTokens: number;
  mcp: ApiHydratorMCPState;
}

export interface ApiScheduleState {
  id: string;
  repo: string;
  title: string;
  prompt: string;
  cadence: string;
  day: string;
  at: string;
  when: string;
  pr: boolean;
  branch: string;
  off: boolean;
}

export interface ApiAgyState {
  settings: string;
  missing: string[];
  problem: string;
}

export interface ApiSetupResponse {
  accounts: ApiGitHubAccount[];
  accountsProblem: string;
  defaults: ApiGitHubDefaults;
  jira: ApiJiraState;
  teams: ApiTeamsState;
  repos: ApiRepoState[];
  repoCounts: ApiRepoCounts;
  agent: ApiAgentModelState;
  hydrator: ApiHydratorState;
  verifier?: ApiVerifierState;
  schedules: ApiScheduleState[];
  agy: ApiAgyState;
  problem: string;
  notify: boolean;
  restart: boolean;
  now: string;
}

export interface ApiLoginState {
  accountId: string;
  owner: string;
  status: string;
  code: string;
  url: string;
  expires: string;
  login: string;
  problem: string;
}

export interface ApiFileView {
  kind: string;
  name: string;
  title: string;
  path: string;
  content: string;
}

export interface ApiFileResponse {
  ok: boolean;
  file: ApiFileView;
  error?: string;
}

export interface ApiDoctorCheck {
  status: string;
  name: string;
  detail: string;
  fix: string;
}

export interface ApiDoctorResponse {
  ok: boolean;
  checks: ApiDoctorCheck[];
  error?: string;
}

export interface ApiJiraActionResponse extends ApiResult {
  jira?: ApiJiraState;
}

export interface ApiAccountLoginResponse extends ApiResult {
  login?: ApiLoginState;
}
