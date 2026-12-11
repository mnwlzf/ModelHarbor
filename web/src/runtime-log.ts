// 「探测与观测」页的日志模型。
//
// 这一页只有一条日志：把三处来源归一成同一种记录，按时间倒序排。
//   - 探测事件与调度决策  /probe-flow/timeline（探测事件有详情接口）
//   - 运行观测事件        /observability/events（线路状态、请求选线路、换线路重试、额度）
// 每条记录都回答：什么时候、哪把 Key、哪个模型、发生了什么、为什么、要不要人管。
// 级别只有四种，对应日志的 ERROR / WARN / INFO / DEBUG：
//   问题 = 需要人看；注意 = 有异常但系统会自己处理；信息 = 正常结果；调试 = 系统内部步骤。
import type {ObservabilityChannel, ObservabilityEvent, ProbeFlowTimelineItem} from './api.ts';
import {protocolOptions} from './api.ts';
import {observabilityReasonLabel, probeErrorLabel, probeReasonLabel, probeTimestamp} from './probeFlowText.ts';
import {
  plainBudgetReasonLabel, plainChannelReasonLabel, plainChannelState, plainDecisionLabel, plainGateReasonLabel, plainKeyState,
  plainKindLabel, plainOutcomeLabel, plainProbeResultLabel, plainTierLabel, plainTriggerLabel, type PlainKeyInput, type PlainTone,
} from './runtime-plain.ts';

export type LogLevel = 'problem' | 'warn' | 'info' | 'debug';

export const logLevels: LogLevel[] = ['problem', 'warn', 'info', 'debug'];

export const logLevelText: Record<LogLevel, string> = {
  problem: '问题',
  warn: '注意',
  info: '信息',
  debug: '调试',
};

// 记录属于哪一类事，用来在日志顶部回答「问题集中在哪」。
export type LogCategory = 'check' | 'schedule' | 'line' | 'routing' | 'retry' | 'capability' | 'budget';

export const logCategoryText: Record<LogCategory, string> = {
  check: '检查',
  schedule: '系统调度',
  line: '线路状态',
  routing: '请求选线路',
  retry: '换线路重试',
  capability: '功能停用',
  budget: '检查额度',
};

export type LogEntry = {
  // 去重与 React key：来源 + 原始 id。
  key: string;
  at: string;
  level: LogLevel;
  category: LogCategory;
  source: 'probe' | 'decision' | 'observability';
  tokenId?: number;
  model?: string;
  protocol?: string;
  requestId?: string;
  // 一句话：做了什么、结果如何。
  title: string;
  // 为什么。
  reason?: string;
  // 要不要人管、该做什么（只有问题级才有）。
  action?: string;
  // 调试字段：默认折叠，打开「调试细节」才显示在行内。
  httpStatus?: number;
  durationMs?: number;
  tokensIn?: number;
  tokensOut?: number;
  tier?: string;
  trigger?: string;
  queueLen?: number;
  rawId?: number;
  raw: ProbeFlowTimelineItem | ObservabilityEvent;
};

const clean = (value?: string | null) => {
  const text = value?.trim();
  return text && text !== '—' ? text : undefined;
};

export const protocolName = (value?: string | null) => (value ? protocolOptions.find(option => option.value === value)?.label || value : '未知协议');

// 探测失败时告诉人「这算谁的、该怎么办」：与后端的三分类同一口径。
const probeFailureAdvice: Record<string, string> = {
  account: '账号问题：给这个账号充值或稍后再试；只影响这一个账号',
  model: '模型问题：换用其他模型，或等上游恢复',
  transport: '网络问题：不用处理，稍后自动重试',
};

