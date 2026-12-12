// 运行概览的纯计算层：把各页面已经在读的接口结果折算成概览要展示的口径。
//
// 与 log-view.ts / consumption.ts 同一约定：不依赖 React 与 fetch，因此 `node --test`
// 可以直接 import 验证口径。api.ts 在这里只做类型引用；request-summary.ts 会加载
// api.ts 的原因码表（纯数据，导入时不碰 DOM），分类口径因此只有一处。
//
// 一条贯穿全文件的规则：**未加载 ≠ 空**。所有入参为 undefined 表示"这个接口还没
// 返回"，此时既不能算进统计，也不能据此得出"一切正常"的结论；只有明确的空数组
// 才代表"确实没有"。
//
// 成功率只有一种算法：request-summary.ts 的 statusGroup / summaryCounts。概览页与
// 请求日志页读同一份 GET /requests/summary，所以同一个时间窗只有一个成功率。

import type {
  BillingSyncAccount,
  ConsumptionDay,
  ConsumptionReport,
  DownstreamKey,
  KeySources,
  PoolOverview,
  PoolSourceSummary,
  ProbeFlowKeySummary,
  RequestSummary,
  RequestSummaryBucket,
  Route,
  Site,
} from './api';
import { pauseSummary, usd } from './consumption.ts';
import { poolModelState, poolState } from './pool-status.ts';
import { statusGroup, successRate as rateOf, summaryCounts } from './request-summary.ts';
import { businessZoneOffsetMs } from './time.ts';

export const TRAFFIC_WINDOW_MS = 24 * 60 * 60 * 1000;
export const EXPIRY_SOON_MS = 7 * 24 * 60 * 60 * 1000;

export type Tone = 'ok' | 'warn' | 'bad' | 'info';
// KPI 卡片在加载中 / 读取失败时用 'neutral'：那不是一种健康状态。
export type KpiTone = Tone | 'neutral';

const nameList = (names: string[], max = 3) => {
  const picked = names.filter(Boolean).slice(0, max);
  const rest = names.length - picked.length;
  return picked.join('、') + (rest > 0 ? ` 等 ${names.length} 个` : '');
};

const countBy = (codes: string[]) => {
  const counts = new Map<string, number>();
  for (const code of codes) counts.set(code, (counts.get(code) ?? 0) + 1);
  return [...counts].map(([code, count]) => ({ code, count })).sort((a, b) => b.count - a.count || a.code.localeCompare(b.code));
};

// —— 分发 Key ——

export type KeySummary = {
  total: number;
  active: number;
  disabled: number;
  revoked: number;
  expired: number;
  expiringSoon: number;
  budgetExhausted: number;
  zeroBudget: number;
  noSecret: number;
};

// expiresAt 为空表示长期有效；解析不出来的值不当成"已过期"，否则一条脏数据就会
// 把正常的 Key 报成故障。
const expiry = (value: string | null | undefined) => {
  if (!value) return null;
  const at = Date.parse(value);
  return Number.isNaN(at) ? null : at;
};

export function keySummary(keys: DownstreamKey[] | undefined, now: number): KeySummary {
  const out: KeySummary = { total: 0, active: 0, disabled: 0, revoked: 0, expired: 0, expiringSoon: 0, budgetExhausted: 0, zeroBudget: 0, noSecret: 0 };
  for (const key of keys ?? []) {
    out.total++;
    const at = expiry(key.expiresAt);
    const expired = at != null && at <= now;
    if (key.revoked) out.revoked++;
    if (expired) out.expired++;
    if (at != null && at > now && at - now <= EXPIRY_SOON_MS) out.expiringSoon++;
    if (!key.enabled && !key.revoked) out.disabled++;
    // 预算 0 表示"不允许任何消费"，是配置而不是用尽；只有正预算被花光才算用尽。
    const exhausted = key.budgetMicro != null && key.budgetMicro > 0 && key.usedMicro >= key.budgetMicro;
    if (key.budgetMicro === 0) out.zeroBudget++;
    else if (exhausted) out.budgetExhausted++;
    if (!key.hasSecret) out.noSecret++;
    // "可用"按能不能真的发出请求算：停用、吊销、过期、额度用尽的 Key 都发不出去。
    if (key.enabled && !key.revoked && !expired && !exhausted) out.active++;
  }
  return out;
}

// —— 模型入口（路由） ——

