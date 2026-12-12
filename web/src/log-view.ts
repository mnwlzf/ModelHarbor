// 调用日志页的纯展示计算：状态词典、耗时 / 速度 / 用量口径。
// 抽成独立模块是为了能在 `node --test` 里直接验证口径，不依赖浏览器渲染；
// 这里只做类型引用，运行时不再引入 api.ts，方便测试直接 import。

import type {Channel, GatewayCandidate, ProxyAttempt, ProxyRequest, Usage} from './api';
import {businessDayStart, businessZoneOffsetMs} from './time.ts';

export type StatusMeta = {label: string; color: string; timeline: string; dot: string; hint: string};

// hint 是悬浮在状态上的解释：只描述这个状态代表什么，不写排查步骤。
export const statusMeta: Record<string, StatusMeta> = {
  running: {label: '进行中', color: 'blue', timeline: 'blue', dot: '#1677ff', hint: '请求尚未结束，耗时与用量会随后续响应更新'},
  succeeded: {label: '成功', color: 'green', timeline: 'green', dot: '#16a34a', hint: '上游已完整返回响应'},
  upstream_error: {label: '上游错误', color: 'red', timeline: 'red', dot: '#d4380d', hint: '上游返回 HTTP 错误或错误报文，没有完整回答'},
  outcome_unknown: {label: '结果未知', color: 'orange', timeline: 'orange', dot: '#d97706', hint: '请求已发出但没有收到可判定的响应，是否已计费同样未知'},
  stream_interrupted: {label: '流中断', color: 'red', timeline: 'red', dot: '#d4380d', hint: '流式响应中途断开，客户端收到的内容不完整'},
  cancelled: {label: '已取消', color: 'default', timeline: 'gray', dot: '#9aa3ad', hint: '客户端在响应完成前取消'},
  no_candidate: {label: '无候选', color: 'orange', timeline: 'orange', dot: '#d97706', hint: '没有符合条件的上游候选，请求没有发往上游'},
  rejected: {label: '已拒绝', color: 'red', timeline: 'red', dot: '#d4380d', hint: '网关在进入上游前拒绝，或上游明确拒绝（如内容拦截）且不计费'},
  interrupted: {label: '进程中断', color: 'orange', timeline: 'orange', dot: '#d97706', hint: '进程重启导致记录中断，结果未知'},
};
export const statusInfo = (v: string): StatusMeta => statusMeta[v] || {label: v || '—', color: 'default', timeline: 'gray', dot: '#9aa3ad', hint: '未收录的状态'};

const protocols: Record<string, string> = {chat: 'Chat', messages: 'Messages', responses: 'Responses', gemini: 'Gemini'};
export const protocolName = (v: string) => protocols[v] || v || '—';

// 协议列显示客户端实际请求的入口路径，比协议名更容易和调用方对上。
const protocolPaths: Record<string, string> = {chat: '/v1/chat/completions', messages: '/v1/messages', responses: '/v1/responses', gemini: '/v1beta/models'};
export const protocolPath = (v: string) => protocolPaths[v] || v || '—';

export const shortNumber = (value: number | null | undefined) => (value == null ? '—' : value.toLocaleString());

// 用量列用紧凑写法：万位以下保留精确值，方便对账；更大才缩写成 K / M / B。
export function tokenText(value: number | null | undefined): string {
  if (value == null) return '—';
  if (value < 10000) return value.toLocaleString();
  if (value < 1e6) return (value / 1e3).toFixed(1) + 'K';
  if (value < 1e9) return (value / 1e6).toFixed(2) + 'M';
  return (value / 1e9).toFixed(2) + 'B';
}

