import { useTranslation } from 'react-i18next';
import { Button, Card, Empty, Flex, Space, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { PricingClass, PricingConfigured, PricingUpstream } from '@/api/types';
import {
  DASH,
  formatNumber,
  formatRatioX,
  formatRateString,
  formatUsd,
} from '@/lib/format';
import { PRICE_DIRECTION_COLORS, PRICE_FLAG_COLORS, labelOrRaw, upstreamLabel } from '../cost/report-labels';
import type { PricingSeriesFocus } from './PricingSeriesDrawer';
import { useColumnSettings } from '@/components/useColumnSettings';

const DIRECTION_KEYS: Record<string, string> = {
  flat: 'direction.flat',
  up: 'direction.up',
  down: 'direction.down',
  tiered: 'direction.tiered',
  mixed: 'direction.mixed',
};

const FLAG_KEYS: Record<string, string> = {
  raised: 'upstreams.flag.raised',
  lowered: 'upstreams.flag.lowered',
  tiered: 'upstreams.flag.tiered',
  mixed: 'upstreams.flag.mixed',
  above_peers: 'upstreams.flag.above_peers',
  above_configured: 'upstreams.flag.above_configured',
  rate_changed: 'upstreams.flag.rate_changed',
};

interface PricingUpstreamsProps {
  upstreams: PricingUpstream[];
  totalCount: number;
  flagActive: boolean;
  loading: boolean;
  error: unknown;
  onOpenSeries: (focus: PricingSeriesFocus) => void;
}

function ClassPriceCell({ item }: { item: PricingClass }) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  if (item.current === null && item.baseline === null) {
    return <Typography.Text type="secondary">{DASH}</Typography.Text>;
  }
  return (
    <Flex vertical gap={2}>
      <Typography.Text strong>{t('upstreams.current', { price: formatUsd(item.current, locale) })}</Typography.Text>
      <Typography.Text type="secondary">
        {t('upstreams.baseline', { price: formatUsd(item.baseline, locale) })}
      </Typography.Text>
      {item.direction && item.direction !== 'flat' ? (
        <Tag color={PRICE_DIRECTION_COLORS[item.direction] ?? 'default'}>
          {labelOrRaw(DIRECTION_KEYS, item.direction, 'pricing')}
        </Tag>
      ) : null}
      {item.levels > 1 ? (
        <Typography.Text type="secondary">
          {t('upstreams.levelsNote', { count: formatNumber(item.levels, locale) })}
        </Typography.Text>
      ) : null}
    </Flex>
  );
}

// FR-BILL-026 / GAP-M2-07: the local configured price is a final (post-rate) price. It is
// converted back to pre-rate (final / rate) only when the current tier has a usable rate;
// conflicts, expiry and a missing rate are labelled instead of guessed.
function ConfiguredCell({ item }: { item: PricingConfigured | null }) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  if (!item) return <Typography.Text type="secondary">{t('upstreams.configuredNone')}</Typography.Text>;
  if (item.status === 'conflict') return <Tag color="red">{t('upstreams.configuredConflict')}</Tag>;
  const hasBefore = item.inputBeforeRate !== null || item.outputBeforeRate !== null;
  const finalText = t('upstreams.configuredFinal', {
    input: formatUsd(item.input, locale),
    output: formatUsd(item.output, locale),
  });
  const beforeText = t('upstreams.configuredBefore', {
    input: formatUsd(item.inputBeforeRate, locale),
    output: formatUsd(item.outputBeforeRate, locale),
  });
  const hasRatio = item.inputRatio !== null || item.outputRatio !== null;
  const ratioText = t('upstreams.configuredRatio', {
    input: formatRatioX(item.inputRatio, locale),
    output: formatRatioX(item.outputRatio, locale),
  });
  return (
    <Flex vertical gap={2}>
      <Tag color={item.status === 'expired' ? 'orange' : 'green'}>
        {item.status === 'expired' ? t('upstreams.configuredExpired') : t('upstreams.configuredOk')}
      </Tag>
      {hasBefore ? (
        <Tooltip title={finalText}>
          <Typography.Text>{beforeText}</Typography.Text>
        </Tooltip>
      ) : (
        <Typography.Text type="secondary">{t('upstreams.configuredMissingRate')}</Typography.Text>
      )}
      {item.status !== 'expired' && hasRatio ? (
        <Typography.Text type="secondary">
          {ratioText}
        </Typography.Text>
      ) : null}
    </Flex>
  );
}

