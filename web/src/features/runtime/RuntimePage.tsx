import { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, App, Button, Card, Flex, Tabs, Tag, Typography } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { errorText } from '@/lib/errors';
import { ProbeMatrix } from './ProbeMatrix';
import { ProbeOverview } from './ProbeOverview';
import { ProbeTimeline } from './ProbeTimeline';
import { TokenProbeConfig } from './TokenProbeConfig';
import type { TokenOption } from './types';

// FR-UI-019: probing and observation page. It reads local records only (FR-POOL-035)
// and never asks the browser to contact an upstream service.
type RuntimeTab = 'matrix' | 'timeline' | 'config';

export default function RuntimePage() {
  const { t, i18n } = useTranslation(['runtime', 'common']);
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [searchParams] = useSearchParams();
  const [activeTab, setActiveTab] = useState<RuntimeTab>(() => {
    if (searchParams.has('tokenId') || searchParams.has('limit')) return 'timeline';
    if (searchParams.has('token')) return 'config';
    return 'matrix';
  });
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
        queryClient.invalidateQueries({ queryKey: ['probe-flow'] }),
        queryClient.invalidateQueries({ queryKey: ['key-sources'] }),
        queryClient.invalidateQueries({ queryKey: ['token-model-pool'] }),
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

  return (
    <Flex vertical gap="large">
      <Flex justify="space-between" align="center" gap="middle" wrap>
        <Flex vertical gap="small">
          <Typography.Title level={2}>{t('runtime:page.title')}</Typography.Title>
          <Typography.Text type="secondary">{t('runtime:page.subtitle')}</Typography.Text>
        </Flex>
        <Flex align="center" gap="small" wrap>
          {/* FR-UX-001 / FR-UI-019: the page state is stated next to the single main action. */}
          <Tag>{t('runtime:page.readOnlyTag')}</Tag>
          <Button
            type="primary"
            icon={<ReloadOutlined />}
            loading={refreshing}
            onClick={() => {
              void refreshAll();
            }}
          >
            {t('common:action.refresh')}
          </Button>
        </Flex>
      </Flex>

      <Alert type="info" showIcon message={t('runtime:page.readOnlyHint')} />

      <ProbeOverview onOpenConfig={openConfig} />

      <Card>
        <Tabs
          activeKey={activeTab}
          onChange={(key) => setActiveTab(key as RuntimeTab)}
          items={[
            {
              key: 'matrix',
              label: t('runtime:tab.matrix'),
              children: <ProbeMatrix onOpenConfig={openConfig} />,
            },
            {
              key: 'timeline',
              label: t('runtime:tab.timeline'),
              children: (
                <ProbeTimeline
                  tokens={tokenOptions}
                  tokensLoading={keySourcesQuery.isFetching}
                  tokensError={keySourcesQuery.isError ? keySourcesQuery.error : null}
                  onRetryTokens={refreshKeySources}
                  onOpenConfig={openConfig}
                />
              ),
            },
            {
              key: 'config',
              label: t('runtime:tab.config'),
              children: (
                <TokenProbeConfig
                  tokens={tokenOptions}
                  tokensLoading={keySourcesQuery.isFetching}
                  tokensError={keySourcesQuery.isError ? keySourcesQuery.error : null}
                  onRetryTokens={refreshKeySources}
                />
              ),
            },
          ]}
        />
      </Card>
    </Flex>
  );
}
