// API contracts mirrored from internal/httpapi and internal/domain.
// Every field here is consumed by a page; keep this file free of UI concerns.

export interface SiteOptions {
  customHeaders?: Record<string, string>;
  paramOverride?: Record<string, unknown>;
  globalWeight?: number;
}

export interface Site {
  id: number;
  name: string;
  platform: string;
  baseUrl: string;
  enabled: boolean;
  options?: SiteOptions;
  createdAt: string;
  accounts?: number;
  // FR-UI-012: site-level upstream amounts aggregated by GET /sites from the account
  // management snapshots. Decimal strings (never floats); null/absent = unknown.
  balance?: string | null;
  todayCost?: string | null;
  snapshotSyncedAt?: string | null;
}

export interface Account {
  id: number;
  siteId: number;
  name: string;
  enabled: boolean;
  createdAt: string;
  siteName?: string;
  // M4 management surface (docs/plan-m4.md §3/§7): read-only epoch and credential flag.
  managementEpoch?: number;
  hasManagementCredential?: boolean;
  // Account-level upstream amounts from GET /sites/{id}/accounts (decimal strings,
  // never floats). Absent or null means unknown and must be shown as a dash.
  balance?: string | null;
  todayCost?: string | null;
  costSyncedAt?: string | null;
}

export interface UpstreamToken {
  id: number;
  accountId: number;
  name: string;
  enabled: boolean;
  isDefault: boolean;
  createdAt: string;
  accountName?: string;
  siteId?: number;
  siteName?: string;
  platform?: string;
  // M4: upstream key binding and snapshot-derived read-only fields (never fetched online).
  upstreamId?: number;
  upstreamStatus?: string;
  upstreamExpiresAt?: string;
  quota?: number | null;
  quotaUsed?: number | null;
  groupId?: number | null;
  groupName?: string;
  groupRate?: number | null;
  upstreamSyncedAt?: string;
}

export interface TokenModel {
  tokenId: number;
  name: string;
  enabled: boolean;
  available: boolean;
  updatedAt: string;
}

export interface TokenGatewaySettings {
  billingMode: string;
  billingValidUntil?: string;
  concurrency: number;
  rpmLimit: number;
  manualRate?: number;
  // M4 management fields (docs/plan-m4.md §3): billingSource/groupId/groupRate/effectiveRate/
  // snapshotRate persist; logRate* are transient fill-ins; windowRate/windowRateSource are
  // read-only computed values on GET (plan §7).
  billingSource?: string;
  groupId?: string;
  groupRate?: number | null;
  effectiveRate?: number | null;
  snapshotRate?: number | null;
  logRate?: number | null;
  logRateAt?: string;
  logRateMatchedAt?: string;
  maxAccountInflight?: number;
  windowRate?: number | null;
  windowRateSource?: string;
}

export interface ProbeTarget {
  model: string;
  protocols: string[];
}

export interface ProbeTargetsResponse {
  protocols: string[];
  targets: ProbeTarget[];
  total: number;
}

export interface SyncJob {
  tokenId: number;
  version: number;
  nextRefresh: string | null;
  lastRefresh: string | null;
  lastError?: string;
}

export interface SyncResult {
  tokenId: number;
  tokenName: string;
  accountId: number;
  accountName: string;
  siteId: number;
  siteName: string;
  models: number;
  error?: string;
}

// M4: management snapshot sync result per account (docs/plan-m4.md §6.2/§7).
export interface ManagementSyncResult {
  accountId: number;
  name: string;
  ok: boolean;
  error?: string;
  billingConfirmed: number;
  billingFailed: number;
  importedTokens: number;
  snapshotSyncedAt?: string;
}

export interface SyncResponse {
  results: SyncResult[];
  total: number;
  failed: number;
  // M4: account-level management sync summary. `failed` above keeps counting failed catalog
  // refreshes; account failures are derived from `management` (or accounts - synced).
  accounts?: number;
  synced?: number;
  management?: ManagementSyncResult[];
  warning?: string;
  billingConfirmed?: number;
  billingFailed?: number;
  importedTokens?: number;
  snapshotSyncedAt?: string;
}

