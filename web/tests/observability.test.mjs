import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {pageSource} from './page-paths.mjs';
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
  observabilityStateText,
  observabilityText,
  observabilityTriggerLabel,
  observabilityTriggerText,
  observabilityWindowLabel,
  parseProbeFlowQuery,
  probeFlowTabs,
} from '../src/probeFlowText.ts';

const page=pageSource;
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
  // 渠道状态的颜色现在由统一状态层给（status.ts 的 observabilityStatus），
  // 这里只保留 outcome 颜色的契约，避免同一件事有两份断言。
  assert.equal(observabilityOutcomeColor('gate.decision', 'chosen'), 'green');
  assert.equal(observabilityOutcomeColor('gate.decision', 'degraded_fallback'), 'orange');
  assert.equal(observabilityOutcomeColor('gate.decision', 'no_candidate'), 'red');
  assert.equal(observabilityOutcomeColor('degrade.retry', 'failed'), 'red');
  assert.equal(observabilityOutcomeColor('probe.result', 'degraded'), 'orange');
});

test('观测页签可深链接，非法值回落到安全默认值', () => {
  // 矩阵页签已经收敛到分发页（/routing），探测页不再有第二份矩阵：?tab=matrix 回落 overview。
  assert.deepEqual(probeFlowTabs.map(tab => tab.key), ['overview', 'timeline', 'obs-overview', 'obs-events', 'obs-channels', 'obs-budget']);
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
  assert.ok((obs.match(/refetchInterval:refreshEvery\.runtime/g) || []).length >= 3, '总览、事件流、渠道、预算共用同一节拍');
  // 枚举一律走中文映射；渠道状态走统一状态层，不再各页自造说法。
  for (const label of ['observabilityKindLabel', 'observabilityOutcomeLabel', 'observabilityReasonLabel', 'observabilityTriggerLabel', 'observabilityCapabilityLabel', 'observabilityAttemptStatusLabel']) {
    assert.ok(obs.includes(label), `必须使用 ${label}`);
  }
  assert.match(obs, /observabilityStatus/, '渠道状态必须走统一状态层');
  assert.doesNotMatch(obs, /observabilityStateLabel|observabilityStateColor/, '渠道状态不再有第二套文案/配色');
  // 空态与错误态。
  assert.ok((obs.match(/<Empty /g) || []).length >= 6, '每个视图都要有空态');
  assert.ok((obs.match(/type="error"/g) || []).length >= 4, '每个视图都要有错误态');
  assert.match(obs, /<Skeleton active/, '加载态用骨架屏');
  assert.match(obs, /JSON\.stringify\(item\.fields,null,2\)/, '事件流要能展开原始 fields');
  assert.match(obs, /重置今日预算/);
  assert.match(obs, /预算永远|业务请求不受影响/);
});

test('线路状态默认只看可用线路，「全部」可深链接', () => {
  // 普通运维打开这一页先看到「现在能用的有哪些」；故障与状态不明的线路在「全部」里。
  assert.equal(parseProbeFlowQuery('?tab=obs-channels').channelView, 'usable');
  assert.equal(parseProbeFlowQuery('?tab=obs-channels&channelView=all').channelView, 'all');
  assert.equal(parseProbeFlowQuery('?tab=obs-channels&channelView=mystery').channelView, 'usable', '非法值回落到默认视图');
  const obs = page('Observability.tsx');
  assert.match(obs, /const view=query\.channelView==='all'\?'all':'usable'/);
  assert.match(obs, /plainChannelState\(item\.state\)\.tone==='ok'/);
  assert.match(obs, /dataSource=\{rows\}/);
  assert.match(obs, /label:`可用 \$\{usable\.length\}`/);
  assert.match(obs, /label:`全部 \$\{all\.length\}`/);
  // 「故障线路」卡片点进来必须落在「全部」，否则点完看不到故障线路。
  assert.equal((obs.match(/channelView:'all'\},'obs-channels'/g) || []).length, 2);
});

test('观测接口只走真实请求，离线夹具不会再回来', () => {
  const api = source('api.ts');
  assert.doesNotMatch(api, /observabilityMock/, '夹具已删除，api.ts 不得再引用它');
  assert.doesNotMatch(api, /get\('mock'\)/, '?mock=1 这个后门不能再出现');
  assert.match(api, /export async function observability<T>\(path:string\):Promise<T> \{\s*return api<T>\(path\);/, '观测读必须直接落到真实接口');
  assert.match(api, /export type ObservabilitySummary=/);
  assert.match(api, /export type ObservabilityTrace=/);
  assert.match(api, /export type ObservabilityChannelTimeline=/);
  // 请求列表里给出决策链入口：探测与观测现在是 /runtime，旧 /probe-flow 只做重定向。
  const logs = page('Logs.tsx');
  assert.match(logs, /\/runtime\?tab=obs-events&trace=/);
  assert.match(logs, /查看决策链/);
});
