import { useMemo } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, Drawer, Empty, Flex, Skeleton, Table } from 'antd';
import type { TableColumnsType } from 'antd';
import { api } from '@/api/endpoints';
import type { PricingLevel, PricingSeriesClass, PricingSeriesDay } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatDayKey, formatNumber, formatRateString, formatUsd } from '@/lib/format';
import { buildReportQuery, type ReportFilters, type ResolvedRange } from '../cost/report-range';
import { ReportError } from '../cost/report-parts';
import { labelOrRaw } from '../cost/report-labels';

const CLASS_KEYS: Record<string, string> = {
  input: 'class.input',
  output: 'class.output',
  cacheRead: 'class.cacheRead',
  cacheCreation: 'class.cacheCreation',
};

export interface PricingSeriesFocus {
  model: string;
  siteId?: number;
  accountId?: number;
  tokenId?: number;
  /** Human label of the narrowed upstream, absent for a whole-model trend. */
  label?: string;
}

interface PricingSeriesDrawerProps {
  open: boolean;
  focus: PricingSeriesFocus | null;
  range: ResolvedRange;
  filters: ReportFilters;
  onClose: () => void;
}

// FR-BILL-027 / FR-UI-017: price trend drawer. /pricing/series requires model; the query is
// only enabled while the drawer is open with a model selected, and never auto-refreshes.
// Daily rows show weighted price plus min~max; levels show each distinct price tier.
export default function PricingSeriesDrawer({ open, focus, range, filters, onClose }: PricingSeriesDrawerProps) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();

  const seriesInput = useMemo(() => {
    if (!focus) return null;
    const base = buildReportQuery(range, filters, { includeKey: false });
    return {
      ...base,
      model: focus.model,
      siteId: focus.siteId ?? base.siteId,
      accountId: focus.accountId ?? base.accountId,
      tokenId: focus.tokenId ?? base.tokenId,
    };
  }, [focus, range, filters]);

  const query = useQuery({
    queryKey: ['pricing', 'series', seriesInput],
    queryFn: () => {
      if (!seriesInput) throw new Error('missing model for pricing series');
      return api.pricingSeries(seriesInput);
    },
    enabled: open && seriesInput !== null,
  });

  const series = query.data;

  const classCell = (cls: PricingSeriesClass | undefined) => {
    if (!cls || (cls.weighted === null && cls.min === null && cls.max === null)) return DASH;
    return (
      <>
        <span className="mh-dp-numeric">{t('series.weighted', { price: formatUsd(cls.weighted, locale) })}</span>
        <span className="mh-dp-secondary">
          {t('series.range', { min: formatUsd(cls.min, locale), max: formatUsd(cls.max, locale) })}
        </span>
      </>
    );
  };

  const rateRange = (day: PricingSeriesDay): string => {
    if (day.rateMin === null && day.rateMax === null) return DASH;
    const min = formatRateString(day.rateMin, locale);
    const max = formatRateString(day.rateMax, locale);
    return min === max ? min : t('series.rateValue', { min, max });
  };

  const dayColumns: TableColumnsType<PricingSeriesDay> = [
    {
      title: t('series.day'),
      dataIndex: 'day',
      width: 100,
      render: (value: string) => <span className="mh-dp-time">{formatDayKey(value)}</span>,
    },
    {
      title: t('series.rows'),
      dataIndex: 'rows',
      width: 80,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('series.input'),
      key: 'input',
      width: 190,
      render: (_, day) => classCell(day.input),
    },
    {
      title: t('series.output'),
      key: 'output',
      width: 190,
      render: (_, day) => classCell(day.output),
    },
    {
      title: t('series.cacheRead'),
      key: 'cacheRead',
      width: 190,
      render: (_, day) => classCell(day.cacheRead),
    },
    {
      title: t('series.cacheCreation'),
      key: 'cacheCreation',
      width: 190,
      render: (_, day) => classCell(day.cacheCreation),
    },
    {
      title: t('series.rate'),
      key: 'rate',
      width: 130,
      render: (_, day) => rateRange(day),
    },
    {
      title: t('series.longContext'),
      dataIndex: 'longContextRows',
      width: 120,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
  ];

  const levelColumns: TableColumnsType<PricingLevel> = [
    {
      title: t('series.levelClass'),
      dataIndex: 'class',
      width: 100,
      render: (value: string) => labelOrRaw(CLASS_KEYS, value, 'pricing'),
    },
    {
      title: t('series.levelPrice'),
      dataIndex: 'price',
      width: 120,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('series.levelEffective'),
      dataIndex: 'effective',
      width: 120,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('series.levelRange'),
      key: 'range',
      width: 150,
      align: 'right',
      render: (_, level) =>
        level.min === null && level.max === null
          ? DASH
          : t('series.range', { min: formatUsd(level.min, locale), max: formatUsd(level.max, locale) }),
    },
    {
      title: t('series.levelRows'),
      dataIndex: 'rows',
      width: 80,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('series.levelTokens'),
      dataIndex: 'tokens',
      width: 130,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('series.levelTime'),
      key: 'time',
      width: 180,
      render: (_, level) => (
        <>
          <time className="mh-dp-time" dateTime={level.firstAt ?? undefined}>
            {formatDateTime(level.firstAt, locale, timeZone)}
          </time>
          <span className="mh-dp-time-date">{formatDateTime(level.lastAt, locale, timeZone)}</span>
        </>
      ),
    },
    {
      title: t('series.levelTokenRange'),
      key: 'tokenRange',
      width: 170,
      align: 'right',
      render: (_, level) =>
        t('series.range', {
          min: formatNumber(level.minTokens, locale),
          max: formatNumber(level.maxTokens, locale),
        }),
    },
    {
      title: t('series.levelLongContext'),
      dataIndex: 'longContextRows',
      width: 120,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
  ];

  const noDayRows = series ? series.days.every((day) => day.rows === 0) : false;

  return (
    <Drawer
      open={open}
      onClose={onClose}
      width={960}
      title={t('series.title', { model: focus?.model ?? DASH })}
    >
      <Flex vertical gap="middle">
        {query.isLoading ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : query.isError ? (
          <ReportError
            title={t('series.error')}
            error={query.error}
            onRetry={() => {
              void query.refetch();
            }}
            retrying={query.isFetching}
          />
        ) : series ? (
          <>
            <span className="mh-dp-secondary">{t('series.hint')}</span>
            {/* FR-UX-019: the drawer summary uses the shared detail metric blocks. */}
            <div className="mh-dp-detail-summary">
              <div className="mh-dp-detail-metric">
                <span className="mh-dp-detail-label">{t('series.model')}</span>
                <span className="mh-dp-detail-value">{series.model || DASH}</span>
              </div>
              <div className="mh-dp-detail-metric">
                <span className="mh-dp-detail-label">{t('series.upstream')}</span>
                <span className="mh-dp-detail-value">{focus?.label || t('series.allUpstreams')}</span>
              </div>
              <div className="mh-dp-detail-metric">
                <span className="mh-dp-detail-label">{t('series.window')}</span>
                <span className="mh-dp-detail-value">
                  {t('common:filter.windowSummary', {
                    start: series.window.start,
                    end: series.window.end,
                    days: formatNumber(series.window.days, locale),
                    timeZone: series.window.timeZone || timeZone,
                  })}
                </span>
              </div>
            </div>
            {noDayRows ? <Alert type="info" showIcon message={t('series.emptyDays')} /> : null}
            <p className="mh-dp-section-title">{t('series.daysTitle')}</p>
            <Table<PricingSeriesDay>
              className="mh-dp-table"
              rowKey={(day) => day.day}
              size="small"
              tableLayout="fixed"
              columns={dayColumns}
              dataSource={series.days}
              pagination={false}
              scroll={{ x: 1250 }}
              locale={{
                emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('series.emptyDays')} />,
              }}
            />
            <p className="mh-dp-section-title">{t('series.levelsTitle')}</p>
            <Table<PricingLevel>
              className="mh-dp-table"
              rowKey={(level) => `${level.class}:${level.price ?? 'unknown'}:${level.firstAt ?? ''}:${level.lastAt ?? ''}`}
              size="small"
              tableLayout="fixed"
              columns={levelColumns}
              dataSource={series.levels}
              pagination={false}
              scroll={{ x: 1300 }}
              locale={{
                emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('series.levelEmpty')} />,
              }}
            />
          </>
        ) : (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('series.emptyDays')} />
        )}
      </Flex>
    </Drawer>
  );
}
