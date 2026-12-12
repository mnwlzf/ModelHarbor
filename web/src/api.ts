import type {ModelScope} from './modelmatch.ts';

// 模型范围与 Go 的 domain.ModelScope 同构，定义在 modelmatch.ts（纯函数、零依赖，
// 前端本地预览和 node --test 都要直接用它）。这里只做再导出，避免两套定义漂移。
export type {ModelScope};
// 来源名字规则：与模型规则同一套语法（精确 / `*?` 通配 / `re:` 正则）。命中即授权，
// 之后新增的站点/账号/Key 自动进入授权范围，不需要再来勾一次。
export type SourceRules = {site?:string[];account?:string[];token?:string[]};

// models 是授权维度之一：空数组表示不限模型，非空时与 siteIds/accountIds/tokenIds 取交集。
// scope 是新版的模式化授权（glob / re: 正则），存在时压过 models；version 用于 PUT 乐观锁。
export type KeyPolicy = {id:number;name:string;prefix:string;enabled:boolean;revoked:boolean;expiresAt:string;siteIds:number[];accountIds:number[];tokenIds:number[];sourceRules?:SourceRules;models:string[];scope?:ModelScope|null;version?:number;minRate:number|null;maxRate:number|null;strategy:string;maxRpm:number;maxInflight:number;budgetMicro:number|null;maxRequestMicro:number|null;createdAt:string};
// 来源摘要：站点 / 账号 / 上游 Key 各多少个。disabled 是可选扩展字段，
// 缺省时前端用 /key-sources 自行统计停用项。
export type DownstreamKeySourcesSummary = {sites:number;accounts:number;tokens:number;disabled?:number};
// 列表行在策略之外附带：密钥是否还能再次查看、已发起请求数、已占用额度（预占 + 已结算），
// 以及列表展示需要的新字段（都可选，旧后端不返回时按缺省降级）。
export type DownstreamKey = KeyPolicy & {hasSecret:boolean;requestCount:number;usedMicro:number;version?:number;lastUsedAt?:string;visibleModelCount?:number;modelsSummary?:string;sourcesSummary?:DownstreamKeySourcesSummary};

