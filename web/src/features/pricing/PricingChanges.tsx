import { useTranslation } from 'react-i18next';
import { Button, Empty, Table, Tag, Tooltip } from 'antd';
import type { TableColumnsType } from 'antd';
import type { PricingChange } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber, formatPercentChange, formatUsd } from '@/lib/format';
import { labelOrRaw, upstreamLabel } from '../cost/report-labels';
import type { PricingSeriesFocus } from './PricingSeriesDrawer';
import { useColumnSettings } from '@/components/useColumnSettings';

const CLASS_KEYS: Record<string, string> = {
  input: 'class.input',
  output: 'class.output',
  cacheRead: 'class.cacheRead',
  cacheCreation: 'class.cacheCreation',
};

const DIRECTION_KEYS: Record<string, string> = {
  flat: 'direction.flat',
  up: 'direction.up',
  down: 'direction.down',
  tiered: 'direction.tiered',
  mixed: 'direction.mixed',
};

export function usePricingChangesColumns(onOpenSeries: (focus: PricingSeriesFocus) => void) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();

  const columns: TableColumnsType<PricingChange> = [
    {
      title: t('changes.model'),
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
      title: t('changes.upstream'),
      key: 'upstream',
      width: 220,
      render: (_, change) => {
        const label = upstreamLabel({
          siteName: change.siteName,
          siteId: change.siteId,
          accountName: change.accountName,
          accountId: change.accountId,
          tokenName: change.tokenName,
          tokenId: change.tokenId,
        });
        return (
          <Tooltip title={label}>
            <span className="mh-dp-wrap">{label}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('changes.class'),
      dataIndex: 'class',
      width: 90,
      render: (value: string) => <Tag className="mh-dp-filter-tag">{labelOrRaw(CLASS_KEYS, value, 'pricing')}</Tag>,
    },
    {
      title: t('changes.direction'),
      dataIndex: 'direction',
      width: 100,
      render: (value: string) => {
        const label =
          value === 'up'
            ? t('changes.directionUp')
            : value === 'down'
              ? t('changes.directionDown')
              : labelOrRaw(DIRECTION_KEYS, value, 'pricing');
        const dot = value === 'up' ? 'is-error' : value === 'down' ? 'is-success' : 'is-default';
        return (
          <span className="mh-dp-status">
            <i className={`mh-dp-dot ${dot}`} />
            {label}
          </span>
        );
      },
    },
    {
      title: t('changes.fromTo'),
      key: 'fromTo',
      width: 180,
      align: 'right',
      render: (_, change) => (
        <span className="mh-dp-numeric">
          {t('changes.fromToValue', {
            from: formatUsd(change.from, locale),
            to: formatUsd(change.to, locale),
          })}
        </span>
      ),
    },
    {
      title: t('changes.ratio'),
      dataIndex: 'ratio',
      width: 90,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatPercentChange(value, locale)}</span>,
    },
    {
      title: t('changes.times'),
      key: 'times',
      width: 170,
      render: (_, change) => (
        <>
          <time className="mh-dp-time" dateTime={change.oldLastAt ?? undefined}>
            {formatDateTime(change.oldLastAt, locale, timeZone)}
          </time>
          <span className="mh-dp-time-date">{formatDateTime(change.newFirstAt, locale, timeZone)}</span>
        </>
      ),
    },
    {
      title: t('changes.rows'),
      key: 'rows',
      width: 180,
      render: (_, change) => (
        <>
          <span className="mh-dp-numeric">
            {t('changes.rowsNote', {
              oldRows: formatNumber(change.oldRows, locale),
              newRows: formatNumber(change.newRows, locale),
            })}
          </span>
          <span className="mh-dp-secondary">
            {t('changes.tokensNote', { tokens: formatNumber(change.newTokens, locale) })}
            {change.longContextRows > 0
              ? ` · ${t('changes.longContextNote', { count: formatNumber(change.longContextRows, locale) })}`
              : ''}
          </span>
        </>
      ),
    },
    {
      title: t('changes.action'),
      key: 'action',
      width: 70,
      render: (_, change) => (
        <Button
          type="link"
          size="small"
          onClick={(event) => {
            event.stopPropagation();
            onOpenSeries({
              model: change.model,
              siteId: change.siteId,
              accountId: change.accountId,
              tokenId: change.tokenId,
              label: upstreamLabel({
                siteName: change.siteName,
                siteId: change.siteId,
                accountName: change.accountName,
                accountId: change.accountId,
                tokenName: change.tokenName,
                tokenId: change.tokenId,
              }),
            });
          }}
        >
          {t('changes.trend')}
        </Button>
      ),
    },
  ];

  // FR-UX-013: more than eight columns, so visibility is configurable.
  return useColumnSettings<PricingChange>('pricing-changes', columns);
}

interface PricingChangesProps {
  changes: PricingChange[];
  totalCount: number;
  flagActive: boolean;
  loading: boolean;
  error: unknown;
  columns: TableColumnsType<PricingChange>;
  bodyHeight: number;
  onOpenSeries: (focus: PricingSeriesFocus) => void;
}

// FR-BILL-024 / FR-UI-017: only "old price basically stopped, new price took over" moves are
// listed here; raises come first and the list is sorted by exact ratio descending.
// FR-UX-019: the table body is the only scroll container; paging lives in the panel footer.
export default function PricingChanges({
  changes,
  totalCount,
  flagActive,
  loading,
  error,
  columns,
  bodyHeight,
  onOpenSeries,
}: PricingChangesProps) {
  const { t } = useTranslation(['pricing', 'common']);

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : flagActive && totalCount > 0 ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('changes.emptyFiltered')} />
  ) : (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('changes.empty')} />
  );

  return (
    <Table<PricingChange>
      className="mh-dp-table"
      rowKey={(change) =>
        `${change.model}|${change.siteId}|${change.accountId}|${change.tokenId}|${change.class}|${change.direction}`
      }
      size="small"
      tableLayout="fixed"
      loading={loading}
      columns={columns}
      dataSource={changes}
      scroll={{ x: 1250, y: bodyHeight > 0 ? bodyHeight : undefined }}
      locale={{ emptyText }}
      rowClassName={() => 'mh-dp-row'}
      onRow={(change) => ({
        tabIndex: 0,
        role: 'button',
        'aria-label': change.model || DASH,
        onClick: () =>
          onOpenSeries({
            model: change.model,
            siteId: change.siteId,
            accountId: change.accountId,
            tokenId: change.tokenId,
            label: upstreamLabel({
              siteName: change.siteName,
              siteId: change.siteId,
              accountName: change.accountName,
              accountId: change.accountId,
              tokenName: change.tokenName,
              tokenId: change.tokenId,
            }),
          }),
        onKeyDown: (event) => {
          // FR-UX-020: keyboard reachable without hijacking Enter/Space from a control in the row.
          if (event.target !== event.currentTarget) return;
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            onOpenSeries({ model: change.model, siteId: change.siteId, accountId: change.accountId, tokenId: change.tokenId });
          }
        },
      })}
      pagination={false}
    />
  );
}
