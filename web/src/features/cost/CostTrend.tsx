import { useTranslation } from 'react-i18next';
import { Link } from 'react-router-dom';
import { Alert, Button, Card, Empty, Flex, Progress, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { ConsumptionDay } from '@/api/types';
import { DASH, decimalSharePercent, decimalSharePercentValue, formatCoverage, formatDayKey, formatNumber, formatUsd } from '@/lib/format';
import { ReportError } from './report-parts';
import { DAY_STATE_COLORS, labelOrRaw } from './report-labels';
import { useColumnSettings } from '@/components/useColumnSettings';

const DAY_STATE_KEYS: Record<string, string> = {
  settled: 'trend.dayState.settled',
  partial: 'trend.dayState.partial',
  empty: 'trend.dayState.empty',
  today: 'trend.dayState.today',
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

  const columns: TableColumnsType<ConsumptionDay> = [
    {
      title: t('trend.day'),
      dataIndex: 'day',
      width: 110,
      render: (value: string) => (
        <Tooltip title={t('trend.pickDay')}>
          <Button type="link" size="small" onClick={() => onPickDay(value)}>
            {formatDayKey(value)}
          </Button>
        </Tooltip>
      ),
    },
    {
      title: t('trend.state'),
      dataIndex: 'state',
      width: 100,
      render: (value: string) => (
        <Tag color={DAY_STATE_COLORS[value] ?? 'default'}>{labelOrRaw(DAY_STATE_KEYS, value, 'cost')}</Tag>
      ),
    },
    {
      title: t('trend.combined'),
      dataIndex: 'combinedActualUsd',
      width: 150,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('trend.actual'),
      dataIndex: 'actualUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('trend.probe'),
      key: 'probe',
      width: 110,
      align: 'right',
      render: (_, row) => formatUsd(row.probe.actualUsd, locale),
    },
    {
      title: t('trend.listed'),
      dataIndex: 'combinedListedUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('trend.requests'),
      dataIndex: 'requests',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('trend.pendingUnknown'),
      key: 'pendingUnknown',
      width: 130,
      align: 'right',
      render: (_, row) => (
        <Typography.Text>
          {formatNumber(row.pending, locale)} / {formatNumber(row.unknown, locale)}
        </Typography.Text>
      ),
    },
    {
      title: t('trend.coverage'),
      key: 'coverage',
      width: 90,
      align: 'right',
      render: (_, row) => formatCoverage({ matched: row.matched, pending: row.pending, unknown: row.unknown }, locale),
    },
    {
      title: t('trend.bar'),
      key: 'bar',
      width: 130,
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
          <Typography.Text strong>{hasFilters ? t('common:state.noMatchTitle') : t('trend.empty')}</Typography.Text>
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
    <Card size="small" title={t('trend.title')}>
      <Flex vertical gap="small">
        {error ? (
          <ReportError
            title={t('trend.error')}
            error={error}
            onRetry={onRetry}
            retrying={retrying}
            triage={<Link to="/requests">{t('error.triage')}</Link>}
          />
        ) : null}
        <Typography.Text type="secondary">{t('trend.hint')}</Typography.Text>
        {allEmpty && !error ? <Alert type="info" showIcon message={t('trend.empty')} /> : null}
        {/* FR-UX-013: more than eight columns, so visibility is configurable.
            CostTrend qualifies for the picker by column count like every other
            table, and its backend-total row only renders when every column is
            visible (the summary row is positional). */}
        {trendColumns.control ? <Flex justify="end">{trendColumns.control}</Flex> : null}
        <Table<ConsumptionDay>
          rowKey={(row) => row.day}
          size="small"
          loading={loading}
          columns={trendColumns.columns}
          dataSource={days}
          pagination={false}
          sticky
          scroll={{ x: 1160 }}
          locale={{ emptyText }}
          summary={() =>
            allColumnsVisible ? (
            // FR-UX-013: the window total is the backend window amount, not a client-side sum
            // of the visible rows; every column the backend does not total stays "—".
            <Table.Summary fixed="bottom">
              <Table.Summary.Row>
                <Table.Summary.Cell index={0}>
                  <Typography.Text strong>{t('trend.totalRow')}</Typography.Text>
                </Table.Summary.Cell>
                <Table.Summary.Cell index={1}>{DASH}</Table.Summary.Cell>
                <Table.Summary.Cell index={2} align="right">
                  {formatUsd(windowCombined, locale)}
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
      </Flex>
    </Card>
  );
}