// 探测事件与调度决策（/probe-flow/timeline）。
export const probeEntry = (item: ProbeFlowTimelineItem, translate?: (value: string) => string): LogEntry => {
  if (item.kind === 'decision') {
    return {
      key: `decision-${item.id}`,
      at: item.at,
      level: 'debug',
      category: 'schedule',
      source: 'decision',
      tokenId: item.tokenId || undefined,
      model: item.model || undefined,
      title: `系统调度：${plainDecisionLabel(item.decision)}`,
      reason: clean(probeReasonLabel(item.reason, item.reasonText)),
      tier: item.tier || undefined,
      queueLen: item.queueLen || undefined,
      rawId: item.id,
      raw: item,
    };
  }
  const level: LogLevel = item.status === 'passed' ? 'info' : item.status === 'failed' ? 'problem' : 'warn';
  return {
    key: `probe-${item.id}`,
    at: item.at,
    level,
    category: 'check',
    source: 'probe',
    tokenId: item.tokenId || undefined,
    model: item.model || undefined,
    title: `检查「${item.model || '未知模型'}」${plainProbeResultLabel(item.status)}`,
    reason: clean(probeErrorLabel(item.errorCode, translate)),
    action: item.status === 'passed' ? undefined : probeFailureAdvice[item.failureClass],
    httpStatus: item.httpStatus || undefined,
    durationMs: item.durationMs || undefined,
    tier: item.tier || undefined,
    rawId: item.id,
    raw: item,
  };
};

// 运行观测事件（/observability/events）。
export const observabilityEntry = (event: ObservabilityEvent, translate?: (value: string) => string): LogEntry => {
  const base = {
    key: `obs-${event.id}`,
    at: event.at,
    source: 'observability' as const,
    tokenId: event.tokenId || undefined,
    model: event.model || undefined,
    protocol: event.protocol || undefined,
    requestId: event.requestId || undefined,
    httpStatus: event.httpStatus || undefined,
    durationMs: event.durationMs || undefined,
    tokensIn: event.tokensIn || undefined,
    tokensOut: event.tokensOut || undefined,
    trigger: event.trigger || undefined,
    rawId: event.id,
    raw: event,
  };
  switch (event.kind) {
    case 'probe.result': {
      const level: LogLevel = event.outcome === 'failed' || event.outcome === 'error' ? 'problem' : event.outcome === 'degraded' ? 'warn' : 'info';
      return { ...base, level, category: 'check', title: `检查「${event.model || '未知模型'}」${plainOutcomeLabel('probe.result', event.outcome)}`, reason: clean(observabilityReasonLabel('probe.result', event.reason, translate)) };
    }
    case 'channel.state': {
      const from = typeof event.fields?.from === 'string' ? event.fields.from : '';
      const level: LogLevel = event.outcome === 'failed' ? 'problem' : event.outcome === 'degraded' ? 'warn' : event.outcome === 'healthy' ? 'info' : 'debug';
      return {
        ...base,
        level,
        category: 'line',
        title: `线路 ${protocolName(event.protocol)}：${plainChannelState(from).label} → ${plainChannelState(event.outcome).label}`,
        reason: clean(plainChannelReasonLabel(event.reason)),
        action: event.outcome === 'failed' ? '恢复后自动重新启用；想立刻确认，可以到这把 Key 的维护面板点「重新探测」' : undefined,
      };
    }
    case 'gate.decision': {
      const level: LogLevel = event.outcome === 'no_candidate' ? 'problem' : event.outcome === 'degraded_fallback' ? 'warn' : 'debug';
      return {
        ...base,
        level,
        category: 'routing',
        title: `请求「${event.model || '未知模型'}」${plainOutcomeLabel('gate.decision', event.outcome)}`,
        reason: clean(plainGateReasonLabel(event.reason)),
        action: event.outcome === 'no_candidate' ? '展开看每条线路为什么被排除' : undefined,
      };
    }
    case 'degrade.retry': {
      const dropped = Array.isArray(event.fields?.dropped) ? (event.fields.dropped as string[]).join('、') : '';
      return {
        ...base,
        level: event.outcome === 'success' ? 'info' : 'warn',
        category: 'retry',
        title: `自动换线路重试：${plainOutcomeLabel('degrade.retry', event.outcome)}`,
        reason: dropped ? `去掉了 ${dropped}` : clean(observabilityReasonLabel(event.kind, event.reason, translate)),
      };
    }
    case 'capability.block':
      return { ...base, level: 'warn', category: 'capability', title: '某项功能暂时停用', reason: clean(observabilityReasonLabel(event.kind, event.reason, translate)), action: '不用处理：上游恢复后自动解除' };
    case 'budget.reject':
      return { ...base, level: 'debug', category: 'budget', title: '一次检查被额度拦下', reason: clean(plainBudgetReasonLabel(event.reason)) };
    case 'budget.pause':
      return { ...base, level: 'warn', category: 'budget', title: '检查额度用尽，自动检查已暂停', reason: clean(plainBudgetReasonLabel(event.reason)), action: '不影响正常转发；明天自动恢复，也可以手动重置今日额度' };
    case 'budget.resume':
      return { ...base, level: 'info', category: 'budget', title: '检查额度恢复', reason: clean(plainBudgetReasonLabel(event.reason)) };
    default:
      return { ...base, level: 'debug', category: 'schedule', title: plainKindLabel(event.kind), reason: clean(observabilityReasonLabel(event.kind, event.reason, translate)) };
  }
};

