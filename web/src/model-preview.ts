// 模型可见性的本地实时求值 + 与服务端 preview 的差异比对。
// 浏览器里用 GET /model-catalog 的一份快照算「当前草稿能看到哪些模型」，输入过程中
// 不发任何请求；提交前再用服务端 preview 覆盖一次，两边数量不一致时以服务端为准。
import {scopeAllows} from './modelmatch.ts';
import type {KeyPreview,ModelCatalog,ModelCatalogEntry,ModelCatalogSource,VisibleModelCount} from './api.ts';
import type {ModelScope} from './modelmatch.ts';
import type {SourceSelection} from './source-tree.ts';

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

// 来源选择的判定，与网关的 restrictedIDs 一致：三个列表是「同时满足」的关系，
// 某个列表非空而来源不在其中就被排除；三个都为空表示不限制来源。
// 注意不是「命中任意一个」——勾了站点又勾了别的站点下的账号会互相排除。
export function sourceSelected(selection:SourceSelection,source:ModelCatalogSource):boolean {
  if (selection.siteIds.length > 0 && !selection.siteIds.includes(source.siteId)) return false;
  if (selection.accountIds.length > 0 && !selection.accountIds.includes(source.accountId)) return false;
  if (selection.tokenIds.length > 0 && !selection.tokenIds.includes(source.tokenId)) return false;
  return true;
}

const usable = (source:ModelCatalogSource) => source.enabled && source.hasKey && source.modelEnabled && source.modelAvailable && source.billingValid;

// 来源都在但一个都不能用：按最具体的阻塞项给原因，避免一律说「没有可用来源」。
function blockedReason(sources:ModelCatalogSource[]):string {
  if (sources.length === 0) return 'model_unavailable';
  if (sources.every(source => !source.enabled || !source.hasKey)) return 'no_enabled_source';
  if (sources.every(source => !source.modelEnabled)) return 'model_disabled';
  if (sources.every(source => !source.modelAvailable)) return 'model_unavailable';
  if (sources.every(source => !source.billingValid)) return 'billing_invalid';
  return 'no_enabled_source';
}

function wrap(visible:LocalVisibleModel[],hidden:LocalHiddenModel[],degraded:boolean):LocalPreview {
  return {visible,hidden,count:{visible:visible.length,hidden:hidden.length,total:visible.length + hidden.length},degraded};
}

// 目录里每个模型都走同一条判定：路由启用 → 模型规则 → 来源是否被选中 → 来源静态条件。
// 与后端的固定原因码一一对应，顺序也一致，两边看到的「不可见原因」才能对上。
export function evaluateCatalog(catalog:ModelCatalog | null | undefined,selection:SourceSelection,scope:ModelScope | null | undefined):LocalPreview {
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
    const live = inScope.filter(usable);
    if (live.length === 0) { hidden.push({name,routeId,reason:blockedReason(inScope)}); continue; }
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
  onlyLocal:string[];
  onlyServer:string[];
  reasonChanges:{name:string;local:string;server:string}[];
};

export function diffPreview(local:LocalPreview,server:KeyPreview | null | undefined):PreviewDiff | null {
  if (!server) return null;
  const localVisible = new Set(local.visible.map(model => model.name));
  const serverVisible = new Set(server.visible.map(model => model.name));
  const localReasons = new Map(local.hidden.map(model => [model.name,model.reason]));
  const reasonChanges:{name:string;local:string;server:string}[] = [];
  for (const model of server.hidden) {
    const before = localReasons.get(model.name);
    if (before && before !== model.reason) reasonChanges.push({name:model.name,local:before,server:model.reason});
  }
  return {
    countMismatch:localVisible.size !== serverVisible.size,
    totalMismatch:local.count.total !== server.visible.length + server.hidden.length,
    localVisible:localVisible.size,
    serverVisible:serverVisible.size,
    onlyLocal:[...localVisible].filter(name => !serverVisible.has(name)).sort(),
    onlyServer:[...serverVisible].filter(name => !localVisible.has(name)).sort(),
    reasonChanges,
  };
}

export const emptyLocalPreview:LocalPreview = {visible:[],hidden:[],count:EMPTY,degraded:false};

// 目录里所有模型名，供规则输入框做「命中 N 个」的候选。
export function catalogNames(catalog:ModelCatalog | null | undefined):string[] {
  return (catalog?.models ?? []).map((entry:ModelCatalogEntry) => entry.name);
}
