import { useEffect, useMemo, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, App, Button, DatePicker, Flex, Input, Popover, Select, Tooltip } from 'antd';
import { FilterOutlined, ReloadOutlined, SettingOutlined } from '@ant-design/icons';
import dayjs, { type Dayjs } from 'dayjs';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { PageToolbar } from '@/app/page-toolbar';
import { errorText } from '@/lib/errors';
import {
  DASH,
  coverageParts,
  decimalSharePercent,
  formatCoverage,
  formatNumber,
  formatShortTime,
  formatUsd,
} from '@/lib/format';
import BillingScheduleModal from './BillingScheduleModal';
import CostDims from './CostDims';
import CostFresh from './CostFresh';
import CostMix from './CostMix';
import CostRecords from './CostRecords';
import CostSources, { CostScopePath } from './CostSources';
import CostTrend from './CostTrend';
import { costScopeParams, resolveCostScope, type CostScope } from './cost-scope';
import { codeLabel } from './report-labels';
import { ConclusionBand, ReportError } from './report-parts';
import {
  REPORT_PRESETS,
  shiftDay,
  type RangeViolation,
  type ReportPreset,
} from './report-range';
import { useReportFilters } from './use-report-filters';

// FR-UI-016 / MH-SPEC-07 §5.1: amounts & consumption. FR-UX-019: the page is a full-screen
// data page: filter card -> table panel (stat bar + view chips + scrolling table + footer).
// The window, the view and the dimension live in the URL; the shell breadcrumb already names
// the page, so the content area starts with the filters.
const COST_TABS = ['sources', 'trend', 'mix', 'fresh', 'dims', 'records'] as const;
type CostTab = (typeof COST_TABS)[number];

const TAB_KEYS: Record<CostTab, string> = {
  sources: 'sources.tab',
  trend: 'tab.trend',
  mix: 'tab.mix',
  fresh: 'tab.fresh',
  dims: 'tab.dims',
  records: 'tab.records',
};

// Views that own a table panel (stat bar + scrolling table + footer).
const TABLE_TABS: readonly CostTab[] = ['sources', 'trend', 'dims', 'records'];

const PRESET_KEYS: Record<ReportPreset, string> = {
  today: 'common:filter.presetToday',
  yesterday: 'common:filter.presetYesterday',
  '7d': 'common:filter.preset7d',
  '30d': 'common:filter.preset30d',
  custom: 'common:filter.presetCustom',
};

