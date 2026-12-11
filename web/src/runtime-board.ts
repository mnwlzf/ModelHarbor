// 「探测与观测 · 态势大盘」的纯逻辑：站点健康矩阵、需要处理、24 小时故障时间带。
//
// 大盘回答三件事：现在哪里坏了、影响多大、同一时刻是不是多个站点一起坏。
// 全部由已有接口的数据聚合而来，不新增后端字段；口径写在每个函数的注释里。
import type {ObservabilityChannel, ObservabilityEvent, ProbeFlowKeySummary, ProbeFlowTimelineItem, RequestSummary} from './api.ts';
import {failedTokens, gateCandidates, isGateEvent, type TokenCooling} from './runtime-cooling.ts';
import type {OverviewCounts} from './runtime-overview.ts';
import {plainChannelReasonLabel, plainChannelState, plainKeyState, type PlainKeyState, type PlainTone} from './runtime-plain.ts';

export const protocolLetter: Record<string, string> = {chat: 'C', messages: 'M', responses: 'R', gemini: 'G'};
export const protocolShort: Record<string, string> = {chat: 'Chat', messages: 'Messages', responses: 'Responses', gemini: 'Gemini'};

const toneRank: Record<PlainTone, number> = {act: 0, wait: 1, ok: 2};
const isProbe = (item: ProbeFlowTimelineItem) => item.kind === 'event';
const isAuthRejected = (item: ProbeFlowTimelineItem) => item.httpStatus === 403 || item.errorCode === 'upstream_auth_rejected';

export type LineCell = {
  protocol: string;
  letter: string;
  state: string;
  tone: PlainTone;
  label: string;
  reason: string;
  lastFailureAt: string;
};

export type MatrixKey = {
  key: ProbeFlowKeySummary;
  state: PlainKeyState;
  lines: LineCell[];
  failedLines: number;
  cooling?: TokenCooling;
  // 这段时间里这条线路状态来回变化的次数：抖动高说明它在反复好坏。
  flaps: number;
  probeTotal: number;
  probeFailed: number;
  probeAuthRejected: number;
  // 最近一次「额度耗尽暂停」之后还在不在探测：标记没清但照常探测就是假暂停。
  pausedAt: string;
  probesAfterPause: number;
};

export type MatrixSite = {
  siteId: number;
  siteName: string;
  keys: MatrixKey[];
  failedLines: number;
  coolingEvents: number;
};

export type BoardInput = {
  keys: ProbeFlowKeySummary[];
  lines: ObservabilityChannel[];
  cooling: Map<number, TokenCooling>;
  transitions: ObservabilityEvent[];
  probeItems: ProbeFlowTimelineItem[];
  budgetEvents: ObservabilityEvent[];
};