// 一次探测会在两处各留一条记录：探测事件表（事务写入，是权威记录）与观测事件流
// （异步写入，可能丢）。探测事件表有详情接口，所以观测里的 probe.result 只在找不到
// 对应探测事件时保留 —— 匹配口径见 docs/probe-observability.md §5.1：同一把 Key、
// 同一个模型、同样的 HTTP 状态与耗时，且「开始时间 + 耗时」与观测时间相差不超过 1.5 秒。
export const dropDuplicateProbes = (probeEntries: LogEntry[], obsEntries: LogEntry[]) => {
  const finishes = new Map<string, number[]>();
  for (const entry of probeEntries) {
    if (entry.source !== 'probe') continue;
    const raw = entry.raw as ProbeFlowTimelineItem;
    const key = `${entry.tokenId}|${entry.model}|${raw.httpStatus}|${raw.durationMs}`;
    const list = finishes.get(key) || [];
    list.push(Date.parse(entry.at) + (raw.durationMs || 0));
    finishes.set(key, list);
  }
  return obsEntries.filter(entry => {
    const raw = entry.raw as ObservabilityEvent;
    if (raw.kind !== 'probe.result') return true;
    const key = `${entry.tokenId}|${entry.model}|${raw.httpStatus || 0}|${raw.durationMs || 0}`;
    const at = Date.parse(entry.at);
    return !(finishes.get(key) || []).some(finish => Math.abs(finish - at) <= 1500);
  });
};

// 合并多个来源：按时间倒序，同一时刻按 key 稳定排序。
export const mergeLog = (...lists: LogEntry[][]): LogEntry[] =>
  lists.flat().sort((a, b) => {
    const diff = Date.parse(b.at) - Date.parse(a.at);
    if (diff) return diff;
    return a.key < b.key ? -1 : a.key > b.key ? 1 : 0;
  });

export type LogFilter = {
  levels?: LogLevel[];
  category?: LogCategory | '';
  tokenId?: number;
  model?: string;
  protocol?: string;
  requestId?: string;
  // 自由文本：匹配模型、请求号、原因与标题。
  text?: string;
};

export const filterLog = (entries: LogEntry[], filter: LogFilter = {}) => {
  const text = filter.text?.trim().toLowerCase();
  const model = filter.model?.trim().toLowerCase();
  const requestId = filter.requestId?.trim().toLowerCase();
  return entries.filter(entry => {
    if (filter.levels && !filter.levels.includes(entry.level)) return false;
    if (filter.category && entry.category !== filter.category) return false;
    if (filter.tokenId && entry.tokenId !== filter.tokenId) return false;
    if (filter.protocol && entry.protocol !== filter.protocol) return false;
    if (model && (entry.model || '').toLowerCase() !== model) return false;
    if (requestId && (entry.requestId || '').toLowerCase() !== requestId) return false;
    if (text) {
      const haystack = [entry.title, entry.reason, entry.model, entry.requestId, entry.protocol].filter(Boolean).join(' ').toLowerCase();
      if (!haystack.includes(text)) return false;
    }
    return true;
  });
};

