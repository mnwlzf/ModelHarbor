// MH-SPEC-14 §5 / DEC-015: the one built-in theme.
//
// The preset library (FR-PAL-005/006/007/009/010) is retired: the console no
// longer lets anyone pick, import or export a palette. `harbor.json` is design
// data only — the six source colors plus a radius and three dark overrides —
// and theme-core derives every semantic token from it.
//
// `import ... with { type: 'json' }` is understood by both Vite and Node 24.

import type { ThemePreset } from './theme-core';
import harbor from './presets/harbor.json' with { type: 'json' };

/** FR-PAL-001: the only theme the console ships with. */
export const BUILT_IN_THEME: ThemePreset = harbor;

/** Stable identifier of the built-in theme; used for snapshots and diagnostics only. */
export const BUILT_IN_THEME_ID: string = BUILT_IN_THEME.id;

/** FR-PAL-001: no theme selection exists, so there is nothing to resolve. */
export function getBuiltInTheme(): ThemePreset {
  return BUILT_IN_THEME;
}
