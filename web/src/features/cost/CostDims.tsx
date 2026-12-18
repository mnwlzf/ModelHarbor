import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Empty, Flex, Table, Tooltip } from 'antd';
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
// Clicking a row drills into that dimension (FR-UX-012).
// FR-UX-019: the table body is the only scroll container of this panel.
export default function CostDims({ report, loading, hasFilters, controller }: CostDimsProps) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const rawDim = controller.getExtra('Dim');
  const activeDim: DimKey = isDimKey(rawDim) ? rawDim : 'models';

  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const [tableBodyHeight, setTableBodyHeight] = useState(0);
  useEffect(() => {
    const container = tableScrollRef.current;
    if (!container || typeof ResizeObserver === 'undefined') return;
    const measure = () => {
      const header = container.querySelector('thead');
      const headerHeight = header instanceof HTMLElement ? header.getBoundingClientRect().height : 0;
      const available = container.clientHeight - headerHeight - 2;
      setTableBodyHeight(available > 0 ? Math.floor(available) : 0);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(container);
    return () => observer.disconnect();
  }, []);

  const columns: TableColumnsType<ConsumptionGroup> = [
    {
      title: t('dims.name'),
      key: 'name',
      width: 200,
      render: (_, group) => {
        const label = group.name || DASH;
        return (
          <Tooltip title={t('dims.filterHint', { name: label })}>
            <span className="mh-dp-wrap">{label}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('dims.detail'),
      dataIndex: 'detail',
      width: 180,
      render: (value: string) => (value ? <span className="mh-dp-secondary">{value}</span> : DASH),
    },
    {
      title: t('dims.combined'),
      dataIndex: 'combinedActualUsd',
      width: 140,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('dims.actual'),
      dataIndex: 'actualUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('dims.probe'),
      key: 'probe',
      width: 110,
      align: 'right',
      render: (_, group) => <span className="mh-dp-numeric">{formatUsd(group.probe.actualUsd, locale)}</span>,
    },
    {
      title: t('dims.listed'),
      dataIndex: 'combinedListedUsd',
      width: 120,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('dims.requests'),
      dataIndex: 'requests',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('dims.matched'),
      dataIndex: 'matched',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('dims.pending'),
      dataIndex: 'pending',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('dims.unknown'),
      dataIndex: 'unknown',
      width: 90,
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
          {formatCoverage({ matched: group.matched, pending: group.pending, unknown: group.unknown }, locale)}
        </span>
      ),
    },
  ];
  // FR-UX-013: more than eight columns, so visibility is configurable.
  const dimColumns = useColumnSettings<ConsumptionGroup>('cost-dims', columns);

  const groups = report ? report[activeDim] : [];
  const emptyText = report ? (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Flex vertical gap={4}>
          <span>{hasFilters ? t('dims.emptyFiltered') : t('dims.empty')}</span>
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
    <>
      <div className="mh-dp-quickfilters">
        <div className="mh-dp-quickgroup">
          <span className="mh-dp-quicklabel">{t('dims.title')}</span>
          {DIM_TABS.map((tab) => (
            <button
              key={tab.key}
              type="button"
              className={`mh-dp-chip${activeDim === tab.key ? ' is-active' : ''}`}
              aria-pressed={activeDim === tab.key}
              onClick={() => controller.setExtra('Dim', tab.key === 'models' ? undefined : tab.key, true)}
            >
              <span>{t(tab.labelKey)}</span>
            </button>
          ))}
        </div>
      </div>
      <div className="mh-dp-table-scroll" ref={tableScrollRef}>
        <Table<ConsumptionGroup>
          className="mh-dp-table"
          rowKey={(group) => `${group.kind}:${group.id}:${group.name}`}
          size="small"
          tableLayout="fixed"
          loading={loading}
          columns={dimColumns.columns}
          dataSource={groups}
          pagination={false}
          scroll={{ x: 1320, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
          rowClassName={(group) => (groupTargetId(group.kind, group) > 0 ? 'mh-dp-row' : '')}
          locale={{ emptyText }}
          onRow={(group) => {
            const filterable = groupTargetId(group.kind, group) > 0;
            const drill = () => {
              if (filterable) controller.selectGroup(group.kind, group);
            };
            return {
              tabIndex: filterable ? 0 : undefined,
              role: filterable ? 'button' : undefined,
              'aria-label': filterable
                ? t('dims.filterHint', { name: group.name || DASH })
                : undefined,
              onClick: drill,
              onKeyDown: (event) => {
                // FR-UX-020: the row shortcut never hijacks Enter/Space from a control inside the row.
                if (event.target !== event.currentTarget) return;
                if (event.key === 'Enter' || event.key === ' ') {
                  event.preventDefault();
                  drill();
                }
              },
            };
          }}
        />
      </div>
      <div className="mh-dp-table-footer">
        <span className="mh-dp-secondary">{t('dims.hint')}</span>
        <div className="mh-dp-table-footer-controls">
          <span className="mh-dp-table-footer-summary">
            {t('common:table.total', { total: formatNumber(groups.length, locale) })}
          </span>
          {dimColumns.control}
        </div>
      </div>
    </>
  );
}
