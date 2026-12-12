// 来源选择的纯逻辑：站点 → 账号 → 上游 Key 三级树的勾选语义与摘要文案。
// 抽出来是因为「勾父级只落库父级 ID」这条规则最容易写错，而它直接决定这个 Key
// 以后还能不能用新增的 Key；放在纯函数里可以用 node --test 逐条盯住。
//
// 规模假设：站点 / 账号 / 上游 Key 都可能上千。判定函数（selectionMatches、
// grantOrigin、sourceCoverage、filterSourceTree）会被整棵树反复调用，所以 ID 列表
// 一律先转成 Set 并按 selection 对象缓存，绝不在热路径里线性扫数组。
import type {KeySourceAccount,KeySourceSite,KeySourceToken,KeySources,SourceRules} from './api.ts';
import {rateLimitState,rateLimitText,rateText} from './log-view.ts';
import {REGEX_PREFIX,checkPattern,scopeAllows} from './modelmatch.ts';

// 落库语义：siteIds = 该站点下所有账号（含未来新增），accountIds = 该账号下所有
// 当前 Key，tokenIds = 单个 Key，rules = 名字规则（命中即授权，也含未来新增）。
// 三级之间是**并集**：勾中的每个节点是一个独立分支，跨分支勾选（站点 A + 站点 B
// 的账号）两边都生效，而不是互相排除。
export type SourceSelection = {siteIds:number[];accountIds:number[];tokenIds:number[];rules?:SourceRules};
export type SourceKind = 'site' | 'account' | 'token';
export const sourceKinds:SourceKind[] = ['site','account','token'];

export const emptyRules: SourceRules = {site:[],account:[],token:[]};
export const emptySelection: SourceSelection = {siteIds:[],accountIds:[],tokenIds:[],rules:emptyRules};

// 与 internal/domain/source_scope.go 的 maxSourceRulesPerLevel / maxModelScopePattern 一致。
export const SOURCE_RULES_MAX_PER_LEVEL = 100;

export type SourceIndex = {
  sites: KeySourceSite[];
  siteById: Map<number,KeySourceSite>;
  accountById: Map<number,{account:KeySourceAccount;site:KeySourceSite}>;
  tokenById: Map<number,{token:KeySourceToken;account:KeySourceAccount;site:KeySourceSite}>;
};

export function indexSources(sources?: KeySources | null): SourceIndex {
  const sites = sources?.sites ?? [];
  const siteById = new Map<number,KeySourceSite>();
  const accountById = new Map<number,{account:KeySourceAccount;site:KeySourceSite}>();
  const tokenById = new Map<number,{token:KeySourceToken;account:KeySourceAccount;site:KeySourceSite}>();
  for (const site of sites) {
    siteById.set(site.id,site);
    for (const account of site.accounts ?? []) {
      accountById.set(account.id,{account,site});
      for (const token of account.tokens ?? []) tokenById.set(token.id,{token,account,site});
    }
  }
  return {sites,siteById,accountById,tokenById};
}

export const sourceKey = (kind:SourceKind,id:number) => kind + ':' + id;

// Tree 的 key 是字符串；解析失败的一律忽略，不让脏 key 变成一个数字。
export function parseSourceKey(key:string): {kind:SourceKind;id:number} | null {
  const matched = /^(site|account|token):(\d+)$/.exec(key);
  if (!matched) return null;
  return {kind:matched[1] as SourceKind,id:Number(matched[2])};
}

export function selectionKeys(selection: SourceSelection): string[] {
  return [
    ...selection.siteIds.map(id=>sourceKey('site',id)),
    ...selection.accountIds.map(id=>sourceKey('account',id)),
    ...selection.tokenIds.map(id=>sourceKey('token',id)),
  ];
}

export const rulesOf = (selection: SourceSelection): SourceRules => selection.rules ?? emptyRules;

// 名字规则与模型规则同一套语法（精确 / `*?` 通配 / `re:` 正则），因此直接复用
// 模型规则的匹配实现，避免两套正则语义漂移。
const nameMatches = (rules:string[] | undefined,name:string):boolean =>
  rules !== undefined && rules.length > 0 && name !== '' && scopeAllows({mode:'allow',allow:rules},name);

const sorted = (values:Set<number>) => [...values].sort((a,b)=>a-b);
const accountsOfSite = (index:SourceIndex,siteId:number) => index.siteById.get(siteId)?.accounts ?? [];
const tokensOfAccount = (index:SourceIndex,accountId:number) => index.accountById.get(accountId)?.account.tokens ?? [];

// 勾选与规则都要在整棵树上反复判定（树一大就是几万次）。把三个 ID 列表转成 Set，
// 并按 selection 对象用 WeakMap 缓存：一次渲染里成百上千次判定共用同一份 Set，
// 旧的 selection 对象被回收时缓存条目跟着消失，不会越攒越多。
export type SelectionSets = {
  sites:Set<number>;
  accounts:Set<number>;
  tokens:Set<number>;
  rules:SourceRules;
  // 有任何勾选或规则 = 受限；三个列表都空且没有规则 = 不限来源。
  restricted:boolean;
};
const setsCache = new WeakMap<SourceSelection,SelectionSets>();

