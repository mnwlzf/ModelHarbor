import test from 'node:test';
import assert from 'node:assert/strict';
import {pageSource} from './page-paths.mjs';
import {
  dropDuplicateProbes,
  filterLog,
  logCategoryText,
  logCounts,
  logLevelText,
  logLevels,
  logMeta,
  mergeLog,
  observabilityEntry,
  plainKeyDiagnosis,
  problemSummary,
  probeEntry,
  protocolName,
} from '../src/runtime-log.ts';

const page=pageSource;
const hasChinese=(value)=>/[\u4e00-\u9fa5]/.test(value);

const probeItem = (over = {}) => ({
  kind: 'event', at: '2026-12-11T02:00:00Z', tokenId: 101, tokenName: 'prod-key-1', model: 'gpt-5.6', tier: 'recovery',
  status: 'passed', httpStatus: 200, failureClass: 'none', errorCode: '', durationMs: 1800, decision: '', reason: '', reasonText: '', queueLen: 0, id: 1, ...over,
});
const obsEvent = (over = {}) => ({
  id: 1, at: '2026-12-11T02:00:02Z', kind: 'probe.result', tokenId: 101, protocol: 'chat', model: 'gpt-5.6', requestId: '',
  outcome: 'healthy', reason: '', trigger: 'recovery', httpStatus: 200, durationMs: 1800, tokensIn: 10, tokensOut: 5, fields: {}, ...over,
});

test('探测事件与调度决策归一成同一种日志记录', () => {
  const passed = probeEntry(probeItem());
  assert.equal(passed.level, 'info');
  assert.equal(passed.category, 'check');
  assert.equal(passed.source, 'probe');
  assert.equal(passed.title, '检查「gpt-5.6」检查通过');
  assert.equal(passed.reason, undefined);
  assert.equal(passed.key, 'probe-1');

  const failed = probeEntry(probeItem({status: 'failed', failureClass: 'account', errorCode: 'upstream_rate_limited', httpStatus: 429}), code => `网关：${code}`);
  assert.equal(failed.level, 'problem');
  assert.equal(failed.reason, '上游限流');
  assert.match(failed.action, /账号问题/);
  assert.equal(failed.httpStatus, 429);

  const retry = probeEntry(probeItem({status: 'retry', failureClass: 'model', errorCode: 'upstream_request_rejected'}));
  assert.equal(retry.level, 'warn');
  assert.match(retry.title, /暂时失败/);
  assert.match(retry.action, /模型问题/);

  // 404/405 记的是 unsupported：上游没提供这个端点，不算失败。
  const unsupported = probeEntry(probeItem({status: 'unsupported', failureClass: 'model', errorCode: ''}));
  assert.equal(unsupported.level, 'warn');
  assert.equal(unsupported.title, '检查「gpt-5.6」上游未提供');

  const decision = probeEntry(probeItem({kind: 'decision', status: '', httpStatus: 0, durationMs: 0, decision: 'skipped', reason: 'budget_rate', reasonText: '同站点速率上限，已排队', queueLen: 3, id: 9, model: ''}));
  assert.equal(decision.level, 'debug');
  assert.equal(decision.category, 'schedule');
  assert.equal(decision.source, 'decision');
  assert.equal(decision.title, '系统调度：这一轮没有安排检查');
  assert.equal(decision.reason, '同站点速率上限，已排队');
  assert.equal(decision.queueLen, 3);
  assert.equal(decision.key, 'decision-9');
});

