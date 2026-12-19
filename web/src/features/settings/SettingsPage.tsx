import { Button, Flex, Tabs } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { DASH, formatNumber } from '@/lib/format';
import { toggleBusinessState, type BusinessState } from '@/lib/status';
import { AboutCard } from './AboutCard';
import { AppearanceCard } from './AppearanceCard';
import { DangerZoneCard } from './DangerZoneCard';
import { GatewaySettingsCard } from './GatewaySettingsCard';
import { ModelMappingsCard } from './ModelMappingsCard';
import { ProfitSettingsCard } from './ProfitSettingsCard';
import { MODEL_MAPPINGS_QUERY_KEY } from './model-mapping-utils';
import { ProbeSettingsCard } from './ProbeSettingsCard';
import { PROBE_SETTINGS_QUERY_KEY } from './ProbeSettingsCard';
import { SchedulerCard } from './SchedulerCard';
import { SettingsStatBar, SettingsStatus, type SettingsStat } from './SettingsCard';

const TAB_PARAM = 'tab';
const GENERAL_TAB = 'general';
const PROBE_TAB = 'probe';
const PROFIT_TAB = 'profit';

function databaseBusinessState(database: string | undefined): BusinessState | null {
  if (!database) return null;
  if (database === 'ready') return 'available';
  if (database === 'unavailable') return 'blocked';
  return 'pending';
}

// FR-UI-020: global settings page composed of independently loading cards.
// FR-POOL-038/039: the probe strategy lives on its own tab, kept in the URL so a refresh
// or a shared link restores the same tab; unknown values fall back to the general tab.
// FR-UX-019: the page keeps the padded app-shell content area (it is not a table page)
// but states the situation first: one compact conclusion bar above the tabs.
export default function SettingsPage() {
  const { t, i18n } = useTranslation(['settings', 'common']);
  const [searchParams, setSearchParams] = useSearchParams();
  const queryClient = useQueryClient();
  const { status, statusLoading, statusError, timeZone } = useRuntime();
  const requestedTab = searchParams.get(TAB_PARAM);
  const activeTab = requestedTab === PROBE_TAB || requestedTab === PROFIT_TAB ? requestedTab : GENERAL_TAB;
  const locale = i18n.language === 'en-US' ? 'en-US' : 'zh-CN';

  const changeTab = (key: string) => {
    const next = new URLSearchParams(searchParams);
    if (key === PROBE_TAB || key === PROFIT_TAB) next.set(TAB_PARAM, key);
    else next.delete(TAB_PARAM);
    setSearchParams(next, { replace: true });
  };

  // The bar reuses the cache entries the cards below already own; no extra endpoint.
  const schedulerQuery = useQuery({ queryKey: ['scheduler'], queryFn: api.scheduler });
  const mappingsQuery = useQuery({
    queryKey: MODEL_MAPPINGS_QUERY_KEY,
    queryFn: api.modelMappings,
  });
  const probeQuery = useQuery({
    queryKey: PROBE_SETTINGS_QUERY_KEY,
    queryFn: api.probeSettings,
  });

  const queries = [schedulerQuery, mappingsQuery, probeQuery];
  const settled = queries.every((query) => query.isSuccess || query.isError) && !statusLoading;
  const errorCount = queries.filter((query) => query.isError).length + (statusError ? 1 : 0);
  // Unknown is never 0: the issue count is only a number once every source has answered.
  const issuesValue = settled ? formatNumber(errorCount, locale) : DASH;

  const databaseState = databaseBusinessState(status?.database);
  const gatewayState = status ? toggleBusinessState(status.capabilities.gateway) : null;
  const workersState = schedulerQuery.data
    ? toggleBusinessState(schedulerQuery.data.workersEnabled)
    : null;
  const probeState = probeQuery.data ? toggleBusinessState(probeQuery.data.firstEnabled) : null;

  const stats: SettingsStat[] = [
    {
      key: 'database',
      label: t('about.database'),
      value: databaseState ? <SettingsStatus state={databaseState} /> : DASH,
    },
    {
      key: 'gateway',
      label: t('about.gatewayCapability'),
      value: gatewayState ? <SettingsStatus state={gatewayState} /> : DASH,
    },
    {
      key: 'workers',
      label: t('scheduler.workers'),
      value: workersState ? <SettingsStatus state={workersState} /> : DASH,
    },
    {
      key: 'probeQueue',
      label: t('probe.fields.firstEnabled.label'),
      value: probeState ? <SettingsStatus state={probeState} /> : DASH,
    },
    {
      key: 'mappings',
      label: t('page.stats.mappings'),
      value: mappingsQuery.data ? formatNumber(mappingsQuery.data.total, locale) : DASH,
    },
    {
      key: 'issues',
      label: t('page.stats.issues'),
      value: issuesValue,
      tone: errorCount > 0 ? 'error' : 'default',
    },
  ];

  const retryAll = () => {
    for (const queryKey of [
      ['status'],
      ['scheduler'],
      MODEL_MAPPINGS_QUERY_KEY,
      PROBE_SETTINGS_QUERY_KEY,
      ['settings', 'gateway'],
    ]) {
      void queryClient.invalidateQueries({ queryKey });
    }
  };

  return (
    <Flex vertical gap="small">
      <section className="mh-dp-card flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <h1 className="text-sm font-semibold text-foreground">{t('page.title')}</h1>
        </div>
        <p className="mh-dp-secondary">{t('page.description')}</p>
        <SettingsStatBar
          items={stats}
          meta={`${t('common:timezone.label')} ${timeZone}`}
        />
        {errorCount > 0 ? (
          <Flex wrap gap="small" align="center">
            <Button size="small" onClick={retryAll}>
              {t('common:action.retry')}
            </Button>
          </Flex>
        ) : null}
      </section>
      <Tabs
        size="small"
        activeKey={activeTab}
        onChange={changeTab}
        items={[
          {
            key: GENERAL_TAB,
            label: t('tabs.general'),
            children: (
              <Flex vertical gap="small">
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
          {
            key: PROFIT_TAB,
            label: t('common:nav.profit'),
            children: <ProfitSettingsCard />,
          },
        ]}
      />
    </Flex>
  );
}