// 时间列的第二行：同年只写月-日，跨年才带年份。日期按业务时区取，与第一行的
// 时钟同一时区——用浏览器本地的 getMonth() 会让非 +8 客户端把 23:30 的行写成前一天。
export function dateLabel(started: Date, now: Date = new Date()): string {
  const offset = businessZoneOffsetMs();
  const shifted = (value: Date) => new Date(value.getTime() + offset);
  const date = shifted(started);
  const pad = (n: number) => String(n).padStart(2, '0');
  const md = pad(date.getUTCMonth() + 1) + '-' + pad(date.getUTCDate());
  return date.getUTCFullYear() === shifted(now).getUTCFullYear() ? md : date.getUTCFullYear() + '-' + md;
}

export const elapsed = (ms: number) => {
  const n = Math.max(0, Math.round(ms));
  if (n < 1000) return n + ' ms';
  if (n < 10000) return (n / 1000).toFixed(2) + ' s';
  if (n < 60000) return (n / 1000).toFixed(1) + ' s';
  const seconds = Math.floor(n / 1000);
  return Math.floor(seconds / 60) + 'm ' + (seconds % 60) + 's';
};

export type Speed = {text: string; rate: number | null};

// 速度口径与 Sub2API 一致：输出 Token ÷ 总耗时（含首字等待），保留一位小数。
// 输出可能包含推理 Token；没有输出或没有耗时时不计算，显示 —。
export function speedOf(request: ProxyRequest): Speed {
  const a = request.lastAttempt;
  const matched = a?.upstreamBilling.status === 'matched';
  const output = matched ? a?.upstreamBilling.output : a?.usage.output;
  const duration = a?.durationMs ?? 0;
  const valid = output != null && output > 0 && duration > 0;
  const rate = valid ? output! * 1000 / duration : null;
  return {text: rate == null ? '—' : rate.toFixed(1), rate};
}

export type LogUsage = {source: 'ledger' | 'response' | 'none'; usage: Usage; cacheShare: string};

// 已对账的请求优先展示上游账单用量（口径与金额一致），否则用上游响应实报；
// 两者都没有时整格显示“未报告”，不把未知写成 0。
export function usageOf(request: ProxyRequest): LogUsage {
  const a = request.lastAttempt;
  const bill = a?.upstreamBilling;
  const ledger = bill?.status === 'matched';
  const usage: Usage = ledger
    ? {input: bill!.input, output: bill!.output, cacheRead: bill!.cacheRead, cacheWrite: bill!.cacheCreation, source: 'upstream_reported'}
    : a?.usage ?? request.usage;
  const {input, output, cacheRead, cacheWrite} = usage;
  const known = input != null || output != null || cacheRead != null || cacheWrite != null;
  // 缓存命中率与 Sub2API 同口径：缓存读取 ÷（普通输入 + 缓存读取 + 缓存写入）。
  // 普通输入不含缓存读写，直接拿它做分母会超过 100%，看起来像算错。
  const prompt = (input ?? 0) + (cacheRead ?? 0) + (cacheWrite ?? 0);
  const cacheShare = cacheRead != null && cacheRead > 0 && prompt > 0 ? (cacheRead / prompt * 100).toFixed(1) + '%' : '';
  return {source: !known ? 'none' : ledger ? 'ledger' : 'response', usage, cacheShare};
}

// 历史采集内核的任务状态与错误码（internal/logsync）。
const jobStatus: Record<string, {label: string; color: string; hint: string}> = {
  complete: {label: '完整', color: 'green', hint: '已遍历到末页，本范围没有遗漏'},
  partial: {label: '部分完成', color: 'orange', hint: '中途失败；已保存检查点，下次从断点续采'},
  running: {label: '采集中', color: 'blue', hint: '正在翻页'},
  pending: {label: '待采集', color: 'default', hint: '尚未开始'},
};
const jobErrors: Record<string, string> = {
  cancelled: '采集被取消',
  checkpoint_read_failed: '检查点读取失败',
  cursor_cycle: '分页游标重复，已停止以避免死循环',
  upstream_fetch_failed: '上游分页读取失败',
  invalid_pagination: '分页结果不完整或自相矛盾',
  invalid_record: '上游记录字段无效',
  page_commit_failed: '写入本地记录失败',
  page_limit_exceeded: '超过单轮页数上限',
};
export const syncJobStatus = (v: string) => jobStatus[v] || {label: v || '—', color: 'default', hint: '未收录的状态'};
export const syncJobError = (v?: string) => (v ? jobErrors[v] || v : '');

