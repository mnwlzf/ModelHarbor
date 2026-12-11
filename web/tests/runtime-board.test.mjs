import test from 'node:test';
import assert from 'node:assert/strict';
import {attentionItems, boardKpis, failureRibbons, routeAvailability, siteMatrix} from '../src/runtime-board.ts';
import {coolingByToken} from '../src/runtime-cooling.ts';

const key = (over = {}) => ({
  siteId: 1, siteName: 'spec', accountId: 11, accountName: 'test', tokenId: 1, tokenName: 'workbuddy', tier: '', queueLen: 0, overdueCount: 0,
  discoveryUsed: 0, discoveryLimit: 0, revalidationToday: 0, ratePerMinute: 0, rateUsedLastMinute: 0, blockedBy: '', blockedByText: '', nextActionAt: '', lastEventAt: '',
  okLastHour: 0, accountFailedLastHour: 0, modelFailedLastHour: 0, ...over,
});
const line = (over = {}) => ({
  tokenId: 1, tokenName: 'workbuddy', protocol: 'chat', state: 'healthy', cooldownUntil: '', reason: '', lastProbeAt: '', lastSuccessAt: '', lastFailureAt: '',
  probes: {total: 0, failed: 0}, requests: {total: 0, failed: 0, successRate: 1}, budget: {used: 0, limit: 0}, ...over,
});
const candidate = (over = {}) => ({channelId: 10, tokenId: 1, eligible: true, reason: 'eligible', state: 'healthy', ...over});
const gate = (over = {}) => ({
  id: 1, at: '2026-12-11T10:00:00+08:00', kind: 'gate.decision', tokenId: 1, protocol: 'chat', model: 'm', requestId: 'r1', outcome: 'chosen', reason: '',
  fields: {routeId: 3, candidates: [candidate()]}, ...over,
});
const transition = (over = {}) => ({id: 1, at: '2026-12-11T10:00:00+08:00', kind: 'channel.state', tokenId: 1, protocol: 'chat', outcome: 'failed', reason: 'auth_rejected', fields: {from: 'healthy'}, ...over});
const probe = (over = {}) => ({kind: 'event', at: '2026-12-11T10:00:00+08:00', tokenId: 1, tokenName: 'workbuddy', model: 'm', tier: 'recovery', status: 'failed', httpStatus: 403, failureClass: 'model', errorCode: 'upstream_auth_rejected', durationMs: 0, decision: '', reason: '', reasonText: '', queueLen: 0, id: 1, inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0, costUsd: '', rateMultiplier: '', costSource: '', ...over});

const keys = [key({tokenId: 1}), key({tokenId: 2, tokenName: 'fast', siteId: 2, siteName: 'star', accountId: 21, accountName: 'a2', blockedBy: 'disabled', blockedByText: '站点/账号/Key 已停用'})];
const lines = [
  line({tokenId: 1, protocol: 'chat'}),
  line({tokenId: 1, protocol: 'messages', state: 'failed', reason: 'auth_rejected', lastFailureAt: '2026-12-11T17:45:00+08:00'}),
  line({tokenId: 2, tokenName: 'fast', protocol: 'chat'}),
];

test('站点矩阵：线路按协议排，需要处理的 Key 排前面，站点按故障数排', () => {
  const matrix = siteMatrix({keys, lines, cooling: new Map(), transitions: [], probeItems: [], budgetEvents: []});
  assert.deepEqual(matrix.map(site => site.siteName), ['spec', 'star']);
  assert.deepEqual(matrix[0].keys[0].lines.map(cell => cell.letter), ['C', 'M']);
  assert.equal(matrix[0].keys[0].failedLines, 1);
  assert.equal(matrix[0].keys[0].lines[1].reason, '凭证被上游拒绝');
  assert.equal(matrix[0].failedLines, 1);
  assert.equal(matrix[1].keys[0].state.tone, 'act');
});

test('站点矩阵：统计抖动、探测失败与假暂停', () => {
  const matrix = siteMatrix({
    keys, lines, cooling: new Map(),
    transitions: [transition({id: 1}), transition({id: 2, outcome: 'healthy', reason: 'recovered_probe'})],
    probeItems: [probe({id: 1, at: '2026-12-11T13:00:00+08:00'}), probe({id: 2, at: '2026-12-11T14:30:00+08:00', status: 'passed', httpStatus: 200, errorCode: ''})],
    budgetEvents: [{id: 9, at: '2026-12-11T13:12:00+08:00', kind: 'budget.pause', tokenId: 1, outcome: 'paused', reason: 'daily_exhausted', fields: {}}],
  });
  const item = matrix[0].keys[0];
  assert.equal(item.flaps, 2);
  assert.equal(item.probeTotal, 2);
  assert.equal(item.probeFailed, 1);
  assert.equal(item.probeAuthRejected, 1);
  assert.equal(item.pausedAt, '2026-12-11T13:12:00+08:00');
  assert.equal(item.probesAfterPause, 1);
});

