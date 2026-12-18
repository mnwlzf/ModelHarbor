import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router-dom';
import { Alert, Button, Empty, Flex, Progress, Table, Tooltip } from 'antd';
import type { TableColumnsType } from 'antd';
import type { ConsumptionDay } from '@/api/types';
import {
  DASH,
  decimalSharePercent,
  decimalSharePercentValue,
  formatCoverage,
  formatDayKey,
  formatNumber,
  formatUsd,
} from '@/lib/format';
import { ReportError } from './report-parts';
import { labelOrRaw } from './report-labels';
import { useColumnSettings } from '@/components/useColumnSettings';

const DAY_STATE_KEYS: Record<string, string> = {
  settled: 'trend.dayState.settled',
  partial: 'trend.dayState.partial',
  empty: 'trend.dayState.empty',
  today: 'trend.dayState.today',
};

// FR-UX-019: status dots replace coloured tags; the technical state stays in the tooltip.
const DAY_STATE_DOTS: Record<string, string> = {
  settled: 'success',
  partial: 'warning',
  empty: 'default',
  today: 'default',
};

interface CostTrendProps {
  days: ConsumptionDay[];
  windowCombined: string | null;
  loading: boolean;
  error: unknown;
  retrying: boolean;
  onRetry: () => void;
  onPickDay: (day: string) => void;
  onClearFilters: () => void;
  hasFilters: boolean;
}

