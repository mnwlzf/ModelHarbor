// MH-SPEC-14 theme-core contract tests. No DOM, no React, no build step:
// run with `node --test tests/theme.test.ts`.
//
// FR-PAL-002 token completeness, FR-PAL-003 contrast gates/correction,
// FR-PAL-004 dark derivation, FR-PAL-011 the built-in theme data gate.
// DEC-015: one built-in theme (`harbor`) x light/dark, no preset library.

import test from 'node:test';
import assert from 'node:assert/strict';
import {
  CONTRAST_GATES,
  DARK_OVERRIDE_KEYS,
  SOURCE_COLOR_KEYS,
  THEME_CSS_VARIABLES,
  THEME_TOKEN_KEYS,
  TOKEN_CSS_VARIABLES,
  contrastChecks,
  contrastRatio,
  deriveTheme,
  deriveThemeWithDiagnostics,
  readableTextOn,
  relativeLuminance,
  toCssVariables,
  validatePreset,
} from '../src/theme/theme-core.ts';
import { BUILT_IN_THEME, BUILT_IN_THEME_ID } from '../src/theme/presets.ts';
import type { ThemeMode, ThemePreset } from '../src/theme/theme-core.ts';

const MODES: readonly ThemeMode[] = ['light', 'dark'];
const HEX = /^#[0-9a-f]{6}$/;
const SOURCE_HEX = /^#[0-9a-fA-F]{6}$/;
const PX = /^\d+(?:\.\d+)?px$/;
const ALLOWED_DARK_KEYS: readonly string[] = DARK_OVERRIDE_KEYS;

function allTokenSets(): { mode: ThemeMode; tokens: ReturnType<typeof deriveTheme> }[] {
  return MODES.map((mode) => ({ mode, tokens: deriveTheme(BUILT_IN_THEME, mode) }));
}

test('deriveTheme returns exactly the fixed semantic token set', () => {
  assert.equal(THEME_TOKEN_KEYS.length, 30);
  for (const { mode, tokens } of allTokenSets()) {
    assert.deepEqual(
      Object.keys(tokens),
      [...THEME_TOKEN_KEYS],
      `${mode}: token keys must be complete and in a stable order`,
    );
    for (const key of THEME_TOKEN_KEYS) {
      const value = tokens[key];
      if (key.startsWith('radius')) {
        assert.match(value, PX, `${mode} ${key} must be a px string`);
      } else {
        assert.match(value, HEX, `${mode} ${key} must be #rrggbb`);
      }
    }
  }
});

test('toCssVariables exports the semantic --mh-* names in token order', () => {
  const tokens = deriveTheme(BUILT_IN_THEME, 'light');
  const variables = toCssVariables(tokens);
  assert.deepEqual(Object.keys(variables), [...THEME_CSS_VARIABLES]);
  assert.equal(THEME_CSS_VARIABLES.length, THEME_TOKEN_KEYS.length);
  const names = new Set<string>();
  for (const key of THEME_TOKEN_KEYS) {
    const name = TOKEN_CSS_VARIABLES[key];
    assert.match(name, /^--mh-[a-z0-9-]+$/);
    assert.equal(variables[name], tokens[key], `${key} must map to ${name}`);
    names.add(name);
  }
  assert.equal(names.size, THEME_TOKEN_KEYS.length);
  assert.equal(variables['--mh-bg-page'], tokens.bgPage);
  assert.equal(variables['--mh-chart-1'], tokens.chart1);
  assert.equal(variables['--mh-radius-sm'], tokens.radiusSm);
});

