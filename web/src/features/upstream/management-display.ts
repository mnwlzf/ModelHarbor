// Pure presentation helpers for the M4 management surface (docs/plan-m4.md §9).
// Self-contained on purpose: web/tests imports this module directly under `node --test`
// (no path aliases, no React, no i18n runtime). Wording keys live in locales; these
// functions only decide state, order and payload shape.

export type Tone = 'success' | 'warning' | 'error' | 'info' | 'default';

// Mirrors internal/domain/management.go constants (FR-UP-014/016).
export const MANAGEMENT_DEFAULT_INTERVAL_MINUTES = 15;
export const MANAGEMENT_MIN_INTERVAL_MINUTES = 5;
export const MANAGEMENT_MAX_INTERVAL_MINUTES = 1440;
export const MANAGEMENT_MAX_NOTES_BYTES = 2000;
export const SNAPSHOT_MIN_TTL_MS = 15 * 60 * 1000;
export const SNAPSHOT_MAX_TTL_MS = 24 * 60 * 60 * 1000;
export const LOG_RATE_FRESH_MS = 24 * 60 * 60 * 1000;
export const MAX_GROUP_PREFIX_LENGTH = 60;

// ---------------------------------------------------------------------------
// Snapshot freshness / schedule (FR-UP-016)
// ---------------------------------------------------------------------------

export interface ManagementSettingsView {
  intervalMinutes?: number;
  notes?: string;
}

export interface SnapshotView {
  syncedAt?: string;
  profile?: {
    id?: number;
    username?: string;
    status?: string;
    balance?: number | null;
    frozenBalance?: number | null;
    concurrency?: number | null;
    rpmLimit?: number | null;
  };
  groups?: unknown[];
  keys?: unknown[];
  usage?: {
    timezone?: string;
    todayActualCost?: number | null;
    totalActualCost?: number | null;
    todayRequests?: number | null;
    totalRequests?: number | null;
  };
}

export interface ManagementStateView {
  settings?: ManagementSettingsView;
  snapshot?: SnapshotView | null;
  lastAttemptAt?: string;
  lastError?: string;
  // RFC3339 strings from the API; epoch millis are tolerated for forward compatibility.
  snapshotExpiresAt?: string | number | null;
  nextAttemptAt?: string | number | null;
}

// Snapshot TTL = 2 × interval clamped to [15m, 24h] (plan §3 SnapshotTTLForInterval).
export function snapshotTtlMs(intervalMinutes: number | null | undefined): number {
  const minutes =
    typeof intervalMinutes === 'number' && Number.isFinite(intervalMinutes) && intervalMinutes > 0
      ? intervalMinutes
      : MANAGEMENT_DEFAULT_INTERVAL_MINUTES;
  const ttl = minutes * 2 * 60 * 1000;
  return Math.min(Math.max(ttl, SNAPSHOT_MIN_TTL_MS), SNAPSHOT_MAX_TTL_MS);
}

function isoOrNull(value: string | number | null | undefined): string | null {
  if (value === null || value === undefined || value === '') return null;
  const parsed = typeof value === 'number' ? value : Date.parse(value);
  return Number.isFinite(parsed) ? new Date(parsed).toISOString() : null;
}

// Prefers the server-computed snapshotExpiresAt; falls back to syncedAt + TTL(interval)
// so the page can still warn when an older backend omits the computed field.
export function snapshotExpiresAt(state: ManagementStateView | null | undefined): string | null {
  if (!state) return null;
  const explicit = isoOrNull(state.snapshotExpiresAt);
  if (explicit) return explicit;
  const syncedAt = isoOrNull(state.snapshot?.syncedAt);
  if (!syncedAt) return null;
  return new Date(Date.parse(syncedAt) + snapshotTtlMs(state.settings?.intervalMinutes)).toISOString();
}

export type SnapshotFreshness = 'none' | 'fresh' | 'expired';

