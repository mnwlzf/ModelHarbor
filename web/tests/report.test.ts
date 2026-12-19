import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DASH,
  cacheHitParts,
  coverageParts,
  decimalSharePercent,
  decimalSharePercentValue,
  formatCacheHitRate,
  formatCoverage,
  formatPercentChange,
  formatRateString,
  formatRatioX,
  formatUsd,
  sharePercentValue,
} from '../src/lib/format.ts';
import {
  buildCostComparisonLink,
  buildReportQuery,
  daysInclusive,
  hasReportFilters,
  parseDateKey,
  parsePositiveInt,
  presetRange,
  readReportFilters,
  readReportPage,
  resolveReportRange,
} from '../src/features/cost/report-range.ts';
import {
  compareDecimalStrings,
  filterPriceChanges,
  filterPriceUpstreams,
  isPriceFlag,
  normalizePriceFlag,
  sortPriceChanges,
  upstreamIdentity,
} from '../src/features/pricing/pricing-utils.ts';
import {
  cacheComposition,
  cacheGroupRef,
  cacheSavingsParts,
  hasCacheTrendData,
  matchesCacheGroup,
  reportedPromptValue,
} from '../src/features/cache/cache-calc.ts';

test('cache drilldown identifies overlapping group IDs and searches parent labels', () => {
  assert.notEqual(cacheGroupRef({ kind: 'token', id: 7, name: 'Primary' }), cacheGroupRef({ kind: 'key', id: 7, name: 'Primary' }));
  const model = { kind: 'model', id: 0, name: 'vendor/model:v2' };
  const params = new URLSearchParams({ cacheDetail: cacheGroupRef(model) });
  assert.equal(new URLSearchParams(params.toString()).get('cacheDetail'), 'model:vendor/model:v2');
  assert.equal(matchesCacheGroup({ name: 'Primary', detail: 'North / Production' }, ' production '), true);
  assert.equal(matchesCacheGroup({ name: 'Primary', detail: 'North / Production' }, 'south'), false);
});

test('cache token detail preserves genuine zero and does not invent missing prompt tokens', () => {
  assert.equal(reportedPromptValue({ matched: 0, unpriced: 0, unreported: 0 }, 0), null);
  assert.equal(reportedPromptValue({ matched: 0, unpriced: 2, unreported: 0 }, 0), 0);
  assert.equal(reportedPromptValue({ matched: 1, unpriced: 1, unreported: 1 }, 0), null);
  assert.equal(reportedPromptValue({ matched: 1, unpriced: 1, unreported: 1 }, 150), 150);
});

test('formatUsd keeps decimal precision, bounds tiny amounts and preserves the minus sign', () => {
  assert.equal(formatUsd(null, 'en-US'), DASH);
  assert.equal(formatUsd(undefined, 'zh-CN'), DASH);
  assert.equal(formatUsd('', 'en-US'), DASH);
  assert.equal(formatUsd('0', 'en-US'), '$0.00');
  assert.equal(formatUsd('0.0000000', 'en-US'), '$0.00');
  assert.equal(formatUsd('0.42', 'en-US'), '$0.42');
  assert.equal(formatUsd('-0.42', 'en-US'), '-$0.42');
  assert.equal(formatUsd('1234.5', 'en-US'), '$1,234.50');
  assert.equal(formatUsd('0.0002663968', 'en-US'), '$0.000266');
  assert.equal(formatUsd('0.000001', 'en-US'), '$0.000001');
  assert.equal(formatUsd('0.0000004', 'en-US'), '<$0.000001');
  assert.equal(formatUsd('-0.0000004', 'en-US'), '>-$0.000001');
  assert.equal(formatUsd('12.0000004', 'en-US'), '<$12.000001');
  assert.equal(formatUsd('12.00005', 'en-US'), '$12.00005');
  assert.equal(formatUsd('1234567.890123456789', 'en-US'), '$1,234,567.890123');
  // A negative zero never renders as "-$0.00".
  assert.equal(formatUsd('-0.000', 'en-US'), '$0.00');
});

test('percentage and ratio formatting truncate downward and never turn unknown into zero', () => {
  assert.equal(formatPercentChange('2', 'en-US'), '+100%');
  assert.equal(formatPercentChange('1.15', 'en-US'), '+15%');
  assert.equal(formatPercentChange('0.7', 'en-US'), '-30%');
  assert.equal(formatPercentChange('1', 'en-US'), '0%');
  assert.equal(formatPercentChange('1.0005', 'en-US'), '+0.05%');
  assert.equal(formatPercentChange(null, 'en-US'), DASH);
  assert.equal(formatPercentChange('oops', 'en-US'), DASH);
  assert.equal(formatRatioX('1.2', 'en-US'), '×1.20');
  assert.equal(formatRatioX(null, 'en-US'), DASH);
  assert.equal(formatRateString('1.0000', 'en-US'), '1');
  assert.equal(formatRateString('0.080', 'zh-CN'), '0.08');
  assert.equal(formatRateString(null, 'en-US'), DASH);
});

