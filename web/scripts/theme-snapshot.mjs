#!/usr/bin/env node
// MH-SPEC-14 FR-PAL-011: write a deterministic, diffable snapshot of the
// derived token sets (every preset in web/src/theme/presets, light + dark).
// No timestamps or environment data, so running it twice produces identical
// bytes. Token keys are written in THEME_TOKEN_KEYS order.
//
// Run from web/:  npm run theme:snapshot

import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import {
  THEME_SCHEMA_VERSION,
  THEME_TOKEN_KEYS,
  deriveTheme,
  validatePreset,
} from '../src/theme/theme-core.ts';

const scriptDirectory = path.dirname(fileURLToPath(import.meta.url));
const presetsDirectory = path.resolve(scriptDirectory, '../src/theme/presets');
const snapshotPath = path.resolve(scriptDirectory, '../theme-snapshot.json');
const MODES = ['light', 'dark'];

const files = readdirSync(presetsDirectory)
  .filter((name) => name.endsWith('.json'))
  .sort();

const failures = [];
const entries = [];
const seenIds = new Map();

for (const file of files) {
  const absolutePath = path.join(presetsDirectory, file);
  let preset;
  try {
    preset = JSON.parse(readFileSync(absolutePath, 'utf8'));
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    failures.push(`${file}: invalid JSON: ${message}`);
    continue;
  }

  const schemaErrors = validatePreset(preset);
  if (schemaErrors.length > 0) {
    for (const error of schemaErrors) failures.push(`${file}: ${error}`);
    continue;
  }

  if (seenIds.has(preset.id)) {
    failures.push(`${file}: duplicate preset id "${preset.id}" (already used by ${seenIds.get(preset.id)})`);
    continue;
  }
  seenIds.set(preset.id, file);
  entries.push({ file, preset });
}

if (files.length === 0) {
  failures.push(`no preset JSON files found in ${presetsDirectory}`);
}

if (failures.length > 0) {
  for (const failure of failures) console.error(`[mh-theme] ERROR ${failure}`);
  console.error('[mh-theme] snapshot NOT written');
  process.exitCode = 1;
} else {
  const presetSnapshots = {};
  for (const { preset } of entries) {
    const modes = {};
    for (const mode of MODES) {
      const tokens = deriveTheme(preset, mode);
      const ordered = {};
      for (const key of THEME_TOKEN_KEYS) ordered[key] = tokens[key];
      modes[mode] = ordered;
    }
    presetSnapshots[preset.id] = modes;
  }

  const snapshot = {
    schemaVersion: THEME_SCHEMA_VERSION,
    presets: presetSnapshots,
  };
  writeFileSync(snapshotPath, `${JSON.stringify(snapshot, null, 2)}\n`, 'utf8');

  const relativePath = path.relative(process.cwd(), snapshotPath).split(path.sep).join('/');
  console.log(
    `[mh-theme] snapshot: ${entries.length} presets x ${MODES.length} modes -> ${relativePath}`,
  );
}