// 「尝试账单」筛选按任一尝试的对账行匹配；none 表示没有任何对账行
// （没有发起上游尝试，或还没排队）。
export const billingFilterOptions = [
  {value: 'matched', label: '已对账'},
  {value: 'pending', label: '待上游入账'},
  {value: 'paused', label: '已暂停'},
  {value: 'expired', label: '超出回补期限'},
  {value: 'detached', label: '已隔离'},
  {value: 'unmatchable', label: '无法对账'},
  {value: 'none', label: '无对账记录'},
];

export const timePresets = [
  {value: '', label: '全部时间'},
  {value: '1h', label: '近 1 小时'},
  {value: '6h', label: '近 6 小时'},
  {value: 'today', label: '今天'},
  {value: '7d', label: '近 7 天'},
  {value: 'custom', label: '自定义'},
];

// datetime-local is a wall clock without a zone: read it in the business zone,
// not the browser's, so the same typed range means the same instants everywhere.
// Anything that does carry a zone (rare, e.g. a pasted ISO string) goes through
// Date so the instant is respected.
const parseBusinessInput = (v?: string) => {
  if (!v) return undefined;
  const match = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2}))?$/.exec(v.trim());
  if (!match) {
    const date = new Date(v);
    return Number.isNaN(date.getTime()) ? undefined : date;
  }
  const [, year, month, day, hour, minute, second = '00'] = match;
  const utc = Date.UTC(+year, +month - 1, +day, +hour, +minute, +second);
  return new Date(utc - businessZoneOffsetMs());
};

// 相对时间预设每次取数都按“现在”重算，页面停留跨过整点时窗口会跟着走。
export function timeRange(preset: string, now: Date, from?: string, to?: string): {from?: Date; to?: Date} {
  switch (preset) {
    case '1h': return {from: new Date(now.getTime() - 3600000)};
    case '6h': return {from: new Date(now.getTime() - 6 * 3600000)};
    case 'today': return {from: businessDayStart(now)};
    case '7d': return {from: new Date(now.getTime() - 7 * 86400000)};
    case 'custom': return {from: parseBusinessInput(from), to: parseBusinessInput(to)};
    default: return {};
  }
}

export type LogFilters = {
  keyId?: number; status?: string; model?: string; siteId?: number; accountId?: number; tokenId?: number;
  protocol?: string; stream?: string; billing?: string; errorCode?: string; q?: string; switched?: boolean;
  // 厂商（平台类型）：按模型名前缀归组，与服务端 domain.ModelVendors 同一份清单。
  vendor?: string;
  from?: Date; to?: Date;
};

// 与 internal/domain/vendor.go 的 ModelVendors 保持一致：键是 URL 参数值，标签是下拉文案。
// 加厂商时两边一起改；web/tests 会比对两份清单的键集合。
export const vendorOptions = [
  {value: 'openai', label: 'OpenAI'},
  {value: 'deepseek', label: 'DeepSeek'},
  {value: 'kimi', label: 'Kimi / Moonshot'},
  {value: 'anthropic', label: 'Anthropic'},
  {value: 'google', label: 'Google'},
  {value: 'qwen', label: '通义千问'},
  {value: 'zhipu', label: '智谱 GLM'},
  {value: 'xai', label: 'xAI'},
  {value: 'meta', label: 'Meta Llama'},
  {value: 'mistral', label: 'Mistral'},
  {value: 'bytedance', label: '字节豆包'},
];

