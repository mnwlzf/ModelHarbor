import { useTranslation } from 'react-i18next';
import { Card, Descriptions, Empty, Flex, Table, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import type { ConsumptionTotals } from '@/api/types';
import {
  DASH,
  decimalSharePercent,
  formatMicro,
  formatNumber,
  formatUsd,
} from '@/lib/format';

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
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('mix.cost'),
      dataIndex: 'cost',
      width: 160,
      align: 'right',
      render: (value: string | null) => formatUsd(value, locale),
    },
    {
      title: t('mix.share'),
      key: 'share',
      width: 160,
      align: 'right',
      render: (_, row) =>
        allPartsKnown && totals ? decimalSharePercent(row.cost, totals.listedUsd, locale, 1) : DASH,
    },
  ];

  if (!totals) {
    return (
      <Card size="small" title={t('mix.title')}>
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('mix.empty')} />
      </Card>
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

  return (
    <Card size="small" title={t('mix.title')} loading={loading}>
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('mix.hint')}</Typography.Text>
        {noData ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('mix.empty')} />
        ) : (
          <>
            <Table<SegmentRow>
              rowKey="key"
              size="small"
              columns={columns}
              dataSource={segments}
              pagination={false}
              sticky
              summary={() => (
                <Table.Summary fixed="bottom">
                  <Table.Summary.Row>
                    <Table.Summary.Cell index={0}>
                      <Typography.Text strong>{t('mix.totalRow')}</Typography.Text>
                    </Table.Summary.Cell>
                    <Table.Summary.Cell index={1} align="right">
                      {formatNumber(totalTokens, locale)}
                    </Table.Summary.Cell>
                    <Table.Summary.Cell index={2} align="right">
                      {formatUsd(totals.listedUsd, locale)}
                    </Table.Summary.Cell>
                    <Table.Summary.Cell index={3} align="right">
                      {allPartsKnown ? decimalSharePercent(totals.listedUsd, totals.listedUsd, locale, 1) : DASH}
                    </Table.Summary.Cell>
                  </Table.Summary.Row>
                </Table.Summary>
              )}
            />
            <Typography.Text type="secondary">{t('mix.shareUnknown')}</Typography.Text>
            <Typography.Text type="secondary">{t('mix.probeNote')}</Typography.Text>
            <Descriptions
              size="small"
              bordered
              column={{ xs: 1, sm: 2, md: 3 }}
              items={[
                {
                  key: 'businessActual',
                  label: t('mix.businessActual'),
                  children: formatUsd(totals.actualUsd, locale),
                },
                {
                  key: 'businessListed',
                  label: t('mix.businessListed'),
                  children: formatUsd(totals.listedUsd, locale),
                },
                {
                  key: 'probeActual',
                  label: t('mix.probeActual'),
                  children: formatUsd(totals.probe.actualUsd, locale),
                },
                {
                  key: 'probeListed',
                  label: t('mix.probeListed'),
                  children: formatUsd(totals.probe.listedUsd, locale),
                },
                {
                  key: 'combinedActual',
                  label: t('mix.combinedActual'),
                  children: formatUsd(totals.combinedActualUsd, locale),
                },
                {
                  key: 'combinedListed',
                  label: t('mix.combinedListed'),
                  children: formatUsd(totals.combinedListedUsd, locale),
                },
                {
                  key: 'quotaUnits',
                  label: t('mix.quotaUnits'),
                  children: formatMicro(totals.quotaUnits, locale),
                },
                {
                  key: 'quotaDerived',
                  label: t('mix.quotaDerived'),
                  children: formatNumber(totals.quotaDerived, locale),
                },
                {
                  key: 'notApplicable',
                  label: t('mix.notApplicable'),
                  children: formatNumber(totals.notApplicable, locale),
                },
              ]}
            />
            <Typography.Text type="secondary">{t('mix.quotaHint')}</Typography.Text>
          </>
        )}
      </Flex>
    </Card>
  );
}