export function snapshotFreshness(
  state: ManagementStateView | null | undefined,
  nowMs: number = Date.now(),
): SnapshotFreshness {
  if (!state?.snapshot?.syncedAt) return 'none';
  const expiresAt = snapshotExpiresAt(state);
  if (!expiresAt) return 'none';
  return Date.parse(expiresAt) <= nowMs ? 'expired' : 'fresh';
}

export interface SnapshotSummary {
  hasSnapshot: boolean;
  upstreamUserId: number | null;
  username: string;
  upstreamStatus: string;
  balance: number | null;
  frozenBalance: number | null;
  concurrency: number | null;
  rpmLimit: number | null;
  groupCount: number;
  keyCount: number;
  syncedAt: string | null;
  expiresAt: string | null;
  todayActualCost: number | null;
  totalActualCost: number | null;
  todayRequests: number | null;
  totalRequests: number | null;
}

function finiteOrNull(value: number | null | undefined): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

// Snapshot summary view model: unknown stays null (never 0), 0 stays 0.
export function snapshotSummary(state: ManagementStateView | null | undefined): SnapshotSummary {
  const snapshot = state?.snapshot ?? null;
  const profile = snapshot?.profile;
  const usage = snapshot?.usage;
  const userId = profile?.id;
  return {
    hasSnapshot: snapshot !== null && snapshot !== undefined && Boolean(snapshot.syncedAt),
    upstreamUserId: typeof userId === 'number' && userId > 0 ? userId : null,
    username: profile?.username ?? '',
    upstreamStatus: profile?.status ?? '',
    balance: finiteOrNull(profile?.balance),
    frozenBalance: finiteOrNull(profile?.frozenBalance),
    concurrency: finiteOrNull(profile?.concurrency),
    rpmLimit: finiteOrNull(profile?.rpmLimit),
    groupCount: Array.isArray(snapshot?.groups) ? snapshot.groups.length : 0,
    keyCount: Array.isArray(snapshot?.keys) ? snapshot.keys.length : 0,
    syncedAt: isoOrNull(snapshot?.syncedAt),
    expiresAt: snapshotExpiresAt(state),
    todayActualCost: finiteOrNull(usage?.todayActualCost),
    totalActualCost: finiteOrNull(usage?.totalActualCost),
    todayRequests: finiteOrNull(usage?.todayRequests),
    totalRequests: finiteOrNull(usage?.totalRequests),
  };
}

// Notes are limited to 2000 bytes on the server; expose the measured UTF-8 size so the
// form can validate before submitting.
export function notesByteLength(notes: string | null | undefined): number {
  return new TextEncoder().encode(notes ?? '').length;
}

export interface ManagementSettingsPayload {
  intervalMinutes: number;
  notes: string;
}

export function normalizeManagementInterval(value: number | null | undefined): number {
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) {
    return MANAGEMENT_DEFAULT_INTERVAL_MINUTES;
  }
  return Math.trunc(value);
}

export function managementSettingsValid(intervalMinutes: number | null | undefined, notes: string): boolean {
  const interval = normalizeManagementInterval(intervalMinutes);
  if (interval < MANAGEMENT_MIN_INTERVAL_MINUTES || interval > MANAGEMENT_MAX_INTERVAL_MINUTES) return false;
  return notesByteLength(notes) <= MANAGEMENT_MAX_NOTES_BYTES;
}

export function buildManagementSettingsPayload(
  intervalMinutes: number | null | undefined,
  notes: string | null | undefined,
): ManagementSettingsPayload {
  return {
    intervalMinutes: normalizeManagementInterval(intervalMinutes),
    notes: (notes ?? '').trim(),
  };
}

// ---------------------------------------------------------------------------
// Session lifecycle (FR-UP-023; mirrors domain.AccountSession.Describe states)
// ---------------------------------------------------------------------------

export interface AccountSessionView {
  hasRefreshToken?: boolean;
  tokenExpiresAt?: number | null;
  upstreamUserId?: number | null;
  managementEpoch?: number;
  refreshRecoveryRequired?: boolean;
  lastRefreshAt?: string;
  lastRefreshAttemptAt?: string;
  lastRefreshError?: string;
  refreshRetryAt?: number | null;
  refreshFailCount?: number;
  accessState?: string;
  status?: string;
  statusMessage?: string;
}