// —— 模型目录 / 预览 / 来源树（分发 Key 页，契约见任务书） ——
// 模型目录：一次拉全量，前端按来源选择和模型规则本地实时求值，输入过程中不发请求。
export type ModelCatalogSource = {tokenId:number;accountId:number;siteId:number;tokenName:string;accountName:string;siteName:string;enabled:boolean;hasKey:boolean;modelEnabled:boolean;modelAvailable:boolean;billingValid:boolean;effectiveRate:number|null;windowRate?:number|null;windowRateSource?:string;protocols?:string[];streaming?:boolean};
export type ModelCatalogEntry = {name:string;routeId:number;enabled:boolean;sources?:ModelCatalogSource[]};
export type ModelCatalog = {version:number;builtAt?:string;models:ModelCatalogEntry[]};
// 预览：服务端用同一套规则算出可见 / 不可见模型，visible.tokens 是该模型可用的上游 Key。
export type PreviewVisibleModel = {name:string;routeId:number;tokens?:number[];streaming?:boolean};
export type PreviewHiddenModel = {name:string;routeId?:number;reason:string};
export type KeyPreview = {version:number;visible:PreviewVisibleModel[];hidden:PreviewHiddenModel[];warnings?:string[]};
// 可见数量：本地实时求值和「可见 12 / 不可见 5」都读这个形状。
export type VisibleModelCount = {visible:number;hidden:number;total:number};
// 来源树：站点 → 账号 → 上游 Key。windowRate / windowRateSource 是这把 Key 参与倍率
// 窗口判定时用的倍率及其来源（log / snapshot / effective），口径见
// internal/domain/ratewindow.go；windowRate 为 null 表示没有证据，设了窗口时按超范围处理。
export type KeySourceToken = {id:number;name:string;enabled:boolean;hasKey:boolean;models?:number;availableModels?:number;windowRate?:number|null;windowRateSource?:string};
export type KeySourceAccount = {id:number;name:string;enabled:boolean;tokens?:KeySourceToken[]};
export type KeySourceSite = {id:number;name:string;enabled:boolean;platform?:string;accounts?:KeySourceAccount[]};
export type KeySources = {sites:KeySourceSite[]};
// logRate / logRateAt / logRateMatchedAt 是上游用量日志对账得到的实际倍率（logRateAt 是
// 那笔上游调用的时间，logRateMatchedAt 是对账匹配到它的时间）；snapshotRate 是最近一次
// 管理快照里该 Key 所在分组的价格。倍率窗口按「日志倍率（24 小时内）→ 快照倍率 → 实际倍率」
// 判定，口径见 internal/domain/ratewindow.go。
export type TokenGatewaySettings = {billingMode:string;billingSource:string;groupId:string;groupRate:number|null;effectiveRate:number|null;validUntil:string;maxAccountInflight:number;maxKeyInflight:number;logRate?:number|null;logRateAt?:string;logRateMatchedAt?:string;snapshotRate?:number|null};
export type ChannelGatewaySettings = {channelId:number;protocol:string;protocols?:string[];weight:number;inputPriceMicro:number|null;outputPriceMicro:number|null;cacheReadPriceMicro:number|null;cacheWritePriceMicro:number|null;priceValidUntil:string;priceSource:string};
export type RouteGatewaySettings = {version:number;allowConversion:boolean;allowContinuation?:boolean;maxContextTokens?:number;strategy:string;maxAttempts:number;timeoutSeconds:number;channels:ChannelGatewaySettings[]};
export type GatewayCooldown={scope:string;until:string;reason:string};
export type CooldownReset={id:number;routeId:number;channelId:number;scope:string;until:string;reason:string;resetAt:string};
export type RouteHealthResult={decision:GatewayDecision;resets:CooldownReset[]};
export type GatewayCandidate = {cooldowns?:GatewayCooldown[];conversion?:boolean;pinned?:boolean;upstreamProtocol:string;channel:Channel;settings:ChannelGatewaySettings;tokenSettings:TokenGatewaySettings;eligible:boolean;reason:string;score:number;expectedMicro:number|null;reserveMicro:number|null;successRate:number;samples:number;averageTtftMs:number;inflight:number;cooldownUntil:string;windowRate?:number|null;windowRateSource?:string};
// rateBounds 是这把分发 Key 在请求当时的实际倍率上下限（随决策一起落库），min/max 为 null
// 表示当时没设。整段缺失表示这条记录早于该快照：前端显示「上下限未记录」，绝不用 Key
// 当前的设置去补。
export type GatewayDecision = {requiredCapabilities?:string[];routeVersion:number;routeId:number;model:string;protocol:string;strategy:string;capturedAt:string;candidates:GatewayCandidate[];rateBounds?:{min:number|null;max:number|null}|null};
// 上游按输入 / 输出 / 缓存读 / 缓存写分段计价：四段之和 = 标准费用（listedCostUsd），
// 标准费用 × 倍率（rateMultiplier）= 实际计费（actualCostUsd）。金额是十进制字符串，
// null 表示上游没有提供这一项，页面只能显示为未知，绝不补 0；costCheck 是后端的自检
// 结论（ok / components_mismatch / rate_mismatch / incomplete），用来解释账对不上的原因。
export type UpstreamBilling={status:string;source:string;requestId:string;matchedAt:string;input:number|null;output:number|null;cacheRead:number|null;cacheCreation:number|null;inputCostUsd?:string|null;outputCostUsd?:string|null;cacheReadCostUsd?:string|null;cacheCreationCostUsd?:string|null;actualCostUsd:string|null;listedCostUsd:string|null;rateMultiplier?:string|null;costCheck?:string;quotaUnits:number|null;costSource:string;reconcileError:string;nextAttemptAt:string};
export type BillingSyncAccount={cacheRecords:number;scanningScopes:number;approximateScopes:number;checkpointAt:string;accountReads:number;originReads:number;pageSize:number;siteId:number;siteName:string;accountId:number;accountName:string;pending:number;matched:number;paused:number;lastPageAt:string;nextAllowedAt:string;cooldownUntil:string;lastError:string};
export type Usage = {input:number|null;output:number|null;cacheRead:number|null;cacheWrite:number|null;source:string};
export type RequestAttemptSummary = {siteName:string;accountName:string;tokenName:string;upstreamModel:string;upstreamProtocol:string;durationMs:number;ttftMs:number|null;usage:Usage;upstreamBilling:UpstreamBilling};
export type ProxyRequest = {routeSnapshot?:RouteGatewaySettings;lastAttempt?:RequestAttemptSummary;id:string;keyId:number;keyName:string;routeId:number;model:string;protocol:string;stream:boolean;status:string;httpStatus:number;errorCode:string;startedAt:string;finishedAt:string;durationMs:number;attemptCount:number;usage:Usage;upstreamBilling:UpstreamBilling;costMicro:number|null;costSource:string;reservedMicro:number;decision:GatewayDecision};
export type ProxyAttempt = {upstreamProtocol:string;requestId:string;sequence:number;siteId:number;accountId:number;tokenId:number;channelId:number;siteName:string;accountName:string;tokenName:string;upstreamModel:string;protocol:string;status:string;httpStatus:number;reason:string;startedAt:string;finishedAt:string;durationMs:number;ttftMs:number|null;upstreamRequestId:string;upstreamClientRequestId:string;responseBytes:number;usage:Usage;upstreamBilling:UpstreamBilling;costMicro:number|null;costSource:string;decision:GatewayDecision};
export type RequestPage = {items:ProxyRequest[];total:number;page:number;pageSize:number};
// 与 /requests 同一套筛选的总览：状态分布、失败原因与模型前几名、耗时分位、
// 上游实报的用量合计。后端只给原始计数，分类与文案在 web/src/request-summary.ts。
export type RequestSummaryBucket = {name:string;count:number};
export type RequestSummary = {total:number;switched:number;byStatus:RequestSummaryBucket[];reasons:RequestSummaryBucket[];models:RequestSummaryBucket[];durationMs:{p50:number;p95:number;max:number;sampled:number};usage:{input:number;output:number;cacheRead:number;cacheCreation:number;reported:number}};
export type RequestDetail = {request:ProxyRequest;attempts:ProxyAttempt[]};
export const strategies=[{value:'priority',label:'顺序优先'},{value:'round_robin',label:'分层轮询'},{value:'cost_first',label:'成本优先'},{value:'stable_first',label:'稳定优先'},{value:'balanced',label:'智能均衡'},{value:'fair_share',label:'均匀分摊（按请求）'}];
export const protocolOptions=[{value:'chat',label:'Chat Completions'},{value:'messages',label:'Messages'},{value:'responses',label:'Responses'},{value:'gemini',label:'Gemini 原生'}];
export const money=(n:number|null|undefined)=>n==null?'未知':(n/1e6).toLocaleString('zh-CN',{maximumFractionDigits:6});
export const num=(n:number|null|undefined)=>n==null?'未知':n.toLocaleString();
export const reasonLabels:Record<string,string>={model_probe_required:'模型与协议需要有效探测',catalog_unavailable:'上游目录暂不可用',catalog_invalid:'上游目录格式无效',endpoint_unavailable:'上游端点不可用',channel_disabled:'此路由候选已停用',protocol_conversion_unsupported:'请求包含无法转换的协议字段',upstream_response_conversion_failed:'上游响应无法准确转换',upstream_stream_conversion_failed:'流式响应无法准确转换',upstream_temporary_failure:'上游临时故障冷却',cost_requires_known_price:'成本优先要求有效价格',cost_reliability_below_floor:'成功率低于成本策略门槛',downstream_key_disabled:'分发 Key 已失效',eligible:'符合条件',route_not_allowed:'未授权此路由',route_disabled:'路由停用',site_disabled:'站点停用',account_disabled:'账号停用',key_disabled:'Key 停用或无密钥',model_manually_disabled:'模型手动停用',site_not_allowed:'站点不在授权范围',account_not_allowed:'账号不在授权范围',source_not_allowed:'来源不在授权范围（勾选与名字规则都未命中）',upstream_key_not_allowed:'上游 Key 不在授权范围',subscription_not_supported:'订阅 Key 暂不参与',billing_mode_unverified:'计费类型未核验',billing_metadata_expired:'计费信息已过期',protocol_not_supported:'不支持此协议',already_attempted:'此请求已尝试',effective_rate_unknown:'实际倍率未知',effective_rate_below_minimum:'实际倍率低于下限',effective_rate_above_maximum:'实际倍率超过上限',model_not_confirmed:'模型未确认',model_not_available:'模型不可用',request_cost_limit:'超过单次请求费用上限',budget_requires_known_price:'额度限制要求已知价格',upstream_concurrency_full:'账号或 Key 并发已满',upstream_auth_rejected:'上游鉴权拒绝 / Key 冷却',upstream_rate_limited:'上游限流 / 账号冷却',upstream_transport_unknown:'网络异常，结果未知',upstream_stream_incomplete:'流意外中断',upstream_http_error:'上游 HTTP 错误',request_cancelled:'请求取消',no_eligible_upstream:'没有符合条件的候选',process_restarted_outcome_unknown:'进程重启，结果未知'};
Object.assign(reasonLabels,{request_capability_unverified:'本次所需能力尚未验证，请在上游 Key 管理开启对应验证',request_capability_failed:'该通道对此能力有过失败记录，已暂时绕开',probe_feature_not_observed:'未观察到要求的完整功能，未记为通过',probe_tool_context_expired:'工具验证上下文已过期，将重新验证',native_protocol_required:'此请求需要匹配的原生协议来源'});
Object.assign(reasonLabels,{continuation_state_unavailable:'会话状态不存在、已过期或原来源已变化',continuation_source_mismatch:'会话只能由原Key与原模型继续',continuation_not_enabled:'此模型尚未允许Responses会话续接',continuation_context_limit:'续接上下文超过配置预算'});
// Gateway-side codes that reach the client unchanged. Without these the log and
// routing pages showed the raw English identifier.
Object.assign(reasonLabels,{budget_exceeded:'额度已用尽，请充值或调整额度',key_budget_exhausted:'Key 额度已用尽',key_limit_or_budget_exceeded:'Key 额度或限额已用尽',request_deadline_exceeded:'网关等待上游超时',candidate_stale:'候选在发送前已失效，已改用其它候选',candidate_retry_exhausted:'候选重试次数已用尽',attempt_log_unavailable:'请求记录写入失败',request_log_finalize_failed:'请求记录收尾失败',cost_overflow:'费用估算溢出',upstream_key_gone:'该 Key 在上游已不存在',upstream_forbidden:'上游拒绝此操作（权限不足）',billing_manual_locked:'此 Key 的计费由人工设定，自动核验不会覆盖'});
// 输入媒体相关的新码：请求形状超限、跨协议转不了、能力被拒三者语义不同，
// 界面必须分别说清楚，不能都归成"渠道不可用"。
Object.assign(reasonLabels,{media_too_large:'单次请求图片过多或过大（上限 8 张 / 16 MiB）',media_conversion_unsupported:'该协议组合暂不支持图片转换',image_capability_unsupported:'该模型的当前渠道不支持图片输入',capability_unsupported:'当前没有支持该能力的渠道',capability_temporarily_failed:'该能力刚被上游拒绝，已暂时熔断'});
export const reasonText=(v:string)=>reasonLabels[v]||v||'—';

