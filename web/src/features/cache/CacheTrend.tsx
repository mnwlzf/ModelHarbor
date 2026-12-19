import { useTranslation } from 'react-i18next';
import { Button, Empty, Flex, Progress, Table, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { CacheDay } from '@/api/types';
import { DASH, formatCacheHitRate, formatDayKey, formatNumber, formatUsd } from '@/lib/format';
import { labelOrRaw } from '../cost/report-labels';
import { cacheComposition, hasCacheTrendData, reportedPromptValue } from './cache-calc';

const DAY_STATE_KEYS: Record<string, string> = {
  settled: 'trend.dayState.settled',
  partial: 'trend.dayState.partial',
  empty: 'trend.dayState.empty',
  today: 'trend.dayState.today',
};

interface CacheTrendProps {
  days: CacheDay[];
  loading: boolean;
  error: unknown;
  hasFilters: boolean;
  onClearFilters: () => void;
  bodyHeight: number;
}

// FR-BILL-029/030: daily cache trend. A day without settled rows or without reported
// prompt-side tokens shows "—" and never draws a zero-height bar.
// FR-UX-019: the table body is the only scroll container of the panel.
export default function CacheTrend({
  days,
  loading,
  error,
  hasFilters,
  onClearFilters,
  bodyHeight,
}: CacheTrendProps) {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<CacheDay> = [
    {
      title: t('trend.day'),
      dataIndex: 'day',
      width: 100,
      render: (value: string) => <span className="mh-dp-time">{formatDayKey(value)}</span>,
    },
    {
      title: t('trend.state'),
      dataIndex: 'state',
      width: 120,
      render: (value: string) => (
        <span className="mh-dp-status">
          <i className={`mh-dp-dot ${value === 'settled' ? 'is-success' : value === 'partial' ? 'is-warning' : 'is-default'}`} />
          {labelOrRaw(DAY_STATE_KEYS, value, 'cache')}
        </span>
      ),
    },
    {
      title: t('trend.hitRate'),
      key: 'hitRate',
      width: 155,
      align: 'right',
      render: (_, day) => {
        const percent = cacheComposition(day).readPercent;
        const label = hasCacheTrendData(day) ? formatCacheHitRate(day, locale) : DASH;
        return <div className="mh-cache-trend-rate">
          {percent !== null && label !== DASH ? <Progress percent={percent} showInfo={false} size="small" strokeColor="var(--mh-chart-1)" aria-hidden /> : null}
          <span className="mh-dp-numeric">{label}</span>
        </div>;
      },
    },
    {
      title: t('trend.prompt'),
      dataIndex: 'prompt',
      width: 120,
      align: 'right',
      render: (value: number, day) => (
        <span className="mh-dp-numeric">{formatNumber(reportedPromptValue(day, value), locale)}</span>
      ),
    },
    {
      title: t('trend.breakdown'),
      key: 'breakdown',
      width: 240,
      render: (_, day) =>
        hasCacheTrendData(day) ? (
          <span className="mh-dp-numeric">
            {t('trend.breakdownValue', {
              read: formatNumber(reportedPromptValue(day, day.cacheRead), locale),
              write: formatNumber(reportedPromptValue(day, day.cacheCreation), locale),
              miss: formatNumber(reportedPromptValue(day, day.input), locale),
            })}
          </span>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('trend.netSaved'),
      dataIndex: 'netSavedUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('trend.cacheCost'),
      dataIndex: 'cacheCostUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('trend.counts'),
      key: 'counts',
      width: 150,
      align: 'right',
      render: (_, day) => (
        <span className="mh-dp-numeric">
          {formatNumber(day.matched, locale)} / {formatNumber(day.pending, locale)} / {formatNumber(day.unknown, locale)}
        </span>
      ),
    },
  ];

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
    <Table<CacheDay>
      className="mh-dp-table"
      rowKey={(day) => day.day}
      size="small"
      tableLayout="fixed"
      loading={loading}
      columns={columns}
      dataSource={days}
      scroll={{ x: 1160, y: bodyHeight > 0 ? bodyHeight : undefined }}
      locale={{ emptyText }}
      pagination={false}
    />
  );
}
