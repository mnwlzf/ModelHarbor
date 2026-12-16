import { useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button, Flex, Input, Table, Typography } from 'antd';
import type { TableProps } from 'antd';
import { SearchOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import type { ProbeFlowMatrixRow } from '@/api/types';
import { formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { EmptyGuidance, ErrorNotice, LoadingBlock } from './RuntimeStateBlocks';
import { useFormatLocale } from './runtimeFormat';

// FR-UI-004 / FR-UI-019: matrix filters live in the URL; rows keep the backend sort order.
const MATRIX_PAGE_SIZE = 20;
const MATRIX_QUERY_PARAM = 'matrixQ';

interface ProbeMatrixProps {
  onOpenConfig: () => void;
}

export function ProbeMatrix({ onOpenConfig }: ProbeMatrixProps) {
  const { t } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const [searchParams, setSearchParams] = useSearchParams();
  const search = searchParams.get(MATRIX_QUERY_PARAM) ?? '';
  const trimmedSearch = search.trim();
  const [page, setPage] = useState(1);

  useEffect(() => {
    setPage(1);
  }, [trimmedSearch]);

  const query = useQuery({
    queryKey: ['probe-flow', 'matrix'],
    queryFn: api.probeFlowMatrix,
  });

  const rows = query.data?.rows ?? [];

  const filteredRows = useMemo(() => {
    if (!trimmedSearch) return rows;
    const needle = trimmedSearch.toLowerCase();
    return rows.filter(
      (row) =>
        row.model.toLowerCase().includes(needle) || row.protocol.toLowerCase().includes(needle),
    );
  }, [rows, trimmedSearch]);

  useEffect(() => {
    const maxPage = Math.max(1, Math.ceil(filteredRows.length / MATRIX_PAGE_SIZE));
    if (page > maxPage) setPage(maxPage);
  }, [filteredRows.length, page]);

  const updateSearch = (value: string) => {
    const nextValue = value.trim();
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        if (nextValue) next.set(MATRIX_QUERY_PARAM, nextValue);
        else next.delete(MATRIX_QUERY_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  if (query.isLoading) {
    return <LoadingBlock rows={5} />;
  }

  if (query.isError) {
    return (
      <ErrorNotice
        error={query.error}
        onRetry={() => {
          void query.refetch();
        }}
        retrying={query.isFetching}
      />
    );
  }

  const columns: TableProps<ProbeFlowMatrixRow>['columns'] = [
    {
      title: t('common:field.model'),
      dataIndex: 'model',
      key: 'model',
    },
    {
      title: t('common:field.protocol'),
      dataIndex: 'protocol',
      key: 'protocol',
      render: (value: string) => enumLabel('protocol', value),
    },
    {
      title: t('runtime:matrix.total'),
      dataIndex: 'total',
      key: 'total',
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: enumLabel('probe', 'passed'),
      dataIndex: 'passed',
      key: 'passed',
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: enumLabel('probe', 'failed'),
      dataIndex: 'failed',
      key: 'failed',
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: enumLabel('probe', 'retry'),
      dataIndex: 'retry',
      key: 'retry',
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: enumLabel('probe', 'pending'),
      dataIndex: 'pending',
      key: 'pending',
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <Flex vertical gap="small">
        <Input
          allowClear
          value={search}
          prefix={<SearchOutlined />}
          placeholder={t('runtime:matrix.searchPlaceholder')}
          aria-label={t('runtime:matrix.searchLabel')}
          onChange={(event) => updateSearch(event.target.value)}
        />
        {rows.length > 0 ? (
          <Typography.Text type="secondary">
            {t('common:table.total', { total: formatNumber(filteredRows.length, locale) })}
          </Typography.Text>
        ) : null}
      </Flex>

      {rows.length === 0 ? (
        <EmptyGuidance
          title={t('runtime:matrix.emptyTitle')}
          description={t('runtime:matrix.emptyDescription')}
          action={<Button onClick={onOpenConfig}>{t('runtime:matrix.openConfig')}</Button>}
        />
      ) : filteredRows.length === 0 ? (
        <EmptyGuidance
          title={t('runtime:matrix.noMatchTitle')}
          description={t('runtime:matrix.noMatchDescription')}
          action={
            <Button onClick={() => updateSearch('')}>{t('common:action.clearFilters')}</Button>
          }
        />
      ) : (
        <Table<ProbeFlowMatrixRow>
          rowKey={(row) => `${row.model}::${row.protocol}`}
          columns={columns}
          dataSource={filteredRows}
          loading={query.isFetching}
          sticky
          scroll={{ x: 'max-content' }}
          pagination={{
            current: page,
            pageSize: MATRIX_PAGE_SIZE,
            showSizeChanger: false,
            hideOnSinglePage: true,
            onChange: setPage,
          }}
        />
      )}
    </Flex>
  );
}
