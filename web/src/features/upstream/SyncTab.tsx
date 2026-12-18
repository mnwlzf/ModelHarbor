import { useState } from 'react';
import { Alert, Button, ConfigProvider, Empty, Flex, Space, Table, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { ReloadOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { ManagementSyncJob, Site, SyncJob, SyncResponse } from '@/api/types';
import { formatDateTime, formatNumber } from '@/lib/format';
import { codeText } from '@/lib/errors';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { useTheme } from '@/app/theme';
import { managementJobState } from './management-display';
import { ErrorAlert, invalidateUpstreamSurface, upstreamLocale, upstreamQueryKeys } from './shared';
import { SyncResultAlert } from './SyncResultAlert';

interface SyncTabProps {
  site: Site;
  active: boolean;
  // FR-UX-019: on the site page this tab fills the remaining height as a data panel;
  // inside a drawer it keeps its natural height.
  flush?: boolean;
}

// FR-UP-020: the sync tab shows both loops: management snapshots per account (last/next
// attempt, expiry, interval, last error) and existing catalog-refresh cursors. Nothing
// here is fabricated: accounts without a snapshot show the "never synced" state.
export function SyncTab({ site, active, flush = false }: SyncTabProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { tokens } = useTheme();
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

  const timeCell = (value: string | null | undefined) => (
    <time className="mh-dp-time" dateTime={value ?? undefined}>
      {formatDateTime(value, locale, timeZone)}
    </time>
  );

  const managementColumns: TableColumnsType<ManagementSyncJob> = [
    {
      title: t('sync.management.account'),
      key: 'account',
      ellipsis: true,
      render: (_, job) => (
        <Tooltip title={job.name || undefined}>
          <span className="mh-dp-wrap">
            {job.name || `#${formatNumber(job.accountId, locale)}`}
            <span className="mh-dp-secondary">#{formatNumber(job.accountId, locale)}</span>
          </span>
        </Tooltip>
      ),
    },
    {
      title: t('sync.management.interval'),
      dataIndex: 'intervalMinutes',
      key: 'intervalMinutes',
      width: 96,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('sync.management.lastAttemptAt'),
      dataIndex: 'lastAttemptAt',
      key: 'lastAttemptAt',
      width: 148,
      render: (value: string | null | undefined) =>
        value ? timeCell(value) : <span className="mh-dp-secondary">{t('sync.management.never')}</span>,
    },
    {
      title: t('sync.management.nextAttemptAt'),
      dataIndex: 'nextAttemptAt',
      key: 'nextAttemptAt',
      width: 148,
      render: (value: string | null | undefined) => timeCell(value),
    },
    {
      title: t('sync.management.expiresAt'),
      dataIndex: 'expiresAt',
      key: 'expiresAt',
      width: 148,
      render: (value: string | null | undefined) => timeCell(value),
    },
    {
      title: t('sync.management.syncedAt'),
      dataIndex: 'syncedAt',
      key: 'syncedAt',
      width: 148,
      render: (value: string | null | undefined) => timeCell(value),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 180,
      render: (_, job) => {
        const state = managementJobState(job);
        const label =
          state === 'ok'
            ? t('sync.management.ok')
            : state === 'failed'
              ? t('sync.management.failed')
              : t('sync.management.never');
        return (
          <span>
            <span className="mh-dp-status">
              <i
                className={`mh-dp-dot is-${
                  state === 'ok' ? 'success' : state === 'failed' ? 'error' : 'default'
                }`}
              />
              {label}
            </span>
            {job.lastError ? (
              <span className="mh-dp-secondary">
                {t('sync.management.lastError')}: {codeText(job.lastError)}
              </span>
            ) : null}
          </span>
        );
      },
    },
  ];

  const columns: TableColumnsType<SyncJob> = [
    {
      title: t('sync.jobs.tokenId'),
      dataIndex: 'tokenId',
      key: 'tokenId',
      width: 120,
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('sync.jobs.version'),
      dataIndex: 'version',
      key: 'version',
      width: 96,
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('sync.jobs.lastRefresh'),
      dataIndex: 'lastRefresh',
      key: 'lastRefresh',
      width: 148,
      render: (value: string | null) => timeCell(value),
    },
    {
      title: t('sync.jobs.nextRefresh'),
      dataIndex: 'nextRefresh',
      key: 'nextRefresh',
      width: 148,
      render: (value: string | null) => timeCell(value),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 120,
      render: (_, job) => (
        <span className="mh-dp-status">
          <i className={`mh-dp-dot is-${businessColor(job.lastError ? 'blocked' : 'available')}`} />
          {job.lastError ? t('sync.jobs.failed') : t('sync.jobs.ok')}
        </span>
      ),
    },
  ];

  const siteState = toggleBusinessState(site.enabled);
  const managementJobs = jobsQuery.data?.management ?? [];
  const catalogJobs = jobsQuery.data?.jobs ?? [];
  const failedManagement = managementJobs.filter((job) => managementJobState(job) === 'failed').length;

  const tableTheme = {
    components: {
      Table: {
        headerBg: tokens.bgSunken,
        headerColor: tokens.textTertiary,
        borderColor: tokens.borderSubtle,
        rowHoverBg: tokens.bgSunken,
        cellPaddingBlockSM: 5,
        cellPaddingInlineSM: 6,
        cellFontSizeSM: 11,
        headerSplitColor: tokens.borderSubtle,
        headerBorderRadius: 0,
      },
    },
  };

  // FR-FE-006: the tab body must fill the card width, so it uses the Flex layout
  // primitive; an inline-flex Space would shrink-wrap the cards.
  return (
    // FR-UX-019: the panel must stay a direct child of the data page so it can own the
    // remaining height; a wrapper would be flattened by the page's `> * { flex: none }`.
    <>
      <Alert type="info" showIcon message={t('sync.tab.managementNotice')} />
      {lastResult ? <SyncResultAlert result={lastResult} onClose={() => setLastResult(null)} /> : null}
      {syncMutation.error ? (
        <ErrorAlert error={syncMutation.error} title={t('sync.tab.syncFailed')} />
      ) : null}
      {jobsQuery.isError ? (
        <ErrorAlert error={jobsQuery.error} onRetry={() => jobsQuery.refetch()} />
      ) : null}

      <section className={flush ? 'mh-dp-panel flex-1' : 'mh-dp-panel'}>
        <div className="mh-dp-statbar">
          <span className="mh-dp-stat">
            <span>{t('site.table.platform')}</span>
            <b className="mh-dp-stat-value">{site.platform}</b>
          </span>
          <span className="mh-dp-stat">
            <span>{t('common:field.status')}</span>
            <b className="mh-dp-stat-value">
              <span className="mh-dp-status">
                <i className={`mh-dp-dot is-${businessColor(siteState)}`} />
                {businessLabel(siteState)}
              </span>
            </b>
          </span>
          <span className="mh-dp-stat">
            <span>{t('site.table.accounts')}</span>
            <b className="mh-dp-stat-value">{formatNumber(site.accounts ?? 0, locale)}</b>
          </span>
          <span className="mh-dp-stat">
            <span>{t('sync.management.failed')}</span>
            <b className="mh-dp-stat-value">{formatNumber(failedManagement, locale)}</b>
          </span>
          <span className="mh-dp-statbar-meta">
            <Typography.Text type="secondary" copyable={{ text: site.baseUrl }}>
              {site.baseUrl}
            </Typography.Text>
            <span className="mh-dp-secondary">{formatDateTime(site.createdAt, locale, timeZone)}</span>
          </span>
        </div>

        <div className="mh-dp-toolbar flex-none px-3 py-2">
          <Button
            type="primary"
            size="small"
            icon={<SyncOutlined />}
            loading={syncMutation.isPending}
            disabled={syncMutation.isPending}
            onClick={runSync}
          >
            {t('sync.tab.syncAction')}
          </Button>
          <div className="mh-dp-toolbar-right">
            <span className="mh-dp-count-pill">
              {t('sitePage.toolbar.count', { count: formatNumber(managementJobs.length, locale) })}
            </span>
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={jobsQuery.isFetching}
              disabled={jobsQuery.isFetching}
              onClick={() => void jobsQuery.refetch()}
            >
              {t('common:action.refresh')}
            </Button>
          </div>
        </div>

        <div className="flex-1 min-h-0 overflow-auto px-3 pb-3">
          <ConfigProvider theme={tableTheme}>
            <Flex vertical gap="middle">
              <div>
                <h3 className="mh-dp-section-title">{t('sync.tab.settingsTitle')}</h3>
                <Space direction="vertical" size={2}>
                  <Typography.Text type="secondary">
                    {t('site.table.baseUrl')}: {site.baseUrl}
                  </Typography.Text>
                  <Typography.Text type="secondary">
                    {t('common:field.createdAt')}: {formatDateTime(site.createdAt, locale, timeZone)}
                  </Typography.Text>
                </Space>
              </div>

              <div>
                <h3 className="mh-dp-section-title">{t('sync.tab.managementTitle')}</h3>
                {jobsQuery.isError && !jobsQuery.data ? null : (
                  <Table<ManagementSyncJob>
                    className="mh-dp-table"
                    rowKey="accountId"
                    size="small"
                    tableLayout="fixed"
                    columns={managementColumns}
                    dataSource={managementJobs}
                    loading={jobsQuery.isFetching}
                    pagination={false}
                    scroll={{ x: 1040 }}
                    locale={{
                      emptyText: jobsQuery.isLoading ? (
                        <Typography.Text type="secondary">{t('common:state.loading')}</Typography.Text>
                      ) : (
                        <Empty
                          image={Empty.PRESENTED_IMAGE_SIMPLE}
                          description={t('sync.management.empty')}
                        >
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
              </div>

              <div>
                <h3 className="mh-dp-section-title">{t('sync.tab.jobsTitle')}</h3>
                {jobsQuery.isError && !jobsQuery.data ? null : (
                  <Table<SyncJob>
                    className="mh-dp-table"
                    rowKey="tokenId"
                    size="small"
                    tableLayout="fixed"
                    columns={columns}
                    dataSource={catalogJobs}
                    loading={jobsQuery.isFetching}
                    pagination={false}
                    scroll={{ x: 720 }}
                    locale={{
                      emptyText: jobsQuery.isLoading ? (
                        <Typography.Text type="secondary">{t('common:state.loading')}</Typography.Text>
                      ) : (
                        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('sync.jobs.empty')}>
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
              </div>
            </Flex>
          </ConfigProvider>
        </div>
      </section>
    </>
  );
}