// FR-UI-016 / FR-BILL-018: one row per business day in the window. A day without settled
// data shows "—" and never draws a zero-height bar; only real amounts get a bar.
// FR-UX-019: the table body is the only scroll container of this panel.
export default function CostTrend({
  days,
  windowCombined,
  loading,
  error,
  retrying,
  onRetry,
  onPickDay,
  onClearFilters,
  hasFilters,
}: CostTrendProps) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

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

  const columns: TableColumnsType<ConsumptionDay> = [
    {
      title: t('trend.day'),
      dataIndex: 'day',
      width: 96,
      render: (value: string) => (
        <Tooltip title={t('trend.pickDay')}>
          <time className="mh-dp-time" dateTime={value}>
            {formatDayKey(value)}
          </time>
        </Tooltip>
      ),
    },
    {
      title: t('trend.state'),
      dataIndex: 'state',
      width: 110,
      render: (value: string) => (
        <span className="mh-dp-status">
          <i className={`mh-dp-dot is-${DAY_STATE_DOTS[value] ?? 'default'}`} />
          {labelOrRaw(DAY_STATE_KEYS, value, 'cost')}
        </span>
      ),
    },
    {
      title: t('trend.combined'),
      dataIndex: 'combinedActualUsd',
      width: 140,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('trend.actual'),
      dataIndex: 'actualUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('trend.probe'),
      key: 'probe',
      width: 110,
      align: 'right',
      render: (_, row) => <span className="mh-dp-numeric">{formatUsd(row.probe.actualUsd, locale)}</span>,
    },
    {
      title: t('trend.listed'),
      dataIndex: 'combinedListedUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('trend.requests'),
      dataIndex: 'requests',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('trend.pendingUnknown'),
      key: 'pendingUnknown',
      width: 120,
      align: 'right',
      render: (_, row) => (
        <span className="mh-dp-numeric">
          {formatNumber(row.pending, locale)} / {formatNumber(row.unknown, locale)}
        </span>
      ),
    },
    {
      title: t('trend.coverage'),
      key: 'coverage',
      width: 90,
      align: 'right',
      render: (_, row) => (
        <span className="mh-dp-numeric">
          {formatCoverage({ matched: row.matched, pending: row.pending, unknown: row.unknown }, locale)}
        </span>
      ),
    },
    {
      title: t('trend.bar'),
      key: 'bar',
      width: 120,
      render: (_, row) => {
        if (row.combinedActualUsd === null) return DASH;
        const percent = decimalSharePercentValue(row.combinedActualUsd, windowCombined);
        const text = decimalSharePercent(row.combinedActualUsd, windowCombined, locale);
        if (percent === null || text === DASH) return DASH;
        return (
          <Progress
            percent={percent}
            size="small"
            strokeColor="var(--mh-chart-1)"
            format={() => text}
            aria-label={t('trend.bar')}
          />
        );
      },
    },
  ];

  const allEmpty = days.length > 0 && days.every((day) => day.state === 'empty');
  const trendColumns = useColumnSettings<ConsumptionDay>('cost-trend', columns);
  // FR-UX-013: the fixed summary row is positional, so it only renders while
  // every column stays visible; hiding a column drops the row instead of
  // shifting the backend total into the wrong column.
  const allColumnsVisible = trendColumns.columns.length === columns.length;

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <span>{hasFilters ? t('common:state.noMatchTitle') : t('trend.empty')}</span>
          {hasFilters ? (
            <Button size="small" onClick={onClearFilters}>
              {t('common:action.clearFilters')}
            </Button>
          ) : null}
        </Flex>
      }
    />
  );

  return (
    <>
      {error ? (
        <ReportError
          title={t('trend.error')}
          error={error}
          onRetry={onRetry}
          retrying={retrying}
          triage={<Link to="/requests">{t('error.triage')}</Link>}
        />
      ) : null}
      {allEmpty && !error ? <Alert type="info" showIcon message={t('trend.empty')} /> : null}
      <div className="mh-dp-quickfilters">
        <div className="mh-dp-quickgroup">
          <Tooltip title={t('trend.hint')}>
            <span className="mh-dp-quicklabel">{t('trend.title')}</span>
          </Tooltip>
        </div>
      </div>
      <div className="mh-dp-table-scroll" ref={tableScrollRef}>
        <Table<ConsumptionDay>
          className="mh-dp-table"
          rowKey={(row) => row.day}
          size="small"
          tableLayout="fixed"
          loading={loading}
          columns={trendColumns.columns}
          dataSource={days}
          pagination={false}
          scroll={{ x: 1116, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
          rowClassName="mh-dp-row"
          locale={{ emptyText }}
          onRow={(row) => ({
            tabIndex: 0,
            role: 'button',
            'aria-label': t('trend.pickDay'),
            onClick: () => onPickDay(row.day),
            onKeyDown: (event) => {
              // FR-UX-020: the row shortcut never hijacks Enter/Space from a control inside the row.
              if (event.target !== event.currentTarget) return;
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault();
                onPickDay(row.day);
              }
            },
          })}
          summary={() =>
            allColumnsVisible ? (
              // FR-UX-013: the window total is the backend window amount, not a client-side sum
              // of the visible rows; every column the backend does not total stays "—".
              <Table.Summary fixed="bottom">
                <Table.Summary.Row>
                  <Table.Summary.Cell index={0}>{t('trend.totalRow')}</Table.Summary.Cell>
                  <Table.Summary.Cell index={1}>{DASH}</Table.Summary.Cell>
                  <Table.Summary.Cell index={2} align="right">
                    <span className="mh-dp-numeric">{formatUsd(windowCombined, locale)}</span>
                  </Table.Summary.Cell>
                  <Table.Summary.Cell index={3} align="right">{DASH}</Table.Summary.Cell>
                  <Table.Summary.Cell index={4} align="right">{DASH}</Table.Summary.Cell>
                  <Table.Summary.Cell index={5} align="right">{DASH}</Table.Summary.Cell>
                  <Table.Summary.Cell index={6} align="right">{DASH}</Table.Summary.Cell>
                  <Table.Summary.Cell index={7} align="right">{DASH}</Table.Summary.Cell>
                  <Table.Summary.Cell index={8} align="right">{DASH}</Table.Summary.Cell>
                  <Table.Summary.Cell index={9}>{DASH}</Table.Summary.Cell>
                </Table.Summary.Row>
              </Table.Summary>
            ) : null
          }
        />
      </div>
      <div className="mh-dp-table-footer">
        <span className="mh-dp-secondary">{t('trend.hint')}</span>
        <div className="mh-dp-table-footer-controls">
          <span className="mh-dp-table-footer-summary">
            {t('common:table.total', { total: formatNumber(days.length, locale) })}
          </span>
          {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
          {trendColumns.control}
        </div>
      </div>
    </>
  );
}
