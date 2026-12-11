import test from 'node:test';
import assert from 'node:assert/strict';
import {pageSource} from './page-paths.mjs';
import {
  plainChannelReasonLabel,
  plainChannelState,
  plainDecisionLabel,
  plainFailureLabel,
  plainGateReasonLabel,
  plainKeyState,
  plainKindLabel,
  plainKindText,
  plainNextCheck,
  plainOutcomeLabel,
  plainProbeResultLabel,
  plainTierLabel,
  plainTriggerLabel,
} from '../src/runtime-plain.ts';

const page=pageSource;
const hasChinese=(value)=>/[\u4e00-\u9fa5]/.test(value);

// 通俗层存在的理由：普通运维只看「要不要人管、为什么、下一步做什么」。
test('Key 状态只有三种，且每种阻塞都落到「要不要人管」', () => {
  // 三种状态都真实存在：没阻塞 = 正常，额度/冷却类 = 等待中，停用/过期类 = 需要处理。
  const tones = new Set(['', 'budget_rate', 'disabled'].map(reason => plainKeyState({tokenId: 1, blockedBy: reason}).tone));
  assert.deepEqual([...tones].sort(), ['act', 'ok', 'wait']);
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

test('下次检查不显示几十年的倒计时', () => {
  const now = Date.parse('2026-12-06T02:40:00+08:00');
  assert.equal(plainNextCheck('2026-12-06T02:42:30+08:00', now), '2 分 30 秒后');
  assert.equal(plainNextCheck('2100-01-01T08:00:00+08:00', now), '不需要再检查');
  assert.equal(plainNextCheck('2100-01-01T08:00:00+08:00', now, 4), '已到时间');
  assert.equal(plainNextCheck('', now), '暂无计划');
});

test('检查与调度的枚举说法全部是中文，且不漏英文码', () => {
  for (const value of ['bootstrap', 'revalidation', 'discovery', 'recovery', 'manual', 'mystery']) {
    assert.ok(hasChinese(plainTierLabel(value)), value);
    assert.ok(!plainTierLabel(value).includes(value));
  }
  for (const value of ['passed', 'failed', 'retry', 'aborted', 'unsupported', 'mystery']) {
    assert.ok(hasChinese(plainProbeResultLabel(value)), value);
    assert.ok(!plainProbeResultLabel(value).includes(value));
  }
  // 「无失败」没有可说的原因，给破折号而不是造一句「没有失败」。
  for (const value of ['account', 'model', 'transport', 'none', 'mystery']) {
    const label = plainFailureLabel(value);
    if (value === 'none') assert.equal(label, '—');
    else assert.ok(hasChinese(label), value);
    assert.ok(!label.includes(value), value);
  }
  for (const value of ['reserved_catalog', 'reserved_probe', 'reserved_recovery', 'skipped', 'mystery']) {
    assert.ok(hasChinese(plainDecisionLabel(value)), value);
    assert.ok(!plainDecisionLabel(value).includes(value));
  }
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

test('运行页默认用通俗说法，调试细节由一个开关统一控制', () => {
  const runtime = page('Runtime.tsx');
  assert.match(runtime, /调试细节/);
  assert.match(runtime, /localStorage\.getItem\(DETAILS_KEY\)==='1'/);
  // 调试字段只在开关打开时出现在卡片上。
  assert.match(runtime, /const meta=details\?logMeta\(story\.entry\):\[\]/);
  assert.match(runtime, /plainKeyDiagnosis\(\{key:selected,lines\}\)/);
  assert.match(runtime, /plainKeyState\(key\)/);
  assert.match(runtime, /怎么读这页/);
  // 旧的三步说明与卡片墙都不再存在；页签只用来切换四个视图。
  assert.doesNotMatch(runtime, /三步读懂这页/);
  assert.match(runtime, /VIEWS\.map\(item=>\(\{key:item\.value,label:item\.label\}\)\)/);
});
