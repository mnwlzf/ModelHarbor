import { Link } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button, Card, Empty, Flex, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { api } from '@/api/endpoints';
import type { ConsumptionRecord } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatDayKey, formatNumber, formatRateString, formatUsd } from '@/lib/format';
import { ReportError } from './report-parts';
import { RECORD_STATUS_COLORS, codeLabel, labelOrRaw } from './report-labels';
import type { ReportFilterController } from './use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

const RECORDS_PAGE_SIZE = 20;

const STATUS_KEYS: Record<string, string> = {
  matched: 'records.status.matched',
  pending: 'records.status.pending',
  expired: 'records.status.expired',
  unmatchable: 'records.status.unmatchable',
  detached: 'records.status.detached',
  not_applicable: 'records.status.not_applicable',
};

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

interface CostRecordsProps {
  controller: ReportFilterController;
}

// FR-UI-016 / FR-BILL-014: server-paginated ledger detail. Each row is one upstream
// attempt; a request ID deep-links into the request log. Unknown amounts stay "—".
// The link carries both q (the report spec's search parameter) and request (the current
// request-log page opens the detail drawer from it), so the deep link works before the
// request log adopts q.
export default function CostRecords({ controller }: CostRecordsProps) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();

  const query = useQuery({
    queryKey: ['consumption', 'records', controller.query, controller.page],
    queryFn: () =>
      api.consumptionRecords({
        ...controller.query,
        page: controller.page,
        pageSize: RECORDS_PAGE_SIZE,
      }),
    refetchInterval: 30_000,
  });

  const items = query.data?.items ?? [];
  const total = query.data?.total ?? 0;

  const upstreamText = (record: ConsumptionRecord): string => {
    const site = record.siteName || t('common:filter.siteFallback', { id: record.siteId });
    const account = record.accountName || t('common:filter.accountFallback', { id: record.accountId });
    const token = record.tokenName || t('common:filter.tokenFallback', { id: record.tokenId });
    return `${site} / ${account} / ${token}`;
  };

  const keyText = (record: ConsumptionRecord): string =>
    record.keyName ||
    (record.keyId > 0 ? t('common:filter.keyFallback', { id: record.keyId }) : DASH);

  const columns: TableColumnsType<ConsumptionRecord> = [
    {
      title: t('records.day'),
      dataIndex: 'day',
      width: 110,
      render: (value: string) => formatDayKey(value),
    },
    {
      title: t('records.matchedAt'),
      key: 'time',
      width: 190,
      render: (_, record) => formatDateTime(record.matchedAt ?? record.queuedAt, locale, timeZone),
    },
    {
      title: t('records.request'),
      key: 'request',
      width: 100,
      render: (_, record) => {
        // FR-UI-016 / MH-SPEC-08 §5: ledger -> request detail deep link.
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
      render: (_, record) => <Typography.Text>{upstreamText(record)}</Typography.Text>,
    },
    {
      title: t('records.key'),
      key: 'key',
      width: 140,
      ellipsis: true,
      render: (_, record) => keyText(record),
    },
    {
      title: t('records.statusColumn'),
      dataIndex: 'status',
      width: 160,
      render: (value: string, record) => (
        <Flex vertical gap={2}>
          <Tag color={RECORD_STATUS_COLORS[value] ?? 'default'}>{labelOrRaw(STATUS_KEYS, value, 'cost')}</Tag>
          {record.reconcileError ? (
            <Typography.Text type="secondary">
              {codeLabel(record.reconcileError)}
            </Typography.Text>
          ) : null}
        </Flex>
      ),
    },
    {
      title: t('records.actual'),
      dataIndex: 'actualCostUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('records.listed'),
      dataIndex: 'listedCostUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('records.parts'),
      key: 'parts',
      width: 270,
      ellipsis: true,
      render: (_, record) =>
        t('records.partsText', {
          input: formatUsd(record.inputCostUsd, locale),
          output: formatUsd(record.outputCostUsd, locale),
          read: formatUsd(record.cacheReadCostUsd, locale),
          write: formatUsd(record.cacheCreationCostUsd, locale),
        }),
    },
    {
      title: t('records.rate'),
      dataIndex: 'rateMultiplier',
      width: 90,
      align: 'right',
      render: (value: string | null) => formatRateString(value, locale),
    },
    {
      title: t('records.tokens'),
      key: 'tokens',
      width: 250,
      ellipsis: true,
      render: (_, record) =>
        record.status === 'matched'
          ? t('records.tokensText', {
              input: formatNumber(record.inputTokens, locale),
              output: formatNumber(record.outputTokens, locale),
              read: formatNumber(record.cacheReadTokens, locale),
              write: formatNumber(record.cacheCreationTokens, locale),
            })
          : DASH,
    },
    {
      title: t('records.sourceCheck'),
      key: 'source',
      width: 170,
      render: (_, record) => (
        <Flex wrap gap={4} align="center">
          <Tag>{labelOrRaw(SOURCE_KEYS, record.costSource, 'cost')}</Tag>
          {record.costCheck ? (
            <Tag color={record.costCheck === 'ok' ? 'green' : 'orange'}>
              {labelOrRaw(CHECK_KEYS, record.costCheck, 'cost')}
            </Tag>
          ) : null}
        </Flex>
      ),
    },
  ];

  const recordColumns = useColumnSettings<ConsumptionRecord>('cost-records', columns);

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
        {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
        {recordColumns.control ? <Flex justify="end">{recordColumns.control}</Flex> : null}
        {query.isError ? (
          <ReportError
            title={t('records.error')}
            error={query.error}
            onRetry={() => {
              void query.refetch();
            }}
            retrying={query.isFetching}
            triage={<Link to="/requests">{t('error.triage')}</Link>}
          />
        ) : null}
        <Table<ConsumptionRecord>
          rowKey={(record) => `${record.requestId}:${record.sequence}`}
          size="small"
          loading={query.isFetching}
          columns={recordColumns.columns}
          dataSource={items}
          sticky
          scroll={{ x: 1900 }}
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
