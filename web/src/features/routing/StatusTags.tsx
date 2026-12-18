// FR-UI-003, FR-I18N-007, FR-UX-019: one business-state vocabulary and technical enum labels,
// rendered as a status dot plus a word so the meaning never depends on colour alone.
import { Tooltip } from 'antd';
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
  if (!state) return <span className="mh-dp-secondary">{raw ? `${raw}?` : DASH}</span>;
  return (
    <span className="mh-dp-status">
      <i className={`mh-dp-dot is-${businessColor(state)}`} />
      {businessLabel(state)}
    </span>
  );
}

export function ProbeStatusTag({ status }: { status: string }) {
  const state = probeBusinessState(status);
  return (
    <Tooltip title={enumLabel('probe', status)}>
      <span>
        <BusinessStateTag state={state} />
      </span>
    </Tooltip>
  );
}

// Channel health is a technical state, so the word stays the enum label while the dot only
// repeats the severity: ready -> success, cooling -> warning, anything else -> default.
export function ChannelStateTag({ state }: { state: string }) {
  const tone = state === 'ready' ? 'success' : state === 'cooling' ? 'warning' : 'default';
  return (
    <span className="mh-dp-status">
      <i className={`mh-dp-dot is-${tone}`} />
      {enumLabel('channel', state)}
    </span>
  );
}
