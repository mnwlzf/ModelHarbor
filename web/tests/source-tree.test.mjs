import test from 'node:test';
import assert from 'node:assert/strict';
import {addSourceRules, addTokenGrants, availabilityOf, blockedSources, checkedToSelection, expandSelection, filterSourceTree, filteredTokenIds, grantGroups, grantOrigin, indexSources, parseRuleDraft, parseSourceKey, rateWindowActive, ruleHits, ruleLevelSummary, ruleSyntax, selectionHasSource, selectionIncludes, selectionMatches, selectionSets, sourceCoverage, sourceTotals, subtreeBlocks, subtreeGrant, summarizeBlocks, summaryChips} from '../src/source-tree.ts';

// 三级来源树：站点 → 账号 → 上游 Key。第三个站点的账号/Key 是停用态，
// 用来验证「停用仍可勾选，但要计数并提示」。
const sources = {sites: [
  {id: 3, name: '自己', enabled: true, accounts: [
    {id: 4, name: 'zf', enabled: true, tokens: [
      {id: 10, name: 'ds', enabled: true, hasKey: true, models: 4, availableModels: 4},
      {id: 11, name: 'ds-backup', enabled: false, hasKey: true},
    ]},
    {id: 5, name: 'other', enabled: false, tokens: [
      {id: 12, name: 'o1', enabled: true, hasKey: true},
    ]},
  ]},
  {id: 7, name: '备用站点', enabled: true, accounts: [
    {id: 8, name: 'bk', enabled: true, tokens: [
      {id: 14, name: 'b1', enabled: true, hasKey: true},
    ]},
  ]},
]};
const index = indexSources(sources);

test('cascade checkboxes collapse to the parent that was actually authorized', () => {
  // 勾站点：级联会把所有子 Key 一块报上来，落库只能有 siteIds。
  assert.deepEqual(checkedToSelection(['site:3', 'account:4', 'token:10', 'token:11', 'account:5', 'token:12'], index), {siteIds: [3], accountIds: [], tokenIds: []});
  // 勾账号：只写 accountIds。
  assert.deepEqual(checkedToSelection(['account:4', 'token:10', 'token:11'], index), {siteIds: [], accountIds: [4], tokenIds: []});
  // 父级半选（只勾了两个 Key）时父级不在 checked 里，两个 Key 原样保留。
  assert.deepEqual(checkedToSelection(['token:10', 'token:11'], index), {siteIds: [], accountIds: [], tokenIds: [10, 11]});
  // 站点 + 另一个站点下的账号：两类授权并存。
  assert.deepEqual(checkedToSelection(['site:3', 'account:4', 'token:10', 'account:8', 'token:14'], index), {siteIds: [3], accountIds: [8], tokenIds: []});
  // 脏 key 直接忽略。
  assert.deepEqual(checkedToSelection(['site:x', 'nonsense'], index), {siteIds: [], accountIds: [], tokenIds: []});
});

test('expanding parents pins the current child keys only', () => {
  assert.deepEqual(expandSelection({siteIds: [3], accountIds: [], tokenIds: []}, index), {siteIds: [], accountIds: [], tokenIds: [10, 11, 12], rules: {site: [], account: [], token: []}});
  assert.deepEqual(expandSelection({siteIds: [], accountIds: [8, 4], tokenIds: [12]}, index), {siteIds: [], accountIds: [], tokenIds: [10, 11, 12, 14], rules: {site: [], account: [], token: []}});
  assert.deepEqual(expandSelection({siteIds: [], accountIds: [], tokenIds: [10]}, index), {siteIds: [], accountIds: [], tokenIds: [10], rules: {site: [], account: [], token: []}});
  // 展开只动 ID，名字规则原样保留。
  assert.deepEqual(expandSelection({siteIds: [3], accountIds: [], tokenIds: [], rules: {token: ['ds*']}}, index).rules, {token: ['ds*']});
});

