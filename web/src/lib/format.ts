// Exact, locale-aware formatting helpers. Money-like values stay strings.
// Never parse a USD/micro amount into a JavaScript float for display.

export const DASH = '—';

function separators(locale: string): { group: string; decimal: string } {
  const parts = new Intl.NumberFormat(locale).formatToParts(12345.6);
  return {
    group: parts.find((part) => part.type === 'group')?.value ?? ',',
    decimal: parts.find((part) => part.type === 'decimal')?.value ?? '.',
  };
}

function groupInteger(digits: string, group: string): string {
  return digits.replace(/\B(?=(\d{3})+(?!\d))/g, group);
}

function normalizeDecimalString(raw: string): string | null {
  const value = raw.trim();
  if (!/^-?\d+(?:\.\d+)?$/.test(value)) return null;
  return value;
}

export function formatDecimal(
  raw: string | null | undefined,
  locale: string,
  options: { minFractionDigits?: number; trimTrailingZeros?: boolean } = {},
): string {
  if (raw === null || raw === undefined || raw === '') return DASH;
  const value = normalizeDecimalString(raw);
  if (value === null) return raw;
  const { group, decimal } = separators(locale);
  const negative = value.startsWith('-');
  const unsigned = negative ? value.slice(1) : value;
  const [integerRaw, fractionRaw = ''] = unsigned.split('.');
  const minFraction = options.minFractionDigits ?? 2;
  const trim = options.trimTrailingZeros ?? true;
  let fraction = fractionRaw;
  if (trim) {
    while (fraction.length > minFraction && fraction.endsWith('0')) {
      fraction = fraction.slice(0, -1);
    }
  }
  if (fraction.length < minFraction) fraction = fraction.padEnd(minFraction, '0');
  const grouped = groupInteger(integerRaw, group);
  return `${negative ? '-' : ''}${grouped}${fraction ? decimal + fraction : ''}`;
}

// Local quota micro units: 1 unit = 1_000_000 micro. Unknown is shown as a dash.
export function formatMicro(micro: number | null | undefined, locale: string): string {
  if (micro === null || micro === undefined) return DASH;
  if (!Number.isFinite(micro)) return DASH;
  const value = Math.trunc(micro);
  const negative = value < 0;
  const digits = (negative ? -value : value).toString().padStart(7, '0');
  const integer = digits.slice(0, -6);
  let fraction = digits.slice(-6).replace(/0+$/, '');
  const { group, decimal } = separators(locale);
  const normalizedInteger = integer.replace(/^0+(?=\d)/, '');
  const grouped = groupInteger(normalizedInteger, group);
  return `${negative ? '-' : ''}${grouped}${fraction ? decimal + fraction : ''}`;
}

export function formatNumber(value: number | bigint | null | undefined, locale: string, digits = 0): string {
  if (value === null || value === undefined) return DASH;
  if (typeof value === 'number' && !Number.isFinite(value)) return DASH;
  return new Intl.NumberFormat(locale, {
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(value);
}

export function formatRate(rate: number | null | undefined, locale: string): string {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return DASH;
  return new Intl.NumberFormat(locale, { maximumFractionDigits: 6 }).format(rate);
}

// Upstream snapshot amounts arrive as JSON numbers (null = unknown). Display only:
// the number is rendered through the same decimal-string formatter, never used for arithmetic.
export function formatUsdValue(
  value: number | null | undefined,
  locale: string,
  options: { minFractionDigits?: number; maxFractionDigits?: number } = {},
): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return DASH;
  return formatUsd(String(value), locale, options);
}

// Session timestamps arrive as epoch milliseconds (0/absent = unknown).
export function formatEpochMs(
  value: number | null | undefined,
  locale: string,
  timeZone: string,
): string {
  if (value === null || value === undefined || !Number.isFinite(value) || value <= 0) return DASH;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return DASH;
  return formatDateTime(date.toISOString(), locale, timeZone);
}

// Percentages are computed on the client from integer ratios and truncated downward.
export function formatPercentFloor(
  numerator: number | bigint,
  denominator: number | bigint,
  locale: string,
  fractionDigits = 1,
): string {
  const n = toBigInt(numerator);
  const d = toBigInt(denominator);
  if (n === null || d === null || d <= 0n) return DASH;
  const scale = 10n ** BigInt(fractionDigits);
  const truncated = (n * 100n * scale) / d;
  const whole = truncated / scale;
  const fraction = truncated % scale;
  const negative = truncated < 0n;
  const absWhole = negative ? -whole : whole;
  const absFraction = fraction < 0n ? -fraction : fraction;
  const formatter = new Intl.NumberFormat(locale, { maximumFractionDigits: 0 });
  const integerText = formatter.format(absWhole);
  const fractionText = fractionDigits > 0 ? `.${absFraction.toString().padStart(fractionDigits, '0')}` : '';
  const trimmed = fractionDigits > 0 ? fractionText.replace(/\.?0+$/, '') : '';
  return `${negative ? '-' : ''}${integerText}${trimmed}%`;
}

interface ZonedParts {
  year: string;
  month: string;
  day: string;
  hour: string;
  minute: string;
  second: string;
}

// FR-UX-013: timestamps always read "2026/12/16 17:31:57" in the business time zone.
// The shape is fixed (never locale-dependent) and never repeats the zone name; the
// zone itself is shown once per page header.
function zonedParts(date: Date, timeZone: string): ZonedParts {
  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  }).formatToParts(date);
  const pick = (type: string): string => parts.find((part) => part.type === type)?.value ?? '';
  return {
    year: pick('year'),
    month: pick('month'),
    day: pick('day'),
    hour: pick('hour'),
    minute: pick('minute'),
    second: pick('second'),
  };
}

