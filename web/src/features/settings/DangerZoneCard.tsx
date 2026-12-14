import { Alert, Card, Flex, Typography } from 'antd';
import { useTranslation } from 'react-i18next';

// FR-UI-020 / FR-UX-017: M0 has no clear-data, budget-reset or uninstall endpoint.
export function DangerZoneCard() {
  const { t } = useTranslation(['settings', 'common']);

  return (
    <Card title={t('danger.title')}>
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('danger.description')}</Typography.Text>
        <Alert
          type="warning"
          showIcon
          message={t('danger.unavailableTitle')}
          description={t('danger.unavailableDescription')}
        />
      </Flex>
    </Card>
  );
}