// 站点 → Key → 线路三层的当前状态。站点按「故障线路数、被判故障的选路次数」排，
// 同一个站点里需要处理的 Key 排前面。
export const siteMatrix = (input: BoardInput): MatrixSite[] => {
  const linesByToken = new Map<number, ObservabilityChannel[]>();
  for (const line of input.lines) {
    const list = linesByToken.get(line.tokenId) || [];
    list.push(line);
    linesByToken.set(line.tokenId, list);
  }
  const flaps = new Map<number, number>();
  for (const event of input.transitions) flaps.set(event.tokenId, (flaps.get(event.tokenId) || 0) + 1);
  const probes = new Map<number, {total: number; failed: number; auth: number; times: number[]}>();
  for (const item of input.probeItems) {
    if (!isProbe(item) || !item.tokenId) continue;
    const stat = probes.get(item.tokenId) || {total: 0, failed: 0, auth: 0, times: []};
    stat.total++;
    if (item.status === 'failed' || item.status === 'retry') stat.failed++;
    if (isAuthRejected(item)) stat.auth++;
    const at = Date.parse(item.at);
    if (Number.isFinite(at)) stat.times.push(at);
    probes.set(item.tokenId, stat);
  }
  const paused = new Map<number, string>();
  for (const event of input.budgetEvents) {
    if (event.kind !== 'budget.pause' || !event.tokenId) continue;
    const at = Date.parse(event.at);
    const previous = Date.parse(paused.get(event.tokenId) || '');
    if (Number.isFinite(at) && (!Number.isFinite(previous) || at > previous)) paused.set(event.tokenId, event.at);
  }

  const sites = new Map<number, MatrixSite>();
  for (const key of input.keys) {
    const cells: LineCell[] = (linesByToken.get(key.tokenId) || [])
      .map(line => {
        const plain = plainChannelState(line.state);
        return {protocol: line.protocol, letter: protocolLetter[line.protocol] || '?', state: line.state, tone: plain.tone, label: plain.label, reason: line.reason ? plainChannelReasonLabel(line.reason) : '', lastFailureAt: line.lastFailureAt || ''};
      })
      .sort((a, b) => (a.letter > b.letter ? 1 : a.letter < b.letter ? -1 : 0));
    const probe = probes.get(key.tokenId);
    const pausedAt = paused.get(key.tokenId) || '';
    const pausedMs = Date.parse(pausedAt);
    const item: MatrixKey = {
      key,
      state: plainKeyState(key),
      lines: cells,
      failedLines: cells.filter(cell => cell.tone === 'act').length,
      cooling: input.cooling.get(key.tokenId),
      flaps: flaps.get(key.tokenId) || 0,
      probeTotal: probe?.total || 0,
      probeFailed: probe?.failed || 0,
      probeAuthRejected: probe?.auth || 0,
      pausedAt,
      probesAfterPause: probe && Number.isFinite(pausedMs) ? probe.times.filter(at => at > pausedMs).length : 0,
    };
    const site = sites.get(key.siteId) || {siteId: key.siteId, siteName: key.siteName || '未知站点', keys: [], failedLines: 0, coolingEvents: 0};
    site.keys.push(item);
    site.failedLines += item.failedLines;
    site.coolingEvents += item.cooling?.events || 0;
    sites.set(key.siteId, site);
  }
  const list = [...sites.values()];
  for (const site of list) site.keys.sort((a, b) => toneRank[a.state.tone] - toneRank[b.state.tone] || b.failedLines - a.failedLines || (b.cooling?.events || 0) - (a.cooling?.events || 0) || a.key.tokenId - b.key.tokenId);
  return list.sort((a, b) => b.failedLines - a.failedLines || b.coolingEvents - a.coolingEvents || a.siteName.localeCompare(b.siteName, 'zh-CN'));
};

export type Attention = {
  key: string;
  tone: PlainTone;
  title: string;
  detail: string;
  impact: string;
  tokenIds: number[];
  weight: number;
  // 最早发生时间（RFC3339）；页面按业务时区渲染。
  sinceAt?: string;
};

// 同名 Key 分在不同站点时，只写名字读者分不清是哪一把（线上就有两把 fast*8）；
// 重名时带上站点名。
export const keyLabels = (keys: ProbeFlowKeySummary[]): Map<number, string> => {
  const counts = new Map<string, number>();
  for (const key of keys) counts.set(key.tokenName, (counts.get(key.tokenName) || 0) + 1);
  const labels = new Map<number, string>();
  for (const key of keys) {
    const plain = key.tokenName || `Key #${key.tokenId}`;
    labels.set(key.tokenId, (counts.get(key.tokenName) || 0) > 1 ? `${key.siteName} / ${plain}` : plain);
  }
  return labels;
};

