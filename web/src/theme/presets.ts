// MH-SPEC-14 FR-PAL-005/006: built-in character palette presets.
//
// Each JSON file is the source of truth. This module only aggregates them in
// the stable order of MH-SPEC-14 section 5 so consumers never depend on
// filesystem enumeration order. New presets add a JSON file plus one import.
//
// `import ... with { type: 'json' }` is understood by both Vite and Node 24;
// JSON is handled as design data, not as executable code.

import type { ThemePreset } from './theme-core';
import arlecchino from './presets/arlecchino.json' with { type: 'json' };
import ayaka from './presets/ayaka.json' with { type: 'json' };
import furina from './presets/furina.json' with { type: 'json' };
import mavuika from './presets/mavuika.json' with { type: 'json' };
import nahida from './presets/nahida.json' with { type: 'json' };
import neuvillette from './presets/neuvillette.json' with { type: 'json' };
import raiden from './presets/raiden.json' with { type: 'json' };
import venti from './presets/venti.json' with { type: 'json' };
import wriothesley from './presets/wriothesley.json' with { type: 'json' };
import zhongli from './presets/zhongli.json' with { type: 'json' };

/** Stable order matches the table in MH-SPEC-14 section 5. */
export const presets: ThemePreset[] = [
  furina,
  zhongli,
  raiden,
  nahida,
  mavuika,
  arlecchino,
  venti,
  ayaka,
  neuvillette,
  wriothesley,
];

export const DEFAULT_PRESET_ID = 'furina';

export const PRESET_IDS: string[] = presets.map((preset) => preset.id);

export function getPreset(id: string): ThemePreset | undefined {
  return presets.find((preset) => preset.id === id);
}
