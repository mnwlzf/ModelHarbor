import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  DEFAULT_REQUEST_TIME_PRESET,
  REQUEST_TIME_PRESETS,
  isRequestTimePreset,
  parseRequestDateKey,
  resolveRequestTime,
} from '../src/features/requests/time-range.ts';

// FR-UI-005 / FR-UI-015: the request log defaults to the business-zone today, "all" is
// explicit in the URL, and every other time window still resolves from the preset name.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');
const today = '2026-12-19';

function query(params: Record<string, string>): { get(name: string): string | null } {
  return { get: (name) => params[name] ?? null };
}

test('request log defaults to the business-zone today when no time condition is in the URL', () => {
  assert.equal(DEFAULT_REQUEST_TIME_PRESET, 'today');
  const state = resolveRequestTime(query({}), today);
  assert.deepEqual(state, {
    preset: 'today',
    fromDay: undefined,
    toDay: undefined,
    effectiveFrom: today,
    effectiveTo: today,
    rangeInvalid: false,
    isDefault: true,
    isFilter: false,
  });
  // Explicit time=today is the same default window and is not an active filter.
  assert.deepEqual(resolveRequestTime(query({ time: 'today' }), today), state);
  // Unknown or blank time values fall back to the default today, never to unbounded history.
  assert.equal(resolveRequestTime(query({ time: 'last-quarter' }), today).preset, 'today');
  assert.equal(resolveRequestTime(query({ time: '  ' }), today).preset, 'today');
});

test('all time must be explicit and sends no time bounds', () => {
  const state = resolveRequestTime(query({ time: 'all' }), today);
  assert.deepEqual(state, {
    preset: 'all',
    fromDay: undefined,
    toDay: undefined,
    effectiveFrom: undefined,
    effectiveTo: undefined,
    rangeInvalid: false,
    isDefault: false,
    isFilter: false,
  });
  // Explicit all wins over stale bounds in the URL.
  const withBounds = resolveRequestTime(
    query({ time: 'all', from: '2026-12-01', to: '2026-12-02' }),
    today,
  );
  assert.equal(withBounds.effectiveFrom, undefined);
  assert.equal(withBounds.effectiveTo, undefined);
});

test('named presets are recomputed from the business-zone today', () => {
  const expected: Record<string, { from: string; to: string }> = {
    today: { from: '2026-12-19', to: '2026-12-19' },
    yesterday: { from: '2026-12-18', to: '2026-12-18' },
    '7d': { from: '2026-12-13', to: '2026-12-19' },
    '30d': { from: '2026-11-20', to: '2026-12-19' },
    month: { from: '2026-12-01', to: '2026-12-19' },
  };
  for (const [preset, range] of Object.entries(expected)) {
    const state = resolveRequestTime(query({ time: preset }), today);
    assert.equal(state.preset, preset);
    assert.equal(state.effectiveFrom, range.from, `${preset} from`);
    assert.equal(state.effectiveTo, range.to, `${preset} to`);
    assert.equal(state.isDefault, preset === 'today');
    assert.equal(state.isFilter, preset !== 'today');
  }
  // Month starts on the first day even when today is the first.
  assert.equal(resolveRequestTime(query({ time: 'month' }), '2026-03-01').effectiveFrom, '2026-03-01');
  // Crossing the business-zone midnight rolls both the presets and the default window.
  const rolled = resolveRequestTime(query({ time: '7d' }), '2026-12-20');
  assert.equal(rolled.effectiveFrom, '2026-12-14');
  assert.equal(rolled.effectiveTo, '2026-12-20');
  const defaultRolled = resolveRequestTime(query({}), '2026-12-20');
  assert.equal(defaultRolled.effectiveFrom, '2026-12-20');
  assert.equal(defaultRolled.effectiveTo, '2026-12-20');
});

