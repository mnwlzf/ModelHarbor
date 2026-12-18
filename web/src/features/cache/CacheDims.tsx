import { useTranslation } from 'react-i18next';
import { Button, Empty, Flex, Table, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { CacheGroup, ReportGroupKind } from '@/api/types';
import { DASH, formatCacheHitRate, formatCoverage, formatNumber, formatUsd } from '@/lib/format';
import type { ReportFilterController } from '../cost/use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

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

export function useCacheDimsColumns(controller: ReportFilterController) {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<CacheGroup> = [
    {
      title: t('dims.name'),
      key: 'name',
      width: 200,
      render: (_, group) => {
        const kind = group.kind;
        const label = group.name || DASH;
        if (groupTargetId(kind, group) <= 0) return <span className="mh-dp-wrap">{label}</span>;
        return (
          <Tooltip title={t('dims.filterHint', { name: label })}>
            <Button
              type="link"
              size="small"
              onClick={(event) => {
                event.stopPropagation();
                controller.selectGroup(kind, group);
              }}
            >
              {label}
            </Button>
          </Tooltip>
        );
      },
    },
    {
      title: t('dims.detail'),
      dataIndex: 'detail',
      width: 180,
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
      title: t('dims.hitRate'),
      key: 'hitRate',
      width: 90,
      align: 'right',
      render: (_, group) => <span className="mh-dp-numeric">{formatCacheHitRate(group, locale)}</span>,
    },
    {
      title: t('dims.prompt'),
      key: 'prompt',
      width: 200,
      align: 'right',
      render: (_, group) =>
        group.matched + group.unpriced > 0 ? (
          <span className="mh-dp-numeric">
            {t('dims.promptValue', {
              input: formatNumber(group.input, locale),
              read: formatNumber(group.cacheRead, locale),
              write: formatNumber(group.cacheCreation, locale),
            })}
          </span>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('dims.cacheCost'),
      dataIndex: 'cacheCostUsd',
      width: 110,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('dims.netSaved'),
      dataIndex: 'netSavedUsd',
      width: 110,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('dims.matched'),
      dataIndex: 'matched',
      width: 80,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('dims.unpriced'),
      dataIndex: 'unpriced',
      width: 80,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('dims.pending'),
      dataIndex: 'pending',
      width: 80,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('dims.unknown'),
      dataIndex: 'unknown',
      width: 80,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('dims.coverage'),
      key: 'coverage',
      width: 90,
      align: 'right',
      render: (_, group) => (
        <span className="mh-dp-numeric">
          {formatCoverage(
            {
              matched: group.matched,
              unpriced: group.unpriced,
              pending: group.pending,
              unknown: group.unknown,
            },
            locale,
          )}
        </span>
      ),
    },
  ];
  // FR-UX-013: more than eight columns, so visibility is configurable.
  return useColumnSettings<CacheGroup>('cache-dims', columns);
}

interface CacheDimsProps {
  groups: CacheGroup[];
  loading: boolean;
  hasFilters: boolean;
  controller: ReportFilterController;
  columns: TableColumnsType<CacheGroup>;
  bodyHeight: number;
}

// FR-UI-018 / FR-BILL-030: five-dimension split. Model, site, account, upstream key and
// distribution key groups carry the same CacheStats shape as the page totals.
// FR-UX-019: the table body is the only scroll container; paging lives in the panel footer.
export default function CacheDims({
  groups,
  loading,
  hasFilters,
  controller,
  columns,
  bodyHeight,
}: CacheDimsProps) {
  const { t } = useTranslation(['cache', 'common']);

  const emptyText = (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <Typography.Text strong>{hasFilters ? t('dims.emptyFiltered') : t('dims.empty')}</Typography.Text>
          {hasFilters ? (
            <Button size="small" onClick={controller.clearFilters}>
              {t('common:action.clearFilters')}
            </Button>
          ) : null}
        </Flex>
      }
    />
  );

  return (
    <Table<CacheGroup>
      className="mh-dp-table"
      rowKey={(group) => `${group.kind}:${group.id}:${group.name}`}
      size="small"
      tableLayout="fixed"
      loading={loading}
      columns={columns}
      dataSource={groups}
      scroll={{ x: 1300, y: bodyHeight > 0 ? bodyHeight : undefined }}
      locale={{ emptyText }}
      pagination={false}
    />
  );
}
