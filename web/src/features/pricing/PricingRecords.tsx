import { Link } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button, Card, Empty, Flex, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { api } from '@/api/endpoints';
import type { PricingRecord } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber, formatRateString, formatUsd } from '@/lib/format';
import { ReportError } from '../cost/report-parts';
import { labelOrRaw, upstreamLabel } from '../cost/report-labels';
import type { ReportFilterController } from '../cost/use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

const RECORDS_PAGE_SIZE = 20;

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

interface PricingRecordsProps {
  controller: ReportFilterController;
}

// FR-BILL-028 / FR-UI-017: per-row unit prices for reconciled rows. The page never
// auto-refreshes; this table only follows the URL window and entity filters (the "only
// show" flag is a presentation filter for the price tables above, not a records filter).
export default function PricingRecords({ controller }: PricingRecordsProps) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();

  const query = useQuery({
    queryKey: ['pricing', 'records', controller.query, controller.page],
    queryFn: () =>
      api.pricingRecords({
        ...controller.query,
        page: controller.page,
        pageSize: RECORDS_PAGE_SIZE,
      }),
  });

  const items = query.data?.items ?? [];
  const total = query.data?.total ?? 0;

  const columns: TableColumnsType<PricingRecord> = [
    {
      title: t('records.startedAt'),
      dataIndex: 'startedAt',
      width: 190,
      render: (value: string | null) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('records.request'),
      key: 'request',
      width: 100,
      render: (_, record) => {
        // Same dual-parameter deep link as the ledger detail (q per plan, request for the
        // current request-log detail drawer).
        const id = encodeURIComponent(String(record.requestId));
        return (
          <Tooltip title={t('records.requestLink', { id: record.requestId })}>
            <Typography.Text copyable={{ text: String(record.requestId) }}>
              <Link to={`/requests?q=${id}&request=${id}`} aria-label={t('records.requestLink', { id: record.requestId })}>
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
      width: 170,
      ellipsis: true,
      render: (value: string) => value || DASH,
    },
    {
      title: t('records.upstream'),
      key: 'upstream',
      width: 230,
      ellipsis: true,
      render: (_, record) => (
        <Typography.Text>
          {upstreamLabel({
            siteName: record.siteName,
            siteId: record.siteId,
            accountName: record.accountName,
            accountId: record.accountId,
            tokenName: record.tokenName,
            tokenId: record.tokenId,
          })}
        </Typography.Text>
      ),
    },
    {
      title: t('records.inputPrice'),
      dataIndex: 'inputPrice',
      width: 110,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('records.outputPrice'),
      dataIndex: 'outputPrice',
      width: 110,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('records.cachePrice'),
      key: 'cachePrice',
      width: 160,
      align: 'right',
      render: (_, record) =>
        t('records.cachePriceValue', {
          read: formatUsd(record.cacheReadPrice, locale),
          write: formatUsd(record.cacheCreationPrice, locale),
        }),
    },
    {
      title: t('records.effective'),
      key: 'effective',
      width: 180,
      align: 'right',
      render: (_, record) =>
        t('records.effectiveValue', {
          input: formatUsd(record.effectiveInputPrice, locale),
          output: formatUsd(record.effectiveOutputPrice, locale),
        }),
    },
    {
      title: t('records.rate'),
      dataIndex: 'rateMultiplier',
      width: 80,
      align: 'right',
      render: (value: string | null) => formatRateString(value, locale),
    },
    {
      title: t('records.cost'),
      key: 'cost',
      width: 190,
      align: 'right',
      render: (_, record) =>
        t('records.costValue', {
          actual: formatUsd(record.actualCostUsd, locale),
          listed: formatUsd(record.listedCostUsd, locale),
        }),
    },
    {
      title: t('records.tokens'),
      key: 'tokens',
      width: 250,
      render: (_, record) =>
        t('records.tokensValue', {
          input: formatNumber(record.inputTokens, locale),
          output: formatNumber(record.outputTokens, locale),
          read: formatNumber(record.cacheReadTokens, locale),
          write: formatNumber(record.cacheCreationTokens, locale),
        }),
    },
    {
      title: t('records.checkColumn'),
      key: 'check',
      width: 170,
      render: (_, record) => (
        <Flex wrap gap={4} align="center">
          {record.costCheck ? (
            <Tag color={record.costCheck === 'ok' ? 'green' : 'orange'}>
              {labelOrRaw(CHECK_KEYS, record.costCheck, 'pricing')}
            </Tag>
          ) : null}
          {record.costSource ? <Tag>{labelOrRaw(SOURCE_KEYS, record.costSource, 'pricing')}</Tag> : null}
        </Flex>
      ),
    },
    {
      title: t('records.longContext'),
      dataIndex: 'longContext',
      width: 100,
      render: (value: boolean) => (value ? <Tag color="orange">{t('records.yes')}</Tag> : DASH),
    },
  ];

  const recordColumns = useColumnSettings<PricingRecord>('pricing-records', columns);

  const emptyText = query.isError ? (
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
    <Card size="small" title={t('records.title')}>
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('records.hint')}</Typography.Text>
        <Typography.Text type="secondary">{t('records.flagNote')}</Typography.Text>
        {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
        {recordColumns.control ? <Flex justify="end">{recordColumns.control}</Flex> : null}
        {query.isError ? (
          <ReportError
            title={t('error.records')}
            error={query.error}
            onRetry={() => {
              void query.refetch();
            }}
            retrying={query.isFetching}
            triage={<Link to="/requests">{t('error.triage')}</Link>}
          />
        ) : null}
        <Table<PricingRecord>
          rowKey={(record) => `${record.requestId}:${record.sequence}`}
          size="small"
          loading={query.isLoading}
          columns={recordColumns.columns}
          dataSource={items}
          sticky
          scroll={{ x: 2200 }}
          locale={{ emptyText }}
          pagination={{
            current: controller.page,
            pageSize: RECORDS_PAGE_SIZE,
            total,
            showSizeChanger: false,
            showTotal: (count) => t('common:table.total', { total: formatNumber(count, locale) }),
            onChange: (nextPage) => controller.setPage(nextPage),
          }}
        />
      </Flex>
    </Card>
  );
}
