// MH-SPEC-14 FR-PAL-005/006: built-in country/region presets.
//
// Each JSON file is the source of truth. This module only aggregates them in
// the stable order of MH-SPEC-14 section 5 so consumers never depend on
// filesystem enumeration order. New presets add a JSON file plus one import.
//
// `import ... with { type: 'json' }` is understood by both Vite and Node 24;
// JSON is handled as design data, not as executable code.

import type { ThemePreset } from './theme-core';
import fontaine from './presets/fontaine.json' with { type: 'json' };
import inazuma from './presets/inazuma.json' with { type: 'json' };
import khaenriah from './presets/khaenriah.json' with { type: 'json' };
import liyue from './presets/liyue.json' with { type: 'json' };
import mondstadt from './presets/mondstadt.json' with { type: 'json' };
import natlan from './presets/natlan.json' with { type: 'json' };
import snezhnaya from './presets/snezhnaya.json' with { type: 'json' };
import sumeru from './presets/sumeru.json' with { type: 'json' };

/** Stable order matches the table in MH-SPEC-14 section 5. */
export const presets: ThemePreset[] = [
  mondstadt,
  liyue,
  inazuma,
  sumeru,
  fontaine,
  natlan,
  snezhnaya,
  khaenriah,
];

export const DEFAULT_PRESET_ID = 'mondstadt';

export const PRESET_IDS: string[] = presets.map((preset) => preset.id);

export function getPreset(id: string): ThemePreset | undefined {
  return presets.find((preset) => preset.id === id);
}