// Manual "sync now" returns short machine labels per account. They used to be
// concatenated straight into the toast, so an operator read "sync_failed".
const syncErrorLabels:Record<string,string>={sync_busy:'该账号正在同步，请稍后重试',sync_disabled:'账号、Key 或站点已停用',sync_unsupported:'该平台不支持自动同步',management_identity_changed:'上游身份已变化，请重新验证管理凭证',cancelled:'已取消',sync_failed:'同步失败，请查看账号详情'};
export const syncErrorText=(v?:string)=>v?(syncErrorLabels[v]||v):'未知原因';

export type SiteOptions = {proxyUrl:string;apiEndpoints:{url:string;enabled:boolean}[];customHeaders:{key:string;value:string}[];customHeadersOverrideRequestHeaders:boolean;paramOverride:Record<string,unknown>|null;globalWeight:number;autoProbeDefault?:boolean};
export type Site = SiteOptions & { id:number;name:string;platform:string;baseUrl:string;enabled:boolean;accountCount:number;keyCount:number;balance:number|null;balanceSyncedAt:string;balanceAccounts:number;todayCost:number|null;todayCostPartial:boolean;createdAt:string };
export type Account = {id:number;siteId:number;name:string;enabled:boolean;hasManagementToken:boolean;keyCount:number;balance:number|null;todayCost:number|null;costSyncedAt:string;createdAt:string};
export type AccountToken = {id:number;accountId:number;name:string;enabled:boolean;isDefault:boolean;hasKey:boolean;secretHint:string;siteName:string;groupId:number|null;groupName:string;groupPlatform:string;groupRate:number|null;upstreamId:number;upstreamStatus:string;upstreamExpiresAt:string;quota:number|null;quotaUsed:number|null;upstreamSyncedAt:string;updatedAt:string;createdAt:string;logRate:number|null;logRateAt:string;logRateMatchedAt:string;snapshotRate:number|null;rateDrift:boolean};
export type TokenModel = {name:string;enabled:boolean;available:boolean};
export type TokenModelCatalog = {models:string[];entries:TokenModel[]};
export type Channel = {autoManaged?:boolean;verifiedProtocols?:string[];disabled:boolean;position:number;id?:number;tokenId:number;siteId:number;accountId:number;siteName:string;accountName:string;tokenName:string;upstreamModel:string;priority:number};
export type Route = {managed?:boolean;version:number;id:number;name:string;strategy:string;enabled:boolean;channels:Channel[]};
export type Candidate = {tokenId:number;accountId:number;accountName:string;tokenName:string;siteId:number;siteName:string;platform:string;upstreamModel:string;priority:number;eligible:boolean;reason:string};
export type Decision = {routeId:number;model:string;strategy:string;candidates:Candidate[]};
export type SyncJob = {id:string;scope:string;status:string;pages:number;read:number;inserted:number;errorCode:string};
// timeZone 是服务端配置的业务时区（MODELHARBOR_BUSINESS_ZONE）：页面所有时间
// 渲染、日期筛选与"今日"都按它算，不跟浏览器时区走。
export type Status = {name:string;version:string;database:string;capabilities:{platform:string;models:boolean;logCollection:boolean;reserved?:boolean}[];timeZone?:{name:string;offsetMinutes:number;today:string}};


