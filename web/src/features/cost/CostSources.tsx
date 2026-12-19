import { RightOutlined } from '@ant-design/icons';
import { Button, Empty, Flex, Table, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { useTranslation } from 'react-i18next';
import type { ConsumptionReport, ConsumptionTotals, KeySourcesSite } from '@/api/types';
import { formatCoverage, formatNumber, formatUsd, DASH } from '@/lib/format';
import type { CostScope } from './cost-scope';

type SourceRow = { id: number; name: string; scope: CostScope; totals?: ConsumptionTotals };

export function CostScopePath({ scope, label, onPick }: {
  scope: CostScope;
  label: (kind: 'site' | 'account' | 'token', id: number) => string;
  onPick: (scope: CostScope) => void;
}) {
  const { t } = useTranslation('cost');
  const { siteId, accountId, tokenId } = scope;
  const path = [
    { name: t('sources.allSites'), scope: {} },
    ...(siteId === undefined ? [] : [{ name: label('site', siteId), scope: { siteId } }]),
    ...(accountId === undefined ? [] : [{ name: label('account', accountId), scope: { siteId, accountId } }]),
    ...(tokenId === undefined ? [] : [{ name: label('token', tokenId), scope }]),
  ];
  return (
    <Flex wrap align="center" gap={6} className="mh-dp-quickfilters" aria-label={t('sources.scope')}>
      <Typography.Text type="secondary">{t('sources.scope')}</Typography.Text>
      {path.map((step, index) => (
        <Flex key={index} align="center" gap={6}>
          {index > 0 && <RightOutlined aria-hidden />}
          <Button size="small" type={index === path.length - 1 ? 'default' : 'text'}
            aria-current={index === path.length - 1 ? 'location' : undefined} onClick={() => onPick(step.scope)}>
            {step.name}
          </Button>
        </Flex>
      ))}
    </Flex>
  );
}

// FR-UI-016: catalog gives the hierarchy, report groups give amounts. An entity
// with no report group stays navigable, without manufacturing zero money.
export default function CostSources({ scope, sites, report, loading, onPick, onRecords }: {
  scope: CostScope;
  sites: KeySourcesSite[];
  report?: ConsumptionReport;
  loading: boolean;
  onPick: (scope: CostScope) => void;
  onRecords: () => void;
}) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { siteId, accountId, tokenId } = scope;
  const kind = accountId !== undefined ? 'tokens' : siteId !== undefined ? 'accounts' : 'sites';
  const site = sites.find((item) => item.id === siteId);
  const account = site?.accounts.find((item) => item.id === accountId);
  const entities = kind === 'tokens' ? account?.tokens : kind === 'accounts' ? site?.accounts : sites;
  const rows = new Map<number, SourceRow>();
  const scopeFor = (id: number): CostScope => kind === 'tokens' ? { siteId, accountId, tokenId: id }
    : kind === 'accounts' ? { siteId, accountId: id } : { siteId: id };
  for (const group of report?.[kind] ?? []) {
    if (group.id > 0) rows.set(group.id, { id: group.id, name: group.name, scope: scopeFor(group.id), totals: group });
  }
  for (const entity of entities ?? []) {
    if (!rows.has(entity.id)) rows.set(entity.id, { ...entity, scope: scopeFor(entity.id) });
  }
  const columns: TableColumnsType<SourceRow> = [
    { title: t(`dims.${kind}`), key: 'source', render: (_, row) => (
      <Button type="link" onClick={() => onPick(row.scope)}>{row.name || `#${row.id}`} <RightOutlined /></Button>
    ) },
    { title: t('dims.combined'), key: 'combined', align: 'right', render: (_, row) => <strong>{formatUsd(row.totals?.combinedActualUsd, locale)}</strong> },
    { title: t('dims.actual'), key: 'business', align: 'right', render: (_, row) => formatUsd(row.totals?.actualUsd, locale) },
    { title: t('dims.probe'), key: 'probe', align: 'right', render: (_, row) => formatUsd(row.totals?.probe.actualUsd, locale) },
    { title: t('dims.coverage'), key: 'coverage', align: 'right', render: (_, row) => row.totals ? formatCoverage(row.totals, locale) : DASH },
    { title: t('sources.gaps'), key: 'gaps', align: 'right', render: (_, row) => row.totals ? `${formatNumber(row.totals.pending, locale)} / ${formatNumber(row.totals.unknown, locale)}` : DASH },
  ];
  return tokenId !== undefined ? (
    <Flex wrap align="center" justify="space-between" gap="middle" className="mh-dp-quickfilters">
      <Typography.Text type="secondary">{t('sources.keyScope')}</Typography.Text>
      <Button type="primary" onClick={onRecords}>{t('tab.records')} <RightOutlined /></Button>
    </Flex>
  ) : (
    <div className="mh-dp-table-scroll is-scrollable">
      <Table className="mh-dp-table" rowKey="id" columns={columns} dataSource={[...rows.values()]}
        loading={loading} pagination={false} scroll={{ x: 760 }} sticky
        locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('sources.empty')} /> }} />
    </div>
  );
}