export type RouteSummary = { total: number; enabled: number; disabled: number; managed: number; withoutChannel: number };

export function routeSummary(routes?: Route[]): RouteSummary {
  const out: RouteSummary = { total: 0, enabled: 0, disabled: 0, managed: 0, withoutChannel: 0 };
  for (const route of routes ?? []) {
    out.total++;
    if (route.managed) out.managed++;
    if (route.enabled) {
      out.enabled++;
      // 启用了却一条可用通道都没有：下游按模型请求时必然落到"无候选"。
      if (!(route.channels ?? []).some(channel => !channel.disabled)) out.withoutChannel++;
    } else {
      out.disabled++;
    }
  }
  return out;
}

// —— 自动模型池 ——

export type PoolSummary = {
  total: number;
  managed: number;
  ready: number;
  unverified: number;
  blocked: number;
  /** 模型名单只取第一页（每页上限 50）：只影响名单类文案；后端给了 stateCounts 时三档计数是全量精确值。 */
  partial: boolean;
  sources: number;
  withoutKey: number;
  autoMaintainOff: number;
  discoveryErrors: number;
  blockedSources: { reason: string; count: number }[];
};

export function poolSummary(pool?: PoolOverview): PoolSummary {
  const models = pool?.models ?? [];
  const sources = pool?.sources ?? [];
  const out: PoolSummary = {
    total: pool?.total ?? 0, managed: pool?.managedModels ?? 0,
    ready: 0, unverified: 0, blocked: 0, partial: false,
    sources: sources.length, withoutKey: 0, autoMaintainOff: 0, discoveryErrors: 0, blockedSources: [],
  };
  const count = (state: string, amount: number) => {
    const tone = poolModelState(state).tone;
    if (tone === 'ready') out.ready += amount;
    else if (tone === 'blocked') out.blocked += amount;
    else out.unverified += amount;
  };
  // stateCounts 描述的是 total 那一整份结果（reach 拆分之后、分页之前），所以三档是
  // 全量精确值；旧后端没给时才退回按当前页的模型名单数。
  if (pool?.stateCounts) {
    for (const [state, amount] of Object.entries(pool.stateCounts)) {
      if (Number.isFinite(amount) && amount > 0) count(state, amount);
    }
  } else {
    for (const model of models) count(model.state, 1);
  }
  out.partial = out.total > models.length;
  const blocked: string[] = [];
  for (const source of sources) {
    if (!source.hasKey) out.withoutKey++;
    if (source.active && (!source.enabled || !source.autoProbe)) out.autoMaintainOff++;
    if (source.lastError) out.discoveryErrors++;
    // 只报"有明确原因阻止选路"的运行态原因；"尚未核验"是同步前的正常状态，
    // 报成异常会让刚接入的站点看起来像故障。
    if (source.active && source.runtimeReason && poolState(source.runtimeReason).tone === 'blocked') blocked.push(source.runtimeReason);
  }
  out.blockedSources = countBy(blocked).map(item => ({ reason: item.code, count: item.count }));
  return out;
}

// —— 调用（近 24 小时） ——

export type TrafficFailure = { code: string; count: number };

export type TrafficSummary = {
  total: number;
  succeeded: number;
  failed: number;
  unknown: number;
  running: number;
  cancelled: number;
  successRate: number | null;
  failures: TrafficFailure[];
  /** 已结束请求的总耗时分位（含首字等待）；没有样本时是 null，不是 0。 */
  p50: number | null;
  p95: number | null;
  switched: number;
};

// reasons 是后端对"带 errorCode 的全部请求"的聚合（失败与结果未知都算），这里只能
// 取前 3 个；它不按状态拆分，所以某个原因可能来自结果未知的请求。
const topReasons = (reasons: RequestSummaryBucket[] | undefined) =>
  [...(reasons ?? [])]
    .filter(bucket => bucket.name && bucket.count > 0)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))
    .slice(0, 3)
    .map(bucket => ({ code: bucket.name, count: bucket.count }));

export function trafficSummary(summary?: RequestSummary): TrafficSummary {
  const counts = summaryCounts(summary?.byStatus);
  const duration = summary?.durationMs;
  const sampled = !!duration && duration.sampled > 0;
  return {
    total: summary?.total ?? 0,
    succeeded: counts.ok,
    failed: counts.failed,
    unknown: counts.unknown,
    running: counts.running,
    cancelled: counts.cancelled,
    successRate: rateOf(counts),
    failures: topReasons(summary?.reasons),
    p50: sampled ? duration.p50 : null,
    p95: sampled ? duration.p95 : null,
    switched: summary?.switched ?? 0,
  };
}