export const session = {get:()=>sessionStorage.getItem('modelharbor.admin')||'',set:(v:string)=>sessionStorage.setItem('modelharbor.admin',v),clear:()=>sessionStorage.removeItem('modelharbor.admin')};

// 后端统一错误体：{"error":{"code":"version_conflict","message":"..."}}。
// 状态码和 code 必须留下来：PUT 分发 Key 的 409 冲突要单独提示「已被别人修改」，
// 只留 message 会把乐观锁冲突和普通校验失败混成同一条 Toast。
export class ApiError extends Error {
  readonly status:number;
  readonly code:string;
  constructor(message:string,status:number,code:string){super(message);this.name='ApiError';this.status=status;this.code=code;}
}

function errorBody(data:unknown):{message:string;code:string}{
  if(!data||typeof data!=='object')return {message:'',code:''};
  const body=data as {error?:{message?:unknown;code?:unknown};message?:unknown;code?:unknown};
  const nested=body.error;
  if(nested&&typeof nested==='object')return {message:typeof nested.message==='string'?nested.message:'',code:typeof nested.code==='string'?nested.code:''};
  return {message:typeof body.message==='string'?body.message:'',code:typeof body.code==='string'?body.code:''};
}

// 乐观锁冲突：409，或错误码里带 version_conflict（route_version_conflict 等变体）。
export const isVersionConflict=(err:unknown)=>err instanceof ApiError&&(err.status===409||err.code.includes('version_conflict'));

export async function api<T>(path:string,init:RequestInit={}):Promise<T> {
  const res=await fetch(`/api/v1/admin${path}`,{...init,headers:{'Content-Type':'application/json',Authorization:`Bearer ${session.get()}`,...init.headers}});
  if(!res.ok){const data:unknown=await res.json().catch(()=>null);const parsed=errorBody(data);if(res.status===401){session.clear();window.dispatchEvent(new Event('modelharbor.logout'));}throw new ApiError(parsed.message||'请求未完成，请稍后重试',res.status,parsed.code);}
  return res.json() as Promise<T>;
}

