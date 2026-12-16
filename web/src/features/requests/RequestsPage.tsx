import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSearchParams, Link } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  DatePicker,
  Empty,
  Flex,
  Form,
  Input,
  Row,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { ClockCircleOutlined, ReloadOutlined } from '@ant-design/icons';
import dayjs from 'dayjs';
import type { Dayjs } from 'dayjs';
import { api } from '@/api/endpoints';
import type { RequestFilters, RequestRecord, Usage } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { errorText, requestIdOf } from '@/lib/errors';
import { DASH, addDays, formatDateTime, formatMicro, formatNumber, isoDateTimeInZone, todayInZone } from '@/lib/format';
import { businessColor, businessLabel, enumLabel, requestBusinessState } from '@/lib/status';
import RequestDetailDrawer from './RequestDetailDrawer';
import RequestSummaryBar from './RequestSummaryBar';
import { useColumnSettings } from '@/components/useColumnSettings';

// FR-UI-015 请求日志：服务端分页列表、流量概览、可点筛选标签与请求详情。
// FR-UI-004 所有筛选都在 URL；换筛选自动回到第 1 页。
// FR-UI-005 时间预设只保存预设名，起止日按业务时区的今天重算；只有自定义日期写入 URL。
// FR-UI-015: status accepts comma-separated values. Unknown values are shown as an
// explicit URL error instead of silently degrading to an unfiltered list.

const REQUEST_STATUSES = ['running', 'succeeded', 'failed', 'outcome_unknown', 'cancelled'] as const;
const PAGE_SIZES = [10, 20, 50, 100] as const;
const TIME_PRESETS = ['today', '7d', 'custom'] as const;

type TimePreset = (typeof TIME_PRESETS)[number];

function positiveInt(raw: string | null): number | undefined {
  if (!raw) return undefined;
  const value = Number(raw);
  return Number.isInteger(value) && value > 0 ? value : undefined;
}

function dateKey(raw: string | null): string | undefined {
  if (!raw) return undefined;
  const value = raw.trim();
  const match = /^(\d{4}-\d{2}-\d{2})/.exec(value);
  if (!match) return undefined;
  const key = match[1];
  const parsed = new Date(`${key}T00:00:00Z`);
  if (Number.isNaN(parsed.getTime()) || parsed.toISOString().slice(0, 10) !== key) return undefined;
  return key;
}

function isTimePreset(value: string | null): value is TimePreset {
  return value !== null && (TIME_PRESETS as readonly string[]).includes(value);
}

function attemptCountOf(record: RequestRecord): number | undefined {
  if (Array.isArray(record.attempts)) return record.attempts.length;
  if (Array.isArray(record.data.attempts)) return record.data.attempts.length;
  return undefined;
}

