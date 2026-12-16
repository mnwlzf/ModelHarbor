import {
  Alert,
  Button,
  Card,
  Empty,
  Flex,
  Skeleton,
  Table,
  Tag,
  Tooltip,
  Typography,
  type TableProps,
} from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { SchedulerTask } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatDateTime, formatNumber } from '@/lib/format';
import { enumLabel } from '@/lib/status';
import { codeText } from '@/lib/errors';
import { SettingsErrorAlert } from './SettingsErrorAlert';

function dataLocale(language: string | undefined): string {
  // Intl requires a BCP 47 locale; pseudo-localization still formats numbers and dates in zh-CN.
  return language === 'en-US' ? 'en-US' : 'zh-CN';
}

// FR-UI-020 / NFR-OBS-005: the five M0 tasks are static; available=false means there are no metrics.
export function SchedulerCard() {
  const { t, i18n } = useTranslation(['settings', 'common']);
  const { timeZone } = useRuntime();
  const queryClient = useQueryClient();
  const locale = dataLocale(i18n.language);

  const schedulerQuery = useQuery({
    queryKey: ['scheduler'],
    queryFn: api.scheduler,
  });
  const data = schedulerQuery.data;

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ['scheduler'] });
  };

  const stateLabel = (state: string): string => {
    switch (state) {
      case 'idle':
        return t('scheduler.stateIdle');
      case 'running':
        return t('scheduler.stateRunning');
      case 'disabled':
        return t('scheduler.stateDisabled');
      case 'error':
        return t('scheduler.stateError');
      default:
        return `${state}?`;
    }
  };

  const columns: TableProps<SchedulerTask>['columns'] = [
    {
      title: t('scheduler.columns.task'),
      dataIndex: 'name',
      key: 'name',
      render: (name: string) => enumLabel('schedulerTask', name),
    },
    {
      title: t('scheduler.columns.state'),
      dataIndex: 'state',
      key: 'state',
      render: (state: string) => stateLabel(state),
    },
    {
      title: t('scheduler.columns.available'),
      dataIndex: 'available',
      key: 'available',
      render: (available: boolean) => (
        <Tag color={available ? 'success' : 'default'}>
          {available ? t('scheduler.available') : t('scheduler.unavailable')}
        </Tag>
      ),
    },
    {
      title: (
        <Tooltip title={t('scheduler.runsHint')}>
          <span>{t('scheduler.columns.runs')}</span>
        </Tooltip>
      ),
      dataIndex: 'runs',
      key: 'runs',
      align: 'right',
      render: (runs: number, task) => (task.available ? formatNumber(runs, locale) : DASH),
    },
    {
      title: t('scheduler.columns.lastRunAt'),
      dataIndex: 'lastRunAt',
      key: 'lastRunAt',
      render: (value: string | null, task) =>
        task.available ? formatDateTime(value, locale, timeZone) : DASH,
    },
    {
      title: t('scheduler.columns.lastDurationMs'),
      dataIndex: 'lastDurationMs',
      key: 'lastDurationMs',
      align: 'right',
      render: (value: number, task) =>
        task.available ? `${formatNumber(value, locale)} ${t('common:unit.ms')}` : DASH,
    },
    {
      title: t('scheduler.columns.lastError'),
      dataIndex: 'lastError',
      key: 'lastError',
      // FR-UI-007: show the stable reason code through the shared error dictionary;
      // never replace a concrete reason with a generic "failed" label.
      render: (value: string) => (value ? codeText(value) : DASH),
    },
    {
      title: (
        <Tooltip title={t('scheduler.nextRunHint')}>
          <span>{t('scheduler.columns.nextRunAt')}</span>
        </Tooltip>
      ),
      dataIndex: 'nextRunAt',
      key: 'nextRunAt',
      render: (value: string | null, task) =>
        task.available ? formatDateTime(value, locale, timeZone) : DASH,
    },
    {
      title: t('scheduler.columns.note'),
      dataIndex: 'note',
      key: 'note',
      // The M0 backend note is Chinese prose; never surface it raw. Use a localized static-state label.
      render: (_value: string, task) =>
        task.available ? DASH : t('scheduler.staticTaskNote'),
    },
  ];

  const hasUnavailable = data ? data.tasks.some((task) => !task.available) : false;

  return (
    <Card
      title={t('scheduler.title')}
      extra={
        <Button
          size="small"
          onClick={refresh}
          loading={schedulerQuery.isFetching}
          disabled={schedulerQuery.isFetching}
        >
          {t('common:action.refresh')}
        </Button>
      }
    >
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('scheduler.description')}</Typography.Text>
        {schedulerQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : schedulerQuery.isError && !data ? (
          <SettingsErrorAlert
            error={schedulerQuery.error}
            onRetry={() => void schedulerQuery.refetch()}
            retrying={schedulerQuery.isFetching}
          />
        ) : data ? (
          <>
            <Flex wrap gap="small" align="center">
              <Typography.Text strong>{t('scheduler.workers')}</Typography.Text>
              <Tag color={data.workersEnabled ? 'success' : 'default'}>
                {data.workersEnabled
                  ? t('common:m0.workersEnabled')
                  : t('common:m0.workersDisabled')}
              </Tag>
            </Flex>
            {hasUnavailable ? (
              <Alert
                type="warning"
                showIcon
                message={t('scheduler.noRuntimeMetrics')}
                description={t('scheduler.noRuntimeMetricsDetail')}
              />
            ) : null}
            {data.tasks.length === 0 ? (
              <Empty description={t('scheduler.empty')} />
            ) : (
              <Table<SchedulerTask>
                rowKey="name"
                size="small"
                columns={columns}
                dataSource={data.tasks}
                pagination={false}
                scroll={{ x: 'max-content' }}
              />
            )}
          </>
        ) : (
          <Empty description={t('common:state.emptyTitle')} />
        )}
      </Flex>
    </Card>
  );
}
