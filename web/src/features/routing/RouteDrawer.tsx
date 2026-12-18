// FR-RT-002/003/006/007/010/023, FR-UI-013: shareable route drawer.
import { useMemo, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Drawer,
  Flex,
  Popconfirm,
  Result,
  Skeleton,
  Space,
  Tabs,
  Typography,
} from 'antd';
import { DeleteOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { ChannelGatewaySettings, Route } from '@/api/types';
import { DASH, formatNumber } from '@/lib/format';
import { enumLabel, toggleBusinessState } from '@/lib/status';
import { RequestErrorAlert, RequestErrorResult } from './RequestError';
import { BusinessStateTag } from './StatusTags';
import { DeleteRouteModal } from './DeleteRouteModal';
import { RouteChannelTable } from './RouteChannelTable';
import { RouteEligibilityPreview } from './RouteEligibilityPreview';
import { RouteSettingsForm } from './RouteSettingsForm';
import {
  formatLocale,
  routingKeys,
} from './routing-utils';

interface RouteDrawerProps {
  open: boolean;
  routeId: number | null;
  route: Route | undefined;
  routeLoading: boolean;
  routeError: unknown;
  onRetryRoutes: () => void;
  onClose: () => void;
  onDeleted: () => void;
}

type RouteDrawerTab = 'channels' | 'settings' | 'preview' | 'danger';

export function RouteDrawer({
  open,
  routeId,
  route,
  routeLoading,
  routeError,
  onRetryRoutes,
  onClose,
  onDeleted,
}: RouteDrawerProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [activeTab, setActiveTab] = useState<RouteDrawerTab>('channels');
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [actionError, setActionError] = useState<unknown>(null);

  const detailRouteId = routeId ?? 0;
  const hasRoute = route !== undefined;

  const gatewayQuery = useQuery({
    queryKey: routingKeys.gateway(detailRouteId),
    queryFn: () => api.routeGateway(detailRouteId),
    enabled: open && hasRoute,
  });

  const previewQuery = useQuery({
    queryKey: routingKeys.preview(detailRouteId),
    queryFn: () => api.routePreview(detailRouteId),
    enabled: open && hasRoute,
    retry: false,
  });

  const healthQuery = useQuery({
    queryKey: routingKeys.health(detailRouteId),
    queryFn: () => api.routeHealth(detailRouteId),
    enabled: open && hasRoute,
  });

  const channelSettings = useMemo<ChannelGatewaySettings[]>(() => {
    const fromGateway = gatewayQuery.data?.settings.channels;
    if (fromGateway && fromGateway.length > 0) return fromGateway;
    return (route?.channels ?? []).map((channel) => ({
      channelId: channel.id,
      protocol: channel.settings?.protocol,
      protocols: channel.settings?.protocols ?? [],
      weight: channel.settings?.weight ?? 0,
      inputPriceMicro: channel.settings?.inputPriceMicro ?? null,
      outputPriceMicro: channel.settings?.outputPriceMicro ?? null,
      cacheReadPriceMicro: channel.settings?.cacheReadPriceMicro ?? null,
      cacheWritePriceMicro: channel.settings?.cacheWritePriceMicro ?? null,
      priceValidUntil: channel.settings?.priceValidUntil,
      priceSource: channel.settings?.priceSource,
    }));
  }, [gatewayQuery.data?.settings.channels, route?.channels]);

  const patchMutation = useMutation({
    mutationFn: (enabled: boolean) => api.patchRoute(detailRouteId, enabled),
    onMutate: () => {
      setActionError(null);
    },
    onSuccess: async (data) => {
      message.success(
        data.enabled
          ? t('routing:routes.drawer.enabledDone')
          : t('routing:routes.drawer.disabledDone'),
      );
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: routingKeys.routes() }),
        queryClient.invalidateQueries({ queryKey: routingKeys.preview(detailRouteId) }),
      ]);
    },
    onError: (error) => {
      setActionError(error);
    },
  });

  const cooldownMutation = useMutation({
    mutationFn: (channelId: number) =>
      api.resetCooldown(detailRouteId, { channelId }),
    onMutate: () => {
      setActionError(null);
    },
    onSuccess: async (data) => {
      message.success(t('routing:channels.resetDone', { scope: data.scope }));
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: routingKeys.health(detailRouteId) }),
        queryClient.invalidateQueries({ queryKey: routingKeys.preview(detailRouteId) }),
        queryClient.invalidateQueries({ queryKey: routingKeys.routes() }),
      ]);
    },
    onError: (error) => {
      setActionError(error);
    },
  });

  const health = healthQuery.data?.health ?? route?.health;
  const strategy =
    gatewayQuery.data?.settings.strategy ?? route?.settings.strategy ?? route?.strategy;

  const drawerTitle = route ? (
    <Space size="small">
      <Typography.Text strong>{route.name}</Typography.Text>
      <BusinessStateTag state={toggleBusinessState(route.enabled)} />
    </Space>
  ) : (
    t('routing:routes.drawer.title')
  );

  if (!route) {
    return (
      <Drawer
        open={open}
        onClose={onClose}
        width={1180}
        destroyOnHidden
        title={drawerTitle}
      >
        {routeLoading ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : routeError ? (
          <RequestErrorResult
            error={routeError}
            onRetry={onRetryRoutes}
            retrying={routeLoading}
          />
        ) : (
          <Result
            status="404"
            title={t('routing:state.routesNotFoundTitle')}
            subTitle={t('routing:state.routesNotFoundDescription')}
            extra={<Button onClick={onClose}>{t('common:action.close')}</Button>}
          />
        )}
      </Drawer>
    );
  }

  const impactChannels = health?.channels ?? route.channels?.length;
  const impactCooling = health?.coolingChannels;

  const tabItems = [
    {
      key: 'channels',
      label: t('routing:routes.drawer.channelTab'),
      children: (
        <Flex vertical gap="small">
          <Alert type="info" showIcon message={t('routing:routes.priorityGap')} />
          <RouteChannelTable
            route={route}
            preview={previewQuery.data}
            previewLoading={previewQuery.isFetching}
            previewError={previewQuery.isError ? previewQuery.error : undefined}
            onRefreshPreview={() => void previewQuery.refetch()}
            health={health}
            healthLoading={healthQuery.isFetching}
            healthError={healthQuery.isError ? healthQuery.error : undefined}
            onRefreshHealth={() => void healthQuery.refetch()}
            onResetCooldown={(channelId) => cooldownMutation.mutate(channelId)}
            resetting={cooldownMutation.isPending}
            resettingChannelId={
              cooldownMutation.isPending ? cooldownMutation.variables ?? null : null
            }
          />
        </Flex>
      ),
    },
    {
      key: 'settings',
      label: t('routing:routes.drawer.settingsTab'),
      children: gatewayQuery.isPending ? (
        <Flex vertical gap="small">
          <Typography.Text type="secondary">{t('routing:settings.loading')}</Typography.Text>
          <Skeleton active paragraph={{ rows: 6 }} />
        </Flex>
      ) : gatewayQuery.isError ? (
        <RequestErrorResult
          error={gatewayQuery.error}
          onRetry={() => void gatewayQuery.refetch()}
          retrying={gatewayQuery.isFetching}
        />
      ) : gatewayQuery.data ? (
        <RouteSettingsForm
          key={`${gatewayQuery.data.routeId}:${gatewayQuery.data.version}`}
          route={route}
          gateway={gatewayQuery.data}
          channelSettings={channelSettings}
          onReload={() => void gatewayQuery.refetch()}
        />
      ) : null,
    },
    {
      key: 'preview',
      label: t('routing:routes.drawer.previewTab'),
      children: <RouteEligibilityPreview route={route} />,
    },
    {
      key: 'danger',
      label: t('routing:routes.drawer.dangerTab'),
      children: (
        <Flex vertical gap="middle">
          <Alert
            type="warning"
            showIcon
            message={t('routing:delete.dangerTitle')}
            description={
              <Flex vertical gap={4}>
                <Typography.Text>{t('routing:delete.dangerDescription')}</Typography.Text>
                <Typography.Text>{t('routing:delete.irreversible')}</Typography.Text>
                <Typography.Text>
                  {t('routing:delete.impact', {
                    channels: formatNumber(impactChannels, locale),
                    cooling: formatNumber(impactCooling, locale),
                  })}
                </Typography.Text>
                <Typography.Text>{t('routing:delete.noRebuild')}</Typography.Text>
              </Flex>
            }
          />
          <Button
            danger
            type="primary"
            icon={<DeleteOutlined />}
            onClick={() => setDeleteOpen(true)}
          >
            {t('routing:delete.button')}
          </Button>
        </Flex>
      ),
    },
  ];

  return (
    <Drawer
      open={open}
      onClose={onClose}
      width={1180}
      destroyOnHidden
      title={drawerTitle}
    >
      <Flex vertical gap="middle">
        {actionError ? (
          <RequestErrorAlert
            error={actionError}
            title={t('common:message.operationFailed')}
          />
        ) : null}

        {/* FR-UX-019: the drawer header uses the shared data-page detail metrics. */}
        <div className="mh-dp-detail-summary">
          <div className="mh-dp-detail-metric">
            <span className="mh-dp-detail-label">{t('routing:routes.drawer.strategy')}</span>
            <span className="mh-dp-detail-value">{enumLabel('strategy', strategy)}</span>
          </div>
          <div className="mh-dp-detail-metric">
            <span className="mh-dp-detail-label">{t('routing:routes.drawer.state')}</span>
            <span className="mh-dp-detail-value">
              <BusinessStateTag state={toggleBusinessState(route.enabled)} />
            </span>
          </div>
          <div className="mh-dp-detail-metric">
            <span className="mh-dp-detail-label">{t('routing:routes.drawer.version')}</span>
            <span className="mh-dp-detail-value mh-dp-numeric">
              {formatNumber(gatewayQuery.data?.version ?? route.settings.version, locale)}
            </span>
          </div>
          <div className="mh-dp-detail-metric">
            <span className="mh-dp-detail-label">{t('routing:routes.drawer.channels')}</span>
            <span className="mh-dp-detail-value mh-dp-numeric">
              {health
                ? `${formatNumber(health.enabledChannels, locale)} / ${formatNumber(health.channels, locale)}`
                : DASH}
            </span>
          </div>
          <div className="mh-dp-detail-metric">
            <span className="mh-dp-detail-label">{t('routing:routes.drawer.cooling')}</span>
            <span className="mh-dp-detail-value mh-dp-numeric">
              {health ? formatNumber(health.coolingChannels, locale) : DASH}
            </span>
          </div>
        </div>

        <Flex gap="small" wrap="wrap" align="center">
          <Popconfirm
            title={
              route.enabled
                ? t('routing:routes.drawer.disable')
                : t('routing:routes.drawer.enable')
            }
            description={
              route.enabled
                ? t('routing:routes.drawer.disableConfirm')
                : t('routing:routes.drawer.enableConfirm')
            }
            okText={t('common:action.confirm')}
            cancelText={t('common:action.cancel')}
            onConfirm={() => patchMutation.mutate(!route.enabled)}
          >
            <Button
              type={route.enabled ? 'default' : 'primary'}
              loading={patchMutation.isPending}
              disabled={patchMutation.isPending}
            >
              {route.enabled
                ? t('routing:routes.drawer.disable')
                : t('routing:routes.drawer.enable')}
            </Button>
          </Popconfirm>
        </Flex>

        <Tabs
          activeKey={activeTab}
          onChange={(key) => setActiveTab(key as RouteDrawerTab)}
          items={tabItems}
        />
      </Flex>

      <DeleteRouteModal
        route={route}
        open={deleteOpen}
        onCancel={() => setDeleteOpen(false)}
        onDeleted={() => {
          setDeleteOpen(false);
          onDeleted();
        }}
      />
    </Drawer>
  );
}
