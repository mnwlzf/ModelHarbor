import test from 'node:test';
import assert from 'node:assert/strict';
import {coolingByToken, coolingWindows, fallbackOutcomes, failedTokens, gateCandidates, gateRouteId} from '../src/runtime-cooling.ts';

const candidate = (over = {}) => ({channelId: 10, tokenId: 1, eligible: true, reason: 'eligible', state: 'healthy', ...over});
const gate = (over = {}) => ({
  id: 1, at: '2026-12-11T10:00:00+08:00', kind: 'gate.decision', tokenId: 0, protocol: 'chat', model: 'deepseek-v4.1-flash',
  requestId: 'req-1', outcome: 'chosen', reason: 'eligible', fields: {routeId: 3, candidates: [candidate()]}, ...over,
});

test('候选快照按后端形状解析，坏数据跳过', () => {
  const event = gate({fields: {routeId: 3, candidates: [candidate(), {tokenId: 0}, 'x', null, {tokenId: 2, channelId: 5, eligible: false, reason: 'cooldown_active', state: 'failed'}]}});
  assert.equal(gateCandidates(event).length, 2);
  assert.equal(gateRouteId(event), 3);
  assert.deepEqual(failedTokens(event), [2]);
  assert.deepEqual(gateCandidates(gate({fields: {}})), []);
  assert.equal(gateRouteId(gate({fields: {routeId: 'x'}})), 0);
});

test('被判故障的时段：间隔 20 分钟以内并成一段，并统计兜底与无线路', () => {
  const events = [
    gate({id: 1, at: '2026-12-11T10:00:00+08:00', outcome: 'chosen', requestId: 'r1', fields: {routeId: 3, candidates: [candidate({state: 'failed', eligible: false, reason: 'cooldown_active'})]}}),
    gate({id: 2, at: '2026-12-11T10:10:00+08:00', outcome: 'degraded_fallback', requestId: 'r2', fields: {routeId: 3, candidates: [candidate({state: 'failed', reason: 'all_cooling_fallback'})]}}),
    gate({id: 3, at: '2026-12-11T10:15:00+08:00', outcome: 'no_candidate', requestId: 'r3', fields: {routeId: 3, candidates: [candidate({state: 'failed', eligible: false, reason: 'route_disabled'})]}}),
    // 间隔超过 20 分钟：另起一段。
    gate({id: 4, at: '2026-12-11T11:00:00+08:00', outcome: 'no_candidate', requestId: 'r4', fields: {routeId: 3, candidates: [candidate({state: 'failed', eligible: false})]}}),
    // 另一把 Key，与上面互不干扰。
    gate({id: 5, at: '2026-12-11T10:05:00+08:00', outcome: 'chosen', requestId: 'r5', fields: {routeId: 6, candidates: [candidate({tokenId: 9, channelId: 90, state: 'failed', eligible: false})]}}),
  ];
  const windows = coolingWindows(events);
  const own = windows.filter(window => window.tokenId === 1);
  assert.equal(own.length, 2);
  assert.equal(own[0].events, 3);
  assert.equal(own[0].fallbacks, 1);
  assert.equal(own[0].noCandidate, 1);
  assert.equal(own[0].firstId, 1);
  assert.equal(own[0].lastId, 3);
  assert.equal(own[0].sampleRequestId, 'r2', '示例请求取异常选路的请求号');
  assert.deepEqual(own[0].routes, [3]);
  assert.deepEqual(own[0].models, ['deepseek-v4.1-flash']);
  assert.equal(own[1].events, 1);

  const byToken = coolingByToken(events);
  assert.equal(byToken.get(1).events, 4);
  assert.equal(byToken.get(1).noCandidate, 2);
  assert.equal(byToken.get(9).events, 1);
  assert.equal(byToken.get(9).windows.length, 1);
});

test('兜底放行的去向按请求号配对', () => {
  const events = [
    gate({id: 1, requestId: 'a', outcome: 'degraded_fallback'}),
    gate({id: 2, requestId: 'a', outcome: 'no_candidate'}),
    gate({id: 3, requestId: 'b', outcome: 'degraded_fallback'}),
    gate({id: 4, requestId: '', outcome: 'degraded_fallback'}),
  ];
  assert.deepEqual(fallbackOutcomes(events), {fallbacks: 2, rescued: 1, abandoned: 1});
});
