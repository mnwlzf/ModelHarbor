#!/usr/bin/env node
// MH-SPEC-14 FR-PAL-011: gate the one built-in theme (light + dark) against
// the contrast rules in FR-PAL-003. Reads web/src/theme/presets/harbor.json and
// imports the TypeScript core directly (Node 24 strips types). Exit code 1 when
// the theme data is schema-invalid or a gate fails.
//
// Run from web/:  npm run theme:check

import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import {
  CORRECTION_WARN_THRESHOLD,
  contrastChecks,
  deriveThemeWithDiagnostics,
  validatePreset,
} from '../src/theme/theme-core.ts';

const scriptDirectory = path.dirname(fileURLToPath(import.meta.url));
const themeFile = path.resolve(scriptDirectory, '../src/theme/presets/harbor.json');
const MODES = ['light', 'dark'];

const failures = [];
const warnings = [];
let contrastChecksRun = 0;

let theme;
try {
  theme = JSON.parse(readFileSync(themeFile, 'utf8'));
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  console.error(`[mh-theme] ERROR harbor.json: invalid JSON: ${message}`);
  process.exit(1);
}

const schemaErrors = validatePreset(theme);
if (schemaErrors.length > 0) {
  for (const error of schemaErrors) console.error(`[mh-theme] ERROR harbor.json: ${error}`);
  console.error('[mh-theme] 0/1 valid themes, 0 contrast checks: FAIL');
  process.exit(1);
}

for (const mode of MODES) {
  const checks = contrastChecks(theme, mode);
  const failed = checks.filter((check) => !check.passed);
  const { corrections } = deriveThemeWithDiagnostics(theme, mode);
  contrastChecksRun += checks.length;

  for (const check of failed) {
    failures.push(`${theme.id} ${mode} ${check.pair}: ${check.ratio.toFixed(3)} < ${check.minimum}`);
  }
  for (const correction of corrections) {
    if (correction.lightnessDelta > CORRECTION_WARN_THRESHOLD) {
      warnings.push(
        `${theme.id} ${mode} ${correction.token}: lightness moved ${correction.lightnessDelta.toFixed(3)} `
        + `(${correction.ratioBefore.toFixed(2)} -> ${correction.ratioAfter.toFixed(2)}, minimum ${correction.minimum})`,
      );
    }
  }

  console.log(
    `[mh-theme] ${String(theme.id).padEnd(12)} ${mode.padEnd(5)} `
    + `${failed.length === 0 ? 'PASS' : 'FAIL'} `
    + `${checks.length - failed.length}/${checks.length} gates, ${corrections.length} correction(s)`,
  );
}

for (const warning of warnings) {
  console.log(`[mh-theme] WARN ${warning}`);
}
for (const failure of failures) {
  console.error(`[mh-theme] ERROR ${failure}`);
}

const passed = failures.length === 0;
console.log(
  `[mh-theme] 1/1 valid themes, ${contrastChecksRun} contrast checks: `
  + `${passed ? 'PASS' : 'FAIL'}`,
);
if (!passed) process.exitCode = 1;
