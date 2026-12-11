// 运行概览的纯计算层：把各页面已经在读的接口结果折算成概览要展示的口径。
//
// 与 log-view.ts / consumption.ts 同一约定：不依赖 React 与 fetch，api.ts 只做类型
// 引用（运行时不会加载它），因此 `node --test` 可以直接 import 验证口径。
//
// 一条贯穿全文件的规则：**未加载 ≠ 空**。所有入参为 undefined 表示"这个接口还没
// 返回"，此时既不能算进统计，也不能据此得出"一切正常"的结论；只有明确的空数组
// 才代表"确实没有"。

import type {
  BillingSyncAccount,
  ConsumptionDay,
  ConsumptionReport,
  DownstreamKey,
  KeySources,
  PoolOverview,
  PoolSourceSummary,
  ProbeFlowKeySummary,
  RequestPage,
  Route,
  Site,
} from './api';
import { pauseSummary, usd } from './consumption.ts';
import { poolModelState, poolState } from './pool-status.ts';

export const TRAFFIC_WINDOW_MS = 24 * 60 * 60 * 1000;
export const EXPIRY_SOON_MS = 7 * 24 * 60 * 60 * 1000;

// 结果确定的失败 / 未知 / 进行中 / 已取消四类。成功率的分母只含"已结束且结果确定"
// 的请求（成功 + 失败）：结果未知的请求既不能算成功也不能算失败，混进分母会把
// 成功率写成"看起来还行"的假数字。
const FAILED = new Set(['upstream_error', 'stream_interrupted', 'rejected', 'no_candidate']);
const UNKNOWN = new Set(['outcome_unknown', 'interrupted']);

export type Tone = 'ok' | 'warn' | 'bad';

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

// —— 上游来源树：站点 → 账号 → 上游 Key ——

export type SourceSummary = {
  sites: number;
  accounts: number;
  tokens: number;
  disabledSites: number;
  disabledAccounts: number;
  disabledTokens: number;
  withoutKey: number;
  sitesWithoutAccount: number;
  accountsWithoutToken: number;
};

export function sourceSummary(sources?: KeySources): SourceSummary {
  const out: SourceSummary = {
    sites: 0, accounts: 0, tokens: 0,
    disabledSites: 0, disabledAccounts: 0, disabledTokens: 0,
    withoutKey: 0, sitesWithoutAccount: 0, accountsWithoutToken: 0,
  };
  for (const site of sources?.sites ?? []) {
    out.sites++;
    if (!site.enabled) out.disabledSites++;
    const accounts = site.accounts ?? [];
    if (!accounts.length) out.sitesWithoutAccount++;
    for (const account of accounts) {
      out.accounts++;
      if (!account.enabled) out.disabledAccounts++;
      const tokens = account.tokens ?? [];
      if (!tokens.length) out.accountsWithoutToken++;
      for (const token of tokens) {
        out.tokens++;
        if (!token.enabled) out.disabledTokens++;
        if (!token.hasKey) out.withoutKey++;
      }
    }
  }
  return out;
}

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
  /** 模型列表只取第一页（每页上限 50）：true 时上面的三档计数只覆盖前 50 个。 */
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
  for (const model of models) {
    const tone = poolModelState(model.state).tone;
    if (tone === 'ready') out.ready++;
    else if (tone === 'blocked') out.blocked++;
    else out.unverified++;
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
  sampled: number;
  partial: boolean;
  succeeded: number;
  failed: number;
  unknown: number;
  running: number;
  cancelled: number;
  successRate: number | null;
  failures: TrafficFailure[];
};

