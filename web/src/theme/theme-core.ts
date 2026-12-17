// MH-SPEC-14 theme core: pure color math, semantic token derivation and validation.
//
// FR-PAL-001: one preset is six source colors plus a radius.
// FR-PAL-002: deriveTheme(preset, mode) is pure and side-effect free; it returns one token set.
// FR-PAL-003: every required contrast pair is corrected by moving lightness, never hue.
// FR-PAL-004: dark mode is generated from the source colors (presets may override primary/page/sidebar).
// FR-PAL-007: imported local JSON is validated with itemized errors.
//
// No React, no DOM, no component library and no runtime dependencies live here.

export type ThemeMode = 'light' | 'dark';

export const THEME_MODES: readonly ThemeMode[] = ['light', 'dark'];

/** FR-PAL-001: the six source colors. Only theme-core and the presets may read these. */
export interface ThemeSource {
  primary: string;
  sidebar: string;
  page: string;
  surface: string;
  text: string;
  border: string;
}

/**
 * FR-PAL-006: one preset file. `dark` may only carry primary/page/sidebar;
 * validation enforces that rule while deriveTheme ignores any other key.
 */
export interface ThemePreset {
  schemaVersion?: number;
  id: string;
  name: string;
  source: ThemeSource;
  radius: number;
  dark?: Partial<ThemeSource>;
}

export const SOURCE_COLOR_KEYS = ['primary', 'sidebar', 'page', 'surface', 'text', 'border'] as const;
export type SourceColorKey = (typeof SOURCE_COLOR_KEYS)[number];

export const DARK_OVERRIDE_KEYS = ['primary', 'page', 'sidebar'] as const;
export type DarkOverrideKey = (typeof DARK_OVERRIDE_KEYS)[number];

/** FR-PAL-007: exported presets are tagged with this schema version. */
export const THEME_SCHEMA_VERSION = 1;
export const SUPPORTED_SCHEMA_VERSIONS: readonly number[] = [THEME_SCHEMA_VERSION];

export const RADIUS_MIN = 2;
export const RADIUS_MAX = 16;
export const RADIUS_DEFAULT = 8;

/** FR-PAL-002: fixed semantic token names. CSS variables are the `--mh-*` kebab-case form. */
export const THEME_TOKEN_KEYS = [
  'brand',
  'brandHover',
  'brandActive',
  'brandContrast',
  'bgPage',
  'bgContainer',
  'bgElevated',
  'bgSunken',
  'text',
  'textSecondary',
  'textTertiary',
  'textDisabled',
  'border',
  'borderSubtle',
  'borderStrong',
  'sidebarBg',
  'sidebarText',
  'sidebarActiveBg',
  'statusSuccess',
  'statusWarning',
  'statusError',
  'statusInfo',
  'chart1',
  'chart2',
  'chart3',
  'chart4',
  'chart5',
  'radiusSm',
  'radius',
  'radiusLg',
] as const;

export type ThemeTokenKey = (typeof THEME_TOKEN_KEYS)[number];
export type ThemeTokens = { [Key in ThemeTokenKey]: string };

/** Explicit camelCase -> `--mh-*` mapping; order follows THEME_TOKEN_KEYS. */
export const TOKEN_CSS_VARIABLES: Readonly<Record<ThemeTokenKey, string>> = {
  brand: '--mh-brand',
  brandHover: '--mh-brand-hover',
  brandActive: '--mh-brand-active',
  brandContrast: '--mh-brand-contrast',
  bgPage: '--mh-bg-page',
  bgContainer: '--mh-bg-container',
  bgElevated: '--mh-bg-elevated',
  bgSunken: '--mh-bg-sunken',
  text: '--mh-text',
  textSecondary: '--mh-text-secondary',
  textTertiary: '--mh-text-tertiary',
  textDisabled: '--mh-text-disabled',
  border: '--mh-border',
  borderSubtle: '--mh-border-subtle',
  borderStrong: '--mh-border-strong',
  sidebarBg: '--mh-sidebar-bg',
  sidebarText: '--mh-sidebar-text',
  sidebarActiveBg: '--mh-sidebar-active-bg',
  statusSuccess: '--mh-status-success',
  statusWarning: '--mh-status-warning',
  statusError: '--mh-status-error',
  statusInfo: '--mh-status-info',
  chart1: '--mh-chart-1',
  chart2: '--mh-chart-2',
  chart3: '--mh-chart-3',
  chart4: '--mh-chart-4',
  chart5: '--mh-chart-5',
  radiusSm: '--mh-radius-sm',
  radius: '--mh-radius',
  radiusLg: '--mh-radius-lg',
};

