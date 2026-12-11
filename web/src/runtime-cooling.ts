// 「探测与观测」的选路冷却视图：从 gate.decision 事件里还原「哪把 Key 在什么时候被选路判为故障」。
//
// 线上没有独立的冷却事件：冷却既不写 channel.state，gateway_cooldowns 也不留历史，
// 所以这一段只能从选路事件的候选快照反推 —— candidates[].state === 'failed' 就是
// 规划器当时把这条线路当成不可用的唯一证据（见 internal/gateway/engine.go 的
// candidateState）。因此这里的结论一律叫「被判为故障」，不叫「冷却中」：前者是记录
// 事实，后者是推断。
//
// 纯函数，不依赖 React；页面只负责渲染。
import type {ObservabilityEvent} from './api.ts';

export type GateCandidate = {channelId: number; tokenId: number; eligible: boolean; reason: string; state: string; cooldownUntil?: string};

export type GateEvent = ObservabilityEvent & {kind: 'gate.decision'};

const asRecord = (value: unknown): Record<string, unknown> => (value && typeof value === 'object' ? value as Record<string, unknown> : {});
const asNumber = (value: unknown) => (typeof value === 'number' && Number.isFinite(value) ? value : 0);
const asString = (value: unknown) => (typeof value === 'string' ? value : '');

export const isGateEvent = (event: ObservabilityEvent): event is GateEvent => event.kind === 'gate.decision';

// 候选快照按后端写入的形状解析；坏数据（字段缺失、类型不对）一律跳过，不猜。
export const gateCandidates = (event: ObservabilityEvent): GateCandidate[] => {
  const raw = asRecord(event.fields).candidates;
  if (!Array.isArray(raw)) return [];
  const items: GateCandidate[] = [];
  for (const item of raw) {
    const candidate = asRecord(item);
    const tokenId = asNumber(candidate.tokenId);
    if (!tokenId) continue;
    items.push({
      channelId: asNumber(candidate.channelId),
      tokenId,
      eligible: candidate.eligible === true,
      reason: asString(candidate.reason),
      state: asString(candidate.state),
      cooldownUntil: asString(candidate.cooldownUntil) || undefined,
    });
  }
  return items;
};

export const gateRouteId = (event: ObservabilityEvent) => asNumber(asRecord(event.fields).routeId);

// 这次选路里被判为故障的 Key（去重）。no_candidate 的事件本身没有 tokenId，只能看候选。
export const failedTokens = (event: ObservabilityEvent): number[] =>
  [...new Set(gateCandidates(event).filter(candidate => candidate.state === 'failed').map(candidate => candidate.tokenId))];

export type CoolingWindow = {
  tokenId: number;
  from: number;
  to: number;
  // 这一段里把这把 Key 判为故障的选路次数。
  events: number;
  // 其中「全挂兜底放行」与「没有可用线路」的次数：兜底放行未必失败，但都是异常。
  fallbacks: number;
  noCandidate: number;
  firstId: number;
  lastId: number;
  sampleRequestId: string;
  models: string[];
  routes: number[];
  protocols: string[];
};

// 相邻两次判故障的间隔不超过 gapMs 就并成一段：冷却本身有间隔，20 分钟以内
// 断断续续的判故障在读者眼里是同一件事。
export const COOLING_GAP_MS = 20 * 60_000;

export const coolingWindows = (events: ObservabilityEvent[], gapMs = COOLING_GAP_MS): CoolingWindow[] => {
  const byToken = new Map<number, CoolingWindow[]>();
  const ordered = events.filter(isGateEvent).map(event => ({event, at: Date.parse(event.at)})).filter(item => Number.isFinite(item.at)).sort((a, b) => a.at - b.at || a.event.id - b.event.id);
  for (const {event, at} of ordered) {
    for (const tokenId of failedTokens(event)) {
      const windows = byToken.get(tokenId) || [];
      const last = windows[windows.length - 1];
      const routeId = gateRouteId(event);
      const open = last && at - last.to <= gapMs && at >= last.from;
      const window: CoolingWindow = open ? last : {
        tokenId, from: at, to: at, events: 0, fallbacks: 0, noCandidate: 0, firstId: event.id, lastId: event.id,
        sampleRequestId: '', models: [], routes: [], protocols: [],
      };
      if (!open) windows.push(window);
      window.to = Math.max(window.to, at);
      window.events++;
      window.lastId = event.id;
      if (event.outcome === 'degraded_fallback') window.fallbacks++;
      if (event.outcome === 'no_candidate') window.noCandidate++;
      if (!window.sampleRequestId && event.requestId && event.outcome !== 'chosen') window.sampleRequestId = event.requestId;
      if (event.model && !window.models.includes(event.model)) window.models.push(event.model);
      if (routeId && !window.routes.includes(routeId)) window.routes.push(routeId);
      if (event.protocol && !window.protocols.includes(event.protocol)) window.protocols.push(event.protocol);
      byToken.set(tokenId, windows);
    }
  }
  return [...byToken.values()].flat();
};

export type TokenCooling = {
  tokenId: number;
  events: number;
  fallbacks: number;
  noCandidate: number;
  windows: CoolingWindow[];
};

export const coolingByToken = (events: ObservabilityEvent[], gapMs = COOLING_GAP_MS): Map<number, TokenCooling> => {
  const windows = coolingWindows(events, gapMs);
  const result = new Map<number, TokenCooling>();
  for (const window of windows) {
    const item = result.get(window.tokenId) || {tokenId: window.tokenId, events: 0, fallbacks: 0, noCandidate: 0, windows: []};
    item.events += window.events;
    item.fallbacks += window.fallbacks;
    item.noCandidate += window.noCandidate;
    item.windows.push(window);
    result.set(window.tokenId, item);
  }
  return result;
};

// 兜底放行的去向：同一次请求先兜底放行、再没有可用线路，就是「兜底也没救回来」。
// 只能按请求号配对；没有请求号的选路（管理端预演）不参与。
export const fallbackOutcomes = (events: ObservabilityEvent[]) => {
  const byRequest = new Map<string, {fallback: boolean; noCandidate: boolean}>();
  for (const event of events) {
    if (!isGateEvent(event) || !event.requestId) continue;
    const item = byRequest.get(event.requestId) || {fallback: false, noCandidate: false};
    if (event.outcome === 'degraded_fallback') item.fallback = true;
    if (event.outcome === 'no_candidate') item.noCandidate = true;
    byRequest.set(event.requestId, item);
  }
  let fallbacks = 0;
  let rescued = 0;
  let abandoned = 0;
  for (const item of byRequest.values()) {
    if (!item.fallback) continue;
    fallbacks++;
    if (item.noCandidate) abandoned++;
    else rescued++;
  }
  return {fallbacks, rescued, abandoned};
};
