import { useTranslation } from 'react-i18next';
import { Button, Empty, Flex, Table, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { CacheGroup, ReportGroupKind } from '@/api/types';
import { DASH, formatCacheHitRate, formatCoverage, formatNumber, formatUsd } from '@/lib/format';
import type { ReportFilterController } from '../cost/use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';
import { cacheGroupRef, reportedPromptValue } from './cache-calc';

export function groupTargetId(kind: ReportGroupKind, group: CacheGroup): number {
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

export function useCacheDimsColumns(onDetail: (group: CacheGroup) => void) {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<CacheGroup> = [
    {
      title: t('dims.name'),
      key: 'name',
      render: (_, group) => {
        const label = group.name || DASH;
        return (
          <div className="mh-cache-entity">
            <Tooltip title={label}>
              <Button className="mh-cache-entity-button" type="link" size="small" onClick={() => onDetail(group)}>{label}</Button>
            </Tooltip>
            {group.detail ? <Typography.Text type="secondary" ellipsis={{ tooltip: group.detail }}>{group.detail}</Typography.Text> : null}
          </div>
        );
      },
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
      width: 140,
      align: 'right',
      render: (_, group) => <span className="mh-dp-numeric">{formatNumber(reportedPromptValue(group, group.prompt), locale)}</span>,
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
  searching: boolean;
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
  searching,
}: CacheDimsProps) {
  const { t } = useTranslation(['cache', 'common']);

  const emptyText = (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <Typography.Text strong>{searching || hasFilters ? t('dims.emptyFiltered') : t('dims.empty')}</Typography.Text>
          {hasFilters && !searching ? (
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
      rowKey={cacheGroupRef}
      size="small"
      tableLayout="fixed"
      loading={loading}
      columns={columns}
      dataSource={groups}
      scroll={{ x: 210 + columns.reduce((width, column) => width + (Number(column.width) || 0), 0), y: bodyHeight > 0 ? bodyHeight : undefined }}
      locale={{ emptyText }}
      pagination={false}
    />
  );
}