export function selectionSets(selection:SourceSelection):SelectionSets {
  const cached = setsCache.get(selection);
  if (cached) return cached;
  const rules = rulesOf(selection);
  const sets:SelectionSets = {
    sites:new Set(selection.siteIds),
    accounts:new Set(selection.accountIds),
    tokens:new Set(selection.tokenIds),
    rules,
    restricted:selection.siteIds.length + selection.accountIds.length + selection.tokenIds.length > 0 ||
      (rules.site?.length ?? 0) + (rules.account?.length ?? 0) + (rules.token?.length ?? 0) > 0,
  };
  setsCache.set(selection,sets);
  return sets;
}

// 勾选树（级联）→ 落库选择。级联勾选会把父级和全部子级一起报上来，这里把
// 「已经整块勾中的」父级折叠掉：勾站点只留 siteIds，勾账号只留 accountIds。
// 半选父级不在 checked 里，于是它下面被单独勾中的子级会原样保留。
// 接受 React 的 Key（string | number | bigint），统一转成字符串再解析。
export function checkedToSelection(keys:readonly (string|number|bigint)[],index:SourceIndex): SourceSelection {
  const sites = new Set<number>();
  const accounts = new Set<number>();
  const tokens = new Set<number>();
  for (const raw of keys) {
    const parsed = parseSourceKey(String(raw));
    if (!parsed) continue;
    if (parsed.kind === 'site') sites.add(parsed.id);
    else if (parsed.kind === 'account') accounts.add(parsed.id);
    else tokens.add(parsed.id);
  }
  for (const siteId of sites) {
    for (const account of accountsOfSite(index,siteId)) {
      accounts.delete(account.id);
      for (const token of account.tokens ?? []) tokens.delete(token.id);
    }
  }
  for (const accountId of accounts) {
    for (const token of tokensOfAccount(index,accountId)) tokens.delete(token.id);
  }
  return {siteIds:sorted(sites),accountIds:sorted(accounts),tokenIds:sorted(tokens)};
}

// 把一批 Key 并进现有勾选，并保持「父级已整块授权时不再单独写子级」的折叠语义。
// 规则原样保留。
export function addTokenGrants(selection:SourceSelection,tokenIds:readonly number[],index:SourceIndex):SourceSelection {
  const keys = [...selectionKeys(selection),...tokenIds.map(id=>sourceKey('token',id))];
  return {...checkedToSelection(keys,index),rules:rulesOf(selection)};
}

// 「展开为显式列表」：父级换成它此刻的全部子 Key。之后新增的 Key 不再自动包含，
// 这是「钉死清单」和「跟着站点走」两种授权的切换点。规则不受影响。
export function expandSelection(selection:SourceSelection,index:SourceIndex): SourceSelection {
  const tokens = new Set<number>(selection.tokenIds);
  for (const siteId of selection.siteIds) {
    for (const account of accountsOfSite(index,siteId)) for (const token of account.tokens ?? []) tokens.add(token.id);
  }
  for (const accountId of selection.accountIds) {
    for (const token of tokensOfAccount(index,accountId)) tokens.add(token.id);
  }
  return {siteIds:[],accountIds:[],tokenIds:sorted(tokens),rules:rulesOf(selection)};
}

export const tokenUsable = (token:KeySourceToken) => token.enabled && token.hasKey;

// —— 来源为什么被排除 ——
//
// 勾中的来源不等于能承载请求：站点 / 账号 / Key 任一层停用、Key 缺少凭证，或者签发
// 时设了倍率窗口而这把 Key 的倍率未确认 / 超范围，网关都不会选它。以前签发页只把这
// 些差别写成「停用」「缺密钥」两个标签，倍率不符完全看不见，运营只能拿真实请求去试。
// 这里把原因算成有限的原因码，树、告警和明细三处共用同一份判定。
//
// 判定顺序与网关一致：先站点 → 账号 → Key 的开关与凭证，再比倍率窗口。倍率口径复用
// 日志页的 rateLimitState（等于边界算在范围内，未知不等于在范围内），不另写一套。

// 实际倍率窗口：留空表示不限，只填一边就只比那一边。与 model-preview.RateWindow 同形。
export type RateWindow = {minRate?:number|null;maxRate?:number|null};

const bounded = (value:number|null|undefined):number|null =>
  value==null||!Number.isFinite(value) ? null : value;

// 窗口是不是真的在生效：NaN / Infinity 当没填，否则「填了个坏数字」会静默排除所有来源。
export const rateWindowActive = (window?:RateWindow):boolean =>
  bounded(window?.minRate)!=null || bounded(window?.maxRate)!=null;

export type SourceBlockCode =
  | 'site_disabled' | 'account_disabled' | 'key_disabled' | 'credential_missing'
  | 'rate_unknown' | 'rate_below' | 'rate_above' | 'token_missing';

export type SourceBlock = {
  code:SourceBlockCode;
  // 树上 / 标签里的短文案，一行放得下。
  text:string;
  // 悬浮说明：写清是哪一层、倍率是多少，避免「为什么不行」再来问一遍。
  detail:string;
};

export type SourceAvailability = {
  // true 表示现在真的会被网关选中。
  usable:boolean;
  // 空数组 = 可用；多条同时成立时全部列出（例如站点停用 + 倍率不符）。
  blocks:SourceBlock[];
  // 参与判定的倍率与来源（服务端 WindowRate 的结果），null = 未确认。
  rate:number|null;
  rateSource:string;
};

type SourceTriple = {token:KeySourceToken;account:KeySourceAccount;site:KeySourceSite};

