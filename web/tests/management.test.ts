import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  MANAGEMENT_DEFAULT_INTERVAL_MINUTES,
  MANAGEMENT_MAX_INTERVAL_MINUTES,
  MANAGEMENT_MAX_NOTES_BYTES,
  SNAPSHOT_MAX_TTL_MS,
  SNAPSHOT_MIN_TTL_MS,
  buildBulkCreatePayload,
  buildManagementSettingsPayload,
  buildTokenEditPayload,
  bulkCreateResultView,
  credentialOutcomeKey,
  credentialOutcomeTone,
  groupPrefixValid,
  isBillingLocked,
  isSessionError,
  managementJobState,
  managementSettingsValid,
  missingKeyGroups,
  normalizeGroupPrefix,
  normalizeGroupSelection,
  normalizeManagementInterval,
  notesByteLength,
  rateSourceValue,
  rateWindow,
  selectableGroupIds,
  sessionStatusTone,
  sessionView,
  snapshotExpiresAt,
  snapshotFreshness,
  snapshotSummary,
  snapshotTtlMs,
  syncAccountStats,
  tokenUpstreamBound,
  tokenUpstreamWritable,
} from '../src/features/upstream/management-display.ts';
import {
  attemptManagementEpoch,
  attemptsHaveManagementEpoch,
} from '../src/features/requests/attempt-display.ts';
import { DASH, formatEpochMs, formatUsdValue } from '../src/lib/format.ts';

// M4 Wave C (docs/plan-m4.md §9): pure contracts for the management surface — snapshot
// freshness, session lifecycle, rate window order, group creation, upstream write-back,
// sync summaries, epoch display and the locale/redline invariants of the new UI.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function locale(language: string, namespace: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, `${namespace}.json`), 'utf8'));
}

function flattenKeys(value: unknown, prefix = '', out = new Set<string>()): Set<string> {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
      flattenKeys(item, prefix ? `${prefix}.${key}` : key, out);
    }
  } else if (prefix) {
    out.add(prefix);
  }
  return out;
}

const NOW = Date.UTC(2026, 11, 15, 8, 0, 0);
const iso = (ms: number): string => new Date(ms).toISOString();

// ---------------------------------------------------------------------------
// Snapshot TTL / freshness / summary (FR-UP-016)
// ---------------------------------------------------------------------------

test('snapshot TTL is 2x interval clamped to [15m, 24h] and defaults to 15m', () => {
  assert.equal(snapshotTtlMs(15), 30 * 60 * 1000);
  assert.equal(snapshotTtlMs(5), SNAPSHOT_MIN_TTL_MS);
  assert.equal(snapshotTtlMs(7), SNAPSHOT_MIN_TTL_MS);
  assert.equal(snapshotTtlMs(720), SNAPSHOT_MAX_TTL_MS);
  assert.equal(snapshotTtlMs(1440), SNAPSHOT_MAX_TTL_MS);
  assert.equal(snapshotTtlMs(0), 2 * MANAGEMENT_DEFAULT_INTERVAL_MINUTES * 60 * 1000);
  assert.equal(snapshotTtlMs(undefined), 30 * 60 * 1000);
});

test('snapshot expiry prefers the server field and falls back to syncedAt + TTL', () => {
  const syncedAt = iso(NOW - 10 * 60 * 1000);
  assert.equal(
    snapshotExpiresAt({
      settings: { intervalMinutes: 15 },
      snapshot: { syncedAt },
      snapshotExpiresAt: iso(NOW + 123),
    }),
    iso(NOW + 123),
  );
  // Epoch-millisecond expiry values are tolerated as well as RFC3339 strings.
  assert.equal(
    snapshotExpiresAt({
      settings: { intervalMinutes: 15 },
      snapshot: { syncedAt },
      snapshotExpiresAt: NOW + 456,
    }),
    iso(NOW + 456),
  );
  assert.equal(
    snapshotExpiresAt({ settings: { intervalMinutes: 15 }, snapshot: { syncedAt } }),
    iso(Date.parse(syncedAt) + 30 * 60 * 1000),
  );
  // Interval clamp applies to the fallback as well (5 min -> 15 min minimum TTL).
  assert.equal(
    snapshotExpiresAt({ settings: { intervalMinutes: 5 }, snapshot: { syncedAt } }),
    iso(Date.parse(syncedAt) + 15 * 60 * 1000),
  );
  assert.equal(snapshotExpiresAt({ settings: {}, snapshot: null }), null);
  assert.equal(snapshotExpiresAt({ settings: {}, snapshot: { syncedAt: 'not-a-date' } }), null);
  assert.equal(snapshotExpiresAt(null), null);
});

