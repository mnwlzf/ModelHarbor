import { useEffect, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button, Empty, Flex, InputNumber, Select, Table, Tooltip } from 'antd';
import type { TableColumnsType } from 'antd';
import { api } from '@/api/endpoints';
import type { ConsumptionRecord } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import {
  DASH,
  formatDate,
  formatDateTime,
  formatDayKey,
  formatNumber,
  formatRateString,
  formatShortTime,
  formatUsd,
} from '@/lib/format';
import { ReportError } from './report-parts';
import { codeLabel, labelOrRaw } from './report-labels';
import type { ReportFilterController } from './use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

const RECORDS_PAGE_SIZES = [10, 20, 50, 100] as const;
const DEFAULT_RECORDS_PAGE_SIZE = 20;

const STATUS_KEYS: Record<string, string> = {
  matched: 'records.status.matched',
  pending: 'records.status.pending',
  expired: 'records.status.expired',
  unmatchable: 'records.status.unmatchable',
  detached: 'records.status.detached',
  not_applicable: 'records.status.not_applicable',
};

// FR-UX-019: status dots replace coloured tags; the raw state stays in the tooltip.
const STATUS_DOTS: Record<string, string> = {
  matched: 'success',
  pending: 'warning',
  expired: 'warning',
  unmatchable: 'warning',
  detached: 'warning',
  not_applicable: 'default',
};

const CHECK_KEYS: Record<string, string> = {
  ok: 'records.check.ok',
  incomplete: 'records.check.incomplete',
  components_mismatch: 'records.check.components_mismatch',
  rate_mismatch: 'records.check.rate_mismatch',
};

const SOURCE_KEYS: Record<string, string> = {
  actual: 'records.source.actual',
  rate_derived: 'records.source.rate_derived',
  quota_derived: 'records.source.quota_derived',
  explicit_rejection: 'records.source.explicit_rejection',
  unknown: 'records.source.unknown',
};

interface CostRecordsProps {
  controller: ReportFilterController;
}

