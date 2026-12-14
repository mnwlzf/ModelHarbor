#!/usr/bin/env node
// MH-SPEC-14 FR-PAL-011: gate every built-in preset (light + dark) against
// the contrast rules in FR-PAL-003. Reads every JSON file in
// web/src/theme/presets and imports the TypeScript core directly (Node 24
// strips types). Exit code 1 when a preset is schema-invalid or a gate fails.
//
// Run from web/:  npm run theme:check

import { readdirSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import {
  CORRECTION_WARN_THRESHOLD,
  contrastChecks,
  deriveThemeWithDiagnostics,
  validatePreset,
} from '../src/theme/theme-core.ts';

const scriptDirectory = path.dirname(fileURLToPath(import.meta.url));
const presetsDirectory = path.resolve(scriptDirectory, '../src/theme/presets');
const MODES = ['light', 'dark'];

const files = readdirSync(presetsDirectory)
  .filter((name) => name.endsWith('.json'))
  .sort();

const failures = [];
const warnings = [];
const seenIds = new Map();
let validPresets = 0;
let contrastChecksRun = 0;

for (const file of files) {
  const absolutePath = path.join(presetsDirectory, file);
  let preset;
  try {
    preset = JSON.parse(readFileSync(absolutePath, 'utf8'));
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    failures.push(`${file}: invalid JSON: ${message}`);
    console.log(`[mh-theme] ${file}  FAIL  invalid JSON`);
    continue;
  }

  const schemaErrors = validatePreset(preset);
  if (schemaErrors.length > 0) {
    for (const error of schemaErrors) failures.push(`${file}: ${error}`);
    console.log(`[mh-theme] ${file}  FAIL  ${schemaErrors.length} schema error(s)`);
    continue;
  }

  if (seenIds.has(preset.id)) {
    failures.push(`${file}: duplicate preset id "${preset.id}" (already used by ${seenIds.get(preset.id)})`);
  } else {
    seenIds.set(preset.id, file);
  }

  validPresets += 1;
  for (const mode of MODES) {
    const checks = contrastChecks(preset, mode);
    const failed = checks.filter((check) => !check.passed);
    const { corrections } = deriveThemeWithDiagnostics(preset, mode);
    contrastChecksRun += checks.length;

    for (const check of failed) {
      failures.push(
        `${preset.id} ${mode} ${check.pair}: ${check.ratio.toFixed(3)} < ${check.minimum}`,
      );
    }
    for (const correction of corrections) {
      if (correction.lightnessDelta > CORRECTION_WARN_THRESHOLD) {
        warnings.push(
          `${preset.id} ${mode} ${correction.token}: lightness moved ${correction.lightnessDelta.toFixed(3)} `
          + `(${correction.ratioBefore.toFixed(2)} -> ${correction.ratioAfter.toFixed(2)}, minimum ${correction.minimum})`,
        );
      }
    }

    console.log(
      `[mh-theme] ${String(preset.id).padEnd(12)} ${mode.padEnd(5)} `
      + `${failed.length === 0 ? 'PASS' : 'FAIL'} `
      + `${checks.length - failed.length}/${checks.length} gates, ${corrections.length} correction(s)`,
    );
  }
}

for (const warning of warnings) {
  console.log(`[mh-theme] WARN ${warning}`);
}
for (const failure of failures) {
  console.error(`[mh-theme] ERROR ${failure}`);
}

if (files.length === 0) {
  failures.push(`no preset JSON files found in ${presetsDirectory}`);
  console.error(`[mh-theme] ERROR no preset JSON files found in ${presetsDirectory}`);
}

const passed = failures.length === 0 && files.length > 0;
console.log(
  `[mh-theme] ${validPresets}/${files.length} valid presets, ${contrastChecksRun} contrast checks: `
  + `${passed ? 'PASS' : 'FAIL'}`,
);
if (!passed) process.exitCode = 1;
