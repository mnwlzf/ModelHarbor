import { Flex, Typography } from 'antd';
import { useTranslation } from 'react-i18next';
import { AboutCard } from './AboutCard';
import { AppearanceCard } from './AppearanceCard';
import { DangerZoneCard } from './DangerZoneCard';
import { GatewaySettingsCard } from './GatewaySettingsCard';
import { SchedulerCard } from './SchedulerCard';

// FR-UI-020: global settings page composed of independently loading cards.
export default function SettingsPage() {
  const { t } = useTranslation(['settings', 'common']);

  return (
    <Flex vertical gap="large">
      <Flex vertical gap="small">
        <Typography.Title level={3}>{t('page.title')}</Typography.Title>
        <Typography.Text type="secondary">{t('page.description')}</Typography.Text>
      </Flex>
      <GatewaySettingsCard />
      <SchedulerCard />
      <AppearanceCard />
      <AboutCard />
      <DangerZoneCard />
    </Flex>
  );
}
