import { useTranslation } from 'react-i18next';
import { Button, Card, Empty, Flex, Table, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { PricingModel } from '@/api/types';
import { DASH, formatNumber, formatUsd } from '@/lib/format';
import type { PricingSeriesFocus } from './PricingSeriesDrawer';
import { useColumnSettings } from '@/components/useColumnSettings';

interface PricingModelsProps {
  models: PricingModel[];
  loading: boolean;
  error: unknown;
  onOpenSeries: (focus: PricingSeriesFocus) => void;
  onPickModel: (model: string) => void;
}

// FR-UI-017 / FR-BILL-026: model-level comparison. Prices are only comparable within one
// model across upstreams; the "only show" flag filter applies to the upstream table and
// price moves, not to this cross-upstream comparison.
export default function PricingModels({ models, loading, error, onOpenSeries, onPickModel }: PricingModelsProps) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<PricingModel> = [
    {
      title: t('models.model'),
      dataIndex: 'model',
      width: 200,
      render: (value: string) => (
        <Tooltip title={t('models.filter')}>
          <Button type="link" size="small" disabled={!value} onClick={() => onPickModel(value)}>
            {value || DASH}
          </Button>
        </Tooltip>
      ),
    },
    {
      title: t('models.upstreams'),
      dataIndex: 'upstreams',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('models.rows'),
      dataIndex: 'rows',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('models.inputMin'),
      dataIndex: 'inputMin',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('models.inputMax'),
      dataIndex: 'inputMax',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('models.outputMin'),
      dataIndex: 'outputMin',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('models.outputMax'),
      dataIndex: 'outputMax',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('models.raises'),
      dataIndex: 'raises',
      width: 100,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('models.action'),
      key: 'action',
      width: 90,
      render: (_, model) => (
        <Button type="link" size="small" onClick={() => onOpenSeries({ model: model.model })}>
          {t('models.trend')}
        </Button>
      ),
    },
  ];

  const modelColumns = useColumnSettings<PricingModel>('pricing-models', columns);

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('models.empty')} />
  );

  return (
    <Card
      size="small"
      title={t('models.title')}
      extra={
        <Typography.Text type="secondary">
          {t('models.count', { count: formatNumber(models.length, locale) })}
        </Typography.Text>
      }
    >
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('models.hint')}</Typography.Text>
        {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
        {modelColumns.control ? <Flex justify="end">{modelColumns.control}</Flex> : null}
        <Table<PricingModel>
          rowKey={(model) => model.model}
          size="small"
          loading={loading}
          columns={modelColumns.columns}
          dataSource={models}
          pagination={false}
          sticky
          scroll={{ x: 1150 }}
          locale={{ emptyText }}
        />
      </Flex>
    </Card>
  );
}
