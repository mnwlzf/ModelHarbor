// 「探测与观测 · 请求可用性」的纯逻辑：选路漏斗、按小时的选路结果、失败请求的路径、
// 单条请求的决策链。数据来自 /observability/events（gate.decision）、/requests 与
// /observability/requests/{id}/trace，不新增后端字段。
import type {GatewayCandidate, ObservabilityTrace, ProxyAttempt, ProxyRequest} from './api.ts';
import {reasonText} from './api.ts';
import {gateCandidates, isGateEvent, type GateCandidate, type GateEvent} from './runtime-cooling.ts';
import {observabilityAttemptStatusLabel} from './probeFlowText.ts';
import {businessZoneOffsetMs} from './time.ts';

// 请求与尝试的状态码在界面上必须给中文；字典之外的码给「结果未知」，不把英文码漏给读者。
const requestStatusLabel: Record<string, string> = {
  succeeded: '成功', no_candidate: '没有可用线路', upstream_error: '上游报错', stream_interrupted: '流中断', interrupted: '中断',
  outcome_unknown: '结果未知', cancelled: '已取消', rejected: '被拒绝', running: '进行中',
};

const protocolLabel: Record<string, string> = {chat: 'Chat Completions', messages: 'Messages', responses: 'Responses'};

export const gateFunnel = (gate: ObservabilityEventLike[]) => {
  const requests = new Set<string>();
  let chosen = 0;
  let fallbacks = 0;
  let noCandidate = 0;
  for (const event of gate) {
    if (event.requestId) requests.add(event.requestId);
    if (event.outcome === 'chosen') chosen++;
    else if (event.outcome === 'degraded_fallback') fallbacks++;
    else if (event.outcome === 'no_candidate') noCandidate++;
  }
  return {decisions: gate.length, requests: requests.size, chosen, fallbacks, noCandidate};
};

type ObservabilityEventLike = {id: number; at: string; outcome: string; requestId?: string; fields?: Record<string, unknown>};

export type HourBucket = {start: number; chosen: number; fallback: number; noCandidate: number};

// 按业务时区对齐到整点。选路事件可能落在同一小时里好几次，所以这里给的是「选路次数」，
// 不是请求数；请求数看 /requests/summary。
export const hourlyGate = (gate: ObservabilityEventLike[], from: number, to: number): HourBucket[] => {
  const offset = businessZoneOffsetMs();
  const hour = 3_600_000;
  const first = Math.floor((from + offset) / hour) * hour - offset;
  const buckets: HourBucket[] = [];
  for (let start = first; start < to; start += hour) buckets.push({start, chosen: 0, fallback: 0, noCandidate: 0});
  for (const event of gate) {
    const at = Date.parse(event.at);
    if (!Number.isFinite(at)) continue;
    const index = Math.floor((at + offset) / hour) - Math.floor((first + offset) / hour);
    const bucket = buckets[index];
    if (!bucket) continue;
    if (event.outcome === 'chosen') bucket.chosen++;
    else if (event.outcome === 'degraded_fallback') bucket.fallback++;
    else if (event.outcome === 'no_candidate') bucket.noCandidate++;
  }
  return buckets;
};

const outcomeLabel: Record<string, string> = {chosen: '正常选中', degraded_fallback: '兜底放行', no_candidate: '没有可用线路'};

// 一次请求走了哪条路：按请求号把它的选路事件串起来。
export const requestPath = (events: GateEvent[]): string => {
  const ordered = [...events].sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || a.id - b.id);
  if (!ordered.length) return '';
  return ordered.map(event => outcomeLabel[event.outcome] || event.outcome).join(' → ');
};

export const groupGateByRequest = (gate: GateEvent[]) => {
  const map = new Map<string, GateEvent[]>();
  for (const event of gate) {
    if (!isGateEvent(event) || !event.requestId) continue;
    const list = map.get(event.requestId) || [];
    list.push(event);
    map.set(event.requestId, list);
  }
  return map;
};