// M4: management snapshot job row returned by GET /sync-jobs (plan §7).
export interface ManagementSyncJob {
  accountId: number;
  name: string;
  lastAttemptAt?: string | null;
  nextAttemptAt?: string | null;
  expiresAt?: string | null;
  lastError?: string;
  intervalMinutes: number;
  syncedAt?: string | null;
}

export interface SyncJobsResponse {
  jobs: SyncJob[];
  total: number;
  management?: ManagementSyncJob[];
  managementTotal?: number;
}

// ---------------------------------------------------------------------------
// M4 management surface (docs/plan-m4.md §3/§7, internal/domain/management.go).
// Upstream values are float64 + null (unknown is never 0); credentials never
// appear in any response type here.
// ---------------------------------------------------------------------------

export interface ManagementSettings {
  intervalMinutes: number;
  notes?: string;
}

export interface ManagementProfile {
  id: number;
  username: string;
  balance: number | null;
  frozenBalance: number | null;
  concurrency: number | null;
  rpmLimit: number | null;
  status: string;
  allowedGroups?: number[];
}

export interface ManagementGroup {
  id: number;
  name: string;
  platform: string;
  status: string;
  subscriptionType: string;
  rate: number | null;
  userRate: number | null;
  peakEnabled: boolean;
  peakStart: string;
  peakEnd: string;
  peakRate: number | null;
  rpmLimit: number | null;
}

export interface ManagementUsage {
  timezone: string;
  todayActualCost: number | null;
  totalActualCost: number | null;
  todayOriginalCost: number | null;
  totalOriginalCost: number | null;
  todayRequests: number | null;
  totalRequests: number | null;
  todayTokens: number | null;
  totalTokens: number | null;
}

export interface ManagementKey {
  id: number;
  name: string;
  groupId: number | null;
  status: string;
  quota: number | null;
  quotaUsed: number | null;
  expiresAt: string;
  ipWhitelist?: string[];
  ipBlacklist?: string[];
  rateLimit5h?: number | null;
  rateLimit1d?: number | null;
  rateLimit7d?: number | null;
  localTokenId: number;
}

export interface ManagementSnapshot {
  profile: ManagementProfile;
  groups: ManagementGroup[];
  keys: ManagementKey[];
  usage: ManagementUsage;
  syncedAt: string;
  source: string;
}

export interface ManagementState {
  settings: ManagementSettings;
  snapshot: ManagementSnapshot | null;
  lastAttemptAt: string;
  lastError: string;
  // Computed by GET/PUT /accounts/{id}/management when derivable (plan §7).
  snapshotExpiresAt?: string | null;
  nextAttemptAt?: string | null;
}

export interface SessionLifecycle {
  refreshRecoveryRequired: boolean;
  lastRefreshAt?: string;
  lastRefreshAttemptAt?: string;
  lastRefreshError?: string;
  refreshRetryAt?: number | null;
  refreshFailCount: number;
  accessState: string;
}

// GET/PUT /accounts/{id}/session and POST .../session/refresh (no refresh token echoed).
export interface AccountSession extends SessionLifecycle {
  hasRefreshToken: boolean;
  tokenExpiresAt?: number | null;
  upstreamUserId?: number | null;
  managementEpoch: number;
  status: string;
  statusMessage: string;
}

export interface SessionVerifyResult {
  id: number;
  username: string;
  balance: number | null;
  status: string;
}

export interface ConnectAccountInput {
  name?: string;
  accessToken: string;
  refreshToken?: string;
  tokenExpiresAt?: number;
  skipModelFetch?: boolean;
}

export interface ConnectAccountResult {
  id: number;
  initialized: boolean;
  sessionStatus?: string;
  sessionMessage?: string;
  message?: string;
  modelInitialization?: string;
  warning?: string;
}

export interface UpdateSessionInput {
  refreshToken?: string;
  tokenExpiresAt?: number;
  clearRefreshToken?: boolean;
}

export interface CredentialUpdateInput {
  accessToken: string;
  refreshToken?: string;
  tokenExpiresAt?: number;
  name?: string;
}

export type RefreshTokenOutcome = 'stored' | 'cleared' | 'unchanged';

export interface CredentialUpdateResult {
  ok: boolean;
  refreshToken?: RefreshTokenOutcome;
}