export default function RequestsPage() {
  const { t, i18n } = useTranslation(['traffic', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();
  const [searchParams, setSearchParams] = useSearchParams();
  const { message } = App.useApp();

  const [now, setNow] = useState(() => Date.now());
  const [modelDraft, setModelDraft] = useState('');
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, []);

  // 业务日：页面停留跨过业务时区零点时，“今日 / 近 7 天”要跟着滚动。
  const today = todayInZone(timeZone, new Date(now));

  const page = positiveInt(searchParams.get('page')) ?? 1;
  const pageSizeValue = Number(searchParams.get('pageSize'));
  const pageSize = (PAGE_SIZES as readonly number[]).includes(pageSizeValue) ? pageSizeValue : 20;
  const keyId = positiveInt(searchParams.get('keyId'));
  const statusValue = searchParams.get('status')?.trim() ?? '';
  const statusValues = statusValue
    ? statusValue.split(',').map((value) => value.trim()).filter(Boolean)
    : [];
  const invalidStatusValues = statusValues.filter(
    (value) => !(REQUEST_STATUSES as readonly string[]).includes(value),
  );
  const statusInvalid = invalidStatusValues.length > 0;
  const status = statusInvalid || statusValues.length === 0 ? undefined : statusValues.join(',');
  const model = searchParams.get('model')?.trim() || undefined;
  const switchedValue = searchParams.get('switched');
  const switched =
    switchedValue === 'true' || switchedValue === '1'
      ? true
      : switchedValue === 'false' || switchedValue === '0'
        ? false
        : undefined;
  const timeValue = searchParams.get('time');
  const fromDay = dateKey(searchParams.get('from'));
  const toDay = dateKey(searchParams.get('to'));
  const timePreset: TimePreset | undefined = isTimePreset(timeValue)
    ? timeValue
    : fromDay || toDay
      ? 'custom'
      : undefined;
  const reason = searchParams.get('reason')?.trim() || undefined;
  // 金额/价格明细的请求 ID 深链使用 ?q=<id>（MH-SPEC-07 §5.1）；保留 ?request=<id> 兼容旧入口。
  const requestId = positiveInt(searchParams.get('request')) ?? positiveInt(searchParams.get('q'));

  useEffect(() => {
    setModelDraft(model ?? '');
  }, [model]);

  const dateRangeInvalid = timePreset === 'custom' && !!fromDay && !!toDay && fromDay > toDay;
  const presetFrom = timePreset === 'today' ? today : timePreset === '7d' ? addDays(today, -6) : undefined;
  const presetTo = timePreset === 'today' || timePreset === '7d' ? today : undefined;
  const effectiveFrom = timePreset === 'custom' ? (dateRangeInvalid ? undefined : fromDay) : presetFrom;
  const effectiveTo = timePreset === 'custom' ? (dateRangeInvalid ? undefined : toDay) : presetTo;

  const filters = useMemo<RequestFilters>(
    () => ({
      keyId,
      status,
      model,
      switched,
      from: effectiveFrom ? isoDateTimeInZone(effectiveFrom, '00:00:00', timeZone) : undefined,
      to: effectiveTo ? isoDateTimeInZone(addDays(effectiveTo, 1), '00:00:00', timeZone) : undefined,
    }),
    [keyId, status, model, switched, effectiveFrom, effectiveTo, timeZone],
  );

  const listQuery = useQuery({
    queryKey: ['requests', 'list', { ...filters, page, pageSize }],
    queryFn: () => api.listRequests({ ...filters, page, pageSize }),
    enabled: !statusInvalid,
  });
  const summaryQuery = useQuery({
    queryKey: ['requests', 'summary', filters],
    queryFn: () => api.requestSummary(filters),
    enabled: !statusInvalid,
  });
  const keysQuery = useQuery({
    queryKey: ['downstream-keys'],
    queryFn: () => api.listKeys(),
  });

  const busy = listQuery.isFetching || summaryQuery.isFetching || keysQuery.isFetching;

  const keyOptions = useMemo(() => {
    const options: Array<{ value: number; label: string }> = [];
    for (const key of keysQuery.data ?? []) {
      if (key.id === undefined) continue;
      options.push({
        value: key.id,
        label: key.name || t('requests.filters.keyFallback', { id: key.id }),
      });
    }
    if (keyId !== undefined && !options.some((option) => option.value === keyId)) {
      options.unshift({
        value: keyId,
        label: t('requests.filters.keyFallback', { id: keyId }),
      });
    }
    return options;
  }, [keysQuery.data, keyId, t, i18n.resolvedLanguage]);

  const keyNames = useMemo(() => {
    const names = new Map<number, string>();
    for (const key of keysQuery.data ?? []) {
      if (key.id !== undefined) names.set(key.id, key.name);
    }
    return names;
  }, [keysQuery.data]);

  const hasActiveFilters = Boolean(
    keyId !== undefined || statusValue || model || switched !== undefined || timePreset || reason,
  );

  const updateParams = (mutate: (next: URLSearchParams) => void, options?: { replace?: boolean }) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        mutate(next);
        return next;
      },
      options?.replace ? { replace: true } : undefined,
    );
  };

  const applyFilters = (patch: Record<string, string | undefined>) => {
    updateParams((next) => {
      for (const [key, value] of Object.entries(patch)) {
        if (value === undefined || value === '') next.delete(key);
        else next.set(key, value);
      }
      next.delete('page');
    }, { replace: true });
  };

  const setPaging = (nextPage: number, nextPageSize: number) => {
    updateParams((next) => {
      next.set('page', String(nextPage));
      next.set('pageSize', String(nextPageSize));
    }, { replace: true });
  };

  const clearFilters = () => {
    updateParams((next) => {
      for (const key of ['keyId', 'status', 'model', 'switched', 'time', 'from', 'to', 'reason', 'page']) {
        next.delete(key);
      }
    }, { replace: true });
  };

  const clearTimeFilter = () => applyFilters({ time: undefined, from: undefined, to: undefined });

  const openDetail = (id: number) => {
    updateParams((next) => {
      next.set('request', String(id));
    });
  };

  const closeDetail = () => {
    updateParams((next) => {
      next.delete('request');
    }, { replace: true });
  };

  const toggleStatus = (value: string) => {
    const next = statusValues.includes(value)
      ? statusValues.filter((item) => item !== value)
      : [...statusValues, value];
    applyFilters({ status: next.length > 0 ? next.join(',') : undefined, reason: undefined });
  };

  const toggleModel = (value: string) => {
    applyFilters({ model: model === value ? undefined : value });
  };

  // M0 后端没有原因筛选参数：失败原因标签保留在 URL 中作为现场，但实际只应用
  // status=failed；summary.reasons 本身是选路快照里的候选排除原因计数，不等于失败请求数。
  // 页面上的提示会明确说明这一点，不静默假装已按原因过滤。
  const toggleReason = (value: string) => {
    if (reason === value) {
      applyFilters({ reason: undefined });
      return;
    }
    applyFilters({ status: 'failed', reason: value });
  };

  const changeTimePreset = (value?: TimePreset) => {
    if (!value) {
      applyFilters({ time: undefined, from: undefined, to: undefined });
      return;
    }
    if (value === 'custom') {
      if (timePreset === 'today' || timePreset === '7d') {
        applyFilters({ time: 'custom', from: effectiveFrom, to: effectiveTo });
      } else {
        applyFilters({ time: 'custom' });
      }
      return;
    }
    applyFilters({ time: value, from: undefined, to: undefined });
  };

  const changeCustomRange = (values: [Dayjs | null, Dayjs | null] | null) => {
    if (!values) {
      clearTimeFilter();
      return;
    }
    const [start, end] = values;
    if (!start && !end) {
      clearTimeFilter();
      return;
    }
    applyFilters({
      time: 'custom',
      from: start ? start.format('YYYY-MM-DD') : undefined,
      to: end ? end.format('YYYY-MM-DD') : undefined,
    });
  };

  const applyModelDraft = () => {
    const next = modelDraft.trim();
    if (next !== (model ?? '')) applyFilters({ model: next || undefined });
  };

  const refresh = async () => {
    const [listResult, summaryResult, keysResult] = await Promise.all([
      listQuery.refetch(),
      summaryQuery.refetch(),
      keysQuery.refetch(),
    ]);
    // FR-UX-004: a failed refresh is reported by the error banners below; the toast only
    // confirms success so one event never shows on two feedback levels.
    if (!listResult.error && !summaryResult.error && !keysResult.error) {
      message.success(t('common:message.refreshSuccess'));
    }
  };

  const describeError = (error: unknown) => {
    const errorRequestId = requestIdOf(error);
    return (
      <Space direction="vertical" size={0}>
        <Typography.Text>{errorText(error)}</Typography.Text>
        {errorRequestId && (
          <Typography.Text type="secondary">
            {t('requests.error.requestId', { requestId: errorRequestId })}
          </Typography.Text>
        )}
      </Space>
    );
  };

  const durationText = (value?: number): string =>
    value === undefined || value === null
      ? DASH
      : t('requests.value.milliseconds', { value: formatNumber(value, locale) });

  const httpText = (value?: number): string =>
    value !== undefined && value > 0
      ? t('requests.value.http', { status: formatNumber(value, locale) })
      : DASH;

  const usageText = (usage?: Usage): string => {
    if (!usage) return DASH;
    const promptKnown = usage.promptTokens !== undefined && usage.promptTokens !== null;
    const completionKnown = usage.completionTokens !== undefined && usage.completionTokens !== null;
    const totalKnown = usage.totalTokens !== undefined && usage.totalTokens !== null;
    if (!promptKnown && !completionKnown && !totalKnown) return DASH;
    if (!promptKnown && !completionKnown) {
      return t('requests.value.usageTotalOnly', {
        total: formatNumber(usage.totalTokens ?? null, locale),
      });
    }
    return t('requests.value.usagePair', {
      prompt: promptKnown ? formatNumber(usage.promptTokens ?? null, locale) : DASH,
      completion: completionKnown ? formatNumber(usage.completionTokens ?? null, locale) : DASH,
    });
  };

  const hintLabel = (label: string, hint: string) => (
    <Tooltip title={hint}>
      <span>{label}</span>
    </Tooltip>
  );

  // FR-UX-001: the header state tag reads the same summary query as the table and the
  // conclusion cards; nothing here is computed from a second source.
  const headerState: { key: string; color: string } | null = summaryQuery.data
    ? summaryQuery.data.total === 0
      ? { key: 'requests.header.stateEmpty', color: 'default' }
      : (summaryQuery.data.byStatus.failed ?? 0) > 0
        ? { key: 'requests.header.stateFailed', color: 'error' }
        : (summaryQuery.data.byStatus.outcome_unknown ?? 0) > 0
          ? { key: 'requests.header.stateUnknown', color: 'warning' }
          : { key: 'requests.header.stateOk', color: 'success' }
    : null;

  const columns: TableColumnsType<RequestRecord> = [
    {
      title: t('common:field.id'),
      key: 'id',
      width: 120,
      render: (_, record) => (
        <Space size={0}>
          <Button
            type="link"
            size="small"
            aria-label={t('requests.table.openDetail', { id: record.id })}
            onClick={(event) => {
              event.stopPropagation();
              openDetail(record.id);
            }}
          >
            {String(record.id)}
          </Button>
          <span onClick={(event) => event.stopPropagation()}>
            <Typography.Text copyable={{ text: String(record.id) }} />
          </span>
        </Space>
      ),
    },
    {
      title: t('requests.table.startedAt'),
      dataIndex: 'startedAt',
      width: 210,
      render: (value: string) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('requests.table.keyName'),
      key: 'keyName',
      width: 150,
      ellipsis: true,
      render: (_, record) =>
        record.data.keyName ||
        (record.keyId !== undefined ? keyNames.get(record.keyId) : undefined) ||
        record.data.keySnapshot?.name ||
        DASH,
    },
    {
      title: t('common:field.model'),
      key: 'model',
      width: 170,
      ellipsis: true,
      render: (_, record) => record.data.model || DASH,
    },
    {
      title: t('common:field.protocol'),
      key: 'protocol',
      width: 110,
      render: (_, record) => enumLabel('protocol', record.data.protocol),
    },
    {
      title: hintLabel(t('common:field.status'), t('requests.table.statusHint')),
      key: 'status',
      width: 100,
      render: (_, record) => {
        const state = requestBusinessState(record.status);
        return (
          <Tooltip title={enumLabel('request', record.status)}>
            <Tag color={businessColor(state)}>{businessLabel(state)}</Tag>
          </Tooltip>
        );
      },
    },
    {
      title: hintLabel(t('requests.table.http'), t('requests.table.httpHint')),
      key: 'http',
      width: 130,
      align: 'right',
      render: (_, record) => httpText(record.data.httpStatus),
    },
    {
      title: t('requests.table.duration'),
      key: 'duration',
      width: 120,
      align: 'right',
      render: (_, record) => durationText(record.data.durationMs),
    },
    {
      title: hintLabel(t('requests.table.usage'), t('requests.table.usageHint')),
      key: 'usage',
      width: 160,
      align: 'right',
      render: (_, record) => usageText(record.data.usage),
    },
    {
      title: hintLabel(t('requests.table.reserved'), t('requests.table.reservedHint')),
      dataIndex: 'reservedMicro',
      width: 120,
      align: 'right',
      render: (value: number | null) => formatMicro(value, locale),
    },
    {
      title: hintLabel(t('requests.table.settled'), t('requests.table.settledHint')),
      dataIndex: 'settledMicro',
      width: 120,
      align: 'right',
      render: (value: number | null) => formatMicro(value, locale),
    },
    {
      title: hintLabel(t('requests.table.attempts'), t('requests.table.attemptsHint')),
      key: 'attempts',
      width: 100,
      align: 'right',
      render: (_, record) => {
        const count = attemptCountOf(record);
        return count === undefined ? DASH : formatNumber(count, locale);
      },
    },
  ];

  const requestColumns = useColumnSettings<RequestRecord>('requests', columns);

  const emptyText: ReactNode = listQuery.isError ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('common:state.errorTitle')} />
  ) : page > 1 && (listQuery.data?.total ?? 0) > 0 ? (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={t('requests.table.pageEmpty')}
    >
      <Button type="primary" onClick={() => setPaging(1, pageSize)}>
        {t('requests.table.firstPage')}
      </Button>
    </Empty>
  ) : hasActiveFilters ? (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Space direction="vertical" size={4}>
          <Typography.Text strong>{t('common:state.noMatchTitle')}</Typography.Text>
          <Typography.Text type="secondary">{t('common:state.noMatchDescription')}</Typography.Text>
        </Space>
      }
    >
      <Button onClick={clearFilters}>{t('common:action.clearFilters')}</Button>
    </Empty>
  ) : (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Space direction="vertical" size={4}>
          <Typography.Text strong>{t('common:state.emptyTitle')}</Typography.Text>
          <Typography.Text type="secondary">{t('requests.table.emptyDescription')}</Typography.Text>
        </Space>
      }
    />
  );

  const rangeValue: [Dayjs | null, Dayjs | null] | null =
    timePreset === 'custom' && !dateRangeInvalid && (fromDay || toDay)
      ? [fromDay ? dayjs(fromDay) : null, toDay ? dayjs(toDay) : null]
      : null;

  const switchedValueForSelect = switched === undefined ? 'all' : switched ? 'true' : 'false';

  const timeOptions: Array<{ value: TimePreset; label: string }> = [
    { value: 'today', label: t('requests.filters.timeToday') },
    { value: '7d', label: t('requests.filters.time7d') },
    { value: 'custom', label: t('requests.filters.timeCustom') },
  ];

  return (
    <>
      <Flex vertical gap="middle">
        <Flex justify="space-between" align="flex-start" wrap gap="small">
          <Space direction="vertical" size={4}>
            <Typography.Title level={2}>{t('common:nav.requests')}</Typography.Title>
            <Typography.Text type="secondary">{t('requests.subtitle')}</Typography.Text>
          </Space>
          <Space wrap>
            <Tag icon={<ClockCircleOutlined />}>
              {t('common:timezone.current', { timeZone })}
            </Tag>
            {headerState ? <Tag color={headerState.color}>{t(headerState.key)}</Tag> : null}
            <Button
              type="primary"
              icon={<ReloadOutlined />}
              loading={busy}
              disabled={busy}
              onClick={() => void refresh()}
            >
              {t('common:action.refresh')}
            </Button>
          </Space>
        </Flex>

        {summaryQuery.isError && (
          <Alert
            type="error"
            showIcon
            message={t('requests.error.summary')}
            description={describeError(summaryQuery.error)}
            action={
              <Flex vertical gap={4} align="flex-end">
                <Button
                  size="small"
                  loading={summaryQuery.isFetching}
                  onClick={() => void summaryQuery.refetch()}
                >
                  {t('common:action.retry')}
                </Button>
                <Link to="/upstream">{t('requests.error.triage')}</Link>
              </Flex>
            }
          />
        )}

        <RequestSummaryBar
          summary={summaryQuery.data}
          loading={summaryQuery.isLoading}
          disabled={busy}
          activeStatus={statusValues}
          activeModel={model}
          activeReason={reason}
          onStatusClick={toggleStatus}
          onModelClick={toggleModel}
          onReasonClick={toggleReason}
        />

        {reason && (
          <Alert
            type="info"
            showIcon
            message={t('requests.summary.reasonGap')}
            action={
              <Button size="small" onClick={() => applyFilters({ reason: undefined })}>
                {t('requests.summary.reasonGapAction')}
              </Button>
            }
          />
        )}

        <Card
          size="small"
          title={t('requests.filters.title')}
          extra={
            <Button
              size="small"
              disabled={!hasActiveFilters || busy}
              onClick={clearFilters}
            >
              {t('common:action.clearFilters')}
            </Button>
          }
        >
          <Flex vertical gap="small">
            {dateRangeInvalid && (
              <Alert
                type="warning"
                showIcon
                message={t('requests.filters.timeInvalid')}
                action={
                  <Button size="small" onClick={clearTimeFilter}>
                    {t('requests.filters.timeInvalidClear')}
                  </Button>
                }
              />
            )}
            {keysQuery.isError && (
              <Alert
                type="error"
                showIcon
                message={t('requests.error.keys')}
                description={describeError(keysQuery.error)}
                action={
                  <Button
                    size="small"
                    loading={keysQuery.isFetching}
                    onClick={() => void keysQuery.refetch()}
                  >
                    {t('common:action.retry')}
                  </Button>
                }
              />
            )}
            {statusInvalid ? (
              <Alert
                type="error"
                showIcon
                message={t('requests.filters.statusInvalidTitle')}
                description={t('requests.filters.statusInvalidDescription', {
                  values: invalidStatusValues.join(', '),
                })}
                action={
                  <Button size="small" onClick={() => applyFilters({ status: undefined, reason: undefined })}>
                    {t('common:action.clearFilters')}
                  </Button>
                }
              />
            ) : null}
            <Form layout="vertical">
              <Row gutter={[12, 0]}>
                <Col xs={24} md={12} xl={6}>
                  <Form.Item label={t('common:field.status')}>
                    <Select<string[]>
                      size="small"
                      mode="multiple"
                      value={statusValues.filter((value) => !invalidStatusValues.includes(value))}
                      placeholder={t('requests.filters.all')}
                      aria-label={t('common:field.status')}
                      options={REQUEST_STATUSES.map((value) => ({
                        value,
                        label: enumLabel('request', value),
                      }))}
                      onChange={(values) =>
                        applyFilters({
                          status: values.length > 0 ? values.join(',') : undefined,
                          reason: undefined,
                        })
                      }
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12} xl={6}>
                  <Form.Item label={t('common:field.model')}>
                    <Input.Search
                      size="small"
                      allowClear
                      value={modelDraft}
                      placeholder={t('requests.filters.modelPlaceholder')}
                      aria-label={t('common:field.model')}
                      enterButton={t('common:action.search')}
                      onChange={(event) => {
                        setModelDraft(event.target.value);
                        if (event.target.value === '') applyFilters({ model: undefined });
                      }}
                      onSearch={(value) => applyFilters({ model: value.trim() || undefined })}
                      onBlur={applyModelDraft}
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12} xl={6}>
                  <Form.Item label={t('requests.filters.key')}>
                    <Select<number>
                      size="small"
                      allowClear
                      showSearch
                      optionFilterProp="label"
                      value={keyId}
                      loading={keysQuery.isLoading}
                      placeholder={t('requests.filters.all')}
                      aria-label={t('requests.filters.key')}
                      options={keyOptions}
                      onChange={(value?: number) =>
                        applyFilters({ keyId: value === undefined ? undefined : String(value) })
                      }
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12} xl={6}>
                  <Form.Item label={t('requests.filters.switched')}>
                    <Select<string>
                      size="small"
                      value={switchedValueForSelect}
                      aria-label={t('requests.filters.switched')}
                      options={[
                        { value: 'all', label: t('requests.filters.switchedAll') },
                        { value: 'true', label: t('requests.filters.switchedTrue') },
                        { value: 'false', label: t('requests.filters.switchedFalse') },
                      ]}
                      onChange={(value) =>
                        applyFilters({ switched: value === 'all' ? undefined : value })
                      }
                    />
                  </Form.Item>
                </Col>
                <Col xs={24}>
                  <Form.Item
                    label={t('requests.filters.time')}
                    extra={
                      timePreset === 'custom'
                        ? t('requests.filters.timeHint', { timeZone })
                        : undefined
                    }
                  >
                    <Space wrap size="small">
                      <Select<TimePreset>
                        size="small"
                        allowClear
                        value={timePreset}
                        placeholder={t('requests.filters.timeAll')}
                        aria-label={t('requests.filters.time')}
                        options={timeOptions}
                        onChange={changeTimePreset}
                      />
                      {timePreset === 'custom' && (
                        <DatePicker.RangePicker
                          size="small"
                          allowEmpty={[true, true]}
                          value={rangeValue}
                          format="YYYY-MM-DD"
                          placeholder={[
                            t('requests.filters.fromDate'),
                            t('requests.filters.toDate'),
                          ]}
                          onChange={changeCustomRange}
                        />
                      )}
                    </Space>
                  </Form.Item>
                </Col>
              </Row>
            </Form>
          </Flex>
        </Card>

        {listQuery.isError && (
          <Alert
            type="error"
            showIcon
            message={t('requests.error.list')}
            description={describeError(listQuery.error)}
            action={
              <Flex vertical gap={4} align="flex-end">
                <Button
                  size="small"
                  loading={listQuery.isFetching}
                  onClick={() => void listQuery.refetch()}
                >
                  {t('common:action.retry')}
                </Button>
                <Link to="/upstream">{t('requests.error.triage')}</Link>
              </Flex>
            }
          />
        )}

        <Card size="small" title={t('requests.table.title')}>
          <Flex vertical gap="small">
            {/* FR-UX-013: the log has more than eight columns, so its column
                visibility is configurable and remembered in this browser. */}
            {requestColumns.control ? <Flex justify="end">{requestColumns.control}</Flex> : null}
            <Table<RequestRecord>
              rowKey="id"
              size="small"
              loading={listQuery.isFetching}
              columns={requestColumns.columns}
              dataSource={listQuery.data?.items ?? []}
            sticky
              scroll={{ x: 1500 }}
              locale={{ emptyText }}
              onRow={(record) => ({
                tabIndex: 0,
                role: 'button',
                'aria-label': t('common:search.requestLabel', { id: record.id }),
                onClick: () => openDetail(record.id),
                onKeyDown: (event) => {
                  // FR-UX-020: the row shortcut is keyboard reachable without
                  // hijacking Enter/Space from an explicit control inside the row.
                  if (event.target !== event.currentTarget) return;
                  if (event.key === 'Enter' || event.key === ' ') {
                    event.preventDefault();
                    openDetail(record.id);
                  }
                },
              })}
              pagination={{
                current: page,
                pageSize,
                total: listQuery.data?.total ?? 0,
                showSizeChanger: true,
                pageSizeOptions: PAGE_SIZES.map(String),
                showTotal: (total) =>
                  t('common:table.total', { total: formatNumber(total, locale) }),
                onChange: (nextPage, nextPageSize) =>
                  setPaging(nextPageSize !== pageSize ? 1 : nextPage, nextPageSize),
              }}
            />
          </Flex>
        </Card>
      </Flex>

      {requestId !== undefined && <RequestDetailDrawer requestId={requestId} onClose={closeDetail} />}
    </>
  );
}
