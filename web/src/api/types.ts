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
  | "resume";

export interface SSEEventPayload {
  rev: number;
  live: boolean;
  recordId?: string;
  now: string;
}
