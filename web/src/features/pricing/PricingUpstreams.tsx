import { useTranslation } from 'react-i18next';
import { Button, Empty, Flex, Table, Tag, Tooltip } from 'antd';
import type { TableColumnsType } from 'antd';
import type { PricingClass, PricingConfigured, PricingUpstream } from '@/api/types';
import { DASH, formatNumber, formatRatioX, formatRateString, formatUsd } from '@/lib/format';
import { PRICE_FLAG_COLORS, labelOrRaw, upstreamLabel } from '../cost/report-labels';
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

function ClassPriceCell({ item }: { item: PricingClass }) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  if (item.current === null && item.baseline === null) {
    return <span className="mh-dp-secondary">{DASH}</span>;
  }
  return (
    <>
      <Tooltip title={t('upstreams.current', { price: formatUsd(item.current, locale) })}>
        <span className="mh-dp-numeric">{formatUsd(item.current, locale)}</span>
      </Tooltip>
      <span className="mh-dp-secondary">
        {t('upstreams.baseline', { price: formatUsd(item.baseline, locale) })}
        {item.direction && item.direction !== 'flat' ? ` · ${labelOrRaw(DIRECTION_KEYS, item.direction, 'pricing')}` : ''}
        {item.levels > 1 ? ` · ${t('upstreams.levelsNote', { count: formatNumber(item.levels, locale) })}` : ''}
      </span>
    </>
  );
}

// FR-BILL-026 / GAP-M2-07: the local configured price is a final (post-rate) price. It is
// converted back to pre-rate (final / rate) only when the current tier has a usable rate;
// conflicts, expiry and a missing rate are labelled instead of guessed.
function ConfiguredCell({ item }: { item: PricingConfigured | null }) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  if (!item) return <span className="mh-dp-secondary">{t('upstreams.configuredNone')}</span>;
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
  const dot = item.status === 'expired' ? 'is-warning' : 'is-success';
  return (
    <>
      <span className="mh-dp-status">
        <i className={`mh-dp-dot ${dot}`} />
        {item.status === 'expired' ? t('upstreams.configuredExpired') : t('upstreams.configuredOk')}
      </span>
      {hasBefore ? (
        <Tooltip title={finalText}>
          <span className="mh-dp-secondary">{beforeText}</span>
        </Tooltip>
      ) : (
        <span className="mh-dp-secondary">{t('upstreams.configuredMissingRate')}</span>
      )}
      {item.status !== 'expired' && hasRatio ? <span className="mh-dp-secondary">{ratioText}</span> : null}
    </>
  );
}