// CSV 导出不能被 JSON 解析；错误处理与 api() 保持一致，避免导出时静默失败。
export async function apiBlob(path:string):Promise<Blob> {
  const res=await fetch(`/api/v1/admin${path}`,{headers:{Authorization:`Bearer ${session.get()}`}});
  if(!res.ok){const data:unknown=await res.json().catch(()=>null);const parsed=errorBody(data);if(res.status===401){session.clear();window.dispatchEvent(new Event('modelharbor.logout'));}throw new ApiError(parsed.message||'导出未完成，请稍后重试',res.status,parsed.code);}
  return res.blob();
}

// —— 探测流程（契约 docs/probe-flow-contract.md §5） ——
export type ProbeFlowKeySummary = {siteId:number;siteName:string;accountId:number;accountName:string;tokenId:number;tokenName:string;tier:string;queueLen:number;overdueCount:number;discoveryUsed:number;discoveryLimit:number;revalidationToday:number;ratePerMinute:number;rateUsedLastMinute:number;blockedBy:string;blockedByText:string;nextActionAt:string;lastEventAt:string;okLastHour:number;accountFailedLastHour:number;modelFailedLastHour:number};
export type ProbeFlowOverview = {generatedAt:string;keys:ProbeFlowKeySummary[]};
export type ProbeFlowMatrixAccount = {accountId:number;name:string;tokenIds:number[]};
export type ProbeFlowMatrixCell = {model:string;accountId:number;tokenId:number;state:string;failureClass:string;lastError:string;errorText:string;verifiedAt:string;dueAt:string};
export type ProbeFlowMatrix = {models:string[];accounts:ProbeFlowMatrixAccount[];cells:ProbeFlowMatrixCell[]};
export type ProbeFlowTimelineItem = {kind:string;at:string;tokenId:number;tokenName:string;model:string;tier:string;status:string;httpStatus:number;failureClass:string;errorCode:string;durationMs:number;decision:string;reason:string;reasonText:string;queueLen:number;id:number;inputTokens:number;outputTokens:number;cacheReadTokens:number;cacheWriteTokens:number;costUsd:string;rateMultiplier:string;costSource:string};
export type ProbeFlowTimeline = {items:ProbeFlowTimelineItem[]};
export type ProbeFlowEvent = ProbeFlowTimelineItem & {siteId?:number;accountId?:number;upstreamProtocol?:string;clientProtocol?:string;feature?:string;startedAt?:string;finishedAt?:string;requestBytes?:number;responseBytes?:number;stateBefore?:string;stateAfter?:string;visitId?:number;detail:string};

export type BillingScope={model:string;day:string;page:number;pageSize:number;total:number;completedRounds:number;checkpointAt:string;checkpointId:number;headAt:string;headId:number;tailAt:string;tailId:number;nextAt:string;lastAt:string;status:string;lastError:string};
export type BillingScopePage={items:BillingScope[];total:number;page:number;pageSize:number};

// 金额接口同样带回分段成本：每一项都是十进制字符串或 null（上游没给 = 未知，不能补 0）。
// 四段之和等于标准费用，标准费用 × 记录级倍率等于实际费用；记录级另有 costCheck。
// 旧账本行可能整段没有这些键，所以按可选声明，缺省一律当未知渲染。
// probe 是探测调用的那一份：探测同样被上游计费，所以 combined* 才是账单合计，
// 而 actualUsd / matched / pending 仍然只说下游业务流量。
export type ConsumptionProbeSpend={actualUsd:string|null;listedUsd:string|null;calls:number;unpriced:number;input:number;output:number;cacheRead:number;cacheCreation:number};
export type ConsumptionTotals={actualUsd:string|null;listedUsd:string|null;combinedActualUsd?:string|null;combinedListedUsd?:string|null;probe?:ConsumptionProbeSpend;inputCostUsd?:string|null;outputCostUsd?:string|null;cacheReadCostUsd?:string|null;cacheCreationCostUsd?:string|null;quotaUnits:number|null;requests:number;matched:number;quotaDerived:number;pending:number;unknown:number;notApplicable:number;input:number;output:number;cacheRead:number;cacheCreation:number};
export type ConsumptionDay={day:string;actualUsd:string|null;listedUsd:string|null;combinedActualUsd?:string|null;combinedListedUsd?:string|null;probe?:ConsumptionProbeSpend;inputCostUsd?:string|null;outputCostUsd?:string|null;cacheReadCostUsd?:string|null;cacheCreationCostUsd?:string|null;requests:number;matched:number;quotaDerived:number;pending:number;unknown:number;notApplicable:number;input:number;output:number;cacheRead:number;cacheCreation:number;state:string};
export type ConsumptionGroup={actualUsd:string|null;listedUsd:string|null;combinedActualUsd?:string|null;combinedListedUsd?:string|null;probe?:ConsumptionProbeSpend;inputCostUsd?:string|null;outputCostUsd?:string|null;cacheReadCostUsd?:string|null;cacheCreationCostUsd?:string|null;kind:string;name:string;detail:string;id:number;siteId:number;accountId:number;tokenId:number;keyId:number;matched:number;quotaDerived:number;pending:number;unknown:number;notApplicable:number;input:number;output:number;cacheRead:number;cacheCreation:number};
export type ConsumptionFreshness={lastMatchedAt:string;lastCollectionAt:string;oldestPendingAt:string;nextAttemptAt:string;pending:number;pausedAccounts:number;targetSeconds:number};
export type ConsumptionReport={window:{start:string;end:string;days:number;timeZone:string};totals:ConsumptionTotals;freshness:ConsumptionFreshness;days:ConsumptionDay[];models:ConsumptionGroup[];sites:ConsumptionGroup[];accounts:ConsumptionGroup[];tokens:ConsumptionGroup[];keys:ConsumptionGroup[];generatedAt:string};
export type ConsumptionRecord={actualUsd:string|null;listedUsd:string|null;inputCostUsd?:string|null;outputCostUsd?:string|null;cacheReadCostUsd?:string|null;cacheCreationCostUsd?:string|null;rateMultiplier?:string|null;costCheck?:string;quotaUnits:number|null;input:number|null;output:number|null;cacheRead:number|null;cacheCreation:number|null;requestId:string;day:string;matchedAt:string;model:string;siteName:string;accountName:string;tokenName:string;keyName:string;status:string;costSource:string;siteId:number;accountId:number;tokenId:number;keyId:number;sequence:number};
export type ConsumptionRecordPage={items:ConsumptionRecord[];total:number;page:number;pageSize:number};

