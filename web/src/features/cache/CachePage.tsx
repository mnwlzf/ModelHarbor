import { useEffect, useMemo, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  ConfigProvider,
  Drawer,
  Flex,
  Input,
  InputNumber,
  Select,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import { ApartmentOutlined, BarChartOutlined, DollarOutlined, FilterOutlined, PieChartOutlined, ReloadOutlined, SearchOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import type { CacheGroup } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { useTheme } from '@/app/theme';
import { PageToolbar } from '@/app/page-toolbar';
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
import { ConclusionBand, ReportError } from '../cost/report-parts';
import { useReportFilters } from '../cost/use-report-filters';
import ReportFilterToolbar from '../pricing/ReportFilterToolbar';
import { cacheGroupRef, cacheSavingsParts, matchesCacheGroup, reportedPromptValue } from './cache-calc';
import CacheCompose from './CacheCompose';
import CacheDims, { groupTargetId, useCacheDimsColumns } from './CacheDims';
import CacheTrend from './CacheTrend';

// FR-UI-018 / MH-SPEC-07 §5.3: cache & reuse. The stat bar carries the numerator and
// denominator of every conclusion; the dimension split and the daily trend share the single
// scrolling table body of the panel. The "compare with cost" link carries the same window and
// filters to /cost.
// FR-UX-019: full-screen data page; the table body is the only scroll container.
const DIM_TABS = ['sites', 'accounts', 'tokens', 'models', 'keys'] as const;
type DimKey = (typeof DIM_TABS)[number];
const VIEWS = ['dims', 'trend', 'compose'] as const;
const VIEW_ICONS = { dims: ApartmentOutlined, trend: BarChartOutlined, compose: PieChartOutlined };
const VIEW_LABEL_KEYS = { dims: 'view.dims', trend: 'view.trend', compose: 'view.compose' } as const;
type ViewKey = (typeof VIEWS)[number];

const DIM_LABEL_KEYS: Record<DimKey, string> = {
  models: 'dims.models',
  sites: 'dims.sites',
  accounts: 'dims.accounts',
  tokens: 'dims.tokens',
  keys: 'dims.keys',
};

const PAGE_SIZES = [10, 20, 50, 100] as const;

function isDimKey(value: string | null): value is DimKey {
  return value !== null && (DIM_TABS as readonly string[]).includes(value);
}

function isViewKey(value: string | null): value is ViewKey {
  return value !== null && (VIEWS as readonly string[]).includes(value);
}

export default function CachePage() {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const navigate = useNavigate();
  const { timeZone } = useRuntime();
  const { tokens } = useTheme();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const controller = useReportFilters('cache', { includeKey: true });
  const page = controller.page;
  const [pageSize, setPageSize] = useState<number>(20);
  const [jumpDraft, setJumpDraft] = useState('');
  const rawView = controller.getExtra('View');
  const view: ViewKey = isViewKey(rawView) ? rawView : 'dims';
  const rawDim = controller.getExtra('Dim');
  const activeDim: DimKey = isDimKey(rawDim) ? rawDim : 'models';
  const groupSearch = controller.getExtra('Search') ?? '';
  const detailRef = controller.getExtra('Detail');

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
    enabled: view === 'trend',
  });

  const report = reportQuery.data;
  const totals = report?.totals;

  const busy = reportQuery.isFetching || trendQuery.isFetching;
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

  // A prompt-side total of 0 is only a real zero when no settled row was flagged as having
  // incomplete prompt-side tokens; otherwise it is unknown and shows "—".
  const promptKnown = totals ? reportedPromptValue(totals, totals.prompt) !== null : false;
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

  const stats = [
    {
      key: 'hitRate',
      label: t('card.hitRate'),
      hint: t('card.hitRateHint'),
      value: totals ? formatCacheHitRate({ cacheRead: totals.cacheRead, prompt: totals.prompt }, locale) : DASH,
      note: totals
        ? totals.prompt > 0
          ? t('card.hitRateNote', {
              cacheRead: formatNumber(reportedPromptValue(totals, totals.cacheRead), locale),
              prompt: formatNumber(totals.prompt, locale),
            })
          : t('card.hitRateUnknown')
        : undefined,
      extra:
        totals && totals.unreported > 0
          ? t('card.unreported', { count: formatNumber(totals.unreported, locale) })
          : undefined,
    },
    {
      key: 'prompt',
      label: t('card.prompt'),
      hint: t('card.promptHint'),
      value: promptKnown ? formatNumber(totals?.prompt, locale) : DASH,
      note: totals
        ? promptKnown
          ? t('card.promptNote', {
              input: formatNumber(reportedPromptValue(totals, totals.input), locale),
              cacheRead: formatNumber(reportedPromptValue(totals, totals.cacheRead), locale),
              cacheCreation: formatNumber(reportedPromptValue(totals, totals.cacheCreation), locale),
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

  const dimColumns = useCacheDimsColumns((group) => controller.setExtra('Detail', cacheGroupRef(group), true));
  const dimsRows = (report?.[activeDim] ?? []).filter((group) => matchesCacheGroup(group, groupSearch));
  const trendRows = trendQuery.data?.days ?? [];
  const detail = detailRef && report ? DIM_TABS.flatMap((key) => report[key]).find((group) => cacheGroupRef(group) === detailRef) : undefined;
  const rows = view === 'dims' ? dimsRows : view === 'trend' ? trendRows : [];
  const total = rows.length;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const visibleRows = rows.slice((safePage - 1) * pageSize, safePage * pageSize);

  useEffect(() => {
    setJumpDraft('');
  }, [view, activeDim, page, pageSize]);

  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    controller.setPage(Math.min(Math.max(1, parsed), pageCount));
  };
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };

  const tableTheme = useMemo(
    () => ({ components: { Table: { headerBg: tokens.bgSunken, headerColor: tokens.textTertiary, borderColor: tokens.borderSubtle, rowHoverBg: tokens.bgSunken, cellPaddingBlockSM: 5, cellPaddingInlineSM: 6, cellFontSizeSM: 11, headerSplitColor: tokens.borderSubtle, headerBorderRadius: 0 } } }),
    [tokens],
  );

  const headerState: { key: string; color: string } | null = totals
    ? noSettled
      ? { key: 'header.stateEmpty', color: 'default' }
      : noMatched
        ? { key: 'header.statePending', color: 'warning' }
        : { key: 'header.stateOk', color: 'success' }
    : null;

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

      {trendQuery.isError ? <ReportError title={t('error.report')} error={trendQuery.error} onRetry={() => { void trendQuery.refetch(); }} retrying={trendQuery.isFetching} /> : null}

      <ConclusionBand items={stats.map((stat) => ({ ...stat, note: [stat.note, stat.extra].filter(Boolean).join(' · ') || undefined }))} loading={reportQuery.isLoading && !report} meta={updatedLabel ?? undefined} />

      <ReportFilterToolbar
        controller={controller}
        onClearAll={() => controller.clearFiltersWith({ Detail: undefined, Search: undefined })}
        clearDisabled={!controller.hasFilters || busy}
        right={
          <>
            <Tooltip title={updatedLabel ?? t('docHint')}>
              <span className="mh-dp-count-pill">{formatNumber(total, locale)}</span>
            </Tooltip>
            <Tooltip title={t('compareCostHint')}>
              <Button
                size="small"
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

      {noSettled ? (
        <Alert
          type="info"
          showIcon
          message={controller.hasFilters ? t('common:state.noMatchTitle') : t('empty.all')}
          description={controller.hasFilters ? t('common:state.noMatchDescription') : undefined}
          action={
            controller.hasFilters ? (
              <Button size="small" onClick={() => controller.clearFiltersWith({ Detail: undefined, Search: undefined })}>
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

      <section className="mh-dp-panel">
        <div className="mh-dp-quickfilters mh-cache-viewbar">
          <div className="mh-dp-quickgroup mh-cache-dimensiongroup">
            {VIEWS.map((key) => {
              const Icon = VIEW_ICONS[key];
              return <button key={key} type="button" className={`mh-dp-chip${view === key ? ' is-active' : ''}`} aria-pressed={view === key} disabled={busy} onClick={() => controller.setMany({ View: key === 'dims' ? undefined : key, Detail: undefined })}>
                <Icon /> <span>{t(VIEW_LABEL_KEYS[key])}</span>
              </button>;
            })}
          </div>
        </div>
        <div className="mh-dp-quickfilters mh-cache-dimensionbar">
          {view === 'dims' ? (
            <div className="mh-dp-quickgroup">
              <Tooltip title={t('dims.hint')}>
                <span className="mh-dp-quicklabel">{t('dims.title')}</span>
              </Tooltip>
              {DIM_TABS.map((key) => (
                <button
                  key={key}
                  type="button"
                  className={`mh-dp-chip${activeDim === key ? ' is-active' : ''}`}
                  aria-pressed={activeDim === key}
                  aria-label={t(DIM_LABEL_KEYS[key])}
                  disabled={busy}
                  onClick={() => controller.setMany({ Dim: key === 'models' ? undefined : key, Search: undefined, Detail: undefined })}
                >
                  <span>{t(DIM_LABEL_KEYS[key])}</span>{report ? <span className="mh-cache-count">{formatNumber(report[key].length, locale)}</span> : null}
                </button>
              ))}
            </div>
          ) : view === 'trend' ? (
            <div className="mh-dp-quickgroup"><Tooltip title={t('trend.hint')}><span className="mh-dp-quicklabel">{t('trend.title')}</span></Tooltip></div>
          ) : <span className="mh-dp-quicklabel">{t('compose.costNote')}</span>}
          {view === 'dims' ? <Flex gap="small" align="center" wrap className="mh-cache-tools"><Input className="mh-cache-search" size="small" allowClear prefix={<SearchOutlined />} placeholder={t('dims.search')} aria-label={t('dims.search')} value={groupSearch} onChange={(event) => controller.setExtra('Search', event.target.value || undefined)} />{dimColumns.control}</Flex> : null}
        </div>

        {view === 'compose' ? <div className="mh-cache-compose-scroll"><CacheCompose totals={totals} loading={reportQuery.isLoading} /></div> : <div className="mh-dp-table-scroll" ref={tableScrollRef}>
          <ConfigProvider theme={tableTheme}>
          {view === 'dims' ? (
              <CacheDims
                groups={visibleRows as typeof dimsRows}
                loading={reportQuery.isLoading}
                searching={Boolean(groupSearch.trim())}
              hasFilters={controller.hasFilters}
              controller={controller}
              columns={dimColumns.columns}
              bodyHeight={tableBodyHeight}
            />
          ) : (
            <CacheTrend
              days={visibleRows as typeof trendRows}
              loading={trendQuery.isLoading}
              error={trendQuery.error}
              hasFilters={controller.hasFilters}
              onClearFilters={controller.clearFilters}
              bodyHeight={tableBodyHeight}
            />
          )}
          </ConfigProvider>
        </div>}

        {view !== 'compose' ? <div className="mh-dp-table-footer">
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
                onChange={(nextSize) => {
                  setPageSize(nextSize);
                  controller.setPage(1);
                }}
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
            <Button size="small" disabled={safePage <= 1 || busy || total === 0} onClick={() => goToPage(safePage - 1)}>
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
        </div> : null}
      </section>
      <Drawer width={680} open={view === 'dims' && Boolean(detailRef)} onClose={() => controller.setExtra('Detail', undefined, true)} title={detail?.name || t('detail.title')} extra={detail && groupTargetId(detail.kind, detail) > 0 ? <Button type="primary" icon={<FilterOutlined />} onClick={() => controller.selectGroup(detail.kind, detail, { Detail: undefined, Search: undefined })}>{t('detail.apply')}</Button> : null}>
        {detail ? <><Typography.Paragraph type="secondary">{detail.detail || t(DIM_LABEL_KEYS[DIM_TABS.find((key) => report?.[key].includes(detail)) ?? activeDim])}</Typography.Paragraph><CacheCompose totals={detail} expanded /></> : reportQuery.isLoading ? <CacheCompose totals={undefined} loading /> : <Alert type={reportQuery.isError ? 'error' : 'info'} showIcon message={reportQuery.isError ? t('error.report') : t('detail.missing')} action={reportQuery.isError ? <Button size="small" onClick={() => void reportQuery.refetch()}>{t('common:action.refresh')}</Button> : undefined} />}
      </Drawer>

      <details className="mh-dp-notes">
        <summary>{t('notes.title')}</summary>
        <ul>
          <li>{t('subtitle')}</li>
          <li>{t('docHint')}</li>
          <li>{`${t('compose.title')}: ${t('compose.hint')}`}</li>
          <li>{`${t('compose.costNote')}`}</li>
          <li>{`${t('trend.title')}: ${t('trend.hint')}`}</li>
          <li>{`${t('dims.title')}: ${t('dims.hint')}`}</li>
        </ul>
      </details>
    </Flex>
  );
}
