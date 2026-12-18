import { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { App, Button, Flex, Segmented, Tag } from 'antd';
import { AppstoreOutlined, DashboardOutlined, HistoryOutlined, ReloadOutlined, SettingOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { errorText } from '@/lib/errors';
import { PageToolbar } from '@/app/page-toolbar';
import { ProbeMatrix } from './ProbeMatrix';
import { ProbeOverview } from './ProbeOverview';
import { ProbeTimeline } from './ProbeTimeline';
import { TokenProbeConfig } from './TokenProbeConfig';
import type { TokenOption } from './types';

// FR-UI-019: probing and observation page. It reads local records only (FR-POOL-035)
// and never asks the browser to contact an upstream service.
// FR-UX-019: the page follows the shared full-height data-page skeleton: the shell breadcrumb
// already names the page, the state tag is portalled into the shell utility bar, and the
// active view owns the only scroll container of the page.
type RuntimeTab = 'matrix' | 'timeline' | 'overview' | 'config';

export default function RuntimePage() {
  const { t, i18n } = useTranslation(['runtime', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();
  const view = searchParams.get('view');
  const activeTab: RuntimeTab = view === 'matrix' || view === 'timeline' || view === 'config' || view === 'overview'
    ? view
    : searchParams.has('tokenId') || searchParams.has('limit') ? 'timeline'
      : searchParams.has('token') ? 'config' : 'matrix';
  const setActiveTab = (tab: RuntimeTab) => {
    setSearchParams((previous) => {
      const next = new URLSearchParams(previous);
      next.set('view', tab);
      return next;
    });
  };
  const [refreshing, setRefreshing] = useState(false);

  const keySourcesQuery = useQuery({
    queryKey: ['key-sources'],
    queryFn: api.keySources,
  });

  const tokenOptions = useMemo<TokenOption[]>(() => {
    const sites = keySourcesQuery.data?.sites ?? [];
    return sites.flatMap((site) =>
      site.accounts.flatMap((account) =>
        account.tokens.map((token) => ({
          value: token.id,
          label: t('runtime:token.optionLabel', {
            site: site.name,
            account: account.name,
            token: token.name,
          }),
          name: token.name,
          enabled: token.enabled,
          hasKey: token.hasKey,
          siteName: site.name,
          accountName: account.name,
        })),
      ),
    );
  }, [keySourcesQuery.data, t, i18n.language]);

  const refreshAll = async () => {
    setRefreshing(true);
    try {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['probe-flow'] }, { throwOnError: true }),
        queryClient.invalidateQueries({ queryKey: ['key-sources'] }, { throwOnError: true }),
        queryClient.invalidateQueries({ queryKey: ['token-model-pool'] }, { throwOnError: true }),
      ]);
      message.success(t('runtime:page.refreshed'));
    } catch (error) {
      message.error(errorText(error));
    } finally {
      setRefreshing(false);
    }
  };

  const openConfig = () => setActiveTab('config');
  const refreshKeySources = () => {
    void keySourcesQuery.refetch();
  };

  const tabOptions = [
    { value: 'matrix' as const, label: t('runtime:tab.matrix'), icon: <AppstoreOutlined /> },
    { value: 'timeline' as const, label: t('runtime:tab.timeline'), icon: <HistoryOutlined /> },
    { value: 'overview' as const, label: t('runtime:overview.title'), icon: <DashboardOutlined /> },
    { value: 'config' as const, label: t('runtime:tab.config'), icon: <SettingOutlined /> },
  ];

  return (
    <Flex vertical gap="middle" className="mh-dp-page">
      {/* FR-UX-001: the page state tag belongs to the shell utility bar, next to the global actions. */}
      <PageToolbar>
        {activeTab !== 'config' ? <Tag>{t('runtime:page.readOnlyTag')}</Tag> : null}
      </PageToolbar>

      <section className="mh-dp-filters">
        <div className="mh-dp-toolbar">
          <Segmented<RuntimeTab>
            size="small"
            value={activeTab}
            aria-label={t('runtime:tab.label')}
            options={tabOptions}
            onChange={(value) => setActiveTab(value)}
          />
          <div className="mh-dp-toolbar-right">
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={refreshing}
              onClick={() => {
                void refreshAll();
              }}
            >
              {t('common:action.refresh')}
            </Button>
          </div>
        </div>
      </section>

      {activeTab === 'matrix' ? <ProbeMatrix onOpenConfig={openConfig} /> : null}

      {activeTab === 'timeline' ? (
        <ProbeTimeline
          tokens={tokenOptions}
          tokensLoading={keySourcesQuery.isFetching}
          tokensError={keySourcesQuery.isError ? keySourcesQuery.error : null}
          onRetryTokens={refreshKeySources}
          onOpenConfig={openConfig}
        />
      ) : null}

      {activeTab === 'config' ? (
        <TokenProbeConfig
          tokens={tokenOptions}
          tokensLoading={keySourcesQuery.isFetching}
          tokensError={keySourcesQuery.isError ? keySourcesQuery.error : null}
          onRetryTokens={refreshKeySources}
        />
      ) : null}

      {activeTab === 'overview' ? (
        <section className="mh-dp-panel">
          <Flex vertical gap="small" className="mh-dp-table-scroll is-scrollable">
            <ProbeOverview onOpenConfig={openConfig} />
          </Flex>
        </section>
      ) : null}

      <details className="mh-dp-notes">
        <summary>{t('runtime:notes.title')}</summary>
        <ul>
          <li>{t('runtime:page.subtitle')}</li>
          <li>{t('runtime:page.readOnlyHint')}</li>
          <li>{t('runtime:notes.evidence')}</li>
          <li>{t('runtime:notes.unknown')}</li>
          <li>{t('runtime:timeline.filtersHint')}</li>
        </ul>
      </details>
    </Flex>
  );
}