test('snapshot freshness separates never-synced, fresh and expired', () => {
  assert.equal(snapshotFreshness(null, NOW), 'none');
  assert.equal(snapshotFreshness({ snapshot: null }, NOW), 'none');
  assert.equal(
    snapshotFreshness(
      { settings: { intervalMinutes: 15 }, snapshot: { syncedAt: iso(NOW - 60 * 1000) } },
      NOW,
    ),
    'fresh',
  );
  assert.equal(
    snapshotFreshness(
      { settings: { intervalMinutes: 15 }, snapshot: { syncedAt: iso(NOW - 40 * 60 * 1000) } },
      NOW,
    ),
    'expired',
  );
  // Explicit server expiry wins over the syncedAt fallback.
  assert.equal(
    snapshotFreshness(
      {
        settings: { intervalMinutes: 15 },
        snapshot: { syncedAt: iso(NOW - 60 * 1000) },
        snapshotExpiresAt: iso(NOW - 1),
      },
      NOW,
    ),
    'expired',
  );
});

test('snapshot summary keeps unknown as null and real zeros as zero', () => {
  const empty = snapshotSummary(null);
  assert.equal(empty.hasSnapshot, false);
  assert.equal(empty.upstreamUserId, null);
  assert.equal(empty.balance, null);
  assert.equal(empty.frozenBalance, null);
  assert.equal(empty.concurrency, null);
  assert.equal(empty.rpmLimit, null);
  assert.equal(empty.groupCount, 0);
  assert.equal(empty.keyCount, 0);
  assert.equal(empty.syncedAt, null);
  assert.equal(empty.expiresAt, null);

  const state = {
    settings: { intervalMinutes: 15 },
    snapshot: {
      syncedAt: iso(NOW - 60 * 1000),
      profile: {
        id: 42,
        username: 'operator',
        status: 'active',
        balance: 0,
        frozenBalance: null,
        concurrency: 0,
        rpmLimit: null,
      },
      groups: [{ id: 1 }, { id: 2 }],
      keys: [{ id: 10 }],
      usage: { todayActualCost: 0, totalActualCost: null, todayRequests: 3, totalRequests: null },
    },
  };
  const summary = snapshotSummary(state);
  assert.equal(summary.hasSnapshot, true);
  assert.equal(summary.upstreamUserId, 42);
  assert.equal(summary.username, 'operator');
  assert.equal(summary.upstreamStatus, 'active');
  assert.equal(summary.balance, 0);
  assert.equal(summary.frozenBalance, null);
  assert.equal(summary.concurrency, 0);
  assert.equal(summary.rpmLimit, null);
  assert.equal(summary.groupCount, 2);
  assert.equal(summary.keyCount, 1);
  assert.equal(summary.todayActualCost, 0);
  assert.equal(summary.totalActualCost, null);
  assert.equal(summary.todayRequests, 3);
  assert.equal(summary.totalRequests, null);
  // A synced object without syncedAt cannot be treated as a valid snapshot.
  assert.equal(snapshotSummary({ snapshot: { profile: { id: 1 } } }).hasSnapshot, false);
  assert.equal(snapshotSummary({ snapshot: { profile: { id: 0 }, syncedAt: iso(NOW) } }).upstreamUserId, null);
});

test('management settings validate interval bounds and UTF-8 note bytes', () => {
  assert.equal(normalizeManagementInterval(0), MANAGEMENT_DEFAULT_INTERVAL_MINUTES);
  assert.equal(normalizeManagementInterval(undefined), MANAGEMENT_DEFAULT_INTERVAL_MINUTES);
  assert.equal(normalizeManagementInterval(7), 7);
  assert.equal(normalizeManagementInterval(1440.9), 1440);
  assert.equal(notesByteLength(''), 0);
  assert.equal(notesByteLength('中文'), 6);
  assert.equal(notesByteLength('a'.repeat(MANAGEMENT_MAX_NOTES_BYTES)), MANAGEMENT_MAX_NOTES_BYTES);
  assert.equal(notesByteLength('a'.repeat(MANAGEMENT_MAX_NOTES_BYTES + 1)), MANAGEMENT_MAX_NOTES_BYTES + 1);
  assert.equal(notesByteLength(undefined), 0);
  assert.equal(managementSettingsValid(5, ''), true);
  assert.equal(managementSettingsValid(1440, ''), true);
  assert.equal(managementSettingsValid(4, ''), false);
  assert.equal(managementSettingsValid(1441, ''), false);
  assert.equal(managementSettingsValid(15, '中'.repeat(667)), false);
  assert.deepEqual(buildManagementSettingsPayload(0, '  note  '), {
    intervalMinutes: MANAGEMENT_DEFAULT_INTERVAL_MINUTES,
    notes: 'note',
  });
  assert.equal(buildManagementSettingsPayload(30, undefined).intervalMinutes, 30);
  assert.equal(MANAGEMENT_MAX_INTERVAL_MINUTES, 1440);
});

// ---------------------------------------------------------------------------
// Session lifecycle (FR-UP-021~025)
// ---------------------------------------------------------------------------

