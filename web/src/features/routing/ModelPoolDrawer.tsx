// FR-UI-013, FR-POOL-035, FR-UX-019: model detail drawer with evidence sources and state
// counts, laid out with the shared data-page detail classes.
import { Drawer, Flex, Table, Tooltip } from 'antd';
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
      width: 150,
      render: (_value, source) => (
        <Tooltip title={nameOrId(source.siteName, source.siteId)}>
          <span className="mh-dp-wrap">{nameOrId(source.siteName, source.siteId)}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:channels.account'),
      key: 'account',
      width: 150,
      render: (_value, source) => (
        <Tooltip title={nameOrId(source.accountName, source.accountId)}>
          <span className="mh-dp-wrap">{nameOrId(source.accountName, source.accountId)}</span>
        </Tooltip>
      ),
    },
    {
      title: t('routing:channels.token'),
      key: 'token',
      width: 150,
      render: (_value, source) => (
        <Tooltip title={nameOrId(source.tokenName, source.tokenId)}>
          <span className="mh-dp-wrap">{nameOrId(source.tokenName, source.tokenId)}</span>
        </Tooltip>
      ),
    },
    {
      title: t('common:field.protocol'),
      key: 'protocol',
      width: 110,
      render: (_value, source) => enumLabel('protocol', source.protocol),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 110,
      render: (_value, source) => <ProbeStatusTag status={source.status} />,
    },
    {
      title: t('routing:pool.detail.validUntil'),
      key: 'validUntil',
      width: 170,
      render: (_value, source) =>
        source.validUntil ? (
          <time className="mh-dp-time" dateTime={source.validUntil}>
            {formatDateTime(source.validUntil, locale, timeZone)}
          </time>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('routing:pool.detail.errorCode'),
      key: 'errorCode',
      width: 150,
      render: (_value, source) =>
        source.errorCode ? (
          <Tooltip title={source.errorCode}>
            <span className="mh-dp-wrap">{errorCodeLabel(source.errorCode)}</span>
          </Tooltip>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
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
  const protocolItems = PROTOCOLS.map((protocol) => ({
    protocol,
    count: model.protocols?.[protocol] ?? 0,
  })).filter((item) => item.count > 0);

  return (
    <Drawer
      open={open}
      onClose={onClose}
      width={940}
      destroyOnHidden
      title={t('routing:pool.detail.title', { model: model.model })}
    >
      <Flex vertical gap="middle">
        <div>
          <h3 className="mh-dp-section-title">{t('routing:pool.detail.summary')}</h3>
          <div className="mh-dp-detail-summary">
            <div className="mh-dp-detail-metric">
              <span className="mh-dp-detail-label">{t('common:field.model')}</span>
              <span className="mh-dp-detail-value">{model.model}</span>
            </div>
            <div className="mh-dp-detail-metric">
              <span className="mh-dp-detail-label">{t('routing:pool.detail.businessState')}</span>
              <span className="mh-dp-detail-value">
                <BusinessStateTag state={businessStateOf(model.state)} raw={model.state} />
              </span>
            </div>
            <div className="mh-dp-detail-metric">
              <span className="mh-dp-detail-label">{t('routing:pool.detail.healthy')}</span>
              <span className="mh-dp-detail-value mh-dp-numeric">
                {`${formatNumber(model.healthy, locale)} / ${formatNumber(model.total, locale)}`}
              </span>
            </div>
            <div className="mh-dp-detail-metric">
              <span className="mh-dp-detail-label">{t('routing:pool.detail.protocols')}</span>
              <span className="mh-dp-detail-value">
                {protocolItems.length > 0
                  ? protocolItems
                      .map(
                        (item) =>
                          `${enumLabel('protocol', item.protocol)} ${formatNumber(item.count, locale)}`,
                      )
                      .join(' · ')
                  : DASH}
              </span>
            </div>
          </div>
        </div>

        <div>
          <h3 className="mh-dp-section-title">{t('routing:pool.detail.statesTitle')}</h3>
          {stateEntries.length > 0 ? (
            <div className="mh-dp-quickfilters">
              <div className="mh-dp-quickgroup">
                {stateEntries.map(([status, count]) => (
                  <span key={status} className="mh-dp-chip">
                    <span>{enumLabel('probe', status)}</span>
                    <span className="mh-dp-chip-count">{formatNumber(count, locale)}</span>
                  </span>
                ))}
              </div>
            </div>
          ) : (
            <span className="mh-dp-secondary">{t('routing:pool.detail.statesEmpty')}</span>
          )}
        </div>

        <div>
          <h3 className="mh-dp-section-title">{t('routing:pool.detail.sourcesTitle')}</h3>
          <span className="mh-dp-secondary">
            {t('routing:pool.detail.sourcesSummary', {
              total: formatNumber(sources.length, locale),
              sites: formatNumber(countDistinct(sources, (source) => source.siteId), locale),
              accounts: formatNumber(countDistinct(sources, (source) => source.accountId), locale),
              tokens: formatNumber(countDistinct(sources, (source) => source.tokenId), locale),
            })}
          </span>
          <Table<PoolSource>
            className="mh-dp-table"
            rowKey={(source) =>
              `${source.siteId}:${source.accountId}:${source.tokenId}:${source.protocol}`
            }
            columns={sourceColumns}
            dataSource={sources}
            size="small"
            tableLayout="fixed"
            scroll={{ x: 990 }}
            pagination={{ pageSize: 10, hideOnSinglePage: true, showSizeChanger: false }}
            locale={{ emptyText: t('common:table.empty') }}
          />
        </div>
      </Flex>
    </Drawer>
  );
}
