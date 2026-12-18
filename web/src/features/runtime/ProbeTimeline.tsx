import { useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Button,
  Descriptions,
  Drawer,
  Flex,
  InputNumber,
  Select,
  Table,
  Tag,
  Tooltip,
} from 'antd';
import { RightOutlined } from '@ant-design/icons';
import type { TableProps } from 'antd';
import { api } from '@/api/endpoints';
import type { ProbeTimelineItem } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDate, formatDateTime, formatNumber, formatShortTime } from '@/lib/format';
import { businessColor, enumLabel, probeBusinessState } from '@/lib/status';
import { useColumnSettings } from '@/components/useColumnSettings';
import {
  EmptyGuidance,
  ErrorCodeValue,
  ErrorNotice,
  LoadingBlock,
} from './RuntimeStateBlocks';
import { parsePositiveInt, useFormatLocale, useTableBodyHeight } from './runtimeFormat';
import { timelineProtocolPair } from './probe-display';
import type { TokenOption } from './types';
import { ConclusionBand } from '../cost/report-parts';

// FR-UI-019 / FR-POOL-034: timeline merges probe events and decisions; filters stay in the URL.
// FR-UX-019: one full-height panel whose table body is the only scroll container of the page.
const TIMELINE_PAGE_SIZE = 20;
const TIMELINE_PAGE_SIZES = [10, 20, 50, 100] as const;
const DEFAULT_TIMELINE_LIMIT = 50;
const TIMELINE_SCROLL_X = 1180;

interface ProbeTimelineProps {
  tokens: TokenOption[];
  tokensLoading: boolean;
  tokensError: unknown;
  onRetryTokens: () => void;
  onOpenConfig: () => void;
}

function parseTimelineLimit(raw: string | null): { value: number; invalid: boolean } {
  if (raw === null || raw === '') return { value: DEFAULT_TIMELINE_LIMIT, invalid: false };
  if (!/^\d+$/.test(raw)) return { value: DEFAULT_TIMELINE_LIMIT, invalid: true };
  const value = Number(raw);
  if (!Number.isSafeInteger(value) || value < 1 || value > 200) {
    return { value: DEFAULT_TIMELINE_LIMIT, invalid: true };
  }
  return { value, invalid: false };
}

