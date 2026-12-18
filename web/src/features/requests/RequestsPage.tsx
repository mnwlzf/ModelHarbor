import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSearchParams, Link } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  ConfigProvider,
  DatePicker,
  Empty,
  Flex,
  Input,
  InputNumber,
  Popover,
  Segmented,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { FilterOutlined, ReloadOutlined } from '@ant-design/icons';
import dayjs from 'dayjs';
import type { Dayjs } from 'dayjs';
import { api } from '@/api/endpoints';
import type { RequestFilters, RequestRecord, Usage } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { useTheme } from '@/app/theme';
import { PageToolbar } from '@/app/page-toolbar';
import { errorText, requestIdOf } from '@/lib/errors';
import {
  DASH,
  addDays,
  formatDate,
  formatDateTime,
  formatMicro,
  formatNumber,
  formatRate,
  formatShortTime,
  formatUsd,
  isoDateTimeInZone,
  todayInZone,
} from '@/lib/format';
import { businessColor, businessLabel, enumLabel, requestBusinessState } from '@/lib/status';
import {
  REQUEST_PLATFORM_DEFS,
  isRequestPlatform,
  type RequestPlatform,
} from './platform-options';
import {
  formatCompactTokens,
  formatDurationCompact,
  formatTokensPerSecond,
  groupRateStatus,
  requestGroupRate,
  speedTone,
  tokensPerSecond,
  toneClass,
  ttftTone,
} from './metrics';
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
const TIME_PRESETS = ['today', 'yesterday', '7d', '30d', 'month', 'all', 'custom'] as const;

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

function attemptsOf(record: RequestRecord) {
  return record.attempts ?? record.data.attempts ?? [];
}

function attemptCountOf(record: RequestRecord): number | undefined {
  if (Array.isArray(record.attempts)) return record.attempts.length;
  if (Array.isArray(record.data.attempts)) return record.data.attempts.length;
  return undefined;
}

function requestPlatformLabel(value: RequestPlatform, t: (key: string) => string): string {
  switch (value) {
    case 'deepseek':
      return t('requests.platforms.deepseek');
    case 'kimi':
      return t('requests.platforms.kimi');
    case 'gemini':
      return t('requests.platforms.gemini');
    case 'openai':
      return t('requests.platforms.openai');
    case 'claude':
      return t('requests.platforms.claude');
    case 'qwen':
      return t('requests.platforms.qwen');
    case 'glm':
      return t('requests.platforms.glm');
    case 'grok':
      return t('requests.platforms.grok');
    case 'mistral':
      return t('requests.platforms.mistral');
    case 'llama':
      return t('requests.platforms.llama');
    case 'doubao':
      return t('requests.platforms.doubao');
    case 'minimax':
      return t('requests.platforms.minimax');
    case 'ernie':
      return t('requests.platforms.ernie');
    case 'hunyuan':
      return t('requests.platforms.hunyuan');
    case 'step':
      return t('requests.platforms.step');
    case 'yi':
      return t('requests.platforms.yi');
    case 'baichuan':
      return t('requests.platforms.baichuan');
    case 'spark':
      return t('requests.platforms.spark');
    case 'other':
      return t('requests.platforms.other');
  }
}

