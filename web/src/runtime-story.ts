// 「探测与观测」页的故事线模型：把日志记录还原成「从开始到结束」的一件事。
//
// 普通运维不读日志，读的是故事：一次检查为什么发起、发出去了没有、上游怎么回的、
// 判定成什么、结果如何；一次请求选了哪条线路、试了几次、最后成没成。所以这里把
// runtime-log.ts 的记录再归一成 Story：
//   - check / request：带步骤（节点），每个节点有自己的状态；
//   - line / budget / decision：只有一句话的节点。
// 纯函数，不依赖 React，便于单测。
import type {ObservabilityEvent, ObservabilityTrace, ProbeFlowTimelineItem} from './api.ts';
import {observabilityAttemptStatusLabel, observabilityCapabilityLabel, probeTimestamp} from './probeFlowText.ts';
import {
  plainChannelReasonLabel, plainChannelState, plainDecisionLabel, plainFailureLabel, plainGateReasonLabel, plainOutcomeLabel,
  plainTierLabel, plainTriggerLabel, type PlainTone,
} from './runtime-plain.ts';
import {protocolName, type LogEntry} from './runtime-log.ts';

export type StoryNode = {
  key: string;
  // 节点名：为什么检查 / 发出检查 / 上游响应 / 判定 / 结果。
  name: string;
  // 这个节点发生了什么。
  value: string;
  // 这个节点当时的状态。
  state: string;
  tone: PlainTone;
  detail?: string;
};

export type StoryKind = 'check' | 'request' | 'line' | 'budget' | 'retry' | 'decision';

export type Story = {
  key: string;
  at: string;
  kind: StoryKind;
  // 整件事的结论。
  tone: PlainTone;
  badge: string;
  title: string;
  meta?: string;
  detail?: string;
  nodes: StoryNode[];
  action?: string;
  entry: LogEntry;
};

const seconds = (ms?: number | null) => (ms == null ? '—' : `${(ms / 1000).toFixed(1)} 秒`);
const clock = (value?: string | null) => probeTimestamp(value).slice(11);
const clean = (value?: string | null) => {
  const text = value?.trim();
  return text && text !== '—' ? text : undefined;
};
const failureName = (failureClass: string) => {
  const label = plainFailureLabel(failureClass);
  return label === '—' ? undefined : label;
};

// —— 一次检查 ——

const checkVerdict = (status: string, failureClass: string): { value: string; state: string; tone: PlainTone } => {
  if (status === 'passed') return { value: '通过', state: '通过', tone: 'ok' };
  if (status === 'failed') return { value: failureName(failureClass) || '未通过', state: '未通过', tone: 'act' };
  if (status === 'unsupported') return { value: '上游未提供', state: '不算失败', tone: 'wait' };
  if (status === 'aborted') return { value: '检查被中止', state: '已中止', tone: 'wait' };
  return { value: failureName(failureClass) || '暂时失败', state: '稍后重试', tone: 'wait' };
};

const checkResult = (status: string): { value: string; state: string; tone: PlainTone; detail: string } => {
  if (status === 'passed') return { value: '模型可用', state: '可用', tone: 'ok', detail: '可以继续转发' };
  if (status === 'failed') return { value: '模型暂时不可用', state: '不可用', tone: 'act', detail: '系统会换其他 Key 或线路继续转发' };
  if (status === 'unsupported') return { value: '上游未提供这个模型', state: '稍后再试', tone: 'wait', detail: '30 天后自动再试一次' };
  if (status === 'aborted') return { value: '这次检查没有完成', state: '已中止', tone: 'wait', detail: '' };
  return { value: '等待重试', state: '排队重试', tone: 'wait', detail: '稍后自动再检查一次' };
};

const checkResponse = (status: string, httpStatus: number, durationMs: number): { value: string; state: string; tone: PlainTone; detail: string } => {
  if (status === 'passed') return { value: httpStatus ? `HTTP ${httpStatus}` : '有响应', state: '正常', tone: 'ok', detail: seconds(durationMs) };
  if (!httpStatus) return { value: '没有响应', state: '超时或断开', tone: 'act', detail: seconds(durationMs) };
  return { value: `HTTP ${httpStatus}`, state: httpStatus === 429 ? '被限流' : httpStatus >= 500 ? '上游出错' : '被拒绝', tone: 'act', detail: seconds(durationMs) };
};

export const checkStory = (entry: LogEntry): Story => {
  const item = entry.raw as ProbeFlowTimelineItem;
  const response = checkResponse(item.status, item.httpStatus, item.durationMs);
  const verdict = checkVerdict(item.status, item.failureClass);
  const result = checkResult(item.status);
  return {
    key: entry.key,
    at: entry.at,
    kind: 'check',
    tone: result.tone,
    badge: result.state,
    title: `检查 ${item.model || '未知模型'}：${result.value}`,
    meta: [plainTierLabel(item.tier), seconds(item.durationMs)].filter(part => part && part !== '—').join(' · ') || undefined,
    nodes: [
      { key: 'why', name: '为什么检查', value: item.tier ? plainTierLabel(item.tier) : '按计划', state: '按计划', tone: 'ok' },
      { key: 'send', name: '发出检查', value: clock(item.at), state: '已发出', tone: 'ok' },
      { key: 'response', name: '上游响应', ...response },
      { key: 'verdict', name: '判定', ...verdict, detail: entry.reason },
      { key: 'result', name: '结果', ...result },
    ],
    action: entry.action,
    entry,
  };
};