export function ProbeTimeline({
  tokens,
  tokensLoading,
  tokensError,
  onRetryTokens,
  onOpenConfig,
}: ProbeTimelineProps) {
  const { t } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const { timeZone } = useRuntime();
  const [searchParams, setSearchParams] = useSearchParams();
  const rawTokenId = searchParams.get('tokenId');
  const tokenId = parsePositiveInt(rawTokenId);
  // The backend treats tokenId=0 as "no filter"; keep that URL form without warning.
  const tokenIdInvalid =
    rawTokenId !== null && rawTokenId !== '' && rawTokenId !== '0' && tokenId === null;
  const parsedLimit = parseTimelineLimit(searchParams.get('limit'));
  const limit = parsedLimit.value;
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(TIMELINE_PAGE_SIZE);
  const kindFilter = searchParams.get('kind');
  const [limitDraft, setLimitDraft] = useState<number | null>(limit);
  const [jumpDraft, setJumpDraft] = useState('');
  const [selected, setSelected] = useState<ProbeTimelineItem | null>(null);
  const { ref: tableScrollRef, height: tableBodyHeight } = useTableBodyHeight();

  useEffect(() => {
    setLimitDraft(limit);
  }, [limit]);

  const updateParams = (mutate: (next: URLSearchParams) => void) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        mutate(next);
        return next;
      },
      { replace: true },
    );
  };

  const setTokenFilter = (value: number | null) => {
    updateParams((next) => {
      next.set('view', 'timeline');
      if (value === null) next.delete('tokenId');
      else next.set('tokenId', String(value));
    });
  };

  const setLimitFilter = (value: number | null) => {
    updateParams((next) => {
      next.set('view', 'timeline');
      if (value === null) next.delete('limit');
      else next.set('limit', String(value));
    });
  };

  const setKindFilter = (value: string | null) => {
    updateParams((next) => {
      next.set('view', 'timeline');
      if (value === null) next.delete('kind');
      else next.set('kind', value);
    });
  };

  const clearFilters = () => {
    updateParams((next) => {
      next.delete('tokenId');
      next.delete('limit');
      next.delete('kind');
      next.set('view', 'timeline');
    });
  };

  const handleLimitChange = (value: number | null) => {
    setLimitDraft(value);
  };

  const handleLimitBlur = () => {
    if (limitDraft === null) {
      setLimitFilter(null);
      setLimitDraft(DEFAULT_TIMELINE_LIMIT);
      return;
    }
    if (!Number.isInteger(limitDraft) || limitDraft < 1 || limitDraft > 200) {
      setLimitDraft(limit);
    } else if (limitDraft !== limit) {
      setLimitFilter(limitDraft);
    }
  };

  const query = useQuery({
    queryKey: ['probe-flow', 'timeline', tokenId ?? 0, limit],
    queryFn: () => api.probeFlowTimeline({ limit, tokenId: tokenId ?? undefined }),
  });

  const tokenById = useMemo(() => new Map(tokens.map((token) => [token.value, token])), [tokens]);

  const tokenLabel = (id: number, includeId: boolean) => {
    const token = tokenById.get(id);
    if (!token) return t('runtime:timeline.unknownToken', { id });
    if (!includeId) return token.name;
    return t('runtime:timeline.tokenWithId', { name: token.name, id });
  };

  const data = query.data;

  const items = useMemo(() => {
    if (!data) return [];
    if (data.decisionsAvailable) return data.items;
    return data.items.filter((item) => item.type !== 'decision');
  }, [data]);

  const kindCounts = useMemo(() => {
    const counts = new Map<string, number>();
    for (const item of items) counts.set(item.type, (counts.get(item.type) ?? 0) + 1);
    return [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));
  }, [items]);

  const filteredItems = useMemo(() => {
    if (!kindFilter) return items;
    return items.filter((item) => item.type === kindFilter);
  }, [items, kindFilter]);

  useEffect(() => {
    setPage(1);
  }, [tokenId, limit, kindFilter, pageSize]);

  const total = filteredItems.length;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const pagedItems = useMemo(
    () => filteredItems.slice((safePage - 1) * pageSize, safePage * pageSize),
    [filteredItems, safePage, pageSize],
  );

  useEffect(() => {
    setJumpDraft('');
  }, [safePage, pageSize]);

  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    setPage(Math.min(Math.max(1, parsed), pageCount));
  };

  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };

  const hasDecisionRows = items.some((item) => item.type === 'decision');
  const resultText = (item: ProbeTimelineItem) => item.type === 'decision'
    ? enumLabel('decision', item.decision)
    : enumLabel('probe', item.status);
  const resultTag = (item: ProbeTimelineItem) => (
    <Tag color={item.status && item.type !== 'decision' ? businessColor(probeBusinessState(item.status)) : undefined}>
      {resultText(item)}
    </Tag>
  );

  // FR-POOL-024: conversion probe events carry clientProtocol and show "client → upstream";
  // native events leave it empty and keep the single protocol label.
  const protocolText = (clientProtocol?: string, upstreamProtocol?: string): string => {
    const pair = timelineProtocolPair({ clientProtocol, protocol: upstreamProtocol });
    if (pair) {
      return t('runtime:timeline.protocolChain', {
        client: enumLabel('protocol', pair.client),
        upstream: enumLabel('protocol', pair.upstream),
      });
    }
    return enumLabel('protocol', clientProtocol || upstreamProtocol);
  };

  const columns: TableProps<ProbeTimelineItem>['columns'] = [
    {
      title: t('common:field.time'),
      dataIndex: 'at',
      key: 'at',
      width: 96,
      render: (value: string) => (
        <Tooltip title={formatDateTime(value, locale, timeZone)}>
          <time className="mh-dp-time" dateTime={value}>
            {formatShortTime(value, locale, timeZone)}
            <span className="mh-dp-time-date">{formatDate(value, locale, timeZone)}</span>
          </time>
        </Tooltip>
      ),
    },
    {
      title: t('common:field.type'),
      dataIndex: 'type',
      key: 'type',
      width: 72,
      render: (value: string) => <span className="mh-dp-wrap">{enumLabel('kind', value)}</span>,
    },
    {
      title: t('runtime:timeline.tokenColumn'),
      dataIndex: 'tokenId',
      key: 'tokenId',
      width: 150,
      render: (value: number) => {
        const label = tokenLabel(value, false);
        return (
          <Tooltip title={tokenLabel(value, true)}>
            <span className="mh-dp-wrap">{label}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('common:field.model'),
      dataIndex: 'model',
      key: 'model',
      width: 160,
      render: (value: string | undefined) =>
        value ? (
          <Tooltip title={value}>
            <span className="mh-dp-wrap">{value}</span>
          </Tooltip>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('common:field.protocol'),
      key: 'protocol',
      width: 150,
      render: (_value, item) => {
        const text = protocolText(item.clientProtocol, item.protocol);
        return text ? (
          <Tooltip title={text}>
            <span className="mh-dp-wrap">{text}</span>
          </Tooltip>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        );
      },
    },
    {
      title: t('runtime:timeline.tierColumn'),
      dataIndex: 'tier',
      key: 'tier',
      width: 96,
      render: (value: string | undefined) =>
        value ? (
          <span className="mh-dp-wrap">{enumLabel('tier', value)}</span>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('runtime:timeline.result'),
      key: 'status',
      width: 132,
      render: (_value, item) => resultTag(item),
    },
    {
      title: t('runtime:timeline.durationMs'),
      dataIndex: 'durationMs',
      key: 'duration',
      align: 'right',
      width: 100,
      render: (value: number | undefined) => <span className="mh-dp-numeric">{value == null ? DASH : formatNumber(value, locale)}</span>,
    },
    {
      title: t('common:field.reason'),
      dataIndex: 'reason',
      key: 'reason',
      width: 132,
      render: (value: string | undefined) =>
        value ? (
          <Tooltip title={enumLabel('probeReason', value)}>
            <span className="mh-dp-wrap">{enumLabel('probeReason', value)}</span>
          </Tooltip>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('runtime:timeline.failureClassColumn'),
      dataIndex: 'failureClass',
      key: 'failureClass',
      width: 104,
      render: (value: string | undefined) =>
        value ? (
          <span className="mh-dp-wrap">{enumLabel('failureClass', value)}</span>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
  ];

  // FR-UX-013: the timeline table is wider than eight columns, so it offers a column picker.
  const timelineColumns = useColumnSettings<ProbeTimelineItem>('runtime-timeline', columns);

  const selectedToken = selected ? tokenById.get(selected.tokenId) : undefined;

  const hasUrlFilters = searchParams.has('tokenId') || searchParams.has('limit');

  const body = query.isLoading ? (
    <LoadingBlock rows={6} />
  ) : !data ? null : items.length === 0 ? (
    tokenId !== null ? (
      <EmptyGuidance
        title={t('runtime:timeline.noMatchTitle')}
        description={t('runtime:timeline.noMatchDescription')}
        action={
          <Button size="small" onClick={() => setTokenFilter(null)}>
            {t('common:action.clearFilters')}
          </Button>
        }
      />
    ) : (
      <EmptyGuidance
        title={t('runtime:timeline.emptyTitle')}
        description={t('runtime:timeline.emptyDescription')}
        action={
          <Button size="small" onClick={onOpenConfig}>
            {t('runtime:timeline.openConfig')}
          </Button>
        }
      />
    )
  ) : filteredItems.length === 0 ? (
    <EmptyGuidance
      title={t('runtime:timeline.noMatchTitle')}
      description={t('runtime:timeline.noMatchDescription')}
      action={
        <Button size="small" onClick={() => setKindFilter(null)}>
          {t('common:action.clearFilters')}
        </Button>
      }
    />
  ) : (
    <Table<ProbeTimelineItem>
      className="mh-dp-table"
      rowKey={(item, index) =>
        `${item.type}-${item.at}-${item.tokenId}-${item.model ?? ''}-${item.clientProtocol ?? ''}-${item.protocol ?? ''}-${index ?? 0}`
      }
      size="small"
      tableLayout="fixed"
      columns={[
        ...timelineColumns.columns,
        {
          key: 'details',
          width: 92,
          fixed: 'right',
          render: (_value, item) => (
            <Button type="link" size="small" icon={<RightOutlined />} aria-label={t('runtime:timeline.rowLabel', {
              type: enumLabel('kind', item.type), at: formatDateTime(item.at, locale, timeZone),
            })} onClick={(event) => {
              event.stopPropagation();
              setSelected(item);
            }}>
              {t('runtime:timeline.openDetail')}
            </Button>
          ),
        },
      ]}
      dataSource={pagedItems}
      loading={query.isFetching}
      scroll={{ x: TIMELINE_SCROLL_X, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
      rowClassName={(item) => `mh-dp-row${selected === item ? ' is-selected' : ''}`}
      onRow={(item) => ({
        onClick: () => setSelected(item),
      })}
      pagination={false}
    />
  );

  return (
    <>
      <section className="mh-dp-filters">
        <div className="mh-dp-toolbar">
          <Select
            allowClear
            showSearch
            size="small"
            className="w-64"
            optionFilterProp="label"
            loading={tokensLoading}
            options={tokens}
            value={tokenId ?? undefined}
            placeholder={t('runtime:timeline.tokenPlaceholder')}
            notFoundContent={tokensLoading ? t('common:state.loading') : t('common:table.empty')}
            aria-label={t('runtime:timeline.tokenFilter')}
            onChange={(value: number | undefined) => setTokenFilter(value ?? null)}
          />
          <span className="mh-dp-page-size">
            <span>{t('runtime:timeline.limitFilter')}</span>
            <InputNumber
              size="small"
              className="mh-dp-page-jump"
              min={1}
              max={200}
              step={1}
              precision={0}
              changeOnWheel={false}
              value={limitDraft}
              aria-label={t('runtime:timeline.limitFilter')}
              onChange={handleLimitChange}
              onBlur={handleLimitBlur}
              onPressEnter={(event) => event.currentTarget.blur()}
            />
          </span>
          <div className="mh-dp-toolbar-right">
            <Tooltip title={t('runtime:timeline.countHint')}>
              <span className="mh-dp-count-pill">
                {t('common:table.total', { total: formatNumber(total, locale) })}
              </span>
            </Tooltip>
            {timelineColumns.control}
          </div>
        </div>

        {hasUrlFilters || kindFilter ? (
          <div className="mh-dp-chips">
            <div className="mh-dp-filter-tags">
              {tokenId !== null ? (
                <Tag closable className="mh-dp-filter-tag" onClose={() => setTokenFilter(null)}>
                  {`${t('runtime:timeline.tokenFilter')}: ${tokenLabel(tokenId, true)}`}
                </Tag>
              ) : null}
              {searchParams.has('limit') ? (
                <Tag
                  closable
                  className="mh-dp-filter-tag"
                  onClose={() => setLimitFilter(null)}
                >
                  {`${t('runtime:timeline.limitFilter')}: ${formatNumber(limit, locale)}`}
                </Tag>
              ) : null}
              {kindFilter ? (
                <Tag closable className="mh-dp-filter-tag" onClose={() => setKindFilter(null)}>
                  {`${t('common:field.type')}: ${enumLabel('kind', kindFilter)}`}
                </Tag>
              ) : null}
            </div>
            <Button
              type="link"
              size="small"
              onClick={clearFilters}
            >
              {t('common:action.clearFilters')}
            </Button>
          </div>
        ) : null}

        {tokensError || tokenIdInvalid || parsedLimit.invalid || query.isError ? (
          <div className="mh-dp-toolbar-errors">
            {tokensError ? (
              <ErrorNotice
                title={t('runtime:timeline.tokenOptionsErrorTitle')}
                error={tokensError}
                onRetry={onRetryTokens}
                retrying={tokensLoading}
              />
            ) : null}

            {tokenIdInvalid ? (
              <Alert
                type="warning"
                showIcon
                message={t('runtime:timeline.invalidToken')}
                action={
                  <Button size="small" onClick={() => setTokenFilter(null)}>
                    {t('runtime:timeline.clearInvalidFilter')}
                  </Button>
                }
              />
            ) : null}

            {parsedLimit.invalid ? (
              <Alert
                type="warning"
                showIcon
                message={t('runtime:timeline.invalidLimit')}
                action={
                  <Button size="small" onClick={() => setLimitFilter(null)}>
                    {t('runtime:timeline.clearInvalidFilter')}
                  </Button>
                }
              />
            ) : null}

            {query.isError ? (
              <ErrorNotice
                error={query.error}
                onRetry={() => {
                  void query.refetch();
                }}
                retrying={query.isFetching}
              />
            ) : null}
          </div>
        ) : null}
      </section>

      {data && !data.decisionsAvailable ? (
        // GAP-M0-10: decisions are unavailable and must be explained, not replaced with fake rows.
        <Alert
          type="warning"
          showIcon
          message={t('runtime:timeline.decisionsUnavailableTitle')}
          description={t('runtime:timeline.decisionsUnavailableDescription')}
        />
      ) : null}
      {data && data.decisionsAvailable && items.length > 0 && !hasDecisionRows ? (
        <Alert type="info" showIcon message={t('runtime:timeline.noDecisions')} />
      ) : null}

      <section className="mh-dp-panel">
        {/* DEC-017: the timeline conclusions are the shared conclusion-card band. */}
        <ConclusionBand
          loading={query.isFetching}
          items={[
            { key: 'rowCount', label: t('runtime:timeline.rowCount'), value: formatNumber(total, locale) },
            ...kindCounts.map(([kind, count]) => ({
              key: kind,
              label: enumLabel('kind', kind),
              value: formatNumber(count, locale),
            })),
          ]}
          meta={
            data ? (
              <span className="mh-dp-status">
                <i className={`mh-dp-dot is-${data.decisionsAvailable ? 'success' : 'warning'}`} />
                {data.decisionsAvailable
                  ? t('runtime:overview.decisionsReadable')
                  : t('runtime:overview.decisionsUnreadable')}
              </span>
            ) : undefined
          }
        />

        {kindCounts.length > 1 || kindFilter ? (
          <div className="mh-dp-quickfilters">
            <div className="mh-dp-quickgroup">
              <span className="mh-dp-quicklabel">{t('common:field.type')}</span>
              {kindCounts.map(([kind, count]) => (
                <button
                  key={kind}
                  type="button"
                  className={`mh-dp-chip${kindFilter === kind ? ' is-active' : ''}`}
                  aria-pressed={kindFilter === kind}
                  onClick={() => setKindFilter(kindFilter === kind ? null : kind)}
                >
                  <span>{enumLabel('kind', kind)}</span>
                  <span className="mh-dp-chip-count">{formatNumber(count, locale)}</span>
                </button>
              ))}
            </div>
          </div>
        ) : null}

        <div className="mh-dp-table-scroll" ref={tableScrollRef}>
          {body}
        </div>

        <div className="mh-dp-table-footer">
          <span className="mh-dp-table-footer-summary">
            {total > 0
              ? t('runtime:footer.summary', {
                  total: formatNumber(total, locale),
                  start: formatNumber(rangeStart, locale),
                  end: formatNumber(rangeEnd, locale),
                })
              : t('runtime:footer.empty', { total: formatNumber(0, locale) })}
          </span>
          <div className="mh-dp-table-footer-controls">
            <span className="mh-dp-page-size">
              <span>{t('runtime:footer.pageSizePrefix')}</span>
              <Select<number>
                size="small"
                className="mh-dp-page-size-select"
                value={pageSize}
                aria-label={t('runtime:footer.pageSizeAria')}
                options={TIMELINE_PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
                onChange={(nextSize) => setPageSize(nextSize)}
              />
              <span>{t('runtime:footer.pageSizeSuffix')}</span>
            </span>
            <span className="mh-dp-page-jump-wrap">
              <span>{t('runtime:footer.jumpPrefix')}</span>
              <InputNumber
                size="small"
                controls={false}
                className="mh-dp-page-jump"
                min={1}
                max={pageCount}
                value={jumpDraft === '' ? null : Number(jumpDraft)}
                aria-label={t('runtime:footer.jumpAria')}
                onChange={(value) =>
                  setJumpDraft(value === null || value === undefined ? '' : String(value))
                }
                onPressEnter={submitJump}
              />
              <span>{t('runtime:footer.jumpSuffix')}</span>
            </span>
            <Button
              size="small"
              disabled={safePage <= 1 || query.isFetching || total === 0}
              onClick={() => goToPage(safePage - 1)}
            >
              {t('runtime:footer.prev')}
            </Button>
            <Button
              size="small"
              disabled={safePage >= pageCount || query.isFetching || total === 0}
              onClick={() => goToPage(safePage + 1)}
            >
              {t('runtime:footer.next')}
            </Button>
            <span className="mh-dp-page-indicator">
              {t('runtime:footer.pageIndicator', {
                page: formatNumber(safePage, locale),
                pages: formatNumber(pageCount, locale),
              })}
            </span>
          </div>
        </div>
      </section>

      <Drawer
        open={selected !== null}
        title={t('runtime:timeline.detailTitle')}
        size="large"
        className="max-w-full"
        onClose={() => setSelected(null)}
        extra={selected && selected.tokenId > 0 && tokenId !== selected.tokenId ? (
          <Button size="small" onClick={() => {
            setTokenFilter(selected.tokenId);
            setSelected(null);
          }}>{t('runtime:timeline.filterToKey')}</Button>
        ) : null}
      >
        {selected ? (
          <Flex vertical gap="large">
            <Flex align="center" wrap gap="small">
              {resultTag(selected)}
              <Tag>{enumLabel('kind', selected.type)}</Tag>
              <time className="mh-dp-secondary" dateTime={selected.at}>{formatDateTime(selected.at, locale, timeZone)}</time>
            </Flex>
            <Descriptions title={t('runtime:timeline.context')} bordered size="small" column={{ xs: 1, sm: 2 }} items={[
              { key: 'token', span: 'filled', label: t('runtime:timeline.tokenColumn'), children: selectedToken
                ? t('runtime:timeline.keyContext', { path: selectedToken.label, id: selected.tokenId })
                : tokenLabel(selected.tokenId, true) },
              { key: 'model', span: 'filled', label: t('common:field.model'), children: selected.model || DASH },
              { key: 'protocol', label: t('common:field.protocol'), children: protocolText(selected.clientProtocol, selected.protocol) },
              { key: 'tier', label: t('runtime:timeline.tierColumn'), children: enumLabel('tier', selected.tier) },
            ]} />
            <Descriptions title={t('runtime:timeline.diagnostics')} bordered size="small" column={{ xs: 1, sm: 2 }} items={selected.type === 'decision' ? [
              { key: 'reason', span: 'filled', label: t('common:field.reason'), children: enumLabel('probeReason', selected.reason) },
            ] : [
              { key: 'http', label: t('runtime:timeline.httpStatus'), children: selected.httpStatus == null ? DASH : formatNumber(selected.httpStatus, locale) },
              { key: 'duration', label: t('runtime:timeline.durationMs'), children: selected.durationMs == null ? DASH : formatNumber(selected.durationMs, locale) },
              { key: 'failure', label: t('runtime:timeline.failureClassColumn'), children: enumLabel('failureClass', selected.failureClass) },
              // FR-POOL-034: only the sanitized code, never an upstream error message.
              { key: 'error', label: t('runtime:timeline.errorCode'), children: <ErrorCodeValue code={selected.errorCode} /> },
            ]} />
          </Flex>
        ) : null}
      </Drawer>
    </>
  );
}