test('session view maps statuses to tones and only allows safe renewal', () => {
  const ready = sessionView(
    {
      status: 'ready',
      hasRefreshToken: true,
      upstreamUserId: 7,
      tokenExpiresAt: NOW + 3_600_000,
      refreshRecoveryRequired: false,
      refreshRetryAt: null,
      refreshFailCount: 0,
      accessState: 'usable',
    },
    NOW,
  );
  assert.equal(ready.tone, 'success');
  assert.equal(ready.canRefresh, true);
  assert.equal(ready.accessState, 'usable');

  const backoff = sessionView(
    {
      status: 'refresh_backoff',
      hasRefreshToken: true,
      upstreamUserId: 7,
      refreshRetryAt: NOW + 5 * 60 * 1000,
      refreshFailCount: 2,
    },
    NOW,
  );
  assert.equal(backoff.tone, 'warning');
  assert.equal(backoff.retryPending, true);
  assert.equal(backoff.canRefresh, false);
  assert.equal(backoff.retryAt, NOW + 5 * 60 * 1000);
  assert.equal(backoff.refreshFailCount, 2);

  // Once the backoff instant has passed, renewal is allowed again.
  const backoffOver = sessionView(
    {
      status: 'refresh_backoff',
      hasRefreshToken: true,
      upstreamUserId: 7,
      refreshRetryAt: NOW - 1,
    },
    NOW,
  );
  assert.equal(backoffOver.retryPending, false);
  assert.equal(backoffOver.canRefresh, true);

  // Recovery intent means the refresh token may already be rotated: never reuse it.
  const recovery = sessionView(
    {
      status: 'reauth_required',
      hasRefreshToken: true,
      upstreamUserId: 7,
      refreshRecoveryRequired: true,
      refreshRetryAt: null,
    },
    NOW,
  );
  assert.equal(recovery.tone, 'error');
  assert.equal(recovery.recoveryRequired, true);
  assert.equal(recovery.canRefresh, false);

  // Rejected access without recovery intent can still be renewed manually.
  const rejected = sessionView(
    { status: 'reauth_required', hasRefreshToken: true, upstreamUserId: 7, accessState: 'rejected' },
    NOW,
  );
  assert.equal(rejected.tone, 'error');
  assert.equal(rejected.canRefresh, true);

  const unmanaged = sessionView({ status: 'unmanaged', hasRefreshToken: false }, NOW);
  assert.equal(unmanaged.tone, 'warning');
  assert.equal(unmanaged.canRefresh, false);

  const unbound = sessionView(
    { status: 'unbound', hasRefreshToken: true, upstreamUserId: null },
    NOW,
  );
  assert.equal(unbound.tone, 'warning');
  assert.equal(unbound.canRefresh, false);

  const due = sessionView({ status: 'refresh_due', hasRefreshToken: true, upstreamUserId: 7 }, NOW);
  assert.equal(due.tone, 'info');
  assert.equal(due.canRefresh, true);

  const unknown = sessionView(null, NOW);
  assert.equal(unknown.tone, 'default');
  assert.equal(unknown.status, '');
  assert.equal(unknown.canRefresh, false);
  assert.equal(unknown.refreshFailCount, 0);
  assert.equal(sessionStatusTone('something_new'), 'default');
});

test('refresh token outcome maps to the tri-state notice keys and tones', () => {
  assert.equal(credentialOutcomeTone('stored'), 'success');
  assert.equal(credentialOutcomeTone('cleared'), 'warning');
  assert.equal(credentialOutcomeTone('unchanged'), 'info');
  assert.equal(credentialOutcomeTone(undefined), 'default');
  assert.equal(credentialOutcomeKey('stored'), 'upstream:management.credential.outcome.stored');
  assert.equal(credentialOutcomeKey('cleared'), 'upstream:management.credential.outcome.cleared');
  assert.equal(credentialOutcomeKey('unchanged'), 'upstream:management.credential.outcome.unchanged');
  assert.equal(credentialOutcomeKey('other'), 'upstream:management.credential.outcome.unknown');
  for (const language of ['zh-CN', 'en-US']) {
    const upstream = locale(language, 'upstream');
    for (const outcome of ['stored', 'cleared', 'unchanged', 'unknown']) {
      assert.equal(
        typeof upstream.management.credential.outcome[outcome],
        'string',
        `${language}: missing credential outcome ${outcome}`,
      );
    }
  }
});

// ---------------------------------------------------------------------------
// Rate window (FR-DK-023)
// ---------------------------------------------------------------------------

