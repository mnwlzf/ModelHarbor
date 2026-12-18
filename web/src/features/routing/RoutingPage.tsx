// FR-UI-013, FR-UI-004, FR-POOL-035, FR-UX-019: model pool and route management page,
// laid out as a full-screen data page (filter card, stat bar, self-scrolling table,
// always-visible footer).
import { useCallback, useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import {
  Alert,
  App,
  Button,
  Empty,
  Flex,
  Input,
  InputNumber,
  Segmented,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { PoolModel, Route } from '@/api/types';
import { PageToolbar } from '@/app/page-toolbar';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDate, formatDateTime, formatNumber, formatShortTime } from '@/lib/format';
import { errorText } from '@/lib/errors';
import { enumLabel, toggleBusinessState } from '@/lib/status';
import { useColumnSettings } from '@/components/useColumnSettings';
import { RequestErrorAlert, RequestErrorResult } from './RequestError';
import { BusinessStateTag, ChannelStateTag } from './StatusTags';
import { ModelPoolDrawer } from './ModelPoolDrawer';
import { PoolCards, PoolMatrix } from './PoolViews';
import { RouteDrawer } from './RouteDrawer';
import {
  CHANNEL_STATES,
  PAGE_SIZE_OPTIONS,
  formatLocale,
  pageSizeParam,
  positiveIntParam,
  routingKeys,
} from './routing-utils';

type RoutingTab = 'pools' | 'routes';
type PoolView = 'cards' | 'matrix';

// FR-UX-011: the batch report is the single feedback level for a batch write.
type BatchReport = {
  enabled: boolean;
  succeeded: number;
  failed: { name: string; reason: string }[];
};

interface StatItem {
  key: string;
  label: string;
  hint: string;
  value: string;
  note?: string;
}

export default function RoutingPage() {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const navigate = useNavigate();
  const { modal } = App.useApp();
  const queryClient = useQueryClient();
  const { timeZone } = useRuntime();
  const [searchParams, setSearchParams] = useSearchParams();

  const page = positiveIntParam(searchParams.get('page')) ?? 1;
  const pageSize = pageSizeParam(searchParams.get('pageSize'), 20);
  const search = (searchParams.get('search') ?? '').trim();
  const reachParam = searchParams.get('reach');
  const reach = reachParam === 'reachable' || reachParam === 'unreachable' ? reachParam : '';
  const siteId = positiveIntParam(searchParams.get('siteId'));
  const tab: RoutingTab = searchParams.get('tab') === 'routes' ? 'routes' : 'pools';
  const view: PoolView = searchParams.get('view') === 'matrix' ? 'matrix' : 'cards';
  const routeId = positiveIntParam(searchParams.get('route'));

  const [searchDraft, setSearchDraft] = useState(search);
  const [selectedModel, setSelectedModel] = useState<PoolModel | null>(null);
  const [selectedRouteIds, setSelectedRouteIds] = useState<number[]>([]);
  const [batchPending, setBatchPending] = useState(false);
  const [batchReport, setBatchReport] = useState<BatchReport | null>(null);
  const [jumpDraft, setJumpDraft] = useState('');

  // FR-UX-019: the table body is the only scroll container of this page; its height is
  // measured from the flex box that owns the remaining vertical space.
  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const [tableBodyHeight, setTableBodyHeight] = useState(0);

  useEffect(() => {
    setSearchDraft(search);
  }, [search]);

  useEffect(() => {
    setJumpDraft('');
  }, [page, pageSize, tab]);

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
  }, [tab, view]);

  const updateParams = useCallback(
    (
      updates: Record<string, string | null | undefined>,
      options?: { replace?: boolean },
    ) => {
      setSearchParams(
        (previous) => {
          const next = new URLSearchParams(previous);
          for (const [key, value] of Object.entries(updates)) {
            if (value === null || value === undefined || value === '') next.delete(key);
            else next.set(key, value);
          }
          return next;
        },
        { replace: options?.replace ?? false },
      );
    },
    [setSearchParams],
  );

  const poolsQuery = useQuery({
    queryKey: routingKeys.pools({ page, pageSize, search, reach, siteId }),
    queryFn: () =>
      api.listPools({
        page,
        pageSize,
        search: search || undefined,
        reach: reach || undefined,
        siteId,
      }),
  });

  const routesQuery = useQuery({
    queryKey: routingKeys.routes(),
    queryFn: api.listRoutes,
  });

  const sitesQuery = useQuery({
    queryKey: routingKeys.sites(),
    queryFn: api.listSites,
  });

  useEffect(() => {
    const data = poolsQuery.data;
    if (!data || data.total <= 0 || data.models.length > 0) return;
    const lastPage = Math.max(1, Math.ceil(data.total / data.pageSize));
    if (page > lastPage) {
      updateParams({ page: String(lastPage) }, { replace: true });
    }
  }, [page, poolsQuery.data, updateParams]);

  const refreshAll = () => {
    void poolsQuery.refetch();
    void routesQuery.refetch();
    void sitesQuery.refetch();
  };

  const applySearch = (value: string) => {
    const trimmed = value.trim();
    updateParams({ search: trimmed || null, page: '1' }, { replace: true });
  };

  const changeFilter = (updates: Record<string, string | null | undefined>) => {
    const trimmed = searchDraft.trim();
    updateParams({ ...updates, search: trimmed || null, page: '1' }, { replace: true });
  };

  const clearFilters = () => {
    setSearchDraft('');
    updateParams(
      { search: null, reach: null, siteId: null, page: '1' },
      { replace: true },
    );
  };

  const handlePagination = (nextPage: number, nextPageSize: number) => {
    if (nextPageSize !== pageSize) {
      updateParams({ page: '1', pageSize: String(nextPageSize) }, { replace: true });
    } else {
      updateParams({ page: String(nextPage) }, { replace: true });
    }
  };

  const openRoute = (id: number) => {
    updateParams({ route: String(id) });
  };

  const closeRoute = () => {
    updateParams({ route: null }, { replace: true });
  };

  const renderEmptyState = (title: string, description: string, actions: ReactNode) => (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <Typography.Text strong>{title}</Typography.Text>
          <Typography.Text type="secondary">{description}</Typography.Text>
        </Flex>
      }
    >
      {actions}
    </Empty>
  );

  const filtersActive = Boolean(search || reach || siteId);
  const refreshing =
    poolsQuery.isFetching || routesQuery.isFetching || sitesQuery.isFetching;
  const partialFailure =
    (poolsQuery.isError || routesQuery.isError) &&
    (poolsQuery.isSuccess || routesQuery.isSuccess);

  const sizeOptions = (PAGE_SIZE_OPTIONS as readonly number[]).includes(pageSize)
    ? [...PAGE_SIZE_OPTIONS]
    : [...PAGE_SIZE_OPTIONS, pageSize].sort((left, right) => left - right);

  const routeData = routesQuery.data?.routes ?? [];
  const activeRoute = routeId === undefined
    ? undefined
    : routeData.find((route) => route.id === routeId);

  // Selection never points at a route that disappeared after a refetch.
  useEffect(() => {
    setSelectedRouteIds((previous) => {
      const live = previous.filter((id) => routeData.some((route) => route.id === id));
      return live.length === previous.length ? previous : live;
    });
  }, [routeData]);

  const selectedRoutes = routeData.filter((route) => selectedRouteIds.includes(route.id));
  const enabledRoutes = routeData.filter((route) => route.enabled).length;
  const coolingChannels = routeData.reduce(
    (total, route) => total + (route.health?.coolingChannels ?? 0),
    0,
  );
  const coolingKnown = routeData.every((route) => typeof route.health?.coolingChannels === 'number');
  const routesReady = routesQuery.data !== undefined;
  const pageState =
    !routesReady || routeData.length === 0 ? null : enabledRoutes > 0 ? 'available' : 'disabled';

  // FR-UX-011: batch writes replay the single-route PATCH one by one, so each route
  // reports its own outcome; nothing is aggregated on the server.
  const runBatch = async (enabled: boolean, targets: Route[]) => {
    if (targets.length === 0 || batchPending) return;
    setBatchPending(true);
    setBatchReport(null);
    const failed: { name: string; reason: string }[] = [];
    let succeeded = 0;
    for (const route of targets) {
      try {
        await api.patchRoute(route.id, enabled);
        succeeded += 1;
      } catch (error) {
        failed.push({ name: route.name, reason: errorText(error) });
      }
    }
    await queryClient.invalidateQueries({ queryKey: routingKeys.routes() });
    setBatchReport({ enabled, succeeded, failed });
    setSelectedRouteIds([]);
    setBatchPending(false);
  };

  const confirmBatchDisable = () => {
    if (selectedRoutes.length === 0) return;
    modal.confirm({
      title: t('routing:routes.batch.disableTitle', { count: selectedRoutes.length }),
      content: t('routing:routes.batch.disableContent', { count: selectedRoutes.length }),
      okText: t('common:action.disable'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: () => runBatch(false, selectedRoutes),
    });
  };

  const poolData = poolsQuery.data;

  const poolStats: StatItem[] = [
    {
      key: 'total',
      label: t('routing:pool.summary.total'),
      hint: t('routing:pool.summary.totalHint'),
      value: poolData ? formatNumber(poolData.total, locale) : DASH,
    },
    {
      key: 'reachable',
      label: t('routing:pool.summary.reachable'),
      hint: t('routing:pool.summary.reachableHint'),
      value: poolData ? formatNumber(poolData.reachable, locale) : DASH,
    },
    {
      key: 'unreachable',
      label: t('routing:pool.summary.unreachable'),
      hint: t('routing:pool.summary.unreachableHint'),
      value: poolData ? formatNumber(poolData.unreachable, locale) : DASH,
    },
  ];

  const routeStats: StatItem[] = [
    {
      key: 'total',
      label: t('routing:routes.summary.total'),
      hint: t('routing:routes.summary.totalHint'),
      value: routesReady ? formatNumber(routeData.length, locale) : DASH,
    },
    {
      key: 'disabled',
      label: t('routing:routes.summary.disabled'),
      hint: t('routing:routes.summary.disabledHint'),
      value: routesReady ? formatNumber(routeData.length - enabledRoutes, locale) : DASH,
    },
    {
      key: 'cooling',
      label: t('routing:routes.summary.cooling'),
      hint: t('routing:routes.summary.coolingHint'),
      value: routesReady && coolingKnown ? formatNumber(coolingChannels, locale) : DASH,
    },
  ];

  const renderRouteHealth = (route: Route) => {
    if (!route.health) return <span className="mh-dp-secondary">{DASH}</span>;
    const counts = new Map<string, number>();
    for (const state of route.health.channelStates) {
      counts.set(state.state, (counts.get(state.state) ?? 0) + 1);
    }
    const items = CHANNEL_STATES.flatMap((state) => {
      const count = counts.get(state) ?? 0;
      if (count === 0) return [];
      return [
        <span key={state} className="mh-dp-status">
          <ChannelStateTag state={state} />
          <span className="mh-dp-numeric">{formatNumber(count, locale)}</span>
        </span>,
      ];
    });
    return items.length > 0 ? (
      <Flex wrap gap="small">{items}</Flex>
    ) : (
      <span className="mh-dp-secondary">{DASH}</span>
    );
  };

  const routeColumns: TableColumnsType<Route> = [
    {
      title: t('routing:routes.table.name'),
      dataIndex: 'name',
      key: 'name',
      width: 240,
      render: (_value, route) => (
        <span className="mh-dp-wrap">
          <Tooltip title={route.name}>
            <span>{route.name}</span>
          </Tooltip>
          {/* FR-UX-013: ids are copyable so they can be pasted into logs or filters. */}
          <Typography.Text
            type="secondary"
            className="mh-dp-secondary"
            copyable={{
              text: String(route.id),
              tooltips: [t('common:action.copy'), t('common:action.copied')],
            }}
          >
            {t('common:field.id')} {route.id}
          </Typography.Text>
        </span>
      ),
    },
    {
      title: t('routing:routes.drawer.strategy'),
      key: 'strategy',
      width: 120,
      render: (_value, route) => {
        const strategy = route.settings.strategy || route.strategy;
        return enumLabel('strategy', strategy);
      },
    },
    {
      title: t('routing:routes.drawer.state'),
      key: 'state',
      width: 110,
      render: (_value, route) => <BusinessStateTag state={toggleBusinessState(route.enabled)} />,
    },
    {
      title: t('routing:routes.table.channels'),
      key: 'channels',
      width: 96,
      align: 'right',
      render: (_value, route) => (
        <span className="mh-dp-numeric">
          {formatNumber(route.health?.channels ?? route.channels?.length, locale)}
        </span>
      ),
    },
    {
      title: t('routing:routes.table.enabledChannels'),
      key: 'enabledChannels',
      width: 110,
      align: 'right',
      render: (_value, route) => (
        <span className="mh-dp-numeric">{formatNumber(route.health?.enabledChannels, locale)}</span>
      ),
    },
    {
      title: t('routing:routes.table.coolingChannels'),
      key: 'coolingChannels',
      width: 110,
      align: 'right',
      render: (_value, route) => (
        <span className="mh-dp-numeric">{formatNumber(route.health?.coolingChannels, locale)}</span>
      ),
    },
    {
      title: t('routing:routes.table.health'),
      key: 'health',
      width: 220,
      render: (_value, route) => renderRouteHealth(route),
    },
    {
      title: t('routing:routes.table.createdAt'),
      key: 'createdAt',
      width: 130,
      render: (_value, route) => (
        <Tooltip title={formatDateTime(route.createdAt, locale, timeZone)}>
          <time className="mh-dp-time" dateTime={route.createdAt}>
            {formatShortTime(route.createdAt, locale, timeZone)}
            <span className="mh-dp-time-date">{formatDate(route.createdAt, locale, timeZone)}</span>
          </time>
        </Tooltip>
      ),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      width: 110,
      render: (_value, route) => (
        <Button type="link" size="small" onClick={() => openRoute(route.id)}>
          {t('routing:routes.table.details')}
        </Button>
      ),
    },
  ];

  const routeColumnsSettings = useColumnSettings<Route>('routing-routes', routeColumns);

  // Pools page server-side; the route list is fully loaded, so the same URL paging
  // slices it client-side and keeps one footer for both tabs.
  const total = tab === 'pools' ? poolData?.total ?? 0 : routeData.length;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const pagedRoutes = routeData.slice((safePage - 1) * pageSize, safePage * pageSize);

  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    handlePagination(Math.min(Math.max(1, parsed), pageCount), pageSize);
  };
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };

  const resultCount = tab === 'pools' ? poolData?.total : routeData.length;
  const resultCountLabel =
    resultCount === undefined
      ? DASH
      : t('routing:toolbar.count', { count: formatNumber(resultCount, locale) });

  const filterTags: Array<{ key: string; label: string; onClose: () => void }> = [];
  if (tab === 'pools') {
    if (search) {
      filterTags.push({
        key: 'search',
        label: `${t('common:field.model')}: ${search}`,
        onClose: () => {
          setSearchDraft('');
          updateParams({ search: null, page: '1' }, { replace: true });
        },
      });
    }
    if (reach) {
      filterTags.push({
        key: 'reach',
        label: `${t('routing:pool.quick.reach')}: ${
          reach === 'reachable'
            ? t('routing:pool.filters.reachReachable')
            : t('routing:pool.filters.reachUnreachable')
        }`,
        onClose: () => changeFilter({ reach: null }),
      });
    }
    if (siteId !== undefined) {
      const siteName = sitesQuery.data?.sites.find((site) => site.id === siteId)?.name;
      filterTags.push({
        key: 'siteId',
        label: `${t('common:filter.site')}: ${siteName ?? `#${siteId}`}`,
        onClose: () => changeFilter({ siteId: null }),
      });
    }
  }

  const stats = tab === 'pools' ? poolStats : routeStats;
  const statsLoading =
    tab === 'pools' ? poolsQuery.isPending : routesQuery.isPending;

  const poolBody = () => {
    if (poolsQuery.isPending) return <Skeleton active paragraph={{ rows: 6 }} />;
    if (poolsQuery.isError && !poolData) {
      return (
        <RequestErrorResult
          error={poolsQuery.error}
          onRetry={() => void poolsQuery.refetch()}
          retrying={poolsQuery.isFetching}
        />
      );
    }
    if (!poolData) return null;
    if (poolData.models.length === 0 && poolData.total > 0) {
      return <Skeleton active paragraph={{ rows: 4 }} />;
    }
    if (poolData.models.length === 0 && filtersActive) {
      return renderEmptyState(
        t('routing:state.noMatchTitle'),
        t('routing:state.noMatchDescription'),
        <Button size="small" onClick={clearFilters}>{t('common:action.clearFilters')}</Button>,
      );
    }
    if (poolData.models.length === 0) {
      return renderEmptyState(
        t('routing:state.emptyTitle'),
        t('routing:state.emptyDescription'),
        <Space wrap>
          <Button type="primary" size="small" onClick={() => navigate('/upstream')}>
            {t('routing:state.emptyUpstreamAction')}
          </Button>
          <Button size="small" onClick={() => navigate('/runtime')}>
            {t('routing:state.emptyRuntimeAction')}
          </Button>
        </Space>,
      );
    }
    if (view === 'cards') {
      // The shared table scroll box hides its own scrollbar; the card grid needs a real
      // scroll container of its own so long pools stay reachable.
      return (
        <div className="flex-1 min-h-0 overflow-y-auto p-2">
          <PoolCards models={poolData.models} onOpen={setSelectedModel} />
        </div>
      );
    }
    return (
      <PoolMatrix
        models={poolData.models}
        onOpen={setSelectedModel}
        bodyHeight={tableBodyHeight}
      />
    );
  };

  const routeBody = () => {
    if (routesQuery.isPending) return <Skeleton active paragraph={{ rows: 6 }} />;
    if (routesQuery.isError && !routesQuery.data) {
      return (
        <RequestErrorResult
          error={routesQuery.error}
          onRetry={() => void routesQuery.refetch()}
          retrying={routesQuery.isFetching}
        />
      );
    }
    if (routeData.length === 0) {
      return renderEmptyState(
        t('routing:state.routesEmptyTitle'),
        t('routing:state.routesEmptyDescription'),
        <Space wrap>
          <Button type="primary" size="small" onClick={() => navigate('/upstream')}>
            {t('routing:state.emptyUpstreamAction')}
          </Button>
          <Button size="small" onClick={() => navigate('/runtime')}>
            {t('routing:state.emptyRuntimeAction')}
          </Button>
        </Space>,
      );
    }
    return (
      <Table<Route>
        className="mh-dp-table"
        rowKey="id"
        columns={routeColumnsSettings.columns}
        dataSource={pagedRoutes}
        size="small"
        tableLayout="fixed"
        scroll={{ x: 1256, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
        pagination={false}
        rowSelection={{
          selectedRowKeys: selectedRouteIds,
          onChange: (keys) => setSelectedRouteIds(keys.map((key) => Number(key))),
          getCheckboxProps: (route) => ({
            title: t('routing:routes.batch.selectRow', { name: route.name }),
          }),
        }}
        rowClassName={(route) =>
          `mh-dp-row${selectedRouteIds.includes(route.id) ? ' is-checked' : ''}${
            route.id === routeId ? ' is-detail' : ''
          }`
        }
        locale={{ emptyText: t('common:table.empty') }}
        onRow={(route) => ({
          tabIndex: 0,
          role: 'button',
          'aria-label': t('routing:routes.table.openLabel', { name: route.name }),
          onClick: (event) => {
            // FR-UX-020: the row shortcut never hijacks a control inside the row.
            const target = event.target as HTMLElement | null;
            if (target?.closest('button, a, input, label')) return;
            openRoute(route.id);
          },
          onKeyDown: (event) => {
            if (event.target !== event.currentTarget) return;
            if (event.key === 'Enter' || event.key === ' ') {
              event.preventDefault();
              openRoute(route.id);
            }
          },
        })}
      />
    );
  };

  return (
    <Flex vertical gap="middle" className="mh-dp-page">
      {/* FR-UX-001: the shell breadcrumb already names the page, so the content area starts
          with the filters and the page-level state tag lives in the shell utility bar. */}
      <PageToolbar>
        {pageState ? <BusinessStateTag state={pageState} /> : null}
      </PageToolbar>

      <section className="mh-dp-filters">
        <div className="mh-dp-toolbar">
          <Segmented<RoutingTab>
            size="small"
            value={tab}
            aria-label={t('routing:toolbar.tabsAria')}
            options={[
              { value: 'pools', label: t('routing:tabs.pools') },
              { value: 'routes', label: t('routing:tabs.routes') },
            ]}
            onChange={(value) =>
              updateParams({ tab: value === 'pools' ? null : value, page: '1' }, { replace: true })
            }
          />
          {tab === 'pools' ? (
            <>
              <Input.Search
                size="small"
                className="w-56"
                aria-label={t('routing:pool.filters.searchAria')}
                allowClear
                value={searchDraft}
                placeholder={t('routing:pool.filters.searchPlaceholder')}
                onChange={(event) => {
                  const value = event.target.value;
                  setSearchDraft(value);
                  if (value === '') applySearch('');
                }}
                onSearch={applySearch}
              />
              <Select
                size="small"
                className="w-36"
                aria-label={t('routing:pool.filters.reachPlaceholder')}
                allowClear
                value={reach || undefined}
                placeholder={t('routing:pool.filters.reachPlaceholder')}
                options={[
                  { value: 'reachable', label: t('routing:pool.filters.reachReachable') },
                  { value: 'unreachable', label: t('routing:pool.filters.reachUnreachable') },
                ]}
                onChange={(value: string | undefined) => changeFilter({ reach: value ?? null })}
              />
              <Select
                size="small"
                className="w-40"
                aria-label={t('routing:pool.filters.siteAria')}
                allowClear
                loading={sitesQuery.isFetching}
                value={siteId}
                placeholder={t('routing:pool.filters.sitePlaceholder')}
                options={(sitesQuery.data?.sites ?? []).map((site) => ({
                  value: site.id,
                  label: site.name,
                }))}
                onChange={(value: number | undefined) =>
                  changeFilter({ siteId: value ? String(value) : null })
                }
              />
              <Segmented<PoolView>
                size="small"
                aria-label={t('routing:pool.views.aria')}
                value={view}
                options={[
                  { value: 'cards', label: t('routing:pool.views.cards') },
                  { value: 'matrix', label: t('routing:pool.views.matrix') },
                ]}
                onChange={(value) =>
                  updateParams({ view: value === 'cards' ? null : String(value) }, { replace: true })
                }
              />
            </>
          ) : null}
          <div className="mh-dp-toolbar-right">
            <Tooltip title={t('routing:toolbar.countHint')}>
              <span className="mh-dp-count-pill">{resultCountLabel}</span>
            </Tooltip>
            {tab === 'routes' ? routeColumnsSettings.control : null}
            <Button
              size="small"
              icon={<ReloadOutlined />}
              onClick={refreshAll}
              loading={refreshing}
              disabled={refreshing}
            >
              {t('common:action.refresh')}
            </Button>
          </div>
        </div>

        {filterTags.length > 0 ? (
          <div className="mh-dp-chips">
            <div className="mh-dp-filter-tags">
              {filterTags.map((tag) => (
                <Tag key={tag.key} closable className="mh-dp-filter-tag" onClose={tag.onClose}>
                  {tag.label}
                </Tag>
              ))}
            </div>
            <Button
              type="link"
              size="small"
              disabled={!filtersActive || refreshing}
              onClick={clearFilters}
            >
              {t('common:action.clearFilters')}
            </Button>
          </div>
        ) : null}

        {(partialFailure || sitesQuery.isError || poolsQuery.isError) ? (
          <Flex vertical gap="small" className="mh-dp-toolbar-errors">
            {partialFailure ? (
              <Alert
                type="warning"
                showIcon
                message={t('routing:state.partialTitle')}
                description={t('routing:state.partialDescription')}
                action={
                  <Flex vertical gap="small">
                    <Button
                      size="small"
                      onClick={refreshAll}
                      loading={refreshing}
                      disabled={refreshing}
                    >
                      {t('common:action.retry')}
                    </Button>
                    {/* FR-UX-008: a failed block also says where to look next. */}
                    <Button size="small" onClick={() => navigate('/runtime')}>
                      {t('routing:state.troubleshoot')}
                    </Button>
                  </Flex>
                }
              />
            ) : null}
            {sitesQuery.isError ? (
              <RequestErrorAlert
                error={sitesQuery.error}
                action={
                  <Button
                    size="small"
                    onClick={() => void sitesQuery.refetch()}
                    loading={sitesQuery.isFetching}
                    disabled={sitesQuery.isFetching}
                  >
                    {t('common:action.retry')}
                  </Button>
                }
              />
            ) : null}
            {poolsQuery.isError && poolData ? (
              <RequestErrorAlert
                error={poolsQuery.error}
                action={
                  <Button
                    size="small"
                    onClick={() => void poolsQuery.refetch()}
                    loading={poolsQuery.isFetching}
                    disabled={poolsQuery.isFetching}
                  >
                    {t('common:action.retry')}
                  </Button>
                }
              />
            ) : null}
          </Flex>
        ) : null}
      </section>

      <section className="mh-dp-panel">
        <div className={`mh-dp-statbar${statsLoading ? ' is-loading' : ''}`}>
          {stats.map((stat) => (
            <Tooltip key={stat.key} title={stat.hint}>
              <span className="mh-dp-stat">
                <span>{stat.label}</span>
                <b className="mh-dp-stat-value">{stat.value}</b>
                {stat.note ? <span className="mh-dp-stat-note">{stat.note}</span> : null}
              </span>
            </Tooltip>
          ))}
        </div>

        {tab === 'pools' && poolData ? (
          <div className="mh-dp-quickfilters">
            <div className="mh-dp-quickgroup">
              <span className="mh-dp-quicklabel">{t('routing:pool.quick.reach')}</span>
              {(['reachable', 'unreachable'] as const).map((value) => (
                <button
                  key={value}
                  type="button"
                  className={`mh-dp-chip${reach === value ? ' is-active' : ''}`}
                  aria-pressed={reach === value}
                  disabled={poolsQuery.isFetching}
                  onClick={() => changeFilter({ reach: reach === value ? null : value })}
                >
                  <span>
                    {value === 'reachable'
                      ? t('routing:pool.filters.reachReachable')
                      : t('routing:pool.filters.reachUnreachable')}
                  </span>
                  <span className="mh-dp-chip-count">
                    {formatNumber(
                      value === 'reachable' ? poolData.reachable : poolData.unreachable,
                      locale,
                    )}
                  </span>
                </button>
              ))}
            </div>
          </div>
        ) : null}

        {tab === 'routes' && selectedRoutes.length > 0 ? (
          <div className="mh-dp-quickfilters">
            <div className="mh-dp-quickgroup">
              <span className="mh-dp-quicklabel">
                {t('routing:routes.batch.selected', { count: selectedRoutes.length })}
              </span>
              <Button
                size="small"
                loading={batchPending}
                onClick={() => void runBatch(true, selectedRoutes)}
              >
                {t('common:action.enable')}
              </Button>
              <Button size="small" danger loading={batchPending} onClick={confirmBatchDisable}>
                {t('common:action.disable')}
              </Button>
              <Button
                size="small"
                disabled={batchPending}
                onClick={() => setSelectedRouteIds([])}
              >
                {t('routing:routes.batch.clear')}
              </Button>
            </div>
          </div>
        ) : null}

        {batchReport ? (
          <Alert
            type={batchReport.failed.length > 0 ? 'warning' : 'success'}
            showIcon
            closable
            onClose={() => setBatchReport(null)}
            message={t('routing:routes.batch.resultTitle')}
            description={
              <Flex vertical gap={2}>
                <Typography.Text>
                  {t('routing:routes.batch.resultSummary', {
                    succeeded: batchReport.succeeded,
                    failed: batchReport.failed.length,
                  })}
                </Typography.Text>
                {batchReport.failed.map((item, index) => (
                  <Typography.Text key={`${item.name}-${index}`}>
                    {t('routing:routes.batch.resultItem', {
                      name: item.name,
                      reason: item.reason,
                    })}
                  </Typography.Text>
                ))}
              </Flex>
            }
          />
        ) : null}

        <div className="mh-dp-table-scroll" ref={tableScrollRef}>
          {tab === 'pools' ? poolBody() : routeBody()}
        </div>

        <div className="mh-dp-table-footer">
          <span className="mh-dp-table-footer-summary">
            {total > 0
              ? t('routing:footer.summary', {
                  total: formatNumber(total, locale),
                  start: formatNumber(rangeStart, locale),
                  end: formatNumber(rangeEnd, locale),
                })
              : t('routing:footer.empty', { total: formatNumber(0, locale) })}
          </span>
          <div className="mh-dp-table-footer-controls">
            <span className="mh-dp-page-size">
              <span>{t('routing:footer.pageSizePrefix')}</span>
              <Select<number>
                size="small"
                className="mh-dp-page-size-select"
                value={pageSize}
                aria-label={t('routing:footer.pageSizeAria')}
                options={sizeOptions.map((size) => ({ value: size, label: String(size) }))}
                onChange={(nextSize) => handlePagination(1, nextSize)}
              />
              <span>{t('routing:footer.pageSizeSuffix')}</span>
            </span>
            <span className="mh-dp-page-jump-wrap">
              <span>{t('routing:footer.jumpPrefix')}</span>
              <InputNumber
                size="small"
                controls={false}
                className="mh-dp-page-jump"
                min={1}
                max={pageCount}
                value={jumpDraft === '' ? null : Number(jumpDraft)}
                aria-label={t('routing:footer.jumpAria')}
                onChange={(value) =>
                  setJumpDraft(value === null || value === undefined ? '' : String(value))
                }
                onPressEnter={submitJump}
              />
              <span>{t('routing:footer.jumpSuffix')}</span>
            </span>
            <Button
              size="small"
              disabled={safePage <= 1 || refreshing || total === 0}
              onClick={() => goToPage(safePage - 1)}
            >
              {t('routing:footer.prev')}
            </Button>
            <Button
              size="small"
              disabled={safePage >= pageCount || refreshing || total === 0}
              onClick={() => goToPage(safePage + 1)}
            >
              {t('routing:footer.next')}
            </Button>
            <span className="mh-dp-page-indicator">
              {t('routing:footer.pageIndicator', {
                page: formatNumber(safePage, locale),
                pages: formatNumber(pageCount, locale),
              })}
            </span>
          </div>
        </div>
      </section>

      <details className="mh-dp-notes">
        <summary>{t('routing:notes.title')}</summary>
        <ul>
          <li>
            {t('routing:routes.autoOnlyTitle')} — {t('routing:routes.autoOnlyDescription')}
          </li>
          <li>{t('routing:routes.createRejected')}</li>
          <li>{t('routing:routes.priorityGap')}</li>
          <li>{t('routing:pool.matrix.hint')}</li>
          <li>{t('routing:notes.visibility')}</li>
          <li>{t('routing:notes.unknown')}</li>
        </ul>
      </details>

      <ModelPoolDrawer
        model={selectedModel}
        open={selectedModel !== null}
        onClose={() => setSelectedModel(null)}
      />

      <RouteDrawer
        key={routeId ?? 'closed'}
        open={routeId !== undefined}
        routeId={routeId ?? null}
        route={activeRoute}
        routeLoading={routesQuery.isPending}
        routeError={routesQuery.isError ? routesQuery.error : undefined}
        onRetryRoutes={() => void routesQuery.refetch()}
        onClose={closeRoute}
        onDeleted={closeRoute}
      />
    </Flex>
  );
}
