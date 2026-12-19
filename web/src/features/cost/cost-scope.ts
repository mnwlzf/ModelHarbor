import type { ConsumptionReport, KeySourcesSite } from '../../api/types.ts';
import type { ReportFilters } from './report-range.ts';

export type CostScope = Pick<ReportFilters, 'siteId' | 'accountId' | 'tokenId'>;

// FR-UI-016: legacy links may contain only a child ID. Resolve its parents by ID,
// using historical report groups when a source is no longer configured.
export function resolveCostScope(filters: CostScope, sites: KeySourcesSite[], report?: ConsumptionReport): CostScope {
  const { siteId, accountId, tokenId } = filters;
  if (tokenId !== undefined) {
    for (const site of sites) {
      const account = site.accounts.find((item) => item.tokens.some((token) => token.id === tokenId));
      if (account) return { siteId: siteId ?? site.id, accountId: accountId ?? account.id, tokenId };
    }
    const group = report?.tokens.find((item) => item.tokenId === tokenId);
    return { siteId: siteId ?? (group?.siteId || undefined), accountId: accountId ?? (group?.accountId || undefined), tokenId };
  }
  if (accountId !== undefined) {
    const parent = sites.find((site) => site.accounts.some((item) => item.id === accountId));
    const group = report?.accounts.find((item) => item.accountId === accountId);
    return { siteId: siteId ?? parent?.id ?? (group?.siteId || undefined), accountId };
  }
  return { siteId };
}

export function costScopeParams(scope: CostScope, tab?: 'records') {
  return {
    SiteId: scope.siteId?.toString(), AccountId: scope.accountId?.toString(), TokenId: scope.tokenId?.toString(),
    Tab: tab,
  };
}