test('shares are computed exactly from decimal strings and integer counts', () => {
  assert.equal(decimalSharePercent('0.25', '1', 'en-US'), '25%');
  assert.equal(decimalSharePercent('0.0000004', '0.0000005', 'en-US'), '80%');
  assert.equal(decimalSharePercent('1', '0', 'en-US'), DASH);
  assert.equal(decimalSharePercent(null, '1', 'en-US'), DASH);
  assert.equal(decimalSharePercentValue('0.5', '1'), 50);
  assert.equal(decimalSharePercentValue('0.5', '0'), null);
  assert.equal(sharePercentValue(9996, 10000), 99);
  assert.equal(sharePercentValue(5n, 5n), 100);
  assert.equal(sharePercentValue(null, 5), null);
});

test('coverage counts cached unpriced rows as uncovered and treats an empty denominator as unknown', () => {
  assert.deepEqual(coverageParts({ matched: 8, pending: 1, unknown: 1 }), { numerator: 8, denominator: 10 });
  assert.equal(formatCoverage({ matched: 8, pending: 1, unknown: 1 }, 'en-US'), '80%');
  assert.equal(formatCoverage({ matched: 2, pending: 1, unknown: 0 }, 'en-US'), '66.6%');
  // Cache report separates unpriced from unknown: unpriced must still be in the denominator.
  assert.deepEqual(coverageParts({ matched: 8, unpriced: 2, pending: 1, unknown: 1 }), {
    numerator: 8,
    denominator: 12,
  });
  assert.equal(formatCoverage({ matched: 8, unpriced: 2, pending: 1, unknown: 1 }, 'en-US'), '66.6%');
  // notApplicable is never passed in and never enters the denominator.
  assert.equal(formatCoverage({ matched: 0, pending: 0, unknown: 0 }, 'en-US'), DASH);
});

test('cache hit rate truncates 99.96% to 99.9% and keeps a zero denominator unknown', () => {
  assert.deepEqual(cacheHitParts({ cacheRead: 9996, prompt: 10000 }), { numerator: 9996n, denominator: 10000n });
  assert.equal(formatCacheHitRate({ cacheRead: 9996, prompt: 10000 }, 'en-US'), '99.9%');
  assert.equal(formatCacheHitRate({ cacheRead: 0, prompt: 0 }, 'en-US'), DASH);
  assert.equal(formatCacheHitRate({ cacheRead: 100, prompt: 0 }, 'en-US'), DASH);
  assert.equal(formatCacheHitRate({ cacheRead: 0, prompt: 10 }, 'en-US'), '0%');
});

test('date keys and positive-int parsing reject malformed URL values', () => {
  assert.equal(parseDateKey('2026-12-15'), '2026-12-15');
  assert.equal(parseDateKey('2026-02-30'), undefined);
  assert.equal(parseDateKey('2026-1-1'), undefined);
  assert.equal(parsePositiveInt('12'), 12);
  assert.equal(parsePositiveInt('0'), undefined);
  assert.equal(parsePositiveInt('-3'), undefined);
  assert.equal(parsePositiveInt('1.5'), undefined);
  assert.equal(parsePositiveInt('abc'), undefined);
  assert.equal(parsePositiveInt(null), undefined);
  assert.equal(daysInclusive('2026-12-09', '2026-12-15'), 7);
  assert.equal(daysInclusive('2026-12-15', '2026-12-09'), 0);
  assert.deepEqual(presetRange('7d', '2026-12-15'), { start: '2026-12-09', end: '2026-12-15' });
  assert.deepEqual(presetRange('30d', '2026-12-15'), { start: '2026-11-16', end: '2026-12-15' });
  assert.deepEqual(presetRange('yesterday', '2026-12-15'), { start: '2026-12-14', end: '2026-12-14' });
});

