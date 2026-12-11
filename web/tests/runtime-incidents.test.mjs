import test from 'node:test';
import assert from 'node:assert/strict';
import {keyIncidents} from '../src/runtime-incidents.ts';
import {coolingByToken} from '../src/runtime-cooling.ts';

const key = {siteId: 1, siteName: 'spec', accountId: 11, accountName: 'test', tokenId: 1, tokenName: 'workbuddy', tier: '', queueLen: 0, overdueCount: 0, discoveryUsed: 0, discoveryLimit: 0, revalidationToday: 0, ratePerMinute: 0, rateUsedLastMinute: 0, blockedBy: '', blockedByText: '', nextActionAt: '', lastEventAt: '', okLastHour: 0, accountFailedLastHour: 0, modelFailedLastHour: 0};
const line = (over = {}) => ({tokenId: 1, tokenName: 'workbuddy', protocol: 'chat', state: 'healthy', cooldownUntil: '', reason: '', lastProbeAt: '', lastSuccessAt: '2026-12-11T12:00:00+08:00', lastFailureAt: '', probes: {total: 0, failed: 0}, requests: {total: 0, failed: 0, successRate: 1}, budget: {used: 0, limit: 0}, ...over});
const candidate = (over = {}) => ({channelId: 10, tokenId: 1, eligible: true, reason: 'eligible', state: 'healthy', ...over});
const gate = (over = {}) => ({id: 1, at: '2026-12-11T15:00:00+08:00', kind: 'gate.decision', tokenId: 0, protocol: 'chat', model: 'm', requestId: 'r1', outcome: 'no_candidate', reason: '', fields: {routeId: 3, candidates: [candidate({state: 'failed', eligible: false, reason: 'route_disabled'})]}, ...over});
const probe = (over = {}) => ({kind: 'event', at: '2026-12-11T13:00:00+08:00', tokenId: 1, tokenName: 'workbuddy', model: 'm1', tier: 'recovery', status: 'failed', httpStatus: 403, failureClass: 'model', errorCode: 'upstream_auth_rejected', durationMs: 0, decision: '', reason: '', reasonText: '', queueLen: 0, id: 1, inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0, costUsd: '', rateMultiplier: '', costSource: '', ...over});

test('事故卡片：被判故障的一段带证据与建议', () => {
  const cooling = coolingByToken([
    gate({id: 24954, at: '2026-12-11T15:00:00+08:00', requestId: 'r1', outcome: 'degraded_fallback', fields: {routeId: 3, candidates: [candidate({state: 'failed', reason: 'all_cooling_fallback'})]}}),
    gate({id: 26597, at: '2026-12-11T15:15:00+08:00', requestId: 'r2', outcome: 'no_candidate'}),
  ]);
  const incidents = keyIncidents({key, lines: [line()], cooling: cooling.get(1), transitions: [], probeItems: [], budgetEvents: []});
  assert.equal(incidents.length, 1);
  assert.equal(incidents[0].tone, 'act');
  assert.equal(incidents[0].title, '被选路判为故障 15 分钟');
  assert.match(incidents[0].impact, /1 次请求没有可用线路/);
  assert.match(incidents[0].impact, /1 次兜底放行/);
  assert.match(incidents[0].evidence[0], /#24954–#26597/);
  assert.equal(incidents[0].evidence[1], '示例请求 r1');
  assert.match(incidents[0].advice, /替补渠道/);
});

test('事故卡片：故障线路按原因合并，403 探测与假暂停各一张', () => {
  const incidents = keyIncidents({
    key,
    lines: [line({protocol: 'chat', state: 'failed', reason: 'auth_rejected', lastFailureAt: '2026-12-11T17:45:00+08:00'}), line({protocol: 'messages', state: 'failed', reason: 'auth_rejected', lastFailureAt: '2026-12-11T17:50:00+08:00'})],
    transitions: Array.from({length: 12}, (_, index) => ({id: index + 1, at: '2026-12-11T10:00:00+08:00', kind: 'channel.state', tokenId: 1, protocol: 'chat', outcome: index % 2 ? 'healthy' : 'failed', reason: 'server_error', fields: {from: 'healthy'}})),
    probeItems: [probe({id: 1, model: 'a'}), probe({id: 2, model: 'b'}), probe({id: 3, model: 'c', at: '2026-12-11T16:00:00+08:00'})],
    budgetEvents: [{id: 7, at: '2026-12-11T13:12:00+08:00', kind: 'budget.pause', tokenId: 1, outcome: 'paused', reason: 'daily_exhausted', fields: {}}],
  });
  const byKey = Object.fromEntries(incidents.map(incident => [incident.key, incident]));
  assert.equal(byKey['line-auth_rejected'].title, '2 条线路故障（Chat、Messages）');
  assert.match(byKey['line-auth_rejected'].what, /凭证被上游拒绝/);
  assert.equal(byKey['probe-auth'].title, '探测 3 次，403 占 3 次');
  assert.match(byKey['probe-auth'].what, /3 个不同模型/);
  assert.equal(byKey.pause.title, '「额度耗尽暂停」标记与实际不符');
  assert.equal(byKey.flapping.title, '线路状态来回变化 12 次');
  // 最新的排最前。
  assert.equal(incidents[0].key, 'line-auth_rejected');
});

test('事故卡片：一切正常时没有卡片', () => {
  assert.deepEqual(keyIncidents({key, lines: [line()], transitions: [], probeItems: [probe({id: 1, status: 'passed', httpStatus: 200, errorCode: ''})], budgetEvents: []}), []);
});
