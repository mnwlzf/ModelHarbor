// FR-RT-002/010/023/024, FR-UI-013, FR-UX-019: static channel facts plus live health and
// cooldown actions, rendered with the shared data-page density.
import { useMemo } from 'react';
import { Button, Flex, Popconfirm, Table, Tooltip } from 'antd';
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

  const protocolText = (protocols: readonly string[]) =>
    protocols.length > 0
      ? sortProtocols(protocols)
          .map((protocol) => enumLabel('protocol', protocol))
          .join(' · ')
      : DASH;

  const columns: TableColumnsType<ChannelRow> = [
    {
      title: t('routing:channels.priority'),
      dataIndex: 'priority',
      key: 'priority',
      width: 88,
      align: 'right',
      sorter: (left, right) => left.priority - right.priority,
      render: (value: number) => (
        <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>
      ),
    },
    {
      title: t('routing:channels.site'),
      key: 'site',
      width: 150,
      render: (_value, row) => (
        <Tooltip title={nameOrId(row.siteName, row.siteId)}>
          <span className="mh-dp-wrap">{nameOrId(row.siteName, row.siteId)}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:channels.account'),
      key: 'account',
      width: 150,
      render: (_value, row) => (
        <Tooltip title={nameOrId(row.accountName, row.accountId)}>
          <span className="mh-dp-wrap">{nameOrId(row.accountName, row.accountId)}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:channels.token'),
      key: 'token',
      width: 150,
      render: (_value, row) => (
        <Tooltip title={nameOrId(row.tokenName, row.tokenId)}>
          <span className="mh-dp-wrap">{nameOrId(row.tokenName, row.tokenId)}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:channels.upstreamModel'),
      dataIndex: 'upstreamModel',
      key: 'upstreamModel',
      width: 180,
      render: (value: string) => (
        <Tooltip title={value}>
          <span className="mh-dp-wrap">{value || DASH}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:channels.enabled'),
      key: 'enabled',
      width: 100,
      render: (_value, row) => <BusinessStateTag state={toggleBusinessState(row.enabled)} />,
    },
    {
      title: t('routing:channels.protocols'),
      key: 'protocols',
      width: 220,
      render: (_value, row) => (
        <span className="mh-dp-wrap">
          {t('routing:channels.declared')}: {protocolText(row.declaredProtocols)}
          <span className="mh-dp-secondary">
            {t('routing:channels.supported')}: {protocolText(row.supportedProtocols)}
          </span>
        </span>
      ),
    },
    {
      title: t('routing:channels.cooldown'),
      key: 'cooldown',
      width: 220,
      render: (_value, row) => (
        <span className="mh-dp-wrap">
          {row.healthState ? <ChannelStateTag state={row.healthState} /> : DASH}
          {row.cooldown ? (
            <span className="mh-dp-secondary">
              {t('routing:channels.cooldownScope', { scope: row.cooldown.scope })}
              {' · '}
              {t('routing:channels.cooldownReason', {
                reason: row.cooldown.reason
                  ? enumLabel('cooldownReason', row.cooldown.reason)
                  : DASH,
              })}
              <time className="mh-dp-time" dateTime={row.cooldown.untilAt}>
                {t('routing:channels.cooldownUntil', {
                  time: formatDateTime(row.cooldown.untilAt, locale, timeZone),
                })}
              </time>
            </span>
          ) : null}
        </span>
      ),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      width: 120,
      render: (_value, row) => {
        const cooldown = row.cooldown;
        if (!cooldown) return <span className="mh-dp-secondary">{DASH}</span>;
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
      <div className="mh-dp-toolbar">
        <span className="mh-dp-secondary">{t('routing:channels.healthHint')}</span>
        <div className="mh-dp-toolbar-right">
          {channelColumns.control}
          <Button
            size="small"
            icon={<ReloadOutlined />}
            onClick={onRefreshPreview}
            loading={previewLoading}
            disabled={previewLoading}
          >
            {t('routing:routes.drawer.refreshFacts')}
          </Button>
          <Button
            size="small"
            icon={<ReloadOutlined />}
            onClick={onRefreshHealth}
            loading={healthLoading}
            disabled={healthLoading}
          >
            {t('routing:routes.drawer.refreshHealth')}
          </Button>
        </div>
      </div>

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
        className="mh-dp-table"
        rowKey="channelId"
        columns={channelColumns.columns}
        dataSource={rows}
        size="small"
        tableLayout="fixed"
        loading={previewLoading}
        scroll={{ x: 1378 }}
        pagination={false}
        locale={{ emptyText: t('common:table.empty') }}
      />
    </Flex>
  );
}
