import test from 'node:test';
import assert from 'node:assert/strict';
import {pageSource} from './page-paths.mjs';
import {observabilityEntry, probeEntry} from '../src/runtime-log.ts';
import {checkStory, decisionStory, isRoutine, lineSegments, lineStory, requestStory, toStories} from '../src/runtime-story.ts';

const page=pageSource;

const probeItem = (over = {}) => ({
  kind: 'event', at: '2026-12-11T02:00:00Z', tokenId: 101, tokenName: 'prod-key-1', model: 'gpt-5.6', tier: 'recovery',
  status: 'passed', httpStatus: 200, failureClass: 'none', errorCode: '', durationMs: 1800, decision: '', reason: '', reasonText: '', queueLen: 0, id: 1, ...over,
});
const obsEvent = (over = {}) => ({
  id: 1, at: '2026-12-11T02:00:02Z', kind: 'probe.result', tokenId: 101, protocol: 'chat', model: 'gpt-5.6', requestId: '',
  outcome: 'healthy', reason: '', trigger: 'recovery', httpStatus: 200, durationMs: 1800, tokensIn: 10, tokensOut: 5, fields: {}, ...over,
});
const nodeNames = (story) => story.nodes.map(node => node.name);

test('一次检查讲成五个节点：为什么、发出、响应、判定、结果', () => {
  const passed = checkStory(probeEntry(probeItem()));
  assert.equal(passed.kind, 'check');
  assert.equal(passed.tone, 'ok');
  assert.equal(passed.badge, '可用');
  assert.equal(passed.title, '检查 gpt-5.6：模型可用');
  assert.deepEqual(nodeNames(passed), ['为什么检查', '发出检查', '上游响应', '判定', '结果']);
  assert.deepEqual(passed.nodes.map(node => node.tone), ['ok', 'ok', 'ok', 'ok', 'ok']);
  assert.equal(passed.nodes[2].value, 'HTTP 200');
  assert.equal(passed.nodes[3].state, '通过');

  const failed = checkStory(probeEntry(probeItem({status: 'failed', failureClass: 'account', errorCode: 'upstream_rate_limited', httpStatus: 429})));
  assert.equal(failed.tone, 'act');
  assert.equal(failed.badge, '不可用');
  assert.equal(failed.title, '检查 gpt-5.6：模型暂时不可用');
  assert.equal(failed.nodes[2].state, '被限流');
  assert.equal(failed.nodes[3].value, '账号问题');
  assert.equal(failed.nodes[4].detail, '系统会换其他 Key 或线路继续转发');
  assert.match(failed.action, /账号问题/);

  const retry = checkStory(probeEntry(probeItem({status: 'retry', failureClass: 'model', errorCode: 'upstream_request_rejected', httpStatus: 403})));
  assert.equal(retry.tone, 'wait');
  assert.equal(retry.badge, '排队重试');
  assert.equal(retry.nodes[2].state, '被拒绝');

  const timeout = checkStory(probeEntry(probeItem({status: 'failed', failureClass: 'transport', errorCode: 'request_deadline_exceeded', httpStatus: 0})));
  assert.equal(timeout.nodes[2].value, '没有响应');
  assert.equal(timeout.nodes[2].state, '超时或断开');

  const unsupported = checkStory(probeEntry(probeItem({status: 'unsupported', failureClass: 'model', httpStatus: 404})));
  assert.equal(unsupported.tone, 'wait');
  assert.equal(unsupported.nodes[3].value, '上游未提供');
});

test('一次请求讲成：收到、挑线路、每次尝试、换线路重试、结果', () => {
  const entry = observabilityEntry(obsEvent({
    id: 7, kind: 'gate.decision', outcome: 'no_candidate', reason: 'cooldown_active', tokenId: 0, requestId: 'req_2', model: 'gpt-5.6',
    fields: {candidates: [
      {channelId: 31, tokenId: 101, eligible: false, reason: 'cooldown_active', state: 'failed', cooldownUntil: '2026-12-11T02:40:00Z'},
      {channelId: 32, tokenId: 102, eligible: false, reason: 'key_not_allowed', state: 'healthy'},
    ]},
  }));
  const withoutTrace = requestStory(entry);
  assert.equal(withoutTrace.kind, 'request');
  assert.equal(withoutTrace.tone, 'act');
  assert.equal(withoutTrace.title, '请求 gpt-5.6：没有可用线路');
  assert.deepEqual(nodeNames(withoutTrace), ['收到请求', '挑线路', '结果']);
  assert.equal(withoutTrace.nodes[1].value, '共 2 条，0 条可用');
  assert.equal(withoutTrace.nodes[1].state, '没有可用');
  assert.equal(withoutTrace.nodes[1].detail, '暂停中 1 · 这把 Key 没有这个模型的权限 1');

  const withTrace = requestStory(entry, {
    requestId: 'req_2', routeId: 3, model: 'gpt-5.6', protocol: 'chat', outcome: 'no_candidate',
    candidates: [], attempts: [{sequence: 1, channelId: 31, tokenId: 101, status: 'upstream_error', httpStatus: 429, durationMs: 1830, upstreamId: 'up_1'}],
    degradations: [{attempt: 1, capability: 'tools', dropped: ['tools'], outcome: 'failed'}],
  });
  assert.deepEqual(nodeNames(withTrace), ['收到请求', '挑线路', '第 1 次尝试', '换线路重试', '结果']);
  assert.equal(withTrace.nodes[2].state, '上游错误');
  assert.equal(withTrace.nodes[2].detail, 'HTTP 429 · 1.8 秒');
  assert.equal(withTrace.nodes[3].value, '去掉 tools');
  assert.equal(withTrace.nodes[4].state, '失败');

  const chosen = requestStory(observabilityEntry(obsEvent({id: 8, kind: 'gate.decision', outcome: 'chosen', reason: 'eligible', requestId: 'req_3', fields: {candidates: [{channelId: 31, tokenId: 101, eligible: true, reason: 'eligible', state: 'healthy'}]}})));
  assert.equal(chosen.tone, 'ok');
  assert.equal(chosen.nodes[1].state, '有可用');
  assert.equal(chosen.nodes[2].value, '已转发');
});

