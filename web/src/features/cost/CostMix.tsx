import { useTranslation } from 'react-i18next';
import { Empty, Flex, Table } from 'antd';
import type { TableColumnsType } from 'antd';
import type { ConsumptionTotals } from '@/api/types';
import { DASH, decimalSharePercent, formatMicro, formatNumber, formatUsd } from '@/lib/format';

interface CostMixProps {
  totals: ConsumptionTotals | undefined;
  loading: boolean;
}

interface SegmentRow {
  key: 'input' | 'output' | 'cacheRead' | 'cacheCreation';
  label: string;
  tokens: number;
  cost: string | null;
}

// FR-BILL-013 / FR-BILL-016: the four cost segments only cover business rows (probe spend
// is folded into combined totals, never into the segment split). A missing segment stays
// "—"; shares are only shown when all four segments and the listed total are known.
// FR-UX-019: the breakdown is a compact card, not a conclusion-card stack.
export default function CostMix({ totals, loading }: CostMixProps) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const segments: SegmentRow[] = totals
    ? [
        { key: 'input', label: t('mix.input'), tokens: totals.input, cost: totals.inputCostUsd },
        { key: 'output', label: t('mix.output'), tokens: totals.output, cost: totals.outputCostUsd },
        { key: 'cacheRead', label: t('mix.cacheRead'), tokens: totals.cacheRead, cost: totals.cacheReadCostUsd },
        {
          key: 'cacheCreation',
          label: t('mix.cacheCreation'),
          tokens: totals.cacheCreation,
          cost: totals.cacheCreationCostUsd,
        },
      ]
    : [];

  const allPartsKnown =
    Boolean(totals) &&
    totals !== undefined &&
    totals.inputCostUsd !== null &&
    totals.outputCostUsd !== null &&
    totals.cacheReadCostUsd !== null &&
    totals.cacheCreationCostUsd !== null &&
    totals.listedUsd !== null;

  const columns: TableColumnsType<SegmentRow> = [
    { title: t('mix.segment'), dataIndex: 'label', width: 140 },
    {
      title: t('mix.tokens'),
      dataIndex: 'tokens',
      width: 150,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('mix.cost'),
      dataIndex: 'cost',
      width: 160,
      align: 'right',
      render: (value: string | null) => <span className="mh-dp-numeric">{formatUsd(value, locale)}</span>,
    },
    {
      title: t('mix.share'),
      key: 'share',
      width: 160,
      align: 'right',
      render: (_, row) => (
        <span className="mh-dp-numeric">
          {allPartsKnown && totals ? decimalSharePercent(row.cost, totals.listedUsd, locale, 1) : DASH}
        </span>
      ),
    },
  ];

  if (!totals) {
    return (
      <section className="mh-dp-card">
        <h3 className="mh-dp-section-title">{t('mix.title')}</h3>
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('mix.empty')} />
      </section>
    );
  }

  const noData =
    totals.requests === 0 &&
    totals.matched === 0 &&
    totals.pending === 0 &&
    totals.unknown === 0 &&
    totals.notApplicable === 0 &&
    totals.probe.calls === 0;

  const totalTokens = totals.input + totals.output + totals.cacheRead + totals.cacheCreation;

  const metrics = [
    { key: 'businessActual', label: t('mix.businessActual'), value: formatUsd(totals.actualUsd, locale) },
    { key: 'businessListed', label: t('mix.businessListed'), value: formatUsd(totals.listedUsd, locale) },
    { key: 'probeActual', label: t('mix.probeActual'), value: formatUsd(totals.probe.actualUsd, locale) },
    { key: 'probeListed', label: t('mix.probeListed'), value: formatUsd(totals.probe.listedUsd, locale) },
    {
      key: 'combinedActual',
      label: t('mix.combinedActual'),
      value: formatUsd(totals.combinedActualUsd, locale),
    },
    {
      key: 'combinedListed',
      label: t('mix.combinedListed'),
      value: formatUsd(totals.combinedListedUsd, locale),
    },
    { key: 'quotaUnits', label: t('mix.quotaUnits'), value: formatMicro(totals.quotaUnits, locale) },
    { key: 'quotaDerived', label: t('mix.quotaDerived'), value: formatNumber(totals.quotaDerived, locale) },
    { key: 'notApplicable', label: t('mix.notApplicable'), value: formatNumber(totals.notApplicable, locale) },
  ];

  return (
    <section className="mh-dp-card">
      <Flex vertical gap="middle">
        <h3 className="mh-dp-section-title">{t('mix.title')}</h3>
        <span className="mh-dp-secondary">{t('mix.hint')}</span>
        {noData ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('mix.empty')} />
        ) : (
          <>
            <Table<SegmentRow>
              className="mh-dp-table"
              rowKey="key"
              size="small"
              tableLayout="fixed"
              loading={loading}
              columns={columns}
              dataSource={segments}
              pagination={false}
              summary={() => (
                <Table.Summary fixed="bottom">
                  <Table.Summary.Row>
                    <Table.Summary.Cell index={0}>{t('mix.totalRow')}</Table.Summary.Cell>
                    <Table.Summary.Cell index={1} align="right">
                      <span className="mh-dp-numeric">{formatNumber(totalTokens, locale)}</span>
                    </Table.Summary.Cell>
                    <Table.Summary.Cell index={2} align="right">
                      <span className="mh-dp-numeric">{formatUsd(totals.listedUsd, locale)}</span>
                    </Table.Summary.Cell>
                    <Table.Summary.Cell index={3} align="right">
                      <span className="mh-dp-numeric">
                        {allPartsKnown ? decimalSharePercent(totals.listedUsd, totals.listedUsd, locale, 1) : DASH}
                      </span>
                    </Table.Summary.Cell>
                  </Table.Summary.Row>
                </Table.Summary>
              )}
            />
            <span className="mh-dp-secondary">{t('mix.shareUnknown')}</span>
            <span className="mh-dp-secondary">{t('mix.probeNote')}</span>
            <div className="mh-dp-detail-summary">
              {metrics.map((metric) => (
                <div key={metric.key} className="mh-dp-detail-metric">
                  <span className="mh-dp-detail-label">{metric.label}</span>
                  <span className="mh-dp-detail-value">{metric.value}</span>
                </div>
              ))}
            </div>
            <span className="mh-dp-secondary">{t('mix.quotaHint')}</span>
          </>
        )}
      </Flex>
    </section>
  );
}