// 一把上游 Key 当前能不能承载请求，以及不能的原因。found 为空表示它已经不在树里
// （站点 / 账号 / Key 被删除）——那也是一种排除，不能当成可用。
export function availabilityOf(found:SourceTriple | undefined, window?:RateWindow):SourceAvailability {
  const rate = found ? found.token.windowRate ?? null : null;
  const rateSource = found?.token.windowRateSource ?? '';
  if (!found) {
    return {usable:false,rate,rateSource,blocks:[{code:'token_missing',text:'已不存在',detail:'这个来源在站点树里已经不存在（站点 / 账号 / Key 可能已被删除）'}]};
  }
  const {site,account,token} = found;
  const blocks:SourceBlock[] = [];
  if (!site.enabled) blocks.push({code:'site_disabled',text:'站点停用',detail:'站点「'+site.name+'」已停用，它下面所有 Key 都不会被选中'});
  if (!account.enabled) blocks.push({code:'account_disabled',text:'账号停用',detail:'账号「'+account.name+'」已停用，它下面所有 Key 都不会被选中'});
  if (!token.enabled) blocks.push({code:'key_disabled',text:'Key 停用',detail:'这把 Key 已停用，重新启用后立即恢复'});
  if (!token.hasKey) blocks.push({code:'credential_missing',text:'缺密钥',detail:'这把 Key 没有保存凭证，请求发不出去'});
  const state = rateLimitState(rate,window?.minRate,window?.maxRate);
  const limit = rateLimitText(window?.minRate,window?.maxRate);
  if (state==='unknown' && rateWindowActive(window)) {
    blocks.push({code:'rate_unknown',text:'倍率未确认',detail:'设了倍率窗口 '+limit+'，但这把 Key 的倍率还没有证据；未知不等于在范围内，请求时会被跳过'});
  } else if (state==='below') {
    blocks.push({code:'rate_below',text:'倍率不符',detail:'倍率 '+rateText(rate)+' 低于下限 '+rateText(window?.minRate)});
  } else if (state==='above') {
    blocks.push({code:'rate_above',text:'倍率不符',detail:'倍率 '+rateText(rate)+' 超过上限 '+rateText(window?.maxRate)});
  }
  return {usable:blocks.length===0,blocks,rate,rateSource};
}

// 按 tokenId 取可用性：树里有它就一定在 index 里，树外（已删除）的 ID 也能问。
export function tokenAvailability(index:SourceIndex, tokenId:number, window?:RateWindow):SourceAvailability {
  return availabilityOf(index.tokenById.get(tokenId),window);
}

// 折叠着的父级靠它说「里面有多少 Key 现在用不了」，不用展开就知道这棵子树有问题。
export function subtreeBlocks(index:SourceIndex, kind:SourceKind, id:number, window?:RateWindow):{blocked:number;total:number} {
  const site = kind==='site' ? index.siteById.get(id) : index.accountById.get(id)?.site;
  if (!site) return {blocked:0,total:0};
  const accounts = kind==='site' ? (site.accounts ?? []) : (index.accountById.get(id) ? [index.accountById.get(id)!.account] : []);
  let blocked = 0;
  let total = 0;
  for (const account of accounts) {
    for (const token of account.tokens ?? []) {
      total++;
      if (!availabilityOf({site,account,token},window).usable) blocked++;
    }
  }
  return {blocked,total};
}

// 当前授权范围内承载不了请求的来源。未限制来源时就是整棵树（与 sourceCoverage 同口径），
// 否则只算被勾中 / 被规则命中的那些：告警要回答「这次签发的 Key 会跳过谁」。
export type SourceBlockedRow = {
  tokenId:number;
  tokenName:string;
  accountName:string;
  siteName:string;
  blocks:SourceBlock[];
};

export function blockedSources(index:SourceIndex, selection:SourceSelection, window?:RateWindow):SourceBlockedRow[] {
  const sets = selectionSets(selection);
  const rows:SourceBlockedRow[] = [];
  for (const site of index.sites) {
    for (const account of site.accounts ?? []) {
      for (const token of account.tokens ?? []) {
        if (sets.restricted && !matchSets(sets,site.id,account.id,token.id,{siteName:site.name,accountName:account.name,tokenName:token.name})) continue;
        const availability = availabilityOf({site,account,token},window);
        if (availability.usable) continue;
        rows.push({tokenId:token.id,tokenName:token.name,accountName:account.name,siteName:site.name,blocks:availability.blocks});
      }
    }
  }
  return rows;
}

// 告警按原因聚合：一行一种原因，写清有几个、都是谁。数量按「Key × 原因」算——
// 一把 Key 既停用又倍率不符时两条原因都该有人去修。
export type SourceBlockSummary = {code:SourceBlockCode;text:string;count:number;names:string[]};

export function summarizeBlocks(rows:SourceBlockedRow[]):SourceBlockSummary[] {
  const byCode = new Map<SourceBlockCode,SourceBlockSummary>();
  for (const row of rows) {
    for (const block of row.blocks) {
      let summary = byCode.get(block.code);
      if (!summary) { summary = {code:block.code,text:block.text,count:0,names:[]}; byCode.set(block.code,summary); }
      summary.count++;
      summary.names.push(row.tokenName);
    }
  }
  // 固定顺序：先「哪一层被关掉」，再「倍率」，与判定顺序一致，不按数量排序。
  const order:SourceBlockCode[] = ['site_disabled','account_disabled','key_disabled','credential_missing','token_missing','rate_unknown','rate_below','rate_above'];
  return [...byCode.values()].sort((a,b)=>order.indexOf(a.code)-order.indexOf(b.code));
}