export const logCounts = (entries: LogEntry[]): Record<LogLevel, number> => {
  const counts: Record<LogLevel, number> = { problem: 0, warn: 0, info: 0, debug: 0 };
  for (const entry of entries) counts[entry.level]++;
  return counts;
};

// 「问题集中在哪」：只数问题与注意两级，按类别汇总，多的排前面。
export const problemSummary = (entries: LogEntry[]) => {
  const counts = new Map<LogCategory, number>();
  for (const entry of entries) {
    if (entry.level !== 'problem' && entry.level !== 'warn') continue;
    counts.set(entry.category, (counts.get(entry.category) || 0) + 1);
  }
  return [...counts.entries()].map(([category, count]) => ({ category, label: logCategoryText[category], count })).sort((a, b) => b.count - a.count);
};

// 行内调试信息：打开「调试细节」后显示。
export const logMeta = (entry: LogEntry) => {
  const parts: string[] = [];
  if (entry.tier) parts.push(plainTierLabel(entry.tier));
  if (entry.trigger) parts.push(plainTriggerLabel(entry.trigger));
  if (entry.httpStatus) parts.push(`HTTP ${entry.httpStatus}`);
  if (entry.durationMs) parts.push(`${entry.durationMs} ms`);
  if (entry.tokensIn != null || entry.tokensOut != null) parts.push(`token ${entry.tokensIn ?? 0} / ${entry.tokensOut ?? 0}`);
  if (entry.queueLen != null) parts.push(`排队 ${entry.queueLen} 个`);
  if (entry.requestId) parts.push(`请求 ${entry.requestId}`);
  return parts;
};

// —— 当前状态卡：把「现在是什么情况、为什么、影响什么、要不要人管」一次说清 ——

export type KeyDiagnosis = {
  tone: PlainTone;
  headline: string;
  cause: string;
  impact: string;
  action: string;
  actionTo?: string;
  actionLabel?: string;
  lines: { protocol: string; label: string; tone: PlainTone; detail: string }[];
};

export const plainKeyDiagnosis = (input: { key: PlainKeyInput; lines: Pick<ObservabilityChannel, 'protocol' | 'state' | 'reason' | 'cooldownUntil'>[] }): KeyDiagnosis => {
  const state = plainKeyState(input.key);
  const lines = input.lines.map(line => {
    const plain = plainChannelState(line.state);
    const why = line.reason ? plainChannelReasonLabel(line.reason) : plain.detail;
    return { protocol: line.protocol, label: plain.label, tone: plain.tone, detail: line.cooldownUntil ? `${why}，暂停到 ${probeTimestamp(line.cooldownUntil)}` : why };
  });
  const failed = lines.filter(line => line.tone === 'act');
  const degraded = lines.filter(line => line.tone === 'wait');
  const causes = [state.reason, ...failed.map(line => `线路 ${protocolName(line.protocol)}：${line.detail}`)];
  return {
    tone: state.tone,
    headline: failed.length ? `${state.title} · ${failed.length} 条线路故障` : state.title,
    cause: causes.filter(Boolean).join('；'),
    impact: failed.length
      ? '这些线路上的模型暂时不能通过这把 Key 转发；系统会用其他 Key 或线路继续转发'
      : degraded.length
        ? '有失败但仍能转发'
        : '不影响正常转发',
    action: state.action || (failed.length ? '恢复后自动重新启用' : ''),
    actionTo: state.actionTo,
    actionLabel: state.actionLabel,
    lines,
  };
};