// 观测事件流里没有落库的探测（路由冲突、模型被禁用时仍会发出）：步骤相同，字段来源不同。
export const probeEventStory = (entry: LogEntry): Story => {
  const event = entry.raw as ObservabilityEvent;
  const outcome = event.outcome;
  const response = checkResponse(outcome === 'healthy' || outcome === 'degraded' ? 'passed' : 'failed', event.httpStatus || 0, event.durationMs || 0);
  const verdict = outcome === 'healthy' ? { value: '通过', state: '通过', tone: 'ok' as PlainTone } : outcome === 'degraded' ? { value: '通过但偏慢', state: '通过', tone: 'wait' as PlainTone } : { value: '未通过', state: '未通过', tone: 'act' as PlainTone };
  const result = outcome === 'healthy' || outcome === 'degraded' ? checkResult('passed') : checkResult('failed');
  return {
    key: entry.key,
    at: entry.at,
    kind: 'check',
    tone: result.tone,
    badge: result.state,
    title: `检查 ${event.model || '未知模型'}：${result.value}`,
    meta: [plainTriggerLabel(event.trigger), seconds(event.durationMs)].filter(part => part && part !== '—').join(' · ') || undefined,
    nodes: [
      { key: 'why', name: '为什么检查', value: event.trigger ? plainTriggerLabel(event.trigger) : '按计划', state: '按计划', tone: 'ok' },
      { key: 'send', name: '发出检查', value: clock(event.at), state: '已发出', tone: 'ok' },
      { key: 'response', name: '上游响应', ...response },
      { key: 'verdict', name: '判定', ...verdict, detail: entry.reason },
      { key: 'result', name: '结果', ...result },
    ],
    action: entry.action,
    entry,
  };
};

// —— 一次请求 ——

type Candidate = { channelId: number; tokenId: number; eligible: boolean; reason: string; state: string; cooldownUntil?: string };

export const requestStory = (entry: LogEntry, trace?: ObservabilityTrace): Story => {
  const event = entry.raw as ObservabilityEvent;
  // 线路清单优先用选路过程里的（更完整），没有再退回事件自带的快照。
  const candidates: Candidate[] = trace?.candidates?.length ? trace.candidates : Array.isArray(event.fields?.candidates) ? (event.fields.candidates as Candidate[]) : [];
  const eligible = candidates.filter(item => item.eligible);
  const reasons = new Map<string, number>();
  for (const item of candidates) {
    if (item.eligible) continue;
    const label = plainGateReasonLabel(item.reason);
    reasons.set(label, (reasons.get(label) || 0) + 1);
  }
  const result = event.outcome === 'chosen'
    ? { value: '已转发', state: '成功', tone: 'ok' as PlainTone }
    : event.outcome === 'degraded_fallback'
      ? { value: '没有可用线路，临时放行', state: '临时放行', tone: 'wait' as PlainTone }
      : { value: '没有可用线路', state: '失败', tone: 'act' as PlainTone };
  const nodes: StoryNode[] = [
    { key: 'recv', name: '收到请求', value: `需要 ${event.model || '未知模型'}`, state: '已收到', tone: 'ok' },
    {
      key: 'pick',
      name: '挑线路',
      value: candidates.length ? `共 ${candidates.length} 条，${eligible.length} 条可用` : '没有留下线路清单',
      state: !candidates.length ? '未知' : eligible.length ? '有可用' : '没有可用',
      tone: !candidates.length ? 'wait' : eligible.length ? 'ok' : 'act',
      detail: [...reasons.entries()].map(([label, count]) => `${label} ${count}`).join(' · ') || undefined,
    },
  ];
  for (const attempt of trace?.attempts || []) {
    nodes.push({
      key: `try-${attempt.sequence}`,
      name: `第 ${attempt.sequence} 次尝试`,
      value: `线路 #${attempt.channelId}`,
      state: attempt.status === 'succeeded' ? '成功' : observabilityAttemptStatusLabel(attempt.status),
      tone: attempt.status === 'succeeded' ? 'ok' : 'act',
      detail: `${attempt.httpStatus ? `HTTP ${attempt.httpStatus} · ` : ''}${seconds(attempt.durationMs)}`,
    });
  }
  for (const [position, item] of (trace?.degradations || []).entries()) {
    nodes.push({
      key: `retry-${position}`,
      name: '换线路重试',
      value: item.dropped.length ? `去掉 ${item.dropped.join('、')}` : '直接重试',
      state: plainOutcomeLabel('degrade.retry', item.outcome),
      tone: item.outcome === 'success' ? 'ok' : 'wait',
      detail: observabilityCapabilityLabel(item.capability),
    });
  }
  nodes.push({ key: 'result', name: '结果', ...result });
  return {
    key: entry.key,
    at: entry.at,
    kind: 'request',
    tone: result.tone,
    badge: result.state,
    title: `请求 ${event.model || '未知模型'}：${result.value}`,
    meta: entry.requestId ? `请求号 ${entry.requestId}` : undefined,
    nodes,
    action: entry.action,
    entry,
  };
};

