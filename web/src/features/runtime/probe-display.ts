// FR-UI-019, FR-RT-013: pure display helpers for the runtime overview and timeline.
// The runtime overview may omit overview.conversion (older backend) and individual counts may
// be omitted: missing values stay null ("—") instead of being fabricated as 0. Self-contained
// so web/tests can import this module without a bundler.
import type { ProbeFlowConversion } from '../../api/types';
import type { ConversionCountCell, ConversionCountField } from './types';

export const CONVERSION_COUNT_FIELDS: readonly ConversionCountField[] = [
  'total',
  'passed',
  'pending',
  'failed',
  'retry',
];

// null means the backend did not return conversion counts at all, so the page hides the block.
export function conversionCountCells(
  conversion: Partial<ProbeFlowConversion> | null | undefined,
): ConversionCountCell[] | null {
  if (conversion === null || conversion === undefined || typeof conversion !== 'object') return null;
  return CONVERSION_COUNT_FIELDS.map((field) => {
    const raw = conversion[field];
    return {
      field,
      count: typeof raw === 'number' && Number.isFinite(raw) ? raw : null,
    };
  });
}

export interface TimelineProtocolPair {
  client: string;
  upstream: string;
}

// Native probe events have no clientProtocol; only conversion events show "client → upstream".
export function timelineProtocolPair(item: {
  clientProtocol?: string | null;
  protocol?: string | null;
}): TimelineProtocolPair | null {
  const client = (item.clientProtocol ?? '').trim();
  const upstream = (item.protocol ?? '').trim();
  if (client === '' || upstream === '') return null;
  return { client, upstream };
}
