import {
  Alert,
  App,
  Button,
  Card,
  DatePicker,
  Descriptions,
  Flex,
  Form,
  Input,
  Popconfirm,
  Skeleton,
  Space,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { Dayjs } from 'dayjs';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { AccountSession, UpdateSessionInput } from '@/api/types';
import { DASH, formatDateTime, formatEpochMs, formatNumber } from '@/lib/format';
import { codeText } from '@/lib/errors';
import { enumLabel } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { sessionView, type Tone } from './management-display';
import { ErrorAlert, RefreshTokenHelp, upstreamLocale, upstreamQueryKeys } from './shared';

interface SessionFormValues {
  refreshToken?: string;
  tokenExpiresAt?: Dayjs | null;
}

interface AccountSessionCardProps {
  accountId: number;
  active: boolean;
}

function alertType(tone: Tone): 'success' | 'warning' | 'error' | 'info' {
  return tone === 'default' ? 'info' : tone;
}

// FR-UP-021~025: session lifecycle, manual refresh and refresh-token bookkeeping.
// Server statusMessage is never rendered verbatim (FR-I18N-006); the status code maps
// through status.json, and refresh outcomes are shown through their own dictionaries.
export function AccountSessionCard({ accountId, active }: AccountSessionCardProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<SessionFormValues>();
  const sessionQuery = useQuery({
    queryKey: upstreamQueryKeys.accountSession(accountId),
    queryFn: () => api.accountSession(accountId),
    enabled: accountId > 0 && active,
    refetchInterval: 30000,
  });
  const refreshToken = Form.useWatch('refreshToken', form) ?? '';
  const tokenExpiresAt = Form.useWatch('tokenExpiresAt', form);

  const applySession = (state: AccountSession) => {
    queryClient.setQueryData(upstreamQueryKeys.accountSession(accountId), state);
    queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.accountManagement(accountId) });
  };

  const saveMutation = useMutation({
    mutationFn: (input: UpdateSessionInput) => api.updateAccountSession(accountId, input),
    onSuccess: (state) => {
      applySession(state);
      form.resetFields();
      message.success(
        state.hasRefreshToken
          ? t('management.session.savedManaged')
          : t('management.session.savedAccessOnly'),
      );
    },
  });

  const refreshMutation = useMutation({
    mutationFn: () => api.refreshAccountSession(accountId),
    onSuccess: (state) => {
      applySession(state);
      message.success(t('management.session.refreshed'));
    },
    onError: () => {
      sessionQuery.refetch();
    },
  });

  const clearMutation = useMutation({
    mutationFn: () => api.updateAccountSession(accountId, { clearRefreshToken: true }),
    onSuccess: (state) => {
      applySession(state);
      form.resetFields();
      message.success(t('management.session.cleared'));
    },
  });

  const handleSave = (values: SessionFormValues) => {
    const input: UpdateSessionInput = {};
    const token = values.refreshToken?.trim();
    if (token) input.refreshToken = token;
    if (values.tokenExpiresAt) input.tokenExpiresAt = values.tokenExpiresAt.valueOf();
    saveMutation.mutate(input);
  };

  const data = sessionQuery.data;
  const view = sessionView(data);
  const busy = saveMutation.isPending || refreshMutation.isPending || clearMutation.isPending;
  const canSubmit =
    (refreshToken ?? '').trim() !== '' || (tokenExpiresAt !== null && tokenExpiresAt !== undefined);

  const statusLabel = view.status
    ? enumLabel('sessionStatus', view.status)
    : t('management.session.statusUnknown');
  const statusHint = view.status
    ? enumLabel('sessionHint', view.status)
    : t('management.session.hintUnknown');
  const refreshBlocked = view.canRefresh
    ? ''
    : view.recoveryRequired
      ? t('management.session.unavailableRecovery')
      : view.retryPending
        ? t('management.session.retryPending')
        : !view.hasRefreshToken
          ? t('management.session.unavailableNoRefresh')
          : t('management.session.unavailableUnbound');
  const accessState = view.accessState || 'unknown';
  const expiryText = data?.tokenExpiresAt
    ? formatEpochMs(data.tokenExpiresAt, locale, timeZone)
    : view.hasRefreshToken
      ? t('management.session.expiryUnknownManaged')
      : t('management.session.expiryUnknownAccessOnly');

  return (
    <Card
      size="small"
      title={t('management.session.title')}
      extra={
        <Button
          size="small"
          onClick={() => sessionQuery.refetch()}
          loading={sessionQuery.isFetching}
        >
          {t('management.session.refreshState')}
        </Button>
      }
    >
      {sessionQuery.isError ? (
        <ErrorAlert error={sessionQuery.error} onRetry={() => sessionQuery.refetch()} />
      ) : null}
      {sessionQuery.isLoading && !data ? <Skeleton active paragraph={{ rows: 4 }} /> : null}
      {data ? (
        // FR-FE-006: fill the card width instead of an inline-flex Space.
        <Flex vertical gap="middle">
          <Alert
            type={alertType(view.tone)}
            showIcon
            message={statusLabel}
            description={statusHint}
          />
          {data.lastRefreshError ? (
            <Alert
              type="warning"
              showIcon
              message={t('management.session.lastRefreshError')}
              description={
                <Space direction="vertical" size={2}>
                  <Typography.Text>{codeText(data.lastRefreshError)}</Typography.Text>
                  <Typography.Text type="secondary">
                    {t('management.session.lastRefreshErrorHint')}
                  </Typography.Text>
                </Space>
              }
            />
          ) : null}
          <Descriptions
            size="small"
            column={{ xs: 1, sm: 2, md: 3 }}
            items={[
              {
                key: 'mode',
                label: t('management.session.mode'),
                children: (
                  <Tag color={view.hasRefreshToken ? 'success' : 'default'}>
                    {view.hasRefreshToken
                      ? t('management.session.modeManaged')
                      : t('management.session.modeAccessOnly')}
                  </Tag>
                ),
              },
              {
                key: 'user',
                label: t('management.session.upstreamUser'),
                children:
                  data.upstreamUserId !== null &&
                  data.upstreamUserId !== undefined &&
                  data.upstreamUserId > 0
                    ? `#${formatNumber(data.upstreamUserId, locale)}`
                    : DASH,
              },
              {
                key: 'expiry',
                label: t('management.session.tokenExpiresAt'),
                children: expiryText,
              },
              {
                key: 'access',
                label: t('management.session.accessState'),
                children: (
                  <Space size={4} wrap>
                    <Tag>{enumLabel('accessState', accessState)}</Tag>
                    {accessState === 'unknown' ? (
                      <Typography.Text type="secondary">
                        {t('management.session.accessUnknownHint')}
                      </Typography.Text>
                    ) : null}
                  </Space>
                ),
              },
              {
                key: 'lastRefreshAt',
                label: t('management.session.lastRefreshAt'),
                children: formatDateTime(data.lastRefreshAt, locale, timeZone),
              },
              {
                key: 'lastRefreshAttemptAt',
                label: t('management.session.lastRefreshAttemptAt'),
                children: formatDateTime(data.lastRefreshAttemptAt, locale, timeZone),
              },
              {
                key: 'refreshRetryAt',
                label: t('management.session.refreshRetryAt'),
                children: formatEpochMs(view.retryAt, locale, timeZone),
              },
              {
                key: 'refreshFailCount',
                label: t('management.session.refreshFailCount'),
                children: formatNumber(view.refreshFailCount, locale),
              },
            ]}
          />
          {refreshMutation.error ? (
            <ErrorAlert error={refreshMutation.error} title={t('management.session.refreshFailed')} />
          ) : null}
          {saveMutation.error ? (
            <ErrorAlert error={saveMutation.error} title={t('common:message.operationFailed')} />
          ) : null}
          {clearMutation.error ? (
            <ErrorAlert error={clearMutation.error} title={t('common:message.operationFailed')} />
          ) : null}
          <Flex vertical gap="small">
            <Typography.Text strong>{t('management.session.updateTitle')}</Typography.Text>
            <Form<SessionFormValues>
              form={form}
              layout="vertical"
              onFinish={handleSave}
              disabled={busy}
            >
              <Form.Item
                label={
                  view.hasRefreshToken
                    ? t('management.session.refreshTokenReplaceLabel')
                    : t('management.session.refreshTokenAddLabel')
                }
                name="refreshToken"
                extra={<RefreshTokenHelp hint={t('management.session.refreshTokenHint')} />}
              >
                <Input.Password
                  autoComplete="new-password"
                  placeholder={t('management.session.refreshTokenPlaceholder')}
                />
              </Form.Item>
              <Form.Item
                label={t('management.session.expiresAtLabel')}
                name="tokenExpiresAt"
                extra={t('management.session.expiresAtHint')}
              >
                <DatePicker showTime placeholder={t('management.session.expiresAtPlaceholder')} />
              </Form.Item>
              <Space wrap>
                <Button
                  htmlType="submit"
                  loading={saveMutation.isPending}
                  disabled={busy || !canSubmit}
                >
                  {t('management.session.save')}
                </Button>
                <Tooltip title={refreshBlocked}>
                  <span>
                    <Button
                      onClick={() => refreshMutation.mutate()}
                      loading={refreshMutation.isPending}
                      disabled={busy || !view.canRefresh}
                    >
                      {t('management.session.refreshAction')}
                    </Button>
                  </span>
                </Tooltip>
                {view.hasRefreshToken ? (
                  <Popconfirm
                    title={t('management.session.clearTitle')}
                    description={t('management.session.clearContent')}
                    okText={t('common:action.confirm')}
                    cancelText={t('common:action.cancel')}
                    onConfirm={async () => {
                      try {
                        await clearMutation.mutateAsync();
                      } catch {
                        // Reported through the inline alert, not as raw text.
                      }
                    }}
                  >
                    <Button danger disabled={busy}>
                      {t('management.session.clearAction')}
                    </Button>
                  </Popconfirm>
                ) : null}
              </Space>
            </Form>
          </Flex>
        </Flex>
      ) : null}
    </Card>
  );
}
