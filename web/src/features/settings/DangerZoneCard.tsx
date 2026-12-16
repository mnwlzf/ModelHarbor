import { useState } from 'react';
import { Alert, Button, Card, Flex, Typography } from 'antd';
import { useTranslation } from 'react-i18next';

// FR-UI-020 / FR-UX-017: the danger zone is isolated, collapsed by default and needs a
// second, explicit expansion before anything inside it is reachable. M0 has no
// clear-data, budget-reset or uninstall endpoint, so no destructive button is rendered.
export function DangerZoneCard() {
  const { t } = useTranslation(['settings', 'common']);
  const [expanded, setExpanded] = useState(false);

  return (
    <Card title={t('danger.title')}>
      <Flex vertical gap="small">
        <Typography.Text type="secondary">{t('danger.description')}</Typography.Text>
        <Typography.Text type="secondary">{t('danger.isolatedHint')}</Typography.Text>
        <Flex>
          <Button
            danger
            type={expanded ? 'default' : 'primary'}
            onClick={() => setExpanded((current) => !current)}
            aria-expanded={expanded}
            aria-label={expanded ? t('danger.collapse') : t('danger.expand')}
          >
            {expanded ? t('danger.collapse') : t('danger.expand')}
          </Button>
        </Flex>
        {expanded ? (
          <Alert
            type="error"
            showIcon
            message={t('danger.unavailableTitle')}
            description={t('danger.unavailableDescription')}
          />
        ) : null}
      </Flex>
    </Card>
  );
}
