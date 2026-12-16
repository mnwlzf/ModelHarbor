import { useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Button,
  Col,
  Descriptions,
  Flex,
  InputNumber,
  Modal,
  Row,
  Select,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { api } from '@/api/endpoints';
import type { ProbeTimelineItem } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { businessColor, enumLabel, probeBusinessState } from '@/lib/status';
import {
  EmptyGuidance,
  ErrorCodeValue,
  ErrorNotice,
  LoadingBlock,
} from './RuntimeStateBlocks';
import { parsePositiveInt, useFormatLocale } from './runtimeFormat';
import { timelineProtocolPair } from './probe-display';
import type { TokenOption } from './types';

// FR-UI-019 / FR-POOL-034: timeline merges probe events and decisions; filters stay in the URL.
const TIMELINE_PAGE_SIZE = 20;
const DEFAULT_TIMELINE_LIMIT = 50;

interface ProbeTimelineProps {
  tokens: TokenOption[];
  tokensLoading: boolean;
  tokensError: unknown;
  onRetryTokens: () => void;
  onOpenConfig: () => void;
}

function parseTimelineLimit(raw: string | null): { value: number; invalid: boolean } {
  if (raw === null || raw === '') return { value: DEFAULT_TIMELINE_LIMIT, invalid: false };
  if (!/^\d+$/.test(raw)) return { value: DEFAULT_TIMELINE_LIMIT, invalid: true };
  const value = Number(raw);
  if (!Number.isSafeInteger(value) || value < 1 || value > 200) {
    return { value: DEFAULT_TIMELINE_LIMIT, invalid: true };
  }
  return { value, invalid: false };
}

export function ProbeTimeline({
  tokens,
  tokensLoading,
  tokensError,
  onRetryTokens,
  onOpenConfig,
}: ProbeTimelineProps) {
  const { t } = useTranslation(['runtime', 'common']);
  const locale = useFormatLocale();
  const { timeZone } = useRuntime();
  const [searchParams, setSearchParams] = useSearchParams();
  const rawTokenId = searchParams.get('tokenId');
  const tokenId = parsePositiveInt(rawTokenId);
  // The backend treats tokenId=0 as "no filter"; keep that URL form without warning.
  const tokenIdInvalid =
    rawTokenId !== null && rawTokenId !== '' && rawTokenId !== '0' && tokenId === null;
  const parsedLimit = parseTimelineLimit(searchParams.get('limit'));
  const limit = parsedLimit.value;
  const [page, setPage] = useState(1);
  const [limitDraft, setLimitDraft] = useState<number | null>(limit);
  const [selected, setSelected] = useState<ProbeTimelineItem | null>(null);

  useEffect(() => {
    setLimitDraft(limit);
  }, [limit]);

  useEffect(() => {
    setPage(1);
  }, [tokenId, limit]);

  const updateParams = (mutate: (next: URLSearchParams) => void) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        mutate(next);
        return next;
      },
      { replace: true },
    );
  };

  const setTokenFilter = (value: number | null) => {
    updateParams((next) => {
      if (value === null) next.delete('tokenId');
      else next.set('tokenId', String(value));
    });
  };

  const setLimitFilter = (value: number | null) => {
    updateParams((next) => {
      if (value === null) next.delete('limit');
      else next.set('limit', String(value));
    });
  };

  const clearFilters = () => {
    updateParams((next) => {
      next.delete('tokenId');
      next.delete('limit');
    });
  };

  const handleLimitChange = (value: number | null) => {
    setLimitDraft(value);
    if (value !== null && Number.isInteger(value) && value >= 1 && value <= 200) {
      setLimitFilter(value);
    }
  };

  const handleLimitBlur = () => {
    if (limitDraft === null) {
      setLimitFilter(null);
      setLimitDraft(DEFAULT_TIMELINE_LIMIT);
      return;
    }
    if (!Number.isInteger(limitDraft) || limitDraft < 1 || limitDraft > 200) {
      setLimitDraft(limit);
    }
  };

  const query = useQuery({
    queryKey: ['probe-flow', 'timeline', tokenId ?? 0, limit],
    queryFn: () => api.probeFlowTimeline({ limit, tokenId: tokenId ?? undefined }),
  });

  const tokenById = useMemo(
    () => new Map(tokens.map((token) => [token.value, token])),
    [tokens],
  );

  const tokenLabel = (id: number, includeId: boolean) => {
    const token = tokenById.get(id);
    if (!token) return t('runtime:timeline.unknownToken', { id });
    if (!includeId) return token.name;
    return t('runtime:timeline.tokenWithId', { name: token.name, id });
  };

  const items = useMemo(() => {
    const data = query.data;
    if (!data) return [];
    if (data.decisionsAvailable) return data.items;
    return data.items.filter((item) => item.type !== 'decision');
  }, [query.data]);

  const data = query.data;
  const hasDecisionRows = items.some((item) => item.type === 'decision');

  // FR-POOL-024: conversion probe events carry clientProtocol and show "client → upstream";
  // native events leave it empty and keep the single protocol label.
  const protocolText = (clientProtocol?: string, upstreamProtocol?: string): string => {
    const pair = timelineProtocolPair({ clientProtocol, protocol: upstreamProtocol });
    if (pair) {
      return t('runtime:timeline.protocolChain', {
        client: enumLabel('protocol', pair.client),
        upstream: enumLabel('protocol', pair.upstream),
      });
    }
    return enumLabel('protocol', clientProtocol || upstreamProtocol);
  };

  const columns: TableProps<ProbeTimelineItem>['columns'] = [
    {
      title: t('common:field.time'),
      dataIndex: 'at',
      key: 'at',
      render: (value: string) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('common:field.type'),
      dataIndex: 'type',
      key: 'type',
      render: (value: string) => enumLabel('kind', value),
    },
    {
      title: t('runtime:timeline.tokenColumn'),
      dataIndex: 'tokenId',
      key: 'tokenId',
      render: (value: number) => tokenLabel(value, false),
    },
    {
      title: t('common:field.model'),
      dataIndex: 'model',
      key: 'model',
      render: (value: string | undefined) => value || DASH,
    },
    {
      title: t('common:field.protocol'),
      key: 'protocol',
      render: (_value, item) => protocolText(item.clientProtocol, item.protocol),
    },
    {
      title: t('runtime:timeline.tierColumn'),
      dataIndex: 'tier',
      key: 'tier',
      render: (value: string | undefined) => enumLabel('tier', value),
    },
    {
      title: t('common:field.status'),
      dataIndex: 'status',
      key: 'status',
      render: (value: string | undefined) =>
        value ? (
          <Tag color={businessColor(probeBusinessState(value))}>{enumLabel('probe', value)}</Tag>
        ) : (
          DASH
        ),
    },
    {
      title: t('runtime:timeline.decisionColumn'),
      dataIndex: 'decision',
      key: 'decision',
      render: (value: string | undefined) => enumLabel('decision', value),
    },
    {
      title: t('common:field.reason'),
      dataIndex: 'reason',
      key: 'reason',
      render: (value: string | undefined) => enumLabel('probeReason', value),
    },
    {
      title: t('runtime:timeline.failureClassColumn'),
      dataIndex: 'failureClass',
      key: 'failureClass',
      render: (value: string | undefined) => enumLabel('failureClass', value),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      render: (_value, item) => (
        <Button type="link" onClick={() => setSelected(item)}>
          {t('common:action.details')}
        </Button>
      ),
    },
  ];

  const detailItems = selected
    ? [
        {
          key: 'type',
          label: t('common:field.type'),
          children: enumLabel('kind', selected.type),
        },
        {
          key: 'at',
          label: t('common:field.time'),
          children: formatDateTime(selected.at, locale, timeZone),
        },
        {
          key: 'token',
          label: t('runtime:timeline.tokenColumn'),
          children: tokenLabel(selected.tokenId, true),
        },
        {
          key: 'model',
          label: t('common:field.model'),
          children: selected.model || DASH,
        },
        {
          key: 'protocol',
          label: t('common:field.protocol'),
          children: protocolText(selected.clientProtocol, selected.protocol),
        },
        {
          key: 'tier',
          label: t('runtime:timeline.tierColumn'),
          children: enumLabel('tier', selected.tier),
        },
        {
          key: 'status',
          label: t('common:field.status'),
          children: selected.status ? enumLabel('probe', selected.status) : DASH,
        },
        {
          key: 'decision',
          label: t('runtime:timeline.decisionColumn'),
          children: enumLabel('decision', selected.decision),
        },
        {
          key: 'reason',
          label: t('common:field.reason'),
          children: enumLabel('probeReason', selected.reason),
        },
        {
          key: 'httpStatus',
          label: t('runtime:timeline.httpStatus'),
          children:
            selected.httpStatus === undefined
              ? DASH
              : formatNumber(selected.httpStatus, locale),
        },
        {
          key: 'errorCode',
          label: t('runtime:timeline.errorCode'),
          children: <ErrorCodeValue code={selected.errorCode} />,
        },
        {
          key: 'failureClass',
          label: t('runtime:timeline.failureClassColumn'),
          children: enumLabel('failureClass', selected.failureClass),
        },
        {
          key: 'duration',
          label: t('runtime:timeline.durationMs'),
          children:
            selected.durationMs === undefined
              ? DASH
              : formatNumber(selected.durationMs, locale),
        },
      ]
    : [];

  return (
    <Flex vertical gap="middle">
      <Flex vertical gap="small">
        <Row gutter={[16, 12]} align="bottom">
          <Col xs={24} md={12}>
            <Flex vertical gap="small">
              <Typography.Text>{t('runtime:timeline.tokenFilter')}</Typography.Text>
              <Select
                allowClear
                showSearch
                optionFilterProp="label"
                loading={tokensLoading}
                options={tokens}
                value={tokenId ?? undefined}
                placeholder={t('runtime:timeline.tokenPlaceholder')}
                notFoundContent={
                  tokensLoading ? t('common:state.loading') : t('common:table.empty')
                }
                aria-label={t('runtime:timeline.tokenFilter')}
                onChange={(value: number | undefined) => setTokenFilter(value ?? null)}
              />
            </Flex>
          </Col>
          <Col xs={12} md={6}>
            <Flex vertical gap="small">
              <Typography.Text>{t('runtime:timeline.limitFilter')}</Typography.Text>
              <InputNumber
                min={1}
                max={200}
                step={1}
                precision={0}
                changeOnWheel={false}
                value={limitDraft}
                aria-label={t('runtime:timeline.limitFilter')}
                onChange={handleLimitChange}
                onBlur={handleLimitBlur}
              />
            </Flex>
          </Col>
          <Col xs={12} md={6}>
            <Button
              block
              onClick={clearFilters}
              disabled={!searchParams.has('tokenId') && !searchParams.has('limit')}
            >
              {t('common:action.clearFilters')}
            </Button>
          </Col>
        </Row>
        <Typography.Text type="secondary">{t('runtime:timeline.filtersHint')}</Typography.Text>
      </Flex>

      {tokensError ? (
        <ErrorNotice
          title={t('runtime:timeline.tokenOptionsErrorTitle')}
          error={tokensError}
          onRetry={onRetryTokens}
          retrying={tokensLoading}
        />
      ) : null}

      {tokenIdInvalid ? (
        <Alert
          type="warning"
          showIcon
          message={t('runtime:timeline.invalidToken')}
          action={
            <Button size="small" onClick={() => setTokenFilter(null)}>
              {t('runtime:timeline.clearInvalidFilter')}
            </Button>
          }
        />
      ) : null}

      {parsedLimit.invalid ? (
        <Alert
          type="warning"
          showIcon
          message={t('runtime:timeline.invalidLimit')}
          action={
            <Button size="small" onClick={() => setLimitFilter(null)}>
              {t('runtime:timeline.clearInvalidFilter')}
            </Button>
          }
        />
      ) : null}

      {query.isLoading ? <LoadingBlock rows={6} /> : null}

      {query.isError ? (
        <ErrorNotice
          error={query.error}
          onRetry={() => {
            void query.refetch();
          }}
          retrying={query.isFetching}
        />
      ) : null}

      {data ? (
        <Flex vertical gap="middle">
          {!data.decisionsAvailable ? (
            // GAP-M0-10: decisions are unavailable and must be explained, not replaced with fake rows.
            <Alert
              type="warning"
              showIcon
              message={t('runtime:timeline.decisionsUnavailableTitle')}
              description={t('runtime:timeline.decisionsUnavailableDescription')}
            />
          ) : null}
          {data.decisionsAvailable && items.length > 0 && !hasDecisionRows ? (
            <Alert type="info" showIcon message={t('runtime:timeline.noDecisions')} />
          ) : null}
          {items.length === 0 ? (
            tokenId !== null ? (
              <EmptyGuidance
                title={t('runtime:timeline.noMatchTitle')}
                description={t('runtime:timeline.noMatchDescription')}
                action={
                  <Button onClick={() => setTokenFilter(null)}>
                    {t('common:action.clearFilters')}
                  </Button>
                }
              />
            ) : (
              <EmptyGuidance
                title={t('runtime:timeline.emptyTitle')}
                description={t('runtime:timeline.emptyDescription')}
                action={<Button onClick={onOpenConfig}>{t('runtime:timeline.openConfig')}</Button>}
              />
            )
          ) : (
            <Table<ProbeTimelineItem>
              rowKey={(item, index) =>
                `${item.type}-${item.at}-${item.tokenId}-${item.model ?? ''}-${item.clientProtocol ?? ''}-${item.protocol ?? ''}-${index ?? 0}`
              }
              columns={columns}
              dataSource={items}
              loading={query.isFetching}
              sticky
              scroll={{ x: 'max-content' }}
              pagination={{
                current: page,
                pageSize: TIMELINE_PAGE_SIZE,
                showSizeChanger: false,
                hideOnSinglePage: true,
                onChange: setPage,
              }}
            />
          )}
        </Flex>
      ) : null}

      <Modal
        open={selected !== null}
        title={t('runtime:timeline.detailTitle')}
        footer={null}
        onCancel={() => setSelected(null)}
      >
        {selected ? (
          <Descriptions bordered size="small" column={1} items={detailItems} />
        ) : null}
      </Modal>
    </Flex>
  );
}