test('rate window resolves log > manual > snapshot > effective with 24h log freshness', () => {
  const freshLog = rateWindow(
    {
      logRate: 1.2,
      logRateAt: iso(NOW - 60 * 60 * 1000),
      manualRate: 0.9,
      snapshotRate: 1.1,
      effectiveRate: 1.3,
    },
    NOW,
  );
  assert.equal(freshLog.source, 'log');
  assert.equal(freshLog.rate, 1.2);
  assert.deepEqual(
    freshLog.entries.map((entry) => [entry.source, entry.active]),
    [
      ['log', true],
      ['manual', false],
      ['snapshot', false],
      ['effective', false],
    ],
  );

  // A log rate older than 24h (or missing its timestamp) is not evidence.
  const staleLog = rateWindow(
    { logRate: 1.2, logRateAt: iso(NOW - 25 * 60 * 60 * 1000), manualRate: 0.9, snapshotRate: 1.1 },
    NOW,
  );
  assert.equal(staleLog.source, 'manual');
  assert.equal(staleLog.rate, 0.9);

  const missingAt = rateWindow({ logRate: 1.2, snapshotRate: 1.1 }, NOW);
  assert.equal(missingAt.source, 'snapshot');
  assert.equal(missingAt.rate, 1.1);

  const snapshotOnly = rateWindow({ snapshotRate: 1.1, effectiveRate: 1.3 }, NOW);
  assert.equal(snapshotOnly.source, 'snapshot');

  const effectiveOnly = rateWindow({ effectiveRate: 1.3 }, NOW);
  assert.equal(effectiveOnly.source, 'effective');
  assert.equal(effectiveOnly.rate, 1.3);

  const noEvidence = rateWindow({}, NOW);
  assert.equal(noEvidence.source, '');
  assert.equal(noEvidence.rate, null);
  assert.equal(noEvidence.entries.some((entry) => entry.active), false);
  assert.equal(rateSourceValue(noEvidence.source), 'unknown');
  assert.equal(rateSourceValue('snapshot'), 'snapshot');
});

test('rate window trusts server-computed fields and treats a real zero rate as known', () => {
  const server = rateWindow(
    {
      // Stale log would derive "manual", but the server says snapshot is in effect.
      logRate: 2,
      logRateAt: iso(NOW - 48 * 60 * 60 * 1000),
      manualRate: 1.5,
      snapshotRate: 1.1,
      windowRate: 1.1,
      windowRateSource: 'snapshot',
    },
    NOW,
  );
  assert.equal(server.source, 'snapshot');
  assert.equal(server.rate, 1.1);
  assert.equal(server.entries.find((entry) => entry.source === 'snapshot')?.active, true);

  // Unknown stays null, never 0; a real 0 is a valid rate.
  const zero = rateWindow({ manualRate: 0 }, NOW);
  assert.equal(zero.source, 'manual');
  assert.equal(zero.rate, 0);
  const snapshotZero = rateWindow({ snapshotRate: 0 }, NOW);
  assert.equal(snapshotZero.source, 'snapshot');
  assert.equal(snapshotZero.rate, 0);
});

// ---------------------------------------------------------------------------
// Group creation (FR-UP-026; /key-groups + /keys/bulk)
// ---------------------------------------------------------------------------

const GROUPS = [
  { groupId: 1, name: 'default', keyCount: 0, rate: 1 },
  { groupId: 2, name: 'vip', keyCount: 2, rate: 1.5 },
  { groupId: 3, name: 'work', keyCount: 0, rate: null },
];

test('group selection only offers groups without an existing key', () => {
  assert.deepEqual(
    missingKeyGroups(GROUPS).map((group) => group.groupId),
    [1, 3],
  );
  assert.deepEqual(selectableGroupIds(GROUPS), [1, 3]);
  assert.deepEqual(normalizeGroupSelection(GROUPS, [3, 2, 1, 1, 99]), [3, 1]);
  assert.deepEqual(normalizeGroupSelection(GROUPS, null), []);
  assert.deepEqual(normalizeGroupSelection(null, [1]), []);
  assert.equal(normalizeGroupPrefix('  wb  '), 'wb');
  assert.equal(normalizeGroupPrefix(undefined), '');
  assert.equal(groupPrefixValid('a'.repeat(60)), true);
  assert.equal(groupPrefixValid('a'.repeat(61)), false);
  assert.equal(groupPrefixValid('   '), true);
});

test('bulk create payload builds missing and selected requests with optional prefix', () => {
  assert.deepEqual(buildBulkCreatePayload({ mode: 'missing', groups: GROUPS }), { createMissing: true });
  assert.deepEqual(buildBulkCreatePayload({ mode: 'missing', groups: GROUPS, prefix: ' wb ' }), {
    createMissing: true,
    namePrefix: 'wb',
  });
  assert.deepEqual(buildBulkCreatePayload({ mode: 'selected', groups: GROUPS, selected: [1, 2] }), {
    groupIds: [1],
  });
  assert.deepEqual(
    buildBulkCreatePayload({ mode: 'selected', groups: GROUPS, selected: [1, 3], prefix: 'wb' }),
    { groupIds: [1, 3], namePrefix: 'wb' },
  );
  // Nothing selectable or an over-long prefix yields no request.
  assert.equal(buildBulkCreatePayload({ mode: 'selected', groups: GROUPS, selected: [2] }), null);
  assert.equal(buildBulkCreatePayload({ mode: 'malformed' as never, groups: GROUPS }), null);
  assert.equal(
    buildBulkCreatePayload({ mode: 'missing', groups: [{ groupId: 1, name: 'x', keyCount: 1 }] }),
    null,
  );
  assert.equal(
    buildBulkCreatePayload({ mode: 'missing', groups: GROUPS, prefix: 'a'.repeat(61) }),
    null,
  );
});