export interface KeyGroupInfo {
  groupId: number;
  name: string;
  platform: string;
  status: string;
  rate: number | null;
  subscriptionType: string;
  keyCount: number;
}

export interface KeyGroupsResponse {
  groups: KeyGroupInfo[];
  requiresSync: boolean;
  syncedAt?: string;
}

export interface BulkCreateKeysInput {
  groupIds?: number[];
  createMissing?: boolean;
  namePrefix?: string;
}

export interface BulkCreateKeysResult {
  created: Array<{ groupId: number; groupName: string; upstreamId: number }>;
  failed: Array<{ groupName: string; reason: string }>;
  skipped: string[];
  enabledLocal: number;
  syncWarning?: string;
}

export interface TokenUpdateInput {
  name?: string;
  credential?: string;
  enabled?: boolean;
  quota?: number;
  // Empty string clears the upstream expiry (plan §4 UpdateSub2APIKey).
  expiresAt?: string;
}

export interface TokenUpdateResult {
  token: UpstreamToken;
  upstreamSynced?: boolean;
  message?: string;
}

export interface ModelScope {
  mode: 'all' | 'allow' | string;
  allow?: string[];
  exclude?: string[];
}

export interface SourceRules {
  site?: string[];
  account?: string[];
  token?: string[];
}

export interface KeyPolicy {
  id?: number;
  name: string;
  prefix?: string;
  enabled: boolean;
  revoked?: boolean;
  expiresAt?: string;
  siteIds?: number[];
  accountIds?: number[];
  tokenIds?: number[];
  sourceRules?: SourceRules;
  models?: string[];
  scope?: ModelScope;
  minRate?: number;
  maxRate?: number;
  maxRpm: number;
  maxInflight: number;
  budgetMicro: number | null;
  maxRequestMicro: number | null;
  strategy?: string;
  version?: number;
  createdAt?: string;
  lastUsedAt?: string;
}

export interface SourcesSummary {
  sites: number;
  accounts: number;
  tokens: number;
}

export interface KeyItem extends KeyPolicy {
  visibleModelCount: number;
  modelsSummary: string;
  sourcesSummary: SourcesSummary;
}

export interface KeyPreviewHidden {
  model: string;
  reason: string;
}

export interface KeyPreview {
  visible: string[];
  hidden: KeyPreviewHidden[];
  warnings: string[];
}

export interface ModelCatalogModel {
  name: string;
  routeId: number;
  enabled: boolean;
  sources: number;
}

export interface ModelCatalog {
  models: ModelCatalogModel[];
  version: number;
}

export interface KeySourcesToken {
  id: number;
  name: string;
  enabled: boolean;
  hasKey: boolean;
  modelCount: number;
  windowRate: number | null;
  windowRateSource: string;
}

export interface KeySourcesAccount {
  id: number;
  name: string;
  enabled: boolean;
  tokens: KeySourcesToken[];
}

export interface KeySourcesSite {
  id: number;
  name: string;
  platform: string;
  enabled: boolean;
  accounts: KeySourcesAccount[];
}

export interface KeySources {
  sites: KeySourcesSite[];
}

export interface Cooldown {
  scope: string;
  untilAt: string;
  reason?: string;
}

export interface ChannelHealth {
  channelId: number;
  tokenId: number;
  state: string;
  cooldown: Cooldown | null;
}

export interface RouteHealth {
  channels: number;
  enabledChannels: number;
  coolingChannels: number;
  channelStates: ChannelHealth[];
}

export interface ChannelGatewaySettings {
  channelId?: number;
  protocol?: string;
  protocols?: string[];
  weight?: number;
  inputPriceMicro: number | null;
  outputPriceMicro: number | null;
  cacheReadPriceMicro: number | null;
  cacheWritePriceMicro: number | null;
  priceValidUntil?: string;
  priceSource?: string;
}

export interface RouteGatewaySettings {
  strategy?: string;
  maxAttempts: number;
  timeoutSeconds: number;
  allowConversion: boolean;
  allowContinuation: boolean;
  maxContextTokens?: number;
  channels?: ChannelGatewaySettings[];
  version?: number;
}