test('the console ships exactly one built-in theme with the MH-SPEC-14 section 5 source colors', () => {
  assert.equal(BUILT_IN_THEME_ID, 'harbor');
  assert.deepEqual(validatePreset(BUILT_IN_THEME), [], 'the built-in theme must be schema-valid');
  assert.deepEqual(BUILT_IN_THEME.source, {
    primary: '#2B62C4',
    sidebar: '#FAFBFD',
    page: '#F2F5FA',
    surface: '#FFFFFF',
    text: '#101E33',
    border: '#D5DFEC',
  });
  assert.equal(BUILT_IN_THEME.radius, 10);
  assert.deepEqual(BUILT_IN_THEME.dark, {
    primary: '#74ACE8',
    page: '#0B121C',
    sidebar: '#0D1520',
  });
  for (const key of SOURCE_COLOR_KEYS) {
    assert.match(BUILT_IN_THEME.source[key], SOURCE_HEX, `source.${key}`);
  }
  for (const key of Object.keys(BUILT_IN_THEME.dark ?? {})) {
    assert.ok(ALLOWED_DARK_KEYS.includes(key), `dark override key ${key} is not allowed`);
  }
  // DEC-015: no preset list, no name key, no schema version for import/export.
  assert.equal('name' in BUILT_IN_THEME, false);
  assert.equal('schemaVersion' in BUILT_IN_THEME, false);
});

test('the built-in theme passes every contrast gate in light and dark mode', () => {
  let gateCount = 0;
  for (const mode of MODES) {
    const results = contrastChecks(BUILT_IN_THEME, mode);
    assert.deepEqual(
      results.map((result) => result.pair),
      CONTRAST_GATES.map((gate) => gate.pair),
      `${mode}: gate order must be stable`,
    );
    const tokens = deriveTheme(BUILT_IN_THEME, mode);
    for (const gate of CONTRAST_GATES) {
      const result = results.find((candidate) => candidate.pair === gate.pair);
      assert.ok(result, `missing gate ${gate.pair}`);
      const expected = contrastRatio(tokens[gate.foreground], tokens[gate.background]);
      assert.equal(result.ratio, expected);
      assert.equal(result.minimum, gate.minimum);
      assert.equal(result.passed, result.ratio >= result.minimum);
      assert.ok(
        result.passed,
        `${mode} ${result.pair}: ${result.ratio.toFixed(3)} < ${result.minimum}`,
      );
      gateCount += 1;
    }
  }
  assert.equal(gateCount, MODES.length * CONTRAST_GATES.length);
});

test('WCAG contrast math matches known reference values', () => {
  assert.ok(Math.abs(contrastRatio('#000000', '#ffffff') - 21) < 1e-9);
  assert.ok(Math.abs(contrastRatio('#ffffff', '#000000') - 21) < 1e-9);
  assert.equal(contrastRatio('#123456', '#123456'), 1);
  assert.ok(Math.abs(relativeLuminance('#ffffff') - 1) < 1e-9);
  assert.ok(relativeLuminance('#000000') < 1e-9);
  assert.ok(contrastRatio('#767676', '#ffffff') >= 4.5);
  assert.ok(contrastRatio('#777777', '#ffffff') < 4.5);
});

test('dark derivation produces a dark page, lifted containers and light text', () => {
  const light = deriveTheme(BUILT_IN_THEME, 'light');
  const dark = deriveTheme(BUILT_IN_THEME, 'dark');

  assert.ok(relativeLuminance(dark.bgPage) < 0.1, 'dark page must be dark');
  assert.ok(relativeLuminance(dark.bgPage) > 0, 'dark page must not be pure black');
  assert.ok(relativeLuminance(dark.bgContainer) > relativeLuminance(dark.bgPage));
  assert.ok(relativeLuminance(dark.bgElevated) > relativeLuminance(dark.bgContainer));
  assert.ok(relativeLuminance(dark.text) > 0.6, 'dark text must be near-white');
  assert.ok(relativeLuminance(dark.text) > relativeLuminance(light.text));
  assert.notEqual(dark.bgPage, light.bgPage);
  assert.notEqual(dark.text, light.text);
  // DEC-011 / FR-PAL-004: the built-in theme pins the dark sidebar explicitly.
  assert.equal(dark.sidebarBg, BUILT_IN_THEME.dark?.sidebar?.toLowerCase());
  assert.ok(contrastRatio(dark.brand, dark.bgPage) >= 3);
  for (const status of ['statusSuccess', 'statusWarning', 'statusError', 'statusInfo'] as const) {
    assert.ok(
      relativeLuminance(dark[status]) > relativeLuminance(light[status]),
      `${status} must brighten in dark mode`,
    );
  }
});