test('a selected parent authorizes the whole subtree in read-only views', () => {
  assert.equal(selectionIncludes({siteIds: [3], accountIds: [], tokenIds: []}, index, 'site', 3), true);
  assert.equal(selectionIncludes({siteIds: [3], accountIds: [], tokenIds: []}, index, 'account', 5), true);
  assert.equal(selectionIncludes({siteIds: [3], accountIds: [], tokenIds: []}, index, 'token', 12), true);
  // 只授权了账号 4，账号 5 与它下面的 Key 都不算。
  assert.equal(selectionIncludes({siteIds: [], accountIds: [4], tokenIds: []}, index, 'account', 5), false);
  assert.equal(selectionIncludes({siteIds: [], accountIds: [4], tokenIds: []}, index, 'token', 12), false);
  assert.equal(selectionIncludes({siteIds: [], accountIds: [4], tokenIds: []}, index, 'token', 10), true);
  assert.equal(selectionIncludes({siteIds: [7], accountIds: [], tokenIds: []}, index, 'token', 10), false);
});

test('coverage counts what the key can actually reach, including disabled items', () => {
  // 站点 3：2 个账号 / 3 个 Key；停用项 = 账号 5 + Key 11。
  assert.deepEqual(sourceCoverage({siteIds: [3], accountIds: [], tokenIds: []}, index), {sites: 1, accounts: 2, tokens: 3, disabled: 2});
  assert.deepEqual(sourceCoverage({siteIds: [], accountIds: [], tokenIds: []}, index), {sites: 0, accounts: 0, tokens: 0, disabled: 0});
  assert.deepEqual(sourceCoverage({siteIds: [], accountIds: [8], tokenIds: []}, index), {sites: 1, accounts: 1, tokens: 1, disabled: 0});
  // 已被站点覆盖的 Key 不再重复计数；树里没有的 ID 按「已不存在」计。
  assert.deepEqual(sourceCoverage({siteIds: [7], accountIds: [], tokenIds: [14]}, index), {sites: 1, accounts: 1, tokens: 1, disabled: 0});
  assert.deepEqual(sourceCoverage({siteIds: [], accountIds: [], tokenIds: [999]}, index), {sites: 0, accounts: 0, tokens: 1, disabled: 1});
});

test('the three source levels are a union, so cross-branch picks both work', () => {
  assert.equal(selectionMatches({siteIds: [3], accountIds: [], tokenIds: []}, 3, 4, 10), true);
  // 站点 3 + 站点 7 下的账号 8：两个独立分支，两边都生效（以前是交集=空）。
  assert.equal(selectionMatches({siteIds: [3], accountIds: [8], tokenIds: []}, 3, 4, 10), true);
  assert.equal(selectionMatches({siteIds: [3], accountIds: [8], tokenIds: []}, 7, 8, 14, {siteName: '备用站点', accountName: 'bk', tokenName: 'b1'}), true);
  assert.equal(selectionHasSource({siteIds: [3], accountIds: [8], tokenIds: []}, index), true);
  assert.equal(selectionHasSource({siteIds: [3], accountIds: [], tokenIds: []}, index), true);
  assert.equal(selectionHasSource({siteIds: [], accountIds: [], tokenIds: [10]}, index), true);
  // 跨分支覆盖数 = 两个分支之和，不再互相抵消：站点 3（2 账号/3 Key，停用 2）+ 账号 8（1 Key）。
  assert.deepEqual(sourceCoverage({siteIds: [3], accountIds: [8], tokenIds: []}, index), {sites: 2, accounts: 3, tokens: 4, disabled: 2});
  // 空树无从判断，不误报。
  assert.equal(selectionHasSource({siteIds: [3], accountIds: [], tokenIds: []}, indexSources({sites: []})), null);
});