export interface RouteChannel {
  id: number;
  routeId: number;
  tokenId: number;
  upstreamModel: string;
  priority: number;
  enabled: boolean;
  settings?: ChannelGatewaySettings;
  siteId?: number;
  siteName?: string;
  accountId?: number;
  accountName?: string;
  tokenName?: string;
}

export interface Route {
  id: number;
  name: string;
  strategy: string;
  enabled: boolean;
  createdAt: string;
  settings: RouteGatewaySettings;
  channels?: RouteChannel[];
  health?: RouteHealth;
}

export interface RouteGatewayResponse {
  routeId: number;
  version: number;
  settings: RouteGatewaySettings;
}

export interface Candidate {
  routeId: number;
  channelId: number;
  tokenId: number;
  siteId: number;
  accountId: number;
  model: string;
  upstreamModel: string;
  clientProtocol: string;
  upstreamProtocol: string;
  converted?: boolean;
  priority: number;
  reason: string;
  score?: number;
  // FR-RT-011/014: planner explainability fields; omitempty on the backend, so absent is unknown.
  samples?: number;
  successRate?: number;
  averageTtftMs?: number;
  inputPriceMicro?: number | null;
  outputPriceMicro?: number | null;
  estimatedMicro?: number | null;
}

export interface GatewayPreview {
  routeId: number;
  routeVersion: number;
  model: string;
  protocol: string;
  input: number;
  output: number;
  candidates: Candidate[];
  degraded: boolean;
  noEligibleUpstream: boolean;
  settings: RouteGatewaySettings;
}

export interface ChannelPreview {
  channelId: number;
  tokenId: number;
  upstreamModel: string;
  priority: number;
  enabled: boolean;
  siteId: number;
  siteName: string;
  accountId: number;
  accountName: string;
  tokenName: string;
  declaredProtocols: string[];
  siteEnabled?: boolean;
  accountEnabled?: boolean;
  tokenEnabled?: boolean;
  modelEnabled?: boolean;
  modelAvailable?: boolean;
  supportedProtocols?: string[];
  probes?: Array<{
    protocol: string;
    status: string;
    validUntil: string | null;
    nextAt: string | null;
    errorCode?: string;
  }>;
  cooldown: Cooldown | null;
}

export interface RoutePreview {
  routeId: number;
  model: string;
  strategy: string;
  enabled: boolean;
  version: number;
  channels: ChannelPreview[];
  capturedAt: string;
}

export interface PoolSource {
  siteId: number;
  siteName: string;
  accountId: number;
  accountName: string;
  tokenId: number;
  tokenName: string;
  protocol: string;
  status: string;
  validUntil: string | null;
  errorCode?: string;
}

export interface PoolModel {
  model: string;
  total: number;
  healthy: number;
  reachable: boolean;
  state: string;
  states: Record<string, number>;
  protocols: Record<string, number>;
  sources: PoolSource[];
}

export interface ModelPoolsResponse {
  total: number;
  reachable: number;
  unreachable: number;
  page: number;
  pageSize: number;
  models: PoolModel[];
}

export interface ModelPoolConfig {
  enabled: boolean;
  autoProbe: boolean;
  probeProfile: string;
  probeReasoning: boolean;
  probeContinuation: boolean;
  probeClientProtocols?: string[];
  refreshMinutes: number;
  probeDailyLimit: number;
  probeValidityHours: number;
  probeRatePerMinute: number;
  discoveryDailyLimit: number;
  revalidateBeforeHours: number;
  trafficFreshMinutes: number;
  protocols?: string[];
  strategy?: string;
}

export interface TokenModelPool {
  tokenId: number;
  version: number;
  config: ModelPoolConfig;
  nextRefresh: string | null;
  lastRefresh: string | null;
  lastError: string;
  catalogVersion: number;
  leaseUntil: string | null;
  usage: {
    discoveryToday: number;
    discoveryLimit: number;
    probes: number;
    passed: number;
  };
}

// FR-POOL-024, FR-RT-013: conversion probe counts (by controller/client-to-upstream pair).
export interface ProbeFlowConversion {
  total: number;
  passed: number;
  pending: number;
  failed: number;
  retry: number;
}

