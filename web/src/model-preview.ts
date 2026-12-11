// 模型可见性的本地实时求值 + 与服务端 preview 的差异比对。
// 浏览器里用 GET /model-catalog 的一份快照算「当前草稿能看到哪些模型」，输入过程中
// 不发任何请求；提交前再用服务端 preview 覆盖一次，两边数量不一致时以服务端为准。
import {scopeAllows} from './modelmatch.ts';
import type {KeyPreview,ModelCatalog,ModelCatalogEntry,ModelCatalogSource,VisibleModelCount} from './api.ts';
import type {ModelScope} from './modelmatch.ts';
import {selectionMatches,selectionUnrestricted,type SourceSelection} from './source-tree.ts';

// preview 的原因码是固定的（后端契约），中文文案集中在这里，两个地方都用同一套。
export const previewReasonLabels: Record<string,string> = {
  key_disabled:'上游 Key 已停用',
  key_expired:'上游 Key 已到期',
  route_disabled:'模型路由已停用',
  model_disallowed:'模型不在授权范围',
  no_enabled_source:'没有可用的上游来源',
  model_disabled:'模型已停用',
  model_unavailable:'上游没有提供这个模型',
  billing_invalid:'计费信息失效',
  rate_out_of_range:'实际倍率超出范围',
  protocol_unsupported:'不支持该协议',
};
export const previewReasonText = (code:string) => previewReasonLabels[code] || code || '未知原因';

export type LocalVisibleModel = {name:string;routeId:number;tokens:number[];streaming:boolean};
export type LocalHiddenModel = {name:string;routeId:number;reason:string};
export type LocalPreview = {
  visible: LocalVisibleModel[];
  hidden: LocalHiddenModel[];
  count: VisibleModelCount;
  // true 表示模型目录不可用，只能按名字判断授权，来源可用性没有参与计算。
  degraded: boolean;
};

const EMPTY: VisibleModelCount = {visible:0,hidden:0,total:0};

// 来源选择的判定，与网关的 KeyPolicy.AllowsSource 一致：勾中的每个节点是一个
// 独立分支，三级之间取并集；名字规则与 ID 勾选也是并集。三个列表都为空且没有
// 规则 = 不限制来源。不是「同时满足」——勾了站点又勾了别的站点下的账号，两边都生效。
export function sourceSelected(selection:SourceSelection,source:ModelCatalogSource):boolean {
  if (selectionUnrestricted(selection)) return true;
  return selectionMatches(selection,source.siteId,source.accountId,source.tokenId,{siteName:source.siteName,accountName:source.accountName,tokenName:source.tokenName});
}

// 草稿的实际倍率窗口。服务端 preview 会按它过滤来源（倍率未确认 = 不在范围内），
// 本地求值必须用同一把尺子，否则两边数量必然对不上。
export type RateWindow = {minRate?: number | null; maxRate?: number | null};

// preview 不传 clients 时服务端按网关能承载的四种客户端协议判定。目录里的 protocols
// 是渠道声明的上游协议，取交集即可：与后端 usableUpstreams 在四种客户端全算时等价。
const CLIENT_PROTOCOLS = ['chat', 'messages', 'responses', 'gemini'];

// 与后端 rateWithin 同构：设了窗口而来源倍率未确认，按超范围处理（未知不等于在范围内）。
// 判定用的倍率是服务端给出的 windowRate（24 小时内的日志倍率 → 快照倍率 → 实际倍率）；
// 早于该字段的目录快照没有它，退回 effectiveRate，两边才对得上。
export function rateWithin(source:ModelCatalogSource, rate?:RateWindow):boolean {
  const min = rate?.minRate ?? null;
  const max = rate?.maxRate ?? null;
  if (min == null && max == null) return true;
  const value = source.windowRateSource === undefined ? source.effectiveRate : source.windowRate ?? null;
  if (value == null) return false;
  if (min != null && value < min) return false;
  if (max != null && value > max) return false;
  return true;
}

// 渠道声明的上游协议里至少有一种是网关能承载的。一个都没有（渠道没有网关设置，或
// 协议为空）时后端直接跳过这条渠道，本地不能把它算成可用。
export const protocolUsable = (source:ModelCatalogSource) => (source.protocols ?? []).some(protocol => CLIENT_PROTOCOLS.includes(protocol));

const STAGE_USABLE = 6;
const STAGE_REASONS = ['no_enabled_source', 'model_disabled', 'model_unavailable', 'billing_invalid', 'rate_out_of_range', 'protocol_unsupported'];

// 与后端 channelStage 同一顺序：来源开关 → 模型停用 → 上游不提供 → 计费失效 → 倍率
// 超范围 → 协议不可承载。返回走到第几步（STAGE_USABLE = 可用）。
function sourceStage(source:ModelCatalogSource, rate?:RateWindow):number {
  if (!source.enabled || !source.hasKey) return 0;
  if (!source.modelEnabled) return 1;
  if (!source.modelAvailable) return 2;
  if (!source.billingValid) return 3;
  if (!rateWithin(source, rate)) return 4;
  if (!protocolUsable(source)) return 5;
  return STAGE_USABLE;
}

// 来源都在但一个都不能用：报走得最远的那一步（后端取 stage 最大的通道），避免把
// 「只是倍率没确认」说成「没有可用的上游来源」。
function blockedReason(sources:ModelCatalogSource[], rate?:RateWindow):string {
  if (sources.length === 0) return 'model_unavailable';
  let best = 0;
  for (const source of sources) best = Math.max(best, sourceStage(source, rate));
  return STAGE_REASONS[Math.min(best, STAGE_REASONS.length - 1)];
}