export type TrafficToneInput = Pick<TrafficSummary, 'succeeded' | 'failed' | 'unknown' | 'successRate'>;

const finishedOf = (stats: TrafficToneInput) => stats.succeeded + stats.failed + stats.unknown;

// 样本太少的成功率没有统计意义：「2 条里 1 条失败」不该报成严重。
const trafficSevere = (stats: TrafficToneInput) =>
  finishedOf(stats) >= 5 && stats.successRate != null && stats.successRate < 0.8;

export function trafficTone(stats: TrafficToneInput): Tone {
  const finished = finishedOf(stats);
  if (finished === 0) return stats.unknown > 0 ? 'warn' : 'ok';
  if (trafficSevere(stats)) return 'bad';
  if ((stats.successRate ?? 1) < 0.95 || stats.unknown > 0) return 'warn';
  return 'ok';
}

// —— 探测流程 ——

export type ProbeSummary = { keys: number; blocked: number; overdue: number; queue: number; reasons: string[] };

export function probeSummary(keys?: ProbeFlowKeySummary[]): ProbeSummary {
  const list = keys ?? [];
  const out: ProbeSummary = { keys: list.length, blocked: 0, overdue: 0, queue: 0, reasons: [] };
  const reasons: string[] = [];
  for (const key of list) {
    out.queue += key.queueLen;
    out.overdue += key.overdueCount;
    if (key.blockedBy) { out.blocked++; reasons.push(key.blockedByText || key.blockedBy); }
  }
  out.reasons = [...new Set(reasons.filter(Boolean))].slice(0, 3);
  return out;
}

// —— 补账 ——

export type PausedAccount = { name: string; code: string };

export function pausedAccounts(accounts?: BillingSyncAccount[]): PausedAccount[] {
  return (accounts ?? []).filter(account => account.paused)
    .map(account => ({ name: `${account.siteName || '站点 #' + account.siteId} / ${account.accountName || '账号 #' + account.accountId}`, code: account.lastError }));
}

// —— 近 7 天费用柱 ——

export type DayBar = {
  day: string;
  label: string;
  /** null 表示上游没有给出金额：留空，不按 0 画。 */
  value: number | null;
  text: string;
  requests: number;
  pending: number;
  state: string;
  /** 0–1，相对窗口内最大的一天。 */
  ratio: number;
};

export function dayBars(days: ConsumptionDay[]): DayBar[] {
  // 概览的柱子与金额页同口径：合计 = 业务 + 探测，否则同一天两页会画出不同高度。
  const parsed = days.map(day => {
    const raw = day.combinedActualUsd ?? day.actualUsd;
    const numeric = raw == null || raw.trim() === '' ? NaN : Number(raw);
    const value = Number.isFinite(numeric) && numeric >= 0 ? numeric : null;
    return { day, value };
  });
  const maximum = Math.max(0, ...parsed.map(item => item.value ?? 0));
  return parsed.map(({ day, value }) => ({
    day: day.day,
    label: day.day.slice(5),
    value,
    text: usd(day.combinedActualUsd ?? day.actualUsd),
    requests: day.requests,
    pending: day.pending,
    state: day.state,
    ratio: maximum > 0 && value != null ? value / maximum : 0,
  }));
}

// —— 深链：一次点击到证据（docs/console-ia.md §6.2） ——
// 只拼目标页面真正读取的查询参数；页面不支持任何筛选时保留原来的根链接。
//   /upstream  siteId（选中站点）、segment=keys（调用 Key 管理）
//   /routing   只读 tab=keys（跳转到 /keys），没有可用筛选 → 保留根链接
//   /runtime   tokenId（选中一把 Key 的诊断）
//   /requests  time / from / status / errorCode / keyId …
//   /cost      costSiteId …（整站查询参数都带 cost 前缀）