// FR-BILL-021/023/026: one row per (model × upstream). All prices are pre-rate USD per
// million tokens; current = tier still in use at the window end, baseline = earliest tier.
export default function PricingUpstreams({
  upstreams,
  totalCount,
  flagActive,
  loading,
  error,
  onOpenSeries,
}: PricingUpstreamsProps) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<PricingUpstream> = [
    {
      title: t('upstreams.model'),
      dataIndex: 'model',
      width: 160,
      ellipsis: true,
      render: (value: string) => value || DASH,
    },
    {
      title: t('upstreams.upstream'),
      key: 'upstream',
      width: 230,
      ellipsis: true,
      render: (_, item) => (
        <Typography.Text>
          {upstreamLabel({
            siteName: item.siteName,
            siteId: item.siteId,
            accountName: item.accountName,
            accountId: item.accountId,
            tokenName: item.tokenName,
            tokenId: item.tokenId,
          })}
        </Typography.Text>
      ),
    },
    { title: t('upstreams.input'), key: 'input', width: 190, render: (_, item) => <ClassPriceCell item={item.input} /> },
    {
      title: t('upstreams.output'),
      key: 'output',
      width: 190,
      render: (_, item) => <ClassPriceCell item={item.output} />,
    },
    {
      title: t('upstreams.cacheRead'),
      key: 'cacheRead',
      width: 190,
      render: (_, item) => <ClassPriceCell item={item.cacheRead} />,
    },
    {
      title: t('upstreams.cacheCreation'),
      key: 'cacheCreation',
      width: 190,
      render: (_, item) => <ClassPriceCell item={item.cacheCreation} />,
    },
    {
      title: t('upstreams.rate'),
      key: 'rate',
      width: 180,
      render: (_, item) => (
        <Flex vertical gap={2}>
          <Space size={4} wrap>
            <Typography.Text strong>{formatRateString(item.rate.current, locale)}</Typography.Text>
            {item.rate.changed ? <Tag color="purple">{t('upstreams.rateChanged')}</Tag> : null}
          </Space>
          {item.rate.changed && (item.rate.min !== null || item.rate.max !== null) ? (
            <Typography.Text type="secondary">
              {t('upstreams.rateRange', {
                min: formatRateString(item.rate.min, locale),
                max: formatRateString(item.rate.max, locale),
              })}
            </Typography.Text>
          ) : null}
          <Typography.Text type="secondary">
            {t('upstreams.effective', { price: formatUsd(item.input.currentEffective, locale) })}
          </Typography.Text>
        </Flex>
      ),
    },
    {
      title: t('upstreams.peers'),
      key: 'peers',
      width: 180,
      render: (_, item) =>
        item.peerInput === null && item.peerOutput === null ? (
          <Typography.Text type="secondary">{t('upstreams.peerNone')}</Typography.Text>
        ) : (
          <Flex vertical gap={2}>
            <Typography.Text>{t('upstreams.peerInput', { price: formatUsd(item.peerInput, locale) })}</Typography.Text>
            <Typography.Text type="secondary">
              {t('upstreams.peerOutput', { price: formatUsd(item.peerOutput, locale) })}
            </Typography.Text>
          </Flex>
        ),
    },
    {
      title: t('upstreams.configured'),
      key: 'configured',
      width: 230,
      render: (_, item) => <ConfiguredCell item={item.configured} />,
    },
    {
      title: t('upstreams.rows'),
      dataIndex: 'rows',
      width: 130,
      align: 'right',
      render: (value: number, item) => (
        <Flex vertical gap={2}>
          <Typography.Text>{formatNumber(value, locale)}</Typography.Text>
          <Typography.Text type="secondary">
            {t('upstreams.rowsNote', {
              priced: formatNumber(item.priced, locale),
              unpriced: formatNumber(item.unpriced, locale),
            })}
          </Typography.Text>
        </Flex>
      ),
    },
    {
      title: t('upstreams.flags'),
      key: 'flags',
      width: 230,
      render: (_, item) =>
        item.flags.length === 0 ? (
          DASH
        ) : (
          <Flex wrap gap={4}>
            {item.flags.map((flag) => (
              <Tag key={flag} color={PRICE_FLAG_COLORS[flag] ?? 'default'}>
                {labelOrRaw(FLAG_KEYS, flag, 'pricing')}
              </Tag>
            ))}
          </Flex>
        ),
    },
    {
      title: t('upstreams.action'),
      key: 'action',
      width: 80,
      render: (_, item) => (
        <Button
          type="link"
          size="small"
          onClick={() =>
            onOpenSeries({
              model: item.model,
              siteId: item.siteId,
              accountId: item.accountId,
              tokenId: item.tokenId,
              label: upstreamLabel({
                siteName: item.siteName,
                siteId: item.siteId,
                accountName: item.accountName,
                accountId: item.accountId,
                tokenName: item.tokenName,
                tokenId: item.tokenId,
              }),
            })
          }
        >
          {t('upstreams.trend')}
        </Button>
      ),
    },
  ];

  const upstreamColumns = useColumnSettings<PricingUpstream>('pricing-upstreams', columns);

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : flagActive && totalCount > 0 ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('upstreams.emptyFiltered')} />
  ) : (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('upstreams.empty')} />
  );

  return (
    <Card
      size="small"
      title={t('upstreams.title')}
      extra={
        <Typography.Text type="secondary">
          {t('upstreams.count', { count: formatNumber(upstreams.length, locale) })}
        </Typography.Text>
      }
    >
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('upstreams.hint')}</Typography.Text>
        {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
        {upstreamColumns.control ? <Flex justify="end">{upstreamColumns.control}</Flex> : null}
        <Table<PricingUpstream>
          rowKey={(item) => `${item.model}|${item.siteId}|${item.accountId}|${item.tokenId}`}
          size="small"
          loading={loading}
          columns={upstreamColumns.columns}
          dataSource={upstreams}
          sticky
          scroll={{ x: 2150 }}
          locale={{ emptyText }}
          pagination={
            upstreams.length > 20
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
