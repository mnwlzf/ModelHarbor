import test from 'node:test';
import assert from 'node:assert/strict';
import {decisionChain, gateFunnel, groupGateByRequest, hourlyGate, requestPath} from '../src/runtime-requests.ts';

const candidate = (over = {}) => ({channelId: 10, tokenId: 1, eligible: true, reason: 'eligible', state: 'healthy', ...over});
const gate = (over = {}) => ({
  id: 1, at: '2026-12-11T15:42:45+08:00', kind: 'gate.decision', tokenId: 1, protocol: 'chat', model: 'deepseek-v4.1-flash',
  requestId: 'req-1', outcome: 'chosen', reason: 'eligible', fields: {routeId: 3, candidates: [candidate()]}, ...over,
});
const stored = (over = {}) => ({
  channel: {id: 10, tokenId: 1, tokenName: 'workbuddy', siteName: 'spec', accountName: 'test', siteId: 1, accountId: 11, upstreamModel: 'deepseek-v4.1-flash', disabled: false, position: 0, priority: 0},
  settings: {channelId: 10, protocol: 'chat', weight: 1, inputPriceMicro: null, outputPriceMicro: null, cacheReadPriceMicro: null, cacheWritePriceMicro: null, priceValidUntil: '', priceSource: ''},
  tokenSettings: {billingMode: 'balance', billingSource: '', groupId: '', groupRate: null, effectiveRate: 0.05, validUntil: '', maxAccountInflight: 0, maxKeyInflight: 0},
  upstreamProtocol: 'chat', eligible: false, reason: 'already_attempted', score: 0.608, expectedMicro: null, reserveMicro: null, successRate: 0.989, samples: 75, averageTtftMs: 3200, inflight: 0, cooldownUntil: '', ...over,
});
const request = (over = {}) => ({
  id: 'req-1', keyId: 5, keyName: 'deepseek-限时特惠-0.1', routeId: 3, model: 'deepseek-v4.1-flash', protocol: 'chat', stream: false, status: 'no_candidate',
  httpStatus: 503, errorCode: 'no_eligible_upstream', startedAt: '2026-12-11T15:42:45+08:00', finishedAt: '2026-12-11T15:42:45+08:00', durationMs: 0, attemptCount: 0,
  usage: {input: null, output: null, cacheRead: null, cacheWrite: null, source: ''}, upstreamBilling: {status: '', source: '', requestId: '', matchedAt: '', input: null, output: null, cacheRead: null, cacheCreation: null, actualCostUsd: null, listedCostUsd: null, quotaUnits: null, costSource: '', reconcileError: '', nextAttemptAt: ''},
  costMicro: null, costSource: '', reservedMicro: 0, decision: {routeVersion: 14, routeId: 3, model: 'deepseek-v4.1-flash', protocol: 'chat', strategy: 'balanced', capturedAt: '2026-12-11T15:42:45+08:00', candidates: [stored()]}, ...over,
});

test('选路漏斗按结果分桶，请求数按请求号去重', () => {
  const funnel = gateFunnel([
    gate({id: 1, requestId: 'a', outcome: 'chosen'}),
    gate({id: 2, requestId: 'a', outcome: 'no_candidate'}),
    gate({id: 3, requestId: 'b', outcome: 'degraded_fallback'}),
    gate({id: 4, requestId: '', outcome: 'chosen'}),
  ]);
  assert.deepEqual(funnel, {decisions: 4, requests: 2, chosen: 2, fallbacks: 1, noCandidate: 1});
});

test('按小时的选路结果按业务时区对齐到整点', () => {
  const from = Date.parse('2026-12-11T14:30:00+08:00');
  const to = Date.parse('2026-12-11T16:00:00+08:00');
  const buckets = hourlyGate([
    gate({id: 1, at: '2026-12-11T14:35:00+08:00', outcome: 'chosen'}),
    gate({id: 2, at: '2026-12-11T15:05:00+08:00', outcome: 'no_candidate'}),
    gate({id: 3, at: '2026-12-11T15:06:00+08:00', outcome: 'degraded_fallback'}),
    gate({id: 4, at: '2026-12-11T13:00:00+08:00', outcome: 'no_candidate'}),
  ], from, to);
  assert.equal(buckets.length, 2);
  assert.equal(new Date(buckets[0].start).toISOString(), '2026-12-11T06:00:00.000Z');
  assert.equal(buckets[0].chosen, 1);
  assert.equal(buckets[1].noCandidate, 1);
  assert.equal(buckets[1].fallback, 1);
});

test('请求路径按请求号把选路串起来', () => {
  const events = groupGateByRequest([
    gate({id: 2, at: '2026-12-11T15:42:45+08:00', outcome: 'no_candidate'}),
    gate({id: 1, at: '2026-12-11T15:42:44+08:00', outcome: 'degraded_fallback'}),
    gate({id: 3, requestId: 'other', outcome: 'chosen'}),
  ]).get('req-1');
  assert.equal(requestPath(events), '兜底放行 → 没有可用线路');
  assert.equal(requestPath([]), '');
});

