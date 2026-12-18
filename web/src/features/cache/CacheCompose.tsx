import { useTranslation } from 'react-i18next';
import { Alert, Empty, Flex, Progress, Table, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { CacheStats } from '@/api/types';
import { DASH, formatNumber, formatPercentFloor, formatUsd } from '@/lib/format';
import { cacheComposition } from './cache-calc';

interface CacheComposeProps {
  totals: CacheStats | undefined;
}

interface DirectionRow {
  key: 'miss' | 'read' | 'write' | 'output';
  label: string;
  tokens: number;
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
export default function CacheCompose({ totals }: CacheComposeProps) {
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
    return formatPercentFloor(value, prompt, locale);
  };

  const rows: DirectionRow[] = totals
    ? [
        {
          key: 'miss',
          label: t('compose.miss'),
          tokens: totals.input,
          cost: totals.inputCostUsd,
          share: prompt > 0 ? formatPercentFloor(totals.input, prompt, locale) : DASH,
          inPrompt: true,
        },
        {
          key: 'read',
          label: t('compose.hit'),
          tokens: totals.cacheRead,
          cost: totals.cacheReadCostUsd,
          share: prompt > 0 ? formatPercentFloor(totals.cacheRead, prompt, locale) : DASH,
          inPrompt: true,
        },
        {
          key: 'write',
          label: t('compose.write'),
          tokens: totals.cacheCreation,
          cost: totals.cacheCreationCostUsd,
          share: prompt > 0 ? formatPercentFloor(totals.cacheCreation, prompt, locale) : DASH,
          inPrompt: true,
        },
        {
          key: 'output',
          label: t('compose.output'),
          tokens: totals.output,
          cost: totals.outputCostUsd,
          share: DASH,
          inPrompt: false,
        },
      ]
    : [];

  const columns: TableColumnsType<DirectionRow> = [
    { title: t('compose.direction'), dataIndex: 'label', width: 170 },
    {
      title: t('compose.tokens'),
      dataIndex: 'tokens',
      width: 150,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('compose.cost'),
      dataIndex: 'cost',
      width: 150,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('compose.share'),
      key: 'share',
      width: 190,
      align: 'right',
      render: (_, row) =>
        row.inPrompt ? (
          row.share
        ) : (
          <Typography.Text type="secondary">{t('compose.notInDenominator')}</Typography.Text>
        ),
    },
  ];

  if (!totals) {
    return (
      <section className="mh-dp-card">
        <p className="mh-dp-section-title">{t('compose.title')}</p>
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('compose.empty')} />
      </section>
    );
  }

  return (
    <section className="mh-dp-card">
      <p className="mh-dp-section-title">{t('compose.title')}</p>
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('compose.hint')}</Typography.Text>
        {settled === 0 ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('compose.empty')} />
        ) : (
          <>
            {hasPrompt ? (
              <Flex vertical gap="small">
                <Flex justify="space-between" wrap gap="small">
                  <Typography.Text strong>
                    {t('compose.promptTotal', { tokens: formatNumber(totals.prompt, locale) })}
                  </Typography.Text>
                  <Typography.Text type="secondary">{t('compose.barHint')}</Typography.Text>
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
                      <Progress
                        percent={barValue(item.key)}
                        size="small"
                        showInfo={false}
                        strokeColor={item.color}
                        aria-label={t(item.labelKey)}
                      />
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
              scroll={{ x: 700 }}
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
            <Typography.Text type="secondary">
              {totals.cacheCreation > 0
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
