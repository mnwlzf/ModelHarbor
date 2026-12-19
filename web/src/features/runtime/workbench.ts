import type { ProbeFlowMatrixRow, ProbeTimelineItem } from '@/api/types';

export function runtimeView(params: URLSearchParams) {
  const view = params.get('view');
  if (view === 'matrix' || view === 'timeline' || view === 'config' || view === 'overview') return view;
  if (params.has('tokenId') || params.has('limit') || params.has('kind')) return 'timeline';
  return params.has('token') ? 'config' : 'overview';
}

export function investigationLink(previous: URLSearchParams, row: Pick<ProbeFlowMatrixRow, 'model' | 'protocol'>) {
  const next = new URLSearchParams(previous);
  for (const key of ['tokenId', 'limit', 'timelineOutcome']) next.delete(key);
  next.set('view', 'timeline');
  next.set('kind', 'event');
  next.set('timelineModel', row.model);
  next.set('timelineProtocol', row.protocol);
  return next;
}

export function matchesInvestigation(item: ProbeTimelineItem, filters: { model: string; protocol: string; kind: string; outcome: string }) {
  return (!filters.kind || item.type === filters.kind) &&
    (!filters.model || item.model === filters.model) &&
    (!filters.protocol || item.protocol === filters.protocol) &&
    (!filters.outcome || (filters.outcome === 'attention'
      ? item.status === 'failed' || item.status === 'retry'
      : item.status === filters.outcome));
}
