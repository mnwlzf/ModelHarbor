import { useTranslation } from 'react-i18next';
import { Alert, Button, Card, Empty, Flex, Progress, Table, Tag, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { CacheDay } from '@/api/types';
import {
  DASH,
  formatCacheHitRate,
  formatDayKey,
  formatNumber,
  formatUsd,
  sharePercentValue,
} from '@/lib/format';
import { ReportError } from '../cost/report-parts';
import { DAY_STATE_COLORS, labelOrRaw } from '../cost/report-labels';
import { hasCacheTrendData } from './cache-calc';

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
  retrying: boolean;
  onRetry: () => void;
  hasFilters: boolean;
  onClearFilters: () => void;
}

// FR-BILL-029/030: daily cache trend. A day without settled rows or without reported
// prompt-side tokens shows "—" and draws no zero-height bar.
export default function CacheTrend({
  days,
  loading,
  error,
  retrying,
  onRetry,
  hasFilters,
  onClearFilters,
}: CacheTrendProps) {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<CacheDay> = [
    {
      title: t('trend.day'),
      dataIndex: 'day',
      width: 110,
      render: (value: string) => formatDayKey(value),
    },
    {
      title: t('trend.state'),
      dataIndex: 'state',
      width: 120,
      render: (value: string) => (
        <Tag color={DAY_STATE_COLORS[value] ?? 'default'}>{labelOrRaw(DAY_STATE_KEYS, value, 'cache')}</Tag>
      ),
    },
    {
      title: t('trend.hitRate'),
      key: 'hitRate',
      width: 180,
      render: (_, day) => {
        if (!hasCacheTrendData(day)) return DASH;
        const percent = sharePercentValue(day.cacheRead, day.prompt);
        const text = formatCacheHitRate({ cacheRead: day.cacheRead, prompt: day.prompt }, locale);
        if (percent === null || text === DASH) return DASH;
        return (
          <Progress
            percent={percent}
            size="small"
            strokeColor="var(--mh-chart-1)"
            format={() => text}
            aria-label={t('trend.hitRate')}
          />
        );
      },
    },
    {
      title: t('trend.prompt'),
      dataIndex: 'prompt',
      width: 130,
      align: 'right',
      render: (value: number, day) => (hasCacheTrendData(day) ? formatNumber(value, locale) : DASH),
    },
    {
      title: t('trend.breakdown'),
      key: 'breakdown',
      width: 260,
      render: (_, day) =>
        hasCacheTrendData(day)
          ? t('trend.breakdownValue', {
              read: formatNumber(day.cacheRead, locale),
              write: formatNumber(day.cacheCreation, locale),
              miss: formatNumber(day.input, locale),
            })
          : DASH,
    },
    {
      title: t('trend.netSaved'),
      dataIndex: 'netSavedUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('trend.cacheCost'),
      dataIndex: 'cacheCostUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('trend.counts'),
      key: 'counts',
      width: 160,
      align: 'right',
      render: (_, day) => (
        <Typography.Text>
          {formatNumber(day.matched, locale)} / {formatNumber(day.pending, locale)} /{' '}
          {formatNumber(day.unknown, locale)}
        </Typography.Text>
      ),
    },
  ];

  const allEmpty = days.length > 0 && days.every((day) => !hasCacheTrendData(day));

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
        <Typography.Text type="secondary">{t('trend.hint')}</Typography.Text>
        {error ? (
          <ReportError title={t('trend.error')} error={error} onRetry={onRetry} retrying={retrying} />
        ) : null}
        {allEmpty && !error ? (
          <Alert
            type="info"
            showIcon
            message={hasFilters ? t('common:state.noMatchTitle') : t('trend.empty')}
            action={
              hasFilters ? (
                <Button size="small" onClick={onClearFilters}>
                  {t('common:action.clearFilters')}
                </Button>
              ) : undefined
            }
          />
        ) : null}
        <Table<CacheDay>
          rowKey={(day) => day.day}
          size="small"
          loading={loading}
          columns={columns}
          dataSource={days}
          pagination={false}
          sticky
          scroll={{ x: 1250 }}
          locale={{ emptyText }}
        />
      </Flex>
    </Card>
  );
}
