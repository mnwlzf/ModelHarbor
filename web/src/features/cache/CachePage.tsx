import { useMemo } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, App, Button, Col, Flex, Row, Space, Tag, Tooltip, Typography } from 'antd';
import { ClockCircleOutlined, DollarOutlined, ReloadOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import {
  DASH,
  coverageParts,
  formatCacheHitRate,
  formatCoverage,
  formatNumber,
  formatShortTime,
  formatUsd,
} from '@/lib/format';
import { buildCostComparisonLink } from '../cost/report-range';
import ReportFilterBar from '../cost/report-filter-bar';
import { MetricCard, ReportError } from '../cost/report-parts';
import { useReportFilters } from '../cost/use-report-filters';
import { cacheSavingsParts } from './cache-calc';
import CacheCompose from './CacheCompose';
import CacheDims from './CacheDims';
import CacheTrend from './CacheTrend';

// FR-UI-018 / MH-SPEC-07 §5.3: cache & reuse. Five conclusion cards carry the numerator and
// denominator; direction composition, daily trend and five-dimension split follow. The
// header "compare with cost" link carries the same window and filters to /cost.
export default function CachePage() {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const navigate = useNavigate();
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const controller = useReportFilters('cache', { includeKey: true });

  const reportQuery = useQuery({
    queryKey: ['cache', 'report', controller.query],
    queryFn: () => api.cache(controller.query),
    refetchInterval: false,
  });

  const trendInput = useMemo(
    () => ({ ...controller.query, limit: Math.min(100, Math.max(1, controller.range.days || 1)) }),
    [controller.query, controller.range.days],
  );
  const trendQuery = useQuery({
    queryKey: ['cache', 'trend', trendInput],
    queryFn: () => api.cacheTrend(trendInput),
  });

  const report = reportQuery.data;
  const totals = report?.totals;

  const busy = reportQuery.isFetching;
  // FR-UX-004: a failed refresh is reported by the error banner only; the toast confirms
  // success so one event never shows on two feedback levels.
  const refresh = async () => {
    const result = await reportQuery.refetch();
    await queryClient.invalidateQueries({ queryKey: ['cache', 'trend'] });
    if (!result.error) message.success(t('common:message.refreshSuccess'));
  };

  const updatedLabel =
    reportQuery.dataUpdatedAt > 0
      ? t('updatedAt', {
          time: formatShortTime(new Date(reportQuery.dataUpdatedAt).toISOString(), locale, timeZone),
        })
      : null;

  const compareLink = buildCostComparisonLink(controller.range, controller.filters);

  const settled = totals ? totals.matched + totals.unpriced : 0;
  // A prompt-side total of 0 is only a real zero when no settled row was flagged as having
  // incomplete prompt-side tokens; otherwise it is unknown and shows "—".
  const promptKnown = Boolean(totals) && settled > 0 && ((totals?.prompt ?? 0) > 0 || (totals?.unreported ?? 0) === 0);
  const savings = totals
    ? cacheSavingsParts({ matched: totals.matched, unpriced: totals.unpriced, savingsRows: totals.savingsRows })
    : null;
  const coverage = totals
    ? coverageParts({
        matched: totals.matched,
        unpriced: totals.unpriced,
        pending: totals.pending,
        unknown: totals.unknown,
      })
    : null;

  const cards = [
    {
      key: 'hitRate',
      label: t('card.hitRate'),
      hint: t('card.hitRateHint'),
      value: totals ? formatCacheHitRate({ cacheRead: totals.cacheRead, prompt: totals.prompt }, locale) : DASH,
      note: totals
        ? totals.prompt > 0
          ? t('card.hitRateNote', {
              cacheRead: formatNumber(totals.cacheRead, locale),
              prompt: formatNumber(totals.prompt, locale),
            })
          : t('card.hitRateUnknown')
        : undefined,
      extra:
        totals && totals.unreported > 0 ? (
          <Typography.Text type="secondary">
            {t('card.unreported', { count: formatNumber(totals.unreported, locale) })}
          </Typography.Text>
        ) : undefined,
    },
    {
      key: 'prompt',
      label: t('card.prompt'),
      hint: t('card.promptHint'),
      value: promptKnown ? formatNumber(totals?.prompt, locale) : DASH,
      note: totals
        ? promptKnown
          ? t('card.promptNote', {
              input: formatNumber(totals.input, locale),
              cacheRead: formatNumber(totals.cacheRead, locale),
              cacheCreation: formatNumber(totals.cacheCreation, locale),
            })
          : t('card.promptUnknown')
        : undefined,
    },
    {
      key: 'netSaved',
      label: t('card.netSaved'),
      hint: t('card.netSavedHint'),
      value: formatUsd(totals?.netSavedUsd, locale),
      note: totals
        ? savings && savings.savingsRows > 0
          ? t('card.netSavedNote', {
              gross: formatUsd(totals.grossSavedUsd, locale),
              premium: formatUsd(totals.writePremiumUsd, locale),
              rows: formatNumber(savings.savingsRows, locale),
              missing: formatNumber(savings.unincluded, locale),
            })
          : t('card.netSavedUnknown')
        : undefined,
    },
    {
      key: 'cacheCost',
      label: t('card.cacheCost'),
      hint: t('card.cacheCostHint'),
      value: formatUsd(totals?.cacheCostUsd, locale),
      note: totals
        ? t('card.cacheCostNote', {
            read: formatUsd(totals.cacheReadCostUsd, locale),
            creation: formatUsd(totals.cacheCreationCostUsd, locale),
          })
        : undefined,
    },
    {
      key: 'coverage',
      label: t('card.coverage'),
      hint: t('card.coverageHint'),
      value: totals
        ? formatCoverage(
            {
              matched: totals.matched,
              unpriced: totals.unpriced,
              pending: totals.pending,
              unknown: totals.unknown,
            },
            locale,
          )
        : DASH,
      note: totals
        ? coverage && coverage.denominator > 0
          ? t('card.coverageNote', {
              matched: formatNumber(coverage.numerator, locale),
              denominator: formatNumber(coverage.denominator, locale),
            })
          : t('card.coverageUnknown')
        : undefined,
    },
  ];

  const noSettled =
    Boolean(report) &&
    totals !== undefined &&
    totals.matched === 0 &&
    totals.unpriced === 0 &&
    totals.pending === 0 &&
    totals.unknown === 0 &&
    totals.notApplicable === 0;
  const noMatched = Boolean(report) && totals !== undefined && totals.matched + totals.unpriced === 0;

  return (
    <Flex vertical gap="middle">
      <Flex justify="space-between" align="flex-start" wrap gap="small">
        <Space direction="vertical" size={4}>
          <Typography.Title level={2}>{t('common:nav.cache')}</Typography.Title>
          <Typography.Text type="secondary">{t('subtitle')}</Typography.Text>
        </Space>
        <Space wrap>
          <Tag icon={<ClockCircleOutlined />}>{t('common:timezone.current', { timeZone })}</Tag>
          {updatedLabel ? <Typography.Text type="secondary">{updatedLabel}</Typography.Text> : null}
          <Tooltip title={t('compareCostHint')}>
            <Button
              href={compareLink}
              icon={<DollarOutlined />}
              onClick={(event) => {
                // FR-UX-021: keep the semantic link (copy/open in new tab) while
                // navigating inside the SPA instead of reloading every report query.
                event.preventDefault();
                navigate(compareLink);
              }}
            >
              {t('compareCost')}
            </Button>
          </Tooltip>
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

      <Alert type="info" showIcon message={t('docHint')} />

      <ReportFilterBar controller={controller} />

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
        {cards.map((card) => (
          <Col key={card.key} xs={24} sm={12} xl={4}>
            <MetricCard
              label={card.label}
              hint={card.hint}
              value={card.value}
              note={card.note}
              extra={card.extra}
              loading={reportQuery.isLoading}
            />
          </Col>
        ))}
      </Row>

      {noSettled ? (
        <Alert
          type="info"
          showIcon
          message={controller.hasFilters ? t('common:state.noMatchTitle') : t('empty.all')}
          description={controller.hasFilters ? t('common:state.noMatchDescription') : undefined}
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
      ) : noMatched ? (
        <Alert type="info" showIcon message={t('empty.pending')} />
      ) : null}

      <CacheCompose totals={totals} loading={reportQuery.isLoading} />

      <CacheTrend
        days={trendQuery.data?.days ?? []}
        loading={trendQuery.isLoading}
        error={trendQuery.error}
        retrying={trendQuery.isFetching}
        onRetry={() => {
          void trendQuery.refetch();
        }}
        hasFilters={controller.hasFilters}
        onClearFilters={controller.clearFilters}
      />

      <CacheDims
        report={report}
        loading={reportQuery.isLoading}
        hasFilters={controller.hasFilters}
        controller={controller}
      />
    </Flex>
  );
}