export function formatDateTime(
  value: string | null | undefined,
  _locale: string,
  timeZone: string,
): string {
  if (!value) return DASH;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return DASH;
  const parts = zonedParts(date, timeZone);
  return `${parts.year}/${parts.month}/${parts.day} ${parts.hour}:${parts.minute}:${parts.second}`;
}

export function formatDate(value: string | null | undefined, _locale: string, timeZone: string): string {
  if (!value) return DASH;
  // A bare calendar day is already a business day; never re-zone it.
  if (/^\d{4}-\d{2}-\d{2}$/.test(value.trim())) return formatDayKey(value);
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return DASH;
  const parts = zonedParts(date, timeZone);
  return `${parts.year}/${parts.month}/${parts.day}`;
}

export function formatShortTime(value: string | null | undefined, _locale: string, timeZone: string): string {
  if (!value) return DASH;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return DASH;
  const parts = zonedParts(date, timeZone);
  return `${parts.hour}:${parts.minute}:${parts.second}`;
}

// Calendar-day keys ("2026-12-16") are business days, not instants: show them with the
// same separators as timestamps and never convert them through a time zone.
export function formatDayKey(day: string | null | undefined): string {
  if (!day) return DASH;
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day.trim());
  return match ? `${match[1]}/${match[2]}/${match[3]}` : day;
}

function datePartsInZone(date: Date, timeZone: string): string {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(date);
  const pick = (type: string) => parts.find((part) => part.type === type)?.value ?? '';
  return `${pick('year')}-${pick('month')}-${pick('day')}`;
}

export function todayInZone(timeZone: string, now = new Date()): string {
  return datePartsInZone(now, timeZone);
}

export function addDays(date: string, days: number): string {
  const [year, month, day] = date.split('-').map(Number);
  const value = new Date(Date.UTC(year, month - 1, day));
  value.setUTCDate(value.getUTCDate() + days);
  return value.toISOString().slice(0, 10);
}

export function isoDateTimeInZone(date: string, time: string, timeZone: string): string {
  const formatter = new Intl.DateTimeFormat('en-US', {
    timeZone,
    timeZoneName: 'shortOffset',
  });
  const offsetPart = formatter.formatToParts(new Date(`${date}T00:00:00Z`)).find((part) => part.type === 'timeZoneName')?.value;
  const match = offsetPart?.match(/GMT([+-])(\d{1,2})(?::(\d{2}))?/);
  const normalizedTime = time.split(':').length === 2 ? `${time}:00` : time;
  if (!match) return `${date}T${normalizedTime}Z`;
  const sign = match[1];
  const hours = match[2].padStart(2, '0');
  const minutes = (match[3] ?? '00').padStart(2, '0');
  return `${date}T${normalizedTime}${sign}${hours}:${minutes}`;
}

// ---------------------------------------------------------------------------
// Billing/report helpers (MH-SPEC-07, FR-BILL-013/015/019/029/031, FR-UX-022).
// Amounts stay decimal strings or bigint-scaled integers end to end; nothing
// here converts a USD amount or a unit price through Number.
// ---------------------------------------------------------------------------

