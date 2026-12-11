// 「探测与观测」四个视图共用的数据层。
//
// 一次拉齐：Key 总览、线路状态、今日额度、观测汇总、选路事件、线路状态迁移、
// 额度暂停/恢复事件、探测事件与调度决策。所有查询都挂在 ['probe-flow'] / ['observability']
// 两个根键上，页面点「刷新」时一次失效。
//
// 事件接口按游标分页（每页最多 1000 条），这里循环翻页直到取完或达到页数上限；
// 达到上限还没取完就带上 truncated，页面必须把「统计不完整」写在明面上。
import {useQuery} from '@tanstack/react-query';
import {
  api, observability,
  type ObservabilityBudget, type ObservabilityChannel, type ObservabilityEvent, type ObservabilityEventsPage,
  type ProbeFlowKeySummary, type ProbeFlowOverview, type ProbeFlowTimeline, type ProbeFlowTimelineItem,
} from '../../api';
import {logRangeMs, observabilityEventsQuery, probeFlowTimelineQuery, type LogRange} from '../../probeFlowText';
import {refreshEvery} from '../../refresh';

const EVENT_PAGE = 1000;
const GATE_MAX_PAGES = 6;
const TRANSITION_MAX_PAGES = 4;
const BUDGET_MAX_PAGES = 2;
const TIMELINE_LIMIT = 1000;

export type EventBundle = {items: ObservabilityEvent[]; truncated: boolean};

const fetchEvents = async (kind: string, from: string, to: string, maxPages: number): Promise<EventBundle> => {
  const items: ObservabilityEvent[] = [];
  let cursor = '';
  let truncated = false;
  for (let page = 0; page < maxPages; page++) {
    const data = await observability<ObservabilityEventsPage>('/observability/events?' + observabilityEventsQuery({kind, from, to, cursor: cursor || undefined, limit: EVENT_PAGE}));
    items.push(...data.items);
    cursor = data.nextCursor;
    if (!cursor) break;
    if (page === maxPages - 1) truncated = true;
  }
  return {items, truncated};
};

// 探测事件与调度决策合并成一条时间线，接口一次最多给 1000 条（两者合计）。按小时看，
// 线上平均一百多条一小时，所以 6 小时以内按 1 小时切块、24 小时按 2 小时切块，
// 每块都能取全；7 天按 6 小时切块，块内仍会超过 1000 条，结果不完整，由页面写明。
const probeChunks = (range: LogRange, anchor: number) => {
  const total = logRangeMs[range];
  const hour = 3_600_000;
  const size = range === '7d' ? 6 * hour : range === '24h' ? 2 * hour : hour;
  const chunks: {from: string; to: string}[] = [];
  for (let end = anchor; end > anchor - total; end -= size) {
    chunks.push({from: new Date(Math.max(anchor - total, end - size)).toISOString(), to: new Date(end).toISOString()});
  }
  return chunks;
};

export type ProbeBundle = {items: ProbeFlowTimelineItem[]; truncated: boolean};

// 同时最多发 3 个：线上这类查询一次要几秒，全并发会把库压住，逐个发又太慢。
const mapLimited = async <T, R>(list: T[], limit: number, task: (item: T) => Promise<R>): Promise<R[]> => {
  const results: R[] = new Array(list.length);
  let next = 0;
  const worker = async () => {
    for (;;) {
      const index = next++;
      if (index >= list.length) return;
      results[index] = await task(list[index]);
    }
  };
  await Promise.all(Array.from({length: Math.min(limit, list.length)}, worker));
  return results;
};

const fetchProbeItems = async (range: LogRange, anchor: number): Promise<ProbeBundle> => {
  const pages = await mapLimited(probeChunks(range, anchor), 3, chunk => api<ProbeFlowTimeline>('/probe-flow/timeline?' + probeFlowTimelineQuery({from: chunk.from, to: chunk.to, limit: TIMELINE_LIMIT})));
  // 切块的边界时间两边都算，同一条记录可能落进相邻两块；按「类型 + 事件号」去重。
  const seen = new Set<string>();
  const items: ProbeFlowTimelineItem[] = [];
  for (const item of pages.flatMap(page => page.items)) {
    const key = `${item.kind}:${item.id}`;
    if (seen.has(key)) continue;
    seen.add(key);
    items.push(item);
  }
  return {items, truncated: pages.some(page => page.items.length >= TIMELINE_LIMIT)};
};