// 「需要处理」按影响排序，不按时间排序。每一类只留一条，Key 名单挂在 tokenIds 上，
// 页面可以点进去看。
export const attentionItems = (input: BoardInput & {gate: ObservabilityEvent[]}): Attention[] => {
  const items: Attention[] = [];
  const matrix = siteMatrix(input).flatMap(site => site.keys);
  const labels = keyLabels(matrix.map(item => item.key));
  const name = (tokenId: number) => labels.get(tokenId) || `Key #${tokenId}`;

  // 1. 被判故障并且真的影响了请求：没有可用线路（503）或兜底放行。
  const hurting = matrix.filter(item => item.cooling && (item.cooling.noCandidate > 0 || item.cooling.fallbacks > 0))
    .sort((a, b) => (b.cooling?.noCandidate || 0) - (a.cooling?.noCandidate || 0));
  if (hurting.length) {
    const noCandidate = hurting.reduce((sum, item) => sum + (item.cooling?.noCandidate || 0), 0);
    const fallbacks = hurting.reduce((sum, item) => sum + (item.cooling?.fallbacks || 0), 0);
    items.push({
      key: 'cooling', tone: 'act',
      title: `${hurting.length} 把 Key 被选路判为故障，期间 ${noCandidate} 次请求没有可用线路`,
      detail: hurting.slice(0, 3).map(item => `${name(item.key.tokenId)} ${item.cooling?.noCandidate || 0} 次无线路 / ${item.cooling?.fallbacks || 0} 次兜底`).join('；') + (hurting.length > 3 ? ` 等 ${hurting.length} 把` : ''),
      impact: `这些请求返回 503；另有 ${fallbacks} 次兜底放行`,
      tokenIds: hurting.map(item => item.key.tokenId),
      weight: 1000 + noCandidate,
    });
  }

  // 2. 当前故障的线路，按「协议 + 原因」合并：同一时刻多把 Key 的同一协议一起坏，
  //    多半是站点或上游的问题，不是每把 Key 各坏各的。
  const failed = new Map<string, {protocol: string; reason: string; tokenIds: number[]; since: string}>();
  for (const item of matrix) {
    for (const line of item.lines) {
      if (line.tone !== 'act') continue;
      const id = `${line.protocol}|${line.reason}`;
      const group = failed.get(id) || {protocol: line.protocol, reason: line.reason, tokenIds: [], since: ''};
      group.tokenIds.push(item.key.tokenId);
      if (line.lastFailureAt && (!group.since || Date.parse(line.lastFailureAt) < Date.parse(group.since))) group.since = line.lastFailureAt;
      failed.set(id, group);
    }
  }
  for (const group of [...failed.values()].sort((a, b) => b.tokenIds.length - a.tokenIds.length)) {
    items.push({
      key: `line-${group.protocol}-${group.reason}`, tone: 'act',
      title: `${group.tokenIds.length} 把 Key 的 ${protocolShort[group.protocol] || group.protocol} 线路故障${group.reason ? `：${group.reason}` : ''}`,
      detail: group.tokenIds.slice(0, 4).map(name).join('、') + (group.tokenIds.length > 4 ? ` 等 ${group.tokenIds.length} 把` : ''),
      // 起始时间原样交给页面按业务时区渲染，这里不做时区换算。
      impact: '恢复后自动重新启用', sinceAt: group.since || undefined,
      tokenIds: group.tokenIds,
      weight: 500 + group.tokenIds.length,
    });
  }

  // 3. 探测全部失败的 Key：一次都没通过，继续探只是在烧额度。
  const allFailed = matrix.filter(item => item.probeTotal >= 3 && item.probeFailed === item.probeTotal)
    .sort((a, b) => b.probeTotal - a.probeTotal);
  if (allFailed.length) {
    items.push({
      key: 'probe-all-failed', tone: 'wait',
      title: `${allFailed.length} 把 Key 的探测全部失败`,
      detail: allFailed.slice(0, 3).map(item => `${name(item.key.tokenId)} ${item.probeTotal} 次${item.probeAuthRejected ? `（403 × ${item.probeAuthRejected}）` : ''}`).join('；'),
      impact: '没有任何一次通过，继续探测只是消耗额度',
      tokenIds: allFailed.map(item => item.key.tokenId),
      weight: 300 + allFailed.reduce((sum, item) => sum + item.probeTotal, 0),
    });
  }

  // 4. 假暂停：额度耗尽的标记还在，但之后仍在探测。
  const stale = matrix.filter(item => item.pausedAt && item.probesAfterPause > 0);
  if (stale.length) {
    items.push({
      key: 'stale-pause', tone: 'wait',
      title: `${stale.length} 把 Key 仍带「额度耗尽暂停」标记，但之后仍在探测`,
      detail: stale.map(item => `${name(item.key.tokenId)} 暂停后探测 ${item.probesAfterPause} 次`).join('；'),
      impact: '标记与实际状态不一致，读者会以为探测停了',
      tokenIds: stale.map(item => item.key.tokenId),
      weight: 200 + stale.length,
    });
  }

  // 5. 已停用却还在排队/探测的 Key。
  const disabled = matrix.filter(item => item.key.blockedBy === 'disabled');
  if (disabled.length) {
    items.push({
      key: 'disabled', tone: 'wait',
      title: `${disabled.length} 把 Key 已停用`,
      detail: '停用的 Key 不参与转发；不需要的话可以关掉自动维护，避免继续占用探测额度',
      impact: '不影响正常转发',
      tokenIds: disabled.map(item => item.key.tokenId),
      weight: 100 + disabled.length,
    });
  }
  return items.sort((a, b) => b.weight - a.weight);
};