export interface ProbeFlowOverview {
  generatedAt: string;
  tokens: number;
  probes: {
    total: number;
    passed: number;
    pending: number;
    failed: number;
    retry: number;
  };
  // FR-POOL-024: omitted by pre-M3 backends; never interpreted as zero.
  conversion?: ProbeFlowConversion;
  failureClasses: Record<string, number>;
  evidence: {
    total: number;
    supported: number;
    unsupported: number;
  };
  lastEventAt: string | null;
  decisionsAvailable: boolean;
}

export interface ProbeFlowMatrixRow {
  model: string;
  protocol: string;
  total: number;
  passed: number;
  failed: number;
  retry: number;
  pending: number;
}

export interface ProbeFlowMatrix {
  generatedAt: string;
  rows: ProbeFlowMatrixRow[];
}

export interface ProbeTimelineItem {
  type: string;
  at: string;
  tokenId: number;
  model?: string;
  protocol?: string;
  // FR-POOL-024: present on conversion probe events; empty/absent on native events.
  clientProtocol?: string;
  tier?: string;
  status?: string;
  decision?: string;
  reason?: string;
  httpStatus?: number;
  errorCode?: string;
  failureClass?: string;
  durationMs?: number;
}

export interface ProbeTimeline {
  items: ProbeTimelineItem[];
  total: number;
  decisionsAvailable: boolean;
}

export interface Usage {
  promptTokens?: number | null;
  completionTokens?: number | null;
  totalTokens?: number | null;
  source?: string;
}

export interface Decision {
  routeId?: number;
  routeVersion?: number;
  capturedAt: string;
  candidates: Candidate[];
  degraded?: boolean;
}

export interface AttemptData {
  siteId?: number;
  upstreamSent?: boolean;
  groupRate?: number | null;
  accountId?: number;
  upstreamModel?: string;
  clientProtocol?: string;
  upstreamProtocol?: string;
  converted?: boolean;
  // FR-PROTO-014: stable gateway diagnostic code for conversion failures; absent otherwise.
  diagnosticCode?: string;
  httpStatus?: number;
  errorCode?: string;
  errorClass?: string;
  durationMs?: number;
  ttftMs?: number;
  bytes?: number;
  usage?: Usage;
  costMicro?: number | null;
  switched?: boolean;
  // M4 (FR-UP-012): management epoch of the account the attempt was routed to.
  managementEpoch?: number;
}

export interface Attempt {
  id?: number;
  requestId: number;
  sequence: number;
  tokenId: number;
  channelId: number;
  status: string;
  data: AttemptData;
}

export interface RequestData {
  keyName?: string;
  keySnapshot?: KeyPolicy;
  model?: string;
  platform?: string;
  protocol?: string;
  stream?: boolean;
  decision: Decision;
  usage?: Usage;
  costSource?: string;
  errorCode?: string;
  httpStatus?: number;
  durationMs?: number;
  attempts?: Attempt[];
}

export interface RequestRecord {
  id: number;
  keyId?: number;
  routeId?: number;
  startedAt: string;
  status: string;
  reservedMicro: number | null;
  settledMicro: number | null;
  upstreamActualCostUsd?: string | null;
  data: RequestData;
  attempts?: Attempt[];
}

export interface RequestListResponse {
  page: number;
  pageSize: number;
  total: number;
  items: RequestRecord[];
}

export interface RequestSummary {
  page: number;
  pageSize: number;
  total: number;
  switched: number;
  byStatus: Record<string, number>;
  reasons: Record<string, number>;
  models: Record<string, number>;
  inputTokens: number;
  outputTokens: number;
  usageKnown: number;
  durationMs: number;
}

export interface StatusResponse {
  name: string;
  version: string;
  database: string;
  capabilities: { gateway: boolean; workers: boolean };
  timeZone: string;
}

export interface GatewaySettings {
  gatePolicy: string;
  capabilitySoftTtl: number;
}

// FR-POOL-038/039: global probe strategy (GET/PUT /admin/settings/probe).
// PUT accepts any subset and returns the full object; invalid values are rejected
// with 400 invalid_probe_settings.
export interface ProbeSettings {
  trafficDelayMinutes: number;
  firstEnabled: boolean;
  firstIntervalSeconds: number;
  firstConcurrency: number;
  firstTimeoutSeconds: number;
  firstSiteRatePerMinute: number;
  firstSiteRatePerHour: number;
  firstKeyDailyLimit: number;
  firstQueueTtlHours: number;
  firstMaxAttempts: number;
  firstRetryDelayMinutes: number;
  firstMaxOutputTokens: number;
  firstValidityHours: number;
}

