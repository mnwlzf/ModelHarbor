import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useState,
  useLayoutEffect,
  type ReactNode,
} from 'react';
import { ConfigProvider, theme as antdTheme } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import enUS from 'antd/locale/en_US';
import { useTranslation } from 'react-i18next';
import {
  DEFAULT_PRESET_ID,
  presets as builtInPresets,
} from '@/theme/presets';
import {
  THEME_SCHEMA_VERSION,
  deriveTheme,
  parsePresetJson,
  readableTextOn,
  toCssVariables,
  validatePreset,
  type ThemeMode,
  type ThemePreset,
  type ThemeTokens,
} from '@/theme/theme-core';
import i18n from '@/i18n';

const MODE_KEY = 'mh.theme.mode';
const PRESET_KEY = 'mh.theme.preset';
const CUSTOM_KEY = 'mh.theme.custom';

export interface ThemeContextValue {
  mode: ThemeMode;
  presetId: string;
  preset: ThemePreset;
  presets: ThemePreset[];
  /** FR-PAL-008: components read derived semantic tokens, never preset source colors. */
  tokens: ThemeTokens;
  setMode: (mode: ThemeMode) => void;
  toggleMode: () => void;
  setPreset: (id: string) => void;
  exportPreset: () => string;
  importPreset: (raw: string) => string[];
  presetLabel: (preset: ThemePreset) => string;
}

const ThemeContext = createContext<ThemeContextValue | null>(null);

function readMode(): ThemeMode {
  return window.localStorage.getItem(MODE_KEY) === 'dark' ? 'dark' : 'light';
}

function readPresetId(): string {
  return window.localStorage.getItem(PRESET_KEY) ?? DEFAULT_PRESET_ID;
}

