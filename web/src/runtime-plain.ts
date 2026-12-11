// 「探测与观测」页的通俗文案层。
//
// 这页的读者是普通运维，不是开发：默认只回答三件事 —— 现在要不要人管、为什么、
// 下一步做什么。原始枚举（档位 / 失败分类 / 渠道状态）、HTTP 状态码、耗时、token、
// 调度决策全部留在页面右上角的「技术细节」开关后面，由 probeFlowText.ts 那套契约
// 文案继续负责。
//
// 约定：
//   1. 这里只放纯函数与常量，不依赖 React，便于单测；
//   2. 状态只有三种：正常 / 等待中 / 需要处理。等待中 = 到点自动继续，不用人管；
//   3. 任何后端码都要落到中文，不能把英文标识符渲染到界面上。
import { observabilityReasonLabel, probeErrorLabel, probeNextAction, probeReasonLabel } from './probeFlowText.ts';

export type PlainTone = 'ok' | 'wait' | 'act';

export const plainToneText: Record<PlainTone, string> = {
  ok: '正常',
  wait: '等待中',
  act: '需要处理',
};

// —— Key 卡片：现在要不要人管 ——

export type PlainKeyInput = {
  tokenId: number;
  siteId?: number;
  tokenName?: string;
  siteName?: string;
  accountName?: string;
  blockedBy?: string | null;
  blockedByText?: string | null;
  queueLen?: number;
  overdueCount?: number;
  nextActionAt?: string | null;
};

export type PlainKeyState = {
  tone: PlainTone;
  // 卡片上的大字：正常 / 等待中 / 需要处理 / 排队检查中。
  title: string;
  // 一句话原因，说人话。
  reason: string;
  // 该做什么；不需要人管时写「不用处理」。
  action: string;
  // 「去处理」的深链：有明确去处时才给。
  actionTo?: string;
  actionLabel?: string;
};

// 「去处理」统一落到这把 Key 的维护面板（上游页已支持 siteId/segment/modelKey/keyTab 深链）。
const keyPanelLink = (input: PlainKeyInput) =>
  input.siteId ? `/upstream?siteId=${input.siteId}&segment=keys&modelKey=${input.tokenId}&keyTab=pool` : '/upstream';
const siteLink = (input: PlainKeyInput) => (input.siteId ? `/upstream?siteId=${input.siteId}&segment=accounts` : '/upstream');

const plainBlocked: Record<string, { tone: PlainTone; reason: string; action: string; to?: 'key' | 'site'; label?: string }> = {
  disabled: { tone: 'act', reason: '这把 Key、它的账号或所属站点被停用了', action: '去「站点与账号」把它启用；如果本来就不需要自动检查，也可以关掉它的自动维护', to: 'site', label: '去启用' },
  pool_disabled: { tone: 'act', reason: '没有开启自动维护，模型列表和自动检查都不会更新', action: '打开这把 Key 的「自动维护」', to: 'key', label: '去开启' },
  probe_disabled: { tone: 'act', reason: '没有开启自动检查：只同步模型列表，不确认模型能不能用', action: '打开这把 Key 的「真实探测」；不想花额度检查的话可以不管', to: 'key', label: '去开启' },
  upstream_status: { tone: 'act', reason: '上游账号的信息已经过期', action: '去「站点与账号」同步这个账号', to: 'site', label: '去同步' },
  billing: { tone: 'act', reason: '计费信息失效，系统暂时不能确认这把 Key 怎么计费', action: '在这把 Key 的网关设置里核验计费', to: 'key', label: '去核验' },
  account_unavailable: { tone: 'act', reason: '上游账号余额不足或被限流', action: '给这个账号充值，或稍后再试；只影响这一个账号', to: 'site', label: '查看账号' },
  budget_rate: { tone: 'wait', reason: '这个站点这一分钟的检查次数到上限了', action: '不用处理，下一分钟自动继续' },
  budget_discovery: { tone: 'wait', reason: '今天检查新模型的额度用完了', action: '不用处理，明天自动恢复；手动触发的检查不受影响' },
  gate_cooldown: { tone: 'wait', reason: '这个站点刚才出现网络问题，暂时不检查', action: '不用处理，冷却结束后自动继续' },
  backoff: { tone: 'wait', reason: '这把 Key 最近连续失败，先停一会儿', action: '不用处理，稍后自动重试' },
  first_pending: { tone: 'wait', reason: '新 Key 的第一次全面检查还没跑完', action: '不用处理，跑完后自动继续' },
  upstream_recovery_pending: { tone: 'wait', reason: '之前出过问题，正在等一次复查确认恢复', action: '不用处理，检查通过后自动恢复使用' },
};

