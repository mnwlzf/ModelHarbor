import { Alert, Space, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import type { SyncResponse } from '@/api/types';

interface SyncResultAlertProps {
  result: SyncResponse;
  onClose?: () => void;
}

// FR-UP-020 / FR-UI-007: report partial success by counts. The upstream error
// text in SyncResult.error is only used to detect failure, never rendered.
export function SyncResultAlert({ result, onClose }: SyncResultAlertProps) {
  const { t } = useTranslation(['upstream', 'common']);
  const failedResults = result.results.filter((item) => item.error);
  const hasFailures = result.failed > 0 || failedResults.length > 0;
  const failedTargets = failedResults.map(
    (item) =>
      [item.siteName, item.accountName, item.tokenName].filter(Boolean).join(' / ') ||
      `#${item.tokenId}`,
  );

  return (
    <Alert
      type={hasFailures ? 'warning' : 'success'}
      showIcon
      closable={onClose !== undefined}
      onClose={onClose}
      message={hasFailures ? t('sync.result.partial') : t('sync.result.success')}
      description={
        <Space direction="vertical" size={4}>
          <Typography.Text>
            {t('sync.result.summary', { total: result.total, failed: result.failed })}
          </Typography.Text>
          {failedTargets.length > 0 ? (
            <Space direction="vertical" size={2}>
              {failedTargets.map((target, index) => (
                <Typography.Text key={`${target}-${index}`}>
                  {t('sync.result.failedItem', { target })}
                </Typography.Text>
              ))}
            </Space>
          ) : null}
        </Space>
      }
    />
  );
}
