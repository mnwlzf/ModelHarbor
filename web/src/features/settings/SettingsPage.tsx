import { Flex, Tabs, Typography } from 'antd';
import { useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { AboutCard } from './AboutCard';
import { AppearanceCard } from './AppearanceCard';
import { DangerZoneCard } from './DangerZoneCard';
import { GatewaySettingsCard } from './GatewaySettingsCard';
import { ModelMappingsCard } from './ModelMappingsCard';
import { ProbeSettingsCard } from './ProbeSettingsCard';
import { SchedulerCard } from './SchedulerCard';

const TAB_PARAM = 'tab';
const GENERAL_TAB = 'general';
const PROBE_TAB = 'probe';

// FR-UI-020: global settings page composed of independently loading cards.
// FR-POOL-038/039: the probe strategy lives on its own tab, kept in the URL so a refresh
// or a shared link restores the same tab; unknown values fall back to the general tab.
export default function SettingsPage() {
  const { t } = useTranslation(['settings', 'common']);
  const [searchParams, setSearchParams] = useSearchParams();
  const activeTab = searchParams.get(TAB_PARAM) === PROBE_TAB ? PROBE_TAB : GENERAL_TAB;

  const changeTab = (key: string) => {
    const next = new URLSearchParams(searchParams);
    if (key === PROBE_TAB) next.set(TAB_PARAM, PROBE_TAB);
    else next.delete(TAB_PARAM);
    setSearchParams(next, { replace: true });
  };

  return (
    <Flex vertical gap="large">
      <Flex vertical gap="small">
        <Typography.Title level={2}>{t('page.title')}</Typography.Title>
        <Typography.Text type="secondary">{t('page.description')}</Typography.Text>
      </Flex>
      <Tabs
        activeKey={activeTab}
        onChange={changeTab}
        items={[
          {
            key: GENERAL_TAB,
            label: t('tabs.general'),
            children: (
              <Flex vertical gap="large">
                <GatewaySettingsCard />
                <SchedulerCard />
                <ModelMappingsCard />
                <AppearanceCard />
                <AboutCard />
                <DangerZoneCard />
              </Flex>
            ),
          },
          {
            key: PROBE_TAB,
            label: t('tabs.probe'),
            children: <ProbeSettingsCard />,
          },
        ]}
      />
    </Flex>
  );
}