// 没有阻塞原因（'' / not_due / queue_empty）就是正常：有事做叫「排队检查中」，没事做叫「运行正常」。
const idleReasons = ['', 'not_due', 'queue_empty'];

export const plainKeyState = (input: PlainKeyInput): PlainKeyState => {
  const reason = input.blockedBy || '';
  const queueLen = input.queueLen || 0;
  const overdue = input.overdueCount || 0;
  if (idleReasons.includes(reason)) {
    if (queueLen > 0) {
      return {
        tone: 'ok',
        title: `排队检查中 · ${queueLen} 个模型`,
        reason: overdue > 0 ? `有 ${overdue} 个已经过了计划时间，通常是被额度或频率限制压住` : '系统会按顺序自动检查，不用处理',
        action: overdue > 0 ? '不用处理，条件满足后自动执行' : '',
      };
    }
    return { tone: 'ok', title: '运行正常', reason: '目前没有需要检查的模型', action: '' };
  }
  const known = plainBlocked[reason];
  if (!known) {
    return { tone: 'wait', title: '等待中', reason: input.blockedByText?.trim() || '系统没有给出原因', action: '可以查看这把 Key 的检查记录确认' };
  }
  return {
    tone: known.tone,
    title: plainToneText[known.tone],
    reason: known.reason,
    action: known.action,
    actionTo: known.to === 'key' ? keyPanelLink(input) : known.to === 'site' ? siteLink(input) : undefined,
    actionLabel: known.label,
  };
};

// 页面顶部的一句话结论：先说要不要人管，再说要处理的是哪几把。
export type PlainOverviewSummary = {
  tone: PlainTone;
  headline: string;
  detail: string;
  act: PlainKeyInput[];
  wait: number;
  ok: number;
};

export const plainOverviewSummary = (keys: PlainKeyInput[]): PlainOverviewSummary => {
  const act: PlainKeyInput[] = [];
  let wait = 0;
  for (const key of keys) {
    const tone = plainKeyState(key).tone;
    if (tone === 'act') act.push(key);
    else if (tone === 'wait') wait++;
  }
  const ok = keys.length - act.length - wait;
  const detail = keys.length ? `正常 ${ok} · 等待中 ${wait} · 需要处理 ${act.length}` : '还没有 Key 参与自动检查';
  if (!keys.length) return { tone: 'wait', headline: '还没有 Key 参与自动检查', detail, act, wait, ok };
  if (act.length) return { tone: 'act', headline: `有 ${act.length} 把 Key 需要你处理`, detail, act, wait, ok };
  if (wait) return { tone: 'wait', headline: `${wait} 把 Key 在等待，系统会自动继续`, detail: `${detail} · 都不用处理`, act, wait, ok };
  return { tone: 'ok', headline: `全部 ${keys.length} 把 Key 运行正常`, detail: `${detail} · 不需要处理`, act, wait, ok };
};

// 「下次检查」：长期有效的协议不能显示成几十年的倒计时。
export const plainNextCheck = (nextActionAt?: string | null, now = Date.now(), overdueCount = 0) => {
  const next = probeNextAction(nextActionAt, now, overdueCount);
  if (next.permanent) return '不需要再检查';
  return next.text;
};

// —— 检查记录（时间线） ——

export const plainTierText: Record<string, string> = {
  bootstrap: '新 Key 首次检查',
  revalidation: '补查（长期没有流量）',
  discovery: '新模型首次检查',
  recovery: '故障后复查',
  manual: '手动触发',
};

export const plainTierLabel = (value?: string | null) => (value ? plainTierText[value] ?? '原因待确认' : '—');

export const plainFailureText: Record<string, string> = {
  account: '账号问题',
  model: '模型问题',
  transport: '网络问题',
  none: '—',
};

export const plainFailureLabel = (value?: string | null) => (value ? plainFailureText[value] ?? '原因待确认' : '—');

export const plainProbeResultText: Record<string, string> = {
  passed: '检查通过',
  failed: '检查失败',
  retry: '暂时失败，稍后重试',
  aborted: '检查被中止',
};