export interface SchedulerTask {
  name: string;
  state: string;
  available: boolean;
  runs: number;
  lastRunAt: string | null;
  lastDurationMs: number;
  lastError: string;
  nextRunAt: string | null;
  note: string;
}

export interface SchedulerResponse {
  tasks: SchedulerTask[];
  workersEnabled: boolean;
  note: string;
}

// FR-POOL-036/037: admin-maintained alias -> canonical model name mappings. The backend
// stores both sides trimmed and lowercased and returns the list sorted by alias.
export interface ModelNameMapping {
  id: number;
  alias: string;
  target: string;
  createdAt: string;
  updatedAt: string;
}

export interface ModelNameMappingList {
  items: ModelNameMapping[];
  total: number;
}

export interface PlatformDetect {
  platform: string;
  reasons?: string[];
}

export interface DeleteResult {
  ok?: boolean;
  deleted?: boolean;
}

export interface RequestFilters {
  page?: number;
  pageSize?: number;
  keyId?: number;
  status?: string;
  model?: string;
  platform?: string;
  switched?: boolean;
  from?: string;
  to?: string;
}

// ---------------------------------------------------------------------------
// Billing reports (M2, docs/plan-m2.md §4). Amounts are decimal strings or null;
// null means the upstream did not report the value and must never be shown as 0.
// ---------------------------------------------------------------------------

export interface ReportWindow {
  start: string;
  end: string;
  days: number;
  timeZone: string;
}

export type ReportDayState = 'settled' | 'partial' | 'empty' | 'today';
export type ReportGroupKind = 'model' | 'site' | 'account' | 'token' | 'key';

export interface ReportQuery {
  start: string;
  end: string;
  siteId?: number;
  accountId?: number;
  tokenId?: number;
  keyId?: number;
  model?: string;
}

export interface ReportPageQuery extends ReportQuery {
  page?: number;
  pageSize?: number;
}

export interface ProfitSettingsInput {
  dsn?: string;
  groupIds: string[];
  excludedGroupIds: string[];
  excludedUsers: { groupId: string; userId: string }[];
}

export interface ProfitSettings extends Omit<ProfitSettingsInput, 'dsn'> {
  configured: boolean;
}

export interface ProfitAmounts {
  revenueUsd: string | null;
  costUsd: string | null;
  profitUsd: string | null;
}

export interface ProfitReport extends ProfitAmounts {
  status: 'unconfigured' | 'scope_required' | 'unavailable' | 'ok';
  window: { start: string; end: string; timeZone: string };
  excludedByGroupUsd: string | null;
  excludedByUserUsd: string | null;
  days: (ProfitAmounts & { day: string })[];
  groups: { groupId: string; groupName: string; revenueUsd: string | null; excluded: boolean }[];
}

export interface ConsumptionFreshness {
  lastMatchedAt: string | null;
  lastHeartbeatAt: string | null;
  oldestPendingMinutes: number | null;
  nextQueryAt: string | null;
  targetDelaySeconds: number;
  pendingRows: number;
  paused: boolean;
  pauseReasons: string[];
}

export interface ConsumptionProbeSpend {
  actualUsd: string | null;
  listedUsd: string | null;
  calls: number;
  unpriced: number;
  input: number;
  output: number;
  cacheRead: number;
  cacheCreation: number;
}

export interface ConsumptionTotals {
  actualUsd: string | null;
  listedUsd: string | null;
  combinedActualUsd: string | null;
  combinedListedUsd: string | null;
  inputCostUsd: string | null;
  outputCostUsd: string | null;
  cacheReadCostUsd: string | null;
  cacheCreationCostUsd: string | null;
  quotaUnits: number | null;
  requests: number;
  matched: number;
  quotaDerived: number;
  pending: number;
  unknown: number;
  notApplicable: number;
  input: number;
  output: number;
  cacheRead: number;
  cacheCreation: number;
  probe: ConsumptionProbeSpend;
}