// 不拉 /observability/summary：它只有 1h / 24h / 7d 三档，和页面选的时间范围对不上，
// 同一个页面会出现「没有可用线路 83」和漏斗里「5」两个数。顶部指标一律用范围内的事件自己数。
export const useRuntimeData = (range: LogRange, anchor: number) => {
  const from = new Date(anchor - logRangeMs[range]).toISOString();
  const to = new Date(anchor).toISOString();
  const overview = useQuery({queryKey: ['probe-flow', 'overview'], queryFn: () => api<ProbeFlowOverview>('/probe-flow/overview'), refetchInterval: refreshEvery.runtime});
  const channels = useQuery({queryKey: ['observability', 'channels'], queryFn: () => observability<{items: ObservabilityChannel[]}>('/observability/channels'), refetchInterval: refreshEvery.runtime});
  const budget = useQuery({queryKey: ['observability', 'budget'], queryFn: () => observability<ObservabilityBudget>('/observability/budget?day=today'), refetchInterval: refreshEvery.runtime});
  const gate = useQuery({queryKey: ['observability', 'events', 'gate.decision', from, to], queryFn: () => fetchEvents('gate.decision', from, to, GATE_MAX_PAGES), refetchInterval: refreshEvery.runtime});
  const transitions = useQuery({queryKey: ['observability', 'events', 'channel.state', from, to], queryFn: () => fetchEvents('channel.state', from, to, TRANSITION_MAX_PAGES), refetchInterval: refreshEvery.runtime});
  const pauses = useQuery({queryKey: ['observability', 'events', 'budget.pause', from, to], queryFn: () => fetchEvents('budget.pause', from, to, BUDGET_MAX_PAGES), refetchInterval: refreshEvery.runtime});
  const resumes = useQuery({queryKey: ['observability', 'events', 'budget.resume', from, to], queryFn: () => fetchEvents('budget.resume', from, to, BUDGET_MAX_PAGES), refetchInterval: refreshEvery.runtime});
  const probes = useQuery({queryKey: ['probe-flow', 'timeline', 'all', range, from, to], queryFn: () => fetchProbeItems(range, anchor), refetchInterval: refreshEvery.runtime});

  const keys: ProbeFlowKeySummary[] = overview.data?.keys || [];
  const lines = channels.data?.items || [];
  const budgetEvents = [...(pauses.data?.items || []), ...(resumes.data?.items || [])];
  return {
    from, to, fromMs: Date.parse(from), toMs: Date.parse(to),
    keys, lines, budget,
    gate: gate.data?.items || [], gateTruncated: !!gate.data?.truncated,
    transitions: transitions.data?.items || [], transitionsTruncated: !!transitions.data?.truncated,
    budgetEvents,
    probeItems: probes.data?.items || [], probesTruncated: !!probes.data?.truncated,
    // 事件类查询要扫整段时间，在线上可能要十几秒；页面不能等它们全部到齐才出东西，
    // 所以把「轻的」（Key、线路、额度）与「重的」（事件）分开报状态，各面板各自显示骨架屏。
    pending: {gate: gate.isPending, transitions: transitions.isPending, probes: probes.isPending, budget: budget.isPending},
    loading: overview.isPending || channels.isPending,
    error: overview.error || channels.error || gate.error || transitions.error || probes.error,
    updatedAt: Math.max(gate.dataUpdatedAt || 0, transitions.dataUpdatedAt || 0, probes.dataUpdatedAt || 0, channels.dataUpdatedAt || 0),
  };
};

export type RuntimeData = ReturnType<typeof useRuntimeData>;