test('name rules admit sources that did not exist when the policy was written', () => {
  // Key 名规则：命中即授权，与 ID 勾选取并集。树上 Key 名：ds / ds-backup / o1 / b1。
  const byKey = {siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['ds*']}};
  assert.equal(selectionMatches(byKey, 3, 4, 10, {siteName: '自己', accountName: 'zf', tokenName: 'ds'}), true);
  assert.equal(selectionMatches(byKey, 7, 8, 14, {siteName: '备用站点', accountName: 'bk', tokenName: 'b1'}), false);
  // 以后新增的 Key 也会被同一条规则命中。
  assert.equal(selectionMatches(byKey, 9, 90, 900, {siteName: '新站', accountName: '新账号', tokenName: 'ds-v2'}), true);
  // 正则规则按搜索匹配（与 Go 的 MatchString 一致），所以 `re:^ds-` 也命中 ds-backup；
  // 精确名仍然不做前缀匹配。
  assert.equal(selectionMatches({siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['re:^ds-.*']}}, 3, 4, 11, {tokenName: 'ds-backup'}), true);
  assert.equal(selectionMatches({siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['re:^ds-']}}, 3, 4, 11, {tokenName: 'ds-backup'}), true);
  assert.equal(selectionMatches({siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['re:^b1$']}}, 3, 4, 11, {tokenName: 'ds-backup'}), false);
  assert.equal(selectionMatches({siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['ds']}}, 3, 4, 11, {tokenName: 'ds-backup'}), false);
  // 规则与 ID 并集：规则没命中的，ID 仍可授权。
  assert.equal(selectionMatches({siteIds: [7], accountIds: [], tokenIds: [], rules: {token: ['ds*']}}, 7, 8, 14, {tokenName: 'b1'}), true);
  // 规则命中数为 0 时也要能看出来（写错了规则 / 对象还没出现）。
  const hits = ruleHits({siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['ds*', 'nope-*']}}, index);
  assert.deepEqual(hits.map(hit => [hit.rule, hit.names.length]), [['ds*', 2], ['nope-*', 0]]);
  // 规则授权的节点在只读视图里显示为已授权。
  assert.equal(selectionIncludes({siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['ds*']}}, index, 'token', 10), true);
  assert.equal(selectionIncludes({siteIds: [], accountIds: [], tokenIds: [], rules: {site: ['自己']}}, index, 'account', 5), true);
});

test('summary chips spell out what each authorization covers', () => {
  const chips = summaryChips({siteIds: [3], accountIds: [8], tokenIds: [10]}, index);
  assert.deepEqual(chips.map(chip => chip.kind), ['site', 'account', 'token']);
  assert.equal(chips[0].text, '站点 自己');
  assert.equal(chips[0].detail, '2 账号 / 3 Key');
  assert.equal(chips[0].disabled, true, '子树里有停用项就要标记');
  assert.equal(chips[1].text, '账号 备用站点 / bk');
  assert.equal(chips[1].detail, '1 Key');
  assert.equal(chips[2].text, 'Key 自己 / zf / ds');
  assert.equal(chips[2].detail, '4 模型');
  // 已删除的来源仍要显示出来，否则运营会以为授权丢了。
  assert.deepEqual(summaryChips({siteIds: [], accountIds: [], tokenIds: [999]}, index).map(chip => chip.detail), ['已不存在']);
});

test('search keeps matching branches and reports what to expand', () => {
  const byAccount = filterSourceTree(sources.sites, 'zf');
  assert.equal(byAccount.sites.length, 1);
  assert.equal(byAccount.sites[0].id, 3);
  assert.deepEqual(byAccount.sites[0].accounts.map(account => account.id), [4]);
  // 账号命中时保留它下面全部 Key（不按 Key 名再过滤）。
  assert.deepEqual(byAccount.sites[0].accounts[0].tokens.map(token => token.id), [10, 11]);
  assert.deepEqual(byAccount.expandedKeys, ['account:4', 'site:3']);
  // Key 名命中也保留祖先，但同级其它 Key 会消失。
  const byToken = filterSourceTree(sources.sites, 'backup');
  assert.deepEqual(byToken.sites[0].accounts[0].tokens.map(token => token.id), [11]);
  // 站点命中时整棵子树都在。
  const bySite = filterSourceTree(sources.sites, '备用');
  assert.deepEqual(bySite.sites.map(site => site.id), [7]);
  assert.deepEqual(bySite.sites[0].accounts[0].tokens.map(token => token.id), [14]);
  // 空搜索原样返回，且不强制展开。
  const empty = filterSourceTree(sources.sites, '   ');
  assert.equal(empty.sites, sources.sites);
  assert.deepEqual(empty.expandedKeys, []);
  assert.deepEqual(filterSourceTree(sources.sites, 'no-such-model').sites, []);
});

test('tree keys round-trip and never turn garbage into an id', () => {
  assert.deepEqual(parseSourceKey('site:3'), {kind: 'site', id: 3});
  assert.deepEqual(parseSourceKey('token:10'), {kind: 'token', id: 10});
  assert.equal(parseSourceKey('site:-1'), null);
  assert.equal(parseSourceKey('site:3x'), null);
  assert.equal(parseSourceKey('99'), null);
});

