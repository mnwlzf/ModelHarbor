// Pure URL/date-range helpers shared by /cost, /pricing and /cache (FR-UI-004, FR-UI-005,
// FR-BILL-017). No UI or framework imports, so web/tests can import this module directly.
//
// Rules:
//   - Presets (today / yesterday / 7d / 30d) only store the preset name; the dates are
//     recomputed from the business-zone "today" on every render.
//   - Only "custom" stores explicit YYYY-MM-DD dates in the URL.
//   - Window bounds: start <= end, end <= today, start >= today - 30 days, span <= 31 days.
//     The page blocks invalid dates in the picker; manually edited URLs still reach the
//     backend, which answers 400 invalid_range and the page localizes it.

export type ReportPreset = 'today' | 'yesterday' | '7d' | '30d' | 'custom';

export const REPORT_PRESETS: readonly ReportPreset[] = ['today', 'yesterday', '7d', '30d', 'custom'];
export const DEFAULT_REPORT_PRESET = '7d';
export const MAX_REPORT_DAYS = 31;
export const LOOKBACK_DAYS = 30;

export interface ReportFilters {
  siteId?: number;
  accountId?: number;
  tokenId?: number;
  keyId?: number;
  model?: string;
}

export type RangeViolation = 'order' | 'future' | 'too_old' | 'too_long';

export interface ResolvedRange {
  preset: ReportPreset;
  start: string;
  end: string;
  days: number;
  violations: RangeViolation[];
}

export interface ReportQueryParams {
  start: string;
  end: string;
  siteId?: number;
  accountId?: number;
  tokenId?: number;
  keyId?: number;
  model?: string;
}

export interface QueryLike {
  get(name: string): string | null;
}

export function isReportPreset(value: string | null | undefined): value is ReportPreset {
  return value !== null && value !== undefined && (REPORT_PRESETS as readonly string[]).includes(value);
}

export function parsePositiveInt(raw: string | null | undefined): number | undefined {
  if (raw === null || raw === undefined) return undefined;
  const value = raw.trim();
  if (!/^\d+$/.test(value)) return undefined;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : undefined;
}

export function parseDateKey(raw: string | null | undefined): string | undefined {
  if (raw === null || raw === undefined) return undefined;
  const value = raw.trim();
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return undefined;
  const parsed = new Date(`${value}T00:00:00Z`);
  if (Number.isNaN(parsed.getTime()) || parsed.toISOString().slice(0, 10) !== value) return undefined;
  return value;
}

// Day arithmetic stays on plain YYYY-MM-DD business-day keys; shifting must not consult
// the browser's local zone (the keys are already in the business zone).
export function shiftDay(day: string, offset: number): string {
  const [year, month, date] = day.split('-').map(Number);
  const value = new Date(Date.UTC(year, month - 1, date));
  value.setUTCDate(value.getUTCDate() + offset);
  return value.toISOString().slice(0, 10);
}

export function daysInclusive(start: string, end: string): number {
  if (!parseDateKey(start) || !parseDateKey(end) || start > end) return 0;
  const from = Date.parse(`${start}T00:00:00Z`);
  const to = Date.parse(`${end}T00:00:00Z`);
  return Math.round((to - from) / 86_400_000) + 1;
}

export function presetRange(
  preset: Exclude<ReportPreset, 'custom'>,
  today: string,
): { start: string; end: string } {
  switch (preset) {
    case 'today':
      return { start: today, end: today };
    case 'yesterday': {
      const day = shiftDay(today, -1);
      return { start: day, end: day };
    }
    case '30d':
      return { start: shiftDay(today, -29), end: today };
    case '7d':
    default:
      return { start: shiftDay(today, -6), end: today };
  }
}

export function rangeViolations(start: string, end: string, today: string): RangeViolation[] {
  const violations: RangeViolation[] = [];
  if (start > end) violations.push('order');
  if (end > today) violations.push('future');
  if (start < shiftDay(today, -LOOKBACK_DAYS)) violations.push('too_old');
  if (start <= end && daysInclusive(start, end) > MAX_REPORT_DAYS) violations.push('too_long');
  return violations;
}

export function resolveReportRange(
  presetRaw: string | null | undefined,
  startRaw: string | null | undefined,
  endRaw: string | null | undefined,
  today: string,
  defaultPreset: Exclude<ReportPreset, 'custom'> = DEFAULT_REPORT_PRESET,
): ResolvedRange {
  const preset: ReportPreset = isReportPreset(presetRaw)
    ? presetRaw
    : startRaw || endRaw
      ? 'custom'
      : defaultPreset;
  if (preset !== 'custom') {
    const { start, end } = presetRange(preset, today);
    return { preset, start, end, days: daysInclusive(start, end), violations: [] };
  }
  const start = parseDateKey(startRaw) ?? presetRange(defaultPreset, today).start;
  const end = parseDateKey(endRaw) ?? today;
  return { preset, start, end, days: daysInclusive(start, end), violations: rangeViolations(start, end, today) };
}

export function readReportFilters(params: QueryLike, prefix: string): ReportFilters {
  const model = params.get(`${prefix}Model`)?.trim() || undefined;
  return {
    siteId: parsePositiveInt(params.get(`${prefix}SiteId`)),
    accountId: parsePositiveInt(params.get(`${prefix}AccountId`)),
    tokenId: parsePositiveInt(params.get(`${prefix}TokenId`)),
    keyId: parsePositiveInt(params.get(`${prefix}KeyId`)),
    model,
  };
}

export function readReportPage(params: QueryLike, prefix: string): number {
  return parsePositiveInt(params.get(`${prefix}Page`)) ?? 1;
}

export function buildReportQuery(
  range: Pick<ResolvedRange, 'start' | 'end'>,
  filters: ReportFilters,
  options: { includeKey?: boolean } = {},
): ReportQueryParams {
  const includeKey = options.includeKey !== false;
  const query: ReportQueryParams = { start: range.start, end: range.end };
  if (filters.siteId !== undefined) query.siteId = filters.siteId;
  if (filters.accountId !== undefined) query.accountId = filters.accountId;
  if (filters.tokenId !== undefined) query.tokenId = filters.tokenId;
  if (includeKey && filters.keyId !== undefined) query.keyId = filters.keyId;
  if (filters.model) query.model = filters.model;
  return query;
}

export function hasReportFilters(filters: ReportFilters, options: { includeKey?: boolean } = {}): boolean {
  const includeKey = options.includeKey !== false;
  return (
    filters.siteId !== undefined ||
    filters.accountId !== undefined ||
    filters.tokenId !== undefined ||
    (includeKey && filters.keyId !== undefined) ||
    Boolean(filters.model)
  );
}

// FR-BILL-034: carry the same window and filters from /cache to /cost.
export function buildCostComparisonLink(
  range: Pick<ResolvedRange, 'start' | 'end'>,
  filters: ReportFilters,
): string {
  const params = new URLSearchParams();
  params.set('costPreset', 'custom');
  params.set('costStart', range.start);
  params.set('costEnd', range.end);
  if (filters.siteId !== undefined) params.set('costSiteId', String(filters.siteId));
  if (filters.accountId !== undefined) params.set('costAccountId', String(filters.accountId));
  if (filters.tokenId !== undefined) params.set('costTokenId', String(filters.tokenId));
  if (filters.keyId !== undefined) params.set('costKeyId', String(filters.keyId));
  if (filters.model) params.set('costModel', filters.model);
  return `/cost?${params.toString()}`;
}