export const THEME_CSS_VARIABLES: readonly string[] = THEME_TOKEN_KEYS.map(
  (key) => TOKEN_CSS_VARIABLES[key],
);

/** FR-PAL-003: corrections larger than this lightness delta are worth logging. */
export const CORRECTION_WARN_THRESHOLD = 0.2;

/**
 * FR-PAL-003 contrast gates (MH-SPEC-14 section 3). The focus ring is the
 * brand color because the semantic token set has no separate focus token;
 * the required focus gate uses the page background. Derivation also keeps
 * the brand visible on containers when correcting it.
 */
export interface ContrastGateDefinition {
  readonly pair: string;
  readonly foreground: ThemeTokenKey;
  readonly background: ThemeTokenKey;
  readonly minimum: number;
}

export const CONTRAST_GATES: readonly ContrastGateDefinition[] = [
  { pair: 'text/bg-page', foreground: 'text', background: 'bgPage', minimum: 4.5 },
  { pair: 'text-secondary/bg-page', foreground: 'textSecondary', background: 'bgPage', minimum: 4.5 },
  { pair: 'text-tertiary/bg-page', foreground: 'textTertiary', background: 'bgPage', minimum: 3 },
  { pair: 'brand-contrast/brand', foreground: 'brandContrast', background: 'brand', minimum: 4.5 },
  { pair: 'sidebar-text/sidebar-bg', foreground: 'sidebarText', background: 'sidebarBg', minimum: 4.5 },
  { pair: 'border/bg-container', foreground: 'border', background: 'bgContainer', minimum: 1.5 },
  { pair: 'focus-ring/bg-page', foreground: 'brand', background: 'bgPage', minimum: 3 },
];

export interface ContrastCheck {
  pair: string;
  ratio: number;
  minimum: number;
  passed: boolean;
}

export interface ThemeCorrection {
  token: ThemeTokenKey;
  from: string;
  to: string;
  minimum: number;
  ratioBefore: number;
  ratioAfter: number;
  lightnessDelta: number;
}

export interface ThemeDerivation {
  tokens: ThemeTokens;
  corrections: ThemeCorrection[];
}

/** FR-PAL-007: result of validating one local JSON import. */
export interface ThemeImportResult {
  preset: ThemePreset | null;
  errors: string[];
}

// ---------------------------------------------------------------------------
// Color math
// ---------------------------------------------------------------------------

type Rgb = [number, number, number];
type Hsl = [number, number, number];

const HEX_COLOR = /^#[0-9a-f]{6}$/i;
const WHITE = '#ffffff';
const BLACK = '#000000';

export function isHexColor(value: unknown): value is string {
  return typeof value === 'string' && HEX_COLOR.test(value);
}

export function parseHexColor(value: string): Rgb | null {
  if (!HEX_COLOR.test(value)) return null;
  const numeric = Number.parseInt(value.slice(1), 16);
  return [(numeric >> 16) & 255, (numeric >> 8) & 255, numeric & 255];
}

export function toHexColor(rgb: readonly [number, number, number]): string {
  const channel = (value: number) => {
    const bounded = Math.min(255, Math.max(0, Math.round(value)));
    return bounded.toString(16).padStart(2, '0');
  };
  return `#${channel(rgb[0])}${channel(rgb[1])}${channel(rgb[2])}`;
}

function requireRgb(hex: string): Rgb {
  const rgb = parseHexColor(hex);
  if (!rgb) throw new TypeError(`theme-core: expected a #rrggbb color, received ${JSON.stringify(hex)}`);
  return rgb;
}

function clamp(value: number, min = 0, max = 1): number {
  return Math.min(max, Math.max(min, value));
}

function mixColors(from: string, to: string, amount: number): string {
  const a = requireRgb(from);
  const b = requireRgb(to);
  const t = clamp(amount);
  return toHexColor([
    a[0] + (b[0] - a[0]) * t,
    a[1] + (b[1] - a[1]) * t,
    a[2] + (b[2] - a[2]) * t,
  ]);
}