// 一份授权是「按 ID 勾出来的」还是「被名字规则命中的」。两者是并集，但运营需要
// 一眼看出某个节点为什么在范围内：勾的可以取消，规则命中的要改规则。
export type GrantOrigin = 'none' | 'id' | 'rule';

export function grantOriginWith(sets:SelectionSets,index:SourceIndex,kind:SourceKind,id:number):GrantOrigin {
  const rules = sets.rules;
  if (kind === 'site') {
    if (sets.sites.has(id)) return 'id';
    const site = index.siteById.get(id);
    return site && nameMatches(rules.site,site.name) ? 'rule' : 'none';
  }
  if (kind === 'account') {
    if (sets.accounts.has(id)) return 'id';
    const found = index.accountById.get(id);
    if (!found) return 'none';
    if (sets.sites.has(found.site.id)) return 'id';
    return nameMatches(rules.site,found.site.name) || nameMatches(rules.account,found.account.name) ? 'rule' : 'none';
  }
  if (sets.tokens.has(id)) return 'id';
  const found = index.tokenById.get(id);
  if (!found) return 'none';
  if (sets.sites.has(found.site.id) || sets.accounts.has(found.account.id)) return 'id';
  return nameMatches(rules.token,found.token.name) || nameMatches(rules.account,found.account.name) || nameMatches(rules.site,found.site.name) ? 'rule' : 'none';
}

export function grantOrigin(selection:SourceSelection,index:SourceIndex,kind:SourceKind,id:number):GrantOrigin {
  return grantOriginWith(selectionSets(selection),index,kind,id);
}

// 某个节点是否已被授权：父级选中（或父级名字被规则命中）意味着整棵子树都被授权。
export function selectionIncludes(selection:SourceSelection,index:SourceIndex,kind:SourceKind,id:number): boolean {
  return grantOriginWith(selectionSets(selection),index,kind,id) !== 'none';
}

// 实际覆盖到的来源数，与后端 summarizeSources 同一套算法：按树遍历，授权是
// 「任一分支命中即通过」；某个站点下没有任何被授权的 Key，就不算覆盖到这个站点。
// 服务端给了 sourcesSummary 就直接用服务端的，这里只是没有该字段时的本地版本。
export type SourceCoverage = {sites:number;accounts:number;tokens:number;disabled:number};

function matchSets(sets:SelectionSets,siteId:number,accountId:number,tokenId:number,names?:{siteName?:string;accountName?:string;tokenName?:string}):boolean {
  return sets.sites.has(siteId) || sets.accounts.has(accountId) || sets.tokens.has(tokenId) ||
    nameMatches(sets.rules.site,names?.siteName ?? '') ||
    nameMatches(sets.rules.account,names?.accountName ?? '') ||
    nameMatches(sets.rules.token,names?.tokenName ?? '');
}

// 不限来源（什么都没勾、也没有规则）时它返回 false：调用方要么先判
// selectionUnrestricted，要么像 sourceCoverage 那样提前返回，不会把它当成「全不选」。
export function selectionMatches(selection:SourceSelection,siteId:number,accountId:number,tokenId:number,names?:{siteName?:string;accountName?:string;tokenName?:string}):boolean {
  return matchSets(selectionSets(selection),siteId,accountId,tokenId,names);
}

const unrestricted = (selection:SourceSelection):boolean => !selectionSets(selection).restricted;

// 完全没勾也没写规则 = 不限来源。导出给本地预览用，避免两处各写一遍。
export const selectionUnrestricted = unrestricted;

export function sourceCoverage(selection:SourceSelection,index:SourceIndex):SourceCoverage {
  // 完全没限制 = 「全部来源」，列表页会显示成「全部来源」，不参与计数。
  if (unrestricted(selection)) return {sites:0,accounts:0,tokens:0,disabled:0};
  const sets = selectionSets(selection);
  const out:SourceCoverage = {sites:0,accounts:0,tokens:0,disabled:0};
  for (const site of index.sites) {
    let siteUsed = false;
    for (const account of site.accounts ?? []) {
      let accountUsed = false;
      for (const token of account.tokens ?? []) {
        if (!matchSets(sets,site.id,account.id,token.id,{siteName:site.name,accountName:account.name,tokenName:token.name})) continue;
        out.tokens++;
        accountUsed = true;
        if (!tokenUsable(token)) out.disabled++;
      }
      if (!accountUsed) continue;
      out.accounts++;
      siteUsed = true;
      if (!account.enabled) out.disabled++;
    }
    if (!siteUsed) continue;
    out.sites++;
    if (!site.enabled) out.disabled++;
  }
  // 树里已经没有的 ID（站点/账号/Key 被删掉）仍要算进覆盖数，否则一个限定到
  // 已删除来源的 Key 会被列表显示成「全部来源」。
  const coveredAccounts = new Set<number>();
  const coveredSites = new Set<number>();
  const coveredTokens = new Set<number>();
  for (const site of index.sites) {
    coveredSites.add(site.id);
    for (const account of site.accounts ?? []) {
      coveredAccounts.add(account.id);
      for (const token of account.tokens ?? []) coveredTokens.add(token.id);
    }
  }
  for (const siteId of selection.siteIds) if (!coveredSites.has(siteId) && matchSets(sets,siteId,-1,-1)) { out.sites++; out.disabled++; }
  for (const accountId of selection.accountIds) if (!coveredAccounts.has(accountId) && matchSets(sets,-1,accountId,-1)) { out.accounts++; out.disabled++; }
  for (const tokenId of selection.tokenIds) if (!coveredTokens.has(tokenId) && matchSets(sets,-1,-1,tokenId)) { out.tokens++; out.disabled++; }
  return out;
}