export type ChainCandidate = GateCandidate & {
  tokenName?: string;
  siteName?: string;
  upstreamModel?: string;
  // 请求存档里的最终决策带内部原因、评分与近期表现；选路事件里只有契约原因。
  internalReason?: string;
  score?: number;
  successRate?: number;
  samples?: number;
  averageTtftMs?: number;
  effectiveRate?: number | null;
};

export type ChainStep = {
  key: string;
  at: string;
  tone: 'ok' | 'wait' | 'act';
  title: string;
  detail: string;
  candidates?: ChainCandidate[];
  // 同一时刻的先后：选路在前，尝试在后，结果在最后。
  rank: number;
};

export type ChainFix = {title: string; detail: string};

export type ChainInput = {
  request: ProxyRequest;
  attempts: ProxyAttempt[];
  gate: GateEvent[];
  trace?: ObservabilityTrace;
};

const internal = (candidate: GatewayCandidate): ChainCandidate => ({
  channelId: candidate.channel.id ?? 0,
  tokenId: candidate.channel.tokenId,
  eligible: candidate.eligible,
  reason: candidate.reason,
  state: '',
  tokenName: candidate.channel.tokenName,
  siteName: candidate.channel.siteName,
  upstreamModel: candidate.channel.upstreamModel,
  internalReason: candidate.reason,
  score: candidate.score,
  successRate: candidate.successRate,
  samples: candidate.samples,
  averageTtftMs: candidate.averageTtftMs,
  effectiveRate: candidate.tokenSettings?.effectiveRate ?? null,
});

