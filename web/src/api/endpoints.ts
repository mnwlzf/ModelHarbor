import { del, get, patch, post, put, request, withQuery } from './client';
import type {
  Account,
  AccountBillingScopes,
  AccountSession,
  BillingOptionsResult,
  BillingResumeResult,
  BillingSync,
  BulkCreateKeysInput,
  BulkCreateKeysResult,
  CacheReport,
  CacheTrend,
  ChannelHealth,
  ConnectAccountInput,
  ConnectAccountResult,
  ConsumptionRecordPage,
  ConsumptionReport,
  CredentialUpdateInput,
  CredentialUpdateResult,
  DeleteResult,
  GatewayPreview,
  GatewaySettings,
  KeyGroupsResponse,
  KeyItem,
  KeyPolicy,
  KeyPreview,
  KeySources,
  ManagementSettings,
  ManagementState,
  ModelCatalog,
  ModelNameMapping,
  ModelNameMappingList,
  ModelPoolConfig,
  ModelPoolsResponse,
  PlatformDetect,
  PricingRecordPage,
  PricingReport,
  PricingSeries,
  ProbeFlowMatrix,
  ProbeFlowOverview,
  ProbeSettings,
  ProbeTargetsResponse,
  ProbeTimeline,
  ProfitReport,
  ProfitSettings,
  ProfitSettingsInput,
  ReportPageQuery,
  ReportQuery,
  RequestFilters,
  RequestListResponse,
  RequestRecord,
  RequestSummary,
  Route,
  RouteGatewayResponse,
  RouteHealth,
  RoutePreview,
  SchedulerResponse,
  SessionVerifyResult,
  Site,
  SiteOptions,
  StatusResponse,
  SyncJobsResponse,
  SyncResponse,
  TokenGatewaySettings,
  TokenModel,
  TokenModelPool,
  TokenUpdateInput,
  TokenUpdateResult,
  UpdateSessionInput,
  UpstreamToken,
} from './types';

const ADMIN = '/api/v1/admin';