test('决策链：两次选路、最终决策的内部原因与评分合并到渠道上', () => {
  const chain = decisionChain({
    request: request(),
    attempts: [],
    gate: [
      gate({id: 26596, at: '2026-12-11T15:42:44+08:00', outcome: 'degraded_fallback', reason: 'all_cooling_fallback', fields: {routeId: 3, candidates: [candidate({reason: 'all_cooling_fallback', state: 'failed'})]}}),
      gate({id: 26597, at: '2026-12-11T15:42:45+08:00', outcome: 'no_candidate', reason: '', fields: {routeId: 3, candidates: [candidate({eligible: false, reason: 'route_disabled', state: 'unknown'})]}}),
    ],
  });
  assert.deepEqual(chain.steps.map(step => step.key), ['gate-26596', 'gate-26597', 'result']);
  assert.equal(chain.steps[0].tone, 'wait');
  assert.equal(chain.steps[1].tone, 'act');
  assert.equal(chain.steps[1].candidates[0].reason, 'route_disabled', '选路事件里只有契约原因');
  assert.equal(chain.steps[1].candidates[0].internalReason, 'already_attempted', '最终决策带内部原因');
  assert.equal(chain.steps[1].candidates[0].score, 0.608);
  assert.equal(chain.steps[1].candidates[0].tokenName, 'workbuddy');
  assert.equal(chain.steps[0].candidates[0].internalReason, undefined, '不是最后一次选路，不合并最终决策');
  assert.equal(chain.internalReasons, true);
  assert.equal(chain.steps[2].title, '失败：没有可用线路 · HTTP 503', '状态码在界面上必须是中文');
  assert.ok(chain.fixes.some(fix => fix.title.includes('已尝试过')));
  assert.ok(chain.fixes.some(fix => fix.title.includes('半开')));
  assert.ok(chain.fixes.some(fix => fix.title.includes('没有任何尝试记录')));
});

test('决策链：尝试按时间排在选路之后，来源不在范围时给出放宽范围的建议', () => {
  const chain = decisionChain({
    request: request({
      status: 'succeeded', httpStatus: 200, errorCode: '', attemptCount: 1,
      decision: {routeVersion: 14, routeId: 3, model: 'm', protocol: 'chat', strategy: 'balanced', capturedAt: '2026-12-11T15:42:45+08:00', candidates: [stored({reason: 'source_not_allowed', eligible: false}), stored({channel: {id: 11, tokenId: 2, tokenName: 'other', siteName: 'sail', accountName: 'a', siteId: 2, accountId: 21, upstreamModel: 'm', disabled: false, position: 0, priority: 0}, reason: 'eligible', eligible: true})]},
    }),
    attempts: [{requestId: 'req-1', sequence: 1, siteId: 2, accountId: 21, tokenId: 2, channelId: 11, siteName: 'sail', accountName: 'a', tokenName: 'other', upstreamModel: 'm', protocol: 'chat', status: 'succeeded', httpStatus: 200, reason: '', startedAt: '2026-12-11T15:42:45+08:00', finishedAt: '2026-12-11T15:42:46+08:00', durationMs: 900, ttftMs: null, upstreamRequestId: '', upstreamClientRequestId: '', responseBytes: 0, usage: {input: null, output: null, cacheRead: null, cacheWrite: null, source: ''}, upstreamBilling: request().upstreamBilling, costMicro: null, costSource: '', decision: request().decision}],
    gate: [gate({id: 1, outcome: 'chosen', fields: {routeId: 3, candidates: [candidate({channelId: 10, eligible: false, reason: 'key_not_allowed'}), candidate({channelId: 11, tokenId: 2})]}})],
  });
  assert.deepEqual(chain.steps.map(step => step.key), ['gate-1', 'attempt-1', 'result']);
  assert.equal(chain.steps[1].detail.split(' · ')[0], '成功', '尝试状态也要给中文');
  assert.equal(chain.steps[2].tone, 'ok');
  assert.ok(chain.fixes.some(fix => fix.title.includes('放宽')));
});

test('决策链：选路事件丢失时用请求存档补一条', () => {
  const chain = decisionChain({
    request: request(), attempts: [], gate: [],
    trace: {requestId: 'req-1', routeId: 3, model: 'm', protocol: 'chat', outcome: 'no_candidate', candidates: [candidate({eligible: false, reason: 'route_disabled'})], attempts: [], degradations: []},
  });
  assert.equal(chain.steps[0].key, 'gate-trace');
  assert.equal(chain.steps[0].candidates[0].internalReason, 'already_attempted');
});
