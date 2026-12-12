// Pure helpers for the cache-and-reuse page.
//
// The rate definitions follow the calculation Sub2API uses for its channel
// monitor (backend/internal/repository/channel_monitor_v2_repo.go):
//
//	cache rate = cache_read_tokens / (input_tokens + cache_read_tokens + cache_creation_tokens)
//
// The denominator is the prompt side only: output tokens can never be served
// from cache, so including them would dilute the rate. A denominator of 0 means
// "no prompt-side tokens were reported" and must render as an unknown, never as
// 0% — those two read very differently to an operator.
//
// No percentage is stored on the server: the rate is the ratio of two integer
// counters the page already has, so there is exactly one definition of it.
import {usdPrecise} from './consumption.ts';
import type {CacheStats} from './api';

const ratio = (numerator: number, denominator: number): number | null =>
  denominator > 0 ? numerator / denominator : null;

/** Cache hit rate: cache reads over the whole prompt side. */
export function cacheHitRate(s: Pick<CacheStats, 'cacheRead' | 'prompt'>): number | null {
  return ratio(s.cacheRead, s.prompt);
}

/** The share of the prompt side that had to be written into cache. */
export function cacheWriteRate(s: Pick<CacheStats, 'cacheCreation' | 'prompt'>): number | null {
  return ratio(s.cacheCreation, s.prompt);
}

/** The share of the prompt side billed as ordinary (uncached) input. */
export function cacheMissRate(s: Pick<CacheStats, 'input' | 'prompt'>): number | null {
  return ratio(s.input, s.prompt);
}

/**
 * Reads per write. A number below 1 means cache entries were created but rarely
 * reused inside the window, which is the signal that a write premium is being
 * paid without a matching benefit. Unknown when nothing was written.
 */
export function reuseFactor(s: Pick<CacheStats, 'cacheRead' | 'cacheCreation'>): number | null {
  return ratio(s.cacheRead, s.cacheCreation);
}

export function share(value: number, total: number): number | null {
  return ratio(value, total);
}

/**
 * A percentage built from an already-computed ratio. Truncating instead of
 * rounding keeps 99.96% from reading as 100%: a window with a single uncached
 * call must never be painted as a full hit.
 */
export function percent(value: number | null | undefined, digits = 1): string {
  if (value == null || !Number.isFinite(value)) return '—';
  const scale = 10 ** digits;
  return (Math.floor(value * 100 * scale) / scale).toFixed(digits) + '%';
}

/** A ratio written as a multiplier: 0.1 -> "×0.10". */
export function ratioLabel(value: number | null | undefined): string {
  if (value == null || !Number.isFinite(value)) return '—';
  return '×' + value.toFixed(2);
}

export type CacheDirection = {
  key: 'read' | 'write' | 'miss' | 'output';
  label: string;
  // What this direction is, in one phrase, so a table row explains itself.
  note: string;
  tokens: number;
  costUsd: string | null;
  // Share of the prompt side; output is not part of the cache denominator.
  share: number | null;
};

/**
 * The four directions of a cache bill. They are mutually exclusive token
 * classes, so their token counts add up to prompt + output — a reader can check
 * the page against itself.
 */
export function directions(s: CacheStats): CacheDirection[] {
  return [
    {key: 'read', label: '缓存命中', note: '命中已有缓存，按缓存读价计费', tokens: s.cacheRead, costUsd: s.cacheReadCostUsd, share: share(s.cacheRead, s.prompt)},
    {key: 'write', label: '缓存写入', note: '首次写入缓存，通常按输入价上浮计费', tokens: s.cacheCreation, costUsd: s.cacheCreationCostUsd, share: share(s.cacheCreation, s.prompt)},
    {key: 'miss', label: '未命中输入', note: '没有命中，按普通输入价计费', tokens: s.input, costUsd: s.inputCostUsd, share: share(s.input, s.prompt)},
    {key: 'output', label: '输出', note: '生成结果，永远不在缓存分母里', tokens: s.output, costUsd: s.outputCostUsd, share: null},
  ];
}

/** The three prompt-side segments drawn as one stacked bar, in draw order. */
export function promptSegments(s: CacheStats): {key: 'read' | 'write' | 'miss'; tokens: number; share: number | null}[] {
  return [
    {key: 'read', tokens: s.cacheRead, share: share(s.cacheRead, s.prompt)},
    {key: 'write', tokens: s.cacheCreation, share: share(s.cacheCreation, s.prompt)},
    {key: 'miss', tokens: s.input, share: share(s.input, s.prompt)},
  ];
}

/**
 * A blended unit price per million tokens. It is a derived view of two provider
 * facts (cost and tokens), so when either side is missing it stays unknown
 * instead of being zeroed.
 */
export function unitPrice(cost: string | null | undefined, tokens: number, per = 1_000_000): string {
  if (cost == null || cost.trim() === '' || !(tokens > 0)) return '—';
  const value = (Number(cost) / tokens) * per;
  if (!Number.isFinite(value)) return '—';
  if (value === 0) return '$0.00';
  if (value < 0.0001) return '<$0.0001';
  const digits = value >= 100 ? 2 : value >= 1 ? 3 : 6;
  const [whole, fraction = ''] = value.toFixed(digits).split('.');
  const trimmed = fraction.replace(/0+$/, '');
  return '$' + whole + '.' + (trimmed.length >= 2 ? trimmed : (trimmed + '00').slice(0, 2));
}

/**
 * One direction's unit price relative to the uncached input price of the same
 * scope: 0.10 means "a hit token costs a tenth of an input token". nil when
 * either side lacks tokens or cost.
 */
export function unitRatio(
  cost: string | null | undefined,
  tokens: number,
  baseCost: string | null | undefined,
  baseTokens: number,
): number | null {
  if (cost == null || baseCost == null || cost.trim() === '' || baseCost.trim() === '') return null;
  if (!(tokens > 0) || !(baseTokens > 0)) return null;
  const base = Number(baseCost) / baseTokens;
  if (!(base > 0)) return null;
  const value = Number(cost) / tokens;
  return Number.isFinite(value) ? value / base : null;
}

/**
 * Signed USD. `usdPrecise` is built for provider charges (never negative), so a
 * negative net saving would render as "$-0.42"; move the sign in front.
 */
export function usdSigned(value: string | null | undefined): string {
  const text = usdPrecise(value);
  if (text === '—') return text;
  // usdPrecise writes a negative amount as "$-0.50"; move both characters.
  return text.startsWith('$-') ? '-$' + text.slice(2) : text;
}

/** `2.00` for 2, `0.50` for a half; used by the reads-per-write label. */
export function factorLabel(value: number | null | undefined): string {
  if (value == null || !Number.isFinite(value)) return '—';
  return value.toFixed(2);
}

/**
 * A part over a total where both are decimal strings. Unknown on either side
 * stays nil: `Number(null)` would quietly turn a missing total into 0 and make
 * the share read as 0%.
 */
export function decimalShare(part: string | null | undefined, total: string | null | undefined): number | null {
  if (part == null || total == null || part.trim() === '' || total.trim() === '') return null;
  const whole = Number(total);
  if (!(whole > 0)) return null;
  const value = Number(part);
  return Number.isFinite(value) ? value / whole : null;
}
