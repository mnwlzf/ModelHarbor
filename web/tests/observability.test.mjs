import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {
  observabilityAttemptStatusLabel,
  observabilityBudgetReasonText,
  observabilityCandidateReasonText,
  observabilityCapabilityLabel,
  observabilityChannelReasonText,
  observabilityEventsQuery,
  observabilityKindLabel,
  observabilityKindText,
  observabilityOutcomeColor,
  observabilityOutcomeLabel,
  observabilityOutcomeOptions,
  observabilityOutcomeText,
  observabilityPercent,
  observabilityReasonLabel,
  observabilityStateColor,
  observabilityStateLabel,
  observabilityStateText,
  observabilityText,
  observabilityTriggerLabel,
  observabilityTriggerText,
  observabilityWindowLabel,
  parseProbeFlowQuery,
  probeFlowTabs,
} from '../src/probeFlowText.ts';
import {observabilityFixtures, observabilityMock} from '../src/observabilityMock.ts';

const page = (name) => readFileSync(new URL(`../src/pages/${name}`, import.meta.url), 'utf8');
const source = (name) => readFileSync(new URL(`../src/${name}`, import.meta.url), 'utf8');

// docs/probe-observability.md §2.2，逐项对照；任何一项漂移都会让界面出现英文。
const kinds = {
  'probe.result': '探针结果',
  'channel.state': '渠道状态迁移',
  'gate.decision': '选路决策',
  'degrade.retry': '降级重试',
  'capability.block': '能力软熔断',
  'budget.reject': '预算拦截',
  'budget.pause': '预算暂停',
  'budget.resume': '预算恢复',
};
const states = {healthy: '健康', degraded: '降级', failed: '故障', unknown: '未知', paused: '已暂停'};
const outcomes = {
  'probe.result': {healthy: '通过', degraded: '通过但偏慢', failed: '未通过', error: '请求异常'},
  'channel.state': {unknown: '未知', healthy: '健康', degraded: '降级', failed: '故障'},
  'gate.decision': {chosen: '已选中', degraded_fallback: '全挂兜底放行', no_candidate: '无候选'},
  'degrade.retry': {success: '重试成功', failed: '重试失败'},
  'capability.block': {blocked: '能力已熔断'},
  'budget.reject': {rejected: '已拦截'},
  'budget.pause': {paused: '已暂停'},
  'budget.resume': {resumed: '已恢复'},
};
const candidateReasons = {
  eligible: '正常可选',
  unknown_allowed: '无证据但放行',
  degraded: '可用但降权',
  cooldown_active: '冷却中',
  evidence_failed: '能力证据失败且未过期',
  no_model: '上游目录没有该模型',
  key_not_allowed: '该 Key 无此模型权限',
  budget_paused: '预算耗尽，探测暂停（不影响准入）',
  route_disabled: '路由/通道已停用',
  all_cooling_fallback: '全挂兜底放行',
};
const channelReasons = {
  probe_failed: '探针失败',
  auth_rejected: '凭证被拒',
  rate_limited: '上游限流',
  server_error: '上游 5xx',
  timeout: '超时',
  recovered_probe: '探针确认恢复',
  recovered_traffic: '真实请求恢复',
  manual: '人工操作',
};
const budgetReasons = {daily: '日预算用尽', hourly: '小时上限', per_minute: '每分钟上限', daily_exhausted: '日预算耗尽', manual_reset: '人工重置', day_rollover: '跨日自动恢复'};
const triggers = {first_use: '首次使用', cold_warm: '冷渠道预热', recovery: '故障恢复', discovery: '新模型发现', revalidation: '定期复审', manual: '人工触发'};

test('观测枚举全部映射为中文，且没有把英文 key 带进文案', () => {
  for (const [key, label] of Object.entries(kinds)) {
    assert.equal(observabilityKindText[key], label, key);
    assert.equal(observabilityKindLabel(key), label, key);
  }
  for (const [key, label] of Object.entries(states)) assert.equal(observabilityStateText[key], label, key);
  for (const [kind, values] of Object.entries(outcomes)) {
    for (const [outcome, label] of Object.entries(values)) assert.equal(observabilityOutcomeLabel(kind, outcome), label, `${kind}/${outcome}`);
  }
  for (const [key, label] of Object.entries(candidateReasons)) assert.equal(observabilityCandidateReasonText[key], label, key);
  for (const [key, label] of Object.entries(channelReasons)) assert.equal(observabilityChannelReasonText[key], label, key);
  for (const [key, label] of Object.entries(budgetReasons)) assert.equal(observabilityBudgetReasonText[key], label, key);
  for (const [key, label] of Object.entries(triggers)) assert.equal(observabilityTriggerText[key], label, key);
  for (const [key, label] of Object.entries(observabilityText)) {
    assert.match(label, /[\u4e00-\u9fa5]/, `${key} 必须映射为中文，实际为 ${label}`);
    assert.doesNotMatch(label, /^[a-z][a-z0-9_.]*$/i, `${key} 的文案不能是英文标识符`);
  }
});

