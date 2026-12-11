import type {RequestSummary, RequestSummaryBucket} from './api';
// 原因码的中文在 api.ts 的生词表里（与后端错误码一一对应），这里不另造一份。
import {reasonText} from './api.ts';
import {elapsed, statusMeta, tokenText} from './log-view.ts';

// 概览条只做展示与分类，判定口径只有这里一处：新增状态时改这个表，
// 页头的成功率、失败数、分组色都会一起跟着变。
export type StatusGroup = 'ok' | 'failed' | 'cancelled' | 'running';

const GROUPS: Record<string, StatusGroup> = {
  succeeded: 'ok',
  upstream_error: 'failed',
  stream_interrupted: 'failed',
  rejected: 'failed',
  no_candidate: 'failed',
  outcome_unknown: 'failed',
  interrupted: 'failed',
  cancelled: 'cancelled',
  running: 'running',
};

export const statusGroup = (status: string): StatusGroup => GROUPS[status] || 'failed';

export type SummaryCounts = {ok: number; failed: number; cancelled: number; running: number; finished: number};

export function summaryCounts(byStatus: RequestSummaryBucket[] | undefined): SummaryCounts {
  const counts: SummaryCounts = {ok: 0, failed: 0, cancelled: 0, running: 0, finished: 0};
  for (const bucket of byStatus || []) {
    const group = statusGroup(bucket.name);
    counts[group] += bucket.count;
  }
  // 分母只算「已有结论」的请求：进行中还不知道结果，客户端取消不算服务失败，
  // 把它们算进去会让成功率随流量结构波动，而不是随质量波动。
  counts.finished = counts.ok + counts.failed;
  return counts;
}

// 成功率的分母是「成功 + 失败」，没有任何结论时返回 null，页面显示 — 而不是 0%。
export function successRate(counts: SummaryCounts): number | null {
  return counts.finished > 0 ? counts.ok / counts.finished : null;
}

export function percentText(rate: number | null): string {
  if (rate == null) return '—';
  return (rate * 100).toFixed(rate >= 0.9995 ? 0 : 1) + '%';
}

export const latencyText = (ms: number) => elapsed(ms);

// 分位数只有几条样本时不该被读成趋势，所以把样本量一起写进提示。
export function latencyHint(summary: RequestSummary | undefined): string {
  if (!summary) return '按当前筛选统计已结束请求的总耗时分位（含首字等待）。';
  if (summary.durationMs.sampled === 0) return '当前筛选下没有已结束的请求，因此不给出耗时结论。';
  return `按当前筛选统计 ${summary.durationMs.sampled} 条已结束请求的总耗时（含首字等待）：P95 是最接近 95% 位置的那条，不是平均值。进行中的请求没有最终耗时，不参与统计。`;
}

export function usageHint(summary: RequestSummary | undefined): string {
  if (!summary) return '只合计上游报告过的用量；未报告的请求不计为 0。';
  const missing = Math.max(0, summary.total - summary.usage.reported);
  if (missing === 0) return `全部 ${summary.total} 条请求都报告了用量，合计为上游实报值。`;
  return `${summary.usage.reported} 条请求报告了用量，另有 ${missing} 条上游没有报告：这部分保持未知，不按 0 计入合计。`;
}

// 原因码是内部标识，界面一律显示中文；未知码保留原文，方便回查上游。
export const reasonLabel = (code: string) => reasonText(code) || code;

export const statusLabel = (status: string) => (statusMeta[status] ? statusMeta[status].label : status || '—');

// 概览条上的状态标签：先按数量降序，数量相同按状态名，保证渲染稳定可测。
export const statusBuckets = (summary: RequestSummary | undefined) =>
  [...(summary?.byStatus || [])].sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));

export type ReasonChip = {code: string; label: string; count: number};

export const reasonChips = (summary: RequestSummary | undefined): ReasonChip[] =>
  (summary?.reasons || []).map(bucket => ({code: bucket.name, label: reasonLabel(bucket.name), count: bucket.count}));

export type ModelChip = {model: string; count: number};

export const modelChips = (summary: RequestSummary | undefined): ModelChip[] =>
  (summary?.models || []).filter(bucket => bucket.name).map(bucket => ({model: bucket.name, count: bucket.count}));

// Token 合计按「输入 + 输出」给一个总量，明细留在悬浮说明里：概览条上放不下四段。
export function tokenTotal(summary: RequestSummary | undefined): number | null {
  if (!summary || summary.usage.reported === 0) return null;
  return summary.usage.input + summary.usage.output;
}

export const tokenTextOf = (value: number | null) => (value == null ? '—' : tokenText(value));

export function switchedText(summary: RequestSummary | undefined): string {
  if (!summary || summary.total === 0) return '—';
  return summary.switched.toLocaleString();
}

// 切换率用「发生过切换的请求 ÷ 全部请求」，它是稳定性信号而不是错误信号：
// 切换多的窗口通常意味着上游抖动，但请求最后可能是成功的。
export function switchedHint(summary: RequestSummary | undefined): string {
  if (!summary || summary.total === 0) return '当前筛选下没有请求。';
  const share = (summary.switched / summary.total) * 100;
  return `有 ${summary.switched} 条请求换过上游候选，占全部请求的 ${share.toFixed(share >= 99.5 ? 0 : 1)}%。切换说明首选候选没跑通、网关换了一条线路，请求本身可能仍然成功。`;
}
