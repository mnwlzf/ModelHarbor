// FR-RT-002/010/023/024, FR-UI-013: static channel facts plus live health and cooldown actions.
import { useMemo } from 'react';
import {
  Button,
  Flex,
  Popconfirm,
  Space,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import type {
  Cooldown,
  Route,
  RouteHealth,
  RoutePreview,
} from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel, toggleBusinessState } from '@/lib/status';
import { RequestErrorAlert } from './RequestError';
import { BusinessStateTag, ChannelStateTag } from './StatusTags';
import { formatLocale, nameOrId, sortProtocols } from './routing-utils';
import { useColumnSettings } from '@/components/useColumnSettings';

interface RouteChannelTableProps {
  route: Route;
  preview: RoutePreview | undefined;
  previewLoading: boolean;
  previewError: unknown;
  onRefreshPreview: () => void;
  health: RouteHealth | undefined;
  healthLoading: boolean;
  healthError: unknown;
  onRefreshHealth: () => void;
  onResetCooldown: (channelId: number) => void;
  resetting: boolean;
  resettingChannelId: number | null;
}

interface ChannelRow {
  channelId: number;
  tokenId: number;
  upstreamModel: string;
  priority: number;
  enabled: boolean;
  siteId?: number;
  siteName?: string;
  accountId?: number;
  accountName?: string;
  tokenName?: string;
  declaredProtocols: string[];
  supportedProtocols: string[];
  cooldown: Cooldown | null;
  healthState: string | null;
}