test('未知码一律回落中文，不会把英文标识符渲染到界面', () => {
  assert.equal(observabilityKindLabel('brand.new_kind'), '其他事件');
  assert.equal(observabilityStateLabel('mystery_state'), '状态待确认');
  assert.equal(observabilityOutcomeLabel('probe.result', 'mystery_outcome'), '结果待确认');
  assert.equal(observabilityOutcomeLabel('gate.decision', 'chosen'), '已选中');
  assert.equal(observabilityTriggerLabel('mystery_trigger'), '触发待确认');
  assert.equal(observabilityCapabilityLabel('mystery_capability'), '其他能力');
  assert.equal(observabilityAttemptStatusLabel('succeeded'), '成功');
  assert.equal(observabilityAttemptStatusLabel('mystery_status'), '状态待确认');
  assert.equal(observabilityWindowLabel('30d'), '自定义窗口');
  assert.equal(observabilityReasonLabel('gate.decision', 'mystery_reason'), '原因待确认');
  assert.equal(observabilityReasonLabel('channel.state', 'mystery_reason'), '原因待确认');
  assert.equal(observabilityReasonLabel('budget.reject', 'mystery_reason'), '原因待确认');
  // 上游错误码交给网关码表翻译；两边都不认识时也只给中文。
  assert.equal(observabilityReasonLabel('probe.result', 'upstream_auth_rejected', () => '上游拒绝该凭证'), '上游拒绝该凭证');
  assert.equal(observabilityReasonLabel('probe.result', 'brand_new_code', code => code), '原因待确认');
  // 后端已经给中文时原样展示。
  assert.equal(observabilityReasonLabel('probe.result', '上游限流'), '上游限流');
  assert.equal(observabilityReasonLabel('probe.result', ''), '—');
  assert.equal(observabilityPercent(null), '—');
  assert.equal(observabilityPercent(0.981), '98.1%');
});

test('状态色符合契约：healthy 绿 / degraded 橙 / failed 红 / unknown 灰 / paused 紫', () => {
  assert.equal(observabilityStateColor('healthy'), 'green');
  assert.equal(observabilityStateColor('degraded'), 'orange');
  assert.equal(observabilityStateColor('failed'), 'red');
  assert.equal(observabilityStateColor('unknown'), 'default');
  assert.equal(observabilityStateColor('paused'), 'purple');
  assert.equal(observabilityStateColor('mystery_state'), 'default');
  assert.equal(observabilityOutcomeColor('gate.decision', 'chosen'), 'green');
  assert.equal(observabilityOutcomeColor('gate.decision', 'degraded_fallback'), 'orange');
  assert.equal(observabilityOutcomeColor('gate.decision', 'no_candidate'), 'red');
  assert.equal(observabilityOutcomeColor('degrade.retry', 'failed'), 'red');
  assert.equal(observabilityOutcomeColor('probe.result', 'degraded'), 'orange');
});

test('观测页签可深链接，非法值回落到安全默认值', () => {
  assert.deepEqual(probeFlowTabs.map(tab => tab.key), ['overview', 'matrix', 'timeline', 'obs-overview', 'obs-events', 'obs-channels', 'obs-budget']);
  const query = parseProbeFlowQuery('?tab=obs-events&window=1h&kind=probe.result&outcome=healthy&tokenId=8&requestId=req_1&trace=req_2&hours=72');
  assert.equal(query.tab, 'obs-events');
  assert.equal(query.window, '1h');
  assert.equal(query.kind, 'probe.result');
  assert.equal(query.outcome, 'healthy');
  assert.equal(query.tokenId, 8);
  assert.equal(query.requestId, 'req_1');
  assert.equal(query.trace, 'req_2');
  assert.equal(query.hours, 72);
  const fallback = parseProbeFlowQuery('?tab=obs-budget&window=30d&kind=mystery&outcome=mystery&hours=99999');
  assert.equal(fallback.tab, 'obs-budget');
  assert.equal(fallback.window, '24h');
  assert.equal(fallback.kind, '');
  assert.equal(fallback.outcome, '');
  assert.equal(fallback.hours, 24);
  assert.equal(parseProbeFlowQuery('?tab=unknown').tab, 'overview');
  assert.equal(parseProbeFlowQuery('').window, '24h');
  assert.equal(parseProbeFlowQuery('').trace, '');
});

