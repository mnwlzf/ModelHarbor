#!/usr/bin/env node
// MH-SPEC-14 FR-PAL-011: write a deterministic, diffable snapshot of the derived
// token sets for the one built-in theme (web/src/theme/presets/harbor.json,
// light + dark). No timestamps or environment data, so running it twice produces
// identical bytes. Token keys are written in THEME_TOKEN_KEYS order.
//
// Run from web/:  npm run theme:snapshot

import { readFileSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import {
  THEME_TOKEN_KEYS,
  deriveTheme,
  validatePreset,
} from '../src/theme/theme-core.ts';

const scriptDirectory = path.dirname(fileURLToPath(import.meta.url));
const themeFile = path.resolve(scriptDirectory, '../src/theme/presets/harbor.json');
const snapshotPath = path.resolve(scriptDirectory, '../theme-snapshot.json');
const MODES = ['light', 'dark'];

const failures = [];
let theme;

try {
  theme = JSON.parse(readFileSync(themeFile, 'utf8'));
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  failures.push(`harbor.json: invalid JSON: ${message}`);
}

if (theme) {
  const schemaErrors = validatePreset(theme);
  for (const error of schemaErrors) failures.push(`harbor.json: ${error}`);
}

if (failures.length > 0) {
  for (const failure of failures) console.error(`[mh-theme] ERROR ${failure}`);
  console.error('[mh-theme] snapshot NOT written');
  process.exitCode = 1;
} else {
  const modes = {};
  for (const mode of MODES) {
    const tokens = deriveTheme(theme, mode);
    const ordered = {};
    for (const key of THEME_TOKEN_KEYS) ordered[key] = tokens[key];
    modes[mode] = ordered;
  }

  const snapshot = {
    themeId: theme.id,
    modes,
  };
  writeFileSync(snapshotPath, `${JSON.stringify(snapshot, null, 2)}\n`, 'utf8');

  const relativePath = path.relative(process.cwd(), snapshotPath).split(path.sep).join('/');
  console.log(
    `[mh-theme] snapshot: 1 theme x ${MODES.length} modes -> ${relativePath}`,
  );
}
