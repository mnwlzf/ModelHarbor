// 来源选择的纯逻辑：站点 → 账号 → 上游 Key 三级树的勾选语义与摘要文案。
// 抽出来是因为「勾父级只落库父级 ID」这条规则最容易写错，而它直接决定这个 Key
// 以后还能不能用新增的 Key；放在纯函数里可以用 node --test 逐条盯住。
import type {KeySourceAccount,KeySourceSite,KeySourceToken,KeySources,SourceRules} from './api.ts';
import {scopeAllows} from './modelmatch.ts';

// 落库语义：siteIds = 该站点下所有账号（含未来新增），accountIds = 该账号下所有
// 当前 Key，tokenIds = 单个 Key，rules = 名字规则（命中即授权，也含未来新增）。
// 三级之间是**并集**：勾中的每个节点是一个独立分支，跨分支勾选（站点 A + 站点 B
// 的账号）两边都生效，而不是互相排除。
export type SourceSelection = {siteIds:number[];accountIds:number[];tokenIds:number[];rules?:SourceRules};
export type SourceKind = 'site' | 'account' | 'token';

export const emptyRules: SourceRules = {site:[],account:[],token:[]};
export const emptySelection: SourceSelection = {siteIds:[],accountIds:[],tokenIds:[],rules:emptyRules};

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

// 某个节点是否已被授权：父级选中（或父级名字被规则命中）意味着整棵子树都被授权。
export function selectionIncludes(selection:SourceSelection,index:SourceIndex,kind:SourceKind,id:number): boolean {
  const rules = rulesOf(selection);
  if (kind === 'site') {
    if (selection.siteIds.includes(id)) return true;
    const site = index.siteById.get(id);
    return !!site && nameMatches(rules.site,site.name);
  }
  if (kind === 'account') {
    if (selection.accountIds.includes(id)) return true;
    const found = index.accountById.get(id);
    if (!found) return false;
    return selection.siteIds.includes(found.site.id) ||
      nameMatches(rules.site,found.site.name) ||
      nameMatches(rules.account,found.account.name);
  }
  if (selection.tokenIds.includes(id)) return true;
  const found = index.tokenById.get(id);
  if (!found) return false;
  return selection.siteIds.includes(found.site.id) ||
    selection.accountIds.includes(found.account.id) ||
    nameMatches(rules.token,found.token.name) ||
    nameMatches(rules.account,found.account.name) ||
    nameMatches(rules.site,found.site.name);
}

// 实际覆盖到的来源数，与后端 summarizeSources 同一套算法：按树遍历，授权是
// 「任一分支命中即通过」；某个站点下没有任何被授权的 Key，就不算覆盖到这个站点。
// 服务端给了 sourcesSummary 就直接用服务端的，这里只是没有该字段时的本地版本。
export type SourceCoverage = {sites:number;accounts:number;tokens:number;disabled:number};

export function selectionMatches(selection:SourceSelection,siteId:number,accountId:number,tokenId:number,names?:{siteName?:string;accountName?:string;tokenName?:string}):boolean {
  const rules = rulesOf(selection);
  if (selection.siteIds.includes(siteId)) return true;
  if (selection.accountIds.includes(accountId)) return true;
  if (selection.tokenIds.includes(tokenId)) return true;
  return nameMatches(rules.site,names?.siteName ?? '') ||
    nameMatches(rules.account,names?.accountName ?? '') ||
    nameMatches(rules.token,names?.tokenName ?? '');
}

const unrestricted = (selection:SourceSelection):boolean => {
  const rules = rulesOf(selection);
  return selection.siteIds.length === 0 && selection.accountIds.length === 0 && selection.tokenIds.length === 0 &&
    (rules.site?.length ?? 0) === 0 && (rules.account?.length ?? 0) === 0 && (rules.token?.length ?? 0) === 0;
};

// 完全没勾也没写规则 = 不限来源。导出给本地预览用，避免两处各写一遍。
export const selectionUnrestricted = unrestricted;

