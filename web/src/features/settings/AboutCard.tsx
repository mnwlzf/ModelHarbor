import { useState } from 'react';
import { Alert, Empty, Flex, Skeleton, Tooltip } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { useRuntime } from '@/app/runtime';
import { DASH } from '@/lib/format';
import { toggleBusinessState, type BusinessState } from '@/lib/status';
import { SettingsCard, SettingsStatus } from './SettingsCard';
import { SettingsErrorAlert } from './SettingsErrorAlert';

function databaseBusinessState(database: string): BusinessState {
  if (database === 'ready') return 'available';
  if (database === 'unavailable') return 'blocked';
  return 'pending';
}

// FR-UI-020 / FR-UX-023: only render fields the M0 status endpoint actually returns.
// FR-UX-019: the rows use the shared data-page density; the status word is unified and the
// raw endpoint wording stays in a tooltip.
export function AboutCard() {
  const { t } = useTranslation(['settings', 'common']);
  const { status, statusLoading, statusError } = useRuntime();
  const queryClient = useQueryClient();
  const [retrying, setRetrying] = useState(false);

  const retryStatus = async () => {
    setRetrying(true);
    try {
      await queryClient.invalidateQueries({ queryKey: ['status'] });
    } finally {
      setRetrying(false);
    }
  };

  const databaseLabel = status
    ? status.database === 'ready'
      ? t('about.databaseReady')
      : status.database === 'unavailable'
        ? t('about.databaseUnavailable')
        : `${status.database}?`
    : DASH;

  const rows = status
    ? [
        { key: 'name', label: t('common:field.name'), value: status.name || DASH },
        { key: 'version', label: t('common:field.version'), value: status.version || DASH },
        {
          key: 'database',
          label: t('about.database'),
          value: (
            <Tooltip title={databaseLabel}>
              <span>
                <SettingsStatus state={databaseBusinessState(status.database)} />
              </span>
            </Tooltip>
          ),
        },
        { key: 'timeZone', label: t('common:timezone.label'), value: status.timeZone || DASH },
        {
          key: 'gateway',
          label: t('about.gatewayCapability'),
          value: (
            <Tooltip
              title={status.capabilities.gateway ? t('about.enabled') : t('about.disabled')}
            >
              <span>
                <SettingsStatus state={toggleBusinessState(status.capabilities.gateway)} />
              </span>
            </Tooltip>
          ),
        },
        {
          key: 'workers',
          label: t('about.workersCapability'),
          value: (
            <Tooltip
              title={status.capabilities.workers ? t('about.enabled') : t('about.disabled')}
            >
              <span>
                <SettingsStatus state={toggleBusinessState(status.capabilities.workers)} />
              </span>
            </Tooltip>
          ),
        },
      ]
    : [];

  return (
    <SettingsCard title={t('about.title')} description={t('about.description')}>
      <Flex vertical gap="small">
        {statusLoading ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : (
          <Flex vertical gap="small">
            {statusError ? (
              <SettingsErrorAlert
                error={statusError}
                onRetry={() => void retryStatus()}
                retrying={retrying}
              />
            ) : null}
            {status ? (
              <>
                <dl className="flex flex-col gap-2">
                  {rows.map((row) => (
                    <div key={row.key} className="flex flex-wrap items-center justify-between gap-2">
                      <dt className="mh-dp-stat">{row.label}</dt>
                      <dd className="mh-dp-stat-value">{row.value}</dd>
                    </div>
                  ))}
                </dl>
                <Alert
                  type="info"
                  showIcon
                  message={t('about.notAvailableTitle')}
                  description={t('about.notAvailableDescription')}
                />
              </>
            ) : statusError ? null : (
              <Empty description={t('about.statusUnavailable')} />
            )}
          </Flex>
        )}
      </Flex>
    </SettingsCard>
  );
}
