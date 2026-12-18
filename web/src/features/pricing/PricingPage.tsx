import { useEffect, useMemo, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  ConfigProvider,
  Flex,
  InputNumber,
  Select,
  Tag,
  Tooltip,
} from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { useTheme } from '@/app/theme';
import { PageToolbar } from '@/app/page-toolbar';
import { formatNumber, formatShortTime } from '@/lib/format';
import { ReportError } from '../cost/report-parts';
import { useReportFilters } from '../cost/use-report-filters';
import PricingChanges, { usePricingChangesColumns } from './PricingChanges';
import PricingModels, { usePricingModelsColumns } from './PricingModels';
import PricingRecords, { usePricingRecordsColumns } from './PricingRecords';
import PricingSeriesDrawer, { type PricingSeriesFocus } from './PricingSeriesDrawer';
import PricingUpstreams, { usePricingUpstreamsColumns } from './PricingUpstreams';
import ReportFilterToolbar from './ReportFilterToolbar';
import {
  PRICE_FLAGS,
  filterPriceChanges,
  filterPriceUpstreams,
  normalizePriceFlag,
  sortPriceChanges,
  type PriceFlag,
} from './pricing-utils';

// FR-UI-017 / MH-SPEC-07 §5.2: price audit. The stat bar and the anomaly chips are clickable
// toggles for the client-side "only show ..." filter (priceFlag); the page never auto-refreshes
// and shows "updated at HH:mm:ss" with a manual refresh button. The trend drawer only requests
// /pricing/series once a model is chosen.
// FR-UX-019: full-screen data page. The table body is the only scroll container; its height is
// measured from the panel that owns the remaining vertical space.
const PRICE_TABS = ['changes', 'upstreams', 'models', 'records'] as const;
type PriceTab = (typeof PRICE_TABS)[number];

