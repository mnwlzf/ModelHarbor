/**
 * Operator-facing time rendering.
 *
 * Every timestamp the product shows is rendered as `YYYY-MM-DD HH:mm:ss` in the
 * configured business zone, regardless of the browser's time zone: the gateway's
 * operators read deadlines and request history in one agreed zone, and a client
 * laptop set to another zone must not shift a deadline by hours.
 *
 * The zone comes from the server (`GET /status` → `timeZone`) and defaults to
 * Asia/Shanghai until that read lands, which is also the server's default. The
 * API keeps RFC3339 instants (they sort and compare); only this display layer
 * converts, by shifting the epoch and reading UTC getters — deterministic, and
 * needs no Intl/timeZone support in the runtime.
 */

const DEFAULT_OFFSET_MINUTES = 8 * 60;
const DEFAULT_ZONE_NAME = 'Asia/Shanghai';

const pad = (value: number, width = 2) => String(value).padStart(width, '0');

let zoneOffsetMinutes = DEFAULT_OFFSET_MINUTES;
let zoneName = DEFAULT_ZONE_NAME;

/** Apply the server's business zone. Called once after `/status`. */
export function setBusinessZone(offsetMinutes: number, name?: string): void {
  if (Number.isFinite(offsetMinutes) && Math.abs(offsetMinutes) <= 14 * 60) {
    zoneOffsetMinutes = Math.round(offsetMinutes);
  }
  if (name) zoneName = name;
}

/** The configured zone's IANA name, for labels such as「今日（Asia/Shanghai）」. */
export function businessZoneName(): string {
  return zoneName;
}

/** `+08:00` / `-05:30` for the configured zone, used in API payloads. */
export function businessZoneSuffix(): string {
  const sign = zoneOffsetMinutes < 0 ? '-' : '+';
  const total = Math.abs(zoneOffsetMinutes);
  return `${sign}${pad(Math.floor(total / 60))}:${pad(total % 60)}`;
}

/** The configured zone's offset in milliseconds (east positive). */
export function businessZoneOffsetMs(): number {
  return zoneOffsetMinutes * 60_000;
}

export const EMPTY_TIME = '—';

/** Shift an instant into the business wall clock, or null when it is unparseable. */
function wallClock(value: string | number | Date | null | undefined): Date | null {
  if (value === null || value === undefined || value === '') return null;
  const date = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(date.getTime())) return null;
  return new Date(date.getTime() + zoneOffsetMinutes * 60_000);
}

/** `2026-12-08 11:24:11` (business zone), or `—` when there is no usable value. */
export function formatTime(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  return `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())}`;
}

/** `2026-12-08` (business zone). */
export function formatDate(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  return `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())}`;
}

/** `11:24:11` (business zone). */
export function formatClock(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  return `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())}`;
}

/** `2026-12-08 11:24` (business zone), the form a minute-precision input echoes. */
export function formatMinute(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return '';
  return `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}`;
}

/**
 * A relative label for recent instants, falling back to the absolute
 * business-zone stamp once it is older than a week (or in the future by more
 * than a minute).
 */
export function relativeTime(value: string | number | Date | null | undefined, now: number = Date.now()): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  const diff = now - (date.getTime() - zoneOffsetMinutes * 60_000);
  if (diff < 0) return diff > -60_000 ? '刚刚' : formatTime(value);
  if (diff < 60_000) return '刚刚';
  if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} 分钟前`;
  if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} 小时前`;
  if (diff < 7 * 86_400_000) return `${Math.floor(diff / 86_400_000)} 天前`;
  return formatTime(value);
}

/** `3.2s` / `820ms` for a duration in milliseconds. */
export function formatDuration(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || Number.isNaN(ms)) return EMPTY_TIME;
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.floor(ms / 60_000)}m${pad(Math.round((ms % 60_000) / 1000))}s`;
}

/**
 * Convert what an operator typed into the canonical instant the API stores.
 * Accepts `2027-01-01 00:00:00`, `2027-01-01 00:00`, `2027-01-01` and RFC3339;
 * zone-less input is read in the business zone. Returns '' for an empty field
 * and throws for an unparseable one, so a form can surface the error instead of
 * losing the text.
 */
export function toApiTime(text: string | null | undefined): string {
  const trimmed = (text ?? '').trim();
  if (trimmed === '') return '';
  // A zone-less form is read in the business zone; anything carrying a zone (Z or
  // ±hh:mm) goes through Date so the instant is respected rather than relabelled.
  const match = trimmed.match(/^(\d{4})-(\d{2})-(\d{2})(?:[ T](\d{2}):(\d{2})(?::(\d{2}))?)?$/);
  if (match) {
    const [, year, month, day, hour = '00', minute = '00', second = '00'] = match;
    const stamp = Date.UTC(+year, +month - 1, +day, +hour, +minute, +second);
    const check = new Date(stamp);
    const valid = check.getUTCFullYear() === +year && check.getUTCMonth() === +month - 1 && check.getUTCDate() === +day
      && check.getUTCHours() === +hour && check.getUTCMinutes() === +minute && check.getUTCSeconds() === +second;
    if (!valid) throw new Error('时间不存在：请检查日期与时间');
    return `${year}-${month}-${day}T${hour}:${minute}:${second}${businessZoneSuffix()}`;
  }
  const parsed = new Date(trimmed);
  if (Number.isNaN(parsed.getTime())) throw new Error('时间格式无效：请使用 2027-01-01 00:00:00（' + businessZoneSuffix() + '）');
  return `${formatDate(parsed)}T${formatClock(parsed)}${businessZoneSuffix()}`;
}

/** The current instant in the same canonical form, for "now + N days" presets. */
export function nowApiTime(offsetMs = 0): string {
  return toApiTime(new Date(Date.now() + offsetMs).toISOString());
}

/**
 * `2027-01-01 00:00:00` for an input that echoes an existing deadline. Empty
 * stays empty (an unfilled form field), never an em dash.
 */
export function inputTime(value: string | number | Date | null | undefined): string {
  return wallClock(value) ? formatTime(value) : '';
}

/** `2027-01-01T00:00:00+08:00` style example for placeholders. */
export const TIME_PLACEHOLDER = '2027-01-01 00:00:00';

/** The business-zone day key (`YYYY-MM-DD`) of an instant; "today" by default. */
export function todayKey(now: Date = new Date()): string {
  return formatDate(now);
}

/** The instant at which the business day containing `now` started. */
export function businessDayStart(now: Date = new Date()): Date {
  const shifted = new Date(now.getTime() + zoneOffsetMinutes * 60_000);
  const midnightUtc = Date.UTC(shifted.getUTCFullYear(), shifted.getUTCMonth(), shifted.getUTCDate());
  return new Date(midnightUtc - zoneOffsetMinutes * 60_000);
}