test('range presets are recomputed from the business today and default to 7 days', () => {
  const today = '2026-12-15';
  const fallback = resolveReportRange(null, null, null, today);
  assert.deepEqual(fallback, { preset: '7d', start: '2026-12-09', end: today, days: 7, violations: [] });

  const parsed = resolveReportRange('custom', '2026-12-01', '2026-12-15', today);
  assert.equal(parsed.preset, 'custom');
  assert.equal(parsed.days, 15);
  assert.deepEqual(parsed.violations, []);

  const fromDates = resolveReportRange(null, '2026-12-01', '2026-12-02', today);
  assert.equal(fromDates.preset, 'custom');
  assert.equal(fromDates.start, '2026-12-01');

  // Presets ignore any stale start/end left in the URL.
  const preset = resolveReportRange('today', '2020-01-01', '2020-01-02', today);
  assert.deepEqual(preset, { preset: 'today', start: today, end: today, days: 1, violations: [] });

  const reversed = resolveReportRange('custom', '2026-12-15', '2026-12-01', today);
  assert.deepEqual(reversed.violations, ['order']);
  assert.equal(reversed.days, 0);

  const future = resolveReportRange('custom', '2026-12-10', '2026-12-20', today);
  assert.deepEqual(future.violations, ['future']);

  const old = resolveReportRange('custom', '2026-01-01', '2026-12-15', today);
  assert.deepEqual(old.violations, ['too_old', 'too_long']);

  // Missing custom dates fall back to the default 7-day window instead of an empty string.
  const partial = resolveReportRange('custom', null, null, today);
  assert.deepEqual(partial.violations, []);
  assert.equal(partial.start, '2026-12-09');
  assert.equal(partial.end, today);
});

test('URL filters are read with the page prefix and built back into query params', () => {
  const params = new URLSearchParams(
    'costPreset=custom&costStart=2026-12-09&costEnd=2026-12-15&costSiteId=2&costAccountId=3&costTokenId=4&costKeyId=5&costModel=deepseek-v4-pro&costPage=3',
  );
  assert.deepEqual(readReportFilters(params, 'cost'), {
    siteId: 2,
    accountId: 3,
    tokenId: 4,
    keyId: 5,
    model: 'deepseek-v4-pro',
  });
  assert.equal(readReportPage(params, 'cost'), 3);
  assert.equal(readReportPage(params, 'price'), 1);

  // Another page's prefix must not leak into this page's filters.
  assert.deepEqual(readReportFilters(params, 'price'), {
    siteId: undefined,
    accountId: undefined,
    tokenId: undefined,
    keyId: undefined,
    model: undefined,
  });

  // /pricing and /cache use the same suffix convention under their own prefix; /pricing
  // ignores the distribution-key filter.
  const other = new URLSearchParams('priceSiteId=7&priceTokenId=8&priceModel=m&cacheKeyId=9&cacheModel=n');
  assert.equal(readReportFilters(other, 'price').siteId, 7);
  assert.equal(readReportFilters(other, 'price').tokenId, 8);
  assert.equal(readReportFilters(other, 'price').model, 'm');
  assert.equal(readReportFilters(other, 'cache').keyId, 9);
  assert.equal(readReportFilters(other, 'cache').model, 'n');
  assert.equal(readReportFilters(other, 'cache').siteId, undefined);

  const range = { start: '2026-12-09', end: '2026-12-15' };
  const filters = { siteId: 1, accountId: 2, tokenId: 3, keyId: 4, model: 'm' };
  assert.deepEqual(buildReportQuery(range, filters), {
    start: '2026-12-09',
    end: '2026-12-15',
    siteId: 1,
    accountId: 2,
    tokenId: 3,
    keyId: 4,
    model: 'm',
  });
  // Pricing has no distribution-key dimension.
  const pricingQuery = buildReportQuery(range, filters, { includeKey: false });
  assert.equal('keyId' in pricingQuery, false);
  assert.equal(hasReportFilters(filters), true);
  assert.equal(hasReportFilters({ keyId: 4 }, { includeKey: false }), false);
  assert.equal(hasReportFilters({ name: 'x' } as never), false);
});

test('cache to cost comparison link carries the window and the same filters', () => {
  const link = buildCostComparisonLink(
    { start: '2026-12-09', end: '2026-12-15' },
    { siteId: 1, accountId: 2, tokenId: 3, keyId: 4, model: 'deepseek-v4-pro' },
  );
  assert.ok(link.startsWith('/cost?'));
  const query = new URLSearchParams(link.slice('/cost?'.length));
  assert.equal(query.get('costPreset'), 'custom');
  assert.equal(query.get('costStart'), '2026-12-09');
  assert.equal(query.get('costEnd'), '2026-12-15');
  assert.equal(query.get('costSiteId'), '1');
  assert.equal(query.get('costAccountId'), '2');
  assert.equal(query.get('costTokenId'), '3');
  assert.equal(query.get('costKeyId'), '4');
  assert.equal(query.get('costModel'), 'deepseek-v4-pro');
});