export type Ribbon = {key: string; label: string; buckets: number[]; total: number; peak: number};

// 每条线路在窗口内的状态区间：从当前状态往回，用 channel.state 的 from → to 还原。
// 没有任何迁移的线路整段都是当前状态。
const lineSegments = (line: ObservabilityChannel, transitions: ObservabilityEvent[], from: number, to: number) => {
  const own = transitions.filter(event => event.tokenId === line.tokenId && event.protocol === line.protocol)
    .map(event => ({at: Date.parse(event.at), to: event.outcome, from: typeof event.fields?.from === 'string' ? event.fields.from : ''}))
    .filter(item => Number.isFinite(item.at) && item.at >= from && item.at <= to)
    .sort((a, b) => a.at - b.at);
  const segments: {from: number; to: number; state: string}[] = [];
  let cursor = from;
  let state = own.length ? own[0].from || line.state : line.state;
  for (const item of own) {
    if (item.at > cursor) segments.push({from: cursor, to: item.at, state});
    cursor = item.at;
    state = item.to || state;
  }
  if (cursor < to) segments.push({from: cursor, to, state});
  return segments;
};

// 故障时间带：每个站点一行，每格是这一格时间里处于故障状态的线路数；最后一行是
// 请求侧（没有可用线路 / 兜底放行）的次数。同一列多个站点一起变红 = 站点级问题。
export const failureRibbons = (input: BoardInput & {gate: ObservabilityEvent[]; from: number; to: number; bucketMs: number}): {sites: Ribbon[]; requests: Ribbon; bucketMs: number} => {
  const size = Math.max(1, Math.ceil((input.to - input.from) / input.bucketMs));
  const index = (at: number) => Math.min(size - 1, Math.max(0, Math.floor((at - input.from) / input.bucketMs)));
  const siteOfToken = new Map(input.keys.map(key => [key.tokenId, key.siteId]));
  const siteName = new Map(input.keys.map(key => [key.siteId, key.siteName || '未知站点']));
  const buckets = new Map<number, number[]>();
  const bucket = (siteId: number) => {
    let list = buckets.get(siteId);
    if (!list) buckets.set(siteId, list = new Array(size).fill(0));
    return list;
  };
  for (const line of input.lines) {
    const siteId = siteOfToken.get(line.tokenId);
    if (siteId === undefined) continue;
    for (const segment of lineSegments(line, input.transitions, input.from, input.to)) {
      if (segment.state !== 'failed') continue;
      const list = bucket(siteId);
      for (let i = index(segment.from); i <= index(Math.max(segment.from, segment.to - 1)); i++) list[i]++;
    }
  }
  const requests = new Array(size).fill(0);
  for (const event of input.gate) {
    if (!isGateEvent(event) || event.outcome === 'chosen') continue;
    const at = Date.parse(event.at);
    if (!Number.isFinite(at)) continue;
    requests[index(at)]++;
  }
  const ribbon = (key: string, label: string, list: number[]): Ribbon => ({key, label, buckets: list, total: list.reduce((sum, value) => sum + value, 0), peak: list.reduce((peak, value) => Math.max(peak, value), 0)});
  const sites = [...buckets.entries()].map(([siteId, list]) => ribbon(`site-${siteId}`, siteName.get(siteId) || '未知站点', list)).sort((a, b) => b.total - a.total || a.label.localeCompare(b.label, 'zh-CN'));
  return {sites, requests: ribbon('requests', '请求侧异常', requests), bucketMs: input.bucketMs};
};

