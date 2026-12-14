import { useState } from 'react';
import {
  Alert,
  Card,
  Descriptions,
  Empty,
  Flex,
  Skeleton,
  Tag,
  Typography,
  type DescriptionsProps,
} from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { useRuntime } from '@/app/runtime';
import { DASH } from '@/lib/format';
import { SettingsErrorAlert } from './SettingsErrorAlert';

// FR-UI-020 / FR-UX-023: only render fields the M0 status endpoint actually returns.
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

  const databaseReady = status?.database === 'ready';
  const databaseLabel = status
    ? status.database === 'ready'
      ? t('about.databaseReady')
      : status.database === 'unavailable'
        ? t('about.databaseUnavailable')
        : `${status.database}?`
    : DASH;

  const items: DescriptionsProps['items'] = status
    ? [
        { key: 'name', label: t('common:field.name'), children: status.name || DASH },
        { key: 'version', label: t('common:field.version'), children: status.version || DASH },
        {
          key: 'database',
          label: t('about.database'),
          children: <Tag color={databaseReady ? 'success' : 'error'}>{databaseLabel}</Tag>,
        },
        { key: 'timeZone', label: t('common:timezone.label'), children: status.timeZone || DASH },
        {
          key: 'gateway',
          label: t('about.gatewayCapability'),
          children: (
            <Tag color={status.capabilities.gateway ? 'success' : 'default'}>
              {status.capabilities.gateway ? t('about.enabled') : t('about.disabled')}
            </Tag>
          ),
        },
        {
          key: 'workers',
          label: t('about.workersCapability'),
          children: (
            <Tag color={status.capabilities.workers ? 'success' : 'default'}>
              {status.capabilities.workers ? t('about.enabled') : t('about.disabled')}
            </Tag>
          ),
        },
      ]
    : [];

  return (
    <Card title={t('about.title')}>
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('about.description')}</Typography.Text>
        {statusLoading ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : (
          <Flex vertical gap="middle">
            {statusError ? (
              <SettingsErrorAlert
                error={statusError}
                onRetry={() => void retryStatus()}
                retrying={retrying}
              />
            ) : null}
            {status ? (
              <>
                <Descriptions bordered size="small" column={1} items={items} />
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
    </Card>
  );
}
