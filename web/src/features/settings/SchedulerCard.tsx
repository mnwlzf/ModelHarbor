import {
  Alert,
  Button,
  Empty,
  Flex,
  Skeleton,
  Table,
  Tooltip,
  type TableProps,
} from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { SchedulerTask } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { DASH, formatNumber } from '@/lib/format';
import { enumLabel, toggleBusinessState } from '@/lib/status';
import { codeText } from '@/lib/errors';
import { SettingsCard, SettingsEllipsis, SettingsStatus, SettingsTime } from './SettingsCard';
import { SettingsErrorAlert } from './SettingsErrorAlert';

function dataLocale(language: string | undefined): string {
  // Intl requires a BCP 47 locale; pseudo-localization still formats numbers and dates in zh-CN.
  return language === 'en-US' ? 'en-US' : 'zh-CN';
}

// FR-UI-020 / NFR-OBS-005: the five M0 tasks are static; available=false means there are no metrics.
// FR-UX-019: same density and containers as the /requests data pages.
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

  const stateTone = (state: string): string => {
    switch (state) {
      case 'running':
        return 'success';
      case 'error':
        return 'error';
      case 'disabled':
        return 'default';
      default:
        return 'warning';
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
      render: (state: string) => (
        <span className="mh-dp-status">
          <span className={`mh-dp-dot is-${stateTone(state)}`} aria-hidden="true" />
          {stateLabel(state)}
        </span>
      ),
    },
    {
      title: t('scheduler.columns.available'),
      dataIndex: 'available',
      key: 'available',
      render: (available: boolean) => (
        <span className="mh-dp-status">
          <span
            className={`mh-dp-dot is-${available ? 'success' : 'default'}`}
            aria-hidden="true"
          />
          {available ? t('scheduler.available') : t('scheduler.unavailable')}
        </span>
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
      render: (runs: number, task) => (
        <span className="mh-dp-numeric">
          {task.available ? formatNumber(runs, locale) : DASH}
        </span>
      ),
    },
    {
      title: t('scheduler.columns.lastRunAt'),
      dataIndex: 'lastRunAt',
      key: 'lastRunAt',
      render: (value: string | null, task) =>
        task.available ? <SettingsTime value={value} timeZone={timeZone} /> : DASH,
    },
    {
      title: t('scheduler.columns.lastDurationMs'),
      dataIndex: 'lastDurationMs',
      key: 'lastDurationMs',
      align: 'right',
      render: (value: number, task) => (
        <span className="mh-dp-numeric">
          {task.available ? `${formatNumber(value, locale)} ${t('common:unit.ms')}` : DASH}
        </span>
      ),
    },
    {
      title: t('scheduler.columns.lastError'),
      dataIndex: 'lastError',
      key: 'lastError',
      // FR-UI-007: show the stable reason code through the shared error dictionary;
      // never replace a concrete reason with a generic "failed" label.
      render: (value: string) => (value ? <SettingsEllipsis text={codeText(value)} /> : DASH),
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
        task.available ? <SettingsTime value={value} timeZone={timeZone} /> : DASH,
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
    <SettingsCard
      title={t('scheduler.title')}
      description={t('scheduler.description')}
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
      <Flex vertical gap="small">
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
              <span className="mh-dp-stat">{t('scheduler.workers')}</span>
              <Tooltip
                title={
                  data.workersEnabled
                    ? t('common:m0.workersEnabled')
                    : t('common:m0.workersDisabled')
                }
              >
                <span>
                  <SettingsStatus state={toggleBusinessState(data.workersEnabled)} />
                </span>
              </Tooltip>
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
              <div className="mh-dp-table">
                <Table<SchedulerTask>
                  rowKey="name"
                  size="small"
                  columns={columns}
                  dataSource={data.tasks}
                  pagination={false}
                  scroll={{ x: 'max-content' }}
                />
              </div>
            )}
          </>
        ) : (
          <Empty description={t('common:state.emptyTitle')} />
        )}
      </Flex>
    </SettingsCard>
  );
}
