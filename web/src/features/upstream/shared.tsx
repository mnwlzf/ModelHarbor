import { Button, Alert, Space, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import { errorText, requestIdOf } from '@/lib/errors';

// FR-UI-004 / FR-UI-012: the upstream page owns this namespace; shared wording
// comes from common, never from raw server or upstream messages.
export const upstreamPlatforms = ['sub2api', 'new-api'] as const;
export type UpstreamPlatform = (typeof upstreamPlatforms)[number];

export const upstreamQueryKeys = {
  sites: ['sites'] as const,
  siteAccounts: (siteId: number) => ['site-accounts', siteId] as const,
  accountTokens: (accountId: number) => ['account-tokens', accountId] as const,
  tokenModels: (tokenId: number) => ['token-models', tokenId] as const,
  tokenGateway: (tokenId: number) => ['token-gateway', tokenId] as const,
  syncJobs: ['sync-jobs'] as const,
};

// The pseudo locale is a layout aid, not a BCP 47 tag Intl accepts.
export function upstreamLocale(language: string | undefined): string {
  return language && language !== 'pseudo' ? language : 'zh-CN';
}

// Toasts carry both the localised reason and the server request ID for support.
export function errorToastText(error: unknown): string {
  const message = errorText(error);
  const requestId = requestIdOf(error);
  return requestId ? `${message} (${requestId})` : message;
}

interface ErrorAlertProps {
  error: unknown;
  title?: string;
  onRetry?: () => void;
}

// FR-UI-007: errors show a readable localised reason plus retry, never a stack
// or raw upstream body. requestIdOf() keeps the diagnostic handle visible.
export function ErrorAlert({ error, title, onRetry }: ErrorAlertProps) {
  const { t } = useTranslation(['upstream', 'common']);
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
