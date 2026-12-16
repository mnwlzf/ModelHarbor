import { useTranslation } from 'react-i18next';
import { Button, Card, Empty, Flex, Table, Tabs, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { ConsumptionGroup, ConsumptionReport, ReportGroupKind } from '@/api/types';
import { DASH, formatCoverage, formatNumber, formatUsd } from '@/lib/format';
import type { ReportFilterController } from './use-report-filters';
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

function groupTargetId(kind: ReportGroupKind, group: ConsumptionGroup): number {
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

interface CostDimsProps {
  report: ConsumptionReport | undefined;
  loading: boolean;
  hasFilters: boolean;
  controller: ReportFilterController;
}

// FR-UI-016 / FR-BILL-014: per-dimension split of the same window. Probe spend belongs to
// site/account/token/model groups and is always zero for the distribution-key dimension.
// Clicking a group name drills into that dimension (FR-UX-012).
export default function CostDims({ report, loading, hasFilters, controller }: CostDimsProps) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const rawDim = controller.getExtra('Dim');
  const activeDim: DimKey = isDimKey(rawDim) ? rawDim : 'models';

  const columns: TableColumnsType<ConsumptionGroup> = [
    {
      title: t('dims.name'),
      key: 'name',
      width: 220,
      render: (_, group) => {
        const kind = group.kind;
        const filterable = groupTargetId(kind, group) > 0;
        const label = group.name || DASH;
        if (!filterable) return <Typography.Text>{label}</Typography.Text>;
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
      title: t('dims.combined'),
      dataIndex: 'combinedActualUsd',
      width: 150,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('dims.actual'),
      dataIndex: 'actualUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('dims.probe'),
      key: 'probe',
      width: 120,
      align: 'right',
      render: (_, group) => formatUsd(group.probe.actualUsd, locale),
    },
    {
      title: t('dims.listed'),
      dataIndex: 'combinedListedUsd',
      width: 130,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('dims.requests'),
      dataIndex: 'requests',
      width: 100,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('dims.matched'),
      dataIndex: 'matched',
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
        formatCoverage({ matched: group.matched, pending: group.pending, unknown: group.unknown }, locale),
    },
  ];
  // FR-UX-013: more than eight columns, so visibility is configurable.
  const dimColumns = useColumnSettings<ConsumptionGroup>('cost-dims', columns);
  const renderTable = (groups: ConsumptionGroup[]) => {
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
      <Table<ConsumptionGroup>
        rowKey={(group) => `${group.kind}:${group.id}:${group.name}`}
        size="small"
        loading={loading}
        columns={dimColumns.columns}
        dataSource={groups}
        pagination={false}
        sticky
        scroll={{ x: 1400 }}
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
