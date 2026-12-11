import test from 'node:test';
import assert from 'node:assert/strict';
import {pageSource} from './page-paths.mjs';
import {
  plainBudgetSentence,
  plainChannelReasonLabel,
  plainChannelState,
  plainDecisionLabel,
  plainEventSentence,
  plainFailureLabel,
  plainGateReasonLabel,
  plainKeyState,
  plainKindLabel,
  plainKindText,
  plainNextCheck,
  plainOutcomeColor,
  plainOutcomeLabel,
  plainOverviewSummary,
  plainProbeResultLabel,
  plainTierLabel,
  plainTimelineSentence,
  plainToneText,
  plainTriggerLabel,
} from '../src/runtime-plain.ts';

const page=pageSource;
const hasChinese=(value)=>/[\u4e00-\u9fa5]/.test(value);

// 通俗层存在的理由：普通运维只看「要不要人管、为什么、下一步做什么」。
test('Key 状态只有三种，且每种阻塞都落到「要不要人管」', () => {
  assert.deepEqual(Object.keys(plainToneText).sort(), ['act', 'ok', 'wait']);
  // 没有阻塞：有待办叫排队检查，没有待办叫运行正常，都不需要人管。
  assert.deepEqual(plainKeyState({tokenId: 1, blockedBy: '', queueLen: 0}).tone, 'ok');
  assert.equal(plainKeyState({tokenId: 1, blockedBy: 'not_due', queueLen: 0}).title, '运行正常');
  const queued = plainKeyState({tokenId: 1, blockedBy: 'queue_empty', queueLen: 3, overdueCount: 2});
  assert.equal(queued.tone, 'ok');
  assert.match(queued.title, /3 个模型/);
  assert.match(queued.reason, /2 个已经过了计划时间/);
  // 需要处理：都要给「去处理」的深链，否则普通运维不知道下一步点哪里。
  for (const reason of ['disabled', 'pool_disabled', 'probe_disabled', 'upstream_status', 'billing', 'account_unavailable']) {
    const state = plainKeyState({tokenId: 7, siteId: 3, blockedBy: reason});
    assert.equal(state.tone, 'act', reason);
    assert.equal(state.title, '需要处理', reason);
    assert.ok(state.actionTo, `${reason} 必须给去处理的链接`);
    assert.ok(hasChinese(state.reason) && hasChinese(state.action), reason);
  }
  // 等待中：一律写明「不用处理」，避免被当成故障。
  for (const reason of ['budget_rate', 'budget_discovery', 'gate_cooldown', 'backoff', 'first_pending', 'upstream_recovery_pending']) {
    const state = plainKeyState({tokenId: 7, siteId: 3, blockedBy: reason});
    assert.equal(state.tone, 'wait', reason);
    assert.match(state.action, /^不用处理/, reason);
    assert.equal(state.actionTo, undefined, `${reason} 不该给去处理的链接`);
  }
  // 未知原因：不能把英文码端到界面上。
  const unknown = plainKeyState({tokenId: 7, blockedBy: 'mystery_code'});
  assert.equal(unknown.tone, 'wait');
  assert.ok(!unknown.reason.includes('mystery_code'));
  assert.match(unknown.reason, /原因/);
  // 深链指向这把 Key 的维护面板 / 所属站点。
  assert.equal(plainKeyState({tokenId: 7, siteId: 3, blockedBy: 'pool_disabled'}).actionTo, '/upstream?siteId=3&segment=keys&modelKey=7&keyTab=pool');
  assert.equal(plainKeyState({tokenId: 7, siteId: 3, blockedBy: 'disabled'}).actionTo, '/upstream?siteId=3&segment=accounts');
});

test('顶部结论先说要不要人管，再列要处理的 Key', () => {
  const keys = [
    {tokenId: 1, blockedBy: ''},
    {tokenId: 2, blockedBy: 'budget_rate'},
    {tokenId: 3, blockedBy: 'probe_disabled'},
  ];
  const mixed = plainOverviewSummary(keys);
  assert.equal(mixed.tone, 'act');
  assert.equal(mixed.headline, '有 1 把 Key 需要你处理');
  assert.deepEqual(mixed.act.map(key => key.tokenId), [3]);
  assert.equal(mixed.wait, 1);
  assert.equal(mixed.ok, 1);

  const waiting = plainOverviewSummary([{tokenId: 1, blockedBy: 'backoff'}]);
  assert.equal(waiting.tone, 'wait');
  assert.match(waiting.headline, /自动继续/);
  assert.match(waiting.detail, /都不用处理/);

  const fine = plainOverviewSummary([{tokenId: 1, blockedBy: ''}, {tokenId: 2, blockedBy: 'queue_empty', queueLen: 4}]);
  assert.equal(fine.tone, 'ok');
  assert.equal(fine.headline, '全部 2 把 Key 运行正常');

  const empty = plainOverviewSummary([]);
  assert.equal(empty.tone, 'wait');
  assert.match(empty.headline, /还没有/);
});