const PAGE_SIZES = [10, 20, 50, 100] as const;
const DEFAULT_PAGE_SIZE = 20;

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
  const { tokens } = useTheme();
  const navigate = useNavigate();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const controller = useReportFilters('price', { includeKey: false });
  const [seriesFocus, setSeriesFocus] = useState<PricingSeriesFocus | null>(null);
  const [clientPage, setClientPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(DEFAULT_PAGE_SIZE);
  const [jumpDraft, setJumpDraft] = useState('');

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

  // FR-BILL-028: the log detail keeps server-side paging through the URL page parameter.
  const recordsQuery = useQuery({
    queryKey: ['pricing', 'records', controller.query, controller.page, pageSize],
    queryFn: () =>
      api.pricingRecords({ ...controller.query, page: controller.page, pageSize }),
  });

  const report = reportQuery.data;
  const totals = report?.totals;

  const busy = reportQuery.isFetching || recordsQuery.isFetching;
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
  const allModels = report?.models ?? [];

  const flagOptions = [
    { value: '', label: t('filter.flagAll') },
    ...PRICE_FLAGS.map((value) => ({ value, label: t(FLAG_LABEL_KEYS[value]) })),
  ];
  const flagSelect = (
    <Select<string>
      size="small"
      className="w-40"
      value={flag}
      aria-label={t('filter.flagLabel')}
      options={flagOptions}
      onChange={(value: string) => setFlag(normalizePriceFlag(value))}
    />
  );
  const flagTags = flag
    ? [{ key: 'flag', label: `${t('filter.flagLabel')}: ${t(FLAG_LABEL_KEYS[flag])}`, onClose: () => setFlag('') }]
    : [];
  const hasAnyFilter = controller.hasFilters || flag !== '';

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
  const coverageStats = cards.filter((card) => card.group === 'coverage');
  const anomalyStats = cards.filter((card) => card.group === 'anomaly');

  // FR-UX-001: the shell breadcrumb already names the page, so the content area starts with
  // the filters and the state tag sits in the shell utility bar.
  const headerState: { key: string; color: string } | null = totals
    ? noRows
      ? { key: 'header.stateEmpty', color: 'default' }
      : (totals.raises ?? 0) > 0 || (totals.aboveConfigured ?? 0) > 0
        ? { key: 'header.stateAttention', color: 'warning' }
        : { key: 'header.stateOk', color: 'success' }
    : null;

  const changesColumns = usePricingChangesColumns(setSeriesFocus);
  const upstreamColumns = usePricingUpstreamsColumns(setSeriesFocus);
  const modelColumns = usePricingModelsColumns(setSeriesFocus, (model) => {
    controller.setMany({ Model: model, Tab: 'upstreams' });
  });
  const recordColumns = usePricingRecordsColumns();
  const activeColumns = {
    changes: changesColumns,
    upstreams: upstreamColumns,
    models: modelColumns,
    records: recordColumns,
  }[tab];

  const rows = useMemo(() => {
    if (tab === 'changes') return filteredChanges;
    if (tab === 'upstreams') return filteredUpstreams;
    if (tab === 'models') return allModels;
    return [];
  }, [tab, filteredChanges, filteredUpstreams, allModels]);

  const serverPaged = tab === 'records';
  const total = serverPaged ? (recordsQuery.data?.total ?? 0) : rows.length;
  const page = serverPaged ? controller.page : clientPage;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const visibleRows = serverPaged
    ? (recordsQuery.data?.items ?? [])
    : rows.slice((safePage - 1) * pageSize, safePage * pageSize);

  useEffect(() => {
    setClientPage(1);
    setJumpDraft('');
  }, [tab, flag, controller.query, pageSize]);

  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    const next = Math.min(Math.max(1, parsed), pageCount);
    if (serverPaged) controller.setPage(next);
    else setClientPage(next);
  };
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };
  const changePageSize = (nextSize: number) => {
    setPageSize(nextSize);
    setClientPage(1);
    if (serverPaged) controller.setPage(1);
  };

  const countLabel =
    tab === 'changes'
      ? t('changes.count', { count: formatNumber(filteredChanges.length, locale) })
      : tab === 'upstreams'
        ? t('upstreams.count', { count: formatNumber(filteredUpstreams.length, locale) })
        : tab === 'models'
          ? t('models.count', { count: formatNumber(allModels.length, locale) })
          : t('records.count', { count: formatNumber(recordsQuery.data?.total ?? 0, locale) });

  const tableTheme = useMemo(
    () => ({
      components: {
        Table: {
          headerBg: tokens.bgSunken,
          headerColor: tokens.textTertiary,
          borderColor: tokens.borderSubtle,
          rowHoverBg: tokens.bgSunken,
          cellPaddingBlockSM: 5,
          cellPaddingInlineSM: 6,
          cellFontSizeSM: 11,
          headerSplitColor: tokens.borderSubtle,
          headerBorderRadius: 0,
        },
      },
    }),
    [tokens],
  );

  return (
    <Flex vertical gap="middle" className="mh-dp-page">
      <PageToolbar>
        {headerState ? <Tag color={headerState.color}>{t(headerState.key)}</Tag> : null}
      </PageToolbar>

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

      {recordsQuery.isError ? (
        <ReportError
          title={t('error.records')}
          error={recordsQuery.error}
          onRetry={() => {
            void recordsQuery.refetch();
          }}
          retrying={recordsQuery.isFetching}
          triage={<Link to="/requests">{t('error.triage')}</Link>}
        />
      ) : null}

      <ReportFilterToolbar
        controller={controller}
        extra={flagSelect}
        extraTags={flagTags}
        onClearAll={clearAll}
        clearDisabled={!hasAnyFilter || busy}
        right={
          <>
            <Tooltip title={updatedLabel ?? t('card.clickHint')}>
              <span className="mh-dp-count-pill">{countLabel}</span>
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
          </>
        }
      />

      {noRows ? (
        <Alert
          type="info"
          showIcon
          message={t('empty.all')}
          action={
            hasAnyFilter ? (
              <Button size="small" onClick={clearAll}>
                {t('common:action.clearFilters')}
              </Button>
            ) : undefined
          }
        />
      ) : noMatched ? (
        <Alert type="info" showIcon message={t('empty.pending')} />
      ) : null}

      <section className="mh-dp-panel">
        <div className={`mh-dp-statbar${reportQuery.isLoading && !report ? ' is-loading' : ''}`}>
          {coverageStats.map((stat) => (
            <Tooltip key={stat.key} title={stat.hint}>
              <span className="mh-dp-stat">
                <span>{stat.label}</span>
                <b className="mh-dp-stat-value">{stat.value}</b>
                {stat.note ? <span className="mh-dp-stat-note">{stat.note}</span> : null}
              </span>
            </Tooltip>
          ))}
          {totals ? (
            <span className="mh-dp-statbar-meta">
              {t('card.rateChanges', { count: formatNumber(totals.rateChanges, locale) })}
            </span>
          ) : null}
          {updatedLabel ? <span className="mh-dp-statbar-meta">{updatedLabel}</span> : null}
        </div>

        <div className="mh-dp-quickfilters">
          <div className="mh-dp-quickgroup">
            {PRICE_TABS.map((key) => (
              <button
                key={key}
                type="button"
                className={`mh-dp-chip${tab === key ? ' is-active' : ''}`}
                aria-pressed={tab === key}
                disabled={busy}
                onClick={() => setTab(key)}
              >
                <span>{t(TAB_KEYS[key])}</span>
              </button>
            ))}
          </div>
          <div className="mh-dp-quickgroup">
            <Tooltip title={t('card.clickHint')}>
              <span className="mh-dp-quicklabel">{t('card.group.anomaly')}</span>
            </Tooltip>
            {anomalyStats.map((stat) => (
              <Tooltip key={stat.key} title={stat.hint}>
                <button
                  type="button"
                  className={`mh-dp-chip${flag === stat.flag ? ' is-active' : ''}`}
                  aria-pressed={flag === stat.flag}
                  aria-label={flag === stat.flag ? `${stat.label} · ${t('card.active')}` : stat.label}
                  disabled={busy}
                  onClick={() => toggleFlag(stat.flag as PriceFlag)}
                >
                  <span>{stat.label}</span>
                  <span className="mh-dp-chip-count">{stat.value}</span>
                </button>
              </Tooltip>
            ))}
          </div>
          {activeColumns.control}
        </div>

        <div className="mh-dp-table-scroll" ref={tableScrollRef}>
          <ConfigProvider theme={tableTheme}>
            {tab === 'changes' ? (
              <PricingChanges
                changes={visibleRows as typeof filteredChanges}
                totalCount={reportChanges.length}
                flagActive={flag !== ''}
                loading={reportQuery.isLoading}
                error={reportQuery.error}
                columns={changesColumns.columns}
                bodyHeight={tableBodyHeight}
                onOpenSeries={setSeriesFocus}
              />
            ) : tab === 'upstreams' ? (
              <PricingUpstreams
                upstreams={visibleRows as typeof filteredUpstreams}
                totalCount={reportUpstreams.length}
                flagActive={flag !== ''}
                loading={reportQuery.isLoading}
                error={reportQuery.error}
                columns={upstreamColumns.columns}
                bodyHeight={tableBodyHeight}
                onOpenSeries={setSeriesFocus}
              />
            ) : tab === 'models' ? (
              <PricingModels
                models={visibleRows as typeof allModels}
                loading={reportQuery.isLoading}
                error={reportQuery.error}
                columns={modelColumns.columns}
                bodyHeight={tableBodyHeight}
                onOpenSeries={setSeriesFocus}
              />
            ) : (
              <PricingRecords
                items={recordsQuery.data?.items ?? []}
                total={recordsQuery.data?.total ?? 0}
                loading={recordsQuery.isLoading}
                error={recordsQuery.error}
                controller={controller}
                columns={recordColumns.columns}
                bodyHeight={tableBodyHeight}
                onOpenRequest={(requestId) => {
                  const id = encodeURIComponent(String(requestId));
                  navigate(`/requests?q=${id}&request=${id}`);
                }}
              />
            )}
          </ConfigProvider>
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
            <span className="mh-dp-page-size">
              <span>{t('footer.pageSizePrefix')}</span>
              <Select<number>
                size="small"
                className="mh-dp-page-size-select"
                value={pageSize}
                aria-label={t('footer.pageSizeAria')}
                options={PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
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
            <Button
              size="small"
              disabled={safePage <= 1 || busy || total === 0}
              onClick={() => goToPage(safePage - 1)}
            >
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
      </section>

      <details className="mh-dp-notes">
        <summary>{t('notes.title')}</summary>
        <ul>
          <li>{t('subtitle')}</li>
          <li>{t('updatedHint')}</li>
          <li>{`${t('card.group.coverage')}: ${t('card.matchedHint')}`}</li>
          <li>{`${t('card.group.anomaly')}: ${t('card.clickHint')}`}</li>
          <li>{`${t('changes.title')}: ${t('changes.hint')}`}</li>
          <li>{`${t('upstreams.title')}: ${t('upstreams.hint')}`}</li>
          <li>{`${t('models.title')}: ${t('models.hint')}`}</li>
          <li>{`${t('records.title')}: ${t('records.hint')}`}</li>
          <li>{t('records.flagNote')}</li>
          <li>{t('series.hint')}</li>
        </ul>
      </details>

      <PricingSeriesDrawer
        open={seriesFocus !== null}
        focus={seriesFocus}
        range={controller.range}
        filters={controller.filters}
        onClose={() => setSeriesFocus(null)}
      />
    </Flex>
  );
}
