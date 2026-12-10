import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {
  firstBlockedProbe,
  formatProbeCountdown,
  observabilityTabs,
  parseProbeFlowQuery,
  probeBlockedAdvice,
  probeErrorLabel,
  probeFlowGroupOf,
  probeFlowGroups,
  probeFlowLink,
  probeFlowTabHints,
  probeFlowTabs,
  probeFlowText,
  probeFlowTimelineQuery,
  probeNextAction,
  probeRunState,
  probeStateHeadline,
  probeStateLabel,
  probeStateText,
  probeStatusText,
  probeTierText,
  probeTimelineCounts,
  probeTimelineKindOf,
} from '../src/probeFlowText.ts';

import {poolState} from '../src/pool-status.ts';
import {reasonText} from '../src/api.ts';
import {pageSource} from './page-paths.mjs';

const source = (name) => readFileSync(new URL(`../src/${name}`, import.meta.url), 'utf8');
const page=pageSource;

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

  // 模型状态矩阵已迁到分发页：旧深链接 ?tab=matrix 必须回落到 overview，
  // 其余筛选参数照旧保留，不能因为一个过期页签就白屏或把条件丢掉。
  const legacy = parseProbeFlowQuery('?tab=matrix&siteId=3');
  assert.equal(legacy.tab, 'overview');
  assert.equal(legacy.siteId, 3);
  assert.equal(legacy.tokenId, undefined);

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
  // 基路径是 /runtime：/probe-flow 只保留 302 重定向，新链接必须直达新路径。
  assert.match(overview, /^\/runtime\?/);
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

