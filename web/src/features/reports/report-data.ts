import type { ReportFilters, ResolvedRange } from '../cost/report-range';

export function tokenVolume(row: { input: number; output: number; cacheRead: number; cacheCreation: number }) {
  return row.input + row.output + row.cacheRead + row.cacheCreation;
}

export function reportDetailLink(path: '/cost' | '/pricing' | '/cache', range: Pick<ResolvedRange, 'start' | 'end'>, filters: ReportFilters): string {
  const prefix = path === '/pricing' ? 'price' : path.slice(1);
  const params = new URLSearchParams({ [`${prefix}Preset`]: 'custom', [`${prefix}Start`]: range.start, [`${prefix}End`]: range.end });
  for (const [suffix, value] of Object.entries({ SiteId: filters.siteId, AccountId: filters.accountId, TokenId: filters.tokenId, KeyId: path === '/pricing' ? undefined : filters.keyId, Model: filters.model })) {
    if (value !== undefined) params.set(`${prefix}${suffix}`, String(value));
  }
  return `${path}?${params}`;
}