// 只发送真正设置了的条件；空值不参与查询键，避免同一个结果重复取数。
export function requestQuery(filters: LogFilters, page: number, pageSize: number): string {
  const q = new URLSearchParams({page: String(page), pageSize: String(pageSize)});
  // 筛选串由 requestFilterQuery 单独生成：列表与概览条必须共用同一份条件，
  // 否则「总数」统计的行会和表格里的行悄悄不是同一批。
  for (const [name, value] of new URLSearchParams(requestFilterQuery(filters))) q.set(name, value);
  return q.toString();
}

export function requestFilterQuery(filters: LogFilters): string {
  const q = new URLSearchParams();
  if (filters.keyId) q.set('keyId', String(filters.keyId));
  if (filters.status) q.set('status', filters.status);
  if (filters.model) q.set('model', filters.model);
  if (filters.vendor) q.set('vendor', filters.vendor);
  if (filters.siteId) q.set('siteId', String(filters.siteId));
  if (filters.accountId) q.set('accountId', String(filters.accountId));
  if (filters.tokenId) q.set('tokenId', String(filters.tokenId));
  if (filters.protocol) q.set('protocol', filters.protocol);
  if (filters.stream) q.set('stream', filters.stream);
  if (filters.billing) q.set('billing', filters.billing);
  if (filters.errorCode) q.set('errorCode', filters.errorCode);
  if (filters.q) q.set('q', filters.q);
  if (filters.switched) q.set('switched', 'true');
  if (filters.from) q.set('from', filters.from.toISOString());
  if (filters.to) q.set('to', filters.to.toISOString());
  return q.toString();
}

// —— 倍率：上游 Key 的分组倍率 × 分发 Key 的实际倍率上下限 ——

export type RateLimitState = 'within' | 'below' | 'above' | 'unlimited' | 'unknown';

const bound = (value: number | null | undefined) => (value == null || !Number.isFinite(value) ? null : value);

// 判定口径与网关一致（internal/gateway/engine.go）：拿实际倍率与分发 Key 的上下限
// 比较，等于边界算在范围内；上下限都没设就不比较；倍率未知时设了上下限的候选会被
// 网关排除（effective_rate_unknown），所以它和"在范围内"不是一回事。
export function rateLimitState(rate: number | null | undefined, min: number | null | undefined, max: number | null | undefined): RateLimitState {
  const value = bound(rate);
  const low = bound(min);
  const high = bound(max);
  if (value == null) return 'unknown';
  if (low == null && high == null) return 'unlimited';
  if (low != null && value < low) return 'below';
  if (high != null && value > high) return 'above';
  return 'within';
}

// 倍率是 0.08 / 1.5 这类小数：最多显示 6 位并去掉尾随 0，不补成 0.080000。
export function rateNumber(value: number | null | undefined): string | null {
  const numeric = bound(value);
  return numeric == null ? null : String(Number(numeric.toFixed(6)));
}

export const rateText = (value: number | null | undefined) => {
  const text = rateNumber(value);
  return text == null ? '—' : '×' + text;
};

// 上下限都不是必填：两个都没填是"不限"，只填一个就只显示那一边。
export function rateLimitText(min: number | null | undefined, max: number | null | undefined): string {
  const low = rateNumber(min);
  const high = rateNumber(max);
  if (low == null && high == null) return '不限';
  if (low != null && high != null) return `×${low} ～ ×${high}`;
  return low != null ? `下限 ×${low}` : `上限 ×${high}`;
}

// 日志倍率的信任窗口：与后端 domain.LogRateFreshWindow 一致（24 小时，按那笔上游调用的
// 时间算）。超过后倍率窗口退回快照倍率。
export const LOG_RATE_FRESH_MS = 24 * 60 * 60 * 1000;

export const logRateFresh = (logRateAt?: string | null, now: number = Date.now()): boolean => {
  if (!logRateAt) return false;
  const at = Date.parse(logRateAt);
  return Number.isFinite(at) && now - at <= LOG_RATE_FRESH_MS;
};

export type RateBasisSettings = {
  billingSource?: string;
  effectiveRate?: number | null;
  groupRate?: number | null;
  logRate?: number | null;
  logRateAt?: string;
  snapshotRate?: number | null;
};

