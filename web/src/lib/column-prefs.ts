// FR-UX-013 / FR-SU-006 / GAP-60: tables wider than eight columns offer a
// column-visibility picker whose choice is remembered in this browser only.
// Preferences never leave the browser and never touch server state.

export const COLUMN_PREFS_PREFIX = 'mh.table.columns.';
export const COLUMN_SETTINGS_THRESHOLD = 8;

export interface ColumnPreferenceStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

/** FR-UX-013: a table needs the picker only when it has more than eight columns. */
export function needsColumnSettings(columnCount: number): boolean {
  return columnCount > COLUMN_SETTINGS_THRESHOLD;
}

export function columnPrefsKey(tableId: string): string {
  return `${COLUMN_PREFS_PREFIX}${tableId}`;
}

/** Locks identity/action columns so a table can never lose its only way to act. */
export function isLockedColumn(key: string): boolean {
  return key === 'actions' || key === 'action' || key === 'selection';
}

/**
 * Keeps only keys that exist on the current table and are not locked. Unknown
 * keys come from an older table layout and are dropped instead of hiding a
 * column that now means something else.
 */
export function normalizeHiddenKeys(allKeys: string[], candidates: unknown): string[] {
  if (!Array.isArray(candidates)) return [];
  const allowed = new Set(allKeys.filter((key) => !isLockedColumn(key)));
  const seen = new Set<string>();
  for (const item of candidates) {
    if (typeof item !== 'string') continue;
    if (!allowed.has(item) || seen.has(item)) continue;
    seen.add(item);
  }
  // Never hide every data column: at least one non-locked column stays visible
  // so the table never collapses to just its action buttons.
  const firstData = allKeys.find((key) => !isLockedColumn(key));
  if (firstData && seen.has(firstData) && allKeys.every((key) => isLockedColumn(key) || seen.has(key))) {
    seen.delete(firstData);
  }
  return allKeys.filter((key) => seen.has(key));
}

export function readColumnPrefs(
  tableId: string,
  allKeys: string[],
  storage: ColumnPreferenceStorage,
): string[] {
  try {
    const raw = storage.getItem(columnPrefsKey(tableId));
    if (!raw) return [];
    return normalizeHiddenKeys(allKeys, JSON.parse(raw));
  } catch {
    // Corrupt or unavailable storage only affects appearance (FR-SU-006).
    return [];
  }
}

export function writeColumnPrefs(
  tableId: string,
  hiddenKeys: string[],
  storage: ColumnPreferenceStorage,
): void {
  try {
    storage.setItem(columnPrefsKey(tableId), JSON.stringify(hiddenKeys));
  } catch {
    // Quota or private-mode failures are ignored: preferences are cosmetic.
  }
}

export function clearColumnPrefs(tableId: string, storage: ColumnPreferenceStorage): void {
  try {
    storage.removeItem(columnPrefsKey(tableId));
  } catch {
    // Ignore unavailable storage.
  }
}

export function toggleHiddenKey(hiddenKeys: string[], key: string, allKeys: string[]): string[] {
  if (isLockedColumn(key)) return hiddenKeys;
  const next = hiddenKeys.includes(key)
    ? hiddenKeys.filter((item) => item !== key)
    : [...hiddenKeys, key];
  return normalizeHiddenKeys(allKeys, next);
}

export function visibleColumnKeys(allKeys: string[], hiddenKeys: string[]): string[] {
  const hidden = new Set(hiddenKeys);
  return allKeys.filter((key) => !hidden.has(key));
}

/** Filters a column list by the remembered hidden keys, keeping unknown keys visible. */
export function filterVisibleColumns<T extends { key?: unknown; dataIndex?: unknown }>(
  columns: T[],
  hiddenKeys: string[],
): T[] {
  if (hiddenKeys.length === 0) return columns;
  const hidden = new Set(hiddenKeys);
  return columns.filter((column) => {
    const key =
      typeof column.key === 'string'
        ? column.key
        : typeof column.dataIndex === 'string'
          ? column.dataIndex
          : undefined;
    if (!key || isLockedColumn(key)) return true;
    return !hidden.has(key);
  });
}
