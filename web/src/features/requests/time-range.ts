// FR-UI-005 / FR-UI-015: request-log time selection is URL-driven.
// Pure functions with no imports so the node test runner can load them directly.
//
// Rules:
//   - Missing `time` (and no legacy `from` / `to`) means the default business day "today".
//     The default window is not an active filter: it shows no condition tag and keeps the
//     empty state scoped to today instead of claiming the system has never had requests.
//   - Presets store only the preset name; "today / yesterday / 7d / 30d / month" are
//     recomputed from the business-zone today on every render (cross-midnight roll).
//   - `all` is explicit in the URL (`time=all`) because absence now means today. It sends
//     no time condition and is not an active filter.
//   - Only "custom" stores explicit YYYY-MM-DD dates in the URL. Legacy links that only
//     carry `from` / `to` keep resolving to "custom".
//   - A custom range whose start is after its end is invalid: the page shows a warning and
//     ignores the time condition (existing behaviour), never silently swapping the dates.

export const REQUEST_TIME_PRESETS = ['today', 'yesterday', '7d', '30d', 'month', 'all', 'custom'] as const;
export type RequestTimePreset = (typeof REQUEST_TIME_PRESETS)[number];
export const DEFAULT_REQUEST_TIME_PRESET: RequestTimePreset = 'today';

export interface RequestTimeQuery {
  get(name: string): string | null;
}

export interface RequestTimeState {
  /** Resolved selection; always defined because the page now defaults to "today". */
  preset: RequestTimePreset;
  /** Raw custom date keys from the URL (only for custom): date picker and tag use them. */
  fromDay?: string;
  toDay?: string;
  /** Inclusive business-day bounds applied to the query; undefined = unbounded on that side. */
  effectiveFrom?: string;
  effectiveTo?: string;
  /** Custom range with both ends present and start > end. */
  rangeInvalid: boolean;
  /** The default today window; not counted as an active filter. */
  isDefault: boolean;
  /** Non-default bounded window (yesterday / 7d / 30d / month / custom): tag + active filter. */
  isFilter: boolean;
}

export function isRequestTimePreset(value: string | null | undefined): value is RequestTimePreset {
  return value !== null && value !== undefined && (REQUEST_TIME_PRESETS as readonly string[]).includes(value);
}

export function parseRequestDateKey(raw: string | null | undefined): string | undefined {
  if (!raw) return undefined;
  const value = raw.trim();
  const match = /^(\d{4}-\d{2}-\d{2})/.exec(value);
  if (!match) return undefined;
  const key = match[1];
  const parsed = new Date(`${key}T00:00:00Z`);
  if (Number.isNaN(parsed.getTime()) || parsed.toISOString().slice(0, 10) !== key) return undefined;
  return key;
}

function shiftDay(day: string, offset: number): string {
  const [year, month, date] = day.split('-').map(Number);
  const value = new Date(Date.UTC(year, month - 1, date));
  value.setUTCDate(value.getUTCDate() + offset);
  return value.toISOString().slice(0, 10);
}

function presetDays(
  preset: Exclude<RequestTimePreset, 'all' | 'custom'>,
  today: string,
): { from: string; to: string } {
  switch (preset) {
    case 'today':
      return { from: today, to: today };
    case 'yesterday': {
      const day = shiftDay(today, -1);
      return { from: day, to: day };
    }
    case '7d':
      return { from: shiftDay(today, -6), to: today };
    case '30d':
      return { from: shiftDay(today, -29), to: today };
    case 'month':
    default:
      return { from: `${today.slice(0, 8)}01`, to: today };
  }
}

export function resolveRequestTime(params: RequestTimeQuery, today: string): RequestTimeState {
  const rawTime = params.get('time')?.trim() || undefined;
  const fromDay = parseRequestDateKey(params.get('from'));
  const toDay = parseRequestDateKey(params.get('to'));
  let preset: RequestTimePreset;
  if (isRequestTimePreset(rawTime)) preset = rawTime;
  else if (fromDay || toDay) preset = 'custom';
  else preset = DEFAULT_REQUEST_TIME_PRESET;

  const rangeInvalid = preset === 'custom' && Boolean(fromDay && toDay && fromDay > toDay);
  let effectiveFrom: string | undefined;
  let effectiveTo: string | undefined;
  if (preset === 'custom') {
    if (!rangeInvalid) {
      effectiveFrom = fromDay;
      effectiveTo = toDay;
    }
  } else if (preset !== 'all') {
    const days = presetDays(preset, today);
    effectiveFrom = days.from;
    effectiveTo = days.to;
  }
  return {
    preset,
    fromDay: preset === 'custom' ? fromDay : undefined,
    toDay: preset === 'custom' ? toDay : undefined,
    effectiveFrom,
    effectiveTo,
    rangeInvalid,
    isDefault: preset === DEFAULT_REQUEST_TIME_PRESET,
    isFilter: preset !== DEFAULT_REQUEST_TIME_PRESET && preset !== 'all',
  };
}