export interface SessionView {
  status: string;
  tone: Tone;
  hasRefreshToken: boolean;
  recoveryRequired: boolean;
  retryAt: number | null;
  retryPending: boolean;
  canRefresh: boolean;
  refreshFailCount: number;
  accessState: string;
}

// Refresh is only offered when a refresh token exists, no recovery intent is pending,
// the upstream identity is bound and the backoff window has passed (plan §6.1).
export function sessionView(
  session: AccountSessionView | null | undefined,
  nowMs: number = Date.now(),
): SessionView {
  const status = (session?.status ?? '').trim();
  const hasRefreshToken = session?.hasRefreshToken === true;
  const recoveryRequired = session?.refreshRecoveryRequired === true;
  const retryAt =
    typeof session?.refreshRetryAt === 'number' && Number.isFinite(session.refreshRetryAt)
      ? session.refreshRetryAt
      : null;
  const retryPending = retryAt !== null && retryAt > nowMs;
  const upstreamUserId = session?.upstreamUserId;
  const bound = typeof upstreamUserId === 'number' && upstreamUserId > 0;
  const canRefresh = hasRefreshToken && !recoveryRequired && bound && !retryPending;
  return {
    status,
    tone: sessionStatusTone(status),
    hasRefreshToken,
    recoveryRequired,
    retryAt,
    retryPending,
    canRefresh,
    refreshFailCount:
      typeof session?.refreshFailCount === 'number' && Number.isFinite(session.refreshFailCount)
        ? Math.max(0, Math.trunc(session.refreshFailCount))
        : 0,
    accessState: (session?.accessState ?? '').trim(),
  };
}

export function sessionStatusTone(status: string | null | undefined): Tone {
  switch ((status ?? '').trim()) {
    case 'ready':
      return 'success';
    case 'refresh_due':
      return 'info';
    case 'refresh_backoff':
    case 'unmanaged':
    case 'unbound':
      return 'warning';
    case 'reauth_required':
      return 'error';
    default:
      return 'default';
  }
}

// Refresh outcome tri-state from PUT /accounts/{id}/credential (plan §7).
export type RefreshTokenOutcome = 'stored' | 'cleared' | 'unchanged';

export function credentialOutcomeTone(outcome: string | null | undefined): Tone {
  switch (outcome) {
    case 'stored':
      return 'success';
    case 'cleared':
      return 'warning';
    case 'unchanged':
      return 'info';
    default:
      return 'default';
  }
}

// Namespaced keys so the wording stays in upstream.json and i18n:check sees the reference.
export function credentialOutcomeKey(outcome: string | null | undefined): string {
  switch (outcome) {
    case 'stored':
      return 'upstream:management.credential.outcome.stored';
    case 'cleared':
      return 'upstream:management.credential.outcome.cleared';
    case 'unchanged':
      return 'upstream:management.credential.outcome.unchanged';
    default:
      return 'upstream:management.credential.outcome.unknown';
  }
}

// ---------------------------------------------------------------------------
// Rate window (FR-DK-023; mirrors domain.TokenGatewaySettings.WindowRate)
// ---------------------------------------------------------------------------

export interface RateEvidenceSettings {
  billingSource?: string;
  logRate?: number | null;
  logRateAt?: string;
  manualRate?: number | null;
  snapshotRate?: number | null;
  effectiveRate?: number | null;
  groupRate?: number | null;
  windowRate?: number | null;
  windowRateSource?: string;
}

export type RateSourceKey = 'log' | 'manual' | 'snapshot' | 'effective';

export interface RateEntry {
  source: RateSourceKey;
  rate: number | null;
  at?: string;
  active: boolean;
}

export interface RateWindowView {
  rate: number | null;
  source: string;
  entries: RateEntry[];
}

function logRateFresh(logRateAt: string | undefined, nowMs: number): boolean {
  if (!logRateAt) return false;
  const at = Date.parse(logRateAt);
  if (Number.isNaN(at)) return false;
  return nowMs - at <= LOG_RATE_FRESH_MS;
}