// —— 缓存报表（docs/cache-report.md） ——
// 与金额接口共用同一份上游账本、同一段窗口与同一组筛选；区别只是它关心
// 提示侧三段 token（未命中输入 / 缓存写 / 缓存读）与这两类缓存的费用。
// 命中率不在后端存成浮点：它是 cacheRead / prompt 两个整数的比，页面用同一个
// helper 求值，避免「百分比」和它依据的计数互相打架。金额仍是十进制字符串，
// null = 上游没报，绝不补 0；收益为负是真实结果（写入溢价超过命中节省）。
export type CacheStats={matched:number;unpriced:number;pending:number;unknown:number;notApplicable:number;unreported:number;input:number;cacheRead:number;cacheCreation:number;output:number;prompt:number;inputCostUsd:string|null;outputCostUsd:string|null;cacheReadCostUsd:string|null;cacheCreationCostUsd:string|null;cacheCostUsd:string|null;listedCostUsd:string|null;grossSavedUsd:string|null;writePremiumUsd:string|null;netSavedUsd:string|null;savingsRows:number};
export type CacheGroup=CacheStats&{kind:string;name:string;detail:string;id:number;siteId:number;accountId:number;tokenId:number;keyId:number};
export type CacheDay=CacheStats&{day:string;state:string};
export type CacheReport={window:{start:string;end:string;days:number;timeZone:string};totals:CacheStats;freshness:ConsumptionFreshness;days:CacheDay[];models:CacheGroup[];sites:CacheGroup[];accounts:CacheGroup[];tokens:CacheGroup[];keys:CacheGroup[];generatedAt:string};

export type ModelPoolConfig={version:number;enabled:boolean;autoProbe:boolean;probeProfile?:string;probeClientProtocols?:string[];probeReasoning?:boolean;probeContinuation?:boolean;refreshMinutes:number;probeRatePerMinute:number;probeDailyLimit:number;probeValidityHours:number;trafficFreshMinutes?:number;protocols:string[];strategy:string;nextRefresh:string;lastRefresh:string;lastError:string;todayProbeRequests:number};

