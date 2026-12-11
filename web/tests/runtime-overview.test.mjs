import test from 'node:test';
import assert from 'node:assert/strict';
import {pageSource} from './page-paths.mjs';
import {filterKeys, groupKeys, keyOptions, keyTone, overviewCounts, toneText} from '../src/runtime-overview.ts';
import {observabilityEntry, probeEntry} from '../src/runtime-log.ts';
import {toStories} from '../src/runtime-story.ts';

const page=pageSource;

const key = (over = {}) => ({
  siteId: 1, siteName: '主力站', accountId: 11, accountName: '账号A', tokenId: 101, tokenName: 'prod-key-1', tier: '', queueLen: 0, overdueCount: 0,
  discoveryUsed: 0, discoveryLimit: 12, revalidationToday: 0, ratePerMinute: 2, rateUsedLastMinute: 0, blockedBy: '', blockedByText: '', nextActionAt: '', lastEventAt: '',
  okLastHour: 0, accountFailedLastHour: 0, modelFailedLastHour: 0, ...over,
});
const probeItem = (over = {}) => ({
  kind: 'event', at: '2026-12-11T02:00:00Z', tokenId: 101, tokenName: 'prod-key-1', model: 'gpt-5.6', tier: 'recovery',
  status: 'passed', httpStatus: 200, failureClass: 'none', errorCode: '', durationMs: 1800, decision: '', reason: '', reasonText: '', queueLen: 0, id: 1, ...over,
});
const obsEvent = (over = {}) => ({
  id: 1, at: '2026-12-11T02:00:02Z', kind: 'probe.result', tokenId: 101, protocol: 'chat', model: 'gpt-5.6', requestId: '',
  outcome: 'healthy', reason: '', trigger: 'recovery', httpStatus: 200, durationMs: 1800, tokensIn: 10, tokensOut: 5, fields: {}, ...over,
});

const keys = [
  key({tokenId: 101, tokenName: 'prod-key-1', blockedBy: 'budget_rate'}),
  key({tokenId: 102, tokenName: 'prod-key-2', siteId: 2, siteName: '备用站', accountId: 21, accountName: '账号B', blockedBy: 'probe_disabled'}),
  key({tokenId: 103, tokenName: 'idle-key', siteId: 2, siteName: '备用站', accountId: 22, accountName: '账号C'}),
];

test('总览可以按状态、站点、账号与文本筛选', () => {
  assert.deepEqual([...new Set(keys.map(keyTone))].sort(), ['act', 'ok', 'wait']);
  assert.deepEqual(Object.values(toneText).sort(), ['等待中', '正常', '需要处理'].sort());
  assert.deepEqual(filterKeys(keys, {tone: 'all'}).map(item => item.tokenId), [101, 102, 103]);
  assert.deepEqual(filterKeys(keys, {tone: 'act'}).map(item => item.tokenId), [102]);
  assert.deepEqual(filterKeys(keys, {tone: 'wait'}).map(item => item.tokenId), [101]);
  assert.deepEqual(filterKeys(keys, {tone: 'ok'}).map(item => item.tokenId), [103]);
  assert.deepEqual(filterKeys(keys, {tone: 'all', siteId: 2}).map(item => item.tokenId), [102, 103]);
  assert.deepEqual(filterKeys(keys, {tone: 'all', accountId: 21}).map(item => item.tokenId), [102]);
  assert.deepEqual(filterKeys(keys, {tone: 'all', text: 'IDLE'}).map(item => item.tokenId), [103], '名字匹配不分大小写');
  assert.deepEqual(filterKeys(keys, {tone: 'act', siteId: 1}), []);
});

