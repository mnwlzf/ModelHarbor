import { ApiError } from '@/api/client';
import type {
  KeyPolicy,
  KeySources,
  KeySourcesAccount,
  KeySourcesSite,
  KeySourcesToken,
  SourceRules,
} from '@/api/types';
import type { BusinessState } from '@/lib/status';

// FR-DK-009: the same closed set the gateway validates.
export const STRATEGIES = [
  'priority',
  'round_robin',
  'cost_first',
  'stable_first',
  'balanced',
  'fair_share',
] as const;

export type ScopeValue = {
  mode: 'all' | 'allow';
  allow: string[];
  exclude: string[];
};

export type SourceSelectionValue = {
  siteIds: number[];
  accountIds: number[];
  tokenIds: number[];
  sourceRules: Required<SourceRules>;
};

export type SourceKind = 'site' | 'account' | 'token';

export interface SourceIndex {
  siteById: Map<number, KeySourcesSite>;
  accountById: Map<number, { account: KeySourcesAccount; site: KeySourcesSite }>;
  tokenById: Map<number, { token: KeySourcesToken; account: KeySourcesAccount; site: KeySourcesSite }>;
}

function sortedUnique(values: Iterable<number>): number[] {
  return [...new Set(values)].sort((a, b) => a - b);
}

export function cleanRules(rules: readonly string[] | null | undefined): string[] {
  if (!rules) return [];
  const cleaned: string[] = [];
  for (const raw of rules) {
    const rule = raw.trim();
    if (rule) cleaned.push(rule);
  }
  return cleaned;
}

export function normalizeSourceRules(rules: SourceRules | undefined): Required<SourceRules> {
  return {
    site: cleanRules(rules?.site),
    account: cleanRules(rules?.account),
    token: cleanRules(rules?.token),
  };
}

// FR-DK-011/013: scope wins over legacy models; an empty legacy list means all.
export function scopeOf(policy: KeyPolicy | null | undefined): ScopeValue {
  if (policy?.scope) {
    const mode: ScopeValue['mode'] = policy.scope.mode === 'allow' ? 'allow' : 'all';
    return {
      mode,
      allow: mode === 'all' ? [] : [...(policy.scope.allow ?? [])],
      exclude: [...(policy.scope.exclude ?? [])],
    };
  }
  const models = [...(policy?.models ?? [])];
  return models.length > 0
    ? { mode: 'allow', allow: models, exclude: [] }
    : { mode: 'all', allow: [], exclude: [] };
}

export function selectionOf(policy: KeyPolicy | null | undefined): SourceSelectionValue {
  return {
    siteIds: [...(policy?.siteIds ?? [])],
    accountIds: [...(policy?.accountIds ?? [])],
    tokenIds: [...(policy?.tokenIds ?? [])],
    sourceRules: normalizeSourceRules(policy?.sourceRules),
  };
}

export function isSourceRestricted(policy: KeyPolicy | null | undefined): boolean {
  if (!policy) return false;
  const rules = policy.sourceRules;
  return (
    (policy.siteIds?.length ?? 0) > 0 ||
    (policy.accountIds?.length ?? 0) > 0 ||
    (policy.tokenIds?.length ?? 0) > 0 ||
    (rules?.site?.length ?? 0) > 0 ||
    (rules?.account?.length ?? 0) > 0 ||
    (rules?.token?.length ?? 0) > 0
  );
}

export function isExpired(expiresAt: string | null | undefined, now = Date.now()): boolean {
  if (!expiresAt) return false;
  const time = Date.parse(expiresAt);
  return Number.isFinite(time) && time <= now;
}

// The four business states are the only labels shown in the main column (FR-UI-003).
export function keyBusinessState(policy: KeyPolicy): BusinessState {
  if (policy.revoked) return 'disabled';
  if (!policy.enabled) return 'disabled';
  if (isExpired(policy.expiresAt)) return 'disabled';
  return 'available';
}

export type KeyStatusDetail = 'available' | 'disabled' | 'revoked' | 'expired';

export function keyStatusDetail(policy: KeyPolicy): KeyStatusDetail {
  if (policy.revoked) return 'revoked';
  if (isExpired(policy.expiresAt)) return 'expired';
  if (!policy.enabled) return 'disabled';
  return 'available';
}

export function formatLocale(language: string | undefined): string {
  return language && language !== 'pseudo' ? language : 'zh-CN';
}

export function parseSourceKey(raw: string): { kind: SourceKind; id: number } | null {
  const match = /^(site|account|token):(\d+)$/.exec(raw);
  if (!match) return null;
  return { kind: match[1] as SourceKind, id: Number(match[2]) };
}

export function buildSourceIndex(sources: KeySources | undefined): SourceIndex {
  const siteById = new Map<number, KeySourcesSite>();
  const accountById = new Map<number, { account: KeySourcesAccount; site: KeySourcesSite }>();
  const tokenById = new Map<number, { token: KeySourcesToken; account: KeySourcesAccount; site: KeySourcesSite }>();
  for (const site of sources?.sites ?? []) {
    siteById.set(site.id, site);
    for (const account of site.accounts ?? []) {
      accountById.set(account.id, { account, site });
      for (const token of account.tokens ?? []) {
        tokenById.set(token.id, { token, account, site });
      }
    }
  }
  return { siteById, accountById, tokenById };
}

export function sourceCheckedKeys(selection: SourceSelectionValue): string[] {
  return [
    ...selection.siteIds.map((id) => `site:${id}`),
    ...selection.accountIds.map((id) => `account:${id}`),
    ...selection.tokenIds.map((id) => `token:${id}`),
  ];
}

