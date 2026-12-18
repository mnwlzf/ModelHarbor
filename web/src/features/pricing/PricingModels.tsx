import { useTranslation } from 'react-i18next';
import { Button, Empty, Table, Tooltip } from 'antd';
import type { TableColumnsType } from 'antd';
import type { PricingModel } from '@/api/types';
import { DASH, formatNumber, formatUsd } from '@/lib/format';
import type { PricingSeriesFocus } from './PricingSeriesDrawer';
import { useColumnSettings } from '@/components/useColumnSettings';

export function usePricingModelsColumns(
  onOpenSeries: (focus: PricingSeriesFocus) => void,
  onPickModel: (model: string) => void,
) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<PricingModel> = [
    {
      title: t('models.model'),
      dataIndex: 'model',
      width: 200,
      render: (value: string) => (
        <Tooltip title={t('models.filter')}>
          <Button
            type="link"
            size="small"
            disabled={!value}
            onClick={(event) => {
              event.stopPropagation();
              onPickModel(value);
            }}
          >
            {value || DASH}
          </Button>
        </Tooltip>
      ),
    },
    {
      title: t('models.upstreams'),
      dataIndex: 'upstreams',
      width: 80,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('models.rows'),
      dataIndex: 'rows',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('models.inputMin'),
      dataIndex: 'inputMin',
      width: 110,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('models.inputMax'),
      dataIndex: 'inputMax',
      width: 110,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('models.outputMin'),
      dataIndex: 'outputMin',
      width: 110,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('models.outputMax'),
      dataIndex: 'outputMax',
      width: 110,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('models.raises'),
      dataIndex: 'raises',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('models.action'),
      key: 'action',
      width: 70,
      render: (_, model) => (
        <Button
          type="link"
          size="small"
          onClick={(event) => {
            event.stopPropagation();
            onOpenSeries({ model: model.model });
          }}
        >
          {t('models.trend')}
        </Button>
      ),
    },
  ];

  // FR-UX-013: more than eight columns, so visibility is configurable.
  return useColumnSettings<PricingModel>('pricing-models', columns);
}

interface PricingModelsProps {
  models: PricingModel[];
  loading: boolean;
  error: unknown;
  columns: TableColumnsType<PricingModel>;
  bodyHeight: number;
  onOpenSeries: (focus: PricingSeriesFocus) => void;
}

// FR-UI-017 / FR-BILL-026: model-level comparison. Prices are only comparable within one
// model across upstreams; the "only show" flag filter applies to the upstream table and
// price moves, not to this cross-upstream comparison.
export default function PricingModels({ models, loading, error, columns, bodyHeight, onOpenSeries }: PricingModelsProps) {
  const { t } = useTranslation(['pricing', 'common']);

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('models.empty')} />
  );

  return (
    <Table<PricingModel>
      className="mh-dp-table"
      rowKey={(model) => model.model}
      size="small"
      tableLayout="fixed"
      loading={loading}
      columns={columns}
      dataSource={models}
      scroll={{ x: 970, y: bodyHeight > 0 ? bodyHeight : undefined }}
      locale={{ emptyText }}
      rowClassName={() => 'mh-dp-row'}
      onRow={(model) => ({
        tabIndex: 0,
        role: 'button',
        'aria-label': model.model || DASH,
        onClick: () => onOpenSeries({ model: model.model }),
        onKeyDown: (event) => {
          if (event.target !== event.currentTarget) return;
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            onOpenSeries({ model: model.model });
          }
        },
      })}
      pagination={false}
    />
  );
}
