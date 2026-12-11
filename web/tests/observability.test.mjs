import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {pageSource, runtimeSources} from './page-paths.mjs';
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
  observabilityOutcomeText,
  observabilityPercent,
  observabilityReasonLabel,
  observabilityStateText,
  observabilityText,
  observabilityTriggerLabel,
  observabilityTriggerText,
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

test('事件流查询串只带已设置的条件', () => {
  const built = new URLSearchParams(observabilityEventsQuery({tokenId: 8, requestId: 'req_1', from: '2026-12-07T00:00:00Z', to: '2026-12-07T01:00:00Z', cursor: '981', limit: 200}));
  assert.equal(built.get('tokenId'), '8');
  assert.equal(built.get('requestId'), 'req_1');
  assert.equal(built.get('from'), '2026-12-07T00:00:00Z');
  assert.equal(built.get('to'), '2026-12-07T01:00:00Z');
  assert.equal(built.get('cursor'), '981');
  assert.equal(built.get('limit'), '200');
  assert.equal(observabilityEventsQuery({}), '');
});

test('运行页接上观测接口，并给每种视图加载、错误与空态', () => {
  const runtime = runtimeSources();
  for (const endpoint of ['/observability/events', '/observability/channels', '/observability/budget', '/observability/budget/reset', '/observability/requests/']) {
    assert.ok(runtime.includes(endpoint), `运行页必须调用 ${endpoint}`);
  }
  // 汇总接口只有 1h / 24h / 7d 三档，和页面选的范围对不上，顶部指标改用范围内的事件自己数。
  assert.ok(!runtime.includes('/observability/summary?window='), '运行页不再拉三档汇总');
  // 枚举一律走中文映射（请求步骤里的尝试状态与能力名在故事模型里）。
  const story = readFileSync(new URL('../src/runtime-story.ts', import.meta.url), 'utf8');
  for (const label of ['observabilityAttemptStatusLabel', 'observabilityCapabilityLabel']) {
    assert.ok(story.includes(label), `必须使用 ${label}`);
  }
  // 预算重置按 Key 生效，不是一刀切清空所有 Key。
  assert.match(runtime, /\/observability\/budget\/reset\?tokenId=/);
  assert.ok((runtime.match(/type="error"/g) || []).length >= 4, '共用数据、故事线、事件流、失败请求都要有错误态');
  assert.ok((runtime.match(/<Empty /g) || []).length >= 1, '日志为空时要有空态');
  assert.match(runtime, /<Skeleton active/, '加载态用骨架屏');
  assert.match(runtime, /JSON\.stringify\(value,null,2\)/, '展开行要能看原始数据');
});

test('观测接口只走真实请求，离线夹具不会再回来', () => {
  const api = source('api.ts');
  assert.doesNotMatch(api, /observabilityMock/, '夹具已删除，api.ts 不得再引用它');
  assert.doesNotMatch(api, /get\('mock'\)/, '?mock=1 这个后门不能再出现');
  assert.match(api, /export async function observability<T>\(path:string\):Promise<T> \{\s*return api<T>\(path\);/, '观测读必须直接落到真实接口');
  assert.match(api, /export type ObservabilitySummary=/);
  assert.match(api, /export type ObservabilityTrace=/);
  assert.match(api, /export type ObservabilityChannelTimeline=/);
  // 请求列表里给出选路过程入口：旧的 ?tab=obs-events&trace= 改成直接带请求号，运行页会打开请求可用性并弹出决策链。
  const logs = page('Logs.tsx');
  assert.match(logs, /\/runtime\?requestId=/);
  assert.match(logs, /查看决策链/);
  assert.match(runtimeSources(), /requestId&&!query\.tokenId\?'requests'/);
});