// 决策链：每一次选路（有哪些候选、为什么被排除）→ 每次实际尝试 → 最终结果。
// 选路事件里的原因是契约码；请求存档里的最终决策带内部原因与评分，两者按渠道号合并，
// 合并不到就只显示契约原因，不猜。
export const decisionChain = (input: ChainInput): {steps: ChainStep[]; fixes: ChainFix[]; internalReasons: boolean} => {
  const steps: ChainStep[] = [];
  const ordered = [...input.gate].sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || a.id - b.id);
  const stored = new Map((input.request.decision?.candidates || []).map(candidate => [candidate.channel.id, candidate]));
  let internalReasons = false;
  // 选路事件可能丢（观测队列满时直接丢弃）：这时用 trace 接口里的候选快照补一条，
  // 否则这条请求的决策链只剩一个结果。
  if (!ordered.length && input.trace?.candidates?.length) {
    const candidates = input.trace.candidates.map(candidate => {
      const source = stored.get(candidate.channelId);
      if (source) internalReasons = true;
      return source ? {...candidate, ...internal(source), state: candidate.state, reason: candidate.reason, eligible: candidate.eligible} : candidate as ChainCandidate;
    });
    steps.push({
      key: 'gate-trace', at: input.request.startedAt, rank: 0,
      tone: input.trace.outcome === 'chosen' ? 'ok' : input.trace.outcome === 'degraded_fallback' ? 'wait' : 'act',
      title: `选路：${outcomeLabel[input.trace.outcome] || input.trace.outcome}`,
      detail: `${candidates.length} 个候选，${candidates.filter(candidate => candidate.eligible).length} 个被放行（来自请求存档）`,
      candidates,
    });
  }
  ordered.forEach((event, index) => {
    const isLast = index === ordered.length - 1;
    const candidates = gateCandidates(event).map(candidate => {
      const source = isLast ? stored.get(candidate.channelId) : undefined;
      if (!source) return candidate as ChainCandidate;
      internalReasons = true;
      return {...candidate, ...internal(source), state: candidate.state, reason: candidate.reason, eligible: candidate.eligible};
    });
    const eligible = candidates.filter(candidate => candidate.eligible).length;
    steps.push({
      key: `gate-${event.id}`,
      at: event.at,
      rank: 0,
      tone: event.outcome === 'chosen' ? 'ok' : event.outcome === 'degraded_fallback' ? 'wait' : 'act',
      title: `选路 #${index + 1}：${outcomeLabel[event.outcome] || event.outcome}`,
      detail: `${candidates.length} 个候选，${eligible} 个被放行` + (event.model ? ` · 模型 ${event.model}` : '') + (event.protocol ? ` · ${protocolLabel[event.protocol] || '协议待确认'}` : ''),
      candidates,
    });
  });
  for (const attempt of input.attempts) {
    steps.push({
      key: `attempt-${attempt.sequence}`,
      at: attempt.startedAt,
      rank: 1,
      tone: attempt.status === 'succeeded' ? 'ok' : 'act',
      title: `尝试 #${attempt.sequence}：${attempt.siteName || '未知站点'} / ${attempt.tokenName || 'Key #' + attempt.tokenId}`,
      detail: `${observabilityAttemptStatusLabel(attempt.status)}${attempt.httpStatus ? ` · HTTP ${attempt.httpStatus}` : ''}${attempt.durationMs ? ` · ${attempt.durationMs} ms` : ''}${attempt.reason ? ` · ${reasonText(attempt.reason)}` : ''}`,
    });
  }
  const request = input.request;
  const ok = request.status === 'succeeded';
  steps.push({
    key: 'result',
    at: request.finishedAt || request.startedAt,
    rank: 2,
    tone: ok ? 'ok' : 'act',
    title: ok ? `成功 · HTTP ${request.httpStatus}` : `失败：${requestStatusLabel[request.status] || '结果未知'}${request.httpStatus ? ` · HTTP ${request.httpStatus}` : ''}`,
    detail: request.errorCode ? reasonText(request.errorCode) : '',
  });
  steps.sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || a.rank - b.rank);

  const fixes: ChainFix[] = [];
  const all = steps.flatMap(step => step.candidates || []);
  const endedWithoutCandidate = ordered.some(event => event.outcome === 'no_candidate');
  if (all.some(candidate => candidate.internalReason === 'already_attempted') || (endedWithoutCandidate && all.some(candidate => candidate.reason === 'route_disabled'))) {
    fixes.push({
      title: '把「已尝试过」从「已停用」里拆出来',
      detail: '观测契约把 already_attempted 映射成 route_disabled，页面会显示「已停用」，读者会去查一个根本没停用的渠道。',
    });
  }
  const blockedByScope = all.filter(candidate => candidate.internalReason === 'source_not_allowed' || candidate.internalReason === 'key_not_allowed' || candidate.internalReason === 'site_not_allowed' || candidate.internalReason === 'account_not_allowed');
  if (blockedByScope.length) {
    fixes.push({
      title: '把这把下游 Key 的范围放宽到其它渠道',
      detail: `这次选路有 ${blockedByScope.length} 个候选因为不在授权范围被排除（${blockedByScope.slice(0, 3).map(candidate => `${candidate.siteName || '站点'} / ${candidate.tokenName || 'Key'}`).join('、')}）。有替补时，一条渠道冷却不会让整条路由 503。`,
    });
  }
  if (ordered.some(event => event.outcome === 'degraded_fallback')) {
    fixes.push({
      title: '冷却期改成「半开」而不是整段拒绝',
      detail: '现在是：冷却中 → 兜底放行 → 第二次选路因「已尝试过」排除 → 503。改成冷却期内每隔一段时间放一个真实请求试一次，线路其实可用时能立刻恢复。',
    });
  }
  if (!input.attempts.length && !ok) {
    fixes.push({
      title: '这次请求没有任何尝试记录',
      detail: 'proxy_attempts 里没有行：要么尝试在落库前就被拦下，要么失败记录没有写进这张表。现在的页面只读尝试表，所以这条请求看起来「什么都没发生」。',
    });
  }
  return {steps, fixes, internalReasons};
};
