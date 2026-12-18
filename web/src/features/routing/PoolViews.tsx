// FR-UI-013, FR-POOL-035, FR-UX-019: model summary cards and the model x protocol matrix,
// rendered with the shared data-page density (status dots, numeric cells, secondary lines).
import { Flex, Table, Tooltip } from 'antd';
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
    <div className="grid gap-2 md:grid-cols-2 xl:grid-cols-3">
      {models.map((model) => {
        const sources = model.sources ?? [];
        const protocolItems = PROTOCOLS.map((protocol) => ({
          protocol,
          count: model.protocols?.[protocol] ?? 0,
        })).filter((item) => item.count > 0);
        const open = () => onOpen(model);
        return (
          <div
            key={model.model}
            className="mh-dp-card mh-dp-row"
            role="button"
            tabIndex={0}
            aria-label={t('routing:pool.card.openLabel', { model: model.model })}
            onClick={open}
            onKeyDown={(event) => {
              // FR-UX-020: the card shortcut never hijacks a control inside the card.
              if (event.target !== event.currentTarget) return;
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault();
                open();
              }
            }}
          >
            <Flex align="center" justify="space-between" gap="small">
              <Tooltip title={model.model}>
                <span className="mh-dp-wrap font-semibold">{model.model}</span>
              </Tooltip>
              <BusinessStateTag state={businessStateOf(model.state)} raw={model.state} />
            </Flex>
            <span className="mh-dp-secondary">
              {t('routing:pool.card.health', {
                healthy: formatNumber(model.healthy, locale),
                total: formatNumber(model.total, locale),
              })}
            </span>
            <span className="mh-dp-secondary">
              {t('routing:pool.card.protocols')}:{' '}
              {protocolItems.length > 0
                ? protocolItems
                    .map(
                      (item) =>
                        `${enumLabel('protocol', item.protocol)} ${formatNumber(item.count, locale)}`,
                    )
                    .join(' · ')
                : DASH}
            </span>
            <span className="mh-dp-secondary">
              {t('routing:pool.card.sources', {
                sites: formatNumber(countDistinct(sources, (source) => source.siteId), locale),
                accounts: formatNumber(
                  countDistinct(sources, (source) => source.accountId),
                  locale,
                ),
                tokens: formatNumber(countDistinct(sources, (source) => source.tokenId), locale),
                total: formatNumber(sources.length, locale),
              })}
            </span>
          </div>
        );
      })}
    </div>
  );
}

interface PoolMatrixProps {
  models: PoolModel[];
  onOpen: (model: PoolModel) => void;
  bodyHeight?: number;
}

export function PoolMatrix({ models, onOpen, bodyHeight }: PoolMatrixProps) {
  const { t, i18n } = useTranslation(['routing', 'common']);
  const locale = formatLocale(i18n.language);

  const columns: TableColumnsType<PoolModel> = [
    {
      title: t('common:field.model'),
      dataIndex: 'model',
      key: 'model',
      width: 220,
      render: (_value, model) => (
        <Tooltip title={model.model}>
          <span className="mh-dp-wrap">{model.model}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:pool.detail.businessState'),
      key: 'state',
      width: 120,
      render: (_value, model) => (
        <BusinessStateTag state={businessStateOf(model.state)} raw={model.state} />
      ),
    },
    ...PROTOCOLS.map((protocol) => ({
      title: enumLabel('protocol', protocol),
      key: protocol,
      width: 96,
      align: 'right' as const,
      render: (_value: unknown, model: PoolModel) => (
        <span className="mh-dp-numeric">
          {formatNumber(model.protocols?.[protocol] ?? 0, locale)}
        </span>
      ),
    })),
    {
      title: t('routing:pool.matrix.health'),
      key: 'health',
      width: 120,
      align: 'right',
      render: (_value, model) => (
        <span className="mh-dp-numeric">
          {`${formatNumber(model.healthy, locale)} / ${formatNumber(model.total, locale)}`}
        </span>
      ),
    },
  ];

  return (
    <Table<PoolModel>
      className="mh-dp-table"
      rowKey="model"
      columns={columns}
      dataSource={models}
      size="small"
      tableLayout="fixed"
      scroll={{ x: 724, y: bodyHeight && bodyHeight > 0 ? bodyHeight : undefined }}
      pagination={false}
      rowClassName={() => 'mh-dp-row'}
      locale={{ emptyText: t('common:table.empty') }}
      onRow={(model) => ({
        tabIndex: 0,
        role: 'button',
        'aria-label': t('routing:pool.card.openLabel', { model: model.model }),
        onClick: () => onOpen(model),
        onKeyDown: (event) => {
          if (event.target !== event.currentTarget) return;
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            onOpen(model);
          }
        },
      })}
    />
  );
}