test('线路状态变化与调度决定各是一句话的节点', () => {
  const line = lineStory(observabilityEntry(obsEvent({id: 9, kind: 'channel.state', outcome: 'failed', reason: 'rate_limited', fields: {from: 'healthy', cooldownUntil: '2026-12-11T02:40:00Z'}})));
  assert.equal(line.kind, 'line');
  assert.equal(line.tone, 'act');
  assert.equal(line.title, '线路 Chat Completions：正常 → 故障');
  assert.equal(line.meta, '上游限流');
  assert.match(line.detail, /暂停到/);
  assert.deepEqual(line.nodes, []);

  const decision = decisionStory(probeEntry(probeItem({id: 9, kind: 'decision', status: '', decision: 'skipped', reason: 'budget_rate', reasonText: '同站点速率上限，已排队', queueLen: 3, tier: ''})));
  assert.equal(decision.kind, 'decision');
  assert.equal(decision.title, '这一轮没有安排检查');
  assert.equal(decision.meta, '同站点速率上限，已排队 · 排队 3 个');
});

test('正常请求默认不出现，打开开关才出现', () => {
  const entries = [
    probeEntry(probeItem({id: 1})),
    observabilityEntry(obsEvent({id: 2, kind: 'gate.decision', outcome: 'chosen', reason: 'eligible', requestId: 'req_3'})),
    observabilityEntry(obsEvent({id: 3, kind: 'gate.decision', outcome: 'no_candidate', reason: 'cooldown_active', requestId: 'req_2', tokenId: 0})),
  ];
  assert.equal(isRoutine(entries[1]), true);
  assert.equal(isRoutine(entries[2]), false);
  assert.deepEqual(toStories(entries).map(story => story.key), ['probe-1', 'obs-3']);
  assert.deepEqual(toStories(entries, {showRoutine: true}).map(story => story.key), ['probe-1', 'obs-2', 'obs-3']);
});

test('线路状态条按状态变化切段，起点取第一次变化之前的状态', () => {
  const from = Date.parse('2026-12-11T00:00:00Z');
  const to = Date.parse('2026-12-11T06:00:00Z');
  const changes = [
    observabilityEntry(obsEvent({id: 1, at: '2026-12-11T02:00:00Z', kind: 'channel.state', outcome: 'failed', reason: 'rate_limited', fields: {from: 'healthy'}})),
    observabilityEntry(obsEvent({id: 2, at: '2026-12-11T04:00:00Z', kind: 'channel.state', outcome: 'healthy', reason: 'recovered_probe', fields: {from: 'failed'}})),
    // 别的线路的变化不能混进来。
    observabilityEntry(obsEvent({id: 3, at: '2026-12-11T03:00:00Z', kind: 'channel.state', outcome: 'degraded', reason: 'server_error', protocol: 'messages', fields: {from: 'healthy'}})),
  ];
  const line = {tokenId: 101, protocol: 'chat', state: 'healthy'};
  const segments = lineSegments(line, changes, from, to);
  assert.deepEqual(segments.map(segment => segment.label), ['正常', '故障', '正常']);
  assert.deepEqual(segments.map(segment => segment.start), [from, Date.parse('2026-12-11T02:00:00Z'), Date.parse('2026-12-11T04:00:00Z')]);
  assert.equal(segments[2].end, to);
  assert.equal(segments[1].reason, '上游限流');
  // 没有变化就是当前状态一整段。
  assert.deepEqual(lineSegments(line, [], from, to).map(segment => segment.label), ['正常']);
});

test('运行页渲染的是故事线而不是日志行', () => {
  const runtime = page('Runtime.tsx');
  assert.match(runtime, /toStories\(scoped,\{showRoutine\}\)/);
  assert.match(runtime, /lineSegments\(line,entries,from,to\)/);
  assert.match(runtime, /requestStory\(story\.entry,trace\.data\)/);
  assert.match(runtime, /className="rt-tl"/);
  assert.match(runtime, /className="rt-steps"/);
  assert.match(runtime, /<time>现在<\/time>/);
  assert.match(runtime, /加载更早发生的事/);
  // 旧的一行行日志已经不在。
  assert.doesNotMatch(runtime, /rt-row-head/);
  assert.doesNotMatch(runtime, /rt-problems/);
});