function knownRate(value: number | null | undefined): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

// Order: fresh 24h log rate -> manual lock -> snapshot rate -> effective rate.
// The server-computed windowRate/windowRateSource win when present (routing authority);
// otherwise the same order is derived locally so the breakdown still explains itself.
export function rateWindow(
  settings: RateEvidenceSettings | null | undefined,
  nowMs: number = Date.now(),
): RateWindowView {
  const source = settings ?? {};
  const logRate = knownRate(source.logRate);
  const manualRate = knownRate(source.manualRate);
  const snapshotRate = knownRate(source.snapshotRate);
  const effectiveRate = knownRate(source.effectiveRate);
  const fresh = logRate !== null && logRateFresh(source.logRateAt, nowMs);
  const derivedSource: string = fresh
    ? 'log'
    : manualRate !== null
      ? 'manual'
      : snapshotRate !== null
        ? 'snapshot'
        : effectiveRate !== null
          ? 'effective'
          : '';
  const derivedRate =
    fresh ? logRate : (manualRate ?? snapshotRate ?? effectiveRate ?? null);
  const serverSource = (source.windowRateSource ?? '').trim();
  const serverRate = knownRate(source.windowRate);
  const activeSource = serverSource || derivedSource;
  const rate = serverSource ? serverRate : derivedRate;
  const entries: RateEntry[] = [
    { source: 'log', rate: logRate, at: source.logRateAt, active: activeSource === 'log' },
    { source: 'manual', rate: manualRate, active: activeSource === 'manual' },
    { source: 'snapshot', rate: snapshotRate, active: activeSource === 'snapshot' },
    { source: 'effective', rate: effectiveRate, active: activeSource === 'effective' },
  ];
  return { rate, source: activeSource, entries };
}

// Empty source means "no evidence": display it as unknown rather than a blank label.
export function rateSourceValue(source: string | null | undefined): string {
  const value = (source ?? '').trim();
  return value === '' ? 'unknown' : value;
}

// ---------------------------------------------------------------------------
// Key groups + bulk creation (FR-UP-026; plan §7 /key-groups + /keys/bulk)
// ---------------------------------------------------------------------------

export interface KeyGroupView {
  groupId: number;
  name: string;
  platform?: string;
  status?: string;
  rate?: number | null;
  subscriptionType?: string;
  keyCount: number;
}

export function missingKeyGroups(groups: KeyGroupView[] | null | undefined): KeyGroupView[] {
  return (groups ?? []).filter((group) => !(group.keyCount > 0));
}

export function selectableGroupIds(groups: KeyGroupView[] | null | undefined): number[] {
  return missingKeyGroups(groups).map((group) => group.groupId);
}

// Only groups without an existing key can be selected; unknown/duplicate ids are dropped.
export function normalizeGroupSelection(
  groups: KeyGroupView[] | null | undefined,
  selected: number[] | null | undefined,
): number[] {
  const selectable = new Set(selectableGroupIds(groups));
  const seen = new Set<number>();
  const out: number[] = [];
  for (const id of selected ?? []) {
    if (typeof id !== 'number' || !Number.isFinite(id)) continue;
    if (!selectable.has(id) || seen.has(id)) continue;
    seen.add(id);
    out.push(id);
  }
  return out;
}

export function normalizeGroupPrefix(prefix: string | null | undefined): string {
  return (prefix ?? '').trim();
}

export function groupPrefixValid(prefix: string | null | undefined): boolean {
  return normalizeGroupPrefix(prefix).length <= MAX_GROUP_PREFIX_LENGTH;
}

export interface BulkCreatePayload {
  groupIds?: number[];
  createMissing?: boolean;
  namePrefix?: string;
}

