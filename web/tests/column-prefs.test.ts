import test from 'node:test';
import assert from 'node:assert/strict';
import {
  COLUMN_PREFS_PREFIX,
  COLUMN_SETTINGS_THRESHOLD,
  clearColumnPrefs,
  columnPrefsKey,
  filterVisibleColumns,
  isLockedColumn,
  needsColumnSettings,
  normalizeHiddenKeys,
  readColumnPrefs,
  toggleHiddenKey,
  visibleColumnKeys,
  writeColumnPrefs,
} from '../src/lib/column-prefs.ts';

function memoryStorage() {
  const map = new Map();
  return {
    getItem: (key) => (map.has(key) ? map.get(key) : null),
    setItem: (key, value) => map.set(key, value),
    removeItem: (key) => map.delete(key),
  };
}

var KEYS = ['name', 'status', 'sources', 'models', 'limits', 'budget', 'times', 'actions'];

test('FR-UX-013: the column picker is only offered above eight columns', () => {
  assert.equal(COLUMN_SETTINGS_THRESHOLD, 8);
  assert.equal(needsColumnSettings(8), false);
  assert.equal(needsColumnSettings(9), true);
  assert.equal(needsColumnSettings(13), true);
});

test('FR-UX-013: action columns are locked and can never be hidden', () => {
  assert.equal(isLockedColumn('actions'), true);
  assert.equal(isLockedColumn('action'), true);
  assert.equal(isLockedColumn('selection'), true);
  assert.equal(isLockedColumn('name'), false);
  assert.deepEqual(normalizeHiddenKeys(KEYS, ['actions', 'name']), ['name']);  assert.deepEqual(toggleHiddenKey([], 'actions', KEYS), []);
});

test('FR-UX-013: unknown, duplicate and stale keys are dropped on read', () => {
  assert.deepEqual(normalizeHiddenKeys(KEYS, ['ghost', 'status', 'status', 42, null]), ['status']);
  assert.deepEqual(normalizeHiddenKeys(KEYS, 'not-an-array'), []);
  assert.deepEqual(normalizeHiddenKeys(KEYS, undefined), []);
});

test('FR-UX-013: hiding every hidable column still leaves the first data column and locked actions', () => {
  const allHidable = KEYS.filter((key) => !isLockedColumn(key));
  // The first data column is released so the table never collapses to actions only.
  assert.deepEqual(
    normalizeHiddenKeys(KEYS, allHidable),
    allHidable.filter((key) => key !== 'name'),
  );
  assert.deepEqual(visibleColumnKeys(KEYS, normalizeHiddenKeys(KEYS, allHidable)), ['name', 'actions']);
  // A table with no locked columns drops an all-hidden preference instead of
  // rendering an empty header.
  assert.deepEqual(normalizeHiddenKeys(['a', 'b'], ['a', 'b']), ['b']);
});

test('FR-SU-006: column preferences live in browser storage keyed per table', () => {
  const storage = memoryStorage();
  assert.equal(columnPrefsKey('requests'), `${COLUMN_PREFS_PREFIX}requests`);
  assert.deepEqual(readColumnPrefs('requests', KEYS, storage), []);

  writeColumnPrefs('requests', ['times', 'budget'], storage);
  assert.deepEqual(readColumnPrefs('requests', KEYS, storage).sort(), ['budget', 'times']);
  assert.deepEqual(readColumnPrefs('other-table', KEYS, storage), []);

  clearColumnPrefs('requests', storage);
  assert.deepEqual(readColumnPrefs('requests', KEYS, storage), []);
});

test('FR-SU-006: corrupt or unavailable storage degrades to all columns visible', () => {
  const corrupt = memoryStorage();
  corrupt.setItem(columnPrefsKey('requests'), '{oops');
  assert.deepEqual(readColumnPrefs('requests', KEYS, corrupt), []);

  const failing = {
    getItem: () => {
      throw new Error('blocked');
    },
    setItem: () => {
      throw new Error('blocked');
    },
    removeItem: () => {
      throw new Error('blocked');
    },
  };
  assert.deepEqual(readColumnPrefs('requests', KEYS, failing), []);
  assert.doesNotThrow(() => writeColumnPrefs('requests', ['status'], failing));
  assert.doesNotThrow(() => clearColumnPrefs('requests', failing));
});

test('FR-UX-013: filtering keeps keyless and locked columns', () => {
  const columns = [
    { key: 'name', title: 'name' },
    { dataIndex: 'status', title: 'status' },
    { key: 'actions', title: 'actions' },
    { title: 'no-key' },
  ];
  const visible = filterVisibleColumns(columns, ['status', 'actions']);
  assert.deepEqual(
    visible.map((column) => column.key ?? column.dataIndex ?? column.title),
    ['name', 'actions', 'no-key'],
  );
  assert.equal(filterVisibleColumns(columns, []), columns);
});

test('FR-UX-013: toggling is reversible and never locks out the last column', () => {
  const hidden = toggleHiddenKey([], 'times', KEYS);
  assert.deepEqual(hidden, ['times']);
  assert.deepEqual(toggleHiddenKey(hidden, 'times', KEYS), []);
  const everything = KEYS.filter((key) => !isLockedColumn(key));
  assert.deepEqual(toggleHiddenKey(everything, 'actions', KEYS), everything);
});