export function RouteChannelTable({
  route,
  preview,
  previewLoading,
  previewError,
  onRefreshPreview,
  health,
  healthLoading,
  healthError,
  onRefreshHealth,
  onResetCooldown,
  resetting,
  resettingChannelId,
}: RouteChannelTableProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const { timeZone } = useRuntime();

  const rows = useMemo<ChannelRow[]>(() => {
    const healthByChannel = new Map(
      (health?.channelStates ?? []).map((state) => [state.channelId, state]),
    );
    if (preview) {
      return preview.channels.map((channel) => {
        const channelHealth = healthByChannel.get(channel.channelId);
        return {
          channelId: channel.channelId,
          tokenId: channel.tokenId,
          upstreamModel: channel.upstreamModel,
          priority: channel.priority,
          enabled: channel.enabled,
          siteId: channel.siteId,
          siteName: channel.siteName,
          accountId: channel.accountId,
          accountName: channel.accountName,
          tokenName: channel.tokenName,
          declaredProtocols: channel.declaredProtocols ?? [],
          supportedProtocols: channel.supportedProtocols ?? [],
          cooldown: channelHealth?.cooldown ?? channel.cooldown ?? null,
          healthState: channelHealth?.state ?? null,
        };
      });
    }
    return (route.channels ?? []).map((channel) => {
      const channelHealth = healthByChannel.get(channel.id);
      return {
        channelId: channel.id,
        tokenId: channel.tokenId,
        upstreamModel: channel.upstreamModel,
        priority: channel.priority,
        enabled: channel.enabled,
        siteId: channel.siteId,
        siteName: channel.siteName,
        accountId: channel.accountId,
        accountName: channel.accountName,
        tokenName: channel.tokenName,
        declaredProtocols: channel.settings?.protocols ?? [],
        supportedProtocols: [],
        cooldown: channelHealth?.cooldown ?? null,
        healthState: channelHealth?.state ?? null,
      };
    });
  }, [preview, route.channels, health]);

  const columns: TableColumnsType<ChannelRow> = [
    {
      title: t('routing:channels.priority'),
      dataIndex: 'priority',
      key: 'priority',
      align: 'right',
      sorter: (left, right) => left.priority - right.priority,
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('routing:channels.site'),
      key: 'site',
      render: (_value, row) => nameOrId(row.siteName, row.siteId),
    },
    {
      title: t('routing:channels.account'),
      key: 'account',
      render: (_value, row) => nameOrId(row.accountName, row.accountId),
    },
    {
      title: t('routing:channels.token'),
      key: 'token',
      render: (_value, row) => nameOrId(row.tokenName, row.tokenId),
    },
    {
      title: t('routing:channels.upstreamModel'),
      dataIndex: 'upstreamModel',
      key: 'upstreamModel',
    },
    {
      title: t('routing:channels.enabled'),
      key: 'enabled',
      render: (_value, row) => (
        <BusinessStateTag state={toggleBusinessState(row.enabled)} />
      ),
    },
    {
      title: t('routing:channels.protocols'),
      key: 'protocols',
      render: (_value, row) => {
        const declared = sortProtocols(row.declaredProtocols);
        const supported = sortProtocols(row.supportedProtocols);
        return (
          <Flex vertical gap={4}>
            <Space size={[4, 4]} wrap>
              <Typography.Text type="secondary">
                {t('routing:channels.declared')}
              </Typography.Text>
              {declared.length > 0 ? (
                declared.map((protocol) => (
                  <Tag key={protocol}>{enumLabel('protocol', protocol)}</Tag>
                ))
              ) : (
                <Typography.Text>{DASH}</Typography.Text>
              )}
            </Space>
            <Space size={[4, 4]} wrap>
              <Typography.Text type="secondary">
                {t('routing:channels.supported')}
              </Typography.Text>
              {supported.length > 0 ? (
                supported.map((protocol) => (
                  <Tag key={protocol} color="success">
                    {enumLabel('protocol', protocol)}
                  </Tag>
                ))
              ) : (
                <Typography.Text>{DASH}</Typography.Text>
              )}
            </Space>
          </Flex>
        );
      },
    },
    {
      title: t('routing:channels.cooldown'),
      key: 'cooldown',
      render: (_value, row) => (
        <Flex vertical gap={4}>
          {row.healthState ? (
            <ChannelStateTag state={row.healthState} />
          ) : (
            <Typography.Text>{DASH}</Typography.Text>
          )}
          {row.cooldown ? (
            <>
              <Typography.Text type="secondary">
                {t('routing:channels.cooldownScope', { scope: row.cooldown.scope })}
              </Typography.Text>
              <Typography.Text type="secondary">
                {t('routing:channels.cooldownUntil', {
                  time: formatDateTime(row.cooldown.untilAt, locale, timeZone),
                })}
              </Typography.Text>
              {row.cooldown.reason ? (
                <Typography.Text type="secondary">
                  {t('routing:channels.cooldownReason', {
                    reason: enumLabel('cooldownReason', row.cooldown.reason),
                  })}
                </Typography.Text>
              ) : null}
            </>
          ) : null}
        </Flex>
      ),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      render: (_value, row) => {
        const cooldown = row.cooldown;
        if (!cooldown) return DASH;
        return (
          <Popconfirm
            title={t('routing:channels.resetConfirmTitle')}
            description={t('routing:channels.resetConfirmDescription', {
              scope: cooldown.scope,
              time: formatDateTime(cooldown.untilAt, locale, timeZone),
            })}
            okText={t('routing:channels.reset')}
            cancelText={t('common:action.cancel')}
            onConfirm={() => onResetCooldown(row.channelId)}
          >
            <Button
              size="small"
              loading={resettingChannelId === row.channelId}
              disabled={resetting}
            >
              {t('routing:channels.reset')}
            </Button>
          </Popconfirm>
        );
      },
    },
  ];

  const channelColumns = useColumnSettings<ChannelRow>(`route-channels-${route.id}`, columns);

  return (
    <Flex vertical gap="small">
      <Flex justify="space-between" align="center" gap="small" wrap="wrap">
        <Typography.Text type="secondary">{t('routing:channels.healthHint')}</Typography.Text>
        <Space wrap>
          {channelColumns.control}
          <Button
            icon={<ReloadOutlined />}
            onClick={onRefreshPreview}
            loading={previewLoading}
            disabled={previewLoading}
          >
            {t('routing:routes.drawer.refreshFacts')}
          </Button>
          <Button
            icon={<ReloadOutlined />}
            onClick={onRefreshHealth}
            loading={healthLoading}
            disabled={healthLoading}
          >
            {t('routing:routes.drawer.refreshHealth')}
          </Button>
        </Space>
      </Flex>

      {previewError ? (
        <RequestErrorAlert
          error={previewError}
          action={
            <Button
              size="small"
              onClick={onRefreshPreview}
              loading={previewLoading}
              disabled={previewLoading}
            >
              {t('common:action.retry')}
            </Button>
          }
        />
      ) : null}
      {healthError ? (
        <RequestErrorAlert
          error={healthError}
          action={
            <Button
              size="small"
              onClick={onRefreshHealth}
              loading={healthLoading}
              disabled={healthLoading}
            >
              {t('common:action.retry')}
            </Button>
          }
        />
      ) : null}

      <Table<ChannelRow>
        rowKey="channelId"
        columns={channelColumns.columns}
        dataSource={rows}
        size="small"
        loading={previewLoading}
        scroll={{ x: 1320 }}
        pagination={false}
        locale={{ emptyText: t('common:table.empty') }}
      />
    </Flex>
  );
}
