import { useTranslation } from 'react-i18next';
import { Button, Card, Empty, Flex, Table, Tabs, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { CacheGroup, CacheReport, ReportGroupKind } from '@/api/types';
import { DASH, formatCacheHitRate, formatCoverage, formatNumber, formatUsd } from '@/lib/format';
import type { ReportFilterController } from '../cost/use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

type DimKey = 'models' | 'sites' | 'accounts' | 'tokens' | 'keys';

const DIM_TABS: Array<{ key: DimKey; labelKey: string }> = [
  { key: 'models', labelKey: 'dims.models' },
  { key: 'sites', labelKey: 'dims.sites' },
  { key: 'accounts', labelKey: 'dims.accounts' },
  { key: 'tokens', labelKey: 'dims.tokens' },
  { key: 'keys', labelKey: 'dims.keys' },
];

function isDimKey(value: string | null): value is DimKey {
  return value !== null && (DIM_TABS as ReadonlyArray<{ key: string }>).some((tab) => tab.key === value);
}

function groupTargetId(kind: ReportGroupKind, group: CacheGroup): number {
  switch (kind) {
    case 'model':
      return group.name ? 1 : 0;
    case 'site':
      return group.siteId;
    case 'account':
      return group.accountId;
    case 'token':
      return group.tokenId;
    case 'key':
      return group.keyId;
    default:
      return 0;
  }
}

interface CacheDimsProps {
  report: CacheReport | undefined;
  loading: boolean;
  hasFilters: boolean;
  controller: ReportFilterController;
}

// FR-UI-018 / FR-BILL-030: five-dimension split. Model, site, account, upstream key and
// distribution key groups carry the same CacheStats shape as the page totals.
export default function CacheDims({ report, loading, hasFilters, controller }: CacheDimsProps) {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const rawDim = controller.getExtra('Dim');
  const activeDim: DimKey = isDimKey(rawDim) ? rawDim : 'models';

  const columns: TableColumnsType<CacheGroup> = [
    {
      title: t('dims.name'),
      key: 'name',
      width: 220,
      render: (_, group) => {
        const kind = group.kind;
        const label = group.name || DASH;
        if (groupTargetId(kind, group) <= 0) return <Typography.Text>{label}</Typography.Text>;
        return (
          <Tooltip title={t('dims.filterHint', { name: label })}>
            <Button type="link" size="small" onClick={() => controller.selectGroup(kind, group)}>
              {label}
            </Button>
          </Tooltip>
        );
      },
    },
    {
      title: t('dims.detail'),
      dataIndex: 'detail',
      width: 200,
      ellipsis: true,
      render: (value: string) => value || DASH,
    },
    {
      title: t('dims.hitRate'),
      key: 'hitRate',
      width: 100,
      align: 'right',
      render: (_, group) => formatCacheHitRate(group, locale),
    },
    {
      title: t('dims.prompt'),
      key: 'prompt',
      width: 200,
      align: 'right',
      render: (_, group) =>
        group.matched + group.unpriced > 0
          ? t('dims.promptValue', {
              input: formatNumber(group.input, locale),
              read: formatNumber(group.cacheRead, locale),
              write: formatNumber(group.cacheCreation, locale),
            })
          : DASH,
    },
    {
      title: t('dims.cacheCost'),
      dataIndex: 'cacheCostUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('dims.netSaved'),
      dataIndex: 'netSavedUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('dims.matched'),
      dataIndex: 'matched',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('dims.unpriced'),
      dataIndex: 'unpriced',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('dims.pending'),
      dataIndex: 'pending',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('dims.unknown'),
      dataIndex: 'unknown',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('dims.coverage'),
      key: 'coverage',
      width: 100,
      align: 'right',
      render: (_, group) =>
        formatCoverage(
          {
            matched: group.matched,
            unpriced: group.unpriced,
            pending: group.pending,
            unknown: group.unknown,
          },
          locale,
        ),
    },
  ];
  // FR-UX-013: more than eight columns, so visibility is configurable.
  const dimColumns = useColumnSettings<CacheGroup>('cache-dims', columns);
  const renderTable = (groups: CacheGroup[]) => {

    const emptyText = report ? (
      <Empty
        image={Empty.PRESENTED_IMAGE_SIMPLE}
        description={
          <Flex vertical gap={4}>
            <Typography.Text strong>
              {hasFilters ? t('dims.emptyFiltered') : t('dims.empty')}
            </Typography.Text>
            {hasFilters ? (
              <Button size="small" onClick={controller.clearFilters}>
                {t('common:action.clearFilters')}
              </Button>
            ) : null}
          </Flex>
        }
      />
    ) : (
      <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
    );

    return (
      <Table<CacheGroup>
        rowKey={(group) => `${group.kind}:${group.id}:${group.name}`}
        size="small"
        loading={loading}
        columns={dimColumns.columns}
        dataSource={groups}
        pagination={false}
        sticky
        scroll={{ x: 1550 }}
        locale={{ emptyText }}
      />
    );
  };

  return (
    <Card size="small" title={t('dims.title')}>
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('dims.hint')}</Typography.Text>
        {dimColumns.control ? <Flex justify="end">{dimColumns.control}</Flex> : null}
        <Tabs
          activeKey={activeDim}
          onChange={(key) => controller.setExtra('Dim', key === 'models' ? undefined : key, true)}
          items={DIM_TABS.map((tab) => ({
            key: tab.key,
            label: t(tab.labelKey),
            children: renderTable(report ? report[tab.key] : []),
          }))}
        />
      </Flex>
    </Card>
  );
}