// —— 价格核查（契约 docs/pricing-audit.md） ——
// 单价一律是「美元 / 百万 Token」的十进制字符串，null 表示这一行/这一档算不出单价
// （上游没给该类费用或 Token），页面必须显示为「—」，不能补 0。
export type PricingClass={rows:number;tokens:number;costUsd:string|null;weighted:string|null;min:string|null;max:string|null;baseline:string|null;baselineAt:string;current:string|null;currentAt:string;currentEffective:string|null;levels:number;direction:string;change:string|null};
export type PricingRate={min:string|null;max:string|null;current:string|null;changed:boolean};
export type PricingPeer={lowest:string|null;lowestUpstream:string;ratio:string|null;above:boolean};
export type PricingConfigured={input:string|null;output:string|null;cacheRead:string|null;cacheWrite:string|null;validUntil:string;expired:boolean;conflict:boolean;channels:number;inputRatio:string|null;outputRatio:string|null};
export type PricingUpstream={model:string;siteId:number;accountId:number;tokenId:number;siteName:string;accountName:string;tokenName:string;rows:number;firstAt:string;lastAt:string;input:PricingClass;output:PricingClass;cacheRead:PricingClass;cacheCreation:PricingClass;rate:PricingRate;peerInput:PricingPeer|null;peerOutput:PricingPeer|null;configured:PricingConfigured|null;flags:string[]};
export type PricingModel={model:string;upstreams:number;rows:number;inputLowest:string|null;inputHighest:string|null;inputSpread:string|null;outputLowest:string|null;outputHighest:string|null;outputSpread:string|null;raises:number};
export type PricingChange={model:string;siteId:number;accountId:number;tokenId:number;siteName:string;accountName:string;tokenName:string;class:string;direction:string;from:string|null;to:string|null;ratio:string|null;fromAt:string;toAt:string;rowsBefore:number;rowsAfter:number;tokensAfter:number;longContextAfter:number};
export type PricingTotals={rows:number;matched:number;priced:number;unpriced:number;pending:number;unknown:number;notApplicable:number;models:number;upstreams:number;raises:number;lowers:number;multiLevel:number;abovePeers:number;aboveConfigured:number;rateChanges:number};
export type PricingReport={window:{start:string;end:string;days:number;timeZone:string};totals:PricingTotals;changes:PricingChange[];upstreams:PricingUpstream[];models:PricingModel[];generatedAt:string};
export type PricingRecord={requestId:string;sequence:number;day:string;occurredAt:string;matchedAt:string;model:string;siteId:number;accountId:number;tokenId:number;keyId:number;siteName:string;accountName:string;tokenName:string;keyName:string;status:string;costSource:string;costCheck:string;actualUsd:string|null;listedUsd:string|null;rateMultiplier:string|null;input:number|null;output:number|null;cacheRead:number|null;cacheCreation:number|null;imageInput:number|null;imageOutput:number|null;inputCostUsd:string|null;outputCostUsd:string|null;cacheReadCostUsd:string|null;cacheCreationCostUsd:string|null;inputPrice:string|null;outputPrice:string|null;cacheReadPrice:string|null;cacheCreationPrice:string|null;inputEffective:string|null;outputEffective:string|null;longContext:boolean;serviceTier:string;billingMode:string};
export type PricingRecordPage={items:PricingRecord[];total:number;page:number;pageSize:number};
export type PricingLevel={class:string;price:string|null;min:string|null;max:string|null;effective:string|null;costUsd:string|null;rows:number;tokens:number;firstAt:string;lastAt:string;minTokens:number;maxTokens:number;longContext:number};
export type PricingDayClass={rows:number;tokens:number;costUsd:string|null;price:string|null;min:string|null;max:string|null};
export type PricingDay={day:string;rows:number;input:PricingDayClass;output:PricingDayClass;cacheRead:PricingDayClass;cacheCreation:PricingDayClass;rateMin:string|null;rateMax:string|null;longContext:number};
export type PricingSeries={window:{start:string;end:string;days:number;timeZone:string};model:string;siteId:number;accountId:number;tokenId:number;siteName:string;accountName:string;tokenName:string;rows:number;days:PricingDay[];levels:PricingLevel[]};

export type ProtocolEvidence={clientProtocol:string;upstreamProtocol:string;feature:string;status:string;testedAt:string;validUntil:string;errorCode:string;source:string;httpStatus?:number;durationMs?:number;usage?:Usage;upstreamRequestId?:string;upstreamClientRequestId?:string};
export type ModelPoolCapabilities={basic:string;streaming:string;tools:string;toolRoundtrip:string;streamingTools:string;reasoning:string;streamingReasoning?:string;reasoningTools?:string;continuation:string;multimodal?:string;webSearch?:string};
export type ModelPoolProbe={model:string;protocol:string;status:string;supportStatus?:string;supportUntil?:string;routeState:string;testedAt:string;validUntil:string;nextAt:string;errorCode:string;input:number|null;output:number|null;httpStatus:number;durationMs:number;trafficAt:string;trafficHttpStatus:number;trafficStatus:string;trafficDurationMs:number;trafficErrorCode:string;upstreamRequestId:string;upstreamClientRequestId:string;capabilities?:ModelPoolCapabilities;compatibility?:ProtocolEvidence[];evidence?:ProtocolEvidence[]};
export type ModelPoolStatus={config:ModelPoolConfig;probes:ModelPoolProbe[];active?:boolean};
export type PoolSourceSummary={tokenId:number;siteId:number;accountId:number;tokenName:string;siteName:string;accountName:string;active:boolean;hasKey:boolean;enabled:boolean;autoProbe:boolean;billingReady:boolean;runtimeReason?:string;modelCount:number;lastRefresh:string;lastError:string};
export type PoolSourceModel={tokenId:number;enabled:boolean;available:boolean;holds:boolean;protocols:ModelPoolProbe[]};
export type PoolModelSummary={name:string;routeId:number;routeVersion:number;strategy:string;routeEnabled:boolean;state:string;readySources:number;holderSources:number;sources:PoolSourceModel[]};
// reachable / unreachable split every catalog model by whether at least one key
// can serve it right now; both counts describe the whole search result, whichever
// tab (reach=ready | unreachable | all) asked for the page.
// stateCounts 是同一份结果集（reach 拆分之后、分页之前）按模型状态的全量计数，
// 键是后端的原始模型状态（ready / pending / blocked / failed / conflict / retired）；
// 分到「可用 / 未验证 / 受阻」三档由 web/src/pool-status.ts 决定。缺省表示旧后端没给，
// 概览页只能按当前页的模型名单数，计数不再是全量。
export type PoolOverview={sources:PoolSourceSummary[];models:PoolModelSummary[];total:number;reachable:number;unreachable:number;managedModels:number;stateCounts?:Record<string,number>;page:number;pageSize:number};

