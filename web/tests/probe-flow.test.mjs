import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {
  formatProbeCountdown,
  matrixTone,
  parseProbeFlowQuery,
  probeFlowLink,
  probeFlowText,
  probeFlowTimelineQuery,
  probeStatusText,
  probeTierText,
} from '../src/probeFlowText.ts';

const source = (name) => readFileSync(new URL(`../src/${name}`, import.meta.url), 'utf8');
const page = (name) => readFileSync(new URL(`../src/pages/${name}`, import.meta.url), 'utf8');

// docs/probe-flow-contract.md §6，逐字对照；任何一项漂移都会让界面出现英文或错误文案。
const contract = {
  passed: '通过',
  failed: '失败',
  retry: '待重试',
  aborted: '已中止',
  account: '账号受限',
  model: '模型不可用',
  transport: '网络异常',
  bootstrap: '首屏预热',
  revalidation: '定期复审',
  discovery: '新模型发现',
  recovery: '冷却复测',
  manual: '人工触发',
  not_due: '未到复审时间',
  queue_empty: '暂无待办',
  budget_discovery: '今日新模型探测额度已用尽',
  budget_rate: '同站点速率上限，已排队',
  gate_cooldown: '站点冷却中',
  backoff: '该账号退避中',
  first_pending: '首检队列有未完成项',
  upstream_status: '上游状态过期，请同步账号',
  billing: '计费证据失效，请核验计费',
  account_unavailable: '账号额度不足或被限流',
  disabled: '站点/账号/Key 已停用',
};

test('中文映射覆盖契约 §6 全部 key，且没有任何英文 key 裸露', () => {
  for (const [key, label] of Object.entries(contract)) {
    assert.equal(probeFlowText[key], label, `${key} 的文案必须与契约逐字一致`);
  }
  for (const [key, label] of Object.entries(probeFlowText)) {
    assert.match(label, /[\u4e00-\u9fa5]/, `${key} 必须映射为中文，实际为 ${label}`);
    assert.ok(!label.includes(key), `${key} 不得把英文 key 带入文案：${label}`);
    assert.doesNotMatch(label, /^[a-z][a-z0-9_]*$/i, `${key} 的文案不能是英文标识符`);
  }
  // 三个分类表合并后必须仍然是同一份文案，避免页面之间各说各话。
  for (const [key, label] of Object.entries(probeStatusText)) assert.equal(probeFlowText[key], label);
  for (const [key, label] of Object.entries(probeTierText)) assert.equal(probeFlowText[key], label);
});

test('tab 深链接参数解析正确，非法值回落到安全默认值', () => {
  const query = parseProbeFlowQuery('?tab=timeline&tokenId=7&model=gpt-5.6&status=failed&failureClass=account&siteId=3&accountId=4&from=2026-12-01T00:00:00%2B08:00&to=2026-12-06T02:40:00%2B08:00&limit=500');
  assert.equal(query.tab, 'timeline');
  assert.equal(query.tokenId, 7);
  assert.equal(query.accountId, 4);
  assert.equal(query.siteId, 3);
  assert.equal(query.model, 'gpt-5.6');
  assert.equal(query.status, 'failed');
  assert.equal(query.failureClass, 'account');
  assert.equal(query.from, '2026-12-01T00:00:00+08:00');
  assert.equal(query.to, '2026-12-06T02:40:00+08:00');
  assert.equal(query.limit, 500);

  const matrix = parseProbeFlowQuery('?tab=matrix&siteId=3');
  assert.equal(matrix.tab, 'matrix');
  assert.equal(matrix.siteId, 3);
  assert.equal(matrix.tokenId, undefined);

  const fallback = parseProbeFlowQuery('?tab=unknown&tokenId=abc&status=english_key&failureClass=mystery&from=not-a-date');
  assert.equal(fallback.tab, 'overview');
  assert.equal(fallback.tokenId, undefined);
  assert.equal(fallback.status, '');
  assert.equal(fallback.failureClass, '');
  assert.equal(fallback.from, '');
  assert.equal(parseProbeFlowQuery(new URLSearchParams('tab=timeline&model=x')).model, 'x');
});

test('timeline 与 export 共用同一组筛选参数，空条件不写入', () => {
  const query = parseProbeFlowQuery('?tab=timeline&siteId=3&accountId=4&tokenId=7&model=gpt-5.6&status=failed&failureClass=account&from=2026-12-01T00:00:00%2B08:00&to=2026-12-06T02:40:00%2B08:00&limit=500');
  const built = new URLSearchParams(probeFlowTimelineQuery(query));
  for (const [key, value] of Object.entries({siteId: '3', accountId: '4', tokenId: '7', model: 'gpt-5.6', status: 'failed', failureClass: 'account', from: '2026-12-01T00:00:00+08:00', to: '2026-12-06T02:40:00+08:00', limit: '500'})) {
    assert.equal(built.get(key), value, key);
  }
  assert.equal(built.get('tab'), null, 'tab 是页面状态，不进入接口参数');
  assert.equal(probeFlowTimelineQuery(parseProbeFlowQuery('?tab=timeline')), '');
});