test('dark overrides apply to primary/page/sidebar and only those keys', () => {
  const theme: ThemePreset = {
    ...BUILT_IN_THEME,
    dark: {
      primary: '#66BFA6',
      page: '#0E1A17',
      sidebar: '#0A1210',
    },
  };
  assert.deepEqual(validatePreset(theme), []);

  const tokens = deriveTheme(theme, 'dark');
  assert.equal(tokens.brand, '#66bfa6');
  assert.equal(tokens.bgPage, '#0e1a17');
  assert.equal(tokens.sidebarBg, '#0a1210');

  const withDisallowed = {
    ...BUILT_IN_THEME,
    dark: { ...BUILT_IN_THEME.dark, text: '#FFFFFF', surface: '#000000' },
  };
  const errors = validatePreset(withDisallowed);
  assert.ok(errors.some((error) => error.startsWith('dark.text:')));
  assert.ok(errors.some((error) => error.startsWith('dark.surface:')));

  // Unsupported dark keys are ignored by derivation; only the allowed three are read.
  const ignored = deriveTheme(withDisallowed, 'dark');
  assert.notEqual(ignored.text, '#ffffff');
  assert.notEqual(ignored.bgContainer, '#000000');
});

test('dark generation turns an algorithmic light sidebar into a dark base', () => {
  const theme: ThemePreset = {
    ...BUILT_IN_THEME,
    dark: undefined,
    source: { ...BUILT_IN_THEME.source, sidebar: '#F0F0F0' },
  };
  assert.deepEqual(validatePreset(theme), []);
  const dark = deriveTheme(theme, 'dark');
  assert.ok(relativeLuminance(dark.sidebarBg) < 0.05);
  assert.ok(relativeLuminance(dark.bgPage) < 0.1);
  assert.ok(contrastChecks(theme, 'dark').every((check) => check.passed));
});

test('low-contrast source colors are corrected instead of rejected', () => {
  const theme: ThemePreset = {
    id: 'low-contrast',
    source: {
      primary: '#F0F0F0',
      sidebar: '#FFFFFF',
      page: '#FFFFFF',
      surface: '#FFFFFF',
      text: '#EEEEEE',
      border: '#F5F5F5',
    },
    radius: 8,
  };
  assert.deepEqual(validatePreset(theme), []);

  const derivation = deriveThemeWithDiagnostics(theme, 'light');
  const { tokens, corrections } = derivation;
  assert.ok(corrections.length > 0, 'corrections must be recorded');
  assert.ok(contrastRatio(tokens.text, tokens.bgPage) >= 4.5);
  assert.ok(contrastRatio(tokens.border, tokens.bgContainer) >= 1.5);
  assert.ok(contrastRatio(tokens.brand, tokens.bgPage) >= 3);
  assert.ok(contrastRatio(tokens.brandContrast, tokens.brand) >= 4.5);
  assert.ok(contrastRatio(tokens.sidebarText, tokens.sidebarBg) >= 4.5);
  assert.ok(contrastChecks(theme, 'light').every((check) => check.passed));
  assert.deepEqual(deriveThemeWithDiagnostics(theme, 'light'), derivation);
});

test('the built-in theme keeps its designed source colors wherever no gate forces a correction', () => {
  const light = deriveTheme(BUILT_IN_THEME, 'light');
  const dark = deriveTheme(BUILT_IN_THEME, 'dark');
  assert.equal(light.brand, '#2b62c4');
  assert.equal(light.bgPage, '#f2f5fa');
  assert.equal(light.bgContainer, '#ffffff');
  assert.equal(light.text, '#101e33');
  assert.equal(light.sidebarBg, '#fafbfd');
  assert.equal(dark.brand, '#74ace8');
  assert.equal(dark.bgPage, '#0b121c');
  assert.equal(dark.sidebarBg, '#0d1520');
  // FR-PAL-003: the designed border misses the 1.5:1 container gate and is
  // corrected in lightness only; the gate is never relaxed.
  const lightCorrections = deriveThemeWithDiagnostics(BUILT_IN_THEME, 'light').corrections;
  for (const correction of lightCorrections) {
    assert.ok(correction.lightnessDelta <= 0.2, `${correction.token} moved too far`);
  }
});