export default function RequestsPage() {
  const { t, i18n } = useTranslation(['traffic', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();
  const { tokens } = useTheme();
  const [searchParams, setSearchParams] = useSearchParams();
  const { message } = App.useApp();

  const [now, setNow] = useState(() => Date.now());
  const [modelDraft, setModelDraft] = useState('');
  const [jumpDraft, setJumpDraft] = useState('');
  // FR-UX-019: the table body is the only scroll container of this page. Its height is
  // measured from the flex box that owns the remaining vertical space, so the summary bar
  // above and the pagination footer below never leave the viewport.
  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const [tableBodyHeight, setTableBodyHeight] = useState(0);
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, []);

  useEffect(() => {
    const container = tableScrollRef.current;
    if (!container || typeof ResizeObserver === 'undefined') return;
    const measure = () => {
      const header = container.querySelector('thead');
      const headerHeight = header instanceof HTMLElement ? header.getBoundingClientRect().height : 0;
      const available = container.clientHeight - headerHeight - 2;
      setTableBodyHeight(available > 0 ? Math.floor(available) : 0);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(container);
    return () => observer.disconnect();
  }, []);

  // 业务日：页面停留跨过业务时区零点时，“今日 / 近 7 天”要跟着滚动。
  const today = todayInZone(timeZone, new Date(now));

  const page = positiveInt(searchParams.get('page')) ?? 1;
  const pageSizeValue = Number(searchParams.get('pageSize'));
  const pageSize = (PAGE_SIZES as readonly number[]).includes(pageSizeValue) ? pageSizeValue : 20;
  useEffect(() => {
    setJumpDraft('');
  }, [page, pageSize]);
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
  const platformRaw = searchParams.get('platform')?.trim().toLowerCase() || undefined;
  const platform = platformRaw && isRequestPlatform(platformRaw) ? platformRaw : undefined;
  const platformInvalid = Boolean(platformRaw && !platform);
  const queryEnabled = !statusInvalid && !platformInvalid;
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
  const timePreset: TimePreset | undefined =
    timeValue === 'all'
      ? undefined
      : isTimePreset(timeValue)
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
  const presetFrom =
    timePreset === 'today'
      ? today
      : timePreset === 'yesterday'
        ? addDays(today, -1)
        : timePreset === '7d'
          ? addDays(today, -6)
          : timePreset === '30d'
            ? addDays(today, -29)
            : timePreset === 'month'
              ? `${today.slice(0, 8)}01`
              : undefined;
  const presetTo =
    timePreset === 'today' ||
    timePreset === 'yesterday' ||
    timePreset === '7d' ||
    timePreset === '30d' ||
    timePreset === 'month'
      ? today
      : undefined;
  const effectiveFrom = timePreset === 'custom' ? (dateRangeInvalid ? undefined : fromDay) : presetFrom;
  const effectiveTo = timePreset === 'custom' ? (dateRangeInvalid ? undefined : toDay) : presetTo;

  const filters = useMemo<RequestFilters>(
    () => ({
      keyId,
      status,
      model,
      platform,
      switched,
      from: effectiveFrom ? isoDateTimeInZone(effectiveFrom, '00:00:00', timeZone) : undefined,
      to: effectiveTo ? isoDateTimeInZone(addDays(effectiveTo, 1), '00:00:00', timeZone) : undefined,
    }),
    [keyId, status, model, platform, switched, effectiveFrom, effectiveTo, timeZone],
  );

  const listQuery = useQuery({
    queryKey: ['requests', 'list', { ...filters, page, pageSize }],
    queryFn: () => api.listRequests({ ...filters, page, pageSize }),
    enabled: queryEnabled,
  });
  const summaryQuery = useQuery({
    queryKey: ['requests', 'summary', filters],
    queryFn: () => api.requestSummary(filters),
    enabled: queryEnabled,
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
    keyId !== undefined || statusValue || model || platformRaw || switched !== undefined || timePreset || reason,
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
      for (const key of ['keyId', 'status', 'model', 'platform', 'switched', 'time', 'from', 'to', 'reason', 'page']) {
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
    if (!value || value === 'all') {
      applyFilters({ time: undefined, from: undefined, to: undefined });
      return;
    }
    if (value === 'custom') {
      if (timePreset && timePreset !== 'custom') {
        applyFilters({ time: 'custom', from: effectiveFrom ?? today, to: effectiveTo ?? today });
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
    value === undefined || value === null ? DASH : formatDurationCompact(value) || DASH;

  const httpText = (value?: number): string =>
    value !== undefined && value > 0
      ? t('requests.value.http', { status: formatNumber(value, locale) })
      : DASH;

  const usageCell = (usage?: Usage): ReactNode => {
    if (!usage) return <span className="mh-log-metric is-dim">{DASH}</span>;
    const promptKnown = usage.promptTokens !== undefined && usage.promptTokens !== null;
    const completionKnown = usage.completionTokens !== undefined && usage.completionTokens !== null;
    const totalKnown = usage.totalTokens !== undefined && usage.totalTokens !== null;
    // FR-UI-015: the cell stays compact; the tooltip keeps the exact counts.
    const exact = t('requests.value.usageDetail', {
      prompt: promptKnown ? formatNumber(usage.promptTokens ?? null, locale) : DASH,
      completion: completionKnown ? formatNumber(usage.completionTokens ?? null, locale) : DASH,
      total: totalKnown ? formatNumber(usage.totalTokens ?? null, locale) : DASH,
    });
    if (!promptKnown && !completionKnown) {
      return totalKnown ? (
        <Tooltip title={exact}>
          <span className="mh-log-usage">
            <span className="mh-log-metric is-dim">
              {t('requests.value.usageTotalOnly', {
                total: formatCompactTokens(usage.totalTokens ?? null, locale),
              })}
            </span>
          </span>
        </Tooltip>
      ) : (
        <span className="mh-log-metric is-dim">{DASH}</span>
      );
    }
    return (
      <Tooltip title={exact}>
        <span className="mh-log-usage">
          <span className="mh-log-usage-main">
            <b className="mh-log-usage-arrow">↑</b>
            {promptKnown ? formatCompactTokens(usage.promptTokens ?? null, locale) : DASH}
            <span className="mh-log-usage-sep"> · </span>
            <b className="mh-log-usage-arrow">↓</b>
            {completionKnown ? formatCompactTokens(usage.completionTokens ?? null, locale) : DASH}
          </span>
          {totalKnown ? (
            <span className="mh-log-metric is-sub">
              {t('requests.value.usageTotalOnly', {
                total: formatCompactTokens(usage.totalTokens ?? null, locale),
              })}
            </span>
          ) : null}
        </span>
      </Tooltip>
    );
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
      title: t('requests.table.startedAt'),
      key: 'startedAt',
      width: 90,
      render: (_, record) => {
        const full = formatDateTime(record.startedAt, locale, timeZone);
        const clock = formatShortTime(record.startedAt, locale, timeZone);
        const day = formatDate(record.startedAt, locale, timeZone).slice(5);
        return (
          <Tooltip
            title={
              <>
                <div>{full}</div>
                <div>
                  {t('requests.detail.requestId')} {record.id}
                </div>
              </>
            }
          >
            <time className="mh-log-time" dateTime={record.startedAt}>
              {clock}
              <span className="mh-log-time-date">{day}</span>
            </time>
          </Tooltip>
        );
      },
    },
    {
      title: hintLabel(t('common:field.status'), t('requests.table.statusHint')),
      key: 'status',
      width: 112,
      render: (_, record) => {
        const state = requestBusinessState(record.status);
        const technical = enumLabel('request', record.status);
        const reasonText = record.data.errorCode ? enumLabel('reason', record.data.errorCode) : null;
        const attempts = attemptCountOf(record);
        const http = record.data.httpStatus;
        const secondary = [
          http !== undefined && http > 0 ? httpText(http) : null,
          attempts !== undefined
            ? t('requests.table.attemptCount', { count: formatNumber(attempts, locale) })
            : null,
        ]
          .filter(Boolean)
          .join(' · ');
        return (
          <Tooltip title={<>{technical}{reasonText ? ` · ${reasonText}` : ''}</>}>
            <span>
              <span className="mh-log-status">
                <i className={`mh-log-dot is-${businessColor(state)}`} />
                {businessLabel(state)}
              </span>
              {secondary ? <span className="mh-log-secondary">{secondary}</span> : null}
            </span>
          </Tooltip>
        );
      },
    },
    {
      title: t('requests.table.platform'),
      key: 'platform',
      width: 124,
      render: (_, record) => {
        const platformId = record.data.platform;
        if (!platformId) return <span className="mh-log-secondary">{DASH}</span>;
        const label = isRequestPlatform(platformId)
          ? requestPlatformLabel(platformId, t)
          : platformId;
        return (
          <span className="mh-log-platform" title={label}>
            <span className="mh-log-platform-mark" aria-hidden="true">
              {label.trim().slice(0, 1).toUpperCase()}
            </span>
            <span className="mh-log-platform-name">{label}</span>
          </span>
        );
      },
    },
    {
      title: t('requests.table.keyName'),
      key: 'keyName',
      width: 128,
      render: (_, record) => {
        const name =
          record.data.keyName ||
          (record.keyId !== undefined ? keyNames.get(record.keyId) : undefined) ||
          record.data.keySnapshot?.name;
        return name ? (
          <span className="mh-log-wrap" title={name}>
            {name}
          </span>
        ) : (
          <span className="mh-log-secondary">{DASH}</span>
        );
      },
    },
    {
      title: t('common:field.model'),
      key: 'model',
      width: 150,
      render: (_, record) => {
        const modelName = record.data.model;
        const attempts = attemptsOf(record);
        const upstream = attempts[attempts.length - 1]?.data.upstreamModel;
        return modelName ? (
          <span className="mh-log-wrap" title={modelName}>
            {modelName}
            {upstream && upstream !== modelName ? (
              <span className="mh-log-secondary">→ {upstream}</span>
            ) : null}
          </span>
        ) : (
          <span className="mh-log-secondary">{DASH}</span>
        );
      },
    },
    {
      title: t('common:field.protocol'),
      key: 'protocol',
      width: 118,
      render: (_, record) => {
        const attempts = attemptsOf(record);
        const upstream = attempts[attempts.length - 1]?.data.upstreamProtocol;
        return (
          <span className="mh-log-wrap">
            {enumLabel('protocol', record.data.protocol)}
            {upstream && upstream !== record.data.protocol ? (
              <span className="mh-log-secondary">→ {enumLabel('protocol', upstream)}</span>
            ) : null}
          </span>
        );
      },
    },
    {
      title: hintLabel(t('requests.table.duration'), t('requests.table.durationHint')),
      key: 'duration',
      width: 84,
      align: 'right',
      render: (_, record) => {
        const attempts = attemptsOf(record);
        const ttft = attempts[attempts.length - 1]?.data.ttftMs;
        // FR-UI-015: only a succeeded request gets a tone; everything else stays muted.
        const tone = record.status === 'succeeded' ? toneClass(ttftTone(ttft)) : '';
        return (
          <span className="mh-log-numeric">
            <span className="mh-log-metric">{durationText(record.data.durationMs)}</span>
            {ttft !== undefined && ttft !== null ? (
              <span className={`mh-log-metric is-sub${tone}`}>
                {t('requests.table.ttft', { value: formatDurationCompact(ttft) || DASH })}
              </span>
            ) : null}
          </span>
        );
      },
    },
    {
      title: hintLabel(t('requests.table.speed'), t('requests.table.speedHint')),
      key: 'speed',
      width: 96,
      align: 'center',
      render: (_, record) => {
        const attempts = attemptsOf(record);
        const ttft = attempts[attempts.length - 1]?.data.ttftMs ?? null;
        const rate =
          record.status === 'succeeded'
            ? tokensPerSecond({
                completionTokens: record.data.usage?.completionTokens,
                durationMs: record.data.durationMs,
                ttftMs: ttft,
              })
            : null;
        const speed = formatTokensPerSecond(rate);
        const mode = record.data.stream;
        return (
          <Tooltip
            title={
              <>
                {speed ? (
                  <div>{t('requests.table.speedLabel', { value: speed })}</div>
                ) : null}
                <div>{t('requests.table.speedHint')}</div>
              </>
            }
          >
            <span className="mh-log-speed">
              <span className={`mh-log-mode-tag${mode === true ? ' is-stream' : ''}`}>
                {mode === true ? t('requests.detail.streamTrue') : t('requests.detail.streamFalse')}
              </span>
              {speed ? (
                <span className={`mh-log-metric${toneClass(speedTone(rate))}`}>{speed} tok/s</span>
              ) : (
                <span className="mh-log-metric is-dim">{DASH}</span>
              )}
            </span>
          </Tooltip>
        );
      },
    },
    {
      title: hintLabel(t('requests.table.usage'), t('requests.table.usageHint')),
      key: 'usage',
      width: 128,
      align: 'right',
      render: (_, record) => usageCell(record.data.usage),
    },
    {
      title: hintLabel(t('requests.table.groupRate'), t('requests.table.groupRateHint')),
      key: 'groupRate',
      width: 106,
      align: 'right',
      render: (_, record) => {
        const rate = requestGroupRate(attemptsOf(record));
        if (rate == null) return <span className="mh-log-metric is-dim">{DASH}</span>;
        const policy = record.data.keySnapshot;
        const status = groupRateStatus(rate, policy);
        const tone = status === 'within' ? 'good' : status === 'above' || status === 'below' ? 'bad' : '';
        const labels = {
          below: t('requests.table.groupRateBelow'),
          above: t('requests.table.groupRateAbove'),
          within: t('requests.table.groupRateWithin'),
          unlimited: t('requests.table.groupRateUnlimited'),
          unknown: t('requests.table.groupRateUnknown'),
        };
        return (
          <Tooltip title={t('requests.table.groupRateLimits', {
            min: formatRate(policy?.minRate, locale),
            max: formatRate(policy?.maxRate, locale),
          })}>
            <span className="mh-log-numeric">
              <span className={`mh-log-metric${toneClass(tone)}`}>{formatRate(rate, locale)}×</span>
              <span className={`mh-log-metric is-sub${toneClass(tone)}`}>{labels[status]}</span>
            </span>
          </Tooltip>
        );
      },
    },
    {
      title: hintLabel(t('requests.table.localQuota'), t('requests.table.localQuotaHint')),
      key: 'quota',
      width: 124,
      align: 'right',
      render: (_, record) => (
        <span className="mh-log-numeric">
          <Tooltip title={record.upstreamActualCostUsd ? `${record.upstreamActualCostUsd} USD` : undefined}>
            {formatUsd(record.upstreamActualCostUsd, locale)}
          </Tooltip>
          <span className="mh-log-secondary">
            {t('requests.table.localQuotaShort', {
              value: formatMicro(record.settledMicro, locale),
              reserved: formatMicro(record.reservedMicro, locale),
            })}
          </span>
        </span>
      ),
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
    { value: 'yesterday', label: t('requests.filters.timeYesterday') },
    { value: '7d', label: t('requests.filters.time7d') },
    { value: '30d', label: t('requests.filters.time30d') },
    { value: 'month', label: t('requests.filters.timeMonth') },
    { value: 'all', label: t('requests.filters.timePresetAll') },
    { value: 'custom', label: t('requests.filters.timeCustom') },
  ];

  const timeLabel = timePreset
    ? timeOptions.find((option) => option.value === timePreset)?.label
    : undefined;
  const platformOptions: Array<{ value: string; label: string }> = [
    { value: 'all', label: t('requests.filters.allPlatforms') },
    ...REQUEST_PLATFORM_DEFS.map((option) => ({
      value: option.value,
      label: requestPlatformLabel(option.value, t),
    })),
  ];

  const filterTags: Array<{ key: string; label: string; onClose: () => void }> = [];
  if (timePreset) {
    const range = timePreset === 'custom' ? ` (${fromDay ?? DASH} ~ ${toDay ?? DASH})` : '';
    filterTags.push({
      key: 'time',
      label: `${t('requests.filters.time')}: ${timeLabel ?? timePreset}${range}`,
      onClose: clearTimeFilter,
    });
  }
  for (const value of statusValues.filter((item) => !invalidStatusValues.includes(item))) {
    filterTags.push({
      key: `status:${value}`,
      label: `${t('common:field.status')}: ${enumLabel('request', value)}`,
      onClose: () => {
        const next = statusValues.filter((item) => item !== value);
        applyFilters({ status: next.length > 0 ? next.join(',') : undefined, reason: undefined });
      },
    });
  }
  if (platform) {
    filterTags.push({
      key: 'platform',
      label: `${t('requests.filters.platform')}: ${requestPlatformLabel(platform, t)}`,
      onClose: () => applyFilters({ platform: undefined }),
    });
  }
  if (model) {
    filterTags.push({
      key: 'model',
      label: `${t('common:field.model')}: ${model}`,
      onClose: () => applyFilters({ model: undefined }),
    });
  }
  if (keyId !== undefined) {
    filterTags.push({
      key: 'keyId',
      label: `${t('requests.filters.key')}: ${
        keyNames.get(keyId) ?? t('requests.filters.keyFallback', { id: keyId })
      }`,
      onClose: () => applyFilters({ keyId: undefined }),
    });
  }
  if (switched !== undefined) {
    filterTags.push({
      key: 'switched',
      label: `${t('requests.filters.switched')}: ${
        switched ? t('requests.filters.switchedTrue') : t('requests.filters.switchedFalse')
      }`,
      onClose: () => applyFilters({ switched: undefined }),
    });
  }
  if (reason) {
    filterTags.push({
      key: 'reason',
      label: `${t('requests.filters.reason')}: ${enumLabel('reason', reason)}`,
      onClose: () => applyFilters({ reason: undefined }),
    });
  }

  const updated =
    listQuery.dataUpdatedAt > 0
      ? t('requests.summary.updated', {
          time: formatShortTime(new Date(listQuery.dataUpdatedAt).toISOString(), locale, timeZone),
        })
      : undefined;

  const tableTheme = useMemo(
    () => ({
      components: {
        Table: {
          headerBg: tokens.bgSunken,
          headerColor: tokens.textTertiary,
          borderColor: tokens.borderSubtle,
          rowHoverBg: tokens.bgSunken,
          cellPaddingBlockSM: 5,
          cellPaddingInlineSM: 6,
          cellFontSizeSM: 11,
          headerSplitColor: tokens.borderSubtle,
          headerBorderRadius: 0,
        },
      },
    }),
    [tokens],
  );

  const advancedFilterCount =
    (model ? 1 : 0) + (keyId !== undefined ? 1 : 0) + (switched !== undefined ? 1 : 0);

  const advancedFilters = (
    <Flex vertical gap="middle" className="mh-log-filter-popover">
      <label className="mh-log-pop-field">
        <span>{t('common:field.model')}</span>
        <Input.Search
          allowClear
          className="w-full"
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
      </label>
      <label className="mh-log-pop-field">
        <span>{t('requests.filters.key')}</span>
        <Select<number>
          allowClear
          showSearch
          optionFilterProp="label"
          className="w-full"
          value={keyId}
          loading={keysQuery.isLoading}
          placeholder={t('requests.filters.all')}
          aria-label={t('requests.filters.key')}
          options={keyOptions}
          onChange={(value?: number) =>
            applyFilters({ keyId: value === undefined ? undefined : String(value) })
          }
        />
      </label>
      <label className="mh-log-pop-field">
        <span>{t('requests.filters.switched')}</span>
        <Select<string>
          className="w-full"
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
      </label>
    </Flex>
  );

  const total = listQuery.data?.total ?? 0;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    setPaging(Math.min(Math.max(1, parsed), pageCount), pageSize);
  };
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };
  const resultCount = summaryQuery.data?.total ?? listQuery.data?.total;
  const resultCountLabel =
    resultCount === undefined
      ? DASH
      : t('requests.toolbar.count', { count: formatNumber(resultCount, locale) });

  return (
    <Flex vertical gap="middle" className="mh-log-page">
      {/* FR-UX-001: the shell breadcrumb already names the page, so the content area starts
          with the filters; the state tag sits in the shell utility bar and the column picker
          and refresh stay with the filters they act on (right end of the filter row). */}
      <PageToolbar>
        {headerState ? <Tag color={headerState.color}>{t(headerState.key)}</Tag> : null}
      </PageToolbar>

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

      <section className="mh-log-workspace">
      <section className="mh-log-filters mh-log-toolbar-card">
        <div className="mh-log-toolbar">
          <Segmented<TimePreset | 'all'>
            size="small"
            className="mh-log-time-seg"
            value={timePreset ?? 'all'}
            aria-label={t('requests.filters.time')}
            options={timeOptions}
            onChange={(value) => changeTimePreset(value === 'all' ? undefined : value)}
          />
          <Select<string[]>
            mode="multiple"
            size="small"
            maxTagCount="responsive"
            className="mh-log-tool-select mh-log-tool-status"
            value={statusValues.filter((value) => !invalidStatusValues.includes(value))}
            placeholder={t('requests.filters.allStatuses')}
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
          <Select<string>
            showSearch
            size="small"
            optionFilterProp="label"
            className="mh-log-tool-select mh-log-tool-platform"
            value={platform ?? 'all'}
            aria-label={t('requests.filters.platform')}
            options={platformOptions}
            onChange={(value) =>
              applyFilters({ platform: value === 'all' ? undefined : value })
            }
          />
          <Popover
            trigger="click"
            placement="bottomLeft"
            arrow={false}
            content={advancedFilters}
          >
            <Button
              size="small"
              className={`mh-log-filter-trigger${advancedFilterCount > 0 ? ' is-active' : ''}`}
              icon={<FilterOutlined />}
            >
              {advancedFilterCount > 0
                ? t('requests.filters.filterActive', { count: advancedFilterCount })
                : t('requests.filters.filter')}
            </Button>
          </Popover>
          {timePreset === 'custom' && (
            <DatePicker.RangePicker
              allowEmpty={[true, true]}
              size="small"
              className="mh-log-tool-date"
              value={rangeValue}
              format="YYYY-MM-DD"
              placeholder={[t('requests.filters.fromDate'), t('requests.filters.toDate')]}
              onChange={changeCustomRange}
            />
          )}
          <div className="mh-log-toolbar-right">
            <Tooltip title={updated ?? t('requests.toolbar.countHint')}>
              <span className="mh-log-count-pill">{resultCountLabel}</span>
            </Tooltip>
            {requestColumns.control}
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={busy}
              disabled={busy}
              onClick={() => void refresh()}
            >
              {t('common:action.refresh')}
            </Button>
          </div>
        </div>

        {filterTags.length > 0 && (
          <div className="mh-log-toolbar-chips">
            <div className="mh-log-filter-tags">
              {filterTags.map((tag) => (
                <Tag key={tag.key} closable className="mh-log-filter-tag" onClose={tag.onClose}>
                  {tag.label}
                </Tag>
              ))}
            </div>
            <Button
              type="link"
              size="small"
              disabled={!hasActiveFilters || busy}
              onClick={clearFilters}
            >
              {t('common:action.clearFilters')}
            </Button>
          </div>
        )}

        {(dateRangeInvalid || keysQuery.isError || statusInvalid || platformInvalid) && (
          <Flex vertical gap="small" className="mh-log-toolbar-errors">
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
                  <Button
                    size="small"
                    onClick={() => applyFilters({ status: undefined, reason: undefined })}
                  >
                    {t('common:action.clearFilters')}
                  </Button>
                }
              />
            ) : null}
            {platformInvalid ? (
              <Alert
                type="error"
                showIcon
                message={t('requests.filters.platformInvalidTitle')}
                description={t('requests.filters.platformInvalidDescription', {
                  value: platformRaw ?? '',
                })}
                action={
                  <Button
                    size="small"
                    onClick={() => applyFilters({ platform: undefined })}
                  >
                    {t('common:action.clearFilters')}
                  </Button>
                }
              />
            ) : null}
          </Flex>
        )}
      </section>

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

      <section className="mh-log-table-panel">
        <RequestSummaryBar
          summary={summaryQuery.data}
          loading={summaryQuery.isLoading}
          disabled={busy}
          activeStatus={statusValues}
          activeModel={model}
          activeReason={reason}
          updated={updated}
          onStatusClick={toggleStatus}
          onModelClick={toggleModel}
          onReasonClick={toggleReason}
        />
        <div className="mh-log-table-scroll" ref={tableScrollRef}>
          <ConfigProvider theme={tableTheme}>
            <Table<RequestRecord>
              className="mh-log-table"
              rowKey="id"
              size="small"
              tableLayout="fixed"
              loading={listQuery.isFetching}
              columns={requestColumns.columns}
              dataSource={listQuery.data?.items ?? []}
              scroll={{ x: 1260, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
              rowClassName={(record) =>
                `mh-log-row${record.id === requestId ? ' is-selected' : ''}`
              }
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
              pagination={false}
            />
          </ConfigProvider>
        </div>
        <div className="mh-log-table-footer">
          <span className="mh-log-table-footer-summary">
            {total > 0
              ? t('requests.footer.summary', {
                  total: formatNumber(total, locale),
                  start: formatNumber(rangeStart, locale),
                  end: formatNumber(rangeEnd, locale),
                })
              : t('requests.footer.empty', { total: formatNumber(0, locale) })}
          </span>
          <div className="mh-log-table-footer-controls">
            <span className="mh-log-page-size">
              <span>{t('requests.footer.pageSizePrefix')}</span>
              <Select<number>
                size="small"
                className="mh-log-page-size-select"
                value={pageSize}
                aria-label={t('requests.footer.pageSizeAria')}
                options={PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
                onChange={(nextSize) => setPaging(1, nextSize)}
              />
              <span>{t('requests.footer.pageSizeSuffix')}</span>
            </span>
            <span className="mh-log-page-jump-wrap">
              <span>{t('requests.footer.jumpPrefix')}</span>
              <InputNumber
                size="small"
                controls={false}
                className="mh-log-page-jump"
                min={1}
                max={pageCount}
                value={jumpDraft === '' ? null : Number(jumpDraft)}
                aria-label={t('requests.footer.jumpAria')}
                onChange={(value) => setJumpDraft(value === null || value === undefined ? '' : String(value))}
                onPressEnter={submitJump}
              />
              <span>{t('requests.footer.jumpSuffix')}</span>
            </span>
            <Button
              size="small"
              disabled={safePage <= 1 || busy || total === 0}
              onClick={() => goToPage(safePage - 1)}
            >
              {t('requests.footer.prev')}
            </Button>
            <Button
              size="small"
              disabled={safePage >= pageCount || busy || total === 0}
              onClick={() => goToPage(safePage + 1)}
            >
              {t('requests.footer.next')}
            </Button>
            <span className="mh-log-page-indicator">
              {t('requests.footer.pageIndicator', {
                page: formatNumber(safePage, locale),
                pages: formatNumber(pageCount, locale),
              })}
            </span>
          </div>
        </div>
      </section>
      </section>

      <details className="mh-log-notes">
        <summary>{t('requests.notes.title')}</summary>
        <ul>
          <li>{t('requests.notes.click')}</li>
          <li>{t('requests.notes.status')}</li>
          <li>{t('requests.notes.platform')}</li>
          <li>{t('requests.notes.usage')}</li>
          <li>{t('requests.notes.quota')}</li>
          <li>{t('requests.notes.filters')}</li>
        </ul>
      </details>

      {requestId !== undefined && <RequestDetailDrawer requestId={requestId} onClose={closeDetail} />}
    </Flex>
  );
}