export interface ConsumptionDay extends ConsumptionTotals {
  day: string;
  state: ReportDayState;
}

export interface ConsumptionGroup extends ConsumptionTotals {
  kind: ReportGroupKind;
  name: string;
  detail: string;
  id: number;
  siteId: number;
  accountId: number;
  tokenId: number;
  keyId: number;
}

export interface ConsumptionReport {
  window: ReportWindow;
  totals: ConsumptionTotals;
  freshness: ConsumptionFreshness;
  days: ConsumptionDay[];
  models: ConsumptionGroup[];
  sites: ConsumptionGroup[];
  accounts: ConsumptionGroup[];
  tokens: ConsumptionGroup[];
  keys: ConsumptionGroup[];
  generatedAt: string;
}

export interface ConsumptionRecord {
  requestId: number;
  sequence: number;
  day: string;
  model: string;
  siteId: number;
  siteName: string;
  accountId: number;
  accountName: string;
  tokenId: number;
  tokenName: string;
  keyId: number;
  keyName: string;
  status: string;
  queuedAt: string | null;
  matchedAt: string | null;
  actualCostUsd: string | null;
  listedCostUsd: string | null;
  inputCostUsd: string | null;
  outputCostUsd: string | null;
  cacheReadCostUsd: string | null;
  cacheCreationCostUsd: string | null;
  rateMultiplier: string | null;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheCreationTokens: number;
  imageInputTokens: number | null;
  imageOutputTokens: number | null;
  costSource: string;
  costCheck: string;
  reconcileError: string;
}

export interface ConsumptionRecordPage {
  items: ConsumptionRecord[];
  total: number;
  page: number;
  pageSize: number;
}

export interface PricingRate {
  min: string | null;
  max: string | null;
  current: string | null;
  changed: boolean;
}

export interface PricingClass {
  rows: number;
  tokens: number;
  costUsd: string | null;
  weighted: string | null;
  min: string | null;
  max: string | null;
  baseline: string | null;
  baselineAt: string | null;
  current: string | null;
  currentAt: string | null;
  currentEffective: string | null;
  levels: number;
  direction: string;
  change: string | null;
}

export interface PricingConfigured {
  input: string | null;
  output: string | null;
  inputBeforeRate: string | null;
  outputBeforeRate: string | null;
  inputRatio: string | null;
  outputRatio: string | null;
  status: string;
}

export interface PricingUpstream {
  model: string;
  siteId: number;
  siteName: string;
  accountId: number;
  accountName: string;
  tokenId: number;
  tokenName: string;
  rows: number;
  priced: number;
  unpriced: number;
  rate: PricingRate;
  input: PricingClass;
  output: PricingClass;
  cacheRead: PricingClass;
  cacheCreation: PricingClass;
  peerInput: string | null;
  peerOutput: string | null;
  configured: PricingConfigured | null;
  flags: string[];
}

export interface PricingChange {
  model: string;
  siteId: number;
  siteName: string;
  accountId: number;
  accountName: string;
  tokenId: number;
  tokenName: string;
  class: string;
  direction: string;
  from: string | null;
  to: string | null;
  ratio: string | null;
  oldLastAt: string | null;
  newFirstAt: string | null;
  oldRows: number;
  newRows: number;
  newTokens: number;
  longContextRows: number;
}

export interface PricingModel {
  model: string;
  upstreams: number;
  rows: number;
  inputMin: string | null;
  inputMax: string | null;
  outputMin: string | null;
  outputMax: string | null;
  raises: number;
}

export interface PricingTotals {
  rows: number;
  matched: number;
  priced: number;
  unpriced: number;
  pending: number;
  unknown: number;
  notApplicable: number;
  models: number;
  upstreams: number;
  raises: number;
  lowers: number;
  multiLevel: number;
  abovePeers: number;
  aboveConfigured: number;
  rateChanges: number;
}

export interface PricingReport {
  window: ReportWindow;
  totals: PricingTotals;
  changes: PricingChange[];
  upstreams: PricingUpstream[];
  models: PricingModel[];
  generatedAt: string;
}

