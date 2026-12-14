// FR-UI-013, FR-UI-004, FR-POOL-035: model pool and route management page.
import { useCallback, useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import {
  Alert,
  Button,
  Card,
  Col,
  Empty,
  Flex,
  Input,
  Pagination,
  Row,
  Segmented,
  Select,
  Skeleton,
  Space,
  Statistic,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { PoolModel, Route } from '@/api/types';
import { DASH, formatNumber } from '@/lib/format';
import { enumLabel, toggleBusinessState } from '@/lib/status';
import { RequestErrorAlert, RequestErrorResult } from './RequestError';
import { BusinessStateTag, ChannelStateTag } from './StatusTags';
import { ModelPoolDrawer } from './ModelPoolDrawer';
import { PoolCards, PoolMatrix } from './PoolViews';
import { RouteDrawer } from './RouteDrawer';
import {
  CHANNEL_STATES,
  PAGE_SIZE_OPTIONS,
  formatLocale,
  limitedStrategy,
  pageSizeParam,
  positiveIntParam,
  routingKeys,
} from './routing-utils';

type RoutingTab = 'pools' | 'routes';
type PoolView = 'cards' | 'matrix';

export default function RoutingPage() {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const navigate = useNavigate();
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

  useEffect(() => {
    setSearchDraft(search);
  }, [search]);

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

  const renderRouteHealth = (route: Route) => {
    if (!route.health) return DASH;
    const counts = new Map<string, number>();
    for (const state of route.health.channelStates) {
      counts.set(state.state, (counts.get(state.state) ?? 0) + 1);
    }
    const tags = CHANNEL_STATES.flatMap((state) => {
      const count = counts.get(state) ?? 0;
      if (count === 0) return [];
      return [
        <Space key={state} size={4}>
          <ChannelStateTag state={state} />
          <Typography.Text type="secondary">{formatNumber(count, locale)}</Typography.Text>
        </Space>,
      ];
    });
    return tags.length > 0 ? (
      <Space wrap size={[4, 4]}>
        {tags}
      </Space>
    ) : (
      DASH
    );
  };

  const routeColumns: TableColumnsType<Route> = [
    {
      title: t('routing:routes.table.name'),
      dataIndex: 'name',
      key: 'name',
      render: (_value, route) => (
        <Button type="link" onClick={() => openRoute(route.id)}>
          {route.name}
        </Button>
      ),
    },
    {
      title: t('routing:routes.drawer.strategy'),
      key: 'strategy',
      render: (_value, route) => {
        const strategy = route.settings.strategy || route.strategy;
        return (
          <Space size={4} wrap>
            <Typography.Text>{enumLabel('strategy', strategy)}</Typography.Text>
            {limitedStrategy(strategy) ? (
              <Tag color="warning">{t('routing:routes.strategyLimited')}</Tag>
            ) : null}
          </Space>
        );
      },
    },
    {
      title: t('routing:routes.drawer.state'),
      key: 'state',
      render: (_value, route) => (
        <BusinessStateTag state={toggleBusinessState(route.enabled)} />
      ),
    },
    {
      title: t('routing:routes.table.channels'),
      key: 'channels',
      align: 'right',
      render: (_value, route) =>
        formatNumber(route.health?.channels ?? route.channels?.length, locale),
    },
    {
      title: t('routing:routes.table.enabledChannels'),
      key: 'enabledChannels',
      align: 'right',
      render: (_value, route) => formatNumber(route.health?.enabledChannels, locale),
    },
    {
      title: t('routing:routes.table.coolingChannels'),
      key: 'coolingChannels',
      align: 'right',
      render: (_value, route) => formatNumber(route.health?.coolingChannels, locale),
    },
    {
      title: t('routing:routes.table.health'),
      key: 'health',
      render: (_value, route) => renderRouteHealth(route),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      render: (_value, route) => (
        <Button type="link" onClick={() => openRoute(route.id)}>
          {t('routing:routes.table.details')}
        </Button>
      ),
    },
  ];

  const poolData = poolsQuery.data;

  return (
    <Flex vertical gap="middle">
      <Flex justify="space-between" align="flex-start" gap="middle" wrap="wrap">
        <Flex vertical gap="small">
          <Typography.Title level={3}>{t('routing:title')}</Typography.Title>
          <Typography.Text type="secondary">{t('routing:subtitle')}</Typography.Text>
        </Flex>
        <Button
          type="primary"
          icon={<ReloadOutlined />}
          onClick={refreshAll}
          loading={refreshing}
          disabled={refreshing}
        >
          {t('common:action.refresh')}
        </Button>
      </Flex>

      {partialFailure ? (
        <Alert
          type="warning"
          showIcon
          message={t('routing:state.partialTitle')}
          description={t('routing:state.partialDescription')}
          action={
            <Button size="small" onClick={refreshAll} loading={refreshing} disabled={refreshing}>
              {t('common:action.retry')}
            </Button>
          }
        />
      ) : null}

      <Tabs
        activeKey={tab}
        onChange={(key) =>
          updateParams({ tab: key === 'pools' ? null : key }, { replace: true })
        }
        items={[
          {
            key: 'pools',
            label: t('routing:tabs.pools'),
            children: (
              <Flex vertical gap="middle">
                {poolData ? (
                  <Row gutter={[16, 16]}>
                    {[
                      {
                        key: 'total',
                        label: t('routing:pool.summary.total'),
                        hint: t('routing:pool.summary.totalHint'),
                        value: poolData.total,
                      },
                      {
                        key: 'reachable',
                        label: t('routing:pool.summary.reachable'),
                        hint: t('routing:pool.summary.reachableHint'),
                        value: poolData.reachable,
                      },
                      {
                        key: 'unreachable',
                        label: t('routing:pool.summary.unreachable'),
                        hint: t('routing:pool.summary.unreachableHint'),
                        value: poolData.unreachable,
                      },
                    ].map((item) => (
                      <Col key={item.key} xs={24} sm={8}>
                        <Card size="small">
                          <Statistic
                            title={
                              <Tooltip title={item.hint}>
                                <Typography.Text type="secondary">
                                  {item.label}
                                </Typography.Text>
                              </Tooltip>
                            }
                            value={formatNumber(item.value, locale)}
                          />
                        </Card>
                      </Col>
                    ))}
                  </Row>
                ) : null}

                <Flex vertical gap="small">
                  <Row gutter={[8, 8]} align="middle">
                    <Col xs={24} md={8}>
                      <Input.Search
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
                    </Col>
                    <Col xs={12} md={5}>
                      <Select
                        aria-label={t('routing:pool.filters.reachPlaceholder')}
                        allowClear
                        value={reach || undefined}
                        placeholder={t('routing:pool.filters.reachPlaceholder')}
                        options={[
                          {
                            value: 'reachable',
                            label: t('routing:pool.filters.reachReachable'),
                          },
                          {
                            value: 'unreachable',
                            label: t('routing:pool.filters.reachUnreachable'),
                          },
                        ]}
                        onChange={(value: string | undefined) =>
                          changeFilter({ reach: value ?? null })
                        }
                      />
                    </Col>
                    <Col xs={12} md={5}>
                      <Select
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
                    </Col>
                    <Col xs={24} md={6}>
                      <Button block onClick={clearFilters} disabled={!filtersActive}>
                        {t('common:action.clearFilters')}
                      </Button>
                    </Col>
                  </Row>

                  <Flex justify="flex-end">
                    <Segmented
                      aria-label={t('routing:pool.views.aria')}
                      value={view}
                      options={[
                        { value: 'cards', label: t('routing:pool.views.cards') },
                        { value: 'matrix', label: t('routing:pool.views.matrix') },
                      ]}
                      onChange={(value) =>
                        updateParams(
                          { view: value === 'cards' ? null : String(value) },
                          { replace: true },
                        )
                      }
                    />
                  </Flex>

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
                </Flex>

                {poolsQuery.isPending ? (
                  <Skeleton active paragraph={{ rows: 6 }} />
                ) : poolsQuery.isError && !poolData ? (
                  <RequestErrorResult
                    error={poolsQuery.error}
                    onRetry={() => void poolsQuery.refetch()}
                    retrying={poolsQuery.isFetching}
                  />
                ) : poolData ? (
                  <Flex vertical gap="middle">
                    {poolsQuery.isError ? (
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

                    {poolData.models.length === 0 && poolData.total > 0 ? (
                      <Skeleton active paragraph={{ rows: 4 }} />
                    ) : poolData.models.length === 0 && filtersActive ? (
                      renderEmptyState(
                        t('routing:state.noMatchTitle'),
                        t('routing:state.noMatchDescription'),
                        <Button onClick={clearFilters}>{t('common:action.clearFilters')}</Button>,
                      )
                    ) : poolData.models.length === 0 ? (
                      renderEmptyState(
                        t('routing:state.emptyTitle'),
                        t('routing:state.emptyDescription'),
                        <Space wrap>
                          <Button
                            type="primary"
                            onClick={() => navigate('/upstream')}
                          >
                            {t('routing:state.emptyUpstreamAction')}
                          </Button>
                          <Button onClick={() => navigate('/runtime')}>
                            {t('routing:state.emptyRuntimeAction')}
                          </Button>
                        </Space>,
                      )
                    ) : view === 'cards' ? (
                      <PoolCards models={poolData.models} onOpen={setSelectedModel} />
                    ) : (
                      <PoolMatrix models={poolData.models} onOpen={setSelectedModel} />
                    )}

                    {poolData.total > 0 ? (
                      <Flex justify="flex-end">
                        <Pagination
                          current={page}
                          pageSize={pageSize}
                          total={poolData.total}
                          showSizeChanger
                          pageSizeOptions={sizeOptions}
                          showTotal={(total) =>
                            t('common:table.total', {
                              total: formatNumber(total, locale),
                            })
                          }
                          onChange={handlePagination}
                        />
                      </Flex>
                    ) : null}
                  </Flex>
                ) : null}
              </Flex>
            ),
          },
          {
            key: 'routes',
            label: t('routing:tabs.routes'),
            children: (
              <Flex vertical gap="middle">
                <Alert
                  type="info"
                  showIcon
                  message={t('routing:routes.autoOnlyTitle')}
                  description={
                    <Flex vertical gap={4}>
                      <Typography.Text>{t('routing:routes.autoOnlyDescription')}</Typography.Text>
                      <Typography.Text type="secondary">
                        {t('routing:routes.createRejected')}
                      </Typography.Text>
                    </Flex>
                  }
                />
                <Alert type="warning" showIcon message={t('routing:routes.priorityGap')} />

                {routesQuery.isPending ? (
                  <Skeleton active paragraph={{ rows: 6 }} />
                ) : routesQuery.isError && !routesQuery.data ? (
                  <RequestErrorResult
                    error={routesQuery.error}
                    onRetry={() => void routesQuery.refetch()}
                    retrying={routesQuery.isFetching}
                  />
                ) : (
                  <Flex vertical gap="middle">
                    {routesQuery.isError ? (
                      <RequestErrorAlert
                        error={routesQuery.error}
                        action={
                          <Button
                            size="small"
                            onClick={() => void routesQuery.refetch()}
                            loading={routesQuery.isFetching}
                            disabled={routesQuery.isFetching}
                          >
                            {t('common:action.retry')}
                          </Button>
                        }
                      />
                    ) : null}

                    {routeData.length === 0 ? (
                      renderEmptyState(
                        t('routing:state.routesEmptyTitle'),
                        t('routing:state.routesEmptyDescription'),
                        <Space wrap>
                          <Button
                            type="primary"
                            onClick={() => navigate('/upstream')}
                          >
                            {t('routing:state.emptyUpstreamAction')}
                          </Button>
                          <Button onClick={() => navigate('/runtime')}>
                            {t('routing:state.emptyRuntimeAction')}
                          </Button>
                        </Space>,
                      )
                    ) : (
                      <Table<Route>
                        rowKey="id"
                        columns={routeColumns}
                        dataSource={routeData}
                        size="middle"
                        scroll={{ x: 1100 }}
                        pagination={false}
                        locale={{ emptyText: t('common:table.empty') }}
                      />
                    )}
                  </Flex>
                )}
              </Flex>
            ),
          },
        ]}
      />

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
