// Label/colour dictionaries and code localization for the billing report pages.
// Technical enums stay as-is in data; the presentation layer maps them through i18n
// (FR-I18N-007) and localizes stable codes through errors.<code> (FR-I18N-006).
// Key maps live next to the components that use them so i18n:check can see the literal
// keys under that page's namespace.
import i18n from '@/i18n';
import { DASH } from '@/lib/format';

export function labelOrRaw(
  keys: Record<string, string>,
  value: string | null | undefined,
  namespace: string,
): string {
  if (!value) return DASH;
  const short = keys[value];
  if (short) {
    const full = `${namespace}:${short}`;
    if (i18n.exists(full)) return i18n.t(full);
  }
  return `${value}?`;
}

export function codeLabel(code: string | null | undefined): string {
  if (!code) return DASH;
  const value = code.trim();
  if (!value) return DASH;
  const key = `errors:${value}`;
  return i18n.exists(key) ? i18n.t(key) : value;
}

// Upstream identity shown as "site / account / upstream key"; deleted entities fall back to
// their numeric id instead of leaving an empty segment.
export function upstreamLabel(parts: {
  siteName?: string | null;
  siteId?: number;
  accountName?: string | null;
  accountId?: number;
  tokenName?: string | null;
  tokenId?: number;
}): string {
  const site = parts.siteName || (parts.siteId ? i18n.t('common:filter.siteFallback', { id: parts.siteId }) : '');
  const account =
    parts.accountName || (parts.accountId ? i18n.t('common:filter.accountFallback', { id: parts.accountId }) : '');
  const token = parts.tokenName || (parts.tokenId ? i18n.t('common:filter.tokenFallback', { id: parts.tokenId }) : '');
  return [site, account, token].filter(Boolean).join(' / ') || DASH;
}

export const DAY_STATE_COLORS: Record<string, string> = {
  settled: 'green',
  partial: 'orange',
  empty: 'default',
  today: 'blue',
};

export const PRICE_DIRECTION_COLORS: Record<string, string> = {
  flat: 'default',
  up: 'red',
  down: 'green',
  tiered: 'orange',
  mixed: 'gold',
};

export const PRICE_FLAG_COLORS: Record<string, string> = {
  raised: 'red',
  lowered: 'green',
  tiered: 'orange',
  mixed: 'gold',
  above_peers: 'volcano',
  above_configured: 'red',
  rate_changed: 'purple',
};

export const RECORD_STATUS_COLORS: Record<string, string> = {
  matched: 'green',
  pending: 'blue',
  expired: 'orange',
  unmatchable: 'orange',
  detached: 'orange',
  not_applicable: 'default',
};
