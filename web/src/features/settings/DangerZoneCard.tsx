import { useState } from 'react';
import { Alert, Button, Flex } from 'antd';
import { useTranslation } from 'react-i18next';
import { SettingsCard } from './SettingsCard';

// FR-UI-020 / FR-UX-017: the danger zone is isolated, collapsed by default and needs a
// second, explicit expansion before anything inside it is reachable. M0 has no
// clear-data, budget-reset or uninstall endpoint, so no destructive button is rendered.
// FR-UX-019: the container follows the shared data-page card.
export function DangerZoneCard() {
  const { t } = useTranslation(['settings', 'common']);
  const [expanded, setExpanded] = useState(false);

  return (
    <SettingsCard
      title={t('danger.title')}
      description={
        <>
          {t('danger.description')}
          <span className="mh-dp-secondary">{t('danger.isolatedHint')}</span>
        </>
      }
    >
      <Flex vertical gap="small">
        <Flex>
          <Button
            size="small"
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
    </SettingsCard>
  );
}