const withQuery = (path: string, params: Record<string, string | number | undefined>) => {
  const query = new URLSearchParams();
  for (const [name, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') query.set(name, String(value));
  }
  const text = query.toString();
  return text ? `${path}?${text}` : path;
};

const upstreamLink = (siteId?: number, segment?: 'keys') => withQuery('/upstream', { siteId, segment });

// 请求日志页的时间预设只有 全部 / 1h / 6h / 今天 / 7d / 自定义，没有「近 24 小时」。
// 用自定义起点还原概览的同一段窗口；from 按业务时区写成墙上时钟，页面的
// datetime-local 输入与筛选标签才认得（带时区的 ISO 串会被当成非法值清空）。
const wallClockMinute = (instant: number) => {
  if (!Number.isFinite(instant)) return '';
  const shifted = new Date(instant + businessZoneOffsetMs());
  const pad = (value: number) => String(value).padStart(2, '0');
  return `${shifted.getUTCFullYear()}-${pad(shifted.getUTCMonth() + 1)}-${pad(shifted.getUTCDate())}T${pad(shifted.getUTCHours())}:${pad(shifted.getUTCMinutes())}`;
};

const requestsLink = (now: number, status?: string) =>
  withQuery('/requests', { time: 'custom', from: wallClockMinute(now - TRAFFIC_WINDOW_MS), status });

const runtimeLink = (tokenId?: number) => withQuery('/runtime', { tokenId });

const costLink = (siteId?: number) => withQuery('/cost', { costSiteId: siteId });

// 状态筛选只收一个值：取该组里数量最多的那个状态，数量相同按状态名保证稳定。
const topStatus = (byStatus: RequestSummaryBucket[] | undefined, group: 'failed' | 'unknown') =>
  [...(byStatus ?? [])]
    .filter(bucket => bucket.count > 0 && statusGroup(bucket.name) === group)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))[0]?.name;

// —— 需要关注 ——

export type IssueTone = 'bad' | 'warn' | 'info';

export type Issue = { key: string; tone: IssueTone; title: string; detail?: string; to?: string; action?: string };

export type IssueInput = {
  now: number;
  database?: string;
  sites?: Site[];
  sources?: KeySources;
  routes?: Route[];
  keys?: DownstreamKey[];
  pool?: PoolOverview;
  probe?: ProbeFlowKeySummary[];
  billing?: BillingSyncAccount[];
  traffic?: RequestSummary;
  consumption?: ConsumptionReport;
  /** 原因码 → 中文说明（调用方传入，避免这里加载 api.ts）。 */
  reasonText: (code: string) => string;
};

const toneRank: Record<IssueTone, number> = { bad: 0, warn: 1, info: 2 };