// 这套来源组合到底能不能命中任何一个上游 Key。树里没有 Key 时返回 null
// （无从判断，别误报）。并集语义下它只会因为「勾了已删除的项」而为 false。
export function selectionHasSource(selection:SourceSelection,index:SourceIndex): boolean | null {
  if (unrestricted(selection)) return true;
  const sets = selectionSets(selection);
  let total = 0;
  for (const site of index.sites) {
    for (const account of site.accounts ?? []) {
      for (const token of account.tokens ?? []) {
        total++;
        if (matchSets(sets,site.id,account.id,token.id,{siteName:site.name,accountName:account.name,tokenName:token.name})) return true;
      }
    }
  }
  if (total === 0) return null;
  return false;
}

// 整棵来源树的规模：工具栏用它告诉运营「这里一共有多少东西」，也用来决定
// 默认展开到什么程度（来源少时全展开方便，来源多时默认只到站点级）。
export function sourceTotals(index:SourceIndex):SourceCoverage {
  const out:SourceCoverage = {sites:0,accounts:0,tokens:0,disabled:0};
  for (const site of index.sites) {
    out.sites++;
    if (!site.enabled) out.disabled++;
    for (const account of site.accounts ?? []) {
      out.accounts++;
      if (!account.enabled) out.disabled++;
      for (const token of account.tokens ?? []) {
        out.tokens++;
        if (!tokenUsable(token)) out.disabled++;
      }
    }
  }
  return out;
}

// 某个节点子树里「已被授权 / 一共多少」的上游 Key。折叠着的父级靠它显示
// 「已选 3 / 12」，不必展开就知道里面挑了几个。
export function subtreeGrant(sets:SelectionSets,index:SourceIndex,kind:SourceKind,id:number):{granted:number;total:number} {
  if (kind === 'token') return {granted:sets.tokens.has(id) ? 1 : 0,total:1};
  const site = kind === 'site' ? index.siteById.get(id) : index.accountById.get(id)?.site;
  const accounts = kind === 'site' ? (site?.accounts ?? []) : (index.accountById.get(id) ? [index.accountById.get(id)!.account] : []);
  let granted = 0;
  let total = 0;
  for (const account of accounts) {
    for (const token of account.tokens ?? []) {
      total++;
      if (site && matchSets(sets,site.id,account.id,token.id,{siteName:site.name,accountName:account.name,tokenName:token.name})) granted++;
    }
  }
  return {granted,total};
}

// 规则命中情况：每条规则命中了树上哪些站点/账号/Key，编辑器用它把「这条规则现在
// 生效到什么程度」直接显示出来（改名、停用、新增都能一眼看到）。
// problem 是语法错误（与后端 normalizeSourcePatterns 同一套校验），编辑器据此标红。
export type RuleHit = {kind:SourceKind;rule:string;ids:number[];names:string[];problem?:string};

export function ruleHits(selection:SourceSelection,index:SourceIndex): RuleHit[] {
  const rules = rulesOf(selection);
  const out:RuleHit[] = [];
  const sites = index.sites.map(site=>({id:site.id,name:site.name}));
  const accounts = index.sites.flatMap(site=>(site.accounts ?? []).map(account=>({id:account.id,name:account.name})));
  const tokens = index.sites.flatMap(site=>(site.accounts ?? []).flatMap(account=>(account.tokens ?? []).map(token=>({id:token.id,name:token.name}))));
  const collect = (kind:SourceKind,patterns:string[] | undefined,pool:{id:number;name:string}[]) => {
    for (const rule of patterns ?? []) {
      const hits = pool.filter(item=>nameMatches([rule],item.name));
      out.push({kind,rule,ids:hits.map(item=>item.id),names:hits.map(item=>item.name),problem:checkPattern(rule)});
    }
  };
  collect('site',rules.site,sites);
  collect('account',rules.account,accounts);
  collect('token',rules.token,tokens);
  return out;
}

// 每一层规则的概况：写了几条、合计命中多少个对象（同一对象被多条命中只算一次）、
// 其中几条语法有问题。规则卡片头部用它显示「2 条 · 命中 3」。
export type RuleLevelSummary = {kind:SourceKind;rules:number;hits:number;invalid:number};

export function ruleLevelSummary(selection:SourceSelection,index:SourceIndex):RuleLevelSummary[] {
  const hits = ruleHits(selection,index);
  return sourceKinds.map(kind=>{
    const level = hits.filter(hit=>hit.kind===kind);
    return {kind,rules:level.length,hits:new Set(level.flatMap(hit=>hit.ids)).size,invalid:level.filter(hit=>hit.problem).length};
  });
}