// FR-UI-016 / FR-BILL-014: server-paginated ledger detail. Each row is one upstream
// attempt; a request ID deep-links into the request log. Unknown amounts stay "—".
// The link carries both q (the report spec's search parameter) and request (the current
// request-log page opens the detail drawer from it), so the deep link works before the
// request log adopts q.
// FR-UX-019: the table body is the only scroll container; the footer is always visible.
export default function CostRecords({ controller }: CostRecordsProps) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();
  const navigate = useNavigate();

  const pageSizeRaw = Number(controller.getExtra('PageSize'));
  const pageSize = (RECORDS_PAGE_SIZES as readonly number[]).includes(pageSizeRaw)
    ? pageSizeRaw
    : DEFAULT_RECORDS_PAGE_SIZE;
  const page = controller.page;

  const query = useQuery({
    queryKey: ['consumption', 'records', controller.query, page, pageSize],
    queryFn: () =>
      api.consumptionRecords({
        ...controller.query,
        page,
        pageSize,
      }),
    refetchInterval: 30_000,
  });

  const items = query.data?.items ?? [];
  const total = query.data?.total ?? 0;

  const [jumpDraft, setJumpDraft] = useState('');
  useEffect(() => {
    setJumpDraft('');
  }, [page, pageSize]);

  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const [tableBodyHeight, setTableBodyHeight] = useState(0);
  useEffect(() => {
    const container = tableScrollRef.current;
    if (!container || typeof ResizeObserver === 'undefined') return;
    const measure = () => {
      const header = container.querySelector('thead');
      const headerHeight = header instanceof HTMLElement ? header.getBoundingClientRect().height : 0;
      const available = container.clientHeight - headerHeight - 2;
      setTableBodyHeight(available > 0 ? Math.floor(available) : 0);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(container);
    return () => observer.disconnect();
  }, []);

  const upstreamText = (record: ConsumptionRecord): string => {
    const site = record.siteName || t('common:filter.siteFallback', { id: record.siteId });
    const account = record.accountName || t('common:filter.accountFallback', { id: record.accountId });
    const token = record.tokenName || t('common:filter.tokenFallback', { id: record.tokenId });
    return `${site} / ${account} / ${token}`;
  };

  const keyText = (record: ConsumptionRecord): string =>
    record.keyName ||
    (record.keyId > 0 ? t('common:filter.keyFallback', { id: record.keyId }) : DASH);

  const requestHref = (requestId: number): string => {
    const id = encodeURIComponent(String(requestId));
    return `/requests?q=${id}&request=${id}`;
  };

  const columns: TableColumnsType<ConsumptionRecord> = [
    {
      title: t('records.day'),
      dataIndex: 'day',
      width: 96,
      render: (value: string) => (
        <time className="mh-dp-time" dateTime={value}>
          {formatDayKey(value)}
        </time>
      ),
    },
    {
      title: t('records.matchedAt'),
      key: 'time',
      width: 100,
      render: (_, record) => {
        const value = record.matchedAt ?? record.queuedAt;
        return (
          <Tooltip title={formatDateTime(value, locale, timeZone)}>
            <time className="mh-dp-time" dateTime={value ?? undefined}>
              {formatShortTime(value, locale, timeZone)}
              <span className="mh-dp-time-date">{formatDate(value, locale, timeZone)}</span>
            </time>
          </Tooltip>
        );
      },
    },
    {
      title: t('records.request'),
      key: 'request',
      width: 96,
      render: (_, record) => (
        // FR-UI-016 / MH-SPEC-08 §5: ledger -> request detail deep link.
        <Tooltip title={t('records.requestLink', { id: record.requestId })}>
          <Link
            className="mh-dp-numeric"
            to={requestHref(record.requestId)}
            aria-label={t('records.requestLink', { id: record.requestId })}
          >
            #{record.requestId}
          </Link>
        </Tooltip>
      ),
    },
    {
      title: t('records.model'),
      dataIndex: 'model',
      width: 150,
      render: (value: string) => (value ? <span className="mh-dp-wrap">{value}</span> : DASH),
    },
    {
      title: t('records.upstream'),
      key: 'upstream',
      width: 210,
      render: (_, record) => {
        const text = upstreamText(record);
        return (
          <Tooltip title={text}>
            <span className="mh-dp-wrap">{text}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('records.key'),
      key: 'key',
      width: 130,
      render: (_, record) => {
        const text = keyText(record);
        return (
          <Tooltip title={text}>
            <span className="mh-dp-wrap">{text}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('records.statusColumn'),
      dataIndex: 'status',
      width: 140,
      render: (value: string, record) => (
        <span>
          <span className="mh-dp-status">
            <i className={`mh-dp-dot is-${STATUS_DOTS[value] ?? 'default'}`} />
            {labelOrRaw(STATUS_KEYS, value, 'cost')}
          </span>
          {record.reconcileError ? (
            <span className="mh-dp-secondary">{codeLabel(record.reconcileError)}</span>
          ) : null}
        </span>
      ),
    },
    {
      title: t('records.actual'),
      dataIndex: 'actualCostUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('records.listed'),
      dataIndex: 'listedCostUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('records.parts'),
      key: 'parts',
      width: 240,
      render: (_, record) => {
        const text = t('records.partsText', {
          input: formatUsd(record.inputCostUsd, locale),
          output: formatUsd(record.outputCostUsd, locale),
          read: formatUsd(record.cacheReadCostUsd, locale),
          write: formatUsd(record.cacheCreationCostUsd, locale),
        });
        return (
          <Tooltip title={text}>
            <span className="mh-dp-secondary">{text}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('records.rate'),
      dataIndex: 'rateMultiplier',
      width: 80,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatRateString(value, locale)}</span>,
    },
    {
      title: t('records.tokens'),
      key: 'tokens',
      width: 220,
      render: (_, record) => {
        if (record.status !== 'matched') return DASH;
        const text = t('records.tokensText', {
          input: formatNumber(record.inputTokens, locale),
          output: formatNumber(record.outputTokens, locale),
          read: formatNumber(record.cacheReadTokens, locale),
          write: formatNumber(record.cacheCreationTokens, locale),
        });
        return (
          <Tooltip title={text}>
            <span className="mh-dp-secondary">{text}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('records.sourceCheck'),
      key: 'source',
      width: 150,
      render: (_, record) => (
        <span>
          <span className="mh-dp-status">{labelOrRaw(SOURCE_KEYS, record.costSource, 'cost')}</span>
          {record.costCheck ? (
            <span className="mh-dp-status">
              <i className={`mh-dp-dot is-${record.costCheck === 'ok' ? 'success' : 'warning'}`} />
              {labelOrRaw(CHECK_KEYS, record.costCheck, 'cost')}
            </span>
          ) : null}
        </span>
      ),
    },
  ];

  const recordColumns = useColumnSettings<ConsumptionRecord>('cost-records', columns);

  const emptyText = query.isError ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : page > 1 && total > 0 ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('records.pageEmpty')}>
      <Button type="primary" size="small" onClick={() => controller.setPage(1)}>
        {t('records.firstPage')}
      </Button>
    </Empty>
  ) : controller.hasFilters ? (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <span>{t('common:state.noMatchTitle')}</span>
          <span className="mh-dp-secondary">{t('common:state.noMatchDescription')}</span>
          <Button size="small" onClick={controller.clearFilters}>
            {t('common:action.clearFilters')}
          </Button>
        </Flex>
      }
    />
  ) : (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <span>{t('records.empty')}</span>
          <span className="mh-dp-secondary">{t('records.emptyHint')}</span>
        </Flex>
      }
    />
  );

  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const busy = query.isFetching;
  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    controller.setPage(Math.min(Math.max(1, parsed), pageCount));
  };
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };
  const changePageSize = (nextSize: number) => {
    // FR-UI-004: the page size is a URL filter like the others and resets to page 1.
    controller.setMany({ PageSize: nextSize === DEFAULT_RECORDS_PAGE_SIZE ? undefined : String(nextSize), Page: undefined }, true);
  };

  return (
    <>
      {query.isError ? (
        <ReportError
          title={t('records.error')}
          error={query.error}
          onRetry={() => {
            void query.refetch();
          }}
          retrying={query.isFetching}
          triage={<Link to="/requests">{t('error.triage')}</Link>}
        />
      ) : null}
      <div className="mh-dp-quickfilters">
        <div className="mh-dp-quickgroup">
          <Tooltip title={t('records.hint')}>
            <span className="mh-dp-quicklabel">{t('records.title')}</span>
          </Tooltip>
        </div>
      </div>
      <div className="mh-dp-table-scroll" ref={tableScrollRef}>
        <Table<ConsumptionRecord>
          className="mh-dp-table"
          rowKey={(record) => `${record.requestId}:${record.sequence}`}
          size="small"
          tableLayout="fixed"
          loading={query.isFetching}
          columns={recordColumns.columns}
          dataSource={items}
          pagination={false}
          scroll={{ x: 1852, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
          rowClassName="mh-dp-row"
          locale={{ emptyText }}
          onRow={(record) => ({
            tabIndex: 0,
            role: 'button',
            'aria-label': t('records.requestLink', { id: record.requestId }),
            onClick: () => navigate(requestHref(record.requestId)),
            onKeyDown: (event) => {
              // FR-UX-020: the row shortcut never hijacks Enter/Space from the request link.
              if (event.target !== event.currentTarget) return;
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault();
                navigate(requestHref(record.requestId));
              }
            },
          })}
        />
      </div>
      <div className="mh-dp-table-footer">
        <span className="mh-dp-table-footer-summary">
          {total > 0
            ? t('footer.summary', {
                total: formatNumber(total, locale),
                start: formatNumber(rangeStart, locale),
                end: formatNumber(rangeEnd, locale),
              })
            : t('footer.empty', { total: formatNumber(0, locale) })}
        </span>
        <div className="mh-dp-table-footer-controls">
          {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
          {recordColumns.control}
          <span className="mh-dp-page-size">
            <span>{t('footer.pageSizePrefix')}</span>
            <Select<number>
              size="small"
              className="mh-dp-page-size-select"
              value={pageSize}
              aria-label={t('footer.pageSizeAria')}
              options={RECORDS_PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
              onChange={changePageSize}
            />
            <span>{t('footer.pageSizeSuffix')}</span>
          </span>
          <span className="mh-dp-page-jump-wrap">
            <span>{t('footer.jumpPrefix')}</span>
            <InputNumber
              size="small"
              controls={false}
              className="mh-dp-page-jump"
              min={1}
              max={pageCount}
              value={jumpDraft === '' ? null : Number(jumpDraft)}
              aria-label={t('footer.jumpAria')}
              onChange={(value) => setJumpDraft(value === null || value === undefined ? '' : String(value))}
              onPressEnter={submitJump}
            />
            <span>{t('footer.jumpSuffix')}</span>
          </span>
          <Button size="small" disabled={safePage <= 1 || busy || total === 0} onClick={() => goToPage(safePage - 1)}>
            {t('footer.prev')}
          </Button>
          <Button
            size="small"
            disabled={safePage >= pageCount || busy || total === 0}
            onClick={() => goToPage(safePage + 1)}
          >
            {t('footer.next')}
          </Button>
          <span className="mh-dp-page-indicator">
            {t('footer.pageIndicator', {
              page: formatNumber(safePage, locale),
              pages: formatNumber(pageCount, locale),
            })}
          </span>
        </div>
      </div>
    </>
  );
}
