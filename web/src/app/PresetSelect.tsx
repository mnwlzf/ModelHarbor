// FR-PAL-010: presets can be switched from anywhere, not only from the settings page.
// FR-PAL-008: swatches are derived semantic tokens, never preset source colors.
// FR-PAL-012: every option carries its text label, so color is never the only cue.

import { useMemo } from 'react';
import { Badge, Flex, Select, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import { useTheme } from './theme';
import { deriveTheme, type ThemeMode, type ThemePreset } from '@/theme/theme-core';

interface PresetOptionProps {
  preset: ThemePreset;
  mode: ThemeMode;
  label: string;
}

function PresetOption({ preset, mode, label }: PresetOptionProps) {
  const tokens = useMemo(() => deriveTheme(preset, mode), [preset, mode]);
  return (
    <Flex align="center" gap={6}>
      <Badge color={tokens.brand} />
      <Badge color={tokens.sidebarBg} />
      <Typography.Text>{label}</Typography.Text>
    </Flex>
  );
}

interface PresetSelectProps {
  size?: 'small' | 'middle' | 'large';
  className?: string;
}

export default function PresetSelect({ size = 'small', className }: PresetSelectProps) {
  const { t } = useTranslation('common');
  const { mode, presetId, presets, setPreset, presetLabel } = useTheme();

  const options = useMemo(
    () =>
      presets.map((preset) => ({
        value: preset.id,
        label: <PresetOption preset={preset} mode={mode} label={presetLabel(preset)} />,
      })),
    [presets, mode, presetLabel],
  );

  return (
    <Select
      size={size}
      className={className}
      value={presetId}
      options={options}
      onChange={setPreset}
      popupMatchSelectWidth={false}
      aria-label={t('theme.preset')}
    />
  );
}
