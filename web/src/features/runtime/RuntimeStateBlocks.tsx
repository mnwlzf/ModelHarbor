import type { ReactNode } from 'react';
import { Alert, Button, Empty, Skeleton, Space, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import { errorText, requestIdOf } from '@/lib/errors';
import { DASH } from '@/lib/format';
import { errorCodeText } from './runtimeFormat';

interface ErrorNoticeProps {
  error: unknown;
  title?: string;
  onRetry?: () => void;
  retrying?: boolean;
  action?: ReactNode;
}

// FR-UI-007 / FR-I18N-006: localized reason plus request id, never raw backend error text.
export function ErrorNotice({ error, title, onRetry, retrying, action }: ErrorNoticeProps) {
  const { t } = useTranslation(['runtime', 'common']);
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
            <Space size="small">
              <Typography.Text type="secondary">{t('common:api.requestId')}</Typography.Text>
              <Typography.Text code>{requestId}</Typography.Text>
            </Space>
          ) : null}
        </Space>
      }
      action={
        action ??
        (onRetry ? (
          <Button onClick={onRetry} loading={retrying}>
            {t('common:action.retry')}
          </Button>
        ) : undefined)
      }
    />
  );
}

export function LoadingBlock({ rows = 3 }: { rows?: number }) {
  return <Skeleton active title paragraph={{ rows }} />;
}

interface EmptyGuidanceProps {
  title: string;
  description: string;
  action?: ReactNode;
}

export function EmptyGuidance({ title, description, action }: EmptyGuidanceProps) {
  return (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Space direction="vertical" size="small">
          <Typography.Text strong>{title}</Typography.Text>
          <Typography.Text type="secondary">{description}</Typography.Text>
        </Space>
      }
    >
      {action}
    </Empty>
  );
}

// FR-POOL-034: error codes are identifiers, not upstream messages. Show the localized label with the code.
export function ErrorCodeValue({ code }: { code?: string | null }) {
  if (!code) return <Typography.Text type="secondary">{DASH}</Typography.Text>;
  const label = errorCodeText(code);
  return (
    <Space size="small" wrap>
      {label !== code ? <Typography.Text>{label}</Typography.Text> : null}
      <Typography.Text code>{code}</Typography.Text>
    </Space>
  );
}
