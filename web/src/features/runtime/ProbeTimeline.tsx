import { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Card, Col, Descriptions, Flex, Grid, List, Row, Segmented, Select, Tag, Typography } from 'antd';
import { ArrowLeftOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import type { ProbeTimelineItem } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber, formatShortTime } from '@/lib/format';
import { businessColor, enumLabel, probeBusinessState } from '@/lib/status';
import { EmptyGuidance, ErrorCodeValue, ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { parsePositiveInt, useFormatLocale } from './runtimeFormat';
import { timelineProtocolPair } from './probe-display';
import { matchesInvestigation } from './workbench';
import type { TokenOption } from './types';

interface Props {
  tokens: TokenOption[];
  tokensLoading: boolean;
  tokensError: unknown;
  onRetryTokens: () => void;
  onOpenConfig: () => void;
}

const FILTER_KEYS = ['kind', 'tokenId', 'limit', 'timelineModel', 'timelineProtocol', 'timelineOutcome'];
const rowIdentity = (item: ProbeTimelineItem) => JSON.stringify(item);

// FR-UI-019 / FR-POOL-034: this queue uses only the bounded local event window.
export function ProbeTimeline({ tokens, tokensLoading, tokensError, onRetryTokens, onOpenConfig }: Props) {
  const { t } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const { timeZone } = useRuntime();
  const { lg } = Grid.useBreakpoint();
  const [params, setParams] = useSearchParams();
  const rawToken = params.get('tokenId');
  const tokenId = parsePositiveInt(rawToken);
  const rawLimit = params.get('limit');
  const parsedLimit = parsePositiveInt(rawLimit);
  const limit = parsedLimit && parsedLimit <= 200 ? parsedLimit : 50;
  const filters = { kind: params.get('kind') ?? '', model: params.get('timelineModel') ?? '', protocol: params.get('timelineProtocol') ?? '', outcome: params.get('timelineOutcome') ?? '' };
  const filterKey = JSON.stringify([tokenId, limit, filters]);
  const [selection, setSelection] = useState<{ filter: string; id: string } | null>(null);
  const query = useQuery({ queryKey: ['probe-flow', 'timeline', tokenId ?? 0, limit], queryFn: () => api.probeFlowTimeline({ tokenId: tokenId ?? undefined, limit }) });
  const update = (changes: Record<string, string>, replace = true) => setParams((previous) => {
    const next = new URLSearchParams(previous);
    if (!changes.view) next.set('view', 'timeline');
    for (const [key, value] of Object.entries(changes)) {
      if (value) next.set(key, value);
      else next.delete(key);
    }
    return next;
  }, { replace });
  const clear = () => update(Object.fromEntries(FILTER_KEYS.map((key) => [key, ''])));
  const records = (query.data?.items ?? []).filter((item) => item.type !== 'decision' || query.data?.decisionsAvailable);
  const items = records.filter((item) => matchesInvestigation(item, filters));
  const index = selection?.filter === filterKey ? items.findIndex((item) => rowIdentity(item) === selection.id) : -1;
  const selected = items[index];
  const select = (item: ProbeTimelineItem) => setSelection({ filter: filterKey, id: rowIdentity(item) });
  const tokenMap = useMemo(() => new Map(tokens.map((item) => [item.value, item])), [tokens]);
  const tokenLabel = (id: number) => tokenMap.get(id)?.name ?? t('runtime:timeline.unknownToken', { id });
  const protocol = (item: ProbeTimelineItem) => {
    const pair = timelineProtocolPair(item);
    return pair ? t('runtime:timeline.protocolChain', { client: enumLabel('protocol', pair.client), upstream: enumLabel('protocol', pair.upstream) }) : enumLabel('protocol', item.protocol || item.clientProtocol);
  };
  const result = (item: ProbeTimelineItem) => item.type === 'decision' ? enumLabel('decision', item.decision) : enumLabel('probe', item.status);
  const resultTag = (item: ProbeTimelineItem) => <Tag color={item.status && item.type !== 'decision' ? businessColor(probeBusinessState(item.status)) : undefined}>{result(item)}</Tag>;
  const count = (value?: number) => value == null ? DASH : formatNumber(value, locale);
  const hasFilters = FILTER_KEYS.some((key) => params.has(key));
  const invalidToken = Boolean(rawToken && rawToken !== '0' && tokenId === null);
  const invalidLimit = Boolean(rawLimit && (!parsedLimit || parsedLimit > 200));

  return <section className="mh-dp-panel">
    <Card size="small" title={t('runtime:workbench.investigation')} variant="borderless">
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('runtime:workbench.windowHint')}</Typography.Text>
        <Flex wrap gap="small" align="center">
          <Segmented aria-label={t('common:field.type')} value={filters.kind || 'all'} options={[
            { value: 'all', label: t('runtime:workbench.allKinds') },
            ...['event', 'decision'].map((value) => ({ value, label: enumLabel('kind', value), disabled: value === 'decision' && query.data?.decisionsAvailable === false })),
          ]} onChange={(value) => update({ kind: value === 'all' ? '' : value, timelineOutcome: '', ...(value === 'decision' ? { timelineModel: '', timelineProtocol: '' } : {}) })} />
          <Select className="w-64" showSearch optionFilterProp="label" loading={tokensLoading} allowClear value={tokenId ?? undefined} options={tokens} aria-label={t('runtime:timeline.tokenFilter')} placeholder={t('runtime:timeline.tokenPlaceholder')} onChange={(value) => update({ tokenId: value ? String(value) : '' })} />
          <Select className="w-48" allowClear disabled={filters.kind === 'decision'} value={filters.outcome || undefined} aria-label={t('runtime:timeline.result')} placeholder={t('runtime:workbench.allResults')} options={['attention', 'passed', 'pending', 'retry', 'failed'].map((value) => ({ value, label: value === 'attention' ? t('runtime:matrix.attention') : enumLabel('probe', value) }))} onChange={(value) => update({ timelineOutcome: value || '' })} />
          <Select aria-label={t('runtime:timeline.limitFilter')} value={limit} options={[...new Set([25, 50, 100, 200, limit])].sort((a, b) => a - b).map((value) => ({ value, label: t('runtime:workbench.windowSize', { count: value }) }))} onChange={(value) => update({ limit: String(value) })} />
          {hasFilters && <Button type="link" onClick={clear}>{t('common:action.clearFilters')}</Button>}
        </Flex>
        {filters.model || filters.protocol ? <Flex wrap gap="small">
          {filters.model && <Tag closable onClose={() => update({ timelineModel: '' })}>{filters.model}</Tag>}
          {filters.protocol && <Tag closable onClose={() => update({ timelineProtocol: '' })}>{enumLabel('protocol', filters.protocol)}</Tag>}
        </Flex> : null}
      </Flex>
    </Card>
    <div className="mh-dp-table-scroll is-scrollable">
      <Flex vertical gap="small">
        {invalidToken && <Alert type="warning" showIcon message={t('runtime:timeline.invalidToken')} />}
        {invalidLimit && <Alert type="warning" showIcon message={t('runtime:timeline.invalidLimit')} />}
        {tokensError != null && <ErrorNotice error={tokensError} title={t('runtime:timeline.tokenOptionsErrorTitle')} onRetry={onRetryTokens} retrying={tokensLoading} />}
        {query.isError && <ErrorNotice error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />}
        {query.data?.decisionsAvailable === false && <Alert type="warning" showIcon message={t('runtime:timeline.decisionsUnavailableTitle')} description={t('runtime:timeline.decisionsUnavailableDescription')} />}
        {query.isLoading ? <LoadingBlock rows={6} /> : query.data && !items.length ? <EmptyGuidance
          title={hasFilters ? t('runtime:timeline.noMatchTitle') : t('runtime:timeline.emptyTitle')}
          description={hasFilters ? t('runtime:timeline.noMatchDescription') : t('runtime:timeline.emptyDescription')}
          action={<Button onClick={hasFilters ? clear : onOpenConfig}>{hasFilters ? t('common:action.clearFilters') : t('runtime:timeline.openConfig')}</Button>}
        /> : items.length ? <Row gutter={[12, 12]}>
          {(lg || !selected) && <Col xs={24} lg={10}>
            <Card size="small" title={t('runtime:workbench.queue')} extra={t('common:table.total', { total: count(items.length) })}>
              <List size="small" dataSource={items} renderItem={(item, itemIndex) => <List.Item key={itemIndex}>
                <Flex vertical gap={4} className="w-full">
                  <Flex align="center" justify="space-between" gap="small" wrap>
                    <Button data-probe-record type={item === selected ? 'primary' : 'link'} aria-pressed={item === selected} size="small" onClick={() => select(item)}>{formatShortTime(item.at, locale, timeZone)} · {enumLabel('kind', item.type)}</Button>
                    {resultTag(item)}
                  </Flex>
                  <Typography.Text strong className="mh-dp-wrap">{item.model || tokenLabel(item.tokenId)}</Typography.Text>
                  <Typography.Text type="secondary" className="mh-dp-wrap">{item.model ? t('runtime:workbench.queueContext', { key: tokenLabel(item.tokenId), protocol: protocol(item) }) : enumLabel('probeReason', item.reason)}</Typography.Text>
                </Flex>
              </List.Item>} />
            </Card>
          </Col>}
          <Col xs={24} lg={14}>
            <Card size="small" title={t('runtime:timeline.detailTitle')}>
              {selected ? <Flex vertical gap="middle">
                {!lg && <Button icon={<ArrowLeftOutlined />} onClick={() => setSelection(null)}>{t('runtime:workbench.queue')}</Button>}
                <Flex gap="small" wrap>
                  <Button size="small" disabled={index <= 0} onClick={() => select(items[index - 1]!)}>{t('runtime:workbench.newer')}</Button>
                  <Button size="small" disabled={index >= items.length - 1} onClick={() => select(items[index + 1]!)}>{t('runtime:workbench.older')}</Button>
                </Flex>
                <Flex wrap gap="small" align="center">{resultTag(selected)}<Typography.Text type="secondary">{formatDateTime(selected.at, locale, timeZone)}</Typography.Text></Flex>
                <Descriptions bordered size="small" column={1} title={t('runtime:timeline.context')} items={[
                  { key: 'key', label: t('runtime:timeline.tokenColumn'), children: tokenMap.get(selected.tokenId)?.label ?? tokenLabel(selected.tokenId) },
                  { key: 'model', label: t('common:field.model'), children: selected.model || DASH },
                  { key: 'protocol', label: t('common:field.protocol'), children: protocol(selected) },
                  { key: 'tier', label: t('runtime:timeline.tierColumn'), children: enumLabel('tier', selected.tier) },
                ]} />
                <Descriptions bordered size="small" column={1} title={t('runtime:timeline.diagnostics')} items={selected.type === 'decision' ? [
                  { key: 'reason', label: t('common:field.reason'), children: enumLabel('probeReason', selected.reason) },
                ] : [
                  { key: 'http', label: t('runtime:timeline.httpStatus'), children: count(selected.httpStatus) },
                  { key: 'duration', label: t('runtime:timeline.durationMs'), children: count(selected.durationMs) },
                  { key: 'class', label: t('runtime:timeline.failureClassColumn'), children: enumLabel('failureClass', selected.failureClass) },
                  { key: 'code', label: t('runtime:timeline.errorCode'), children: <ErrorCodeValue code={selected.errorCode} /> },
                ]} />
                {selected.tokenId > 0 && <Flex gap="small" wrap>
                  {tokenId !== selected.tokenId && <Button onClick={() => update({ tokenId: String(selected.tokenId) })}>{t('runtime:timeline.filterToKey')}</Button>}
                  <Button onClick={() => update({ view: 'config', token: String(selected.tokenId) }, false)}>{t('runtime:workbench.configureKey')}</Button>
                </Flex>}
              </Flex> : <EmptyGuidance title={t('runtime:workbench.selectRecord')} description={t('runtime:workbench.selectRecordHint')} />}
            </Card>
          </Col>
        </Row> : null}
      </Flex>
    </div>
  </section>;
}
