import test from 'node:test';
import assert from 'node:assert/strict';
import {checkedToSelection, expandSelection, filterSourceTree, indexSources, parseSourceKey, selectionHasSource, selectionIncludes, selectionMatches, sourceCoverage, summaryChips} from '../src/source-tree.ts';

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
  assert.deepEqual(expandSelection({siteIds: [3], accountIds: [], tokenIds: []}, index), {siteIds: [], accountIds: [], tokenIds: [10, 11, 12]});
  assert.deepEqual(expandSelection({siteIds: [], accountIds: [8, 4], tokenIds: [12]}, index), {siteIds: [], accountIds: [], tokenIds: [10, 11, 12, 14]});
  assert.deepEqual(expandSelection({siteIds: [], accountIds: [], tokenIds: [10]}, index), {siteIds: [], accountIds: [], tokenIds: [10]});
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

test('the three source lists intersect, so cross-branch picks cancel out', () => {
  assert.equal(selectionMatches({siteIds: [3], accountIds: [], tokenIds: []}, 3, 4, 10), true);
  // 站点 3 + 站点 7 下的账号 8：账号也必须落在被允许的站点里，于是互相排除。
  assert.equal(selectionMatches({siteIds: [3], accountIds: [8], tokenIds: []}, 3, 4, 10), false);
  assert.equal(selectionHasSource({siteIds: [3], accountIds: [8], tokenIds: []}, index), false);
  assert.equal(selectionHasSource({siteIds: [3], accountIds: [], tokenIds: []}, index), true);
  assert.equal(selectionHasSource({siteIds: [], accountIds: [], tokenIds: [10]}, index), true);
  // 互相排除的组合覆盖数为 0，选择器要立刻提示，而不是等保存后才发现看不到模型。
  assert.deepEqual(sourceCoverage({siteIds: [3], accountIds: [8], tokenIds: []}, index), {sites: 0, accounts: 0, tokens: 0, disabled: 0});
  // 空树无从判断，不误报。
  assert.equal(selectionHasSource({siteIds: [3], accountIds: [], tokenIds: []}, indexSources({sites: []})), null);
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
