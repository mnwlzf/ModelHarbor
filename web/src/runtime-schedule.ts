// 「探测与观测 · 调度与额度」的纯逻辑：优先级车道、跳过原因、无效探测排行、连探、
// 暂停标记是否属实。数据来自 /probe-flow/timeline（探测事件与调度决策）、
// /probe-flow/overview（排队）与 /observability/budget（今日额度）。
import type {ObservabilityBudgetItem, ObservabilityEvent, ProbeFlowKeySummary, ProbeFlowTimelineItem} from './api.ts';
import {probeReasonLabel, probeTierLabel} from './probeFlowText.ts';

// 调度优先级：与后端 scheduler 的车道一致（P0 最高）。没有事件的档位也保留，
// 读者要看到「这一档今天没有工作」而不是它消失了。
export const tierOrder = ['manual', 'recovery', 'revalidation', 'discovery', 'bootstrap'] as const;
export const tierPriority: Record<string, string> = {manual: 'P0', recovery: 'P1', revalidation: 'P2', discovery: 'P3', bootstrap: 'P4'};

export type TierLane = {
  tier: string;
  priority: string;
  label: string;
  probes: number;
  passed: number;
  failed: number;
  retry: number;
  reserved: number;
  skipped: number;
};

export const tierLanes = (items: ProbeFlowTimelineItem[]): TierLane[] => {
  const lanes = new Map<string, TierLane>();
  const lane = (tier: string) => {
    const key = tier || 'unknown';
    let item = lanes.get(key);
    if (!item) lanes.set(key, item = {tier: key, priority: tierPriority[key] || '—', label: probeTierLabel(key), probes: 0, passed: 0, failed: 0, retry: 0, reserved: 0, skipped: 0});
    return item;
  };
  for (const tier of tierOrder) lane(tier);
  for (const item of items) {
    const target = lane(item.tier);
    if (item.kind === 'decision') {
      if (item.decision === 'skipped') target.skipped++;
      else if (item.decision) target.reserved++;
      continue;
    }
    target.probes++;
    if (item.status === 'passed') target.passed++;
    else if (item.status === 'failed') target.failed++;
    else if (item.status === 'retry') target.retry++;
  }
  const rank = (tier: string) => (tierOrder as readonly string[]).indexOf(tier);
  return [...lanes.values()].sort((a, b) => (rank(a.tier) < 0 ? 99 : rank(a.tier)) - (rank(b.tier) < 0 ? 99 : rank(b.tier)));
};

export type SkipReason = {reason: string; label: string; count: number};

export const skipReasons = (items: ProbeFlowTimelineItem[]): SkipReason[] => {
  const counts = new Map<string, number>();
  for (const item of items) {
    if (item.kind !== 'decision' || item.decision !== 'skipped') continue;
    const reason = item.reason || '（未记录）';
    counts.set(reason, (counts.get(reason) || 0) + 1);
  }
  return [...counts.entries()].map(([reason, count]) => ({reason, label: reason === '（未记录）' ? reason : probeReasonLabel(reason), count})).sort((a, b) => b.count - a.count);
};

const isAuthRejected = (item: ProbeFlowTimelineItem) => item.httpStatus === 403 || item.errorCode === 'upstream_auth_rejected';

export type WasteRow = {
  tokenId: number;
  tokenName: string;
  probes: number;
  failed: number;
  passed: number;
  authRejected: number;
  tokens: number;
  costed: number;
  rejectedToday?: number;
  advice: string;
};

// 无效探测排行：按探测次数排。同一把 Key 的 token 与金额来自探测事件本身，
// 今日被拦次数来自 /observability/budget，两者是不同口径，页面分开显示。
export const wasteRanking = (items: ProbeFlowTimelineItem[], budget: ObservabilityBudgetItem[] = []): WasteRow[] => {
  const budgetByToken = new Map(budget.map(item => [item.tokenId, item]));
  const rows = new Map<number, WasteRow>();
  for (const item of items) {
    if (item.kind !== 'event' || !item.tokenId) continue;
    const row = rows.get(item.tokenId) || {tokenId: item.tokenId, tokenName: item.tokenName || `Key #${item.tokenId}`, probes: 0, failed: 0, passed: 0, authRejected: 0, tokens: 0, costed: 0, advice: ''};
    row.probes++;
    if (item.status === 'passed') row.passed++;
    if (item.status === 'failed' || item.status === 'retry') row.failed++;
    if (isAuthRejected(item)) row.authRejected++;
    row.tokens += (item.inputTokens || 0) + (item.outputTokens || 0);
    if (item.costSource === 'actual' && item.costUsd) row.costed++;
    rows.set(item.tokenId, row);
  }
  return [...rows.values()].map(row => {
    const rejectedToday = budgetByToken.get(row.tokenId)?.rejected;
    let advice = '正常';
    if (row.probes >= 3 && row.passed === 0) advice = row.authRejected ? '连续凭证被拒：先去上游核验凭证' : '一次都没通过：先查上游状态';
    else if (row.probes >= 3 && row.authRejected * 2 > row.probes) advice = '403 占多数：按 Key 级故障处理';
    return {...row, rejectedToday, advice};
  }).sort((a, b) => b.probes - a.probes || b.authRejected - a.authRejected);
};