test('bulk result view reports created/failed/skipped/enabledLocal and warnings', () => {
  const ok = bulkCreateResultView({
    created: [{ groupId: 1, groupName: 'default', upstreamId: 101 }],
    failed: [],
    skipped: ['vip'],
    enabledLocal: 2,
  });
  assert.equal(ok.hasFailure, false);
  assert.equal(ok.hasWarning, false);
  assert.equal(ok.enabledLocal, 2);
  assert.equal(ok.skipped.length, 1);

  const partial = bulkCreateResultView({
    created: [],
    failed: [{ groupName: 'work', reason: 'upstream_write_failed' }],
    skipped: [],
    enabledLocal: 0,
    syncWarning: 'management_sync_failed',
  });
  assert.equal(partial.hasFailure, true);
  assert.equal(partial.hasWarning, true);
  assert.equal(partial.failed[0].reason, 'upstream_write_failed');

  const empty = bulkCreateResultView(null);
  assert.equal(empty.hasFailure, false);
  assert.equal(empty.enabledLocal, 0);
  assert.equal(bulkCreateResultView({ enabledLocal: -3 }).enabledLocal, 0);
});

// ---------------------------------------------------------------------------
// Upstream key write-back (FR-UP-027/033; PUT /tokens/{id})
// ---------------------------------------------------------------------------

test('token edit payload writes back quota/expiry only for bound keys', () => {
  const bound = tokenUpstreamBound({ upstreamId: 11 });
  assert.equal(bound, true);
  assert.equal(tokenUpstreamBound({ upstreamId: 0 }), false);
  assert.equal(tokenUpstreamBound({}), false);
  assert.equal(tokenUpstreamWritable({ upstreamId: 11 }, 'sub2api'), true);
  assert.equal(tokenUpstreamWritable({ upstreamId: 11 }, 'new-api'), false);
  assert.equal(tokenUpstreamWritable({ upstreamId: 0 }, 'sub2api'), false);

  // Rename only: neither enabled nor quota/expiry is sent.
  assert.deepEqual(
    buildTokenEditPayload({ name: '  renamed  ', bound: true, currentEnabled: true, enabled: true }),
    { name: 'renamed' },
  );
  // Enabled changed -> included.
  assert.deepEqual(
    buildTokenEditPayload({ name: 'k', bound: true, currentEnabled: true, enabled: false }),
    { name: 'k', enabled: false },
  );
  // A real quota of 0 is sent; an empty quota is not.
  assert.deepEqual(
    buildTokenEditPayload({ name: 'k', bound: true, quota: 0 }),
    { name: 'k', quota: 0 },
  );
  assert.deepEqual(buildTokenEditPayload({ name: 'k', bound: true, quota: null }), { name: 'k' });
  assert.deepEqual(
    buildTokenEditPayload({ name: 'k', bound: true, quota: 12.5, changeExpiry: true, expiresAt: '2027-01-02T03:04:05.000Z' }),
    { name: 'k', quota: 12.5, expiresAt: '2027-01-02T03:04:05.000Z' },
  );
  // Checked but empty expiry clears it (upstream permanent).
  assert.deepEqual(
    buildTokenEditPayload({ name: 'k', bound: true, changeExpiry: true, expiresAt: null }),
    { name: 'k', expiresAt: '' },
  );
  // Unchecked expiry never writes back.
  assert.deepEqual(
    buildTokenEditPayload({ name: 'k', bound: true, changeExpiry: false, expiresAt: '2027-01-02T03:04:05.000Z' }),
    { name: 'k' },
  );
});

test('unbound keys never send quota/expiry and may change the local secret', () => {
  assert.deepEqual(
    buildTokenEditPayload({
      name: 'local',
      bound: false,
      quota: 5,
      changeExpiry: true,
      expiresAt: '2027-01-02T03:04:05.000Z',
      credential: '  sk-new  ',
    }),
    { name: 'local', credential: 'sk-new' },
  );
  assert.deepEqual(
    buildTokenEditPayload({ name: 'local', bound: false, credential: '   ' }),
    { name: 'local' },
  );
});

// ---------------------------------------------------------------------------
// Sync summaries / jobs (FR-UP-020/032)
// ---------------------------------------------------------------------------