test('事件流查询串只带已设置的条件，结果下拉跟随事件类型', () => {
  const built = new URLSearchParams(observabilityEventsQuery({kind: 'probe.result', tokenId: 8, requestId: 'req_1', outcome: 'healthy', from: '2026-12-07T00:00:00Z', to: '2026-12-07T01:00:00Z', cursor: '981', limit: 20}));
  assert.equal(built.get('kind'), 'probe.result');
  assert.equal(built.get('tokenId'), '8');
  assert.equal(built.get('requestId'), 'req_1');
  assert.equal(built.get('outcome'), 'healthy');
  assert.equal(built.get('from'), '2026-12-07T00:00:00Z');
  assert.equal(built.get('to'), '2026-12-07T01:00:00Z');
  assert.equal(built.get('cursor'), '981');
  assert.equal(built.get('limit'), '20');
  assert.equal(observabilityEventsQuery({}), '');
  assert.deepEqual(observabilityOutcomeOptions('probe.result').map(option => option.value), ['healthy', 'degraded', 'failed', 'error']);
  assert.ok(observabilityOutcomeOptions('').some(option => option.value === 'chosen'), '未选类型时给出全集');
});

test('离线夹具与契约形状一致，并按同一路径回答', () => {
  const summary = observabilityMock('/observability/summary?window=24h');
  for (const key of ['window', 'probes', 'gate', 'channels', 'budget', 'degrade']) assert.ok(key in summary, `summary.${key}`);
  for (const key of ['total', 'healthy', 'failed', 'byTrigger', 'tokens', 'avgDurationMs', 'droppedEvents']) assert.ok(key in summary.probes, `summary.probes.${key}`);
  for (const key of ['requests', 'noCandidate', 'degradedFallback', 'rejectedReasons']) assert.ok(key in summary.gate, `summary.gate.${key}`);
  assert.equal(summary.window, '24h');
  assert.notEqual(observabilityMock('/observability/summary?window=7d').probes.total, summary.probes.total);

  const all = observabilityMock('/observability/events?limit=100');
  assert.ok(all.items.length >= 10);
  assert.equal(all.nextCursor, '');
  for (const item of all.items) {
    for (const key of ['id', 'at', 'kind', 'tokenId', 'protocol', 'model', 'outcome', 'fields']) assert.ok(key in item, `event.${key}`);
    assert.ok(kinds[item.kind], `夹具里出现了契约外的事件类型 ${item.kind}`);
  }
  const probes = observabilityMock('/observability/events?kind=probe.result&limit=100');
  assert.ok(probes.items.length > 0);
  assert.ok(probes.items.every(item => item.kind === 'probe.result'));
  const first = observabilityMock('/observability/events?limit=5');
  assert.equal(first.items.length, 5);
  assert.equal(first.nextCursor, String(first.items[first.items.length - 1].id));
  const second = observabilityMock('/observability/events?limit=5&cursor=' + first.nextCursor);
  assert.ok(second.items.every(item => item.id < Number(first.nextCursor)), '游标之后只返回更早的事件');
  assert.ok(observabilityMock('/observability/events?requestId=req_demo_chosen').items.length > 0);
  assert.ok(observabilityMock('/observability/events?outcome=no_candidate').items.every(item => item.outcome === 'no_candidate'));

  const channels = observabilityMock('/observability/channels');
  assert.ok(channels.items.length > 0);
  for (const item of channels.items) {
    for (const key of ['tokenId', 'tokenName', 'protocol', 'state', 'cooldownUntil', 'reason', 'lastProbeAt', 'lastSuccessAt', 'lastFailureAt', 'probes', 'requests', 'budget']) assert.ok(key in item, `channel.${key}`);
    assert.ok(states[item.state], `夹具里出现了契约外的渠道状态 ${item.state}`);
  }
  const timeline = observabilityMock('/observability/channels/10/chat/timeline?hours=24');
  assert.ok(timeline.transitions.length >= 1);
  assert.deepEqual(Object.keys(timeline).sort(), ['degradations', 'probes', 'transitions']);
  assert.deepEqual(observabilityMock('/observability/channels/999/chat/timeline?hours=24'), {transitions: [], probes: [], degradations: []});

  const budget = observabilityMock('/observability/budget?day=today');
  assert.equal(budget.paused, true);
  assert.ok(budget.items.every(item => 'byTrigger' in item && 'tokens' in item && 'rejected' in item));
  const reset = observabilityMock('/observability/budget/reset');
  assert.equal(reset.paused, false);
  assert.ok(reset.items.every(item => item.used === 0));
  assert.equal(observabilityMock('/observability/budget?day=today').paused, false, '重置后再次读取仍是已恢复');

  const trace = observabilityMock('/observability/requests/req_demo_chosen/trace');
  assert.equal(trace.requestId, 'req_demo_chosen');
  assert.ok(trace.candidates.length >= 2);
  for (const candidate of trace.candidates) {
    for (const key of ['channelId', 'tokenId', 'eligible', 'reason', 'state']) assert.ok(key in candidate, `candidate.${key}`);
    assert.ok(candidateReasons[candidate.reason], `夹具里出现了契约外的候选原因 ${candidate.reason}`);
  }
  assert.throws(() => observabilityMock('/observability/requests/req_missing/trace'), /请求不存在/);
  assert.throws(() => observabilityMock('/observability/unknown'), /观测接口不存在/);
  assert.ok(observabilityFixtures.events.length > 0);
});

