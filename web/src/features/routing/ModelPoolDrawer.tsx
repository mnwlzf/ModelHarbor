// FR-UI-013, FR-POOL-035: model detail drawer with evidence sources and state counts.
import {
  Descriptions,
  Drawer,
  Flex,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { useTranslation } from 'react-i18next';
import type { PoolModel, PoolSource } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { BusinessStateTag, ProbeStatusTag } from './StatusTags';
import {
  PROBE_STATUSES,
  PROTOCOLS,
  businessStateOf,
  compareByOrder,
  countDistinct,
  errorCodeLabel,
  formatLocale,
  nameOrId,
} from './routing-utils';

interface ModelPoolDrawerProps {
  model: PoolModel | null;
  open: boolean;
  onClose: () => void;
}

export function ModelPoolDrawer({ model, open, onClose }: ModelPoolDrawerProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);
  const { timeZone } = useRuntime();

  const sourceColumns: TableColumnsType<PoolSource> = [
    {
      title: t('routing:channels.site'),
      key: 'site',
      render: (_value, source) => nameOrId(source.siteName, source.siteId),
    },
    {
      title: t('routing:channels.account'),
      key: 'account',
      render: (_value, source) => nameOrId(source.accountName, source.accountId),
    },
    {
      title: t('routing:channels.token'),
      key: 'token',
      render: (_value, source) => nameOrId(source.tokenName, source.tokenId),
    },
    {
      title: t('common:field.protocol'),
      key: 'protocol',
      render: (_value, source) => enumLabel('protocol', source.protocol),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      render: (_value, source) => <ProbeStatusTag status={source.status} />,
    },
    {
      title: t('routing:pool.detail.validUntil'),
      key: 'validUntil',
      render: (_value, source) => formatDateTime(source.validUntil, locale, timeZone),
    },
    {
      title: t('routing:pool.detail.errorCode'),
      key: 'errorCode',
      render: (_value, source) =>
        source.errorCode ? (
          <Tooltip title={source.errorCode}>
            <Typography.Text>{errorCodeLabel(source.errorCode)}</Typography.Text>
          </Tooltip>
        ) : (
          DASH
        ),
    },
  ];

  if (!model) {
    return (
      <Drawer
        open={open}
        onClose={onClose}
        width={940}
        destroyOnHidden
        title={t('common:field.details')}
      />
    );
  }

  const sources = model.sources ?? [];
  const stateEntries = Object.entries(model.states ?? {})
    .filter(([, count]) => count > 0)
    .sort(([left], [right]) => compareByOrder(PROBE_STATUSES, left, right));
  const protocolTags = PROTOCOLS.map((protocol) => ({
    protocol,
    count: model.protocols?.[protocol] ?? 0,
  }))
    .filter((item) => item.count > 0)
    .map((item) => (
      <Tag key={item.protocol}>
        {enumLabel('protocol', item.protocol)}: {formatNumber(item.count, locale)}
      </Tag>
    ));

  return (
    <Drawer
      open={open}
      onClose={onClose}
      width={940}
      destroyOnHidden
      title={t('routing:pool.detail.title', { model: model.model })}
    >
      <Flex vertical gap="large">
        <Descriptions
          title={t('routing:pool.detail.summary')}
          size="small"
          column={{ xs: 1, sm: 2 }}
          items={[
            { key: 'model', label: t('common:field.model'), children: model.model },
            {
              key: 'state',
              label: t('routing:pool.detail.businessState'),
              children: <BusinessStateTag state={businessStateOf(model.state)} raw={model.state} />,
            },
            {
              key: 'healthy',
              label: t('routing:pool.detail.healthy'),
              children: `${formatNumber(model.healthy, locale)} / ${formatNumber(model.total, locale)}`,
            },
            {
              key: 'protocols',
              label: t('routing:pool.detail.protocols'),
              children:
                protocolTags.length > 0 ? (
                  <Space wrap size={[4, 4]}>
                    {protocolTags}
                  </Space>
                ) : (
                  DASH
                ),
            },
          ]}
        />

        <Flex vertical gap="small">
          <Typography.Title level={5}>{t('routing:pool.detail.statesTitle')}</Typography.Title>
          {stateEntries.length > 0 ? (
            <Space wrap size={[4, 4]}>
              {stateEntries.map(([status, count]) => (
                <Tag key={status}>
                  {enumLabel('probe', status)}: {formatNumber(count, locale)}
                </Tag>
              ))}
            </Space>
          ) : (
            <Typography.Text type="secondary">
              {t('routing:pool.detail.statesEmpty')}
            </Typography.Text>
          )}
        </Flex>

        <Flex vertical gap="small">
          <Typography.Title level={5}>{t('routing:pool.detail.sourcesTitle')}</Typography.Title>
          <Typography.Text type="secondary">
            {t('routing:pool.detail.sourcesSummary', {
              total: formatNumber(sources.length, locale),
              sites: formatNumber(countDistinct(sources, (source) => source.siteId), locale),
              accounts: formatNumber(countDistinct(sources, (source) => source.accountId), locale),
              tokens: formatNumber(countDistinct(sources, (source) => source.tokenId), locale),
            })}
          </Typography.Text>
          <Table<PoolSource>
            rowKey={(source) =>
              `${source.siteId}:${source.accountId}:${source.tokenId}:${source.protocol}`
            }
            columns={sourceColumns}
            dataSource={sources}
            size="small"
            scroll={{ x: 900 }}
            pagination={{ pageSize: 10, hideOnSinglePage: true, showSizeChanger: false }}
            locale={{ emptyText: t('common:table.empty') }}
          />
        </Flex>
      </Flex>
    </Drawer>
  );
}