export type Burst = {from: number; to: number; count: number; models: number; authRejected: number};

// 连探：同一把 Key 在两分钟间隔内连续发出的探测。调度器在逐条确认一个不会恢复的
// 故障时就是这个形态——一次连探扫的是多条线路，不是同一个模型的重试。
export const probeBursts = (items: ProbeFlowTimelineItem[], tokenId: number, gapMs = 120_000, minCount = 5): Burst[] => {
  const probes = items.filter(item => item.kind === 'event' && item.tokenId === tokenId)
    .map(item => ({at: Date.parse(item.at), model: item.model, auth: isAuthRejected(item)}))
    .filter(item => Number.isFinite(item.at))
    .sort((a, b) => a.at - b.at);
  const bursts: Burst[] = [];
  let current: {from: number; to: number; models: Set<string>; auth: number; count: number} | null = null;
  for (const probe of probes) {
    if (current && probe.at - current.to <= gapMs) {
      current.to = probe.at;
      current.count++;
      current.models.add(probe.model);
      if (probe.auth) current.auth++;
      continue;
    }
    if (current && current.count >= minCount) bursts.push({from: current.from, to: current.to, count: current.count, models: current.models.size, authRejected: current.auth});
    current = {from: probe.at, to: probe.at, models: new Set([probe.model]), auth: probe.auth ? 1 : 0, count: 1};
  }
  if (current && current.count >= minCount) bursts.push({from: current.from, to: current.to, count: current.count, models: current.models.size, authRejected: current.auth});
  return bursts;
};

export type PauseState = {tokenId: number; pausedAt: string; resumedAt: string; probesAfterPause: number};

// 暂停标记是否属实：最近一次 budget.pause 之后如果还有探测，说明标记没清或者
// 限额已经改了，页面必须把「标记」和「实际是否在探测」分开显示。
export const pauseStates = (budgetEvents: ObservabilityEvent[], items: ProbeFlowTimelineItem[]): PauseState[] => {
  const byToken = new Map<number, {pausedAt: string; resumedAt: string}>();
  const ordered = [...budgetEvents].sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || a.id - b.id);
  for (const event of ordered) {
    if (!event.tokenId) continue;
    const state = byToken.get(event.tokenId) || {pausedAt: '', resumedAt: ''};
    if (event.kind === 'budget.pause') state.pausedAt = event.at;
    if (event.kind === 'budget.resume') state.resumedAt = event.at;
    byToken.set(event.tokenId, state);
  }
  const result: PauseState[] = [];
  for (const [tokenId, state] of byToken) {
    if (!state.pausedAt) continue;
    const pausedMs = Date.parse(state.pausedAt);
    const probesAfterPause = items.filter(item => item.kind === 'event' && item.tokenId === tokenId && Date.parse(item.at) > pausedMs).length;
    result.push({tokenId, pausedAt: state.pausedAt, resumedAt: state.resumedAt, probesAfterPause});
  }
  return result.sort((a, b) => Date.parse(b.pausedAt) - Date.parse(a.pausedAt));
};

export type QueueSummary = {
  queue: number;
  overdue: number;
  keysWithOverdue: number;
  blocked: {label: string; count: number}[];
};

export const queueSummary = (keys: ProbeFlowKeySummary[]): QueueSummary => {
  const blocked = new Map<string, number>();
  for (const key of keys) {
    const label = key.blockedByText?.trim() || (key.blockedBy ? key.blockedBy : '无');
    blocked.set(label, (blocked.get(label) || 0) + 1);
  }
  return {
    queue: keys.reduce((sum, key) => sum + key.queueLen, 0),
    overdue: keys.reduce((sum, key) => sum + key.overdueCount, 0),
    keysWithOverdue: keys.filter(key => key.overdueCount > 0).length,
    blocked: [...blocked.entries()].map(([label, count]) => ({label, count})).sort((a, b) => b.count - a.count),
  };
};

// 最近几小时与之前相比的探测强度：额度放开之后最直观的变化就是这个比值。
export const probePace = (items: ProbeFlowTimelineItem[], now: number, recentHours = 3, previousHours = 8) => {
  const recentFrom = now - recentHours * 3_600_000;
  const previousFrom = recentFrom - previousHours * 3_600_000;
  let recent = 0;
  let previous = 0;
  for (const item of items) {
    if (item.kind !== 'event') continue;
    const at = Date.parse(item.at);
    if (at > recentFrom) recent++;
    else if (at > previousFrom) previous++;
  }
  return {recent, previous, recentHours, previousHours, ratio: previous > 0 ? recent / previous * (previousHours / recentHours) : 0};
};