function toBigInt(value: number | bigint | null | undefined): bigint | null {
  if (value === null || value === undefined) return null;
  if (typeof value === 'bigint') return value;
  if (!Number.isFinite(value)) return null;
  return BigInt(Math.trunc(value));
}

function scaleDecimal(raw: string | null | undefined, digits: number): bigint | null {
  if (raw === null || raw === undefined || raw === '') return null;
  const value = normalizeDecimalString(raw);
  if (value === null || digits < 0) return null;
  const negative = value.startsWith('-');
  const unsigned = negative ? value.slice(1) : value;
  const [integerRaw, fractionRaw = ''] = unsigned.split('.');
  const fraction = (fractionRaw + '0'.repeat(digits)).slice(0, digits);
  const integer = integerRaw.replace(/^0+(?=\d)/, '') || '0';
  const scaled = BigInt(`${integer}${fraction}` || '0');
  return negative ? -scaled : scaled;
}

function upperBoundDigits(digits: string): string {
  const chars = (digits || '0').split('');
  for (let index = chars.length - 1; index >= 0; index -= 1) {
    if (chars[index] !== '9') {
      chars[index] = String(Number(chars[index]) + 1);
      return chars.join('');
    }
    chars[index] = '0';
  }
  return `1${chars.join('')}`;
}

/**
 * Formats a USD decimal string without ever passing it through a float.
 * Unknown -> "—". A real non-zero amount below the shown precision becomes a
 * bound ("<$0.000001" / ">-$0.000001") and never collapses to "$0.00".
 * Negative values keep their sign ("-$0.42").
 */
export function formatUsd(
  raw: string | null | undefined,
  locale: string,
  options: { minFractionDigits?: number; maxFractionDigits?: number } = {},
): string {
  if (raw === null || raw === undefined || raw === '') return DASH;
  const value = normalizeDecimalString(raw);
  if (value === null) return raw;
  const max = Math.max(0, Math.trunc(options.maxFractionDigits ?? 6));
  const min = Math.min(max, Math.max(0, Math.trunc(options.minFractionDigits ?? 2)));
  const negativeRaw = value.startsWith('-');
  const unsigned = negativeRaw ? value.slice(1) : value;
  const [integerRaw, fractionRaw = ''] = unsigned.split('.');
  const integer = integerRaw.replace(/^0+(?=\d)/, '') || '0';
  const zero = !/[1-9]/.test(integer) && !/[1-9]/.test(fractionRaw);
  const negative = negativeRaw && !zero;
  const { group, decimal } = separators(locale);
  const digits = (fractionRaw + '0'.repeat(max)).slice(0, max);
  const trimmed = digits.replace(/0+$/, '');
  if (trimmed.length > 0) {
    const fraction = trimmed.padEnd(min, '0');
    return `${negative ? '-' : ''}$${groupInteger(integer, group)}${decimal}${fraction}`;
  }
  const beyond = fractionRaw.slice(max);
  if (/[1-9]/.test(beyond)) {
    let boundInteger = integer;
    let bound = upperBoundDigits(digits.length > 0 ? digits : '0');
    if (bound.length > max) {
      boundInteger = (BigInt(integer) + 1n).toString();
      bound = bound.slice(bound.length - max);
    }
    const boundTrimmed = bound.replace(/0+$/, '');
    const boundFraction =
      boundTrimmed.length > 0 ? boundTrimmed.padEnd(min, '0') : '0'.repeat(min);
    return `${negative ? '>-' : '<'}$${groupInteger(boundInteger, group)}${decimal}${boundFraction}`;
  }
  return `${negative ? '-' : ''}$${groupInteger(integer, group)}${decimal}${'0'.repeat(min)}`;
}

// FR-I18N-005 / FR-UX-022: retain full source precision, including tiny nonzero values.
export function formatExactUsd(value: string | null | undefined, locale: string): string {
  return formatUsd(value, locale, { maxFractionDigits: Math.max(2, value?.split('.')[1]?.length ?? 0) });
}

/**
 * Percent change of a ratio (new / old), e.g. "2" -> "+100%", "0.7" -> "-30%".
 * Truncated to two decimal places of a percent; unknown -> "—".
 */