export function trafficSummary(page?: RequestPage): TrafficSummary {
  const items = page?.items ?? [];
  const out: TrafficSummary = {
    total: page?.total ?? 0, sampled: items.length, partial: false,
    succeeded: 0, failed: 0, unknown: 0, running: 0, cancelled: 0,
    successRate: null, failures: [],
  };
  const codes: string[] = [];
  for (const item of items) {
    if (item.status === 'succeeded') out.succeeded++;
    else if (FAILED.has(item.status)) { out.failed++; codes.push(item.errorCode || '—'); }
    else if (UNKNOWN.has(item.status)) out.unknown++;
    else if (item.status === 'running') out.running++;
    else if (item.status === 'cancelled') out.cancelled++;
  }
  out.partial = out.total > out.sampled;
  const decided = out.succeeded + out.failed;
  out.successRate = decided ? out.succeeded / decided : null;
  out.failures = countBy(codes).slice(0, 3);
  return out;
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
  traffic?: RequestPage;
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
    if (disabled.length) add('warn', 'site-disabled', `${disabled.length} 个站点已停用`, nameList(disabled.map(site => site.name)), '/upstream', '去处理');
    const noAccount = input.sites.filter(site => site.accountCount === 0);
    if (noAccount.length) add('warn', 'site-no-account', `${noAccount.length} 个站点还没有账号`, nameList(noAccount.map(site => site.name)), '/upstream', '去配置');
    const noKey = input.sites.filter(site => site.accountCount > 0 && site.keyCount === 0);
    if (noKey.length) add('warn', 'site-no-key', `${noKey.length} 个站点还没有上游 Key`, nameList(noKey.map(site => site.name)), '/upstream', '去配置');
  }

  // 上游账号 / Key
  if (input.sources) {
    const accounts: string[] = [];
    const tokens: string[] = [];
    const keyless: string[] = [];
    for (const site of input.sources.sites ?? []) {
      for (const account of site.accounts ?? []) {
        if (!account.enabled) accounts.push(`${site.name} / ${account.name}`);
        for (const token of account.tokens ?? []) {
          const label = `${site.name} / ${account.name} / ${token.name}`;
          if (!token.enabled) tokens.push(label);
          if (!token.hasKey) keyless.push(label);
        }
      }
    }
    if (keyless.length) add('bad', 'token-no-key', `${keyless.length} 把上游 Key 没有密钥`, nameList(keyless), '/upstream', '去补全');
    if (accounts.length) add('warn', 'account-disabled', `${accounts.length} 个账号已停用`, nameList(accounts), '/upstream', '去处理');
    if (tokens.length) add('warn', 'token-disabled', `${tokens.length} 把上游 Key 已停用`, nameList(tokens), '/upstream', '去处理');
  }

  // 自动模型池的来源侧
  if (input.pool) {
    const pool = poolSummary(input.pool);
    const sources = input.pool.sources ?? [];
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
      add('info', 'pool-maintain-off', `${pool.autoMaintainOff} 把上游 Key 未开启自动维护或探测`, '这些 Key 的模型目录与探测证据不会自动更新', '/upstream', '去设置');
    }
    const blockedModels = (input.pool.models ?? []).filter(model => poolModelState(model.state).tone === 'blocked');
    if (blockedModels.length) {
      const reasons = [...new Set(blockedModels.map(model => poolModelState(model.state).detail))].slice(0, 2);
      const scope = pool.partial ? '（按前 50 个模型统计）' : '';
      add('warn', 'pool-model-blocked', `${blockedModels.length} 个模型受阻${scope}`, `${nameList(blockedModels.map(model => model.name))}：${reasons.join('、')}`, '/routing', '去查看');
    }
    if (pool.unverified) {
      add('info', 'pool-model-unverified', `${pool.unverified} 个模型尚未验证${pool.partial ? '（按前 50 个模型统计）' : ''}`, '还没有当前凭证上的有效探测证据，暂不参与选路', '/routing', '去查看');
    }
  }

  // 模型入口
  if (input.routes) {
    const routes = routeSummary(input.routes);
    if (routes.withoutChannel) add('bad', 'route-empty', `${routes.withoutChannel} 个模型入口没有可用通道`, '请求这些模型会直接落到"无候选"', '/routing', '去查看');
    if (routes.disabled) add('warn', 'route-disabled', `${routes.disabled} 个模型入口已停用`, nameList(input.routes.filter(route => !route.enabled).map(route => route.name)), '/routing', '去处理');
  }

  // 分发 Key
  if (input.keys) {
    const keys = keySummary(input.keys, input.now);
    const names = (pick: (key: DownstreamKey) => boolean) => nameList(input.keys!.filter(pick).map(key => key.name));
    if (keys.revoked) add('bad', 'key-revoked', `${keys.revoked} 把分发 Key 已吊销`, names(key => key.revoked), '/routing?tab=keys', '去处理');
    if (keys.expired) add('bad', 'key-expired', `${keys.expired} 把分发 Key 已过期`, names(key => expiry(key.expiresAt) != null && expiry(key.expiresAt)! <= input.now), '/routing?tab=keys', '去处理');
    if (keys.budgetExhausted) add('bad', 'key-budget', `${keys.budgetExhausted} 把分发 Key 额度已用尽`, names(key => key.budgetMicro != null && key.budgetMicro > 0 && key.usedMicro >= key.budgetMicro), '/routing?tab=keys', '去处理');
    if (keys.disabled) add('warn', 'key-disabled', `${keys.disabled} 把分发 Key 已停用`, names(key => !key.enabled && !key.revoked), '/routing?tab=keys', '去处理');
    if (keys.expiringSoon) {
      add('warn', 'key-expiring', `${keys.expiringSoon} 把分发 Key 将在 7 天内到期`, names(key => { const at = expiry(key.expiresAt); return at != null && at > input.now && at - input.now <= EXPIRY_SOON_MS; }), '/routing?tab=keys', '去处理');
    }
    if (keys.zeroBudget) add('info', 'key-zero-budget', `${keys.zeroBudget} 把分发 Key 预算为 0`, '预算 0 表示不允许任何消费，与留空（不限）不同', '/routing?tab=keys', '去查看');
    if (keys.noSecret) add('info', 'key-no-secret', `${keys.noSecret} 把旧版分发 Key 无法查看密钥`, '只能轮换后重新分发', '/routing?tab=keys', '去查看');
  }

  // 探测流程
  if (input.probe) {
    const probe = probeSummary(input.probe);
    if (probe.blocked) add('warn', 'probe-blocked', `${probe.blocked} 把上游 Key 探测被阻塞`, probe.reasons.join('、'), '/runtime', '去查看');
    if (probe.overdue) add('warn', 'probe-overdue', `${probe.overdue} 个探测任务已逾期`, '队列积压，探测证据会落后于上游目录变化', '/runtime', '去查看');
  }

  // 补账
  if (input.consumption) {
    const freshness = input.consumption.freshness;
    if (freshness.pausedAccounts > 0) {
      const paused = pausedAccounts(input.billing);
      const reason = pauseSummary(paused.map(account => account.code));
      add('bad', 'billing-paused', `${freshness.pausedAccounts} 个账号补账已暂停`, reason ? `${reason}：${nameList(paused.map(account => account.name))}` : '站点级暂停会停用该站点全部账号', '/traffic?tab=cost', '去处理');
    }
    if (freshness.pending > 0) add('info', 'billing-pending', `${freshness.pending} 条账单待补账`, '上游日志尚未入账，暂不计入金额合计', '/traffic?tab=cost', '去查看');
  }

  // 调用
  if (input.traffic) {
    const traffic = trafficSummary(input.traffic);
    const scope = traffic.partial ? `近 24 小时最近 ${traffic.sampled} 条` : `近 24 小时 ${traffic.sampled} 次调用`;
    if (traffic.failed) {
      const detail = traffic.failures.map(item => `${input.reasonText(item.code)} ×${item.count}`).join('、');
      add(traffic.successRate != null && traffic.successRate < 0.8 ? 'bad' : 'warn', 'traffic-failed', `${scope}中有 ${traffic.failed} 次失败`, detail, '/traffic?tab=requests', '去查看');
    }
    if (traffic.unknown) add('warn', 'traffic-unknown', `${scope}中有 ${traffic.unknown} 次结果未知`, '请求已发出但没有收到可判定的响应，是否计费同样未知', '/traffic?tab=requests', '去查看');
  }

  // Array.prototype.sort 是稳定排序：同一严重程度内保持上面的检查顺序。
  return issues.sort((a, b) => toneRank[a.tone] - toneRank[b.tone]);
}