export const plainProbeResultLabel = (value?: string | null) => (value ? plainProbeResultText[value] ?? '结果待确认' : '—');

export const plainDecisionText: Record<string, string> = {
  reserved_catalog: '准备读取模型列表',
  reserved_probe: '安排了一次检查',
  reserved_recovery: '安排了一次故障后复查',
  skipped: '这一轮没有安排检查',
};

export const plainDecisionLabel = (value?: string | null) => (value ? plainDecisionText[value] ?? '系统调度' : '系统调度');

// 一条记录读成一句话。探测事件说「检查哪个模型、结果如何、为什么」；
// 调度决策只在技术细节里出现，说「系统为什么安排 / 没安排检查」。
export const plainTimelineSentence = (
  item: { kind?: string | null; model?: string | null; status?: string | null; errorCode?: string | null; decision?: string | null; reason?: string | null; reasonText?: string | null },
  translate?: (value: string) => string,
) => {
  if (item.kind === 'decision') {
    const why = probeReasonLabel(item.reason, item.reasonText);
    return `系统调度 · ${plainDecisionLabel(item.decision)}${why && why !== '—' ? `：${why}` : ''}`;
  }
  const result = plainProbeResultLabel(item.status);
  const why = probeErrorLabel(item.errorCode, translate);
  return `检查「${item.model || '未知模型'}」${result}${why && why !== '—' ? `：${why}` : ''}`;
};

// —— 运行情况（观测） ——

export const plainKindText: Record<string, string> = {
  'probe.result': '检查结果',
  'channel.state': '线路状态变化',
  'gate.decision': '请求选线路',
  'degrade.retry': '自动换线路重试',
  'capability.block': '某项功能暂时停用',
  'budget.reject': '额度拦截',
  'budget.pause': '额度用尽，暂停检查',
  'budget.resume': '额度恢复',
};

export const plainKindLabel = (value?: string | null) => (value ? plainKindText[value] ?? '其他记录' : '—');

// 同一个 outcome 码在不同事件里含义不同（failed 在检查里是「未通过」，在线路里是「故障」）。
const plainOutcomeByKind: Record<string, Record<string, string>> = {
  'probe.result': { healthy: '通过', degraded: '通过但偏慢', failed: '未通过', error: '请求异常' },
  'channel.state': { unknown: '状态不明', healthy: '恢复正常', degraded: '有失败但还能用', failed: '故障' },
  'gate.decision': { chosen: '已选中线路', degraded_fallback: '没有可用线路，临时放行', no_candidate: '没有可用线路' },
  'degrade.retry': { success: '重试成功', failed: '重试失败' },
  'capability.block': { blocked: '功能暂时停用' },
  'budget.reject': { rejected: '被额度拦下' },
  'budget.pause': { paused: '已暂停' },
  'budget.resume': { resumed: '已恢复' },
};

const plainOutcomeCommon: Record<string, string> = {
  healthy: '通过',
  degraded: '有失败但还能用',
  failed: '未通过',
  unknown: '状态不明',
  error: '请求异常',
  chosen: '已选中线路',
  degraded_fallback: '没有可用线路，临时放行',
  no_candidate: '没有可用线路',
  success: '重试成功',
  blocked: '功能暂时停用',
  rejected: '被额度拦下',
  paused: '已暂停',
  resumed: '已恢复',
};

export const plainOutcomeLabel = (kind?: string | null, outcome?: string | null) => {
  if (!outcome) return '—';
  const byKind = kind ? plainOutcomeByKind[kind] : undefined;
  if (byKind && Object.prototype.hasOwnProperty.call(byKind, outcome)) return byKind[outcome];
  return Object.prototype.hasOwnProperty.call(plainOutcomeCommon, outcome) ? plainOutcomeCommon[outcome] : '结果待确认';
};

// 颜色与契约一致（健康绿 / 降级橙 / 故障红 / 未知灰），只换说法。
const plainOutcomeTone: Record<string, PlainTone> = {
  healthy: 'ok',
  chosen: 'ok',
  success: 'ok',
  resumed: 'ok',
  degraded: 'wait',
  degraded_fallback: 'wait',
  blocked: 'wait',
  paused: 'wait',
  unknown: 'wait',
  failed: 'act',
  error: 'act',
  no_candidate: 'act',
  rejected: 'act',
};