export function sourceCoverage(selection:SourceSelection,index:SourceIndex): SourceCoverage {
  // 完全没限制 = 「全部来源」，列表页会显示成「全部来源」，不参与计数。
  if (unrestricted(selection)) return {sites:0,accounts:0,tokens:0,disabled:0};
  const out:SourceCoverage = {sites:0,accounts:0,tokens:0,disabled:0};
  for (const site of index.sites) {
    let siteUsed = false;
    for (const account of site.accounts ?? []) {
      let accountUsed = false;
      for (const token of account.tokens ?? []) {
        if (!selectionMatches(selection,site.id,account.id,token.id,{siteName:site.name,accountName:account.name,tokenName:token.name})) continue;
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
  for (const siteId of selection.siteIds) if (!coveredSites.has(siteId) && selectionMatches(selection,siteId,-1,-1)) { out.sites++; out.disabled++; }
  for (const accountId of selection.accountIds) if (!coveredAccounts.has(accountId) && selectionMatches(selection,-1,accountId,-1)) { out.accounts++; out.disabled++; }
  for (const tokenId of selection.tokenIds) if (!coveredTokens.has(tokenId) && selectionMatches(selection,-1,-1,tokenId)) { out.tokens++; out.disabled++; }
  return out;
}

// 这套来源组合到底能不能命中任何一个上游 Key。树里没有 Key 时返回 null
// （无从判断，别误报）。并集语义下它只会因为「勾了已删除的项」而为 false。
export function selectionHasSource(selection:SourceSelection,index:SourceIndex): boolean | null {
  if (unrestricted(selection)) return true;
  let total = 0;
  for (const site of index.sites) {
    for (const account of site.accounts ?? []) {
      for (const token of account.tokens ?? []) {
        total++;
        if (selectionMatches(selection,site.id,account.id,token.id,{siteName:site.name,accountName:account.name,tokenName:token.name})) return true;
      }
    }
  }
  if (total === 0) return null;
  return false;
}

// 规则命中情况：每条规则命中了树上哪些站点/账号/Key，编辑器用它把「这条规则现在
// 生效到什么程度」直接显示出来（改名、停用、新增都能一眼看到）。
export type RuleHit = {kind:SourceKind;rule:string;ids:number[];names:string[]};

export function ruleHits(selection:SourceSelection,index:SourceIndex): RuleHit[] {
  const rules = rulesOf(selection);
  const out:RuleHit[] = [];
  const sites = index.sites.map(site=>({id:site.id,name:site.name}));
  const accounts = index.sites.flatMap(site=>(site.accounts ?? []).map(account=>({id:account.id,name:account.name})));
  const tokens = index.sites.flatMap(site=>(site.accounts ?? []).flatMap(account=>(account.tokens ?? []).map(token=>({id:token.id,name:token.name}))));
  const collect = (kind:SourceKind,patterns:string[] | undefined,pool:{id:number;name:string}[]) => {
    for (const rule of patterns ?? []) {
      const hits = pool.filter(item=>nameMatches([rule],item.name));
      out.push({kind,rule,ids:hits.map(item=>item.id),names:hits.map(item=>item.name)});
    }
  };
  collect('site',rules.site,sites);
  collect('account',rules.account,accounts);
  collect('token',rules.token,tokens);
  return out;
}

// 请求体里的来源字段：三个 ID 列表 + 名字规则。规则原样提交，不会在保存时展开。
export function selectionPayload(selection:SourceSelection):{
  siteIds:number[];accountIds:number[];tokenIds:number[];sourceRules:SourceRules;
} {
  return {siteIds:selection.siteIds,accountIds:selection.accountIds,tokenIds:selection.tokenIds,sourceRules:rulesOf(selection)};
}

// 选中的摘要 chips：`站点 自己（2 账号 / 7 Key）`，规则单独一条。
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

// 搜索：按名称过滤，命中父级时保留整棵子树；返回需要展开的父级 key，让命中项可见。
export type FilteredSources = {sites:KeySourceSite[];expandedKeys:string[]};

export function filterSourceTree(sites:KeySourceSite[],query:string): FilteredSources {
  const keyword = query.trim().toLowerCase();
  if (!keyword) return {sites,expandedKeys:[]};
  const expandedKeys:string[] = [];
  const matchedSites:KeySourceSite[] = [];
  for (const site of sites) {
    const siteHit = site.name.toLowerCase().includes(keyword);
    const accounts:KeySourceAccount[] = [];
    for (const account of site.accounts ?? []) {
      const accountHit = siteHit || account.name.toLowerCase().includes(keyword);
      const tokens = (account.tokens ?? []).filter(token=>accountHit || token.name.toLowerCase().includes(keyword));
      if (!accountHit && tokens.length === 0) continue;
      accounts.push({...account,tokens});
      if (tokens.length > 0) expandedKeys.push(sourceKey('account',account.id));
    }
    if (!siteHit && accounts.length === 0) continue;
    matchedSites.push({...site,accounts});
    expandedKeys.push(sourceKey('site',site.id));
  }
  return {sites:matchedSites,expandedKeys};
}
