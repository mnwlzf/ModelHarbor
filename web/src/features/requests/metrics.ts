// FR-UI-015: metric tones for the request log (duration / TTFT / speed).
// Pure functions with no imports so the node test runner can load them directly.
// Thresholds follow the reference request log; colors are applied in CSS through
// the semantic status tokens (FR-PAL-008).

export type MetricTone = 'good' | 'info' | 'warn' | 'bad' | '';

// FR-UI-015: the last sent attempt is authoritative, even when its rate is unknown.
export function requestGroupRate(
  attempts: readonly { sequence: number; data: { upstreamSent?: boolean; groupRate?: number | null } }[],
): number | null {
  let last: (typeof attempts)[number] | undefined;
  for (const attempt of attempts) {
    if (attempt.data.upstreamSent && (!last || attempt.sequence > last.sequence)) last = attempt;
  }
  return last?.data.groupRate ?? null;
}

export function groupRateStatus(
  rate: number,
  policy?: { minRate?: number | null; maxRate?: number | null },
): 'below' | 'above' | 'within' | 'unlimited' | 'unknown' {
  if (!policy) return 'unknown';
  const { minRate, maxRate } = policy;
  if (minRate == null && maxRate == null) return 'unlimited';
  if (minRate != null && rate < minRate) return 'below';
  if (maxRate != null && rate > maxRate) return 'above';
  return 'within';
}

/** First-token latency tone: good < 2s, info < 5s, warn < 10s, bad otherwise. */
export function ttftTone(ms: number | null | undefined): MetricTone {
  const value = typeof ms === 'number' ? ms : Number(ms);
  if (!Number.isFinite(value) || value <= 0) return '';
  if (value < 2000) return 'good';
  if (value < 5000) return 'info';
  if (value < 10_000) return 'warn';
  return 'bad';
}

/** Generation speed tone: good >= 60, info >= 30, warn >= 15, bad below (tok/s). */
export function speedTone(rate: number | null): MetricTone {
  if (rate === null || !Number.isFinite(rate)) return '';
  if (rate >= 60) return 'good';
  if (rate >= 30) return 'info';
  if (rate >= 15) return 'warn';
  return 'bad';
}

export interface SpeedInput {
  completionTokens?: number | null;
  durationMs?: number | null;
  ttftMs?: number | null;
}

/** A stream segment shorter than this is not used as the speed denominator. */
export const STREAM_MS_FLOOR = 500;

/**
 * Output tokens per second. The denominator is the streaming segment
 * (total - first token) when that segment is at least STREAM_MS_FLOOR and at
 * least half of the total; otherwise the total duration. Unknown or zero
 * inputs return null so the caller can show "—" instead of a fake 0.
 */
export function tokensPerSecond(input: SpeedInput): number | null {
  const tokens = Number(input.completionTokens) || 0;
  const duration = Number(input.durationMs) || 0;
  if (tokens <= 0 || duration <= 0) return null;
  const first = Number(input.ttftMs);
  const streamMs = Number.isFinite(first) && first > 0 && first < duration ? duration - first : 0;
  const streaming = streamMs >= STREAM_MS_FLOOR && streamMs * 2 >= duration;
  return tokens / ((streaming ? streamMs : duration) / 1000);
}

export function formatTokensPerSecond(rate: number | null): string {
  if (rate === null || !Number.isFinite(rate)) return '';
  return rate >= 100 ? String(Math.round(rate)) : rate.toFixed(1);
}

/**
 * Compact duration for list cells: ms below 1s, two decimals below 10s, one
 * decimal below 60s, minutes and seconds above. Unknown or non-positive
 * values return '' so the caller can show "—" instead of a fake 0.
 */
export function formatDurationCompact(ms: number | null | undefined): string {
  const rounded = Math.round(Number(ms) || 0);
  if (!Number.isFinite(rounded) || rounded <= 0) return '';
  if (rounded < 1000) return `${rounded}ms`;
  if (rounded < 10_000) return `${(rounded / 1000).toFixed(2)}s`;
  if (rounded < 60_000) return `${(rounded / 1000).toFixed(1)}s`;
  const seconds = Math.floor(rounded / 1000);
  return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
}

/**
 * Compact token count for list cells: grouped digits below 10,000, locale
 * compact notation above (18.3万 / 183K). Exact values stay in the tooltip.
 */
export function formatCompactTokens(value: number | null | undefined, locale: string): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return '';
  if (Math.abs(value) < 10_000) {
    return new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }).format(value);
  }
  return new Intl.NumberFormat(locale, { notation: 'compact', maximumFractionDigits: 1 }).format(value);
}

export function toneClass(tone: MetricTone): string {
  return tone ? ` is-tone-${tone}` : '';
}