function wrap(visible:LocalVisibleModel[],hidden:LocalHiddenModel[],degraded:boolean):LocalPreview {
  return {visible,hidden,count:{visible:visible.length,hidden:hidden.length,total:visible.length + hidden.length},degraded};
}

// 目录里每个模型都走同一条判定：路由启用 → 模型规则 → 来源是否被选中 → 来源静态条件
// （开关 / 模型 / 计费 / 倍率窗口 / 协议）。与后端的固定原因码一一对应，顺序也一致，
// 两边看到的「不可见原因」才能对上。
//
// 仍然只覆盖目录快照里的静态事实：服务端按探测证据、发现结论、严格准入额外拦下的
// 路径（都归到 protocol_unsupported）本地看不到，这类差异由「用服务端校验」裁决。
export function evaluateCatalog(catalog:ModelCatalog | null | undefined,selection:SourceSelection,scope:ModelScope | null | undefined,rate?:RateWindow):LocalPreview {
  const visible:LocalVisibleModel[] = [];
  const hidden:LocalHiddenModel[] = [];
  for (const entry of catalog?.models ?? []) {
    const name = entry.name;
    const routeId = entry.routeId;
    if (!entry.enabled) { hidden.push({name,routeId,reason:'model_disabled'}); continue; }
    if (!scopeAllows(scope,name)) { hidden.push({name,routeId,reason:'model_disallowed'}); continue; }
    const sources = entry.sources ?? [];
    if (sources.length === 0) { hidden.push({name,routeId,reason:'model_unavailable'}); continue; }
    const inScope = sources.filter(source => sourceSelected(selection,source));
    if (inScope.length === 0) { hidden.push({name,routeId,reason:'no_enabled_source'}); continue; }
    const live = inScope.filter(source => sourceStage(source,rate) === STAGE_USABLE);
    if (live.length === 0) { hidden.push({name,routeId,reason:blockedReason(inScope,rate)}); continue; }
    visible.push({name,routeId,tokens:[...new Set(live.map(source => source.tokenId))].sort((a,b)=>a-b),streaming:live.some(source => source.streaming === true)});
  }
  return wrap(visible,hidden,false);
}

// 模型目录接口还没上线时的降级：只按模型规则判断名字，来源可用性无法判断。
// degraded 会让界面明确写出「来源可用性未参与判断」，而不是假装这是完整结果。
export function evaluateNames(names:string[],scope:ModelScope | null | undefined):LocalPreview {
  const visible:LocalVisibleModel[] = [];
  const hidden:LocalHiddenModel[] = [];
  for (const name of names) {
    if (scopeAllows(scope,name)) visible.push({name,routeId:0,tokens:[],streaming:false});
    else hidden.push({name,routeId:0,reason:'model_disallowed'});
  }
  return wrap(visible,hidden,true);
}

// 本地与服务端的差异。只报「哪些名字不一致 / 哪些原因变了」，不试图合并两边。
// countMismatch 是可见数量不一致（必须黄色告警）；totalMismatch 是目录本身
// 比服务端少/多算了模型（目录快照过期），单独说，避免混成同一个问题。
export type PreviewDiff = {
  countMismatch:boolean;
  totalMismatch:boolean;
  localVisible:number;
  serverVisible:number;
  localTotal:number;
  serverTotal:number;
  onlyLocal:string[];
  onlyServer:string[];
  // 「只有一边认为可见」时，另一边给出的原因。目录里根本没有这个模型（路由没有可用
  // 渠道，不进 visible 也不进 hidden）时 reason 为 undefined。
  onlyLocalReasons:{name:string; reason?:string}[];
  onlyServerReasons:{name:string; reason?:string}[];
  reasonChanges:{name:string;local:string;server:string}[];
};

export function diffPreview(local:LocalPreview,server:KeyPreview | null | undefined):PreviewDiff | null {
  if (!server) return null;
  const localVisible = new Set(local.visible.map(model => model.name));
  const serverVisible = new Set(server.visible.map(model => model.name));
  const localReasons = new Map(local.hidden.map(model => [model.name,model.reason]));
  const serverReasons = new Map(server.hidden.map(model => [model.name,model.reason]));
  const reasonChanges:{name:string;local:string;server:string}[] = [];
  for (const model of server.hidden) {
    const before = localReasons.get(model.name);
    if (before && before !== model.reason) reasonChanges.push({name:model.name,local:before,server:model.reason});
  }
  const onlyLocal = [...localVisible].filter(name => !serverVisible.has(name)).sort();
  const onlyServer = [...serverVisible].filter(name => !localVisible.has(name)).sort();
  return {
    countMismatch:localVisible.size !== serverVisible.size,
    totalMismatch:local.count.total !== server.visible.length + server.hidden.length,
    localVisible:localVisible.size,
    serverVisible:serverVisible.size,
    localTotal:local.count.total,
    serverTotal:server.visible.length + server.hidden.length,
    onlyLocal,
    onlyServer,
    onlyLocalReasons:onlyLocal.map(name => ({name,reason:serverReasons.get(name)})),
    onlyServerReasons:onlyServer.map(name => ({name,reason:localReasons.get(name)})),
    reasonChanges,
  };
}

export const emptyLocalPreview:LocalPreview = {visible:[],hidden:[],count:EMPTY,degraded:false};

// 目录里所有模型名，供规则输入框做「命中 N 个」的候选。
export function catalogNames(catalog:ModelCatalog | null | undefined):string[] {
  return (catalog?.models ?? []).map((entry:ModelCatalogEntry) => entry.name);
}