function rgbToHsl([r, g, b]: Rgb): Hsl {
  const red = r / 255;
  const green = g / 255;
  const blue = b / 255;
  const max = Math.max(red, green, blue);
  const min = Math.min(red, green, blue);
  const lightness = (max + min) / 2;
  const delta = max - min;
  if (delta === 0) return [0, 0, lightness];
  const saturation = delta / (1 - Math.abs(2 * lightness - 1));
  let hue: number;
  if (max === red) hue = ((green - blue) / delta) % 6;
  else if (max === green) hue = (blue - red) / delta + 2;
  else hue = (red - green) / delta + 4;
  return [((hue * 60) + 360) % 360, clamp(saturation), clamp(lightness)];
}

function hslToRgb([hue, saturation, lightness]: Hsl): Rgb {
  const chroma = (1 - Math.abs(2 * lightness - 1)) * saturation;
  const normalizedHue = (((hue % 360) + 360) % 360) / 60;
  const second = chroma * (1 - Math.abs((normalizedHue % 2) - 1));
  let red = 0;
  let green = 0;
  let blue = 0;
  if (normalizedHue < 1) [red, green, blue] = [chroma, second, 0];
  else if (normalizedHue < 2) [red, green, blue] = [second, chroma, 0];
  else if (normalizedHue < 3) [red, green, blue] = [0, chroma, second];
  else if (normalizedHue < 4) [red, green, blue] = [0, second, chroma];
  else if (normalizedHue < 5) [red, green, blue] = [second, 0, chroma];
  else [red, green, blue] = [chroma, 0, second];
  const offset = lightness - chroma / 2;
  return [(red + offset) * 255, (green + offset) * 255, (blue + offset) * 255];
}

function hslToHex(hue: number, saturation: number, lightness: number): string {
  return toHexColor(hslToRgb([hue, saturation, lightness]));
}

function lightnessOf(hex: string): number {
  return rgbToHsl(requireRgb(hex))[2];
}

function channelToLinear(channel: number): number {
  const normalized = channel / 255;
  return normalized <= 0.03928 ? normalized / 12.92 : ((normalized + 0.055) / 1.055) ** 2.4;
}

/** WCAG relative luminance of an sRGB color. */
export function relativeLuminance(hex: string): number {
  const rgb = requireRgb(hex);
  return 0.2126 * channelToLinear(rgb[0])
    + 0.7152 * channelToLinear(rgb[1])
    + 0.0722 * channelToLinear(rgb[2]);
}

