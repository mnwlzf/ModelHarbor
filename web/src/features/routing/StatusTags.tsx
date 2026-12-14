// FR-UI-003, FR-I18N-007: one business-state vocabulary and technical enum labels.
import { Tag, Tooltip } from 'antd';
import { DASH } from '@/lib/format';
import {
  businessColor,
  businessLabel,
  enumLabel,
  probeBusinessState,
  type BusinessState,
} from '@/lib/status';

interface BusinessStateTagProps {
  state: BusinessState | null;
  raw?: string;
}

export function BusinessStateTag({ state, raw }: BusinessStateTagProps) {
  if (!state) return <Tag>{raw ? `${raw}?` : DASH}</Tag>;
  return <Tag color={businessColor(state)}>{businessLabel(state)}</Tag>;
}

export function ProbeStatusTag({ status }: { status: string }) {
  const state = probeBusinessState(status);
  return (
    <Tooltip title={enumLabel('probe', status)}>
      <BusinessStateTag state={state} />
    </Tooltip>
  );
}

export function ChannelStateTag({ state }: { state: string }) {
  return <Tag color={state === 'ready' ? 'success' : state === 'cooling' ? 'warning' : 'default'}>{enumLabel('channel', state)}</Tag>;
}