// 规则输入框的解析：逗号 / 中文逗号 / 顿号 / 分号 / 换行分隔，逐条去空白、去重。
// 故意不按空格切：站点、账号、Key 的显示名里可能有空格，按空格切就永远写不出
// 这类规则（后端只 trim 两端，不会拆）。
export function parseRuleDraft(text:string):string[] {
  const out:string[] = [];
  const seen = new Set<string>();
  for (const raw of text.split(/[,，、;；\r\n]+/)) {
    const pattern = raw.trim();
    if (!pattern || seen.has(pattern)) continue;
    seen.add(pattern);
    out.push(pattern);
  }
  return out;
}

export type RuleSyntax = 'exact' | 'glob' | 'regex';

// 规则用的是哪种语法，卡片上用它打标签：精确名 / 通配 / 正则。
export function ruleSyntax(pattern:string):RuleSyntax {
  if (pattern.startsWith(REGEX_PREFIX)) return 'regex';
  return /[*?]/.test(pattern) ? 'glob' : 'exact';
}

// 把输入框里的草稿并进某一层规则：已有的跳过，语法错误的、超出上限的拒绝并说明原因。
// 返回新数组与本次真正加进去的规则，界面据此决定是否清空输入框。
export type RuleAddResult = {patterns:string[];added:string[];error?:string};

export function addSourceRules(existing:readonly string[],draft:string):RuleAddResult {
  const patterns = [...existing];
  const known = new Set(patterns);
  const added:string[] = [];
  let error:string|undefined;
  for (const pattern of parseRuleDraft(draft)) {
    if (known.has(pattern)) continue;
    const problem = checkPattern(pattern);
    if (problem) { error = error ?? problem; continue; }
    if (patterns.length >= SOURCE_RULES_MAX_PER_LEVEL) {
      error = `每层最多 ${SOURCE_RULES_MAX_PER_LEVEL} 条规则`;
      break;
    }
    known.add(pattern);
    patterns.push(pattern);
    added.push(pattern);
  }
  return {patterns,added,error};
}

// 请求体里的来源字段：三个 ID 列表 + 名字规则。规则原样提交，不会在保存时展开。
export function selectionPayload(selection:SourceSelection):{
  siteIds:number[];accountIds:number[];tokenIds:number[];sourceRules:SourceRules;
} {
  return {siteIds:selection.siteIds,accountIds:selection.accountIds,tokenIds:selection.tokenIds,sourceRules:rulesOf(selection)};
}

// 选中的摘要 chips：`站点 自己（2 账号 / 7 Key）`，规则单独一条。
// 逐项一枚标签，只适合少量勾选；签发页的「已授权明细」用 grantGroups 按站点聚合。
export type SourceChip = {key:string;kind:SourceKind|'rule';text:string;detail:string;disabled:boolean};

export function summaryChips(selection:SourceSelection,index:SourceIndex): SourceChip[] {
  const chips: SourceChip[] = [];
  for (const siteId of selection.siteIds) {
    const site = index.siteById.get(siteId);
    const accounts = site?.accounts ?? [];
    const tokens = accounts.reduce((sum,account)=>sum+(account.tokens?.length ?? 0),0);
    const disabled = !site || !site.enabled || accounts.some(account=>!account.enabled) || accounts.some(account=>(account.tokens ?? []).some(token=>!tokenUsable(token)));
    chips.push({key:sourceKey('site',siteId),kind:'site',text:'站点 ' + (site?.name || '#' + siteId),detail:accounts.length + ' 账号 / ' + tokens + ' Key',disabled});
  }
  for (const accountId of selection.accountIds) {
    const found = index.accountById.get(accountId);
    const tokens = found?.account.tokens ?? [];
    chips.push({key:sourceKey('account',accountId),kind:'account',text:'账号 ' + (found ? found.site.name + ' / ' + found.account.name : '#' + accountId),detail:tokens.length + ' Key',disabled:!found || !found.account.enabled || tokens.some(token=>!tokenUsable(token))});
  }
  for (const tokenId of selection.tokenIds) {
    const found = index.tokenById.get(tokenId);
    const token = found?.token;
    const detail = !token ? '已不存在' : !token.enabled ? '已停用' : !token.hasKey ? '缺少密钥' : (token.models != null ? token.models + ' 模型' : '可用');
    chips.push({key:sourceKey('token',tokenId),kind:'token',text:'Key ' + (found ? found.site.name + ' / ' + found.account.name + ' / ' + found.token.name : '#' + tokenId),detail,disabled:!token || !tokenUsable(token)});
  }
  for (const hit of ruleHits(selection,index)) {
    const label = hit.kind === 'site' ? '站点' : hit.kind === 'account' ? '账号' : 'Key';
    chips.push({key:'rule:'+hit.kind+':'+hit.rule,kind:'rule',text:label + '规则 ' + hit.rule,detail:'命中 ' + hit.ids.length,disabled:hit.ids.length === 0});
  }
  return chips;
}

// 「已授权明细」按站点聚合：一行一个站点，写清这份授权是整站、哪几个账号、
// 还是哪几个单独的 Key。来源一多，逐项一枚标签会把抽屉撑爆，聚合后才看得完。
// 明细也顺手带上「现在有几把 Key 用不了、为什么」：同一份授权在倍率窗口改过之后会
// 变成不可用，运营不打开树也该看见。
export type GrantAccount = {id:number;name:string;tokens:number;disabled:boolean;missing:boolean};
export type GrantToken = {id:number;name:string;accountName:string;detail:string;disabled:boolean;missing:boolean;blocks:SourceBlock[]};
export type GrantGroup = {
  key:string;
  siteId:number;
  siteName:string;
  missing:boolean;
  disabled:boolean;
  // 这行授权覆盖的 Key 里，现在承载不了请求的数量（含停用与倍率窗口），以及其中
  // 因倍率被排除的数量。
  blockedTokens:number;
  rateBlocked:number;
  // 整站授权（含以后新增的账号）。
  whole:boolean;
  accounts:GrantAccount[];
  tokens:GrantToken[];
  accountCount:number;
  tokenCount:number;
  // 取消这一整行：只动这个站点的显式勾选，规则与其他站点不受影响。
  remove:(selection:SourceSelection)=>SourceSelection;
};