test('下次检查不显示几十年的倒计时', () => {
  const now = Date.parse('2026-12-06T02:40:00+08:00');
  assert.equal(plainNextCheck('2026-12-06T02:42:30+08:00', now), '2 分 30 秒后');
  assert.equal(plainNextCheck('2100-01-01T08:00:00+08:00', now), '不需要再检查');
  assert.equal(plainNextCheck('2100-01-01T08:00:00+08:00', now, 4), '已到时间');
  assert.equal(plainNextCheck('', now), '暂无计划');
});

test('检查记录读成一句话，调度记录只在技术细节里出现', () => {
  assert.equal(plainTimelineSentence({kind: 'event', model: 'gpt-5.6', status: 'passed'}), '检查「gpt-5.6」检查通过');
  assert.equal(plainTimelineSentence({kind: 'event', model: 'gpt-5.6', status: 'failed', errorCode: 'upstream_auth_rejected'}), '检查「gpt-5.6」检查失败：上游拒绝该凭证');
  assert.equal(plainTimelineSentence({kind: 'event', status: 'retry', errorCode: 'brand_new_code'}, () => '网关：brand_new_code'), '检查「未知模型」暂时失败，稍后重试：网关：brand_new_code');
  assert.equal(plainTimelineSentence({kind: 'decision', decision: 'skipped', reason: 'budget_rate', reasonText: '同站点速率上限，已排队'}), '系统调度 · 这一轮没有安排检查：同站点速率上限，已排队');
  // 枚举说法全部是中文。
  for (const value of ['bootstrap', 'revalidation', 'discovery', 'recovery', 'manual', 'mystery']) {
    assert.ok(hasChinese(plainTierLabel(value)), value);
    assert.ok(!plainTierLabel(value).includes(value));
  }
  for (const value of ['passed', 'failed', 'retry', 'aborted', 'mystery']) assert.ok(hasChinese(plainProbeResultLabel(value)), value);
  // 「无失败」没有可说的原因，给破折号而不是造一句「没有失败」。
  for (const value of ['account', 'model', 'transport', 'none', 'mystery']) {
    const label = plainFailureLabel(value);
    if (value === 'none') assert.equal(label, '—');
    else assert.ok(hasChinese(label), value);
    assert.ok(!label.includes(value), value);
  }
  for (const value of ['reserved_catalog', 'reserved_probe', 'reserved_recovery', 'skipped', 'mystery']) assert.ok(hasChinese(plainDecisionLabel(value)), value);
});

