import { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button, Card, Flex, Input, Progress, Select, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { ArrowRightOutlined, SearchOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import type { ProbeFlowMatrixRow } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { EmptyGuidance, ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { useFormatLocale, useTableBodyHeight } from './runtimeFormat';
import { investigationLink } from './workbench';

const STATUSES = ['passed', 'pending', 'retry', 'failed'] as const;
const TONES = { passed: 'success', pending: 'default', retry: 'warning', failed: 'error' } as const;

// FR-UI-019: aggregate evidence is distinct from the recent event window.
export function ProbeMatrix({ onOpenConfig }: { onOpenConfig: () => void }) {
  const { t } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const { timeZone } = useRuntime();
  const [params, setParams] = useSearchParams();
  const text = params.get('matrixQ') ?? '';
  const protocol = params.get('matrixProtocol') ?? '';
  const attention = params.get('matrixAttention') === '1';
  const [paging, setPaging] = useState({ filter: '', page: 1, size: 20 });
  const filter = JSON.stringify([text, protocol, attention]);
  const { ref, height } = useTableBodyHeight();
  const query = useQuery({ queryKey: ['probe-flow', 'matrix'], queryFn: api.probeFlowMatrix });
  const rows = query.data?.rows;
  const protocols = useMemo(() => [...new Set(rows?.map((row) => row.protocol))], [rows]);
  const visible = useMemo(() => {
    const needle = text.trim().toLowerCase();
    return (rows ?? []).filter((row) => (!needle || `${row.model} ${row.protocol} ${enumLabel('protocol', row.protocol)}`.toLowerCase().includes(needle)) &&
      (!protocol || row.protocol === protocol) && (!attention || row.failed > 0 || row.retry > 0));
  }, [rows, text, protocol, attention, locale]);
  const setFilters = (changes: Record<string, string>) => setParams((previous) => {
    const next = new URLSearchParams(previous);
    next.set('view', 'matrix');
    for (const [key, value] of Object.entries(changes)) {
      if (value) next.set(key, value);
      else next.delete(key);
    }
    return next;
  }, { replace: true });
  const clear = () => setFilters({ matrixQ: '', matrixProtocol: '', matrixAttention: '' });
  const columns: TableProps<ProbeFlowMatrixRow>['columns'] = [
    { key: 'model', title: t('common:field.model'), dataIndex: 'model', render: (value: string) => <Typography.Text strong className="mh-dp-wrap">{value}</Typography.Text> },
    { key: 'protocol', title: t('common:field.protocol'), width: 130, render: (_, row) => <Tag>{enumLabel('protocol', row.protocol)}</Tag> },
    { key: 'coverage', title: t('runtime:workbench.coverage'), width: 180, render: (_, row) => row.total > 0 ? (
      <Flex vertical>
        <Typography.Text className="mh-dp-numeric">{t('runtime:workbench.coverageValue', { passed: formatNumber(row.passed, locale), total: formatNumber(row.total, locale) })}</Typography.Text>
        <Progress percent={Math.floor(row.passed * 100 / row.total)} size="small" showInfo={false} />
      </Flex>
    ) : DASH },
    { key: 'distribution', title: t('runtime:workbench.distribution'), width: 320, render: (_, row) => <Flex wrap gap={4}>
      {STATUSES.map((status) => <Tag key={status} color={row[status] > 0 ? TONES[status] : undefined}>{enumLabel('probe', status)} {formatNumber(row[status], locale)}</Tag>)}
    </Flex> },
    { key: 'investigate', width: 128, fixed: 'right', render: (_, row) => <Button type="link" icon={<ArrowRightOutlined />} onClick={() => setParams((previous) => investigationLink(previous, row))}>{t('runtime:workbench.investigate')}</Button> },
  ];

  return <section className="mh-dp-panel">
    <Card size="small" variant="borderless" title={t('runtime:tab.matrix')} extra={query.data && <Typography.Text type="secondary">{t('runtime:overview.generatedAt', { at: formatDateTime(query.data.generatedAt, locale, timeZone) })}</Typography.Text>}>
      <Flex gap="small" wrap align="center">
        <Input className="w-64" allowClear prefix={<SearchOutlined />} value={text} aria-label={t('runtime:matrix.searchLabel')} placeholder={t('runtime:matrix.searchPlaceholder')} onChange={(event) => setFilters({ matrixQ: event.target.value })} />
        <Select className="w-40" allowClear aria-label={t('common:field.protocol')} placeholder={t('runtime:workbench.allProtocols')} value={protocol || undefined} options={protocols.map((value) => ({ value, label: enumLabel('protocol', value) }))} onChange={(value) => setFilters({ matrixProtocol: value ?? '' })} />
        <Tooltip title={t('runtime:matrix.attentionHint')}><Button type={attention ? 'primary' : 'default'} aria-pressed={attention} onClick={() => setFilters({ matrixAttention: attention ? '' : '1' })}>{t('runtime:matrix.attention')}</Button></Tooltip>
        {text || protocol || attention ? <Button type="link" onClick={clear}>{t('common:action.clearFilters')}</Button> : null}
      </Flex>
    </Card>
    {query.isError && <ErrorNotice error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />}
    <div className="mh-dp-table-scroll" ref={ref}>
      {query.isLoading ? <LoadingBlock rows={5} /> : rows && visible.length === 0 ? <EmptyGuidance
        title={rows.length ? t('runtime:matrix.noMatchTitle') : t('runtime:matrix.emptyTitle')}
        description={rows.length ? t('runtime:matrix.noMatchDescription') : t('runtime:matrix.emptyDescription')}
        action={<Button onClick={rows.length ? clear : onOpenConfig}>{rows.length ? t('common:action.clearFilters') : t('runtime:matrix.openConfig')}</Button>}
      /> : rows ? <Table className="mh-dp-table" size="small" rowKey={(row) => JSON.stringify([row.model, row.protocol])}
        columns={columns} dataSource={visible} loading={query.isFetching} scroll={{ x: 960, y: height > 0 ? Math.max(80, height - 48) : undefined }}
        pagination={{ current: paging.filter === filter ? Math.min(paging.page, Math.ceil(visible.length / paging.size)) : 1, pageSize: paging.size, showSizeChanger: true, onChange: (page, size) => setPaging({ filter, page, size }), showTotal: (total) => t('common:table.total', { total: formatNumber(total, locale) }) }}
      /> : null}
    </div>
  </section>;
}