export const plainOutcomeColor = (kind?: string | null, outcome?: string | null) => {
  if (!outcome) return 'default';
  const tone = plainOutcomeTone[outcome];
  if (tone === 'ok') return 'green';
  if (tone === 'act') return 'red';
  if (tone === 'wait') return 'orange';
  // 降级重试的 failed 是「重试失败」，与检查未通过同色。
  return kind === 'degrade.retry' && outcome === 'failed' ? 'red' : 'default';
};

// 一条运行记录读成一句话。选路与线路状态的原因有专门的通俗说法，其余走契约文案。
const plainEventReason = (kind?: string | null, reason?: string | null, translate?: (value: string) => string) => {
  if (!reason) return '—';
  if (kind === 'gate.decision' || kind === 'trace') return plainGateReasonLabel(reason);
  if (kind === 'channel.state') return plainChannelReasonLabel(reason);
  return observabilityReasonLabel(kind, reason, translate);
};

export const plainEventSentence = (
  event: { kind?: string | null; outcome?: string | null; reason?: string | null },
  translate?: (value: string) => string,
) => {
  const kind = plainKindLabel(event.kind);
  const outcome = plainOutcomeLabel(event.kind, event.outcome);
  const reason = plainEventReason(event.kind, event.reason, translate);
  return `${kind}：${outcome}${reason && reason !== '—' ? `（${reason}）` : ''}`;
};

// 线路（上游 Key × 协议）状态：技术细节里仍用统一状态层的「可用 / 未验证 / 受阻」。
const plainChannelStates: Record<string, { tone: PlainTone; label: string; detail: string }> = {
  healthy: { tone: 'ok', label: '正常', detail: '最近使用正常' },
  degraded: { tone: 'wait', label: '有失败但还能用', detail: '最近有失败，系统仍会继续使用这条线路' },
  failed: { tone: 'act', label: '故障', detail: '这条线路暂时不能用了，恢复后自动重新启用' },
  unknown: { tone: 'wait', label: '状态不明', detail: '还没有足够的记录' },
  paused: { tone: 'wait', label: '检查已暂停', detail: '今天的检查额度用完了，不影响正常转发' },
};

export const plainChannelState = (state?: string | null) =>
  (state && plainChannelStates[state]) || { tone: 'wait' as PlainTone, label: '状态待确认', detail: '系统没有给出状态' };

export const plainChannelReasonText: Record<string, string> = {
  probe_failed: '检查失败',
  auth_rejected: '凭证被上游拒绝',
  rate_limited: '上游限流',
  server_error: '上游服务出错',
  timeout: '请求超时',
  recovered_probe: '检查确认恢复',
  recovered_traffic: '真实请求恢复',
  manual: '人工操作',
};

export const plainChannelReasonLabel = (value?: string | null) => (value ? plainChannelReasonText[value] ?? '原因待确认' : '—');

export const plainGateReasonText: Record<string, string> = {
  eligible: '可以使用',
  unknown_allowed: '没有检查记录，先放行',
  degraded: '能用，但排在后面',
  cooldown_active: '暂停中',
  evidence_failed: '上次检查失败',
  no_model: '上游没有这个模型',
  key_not_allowed: '这把 Key 没有这个模型的权限',
  budget_paused: '检查额度用完（不影响正常转发）',
  route_disabled: '已停用',
  all_cooling_fallback: '都不可用，临时放行',
};

export const plainGateReasonLabel = (value?: string | null) => (value ? plainGateReasonText[value] ?? '原因待确认' : '—');

export const plainTriggerText: Record<string, string> = {
  first_use: '第一次使用',
  cold_warm: '很久没用，补查一次',
  recovery: '故障后复查',
  discovery: '新模型首次检查',
  revalidation: '补查',
  manual: '手动触发',
};

export const plainTriggerLabel = (value?: string | null) => (value ? plainTriggerText[value] ?? '触发待确认' : '—');

// 额度用一句话说清楚：还剩多少、用完会怎样。
export const plainBudgetSentence = (used: number, limit: number) => {
  if (!limit) return '今天没有检查额度';
  const left = Math.max(0, limit - used);
  if (!left) return `今天的额度已用完（${used} / ${limit}），自动检查暂停，不影响正常转发`;
  return `今天还能检查 ${left} 次（已用 ${used} / ${limit}）`;
};