export type Kpi = {key: string; label: string; value: string; sub: string; tone: PlainTone};

const percent = (part: number, total: number) => (total > 0 ? `${((part / total) * 100).toFixed(1)}%` : '—');

// 顶部六个数，全部按所选时间范围来：请求成功率来自 /requests/summary（真实请求口径），
// 选路异常来自这段时间的选路事件，探测数来自这段时间的探测事件，线路是当前状态，
// 只有额度是「今天」的口径（接口只给今天）。不用 /observability/summary：它只有
// 1h / 24h / 7d 三档，和页面选的范围对不上，混用会让「没有可用线路」和漏斗对不上数。
export const boardKpis = (input: {requests?: RequestSummary; gate: ObservabilityEvent[]; probeItems: ProbeFlowTimelineItem[]; lines: ObservabilityChannel[]; budget?: {used: number; rejected: number}; gateTruncated?: boolean; probesTruncated?: boolean; gatePending?: boolean; probesPending?: boolean}): Kpi[] => {
  const requests = input.requests;
  const total = requests?.total || 0;
  const failed = requests ? requests.byStatus.filter(bucket => bucket.name !== 'succeeded' && bucket.name !== 'running').reduce((sum, bucket) => sum + bucket.count, 0) : 0;
  let noCandidate = 0;
  let fallbacks = 0;
  for (const event of input.gate) {
    if (!isGateEvent(event)) continue;
    if (event.outcome === 'no_candidate') noCandidate++;
    else if (event.outcome === 'degraded_fallback') fallbacks++;
  }
  let probes = 0;
  let probesFailed = 0;
  for (const item of input.probeItems) {
    if (!isProbe(item)) continue;
    probes++;
    if (item.status === 'failed') probesFailed++;
  }
  const failedLines = input.lines.filter(line => line.state === 'failed').length;
  const degradedLines = input.lines.filter(line => line.state === 'degraded').length;
  const partial = input.gateTruncated ? '（统计不完整）' : '';
  // 事件还在路上时显示「—」而不是 0：「还没查到」和「确实没有」是两回事。
  const counting = input.gatePending ? '读取中' : undefined;
  return [
    {key: 'success', label: '请求成功率', value: requests ? percent(total - failed, total) : '—', sub: requests ? `${total.toLocaleString('zh-CN')} 次请求，${failed} 次失败` : '读取中', tone: failed ? 'act' : 'ok'},
    {key: 'nocandidate', label: '没有可用线路', value: counting ? '—' : String(noCandidate), sub: counting || `这些请求返回 503${partial}`, tone: noCandidate ? 'act' : 'ok'},
    {key: 'fallback', label: '兜底放行', value: counting ? '—' : String(fallbacks), sub: counting || `所有线路都不可用时临时放行${partial}`, tone: fallbacks ? 'wait' : 'ok'},
    {key: 'lines', label: '线路（现在）', value: `${input.lines.length}`, sub: `故障 ${failedLines} · 降级 ${degradedLines} · 正常 ${input.lines.length - failedLines - degradedLines}`, tone: failedLines ? 'act' : degradedLines ? 'wait' : 'ok'},
    {key: 'probes', label: '探测', value: input.probesPending ? '—' : String(probes), sub: input.probesPending ? '读取中' : `失败 ${probesFailed}${input.probesTruncated ? '（统计不完整）' : ''}`, tone: probesFailed > probes / 2 ? 'wait' : 'ok'},
    {key: 'budget', label: '今日探测额度', value: input.budget ? input.budget.used.toLocaleString('zh-CN') : '—', sub: input.budget ? `今天被拦 ${input.budget.rejected.toLocaleString('zh-CN')} 次` : '读取中', tone: 'ok'},
  ];
};