test('sync account stats derive account failures from management and keep key failures separate', () => {
  const withManagement = syncAccountStats({
    results: [{ error: 'upstream_unauthorized' }],
    total: 3,
    failed: 1,
    accounts: 2,
    synced: 1,
    management: [
      {
        accountId: 1,
        name: 'primary',
        ok: true,
        billingConfirmed: 2,
        billingFailed: 1,
        importedTokens: 3,
      },
      { accountId: 2, name: 'backup', ok: false, error: 'management_sync_failed', billingConfirmed: 0, billingFailed: 0, importedTokens: 0 },
    ],
  });
  assert.equal(withManagement.attempted, 2);
  assert.equal(withManagement.synced, 1);
  assert.equal(withManagement.failed, 1);
  assert.equal(withManagement.billingConfirmed, 2);
  assert.equal(withManagement.billingFailed, 1);
  assert.equal(withManagement.importedTokens, 3);
  assert.equal(withManagement.keyTotal, 3);
  assert.equal(withManagement.keyFailed, 1);
  assert.equal(withManagement.hasKeyFailure, true);
  assert.equal(withManagement.hasFailure, true);
  // Top-level `failed` counts catalog refreshes and must not be added to account failures.
  assert.equal(withManagement.failed, 1);

  // Without a management array, fall back to accounts - synced.
  const fallback = syncAccountStats({ results: [], total: 0, failed: 0, accounts: 3, synced: 2 });
  assert.equal(fallback.attempted, 3);
  assert.equal(fallback.synced, 2);
  assert.equal(fallback.failed, 1);
  assert.equal(fallback.hasFailure, true);

  // Legacy catalog-only sync response: no account failures.
  const legacy = syncAccountStats({ results: [{ error: 'upstream_timeout' }], total: 1, failed: 1 });
  assert.equal(legacy.attempted, 0);
  assert.equal(legacy.synced, 0);
  assert.equal(legacy.failed, 0);
  assert.equal(legacy.hasKeyFailure, true);
  assert.equal(legacy.hasFailure, true);

  const empty = syncAccountStats(null);
  assert.equal(empty.hasFailure, false);
  assert.equal(empty.hasWarning, false);
  assert.equal(syncAccountStats({ results: [], total: 0, failed: 0 }).hasFailure, false);
});

test('management job state reports ok/failed/never from lastError and syncedAt', () => {
  assert.equal(managementJobState({ syncedAt: iso(NOW), lastError: '' }), 'ok');
  assert.equal(managementJobState({ syncedAt: iso(NOW), lastError: 'management_sync_failed' }), 'failed');
  assert.equal(managementJobState({ syncedAt: null, lastError: '' }), 'never');
  assert.equal(managementJobState(null), 'never');
  assert.equal(isSessionError('reauth_required'), true);
  assert.equal(isSessionError('management_session_required'), true);
  assert.equal(isSessionError('upstream_write_failed'), false);
  assert.equal(isBillingLocked('billing_manual_locked'), true);
  assert.equal(isBillingLocked('billing_inspection_failed'), false);
});

// ---------------------------------------------------------------------------
// Request attempts: management epoch (FR-UP-012)
// ---------------------------------------------------------------------------

test('attempt management epoch is shown only when non-zero', () => {
  assert.equal(attemptManagementEpoch({ managementEpoch: 2 }), 2);
  assert.equal(attemptManagementEpoch({ managementEpoch: 1.9 }), 1);
  assert.equal(attemptManagementEpoch({ managementEpoch: 0 }), null);
  assert.equal(attemptManagementEpoch({ managementEpoch: -1 }), null);
  assert.equal(attemptManagementEpoch({ managementEpoch: null }), null);
  assert.equal(attemptManagementEpoch({}), null);
  assert.equal(attemptManagementEpoch(null), null);
  assert.equal(attemptsHaveManagementEpoch([{ data: { managementEpoch: 0 } }, { data: {} }]), false);
  assert.equal(attemptsHaveManagementEpoch([{ data: {} }, { data: { managementEpoch: 2 } }]), true);
  assert.equal(attemptsHaveManagementEpoch([]), false);
  assert.equal(attemptsHaveManagementEpoch(null), false);
});

test('upstream USD and epoch helpers keep unknown as a dash', () => {
  assert.equal(formatUsdValue(null, 'en-US'), DASH);
  assert.equal(formatUsdValue(undefined, 'zh-CN'), DASH);
  assert.equal(formatUsdValue(0, 'en-US'), '$0.00');
  assert.equal(formatUsdValue(12.5, 'en-US'), '$12.50');
  assert.equal(formatEpochMs(null, 'en-US', 'UTC'), DASH);
  assert.equal(formatEpochMs(0, 'en-US', 'UTC'), DASH);
  const ms = Date.UTC(2026, 0, 2, 3, 4, 5);
  const epochText = formatEpochMs(ms, 'en-US', 'UTC');
  // FR-UX-013: one fixed shape, no zone suffix.
  assert.equal(epochText, '2026/01/02 03:04:05');
  assert.ok(!epochText.includes('UTC'), `epoch text must not repeat the zone: ${epochText}`);
});