test('观测事件按种类给出级别、说法与「怎么办」', () => {
  const line = observabilityEntry(obsEvent({kind: 'channel.state', outcome: 'failed', reason: 'rate_limited', fields: {from: 'healthy'}}));
  assert.equal(line.level, 'problem');
  assert.equal(line.category, 'line');
  assert.equal(line.title, `线路 ${protocolName('chat')}：正常 → 故障`);
  assert.equal(line.reason, '上游限流');
  assert.match(line.action, /重新探测/);

  const recovered = observabilityEntry(obsEvent({kind: 'channel.state', outcome: 'healthy', reason: 'recovered_probe', fields: {from: 'failed'}}));
  assert.equal(recovered.level, 'info');
  assert.equal(recovered.title, `线路 ${protocolName('chat')}：故障 → 正常`);

  const none = observabilityEntry(obsEvent({kind: 'gate.decision', outcome: 'no_candidate', reason: 'cooldown_active', tokenId: 0, requestId: 'req_2'}));
  assert.equal(none.level, 'problem');
  assert.equal(none.category, 'routing');
  assert.equal(none.title, '请求「gpt-5.6」没有可用线路');
  assert.equal(none.reason, '暂停中');
  assert.equal(none.tokenId, undefined, '没有选中线路时不属于任何 Key');

  const chosen = observabilityEntry(obsEvent({kind: 'gate.decision', outcome: 'chosen', reason: 'eligible', requestId: 'req_3'}));
  assert.equal(chosen.level, 'debug', '正常请求选了哪条线路只在调试级出现');

  const degrade = observabilityEntry(obsEvent({kind: 'degrade.retry', outcome: 'success', fields: {dropped: ['tools', 'reasoning']}}));
  assert.equal(degrade.level, 'info');
  assert.equal(degrade.reason, '去掉了 tools、reasoning');

  const blocked = observabilityEntry(obsEvent({kind: 'capability.block', outcome: 'blocked', reason: 'upstream_request_rejected'}));
  assert.equal(blocked.level, 'warn');
  assert.match(blocked.action, /不用处理/);

  assert.equal(observabilityEntry(obsEvent({kind: 'budget.reject', outcome: 'rejected', reason: 'per_minute'})).level, 'debug');
  assert.equal(observabilityEntry(obsEvent({kind: 'budget.pause', outcome: 'paused', reason: 'daily_exhausted'})).level, 'warn');
  assert.equal(observabilityEntry(obsEvent({kind: 'budget.resume', outcome: 'resumed', reason: 'day_rollover'})).level, 'info');
  assert.equal(observabilityEntry(obsEvent({kind: 'brand.new_kind'})).level, 'debug');
});

test('同一次探测在两处各留一条时只保留探测事件表那条', () => {
  const probe = probeEntry(probeItem({at: '2026-12-11T02:00:00Z', durationMs: 1800, httpStatus: 429, status: 'failed', failureClass: 'account'}));
  // 观测里的时间是结束时刻 = 开始 + 耗时。
  const duplicate = observabilityEntry(obsEvent({at: '2026-12-11T02:00:02Z', outcome: 'failed', reason: 'upstream_rate_limited', httpStatus: 429, durationMs: 1800}));
  const orphan = observabilityEntry(obsEvent({id: 2, at: '2026-12-11T03:00:02Z', model: 'claude-sonnet-4', httpStatus: 200, durationMs: 900}));
  const other = observabilityEntry(obsEvent({id: 3, kind: 'channel.state', outcome: 'degraded', reason: 'server_error'}));
  const kept = dropDuplicateProbes([probe], [duplicate, orphan, other]);
  assert.deepEqual(kept.map(entry => entry.key), ['obs-2', 'obs-3'], '重复的 probe.result 去掉，孤儿与其它种类保留');
  // 超过 1.5 秒的差距不算同一次。
  const late = observabilityEntry(obsEvent({at: '2026-12-11T02:00:10Z', outcome: 'failed', httpStatus: 429, durationMs: 1800}));
  assert.equal(dropDuplicateProbes([probe], [late]).length, 1);
});

test('合并后按时间倒序，同一时刻稳定排序', () => {
  const a = probeEntry(probeItem({id: 1, at: '2026-12-11T02:00:00Z'}));
  const b = probeEntry(probeItem({id: 2, at: '2026-12-11T03:00:00Z'}));
  const c = observabilityEntry(obsEvent({id: 3, at: '2026-12-11T02:30:00Z', kind: 'gate.decision', outcome: 'chosen'}));
  const merged = mergeLog([a, b], [c]);
  assert.deepEqual(merged.map(entry => entry.key), ['probe-2', 'obs-3', 'probe-1']);
  // 三个来源的 id 各自独立，key 不能撞。
  assert.equal(new Set(merged.map(entry => entry.key)).size, 3);
});

test('日志可以按级别、类别、Key、模型、请求号与文本筛选', () => {
  const entries = [
    probeEntry(probeItem({id: 1, model: 'gpt-5.6', status: 'failed', failureClass: 'account', errorCode: 'upstream_rate_limited'})),
    probeEntry(probeItem({id: 2, tokenId: 102, model: 'claude-sonnet-4'})),
    observabilityEntry(obsEvent({id: 3, kind: 'gate.decision', outcome: 'no_candidate', requestId: 'req_2', tokenId: 0, model: 'claude-sonnet-4'})),
  ];
  assert.deepEqual(filterLog(entries, {levels: ['problem']}).map(entry => entry.key), ['probe-1', 'obs-3']);
  assert.deepEqual(filterLog(entries, {category: 'routing'}).map(entry => entry.key), ['obs-3']);
  assert.deepEqual(filterLog(entries, {tokenId: 102}).map(entry => entry.key), ['probe-2']);
  assert.deepEqual(filterLog(entries, {model: 'GPT-5.6'}).map(entry => entry.key), ['probe-1'], '模型名精确匹配，不分大小写');
  assert.deepEqual(filterLog(entries, {requestId: 'req_2'}).map(entry => entry.key), ['obs-3']);
  assert.deepEqual(filterLog(entries, {text: '限流'}).map(entry => entry.key), ['probe-1']);
  assert.equal(filterLog(entries).length, 3);
});

