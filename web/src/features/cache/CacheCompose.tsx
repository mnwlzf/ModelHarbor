import { useTranslation } from 'react-i18next';
import { Alert, Descriptions, Empty, Flex, Progress, Skeleton, Table, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { CacheStats } from '@/api/types';
import { DASH, formatCacheHitRate, formatCoverage, formatNumber, formatPercentFloor, formatUsd } from '@/lib/format';
import { cacheComposition, cacheSavingsParts, reportedPromptValue } from './cache-calc';

interface CacheComposeProps {
  totals: CacheStats | undefined;
  loading?: boolean;
  expanded?: boolean;
}

interface DirectionRow {
  key: 'miss' | 'read' | 'write' | 'output';
  label: string;
  tokens: number | null;
  cost: string | null;
  share: string;
  inPrompt: boolean;
}

const BAR_KEYS: Array<{ key: 'miss' | 'read' | 'write'; color: string; labelKey: string }> = [
  { key: 'read', color: 'var(--mh-chart-1)', labelKey: 'compose.hit' },
  { key: 'write', color: 'var(--mh-chart-2)', labelKey: 'compose.write' },
  { key: 'miss', color: 'var(--mh-chart-3)', labelKey: 'compose.miss' },
];

// FR-BILL-029/030: direction composition. The prompt side is input + cacheRead +
// cacheCreation (output never enters the denominator). Bars are only drawn when the
// denominator is known; a zero denominator is "—", not 0%.
export default function CacheCompose({ totals, loading, expanded }: CacheComposeProps) {
  const { t, i18n } = useTranslation(['cache', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const settled = totals ? totals.matched + totals.unpriced : 0;
  const prompt = totals?.prompt ?? 0;
  const composition = totals
    ? cacheComposition({
        input: totals.input,
        cacheRead: totals.cacheRead,
        cacheCreation: totals.cacheCreation,
        prompt: totals.prompt,
      })
    : null;
  const hasPrompt = Boolean(composition?.hasPrompt);

  const barValue = (key: 'miss' | 'read' | 'write'): number =>
    (key === 'miss'
      ? composition?.missPercent
      : key === 'read'
        ? composition?.readPercent
        : composition?.writePercent) ?? 0;
  const barShare = (key: 'miss' | 'read' | 'write'): string => {
    if (!totals || prompt <= 0) return DASH;
    const value = key === 'miss' ? totals.input : key === 'read' ? totals.cacheRead : totals.cacheCreation;
    const reported = reportedPromptValue(totals, value);
    return reported === null ? DASH : formatPercentFloor(reported, prompt, locale);
  };

  const rows: DirectionRow[] = totals
    ? [
        {
          key: 'miss',
          label: t('compose.miss'),
          tokens: reportedPromptValue(totals, totals.input),
          cost: totals.inputCostUsd,
          share: barShare('miss'),
          inPrompt: true,
        },
        {
          key: 'read',
          label: t('compose.hit'),
          tokens: reportedPromptValue(totals, totals.cacheRead),
          cost: totals.cacheReadCostUsd,
          share: barShare('read'),
          inPrompt: true,
        },
        {
          key: 'write',
          label: t('compose.write'),
          tokens: reportedPromptValue(totals, totals.cacheCreation),
          cost: totals.cacheCreationCostUsd,
          share: barShare('write'),
          inPrompt: true,
        },
        {
          key: 'output',
          label: t('compose.output'),
          tokens: settled > 0 ? totals.output : null,
          cost: totals.outputCostUsd,
          share: DASH,
          inPrompt: false,
        },
      ]
    : [];

  const columns: TableColumnsType<DirectionRow> = [
    { title: t('compose.direction'), dataIndex: 'label' },
    {
      title: t('compose.tokens'),
      dataIndex: 'tokens',
      width: 110,
      align: 'right',
      render: (value: number | null) => formatNumber(value, locale),
    },
    {
      title: t('compose.cost'),
      dataIndex: 'cost',
      width: 125,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('compose.share'),
      key: 'share',
      width: 120,
      align: 'right',
      render: (_, row) =>
        row.inPrompt ? (
          row.share
        ) : (
          <Typography.Text type="secondary">{t('compose.notInDenominator')}</Typography.Text>
        ),
    },
  ];

  if (loading) return <div className="mh-cache-compose"><Skeleton active /></div>;
  if (!totals) {
    return (
      <section className="mh-dp-card">
        <p className="mh-dp-section-title">{t('compose.title')}</p>
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('compose.empty')} />
      </section>
    );
  }

  const savings = cacheSavingsParts(totals);

  return (
    <section className="mh-cache-compose">
      {expanded ? <Descriptions size="small" bordered title={t('detail.coverage')} column={{ xs: 1, sm: 2, md: 2, lg: 2, xl: 2, xxl: 2 }} items={[
        { key: 'hitRate', label: t('card.hitRate'), children: formatCacheHitRate(totals, locale) },
        { key: 'coverage', label: t('card.coverage'), children: formatCoverage(totals, locale) },
        { key: 'matched', label: t('detail.matched'), children: formatNumber(totals.matched, locale) },
        { key: 'unpriced', label: t('dims.unpriced'), children: formatNumber(totals.unpriced, locale) },
        { key: 'pending', label: t('dims.pending'), children: formatNumber(totals.pending, locale) },
        { key: 'unknown', label: t('dims.unknown'), children: formatNumber(totals.unknown, locale) },
        { key: 'notApplicable', label: t('detail.notApplicable'), children: formatNumber(totals.notApplicable, locale) },
        { key: 'unreported', label: t('detail.unreported'), children: formatNumber(totals.unreported, locale) },
        { key: 'savingsRows', label: t('detail.savingsRows'), children: formatNumber(savings.savingsRows, locale) },
        { key: 'excluded', label: t('detail.excluded'), children: formatNumber(savings.unincluded, locale) },
      ]} /> : null}
      <p className="mh-dp-section-title">{t('compose.title')}</p>
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('compose.hint')}</Typography.Text>
        {settled === 0 && !expanded ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('compose.empty')} />
        ) : (
          <>
            {hasPrompt ? (
              <Flex vertical gap="small">
                <Flex justify="space-between" wrap gap="small">
                  <Typography.Text strong>
                    {t('compose.promptTotal', { tokens: formatNumber(totals.prompt, locale) })}
                  </Typography.Text>
                  {totals.unreported > 0 ? <Typography.Text type="secondary">{t('card.unreported', { count: formatNumber(totals.unreported, locale) })}</Typography.Text> : null}
                </Flex>
                {BAR_KEYS.map((item) => {
                  const shareText = barShare(item.key);
                  return (
                    <Flex key={item.key} vertical gap={2}>
                      <Flex justify="space-between" wrap gap="small">
                        <Typography.Text>{t(item.labelKey)}</Typography.Text>
                        <Typography.Text type="secondary">
                          {t('compose.shareOfPrompt', { percent: shareText })}
                        </Typography.Text>
                      </Flex>
                      {shareText !== DASH ? <Progress
                        percent={barValue(item.key)}
                        size="small"
                        showInfo={false}
                        strokeColor={item.color}
                        aria-label={t(item.labelKey)}
                      /> : null}
                    </Flex>
                  );
                })}
              </Flex>
            ) : (
              <Alert type="info" showIcon message={t('compose.empty')} />
            )}
            <Table<DirectionRow>
              className="mh-dp-table"
              rowKey="key"
              size="small"
              tableLayout="fixed"
              columns={columns}
              dataSource={rows}
              pagination={false}
              scroll={{ x: 500 }}
            />
            {/* FR-UX-019: the saved/premium/net trio reads as one detail metric band. */}
            <div className="mh-dp-detail-summary">
              <div className="mh-dp-detail-metric">
                <span className="mh-dp-detail-label">{t('compose.gross')}</span>
                <span className="mh-dp-detail-value">{formatUsd(totals.grossSavedUsd, locale)}</span>
              </div>
              <div className="mh-dp-detail-metric">
                <span className="mh-dp-detail-label">{t('compose.premium')}</span>
                <span className="mh-dp-detail-value">{formatUsd(totals.writePremiumUsd, locale)}</span>
              </div>
              <div className="mh-dp-detail-metric">
                <span className="mh-dp-detail-label">{t('compose.net')}</span>
                <span className="mh-dp-detail-value">{formatUsd(totals.netSavedUsd, locale)}</span>
              </div>
            </div>
            <Descriptions size="small" bordered column={1} items={[
              { key: 'prompt', label: t('card.prompt'), children: formatNumber(reportedPromptValue(totals, totals.prompt), locale) },
              { key: 'listed', label: t('detail.listed'), children: formatUsd(totals.listedCostUsd, locale) },
              { key: 'cache', label: t('dims.cacheCost'), children: formatUsd(totals.cacheCostUsd, locale) },
            ]} />
            <Typography.Text type="secondary">
              {totals.cacheCreation > 0 && reportedPromptValue(totals, totals.cacheRead) !== null
                ? t('compose.readWriteValue', {
                    value: formatNumber(totals.cacheRead / totals.cacheCreation, locale, 2),
                  })
                : t('compose.readWriteUnknown')}
            </Typography.Text>
            <Typography.Text type="secondary">{t('compose.costNote')}</Typography.Text>
          </>
        )}
      </Flex>
    </section>
  );
}