test('price flag filters only what the page shows and never rewrites the report', () => {
  assert.equal(isPriceFlag('raised'), true);
  assert.equal(isPriceFlag('peers'), false);
  assert.equal(normalizePriceFlag('bogus'), '');
  const upstreams = [
    { model: 'm', siteId: 1, accountId: 1, tokenId: 1, flags: ['raised', 'above_peers'] },
    { model: 'm', siteId: 2, accountId: 2, tokenId: 2, flags: ['lowered', 'above_configured'] },
    { model: 'm', siteId: 3, accountId: 3, tokenId: 3, flags: ['tiered'] },
    { model: 'm', siteId: 4, accountId: 4, tokenId: 4, flags: ['mixed'] },
  ];
  assert.deepEqual(
    filterPriceUpstreams(upstreams, 'raised').map((item) => item.siteId),
    [1],
  );
  assert.deepEqual(
    filterPriceUpstreams(upstreams, 'lowered').map((item) => item.siteId),
    [2],
  );
  assert.deepEqual(
    filterPriceUpstreams(upstreams, 'above_configured').map((item) => item.siteId),
    [2],
  );
  assert.deepEqual(
    filterPriceUpstreams(upstreams, 'multi_level').map((item) => item.siteId),
    [3, 4],
  );
  assert.equal(filterPriceUpstreams(upstreams, '').length, 4);
  assert.equal(upstreamIdentity(upstreams[0]), 'm|1|1|1');
});

test('price changes sort raises first by exact ratio and filter with the upstream flag', () => {
  assert.ok(compareDecimalStrings('2', '1.5') > 0);
  assert.ok(compareDecimalStrings('0.05', '0.5') < 0);
  assert.ok(compareDecimalStrings('-1', '0.5') < 0);
  assert.equal(compareDecimalStrings('1.0', '1'), 0);
  assert.ok(compareDecimalStrings('2', null) < 0);
  assert.ok(compareDecimalStrings(null, null) === 0);

  const changes = [
    { model: 'm', siteId: 1, accountId: 1, tokenId: 1, direction: 'down', ratio: '0.5' },
    { model: 'm', siteId: 2, accountId: 2, tokenId: 2, direction: 'up', ratio: '1.1' },
    { model: 'm', siteId: 3, accountId: 3, tokenId: 3, direction: 'up', ratio: '2' },
  ];
  assert.deepEqual(
    sortPriceChanges(changes).map((item) => item.siteId),
    [3, 2, 1],
  );

  const upstreams = [
    { model: 'm', siteId: 1, accountId: 1, tokenId: 1, flags: ['lowered'] },
    { model: 'm', siteId: 2, accountId: 2, tokenId: 2, flags: ['raised'] },
    { model: 'm', siteId: 3, accountId: 3, tokenId: 3, flags: ['raised', 'above_peers'] },
  ];
  assert.deepEqual(
    filterPriceChanges(changes, upstreams, 'raised').map((item) => item.siteId),
    [2, 3],
  );
  assert.deepEqual(
    filterPriceChanges(changes, upstreams, 'lowered').map((item) => item.siteId),
    [1],
  );
  assert.deepEqual(
    filterPriceChanges(changes, upstreams, 'above_peers').map((item) => item.siteId),
    [3],
  );
  assert.equal(filterPriceChanges(changes, upstreams, '').length, 3);
});

test('cache composition uses the prompt side only and refuses to draw zero bars for unknown days', () => {
  const composed = cacheComposition({ input: 0, cacheRead: 9996, cacheCreation: 4, prompt: 10000 });
  assert.equal(composed.prompt, 10000n);
  assert.equal(composed.readPercent, 99);
  assert.equal(composed.writePercent, 0);
  assert.equal(composed.missPercent, 0);
  assert.equal(composed.hasPrompt, true);

  const empty = cacheComposition({ input: 0, cacheRead: 0, cacheCreation: 0, prompt: 0 });
  assert.equal(empty.hasPrompt, false);
  assert.equal(empty.readPercent, null);
  assert.equal(empty.missPercent, null);
  assert.equal(empty.writePercent, null);

  // Prompt falls back to the three parts only when the backend omits the field.
  assert.equal(cacheComposition({ input: 60, cacheRead: 30, cacheCreation: 10 }).prompt, 100n);

  assert.equal(hasCacheTrendData({ matched: 1, prompt: 100 }), true);
  assert.equal(hasCacheTrendData({ matched: 0, prompt: 0 }), false);
  assert.equal(hasCacheTrendData({ matched: 0, unpriced: 2, prompt: 10 }), true);
  assert.equal(hasCacheTrendData({ matched: 2, prompt: 0 }), false);
  assert.equal(hasCacheTrendData({ matched: 0, unpriced: 0, cacheRead: 0 }), false);

  assert.deepEqual(cacheSavingsParts({ matched: 5, unpriced: 1, savingsRows: 4 }), {
    settled: 6,
    savingsRows: 4,
    unincluded: 2,
  });
  assert.deepEqual(cacheSavingsParts({ matched: 0, unpriced: 0, savingsRows: 3 }), {
    settled: 0,
    savingsRows: 0,
    unincluded: 0,
  });
});