// ---------------------------------------------------------------------------
// Locales: new dictionaries and error codes exist in both languages
// ---------------------------------------------------------------------------

const NEW_MANAGEMENT_ERROR_CODES = [
  'session_verification_failed',
  'duplicate_session_account',
  'reauth_required',
  'refresh_backoff',
  'sync_busy',
  'sync_disabled',
  'sync_unsupported',
  'sync_identity_changed',
  'management_sync_failed',
  'management_identity_mismatch',
  'account_has_keys',
  'credential_set_unverified',
  'invalid_token_edit',
  'upstream_write_failed',
  'upstream_key_gone',
  'upstream_forbidden',
  'upstream_sync_required',
  'management_session_required',
  'billing_manual_locked',
  'billing_inspection_stale',
  'billing_inspection_failed',
  'invalid_prefix',
  'invalid_selection',
  'invalid_billing',
  'invalid_account_management',
  'management_unauthorized',
  'management_invalid_response',
  'management_changed',
  'management_identity',
  'sync_timeout',
  'sync_failed',
  'refresh_failed',
];

const UPSTREAM_REASON_CODES = [
  'upstream_status_expired',
  'upstream_status_unverified',
  'upstream_account_unavailable',
  'upstream_balance_exhausted',
  'upstream_key_identity_unverified',
  'upstream_key_unavailable',
  'upstream_key_expired',
  'upstream_quota_exhausted',
  'upstream_group_unavailable',
  'upstream_key_missing',
];

test('every management error code and upstream reason code is localised in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const errors = locale(language, 'errors');
    for (const code of NEW_MANAGEMENT_ERROR_CODES) {
      assert.equal(typeof errors[code], 'string', `${language}/errors: missing ${code}`);
      assert.ok(errors[code].length > 0, `${language}/errors: empty ${code}`);
    }
    const status = locale(language, 'status');
    for (const code of UPSTREAM_REASON_CODES) {
      assert.equal(typeof status.reason[code], 'string', `${language}/status: missing reason.${code}`);
    }
    for (const state of ['ready', 'refresh_due', 'refresh_backoff', 'unmanaged', 'unbound', 'reauth_required']) {
      assert.equal(typeof status.sessionStatus[state], 'string', `${language}: missing sessionStatus.${state}`);
      assert.equal(typeof status.sessionHint[state], 'string', `${language}: missing sessionHint.${state}`);
    }
    for (const state of ['unknown', 'usable', 'rejected']) {
      assert.equal(typeof status.accessState[state], 'string', `${language}: missing accessState.${state}`);
    }
    for (const source of ['manual', 'sub2api_snapshot', 'sub2api_key_group', 'management_identity_changed']) {
      assert.equal(typeof status.billingSource[source], 'string', `${language}: missing billingSource.${source}`);
    }
    for (const source of ['log', 'manual', 'snapshot', 'effective', 'unknown']) {
      assert.equal(typeof status.rateSource[source], 'string', `${language}: missing rateSource.${source}`);
    }
    for (const state of ['active', 'inactive', 'disabled']) {
      assert.equal(typeof status.upstreamStatus[state], 'string', `${language}: missing upstreamStatus.${state}`);
    }
    const traffic = locale(language, 'traffic');
    assert.equal(
      typeof traffic.requests.detail.attempt.managementEpoch,
      'string',
      `${language}: missing attempt.managementEpoch`,
    );
    const upstream = locale(language, 'upstream');
    for (const key of [
      'title',
      'subtitle',
      'unsupported',
      'credentialMissing',
      'lastError',
      'never',
    ]) {
      assert.equal(typeof upstream.management[key], 'string', `${language}: missing management.${key}`);
    }
    for (const key of ['title', 'action', 'withBilling', 'lastAttempt', 'nextAttempt', 'expiresAt', 'lastError']) {
      assert.equal(typeof upstream.management.sync[key], 'string', `${language}: missing management.sync.${key}`);
    }
    for (const key of [
      'title',
      'user',
      'status',
      'balance',
      'frozen',
      'concurrency',
      'rpm',
      'groups',
      'keys',
      'syncedAt',
      'expiresAt',
      'unlimited',
    ]) {
      assert.equal(typeof upstream.management.snapshot[key], 'string', `${language}: missing management.snapshot.${key}`);
    }
    for (const key of ['none', 'expired', 'fresh', 'labelFresh', 'labelExpired', 'labelNone']) {
      assert.equal(
        typeof upstream.management.snapshotState[key],
        'string',
        `${language}: missing management.snapshotState.${key}`,
      );
    }
    for (const key of ['rateWindow', 'inspect']) {
      assert.equal(typeof upstream.token.billing[key], 'object', `${language}: missing token.billing.${key}`);
    }
    for (const key of ['manualPriority', 'billingSource', 'saveManual']) {
      assert.equal(typeof upstream.token.billing[key], 'string', `${language}: missing token.billing.${key}`);
    }
    for (const key of ['log', 'manual', 'snapshot', 'effective', 'active', 'current', 'rule']) {
      assert.equal(
        typeof upstream.token.billing.rateWindow[key],
        'string',
        `${language}: missing token.billing.rateWindow.${key}`,
      );
    }
    for (const key of ['title', 'notice', 'createMissing', 'createSelected', 'resultSuccess', 'resultPartial']) {
      assert.equal(typeof upstream.token.groups[key], 'string', `${language}: missing token.groups.${key}`);
    }
    for (const key of ['settingsTitle', 'managementTitle', 'managementNotice', 'jobsTitle', 'syncAction']) {
      assert.equal(typeof upstream.sync.tab[key], 'string', `${language}: missing sync.tab.${key}`);
    }
    for (const key of ['account', 'interval', 'lastAttemptAt', 'nextAttemptAt', 'expiresAt', 'ok', 'failed', 'never', 'empty']) {
      assert.equal(typeof upstream.sync.management[key], 'string', `${language}: missing sync.management.${key}`);
    }
    for (const key of ['success', 'partial', 'failedItem', 'managementTitle', 'accountOk', 'accountFailed', 'warning']) {
      assert.equal(typeof upstream.sync.result[key], 'string', `${language}: missing sync.result.${key}`);
    }
  }
});

