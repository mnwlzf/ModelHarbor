import { Link } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { Button, Empty, Flex, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { PricingRecord } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber, formatRateString, formatUsd } from '@/lib/format';
import { labelOrRaw, upstreamLabel } from '../cost/report-labels';
import type { ReportFilterController } from '../cost/use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

const CHECK_KEYS: Record<string, string> = {
  ok: 'records.check.ok',
  incomplete: 'records.check.incomplete',
  components_mismatch: 'records.check.components_mismatch',
  rate_mismatch: 'records.check.rate_mismatch',
};

const SOURCE_KEYS: Record<string, string> = {
  actual: 'records.source.actual',
  rate_derived: 'records.source.rate_derived',
  quota_derived: 'records.source.quota_derived',
  explicit_rejection: 'records.source.explicit_rejection',
  unknown: 'records.source.unknown',
};

export function usePricingRecordsColumns() {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();

  const columns: TableColumnsType<PricingRecord> = [
    {
      title: t('records.startedAt'),
      dataIndex: 'startedAt',
      width: 150,
      render: (value: string | null) => (
        <time className="mh-dp-time" dateTime={value ?? undefined}>
          {formatDateTime(value, locale, timeZone)}
        </time>
      ),
    },
    {
      title: t('records.request'),
      key: 'request',
      width: 110,
      render: (_, record) => {
        // Same dual-parameter deep link as the ledger detail (q per plan, request for the
        // current request-log detail drawer).
        const id = encodeURIComponent(String(record.requestId));
        return (
          <Tooltip title={t('records.requestLink', { id: record.requestId })}>
            <Typography.Text copyable={{ text: String(record.requestId) }}>
              <Link
                to={`/requests?q=${id}&request=${id}`}
                aria-label={t('records.requestLink', { id: record.requestId })}
                onClick={(event) => event.stopPropagation()}
              >
                #{record.requestId}
              </Link>
            </Typography.Text>
          </Tooltip>
        );
      },
    },
    {
      title: t('records.model'),
      dataIndex: 'model',
      width: 150,
      render: (value: string) =>
        value ? (
          <Tooltip title={value}>
            <span className="mh-dp-wrap">{value}</span>
          </Tooltip>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('records.upstream'),
      key: 'upstream',
      width: 210,
      render: (_, record) => {
        const label = upstreamLabel({
          siteName: record.siteName,
          siteId: record.siteId,
          accountName: record.accountName,
          accountId: record.accountId,
          tokenName: record.tokenName,
          tokenId: record.tokenId,
        });
        return (
          <Tooltip title={label}>
            <span className="mh-dp-wrap">{label}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('records.inputPrice'),
      dataIndex: 'inputPrice',
      width: 100,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('records.outputPrice'),
      dataIndex: 'outputPrice',
      width: 100,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('records.cachePrice'),
      key: 'cachePrice',
      width: 150,
      align: 'right',
      render: (_, record) => (
        <span className="mh-dp-numeric">
          {t('records.cachePriceValue', {
            read: formatUsd(record.cacheReadPrice, locale),
            write: formatUsd(record.cacheCreationPrice, locale),
          })}
        </span>
      ),
    },
    {
      title: t('records.effective'),
      key: 'effective',
      width: 160,
      align: 'right',
      render: (_, record) => (
        <span className="mh-dp-numeric">
          {t('records.effectiveValue', {
            input: formatUsd(record.effectiveInputPrice, locale),
            output: formatUsd(record.effectiveOutputPrice, locale),
          })}
        </span>
      ),
    },
    {
      title: t('records.rate'),
      dataIndex: 'rateMultiplier',
      width: 70,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatRateString(value, locale)}</span>,
    },
    {
      title: t('records.cost'),
      key: 'cost',
      width: 180,
      align: 'right',
      render: (_, record) => (
        <span className="mh-dp-numeric">
          {t('records.costValue', {
            actual: formatUsd(record.actualCostUsd, locale),
            listed: formatUsd(record.listedCostUsd, locale),
          })}
        </span>
      ),
    },
    {
      title: t('records.tokens'),
      key: 'tokens',
      width: 230,
      render: (_, record) => (
        <span className="mh-dp-numeric">
          {t('records.tokensValue', {
            input: formatNumber(record.inputTokens, locale),
            output: formatNumber(record.outputTokens, locale),
            read: formatNumber(record.cacheReadTokens, locale),
            write: formatNumber(record.cacheCreationTokens, locale),
          })}
        </span>
      ),
    },
    {
      title: t('records.checkColumn'),
      key: 'check',
      width: 170,
      render: (_, record) => (
        <Flex wrap gap={4} align="center">
          {record.costCheck ? (
            <Tag color={record.costCheck === 'ok' ? 'green' : 'orange'} className="mh-dp-filter-tag">
              {labelOrRaw(CHECK_KEYS, record.costCheck, 'pricing')}
            </Tag>
          ) : null}
          {record.costSource ? (
            <Tag className="mh-dp-filter-tag">{labelOrRaw(SOURCE_KEYS, record.costSource, 'pricing')}</Tag>
          ) : null}
        </Flex>
      ),
    },
    {
      title: t('records.longContext'),
      dataIndex: 'longContext',
      width: 90,
      render: (value: boolean) =>
        value ? (
          <Tag color="orange" className="mh-dp-filter-tag">
            {t('records.yes')}
          </Tag>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
  ];

  // FR-UX-013: more than eight columns, so visibility is configurable.
  return useColumnSettings<PricingRecord>('pricing-records', columns);
}

interface PricingRecordsProps {
  items: PricingRecord[];
  total: number;
  loading: boolean;
  error: unknown;
  controller: ReportFilterController;
  columns: TableColumnsType<PricingRecord>;
  bodyHeight: number;
  onOpenRequest: (requestId: number) => void;
}

// FR-BILL-028 / FR-UI-017: per-row unit prices for reconciled rows. The page never
// auto-refreshes; this table only follows the URL window and entity filters (the "only
// show" flag is a presentation filter for the price tables above, not a records filter).
export default function PricingRecords({
  items,
  total,
  loading,
  error,
  controller,
  columns,
  bodyHeight,
  onOpenRequest,
}: PricingRecordsProps) {
  const { t } = useTranslation(['pricing', 'common']);

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : controller.page > 1 && total > 0 ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('records.pageEmpty')}>
      <Button type="primary" size="small" onClick={() => controller.setPage(1)}>
        {t('records.firstPage')}
      </Button>
    </Empty>
  ) : controller.hasFilters ? (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <Typography.Text strong>{t('common:state.noMatchTitle')}</Typography.Text>
          <Typography.Text type="secondary">{t('common:state.noMatchDescription')}</Typography.Text>
          <Button size="small" onClick={controller.clearFilters}>
            {t('common:action.clearFilters')}
          </Button>
        </Flex>
      }
    />
  ) : (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <Typography.Text strong>{t('records.empty')}</Typography.Text>
          <Typography.Text type="secondary">{t('records.emptyHint')}</Typography.Text>
        </Flex>
      }
    />
  );

  return (
    <Table<PricingRecord>
        className="mh-dp-table"
        rowKey={(record) => `${record.requestId}:${record.sequence}`}
        size="small"
        tableLayout="fixed"
        loading={loading}
        columns={columns}
        dataSource={items}
        scroll={{ x: 1950, y: bodyHeight > 0 ? bodyHeight : undefined }}
        locale={{ emptyText }}
        rowClassName={() => 'mh-dp-row'}
        onRow={(record) => ({
          tabIndex: 0,
          role: 'button',
          'aria-label': t('records.requestLink', { id: record.requestId }),
          onClick: () => onOpenRequest(record.requestId),
          onKeyDown: (event) => {
            if (event.target !== event.currentTarget) return;
            if (event.key === 'Enter' || event.key === ' ') {
              event.preventDefault();
              onOpenRequest(record.requestId);
            }
          },
        })}
      pagination={false}
    />
  );
}