export function usePricingUpstreamsColumns(onOpenSeries: (focus: PricingSeriesFocus) => void) {
  const { t, i18n } = useTranslation(['pricing', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const columns: TableColumnsType<PricingUpstream> = [
    {
      title: t('upstreams.model'),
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
      title: t('upstreams.upstream'),
      key: 'upstream',
      width: 210,
      render: (_, item) => {
        const label = upstreamLabel({
          siteName: item.siteName,
          siteId: item.siteId,
          accountName: item.accountName,
          accountId: item.accountId,
          tokenName: item.tokenName,
          tokenId: item.tokenId,
        });
        return (
          <Tooltip title={label}>
            <span className="mh-dp-wrap">{label}</span>
          </Tooltip>
        );
      },
    },
    { title: t('upstreams.input'), key: 'input', width: 150, render: (_, item) => <ClassPriceCell item={item.input} /> },
    { title: t('upstreams.output'), key: 'output', width: 150, render: (_, item) => <ClassPriceCell item={item.output} /> },
    {
      title: t('upstreams.cacheRead'),
      key: 'cacheRead',
      width: 150,
      render: (_, item) => <ClassPriceCell item={item.cacheRead} />,
    },
    {
      title: t('upstreams.cacheCreation'),
      key: 'cacheCreation',
      width: 150,
      render: (_, item) => <ClassPriceCell item={item.cacheCreation} />,
    },
    {
      title: t('upstreams.rate'),
      key: 'rate',
      width: 170,
      render: (_, item) => (
        <>
          <span className="mh-dp-numeric">
            {formatRateString(item.rate.current, locale)}
            {item.rate.changed ? (
              <Tag color="purple" className="mh-dp-filter-tag">
                {t('upstreams.rateChanged')}
              </Tag>
            ) : null}
          </span>
          {item.rate.changed && (item.rate.min !== null || item.rate.max !== null) ? (
            <span className="mh-dp-secondary">
              {t('upstreams.rateRange', {
                min: formatRateString(item.rate.min, locale),
                max: formatRateString(item.rate.max, locale),
              })}
            </span>
          ) : null}
          <span className="mh-dp-secondary">
            {t('upstreams.effective', { price: formatUsd(item.input.currentEffective, locale) })}
          </span>
        </>
      ),
    },
    {
      title: t('upstreams.peers'),
      key: 'peers',
      width: 160,
      render: (_, item) =>
        item.peerInput === null && item.peerOutput === null ? (
          <span className="mh-dp-secondary">{t('upstreams.peerNone')}</span>
        ) : (
          <>
            <span className="mh-dp-numeric">{t('upstreams.peerInput', { price: formatUsd(item.peerInput, locale) })}</span>
            <span className="mh-dp-secondary">
              {t('upstreams.peerOutput', { price: formatUsd(item.peerOutput, locale) })}
            </span>
          </>
        ),
    },
    {
      title: t('upstreams.configured'),
      key: 'configured',
      width: 220,
      render: (_, item) => <ConfiguredCell item={item.configured} />,
    },
    {
      title: t('upstreams.rows'),
      dataIndex: 'rows',
      width: 120,
      align: 'right',
      render: (value: number, item) => (
        <>
          <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>
          <span className="mh-dp-secondary">
            {t('upstreams.rowsNote', {
              priced: formatNumber(item.priced, locale),
              unpriced: formatNumber(item.unpriced, locale),
            })}
          </span>
        </>
      ),
    },
    {
      title: t('upstreams.flags'),
      key: 'flags',
      width: 210,
      render: (_, item) =>
        item.flags.length === 0 ? (
          <span className="mh-dp-secondary">{DASH}</span>
        ) : (
          <Flex wrap gap={4}>
            {item.flags.map((flag) => (
              <Tag key={flag} className="mh-dp-filter-tag" color={PRICE_FLAG_COLORS[flag] ?? 'default'}>
                {labelOrRaw(FLAG_KEYS, flag, 'pricing')}
              </Tag>
            ))}
          </Flex>
        ),
    },
    {
      title: t('upstreams.action'),
      key: 'action',
      width: 70,
      render: (_, item) => (
        <Button
          type="link"
          size="small"
          onClick={(event) => {
            event.stopPropagation();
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
            });
          }}
        >
          {t('upstreams.trend')}
        </Button>
      ),
    },
  ];

  // FR-UX-013: more than eight columns, so visibility is configurable.
  return useColumnSettings<PricingUpstream>('pricing-upstreams', columns);
}

interface PricingUpstreamsProps {
  upstreams: PricingUpstream[];
  totalCount: number;
  flagActive: boolean;
  loading: boolean;
  error: unknown;
  columns: TableColumnsType<PricingUpstream>;
  bodyHeight: number;
  onOpenSeries: (focus: PricingSeriesFocus) => void;
}

// FR-BILL-021/023/026: one row per (model × upstream). All prices are pre-rate USD per
// million tokens; current = tier still in use at the window end, baseline = earliest tier.
export default function PricingUpstreams({
  upstreams,
  totalCount,
  flagActive,
  loading,
  error,
  columns,
  bodyHeight,
  onOpenSeries,
}: PricingUpstreamsProps) {
  const { t } = useTranslation(['pricing', 'common']);

  const emptyText = error ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : flagActive && totalCount > 0 ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('upstreams.emptyFiltered')} />
  ) : (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('upstreams.empty')} />
  );

  return (
    <Table<PricingUpstream>
      className="mh-dp-table"
      rowKey={(item) => `${item.model}|${item.siteId}|${item.accountId}|${item.tokenId}`}
      size="small"
      tableLayout="fixed"
      loading={loading}
      columns={columns}
      dataSource={upstreams}
      scroll={{ x: 1900, y: bodyHeight > 0 ? bodyHeight : undefined }}
      locale={{ emptyText }}
      rowClassName={() => 'mh-dp-row'}
      onRow={(item) => ({
        tabIndex: 0,
        role: 'button',
        'aria-label': item.model || DASH,
        onClick: () =>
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
          }),
        onKeyDown: (event) => {
          if (event.target !== event.currentTarget) return;
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            onOpenSeries({ model: item.model, siteId: item.siteId, accountId: item.accountId, tokenId: item.tokenId });
          }
        },
      })}
      pagination={false}
    />
  );
}