test('运行记录、线路状态与选路原因都有通俗说法，且不漏英文码', () => {
  for (const [key, label] of Object.entries(plainKindText)) {
    assert.ok(hasChinese(label), key);
    assert.ok(!label.includes(key), key);
  }
  assert.equal(plainKindLabel('brand.new_kind'), '其他记录');
  // 同一个 outcome 在不同事件里含义不同。
  assert.equal(plainOutcomeLabel('probe.result', 'failed'), '未通过');
  assert.equal(plainOutcomeLabel('channel.state', 'failed'), '故障');
  assert.equal(plainOutcomeLabel('gate.decision', 'no_candidate'), '没有可用线路');
  assert.equal(plainOutcomeLabel('degrade.retry', 'failed'), '重试失败');
  assert.equal(plainOutcomeLabel('probe.result', 'mystery'), '结果待确认');
  assert.equal(plainOutcomeLabel('probe.result', ''), '—');
  assert.equal(plainOutcomeColor('gate.decision', 'chosen'), 'green');
  assert.equal(plainOutcomeColor('gate.decision', 'no_candidate'), 'red');
  assert.equal(plainOutcomeColor('probe.result', 'degraded'), 'orange');
  assert.equal(plainEventSentence({kind: 'gate.decision', outcome: 'no_candidate', reason: 'cooldown_active'}), '请求选线路：没有可用线路（暂停中）');
  assert.equal(plainEventSentence({kind: 'channel.state', outcome: 'failed', reason: 'rate_limited'}), '线路状态变化：故障（上游限流）');
  assert.equal(plainEventSentence({kind: 'probe.result', outcome: 'failed', reason: 'upstream_auth_rejected'}, () => '上游拒绝该凭证'), '检查结果：未通过（上游拒绝该凭证）');

  assert.deepEqual(plainChannelState('healthy'), {tone: 'ok', label: '正常', detail: '最近使用正常'});
  assert.equal(plainChannelState('degraded').tone, 'wait');
  assert.equal(plainChannelState('failed').tone, 'act');
  assert.equal(plainChannelState('paused').tone, 'wait');
  assert.equal(plainChannelState('mystery').label, '状态待确认');
  for (const value of ['probe_failed', 'auth_rejected', 'rate_limited', 'server_error', 'timeout', 'recovered_probe', 'recovered_traffic', 'manual', 'mystery']) {
    assert.ok(hasChinese(plainChannelReasonLabel(value)), value);
    assert.ok(!plainChannelReasonLabel(value).includes(value), value);
  }
  for (const value of ['eligible', 'unknown_allowed', 'degraded', 'cooldown_active', 'evidence_failed', 'no_model', 'key_not_allowed', 'budget_paused', 'route_disabled', 'all_cooling_fallback', 'mystery']) {
    assert.ok(hasChinese(plainGateReasonLabel(value)), value);
    assert.ok(!plainGateReasonLabel(value).includes(value), value);
  }
  for (const value of ['first_use', 'cold_warm', 'recovery', 'discovery', 'revalidation', 'manual', 'mystery']) {
    assert.ok(hasChinese(plainTriggerLabel(value)), value);
    assert.ok(!plainTriggerLabel(value).includes(value), value);
  }
});

test('额度用一句话说清楚：还剩多少、用完会怎样', () => {
  assert.equal(plainBudgetSentence(3, 12), '今天还能检查 9 次（已用 3 / 12）');
  assert.match(plainBudgetSentence(12, 12), /已用完/);
  assert.match(plainBudgetSentence(12, 12), /不影响正常转发/);
  assert.equal(plainBudgetSentence(0, 0), '今天没有检查额度');
});

test('页面默认走通俗模式，技术细节由一个开关统一控制', () => {
  const flow = page('ProbeFlow.tsx');
  const obs = page('Observability.tsx');
  // 开关：默认关，偏好记在 localStorage，整页共享。
  assert.match(flow, /技术细节/);
  assert.match(flow, /localStorage\.getItem\(DETAILS_KEY\)==='1'/);
  assert.match(flow, /<DetailsContext\.Provider value=\{details\}>/);
  // 顶部结论与通俗三步说明。
  assert.match(flow, /<RuntimeSummary /);
  assert.match(flow, /怎么读这页/);
  assert.match(flow, /三步读懂这页/);
  // 检查记录：不通俗时只看真实检查，不展示调度决策与 HTTP / 耗时列。
  assert.match(flow, /const shownKind:ProbeTimelineKind=details\?kind:'event'/);
  assert.match(flow, /columns=\{details\?technicalColumns:plainColumns\}/);
  assert.match(flow, /plainProbeResultLabel\(item\.status\)/);
  // 技术细节不能被删掉：打开后仍然是原来的调度口径。
  assert.match(flow, /probeStateHeadline\(data\)/);
  assert.match(flow, /probeErrorLabel\(event\.errorCode,reasonText\)/);
  assert.match(flow, /原始详情/);
  // 观测四个页签都拿到同一个开关。
  assert.match(obs, /export type TabProps=\{[^}]*details:boolean/);
  assert.match(obs, /details\?technicalColumns:plainColumns/);
  assert.match(obs, /details\?technicalCards:plainCards/);
  assert.match(obs, /plainEventSentence\(item,reasonText\)/);
  assert.match(obs, /plainChannelState\(state\)/);
  assert.match(obs, /plainBudgetSentence\(item\.used,item\.limit\)/);
  // 通俗模式下不展开原始 JSON。
  assert.match(obs, /expandable=\{details\?\{rowExpandable/);
});
