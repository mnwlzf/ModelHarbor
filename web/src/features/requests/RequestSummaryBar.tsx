import { Tooltip } from 'antd';
import { useTranslation } from 'react-i18next';
import type { RequestSummary } from '@/api/types';
import { DASH, formatNumber, formatPercentFloor } from '@/lib/format';
import { enumLabel } from '@/lib/status';

// FR-UI-015 请求日志：流量概览条（总数、成功率、切换、Token、平均耗时）与可点筛选标签。
// FR-RT-036 概览 Token 合计只累加上游实报值；未报告不按 0 计入。
// 后端 summary 当前没有 P50 与 timeline：这里只展示平均值，不伪造分位数或时间分布。

const REQUEST_STATUSES = ['running', 'succeeded', 'failed', 'outcome_unknown', 'cancelled'] as const;

interface RequestSummaryBarProps {
  summary?: RequestSummary;
  loading: boolean;
  disabled?: boolean;
  activeStatus?: string[];
  activeModel?: string;
  activeReason?: string;
  updated?: string;
  onStatusClick: (status: string) => void;
  onModelClick: (model: string) => void;
  onReasonClick: (reason: string) => void;
}

interface StatItem {
  key: string;
  label: string;
  hint: string;
  value: string;
  note?: string;
}

interface ChipItem {
  key: string;
  label: string;
  count: number;
  active: boolean;
  onClick: () => void;
}

export default function RequestSummaryBar({
  summary,
  loading,
  disabled,
  activeStatus,
  activeModel,
  activeReason,
  updated,
  onStatusClick,
  onModelClick,
  onReasonClick,
}: RequestSummaryBarProps) {
  const { t, i18n } = useTranslation(['traffic', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';

  const byStatus = summary?.byStatus ?? {};
  const succeeded = byStatus.succeeded ?? 0;
  const failed = byStatus.failed ?? 0;
  const outcomeUnknown = byStatus.outcome_unknown ?? 0;
  const finished = succeeded + failed + outcomeUnknown;
  const usageKnown = summary?.usageKnown ?? 0;
  const usageMissing = summary ? Math.max(0, summary.total - usageKnown) : 0;
  // usageKnown=0 时后端的 inputTokens/outputTokens 只是空求和；按“未知”展示，不当作 0。
  const usageInput = summary && usageKnown > 0 ? formatNumber(summary.inputTokens, locale) : DASH;
  const usageOutput = summary && usageKnown > 0 ? formatNumber(summary.outputTokens, locale) : DASH;

  const stats: StatItem[] = [
    {
      key: 'total',
      label: t('requests.summary.total'),
      hint: t('requests.summary.totalHint'),
      value: summary ? formatNumber(summary.total, locale) : DASH,
    },
    {
      key: 'successRate',
      label: t('requests.summary.successRate'),
      hint: t('requests.summary.successRateHint'),
      value: summary ? formatPercentFloor(succeeded, finished, locale) : DASH,
      note: summary
        ? finished > 0
          ? t('requests.summary.successRateNote', {
              succeeded: formatNumber(succeeded, locale),
              failed: formatNumber(failed, locale),
              unknown: formatNumber(outcomeUnknown, locale),
            })
          : t('requests.summary.noFinished')
        : undefined,
    },
    {
      key: 'switched',
      label: t('requests.summary.switched'),
      hint: t('requests.summary.switchedHint'),
      value: summary ? formatNumber(summary.switched, locale) : DASH,
      note:
        summary && summary.total > 0
          ? t('requests.summary.switchedNote', {
              rate: formatPercentFloor(summary.switched, summary.total, locale),
            })
          : undefined,
    },
    {
      key: 'tokens',
      label: t('requests.summary.tokens'),
      hint: t('requests.summary.tokensHint'),
      value: summary && usageKnown > 0 ? formatNumber(summary.inputTokens + summary.outputTokens, locale) : DASH,
      note: summary
        ? t('requests.summary.tokensNote', {
            known: formatNumber(usageKnown, locale),
            missing: formatNumber(usageMissing, locale),
            input: usageInput,
            output: usageOutput,
          })
        : undefined,
    },
    {
      key: 'averageDuration',
      label: t('requests.summary.averageDuration'),
      hint: t('requests.summary.averageDurationHint'),
      value:
        summary && summary.total > 0
          ? t('requests.value.milliseconds', { value: formatNumber(summary.durationMs, locale) })
          : DASH,
      note: summary && summary.total > 0 ? t('requests.summary.averageDurationNote') : undefined,
    },
  ];

  const statusChips: ChipItem[] = summary
    ? REQUEST_STATUSES.map((status) => ({
        key: status,
        label: enumLabel('request', status),
        count: byStatus[status] ?? 0,
        active: activeStatus?.includes(status) ?? false,
        onClick: () => onStatusClick(status),
      }))
        .filter((item) => item.count > 0)
        .sort((a, b) => b.count - a.count || a.key.localeCompare(b.key))
    : [];

  const modelChips: ChipItem[] = summary
    ? Object.entries(summary.models)
        .filter(([name, count]) => name.trim() !== '' && count > 0)
        .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
        .slice(0, 5)
        .map(([model, count]) => ({
          key: model,
          label: model,
          count,
          active: activeModel === model,
          onClick: () => onModelClick(model),
        }))
    : [];

  const reasonChips: ChipItem[] = summary
    ? Object.entries(summary.reasons)
        .filter(([reason, count]) => reason.trim() !== '' && count > 0)
        .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
        .slice(0, 5)
        .map(([reason, count]) => ({
          key: reason,
          label: enumLabel('reason', reason),
          count,
          active: activeReason === reason,
          onClick: () => onReasonClick(reason),
        }))
    : [];

  const groups = [
    {
      key: 'status',
      label: t('requests.summary.statusGroup'),
      hint: t('requests.summary.statusHint'),
      items: statusChips,
    },
    {
      key: 'model',
      label: t('requests.summary.modelGroup'),
      hint: t('requests.summary.modelHint'),
      items: modelChips,
    },
    {
      key: 'reason',
      label: t('requests.summary.reasonGroup'),
      hint: t('requests.summary.reasonHint'),
      items: reasonChips,
    },
  ].filter((group) => group.items.length > 0);

  const renderGroup = (group: (typeof groups)[number]) => (
    <div key={group.key} className="mh-log-quickgroup">
      <Tooltip title={group.hint}>
        <span className="mh-log-quicklabel">{group.label}</span>
      </Tooltip>
      {group.items.map((item) => (
        <button
          key={item.key}
          type="button"
          className={`mh-log-chip${item.active ? ' is-active' : ''}`}
          aria-pressed={item.active}
          disabled={disabled || loading}
          onClick={item.onClick}
        >
          <span>{item.label}</span>
          <span className="mh-log-chip-count">{formatNumber(item.count, locale)}</span>
        </button>
      ))}
    </div>
  );

  return (
    <>
      <div className={`mh-log-statbar${loading && !summary ? ' is-loading' : ''}`}>
        {stats.map((stat) => (
          <Tooltip key={stat.key} title={stat.hint}>
            <span className="mh-log-stat">
              <span>{stat.label}</span>
              <b className="mh-log-stat-value">{stat.value}</b>
              {stat.note ? <span className="mh-log-stat-note">{stat.note}</span> : null}
            </span>
          </Tooltip>
        ))}
        {updated ? <span className="mh-log-statbar-meta">{updated}</span> : null}
      </div>
      {groups.length > 0 ? <div className="mh-log-quickfilters">{groups.map(renderGroup)}</div> : null}
    </>
  );
}