// Builds the POST /accounts/{id}/keys/bulk body; null means "nothing selectable".
export function buildBulkCreatePayload(input: {
  mode: 'missing' | 'selected';
  groups: KeyGroupView[] | null | undefined;
  selected?: number[] | null;
  prefix?: string | null;
}): BulkCreatePayload | null {
  const prefix = normalizeGroupPrefix(input.prefix);
  if (!groupPrefixValid(prefix)) return null;
  if (input.mode === 'missing') {
    if (missingKeyGroups(input.groups).length === 0) return null;
    return prefix ? { createMissing: true, namePrefix: prefix } : { createMissing: true };
  }
  const ids = normalizeGroupSelection(input.groups, input.selected);
  if (ids.length === 0) return null;
  return prefix ? { groupIds: ids, namePrefix: prefix } : { groupIds: ids };
}

export interface BulkCreateResultView {
  created: Array<{ groupId: number; groupName: string; upstreamId: number }>;
  failed: Array<{ groupName: string; reason: string }>;
  skipped: string[];
  enabledLocal: number;
  hasFailure: boolean;
  hasWarning: boolean;
}

export function bulkCreateResultView(result: {
  created?: Array<{ groupId: number; groupName: string; upstreamId: number }>;
  failed?: Array<{ groupName: string; reason: string }>;
  skipped?: string[];
  enabledLocal?: number;
  syncWarning?: string;
} | null | undefined): BulkCreateResultView {
  const created = result?.created ?? [];
  const failed = result?.failed ?? [];
  const skipped = result?.skipped ?? [];
  return {
    created,
    failed,
    skipped,
    enabledLocal: Math.max(0, Math.trunc(result?.enabledLocal ?? 0)),
    hasFailure: failed.length > 0,
    hasWarning: Boolean(result?.syncWarning),
  };
}

// ---------------------------------------------------------------------------
// Upstream key write-back (FR-UP-027/033; plan §7 PUT/DELETE /tokens/{id})
// ---------------------------------------------------------------------------

export interface TokenUpstreamFields {
  upstreamId?: number;
  upstreamStatus?: string;
  upstreamExpiresAt?: string;
  quota?: number | null;
  quotaUsed?: number | null;
  groupId?: number | null;
  groupName?: string;
  groupRate?: number | null;
  upstreamSyncedAt?: string;
}

// upstreamId > 0 means the local key is bound to an upstream key (snapshot import).
export function tokenUpstreamBound(token: TokenUpstreamFields | null | undefined): boolean {
  return typeof token?.upstreamId === 'number' && token.upstreamId > 0;
}

// Bound keys on a Sub2API account can be written back; everything else is local-only.
export function tokenUpstreamWritable(
  token: TokenUpstreamFields | null | undefined,
  platform: string | null | undefined,
): boolean {
  if (!tokenUpstreamBound(token)) return false;
  const value = (platform ?? '').trim();
  return value === '' || value === 'sub2api';
}

export interface TokenEditInput {
  name: string;
  bound: boolean;
  currentEnabled?: boolean;
  enabled?: boolean;
  credential?: string;
  quota?: number | null;
  changeExpiry?: boolean;
  expiresAt?: string | null;
}

export interface TokenEditPayload {
  name: string;
  enabled?: boolean;
  credential?: string;
  quota?: number;
  expiresAt?: string;
}

// Builds the PUT /tokens/{id} body:
// - name always; enabled only when it actually changed (a pure rename stays local when
//   the upstream session is unavailable, plan §7);
// - quota / expiry only for bound keys (unbound -> backend 409 upstream_sync_required);
// - credential only for unbound keys (bound -> backend 400 invalid_token_edit);
// - changeExpiry with an empty value sends "" which clears the upstream expiry.
export function buildTokenEditPayload(input: TokenEditInput): TokenEditPayload {
  const payload: TokenEditPayload = { name: input.name.trim() };
  if (
    typeof input.enabled === 'boolean' &&
    (input.currentEnabled === undefined || input.enabled !== input.currentEnabled)
  ) {
    payload.enabled = input.enabled;
  }
  if (input.bound) {
    if (typeof input.quota === 'number' && Number.isFinite(input.quota)) {
      payload.quota = input.quota;
    }
    if (input.changeExpiry) {
      payload.expiresAt = input.expiresAt ? input.expiresAt : '';
    }
  } else {
    const credential = (input.credential ?? '').trim();
    if (credential !== '') payload.credential = credential;
  }
  return payload;
}