const tokenDetail = (token:KeySourceToken|undefined):string =>
  !token ? '已不存在' : !token.enabled ? '已停用' : !token.hasKey ? '缺少密钥' : (token.models != null ? token.models + ' 模型' : '可用');

const isRateBlock = (block:SourceBlock) => block.code === 'rate_unknown' || block.code === 'rate_below' || block.code === 'rate_above';

function tallyAvailability(triples:SourceTriple[],window?:RateWindow):{blocked:number;rateBlocked:number} {
  let blocked = 0;
  let rateBlocked = 0;
  for (const triple of triples) {
    const blocks = availabilityOf(triple,window).blocks;
    if (blocks.length===0) continue;
    blocked++;
    if (blocks.some(isRateBlock)) rateBlocked++;
  }
  return {blocked,rateBlocked};
}

export function grantGroups(selection:SourceSelection,index:SourceIndex,window?:RateWindow):GrantGroup[] {
  const groups = new Map<string,GrantGroup>();
  // 取消一个站点下的全部显式勾选：站点本身、它下面的账号、它下面的 Key。
  const removeSite = (siteId:number) => (current:SourceSelection):SourceSelection => {
    const accountIds = new Set(accountsOfSite(index,siteId).map(account=>account.id));
    const tokenIds = new Set(accountsOfSite(index,siteId).flatMap(account=>(account.tokens ?? []).map(token=>token.id)));
    return {
      ...current,
      siteIds:current.siteIds.filter(id=>id!==siteId),
      accountIds:current.accountIds.filter(id=>!accountIds.has(id)),
      tokenIds:current.tokenIds.filter(id=>!tokenIds.has(id)),
    };
  };
  const triplesOfSite = (site:KeySourceSite) =>
    (site.accounts ?? []).flatMap(account=>(account.tokens ?? []).map(token=>({token,account,site})));
  const siteGroup = (siteId:number):GrantGroup => {
    const site = index.siteById.get(siteId);
    const accounts = site?.accounts ?? [];
    return {
      key:sourceKey('site',siteId),
      siteId,
      siteName:site?.name || '#' + siteId,
      missing:!site,
      disabled:!site || !site.enabled,
      blockedTokens:0,
      rateBlocked:0,
      whole:false,
      accounts:[],
      tokens:[],
      accountCount:accounts.length,
      tokenCount:accounts.reduce((sum,account)=>sum+(account.tokens?.length ?? 0),0),
      remove:removeSite(siteId),
    };
  };
  const orphanGroup = (key:string,label:string,remove:(current:SourceSelection)=>SourceSelection):GrantGroup =>
    ({key,siteId:-1,siteName:label,missing:true,disabled:true,blockedTokens:0,rateBlocked:0,whole:false,accounts:[],tokens:[],accountCount:0,tokenCount:0,remove});
  const groupFor = (found:{site:KeySourceSite}|undefined,id:number,kind:SourceKind):GrantGroup => {
    if (found) {
      const key = sourceKey('site',found.site.id);
      let group = groups.get(key);
      if (!group) { group = siteGroup(found.site.id); groups.set(key,group); }
      return group;
    }
    const key = 'missing:' + kind + ':' + id;
    let group = groups.get(key);
    if (!group) {
      group = orphanGroup(key,kind==='account' ? '已不存在的账号' : '已不存在的上游 Key',current => ({
        ...current,
        accountIds:kind==='account' ? current.accountIds.filter(value=>value!==id) : current.accountIds,
        tokenIds:kind==='token' ? current.tokenIds.filter(value=>value!==id) : current.tokenIds,
      }));
      groups.set(key,group);
    }
    return group;
  };
  for (const siteId of selection.siteIds) {
    const group = siteGroup(siteId);
    group.whole = true;
    group.disabled = group.disabled || accountsOfSite(index,siteId).some(account=>!account.enabled || (account.tokens ?? []).some(token=>!tokenUsable(token)));
    groups.set(group.key,group);
  }
  for (const accountId of selection.accountIds) {
    const found = index.accountById.get(accountId);
    const group = groupFor(found,accountId,'account');
    const tokens = found?.account.tokens ?? [];
    group.accounts.push({
      id:accountId,
      name:found?.account.name || '#' + accountId,
      tokens:tokens.length,
      disabled:!found || !found.account.enabled || tokens.some(token=>!tokenUsable(token)),
      missing:!found,
    });
    if (!found) group.disabled = true;
  }
  for (const tokenId of selection.tokenIds) {
    const found = index.tokenById.get(tokenId);
    const group = groupFor(found,tokenId,'token');
    group.tokens.push({
      id:tokenId,
      name:found?.token.name || '#' + tokenId,
      accountName:found?.account.name || '',
      detail:tokenDetail(found?.token),
      disabled:!found || !tokenUsable(found.token),
      missing:!found,
      blocks:availabilityOf(found,window).blocks,
    });
    if (!found) group.disabled = true;
  }
  // 一行授权覆盖的 Key 用 token ID 去重后再统计：整站授权与它下面的账号授权会落在
  // 同一行里，逐项累加会把同一把 Key 数两遍。
  const covered = (group:GrantGroup):number[] => {
    const site = group.siteId>=0 ? index.siteById.get(group.siteId) : undefined;
    if (!site) return [];
    if (group.whole) return triplesOfSite(site).map(triple=>triple.token.id);
    const ids = new Set<number>(group.tokens.map(token=>token.id));
    for (const entry of group.accounts) for (const token of tokensOfAccount(index,entry.id)) ids.add(token.id);
    return [...ids];
  };
  for (const group of groups.values()) {
    const triples = covered(group).flatMap(id=>{
      const found = index.tokenById.get(id);
      return found ? [found] : [];
    });
    const tally = tallyAvailability(triples,window);
    group.blockedTokens = tally.blocked;
    group.rateBlocked = tally.rateBlocked;
  }
  return [...groups.values()];
}

