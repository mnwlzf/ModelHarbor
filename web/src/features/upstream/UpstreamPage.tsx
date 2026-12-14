import { useEffect, useMemo, useState } from 'react';
import {
  App,
  Button,
  Card,
  Col,
  Empty,
  Flex,
  Input,
  Row,
  Skeleton,
  Space,
  Statistic,
  Switch,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { PlusOutlined, SearchOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Site, SyncResponse } from '@/api/types';
import { formatDateTime, formatNumber } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { SiteDeleteModal } from './SiteDeleteModal';
import { SiteDetailDrawer } from './SiteDetailDrawer';
import { SiteFormModal } from './SiteFormModal';
import { SyncResultAlert } from './SyncResultAlert';
import {
  ErrorAlert,
  errorToastText,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

// FR-UI-012 / FR-UP-001~011: the M0 upstream surface is site → account → key.
// Search and the open site drawer are both addressable through the URL.
export default function UpstreamPage() {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();

  const [searchDraft, setSearchDraft] = useState(searchParams.get('siteSearch') ?? '');
  const [formOpen, setFormOpen] = useState(false);
  const [editingSite, setEditingSite] = useState<Site | null>(null);
  const [deletingSite, setDeletingSite] = useState<Site | null>(null);
  const [lastSync, setLastSync] = useState<SyncResponse | null>(null);

  const committedSearch = searchParams.get('siteSearch') ?? '';
  const siteParam = searchParams.get('site');
  const drawerSiteId = siteParam && /^\d+$/.test(siteParam) ? Number(siteParam) : null;

  const sitesQuery = useQuery({
    queryKey: upstreamQueryKeys.sites,
    queryFn: api.listSites,
  });
  const sites = sitesQuery.data?.sites ?? [];

  useEffect(() => {
    setSearchDraft(committedSearch);
  }, [committedSearch]);

  useEffect(() => {
    if (searchDraft === committedSearch) return;
    const timer = window.setTimeout(() => {
      setSearchParams(
        (previous) => {
          const next = new URLSearchParams(previous);
          if (searchDraft) next.set('siteSearch', searchDraft);
          else next.delete('siteSearch');
          return next;
        },
        { replace: true },
      );
    }, 300);
    return () => window.clearTimeout(timer);
  }, [searchDraft, committedSearch, setSearchParams]);

  const keyword = committedSearch.trim().toLowerCase();
  const filteredSites = useMemo(() => {
    if (!keyword) return sites;
    return sites.filter((site) =>
      [String(site.id), site.name, site.platform, site.baseUrl].some((value) =>
        value.toLowerCase().includes(keyword),
      ),
    );
  }, [sites, keyword]);

  const selectedSite = drawerSiteId !== null
    ? sites.find((site) => site.id === drawerSiteId)
    : undefined;

  const toggleSiteMutation = useMutation({
    mutationFn: (site: Site) =>
      api.updateSite(site.id, {
        name: site.name,
        platform: site.platform,
        baseUrl: site.baseUrl,
        enabled: !site.enabled,
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const invalidateAfterSync = () => {
    queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.syncJobs });
    queryClient.invalidateQueries({ queryKey: ['token-models'] });
    queryClient.invalidateQueries({ queryKey: ['account-tokens'] });
  };

  const syncAllMutation = useMutation({
    mutationFn: () => api.syncAll(),
    onSuccess: (result) => {
      setLastSync(result);
      invalidateAfterSync();
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const siteSyncMutation = useMutation({
    mutationFn: (siteId: number) => api.syncSite(siteId),
    onSuccess: (result) => {
      setLastSync(result);
      invalidateAfterSync();
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const openSite = (siteId: number) => {
    setSearchParams((previous) => {
      const next = new URLSearchParams(previous);
      next.set('site', String(siteId));
      return next;
    });
  };

  const closeSite = () => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        next.delete('site');
        return next;
      },
      { replace: true },
    );
  };

  const clearSearch = () => {
    setSearchDraft('');
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        next.delete('siteSearch');
        return next;
      },
      { replace: true },
    );
  };

  const openCreate = () => {
    setEditingSite(null);
    setFormOpen(true);
  };

  const openEdit = (site: Site) => {
    setEditingSite(site);
    setFormOpen(true);
  };

  const closeForm = () => {
    setFormOpen(false);
    setEditingSite(null);
  };

  const syncPending = syncAllMutation.isPending || siteSyncMutation.isPending;

  const columns: TableColumnsType<Site> = [
    {
      title: t('common:field.name'),
      dataIndex: 'name',
      key: 'name',
      width: 200,
      render: (_value: string, site) => (
        <Button type="link" onClick={() => openSite(site.id)}>
          {site.name}
        </Button>
      ),
    },
    {
      title: t('site.table.platform'),
      dataIndex: 'platform',
      key: 'platform',
      width: 120,
      render: (value: string) => <Tag>{value}</Tag>,
    },
    {
      title: t('site.table.baseUrl'),
      dataIndex: 'baseUrl',
      key: 'baseUrl',
      width: 260,
      render: (value: string) => (
        <Typography.Text ellipsis={{ tooltip: value }}>{value}</Typography.Text>
      ),
    },
    {
      title: t('site.table.accounts'),
      dataIndex: 'accounts',
      key: 'accounts',
      width: 100,
      align: 'right',
      render: (value: number | undefined) => formatNumber(value ?? 0, locale),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 180,
      render: (_, site) => {
        const state = toggleBusinessState(site.enabled);
        const pending = toggleSiteMutation.isPending && toggleSiteMutation.variables?.id === site.id;
        return (
          <Space size="small">
            <Tag color={businessColor(state)}>{businessLabel(state)}</Tag>
            <Switch
              checked={site.enabled}
              loading={pending}
              disabled={pending}
              onChange={() => toggleSiteMutation.mutate(site)}
              aria-label={t('site.table.toggleAria', { name: site.name })}
            />
          </Space>
        );
      },
    },
    {
      title: t('common:field.createdAt'),
      dataIndex: 'createdAt',
      key: 'createdAt',
      width: 220,
      render: (value: string) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      width: 300,
      render: (_, site) => (
        <Space wrap size="small">
          <Button type="link" size="small" onClick={() => openSite(site.id)}>
            {t('common:action.details')}
          </Button>
          <Button type="link" size="small" onClick={() => openEdit(site)}>
            {t('common:action.edit')}
          </Button>
          <Button
            type="link"
            size="small"
            icon={<SyncOutlined />}
            loading={siteSyncMutation.isPending && siteSyncMutation.variables === site.id}
            disabled={syncPending}
            onClick={() => {
              setLastSync(null);
              siteSyncMutation.mutate(site.id);
            }}
          >
            {t('common:action.sync')}
          </Button>
          <Button type="link" size="small" danger onClick={() => setDeletingSite(site)}>
            {t('common:action.delete')}
          </Button>
        </Space>
      ),
    },
  ];

  const tableEmpty = sitesQuery.isLoading ? (
    <Skeleton active paragraph={{ rows: 3 }} />
  ) : sites.length === 0 ? (
    <Empty
      description={
        <Space direction="vertical" size={2} align="center">
          <Typography.Text strong>{t('page.empty.title')}</Typography.Text>
          <Typography.Text type="secondary">{t('page.empty.description')}</Typography.Text>
        </Space>
      }
    >
      <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
        {t('page.empty.action')}
      </Button>
    </Empty>
  ) : (
    <Empty
      description={
        <Space direction="vertical" size={2} align="center">
          <Typography.Text strong>{t('page.noMatch.title')}</Typography.Text>
          <Typography.Text type="secondary">{t('page.noMatch.description')}</Typography.Text>
        </Space>
      }
    >
      <Button onClick={clearSearch}>{t('common:action.clearFilters')}</Button>
    </Empty>
  );

  const enabledSites = sites.filter((site) => site.enabled).length;
  const accountTotal = sites.reduce((total, site) => total + (site.accounts ?? 0), 0);
  const loadFailed = sitesQuery.isError && !sitesQuery.data;

  return (
    <Flex vertical gap="middle">
      <Flex justify="space-between" align="flex-start" wrap gap="middle">
        <Space direction="vertical" size={0}>
          <Typography.Title level={3}>{t('page.title')}</Typography.Title>
          <Typography.Text type="secondary">{t('page.subtitle')}</Typography.Text>
        </Space>
        <Space wrap>
          <Button
            icon={<SyncOutlined />}
            loading={syncAllMutation.isPending}
            disabled={syncPending}
            onClick={() => {
              setLastSync(null);
              syncAllMutation.mutate();
            }}
          >
            {t('page.syncAll')}
          </Button>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t('page.createSite')}
          </Button>
        </Space>
      </Flex>

      <Card size="small">
        <Space size="large" wrap>
          <Statistic
            title={t('page.summary.total')}
            value={sites.length}
            loading={sitesQuery.isLoading}
          />
          <Statistic
            title={t('page.summary.enabled')}
            value={enabledSites}
            loading={sitesQuery.isLoading}
          />
          <Statistic
            title={t('page.summary.accounts')}
            value={accountTotal}
            loading={sitesQuery.isLoading}
          />
        </Space>
      </Card>

      {lastSync ? <SyncResultAlert result={lastSync} onClose={() => setLastSync(null)} /> : null}
      {sitesQuery.isError && !loadFailed ? (
        <ErrorAlert error={sitesQuery.error} onRetry={() => sitesQuery.refetch()} />
      ) : null}

      {loadFailed ? (
        <ErrorAlert error={sitesQuery.error} onRetry={() => sitesQuery.refetch()} />
      ) : (
        <Card>
          <Space direction="vertical" size="middle">
            <Row gutter={[12, 12]} align="middle">
              <Col xs={24} md={16}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  value={searchDraft}
                  onChange={(event) => setSearchDraft(event.target.value)}
                  placeholder={t('page.searchPlaceholder')}
                  aria-label={t('page.searchLabel')}
                />
              </Col>
              <Col xs={24} md={8}>
                <Flex justify="flex-end">
                  {committedSearch ? (
                    <Button onClick={clearSearch}>{t('common:action.clearFilters')}</Button>
                  ) : null}
                </Flex>
              </Col>
            </Row>
            <Table<Site>
              rowKey="id"
              columns={columns}
              dataSource={filteredSites}
              loading={sitesQuery.isFetching}
              pagination={false}
              scroll={{ x: 1320 }}
              locale={{ emptyText: tableEmpty }}
            />
          </Space>
        </Card>
      )}

      <SiteFormModal open={formOpen} site={editingSite} onClose={closeForm} />
      <SiteDeleteModal
        open={deletingSite !== null}
        site={deletingSite}
        onClose={() => setDeletingSite(null)}
        onDeleted={(siteId) => {
          if (drawerSiteId === siteId) closeSite();
        }}
      />
      <SiteDetailDrawer
        open={drawerSiteId !== null}
        site={selectedSite}
        loading={sitesQuery.isLoading}
        loadError={sitesQuery.isError && !sitesQuery.data ? sitesQuery.error : undefined}
        onRetry={() => sitesQuery.refetch()}
        onClose={closeSite}
      />
    </Flex>
  );
}