export function formatPercentChange(ratio: string | null | undefined, locale: string): string {
  const scaled = scaleDecimal(ratio, 12);
  if (scaled === null) return DASH;
  const base = 10n ** 12n;
  const hundredths = ((scaled - base) * 10_000n) / base;
  if (hundredths === 0n) return '0%';
  const negative = hundredths < 0n;
  const abs = negative ? -hundredths : hundredths;
  const whole = abs / 100n;
  const fraction = abs % 100n;
  const integerText = new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }).format(whole);
  let fractionText = fraction.toString().padStart(2, '0').replace(/0+$/, '');
  if (fractionText.length > 0) fractionText = `.${fractionText}`;
  return `${negative ? '-' : '+'}${integerText}${fractionText}%`;
}

/** Ratio expressed as a multiplier: "1.2" -> "×1.20". Unknown -> "—". */
export function formatRatioX(ratio: string | null | undefined, locale: string): string {
  if (ratio === null || ratio === undefined || ratio === '') return DASH;
  return `×${formatDecimal(ratio, locale, { minFractionDigits: 2 })}`;
}

/** Rate/multiplier as a compact decimal string: "1.0000" -> "1". */
export function formatRateString(raw: string | null | undefined, locale: string): string {
  return formatDecimal(raw, locale, { minFractionDigits: 0 });
}

/** Share of a decimal amount within a decimal total, truncated downward. */
export function decimalSharePercent(
  part: string | null | undefined,
  total: string | null | undefined,
  locale: string,
  fractionDigits = 0,
): string {
  const a = scaleDecimal(part, 18);
  const b = scaleDecimal(total, 18);
  if (a === null || b === null || b <= 0n) return DASH;
  return formatPercentFloor(a, b, locale, fractionDigits);
}

/** Truncated integer percentage (0..100) for a bar geometry; null when unknown. */
export function decimalSharePercentValue(
  part: string | null | undefined,
  total: string | null | undefined,
): number | null {
  const a = scaleDecimal(part, 18);
  const b = scaleDecimal(total, 18);
  if (a === null || b === null || b <= 0n || a < 0n) return null;
  const pct = (a * 100n) / b;
  return pct >= 100n ? 100 : Number(pct);
}

/** Truncated integer percentage (0..100) for a bar geometry; null when unknown. */
export function sharePercentValue(
  numerator: number | bigint | null | undefined,
  denominator: number | bigint | null | undefined,
): number | null {
  const n = toBigInt(numerator);
  const d = toBigInt(denominator);
  if (n === null || d === null || d <= 0n || n < 0n) return null;
  const pct = (n * 100n) / d;
  return pct >= 100n ? 100 : Number(pct);
}

export interface CoverageCounts {
  matched?: number | null;
  pending?: number | null;
  unknown?: number | null;
  /** Only present when the backend reports unpriced rows separately (cache report). */
  unpriced?: number | null;
}

function countOf(value: number | null | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? Math.trunc(value) : 0;
}

// FR-BILL-015: coverage = matched / (matched + pending + unknown); unpriced rows count as
// uncovered. The cache report separates unpriced from unknown, so it is added to the
// denominator there; the consumption report already folds unpriced rows into unknown.
export function coverageParts(counts: CoverageCounts): { numerator: number; denominator: number } {
  const matched = countOf(counts.matched);
  const denominator = matched + countOf(counts.pending) + countOf(counts.unknown) + countOf(counts.unpriced);
  return { numerator: matched, denominator };
}

export function formatCoverage(counts: CoverageCounts, locale: string): string {
  const { numerator, denominator } = coverageParts(counts);
  return formatPercentFloor(numerator, denominator, locale);
}

export interface CacheHitCounts {
  cacheRead?: number | bigint | null;
  prompt?: number | bigint | null;
}

// FR-BILL-029: hit rate = cacheRead / prompt (prompt = input + cacheRead + cacheCreation).
// A zero denominator is unknown, not 0%; percentages truncate downward.
export function cacheHitParts(counts: CacheHitCounts): { numerator: bigint; denominator: bigint } {
  return {
    numerator: toBigInt(counts.cacheRead) ?? 0n,
    denominator: toBigInt(counts.prompt) ?? 0n,
  };
}

export function formatCacheHitRate(counts: CacheHitCounts, locale: string): string {
  const { numerator, denominator } = cacheHitParts(counts);
  return formatPercentFloor(numerator, denominator, locale);
}
