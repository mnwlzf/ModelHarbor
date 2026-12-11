import test from 'node:test';
import assert from 'node:assert/strict';
import {pauseStates, probeBursts, probePace, queueSummary, skipReasons, tierLanes, wasteRanking} from '../src/runtime-schedule.ts';

const item = (over = {}) => ({
  kind: 'event', at: '2026-12-11T10:00:00+08:00', tokenId: 9, tokenName: '企业', model: 'm1', tier: 'recovery', status: 'failed', httpStatus: 403,
  failureClass: 'model', errorCode: 'upstream_auth_rejected', durationMs: 0, decision: '', reason: '', reasonText: '', queueLen: 0, id: 1,
  inputTokens: 10, outputTokens: 5, cacheReadTokens: 0, cacheWriteTokens: 0, costUsd: '', rateMultiplier: '', costSource: '', ...over,
});
const decision = (over = {}) => item({kind: 'decision', status: '', httpStatus: 0, errorCode: '', decision: 'skipped', reason: 'budget_rate', ...over});

test('优先级车道：五个档位都在，探测与调度分开计数', () => {
  const lanes = tierLanes([
    item({id: 1, tier: 'recovery', status: 'passed', httpStatus: 200, errorCode: ''}),
    item({id: 2, tier: 'recovery'}),
    item({id: 3, tier: 'bootstrap'}),
    decision({id: 4, tier: 'recovery', decision: 'reserved_recovery', reason: ''}),
    decision({id: 5, tier: 'recovery'}),
  ]);
  assert.deepEqual(lanes.map(lane => lane.priority), ['P0', 'P1', 'P2', 'P3', 'P4']);
  const p1 = lanes[1];
  assert.equal(p1.probes, 2);
  assert.equal(p1.passed, 1);
  assert.equal(p1.failed, 1);
  assert.equal(p1.reserved, 1);
  assert.equal(p1.skipped, 1);
  assert.equal(lanes[4].probes, 1);
  assert.equal(lanes[0].probes, 0, '没有工作的档位也保留');
});

test('跳过原因按次数排序并给中文', () => {
  const reasons = skipReasons([decision({id: 1}), decision({id: 2}), decision({id: 3, reason: 'queue_empty'}), decision({id: 4, decision: 'reserved_probe', reason: ''})]);
  assert.deepEqual(reasons.map(reason => [reason.reason, reason.count]), [['budget_rate', 2], ['queue_empty', 1]]);
  assert.equal(reasons[0].label, '同站点速率上限，已排队');
});

test('无效探测排行：403、token 与建议', () => {
  const rows = wasteRanking([
    item({id: 1, model: 'm1'}), item({id: 2, model: 'm2'}), item({id: 3, model: 'm3', status: 'passed', httpStatus: 200, errorCode: ''}),
    item({id: 4, tokenId: 8, tokenName: 'fast*8', model: 'm4'}), item({id: 5, tokenId: 8, tokenName: 'fast*8', model: 'm5'}), item({id: 6, tokenId: 8, tokenName: 'fast*8', model: 'm6'}),
  ], [{tokenId: 9, used: 74, limit: 0, byTrigger: {}, tokens: 10822, rejected: 3847}]);
  assert.equal(rows[0].tokenId, 8, '探测次数相同，403 多的排前面');
  assert.equal(rows[0].probes, 3);
  assert.equal(rows[0].authRejected, 3);
  assert.equal(rows[0].advice, '连续凭证被拒：先去上游核验凭证');
  assert.equal(rows[0].rejectedToday, undefined);
  assert.equal(rows[1].tokenId, 9);
  assert.equal(rows[1].probes, 3);
  assert.equal(rows[1].authRejected, 2);
  assert.equal(rows[1].passed, 1);
  assert.equal(rows[1].tokens, 45);
  assert.equal(rows[1].rejectedToday, 3847);
  assert.equal(rows[1].advice, '403 占多数：按 Key 级故障处理');
});

test('连探：两分钟内的连续探测并成一次，统计模型数', () => {
  const bursts = probeBursts([
    item({id: 1, at: '2026-12-11T16:22:00+08:00', model: 'a'}),
    item({id: 2, at: '2026-12-11T16:22:30+08:00', model: 'b'}),
    item({id: 3, at: '2026-12-11T16:23:00+08:00', model: 'c'}),
    item({id: 4, at: '2026-12-11T16:23:30+08:00', model: 'd'}),
    item({id: 5, at: '2026-12-11T16:24:00+08:00', model: 'e'}),
    item({id: 6, at: '2026-12-11T17:24:00+08:00', model: 'f'}),
    item({id: 7, at: '2026-12-11T17:24:30+08:00', model: 'g'}),
  ], 9);
  assert.equal(bursts.length, 1);
  assert.equal(bursts[0].count, 5);
  assert.equal(bursts[0].models, 5);
  assert.equal(bursts[0].authRejected, 5);
});

test('暂停标记：暂停之后还在探测就是假暂停', () => {
  const states = pauseStates([
    {id: 1, at: '2026-12-11T13:12:00+08:00', kind: 'budget.pause', tokenId: 9, outcome: 'paused', reason: 'daily_exhausted', fields: {}},
    {id: 2, at: '2026-12-11T14:02:00+08:00', kind: 'budget.pause', tokenId: 8, outcome: 'paused', reason: 'daily_exhausted', fields: {}},
    {id: 3, at: '2026-12-11T08:00:00+08:00', kind: 'budget.resume', tokenId: 7, outcome: 'resumed', reason: 'day_rollover', fields: {}},
  ], [item({id: 10, tokenId: 9, at: '2026-12-11T16:22:00+08:00'}), item({id: 11, tokenId: 8, at: '2026-12-11T14:30:00+08:00'})]);
  assert.deepEqual(states.map(state => state.tokenId), [8, 9]);
  assert.equal(states[0].probesAfterPause, 1);
  assert.equal(states[1].probesAfterPause, 1);
});

test('排队情况：逾期与阻塞原因分开统计', () => {
  const summary = queueSummary([
    {queueLen: 2, overdueCount: 2, blockedBy: '', blockedByText: ''},
    {queueLen: 26, overdueCount: 26, blockedBy: 'queue_empty', blockedByText: '暂无待办'},
    {queueLen: 0, overdueCount: 0, blockedBy: 'disabled', blockedByText: '站点/账号/Key 已停用'},
  ]);
  assert.equal(summary.queue, 28);
  assert.equal(summary.overdue, 28);
  assert.equal(summary.keysWithOverdue, 2);
  assert.deepEqual(summary.blocked, [{label: '无', count: 1}, {label: '暂无待办', count: 1}, {label: '站点/账号/Key 已停用', count: 1}]);
});

test('探测强度：最近几小时与之前同长度窗口相比', () => {
  const now = Date.parse('2026-12-11T18:00:00+08:00');
  const items = [
    ...Array.from({length: 15}, (_, index) => item({id: index + 1, at: new Date(now - (index + 1) * 10 * 60_000).toISOString()})),
    ...Array.from({length: 4}, (_, index) => item({id: 100 + index, at: new Date(now - (5 + index * 0.5) * 3_600_000).toISOString()})),
  ];
  const pace = probePace(items, now, 3, 8);
  assert.equal(pace.recent, 15);
  assert.equal(pace.previous, 4);
  assert.equal(pace.ratio, 10);
});