test('反向入口链接生成正确，且包含契约要求的 tab/tokenId/model/status', () => {
  const overview = probeFlowLink({tab: 'overview', tokenId: 7});
  assert.match(overview, /^\/probe-flow\?/);
  const overviewParams = new URLSearchParams(overview.split('?')[1]);
  assert.equal(overviewParams.get('tab'), 'overview');
  assert.equal(overviewParams.get('tokenId'), '7');

  const timeline = probeFlowLink({tab: 'timeline', tokenId: 7, model: 'gpt-5.6'});
  const timelineParams = new URLSearchParams(timeline.split('?')[1]);
  assert.equal(timelineParams.get('tab'), 'timeline');
  assert.equal(timelineParams.get('tokenId'), '7');
  assert.equal(timelineParams.get('model'), 'gpt-5.6');

  const failed = probeFlowLink({tab: 'timeline', tokenId: 7, model: 'gpt-5.6', status: 'failed'});
  assert.equal(new URLSearchParams(failed.split('?')[1]).get('status'), 'failed');
});

test('矩阵格子颜色类名符合四种状态，并额外覆盖人工触发', () => {
  const cases = [
    ['ready', '', 'probe-cell-ok', '通过', 'green'],
    ['blocked', 'account', 'probe-cell-account', '账号受限', 'gold'],
    ['blocked', 'model', 'probe-cell-model', '模型不可用', 'red'],
    ['probe_required', '', 'probe-cell-pending', '待验证', 'default'],
    ['manual', '', 'probe-cell-manual', '人工触发中', 'blue'],
  ];
  for (const [state, failureClass, className, label, color] of cases) {
    const tone = matrixTone(state, failureClass);
    assert.equal(tone.className, className, `${state}/${failureClass}`);
    assert.equal(tone.label, label);
    assert.equal(tone.color, color);
  }
  assert.equal(matrixTone('blocked', 'transport').className, 'probe-cell-transport');
  assert.equal(matrixTone('blocked', '').className, 'probe-cell-blocked');
  assert.equal(matrixTone(undefined, undefined).className, 'probe-cell-pending', '未知状态必须回落到待验证');
});

test('总览倒计时用中文表达，且不会出现负时间', () => {
  const now = Date.parse('2026-12-06T02:40:00+08:00');
  assert.equal(formatProbeCountdown('2026-12-06T02:40:30+08:00', now), '30 秒后');
  assert.equal(formatProbeCountdown('2026-12-06T02:42:30+08:00', now), '2 分 30 秒后');
  assert.equal(formatProbeCountdown('2026-12-06T05:40:00+08:00', now), '3 小时 0 分后');
  assert.equal(formatProbeCountdown('2026-12-08T04:40:00+08:00', now), '2 天 2 小时后');
  assert.equal(formatProbeCountdown('2026-12-06T02:39:00+08:00', now), '已到时间');
  assert.equal(formatProbeCountdown('', now), '—');
  assert.equal(formatProbeCountdown('not-a-date', now), '时间待确认');
});

test('菜单、路由、三 Tab 与导出按钮都已接上', () => {
  const app = source('App.tsx');
  const routing = app.indexOf("{key:'/routing'");
  const probeFlow = app.indexOf("{key:'/probe-flow'");
  assert.ok(routing > 0 && probeFlow > routing, '「探测流程」必须排在「模型池与路由」之后');
  assert.match(app, /<PageRoute path="\/probe-flow" element=\{<ProbeFlow\/>\}\/>/);
  assert.match(app, /RadarChartOutlined/);

  const flow = page('ProbeFlow.tsx');
  for (const endpoint of ['/probe-flow/overview', '/probe-flow/matrix', '/probe-flow/timeline', '/probe-flow/export', '/probe-flow/events/']) {
    assert.ok(flow.includes(endpoint), `ProbeFlow 必须调用 ${endpoint}`);
  }
  assert.match(flow, /probeFlowTabs/);
  assert.match(flow, /parseProbeFlowQuery/);
  assert.match(flow, /apiBlob/);
  assert.match(flow, /状态机说明/);
  assert.match(flow, /该筛选条件下暂无记录/);
});

test('三个反向入口都指向探测流程的深链接', () => {
  const pool = page('ModelPool.tsx');
  assert.match(pool, /probeFlowLink\(\{tab:'overview',tokenId\}\)/);
  assert.match(pool, /查看探测流程/);

  const card = page('ModelPoolCard.tsx');
  assert.match(card, /探测记录/);
  assert.match(card, /为什么不可用/);
  assert.match(card, /status:'failed'/);
  assert.match(card, /probeFlowLink\(\{tab:'timeline',tokenId:source\.tokenId,model:model\.name\}\)/);

  const routing = page('Routing.tsx');
  assert.match(routing, /查看探测/);
  assert.match(routing, /probeFlowLink\(\{tab:'timeline',model:route\.name\}\)/);
});