/** WCAG contrast ratio (1..21). Text gates use 4.5, large/UI gates use 3. */
export function contrastRatio(foreground: string, background: string): number {
  const a = relativeLuminance(foreground);
  const b = relativeLuminance(background);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

function readableOn(background: string): string {
  return contrastRatio(WHITE, background) >= contrastRatio(BLACK, background) ? WHITE : BLACK;
}

/** FR-PAL-003/013: adapters use the same readable pole for every semantic status. */
export function readableTextOn(background: string): string {
  return readableOn(background);
}

function readableOnAll(backgrounds: readonly string[]): string {
  const worstFor = (candidate: string) =>
    Math.min(...backgrounds.map((background) => contrastRatio(candidate, background)));
  return worstFor(WHITE) >= worstFor(BLACK) ? WHITE : BLACK;
}

function minimumContrast(color: string, backgrounds: readonly string[]): number {
  return Math.min(...backgrounds.map((background) => contrastRatio(color, background)));
}

interface ContrastAdjustment {
  color: string;
  changed: boolean;
  ratioBefore: number;
  ratioAfter: number;
}

/**
 * FR-PAL-003: move lightness in HSL space (hue and saturation stay fixed)
 * until every background reaches the minimum ratio. Search both directions
 * from the current lightness so the smallest visual change wins.
 */
function ensureContrast(
  color: string,
  backgrounds: readonly string[],
  minimum: number,
): ContrastAdjustment {
  const ratioBefore = minimumContrast(color, backgrounds);
  if (ratioBefore >= minimum) {
    return { color, changed: false, ratioBefore, ratioAfter: ratioBefore };
  }
  const [hue, saturation, lightness] = rgbToHsl(requireRgb(color));
  for (let step = 1; step <= 100; step += 1) {
    const delta = step / 100;
    const lower = lightness - delta;
    if (lower >= 0) {
      const candidate = hslToHex(hue, saturation, lower);
      if (minimumContrast(candidate, backgrounds) >= minimum) {
        return { color: candidate, changed: true, ratioBefore, ratioAfter: minimumContrast(candidate, backgrounds) };
      }
    }
    const upper = lightness + delta;
    if (upper <= 1) {
      const candidate = hslToHex(hue, saturation, upper);
      if (minimumContrast(candidate, backgrounds) >= minimum) {
        return { color: candidate, changed: true, ratioBefore, ratioAfter: minimumContrast(candidate, backgrounds) };
      }
    }
  }
  // Degenerate input (for example a light page and a light container with no
  // single readable foreground): fall back to the readable pole.
  const fallback = readableOnAll(backgrounds);
  return {
    color: fallback,
    changed: fallback !== color,
    ratioBefore,
    ratioAfter: minimumContrast(fallback, backgrounds),
  };
}

function correctToken(
  token: ThemeTokenKey,
  rawColor: string,
  backgrounds: readonly string[],
  minimum: number,
  corrections: ThemeCorrection[],
): string {
  const adjustment = ensureContrast(rawColor, backgrounds, minimum);
  if (adjustment.changed) {
    corrections.push({
      token,
      from: rawColor,
      to: adjustment.color,
      minimum,
      ratioBefore: adjustment.ratioBefore,
      ratioAfter: adjustment.ratioAfter,
      lightnessDelta: Math.abs(lightnessOf(adjustment.color) - lightnessOf(rawColor)),
    });
  }
  return adjustment.color;
}

// ---------------------------------------------------------------------------
// Derivation helpers
// ---------------------------------------------------------------------------

function requireColor(value: string, label: string): string {
  if (!isHexColor(value)) {
    throw new TypeError(`theme-core: ${label} must be a #rrggbb color, received ${JSON.stringify(String(value))}`);
  }
  return toHexColor(requireRgb(value));
}

function readSource(source: ThemeSource): ThemeSource {
  return {
    primary: requireColor(source.primary, 'source.primary'),
    sidebar: requireColor(source.sidebar, 'source.sidebar'),
    page: requireColor(source.page, 'source.page'),
    surface: requireColor(source.surface, 'source.surface'),
    text: requireColor(source.text, 'source.text'),
    border: requireColor(source.border, 'source.border'),
  };
}

function readDarkOverride(
  preset: ThemePreset,
  mode: ThemeMode,
  key: DarkOverrideKey,
): string | undefined {
  if (mode !== 'dark') return undefined;
  const value = preset.dark?.[key];
  if (value === undefined) return undefined;
  return requireColor(value, `dark.${key}`);
}

// FR-PAL-004: a light source sidebar would make dark mode light, so the
// algorithm-derived sidebar is bounded to a dark lightness. Explicit
// overrides are design data and are trusted as given.
const DARK_SIDEBAR_MAX_LIGHTNESS = 0.14;
const DARK_PAGE_MAX_LIGHTNESS = 0.18;
const DARK_PAGE_SIDEBAR_MIX = 0.06;
const DARK_SURFACE_LIFT = 0.07;

function asDarkSidebar(color: string): string {
  const [hue, saturation, lightness] = rgbToHsl(requireRgb(color));
  if (lightness <= DARK_SIDEBAR_MAX_LIGHTNESS) return color;
  return hslToHex(hue, saturation, DARK_SIDEBAR_MAX_LIGHTNESS);
}

function deriveDarkPage(sidebar: string, primary: string): string {
  const tinted = mixColors(sidebar, primary, DARK_PAGE_SIDEBAR_MIX);
  const [hue, saturation, lightness] = rgbToHsl(requireRgb(tinted));
  return hslToHex(hue, saturation, Math.min(lightness, DARK_PAGE_MAX_LIGHTNESS));
}

function deriveDarkText(primary: string): string {
  const [hue, saturation] = rgbToHsl(requireRgb(primary));
  return hslToHex(hue, clamp(saturation * 0.2, 0.02, 0.12), 0.94);
}

/**
 * FR-PAL-004 / MH-SPEC-14 6 / DEC-012: series colors start at the brand and stay
 * close to its hue for the first three slots, so a two- or three-series chart reads
 * as one family instead of jumping to a clashing companion hue. Slots 4 and 5 keep
 * a wide offset for charts that genuinely need a second family. No series color may
 * land in the status-error hue band (red): a category must never look like a
 * failure, so the offset is mirrored instead.
 */
function deriveCharts(brand: string, mode: ThemeMode): [string, string, string, string, string] {
  const [hue, saturation, lightness] = rgbToHsl(requireRgb(brand));
  const seriesSaturation = clamp(saturation, 0.35, 0.68);
  const offsets = [0, 24, 48, 180, 300];
  const seriesLightness = mode === 'dark'
    ? [lightness, 0.74, 0.62, 0.7, 0.66]
    : [lightness, 0.52, 0.42, 0.56, 0.46];
  const inErrorHueBand = (value: number) => value >= 340 || value <= 20;
  const colors = offsets.map((offset, index) => {
    if (index === 0) return brand;
    const forward = (((hue + offset) % 360) + 360) % 360;
    const mirrored = (((hue - offset) % 360) + 360) % 360;
    return hslToHex(
      inErrorHueBand(forward) ? mirrored : forward,
      seriesSaturation,
      seriesLightness[index],
    );
  });
  return [colors[0], colors[1], colors[2], colors[3], colors[4]];
}

/** MH-SPEC-14 5: semantic status colors are shared by all presets, brightened in dark mode. */
const STATUS_LIGHT = {
  success: '#2e7d32',
  warning: '#b26a00',
  error: '#b3261e',
  info: '#1d6fb8',
} as const;

const STATUS_DARK = {
  success: '#63b368',
  warning: '#d79a3a',
  error: '#e0736b',
  info: '#59a0d8',
} as const;

function clampRadius(radius: number): number {
  if (!Number.isFinite(radius)) return RADIUS_DEFAULT;
  return Math.min(RADIUS_MAX, Math.max(RADIUS_MIN, radius));
}

function formatPx(value: number): string {
  return `${Math.round(value * 100) / 100}px`;
}

// ---------------------------------------------------------------------------
// Public derivation API
// ---------------------------------------------------------------------------

/**
 * FR-PAL-002/003/004: derive every semantic token for one preset and mode.
 * Raw colors that miss a gate are corrected in lightness; the input object is
 * never mutated and no state is read outside the arguments.
 */
export function deriveThemeWithDiagnostics(
  preset: ThemePreset,
  mode: ThemeMode,
): ThemeDerivation {
  const corrections: ThemeCorrection[] = [];
  const source = readSource(preset.source);

  const overridePrimary = readDarkOverride(preset, mode, 'primary');
  const overridePage = readDarkOverride(preset, mode, 'page');
  const overrideSidebar = readDarkOverride(preset, mode, 'sidebar');

  const primaryBase = overridePrimary ?? source.primary;

  const page = mode === 'dark'
    ? (overridePage ?? deriveDarkPage(
      overrideSidebar ?? asDarkSidebar(source.sidebar),
      primaryBase,
    ))
    : source.page;

  const sidebarBg = mode === 'dark'
    ? (overrideSidebar ?? asDarkSidebar(source.sidebar))
    : source.sidebar;

  const bgContainer = mode === 'dark'
    ? mixColors(page, WHITE, DARK_SURFACE_LIFT)
    : source.surface;

  const bgElevated = mode === 'dark'
    ? mixColors(bgContainer, WHITE, DARK_SURFACE_LIFT)
    : mixColors(bgContainer, WHITE, 0.5);

  const bgSunken = mode === 'dark'
    ? mixColors(page, BLACK, 0.2)
    : mixColors(page, BLACK, 0.05);

  const textBase = mode === 'dark' ? deriveDarkText(primaryBase) : source.text;

  const borderBase = mode === 'dark'
    ? mixColors(bgContainer, textBase, 0.35)
    : source.border;

  // Brand: also serves as the focus ring, so it must be visible on page and container.
  const brand = correctToken('brand', primaryBase, [page, bgContainer], 3, corrections);
  const brandContrast = correctToken('brandContrast', readableOn(brand), [brand], 4.5, corrections);
  // FR-PAL-002: hover/active are fixed-ratio mixes of brand, never hand-tuned.
  const brandHover = mixColors(brand, WHITE, mode === 'dark' ? 0.14 : 0.12);
  const brandActive = mixColors(brand, BLACK, mode === 'dark' ? 0.1 : 0.12);

  // Text scale. Secondary/tertiary are mixes toward the page, then gated.
  const text = correctToken('text', textBase, [page, bgContainer], 4.5, corrections);
  const textSecondary = correctToken(
    'textSecondary',
    mixColors(text, page, 0.32),
    [page, bgContainer],
    4.5,
    corrections,
  );
  const textTertiary = correctToken(
    'textTertiary',
    mixColors(text, page, 0.55),
    [page, bgContainer],
    3,
    corrections,
  );
  const textDisabled = mixColors(text, page, 0.72);

  // Borders: the base border must remain visible on the container.
  const border = correctToken('border', borderBase, [bgContainer], 1.5, corrections);
  const borderSubtle = mixColors(border, bgContainer, 0.45);
  const borderStrong = mixColors(border, text, 0.35);

  // Sidebar: active background borrows brand, but must keep menu text readable.
  // DEC-011: a light sidebar takes the body text color instead of the pure black
  // pole, so navigation reads as the same ink as the content area.
  let sidebarText = lightnessOf(sidebarBg) > 0.5 ? text : readableOn(sidebarBg);
  const initialSidebarActive = mixColors(sidebarBg, brand, 0.3);
  let sidebarActiveBg = initialSidebarActive;
  for (let index = 0; index < 24 && contrastRatio(sidebarText, sidebarActiveBg) < 4.5; index += 1) {
    sidebarActiveBg = mixColors(sidebarActiveBg, sidebarBg, 0.2);
  }
  if (sidebarActiveBg !== initialSidebarActive) {
    corrections.push({
      token: 'sidebarActiveBg',
      from: initialSidebarActive,
      to: sidebarActiveBg,
      minimum: 4.5,
      ratioBefore: contrastRatio(sidebarText, initialSidebarActive),
      ratioAfter: contrastRatio(sidebarText, sidebarActiveBg),
      lightnessDelta: Math.abs(lightnessOf(sidebarActiveBg) - lightnessOf(initialSidebarActive)),
    });
  }
  sidebarText = correctToken(
    'sidebarText',
    sidebarText,
    [sidebarBg, sidebarActiveBg],
    4.5,
    corrections,
  );

  const status = mode === 'dark' ? STATUS_DARK : STATUS_LIGHT;
  const charts = deriveCharts(brand, mode);

  const safeRadius = clampRadius(preset.radius);
  const radiusSm = Math.max(1, Math.round(safeRadius * 0.5));
  const radiusLg = Math.round(safeRadius * 1.5);

  const tokens: ThemeTokens = {
    brand,
    brandHover,
    brandActive,
    brandContrast,
    bgPage: page,
    bgContainer,
    bgElevated,
    bgSunken,
    text,
    textSecondary,
    textTertiary,
    textDisabled,
    border,
    borderSubtle,
    borderStrong,
    sidebarBg,
    sidebarText,
    sidebarActiveBg,
    statusSuccess: status.success,
    statusWarning: status.warning,
    statusError: status.error,
    statusInfo: status.info,
    chart1: charts[0],
    chart2: charts[1],
    chart3: charts[2],
    chart4: charts[3],
    chart5: charts[4],
    radiusSm: formatPx(radiusSm),
    radius: formatPx(safeRadius),
    radiusLg: formatPx(radiusLg),
  };

  return { tokens, corrections };
}

/** FR-PAL-002: pure token derivation used by every consumer. */
export function deriveTheme(preset: ThemePreset, mode: ThemeMode): ThemeTokens {
  return deriveThemeWithDiagnostics(preset, mode).tokens;
}

/** FR-PAL-011: evaluate every required contrast gate for one preset and mode. */
export function contrastChecks(preset: ThemePreset, mode: ThemeMode): ContrastCheck[] {
  const tokens = deriveTheme(preset, mode);
  return CONTRAST_GATES.map((gate) => {
    const ratio = contrastRatio(tokens[gate.foreground], tokens[gate.background]);
    return {
      pair: gate.pair,
      ratio,
      minimum: gate.minimum,
      passed: ratio >= gate.minimum,
    };
  });
}

/** FR-PAL-002: semantic token set -> `--mh-*` CSS custom properties. */
export function toCssVariables(tokens: ThemeTokens): Record<string, string> {
  const variables: Record<string, string> = {};
  for (const key of THEME_TOKEN_KEYS) {
    variables[TOKEN_CSS_VARIABLES[key]] = tokens[key];
  }
  return variables;
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function describeValue(value: unknown): string {
  if (typeof value === 'string') return JSON.stringify(value);
  if (value === null) return 'null';
  if (Array.isArray(value)) return 'array';
  if (typeof value === 'number' || typeof value === 'boolean' || typeof value === 'bigint') {
    return String(value);
  }
  return typeof value;
}

const SOURCE_COLOR_KEY_SET: ReadonlySet<string> = new Set(SOURCE_COLOR_KEYS);
const DARK_OVERRIDE_KEY_SET: ReadonlySet<string> = new Set(DARK_OVERRIDE_KEYS);

/**
 * FR-PAL-006/007: validate a preset-shaped value without applying defaults.
 * The returned list is itemized: one entry per broken field, with its path.
 * Contrast is intentionally not a rejection rule (FR-PAL-003 corrects it);
 * use contrastChecks/deriveThemeWithDiagnostics to inspect it.
 */
export function validatePreset(input: unknown): string[] {
  const errors: string[] = [];

  if (!isRecord(input)) {
    errors.push('preset: expected an object');
    return errors;
  }

  if (input.schemaVersion !== undefined) {
    const version = input.schemaVersion;
    if (typeof version !== 'number' || !Number.isInteger(version)) {
      errors.push(
        `schemaVersion: expected an integer (supported: ${SUPPORTED_SCHEMA_VERSIONS.join(', ')}), got ${describeValue(version)}`,
      );
    } else if (!SUPPORTED_SCHEMA_VERSIONS.includes(version)) {
      errors.push(
        `schemaVersion: unsupported version ${version} (supported: ${SUPPORTED_SCHEMA_VERSIONS.join(', ')})`,
      );
    }
  }

  if (typeof input.id !== 'string' || input.id.trim().length === 0) {
    errors.push('id: expected a non-empty string');
  }

  if (typeof input.name !== 'string' || input.name.trim().length === 0) {
    errors.push('name: expected a non-empty string');
  }

  const source = input.source;
  if (!isRecord(source)) {
    errors.push('source: expected an object with six colors');
  } else {
    for (const key of SOURCE_COLOR_KEYS) {
      if (!Object.prototype.hasOwnProperty.call(source, key)) {
        errors.push(`source.${key}: missing required color`);
      } else if (!isHexColor(source[key])) {
        errors.push(`source.${key}: expected a #rrggbb color, got ${describeValue(source[key])}`);
      }
    }
    for (const key of Object.keys(source)) {
      if (!SOURCE_COLOR_KEY_SET.has(key)) {
        errors.push(`source.${key}: unknown source color key`);
      }
    }
  }

  if (typeof input.radius !== 'number' || !Number.isFinite(input.radius)) {
    errors.push(
      `radius: expected a number between ${RADIUS_MIN} and ${RADIUS_MAX}, got ${describeValue(input.radius)}`,
    );
  } else if (input.radius < RADIUS_MIN || input.radius > RADIUS_MAX) {
    errors.push(
      `radius: expected between ${RADIUS_MIN} and ${RADIUS_MAX}, got ${input.radius}`,
    );
  }

  if (input.dark !== undefined) {
    if (!isRecord(input.dark)) {
      errors.push('dark: expected an object when present');
    } else {
      for (const key of Object.keys(input.dark)) {
        if (!DARK_OVERRIDE_KEY_SET.has(key)) {
          errors.push(`dark.${key}: dark overrides may only set ${DARK_OVERRIDE_KEYS.join(', ')}`);
        }
      }
      for (const key of DARK_OVERRIDE_KEYS) {
        const value = input.dark[key];
        if (value !== undefined && !isHexColor(value)) {
          errors.push(`dark.${key}: expected a #rrggbb color, got ${describeValue(value)}`);
        }
      }
    }
  }

  return errors;
}

/** FR-PAL-007: parse local JSON, then validate it; never falls back to defaults. */
export function parsePresetJson(text: string): ThemeImportResult {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch (error) {
    const message = error instanceof Error ? error.message : 'invalid JSON';
    return { preset: null, errors: [`json: ${message}`] };
  }
  const errors = validatePreset(value);
  if (errors.length > 0) return { preset: null, errors };
  return { preset: value as ThemePreset, errors: [] };
}