test('四个页签与决策链抽屉都已接上，且每个视图都有加载、错误与空态', () => {
  const flow = page('ProbeFlow.tsx');
  for (const name of ['ObservabilityOverview', 'ObservabilityEvents', 'ObservabilityChannels', 'ObservabilityBudget', 'DecisionTraceDrawer']) {
    assert.ok(flow.includes(name), `ProbeFlow 必须挂载 ${name}`);
  }
  assert.match(flow, /<DecisionTraceDrawer requestId=\{traceRequestId\} onClose=\{closeTrace\}\/>/);
  assert.match(flow, /setTraceRequestId\(query\.trace\)/, '?trace= 深链接要能直接打开抽屉');

  const obs = page('Observability.tsx');
  for (const endpoint of ['/observability/summary', '/observability/events', '/observability/channels', '/timeline?hours=', '/observability/budget', '/observability/budget/reset', '/observability/requests/']) {
    assert.ok(obs.includes(endpoint), `观测页面必须调用 ${endpoint}`);
  }
  // 四个页签都只用 active 控制轮询，避免后台同时打四条查询。
  assert.ok((obs.match(/enabled:active/g) || []).length >= 5, '每个视图都要用 active 控制请求');
  assert.ok((obs.match(/refetchInterval:15000/g) || []).length >= 3, '总览、事件流、渠道、预算自动刷新');
  // 枚举一律走中文映射。
  for (const label of ['observabilityKindLabel', 'observabilityOutcomeLabel', 'observabilityReasonLabel', 'observabilityTriggerLabel', 'observabilityStateLabel', 'observabilityCapabilityLabel', 'observabilityAttemptStatusLabel']) {
    assert.ok(obs.includes(label), `必须使用 ${label}`);
  }
  // 空态与错误态。
  assert.ok((obs.match(/<Empty /g) || []).length >= 6, '每个视图都要有空态');
  assert.ok((obs.match(/type="error"/g) || []).length >= 4, '每个视图都要有错误态');
  assert.match(obs, /<Skeleton active/, '加载态用骨架屏');
  assert.match(obs, /JSON\.stringify\(item\.fields,null,2\)/, '事件流要能展开原始 fields');
  assert.match(obs, /重置今日预算/);
  assert.match(obs, /预算永远|业务请求不受影响/);
});

test('后端未就绪时用 ?mock=1 走夹具，生产路径仍请求真实接口', () => {
  const api = source('api.ts');
  assert.match(api, /observabilityMockEnabled/);
  assert.match(api, /get\('mock'\)==='1'/);
  assert.match(api, /if\(observabilityMockEnabled\(\)\)return observabilityMock\(path\) as T;\s*return api<T>\(path\);/);
  assert.match(api, /export type ObservabilitySummary=/);
  assert.match(api, /export type ObservabilityTrace=/);
  assert.match(api, /export type ObservabilityChannelTimeline=/);
  // 请求列表里给出决策链入口。
  const logs = page('Logs.tsx');
  assert.match(logs, /\/probe-flow\?tab=obs-events&trace=/);
  assert.match(logs, /查看决策链/);
});