// ---------------------------------------------------------------------------
// Sync summary (FR-UP-020/032; plan §7 account-level fields)
// ---------------------------------------------------------------------------

export interface ManagementSyncResultView {
  accountId: number;
  name: string;
  ok: boolean;
  error?: string;
  billingConfirmed: number;
  billingFailed: number;
  importedTokens: number;
  snapshotSyncedAt?: string;
}

export interface SyncResponseView {
  results?: Array<{ error?: string }>;
  total?: number;
  failed?: number;
  accounts?: number;
  synced?: number;
  management?: ManagementSyncResultView[];
  warning?: string;
  billingConfirmed?: number;
  billingFailed?: number;
  importedTokens?: number;
  snapshotSyncedAt?: string;
}

export interface SyncAccountStats {
  attempted: number;
  synced: number;
  failed: number;
  billingConfirmed: number;
  billingFailed: number;
  importedTokens: number;
  items: ManagementSyncResultView[];
  keyTotal: number;
  keyFailed: number;
  hasKeyFailure: boolean;
  hasFailure: boolean;
  hasWarning: boolean;
}

function count(value: number | null | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? Math.trunc(value) : 0;
}

// Account-level failures are derived from `management` when present; otherwise from
// accounts - synced. The top-level `failed` keeps its existing meaning (failed catalog
// refreshes), so it never double-counts as an account failure here.
export function syncAccountStats(response: SyncResponseView | null | undefined): SyncAccountStats {
  const items = Array.isArray(response?.management) ? response.management : [];
  const attempted = items.length > 0 ? items.length : count(response?.accounts);
  const synced = items.length > 0 ? items.filter((item) => item.ok).length : count(response?.synced);
  const failed = items.length > 0 ? items.filter((item) => !item.ok).length : Math.max(0, attempted - synced);
  const sum = (pick: (item: ManagementSyncResultView) => number): number =>
    items.reduce((total, item) => total + count(pick(item)), 0);
  const billingConfirmed = items.length > 0 ? sum((item) => item.billingConfirmed) : count(response?.billingConfirmed);
  const billingFailed = items.length > 0 ? sum((item) => item.billingFailed) : count(response?.billingFailed);
  const importedTokens = items.length > 0 ? sum((item) => item.importedTokens) : count(response?.importedTokens);
  const keyTotal = count(response?.total);
  const keyFailed = count(response?.failed);
  const results = response?.results ?? [];
  const hasKeyFailure = keyFailed > 0 || results.some((item) => Boolean(item?.error));
  return {
    attempted,
    synced,
    failed,
    billingConfirmed,
    billingFailed,
    importedTokens,
    items,
    keyTotal,
    keyFailed,
    hasKeyFailure,
    hasFailure: failed > 0 || hasKeyFailure,
    hasWarning: Boolean(response?.warning) || failed > 0,
  };
}

export type ManagementJobState = 'ok' | 'failed' | 'never';

export function managementJobState(
  job: { lastError?: string; syncedAt?: string | null } | null | undefined,
): ManagementJobState {
  if ((job?.lastError ?? '').trim() !== '') return 'failed';
  if ((job?.syncedAt ?? '').trim() !== '') return 'ok';
  return 'never';
}

// ---------------------------------------------------------------------------
// Plain-code labels for sync / inspection / bulk failures
// ---------------------------------------------------------------------------

// Errors that mean "retry after re-authenticating the management session".
export const SESSION_ERROR_CODES = [
  'reauth_required',
  'refresh_backoff',
  'management_session_required',
  'management_backoff',
  'management_unauthorized',
] as const;

export function isSessionError(code: string | null | undefined): boolean {
  return (SESSION_ERROR_CODES as readonly string[]).includes((code ?? '').trim());
}

// Errors that mean "manual billing cannot be overwritten".
export const BILLING_LOCKED_CODES = ['billing_manual_locked'] as const;

export function isBillingLocked(code: string | null | undefined): boolean {
  return (BILLING_LOCKED_CODES as readonly string[]).includes((code ?? '').trim());
}
