import { useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button, Input, InputNumber, Select, Table, Tag, Tooltip } from 'antd';
import type { TableProps } from 'antd';
import { SearchOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import type { ProbeFlowMatrixRow } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { EmptyGuidance, ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { useFormatLocale, useTableBodyHeight } from './runtimeFormat';

// FR-UI-004 / FR-UI-019: matrix filters live in the URL; rows keep the backend sort order.
// FR-UX-019: the matrix is a full-height panel: stat bar, quick filters, the only scrolling
// table body of the page, and an always-visible footer that owns paging.
const MATRIX_PAGE_SIZE = 20;
const MATRIX_PAGE_SIZES = [10, 20, 50, 100] as const;
const MATRIX_QUERY_PARAM = 'matrixQ';
const MATRIX_SCROLL_X = 780;

interface ProbeMatrixProps {
  onOpenConfig: () => void;
}

export function ProbeMatrix({ onOpenConfig }: ProbeMatrixProps) {
  const { t } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const { timeZone } = useRuntime();
  const [searchParams, setSearchParams] = useSearchParams();
  const search = searchParams.get(MATRIX_QUERY_PARAM) ?? '';
  const trimmedSearch = search.trim();
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(MATRIX_PAGE_SIZE);
  const [protocolFilter, setProtocolFilter] = useState<string | null>(null);
  const [jumpDraft, setJumpDraft] = useState('');
  const { ref: tableScrollRef, height: tableBodyHeight } = useTableBodyHeight();

  const query = useQuery({
    queryKey: ['probe-flow', 'matrix'],
    queryFn: api.probeFlowMatrix,
  });

  const rows = query.data?.rows ?? [];

  const searchFilteredRows = useMemo(() => {
    if (!trimmedSearch) return rows;
    const needle = trimmedSearch.toLowerCase();
    return rows.filter(
      (row) =>
        row.model.toLowerCase().includes(needle) || row.protocol.toLowerCase().includes(needle),
    );
  }, [rows, trimmedSearch]);

  const protocols = useMemo(() => {
    const counts = new Map<string, number>();
    for (const row of searchFilteredRows) {
      counts.set(row.protocol, (counts.get(row.protocol) ?? 0) + 1);
    }
    return [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));
  }, [searchFilteredRows]);

  const filteredRows = useMemo(() => {
    if (!protocolFilter) return searchFilteredRows;
    return searchFilteredRows.filter((row) => row.protocol === protocolFilter);
  }, [searchFilteredRows, protocolFilter]);

  useEffect(() => {
    setPage(1);
  }, [trimmedSearch, protocolFilter, pageSize]);

  const total = filteredRows.length;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const pagedRows = useMemo(
    () => filteredRows.slice((safePage - 1) * pageSize, safePage * pageSize),
    [filteredRows, safePage, pageSize],
  );

  useEffect(() => {
    setJumpDraft('');
  }, [safePage, pageSize]);

  const updateSearch = (value: string) => {
    const nextValue = value.trim();
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        if (nextValue) next.set(MATRIX_QUERY_PARAM, nextValue);
        else next.delete(MATRIX_QUERY_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    setPage(Math.min(Math.max(1, parsed), pageCount));
  };

  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };

  const totals = useMemo(() => {
    const sum = { total: 0, passed: 0, failed: 0, retry: 0, pending: 0 };
    for (const row of filteredRows) {
      sum.total += row.total;
      sum.passed += row.passed;
      sum.failed += row.failed;
      sum.retry += row.retry;
      sum.pending += row.pending;
    }
    return sum;
  }, [filteredRows]);

  const hasFilters = trimmedSearch !== '' || protocolFilter !== null;

  const columns: TableProps<ProbeFlowMatrixRow>['columns'] = [
    {
      title: t('common:field.model'),
      dataIndex: 'model',
      key: 'model',
      width: 220,
      render: (value: string) =>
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
      dataIndex: 'protocol',
      key: 'protocol',
      width: 120,
      render: (value: string) => <span className="mh-dp-wrap">{enumLabel('protocol', value)}</span>,
    },
    {
      title: t('runtime:matrix.total'),
      dataIndex: 'total',
      key: 'total',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: enumLabel('probe', 'passed'),
      dataIndex: 'passed',
      key: 'passed',
      width: 88,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: enumLabel('probe', 'failed'),
      dataIndex: 'failed',
      key: 'failed',
      width: 88,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: enumLabel('probe', 'retry'),
      dataIndex: 'retry',
      key: 'retry',
      width: 88,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: enumLabel('probe', 'pending'),
      dataIndex: 'pending',
      key: 'pending',
      width: 86,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
  ];

  const body = query.isLoading ? (
    <LoadingBlock rows={5} />
  ) : rows.length === 0 ? (
    <EmptyGuidance
      title={t('runtime:matrix.emptyTitle')}
      description={t('runtime:matrix.emptyDescription')}
      action={
        <Button size="small" onClick={onOpenConfig}>
          {t('runtime:matrix.openConfig')}
        </Button>
      }
    />
  ) : filteredRows.length === 0 ? (
    <EmptyGuidance
      title={t('runtime:matrix.noMatchTitle')}
      description={t('runtime:matrix.noMatchDescription')}
      action={
        <Button
          size="small"
          onClick={() => {
            updateSearch('');
            setProtocolFilter(null);
          }}
        >
          {t('common:action.clearFilters')}
        </Button>
      }
    />
  ) : (
    <Table<ProbeFlowMatrixRow>
      className="mh-dp-table"
      rowKey={(row) => `${row.model}::${row.protocol}`}
      size="small"
      tableLayout="fixed"
      columns={columns}
      dataSource={pagedRows}
      loading={query.isFetching}
      scroll={{ x: MATRIX_SCROLL_X, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
      pagination={false}
    />
  );

  return (
    <>
      <section className="mh-dp-filters">
        <div className="mh-dp-toolbar">
          <Input
            allowClear
            size="small"
            className="w-64"
            value={search}
            prefix={<SearchOutlined />}
            placeholder={t('runtime:matrix.searchPlaceholder')}
            aria-label={t('runtime:matrix.searchLabel')}
            onChange={(event) => updateSearch(event.target.value)}
          />
          <div className="mh-dp-toolbar-right">
            <Tooltip title={t('runtime:matrix.countHint')}>
              <span className="mh-dp-count-pill">
                {t('common:table.total', { total: formatNumber(total, locale) })}
              </span>
            </Tooltip>
          </div>
        </div>

        {hasFilters ? (
          <div className="mh-dp-chips">
            <div className="mh-dp-filter-tags">
              {trimmedSearch ? (
                <Tag
                  closable
                  className="mh-dp-filter-tag"
                  onClose={() => updateSearch('')}
                >
                  {`${t('runtime:matrix.searchLabel')}: ${trimmedSearch}`}
                </Tag>
              ) : null}
              {protocolFilter ? (
                <Tag
                  closable
                  className="mh-dp-filter-tag"
                  onClose={() => setProtocolFilter(null)}
                >
                  {`${t('common:field.protocol')}: ${enumLabel('protocol', protocolFilter)}`}
                </Tag>
              ) : null}
            </div>
            <Button
              type="link"
              size="small"
              onClick={() => {
                updateSearch('');
                setProtocolFilter(null);
              }}
            >
              {t('common:action.clearFilters')}
            </Button>
          </div>
        ) : null}

        {query.isError ? (
          <div className="mh-dp-toolbar-errors">
            <ErrorNotice
              error={query.error}
              onRetry={() => {
                void query.refetch();
              }}
              retrying={query.isFetching}
            />
          </div>
        ) : null}
      </section>

      <section className="mh-dp-panel">
        <div className={`mh-dp-statbar${query.isFetching ? ' is-loading' : ''}`}>
          <span className="mh-dp-stat">
            <span>{t('runtime:matrix.rowCount')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">{formatNumber(total, locale)}</b>
          </span>
          <span className="mh-dp-stat">
            <span>{t('runtime:matrix.total')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">
              {formatNumber(totals.total, locale)}
            </b>
          </span>
          <span className="mh-dp-stat">
            <span>{enumLabel('probe', 'passed')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">
              {formatNumber(totals.passed, locale)}
            </b>
          </span>
          <span className="mh-dp-stat">
            <span>{enumLabel('probe', 'failed')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">
              {formatNumber(totals.failed, locale)}
            </b>
          </span>
          <span className="mh-dp-stat">
            <span>{enumLabel('probe', 'retry')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">
              {formatNumber(totals.retry, locale)}
            </b>
          </span>
          <span className="mh-dp-stat">
            <span>{enumLabel('probe', 'pending')}</span>
            <b className="mh-dp-stat-value mh-dp-numeric">
              {formatNumber(totals.pending, locale)}
            </b>
          </span>
          {query.data ? (
            <span className="mh-dp-statbar-meta">
              {t('runtime:overview.generatedAt', {
                at: formatDateTime(query.data.generatedAt, locale, timeZone),
              })}
            </span>
          ) : null}
        </div>

        {protocols.length > 1 ? (
          <div className="mh-dp-quickfilters">
            <div className="mh-dp-quickgroup">
              <span className="mh-dp-quicklabel">{t('common:field.protocol')}</span>
              {protocols.map(([protocol, count]) => (
                <button
                  key={protocol}
                  type="button"
                  className={`mh-dp-chip${protocolFilter === protocol ? ' is-active' : ''}`}
                  aria-pressed={protocolFilter === protocol}
                  onClick={() =>
                    setProtocolFilter((current) => (current === protocol ? null : protocol))
                  }
                >
                  <span>{enumLabel('protocol', protocol)}</span>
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
                options={MATRIX_PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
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
    </>
  );
}
