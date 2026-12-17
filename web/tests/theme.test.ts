// MH-SPEC-14 theme-core contract tests. No DOM, no React, no build step:
// run with `node --test tests/theme.test.ts`.
//
// FR-PAL-002 token completeness, FR-PAL-003 contrast gates/correction,
// FR-PAL-004 dark derivation, FR-PAL-006/007 preset schema validation.

import test from 'node:test';
import assert from 'node:assert/strict';
import {
  CONTRAST_GATES,
  DARK_OVERRIDE_KEYS,
  SOURCE_COLOR_KEYS,
  THEME_CSS_VARIABLES,
  THEME_SCHEMA_VERSION,
  THEME_TOKEN_KEYS,
  TOKEN_CSS_VARIABLES,
  contrastChecks,
  contrastRatio,
  deriveTheme,
  deriveThemeWithDiagnostics,
  parsePresetJson,
  readableTextOn,
  relativeLuminance,
  toCssVariables,
  validatePreset,
} from '../src/theme/theme-core.ts';
import { DEFAULT_PRESET_ID, PRESET_IDS, presets } from '../src/theme/presets.ts';
import type { ThemeMode, ThemePreset } from '../src/theme/theme-core.ts';

const MODES: readonly ThemeMode[] = ['light', 'dark'];
const HEX = /^#[0-9a-f]{6}$/;
const SOURCE_HEX = /^#[0-9a-fA-F]{6}$/;
const PX = /^\d+(?:\.\d+)?px$/;
const ALLOWED_DARK_KEYS: readonly string[] = DARK_OVERRIDE_KEYS;

function allTokenSets(): { preset: ThemePreset; mode: ThemeMode; tokens: ReturnType<typeof deriveTheme> }[] {
  return presets.flatMap((preset) =>
    MODES.map((mode) => ({ preset, mode, tokens: deriveTheme(preset, mode) })),
  );
}

test('deriveTheme returns exactly the fixed semantic token set', () => {
  assert.equal(THEME_TOKEN_KEYS.length, 30);
  for (const { preset, mode, tokens } of allTokenSets()) {
    assert.deepEqual(
      Object.keys(tokens),
      [...THEME_TOKEN_KEYS],
      `${preset.id} ${mode}: token keys must be complete and in a stable order`,
    );
    for (const key of THEME_TOKEN_KEYS) {
      const value = tokens[key];
      if (key.startsWith('radius')) {
        assert.match(value, PX, `${preset.id} ${mode} ${key} must be a px string`);
      } else {
        assert.match(value, HEX, `${preset.id} ${mode} ${key} must be #rrggbb`);
      }
    }
  }
});

