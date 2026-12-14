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
}

export interface Account {
  id: number;
  siteId: number;
  name: string;
  enabled: boolean;
  createdAt: string;
  siteName?: string;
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

export interface SyncResponse {
  results: SyncResult[];
  total: number;
  failed: number;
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
  accountId?: number;
  upstreamModel?: string;
  clientProtocol?: string;
  upstreamProtocol?: string;
  converted?: boolean;
  httpStatus?: number;
  errorCode?: string;
  errorClass?: string;
  durationMs?: number;
  ttftMs?: number;
  bytes?: number;
  usage?: Usage;
  costMicro?: number | null;
  switched?: boolean;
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
  switched?: boolean;
  from?: string;
  to?: string;
}