const VIOLATION_KEYS: Record<RangeViolation, string> = {
  order: 'common:filter.violationOrder',
  future: 'common:filter.violationFuture',
  too_old: 'common:filter.violationTooOld',
  too_long: 'common:filter.violationTooLong',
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

interface Option {
  value: number;
  label: string;
}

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
  const [modelDraft, setModelDraft] = useState(controller.filters.model ?? '');
  const [scheduleOpen, setScheduleOpen] = useState(false);

  useEffect(() => {
    setModelDraft(controller.filters.model ?? '');
  }, [controller.filters.model]);

  const rawTab = controller.getExtra('Tab');
  const tab: CostTab = isCostTab(rawTab) ? rawTab : 'sources';
  const setTab = (next: CostTab) => controller.setExtra('Tab', next === 'sources' ? undefined : next, true);

  const reportQuery = useQuery({
    queryKey: ['consumption', 'report', controller.query],
    queryFn: () => api.consumption(controller.query),
  });
  // FR-UX-001: the filter options come from the same shared queries the other report pages
  // use, so switching pages never refetches them twice.
  const sourcesQuery = useQuery({ queryKey: ['key-sources'], queryFn: api.keySources });
  const keysQuery = useQuery({ queryKey: ['downstream-keys'], queryFn: api.listKeys });

  const report = reportQuery.data;
  const totals = report?.totals;
  const freshness = report?.freshness;
  const { range, filters, today } = controller;

  const busy = reportQuery.isFetching || sourcesQuery.isFetching || keysQuery.isFetching;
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
  const ledgerDot =
    ledgerState === 'paused'
      ? 'error'
      : ledgerState === 'pending'
        ? 'warning'
        : ledgerState === 'normal'
          ? 'success'
          : 'default';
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

  const windowSummary = t('common:filter.windowSummary', {
    start: range.start,
    end: range.end,
    days: formatNumber(range.days, locale),
    timeZone,
  });

  const probeShareText = totals ? decimalSharePercent(totals.probe.actualUsd, totals.combinedActualUsd, locale) : DASH;
  const coverage = totals
    ? coverageParts({ matched: totals.matched, pending: totals.pending, unknown: totals.unknown })
    : null;

  // FR-UX-019: one compact stat bar replaces the conclusion-card stack; every number keeps
  // its own tooltip so the exact basis stays one hover away.
  const stats = [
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

  const sources = useMemo(() => sourcesQuery.data?.sites ?? [], [sourcesQuery.data]);
  const scope = resolveCostScope(filters, sources, report);
  const pickScope = (next: CostScope) => controller.setMany(costScopeParams(next));
  const allAccounts = useMemo(
    () => sources.flatMap((site) => site.accounts.map((account) => ({ site, account }))),
    [sources],
  );
  const allTokens = useMemo(
    () =>
      sources.flatMap((site) =>
        site.accounts.flatMap((account) => account.tokens.map((token) => ({ site, account, token }))),
      ),
    [sources],
  );

  const siteOptions = useMemo<Option[]>(
    () =>
      sources.map((site) => ({
        value: site.id,
        label: site.name || t('common:filter.siteFallback', { id: site.id }),
      })),
    [sources, t, i18n.resolvedLanguage],
  );

  const accountOptions = useMemo<Option[]>(() => {
    const options: Option[] = allAccounts
      .filter(({ site }) => filters.siteId === undefined || site.id === filters.siteId)
      .map(({ site, account }) => ({
        value: account.id,
        label:
          [site.name, account.name].filter(Boolean).join(' / ') ||
          t('common:filter.accountFallback', { id: account.id }),
      }));
    if (filters.accountId !== undefined && !options.some((option) => option.value === filters.accountId)) {
      const found = allAccounts.find(({ account }) => account.id === filters.accountId);
      options.unshift({
        value: filters.accountId,
        label: found
          ? [found.site.name, found.account.name].filter(Boolean).join(' / ')
          : t('common:filter.accountFallback', { id: filters.accountId }),
      });
    }
    return options;
  }, [allAccounts, filters.siteId, filters.accountId, t, i18n.resolvedLanguage]);

  const tokenOptions = useMemo<Option[]>(() => {
    const options: Option[] = allTokens
      .filter(
        ({ site, account }) =>
          (filters.siteId === undefined || site.id === filters.siteId) &&
          (filters.accountId === undefined || account.id === filters.accountId),
      )
      .map(({ site, account, token }) => ({
        value: token.id,
        label:
          [site.name, account.name, token.name].filter(Boolean).join(' / ') ||
          t('common:filter.tokenFallback', { id: token.id }),
      }));
    if (filters.tokenId !== undefined && !options.some((option) => option.value === filters.tokenId)) {
      const found = allTokens.find(({ token }) => token.id === filters.tokenId);
      options.unshift({
        value: filters.tokenId,
        label: found
          ? [found.site.name, found.account.name, found.token.name].filter(Boolean).join(' / ')
          : t('common:filter.tokenFallback', { id: filters.tokenId }),
      });
    }
    return options;
  }, [allTokens, filters.siteId, filters.accountId, filters.tokenId, t, i18n.resolvedLanguage]);

  const keyOptions = useMemo<Option[]>(() => {
    const options: Option[] = (keysQuery.data ?? [])
      .filter((key): key is typeof key & { id: number } => key.id !== undefined)
      .map((key) => ({
        value: key.id,
        label: key.name || t('common:filter.keyFallback', { id: key.id }),
      }));
    if (filters.keyId !== undefined && !options.some((option) => option.value === filters.keyId)) {
      const found = (keysQuery.data ?? []).find((key) => key.id === filters.keyId);
      options.unshift({
        value: filters.keyId,
        label: found?.name || t('common:filter.keyFallback', { id: filters.keyId }),
      });
    }
    return options;
  }, [keysQuery.data, filters.keyId, t, i18n.resolvedLanguage]);

  const optionsError = sourcesQuery.error ?? keysQuery.error;
  const violationText = range.violations.map((violation) => t(VIOLATION_KEYS[violation])).join(', ');

  const rangeValue: [Dayjs, Dayjs] = [dayjs(range.start), dayjs(range.end)];
  const disabledDate = (current: Dayjs | null): boolean => {
    if (!current) return false;
    const day = current.format('YYYY-MM-DD');
    return day > today || day < shiftDay(today, -30);
  };

  const applyModelDraft = () => {
    const next = modelDraft.trim();
    if (next !== (filters.model ?? '')) controller.setModel(next || undefined);
  };

  const advancedFilterCount =
    (filters.siteId !== undefined ? 1 : 0) +
    (filters.accountId !== undefined ? 1 : 0) +
    (filters.tokenId !== undefined ? 1 : 0) +
    (filters.keyId !== undefined ? 1 : 0);

  const advancedFilters = (
    <Flex vertical gap="middle" className="mh-dp-popover">
      <label className="mh-dp-pop-field">
        <span>{t('common:filter.site')}</span>
        <Select<number>
          size="small"
          allowClear
          showSearch
          optionFilterProp="label"
          value={filters.siteId}
          loading={sourcesQuery.isLoading}
          placeholder={t('common:filter.allSites')}
          aria-label={t('common:filter.site')}
          options={siteOptions}
          onChange={(value?: number) => controller.selectSite(value)}
        />
      </label>
      <label className="mh-dp-pop-field">
        <span>{t('common:filter.account')}</span>
        <Select<number>
          size="small"
          allowClear
          showSearch
          optionFilterProp="label"
          value={filters.accountId}
          loading={sourcesQuery.isLoading}
          placeholder={t('common:filter.allAccounts')}
          aria-label={t('common:filter.account')}
          options={accountOptions}
          onChange={(value?: number) => controller.selectAccount(value)}
        />
      </label>
      <label className="mh-dp-pop-field">
        <span>{t('common:filter.token')}</span>
        <Select<number>
          size="small"
          allowClear
          showSearch
          optionFilterProp="label"
          value={filters.tokenId}
          loading={sourcesQuery.isLoading}
          placeholder={t('common:filter.allTokens')}
          aria-label={t('common:filter.token')}
          options={tokenOptions}
          onChange={(value?: number) => controller.selectToken(value)}
        />
      </label>
      <label className="mh-dp-pop-field">
        <span>{t('common:filter.key')}</span>
        <Select<number>
          size="small"
          allowClear
          showSearch
          optionFilterProp="label"
          value={filters.keyId}
          loading={keysQuery.isLoading}
          placeholder={t('common:filter.allKeys')}
          aria-label={t('common:filter.key')}
          options={keyOptions}
          onChange={(value?: number) => controller.selectKey(value)}
        />
      </label>
    </Flex>
  );

  const filterTags: Array<{ key: string; label: string; onClose: () => void }> = [];
  if (controller.hasWindowFilter) {
    filterTags.push({
      key: 'window',
      label: `${t('common:filter.preset')}: ${t(PRESET_KEYS[range.preset])} (${range.start} ~ ${range.end})`,
      onClose: () => controller.setPreset(controller.defaultPreset),
    });
  }
  if (filters.siteId !== undefined) {
    filterTags.push({
      key: 'site',
      label: `${t('common:filter.site')}: ${
        siteOptions.find((option) => option.value === filters.siteId)?.label ??
        t('common:filter.siteFallback', { id: filters.siteId })
      }`,
      onClose: () => controller.selectSite(undefined),
    });
  }
  if (filters.accountId !== undefined) {
    filterTags.push({
      key: 'account',
      label: `${t('common:filter.account')}: ${
        accountOptions.find((option) => option.value === filters.accountId)?.label ??
        t('common:filter.accountFallback', { id: filters.accountId })
      }`,
      onClose: () => controller.selectAccount(undefined),
    });
  }
  if (filters.tokenId !== undefined) {
    filterTags.push({
      key: 'token',
      label: `${t('common:filter.token')}: ${
        tokenOptions.find((option) => option.value === filters.tokenId)?.label ??
        t('common:filter.tokenFallback', { id: filters.tokenId })
      }`,
      onClose: () => controller.selectToken(undefined),
    });
  }
  if (filters.keyId !== undefined) {
    filterTags.push({
      key: 'key',
      label: `${t('common:filter.key')}: ${
        keyOptions.find((option) => option.value === filters.keyId)?.label ??
        t('common:filter.keyFallback', { id: filters.keyId })
      }`,
      onClose: () => controller.selectKey(undefined),
    });
  }
  if (filters.model) {
    filterTags.push({
      key: 'model',
      label: `${t('common:filter.model')}: ${filters.model}`,
      onClose: () => {
        setModelDraft('');
        controller.setModel(undefined);
      },
    });
  }

  const resultCountLabel =
    totals === undefined
      ? DASH
      : t('toolbar.count', { count: formatNumber(totals.requests, locale) });

  // DEC-017: the conclusion area is the shared card band; the probe share keeps its own
  // label and now shows the share as its value. An unknown share is still not shown.
  const statBar = (
    <ConclusionBand
      items={
        probeShareText !== DASH
          ? [
              ...stats,
              {
                key: 'probeShare',
                label: t('card.probeShareLabel'),
                hint: t('card.probeHint'),
                value: probeShareText,
              },
            ]
          : stats
      }
      loading={reportQuery.isLoading && !report}
      meta={`${windowSummary}${updatedLabel ? ` · ${updatedLabel}` : ''}`}
    />
  );

  const viewChips = (
    <div className="mh-dp-quickfilters">
      <div className="mh-dp-quickgroup">
        <span className="mh-dp-quicklabel">{t('tab.label')}</span>
        {COST_TABS.map((key) => (
          <button
            key={key}
            type="button"
            className={`mh-dp-chip${tab === key ? ' is-active' : ''}`}
            aria-pressed={tab === key}
            onClick={() => setTab(key)}
          >
            <span>{t(TAB_KEYS[key])}</span>
          </button>
        ))}
      </div>
    </div>
  );

  const tabContent = (
    <>
      {tab === 'sources' ? (
        <CostSources scope={scope} sites={sources} report={report}
          loading={reportQuery.isLoading || sourcesQuery.isLoading} onPick={pickScope}
          onRecords={() => controller.setMany(costScopeParams(scope, 'records'))} />
      ) : null}
      {tab === 'trend' ? (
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
      ) : null}
      {tab === 'mix' ? <CostMix totals={totals} loading={reportQuery.isLoading} /> : null}
      {tab === 'fresh' ? <CostFresh freshness={freshness} controller={controller} /> : null}
      {tab === 'dims' ? (
        <CostDims
          report={report}
          loading={reportQuery.isLoading}
          hasFilters={controller.hasFilters}
          controller={controller}
        />
      ) : null}
      {tab === 'records' ? <CostRecords controller={controller} /> : null}
    </>
  );

  return (
    <Flex vertical gap="middle" className="mh-dp-page">
      {/* FR-UX-001: the ledger state tag lives in the shell utility bar; the content area
          starts with the filter card. */}
      <PageToolbar>
        <Tooltip title={t('status.clickHint')}>
          <Button
            size="small"
            type="text"
            onClick={() => setTab('fresh')}
            aria-label={t('status.clickHint')}
          >
            <span className="mh-dp-status">
              <i className={`mh-dp-dot is-${ledgerDot}`} />
              {ledgerLabel}
            </span>
          </Button>
        </Tooltip>
        {updatedLabel ? <span className="mh-dp-secondary">{updatedLabel}</span> : null}
        <Button size="small" icon={<SettingOutlined />} onClick={() => setScheduleOpen(true)}>
          {t('schedule.title')}
        </Button>
      </PageToolbar>
      {scheduleOpen ? <BillingScheduleModal onClose={() => setScheduleOpen(false)} /> : null}

      <section className="mh-dp-filters">
        <div className="mh-dp-toolbar">
          <Select<ReportPreset>
            size="small"
            value={range.preset}
            aria-label={t('common:filter.preset')}
            options={REPORT_PRESETS.map((preset) => ({ value: preset, label: t(PRESET_KEYS[preset]) }))}
            onChange={(value) => controller.setPreset(value)}
          />
          {range.preset === 'custom' ? (
            <DatePicker.RangePicker
              size="small"
              allowClear={false}
              value={rangeValue}
              format="YYYY-MM-DD"
              disabledDate={disabledDate}
              placeholder={[t('common:filter.fromDate'), t('common:filter.toDate')]}
              aria-label={t('common:filter.customRange')}
              onChange={(values) => {
                if (values && values[0] && values[1]) {
                  controller.setCustomRange(values[0].format('YYYY-MM-DD'), values[1].format('YYYY-MM-DD'));
                }
              }}
            />
          ) : null}
          <Input.Search
            size="small"
            allowClear
            value={modelDraft}
            placeholder={t('common:filter.modelPlaceholder')}
            aria-label={t('common:filter.model')}
            enterButton={t('common:action.search')}
            onChange={(event) => {
              setModelDraft(event.target.value);
              if (event.target.value === '') controller.setModel(undefined);
            }}
            onSearch={(value) => {
              const next = value.trim();
              if (next !== (filters.model ?? '')) controller.setModel(next || undefined);
            }}
            onBlur={applyModelDraft}
          />
          <Popover trigger="click" placement="bottomLeft" arrow={false} content={advancedFilters}>
            <Button size="small" icon={<FilterOutlined />}>
              {advancedFilterCount > 0
                ? t('filters.moreActive', { count: advancedFilterCount })
                : t('filters.more')}
            </Button>
          </Popover>
          <div className="mh-dp-toolbar-right">
            <Tooltip title={t('toolbar.countHint')}>
              <span className="mh-dp-count-pill">{resultCountLabel}</span>
            </Tooltip>
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={busy}
              disabled={busy}
              onClick={() => void refresh()}
            >
              {t('common:action.refresh')}
            </Button>
          </div>
        </div>

        <div className="mh-dp-chips">
          <div className="mh-dp-filter-tags">
            {filterTags.length > 0 ? (
              filterTags.map((tag) => (
                <button
                  key={tag.key}
                  type="button"
                  className="mh-dp-chip"
                  aria-label={tag.label}
                  onClick={tag.onClose}
                >
                  <span>{tag.label}</span>
                  <span className="mh-dp-chip-count">×</span>
                </button>
              ))
            ) : (
              <span className="mh-dp-secondary">{windowSummary}</span>
            )}
          </div>
          <Button
            type="link"
            size="small"
            disabled={!controller.hasFilters || busy}
            onClick={controller.clearFilters}
          >
            {t('common:action.clearFilters')}
          </Button>
        </div>

        <CostScopePath scope={scope} onPick={pickScope} label={(kind, id) => {
          const name = kind === 'site' ? sources.find((site) => site.id === id)?.name ?? report?.sites.find((group) => group.id === id)?.name
            : kind === 'account' ? allAccounts.find(({ account }) => account.id === id)?.account.name ?? report?.accounts.find((group) => group.id === id)?.name
              : allTokens.find(({ token }) => token.id === id)?.token.name ?? report?.tokens.find((group) => group.id === id)?.name;
          return name || t(kind === 'site' ? 'common:filter.siteFallback' : kind === 'account' ? 'common:filter.accountFallback' : 'common:filter.tokenFallback', { id });
        }} />

        {range.violations.length > 0 || optionsError || reportQuery.isError ? (
          <Flex vertical gap="small" className="mh-dp-toolbar-errors">
            {range.violations.length > 0 ? (
              <Alert
                type="warning"
                showIcon
                message={t('common:filter.rangeInvalid', { reasons: violationText })}
                action={
                  <Button size="small" onClick={() => controller.setPreset(controller.defaultPreset)}>
                    {t('empty.restoreWindow')}
                  </Button>
                }
              />
            ) : null}
            {optionsError ? (
              <Alert
                type="warning"
                showIcon
                message={t('common:filter.optionsError')}
                description={errorText(optionsError)}
                action={
                  <Button
                    size="small"
                    onClick={() => {
                      void sourcesQuery.refetch();
                      void keysQuery.refetch();
                    }}
                  >
                    {t('common:action.retry')}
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
          </Flex>
        ) : null}
      </section>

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

      {noData && tab !== 'sources' ? (
        <Alert
          type="info"
          showIcon
          message={controller.hasFilters ? t('common:state.noMatchTitle') : t('empty.title')}
          description={controller.hasFilters ? t('common:state.noMatchDescription') : t('empty.description')}
          action={
            <Flex vertical gap={4} align="flex-end">
              {controller.hasWindowFilter ? (
                 <Button size="small" onClick={() => controller.setPreset(controller.defaultPreset)}>
                  {t('empty.restoreWindow')}
                </Button>
              ) : null}
              {controller.hasFilters ? (
                <Button size="small" onClick={controller.clearFilters}>
                  {t('common:action.clearFilters')}
                </Button>
              ) : (
                <Button size="small" onClick={() => navigate('/upstream')}>
                  {t('empty.openUpstream')}
                </Button>
              )}
            </Flex>
          }
        />
      ) : null}

      {TABLE_TABS.includes(tab) ? (
        <section className="mh-dp-panel">
          {statBar}
          {viewChips}
          {tabContent}
        </section>
      ) : (
        <>
          <section className="mh-dp-card">
            {statBar}
            {viewChips}
          </section>
          {tabContent}
        </>
      )}

      <details className="mh-dp-notes" aria-label={t('actions.notes')}>
        <summary>{t('notes.title')}</summary>
        <span className="mh-dp-secondary">{t('subtitle')}</span>
        <ul>
          {NOTE_KEYS.map((key) => (
            <li key={key}>{t(key)}</li>
          ))}
        </ul>
      </details>
    </Flex>
  );
}