export function buildIssues(input: IssueInput): Issue[] {
  const issues: Issue[] = [];
  const add = (tone: IssueTone, key: string, title: string, detail?: string, to?: string, action?: string) => {
    if (issues.some(issue => issue.key === key)) return;
    issues.push({ key, tone, title, detail: detail || undefined, to, action });
  };

  if (input.database && input.database !== 'ready') {
    add('bad', 'database', '存储未就绪', `数据库状态：${input.database}`);
  }

  // 站点
  if (input.sites) {
    const disabled = input.sites.filter(site => !site.enabled);
    if (disabled.length) add('info', 'site-disabled', `${disabled.length} 个站点已停用`, nameList(disabled.map(site => site.name)), upstreamLink(disabled[0].id), '去处理');
    const noAccount = input.sites.filter(site => site.accountCount === 0);
    if (noAccount.length) add('warn', 'site-no-account', `${noAccount.length} 个站点还没有账号`, nameList(noAccount.map(site => site.name)), upstreamLink(noAccount[0].id), '去配置');
    const noKey = input.sites.filter(site => site.accountCount > 0 && site.keyCount === 0);
    if (noKey.length) add('warn', 'site-no-key', `${noKey.length} 个站点还没有上游 Key`, nameList(noKey.map(site => site.name)), upstreamLink(noKey[0].id), '去配置');
  }

  // 上游账号 / Key
  if (input.sources) {
    const accounts: string[] = [];
    const tokens: string[] = [];
    const keyless: string[] = [];
    // 第一个受影响的站点：深链只带一个 siteId，所以取列表里最先出现的那一个。
    let accountSite: number | undefined;
    let tokenSite: number | undefined;
    let keylessSite: number | undefined;
    for (const site of input.sources.sites ?? []) {
      for (const account of site.accounts ?? []) {
        if (!account.enabled) { accounts.push(`${site.name} / ${account.name}`); accountSite ??= site.id; }
        for (const token of account.tokens ?? []) {
          const label = `${site.name} / ${account.name} / ${token.name}`;
          if (!token.enabled) { tokens.push(label); tokenSite ??= site.id; }
          if (!token.hasKey) { keyless.push(label); keylessSite ??= site.id; }
        }
      }
    }
    if (keyless.length) add('bad', 'token-no-key', `${keyless.length} 把上游 Key 没有密钥`, nameList(keyless), upstreamLink(keylessSite, 'keys'), '去补全');
    if (accounts.length) add('info', 'account-disabled', `${accounts.length} 个账号已停用`, nameList(accounts), upstreamLink(accountSite), '去处理');
    if (tokens.length) add('info', 'token-disabled', `${tokens.length} 把上游 Key 已停用`, nameList(tokens), upstreamLink(tokenSite, 'keys'), '去处理');
  }

  // 自动模型池的来源侧
  if (input.pool) {
    const pool = poolSummary(input.pool);
    const sources = input.pool.sources ?? [];
    const models = input.pool.models ?? [];
    // 三档计数有 stateCounts 时是全量；名单永远只有当前这一页。
    const exact = input.pool.stateCounts != null;
    const label = (source: PoolSourceSummary) => `${source.siteName || '未知站点'} / ${source.accountName || '未知账号'} / ${source.tokenName || 'Key #' + source.tokenId}`;
    const errored = sources.filter(source => source.lastError);
    if (errored.length) {
      const reasons = [...new Set(errored.map(source => input.reasonText(source.lastError)))].slice(0, 2);
      add('bad', 'pool-discovery', `${errored.length} 把上游 Key 模型发现失败`, nameList(errored.map(label)) + `：${reasons.join('；')}`, '/routing', '去查看');
    }
    if (pool.blockedSources.length) {
      const total = pool.blockedSources.reduce((sum, item) => sum + item.count, 0);
      const detail = pool.blockedSources.map(item => `${input.reasonText(item.reason)} ×${item.count}`).join('、');
      add('bad', 'pool-blocked-source', `${total} 把上游 Key 当前不可参与选路`, detail, '/routing', '去查看');
    }
    if (pool.autoMaintainOff) {
      const first = sources.find(source => source.active && (!source.enabled || !source.autoProbe));
      add('info', 'pool-maintain-off', `${pool.autoMaintainOff} 把上游 Key 未开启自动维护或探测`, '这些 Key 的模型目录与探测证据不会自动更新', upstreamLink(first?.siteId, 'keys'), '去设置');
    }
    const blockedModels = models.filter(model => poolModelState(model.state).tone === 'blocked');
    if (pool.blocked) {
      const reasons = [...new Set(blockedModels.map(model => poolModelState(model.state).detail))].slice(0, 2);
      const names = blockedModels.map(model => model.name);
      const scope = pool.partial && pool.blocked > names.length ? `（名单只含前 ${models.length} 个模型）` : '';
      const detail = names.length ? `${nameList(names)}：${reasons.join('、')}` : '受阻的模型不在当前这一页名单里';
      add('warn', 'pool-model-blocked', `${pool.blocked} 个模型受阻${scope}`, detail, '/routing', '去查看');
    }
    if (pool.unverified) {
      const listed = models.filter(model => poolModelState(model.state).tone === 'unverified').length;
      // 计数本身不是全量时（旧后端没有 stateCounts）必须写明范围；名单类文案才看 partial。
      const scope = !exact && pool.partial ? `（按前 ${models.length} 个模型统计）` : '';
      add('info', 'pool-model-unverified', `${pool.unverified} 个模型尚未验证${scope}`, '还没有当前凭证上的有效探测证据，暂不参与选路', '/routing', '去查看');
    }
  }

  // 模型入口
  if (input.routes) {
    const routes = routeSummary(input.routes);
    if (routes.withoutChannel) add('bad', 'route-empty', `${routes.withoutChannel} 个模型入口没有可用通道`, '请求这些模型会直接落到"无候选"', '/routing', '去查看');
    if (routes.disabled) add('info', 'route-disabled', `${routes.disabled} 个模型入口已停用`, nameList(input.routes.filter(route => !route.enabled).map(route => route.name)), '/routing', '去处理');
  }

  // 分发 Key（/keys 页没有任何查询参数：保留原来的跳转链接）
  if (input.keys) {
    const keys = keySummary(input.keys, input.now);
    const names = (pick: (key: DownstreamKey) => boolean) => nameList(input.keys!.filter(pick).map(key => key.name));
    if (keys.revoked) add('info', 'key-revoked', `${keys.revoked} 把分发 Key 已吊销`, names(key => key.revoked), '/routing?tab=keys', '去处理');
    if (keys.expired) add('bad', 'key-expired', `${keys.expired} 把分发 Key 已过期`, names(key => expiry(key.expiresAt) != null && expiry(key.expiresAt)! <= input.now), '/routing?tab=keys', '去处理');
    if (keys.budgetExhausted) add('bad', 'key-budget', `${keys.budgetExhausted} 把分发 Key 额度已用尽`, names(key => key.budgetMicro != null && key.budgetMicro > 0 && key.usedMicro >= key.budgetMicro), '/routing?tab=keys', '去处理');
    if (keys.disabled) add('info', 'key-disabled', `${keys.disabled} 把分发 Key 已停用`, names(key => !key.enabled && !key.revoked), '/routing?tab=keys', '去处理');
    if (keys.expiringSoon) {
      add('warn', 'key-expiring', `${keys.expiringSoon} 把分发 Key 将在 7 天内到期`, names(key => { const at = expiry(key.expiresAt); return at != null && at > input.now && at - input.now <= EXPIRY_SOON_MS; }), '/routing?tab=keys', '去处理');
    }
    if (keys.zeroBudget) add('info', 'key-zero-budget', `${keys.zeroBudget} 把分发 Key 预算为 0`, '预算 0 表示不允许任何消费，与留空（不限）不同', '/routing?tab=keys', '去查看');
    if (keys.noSecret) add('info', 'key-no-secret', `${keys.noSecret} 把旧版分发 Key 无法查看密钥`, '只能轮换后重新分发', '/routing?tab=keys', '去查看');
  }

  // 探测流程
  if (input.probe) {
    const probe = probeSummary(input.probe);
    if (probe.blocked) add('warn', 'probe-blocked', `${probe.blocked} 把上游 Key 探测被阻塞`, probe.reasons.join('、'), runtimeLink(input.probe.find(key => key.blockedBy)?.tokenId), '去查看');
    if (probe.overdue) add('warn', 'probe-overdue', `${probe.overdue} 个探测任务已逾期`, '队列积压，探测证据会落后于上游目录变化', runtimeLink(input.probe.find(key => key.overdueCount > 0)?.tokenId), '去查看');
  }

  // 补账
  if (input.consumption) {
    const freshness = input.consumption.freshness;
    if (freshness.pausedAccounts > 0) {
      const paused = pausedAccounts(input.billing);
      const reason = pauseSummary(paused.map(account => account.code));
      add('bad', 'billing-paused', `${freshness.pausedAccounts} 个账号补账已暂停`, reason ? `${reason}：${nameList(paused.map(account => account.name))}` : '站点级暂停会停用该站点全部账号', costLink(input.billing?.find(account => account.paused)?.siteId), '去处理');
    }
    // 金额页没有「待补账」筛选：保留根链接。
    if (freshness.pending > 0) add('info', 'billing-pending', `${freshness.pending} 条账单待补账`, '上游日志尚未入账，暂不计入金额合计', '/cost', '去查看');
  }

  // 调用
  if (input.traffic) {
    const traffic = trafficSummary(input.traffic);
    const scope = `近 24 小时 ${traffic.total} 次调用`;
    if (traffic.failed) {
      const detail = traffic.failures.map(item => `${input.reasonText(item.code)} ×${item.count}`).join('、');
      add(trafficSevere(traffic) ? 'bad' : 'warn', 'traffic-failed', `${scope}中有 ${traffic.failed} 次失败`, detail, requestsLink(input.now, topStatus(input.traffic.byStatus, 'failed')), '去查看');
    }
    if (traffic.unknown) add('warn', 'traffic-unknown', `${scope}中有 ${traffic.unknown} 次结果未知`, '请求已发出但没有收到可判定的响应，是否计费同样未知', requestsLink(input.now, topStatus(input.traffic.byStatus, 'unknown') ?? 'outcome_unknown'), '去查看');
  }

  // Array.prototype.sort 是稳定排序：同一严重程度内保持上面的检查顺序。
  return issues.sort((a, b) => toneRank[a.tone] - toneRank[b.tone]);
}
