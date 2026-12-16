import { useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  Col,
  Drawer,
  Flex,
  Progress,
  Row,
  Space,
  Tabs,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import { ClockCircleOutlined, InfoCircleOutlined, ReloadOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import {
  DASH,
  coverageParts,
  decimalSharePercent,
  decimalSharePercentValue,
  formatCoverage,
  formatNumber,
  formatShortTime,
  formatUsd,
} from '@/lib/format';
import CostDims from './CostDims';
import CostFresh from './CostFresh';
import CostMix from './CostMix';
import CostRecords from './CostRecords';
import CostTrend from './CostTrend';
import ReportFilterBar from './report-filter-bar';
import { codeLabel } from './report-labels';
import { MetricCard, ReportError } from './report-parts';
import { useReportFilters } from './use-report-filters';

// FR-UI-016 / MH-SPEC-07 §5.1: amounts & consumption. Window + conclusion cards stay on
// top; the functional areas live in five tabs written to costTab; ledger health is always
// in the header and switches to the reconciliation tab when clicked.
const COST_TABS = ['trend', 'mix', 'fresh', 'dims', 'records'] as const;
type CostTab = (typeof COST_TABS)[number];

const TAB_KEYS: Record<CostTab, string> = {
  trend: 'tab.trend',
  mix: 'tab.mix',
  fresh: 'tab.fresh',
  dims: 'tab.dims',
  records: 'tab.records',
};

const NOTE_KEYS = [
  'notes.unknown',
  'notes.coverage',
  'notes.money',
  'notes.probe',
  'notes.states',
  'notes.window',
  'notes.delay',
  'notes.freshness',
  'notes.quota',
  'notes.source',
  'notes.tiny',
] as const;

function isCostTab(value: string | null): value is CostTab {
  return value !== null && (COST_TABS as readonly string[]).includes(value);
}

export default function CostPage() {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const navigate = useNavigate();
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const controller = useReportFilters('cost', { includeKey: true });
  const [notesOpen, setNotesOpen] = useState(false);

  const rawTab = controller.getExtra('Tab');
  const tab: CostTab = isCostTab(rawTab) ? rawTab : 'trend';
  const setTab = (next: CostTab) => controller.setExtra('Tab', next === 'trend' ? undefined : next, true);

  const reportQuery = useQuery({
    queryKey: ['consumption', 'report', controller.query],
    queryFn: () => api.consumption(controller.query),
    refetchInterval: 30_000,
  });

  const report = reportQuery.data;
  const totals = report?.totals;
  const freshness = report?.freshness;

  const busy = reportQuery.isFetching;
  // FR-UX-004: a failed refresh is reported by the page error banner only; the toast is
  // reserved for the success case so one event never shows on two feedback levels.
  const refresh = async () => {
    const result = await reportQuery.refetch();
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['consumption', 'records'] }),
      queryClient.invalidateQueries({ queryKey: ['billing-sync'] }),
      queryClient.invalidateQueries({ queryKey: ['account-billing-scopes'] }),
    ]);
    if (!result.error) message.success(t('common:message.refreshSuccess'));
  };

  // FR-BILL-018: header status. Only claim "normal" when the report actually loaded;
  // a paused collector never reads as normal, and pending rows always surface.
  const ledgerState: 'paused' | 'pending' | 'normal' | 'unknown' = !report
    ? 'unknown'
    : freshness?.paused
      ? 'paused'
      : (freshness?.pendingRows ?? 0) > 0 || (totals?.pending ?? 0) > 0
        ? 'pending'
        : 'normal';
  const ledgerLabel =
    ledgerState === 'paused'
      ? t('status.paused')
      : ledgerState === 'pending'
        ? t('status.pending')
        : ledgerState === 'normal'
          ? t('status.normal')
          : t('status.unknown');
  const ledgerColor =
    ledgerState === 'paused' ? 'red' : ledgerState === 'pending' ? 'orange' : ledgerState === 'normal' ? 'green' : 'default';
  const pauseText = freshness?.paused
    ? freshness.pauseReasons.length > 0
      ? freshness.pauseReasons.map((reason) => codeLabel(reason)).join(', ')
      : t('status.pausedFallback')
    : '';

  const updatedLabel =
    reportQuery.dataUpdatedAt > 0
      ? t('updatedAt', {
          time: formatShortTime(new Date(reportQuery.dataUpdatedAt).toISOString(), locale, timeZone),
        })
      : null;

  const probeShareValue = totals ? decimalSharePercentValue(totals.probe.actualUsd, totals.combinedActualUsd) : null;
  const probeShareText = totals ? decimalSharePercent(totals.probe.actualUsd, totals.combinedActualUsd, locale) : DASH;
  const actualBar =
    probeShareValue !== null && probeShareText !== DASH ? (
      <Progress
        percent={probeShareValue}
        size="small"
        strokeColor="var(--mh-chart-2)"
        format={() => t('card.probeShare', { percent: probeShareText })}
        aria-label={t('card.probe')}
      />
    ) : null;

  const coverage = totals
    ? coverageParts({ matched: totals.matched, pending: totals.pending, unknown: totals.unknown })
    : null;

  const cards = [
    {
      key: 'actual',
      label: t('card.actual'),
      hint: t('card.actualHint'),
      value: formatUsd(totals?.combinedActualUsd, locale),
      note: totals
        ? totals.probe.unpriced > 0
          ? t('card.actualNotePartial', {
              business: formatUsd(totals.actualUsd, locale),
              probe: formatUsd(totals.probe.actualUsd, locale),
              unpriced: formatNumber(totals.probe.unpriced, locale),
            })
          : t('card.actualNote', {
              business: formatUsd(totals.actualUsd, locale),
              probe: formatUsd(totals.probe.actualUsd, locale),
            })
        : undefined,
      extra: actualBar,
    },
    {
      key: 'probe',
      label: t('card.probe'),
      hint: t('card.probeHint'),
      value: formatUsd(totals?.probe.actualUsd, locale),
      note: totals
        ? t('card.probeNote', {
            calls: formatNumber(totals.probe.calls, locale),
            unpriced: formatNumber(totals.probe.unpriced, locale),
            input: formatNumber(totals.probe.input, locale),
            output: formatNumber(totals.probe.output, locale),
            cacheRead: formatNumber(totals.probe.cacheRead, locale),
            cacheCreation: formatNumber(totals.probe.cacheCreation, locale),
          })
        : undefined,
    },
    {
      key: 'listed',
      label: t('card.listed'),
      hint: t('card.listedHint'),
      value: formatUsd(totals?.combinedListedUsd, locale),
      note: totals
        ? t('card.listedNote', {
            business: formatUsd(totals.listedUsd, locale),
            probe: formatUsd(totals.probe.listedUsd, locale),
          })
        : undefined,
    },
    {
      key: 'requests',
      label: t('card.requests'),
      hint: t('card.requestsHint'),
      value: formatNumber(totals?.requests, locale),
      note: totals
        ? t('card.requestsNote', {
            matched: formatNumber(totals.matched, locale),
            pending: formatNumber(totals.pending, locale),
            unknown: formatNumber(totals.unknown, locale),
            notApplicable: formatNumber(totals.notApplicable, locale),
            quotaDerived: formatNumber(totals.quotaDerived, locale),
          })
        : undefined,
    },
    {
      key: 'coverage',
      label: t('card.coverage'),
      hint: t('card.coverageHint'),
      value: totals
        ? formatCoverage({ matched: totals.matched, pending: totals.pending, unknown: totals.unknown }, locale)
        : DASH,
      note: totals
        ? coverage && coverage.denominator > 0
          ? t('card.coverageNote', {
              matched: formatNumber(coverage.numerator, locale),
              denominator: formatNumber(coverage.denominator, locale),
            })
          : t('card.coverageEmpty')
        : undefined,
    },
  ];

  const noData =
    Boolean(report) &&
    totals !== undefined &&
    totals.requests === 0 &&
    totals.matched === 0 &&
    totals.pending === 0 &&
    totals.unknown === 0 &&
    totals.notApplicable === 0 &&
    totals.probe.calls === 0;

  return (
    <>
      <Flex vertical gap="middle">
        <Flex justify="space-between" align="flex-start" wrap gap="small">
          <Space direction="vertical" size={4}>
            <Typography.Title level={2}>{t('common:nav.cost')}</Typography.Title>
            <Typography.Text type="secondary">{t('subtitle')}</Typography.Text>
          </Space>
          <Space wrap>
            <Tag icon={<ClockCircleOutlined />}>{t('common:timezone.current', { timeZone })}</Tag>
            <Tooltip title={t('status.clickHint')}>
              <Button
                size="small"
                type="text"
                onClick={() => setTab('fresh')}
                aria-label={t('status.clickHint')}
              >
                <Tag color={ledgerColor}>{ledgerLabel}</Tag>
              </Button>
            </Tooltip>
            {updatedLabel ? <Typography.Text type="secondary">{updatedLabel}</Typography.Text> : null}
            <Button icon={<InfoCircleOutlined />} onClick={() => setNotesOpen(true)}>
              {t('actions.notes')}
            </Button>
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

        <ReportFilterBar controller={controller} />

        {freshness?.paused && tab !== 'fresh' ? (
          <Alert
            type="error"
            showIcon
            message={t('status.pausedTitle')}
            description={t('status.pausedDescription', { reasons: pauseText || t('status.pausedFallback') })}
            action={
              <Button size="small" onClick={() => setTab('fresh')}>
                {t('status.openFresh')}
              </Button>
            }
          />
        ) : null}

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

        <Row gutter={[12, 12]}>
          <Col xs={24} sm={12} xl={8}>
            <MetricCard
              label={cards[0].label}
              hint={cards[0].hint}
              value={cards[0].value}
              note={cards[0].note}
              extra={cards[0].extra}
              loading={reportQuery.isLoading}
            />
          </Col>
          {cards.slice(1).map((card) => (
            <Col key={card.key} xs={12} sm={6} xl={4}>
              <MetricCard
                label={card.label}
                hint={card.hint}
                value={card.value}
                note={card.note}
                loading={reportQuery.isLoading}
              />
            </Col>
          ))}
        </Row>

        {noData ? (
          <Alert
            type="info"
            showIcon
            message={controller.hasFilters ? t('common:state.noMatchTitle') : t('empty.title')}
            description={
              controller.hasFilters ? t('common:state.noMatchDescription') : t('empty.description')
            }
            action={
              controller.hasFilters ? (
                <Button size="small" onClick={controller.clearFilters}>
                  {t('common:action.clearFilters')}
                </Button>
              ) : (
                <Button size="small" onClick={() => navigate('/upstream')}>
                  {t('empty.openUpstream')}
                </Button>
              )
            }
          />
        ) : null}

        <Tabs
          activeKey={tab}
          onChange={(key) => setTab(key as CostTab)}
          items={[
            {
              key: 'trend',
              label: t(TAB_KEYS.trend),
              children: (
                <CostTrend
                  days={report?.days ?? []}
                  windowCombined={totals?.combinedActualUsd ?? null}
                  loading={reportQuery.isLoading}
                  error={reportQuery.error}
                  retrying={reportQuery.isFetching}
                  onRetry={() => {
                    void reportQuery.refetch();
                  }}
                  onPickDay={(day) => controller.setCustomRange(day, day)}
                  onClearFilters={controller.clearFilters}
                  hasFilters={controller.hasFilters}
                />
              ),
            },
            {
              key: 'mix',
              label: t(TAB_KEYS.mix),
              children: <CostMix totals={totals} loading={reportQuery.isLoading} />,
            },
            {
              key: 'fresh',
              label: t(TAB_KEYS.fresh),
              children: <CostFresh freshness={freshness} controller={controller} />,
            },
            {
              key: 'dims',
              label: t(TAB_KEYS.dims),
              children: (
                <CostDims
                  report={report}
                  loading={reportQuery.isLoading}
                  hasFilters={controller.hasFilters}
                  controller={controller}
                />
              ),
            },
            {
              key: 'records',
              label: t(TAB_KEYS.records),
              children: <CostRecords controller={controller} />,
            },
          ]}
        />
      </Flex>

      <Drawer
        open={notesOpen}
        onClose={() => setNotesOpen(false)}
        title={t('notes.title')}
        width={560}
        extra={
          <Button size="small" onClick={() => setNotesOpen(false)}>
            {t('common:action.close')}
          </Button>
        }
      >
        <Flex vertical gap="middle">
          {NOTE_KEYS.map((key) => (
            <Typography.Paragraph key={key}>{t(key)}</Typography.Paragraph>
          ))}
        </Flex>
      </Drawer>
    </>
  );
}
