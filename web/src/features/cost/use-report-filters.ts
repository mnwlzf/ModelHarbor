// Shared report filter state: URL is the single source of truth (FR-UI-004),
// presets are recomputed against the business-zone today on every minute tick
// (FR-UI-005), and only "custom" writes explicit dates to the URL.
import { useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useRuntime } from '@/app/runtime';
import type { ReportGroupKind } from '@/api/types';
import { todayInZone } from '@/lib/format';
import {
  buildReportQuery,
  hasReportFilters,
  readReportFilters,
  readReportPage,
  resolveReportRange,
  type ReportFilters,
  type ReportPreset,
  type ReportQueryParams,
  type ResolvedRange,
} from './report-range';

export type ReportPrefix = 'cost' | 'price' | 'cache';

export interface ReportGroupFields {
  name: string;
  siteId: number;
  accountId: number;
  tokenId: number;
  keyId: number;
}

export interface ReportFilterOptions {
  /** false for /pricing, which has no distribution-key dimension. */
  includeKey?: boolean;
}

export function useReportFilters(prefix: ReportPrefix, options: ReportFilterOptions = {}) {
  const includeKey = options.includeKey !== false;
  const { timeZone } = useRuntime();
  const [searchParams, setSearchParams] = useSearchParams();
  const [now, setNow] = useState(() => Date.now());

  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, []);

  // Business day: when the page stays open across the business-zone midnight,
  // "today / 7d / 30d" roll forward without a reload.
  const today = todayInZone(timeZone, new Date(now));

  const range: ResolvedRange = useMemo(
    () =>
      resolveReportRange(
        searchParams.get(`${prefix}Preset`),
        searchParams.get(`${prefix}Start`),
        searchParams.get(`${prefix}End`),
        today,
      ),
    [searchParams, prefix, today],
  );
  const filters: ReportFilters = useMemo(() => readReportFilters(searchParams, prefix), [searchParams, prefix]);
  const page = readReportPage(searchParams, prefix);
  const query: ReportQueryParams = useMemo(
    () => buildReportQuery(range, filters, { includeKey }),
    [range, filters, includeKey],
  );
  const hasFilters = hasReportFilters(filters, { includeKey });

  const update = (mutate: (next: URLSearchParams) => void) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        mutate(next);
        return next;
      },
      { replace: true },
    );
  };

  // Any filter or range change goes back to page 1 (FR-UX-012).
  const setValues = (values: Record<string, string | undefined>, keepPage = false) => {
    update((next) => {
      for (const [name, value] of Object.entries(values)) {
        if (value === undefined || value === '') next.delete(`${prefix}${name}`);
        else next.set(`${prefix}${name}`, value);
      }
      if (!keepPage) next.delete(`${prefix}Page`);
    });
  };

  const setPreset = (preset: ReportPreset) => {
    if (preset === 'custom') {
      setValues({ Preset: 'custom', Start: range.start, End: range.end });
      return;
    }
    setValues({ Preset: preset, Start: undefined, End: undefined });
  };

  const setCustomRange = (start: string, end: string) => {
    setValues({ Preset: 'custom', Start: start, End: end });
  };

  // FR-BILL-034: switching site clears account + upstream key; switching account clears upstream key.
  const selectSite = (siteId?: number) => {
    setValues({
      SiteId: siteId ? String(siteId) : undefined,
      AccountId: undefined,
      TokenId: undefined,
    });
  };

  const selectAccount = (accountId?: number) => {
    setValues({ AccountId: accountId ? String(accountId) : undefined, TokenId: undefined });
  };

  const selectToken = (tokenId?: number) => {
    setValues({ TokenId: tokenId ? String(tokenId) : undefined });
  };

  const selectKey = (keyId?: number) => {
    setValues({ KeyId: keyId ? String(keyId) : undefined });
  };

  const setModel = (model?: string) => {
    setValues({ Model: model?.trim() || undefined });
  };

  const clearFilters = () => {
    setValues({
      SiteId: undefined,
      AccountId: undefined,
      TokenId: undefined,
      KeyId: undefined,
      Model: undefined,
    });
  };

  // Dimension tables drill down into the same filters; entity ids of 0 mean "not set".
  const selectGroup = (kind: ReportGroupKind, group: ReportGroupFields) => {
    switch (kind) {
      case 'model':
        if (group.name) setValues({ Model: group.name });
        break;
      case 'site':
        if (group.siteId > 0) setValues({ SiteId: String(group.siteId), AccountId: undefined, TokenId: undefined });
        break;
      case 'account':
        if (group.accountId > 0) {
          setValues({
            SiteId: group.siteId > 0 ? String(group.siteId) : undefined,
            AccountId: String(group.accountId),
            TokenId: undefined,
          });
        }
        break;
      case 'token':
        if (group.tokenId > 0) setValues({ TokenId: String(group.tokenId) });
        break;
      case 'key':
        if (group.keyId > 0) setValues({ KeyId: String(group.keyId) });
        break;
      default:
        break;
    }
  };

  const setPage = (nextPage: number) => {
    setValues({ Page: nextPage > 1 ? String(nextPage) : undefined }, true);
  };

  const getExtra = (name: string): string | null => searchParams.get(`${prefix}${name}`);

  const setExtra = (name: string, value: string | undefined, keepPage = false) => {
    setValues({ [name]: value }, keepPage);
  };

  // One URL write for several prefixed suffixes; use this instead of calling two setters
  // in the same handler, because each setter navigates from the current location.
  const setMany = (values: Record<string, string | undefined>, keepPage = false) => {
    setValues(values, keepPage);
  };

  return {
    prefix,
    includeKey,
    today,
    timeZone,
    range,
    filters,
    page,
    query,
    hasFilters,
    setPreset,
    setCustomRange,
    selectSite,
    selectAccount,
    selectToken,
    selectKey,
    setModel,
    clearFilters,
    selectGroup,
    setPage,
    getExtra,
    setExtra,
    setMany,
  };
}

export type ReportFilterController = ReturnType<typeof useReportFilters>;
