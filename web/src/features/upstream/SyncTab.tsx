import { useState } from 'react';
import { Alert, Button, Card, Descriptions, Empty, Space, Table, Tag, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Site, SyncJob, SyncResponse } from '@/api/types';
import { formatDateTime, formatNumber } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { ErrorAlert, upstreamLocale, upstreamQueryKeys } from './shared';
import { SyncResultAlert } from './SyncResultAlert';

interface SyncTabProps {
  site: Site;
  active: boolean;
}

// FR-UI-012 / FR-UP-020: M0 exposes catalog-refresh cursors only. Account
// management sync and settings are M1, which the tab states explicitly.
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
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.syncJobs });
      queryClient.invalidateQueries({ queryKey: ['token-models'] });
      queryClient.invalidateQueries({ queryKey: ['account-tokens'] });
    },
  });

  const runSync = () => {
    setLastResult(null);
    syncMutation.mutate();
  };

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

  return (
    <Space direction="vertical" size="middle">
      <Alert type="info" showIcon message={t('sync.tab.m1Notice')} />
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
        title={t('sync.tab.jobsTitle')}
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
        <Space direction="vertical" size="middle">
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
            <Table<SyncJob>
              rowKey="tokenId"
              size="small"
              columns={columns}
              dataSource={jobsQuery.data?.jobs ?? []}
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
        </Space>
      </Card>
    </Space>
  );
}