function readCustomPresets(): ThemePreset[] {
  try {
    const raw = window.localStorage.getItem(CUSTOM_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter((item) => validatePreset(item).length === 0) as ThemePreset[];
  } catch {
    return [];
  }
}

function heroUiVariables(tokens: ThemeTokens): Record<string, string> {
  return {
    '--background': tokens.bgPage,
    '--foreground': tokens.text,
    '--surface': tokens.bgContainer,
    '--surface-foreground': tokens.text,
    '--surface-secondary': tokens.bgElevated,
    '--surface-tertiary': tokens.bgSunken,
    '--overlay': tokens.bgElevated,
    '--overlay-foreground': tokens.text,
    '--muted': tokens.textSecondary,
    '--accent': tokens.brand,
    '--accent-foreground': tokens.brandContrast,
    '--focus': tokens.brand,
    '--link': tokens.brand,
    '--border': tokens.border,
    '--separator': tokens.borderSubtle,
    '--success': tokens.statusSuccess,
    '--success-foreground': readableTextOn(tokens.statusSuccess),
    '--warning': tokens.statusWarning,
    '--warning-foreground': readableTextOn(tokens.statusWarning),
    '--danger': tokens.statusError,
    '--danger-foreground': readableTextOn(tokens.statusError),
    '--default': tokens.bgSunken,
    '--default-foreground': tokens.text,
    '--field-background': tokens.bgContainer,
    '--field-foreground': tokens.text,
    '--field-placeholder': tokens.textTertiary,
    '--field-border': tokens.border,
    '--radius': tokens.radius,
    '--field-radius': tokens.radiusSm,
    '--scrollbar-thumb': tokens.border,
    '--scrollbar-track': 'transparent',
  };
}

function applyThemeToDocument(preset: ThemePreset, mode: ThemeMode): ThemeTokens {
  const tokens = deriveTheme(preset, mode);
  const root = document.documentElement;
  for (const [name, value] of Object.entries(toCssVariables(tokens))) {
    root.style.setProperty(name, value);
  }
  for (const [name, value] of Object.entries(heroUiVariables(tokens))) {
    root.style.setProperty(name, value);
  }
  root.classList.toggle('dark', mode === 'dark');
  root.classList.toggle('light', mode === 'light');
  root.dataset.theme = mode;
  root.style.colorScheme = mode;
  return tokens;
}

function resolvePreset(id: string, custom: ThemePreset[]): ThemePreset {
  return [...builtInPresets, ...custom].find((preset) => preset.id === id)
    ?? builtInPresets.find((preset) => preset.id === DEFAULT_PRESET_ID)
    ?? builtInPresets[0];
}

/** Called before React mounts so the first paint already uses the stored theme. */
export function applyBootTheme(): void {
  const custom = readCustomPresets();
  const preset = resolvePreset(readPresetId(), custom);
  applyThemeToDocument(preset, readMode());
}

export function ThemeProvider({ children }: { children: ReactNode }) {
  const { i18n: translator } = useTranslation();
  const [mode, setModeState] = useState<ThemeMode>(() => readMode());
  const [presetId, setPresetIdState] = useState<string>(() => readPresetId());
  const [customPresets, setCustomPresets] = useState<ThemePreset[]>(() => readCustomPresets());

  const allPresets = useMemo(
    () => [...builtInPresets, ...customPresets.filter((item) => !builtInPresets.some((base) => base.id === item.id))],
    [customPresets],
  );
  const preset = useMemo(() => resolvePreset(presetId, customPresets), [presetId, customPresets]);
  const tokens = useMemo(() => deriveTheme(preset, mode), [preset, mode]);

  // FR-PAL-013: variables, document mode and antd tokens must reach the browser in
  // the same commit; a passive effect can leave one frame of mixed component colors.
  useLayoutEffect(() => {
    applyThemeToDocument(preset, mode);
  }, [preset, mode]);

  const setMode = useCallback((next: ThemeMode) => {
    window.localStorage.setItem(MODE_KEY, next);
    setModeState(next);
  }, []);

  const toggleMode = useCallback(() => {
    setModeState((current) => {
      const next = current === 'dark' ? 'light' : 'dark';
      window.localStorage.setItem(MODE_KEY, next);
      return next;
    });
  }, []);

  const setPreset = useCallback((id: string) => {
    if (!allPresets.some((item) => item.id === id)) return;
    window.localStorage.setItem(PRESET_KEY, id);
    setPresetIdState(id);
  }, [allPresets]);

  const exportPreset = useCallback(
    () => JSON.stringify({ schemaVersion: THEME_SCHEMA_VERSION, ...preset }, null, 2),
    [preset],
  );

  const importPreset = useCallback(
    (raw: string): string[] => {
      const parsed = parsePresetJson(raw);
      if (!parsed.preset) return parsed.errors;
      const collision = allPresets.some((item) => item.id === parsed.preset?.id);
      const imported: ThemePreset = collision
        ? { ...parsed.preset, id: `${parsed.preset.id}-${Date.now().toString(36)}` }
        : parsed.preset;
      const nextCustom = [...customPresets, imported];
      window.localStorage.setItem(CUSTOM_KEY, JSON.stringify(nextCustom));
      window.localStorage.setItem(PRESET_KEY, imported.id);
      setCustomPresets(nextCustom);
      setPresetIdState(imported.id);
      return [];
    },
    [allPresets, customPresets],
  );

  const presetLabel = useCallback((item: ThemePreset): string => {
    const key = `common:${item.name}`;
    return translator.exists(key) ? translator.t(key) : item.name;
  }, [translator]);

  const language = translator.resolvedLanguage ?? translator.language ?? 'zh-CN';
  const antdLocale = language.toLowerCase().startsWith('en') ? enUS : zhCN;

  const antdConfig = useMemo(
    () => ({
      algorithm: mode === 'dark' ? antdTheme.darkAlgorithm : antdTheme.defaultAlgorithm,
      token: {
        // FR-UX-019/020: one typographic and density baseline keeps every antd page
        // calm, readable and visually related instead of relying on component defaults.
        fontFamily:
          'ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif',
        fontSize: 14,
        lineHeight: 1.6,
        fontSizeHeading1: 32,
        fontSizeHeading2: 26,
        fontSizeHeading3: 22,
        fontSizeHeading4: 18,
        fontSizeHeading5: 16,
        controlHeight: 38,
        controlHeightSM: 32,
        controlHeightLG: 44,
        colorPrimary: tokens.brand,
        colorPrimaryHover: tokens.brandHover,
        colorPrimaryActive: tokens.brandActive,
        colorTextLightSolid: tokens.brandContrast,
        colorBgLayout: tokens.bgPage,
        colorBgContainer: tokens.bgContainer,
        colorBgElevated: tokens.bgElevated,
        colorText: tokens.text,
        colorTextSecondary: tokens.textSecondary,
        colorTextTertiary: tokens.textTertiary,
        colorTextQuaternary: tokens.textDisabled,
        colorTextDisabled: tokens.textDisabled,
        colorBorder: tokens.border,
        colorBorderSecondary: tokens.borderSubtle,
        colorSuccess: tokens.statusSuccess,
        colorWarning: tokens.statusWarning,
        colorError: tokens.statusError,
        colorInfo: tokens.statusInfo,
        colorLink: tokens.brand,
        borderRadius: Number.parseFloat(tokens.radius),
        borderRadiusLG: Number.parseFloat(tokens.radiusLg),
        borderRadiusSM: Number.parseFloat(tokens.radiusSm),
      },
      components: {
        Alert: {
          borderRadiusLG: Number.parseFloat(tokens.radius),
        },
        Breadcrumb: {
          itemColor: tokens.textTertiary,
          lastItemColor: tokens.text,
          separatorColor: tokens.textTertiary,
        },
        Button: {
          // DEC-013: 500 instead of 600 so a row of actions stops shouting.
           fontWeight: 500,
          primaryShadow: 'none',
          defaultShadow: 'none',
          dangerShadow: 'none',
        },
        Card: {
          headerBg: 'transparent',
          headerFontSize: 15,
          headerFontSizeSM: 14,
          borderRadiusLG: Number.parseFloat(tokens.radiusLg),
        },
        Input: {
          activeShadow: 'none',
          hoverBorderColor: tokens.brandHover,
        },
        Layout: {
          bodyBg: tokens.bgPage,
          headerBg: tokens.bgContainer,
          headerColor: tokens.text,
          siderBg: tokens.sidebarBg,
          triggerBg: tokens.sidebarActiveBg,
          triggerColor: tokens.sidebarText,
          lightSiderBg: tokens.bgContainer,
          lightTriggerBg: tokens.borderSubtle,
          lightTriggerColor: tokens.sidebarText,
        },
        Menu: {
          itemHeight: 42,
          itemMarginInline: 10,
          itemBorderRadius: Number.parseFloat(tokens.radius),
          groupTitleFontSize: 12,
          // DEC-011: the light sidebar uses the semantic text scale and a soft brand
          // tint for the active item, so the nav reads as part of the content area.
          itemColor: tokens.textSecondary,
          itemHoverColor: tokens.text,
          itemHoverBg: tokens.sidebarActiveBg,
          itemSelectedBg: tokens.sidebarActiveBg,
          itemSelectedColor: tokens.brand,
          groupTitleColor: tokens.textTertiary,
          darkItemBg: tokens.sidebarBg,
          darkSubMenuItemBg: tokens.sidebarBg,
          darkItemColor: tokens.sidebarText,
          darkItemHoverBg: tokens.sidebarActiveBg,
          darkItemHoverColor: tokens.sidebarText,
          darkItemSelectedBg: tokens.sidebarActiveBg,
          darkItemSelectedColor: tokens.sidebarText,
          darkGroupTitleColor: tokens.sidebarText,
          darkItemDisabledColor: tokens.textDisabled,
          darkPopupBg: tokens.bgElevated,
        },
        Select: {
          activeBorderColor: tokens.brand,
          hoverBorderColor: tokens.brandHover,
          activeOutlineColor: 'transparent',
        },
        Statistic: {
          contentFontSize: 28,
          titleFontSize: 13,
        },
        Table: {
          headerBg: tokens.bgSunken,
          headerColor: tokens.textSecondary,
          headerSplitColor: 'transparent',
          rowHoverBg: tokens.bgSunken,
          cellPaddingBlock: 12,
          cellPaddingBlockSM: 8,
        },
        Tabs: {
          inkBarColor: tokens.brand,
          itemSelectedColor: tokens.brand,
          itemHoverColor: tokens.brandHover,
          titleFontSize: 14,
        },
        Tag: {
          defaultBg: tokens.bgSunken,
          defaultColor: tokens.textSecondary,
        },
      },
    }),
    [mode, tokens],
  );

  const value = useMemo<ThemeContextValue>(
    () => ({
      mode,
      presetId: preset.id,
      preset,
      presets: allPresets,
      tokens,
      setMode,
      toggleMode,
      setPreset,
      exportPreset,
      importPreset,
      presetLabel,
    }),
    [mode, preset, allPresets, tokens, setMode, toggleMode, setPreset, exportPreset, importPreset, presetLabel],
  );

  return (
    <ThemeContext.Provider value={value}>
      <ConfigProvider locale={antdLocale} theme={antdConfig}>
        {children}
      </ConfigProvider>
    </ThemeContext.Provider>
  );
}

export function useTheme(): ThemeContextValue {
  const value = useContext(ThemeContext);
  if (!value) throw new Error('useTheme must be used inside ThemeProvider');
  return value;
}

export function translatePresetLabel(preset: ThemePreset): string {
  const key = `common:${preset.name}`;
  return i18n.exists(key) ? i18n.t(key) : preset.name;
}