export interface PricingRecord {
  requestId: number;
  sequence: number;
  day: string;
  startedAt: string | null;
  model: string;
  siteId: number;
  siteName: string;
  accountId: number;
  accountName: string;
  tokenId: number;
  tokenName: string;
  keyId: number;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheCreationTokens: number;
  imageInputTokens: number | null;
  imageOutputTokens: number | null;
  inputCostUsd: string | null;
  outputCostUsd: string | null;
  cacheReadCostUsd: string | null;
  cacheCreationCostUsd: string | null;
  inputPrice: string | null;
  outputPrice: string | null;
  cacheReadPrice: string | null;
  cacheCreationPrice: string | null;
  effectiveInputPrice: string | null;
  effectiveOutputPrice: string | null;
  rateMultiplier: string | null;
  actualCostUsd: string | null;
  listedCostUsd: string | null;
  costCheck: string;
  costSource: string;
  longContext: boolean;
  serviceTier: string;
  billingMode: string;
}

export interface PricingRecordPage {
  items: PricingRecord[];
  total: number;
  page: number;
  pageSize: number;
}

export interface PricingSeriesClass {
  tokens: number;
  costUsd: string | null;
  weighted: string | null;
  min: string | null;
  max: string | null;
}

export interface PricingSeriesDay {
  day: string;
  rows: number;
  input: PricingSeriesClass;
  output: PricingSeriesClass;
  cacheRead: PricingSeriesClass;
  cacheCreation: PricingSeriesClass;
  rateMin: string | null;
  rateMax: string | null;
  longContextRows: number;
}

export interface PricingLevel {
  class: string;
  price: string | null;
  effective: string | null;
  min: string | null;
  max: string | null;
  rows: number;
  tokens: number;
  firstAt: string | null;
  lastAt: string | null;
  minTokens: number;
  maxTokens: number;
  longContextRows: number;
}

export interface PricingSeries {
  model: string;
  window: ReportWindow;
  days: PricingSeriesDay[];
  levels: PricingLevel[];
  generatedAt: string;
}

export interface CacheStats {
  matched: number;
  unpriced: number;
  pending: number;
  unknown: number;
  notApplicable: number;
  unreported: number;
  input: number;
  cacheRead: number;
  cacheCreation: number;
  output: number;
  prompt: number;
  inputCostUsd: string | null;
  outputCostUsd: string | null;
  cacheReadCostUsd: string | null;
  cacheCreationCostUsd: string | null;
  cacheCostUsd: string | null;
  listedCostUsd: string | null;
  grossSavedUsd: string | null;
  writePremiumUsd: string | null;
  netSavedUsd: string | null;
  savingsRows: number;
}

export interface CacheDay extends CacheStats {
  day: string;
  state: ReportDayState;
}

export interface CacheGroup extends CacheStats {
  kind: ReportGroupKind;
  name: string;
  detail: string;
  id: number;
  siteId: number;
  accountId: number;
  tokenId: number;
  keyId: number;
}

export interface CacheReport {
  window: ReportWindow;
  totals: CacheStats;
  freshness: ConsumptionFreshness;
  days: CacheDay[];
  models: CacheGroup[];
  sites: CacheGroup[];
  accounts: CacheGroup[];
  tokens: CacheGroup[];
  keys: CacheGroup[];
  generatedAt: string;
}

export interface CacheTrend {
  window: ReportWindow;
  days: CacheDay[];
  generatedAt: string;
}

export interface BillingScope {
  accountId: number;
  accountName: string;
  siteId: number;
  siteName: string;
  model: string;
  day: string;
  page: number;
  pageSize: number;
  total: number;
  scanCount: number;
  nextAt: string | null;
  lastAt: string | null;
  lastError: string;
  approximate: boolean;
  paused: boolean;
  pausedReason: string;
  cooldownUntil: string | null;
}

export interface BillingSync {
  enabled: boolean;
  freshness: ConsumptionFreshness;
  scopes: BillingScope[];
  generatedAt: string;
}

export interface AccountBillingScopes {
  accountId: number;
  accountName: string;
  options: { pageSize: number };
  paused: boolean;
  pausedReason: string;
  cooldownUntil: string | null;
  scopes: BillingScope[];
}

export interface BillingResumeResult {
  accountId: number;
  resumed: boolean;
  paused: boolean;
}

export interface BillingOptionsResult {
  accountId: number;
  pageSize: number;
}
