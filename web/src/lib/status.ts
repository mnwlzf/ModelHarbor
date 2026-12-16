import i18n from '@/i18n';

export type BusinessState = 'available' | 'pending' | 'blocked' | 'disabled';

export function enumLabel(group: string, value: string | null | undefined): string {
  if (!value) return '—';
  const key = `status:${group}.${value}`;
  if (i18n.exists(key)) return i18n.t(key);
  return `${value}?`;
}

export function businessLabel(state: BusinessState): string {
  return i18n.t(`status:business.${state}`);
}

export function probeBusinessState(status: string | null | undefined): BusinessState {
  if (status === 'passed') return 'available';
  if (status === 'pending') return 'pending';
  if (status === 'failed' || status === 'retry') return 'blocked';
  return 'blocked';
}

export function toggleBusinessState(enabled: boolean | null | undefined): BusinessState {
  return enabled ? 'available' : 'disabled';
}

export function requestBusinessState(status: string | null | undefined): BusinessState {
  if (status === 'succeeded') return 'available';
  if (status === 'running') return 'pending';
  return 'blocked';
}

// FR-PAL-003/012: antd only accepts its registered status colors. `danger` is a
// HeroUI name and renders as an invalid CSS color on antd Tag, losing both the
// error meaning and readable contrast.
export function businessColor(state: BusinessState): 'success' | 'warning' | 'error' | 'default' {
  switch (state) {
    case 'available':
      return 'success';
    case 'pending':
      return 'warning';
    case 'blocked':
      return 'error';
    default:
      return 'default';
  }
}