export const api = {
  validateAdminToken: (token: string) =>
    request<StatusResponse>(`${ADMIN}/status`, {
      method: 'GET',
      headers: { Authorization: `Bearer ${token}` },
    }, { auth: false }),
  status: () => get<StatusResponse>(`${ADMIN}/status`),
  gatewaySettings: () => get<GatewaySettings>(`${ADMIN}/settings/gateway`),
  updateGatewaySettings: (input: Partial<GatewaySettings>) =>
    put<GatewaySettings>(`${ADMIN}/settings/gateway`, input),
  // FR-POOL-038/039: global probe strategy. PUT accepts any subset of fields.
  probeSettings: () => get<ProbeSettings>(`${ADMIN}/settings/probe`),
  updateProbeSettings: (input: Partial<ProbeSettings>) =>
    put<ProbeSettings>(`${ADMIN}/settings/probe`, input),
  profitReport: (input: { start: string; end: string }) =>
    get<ProfitReport>(withQuery(`${ADMIN}/profit`, input)),
  profitSettings: () => get<ProfitSettings>(`${ADMIN}/profit/settings`),
  updateProfitSettings: (input: ProfitSettingsInput) =>
    put<ProfitSettings>(`${ADMIN}/profit/settings`, input),
  scheduler: () => get<SchedulerResponse>(`${ADMIN}/scheduler`),
  // FR-POOL-036/037: alias -> canonical model name mappings. Every write merges existing
  // routes on the backend and increments the catalog version.
  modelMappings: () => get<ModelNameMappingList>(`${ADMIN}/model-mappings`),
  createModelMapping: (input: { alias: string; target: string }) =>
    post<ModelNameMapping>(`${ADMIN}/model-mappings`, input),
  updateModelMapping: (id: number, input: { alias: string; target: string }) =>
    put<ModelNameMapping>(`${ADMIN}/model-mappings/${id}`, input),
  deleteModelMapping: (id: number) =>
    del<{ deleted: true; id: number }>(`${ADMIN}/model-mappings/${id}`),

  listSites: () => get<{ sites: Site[]; total: number }>(`${ADMIN}/sites`),
  createSite: (input: { name: string; platform: string; baseUrl: string; enabled?: boolean; options?: SiteOptions }) =>
    post<{ site: Site }>(`${ADMIN}/sites`, input),
  detectPlatform: (baseUrl: string) => post<PlatformDetect>(`${ADMIN}/sites/detect`, { baseUrl }),
  updateSite: (
    id: number,
    input: { name?: string; platform?: string; baseUrl?: string; enabled?: boolean; options?: SiteOptions },
  ) => put<{ site: Site }>(`${ADMIN}/sites/${id}`, input),
  deleteSite: (id: number) => del<void>(`${ADMIN}/sites/${id}`),

  listAccounts: (siteId: number) =>
    get<{ accounts: Account[]; total: number }>(`${ADMIN}/sites/${siteId}/accounts`),
  createAccount: (siteId: number, input: { name: string; credential?: string; enabled?: boolean }) =>
    post<{ account: Account }>(`${ADMIN}/sites/${siteId}/accounts`, input),
  verifyAccount: (siteId: number, accessToken: string) =>
    post<SessionVerifyResult>(`${ADMIN}/sites/${siteId}/accounts/verify`, { accessToken }),
  connectAccount: (siteId: number, input: ConnectAccountInput) =>
    post<ConnectAccountResult>(`${ADMIN}/sites/${siteId}/accounts/connect`, input),
  updateAccount: (id: number, input: { name?: string; credential?: string; enabled?: boolean }) =>
    put<{ account: Account }>(`${ADMIN}/accounts/${id}`, input),
  deleteAccount: (id: number) => del<void>(`${ADMIN}/accounts/${id}`),
  accountManagement: (id: number) => get<ManagementState>(`${ADMIN}/accounts/${id}/management`),
  updateAccountManagement: (id: number, input: ManagementSettings) =>
    put<ManagementState>(`${ADMIN}/accounts/${id}/management`, input),
  accountSession: (id: number) => get<AccountSession>(`${ADMIN}/accounts/${id}/session`),
  updateAccountSession: (id: number, input: UpdateSessionInput) =>
    put<AccountSession>(`${ADMIN}/accounts/${id}/session`, input),
  refreshAccountSession: (id: number) =>
    post<AccountSession>(`${ADMIN}/accounts/${id}/session/refresh`),
  updateAccountCredential: (id: number, input: CredentialUpdateInput) =>
    put<CredentialUpdateResult>(`${ADMIN}/accounts/${id}/credential`, input),
  accountKeyGroups: (id: number) => get<KeyGroupsResponse>(`${ADMIN}/accounts/${id}/key-groups`),
  bulkCreateAccountKeys: (id: number, input: BulkCreateKeysInput) =>
    post<BulkCreateKeysResult>(`${ADMIN}/accounts/${id}/keys/bulk`, input),

  listTokens: (accountId: number) =>
    get<{ tokens: UpstreamToken[]; total: number }>(`${ADMIN}/accounts/${accountId}/tokens`),
  createToken: (accountId: number, input: { name: string; credential: string; enabled?: boolean; isDefault?: boolean }) =>
    post<{ token: UpstreamToken }>(`${ADMIN}/accounts/${accountId}/tokens`, input),
  updateToken: (id: number, input: TokenUpdateInput) =>
    put<TokenUpdateResult>(`${ADMIN}/tokens/${id}`, input),
  deleteToken: (id: number) => del<void>(`${ADMIN}/tokens/${id}`),
  tokenSecret: (id: number) => get<{ secret: string }>(`${ADMIN}/tokens/${id}/secret`),
  tokenModels: (id: number) => get<{ models: TokenModel[]; total: number }>(`${ADMIN}/tokens/${id}/models`),
  refreshTokenModels: (id: number) =>
    post<{ models: TokenModel[]; total: number }>(`${ADMIN}/tokens/${id}/models`),
  patchTokenModels: (id: number, input: { names: string[]; enabled: boolean }) =>
    patch<{ models: TokenModel[]; total: number }>(`${ADMIN}/tokens/${id}/models`, input),
  probeTargets: (id: number) => get<ProbeTargetsResponse>(`${ADMIN}/tokens/${id}/probe-targets`),
  tokenGateway: (id: number) => get<TokenGatewaySettings>(`${ADMIN}/tokens/${id}/gateway`),
  updateTokenGateway: (id: number, input: TokenGatewaySettings) =>
    put<TokenGatewaySettings>(`${ADMIN}/tokens/${id}/gateway`, input),
  inspectTokenBilling: (id: number, upstreamId: number) =>
    post<TokenGatewaySettings>(`${ADMIN}/tokens/${id}/inspect-billing`, { upstreamId }),

  syncAccount: (id: number, options: { billing?: boolean } = {}) =>
    post<SyncResponse>(
      withQuery(`${ADMIN}/accounts/${id}/sync`, { billing: options.billing === false ? 'false' : undefined }),
    ),
  syncSite: (id: number) => post<SyncResponse>(`${ADMIN}/sites/${id}/sync`),
  syncAll: () => post<SyncResponse>(`${ADMIN}/sync`),
  syncJobs: () => get<SyncJobsResponse>(`${ADMIN}/sync-jobs`),

  listPools: (query: { page?: number; pageSize?: number; search?: string; reach?: string; siteId?: number } = {}) =>
    get<ModelPoolsResponse>(withQuery(`${ADMIN}/model-pools`, query)),
  tokenModelPool: (tokenId: number) => get<TokenModelPool>(`${ADMIN}/tokens/${tokenId}/model-pool`),
  updateTokenModelPool: (tokenId: number, input: { version: number } & ModelPoolConfig) =>
    put<{ tokenId: number; version: number; config: ModelPoolConfig }>(
      `${ADMIN}/tokens/${tokenId}/model-pool`,
      input,
    ),
  resetProbe: (tokenId: number) =>
    post<{ reset: boolean; tokenId: number; targets: number }>(`${ADMIN}/tokens/${tokenId}/probe-reset`),

  listRoutes: () => get<{ routes: Route[]; total: number }>(`${ADMIN}/routes`),
  routeGateway: (id: number) => get<RouteGatewayResponse>(`${ADMIN}/routes/${id}/gateway`),
  updateRouteGateway: (id: number, input: RouteGatewayResponse['settings']) =>
    put<{ routeId: number; settings: RouteGatewayResponse['settings'] }>(
      `${ADMIN}/routes/${id}/gateway`,
      input,
    ),
  patchRoute: (id: number, enabled: boolean) =>
    patch<{ routeId: number; enabled: boolean }>(`${ADMIN}/routes/${id}`, { enabled }),
  deleteRoute: (id: number) => del<DeleteResult>(`${ADMIN}/routes/${id}`),
  routePreview: (id: number) => post<RoutePreview>(`${ADMIN}/routes/${id}/preview`),
  routeGatewayPreview: (id: number, input: { keyId: number; protocol: string; input: number; output: number }) =>
    post<GatewayPreview>(`${ADMIN}/routes/${id}/gateway-preview`, input),
  routeHealth: (id: number) =>
    get<{ routeId: number; model: string; health: RouteHealth; channels: ChannelHealth[] }>(
      `${ADMIN}/routes/${id}/health`,
    ),
  resetCooldown: (id: number, input: { channelId?: number; scope?: string }) =>
    post<{ reset: boolean; scope: string }>(`${ADMIN}/routes/${id}/cooldown-reset`, input),

  listKeys: () => get<KeyItem[]>(`${ADMIN}/downstream-keys`),
  getKey: (id: number) => get<{ key: KeyPolicy }>(`${ADMIN}/downstream-keys/${id}`),
  createKey: (input: KeyPolicy) =>
    post<{ key: KeyPolicy; secret: string }>(`${ADMIN}/downstream-keys`, input),
  updateKey: (id: number, input: KeyPolicy) =>
    put<{ key: KeyPolicy }>(`${ADMIN}/downstream-keys/${id}`, input),
  patchKey: (id: number, input: { enabled?: boolean; revoke?: boolean }) =>
    patch<{ key: KeyPolicy }>(`${ADMIN}/downstream-keys/${id}`, input),
  deleteKey: (id: number) => del<DeleteResult>(`${ADMIN}/downstream-keys/${id}`),
  revealKeySecret: (id: number) => get<{ secret: string }>(`${ADMIN}/downstream-keys/${id}/secret`),
  rotateKey: (id: number) => post<{ secret: string }>(`${ADMIN}/downstream-keys/${id}/rotate`),
  previewKey: (input: Partial<KeyPolicy>, signal?: AbortSignal) =>
    request<KeyPreview>(`${ADMIN}/downstream-keys/preview`, {
      method: 'POST',
      body: JSON.stringify(input),
      signal,
    }),
  modelCatalog: () => get<ModelCatalog>(`${ADMIN}/model-catalog`),
  keySources: () => get<KeySources>(`${ADMIN}/key-sources`),

  listRequests: (filters: RequestFilters = {}) =>
    get<RequestListResponse>(withQuery(`${ADMIN}/requests`, filters)),
  requestSummary: (filters: RequestFilters = {}) =>
    get<RequestSummary>(withQuery(`${ADMIN}/requests/summary`, filters)),
  requestDetail: (id: number) => get<RequestRecord>(`${ADMIN}/requests/${id}`),

  probeFlowOverview: () => get<ProbeFlowOverview>(`${ADMIN}/probe-flow/overview`),
  probeFlowMatrix: () => get<ProbeFlowMatrix>(`${ADMIN}/probe-flow/matrix`),
  probeFlowTimeline: (query: { limit?: number; tokenId?: number } = {}) =>
    get<ProbeTimeline>(withQuery(`${ADMIN}/probe-flow/timeline`, query)),

  // M2 billing reports (plan-m2 §4). Read-only; none of these triggers an upstream call.
  consumption: (query: ReportQuery) =>
    get<ConsumptionReport>(withQuery(`${ADMIN}/consumption`, query)),
  consumptionRecords: (query: ReportPageQuery) =>
    get<ConsumptionRecordPage>(withQuery(`${ADMIN}/consumption/records`, query)),
  pricing: (query: ReportQuery) => get<PricingReport>(withQuery(`${ADMIN}/pricing`, query)),
  pricingRecords: (query: ReportPageQuery) =>
    get<PricingRecordPage>(withQuery(`${ADMIN}/pricing/records`, query)),
  pricingSeries: (query: ReportQuery & { model: string }) =>
    get<PricingSeries>(withQuery(`${ADMIN}/pricing/series`, query)),
  cache: (query: ReportQuery) => get<CacheReport>(withQuery(`${ADMIN}/cache`, query)),
  cacheTrend: (query: ReportQuery & { limit?: number }) =>
    get<CacheTrend>(withQuery(`${ADMIN}/cache/trend`, query)),
  billingSync: () => get<BillingSync>(`${ADMIN}/billing-sync`),
  accountBillingScopes: (id: number) =>
    get<AccountBillingScopes>(`${ADMIN}/accounts/${id}/billing-scopes`),
  resumeAccountBilling: (id: number) =>
    post<BillingResumeResult>(`${ADMIN}/accounts/${id}/billing-resume`),
  updateAccountBillingOptions: (id: number, pageSize: number) =>
    put<BillingOptionsResult>(`${ADMIN}/accounts/${id}/billing-options`, { pageSize }),
};