test('every grant says whether it came from a checkbox or from a name rule', () => {
  // 勾站点：站点、账号、Key 都是按 ID 授权。
  const bySite = {siteIds: [3], accountIds: [], tokenIds: []};
  assert.equal(grantOrigin(bySite, index, 'site', 3), 'id');
  assert.equal(grantOrigin(bySite, index, 'account', 5), 'id');
  assert.equal(grantOrigin(bySite, index, 'token', 12), 'id');
  // 别的站点不受影响。
  assert.equal(grantOrigin(bySite, index, 'site', 7), 'none');
  assert.equal(grantOrigin(bySite, index, 'token', 14), 'none');
  // 规则命中的是「名字」，界面要标成规则，运营才知道取消勾选没用。
  const byRule = {siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['ds*']}};
  assert.equal(grantOrigin(byRule, index, 'token', 10), 'rule');
  assert.equal(grantOrigin(byRule, index, 'account', 4), 'none');
  assert.equal(grantOrigin(byRule, index, 'token', 14), 'none');
  // 上级被规则命中时，下级同样算规则授权。
  assert.equal(grantOrigin({siteIds: [], accountIds: [], tokenIds: [], rules: {site: ['自己']}}, index, 'token', 12), 'rule');
  // 勾选与规则并存：ID 优先，规则只负责它自己命中的那部分。
  const both = {siteIds: [7], accountIds: [], tokenIds: [], rules: {token: ['ds*']}};
  assert.equal(grantOrigin(both, index, 'site', 7), 'id');
  assert.equal(grantOrigin(both, index, 'token', 14), 'id');
  assert.equal(grantOrigin(both, index, 'token', 10), 'rule');
});

test('totals and subtree grants describe how big the tree is and how much of it is granted', () => {
  assert.deepEqual(sourceTotals(index), {sites: 2, accounts: 3, tokens: 4, disabled: 2});
  // 折叠着的站点也要能说出「里面挑了几个」。
  const sets = selectionSets({siteIds: [], accountIds: [], tokenIds: [10, 12]});
  assert.deepEqual(subtreeGrant(sets, index, 'site', 3), {granted: 2, total: 3});
  assert.deepEqual(subtreeGrant(sets, index, 'account', 4), {granted: 1, total: 2});
  assert.deepEqual(subtreeGrant(sets, index, 'site', 7), {granted: 0, total: 1});
});

test('explicit grants are grouped by site so a long selection stays readable', () => {
  const selection = {siteIds: [7], accountIds: [8], tokenIds: [10]};
  const groups = grantGroups(selection, index);
  assert.deepEqual(groups.map(group => group.siteName), ['备用站点', '自己']);
  // 账号 8 属于站点 7：同一站点只出现一行，整站授权与账号授权写在一起。
  const spare = groups.find(group => group.siteName === '备用站点');
  assert.equal(spare.whole, true);
  assert.deepEqual(spare.accounts.map(account => account.name), ['bk']);
  assert.equal(spare.tokenCount, 1);
  // 单个 Key 落在它自己的站点行里，并带上账号名。
  const own = groups.find(group => group.siteName === '自己');
  assert.equal(own.whole, false);
  assert.deepEqual(own.tokens.map(token => [token.name, token.accountName, token.detail]), [['ds', 'zf', '4 模型']]);
  // 取消一行只动这个站点：站点本身、它下面的账号与 Key；规则和其他站点原样保留。
  const removed = spare.remove({...selection, rules: {token: ['ds*']}});
  assert.deepEqual([removed.siteIds, removed.accountIds, removed.tokenIds], [[], [], [10]]);
  assert.deepEqual(removed.rules, {token: ['ds*']});
  // 已删除的来源单独成行，不会混进现有站点。
  const gone = grantGroups({siteIds: [], accountIds: [], tokenIds: [999]}, index);
  assert.deepEqual(gone.map(group => [group.missing, group.tokens.map(token => token.detail)]), [[true, ['已不存在']]]);
  assert.deepEqual(gone[0].remove({siteIds: [], accountIds: [], tokenIds: [999, 10]}).tokenIds, [10]);
});

test('rule summaries count distinct objects and flag broken syntax', () => {
  const summary = ruleLevelSummary({siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['ds*', 'ds', 're:('], site: ['自己']}}, index);
  // ds* 命中 ds / ds-backup，ds 命中 ds：去重后仍是 2 个；re:( 编译失败但被接受（它可能等对象出现）。
  assert.deepEqual(summary.find(level => level.kind === 'token'), {kind: 'token', rules: 3, hits: 2, invalid: 1});
  assert.deepEqual(summary.find(level => level.kind === 'site'), {kind: 'site', rules: 1, hits: 1, invalid: 0});
  assert.deepEqual(summary.find(level => level.kind === 'account'), {kind: 'account', rules: 0, hits: 0, invalid: 0});
});