test('探测页不再画第二份矩阵，只把用户引到分发页', () => {
  const flow = page('ProbeFlow.tsx');
  // docs/console-ia.md §3「同一矩阵只画一次」：模型 × Key 的可达性矩阵只在分发页维护。
  // 注释里保留删除说明是允许的，所以这里只查代码形态（定义与调用）。
  for (const gone of [/function MatrixTab\(/, /function ModelKeyCards\(/, /function MatrixCellDrawer\(/, /matrixTone\(/, /matrixToneList/, /probeCellStatus/, /probeCellToneKeys/, /probe-matrix/, /probe-cell-/, /probeFlowMatrix/]) {
    assert.doesNotMatch(flow, gone, `探测页不得再出现 ${gone}`);
  }
  // Key 卡片上的入口改成指向分发页，文案与 title 说明为什么过去。
  assert.match(flow, /<Link to="\/routing"/);
  assert.match(flow, /去分发页看模型状态/);
  assert.match(flow, /title="模型 × Key 的可达性矩阵只在分发页维护，这里不重复"/);
  assert.doesNotMatch(flow, /probeFlowLink\(\{tab:'matrix'/, '不得再链接到已删除的 matrix 页签');
  // 「已跳过」压暗样式属于时间线，不能被一起删掉。
  assert.match(flow, /pf-row-muted/);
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

test('菜单、路由、页签与导出按钮都已接上', () => {
  const app = source('App.tsx');
  // 菜单顺序：/ → /upstream → /routing → /traffic → /runtime → /settings。
  const routing = app.indexOf("{key:'/routing'");
  const traffic = app.indexOf("{key:'/traffic'");
  const runtime = app.indexOf("{key:'/runtime'");
  assert.ok(routing > 0 && traffic > routing && runtime > traffic, '「探测与观测」必须排在「模型池与路由」「流量与金额」之后');
  assert.match(app, /<PageRoute path="\/runtime" element=\{<ProbeFlow\/>\}\/>/);
  // 旧路径只保留重定向，不能再注册第二份页面。
  assert.match(app, /<PageRoute path="\/probe-flow" element=\{<Legacy to="\/runtime"\/>\}\/>/);
  assert.match(app, /RadarChartOutlined/);

  const flow = page('ProbeFlow.tsx');
  for (const endpoint of ['/probe-flow/overview', '/probe-flow/timeline', '/probe-flow/export', '/probe-flow/events/']) {
    assert.ok(flow.includes(endpoint), `ProbeFlow 必须调用 ${endpoint}`);
  }
  // 矩阵接口只属于分发页，探测页不得再拉 /probe-flow/matrix。
  assert.ok(!flow.includes('/probe-flow/matrix'), '探测页不得再调用矩阵接口');
  assert.match(flow, /probeFlowTabs/);
  assert.match(flow, /parseProbeFlowQuery/);
  assert.match(flow, /apiBlob/);
  assert.match(flow, /状态机说明/);
  assert.match(flow, /该筛选条件下暂无记录/);
});

test('执行页签只在激活时轮询，事件详情用探测状态与中文错误码', () => {
  const flow = page('ProbeFlow.tsx');
  // 缺 destroyOnHidden 时切过三个 Tab 会同时保留三条 15 秒轮询，一起打单连接
  // SQLite；enabled 再由 activeKey 控制，保证只有当前 Tab 在请求。
  assert.match(flow, /<Tabs[^>]*destroyOnHidden/);
  assert.match(flow, /activeKey=\{query\.tab\}/);
  const enabled = flow.match(/enabled:active/g) || [];
  assert.ok(enabled.length >= 3, `三个 Tab 都要用 active 控制轮询，实际 ${enabled.length}`);
  assert.match(flow, /probeStateLabel\(event\.stateBefore\)/);
  assert.match(flow, /probeErrorLabel\(event\.errorCode,reasonText\)/);
  assert.doesNotMatch(flow, /详见原始详情/);
  // 后端把 errorCode 也放进 detail，前端才能同时显示中文码和原始 JSON。
  const backend = readFileSync(new URL('../../internal/httpapi/probeflow.go', import.meta.url), 'utf8');
  assert.match(backend, /probeFlowDetailWithCode/);
  assert.match(backend, /document\["errorCode"\] = code/);
});

test('三个反向入口都指向探测流程的深链接', () => {
  const pool = page('ModelPool.tsx');
  assert.match(pool, /probeFlowLink\(\{tab:'overview',tokenId\}\)/);
  assert.match(pool, /查看探测流程/);
  // 关闭真实探测时重置只会清空证据，按钮必须禁用。
  assert.match(pool, /!cfg\.autoProbe\?'真实探测未开启'/);

  const card = page('ModelPoolDetail.tsx');
  assert.match(card, /探测记录/);
  assert.match(card, /为什么不可用/);
  // 「为什么不可用」不再写死 holders[0]+status=failed：入口必须由真正受阻的
  // 来源与协议生成，只有 probe_failed 才附带 status=failed。
  assert.match(card, /firstBlockedProbe\(holders\)/);
  // 只有 probe_failed 才带 model：其它阻塞没有模型事件，带上会把 decisions 过滤掉。
  assert.match(card, /model:\s*blocked\.status === 'failed'\s*\?\s*model\.name\s*:\s*undefined/);
  assert.match(card, /blockedLink &&/);
  assert.doesNotMatch(card, /holders\[0\]\?\.tokenId;[\s\S]{0,160}status:'failed'/);
  assert.match(card, /probeFlowLink\(\{\s*tab:\s*'timeline',\s*tokenId:\s*source\.tokenId,\s*model:\s*model\.name\s*\}\)/);

  const routing = page('Routing.tsx');
  assert.match(routing, /查看探测/);
  assert.match(routing, /probeFlowLink\(\{tab:'timeline',model:route\.name\}\)/);
});

test('探测状态使用独立字典，不再回落成路由状态的「未验证」', () => {
  // 事件里的 stateBefore/stateAfter 是探测状态（pending/passed/failed/retry），
  // 用 poolState() 渲染会让每条事件都显示「未验证（状态待确认）」。
  const expected = {pending: '待探测', passed: '通过', failed: '失败', retry: '待重试', aborted: '已中止'};
  for (const [code, label] of Object.entries(expected)) {
    assert.equal(probeStateText[code], label, code);
    assert.equal(probeStateLabel(code), label, code);
    assert.notEqual(probeStateLabel(code), poolState('probe_required').label, `${code} 不能退回路由状态文案`);
  }
  // 未知码必须是中文兜底，而不是英文标识符或 probe_required 的文案。
  assert.equal(probeStateLabel('mystery_state'), '状态待确认');
  assert.notEqual(probeStateLabel('mystery_state'), poolState('probe_required').label);
  assert.equal(probeStateLabel(''), '—');
});

test('错误码直接显示中文，未知码也有中文兜底', () => {
  assert.equal(probeErrorLabel('upstream_request_rejected'), '上游拒绝该模型请求');
  assert.equal(probeErrorLabel('upstream_auth_rejected'), '上游拒绝该凭证');
  // 本地字典优先；本地没有时用调用方传入的 reasonText。
  assert.equal(probeErrorLabel('upstream_request_rejected', () => '外部翻译'), '上游拒绝该模型请求');
  assert.equal(probeErrorLabel('gateway_only_code', code => `网关：${code}`), '网关：gateway_only_code');
  // 两边都认不出的码也不能把英文标识符直接铺到界面上。
  const unknown = probeErrorLabel('brand_new_code', code => code);
  assert.match(unknown, /[\u4e00-\u9fa5]/, unknown);
  assert.ok(unknown.includes('brand_new_code'));
  assert.equal(probeErrorLabel(''), '—');
  // 后端新增的运行时阻塞码必须有中文，否则模型卡与时间线会露出英文标识符。
  assert.equal(reasonText('billing_required'), '计费证据失效，请核验计费');
  assert.equal(probeErrorLabel('billing_required'), '计费证据失效，请核验计费');
  for (const code of ['upstream_request_rejected', 'upstream_error_envelope', 'upstream_invalid_envelope', 'upstream_body_incomplete']) {
    assert.match(probeErrorLabel(code), /[\u4e00-\u9fa5]/, code);
    assert.notEqual(probeErrorLabel(code), `未知错误（${code}）`, `${code} 必须已补全`);
  }
  // relay / 探测层实际会写出的码：本地词典与 api.ts 的 reasonLabels 都要给中文，
  // 否则时间线、事件详情与模型池卡片只能显示英文标识符。
  const relayCodes = {
    upstream_invalid_json: '上游响应不是合法 JSON',
    upstream_invalid_tool_arguments: '上游工具调用参数无法解析',
    upstream_response_failed: '上游响应失败',
    upstream_not_sse: '上游未按 SSE 流式返回',
    upstream_stream_line_too_large: '上游流式单行超出长度上限',
    probe_response_context_expired: '探测上下文已过期，将重试',
    endpoint_changed: '端点已变更，需重新探测',
  };
  for (const [code, label] of Object.entries(relayCodes)) {
    assert.equal(probeErrorLabel(code), label, code);
    assert.equal(reasonText(code), label, `${code} 也必须进 api.ts 的 reasonLabels`);
    assert.notEqual(probeErrorLabel(code), `未知错误（${code}）`, `${code} 必须已补全`);
  }
  // 后端两种输入都要兼容：可能给英文码，也可能已经给中文文案。中文输入必须原样
  // 展示，不能再被包成「未知错误（计费证据失效，请核验计费）」。
  assert.equal(probeErrorLabel('计费证据失效，请核验计费'), '计费证据失效，请核验计费');
  assert.equal(probeErrorLabel('上游响应失败'), '上游响应失败');
  assert.equal(probeErrorLabel('计费证据失效，请核验计费', code => code), '计费证据失效，请核验计费');
});

test('403 属于模型/权限受限，不再写在「账号受限」下', () => {
  const flow = page('ProbeFlow.tsx');
  // 后端口径见 persistence.ClassifyProbeFailure：401/402/429 → account，403 → model。
  const account = flow.match(/\{key:'account',label:'账号受限',children:'([^']*)'\}/);
  const model = flow.match(/\{key:'model',label:'模型不可用',children:'([^']*)'\}/);
  assert.ok(account && model, '状态机说明必须仍然给出失败三分类');
  assert.doesNotMatch(account[1], /403/, `403 不能写在账号受限下：${account[1]}`);
  assert.match(model[1], /403/, `403 必须归到模型不可用：${model[1]}`);
  for (const status of ['401', '402', '429']) assert.match(account[1], new RegExp(status), `账号受限必须保留 ${status}：${account[1]}`);
});

test('「为什么不可用」按真实受阻项生成', () => {
  const ready = {protocol: 'chat', routeState: 'ready'};
  const sources = [
    {tokenId: 7, protocols: [ready]},
    {tokenId: 9, protocols: [ready, {protocol: 'messages', routeState: 'upstream_cooldown'}]},
  ];
  // 第一把 Key 正常，入口必须落到第二把 Key 的受阻协议上。
  assert.deepEqual(firstBlockedProbe(sources), {tokenId: 9, protocol: 'messages', state: 'upstream_cooldown', status: undefined});
  // 计费/冷却类阻塞没有 failed 事件，不能强行带 status=failed。
  assert.equal(firstBlockedProbe([{tokenId: 9, protocols: [{protocol: 'chat', routeState: 'upstream_balance_exhausted'}]}]).status, undefined);
  // 探测失败才带 status=failed。
  assert.equal(firstBlockedProbe([{tokenId: 11, protocols: [{protocol: 'chat', routeState: 'probe_failed'}]}]).status, 'failed');
  // 没有受阻项时返回 undefined，页面据此不渲染入口。
  assert.equal(firstBlockedProbe([{tokenId: 7, protocols: [ready]}]), undefined);
  assert.equal(firstBlockedProbe([]), undefined);
});

test('Key 卡片按「要不要人管」分类，正常空闲不再算阻塞', () => {
  assert.equal(probeRunState('disabled', 4), 'stopped');
  assert.equal(probeRunState('pool_disabled', 0), 'stopped');
  assert.equal(probeRunState('probe_disabled', 0), 'stopped');
  assert.equal(probeRunState('budget_rate', 3), 'waiting');
  assert.equal(probeRunState('backoff', 0), 'waiting');
  assert.equal(probeRunState('mystery_code', 0), 'waiting', '未知原因按等待处理，不能当成空闲');
  assert.equal(probeRunState('queue_empty', 0), 'idle');
  assert.equal(probeRunState('not_due', 0), 'idle');
  assert.equal(probeRunState('', 0), 'idle');
  assert.equal(probeRunState('', 5), 'working');
  assert.equal(probeRunState(null, 5), 'working');
  // 有待办时不把决策表里的空闲原因拼在标题后面，避免出现「运行中 · 暂无待办」。
  assert.deepEqual(probeStateHeadline({ blockedBy: 'queue_empty', blockedByText: '暂无待办', queueLen: 2, overdueCount: 2 }), { state: 'working', title: '有待办 · 2 个任务', advice: '这些任务已过计划时间，通常是被额度、速率或冷却压住，条件满足后自动执行' });
  assert.deepEqual(probeStateHeadline({ blockedBy: '', queueLen: 3 }), { state: 'working', title: '有待办 · 3 个任务', advice: '调度器会按档位挑这些任务执行' });
  assert.deepEqual(probeStateHeadline({ blockedBy: 'queue_empty', blockedByText: '暂无待办', queueLen: 0 }), { state: 'idle', title: '空闲 · 暂无待办', advice: '当前没有待探测的模型，无需处理' });
  assert.deepEqual(probeStateHeadline({ blockedBy: 'budget_rate', blockedByText: '同站点速率上限，已排队', queueLen: 4 }), { state: 'waiting', title: '等待中 · 同站点速率上限，已排队', advice: '同站点每分钟探测次数到上限，排队即可，下一分钟自动继续' });
  assert.deepEqual(probeStateHeadline({ blockedBy: 'disabled', blockedByText: '站点/账号/Key 已停用', queueLen: 4 }).title, '已停用 · 站点/账号/Key 已停用');
  // 契约 §2.4 的每个 reason 加上两个开关都要有「怎么办」，且不能把英文 key 带进界面。
  for (const reason of ['not_due', 'queue_empty', 'budget_discovery', 'budget_rate', 'gate_cooldown', 'backoff', 'first_pending', 'upstream_status', 'billing', 'account_unavailable', 'disabled', 'pool_disabled', 'probe_disabled']) {
    assert.match(probeBlockedAdvice(reason), /[\u4e00-\u9fa5]/, `${reason} 必须有中文建议`);
    assert.ok(!probeBlockedAdvice(reason).includes(reason), `${reason} 的建议不能带出英文 key`);
  }
  assert.equal(probeBlockedAdvice(''), '');
  assert.equal(probeBlockedAdvice('mystery_code'), '原因待确认，可到时间线看最近的调度决策');
});

test('长期有效的协议不显示成几十年的倒计时', () => {
  const now = Date.parse('2026-12-06T02:40:00+08:00');
  assert.deepEqual(probeNextAction('2026-12-06T02:42:30+08:00', now), { text: '2 分 30 秒后', permanent: false, at: '2026-12-06T02:42:30+08:00' });
  // domain.SupportPermanentUntil = 2100-01-01T00:00:00Z，这把 Key 不需要再复审。
  const permanent = probeNextAction('2100-01-01T08:00:00+08:00', now);
  assert.equal(permanent.text, '无需复审');
  assert.equal(permanent.permanent, true);
  // 队列里已有任务过了计划时间时，「下次动作」是现在，而不是被哨兵时间盖住。
  assert.deepEqual(probeNextAction('2100-01-01T08:00:00+08:00', now, 4), { text: '已到时间', permanent: false, at: '' });
  assert.equal(probeNextAction('', now).text, '暂无计划');
  assert.equal(probeNextAction('not-a-date', now).text, '时间待确认');
});

test('时间线能按类型分开计数，「已跳过」单独可数', () => {
  const items = [{ kind: 'decision', decision: 'skipped' }, { kind: 'decision', decision: 'reserved_probe' }, { kind: 'event' }, { kind: '' }];
  assert.equal(probeTimelineKindOf(items[0]), 'decision');
  assert.equal(probeTimelineKindOf(items[2]), 'event');
  assert.equal(probeTimelineKindOf(items[3]), 'event');
  assert.deepEqual(probeTimelineCounts(items), { all: 4, event: 2, decision: 2, skipped: 1 });
  assert.deepEqual(probeTimelineCounts([]), { all: 0, event: 0, decision: 0, skipped: 0 });
});

test('六个页签分成两组，每个页签都有说明', () => {
  assert.deepEqual(probeFlowTabs.map(tab => tab.key), ['overview', 'timeline', 'obs-overview', 'obs-events', 'obs-channels', 'obs-budget']);
  assert.ok(!probeFlowTabs.some(tab => tab.key === 'matrix'), '模型状态矩阵已迁到分发页，探测页不再有该页签');
  assert.deepEqual(probeFlowGroups.map(group => group.key), ['execute', 'observe']);
  assert.deepEqual(probeFlowGroups.flatMap(group => group.tabs), probeFlowTabs.map(tab => tab.key), '每个页签恰好属于一组');
  assert.deepEqual(probeFlowGroups[0].tabs, ['overview', 'timeline'], '探测执行组只剩 Key 状态与时间线');
  // 分组说明要交代模型维度去哪了，否则用户找不到「某个模型在每把 Key 上验证到哪一步」。
  assert.match(probeFlowGroups[0].description, /分发/);
  assert.equal(probeFlowGroupOf('overview'), 'execute');
  assert.equal(probeFlowGroupOf('timeline'), 'execute');
  for (const tab of observabilityTabs) assert.equal(probeFlowGroupOf(tab), 'observe');
  for (const tab of probeFlowTabs) assert.match(probeFlowTabHints[tab.key], /[\u4e00-\u9fa5]/, `${tab.key} 必须有中文说明`);
  assert.equal(Object.keys(probeFlowTabHints).length, probeFlowTabs.length, '每个页签恰好一条说明，不留空页签');
  const flow = page('ProbeFlow.tsx');
  assert.match(flow, /probeFlowTabs\.filter\(/, '页面只展示当前分组的页签');
  assert.match(flow, /<TabHint tab=\{tab\.key\}\/>/);
  assert.doesNotMatch(flow, /probeFlowTabs\.map\(/, '不再把页签平铺成一排');
  assert.match(flow, /三步读懂这页/);
  assert.doesNotMatch(flow, /探测与调度都会留下记录/, '原来的整段深色提示已经换掉');
});
