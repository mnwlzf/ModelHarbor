/**
 * Operator-facing time rendering.
 *
 * Every timestamp the product shows is rendered as `YYYY-MM-DD HH:mm:ss` in
 * UTC+8, regardless of the browser's time zone: the gateway's operators read
 * deadlines and request history in Shanghai time, and a client laptop set to
 * another zone must not shift a deadline by hours. The API keeps RFC3339
 * instants (they sort and compare); only this display layer converts.
 *
 * The conversion is done by shifting the epoch and reading UTC getters, which is
 * deterministic and needs no Intl/timeZone support in the runtime.
 */

const ZONE_OFFSET_MS = 8 * 60 * 60 * 1000;

export const EMPTY_TIME = '—';

const pad = (value: number, width = 2) => String(value).padStart(width, '0');

/** Shift an instant into the UTC+8 wall clock, or null when it is unparseable. */
function wallClock(value: string | number | Date | null | undefined): Date | null {
  if (value === null || value === undefined || value === '') return null;
  const date = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(date.getTime())) return null;
  return new Date(date.getTime() + ZONE_OFFSET_MS);
}

/** `2026-12-08 11:24:11` (UTC+8), or `—` when there is no usable value. */
export function formatTime(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  return `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())}`;
}

/** `2026-12-08` (UTC+8). */
export function formatDate(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  return `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())}`;
}

/** `11:24:11` (UTC+8). */
export function formatClock(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  return `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())}`;
}

/** `2026-12-08 11:24` (UTC+8), the form a minute-precision input echoes. */
export function formatMinute(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return '';
  return `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}`;
}

/**
 * A relative label for recent instants, falling back to the absolute UTC+8
 * stamp once it is older than a week (or in the future by more than a minute).
 */
export function relativeTime(value: string | number | Date | null | undefined, now: number = Date.now()): string {
  const date = wallClock(value);
  if (!date) return EMPTY_TIME;
  const diff = now - (date.getTime() - ZONE_OFFSET_MS);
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
 * zone-less input is read as UTC+8. Returns '' for an empty field and throws for
 * an unparseable one, so a form can surface the error instead of losing the text.
 */
export function toApiTime(text: string | null | undefined): string {
  const trimmed = (text ?? '').trim();
  if (trimmed === '') return '';
  // A zone-less form is read as UTC+8; anything carrying a zone (Z or ±hh:mm)
  // goes through Date so the instant is respected rather than relabelled.
  const match = trimmed.match(/^(\d{4})-(\d{2})-(\d{2})(?:[ T](\d{2}):(\d{2})(?::(\d{2}))?)?$/);
  if (match) {
    const [, year, month, day, hour = '00', minute = '00', second = '00'] = match;
    const stamp = Date.UTC(+year, +month - 1, +day, +hour, +minute, +second);
    const check = new Date(stamp);
    const valid = check.getUTCFullYear() === +year && check.getUTCMonth() === +month - 1 && check.getUTCDate() === +day
      && check.getUTCHours() === +hour && check.getUTCMinutes() === +minute && check.getUTCSeconds() === +second;
    if (!valid) throw new Error('时间不存在：请检查日期与时间');
    return `${year}-${month}-${day}T${hour}:${minute}:${second}+08:00`;
  }
  const parsed = new Date(trimmed);
  if (Number.isNaN(parsed.getTime())) throw new Error('时间格式无效：请使用 2027-01-01 00:00:00（UTC+8）');
  return `${formatDate(parsed)}T${formatClock(parsed)}+08:00`;
}

/** The current instant in the same canonical form, for "now + N days" presets. */
export function nowApiTime(offsetMs = 0): string {
  return toApiTime(new Date(Date.now() + offsetMs).toISOString());
}

/** `2027-01-01 00:00:00` for an input that echoes an existing deadline. */
export function inputTime(value: string | number | Date | null | undefined): string {
  const date = wallClock(value);
  if (!date) return '';
  return formatTime(value);
}

/** `2027-01-01T00:00:00+08:00` style example for placeholders. */
export const TIME_PLACEHOLDER = '2027-01-01 00:00:00';