// Key 列表顶部那句话：没选中 Key 时故事线没有数据，改用共用数据来数。
export const windowCounts = (input: {probeItems: ProbeFlowTimelineItem[]; gate: ObservabilityEvent[]; lines: ObservabilityChannel[]}): OverviewCounts => {
  let checks = 0;
  let checksFailed = 0;
  for (const item of input.probeItems) {
    if (!isProbe(item)) continue;
    checks++;
    if (item.status === 'failed') checksFailed++;
  }
  let noCandidate = 0;
  let fallbacks = 0;
  for (const event of input.gate) {
    if (!isGateEvent(event)) continue;
    if (event.outcome === 'no_candidate') noCandidate++;
    if (event.outcome === 'degraded_fallback') fallbacks++;
  }
  const linesFailed = input.lines.filter(line => line.state === 'failed').length;
  const linesDegraded = input.lines.filter(line => line.state === 'degraded').length;
  // 换线路重试（degrade.retry）没有单独取，四个视图共用数据时这一项恒为 0。
  return {checks, checksFailed, linesFailed, linesDegraded, noCandidate, fallbacks, retries: 0, problems: checksFailed + noCandidate};
};

// 选路时实际可选的渠道数：路由配置上有几条渠道，和这段时间里真正被放行的有几条，
// 两者之差就是「有替补但用不上」。
export type RouteAvailability = {
  routeId: number;
  decisions: number;
  channels: number;
  eligibleChannels: number;
  excluded: Record<string, number>;
  noCandidate: number;
  fallbacks: number;
  single: boolean;
};

export const routeAvailability = (gate: ObservabilityEvent[]): RouteAvailability[] => {
  const routes = new Map<number, RouteAvailability & {eligible: Set<number>; seen: Set<number>}>();
  for (const event of gate) {
    if (!isGateEvent(event)) continue;
    const candidates = gateCandidates(event);
    if (!candidates.length) continue;
    const routeId = Number((event.fields as {routeId?: unknown})?.routeId) || 0;
    const item = routes.get(routeId) || {routeId, decisions: 0, channels: 0, eligibleChannels: 0, excluded: {}, noCandidate: 0, fallbacks: 0, single: false, eligible: new Set<number>(), seen: new Set<number>()};
    item.decisions++;
    if (event.outcome === 'no_candidate') item.noCandidate++;
    if (event.outcome === 'degraded_fallback') item.fallbacks++;
    for (const candidate of candidates) {
      item.seen.add(candidate.channelId);
      if (candidate.eligible) item.eligible.add(candidate.channelId);
      else if (candidate.reason) item.excluded[candidate.reason] = (item.excluded[candidate.reason] || 0) + 1;
    }
    routes.set(routeId, item);
  }
  return [...routes.values()].map(item => ({
    routeId: item.routeId, decisions: item.decisions, channels: item.seen.size, eligibleChannels: item.eligible.size,
    excluded: item.excluded, noCandidate: item.noCandidate, fallbacks: item.fallbacks,
    // 整段时间里只有一条渠道被放行过，就是单点：它一冷却，整条路由就没有替补。
    single: item.eligible.size <= 1 && item.seen.size > 1,
  })).sort((a, b) => b.noCandidate - a.noCandidate || b.decisions - a.decisions);
};

// 一次选路里被判为故障的 Key 落在哪些站点：请求侧的异常按站点归因。
export const abnormalSites = (event: ObservabilityEvent, siteOfToken: Map<number, number>): number[] => {
  const sites = new Set<number>();
  for (const tokenId of failedTokens(event)) {
    const siteId = siteOfToken.get(tokenId);
    if (siteId !== undefined) sites.add(siteId);
  }
  if (!sites.size) {
    for (const candidate of gateCandidates(event)) {
      const siteId = siteOfToken.get(candidate.tokenId);
      if (siteId !== undefined) sites.add(siteId);
    }
  }
  return [...sites];
};
