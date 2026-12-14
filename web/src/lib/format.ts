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

export function formatNumber(value: number | null | undefined, locale: string, digits = 0): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return DASH;
  return new Intl.NumberFormat(locale, {
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(value);
}

export function formatRate(rate: number | null | undefined, locale: string): string {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return DASH;
  return new Intl.NumberFormat(locale, { maximumFractionDigits: 6 }).format(rate);
}

// Percentages are computed on the client from integer ratios and truncated downward.
export function formatPercentFloor(
  numerator: number,
  denominator: number,
  locale: string,
  fractionDigits = 1,
): string {
  if (!Number.isFinite(numerator) || !Number.isFinite(denominator) || denominator <= 0) return DASH;
  const scale = 10n ** BigInt(fractionDigits);
  const n = BigInt(Math.trunc(numerator)) * 100n * scale;
  const d = BigInt(Math.trunc(denominator));
  const truncated = n / d;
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

export function formatDateTime(
  value: string | null | undefined,
  locale: string,
  timeZone: string,
): string {
  if (!value) return DASH;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return DASH;
  return new Intl.DateTimeFormat(locale, {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
    timeZoneName: 'short',
  }).format(date);
}

export function formatDate(value: string | null | undefined, locale: string, timeZone: string): string {
  if (!value) return DASH;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return DASH;
  return new Intl.DateTimeFormat(locale, {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(date);
}

export function formatShortTime(value: string | null | undefined, locale: string, timeZone: string): string {
  if (!value) return DASH;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return DASH;
  return new Intl.DateTimeFormat(locale, {
    timeZone,
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  }).format(date);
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
