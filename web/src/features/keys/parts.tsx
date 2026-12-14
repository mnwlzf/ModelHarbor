import { Alert, Button, Flex, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { useTranslation } from 'react-i18next';
import type { KeyPolicy, KeyPreview, KeyPreviewHidden, SourcesSummary } from '@/api/types';
import { errorText, requestIdOf } from '@/lib/errors';
import { DASH, formatMicro, formatNumber, formatRate } from '@/lib/format';
import { businessColor, businessLabel, enumLabel } from '@/lib/status';
import {
  isPreviewRejection,
  isSourceRestricted,
  keyBusinessState,
  keyStatusDetail,
  scopeOf,
} from './helpers';

interface ErrorDetailProps {
  error: unknown;
}

// FR-I18N-006: localise by stable code, keep the request ID for support.
export function ErrorDetail({ error }: ErrorDetailProps) {
  const { t } = useTranslation(['keys', 'common']);
  const requestId = requestIdOf(error);
  return (
    <Flex vertical gap="small">
      <Typography.Text>{errorText(error)}</Typography.Text>
      {requestId ? (
        <Typography.Text type="secondary">
          {t('common:api.requestId')}: {requestId}
        </Typography.Text>
      ) : null}
    </Flex>
  );
}

interface KeyStatusTagProps {
  policy: KeyPolicy;
}

// FR-UI-003: main column only uses the four business state words; the
// technical revoked/expired detail lives in the tooltip.
export function KeyStatusTag({ policy }: KeyStatusTagProps) {
  const { t } = useTranslation(['keys', 'common']);
  const state = keyBusinessState(policy);
  const detail = keyStatusDetail(policy);
  const title =
    detail === 'revoked'
      ? t('status.detail.revoked')
      : detail === 'expired'
        ? t('status.detail.expired')
        : detail === 'disabled'
          ? t('status.detail.disabled')
          : t('status.detail.available');
  return (
    <Tooltip title={title}>
      <Tag color={businessColor(state)}>{businessLabel(state)}</Tag>
    </Tooltip>
  );
}

interface ModelScopeSummaryProps {
  policy: KeyPolicy;
}

export function ModelScopeSummary({ policy }: ModelScopeSummaryProps) {
  const { t } = useTranslation(['keys', 'common']);
  const scope = scopeOf(policy);
  if (scope.mode === 'all') {
    return (
      <Typography.Text>
        {scope.exclude.length > 0
          ? t('list.models.allWithExclude', { count: scope.exclude.length })
          : t('list.models.all')}
      </Typography.Text>
    );
  }
  return (
    <Typography.Text>
      {scope.exclude.length > 0
        ? t('list.models.allowWithExclude', {
            allow: scope.allow.length,
            exclude: scope.exclude.length,
          })
        : t('list.models.allow', { count: scope.allow.length })}
    </Typography.Text>
  );
}

interface SourceScopeSummaryProps {
  policy: KeyPolicy;
  summary: SourcesSummary | undefined;
}

export function SourceScopeSummary({ policy, summary }: SourceScopeSummaryProps) {
  const { t } = useTranslation(['keys', 'common']);
  if (!isSourceRestricted(policy)) {
    return <Typography.Text type="secondary">{t('list.sources.unrestricted')}</Typography.Text>;
  }
  return (
    <Typography.Text>
      {t('list.sources.summary', {
        sites: summary ? summary.sites : DASH,
        accounts: summary ? summary.accounts : DASH,
        tokens: summary ? summary.tokens : DASH,
      })}
    </Typography.Text>
  );
}

interface RateWindowTextProps {
  minRate: number | null | undefined;
  maxRate: number | null | undefined;
  locale: string;
}

export function RateWindowText({ minRate, maxRate, locale }: RateWindowTextProps) {
  const { t } = useTranslation(['keys', 'common']);
  if (minRate === null || minRate === undefined) {
    if (maxRate === null || maxRate === undefined) {
      return <Typography.Text type="secondary">{t('list.limits.rateAny')}</Typography.Text>;
    }
  }
  return (
    <Typography.Text>
      {t('list.limits.rateWindow', {
        min: formatRate(minRate, locale),
        max: formatRate(maxRate, locale),
      })}
    </Typography.Text>
  );
}

interface RateLimitsTextProps {
  maxRpm: number;
  maxInflight: number;
  locale: string;
}

export function RateLimitsText({ maxRpm, maxInflight, locale }: RateLimitsTextProps) {
  const { t } = useTranslation(['keys', 'common']);
  return (
    <Typography.Text type="secondary">
      {t('list.limits.rpmInflight', {
        rpm: maxRpm === 0 ? t('list.limits.unlimited') : formatNumber(maxRpm, locale),
        inflight: maxInflight === 0 ? t('list.limits.unlimited') : formatNumber(maxInflight, locale),
      })}
    </Typography.Text>
  );
}

interface BudgetSummaryProps {
  budgetMicro: number | null;
  maxRequestMicro: number | null;
  locale: string;
}

export function BudgetSummary({ budgetMicro, maxRequestMicro, locale }: BudgetSummaryProps) {
  const { t } = useTranslation(['keys', 'common']);
  return (
    <Flex vertical gap="small">
      <Typography.Text>
        {t('list.budget.budget', { value: formatMicro(budgetMicro, locale) })}
      </Typography.Text>
      <Typography.Text type="secondary">
        {t('list.budget.maxRequest', { value: formatMicro(maxRequestMicro, locale) })}
      </Typography.Text>
    </Flex>
  );
}

interface PreviewErrorAlertProps {
  error: unknown;
  onRetry?: () => void;
}

// FR-DK-033: a 4xx is the server rejecting the draft; only network/5xx means
// the preview service itself is unavailable.
export function PreviewErrorAlert({ error, onRetry }: PreviewErrorAlertProps) {
  const { t } = useTranslation(['keys', 'common']);
  const rejection = isPreviewRejection(error);
  return (
    <Alert
      type={rejection ? 'error' : 'warning'}
      showIcon
      message={rejection ? t('preview.rejectedTitle') : t('preview.unavailable')}
      description={<ErrorDetail error={error} />}
      action={
        onRetry ? (
          <Button size="small" onClick={onRetry}>
            {t('common:action.retry')}
          </Button>
        ) : undefined
      }
    />
  );
}

// The backend currently emits one free-form warning shape (FR-DK-015); translate
// that known shape and fall back to the supplied detail for future warnings.
const NO_MATCH_WARNING =
  /^\u89c4\u5219\u300c(.+)\u300d\u5f53\u524d\u6ca1\u6709\u547d\u4e2d\u4efb\u4f55\u6a21\u578b$/;

interface PreviewWarningsProps {
  warnings: string[];
}

export function PreviewWarnings({ warnings }: PreviewWarningsProps) {
  const { t } = useTranslation(['keys', 'common']);
  if (warnings.length === 0) return null;
  const known: string[] = [];
  let unknownCount = 0;
  for (const warning of warnings) {
    const match = NO_MATCH_WARNING.exec(warning);
    if (match) known.push(match[1]);
    else unknownCount += 1;
  }
  return (
    <Flex vertical gap="small">
      {known.map((rule, index) => (
        <Alert
          key={`${index}-${rule}`}
          type="warning"
          showIcon
          message={t('preview.warningNoMatch', { rule })}
        />
      ))}
      {unknownCount > 0 ? (
        <Alert
          type="warning"
          showIcon
          message={t('preview.warningGeneric', { count: unknownCount })}
        />
      ) : null}
    </Flex>
  );
}

interface PreviewResultProps {
  preview: KeyPreview;
}

export function PreviewResult({ preview }: PreviewResultProps) {
  const { t } = useTranslation(['keys', 'common']);
  const columns: TableColumnsType<KeyPreviewHidden> = [
    { title: t('preview.table.model'), dataIndex: 'model', key: 'model' },
    {
      title: t('preview.table.reason'),
      dataIndex: 'reason',
      key: 'reason',
      render: (reason: string) => enumLabel('previewReason', reason),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <Flex gap="middle" wrap>
        <Typography.Text strong>
          {t('preview.visibleCount', { count: preview.visible.length })}
        </Typography.Text>
        <Typography.Text strong>
          {t('preview.hiddenCount', { count: preview.hidden.length })}
        </Typography.Text>
        {preview.warnings.length > 0 ? (
          <Typography.Text strong>
            {t('preview.warningCount', { count: preview.warnings.length })}
          </Typography.Text>
        ) : null}
      </Flex>
      <Flex vertical gap="small">
        <Typography.Text strong>{t('preview.visibleTitle')}</Typography.Text>
        {preview.visible.length > 0 ? (
          <Flex wrap gap="small">
            {preview.visible.map((name) => (
              <Tag key={name}>{name}</Tag>
            ))}
          </Flex>
        ) : (
          <Typography.Text type="secondary">{t('preview.visibleEmpty')}</Typography.Text>
        )}
      </Flex>
      <Flex vertical gap="small">
        <Typography.Text strong>{t('preview.hiddenTitle')}</Typography.Text>
        {preview.hidden.length > 0 ? (
          <Table<KeyPreviewHidden>
            size="small"
            rowKey="model"
            columns={columns}
            dataSource={preview.hidden}
            pagination={false}
            scroll={{ y: 200 }}
          />
        ) : (
          <Typography.Text type="secondary">{t('preview.hiddenEmpty')}</Typography.Text>
        )}
      </Flex>
      {preview.warnings.length > 0 ? (
        <Flex vertical gap="small">
          <Typography.Text strong>{t('preview.warningsTitle')}</Typography.Text>
          <PreviewWarnings warnings={preview.warnings} />
        </Flex>
      ) : null}
    </Flex>
  );
}