// FR-DK-017/019: a checked parent covers its descendants. Keep only the
// shallowest selected ID per branch so the stored policy stays future-proof.
export function collapseSourceChecked(
  keys: readonly (string | number | bigint)[],
  index: SourceIndex,
): { siteIds: number[]; accountIds: number[]; tokenIds: number[] } {
  const sites = new Set<number>();
  const accounts = new Set<number>();
  const tokens = new Set<number>();
  for (const raw of keys) {
    const parsed = parseSourceKey(String(raw));
    if (!parsed) continue;
    if (parsed.kind === 'site') sites.add(parsed.id);
    else if (parsed.kind === 'account') accounts.add(parsed.id);
    else tokens.add(parsed.id);
  }
  for (const siteId of sites) {
    for (const account of index.siteById.get(siteId)?.accounts ?? []) {
      accounts.delete(account.id);
      for (const token of account.tokens ?? []) tokens.delete(token.id);
    }
  }
  for (const accountId of accounts) {
    for (const token of index.accountById.get(accountId)?.account.tokens ?? []) {
      tokens.delete(token.id);
    }
  }
  return {
    siteIds: sortedUnique(sites),
    accountIds: sortedUnique(accounts),
    tokenIds: sortedUnique(tokens),
  };
}

export function microInputValue(value: number | null | undefined): string {
  return value === null || value === undefined ? '' : String(value);
}

export type MicroParse = { ok: true; value: number | null } | { ok: false };

// Amounts stay integer micro units. BigInt validation avoids float arithmetic
// and rejects values the JSON number contract cannot represent exactly.
export function parseMicroInput(raw: string | null | undefined): MicroParse {
  const value = (raw ?? '').trim();
  if (!value) return { ok: true, value: null };
  if (!/^\d+$/.test(value)) return { ok: false };
  const parsed = BigInt(value);
  if (parsed > BigInt(Number.MAX_SAFE_INTEGER)) return { ok: false };
  return { ok: true, value: Number(parsed) };
}

export function isValidMicroInput(raw: string | null | undefined): boolean {
  return parseMicroInput(raw).ok;
}

const RFC3339_PATTERN = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const WALL_CLOCK_PATTERN = /^(\d{4})-(\d{2})-(\d{2}) (\d{2}):(\d{2}):(\d{2})$/;
const DATE_ONLY_PATTERN = /^(\d{4})-(\d{2})-(\d{2})$/;

// FR-DK-008: RFC3339 or the operator wall clock; the server interprets the
// latter in the business time zone, so the form only checks its shape.
export function isValidOperatorTimeInput(raw: string): boolean {
  const value = raw.trim();
  if (!value) return true;
  if (RFC3339_PATTERN.test(value)) return Number.isFinite(Date.parse(value));
  const match = WALL_CLOCK_PATTERN.exec(value) ?? DATE_ONLY_PATTERN.exec(value);
  if (!match) return false;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4] ?? '0');
  const minute = Number(match[5] ?? '0');
  const second = Number(match[6] ?? '0');
  if (month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59) {
    return false;
  }
  const valueDate = new Date(Date.UTC(year, month - 1, day, hour, minute, second));
  return (
    valueDate.getUTCFullYear() === year &&
    valueDate.getUTCMonth() === month - 1 &&
    valueDate.getUTCDate() === day
  );
}

export function wallClockInZone(value: string | null | undefined, timeZone: string): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  try {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hourCycle: 'h23',
    }).formatToParts(date);
    const pick = (type: string) => parts.find((part) => part.type === type)?.value ?? '';
    return `${pick('year')}-${pick('month')}-${pick('day')} ${pick('hour')}:${pick('minute')}:${pick('second')}`;
  } catch {
    return value.slice(0, 19).replace('T', ' ');
  }
}

// Strips list-only fields before preview/save: the admin decoder is strict and
// rejects unknown JSON fields (MH-SPEC-10 §1.2).
export function previewDraft(policy: KeyPolicy): KeyPolicy {
  const scope = scopeOf(policy);
  const selection = selectionOf(policy);
  const draft: KeyPolicy = {
    name: policy.name,
    enabled: policy.enabled,
    siteIds: selection.siteIds,
    accountIds: selection.accountIds,
    tokenIds: selection.tokenIds,
    sourceRules: normalizeSourceRules(selection.sourceRules),
    scope: {
      mode: scope.mode,
      allow: cleanRules(scope.allow),
      exclude: cleanRules(scope.exclude),
    },
    maxRpm: policy.maxRpm,
    maxInflight: policy.maxInflight,
    budgetMicro: policy.budgetMicro ?? null,
    maxRequestMicro: policy.maxRequestMicro ?? null,
    strategy: policy.strategy ?? '',
  };
  if (policy.expiresAt) draft.expiresAt = policy.expiresAt;
  if (policy.minRate !== null && policy.minRate !== undefined) draft.minRate = policy.minRate;
  if (policy.maxRate !== null && policy.maxRate !== undefined) draft.maxRate = policy.maxRate;
  if (policy.version !== null && policy.version !== undefined) draft.version = policy.version;
  if (policy.revoked) draft.revoked = true;
  return draft;
}

// FR-DK-033 / FR-UI-007: only 4xx is a server rejection of this draft. Network
// errors and 5xx mean the check itself is unavailable.
export function isPreviewRejection(error: unknown): boolean {
  return error instanceof ApiError && error.status >= 400 && error.status < 500;
}
