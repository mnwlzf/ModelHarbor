import { Alert, Button, Space, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import { errorText, requestIdOf } from '@/lib/errors';

interface SettingsErrorAlertProps {
  error: unknown;
  title?: string;
  onRetry?: () => void;
  retrying?: boolean;
}

// FR-UI-020 / FR-I18N-006: stable error codes are localized; raw server prose is never the final copy.
export function SettingsErrorAlert({
  error,
  title,
  onRetry,
  retrying,
}: SettingsErrorAlertProps) {
  const { t } = useTranslation(['settings', 'common']);
  const requestId = requestIdOf(error);

  return (
    <Alert
      type="error"
      showIcon
      message={title ?? t('common:state.errorTitle')}
      description={
        <Space direction="vertical" size="small">
          <Typography.Text>{errorText(error)}</Typography.Text>
          {requestId ? (
            <Typography.Text type="secondary">
              {t('common:api.requestId')}: {requestId}
            </Typography.Text>
          ) : null}
        </Space>
      }
      action={
        onRetry ? (
          <Button size="small" onClick={onRetry} loading={retrying} disabled={retrying}>
            {t('common:action.retry')}
          </Button>
        ) : undefined
      }
    />
  );
}
