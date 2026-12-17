import { useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  Col,
  Flex,
  Row,
  Select,
  Space,
  Tabs,
  Tag,
  Typography,
} from 'antd';
import { ClockCircleOutlined, ReloadOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { formatNumber, formatShortTime } from '@/lib/format';
import ReportFilterBar from '../cost/report-filter-bar';
import { MetricCard, ReportError } from '../cost/report-parts';
import { useReportFilters } from '../cost/use-report-filters';
import PricingChanges from './PricingChanges';
import PricingModels from './PricingModels';
import PricingRecords from './PricingRecords';
import PricingSeriesDrawer, { type PricingSeriesFocus } from './PricingSeriesDrawer';
import PricingUpstreams from './PricingUpstreams';
import {
  PRICE_FLAGS,
  filterPriceChanges,
  filterPriceUpstreams,
  normalizePriceFlag,
  sortPriceChanges,
  type PriceFlag,
} from './pricing-utils';

// FR-UI-017 / MH-SPEC-07 §5.2: price audit. Stat cards are clickable toggles for the
// client-side "only show ..." filter (priceFlag); the page never auto-refreshes and shows
// "updated at HH:mm:ss" with a manual refresh button. The trend drawer only requests
// /pricing/series once a model is chosen.
const PRICE_TABS = ['changes', 'upstreams', 'models', 'records'] as const;
type PriceTab = (typeof PRICE_TABS)[number];

const TAB_KEYS: Record<PriceTab, string> = {
  changes: 'tab.changes',
  upstreams: 'tab.upstreams',
  models: 'tab.models',
  records: 'tab.records',
};

const FLAG_LABEL_KEYS: Record<PriceFlag, string> = {
  raised: 'filter.flagRaised',
  lowered: 'filter.flagLowered',
  multi_level: 'filter.flagMultiLevel',
  above_peers: 'filter.flagAbovePeers',
  above_configured: 'filter.flagAboveConfigured',
};

function isPriceTab(value: string | null): value is PriceTab {
  return value !== null && (PRICE_TABS as readonly string[]).includes(value);
}

export default function PricingPage() {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const controller = useReportFilters('price', { includeKey: false });
  const [seriesFocus, setSeriesFocus] = useState<PricingSeriesFocus | null>(null);

  const rawTab = controller.getExtra('Tab');
  const tab: PriceTab = isPriceTab(rawTab) ? rawTab : 'changes';
  const setTab = (next: PriceTab) => controller.setExtra('Tab', next === 'changes' ? undefined : next, true);

  const flag = normalizePriceFlag(controller.getExtra('Flag'));
  const setFlag = (next: PriceFlag | '') => controller.setExtra('Flag', next || undefined);
  const toggleFlag = (next: PriceFlag) => setFlag(flag === next ? '' : next);
  const clearAll = () => {
    controller.setMany({
      SiteId: undefined,
      AccountId: undefined,
      TokenId: undefined,
      Model: undefined,
      Flag: undefined,
    });
  };

  const reportQuery = useQuery({
    queryKey: ['pricing', 'report', controller.query],
    queryFn: () => api.pricing(controller.query),
    refetchInterval: false,
  });

  const report = reportQuery.data;
  const totals = report?.totals;

  const busy = reportQuery.isFetching;
  // FR-UX-004: the error banner is the single level for a failed load; the toast only
  // confirms a successful manual refresh. FR-UI-017: refreshing stays manual.
  const refresh = async () => {
    const result = await reportQuery.refetch();
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['pricing', 'records'] }),
      queryClient.invalidateQueries({ queryKey: ['pricing', 'series'] }),
    ]);
    if (!result.error) message.success(t('common:message.refreshSuccess'));
  };

  const updatedLabel =
    reportQuery.dataUpdatedAt > 0
      ? t('updatedAt', {
          time: formatShortTime(new Date(reportQuery.dataUpdatedAt).toISOString(), locale, timeZone),
        })
      : null;

  const reportUpstreams = report?.upstreams ?? [];
  const reportChanges = report?.changes ?? [];
  const filteredUpstreams = useMemo(
    () => filterPriceUpstreams(report?.upstreams ?? [], flag),
    [report?.upstreams, flag],
  );
  const filteredChanges = useMemo(
    () => sortPriceChanges(filterPriceChanges(report?.changes ?? [], report?.upstreams ?? [], flag)),
    [report?.changes, report?.upstreams, flag],
  );

  const flagOptions = [
    { value: '', label: t('filter.flagAll') },
    ...PRICE_FLAGS.map((value) => ({ value, label: t(FLAG_LABEL_KEYS[value]) })),
  ];
  const flagSelect = (
    <Select<string>
      size="small"
      value={flag}
      aria-label={t('filter.flagLabel')}
      options={flagOptions}
      onChange={(value: string) => setFlag(normalizePriceFlag(value))}
    />
  );
  const barController = { ...controller, hasFilters: controller.hasFilters || flag !== '', clearFilters: clearAll };

  const noRows =
    Boolean(report) &&
    totals !== undefined &&
    totals.rows === 0 &&
    totals.pending === 0 &&
    totals.unknown === 0 &&
    totals.notApplicable === 0;
  const noMatched = Boolean(report) && totals !== undefined && totals.matched === 0;

  const cards: Array<{
    key: string;
    label: string;
    hint: string;
    value: string;
    note?: string;
    flag?: PriceFlag;
    group: 'coverage' | 'anomaly';
  }> = [
    {
      key: 'matched',
      group: 'coverage',
      label: t('card.matched'),
      hint: t('card.matchedHint'),
      value: formatNumber(totals?.matched, locale),
      note: totals
        ? t('card.rowsNote', {
            rows: formatNumber(totals.rows, locale),
            models: formatNumber(totals.models, locale),
            upstreams: formatNumber(totals.upstreams, locale),
          })
        : undefined,
    },
    {
      key: 'priced',
      group: 'coverage',
      label: t('card.priced'),
      hint: t('card.pricedHint'),
      value: formatNumber(totals?.priced, locale),
    },
    {
      key: 'unpriced',
      group: 'coverage',
      label: t('card.unpriced'),
      hint: t('card.unpricedHint'),
      value: formatNumber(totals?.unpriced, locale),
    },
    {
      key: 'pending',
      group: 'coverage',
      label: t('card.pending'),
      hint: t('card.pendingHint'),
      value: formatNumber(totals?.pending, locale),
    },
    {
      key: 'unknown',
      group: 'coverage',
      label: t('card.unknown'),
      hint: t('card.unknownHint'),
      value: formatNumber(totals?.unknown, locale),
    },
    {
      key: 'raised',
      group: 'anomaly',
      label: t('card.raises'),
      hint: t('card.raisesHint'),
      value: formatNumber(totals?.raises, locale),
      flag: 'raised',
    },
    {
      key: 'lowered',
      group: 'anomaly',
      label: t('card.lowers'),
      hint: t('card.lowersHint'),
      value: formatNumber(totals?.lowers, locale),
      flag: 'lowered',
    },
    {
      key: 'multiLevel',
      group: 'anomaly',
      label: t('card.multiLevel'),
      hint: t('card.multiLevelHint'),
      value: formatNumber(totals?.multiLevel, locale),
      flag: 'multi_level',
    },
    {
      key: 'abovePeers',
      group: 'anomaly',
      label: t('card.abovePeers'),
      hint: t('card.abovePeersHint'),
      value: formatNumber(totals?.abovePeers, locale),
      flag: 'above_peers',
    },
    {
      key: 'aboveConfigured',
      group: 'anomaly',
      label: t('card.aboveConfigured'),
      hint: t('card.aboveConfiguredHint'),
      value: formatNumber(totals?.aboveConfigured, locale),
      flag: 'above_configured',
    },
  ];

  // DEC-013: ten equal tiles read as a wall of numbers; two named groups give the
  // operator one question per band ("is the ledger covered" / "what moved").
  const cardGroups = [
    {
      key: 'coverage' as const,
      label: t('card.group.coverage'),
      cards: cards.filter((card) => card.group === 'coverage'),
    },
    {
      key: 'anomaly' as const,
      label: t('card.group.anomaly'),
      cards: cards.filter((card) => card.group === 'anomaly'),
    },
  ];

  return (
    <>
      <Flex vertical gap="middle">
        <Flex justify="space-between" align="flex-start" wrap gap="small">
          <Space direction="vertical" size={4}>
            <Typography.Title level={2}>{t('common:nav.pricing')}</Typography.Title>
            <Typography.Text type="secondary">{t('subtitle')}</Typography.Text>
            <Typography.Text type="secondary">
              {t('updatedHint')}
            </Typography.Text>
          </Space>
          <Space wrap>
            <Tag icon={<ClockCircleOutlined />}>{t('common:timezone.current', { timeZone })}</Tag>
            {updatedLabel ? <Typography.Text type="secondary">{updatedLabel}</Typography.Text> : null}
            <Button
              type="primary"
              icon={<ReloadOutlined />}
              loading={busy}
              disabled={busy}
              onClick={() => void refresh()}
            >
              {t('common:action.refresh')}
            </Button>
          </Space>
        </Flex>

        <ReportFilterBar controller={barController} extraLabel={t('filter.flagLabel')} extra={flagSelect} />

        {reportQuery.isError ? (
          <ReportError
            title={t('error.report')}
            error={reportQuery.error}
            onRetry={() => {
              void reportQuery.refetch();
            }}
            retrying={reportQuery.isFetching}
            triage={<Link to="/requests">{t('error.triage')}</Link>}
          />
        ) : null}

        {cardGroups.map((group) => (
          <Flex key={group.key} vertical gap={8}>
            <Flex wrap gap="middle" align="baseline">
              <Typography.Text strong>{group.label}</Typography.Text>
              {group.key === 'anomaly' ? (
                <Typography.Text type="secondary">{t('card.clickHint')}</Typography.Text>
              ) : null}
              {group.key === 'anomaly' && totals ? (
                <Typography.Text type="secondary">
                  {t('card.rateChanges', { count: formatNumber(totals.rateChanges, locale) })}
                </Typography.Text>
              ) : null}
            </Flex>
            <Row gutter={[12, 12]}>
              {group.cards.map((card) => (
                <Col key={card.key} flex="1 1 200px">
                  <MetricCard
                    label={card.label}
                    hint={card.hint}
                    value={card.value}
                    note={card.note}
                    loading={reportQuery.isLoading}
                    onClick={card.flag ? () => toggleFlag(card.flag as PriceFlag) : undefined}
                    active={card.flag ? flag === card.flag : undefined}
                    extra={
                      card.flag && flag === card.flag ? (
                        <Tag color="blue">{t('card.active')}</Tag>
                      ) : undefined
                    }
                  />
                </Col>
              ))}
            </Row>
          </Flex>
        ))}

        {noRows ? (
          <Alert
            type="info"
            showIcon
            message={t('empty.all')}
            action={
              controller.hasFilters ? (
                <Button size="small" onClick={clearAll}>
                  {t('common:action.clearFilters')}
                </Button>
              ) : undefined
            }
          />
        ) : noMatched ? (
          <Alert type="info" showIcon message={t('empty.pending')} />
        ) : null}

        <Tabs
          activeKey={tab}
          onChange={(key) => setTab(key as PriceTab)}
          items={[
            {
              key: 'changes',
              label: t(TAB_KEYS.changes),
              children: (
                <PricingChanges
                  changes={filteredChanges}
                  totalCount={reportChanges.length}
                  flagActive={flag !== ''}
                  loading={reportQuery.isLoading}
                  error={reportQuery.error}
                  onOpenSeries={setSeriesFocus}
                />
              ),
            },
            {
              key: 'upstreams',
              label: t(TAB_KEYS.upstreams),
              children: (
                <PricingUpstreams
                  upstreams={filteredUpstreams}
                  totalCount={reportUpstreams.length}
                  flagActive={flag !== ''}
                  loading={reportQuery.isLoading}
                  error={reportQuery.error}
                  onOpenSeries={setSeriesFocus}
                />
              ),
            },
            {
              key: 'models',
              label: t(TAB_KEYS.models),
              children: (
                <PricingModels
                  models={report?.models ?? []}
                  loading={reportQuery.isLoading}
                  error={reportQuery.error}
                  onOpenSeries={setSeriesFocus}
                  onPickModel={(model) => {
                    controller.setMany({ Model: model, Tab: 'upstreams' });
                  }}
                />
              ),
            },
            {
              key: 'records',
              label: t(TAB_KEYS.records),
              children: <PricingRecords controller={controller} />,
            },
          ]}
        />
      </Flex>

      <PricingSeriesDrawer
        open={seriesFocus !== null}
        focus={seriesFocus}
        range={controller.range}
        filters={controller.filters}
        onClose={() => setSeriesFocus(null)}
      />
    </>
  );
}
