import { useMemo, useState } from 'react';
import {
  Alert,
  App,
  Breadcrumb,
  Button,
  Card,
  Col,
  Dropdown,
  Empty,
  Flex,
  Input,
  Modal,
  Row,
  Select,
  Skeleton,
  Space,
  Statistic,
  Switch,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { AppstoreAddOutlined, MoreOutlined, PlusOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import { useNavigate, useParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, Site, UpstreamToken } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatRate, formatUsd, formatUsdValue } from '@/lib/format';
import { businessColor, businessLabel, enumLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { AccountsTab } from './AccountsTab';
import { KeyGroupCreatorModal } from './KeyGroupCreatorModal';
import { SyncTab } from './SyncTab';
import { TokenBillingDrawer } from './TokenBillingDrawer';
import { TokenFormModal } from './TokenFormModal';
import { TokenModelsDrawer } from './TokenModelsDrawer';
import { TokenSecretModal } from './TokenSecretModal';
import { tokenUpstreamBound } from './management-display';
import {
  ErrorAlert,
  errorToastText,
  invalidateUpstreamSurface,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

// FR-UI-012 / FR-UX-013: one page per site. Keys are the primary content and live on
// the page itself, so reaching a key takes one click from the site list instead of
// walking site -> drawer -> account -> key drawer.
export default function SiteKeysPage() {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const params = useParams();
  const siteId = params.siteId && /^\d+$/.test(params.siteId) ? Number(params.siteId) : null;

  const [tab, setTab] = useState<'keys' | 'accounts' | 'sync'>('keys');
  const [accountFilter, setAccountFilter] = useState<number | 'all'>('all');
  const [formOpen, setFormOpen] = useState(false);
  const [formAccountId, setFormAccountId] = useState<number>(0);
  const [editingToken, setEditingToken] = useState<UpstreamToken | null>(null);
  const [modelsToken, setModelsToken] = useState<UpstreamToken | null>(null);
  const [billingToken, setBillingToken] = useState<UpstreamToken | null>(null);
  const [secretToken, setSecretToken] = useState<UpstreamToken | null>(null);
  const [groupCreatorOpen, setGroupCreatorOpen] = useState(false);
  const [pickAccountOpen, setPickAccountOpen] = useState(false);
  const [pickAccountValue, setPickAccountValue] = useState<number | null>(null);

  const sitesQuery = useQuery({ queryKey: upstreamQueryKeys.sites, queryFn: api.listSites });
  const site: Site | undefined = sitesQuery.data?.sites.find((item) => item.id === siteId);

  const accountsQuery = useQuery({
    queryKey: siteId ? upstreamQueryKeys.siteAccounts(siteId) : ['site-accounts', 'none'],
    queryFn: () => api.listAccounts(siteId ?? 0),
    enabled: siteId !== null,
  });
  const accounts: Account[] = accountsQuery.data?.accounts ?? [];

  // One request per account; the page merges them so a key never hides behind a drawer.
  const tokenQueries = useQueries({
    queries: accounts.map((account) => ({
      queryKey: upstreamQueryKeys.accountTokens(account.id),
      queryFn: () => api.listTokens(account.id),
    })),
  });
  const tokensLoading = tokenQueries.some((query) => query.isLoading);
  const tokensError = tokenQueries.find((query) => query.isError)?.error;
  const allTokens = useMemo(() => {
    const rows: UpstreamToken[] = [];
    tokenQueries.forEach((query, index) => {
      const account = accounts[index];
      (query.data?.tokens ?? []).forEach((token) => {
        rows.push({ ...token, accountName: token.accountName ?? account?.name, accountId: token.accountId ?? account?.id });
      });
    });
    return rows;
  }, [tokenQueries, accounts]);

  const visibleTokens =
    accountFilter === 'all' ? allTokens : allTokens.filter((token) => token.accountId === accountFilter);

  const toggleMutation = useMutation({
    mutationFn: (token: UpstreamToken) =>
      api.updateToken(token.id, { name: token.name, enabled: !token.enabled }),
    onSuccess: (result) => {
      invalidateUpstreamSurface(queryClient);
      if (result?.upstreamSynced === false) message.warning(t('token.message.localOnly'));
      else message.success(t('common:message.saved'));
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (tokenId: number) => api.deleteToken(tokenId),
    onSuccess: () => {
      invalidateUpstreamSurface(queryClient);
      message.success(t('common:message.deleted'));
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const syncMutation = useMutation({
    mutationFn: () => api.syncSite(siteId ?? 0),
    onSuccess: () => {
      invalidateUpstreamSurface(queryClient);
      message.success(t('common:message.refreshSuccess'));
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const confirmDelete = (token: UpstreamToken) => {
    const bound = tokenUpstreamBound(token);
    modal.confirm({
      title: t('token.delete.title'),
      content: bound
        ? t('token.delete.boundContent', { name: token.name })
        : t('token.delete.content', { name: token.name }),
      okText: t('common:action.delete'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: async () => {
        try {
          await deleteMutation.mutateAsync(token.id);
        } catch {
          // The mutation's own onError toast reports the failure.
        }
      },
    });
  };

  const openCreate = () => {
    setEditingToken(null);
    if (accountFilter !== 'all') {
      setFormAccountId(accountFilter);
      setFormOpen(true);
      return;
    }
    if (accounts.length === 1) {
      setFormAccountId(accounts[0].id);
      setFormOpen(true);
      return;
    }
    setPickAccountValue(accounts[0]?.id ?? null);
    setPickAccountOpen(true);
  };

  const openEdit = (token: UpstreamToken) => {
    setEditingToken(token);
    setFormAccountId(token.accountId ?? 0);
    setFormOpen(true);
  };

  const quotaText = (token: UpstreamToken): string => {
    if (token.quota === null || token.quota === undefined) {
      if (token.quotaUsed === null || token.quotaUsed === undefined) return DASH;
      return t('token.table.quotaUsedOnly', { used: formatUsdValue(token.quotaUsed, locale) });
    }
    return t('token.table.quotaValue', {
      quota: formatUsdValue(token.quota, locale),
      used: formatUsdValue(token.quotaUsed, locale),
    });
  };

  const columns: TableColumnsType<UpstreamToken> = [
    {
      title: t('common:field.name'),
      dataIndex: 'name',
      key: 'name',
      // FR-UX-013: columns whose content has a fixed size (status, amount, timestamp,
      // action group) declare a pixel width; the name and the account stay width-less
      // and share what is left, eliding with the full value on hover.
      // FR-UX-019: `scroll.x` on the table keeps that leftover above zero on narrow
      // windows — without it a fixed layout collapses these two columns to 0px.
      ellipsis: true,
      render: (_value: string, token) => (
        <Space size={4}>
          {/* FR-UX-013: the cell elides long names, so the full name stays reachable. */}
          <Tooltip title={token.name}>
            <Typography.Text strong>{token.name}</Typography.Text>
          </Tooltip>
          {token.isDefault ? <Tag>{t('token.list.default')}</Tag> : null}
        </Space>
      ),
    },
    {
      title: t('sitePage.keys.account'),
      key: 'account',
      ellipsis: true,
      render: (_value, token) => (
        <Tooltip title={token.accountName ?? undefined}>
          <Typography.Text type="secondary">{token.accountName || DASH}</Typography.Text>
        </Tooltip>
      ),
    },
    {
      // FR-UX-013: the upstream id and its status belong together, so they share a
      // column instead of pushing the actions off screen.
      title: t('token.table.upstreamStatus'),
      key: 'upstreamStatus',
      // FR-UX-013: the id is fixed-format text and the tag is a fixed string, so the
      // column takes a pixel width that fits both instead of a percentage.
      width: 90,
      render: (_, token) => (
        <Space size={4}>
          {tokenUpstreamBound(token) ? (
            <Typography.Text>#{formatNumber(token.upstreamId ?? null, locale)}</Typography.Text>
          ) : (
            <Typography.Text type="secondary">{t('token.table.unbound')}</Typography.Text>
          )}
          {token.upstreamStatus ? (
            <Tag color={token.upstreamStatus === 'active' ? 'success' : 'default'}>
              {enumLabel('upstreamStatus', token.upstreamStatus)}
            </Tag>
          ) : null}
        </Space>
      ),
    },
    {
      title: t('token.table.quota'),
      key: 'quota',
      // FR-UX-013: the header "配额 / 已用（USD）" is the widest thing in the column,
      // so the pixel width is sized to it.
      width: 162,
      render: (_, token) => quotaText(token),
    },
    {
      title: t('token.table.expiresAt'),
      key: 'expiresAt',
      // FR-UX-013: a timestamp is fixed-format text, so it gets a pixel width that
      // fits "YYYY/MM/DD HH:mm:ss".
      width: 148,
      render: (_, token) => formatDateTime(token.upstreamExpiresAt, locale, timeZone),
    },
    {
      title: t('token.table.group'),
      key: 'group',
      // FR-UX-013: a group name is free text, so the column elides it and keeps the
      // full value on hover instead of reserving a width for the longest possible name.
      width: 150,
      ellipsis: true,
      render: (_, token) => {
        if (!token.groupName && (token.groupId === null || token.groupId === undefined)) {
          return <Typography.Text type="secondary">{DASH}</Typography.Text>;
        }
        return (
          <Tooltip title={token.groupName ?? undefined}>
            <Space size={4}>
              <Typography.Text>
                {token.groupName || `#${formatNumber(token.groupId ?? null, locale)}`}
              </Typography.Text>
              {token.groupRate !== null && token.groupRate !== undefined ? (
                <Tag>{t('token.table.groupRate', { rate: formatRate(token.groupRate, locale) })}</Tag>
              ) : null}
            </Space>
          </Tooltip>
        );
      },
    },
    {
      title: t('common:field.status'),
      key: 'status',
      // FR-UX-013: the status tag plus its switch is fixed-width content, so the
      // column takes a pixel width that fits both.
      width: 116,
      render: (_, token) => {
        const state = toggleBusinessState(token.enabled);
        const pending = toggleMutation.isPending && toggleMutation.variables?.id === token.id;
        return (
          <Space size="small" align="center">
            <Tag color={businessColor(state)}>{businessLabel(state)}</Tag>
            <Switch
              checked={token.enabled}
              loading={pending}
              disabled={pending}
              onChange={() => toggleMutation.mutate(token)}
              aria-label={t('token.table.toggleAria', { name: token.name })}
            />
          </Space>
        );
      },
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      // FR-UX-013: the action group needs "模型目录 / 计费与并发" plus the overflow
      // button; a percentage width shrinks below the labels and clips them.
      width: 226,
      ellipsis: true,
      render: (_, token) => (
        <Space size={4} align="center">
          {/* FR-UX-020: Button links keep a real focus target and a stable hit area,
              unlike a bare Typography.Link inside a dense action cell. */}
          <Button type="link" size="small" onClick={() => setModelsToken(token)}>
            {t('token.actions.models')}
          </Button>
          <Button type="link" size="small" onClick={() => setBillingToken(token)}>
            {t('token.actions.billing')}
          </Button>
          <Dropdown
            trigger={['click']}
            menu={{
              items: [
                { key: 'reveal', label: t('token.actions.reveal'), onClick: () => setSecretToken(token) },
                { key: 'edit', label: t('common:action.edit'), onClick: () => openEdit(token) },
                {
                  key: 'delete',
                  label: t('common:action.delete'),
                  danger: true,
                  onClick: () => confirmDelete(token),
                },
              ],
            }}
          >
            <Button
              type="text"
              size="small"
              icon={<MoreOutlined />}
              aria-label={t('site.table.moreActions', { name: token.name })}
            />
          </Dropdown>
        </Space>
      ),
    },
  ];

  if (sitesQuery.isLoading) {
    return (
      <Card>
        <Skeleton active paragraph={{ rows: 6 }} />
      </Card>
    );
  }

  if (!site) {
    return (
      <Card>
        <Empty description={t('site.detail.notFound')}>
          <Button type="primary" onClick={() => navigate('/upstream')}>
            {t('sitePage.back')}
          </Button>
        </Empty>
      </Card>
    );
  }

  const siteState = toggleBusinessState(site.enabled);
  const accountOptions = accounts.map((account) => ({ value: account.id, label: account.name }));
  const groupAccountId = accountFilter === 'all' ? null : accountFilter;

  const keysEmpty =
    accounts.length === 0 ? (
      <Empty
        description={
          <Space direction="vertical" size={2} align="center">
            <Typography.Text strong>{t('sitePage.keys.noAccountTitle')}</Typography.Text>
            <Typography.Text type="secondary">{t('sitePage.keys.noAccountDescription')}</Typography.Text>
          </Space>
        }
      >
        <Button type="primary" onClick={() => setTab('accounts')}>
          {t('account.createAction')}
        </Button>
      </Empty>
    ) : (
      <Empty
        description={
          <Space direction="vertical" size={2} align="center">
            <Typography.Text strong>{t('token.list.empty.title')}</Typography.Text>
            <Typography.Text type="secondary">{t('token.list.empty.description')}</Typography.Text>
          </Space>
        }
      >
        <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
          {t('token.list.createAction')}
        </Button>
      </Empty>
    );

  return (
    <Flex vertical gap="middle">
      <Breadcrumb
        items={[
          { title: <a onClick={() => navigate('/upstream')}>{t('page.title')}</a> },
          { title: site.name },
        ]}
      />

      <Flex justify="space-between" align="flex-start" wrap gap="middle">
        <Space direction="vertical" size={0}>
          <Space size="small" align="center" wrap>
            <Typography.Title level={3}>{site.name}</Typography.Title>
            <Tag>{site.platform}</Tag>
            <Tag color={businessColor(siteState)}>{businessLabel(siteState)}</Tag>
          </Space>
          <Typography.Text type="secondary" copyable={{ text: site.baseUrl }}>
            {site.baseUrl}
          </Typography.Text>
        </Space>
        <Space wrap>
          <Button
            icon={<SyncOutlined />}
            loading={syncMutation.isPending}
            onClick={() => syncMutation.mutate()}
          >
            {t('page.syncAll')}
          </Button>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate} disabled={accounts.length === 0}>
            {t('token.list.createAction')}
          </Button>
        </Space>
      </Flex>

      <Row gutter={[12, 12]}>
        <Col xs={12} md={6}>
          <Card size="small">
            <Statistic title={t('sitePage.stats.accounts')} value={formatNumber(accounts.length, locale)} />
          </Card>
        </Col>
        <Col xs={12} md={6}>
          <Card size="small">
            <Statistic title={t('sitePage.stats.keys')} value={formatNumber(allTokens.length, locale)} />
          </Card>
        </Col>
        <Col xs={12} md={6}>
          <Card size="small">
            <Statistic title={t('site.table.balance')} value={formatUsd(site.balance, locale)} />
          </Card>
        </Col>
        <Col xs={12} md={6}>
          <Card size="small">
            <Statistic title={t('site.table.todayCost')} value={formatUsd(site.todayCost, locale)} />
          </Card>
        </Col>
      </Row>

      <Card>
        <Tabs
          activeKey={tab}
          onChange={(key) => setTab(key as 'keys' | 'accounts' | 'sync')}
          items={[
            {
              key: 'keys',
              label: t('sitePage.tabs.keys'),
              children: (
                <Flex vertical gap="middle">
                  <Alert type="info" showIcon message={t('token.list.credentialNote')} />
                  {tokensError ? (
                    <ErrorAlert error={tokensError} onRetry={() => tokenQueries.forEach((query) => query.refetch())} />
                  ) : null}
                  <Flex justify="space-between" align="center" wrap gap="small">
                    <Select
                      value={accountFilter}
                      onChange={(value) => setAccountFilter(value)}
                      aria-label={t('sitePage.filter.account')}
                      options={[{ value: 'all', label: t('sitePage.filter.allAccounts') }, ...accountOptions]}
                    />
                    <Space wrap>
                      {site.platform === 'sub2api' ? (
                        <Tooltip
                          title={groupAccountId === null ? t('sitePage.keys.groupNeedsAccount') : undefined}
                        >
                          <Button
                            icon={<AppstoreAddOutlined />}
                            disabled={groupAccountId === null}
                            onClick={() => setGroupCreatorOpen(true)}
                          >
                            {t('token.list.createByGroup')}
                          </Button>
                        </Tooltip>
                      ) : null}
                    </Space>
                  </Flex>
                  <Table<UpstreamToken>
                    rowKey="id"
                    size="middle"
                    // FR-UX-019: scroll.x is the floor under the fixed layout — the
                    // declared widths sum to 892px, and below that the width-less name
                    // and account columns collapse to 0px instead of the table scrolling.
                    // It stays just under the 1110px the card has at 1440, so a wide
                    // window keeps the full table without a scrollbar.
                    tableLayout="fixed"
                    scroll={{ x: 1090 }}
                    columns={columns}
                    dataSource={visibleTokens}
                    loading={tokensLoading}
                    pagination={false}
                    locale={{ emptyText: tokensLoading ? t('common:state.loading') : keysEmpty }}
                  />
                </Flex>
              ),
            },
            {
              key: 'accounts',
              label: t('sitePage.tabs.accounts'),
              children: <AccountsTab site={site} active={tab === 'accounts'} showTokensAction={false} />,
            },
            {
              key: 'sync',
              label: t('sitePage.tabs.sync'),
              children: <SyncTab site={site} active={tab === 'sync'} />,
            },
          ]}
        />
      </Card>

      <TokenFormModal
        open={formOpen}
        accountId={formAccountId}
        platform={site.platform}
        token={editingToken}
        onClose={() => {
          setFormOpen(false);
          setEditingToken(null);
        }}
      />
      <TokenModelsDrawer token={modelsToken} onClose={() => setModelsToken(null)} />
      <TokenBillingDrawer token={billingToken} onClose={() => setBillingToken(null)} />
      <TokenSecretModal token={secretToken} onClose={() => setSecretToken(null)} />
      <KeyGroupCreatorModal
        open={groupCreatorOpen}
        accountId={groupAccountId ?? 0}
        accountName={accounts.find((account) => account.id === groupAccountId)?.name ?? ''}
        onClose={() => {
          setGroupCreatorOpen(false);
          invalidateUpstreamSurface(queryClient, groupAccountId ?? undefined);
        }}
      />
      <Modal
        open={pickAccountOpen}
        title={t('sitePage.keys.pickAccountTitle')}
        onCancel={() => setPickAccountOpen(false)}
        onOk={() => {
          if (pickAccountValue === null) return;
          setFormAccountId(pickAccountValue);
          setPickAccountOpen(false);
          setFormOpen(true);
        }}
        okText={t('common:action.confirm')}
        cancelText={t('common:action.cancel')}
        destroyOnHidden
      >
        <Space direction="vertical" size="small">
          <Typography.Text type="secondary">{t('sitePage.keys.pickAccountHint')}</Typography.Text>
          <Select
            value={pickAccountValue}
            onChange={(value) => setPickAccountValue(value)}
            options={accountOptions}
            aria-label={t('sitePage.filter.account')}
          />
        </Space>
      </Modal>
    </Flex>
  );
}