// 搜索与筛选：按名称过滤，命中父级时保留整棵子树；返回需要展开的父级 key，让命中项可见。
// mode 是互斥的四选一（界面用分段控件给出）：全部 / 仅可用 / 仅被排除 / 仅已选。
//   · usable  ：只留现在真的会被网关选中的 Key（开关、凭证、倍率窗口一起判）；
//   · blocked ：反过来，只留承载不了请求的 Key，用来在大树里定位「为什么没流量」；
//   · selected：只留被授权的项（勾选或规则命中都算），用来在大树里复查「到底授了哪些」。
export type SourceFilterMode = 'all' | 'usable' | 'blocked' | 'selected';
export type SourceFilterOptions = {mode?:SourceFilterMode;index?:SourceIndex;selection?:SourceSelection;rate?:RateWindow};
export type FilteredSources = {sites:KeySourceSite[];expandedKeys:string[]};

export function filterSourceTree(sites:KeySourceSite[],query:string,options:SourceFilterOptions={}): FilteredSources {
  const keyword = query.trim().toLowerCase();
  const mode = options.mode ?? 'all';
  // 没有任何过滤条件时原样返回同一个数组，调用方可以靠引用判断「没过滤」。
  if (!keyword && mode === 'all') return {sites,expandedKeys:[]};
  const index = options.index ?? indexSources({sites});
  const sets = selectionSets(options.selection ?? emptySelection);
  const expandedKeys:string[] = [];
  const matchedSites:KeySourceSite[] = [];
  for (const site of sites) {
    const siteHit = keyword !== '' && site.name.toLowerCase().includes(keyword);
    const accounts:KeySourceAccount[] = [];
    for (const account of site.accounts ?? []) {
      const accountHit = siteHit || (keyword !== '' && account.name.toLowerCase().includes(keyword));
      let tokens = (account.tokens ?? []).filter(token=>accountHit || token.name.toLowerCase().includes(keyword));
      const accountGranted = grantOriginWith(sets,index,'account',account.id) !== 'none';
      // 「可用 / 被排除」按同一份判定切开，两边的并集正好是整棵子树。
      const usable = (token:KeySourceToken) => availabilityOf({site,account,token},options.rate).usable;
      if (mode === 'usable') tokens = tokens.filter(usable);
      else if (mode === 'blocked') tokens = tokens.filter(token=>!usable(token));
      // 账号本身已被整块授权时保留它下面的全部 Key；只有部分 Key 被单独勾中时只留那些。
      else if (mode === 'selected' && !accountGranted) tokens = tokens.filter(token=>grantOriginWith(sets,index,'token',token.id) !== 'none');
      const keep = mode === 'usable' || mode === 'blocked' ? tokens.length > 0
        : mode === 'selected' ? accountGranted || tokens.length > 0
        : accountHit || tokens.length > 0;
      if (!keep) continue;
      accounts.push({...account,tokens});
      // 「仅已选」下整块授权的账号不必展开（展开也只是重复「都在范围内」）；
      // 其余情况展开到账号，让命中 / 被单独勾中的 / 被排除的 Key 直接可见。
      if (mode === 'all' || mode === 'blocked' ? tokens.length > 0 : mode === 'selected' ? !accountGranted && tokens.length > 0 : false) {
        expandedKeys.push(sourceKey('account',account.id));
      }
    }
    // usable / blocked 下账号能否被保留已经由它下面是否还有 Key 说明：站点停用或账号
    // 停用会让整棵子树的 Key 都落到被排除那一侧，不需要再单独判一次开关。
    const keepSite = mode === 'usable' || mode === 'blocked' ? accounts.length > 0
      : mode === 'selected' ? grantOriginWith(sets,index,'site',site.id) !== 'none' || accounts.length > 0
      : siteHit || accounts.length > 0;
    if (!keepSite) continue;
    matchedSites.push({...site,accounts});
    expandedKeys.push(sourceKey('site',site.id));
  }
  return {sites:matchedSites,expandedKeys};
}

// 当前筛选结果里的全部上游 Key id：「全选筛选出的 Key」批量勾选用。
export function filteredTokenIds(sites:KeySourceSite[]):number[] {
  return sites.flatMap(site=>(site.accounts ?? []).flatMap(account=>(account.tokens ?? []).map(token=>token.id)));
}
