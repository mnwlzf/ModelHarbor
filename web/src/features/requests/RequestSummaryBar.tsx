import { Button, Card, Col, Flex, Row, Space, Tooltip, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import type { RequestSummary } from '@/api/types';
import { DASH, formatNumber, formatPercentFloor } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { MetricCard } from '../cost/report-parts';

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
      })).sort((a, b) => b.count - a.count || a.key.localeCompare(b.key))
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

  const renderChips = (items: ChipItem[]) =>
    items.length === 0 ? (
      <Typography.Text type="secondary">{t('requests.summary.noItems')}</Typography.Text>
    ) : (
      <Space wrap size="small">
        {items.map((item) => (
          <Button
            key={item.key}
            size="small"
            shape="round"
            type={item.active ? 'primary' : 'default'}
            aria-pressed={item.active}
            disabled={disabled || loading}
            onClick={item.onClick}
          >
            {t('requests.summary.chip', {
              label: item.label,
              count: formatNumber(item.count, locale),
            })}
          </Button>
        ))}
      </Space>
    );

  const renderGroup = (label: string, hint: string, items: ChipItem[]) => (
    <Space direction="vertical" size={4}>
      <Typography.Text strong>
        <Tooltip title={hint}>{label}</Tooltip>
      </Typography.Text>
      {renderChips(items)}
    </Space>
  );

  return (
    <Card size="small" title={t('requests.summary.title')}>
      {/* FR-FE-006: vertical stacking uses Flex, not a shrinking Space. */}
      <Flex vertical gap="middle">
        <Row gutter={[12, 12]}>
          {stats.map((stat) => (
            <Col key={stat.key} xs={24} sm={12} md={8} xl={4}>
              <MetricCard
                loading={loading}
                label={stat.label}
                hint={stat.hint}
                value={stat.value}
                note={stat.note}
              />
            </Col>
          ))}
        </Row>
        {summary && summary.total > 0 && (
          <Row gutter={[16, 16]}>
            <Col xs={24} lg={8}>
              {renderGroup(t('requests.summary.statusGroup'), t('requests.summary.statusHint'), statusChips)}
            </Col>
            <Col xs={24} lg={8}>
              {renderGroup(t('requests.summary.modelGroup'), t('requests.summary.modelHint'), modelChips)}
            </Col>
            <Col xs={24} lg={8}>
              {renderGroup(t('requests.summary.reasonGroup'), t('requests.summary.reasonHint'), reasonChips)}
            </Col>
          </Row>
        )}
        {summary && summary.total === 0 && (
          <Typography.Text type="secondary">{t('requests.summary.empty')}</Typography.Text>
        )}
      </Flex>
    </Card>
  );
}
