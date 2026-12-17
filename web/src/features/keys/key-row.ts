// FR-UI-014: pure row helpers for the compact distribution key table.
// No imports on purpose: the node test runner loads this file directly.

export interface KeyRowLike {
  id?: number;
  name: string;
  prefix?: string;
  enabled: boolean;
  revoked?: boolean;
  expiresAt?: string;
  siteIds?: number[];
  accountIds?: number[];
  tokenIds?: number[];
  sourceRules?: { site?: string[]; account?: string[]; token?: string[] };
  models?: string[];
  scope?: { mode?: string; allow?: string[]; exclude?: string[] };
  minRate?: number | null;
  maxRate?: number | null;
  maxRpm: number;
  maxInflight: number;
  budgetMicro: number | null;
  maxRequestMicro: number | null;
  visibleModelCount?: number;
}

export interface SourceNameTree {
  sites?: Array<{
    id: number;
    name: string;
    accounts?: Array<{ id: number; name: string; tokens?: Array<{ id: number; name: string }> }>;
  }>;
}

export interface SourceNameIndex {
  site: Map<number, string>;
  account: Map<number, string>;
  token: Map<number, string>;
}

export function buildSourceNameIndex(sources: SourceNameTree | undefined): SourceNameIndex {
  const index: SourceNameIndex = { site: new Map(), account: new Map(), token: new Map() };
  for (const site of sources?.sites ?? []) {
    index.site.set(site.id, site.name);
    for (const account of site.accounts ?? []) {
      index.account.set(account.id, account.name);
      for (const token of account.tokens ?? []) index.token.set(token.id, token.name);
    }
  }
  return index;
}

function rulesOf(key: KeyRowLike): string[] {
  return [
    ...(key.sourceRules?.site ?? []),
    ...(key.sourceRules?.account ?? []),
    ...(key.sourceRules?.token ?? []),
  ].filter((rule) => rule.trim() !== '');
}

/** True when the key restricts sources by explicit IDs or name rules. */
export function isSourceLimited(key: KeyRowLike): boolean {
  return (
    (key.siteIds?.length ?? 0) > 0 ||
    (key.accountIds?.length ?? 0) > 0 ||
    (key.tokenIds?.length ?? 0) > 0 ||
    rulesOf(key).length > 0
  );
}

/**
 * Names of the explicitly authorized sources, in site → account → upstream key
 * order, followed by the raw name rules. Unknown IDs fall back to `#<id>` so a
 * deleted source never disappears from the row.
 */
export function sourceNamesOf(key: KeyRowLike, index: SourceNameIndex): string[] {
  const names: string[] = [];
  for (const id of key.siteIds ?? []) names.push(index.site.get(id) ?? `#${id}`);
  for (const id of key.accountIds ?? []) names.push(index.account.get(id) ?? `#${id}`);
  for (const id of key.tokenIds ?? []) names.push(index.token.get(id) ?? `#${id}`);
  return [...names, ...rulesOf(key)];
}

/** Model rules the key explicitly allows (scope first, legacy list otherwise). */
export function allowedModelRules(key: KeyRowLike): string[] {
  if (key.scope) return key.scope.mode === 'allow' ? [...(key.scope.allow ?? [])] : [];
  return [...(key.models ?? [])];
}

/**
 * FR-UI-014「设有限制」: the key configures at least one quota, rate-window,
 * RPM or concurrency limit. Model/source scope is not counted here.
 */
export function hasKeyLimits(key: KeyRowLike): boolean {
  return (
    key.budgetMicro !== null && key.budgetMicro !== undefined ||
    key.maxRequestMicro !== null && key.maxRequestMicro !== undefined ||
    key.maxRpm > 0 ||
    key.maxInflight > 0 ||
    (key.minRate !== null && key.minRate !== undefined) ||
    (key.maxRate !== null && key.maxRate !== undefined)
  );
}

/** Lower-cased haystack for the table search box. */
export function keySearchText(key: KeyRowLike, sourceNames: readonly string[]): string {
  return [
    key.name,
    key.prefix ?? '',
    ...sourceNames,
    ...allowedModelRules(key),
    ...(key.scope?.exclude ?? []),
  ]
    .join(' ')
    .toLowerCase();
}

/** Clamp a 1-based page into the available range. */
export function clampPage(page: number, pageCount: number): number {
  if (!Number.isFinite(page) || page < 1) return 1;
  return Math.min(Math.trunc(page), Math.max(1, pageCount));
}

/** Inclusive 1-based row range shown on the current page. */
export function pageRange(total: number, page: number, pageSize: number): { start: number; end: number } {
  if (total <= 0) return { start: 0, end: 0 };
  const start = (page - 1) * pageSize + 1;
  return { start, end: Math.min(page * pageSize, total) };
}
