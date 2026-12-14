// FR-UI-013, FR-POOL-035: model summary cards and the model x protocol matrix.
import { Button, Card, Col, Flex, Row, Space, Table, Tag, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { useTranslation } from 'react-i18next';
import type { PoolModel } from '@/api/types';
import { DASH, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { BusinessStateTag } from './StatusTags';
import {
  PROTOCOLS,
  businessStateOf,
  countDistinct,
  formatLocale,
} from './routing-utils';

interface PoolCardsProps {
  models: PoolModel[];
  onOpen: (model: PoolModel) => void;
}

export function PoolCards({ models, onOpen }: PoolCardsProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);

  return (
    <Row gutter={[16, 16]}>
      {models.map((model) => {
        const sources = model.sources ?? [];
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
          <Col key={model.model} xs={24} md={12} xl={8}>
            <Card
              title={
                <Typography.Text strong ellipsis={{ tooltip: model.model }}>
                  {model.model}
                </Typography.Text>
              }
              extra={<BusinessStateTag state={businessStateOf(model.state)} raw={model.state} />}
              actions={[
                <Button key="details" type="link" onClick={() => onOpen(model)}>
                  {t('routing:pool.card.details')}
                </Button>,
              ]}
            >
              <Flex vertical gap="small">
                <Typography.Text type="secondary">
                  {t('routing:pool.card.health', {
                    healthy: formatNumber(model.healthy, locale),
                    total: formatNumber(model.total, locale),
                  })}
                </Typography.Text>
                <Flex vertical gap={4}>
                  <Typography.Text type="secondary">
                    {t('routing:pool.card.protocols')}
                  </Typography.Text>
                  {protocolTags.length > 0 ? (
                    <Space wrap size={[4, 4]}>
                      {protocolTags}
                    </Space>
                  ) : (
                    <Typography.Text>{DASH}</Typography.Text>
                  )}
                </Flex>
                <Typography.Text type="secondary">
                  {t('routing:pool.card.sources', {
                    sites: formatNumber(countDistinct(sources, (source) => source.siteId), locale),
                    accounts: formatNumber(
                      countDistinct(sources, (source) => source.accountId),
                      locale,
                    ),
                    tokens: formatNumber(countDistinct(sources, (source) => source.tokenId), locale),
                    total: formatNumber(sources.length, locale),
                  })}
                </Typography.Text>
              </Flex>
            </Card>
          </Col>
        );
      })}
    </Row>
  );
}

interface PoolMatrixProps {
  models: PoolModel[];
  onOpen: (model: PoolModel) => void;
}

export function PoolMatrix({ models, onOpen }: PoolMatrixProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);

  const columns: TableColumnsType<PoolModel> = [
    {
      title: t('common:field.model'),
      dataIndex: 'model',
      key: 'model',
      fixed: 'left',
      render: (_value, model) => (
        <Button type="link" onClick={() => onOpen(model)}>
          {model.model}
        </Button>
      ),
    },
    {
      title: t('routing:pool.detail.businessState'),
      key: 'state',
      render: (_value, model) => (
        <BusinessStateTag state={businessStateOf(model.state)} raw={model.state} />
      ),
    },
    ...PROTOCOLS.map((protocol) => ({
      title: enumLabel('protocol', protocol),
      key: protocol,
      align: 'right' as const,
      render: (_value: unknown, model: PoolModel) =>
        formatNumber(model.protocols?.[protocol] ?? 0, locale),
    })),
    {
      title: t('routing:pool.matrix.health'),
      key: 'health',
      align: 'right',
      render: (_value, model) =>
        `${formatNumber(model.healthy, locale)} / ${formatNumber(model.total, locale)}`,
    },
  ];

  return (
    <Flex vertical gap="small">
      <Typography.Text type="secondary">{t('routing:pool.matrix.hint')}</Typography.Text>
      <Table<PoolModel>
        rowKey="model"
        columns={columns}
        dataSource={models}
        size="small"
        scroll={{ x: 900 }}
        pagination={false}
        locale={{ emptyText: t('common:table.empty') }}
      />
    </Flex>
  );
}
