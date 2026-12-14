// FR-UI-007, FR-I18N-006: localized error details with the server request id when available.
import type { ReactNode } from 'react';
import { Alert, Button, Result, Space, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import { errorText, requestIdOf } from '@/lib/errors';

interface RequestErrorAlertProps {
  error: unknown;
  title?: string;
  action?: ReactNode;
}

export function RequestErrorAlert({ error, title, action }: RequestErrorAlertProps) {
  const { t } = useTranslation(['routing', 'common']);
  const requestId = requestIdOf(error);
  return (
    <Alert
      type="error"
      showIcon
      message={title ?? t('common:state.errorTitle')}
      description={
        <Space direction="vertical" size={2}>
          <Typography.Text>{errorText(error)}</Typography.Text>
          {requestId ? (
            <Typography.Text type="secondary">
              {t('common:api.requestId')}: {requestId}
            </Typography.Text>
          ) : null}
        </Space>
      }
      action={action}
    />
  );
}

interface RequestErrorResultProps {
  error: unknown;
  onRetry: () => void;
  retrying?: boolean;
}

export function RequestErrorResult({ error, onRetry, retrying }: RequestErrorResultProps) {
  const { t } = useTranslation(['routing', 'common']);
  const requestId = requestIdOf(error);
  return (
    <Result
      status="error"
      title={t('common:state.errorTitle')}
      subTitle={
        <Space direction="vertical" size={2}>
          <Typography.Text>{errorText(error)}</Typography.Text>
          {requestId ? (
            <Typography.Text type="secondary">
              {t('common:api.requestId')}: {requestId}
            </Typography.Text>
          ) : null}
        </Space>
      }
      extra={
        <Button type="primary" onClick={onRetry} loading={retrying}>
          {t('common:action.retry')}
        </Button>
      }
    />
  );
}