test('upstream/status/traffic dictionaries stay key-aligned across languages', () => {
  for (const namespace of ['upstream', 'status', 'errors', 'traffic', 'common']) {
    const zh = flattenKeys(locale('zh-CN', namespace));
    const en = flattenKeys(locale('en-US', namespace));
    assert.deepEqual(
      [...zh].sort(),
      [...en].sort(),
      `${namespace}: zh-CN and en-US key sets differ`,
    );
  }
});

// ---------------------------------------------------------------------------
// Red lines (MH-SPEC-13 §6, MH-SPEC-14, MH-SPEC-15): no CJK, inline style,
// colour literals, Tailwind arbitrary values or a second UI library in the new UI.
// ---------------------------------------------------------------------------

const MANAGEMENT_UI_FILES = [
  'features/upstream/AccountFormModal.tsx',
  'features/upstream/AccountsTab.tsx',
  'features/upstream/AccountManagementDrawer.tsx',
  'features/upstream/AccountSessionCard.tsx',
  'features/upstream/AccountCredentialCard.tsx',
  'features/upstream/TokensDrawer.tsx',
  'features/upstream/TokenFormModal.tsx',
  'features/upstream/TokenBillingDrawer.tsx',
  'features/upstream/KeyGroupCreatorModal.tsx',
  'features/upstream/SyncTab.tsx',
  'features/upstream/SyncResultAlert.tsx',
  'features/upstream/shared.tsx',
  'features/upstream/management-display.ts',
  'features/requests/RequestDetailDrawer.tsx',
  'features/requests/attempt-display.ts',
];

function stripComments(content: string): string {
  return content.replace(/\/\*[\s\S]*?\*\//g, '').replace(/(^|[^:])\/\/.*$/gm, '$1');
}

test('management UI files obey the frontend red lines', () => {
  for (const relative of MANAGEMENT_UI_FILES) {
    const raw = readFileSync(join(srcRoot, relative), 'utf8');
    const content = stripComments(raw);
    assert.equal(/[\u3400-\u4dbf\u4e00-\u9fff]/.test(content), false, `${relative}: hardcoded CJK`);
    assert.equal(/\bstyle\s*=\s*\{/.test(content), false, `${relative}: inline style`);
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(content), false, `${relative}: colour literal`);
    assert.equal(/\brgba?\(|\bhsla?\(/.test(content), false, `${relative}: rgb()/hsl() literal`);
    assert.equal(
      /\b(?:bg|text|border|ring|fill|stroke|from|to|via|shadow|rounded|p|px|py|pt|pb|pl|pr|m|mx|my|mt|mb|ml|mr|w|h|min-w|min-h|max-w|max-h|gap|grid-cols|flex)-\[[^\]\s]+\]/.test(
        content,
      ),
      false,
      `${relative}: Tailwind arbitrary value`,
    );
    assert.equal(/@heroui\/react/.test(content), false, `${relative}: second UI library`);
  }
});

test('upstream feature components compose antd only and use the shared primitives', () => {
  for (const relative of MANAGEMENT_UI_FILES.filter((file) => file.startsWith('features/upstream/') && file.endsWith('.tsx'))) {
    const content = readFileSync(join(srcRoot, relative), 'utf8');
    if (relative.endsWith('shared.tsx') || relative.endsWith('management-display.ts')) continue;
    assert.ok(/from 'antd'/.test(content), `${relative}: should compose antd components`);
    assert.equal(/window\.(?:alert|confirm|prompt)\(/.test(content), false, `${relative}: native dialog`);
  }
});