Object.assign(reasonLabels,{upstream_status_unverified:'上游状态待核实',upstream_status_expired:'上游状态快照已过期，请同步账号',upstream_account_unavailable:'上游账号不可用',upstream_balance_exhausted:'上游余额不足',upstream_key_identity_unverified:'上游 Key 身份待核验',upstream_key_unavailable:'上游 Key 已停用',upstream_key_expired:'上游 Key 已到期',upstream_quota_exhausted:'上游 Key 配额已耗尽',upstream_group_unavailable:'上游分组不可用',upstream_key_missing:'上游 Key 已不存在',upstream_cooldown:'上游正在冷却',upstream_recovery_pending:'冷却已结束，等待受限恢复探测',management_identity_changed:'管理身份已变化，旧补账已隔离',account_deleted:'账号已删除，保留历史账目'});
// 矩阵/模型卡新增的运行时阻塞与探测错误码；缺了这些，页面只能回落到「异常，展开查看详情」。
Object.assign(reasonLabels,{billing_required:'计费证据失效，请核验计费',upstream_request_rejected:'上游拒绝该模型请求',upstream_error_envelope:'上游返回错误报文',upstream_invalid_envelope:'上游响应结构无法解析',upstream_body_incomplete:'上游响应体不完整',upstream_invalid_json:'上游响应不是合法 JSON',upstream_invalid_tool_arguments:'上游工具调用参数无法解析',upstream_response_failed:'上游响应失败',upstream_not_sse:'上游未按 SSE 流式返回',upstream_stream_line_too_large:'上游流式单行超出长度上限',probe_response_context_expired:'探测上下文已过期，将重试',endpoint_changed:'端点已变更，需重新探测',upstream_billing_unavailable:'上游账号余额不足，暂时无法完成请求',content_blocked:'内容被上游安全策略拦截'});

// —— 观测契约（docs/probe-observability.md §4，字段冻结）——
// 只请求真实接口：后端 /observability/* 已上线，原来的 ?mock=1 离线夹具已删除，
// 避免假数据混进判断。
export type ObservabilityWindow='1h'|'24h'|'7d';
export type ObservabilitySummary={window:string;probes:{total:number;healthy:number;failed:number;byTrigger:Record<string,number>;tokens:number;avgDurationMs:number;droppedEvents:number};gate:{requests:number;noCandidate:number;degradedFallback:number;rejectedReasons:Record<string,number>};channels:{total:number;healthy:number;degraded:number;failed:number;unknown:number};budget:{used:number;limit:number;rejected:number;paused:boolean};degrade:{retries:number;success:number;blockedCapabilities:number}};
export type ObservabilityEvent={id:number;at:string;kind:string;tokenId:number;protocol:string;model:string;requestId?:string;outcome:string;reason?:string;trigger?:string;httpStatus?:number;durationMs?:number;tokensIn?:number;tokensOut?:number;fields:Record<string,unknown>};
export type ObservabilityEventsPage={items:ObservabilityEvent[];nextCursor:string};
export type ObservabilityCandidate={channelId:number;tokenId:number;eligible:boolean;reason:string;state:string;cooldownUntil?:string};
export type ObservabilityChannel={tokenId:number;tokenName:string;protocol:string;state:string;cooldownUntil:string;reason:string;lastProbeAt:string;lastSuccessAt:string;lastFailureAt:string;probes:{total:number;failed:number};requests:{total:number;failed:number;successRate:number};budget:{used:number;limit:number}};
export type ObservabilityChannels={items:ObservabilityChannel[]};
export type ObservabilityTransition={at:string;from:string;to:string;reason:string;cooldownUntil?:string};
export type ObservabilityChannelTimeline={transitions:ObservabilityTransition[];probes:ObservabilityEvent[];degradations:ObservabilityEvent[]};
export type ObservabilityBudgetItem={tokenId:number;used:number;limit:number;byTrigger:Record<string,number>;tokens:number;rejected:number};
export type ObservabilityBudget={day:string;items:ObservabilityBudgetItem[];paused:boolean;pausedAt:string;resetAt:string};
export type ObservabilityAttempt={sequence:number;channelId:number;tokenId:number;status:string;httpStatus:number;durationMs:number;upstreamId:string};
export type ObservabilityDegradation={attempt:number;capability:string;dropped:string[];outcome:string};
export type ObservabilityTrace={requestId:string;routeId:number;model:string;protocol:string;outcome:string;candidates:ObservabilityCandidate[];attempts:ObservabilityAttempt[];degradations:ObservabilityDegradation[]};

// path 以 /observability 开头，与真实接口同形。
export async function observability<T>(path:string):Promise<T> {
  return api<T>(path);
}
export async function observabilityPost<T>(path:string):Promise<T> {
  return api<T>(path,{method:'POST',body:'{}'});
}

// —— 全局设置与后台任务（docs/console-ia.md §7 第 4 步） ——
// scheduler 只报「上次跑成没有」：lastError 是错误分类（diagnostics.ErrorClass），
// 不是原文；lastRunAt/nextRunAt 为空字符串表示从未执行 / 没有计划。
export type SchedulerTask={name:string;everySeconds:number;runs:number;lastRunAt:string;lastDurationMs:number;lastError:string;nextRunAt:string};
export type SchedulerStatus={now:string;tasks:SchedulerTask[]};
// 只有 gatePolicy 与 capabilitySoftTtl 可写（PUT 只收这两项）；其余字段来自环境变量，
// 必须重启进程才生效，所以前端只读展示，不提交回去。
export type GatewaySettings={gatePolicy:string;capabilitySoftTtl:string;probeEventRetentionHours:number;probeDecisionRetentionHours:number;probePruneIntervalMinutes:number;observabilityRetentionHours:number;workersDisabled:boolean};
