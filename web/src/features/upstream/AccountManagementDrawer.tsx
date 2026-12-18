import { useEffect, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  Checkbox,
  Descriptions,
  Drawer,
  Flex,
  Form,
  Input,
  InputNumber,
  Skeleton,
  Space,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import { SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, Site, SyncResponse } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatUsdValue } from '@/lib/format';
import { codeText } from '@/lib/errors';
import { businessColor, businessLabel, enumLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { AccountCredentialCard } from './AccountCredentialCard';
import { AccountSessionCard } from './AccountSessionCard';
import {
  MANAGEMENT_DEFAULT_INTERVAL_MINUTES,
  MANAGEMENT_MAX_INTERVAL_MINUTES,
  MANAGEMENT_MAX_NOTES_BYTES,
  MANAGEMENT_MIN_INTERVAL_MINUTES,
  buildManagementSettingsPayload,
  normalizeManagementInterval,
  notesByteLength,
  snapshotFreshness,
  snapshotSummary,
} from './management-display';
import { ErrorAlert, errorToastText, upstreamLocale, upstreamQueryKeys, invalidateUpstreamSurface } from './shared';
import { SyncResultAlert } from './SyncResultAlert';

interface SettingsFormValues {
  intervalMinutes: number;
  notes?: string;
}

interface AccountManagementDrawerProps {
  account: Account | null;
  site: Site;
  onClose: () => void;
}

// FR-UP-013~025: "Sync & settings" closes the management loop for one account:
// snapshot sync + summary, interval/notes, session lifecycle and credential rotation.
// Snapshot/session data is read-only here (no upstream call on open); only explicit
// buttons (sync / refresh / inspect) talk to the upstream site.
export function AccountManagementDrawer({ account, site, onClose }: AccountManagementDrawerProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [settingsForm] = Form.useForm<SettingsFormValues>();
  const [lastSync, setLastSync] = useState<SyncResponse | null>(null);
  const [withBilling, setWithBilling] = useState(true);
  const accountId = account?.id ?? 0;
  const open = account !== null;
  const sub2api = site.platform === 'sub2api';

  const managementQuery = useQuery({
    queryKey: upstreamQueryKeys.accountManagement(accountId),
    queryFn: () => api.accountManagement(accountId),
    enabled: accountId > 0,
  });

  const data = managementQuery.data;
  const summary = snapshotSummary(data);
  const freshness = snapshotFreshness(data);

  const settingsInterval = data?.settings?.intervalMinutes;
  const settingsNotes = data?.settings?.notes ?? '';
  useEffect(() => {
    if (!open) return;
    settingsForm.setFieldsValue({
      intervalMinutes: normalizeManagementInterval(settingsInterval),
      notes: settingsNotes,
    });
  }, [open, accountId, settingsInterval, settingsNotes, settingsForm]);

  useEffect(() => {
    setLastSync(null);
    setWithBilling(true);
    // Reset transient result state when the drawer switches accounts.
  }, [accountId]);

  const syncMutation = useMutation({
    mutationFn: () => api.syncAccount(accountId, { billing: sub2api ? withBilling : undefined }),
    onSuccess: (response) => {
      setLastSync(response);
      invalidateUpstreamSurface(queryClient, accountId);
    },
  });

  const saveSettingsMutation = useMutation({
    mutationFn: (payload: { intervalMinutes: number; notes: string }) =>
      api.updateAccountManagement(accountId, payload),
    onSuccess: (state) => {
      queryClient.setQueryData(upstreamQueryKeys.accountManagement(accountId), state);
      message.success(t('management.settings.saved'));
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const runSync = () => {
    if (syncMutation.isPending) return;
    setLastSync(null);
    syncMutation.mutate();
  };

  const limitText = (value: number | null): string => {
    if (value === null) return DASH;
    if (value === 0) return t('management.snapshot.unlimited');
    return formatNumber(value, locale);
  };

  const stateLabel =
    freshness === 'fresh'
      ? t('management.snapshotState.labelFresh')
      : freshness === 'expired'
        ? t('management.snapshotState.labelExpired')
        : t('management.snapshotState.labelNone');
  const stateColor = freshness === 'fresh' ? 'success' : freshness === 'expired' ? 'warning' : 'default';

  const timeText = (value: string | null | undefined): string => formatDateTime(value, locale, timeZone);
  const countText = (value: number | null): string =>
    summary.hasSnapshot && value !== null ? formatNumber(value, locale) : DASH;

  // A disabled sync button must say why, and each blocker has its own next step.
  // The platform is not a blocker: a New API account still refreshes its catalog
  // (FR-UP-020), it only has no management snapshot to sync — the warning below says so.
  const syncBlocked = !site.enabled
    ? t('management.sync.blocked.site')
    : !account?.enabled
      ? t('management.sync.blocked.account')
      : sub2api && !account?.hasManagementCredential
        ? t('management.sync.blocked.credential')
        : '';

  const snapshotItems = [
    {
      key: 'user',
      label: t('management.snapshot.user'),
      children:
        summary.upstreamUserId !== null
          ? t('management.snapshot.userValue', {
              username: summary.username || DASH,
              id: formatNumber(summary.upstreamUserId, locale),
            })
          : DASH,
    },
    {
      key: 'status',
      label: t('management.snapshot.status'),
      children: summary.upstreamStatus ? enumLabel('upstreamStatus', summary.upstreamStatus) : DASH,
    },
    {
      key: 'balance',
      label: t('management.snapshot.balance'),
      children: formatUsdValue(summary.balance, locale),
    },
    {
      key: 'frozen',
      label: t('management.snapshot.frozen'),
      children: formatUsdValue(summary.frozenBalance, locale),
    },
    {
      key: 'concurrency',
      label: t('management.snapshot.concurrency'),
      children: limitText(summary.concurrency),
    },
    {
      key: 'rpm',
      label: t('management.snapshot.rpm'),
      children: limitText(summary.rpmLimit),
    },
    {
      key: 'groups',
      label: t('management.snapshot.groups'),
      children: countText(summary.groupCount),
    },
    {
      key: 'keys',
      label: t('management.snapshot.keys'),
      children: countText(summary.keyCount),
    },
    {
      key: 'syncedAt',
      label: t('management.snapshot.syncedAt'),
      children: timeText(summary.syncedAt),
    },
    {
      key: 'expiresAt',
      label: t('management.snapshot.expiresAt'),
      children: timeText(summary.expiresAt),
    },
    {
      key: 'todayCost',
      label: t('management.snapshot.todayCost'),
      children: formatUsdValue(summary.todayActualCost, locale),
    },
    {
      key: 'totalCost',
      label: t('management.snapshot.totalCost'),
      children: formatUsdValue(summary.totalActualCost, locale),
    },
    {
      key: 'todayRequests',
      label: t('management.snapshot.todayRequests'),
      children: formatNumber(summary.todayRequests, locale),
    },
    {
      key: 'totalRequests',
      label: t('management.snapshot.totalRequests'),
      children: formatNumber(summary.totalRequests, locale),
    },
  ];

  const scheduleItems = [
    {
      key: 'lastAttemptAt',
      label: t('management.sync.lastAttempt'),
      children: data?.lastAttemptAt ? timeText(data.lastAttemptAt) : t('management.never'),
    },
    {
      key: 'nextAttemptAt',
      label: t('management.sync.nextAttempt'),
      children: timeText(data?.nextAttemptAt),
    },
    {
      key: 'expiresAt',
      label: t('management.sync.expiresAt'),
      children: timeText(summary.expiresAt),
    },
    {
      key: 'lastError',
      label: t('management.sync.lastError'),
      children: data?.lastError ? codeText(data.lastError) : DASH,
    },
  ];

  return (
    <Drawer
      open={open}
      width={960}
      title={account ? t('management.title', { name: account.name }) : ''}
      onClose={onClose}
      destroyOnHidden
    >
      {account ? (
        <Flex vertical gap="middle">
          <Flex justify="space-between" align="flex-start" wrap gap="small">
            <Flex vertical gap={4}>
              <Space wrap size={8}>
                <Typography.Text strong>{account.name}</Typography.Text>
                <Tag>{site.name}</Tag>
                <Tag>{site.platform}</Tag>
                <Tag color={businessColor(toggleBusinessState(account.enabled))}>
                  {businessLabel(toggleBusinessState(account.enabled))}
                </Tag>
                <Tag color={account.hasManagementCredential ? 'success' : 'default'}>
                  {account.hasManagementCredential
                    ? t('account.credentialConfigured')
                    : t('account.credentialMissing')}
                </Tag>
              </Space>
              <Typography.Text type="secondary">
                {t('management.syncHead', {
                  success: summary.syncedAt ? timeText(summary.syncedAt) : t('management.never'),
                  attempt: data?.lastAttemptAt ? timeText(data.lastAttemptAt) : DASH,
                })}
              </Typography.Text>
            </Flex>
            <Tooltip
              title={
                syncBlocked ||
                (sub2api ? t('management.sync.actionHint') : t('management.sync.catalogOnlyHint'))
              }
            >
              <span>
                <Button
                  type="primary"
                  icon={<SyncOutlined />}
                  loading={syncMutation.isPending}
                  disabled={Boolean(syncBlocked) || syncMutation.isPending}
                  onClick={runSync}
                >
                  {t('management.sync.syncNow')}
                </Button>
              </span>
            </Tooltip>
          </Flex>

          {sub2api ? null : <Alert type="warning" showIcon message={t('management.unsupported')} />}
          {sub2api && !account.hasManagementCredential ? (
            <Alert type="info" showIcon message={t('management.credentialMissing')} />
          ) : null}
          {data?.lastError ? (
            <Alert
              type="warning"
              showIcon
              message={t('management.lastError')}
              description={codeText(data.lastError)}
            />
          ) : null}

          {managementQuery.isLoading && !data ? <Skeleton active paragraph={{ rows: 8 }} /> : null}
          {managementQuery.isError ? (
            <ErrorAlert error={managementQuery.error} onRetry={() => managementQuery.refetch()} />
          ) : null}
          {syncMutation.error ? (
            <ErrorAlert error={syncMutation.error} title={t('management.sync.failed')} />
          ) : null}
          {lastSync ? <SyncResultAlert result={lastSync} onClose={() => setLastSync(null)} /> : null}

          {data ? (
            <>
              <Card
                size="small"
                title={t('management.sync.title')}
              >
                <Flex vertical gap="middle">
                  {sub2api ? (
                    <Space direction="vertical" size={2}>
                      <Checkbox
                        checked={withBilling}
                        disabled={syncMutation.isPending}
                        onChange={(event) => setWithBilling(event.target.checked)}
                      >
                        {t('management.sync.withBilling')}
                      </Checkbox>
                      <Typography.Text type="secondary">
                        {t('management.sync.withBillingHint')}
                      </Typography.Text>
                    </Space>
                  ) : (
                    <Typography.Text type="secondary">
                      {t('management.sync.catalogOnlyHint')}
                    </Typography.Text>
                  )}
                  <Descriptions
                    size="small"
                    column={{ xs: 1, sm: 2 }}
                    items={scheduleItems}
                  />
                </Flex>
              </Card>

              <Card
                size="small"
                title={t('management.snapshot.title')}
                extra={<Tag color={stateColor}>{stateLabel}</Tag>}
              >
                <Flex vertical gap="middle">
                  {freshness === 'none' ? (
                    <Alert
                      type="info"
                      showIcon
                      message={t('management.snapshotState.none')}
                      action={
                        <Button size="small" loading={syncMutation.isPending} onClick={runSync}>
                          {t('management.sync.action')}
                        </Button>
                      }
                    />
                  ) : null}
                  {freshness === 'expired' ? (
                    <Alert
                      type="warning"
                      showIcon
                      message={t('management.snapshotState.expired')}
                      action={
                        <Button size="small" loading={syncMutation.isPending} onClick={runSync}>
                          {t('management.sync.action')}
                        </Button>
                      }
                    />
                  ) : null}
                  {freshness === 'fresh' ? (
                    <Alert type="success" showIcon message={t('management.snapshotState.fresh')} />
                  ) : null}
                  {/* FR-UX-019: drawer metrics use the shared detail-summary grid. */}
                  <div className="mh-dp-detail-summary">
                    {snapshotItems.map((item) => (
                      <div key={item.key} className="mh-dp-detail-metric">
                        <span className="mh-dp-detail-label">{item.label}</span>
                        <span className="mh-dp-detail-value">{item.children}</span>
                      </div>
                    ))}
                  </div>
                </Flex>
              </Card>

              <Card size="small" title={t('management.settings.title')}>
                <Form<SettingsFormValues>
                  form={settingsForm}
                  layout="vertical"
                  initialValues={{
                    intervalMinutes: MANAGEMENT_DEFAULT_INTERVAL_MINUTES,
                    notes: '',
                  }}
                  onFinish={(values) =>
                    saveSettingsMutation.mutate(
                      buildManagementSettingsPayload(values.intervalMinutes, values.notes),
                    )
                  }
                >
                  <Form.Item
                    label={t('management.settings.interval')}
                    name="intervalMinutes"
                    extra={t('management.settings.intervalHint')}
                    rules={[
                      { required: true, message: t('common:validation.required') },
                      {
                        type: 'number',
                        min: MANAGEMENT_MIN_INTERVAL_MINUTES,
                        max: MANAGEMENT_MAX_INTERVAL_MINUTES,
                        message: t('management.settings.intervalRange'),
                      },
                    ]}
                  >
                    <InputNumber
                      min={MANAGEMENT_MIN_INTERVAL_MINUTES}
                      max={MANAGEMENT_MAX_INTERVAL_MINUTES}
                      step={1}
                      precision={0}
                      addonAfter={t('common:unit.minutes')}
                    />
                  </Form.Item>
                  <Form.Item
                    label={t('management.settings.notes')}
                    name="notes"
                    extra={t('management.settings.notesHint')}
                    rules={[
                      {
                        validator: (_, value: string | undefined) =>
                          notesByteLength(value) <= MANAGEMENT_MAX_NOTES_BYTES
                            ? Promise.resolve()
                            : Promise.reject(new Error(t('management.settings.notesTooLong'))),
                      },
                    ]}
                  >
                    <Input.TextArea
                      autoSize={{ minRows: 2, maxRows: 5 }}
                      placeholder={t('management.settings.notesPlaceholder')}
                    />
                  </Form.Item>
                  <Form.Item>
                    <Button
                      type="primary"
                      htmlType="submit"
                      loading={saveSettingsMutation.isPending}
                      disabled={saveSettingsMutation.isPending}
                    >
                      {t('management.settings.save')}
                    </Button>
                  </Form.Item>
                </Form>
              </Card>
            </>
          ) : null}

          {sub2api ? <AccountSessionCard accountId={accountId} active={open} /> : null}
          <AccountCredentialCard account={account} site={site} />
        </Flex>
      ) : null}
    </Drawer>
  );
}
