import { Alert, Space, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import type { SyncResponse } from '@/api/types';
import { codeText } from '@/lib/errors';
import { formatNumber } from '@/lib/format';
import { upstreamLocale } from './shared';

interface SyncResultAlertProps {
  result: SyncResponse;
  onClose?: () => void;
}

// FR-UP-020 / FR-UI-007: report partial success by counts. Upstream error text is only
// used to detect failure; stable codes are localized through errors.json and unknown
// codes stay visible as codes. M4 adds the account-level management sync summary.
export function SyncResultAlert({ result, onClose }: SyncResultAlertProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const failedResults = (result.results ?? []).filter((item) => item.error);
  const management = result.management ?? [];
  const failedAccounts = management.filter((item) => !item.ok);
  const hasFailures = result.failed > 0 || failedResults.length > 0 || failedAccounts.length > 0;  const failedTargets = failedResults.map((item) => ({
    target:
      [item.siteName, item.accountName, item.tokenName].filter(Boolean).join(' / ') ||
      `#${item.tokenId}`,
    reason: item.error ? codeText(item.error) : t('sync.result.unknownReason'),
  }));
  const warning = (result.warning ?? '').trim();
  const warningKey = `errors:${warning}`;
  const warningText = warning
    ? i18n.exists(warningKey)
      ? i18n.t(warningKey)
      : t('sync.result.warning')
    : '';

  return (
    <Alert
      type={hasFailures ? 'warning' : 'success'}
      showIcon
      closable={onClose !== undefined}
      onClose={onClose}
      message={hasFailures ? t('sync.result.partial') : t('sync.result.success')}
      description={
        <Space direction="vertical" size={4}>
          {result.total > 0 || failedTargets.length > 0 ? (
            <Typography.Text>
              {t('sync.result.summary', { total: result.total, failed: result.failed })}
            </Typography.Text>
          ) : null}
          {failedTargets.length > 0 ? (
            <Space direction="vertical" size={2}>
              {failedTargets.map((item, index) => (
                <Typography.Text key={`${item.target}-${index}`}>
                  {t('sync.result.failedItem', { target: item.target, reason: item.reason })}
                </Typography.Text>
              ))}
            </Space>
          ) : null}
          {management.length > 0 ? (
            <Space direction="vertical" size={2}>
              <Typography.Text strong>{t('sync.result.managementTitle')}</Typography.Text>
              <Typography.Text>
                {t('sync.result.accountSummary', {
                  synced: formatNumber(management.length - failedAccounts.length, locale),
                  failed: formatNumber(failedAccounts.length, locale),
                })}
              </Typography.Text>
              {management.map((item) =>
                item.ok ? (
                  <Typography.Text key={`management-ok-${item.accountId}`}>
                    {t('sync.result.accountOk', {
                      name: item.name || `#${formatNumber(item.accountId, locale)}`,
                      imported: formatNumber(item.importedTokens, locale),
                      confirmed: formatNumber(item.billingConfirmed, locale),
                      billingFailed: formatNumber(item.billingFailed, locale),
                    })}
                  </Typography.Text>
                ) : (
                  <Typography.Text key={`management-failed-${item.accountId}`}>
                    {t('sync.result.accountFailed', {
                      name: item.name || `#${formatNumber(item.accountId, locale)}`,
                      reason: item.error ? codeText(item.error) : t('sync.result.unknownReason'),
                    })}
                  </Typography.Text>
                ),
              )}
            </Space>
          ) : null}
          {warningText ? <Typography.Text type="warning">{warningText}</Typography.Text> : null}
        </Space>
      }
    />
  );
}
