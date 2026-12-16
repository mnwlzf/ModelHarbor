import { useState } from 'react';
import { Alert, Button, Card, Descriptions, Empty, Flex, Space, Table, Tag, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { ManagementSyncJob, Site, SyncJob, SyncResponse } from '@/api/types';
import { formatDateTime, formatNumber } from '@/lib/format';
import { codeText } from '@/lib/errors';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { managementJobState } from './management-display';
import { ErrorAlert, invalidateUpstreamSurface, upstreamLocale, upstreamQueryKeys } from './shared';
import { SyncResultAlert } from './SyncResultAlert';

interface SyncTabProps {
  site: Site;
  active: boolean;
}

// FR-UP-020: the sync tab shows both loops: management snapshots per account (last/next
// attempt, expiry, interval, last error) and existing catalog-refresh cursors. Nothing
// here is fabricated: accounts without a snapshot show the "never synced" state.
export function SyncTab({ site, active }: SyncTabProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const queryClient = useQueryClient();
  const [lastResult, setLastResult] = useState<SyncResponse | null>(null);

  const jobsQuery = useQuery({
    queryKey: upstreamQueryKeys.syncJobs,
    queryFn: api.syncJobs,
    enabled: active,
  });

  const syncMutation = useMutation({
    mutationFn: () => api.syncSite(site.id),
    onSuccess: (result) => {
      setLastResult(result);
      invalidateUpstreamSurface(queryClient);
    },
  });

  const runSync = () => {
    if (syncMutation.isPending) return;
    setLastResult(null);
    syncMutation.mutate();
  };

  const timeText = (value: string | null | undefined): string => formatDateTime(value, locale, timeZone);

  const managementColumns: TableColumnsType<ManagementSyncJob> = [
    {
      title: t('sync.management.account'),
      key: 'account',
      render: (_, job) => (
        <Space size={6} wrap>
          <Typography.Text strong>{job.name || `#${formatNumber(job.accountId, locale)}`}</Typography.Text>
          <Typography.Text type="secondary">#{formatNumber(job.accountId, locale)}</Typography.Text>
        </Space>
      ),
    },
    {
      title: t('sync.management.interval'),
      dataIndex: 'intervalMinutes',
      key: 'intervalMinutes',
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('sync.management.lastAttemptAt'),
      dataIndex: 'lastAttemptAt',
      key: 'lastAttemptAt',
      render: (value: string | null | undefined) => (value ? timeText(value) : t('sync.management.never')),
    },
    {
      title: t('sync.management.nextAttemptAt'),
      dataIndex: 'nextAttemptAt',
      key: 'nextAttemptAt',
      render: (value: string | null | undefined) => timeText(value),
    },
    {
      title: t('sync.management.expiresAt'),
      dataIndex: 'expiresAt',
      key: 'expiresAt',
      render: (value: string | null | undefined) => timeText(value),
    },
    {
      title: t('sync.management.syncedAt'),
      dataIndex: 'syncedAt',
      key: 'syncedAt',
      render: (value: string | null | undefined) => timeText(value),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      render: (_, job) => {
        const state = managementJobState(job);
        const label =
          state === 'ok'
            ? t('sync.management.ok')
            : state === 'failed'
              ? t('sync.management.failed')
              : t('sync.management.never');
        return (
          <Space direction="vertical" size={2}>
            <Tag color={state === 'ok' ? 'success' : state === 'failed' ? 'error' : 'default'}>
              {label}
            </Tag>
            {job.lastError ? (
              <Space size={4} wrap>
                <Typography.Text type="secondary">{t('sync.management.lastError')}</Typography.Text>
                <Typography.Text type="secondary">{codeText(job.lastError)}</Typography.Text>
              </Space>
            ) : null}
          </Space>
        );
      },
    },
  ];

  const columns: TableColumnsType<SyncJob> = [
    {
      title: t('sync.jobs.tokenId'),
      dataIndex: 'tokenId',
      key: 'tokenId',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('sync.jobs.version'),
      dataIndex: 'version',
      key: 'version',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('sync.jobs.lastRefresh'),
      dataIndex: 'lastRefresh',
      key: 'lastRefresh',
      render: (value: string | null) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('sync.jobs.nextRefresh'),
      dataIndex: 'nextRefresh',
      key: 'nextRefresh',
      render: (value: string | null) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      render: (_, job) => (
        <Tag color={businessColor(job.lastError ? 'blocked' : 'available')}>
          {job.lastError ? t('sync.jobs.failed') : t('sync.jobs.ok')}
        </Tag>
      ),
    },
  ];

  const siteState = toggleBusinessState(site.enabled);
  const managementJobs = jobsQuery.data?.management ?? [];
  const catalogJobs = jobsQuery.data?.jobs ?? [];

  // FR-FE-006: the tab body must fill the card width, so it uses the Flex layout
  // primitive; an inline-flex Space would shrink-wrap the cards.
  return (
    <Flex vertical gap="middle">
      <Alert type="info" showIcon message={t('sync.tab.managementNotice')} />
      <Card size="small" title={t('sync.tab.settingsTitle')}>
        <Descriptions
          size="small"
          column={1}
          bordered
          items={[
            {
              key: 'platform',
              label: t('site.table.platform'),
              children: site.platform,
            },
            {
              key: 'baseUrl',
              label: t('site.table.baseUrl'),
              children: site.baseUrl,
            },
            {
              key: 'status',
              label: t('common:field.status'),
              children: <Tag color={businessColor(siteState)}>{businessLabel(siteState)}</Tag>,
            },
            {
              key: 'accounts',
              label: t('site.table.accounts'),
              children: formatNumber(site.accounts ?? 0, locale),
            },
            {
              key: 'createdAt',
              label: t('common:field.createdAt'),
              children: formatDateTime(site.createdAt, locale, timeZone),
            },
          ]}
        />
      </Card>
      <Card
        size="small"
        title={t('sync.tab.managementTitle')}
        extra={
          <Button
            type="primary"
            icon={<SyncOutlined />}
            loading={syncMutation.isPending}
            disabled={syncMutation.isPending}
            onClick={runSync}
          >
            {t('sync.tab.syncAction')}
          </Button>
        }
      >
        <Flex vertical gap="middle">
          {lastResult ? (
            <SyncResultAlert result={lastResult} onClose={() => setLastResult(null)} />
          ) : null}
          {syncMutation.error ? (
            <ErrorAlert error={syncMutation.error} title={t('sync.tab.syncFailed')} />
          ) : null}
          {jobsQuery.isError ? (
            <ErrorAlert error={jobsQuery.error} onRetry={() => jobsQuery.refetch()} />
          ) : null}
          {jobsQuery.isError && !jobsQuery.data ? null : (
            <Table<ManagementSyncJob>
              rowKey="accountId"
              size="small"
              columns={managementColumns}
              dataSource={managementJobs}
              loading={jobsQuery.isFetching}
              pagination={false}
              scroll={{ x: 1040 }}
              locale={{
                emptyText: jobsQuery.isLoading ? (
                  <Typography.Text type="secondary">{t('common:state.loading')}</Typography.Text>
                ) : (
                  <Empty description={t('sync.management.empty')}>
                    <Button
                      icon={<SyncOutlined />}
                      loading={syncMutation.isPending}
                      disabled={syncMutation.isPending}
                      onClick={runSync}
                    >
                      {t('sync.tab.syncAction')}
                    </Button>
                  </Empty>
                ),
              }}
            />
          )}
        </Flex>
      </Card>
      <Card size="small" title={t('sync.tab.jobsTitle')}>
        {jobsQuery.isError && !jobsQuery.data ? null : (
          <Table<SyncJob>
            rowKey="tokenId"
            size="small"
            columns={columns}
            dataSource={catalogJobs}
            loading={jobsQuery.isFetching}
            pagination={false}
            scroll={{ x: 720 }}
            locale={{
              emptyText: jobsQuery.isLoading ? (
                <Typography.Text type="secondary">{t('common:state.loading')}</Typography.Text>
              ) : (
                <Empty description={t('sync.jobs.empty')}>
                  <Button
                    icon={<SyncOutlined />}
                    loading={syncMutation.isPending}
                    disabled={syncMutation.isPending}
                    onClick={runSync}
                  >
                    {t('sync.tab.syncAction')}
                  </Button>
                </Empty>
              ),
            }}
          />
        )}
      </Card>
    </Flex>
  );
}