test('级别统计与「异常集中在哪」只数问题与注意', () => {
  const entries = [
    probeEntry(probeItem({id: 1, status: 'failed', failureClass: 'account', errorCode: 'upstream_rate_limited'})),
    probeEntry(probeItem({id: 2, status: 'retry', failureClass: 'model', errorCode: 'upstream_request_rejected'})),
    probeEntry(probeItem({id: 3})),
    observabilityEntry(obsEvent({id: 4, kind: 'channel.state', outcome: 'failed', reason: 'timeout'})),
    probeEntry(probeItem({id: 5, kind: 'decision', status: '', decision: 'skipped', reason: 'queue_empty', reasonText: '暂无待办'})),
  ];
  assert.deepEqual(logCounts(entries), {problem: 2, warn: 1, info: 1, debug: 1});
  assert.deepEqual(logLevels, ['problem', 'warn', 'info', 'debug']);
  for (const level of logLevels) assert.ok(hasChinese(logLevelText[level]));
  const summary = problemSummary(entries);
  assert.deepEqual(summary, [{category: 'check', label: '检查', count: 2}, {category: 'line', label: '线路状态', count: 1}]);
  for (const label of Object.values(logCategoryText)) assert.ok(hasChinese(label));
});

test('调试字段只在需要时拼成一行', () => {
  const failed = probeEntry(probeItem({status: 'failed', failureClass: 'account', errorCode: 'upstream_rate_limited', tier: 'recovery', httpStatus: 429, durationMs: 1830}));
  assert.deepEqual(logMeta(failed), ['故障后复查', 'HTTP 429', '1830 ms']);
  const chosen = observabilityEntry(obsEvent({kind: 'gate.decision', outcome: 'chosen', requestId: 'req_3', trigger: '', httpStatus: 0, durationMs: 0, tokensIn: 12, tokensOut: 30}));
  assert.deepEqual(logMeta(chosen), ['token 12 / 30', '请求 req_3']);
  assert.deepEqual(logMeta(probeEntry(probeItem({tier: '', httpStatus: 0, durationMs: 0}))), []);
});

test('当前状态卡一次说清：什么情况、为什么、影响什么、要不要人管', () => {
  const key = {tokenId: 101, siteId: 1, blockedBy: '', queueLen: 0};
  const idle = plainKeyDiagnosis({key, lines: []});
  assert.equal(idle.tone, 'ok');
  assert.equal(idle.headline, '运行正常');
  assert.equal(idle.impact, '不影响正常转发');
  assert.equal(idle.action, '');

  const broken = plainKeyDiagnosis({
    key: {tokenId: 101, siteId: 1, blockedBy: 'budget_rate'},
    lines: [
      {protocol: 'chat', state: 'failed', reason: 'rate_limited', cooldownUntil: '2026-12-11T02:40:00Z'},
      {protocol: 'messages', state: 'healthy', reason: '', cooldownUntil: ''},
    ],
  });
  assert.equal(broken.tone, 'wait');
  assert.equal(broken.headline, '等待中 · 1 条线路故障');
  assert.match(broken.cause, /这个站点这一分钟的检查次数到上限了/);
  assert.match(broken.cause, /上游限流，暂停到/);
  assert.match(broken.impact, /系统会用其他 Key 或线路继续转发/);
  assert.match(broken.action, /^不用处理/);
  assert.deepEqual(broken.lines.map(line => line.label), ['故障', '正常']);
});

test('运行页把两个来源合成一条日志，并保留旧深链接', () => {
  const runtime = page('Runtime.tsx');
  assert.match(runtime, /dropDuplicateProbes\(probeEntries,/);
  assert.match(runtime, /mergeLog\(probeEntries,obsEntries\)/);
  assert.match(runtime, /filterLog\(entries,/);
  assert.match(runtime, /problemSummary\(scoped\)/);
  assert.match(runtime, /plainKeyDiagnosis\(\{key:selected,lines\}\)/);
  // 旧链接参数不再使用，写回地址栏时清掉；trace 归一到 requestId。
  assert.match(runtime, /const LEGACY_PARAMS=\[[^\]]*'tab'[^\]]*'trace'\]/);
  assert.match(runtime, /requestId:query\.requestId\|\|undefined/);
  // 时间线最多 1000 条、事件流按游标翻页，加载更多两边一起加。
  assert.match(runtime, /Math\.min\(TIMELINE_MAX,TIMELINE_STEP\*step\)/);
  assert.match(runtime, /加载更早的记录/);
});