test('custom ranges keep explicit dates and legacy from/to links stay custom', () => {
  const custom = resolveRequestTime(
    query({ time: 'custom', from: '2026-12-10', to: '2026-12-12' }),
    today,
  );
  assert.deepEqual(custom, {
    preset: 'custom',
    fromDay: '2026-12-10',
    toDay: '2026-12-12',
    effectiveFrom: '2026-12-10',
    effectiveTo: '2026-12-12',
    rangeInvalid: false,
    isDefault: false,
    isFilter: true,
  });
  const onlyFrom = resolveRequestTime(query({ time: 'custom', from: '2026-12-10' }), today);
  assert.equal(onlyFrom.effectiveFrom, '2026-12-10');
  assert.equal(onlyFrom.effectiveTo, undefined);
  const onlyTo = resolveRequestTime(query({ time: 'custom', to: '2026-12-12' }), today);
  assert.equal(onlyTo.effectiveFrom, undefined);
  assert.equal(onlyTo.effectiveTo, '2026-12-12');
  const emptyCustom = resolveRequestTime(query({ time: 'custom' }), today);
  assert.equal(emptyCustom.preset, 'custom');
  assert.equal(emptyCustom.effectiveFrom, undefined);
  assert.equal(emptyCustom.effectiveTo, undefined);
  assert.equal(emptyCustom.isFilter, true);
  // Old links written before the default existed carried only from/to.
  const legacy = resolveRequestTime(query({ from: '2026-12-10', to: '2026-12-12' }), today);
  assert.equal(legacy.preset, 'custom');
  assert.equal(legacy.effectiveFrom, '2026-12-10');
  assert.equal(legacy.effectiveTo, '2026-12-12');
  // A stale/unknown time value with bounds still respects the explicit bounds.
  const stale = resolveRequestTime(query({ time: 'bogus', from: '2026-12-10' }), today);
  assert.equal(stale.preset, 'custom');
  assert.equal(stale.effectiveFrom, '2026-12-10');
  // A named preset ignores stray bounds in the URL.
  const presetWithBounds = resolveRequestTime(
    query({ time: '7d', from: '2020-01-01', to: '2020-01-02' }),
    today,
  );
  assert.equal(presetWithBounds.effectiveFrom, '2026-12-13');
  assert.equal(presetWithBounds.effectiveTo, '2026-12-19');
});

test('legacy links with one date stay open-ended until the date is cleared', () => {
  for (const key of ['from', 'to'] as const) {
    const params = new URLSearchParams('status=failed');
    params.set(key, '2026-12-10');
    const state = resolveRequestTime(params, today);
    assert.equal(state.preset, 'custom');
    assert.equal(state.effectiveFrom, key === 'from' ? '2026-12-10' : undefined);
    assert.equal(state.effectiveTo, key === 'to' ? '2026-12-10' : undefined);

    params.delete(key);
    assert.deepEqual(resolveRequestTime(params, today), resolveRequestTime(query({}), today));
  }
});

test('invalid custom ranges are flagged and never queried, while dates stay visible', () => {
  const state = resolveRequestTime(
    query({ time: 'custom', from: '2026-12-12', to: '2026-12-10' }),
    today,
  );
  assert.equal(state.rangeInvalid, true);
  assert.equal(state.effectiveFrom, undefined);
  assert.equal(state.effectiveTo, undefined);
  assert.equal(state.fromDay, '2026-12-12');
  assert.equal(state.toDay, '2026-12-10');
  assert.equal(state.isFilter, true);
  // Invalid calendar dates are dropped rather than shifted into another day.
  assert.equal(parseRequestDateKey('2026-02-30'), undefined);
  assert.equal(parseRequestDateKey('2026-12-10T08:00:00+08:00'), '2026-12-10');
  assert.equal(parseRequestDateKey('not-a-date'), undefined);
  const partial = resolveRequestTime(query({ from: '2026-02-30', to: '2026-12-12' }), today);
  assert.equal(partial.preset, 'custom');
  assert.equal(partial.effectiveFrom, undefined);
  assert.equal(partial.effectiveTo, '2026-12-12');
});

test('every preset is recognized and the page wires the default today window end to end', () => {
  assert.deepEqual(
    [...REQUEST_TIME_PRESETS],
    ['today', 'yesterday', '7d', '30d', 'month', 'all', 'custom'],
  );
  for (const preset of REQUEST_TIME_PRESETS) assert.equal(isRequestTimePreset(preset), true);
  assert.equal(isRequestTimePreset('TODAY'), false);
  assert.equal(isRequestTimePreset(null), false);

  const source = readFileSync(join(srcRoot, 'features/requests/RequestsPage.tsx'), 'utf8');
  // FR-UI-015: the page resolves time through the pure helper, feeds the segmented
  // control from it, writes "all" explicitly and keeps default/all out of the tag row.
  assert.ok(source.includes('const time = resolveRequestTime(searchParams, today);'));
  assert.ok(source.includes('value={time.preset}'));
  assert.ok(source.includes("applyFilters({ time: 'all', from: undefined, to: undefined })"));
  assert.ok(source.includes('if (time.isFilter)'));
  assert.ok(source.includes('time.isDefault ?'));
  assert.equal(source.includes("timePreset ?? 'all'"), false);
  // The today-scoped empty state and its escape hatch exist in both languages.
  for (const language of ['zh-CN', 'en-US']) {
    const requests = JSON.parse(
      readFileSync(join(srcRoot, 'locales', language, 'traffic.json'), 'utf8'),
    ).requests;
    for (const key of ['emptyTodayTitle', 'emptyTodayDescription', 'viewAll']) {
      assert.equal(typeof requests.table[key], 'string', `${language}: table.${key}`);
      assert.ok(requests.table[key].trim().length > 0, `${language}: empty table.${key}`);
    }
    assert.equal(typeof requests.notes.defaultWindow, 'string', `${language}: notes.defaultWindow`);
  }
});
