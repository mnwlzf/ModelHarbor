import { useTranslation } from 'react-i18next';
import { Button, Card, Empty, Flex, Table, Tag, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { PricingChange } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber, formatPercentChange, formatUsd } from '@/lib/format';
import { PRICE_DIRECTION_COLORS, labelOrRaw, upstreamLabel } from '../cost/report-labels';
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

interface PricingChangesProps {
  changes: PricingChange[];
  totalCount: number;
  flagActive: boolean;
  loading: boolean;
  error: unknown;
  onOpenSeries: (focus: PricingSeriesFocus) => void;
}

// FR-BILL-024 / FR-UI-017: only "old price basically stopped, new price took over" moves are
// listed here; raises come first and the list is sorted by exact ratio descending.
export default function PricingChanges({ changes, totalCount, flagActive, loading, error, onOpenSeries }: PricingChangesProps) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();

  const columns: TableColumnsType<PricingChange> = [
    {
      title: t('changes.model'),
      dataIndex: 'model',
      width: 170,
      ellipsis: true,
      render: (value: string) => value || DASH,
    },
    {
      title: t('changes.upstream'),
      key: 'upstream',
      width: 240,
      ellipsis: true,
      render: (_, change) => (
        <Typography.Text>
          {upstreamLabel({
            siteName: change.siteName,
            siteId: change.siteId,
            accountName: change.accountName,
            accountId: change.accountId,
            tokenName: change.tokenName,
            tokenId: change.tokenId,
          })}
        </Typography.Text>
      ),
    },
    {
      title: t('changes.class'),
      dataIndex: 'class',
      width: 100,
      render: (value: string) => <Tag>{labelOrRaw(CLASS_KEYS, value, 'pricing')}</Tag>,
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
        return <Tag color={PRICE_DIRECTION_COLORS[value] ?? 'default'}>{label}</Tag>;
      },
    },
    {
      title: t('changes.fromTo'),
      key: 'fromTo',
      width: 220,
      align: 'right',
      render: (_, change) =>
        t('changes.fromToValue', {
          from: formatUsd(change.from, locale),
          to: formatUsd(change.to, locale),
        }),
    },
    {
      title: t('changes.ratio'),
      dataIndex: 'ratio',
      width: 100,
      align: 'right',
      render: (value: string | null, change) => (
        <Typography.Text type={change.direction === 'up' ? 'danger' : 'success'}>
          {formatPercentChange(value, locale)}
        </Typography.Text>
      ),
    },
    {
      title: t('changes.times'),
      key: 'times',
      width: 210,
      render: (_, change) => (
        <Flex vertical gap={2}>
          <Typography.Text>{formatDateTime(change.oldLastAt, locale, timeZone)}</Typography.Text>
          <Typography.Text type="secondary">
            {formatDateTime(change.newFirstAt, locale, timeZone)}
          </Typography.Text>
        </Flex>
      ),
    },
    {
      title: t('changes.rows'),
      key: 'rows',
      width: 190,
      render: (_, change) => (
        <Flex vertical gap={2}>
          <Typography.Text>
            {t('changes.rowsNote', {
              oldRows: formatNumber(change.oldRows, locale),
              newRows: formatNumber(change.newRows, locale),
            })}
          </Typography.Text>
          <Typography.Text type="secondary">
            {t('changes.tokensNote', { tokens: formatNumber(change.newTokens, locale) })}
          </Typography.Text>
          {change.longContextRows > 0 ? (
            <Typography.Text type="secondary">
              {t('changes.longContextNote', { count: formatNumber(change.longContextRows, locale) })}
            </Typography.Text>
          ) : null}
        </Flex>
      ),
    },
    {
      title: t('changes.action'),
      key: 'action',
      width: 90,
      render: (_, change) => (
        <Button
          type="link"
          size="small"
          onClick={() =>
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
            })
          }
        >
          {t('changes.trend')}
        </Button>
      ),
    },
  ];

  const changeColumns = useColumnSettings<PricingChange>('pricing-changes', columns);

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : flagActive && totalCount > 0 ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('changes.emptyFiltered')} />
  ) : (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('changes.empty')} />
  );

  return (
    <Card
      size="small"
      title={t('changes.title')}
      extra={
        <Typography.Text type="secondary">
          {t('changes.count', { count: formatNumber(changes.length, locale) })}
        </Typography.Text>
      }
    >
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('changes.hint')}</Typography.Text>
        {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
        {changeColumns.control ? <Flex justify="end">{changeColumns.control}</Flex> : null}
        <Table<PricingChange>
          rowKey={(change) =>
            `${change.model}|${change.siteId}|${change.accountId}|${change.tokenId}|${change.class}|${change.direction}`
          }
          size="small"
          loading={loading}
          columns={changeColumns.columns}
          dataSource={changes}
          sticky
          scroll={{ x: 1450 }}
          locale={{ emptyText }}
          pagination={
            changes.length > 20
              ? {
                  pageSize: 20,
                  showSizeChanger: false,
                  showTotal: (count) => t('common:table.total', { total: formatNumber(count, locale) }),
                }
              : false
          }
        />
      </Flex>
    </Card>
  );
}