test('需要处理：按影响排序，同类合并成一条', () => {
  const cooling = coolingByToken([
    gate({id: 1, at: '2026-12-11T15:00:00+08:00', outcome: 'degraded_fallback', fields: {routeId: 3, candidates: [candidate({state: 'failed', reason: 'all_cooling_fallback'})]}}),
    gate({id: 2, at: '2026-12-11T15:01:00+08:00', outcome: 'no_candidate', fields: {routeId: 3, candidates: [candidate({state: 'failed', eligible: false, reason: 'route_disabled'})]}}),
  ]);
  const items = attentionItems({
    keys, lines, cooling, gate: [],
    transitions: [transition()],
    probeItems: [probe({id: 1}), probe({id: 2}), probe({id: 3})],
    budgetEvents: [],
  });
  assert.equal(items[0].key, 'cooling');
  assert.deepEqual(items[0].tokenIds, [1]);
  assert.match(items[0].title, /1 次请求没有可用线路/);
  const lineItem = items.find(item => item.key.startsWith('line-'));
  assert.match(lineItem.title, /Messages 线路故障：凭证被上游拒绝/);
  assert.equal(lineItem.sinceAt, '2026-12-11T17:45:00+08:00');
  assert.ok(items.find(item => item.key === 'probe-all-failed'), '三次探测全部失败要单独提出来');
  assert.ok(items.find(item => item.key === 'disabled'));
  assert.ok(items[0].weight > items[1].weight);
});

test('故障时间带：按线路状态区间数故障线路数，请求侧单列一行', () => {
  const from = Date.parse('2026-12-11T10:00:00+08:00');
  const to = Date.parse('2026-12-11T12:00:00+08:00');
  const ribbons = failureRibbons({
    keys, lines: [line({tokenId: 1, protocol: 'chat', state: 'failed'})], cooling: new Map(),
    transitions: [transition({at: '2026-12-11T11:00:00+08:00', outcome: 'failed', fields: {from: 'healthy'}}), transition({id: 2, at: '2026-12-11T11:30:00+08:00', outcome: 'healthy', reason: 'recovered_probe', fields: {from: 'failed'}})],
    probeItems: [], budgetEvents: [],
    gate: [gate({at: '2026-12-11T10:30:00+08:00', outcome: 'no_candidate'}), gate({id: 2, at: '2026-12-11T10:40:00+08:00', outcome: 'chosen'})],
    from, to, bucketMs: 10 * 60_000,
  });
  assert.equal(ribbons.sites.length, 1);
  const buckets = ribbons.sites[0].buckets;
  assert.equal(buckets.length, 12);
  assert.deepEqual(buckets, [0, 0, 0, 0, 0, 0, 1, 1, 1, 0, 0, 0], '11:00–11:30 故障，11:30 恢复');
  assert.equal(ribbons.requests.total, 1);
  assert.equal(ribbons.requests.buckets[3], 1);
});

test('路由可用性：只有一条渠道被放行过就是单点', () => {
  const events = [
    gate({id: 1, outcome: 'no_candidate', fields: {routeId: 3, candidates: [candidate({channelId: 5, eligible: false, reason: 'key_not_allowed', state: 'unknown'}), candidate({channelId: 10, eligible: false, reason: 'route_disabled', state: 'failed'})]}}),
    gate({id: 2, outcome: 'degraded_fallback', fields: {routeId: 3, candidates: [candidate({channelId: 5, eligible: false, reason: 'key_not_allowed'}), candidate({channelId: 10, eligible: true, reason: 'all_cooling_fallback', state: 'failed'})]}}),
  ];
  const [route] = routeAvailability(events);
  assert.equal(route.routeId, 3);
  assert.equal(route.decisions, 2);
  assert.equal(route.channels, 2);
  assert.equal(route.eligibleChannels, 1);
  assert.equal(route.single, true);
  assert.equal(route.noCandidate, 1);
  assert.equal(route.fallbacks, 1);
  assert.equal(route.excluded.key_not_allowed, 2);
});

test('顶部指标：全部按所选时间范围来，不用三档汇总', () => {
  const kpis = boardKpis({
    requests: {total: 2506, switched: 0, byStatus: [{name: 'succeeded', count: 2408}, {name: 'no_candidate', count: 94}, {name: 'upstream_error', count: 4}], reasons: [], models: [], durationMs: {p50: 0, p95: 0, max: 0, sampled: 0}, usage: {input: 0, output: 0, cacheRead: 0, cacheCreation: 0, reported: 0}},
    gate: [
      {id: 1, at: '2026-12-11T10:00:00+08:00', kind: 'gate.decision', outcome: 'chosen', fields: {}},
      {id: 2, at: '2026-12-11T10:01:00+08:00', kind: 'gate.decision', outcome: 'degraded_fallback', fields: {}},
      {id: 3, at: '2026-12-11T10:02:00+08:00', kind: 'gate.decision', outcome: 'no_candidate', fields: {}},
    ],
    probeItems: [
      {kind: 'event', status: 'passed'}, {kind: 'event', status: 'failed'}, {kind: 'event', status: 'failed'}, {kind: 'decision'},
    ],
    lines,
    budget: {used: 950, rejected: 13765},
  });
  assert.equal(kpis[0].value, '96.1%');
  assert.equal(kpis[0].tone, 'act');
  assert.equal(kpis[1].value, '1');
  assert.equal(kpis[2].value, '1');
  assert.equal(kpis[3].sub, '故障 1 · 降级 0 · 正常 2');
  assert.equal(kpis[4].value, '3');
  assert.equal(kpis[4].sub, '失败 2');
  assert.equal(kpis[5].value, '950');
});