test('rule drafts split on separators but never on spaces inside a name', () => {
  assert.deepEqual(parseRuleDraft(' ds-* , re:^sub-\\d+$\n站点 二，站点 二 '), ['ds-*', 're:^sub-\\d+$', '站点 二']);
  assert.deepEqual(parseRuleDraft('  '), []);
  assert.equal(ruleSyntax('ds'), 'exact');
  assert.equal(ruleSyntax('ds-*'), 'glob');
  assert.equal(ruleSyntax('re:^ds'), 'regex');
  // 追加：已有的跳过，语法错误的拒绝并说明原因，合法的照常加入。
  const added = addSourceRules(['ds*'], 'ds*、b1、re:(');
  assert.deepEqual(added.patterns, ['ds*', 'b1']);
  assert.deepEqual(added.added, ['b1']);
  assert.match(added.error, /re:\(/);
  // 每层上限与后端一致：超过就拒绝，不静默截断。
  const full = addSourceRules(Array.from({length: 100}, (_, i) => 'k' + i), 'k100');
  assert.equal(full.patterns.length, 100);
  assert.match(full.error, /100/);
});

test('filters narrow a large tree without losing the branches that matter', () => {
  // 不带任何条件时原样返回同一个数组（界面靠引用判断「没过滤」）。
  assert.equal(filterSourceTree(sources.sites, '').sites, sources.sites);
  // 仅可用：停用的账号 5、停用的 Key 11 都不出现。
  const usable = filterSourceTree(sources.sites, '', {mode: 'usable', index});
  assert.deepEqual(usable.sites.map(site => site.id), [3, 7]);
  assert.deepEqual(usable.sites[0].accounts.map(account => account.id), [4]);
  assert.deepEqual(usable.sites[0].accounts[0].tokens.map(token => token.id), [10]);
  // 仅已选：整站授权时保留整棵子树；只勾了 Key 时只留那个 Key，并把它的上级展开。
  const whole = filterSourceTree(sources.sites, '', {mode: 'selected', index, selection: {siteIds: [3], accountIds: [], tokenIds: []}});
  assert.deepEqual(whole.sites.map(site => site.id), [3]);
  assert.deepEqual(whole.sites[0].accounts.map(account => account.id), [4, 5]);
  assert.deepEqual(whole.expandedKeys, ['site:3']);
  const picked = filterSourceTree(sources.sites, '', {mode: 'selected', index, selection: {siteIds: [], accountIds: [], tokenIds: [12]}});
  assert.deepEqual(picked.sites[0].accounts.map(account => account.id), [5]);
  assert.deepEqual(picked.sites[0].accounts[0].tokens.map(token => token.id), [12]);
  assert.deepEqual(picked.expandedKeys, ['account:5', 'site:3']);
  // 规则命中的对象也算「已选」。
  const byRule = filterSourceTree(sources.sites, '', {mode: 'selected', index, selection: {siteIds: [], accountIds: [], tokenIds: [], rules: {token: ['ds*']}}});
  assert.deepEqual(filteredTokenIds(byRule.sites), [10, 11]);
  // 搜索与筛选叠加：先按名字，再按可用性。
  const both = filterSourceTree(sources.sites, 'ds', {mode: 'usable', index});
  assert.deepEqual(filteredTokenIds(both.sites), [10]);
});

test('bulk-selecting filtered keys keeps parents collapsed and rules intact', () => {
  // 「全选筛选出的 Key」把 Key 并进现有勾选；已被整站授权的 Key 不必再单独写。
  const next = addTokenGrants({siteIds: [3], accountIds: [], tokenIds: [], rules: {site: ['备用*']}}, [10, 14], index);
  assert.deepEqual([next.siteIds, next.accountIds, next.tokenIds], [[3], [], [14]]);
  assert.deepEqual(next.rules, {site: ['备用*']});
  // 账号被整块授权时同理。
  const underAccount = addTokenGrants({siteIds: [], accountIds: [4], tokenIds: [], rules: {}}, [10], index);
  assert.deepEqual(underAccount.tokenIds, []);
});

// —— 被排除的原因：站点 / 账号 / Key 停用、缺密钥、倍率不在窗口内 ——
// 站内三把 Key 覆盖「窗口内 / 超上限 / 倍率未确认」，另一个停用站点与两个坏 Key
// 覆盖上层停用、缺密钥、Key 停用。
const rated = {sites: [
  {id: 3, name: '自己', enabled: true, accounts: [
    {id: 4, name: 'zf', enabled: true, tokens: [
      {id: 10, name: 'ds', enabled: true, hasKey: true, models: 2, windowRate: 0.5, windowRateSource: 'snapshot'},
      {id: 11, name: 'pricy', enabled: true, hasKey: true, windowRate: 2, windowRateSource: 'log'},
      {id: 12, name: 'unpriced', enabled: true, hasKey: true},
    ]},
    {id: 5, name: 'off', enabled: false, tokens: [
      {id: 13, name: 'o1', enabled: true, hasKey: true, windowRate: 0.5},
    ]},
  ]},
  {id: 7, name: '备用', enabled: true, accounts: [
    {id: 8, name: 'bk', enabled: true, tokens: [
      {id: 14, name: 'nokey', enabled: true, hasKey: false, windowRate: 0.5},
      {id: 15, name: 'off-key', enabled: false, hasKey: true, windowRate: 0.5},
    ]},
  ]},
]};
const ratedIndex = indexSources(rated);

test('a usable key reports no reason at all', () => {
  const availability = availabilityOf(ratedIndex.tokenById.get(10), {minRate: 0.1, maxRate: 1});
  assert.equal(availability.usable, true);
  assert.deepEqual(availability.blocks, []);
  // 没设窗口时倍率根本不参与判定，未确认也不算排除。
  assert.equal(availabilityOf(ratedIndex.tokenById.get(12)).usable, true);
  assert.equal(rateWindowActive({}), false);
  assert.equal(rateWindowActive({minRate: 0, maxRate: 0}), true);
});

test('the rate window states the number it rejects, and unknown is not "in range"', () => {
  const above = availabilityOf(ratedIndex.tokenById.get(11), {maxRate: 1});
  assert.equal(above.usable, false);
  assert.deepEqual(above.blocks.map(block => block.code), ['rate_above']);
  assert.equal(above.blocks[0].text, '倍率不符');
  assert.match(above.blocks[0].detail, /×2/);
  assert.match(above.blocks[0].detail, /超过上限/);

  const below = availabilityOf(ratedIndex.tokenById.get(10), {minRate: 1});
  assert.deepEqual(below.blocks.map(block => block.code), ['rate_below']);
  assert.match(below.blocks[0].detail, /低于下限/);

  // 设了窗口而倍率没有证据：按超范围处理，文案要说明「未知不等于在范围内」。
  const unknown = availabilityOf(ratedIndex.tokenById.get(12), {minRate: 0.1, maxRate: 1});
  assert.equal(unknown.usable, false);
  assert.deepEqual(unknown.blocks.map(block => block.code), ['rate_unknown']);
  assert.match(unknown.blocks[0].detail, /未知不等于在范围内/);
  // 边界值算在范围内（与网关 rateLimitState 一致）。
  assert.equal(availabilityOf(ratedIndex.tokenById.get(10), {minRate: 0.5, maxRate: 0.5}).usable, true);
});

test('a switched-off site or account explains why its keys are skipped', () => {
  const disabledAccount = availabilityOf(ratedIndex.tokenById.get(13), {maxRate: 1});
  assert.deepEqual(disabledAccount.blocks.map(block => block.code), ['account_disabled']);
  assert.match(disabledAccount.blocks[0].detail, /账号「off」已停用/);

  const noCredential = availabilityOf(ratedIndex.tokenById.get(14), {maxRate: 1});
  assert.deepEqual(noCredential.blocks.map(block => block.code), ['credential_missing']);

  const offKey = availabilityOf(ratedIndex.tokenById.get(15), {maxRate: 1});
  assert.deepEqual(offKey.blocks.map(block => block.code), ['key_disabled']);

  // 站点本身停用时，它下面的 Key 一条原因都不漏：站点层先说清楚。
  const disabledSite = {...rated, sites: rated.sites.map(site => site.id === 7 ? {...site, enabled: false} : site)};
  const siteIndex = indexSources(disabledSite);
  assert.deepEqual(availabilityOf(siteIndex.tokenById.get(14)).blocks.map(block => block.code), ['site_disabled', 'credential_missing']);

  // 树里已经没有的 ID 也是排除，不能当成可用。
  assert.deepEqual(availabilityOf(undefined).blocks.map(block => block.code), ['token_missing']);
});

test('subtree counts and the blocked alert list follow the selection', () => {
  assert.deepEqual(subtreeBlocks(ratedIndex, 'site', 3, {maxRate: 1}), {blocked: 3, total: 4});
  assert.deepEqual(subtreeBlocks(ratedIndex, 'account', 4, {maxRate: 1}), {blocked: 2, total: 3});
  assert.deepEqual(subtreeBlocks(ratedIndex, 'account', 8, {maxRate: 1}), {blocked: 2, total: 2});

  // 未限制来源时整棵树都在范围内。
  const all = blockedSources(ratedIndex, {siteIds: [], accountIds: [], tokenIds: []}, {maxRate: 1});
  assert.deepEqual(all.map(row => row.tokenName), ['pricy', 'unpriced', 'o1', 'nokey', 'off-key']);
  // 只授权账号 4：告警只谈这三把 Key，不把别的站点算进来。
  const scoped = blockedSources(ratedIndex, {siteIds: [], accountIds: [4], tokenIds: []}, {maxRate: 1});
  assert.deepEqual(scoped.map(row => row.tokenName), ['pricy', 'unpriced']);

  const summary = summarizeBlocks(all);
  assert.deepEqual(summary.map(item => [item.code, item.count]), [['account_disabled', 1], ['key_disabled', 1], ['credential_missing', 1], ['rate_unknown', 1], ['rate_above', 1]]);
  // 一把 Key 同时踩两条原因时两条都要列出来，修一条不算解决。
  const double = blockedSources(ratedIndex, {siteIds: [], accountIds: [], tokenIds: []}, {maxRate: 0.4}).filter(row => row.tokenName === 'o1');
  assert.deepEqual(double[0].blocks.map(block => block.code), ['account_disabled', 'rate_above']);
});

test('filters split the tree into "usable" and "excluded" halves', () => {
  const usable = filterSourceTree(rated.sites, '', {mode: 'usable', index: ratedIndex, rate: {minRate: 0.1, maxRate: 1}});
  assert.deepEqual(filteredTokenIds(usable.sites), [10]);
  const blocked = filterSourceTree(rated.sites, '', {mode: 'blocked', index: ratedIndex, rate: {minRate: 0.1, maxRate: 1}});
  assert.deepEqual(filteredTokenIds(blocked.sites), [11, 12, 13, 14, 15]);
  // 两半的并集正好是整棵树，不会因为筛选漏掉任何一把 Key。
  const allIds = filteredTokenIds(rated.sites).sort((a, b) => a - b);
  const both = [...filteredTokenIds(usable.sites), ...filteredTokenIds(blocked.sites)].sort((a, b) => a - b);
  assert.deepEqual(both, allIds);
  // 切到「仅被排除」时父级要展开到账号，否则原因藏在折叠行后面看不到。
  assert.deepEqual(blocked.expandedKeys, ['account:4', 'account:5', 'site:3', 'account:8', 'site:7']);
});

test('grant rows count excluded keys once and name the reason on the token', () => {
  // 整站授权 + 它下面的账号授权会落在同一行里：被排除的数量不能把同一把 Key 数两遍。
  const groups = grantGroups({siteIds: [3], accountIds: [4], tokenIds: []}, ratedIndex, {maxRate: 1});
  assert.equal(groups.length, 1);
  assert.equal(groups[0].whole, true);
  assert.equal(groups[0].blockedTokens, 3, 'pricy、unpriced、o1（账号停用）各算一次，ds 不算');
  assert.equal(groups[0].rateBlocked, 2);
  // 单个 Key 的行要带上它自己的原因，列表里就能看出为什么用不了。
  const picked = grantGroups({siteIds: [], accountIds: [], tokenIds: [14]}, ratedIndex, {maxRate: 1});
  assert.deepEqual(picked[0].tokens[0].blocks.map(block => block.code), ['credential_missing']);
  assert.equal(picked[0].rateBlocked, 0);
  // 没设窗口时倍率不参与：只剩真正的开关 / 凭证问题。
  const noWindow = grantGroups({siteIds: [3], accountIds: [], tokenIds: []}, ratedIndex);
  assert.equal(noWindow[0].blockedTokens, 1, '只有账号 5 停用算排除，倍率不设窗口不比较');
});