test('brand hover/active are deterministic mixes of the corrected brand', () => {
  for (const mode of MODES) {
    const tokens = deriveTheme(BUILT_IN_THEME, mode);
    assert.ok(relativeLuminance(tokens.brandHover) > relativeLuminance(tokens.brand));
    assert.ok(relativeLuminance(tokens.brandActive) < relativeLuminance(tokens.brand));
    assert.deepEqual(deriveTheme(BUILT_IN_THEME, mode), tokens);
  }
});

test('status foregrounds stay readable for both component-library adapters', () => {
  for (const { mode, tokens } of allTokenSets()) {
    for (const status of [tokens.statusSuccess, tokens.statusWarning, tokens.statusError]) {
      assert.ok(
        contrastRatio(readableTextOn(status), status) >= 4.5,
        `${mode}: status foreground must remain readable`,
      );
    }
  }
});

test('radius tokens follow the theme radius and are CSS-ready px strings', () => {
  const tokens = deriveTheme({ ...BUILT_IN_THEME, radius: 6 }, 'light');
  assert.equal(tokens.radiusSm, '3px');
  assert.equal(tokens.radius, '6px');
  assert.equal(tokens.radiusLg, '9px');
  const boundary = deriveTheme({ ...BUILT_IN_THEME, radius: 16 }, 'light');
  assert.equal(boundary.radius, '16px');
});

test('validatePreset reports every broken field with its path', () => {
  const errors = validatePreset({
    id: '',
    source: {
      primary: 'red',
      sidebar: '#123',
      text: '#111111',
      accent: '#FFFFFF',
    },
    radius: 17,
    dark: {
      primary: 'not-a-color',
      page: '#111111',
      sidebar: '#000000',
      surface: '#FFFFFF',
    },
  });
  const expectedPaths = [
    'id:',
    'source.primary:',
    'source.sidebar:',
    'source.page:',
    'source.surface:',
    'source.border:',
    'source.accent:',
    'radius:',
    'dark.primary:',
    'dark.surface:',
  ];
  for (const path of expectedPaths) {
    assert.ok(
      errors.some((error) => error.startsWith(path)),
      `expected an itemized error for ${path}, got: ${errors.join(' | ')}`,
    );
  }
  assert.ok(!errors.some((error) => error.startsWith('source.text:')));
  assert.ok(!errors.some((error) => error.startsWith('dark.page:')));
  assert.ok(!errors.some((error) => error.startsWith('dark.sidebar:')));
});

test('validatePreset handles shape errors and radius boundaries', () => {
  assert.deepEqual(validatePreset(null), ['preset: expected an object']);
  assert.deepEqual(validatePreset([]), ['preset: expected an object']);
  assert.ok(validatePreset({ ...BUILT_IN_THEME, source: undefined }).some((error) => error.startsWith('source:')));
  assert.ok(validatePreset({ ...BUILT_IN_THEME, dark: '#000000' }).some((error) => error.startsWith('dark:')));
  assert.deepEqual(validatePreset({ ...BUILT_IN_THEME, radius: 2 }), []);
  assert.deepEqual(validatePreset({ ...BUILT_IN_THEME, radius: 16 }), []);
  assert.ok(validatePreset({ ...BUILT_IN_THEME, radius: 1 }).some((error) => error.startsWith('radius:')));
  assert.ok(validatePreset({ ...BUILT_IN_THEME, radius: 17 }).some((error) => error.startsWith('radius:')));
});