test('toCssVariables exports the semantic --mh-* names in token order', () => {
  const tokens = deriveTheme(presets[0], 'light');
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

test('the library has ten valid built-in character presets in MH-SPEC-14 section 5 order', () => {
  assert.equal(presets.length, 10);
  assert.deepEqual(PRESET_IDS, [
    'furina',
    'zhongli',
    'raiden',
    'nahida',
    'mavuika',
    'arlecchino',
    'venti',
    'ayaka',
    'neuvillette',
    'wriothesley',
  ]);
  assert.equal(DEFAULT_PRESET_ID, 'furina');

  for (const preset of presets) {
    assert.deepEqual(validatePreset(preset), [], `${preset.id} must be schema-valid`);
    assert.equal(preset.schemaVersion, THEME_SCHEMA_VERSION);
    assert.match(preset.name, /^theme\.[a-z]+$/);
    assert.equal(preset.name, `theme.${preset.id}`);
    for (const key of SOURCE_COLOR_KEYS) {
      assert.match(preset.source[key], SOURCE_HEX, `${preset.id} source.${key}`);
    }
    for (const key of Object.keys(preset.dark ?? {})) {
      assert.ok(ALLOWED_DARK_KEYS.includes(key), `${preset.id} dark override key ${key} is not allowed`);
    }
  }
});

test('all built-in presets pass every contrast gate in light and dark mode', () => {
  let gateCount = 0;
  for (const preset of presets) {
    for (const mode of MODES) {
      const results = contrastChecks(preset, mode);
      assert.deepEqual(
        results.map((result) => result.pair),
        CONTRAST_GATES.map((gate) => gate.pair),
        `${preset.id} ${mode}: gate order must be stable`,
      );
      const tokens = deriveTheme(preset, mode);
      for (const gate of CONTRAST_GATES) {
        const result = results.find((candidate) => candidate.pair === gate.pair);
        assert.ok(result, `missing gate ${gate.pair}`);
        const expected = contrastRatio(tokens[gate.foreground], tokens[gate.background]);
        assert.equal(result.ratio, expected);
        assert.equal(result.minimum, gate.minimum);
        assert.equal(result.passed, result.ratio >= result.minimum);
        assert.ok(
          result.passed,
          `${preset.id} ${mode} ${result.pair}: ${result.ratio.toFixed(3)} < ${result.minimum}`,
        );
        gateCount += 1;
      }
    }
  }
  assert.equal(gateCount, presets.length * MODES.length * CONTRAST_GATES.length);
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
  const lightStatuses = new Set<string>();
  const darkStatuses = new Set<string>();
  for (const preset of presets) {
    const light = deriveTheme(preset, 'light');
    const dark = deriveTheme(preset, 'dark');
    lightStatuses.add([light.statusSuccess, light.statusWarning, light.statusError, light.statusInfo].join(','));
    darkStatuses.add([dark.statusSuccess, dark.statusWarning, dark.statusError, dark.statusInfo].join(','));

    assert.ok(relativeLuminance(dark.bgPage) < 0.1, `${preset.id}: dark page must be dark`);
    assert.ok(relativeLuminance(dark.bgPage) > 0, `${preset.id}: dark page must not be pure black`);
    assert.ok(
      relativeLuminance(dark.bgContainer) > relativeLuminance(dark.bgPage),
      `${preset.id}: surface lifts one step above page`,
    );
    assert.ok(
      relativeLuminance(dark.bgElevated) > relativeLuminance(dark.bgContainer),
      `${preset.id}: elevated lifts above container`,
    );
    assert.ok(relativeLuminance(dark.text) > 0.6, `${preset.id}: dark text must be near-white`);
    assert.ok(relativeLuminance(dark.text) > relativeLuminance(light.text));
    assert.notEqual(dark.bgPage, light.bgPage);
    assert.notEqual(dark.text, light.text);
    // DEC-011: built-in presets pin the dark sidebar explicitly; presets without
    // an override fall back to the algorithmic dark base.
    assert.equal(dark.sidebarBg, (preset.dark?.sidebar ?? preset.source.sidebar).toLowerCase());
    assert.ok(contrastRatio(dark.brand, dark.bgPage) >= 3);
    assert.ok(
      relativeLuminance(dark.statusError) > relativeLuminance(light.statusError),
      `${preset.id}: status colors brighten in dark mode`,
    );
  }
  assert.equal(lightStatuses.size, 1, 'status tokens are shared by every preset');
  assert.equal(darkStatuses.size, 1, 'dark status tokens are shared by every preset');
});

test('dark overrides apply to primary/page/sidebar and only those keys', () => {
  const base = presets[0];
  const preset: ThemePreset = {
    ...base,
    dark: {
      primary: '#66BFA6',
      page: '#0E1A17',
      sidebar: '#0A1210',
    },
  };
  assert.deepEqual(validatePreset(preset), []);

  const tokens = deriveTheme(preset, 'dark');
  assert.equal(tokens.brand, '#66bfa6');
  assert.equal(tokens.bgPage, '#0e1a17');
  assert.equal(tokens.sidebarBg, '#0a1210');

  const withDisallowed: ThemePreset = {
    ...base,
    dark: { ...base.dark, text: '#FFFFFF', surface: '#000000' },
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
  const base = presets[0];
  const preset: ThemePreset = {
    ...base,
    dark: undefined,
    source: { ...base.source, sidebar: '#F0F0F0' },
  };
  assert.deepEqual(validatePreset(preset), []);
  const dark = deriveTheme(preset, 'dark');
  assert.ok(relativeLuminance(dark.sidebarBg) < 0.05);
  assert.ok(relativeLuminance(dark.bgPage) < 0.1);
  assert.ok(contrastChecks(preset, 'dark').every((check) => check.passed));
});

test('low-contrast source colors are corrected instead of rejected', () => {
  const preset: ThemePreset = {
    schemaVersion: 1,
    id: 'low-contrast',
    name: 'theme.lowContrast',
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
  assert.deepEqual(validatePreset(preset), []);

  const derivation = deriveThemeWithDiagnostics(preset, 'light');
  const { tokens, corrections } = derivation;
  assert.ok(corrections.length > 0, 'corrections must be recorded');
  assert.ok(contrastRatio(tokens.text, tokens.bgPage) >= 4.5);
  assert.ok(contrastRatio(tokens.border, tokens.bgContainer) >= 1.5);
  assert.ok(contrastRatio(tokens.brand, tokens.bgPage) >= 3);
  assert.ok(contrastRatio(tokens.brandContrast, tokens.brand) >= 4.5);
  assert.ok(contrastRatio(tokens.sidebarText, tokens.sidebarBg) >= 4.5);
  assert.ok(contrastChecks(preset, 'light').every((check) => check.passed));
  assert.deepEqual(deriveThemeWithDiagnostics(preset, 'light'), derivation);
});

test('brand hover/active are deterministic mixes of the corrected brand', () => {
  for (const mode of MODES) {
    const tokens = deriveTheme(presets[0], mode);
    assert.ok(relativeLuminance(tokens.brandHover) > relativeLuminance(tokens.brand));
    assert.ok(relativeLuminance(tokens.brandActive) < relativeLuminance(tokens.brand));
    assert.deepEqual(deriveTheme(presets[0], mode), tokens);
  }
});

test('status foregrounds stay readable for both component-library adapters', () => {
  for (const { preset, mode, tokens } of allTokenSets()) {
    for (const status of [tokens.statusSuccess, tokens.statusWarning, tokens.statusError]) {
      assert.ok(
        contrastRatio(readableTextOn(status), status) >= 4.5,
        `${preset.id} ${mode}: status foreground must remain readable`,
      );
    }
  }
});

test('radius tokens follow the preset radius and are CSS-ready px strings', () => {
  const preset: ThemePreset = { ...presets[0], radius: 6 };
  const tokens = deriveTheme(preset, 'light');
  assert.equal(tokens.radiusSm, '3px');
  assert.equal(tokens.radius, '6px');
  assert.equal(tokens.radiusLg, '9px');
  const boundary = deriveTheme({ ...presets[0], radius: 16 }, 'light');
  assert.equal(boundary.radius, '16px');
});

test('validatePreset reports every broken field with its path', () => {
  const errors = validatePreset({
    schemaVersion: 99,
    id: '',
    name: '',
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
    'schemaVersion:',
    'id:',
    'name:',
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

test('schemaVersion is optional and unsupported versions are itemized', () => {
  const { schemaVersion: _schemaVersion, ...withoutVersion } = presets[0];
  assert.deepEqual(validatePreset(withoutVersion), []);
  assert.ok(
    validatePreset({ ...presets[0], schemaVersion: 2 }).some((error) => error.startsWith('schemaVersion:')),
  );
  assert.ok(
    validatePreset({ ...presets[0], schemaVersion: '1' }).some((error) => error.startsWith('schemaVersion:')),
  );
});

test('validatePreset handles shape errors and radius boundaries', () => {
  assert.deepEqual(validatePreset(null), ['preset: expected an object']);
  assert.deepEqual(validatePreset([]), ['preset: expected an object']);
  assert.ok(validatePreset({ ...presets[0], source: undefined }).some((error) => error.startsWith('source:')));
  assert.ok(validatePreset({ ...presets[0], dark: '#000000' }).some((error) => error.startsWith('dark:')));
  assert.deepEqual(validatePreset({ ...presets[0], radius: 2 }), []);
  assert.deepEqual(validatePreset({ ...presets[0], radius: 16 }), []);
  assert.ok(validatePreset({ ...presets[0], radius: 1 }).some((error) => error.startsWith('radius:')));
  assert.ok(validatePreset({ ...presets[0], radius: 17 }).some((error) => error.startsWith('radius:')));
});

test('local JSON import validation is itemized and never silently defaults', () => {
  const ok = parsePresetJson(JSON.stringify(presets[0]));
  assert.deepEqual(ok.errors, []);
  assert.equal(ok.preset?.id, 'furina');

  const malformed = parsePresetJson('{not json');
  assert.equal(malformed.preset, null);
  assert.ok(malformed.errors[0].startsWith('json:'));

  const missingBorder = parsePresetJson(JSON.stringify({
    ...presets[0],
    source: { ...presets[0].source, border: undefined },
  }));
  assert.equal(missingBorder.preset, null);
  assert.ok(missingBorder.errors.some((error) => error.startsWith('source.border:')));
});