// —— 只有一句话的节点 ——

export const lineStory = (entry: LogEntry): Story => {
  const event = entry.raw as ObservabilityEvent;
  const from = typeof event.fields?.from === 'string' ? event.fields.from : '';
  const cooldown = typeof event.fields?.cooldownUntil === 'string' ? event.fields.cooldownUntil : '';
  const before = plainChannelState(from);
  const after = plainChannelState(event.outcome);
  return {
    key: entry.key,
    at: entry.at,
    kind: 'line',
    tone: after.tone,
    badge: after.label,
    title: `线路 ${protocolName(event.protocol)}：${before.label} → ${after.label}`,
    meta: clean(plainChannelReasonLabel(event.reason)),
    detail: cooldown ? `暂停到 ${probeTimestamp(cooldown)}` : undefined,
    nodes: [],
    action: entry.action,
    entry,
  };
};

export const decisionStory = (entry: LogEntry): Story => {
  const item = entry.raw as ProbeFlowTimelineItem;
  return {
    key: entry.key,
    at: entry.at,
    kind: 'decision',
    tone: 'ok',
    badge: '调度',
    title: plainDecisionLabel(item.decision),
    meta: [entry.reason, item.queueLen ? `排队 ${item.queueLen} 个` : ''].filter(Boolean).join(' · ') || undefined,
    nodes: [],
    entry,
  };
};

export const noteStory = (entry: LogEntry): Story => {
  const tone: PlainTone = entry.level === 'problem' ? 'act' : entry.level === 'warn' ? 'wait' : 'ok';
  const badge = entry.category === 'budget' ? (entry.level === 'warn' ? '已暂停' : entry.level === 'info' ? '已恢复' : '被拦下') : entry.level === 'warn' ? '注意' : entry.level === 'problem' ? '问题' : '记录';
  return { key: entry.key, at: entry.at, kind: entry.category === 'budget' ? 'budget' : 'retry', tone, badge, title: entry.title, meta: entry.reason, nodes: [], action: entry.action, entry };
};

// 正常请求（选中了线路、成功转发）每一条都记一行，默认不展示：它们没有故事可讲。
export const isRoutine = (entry: LogEntry) => entry.category === 'routing' && entry.level === 'debug';

export const toStories = (entries: LogEntry[], options: { showRoutine?: boolean } = {}): Story[] =>
  entries
    .filter(entry => options.showRoutine || !isRoutine(entry))
    .map(entry => {
      if (entry.category === 'check') return entry.source === 'probe' ? checkStory(entry) : probeEventStory(entry);
      if (entry.category === 'routing') return requestStory(entry);
      if (entry.category === 'line') return lineStory(entry);
      if (entry.category === 'schedule') return decisionStory(entry);
      return noteStory(entry);
    });

// —— 一条线路的状态时间条：这段时间里它依次处于什么状态 ——

export type LineSegment = {
  start: number;
  end: number;
  tone: PlainTone;
  label: string;
  reason?: string;
};

export const lineSegments = (
  line: { tokenId: number; protocol: string; state: string },
  entries: LogEntry[],
  from: number,
  to: number,
): LineSegment[] => {
  const changes = entries
    .filter(entry => entry.category === 'line' && entry.tokenId === line.tokenId && entry.protocol === line.protocol)
    .map(entry => ({ at: Date.parse(entry.at), state: entry.raw as ObservabilityEvent }))
    .filter(change => change.at >= from && change.at <= to)
    .sort((a, b) => a.at - b.at);
  // 起点状态：窗口内第一次变化之前的「变化前」；没有变化就是当前状态。
  const firstFrom = changes.length && typeof changes[0].state.fields?.from === 'string' ? changes[0].state.fields.from : '';
  let state = changes.length ? firstFrom || 'unknown' : line.state;
  let reason: string | undefined;
  const segments: LineSegment[] = [];
  for (const change of changes) {
    if (change.at > from) segments.push({ start: segments.length ? segments[segments.length - 1].end : from, end: change.at, tone: plainChannelState(state).tone, label: plainChannelState(state).label, reason });
    state = change.state.outcome;
    reason = clean(plainChannelReasonLabel(change.state.reason));
  }
  segments.push({ start: segments.length ? segments[segments.length - 1].end : from, end: to, tone: plainChannelState(state).tone, label: plainChannelState(state).label, reason });
  return segments.filter(segment => segment.end > segment.start);
};