export type RateBasis = { rate: number | null; source: 'log' | 'effective' | 'snapshot' | 'group' | 'unknown' };

// 拿哪个倍率去和上下限比：口径与后端 TokenGatewaySettings.WindowRate 一致——
// 24 小时内的日志倍率 → 操作员手动锁定的实际倍率 → 快照倍率 → 实际倍率。
// 早于日志倍率与快照倍率字段的旧记录没有这两个值，退回当时的显示口径（实际倍率，
// 未知再退回分组倍率）；页面必须写明按哪个值比较，不能把"未知"当成"在范围内"。
// now is the instant the 24-hour window is measured against. It defaults to the
// wall clock; a caller that already has the moment it is reasoning about (a
// replayed snapshot, a test) must pass it, otherwise the answer silently depends
// on when the function happened to run.
export function rateBasis(settings: RateBasisSettings, now: number = Date.now()): RateBasis {
  if (bound(settings.logRate) != null && logRateFresh(settings.logRateAt, now)) return { rate: bound(settings.logRate), source: 'log' };
  if (settings.billingSource === 'manual' && bound(settings.effectiveRate) != null) return { rate: bound(settings.effectiveRate), source: 'effective' };
  if (bound(settings.snapshotRate) != null) return { rate: bound(settings.snapshotRate), source: 'snapshot' };
  if (bound(settings.effectiveRate) != null) return { rate: bound(settings.effectiveRate), source: 'effective' };
  if (bound(settings.groupRate) != null) return { rate: bound(settings.groupRate), source: 'group' };
  return { rate: null, source: 'unknown' };
}

export const comparedRate = (settings: RateBasisSettings, now: number = Date.now()): number | null => rateBasis(settings, now).rate;

// 快照里有没有上下限：后端规划时总会写上 rateBounds（min/max 为 null 表示当时没设）；
// 早于该快照的旧记录整段没有这个字段。前端只能据此区分，不能拿 Key 当前的设置去补，
// 否则改一次策略就会改写所有历史行。
export const rateBoundsRecorded = (decision?: {rateBounds?: {min?: number | null; max?: number | null} | null} | null): boolean =>
  !!decision && decision.rateBounds != null;

type AttemptSource = {siteName: string; accountName: string; tokenName: string; upstreamModel: string};

const sameSource = (channel: Channel, source: AttemptSource) =>
  channel.siteName === source.siteName && channel.accountName === source.accountName &&
  channel.tokenName === source.tokenName && channel.upstreamModel === source.upstreamModel;

// 列表行只带最后一次尝试的摘要（没有 tokenId / channelId），只能在请求最后一次选路
// 快照里按站点 / 账号 / Key / 上游模型四元组找对应候选；同一把 Key 挂多个上游模型时
// 靠 upstreamModel 区分。找不到就不显示倍率，不拿别的候选顶替。
export function lastAttemptCandidate(request: ProxyRequest): GatewayCandidate | undefined {
  const attempt = request.lastAttempt;
  if (!attempt) return undefined;
  return (request.decision?.candidates ?? []).find(candidate => sameSource(candidate.channel, attempt));
}

// 详情里的每次尝试带 tokenId 与 channelId：先按 ID 精确匹配（上游后来改名也不影响），
// 历史记录缺 channelId 或对不上时退回四元组。
export function attemptCandidate(attempt: ProxyAttempt): GatewayCandidate | undefined {
  const candidates = attempt.decision?.candidates ?? [];
  const byId = candidates.find(candidate => candidate.channel.tokenId === attempt.tokenId
    && (candidate.channel.id == null || candidate.channel.id === attempt.channelId)
    && (!candidate.channel.upstreamModel || !attempt.upstreamModel || candidate.channel.upstreamModel === attempt.upstreamModel));
  return byId ?? candidates.find(candidate => sameSource(candidate.channel, attempt));
}