test('总览可以按站点、账号、状态分组或不分组，需要处理的组排最前', () => {
  const bySite = groupKeys(keys, 'site');
  assert.deepEqual(bySite.map(group => group.label), ['备用站', '主力站'], '有需要处理的组排前面');
  assert.deepEqual(bySite.map(group => group.act), [1, 0]);
  assert.deepEqual(bySite[0].keys.map(item => item.tokenId), [102, 103]);

  const byAccount = groupKeys(keys, 'account');
  assert.deepEqual(byAccount.map(group => group.label), ['备用站 / 账号B', '备用站 / 账号C', '主力站 / 账号A']);

  const byState = groupKeys(keys, 'state');
  assert.deepEqual(byState.map(group => group.label), ['需要处理', '等待中', '正常']);
  assert.deepEqual(byState.map(group => group.keys.length), [1, 1, 1]);

  const flat = groupKeys(keys, 'none');
  assert.equal(flat.length, 1);
  assert.equal(flat[0].keys.length, 3);
  assert.equal(flat[0].act, 1);
  assert.equal(flat[0].wait, 1);

  assert.deepEqual(groupKeys([], 'site'), []);
});

test('站点与账号下拉去重并按名字排序', () => {
  const options = keyOptions(keys);
  assert.deepEqual(options.sites, [{value: 2, label: '备用站'}, {value: 1, label: '主力站'}]);
  assert.deepEqual(options.accounts.map(item => item.label), ['备用站 / 账号B', '备用站 / 账号C', '主力站 / 账号A']);
});

test('整体计数把故事线与线路状态汇总成几个数', () => {
  const stories = toStories([
    probeEntry(probeItem({id: 1})),
    probeEntry(probeItem({id: 2, status: 'failed', failureClass: 'account', errorCode: 'upstream_rate_limited', httpStatus: 429})),
    probeEntry(probeItem({id: 3, status: 'retry', failureClass: 'model', errorCode: 'upstream_request_rejected', httpStatus: 403})),
    observabilityEntry(obsEvent({id: 4, kind: 'gate.decision', outcome: 'no_candidate', reason: 'cooldown_active', tokenId: 0, requestId: 'req_1'})),
    observabilityEntry(obsEvent({id: 5, kind: 'gate.decision', outcome: 'degraded_fallback', reason: 'all_cooling_fallback', tokenId: 0, requestId: 'req_2'})),
    observabilityEntry(obsEvent({id: 6, kind: 'degrade.retry', outcome: 'success', fields: {dropped: ['tools']}})),
    observabilityEntry(obsEvent({id: 7, kind: 'channel.state', outcome: 'failed', reason: 'rate_limited'})),
  ]);
  const counts = overviewCounts(stories, [{state: 'failed'}, {state: 'degraded'}, {state: 'healthy'}]);
  // 问题数 = 结论不是正常的故事：检查失败、暂时失败、没找到线路、临时放行、线路故障。
  assert.deepEqual(counts, {checks: 3, checksFailed: 1, linesFailed: 1, linesDegraded: 1, noCandidate: 1, fallbacks: 1, retries: 1, problems: 5});
  assert.deepEqual(overviewCounts([], []), {checks: 0, checksFailed: 0, linesFailed: 0, linesDegraded: 0, noCandidate: 0, fallbacks: 0, retries: 0, problems: 0});
});

test('运行页默认进总览，点一把 Key 才进故事线', () => {
  const runtime = page('Runtime.tsx');
  // 总览：筛选、分组、每把 Key 一行。
  assert.match(runtime, /<Overview /);
  assert.match(runtime, /filterKeys\(keys,filter\)/);
  assert.match(runtime, /groupKeys\(filtered,groupBy\)/);
  assert.match(runtime, /overviewCounts\(stories,allLines\)/);
  assert.match(runtime, /className="rt-ov-bar"/);
  assert.match(runtime, /按站点分组/);
  assert.match(runtime, /rt-ov-row/);
  // 详情：返回原来的视图与上一把 / 下一把。
  assert.match(runtime, /返回\{viewLabel\}/);
  assert.match(runtime, /上一把/);
  assert.match(runtime, /下一把/);
  // 左边的 Key 列表已经删掉，不再需要一个个翻。
  assert.doesNotMatch(runtime, /rt-keys/);
  assert.doesNotMatch(runtime, /rt-layout/);
  // 站点与账号筛选写进地址栏，可以分享。
  assert.match(runtime, /siteId:query\.siteId,accountId:query\.accountId/);
});
