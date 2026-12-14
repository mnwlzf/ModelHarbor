import { del, get, patch, post, put, request, withQuery } from './client';
import type {
  Account,
  ChannelHealth,
  DeleteResult,
  GatewayPreview,
  GatewaySettings,
  KeyItem,
  KeyPolicy,
  KeyPreview,
  KeySources,
  ModelCatalog,
  ModelPoolConfig,
  ModelPoolsResponse,
  PlatformDetect,
  ProbeFlowMatrix,
  ProbeFlowOverview,
  ProbeTargetsResponse,
  ProbeTimeline,
  RequestFilters,
  RequestListResponse,
  RequestRecord,
  RequestSummary,
  Route,
  RouteGatewayResponse,
  RouteHealth,
  RoutePreview,
  SchedulerResponse,
  Site,
  SiteOptions,
  StatusResponse,
  SyncJob,
  SyncResponse,
  TokenGatewaySettings,
  TokenModel,
  TokenModelPool,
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
  scheduler: () => get<SchedulerResponse>(`${ADMIN}/scheduler`),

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
  updateAccount: (id: number, input: { name?: string; credential?: string; enabled?: boolean }) =>
    put<{ account: Account }>(`${ADMIN}/accounts/${id}`, input),
  deleteAccount: (id: number) => del<void>(`${ADMIN}/accounts/${id}`),

  listTokens: (accountId: number) =>
    get<{ tokens: UpstreamToken[]; total: number }>(`${ADMIN}/accounts/${accountId}/tokens`),
  createToken: (accountId: number, input: { name: string; credential: string; enabled?: boolean; isDefault?: boolean }) =>
    post<{ token: UpstreamToken }>(`${ADMIN}/accounts/${accountId}/tokens`, input),
  updateToken: (id: number, input: { name?: string; credential?: string; enabled?: boolean }) =>
    put<{ token: UpstreamToken }>(`${ADMIN}/tokens/${id}`, input),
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

  syncAccount: (id: number) => post<SyncResponse>(`${ADMIN}/accounts/${id}/sync`),
  syncSite: (id: number) => post<SyncResponse>(`${ADMIN}/sites/${id}/sync`),
  syncAll: () => post<SyncResponse>(`${ADMIN}/sync`),
  syncJobs: () => get<{ jobs: SyncJob[]; total: number }>(`${ADMIN}/sync-jobs`),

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
  previewKey: (input: Partial<KeyPolicy>) => post<KeyPreview>(`${ADMIN}/downstream-keys/preview`, input),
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
};
