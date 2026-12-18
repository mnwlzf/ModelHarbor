import { useEffect, useMemo, useRef, useState } from 'react';
import {
  App,
  Button,
  ConfigProvider,
  Dropdown,
  Empty,
  Flex,
  Input,
  InputNumber,
  Modal,
  Select,
  Skeleton,
  Space,
  Switch,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { AppstoreAddOutlined, MoreOutlined, PlusOutlined, ReloadOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import { useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, Site, UpstreamToken } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatRate, formatUsd, formatUsdValue } from '@/lib/format';
import { businessColor, businessLabel, enumLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { useTheme } from '@/app/theme';
import { PageToolbar } from '@/app/page-toolbar';
import { useColumnSettings } from '@/components/useColumnSettings';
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
// FR-UX-019: the page follows the shared full-height data-page skeleton: filter card,
// table panel (stat bar + quick filters + scrolling table body + always-visible footer),
// and the table body is the only scroll container of the page.

const PAGE_SIZES = [10, 20, 50, 100] as const;
const TAB_KEYS = ['keys', 'accounts', 'sync'] as const;

type TabKey = (typeof TAB_KEYS)[number];
type QuickState = 'enabled' | 'disabled' | null;
type QuickBinding = 'bound' | 'unbound' | null;

function isTabKey(value: string | null): value is TabKey {
  return value !== null && (TAB_KEYS as readonly string[]).includes(value);
}

function positiveInt(raw: string | null): number | undefined {
  if (!raw) return undefined;
  const value = Number(raw);
  return Number.isInteger(value) && value > 0 ? value : undefined;
}

// FR-UX-020: a clickable row must not hijack clicks that belong to a control inside it.
function isInteractiveTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return Boolean(
    target.closest('button, a, input, textarea, .ant-switch, .ant-select, .ant-typography-copy'),
  );
}

export default function SiteKeysPage() {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { tokens } = useTheme();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const params = useParams();
  const [searchParams, setSearchParams] = useSearchParams();
  const siteId = params.siteId && /^\d+$/.test(params.siteId) ? Number(params.siteId) : null;

  const tabParam = searchParams.get('tab');
  const tab: TabKey = isTabKey(tabParam) ? tabParam : 'keys';
  const [accountFilter, setAccountFilter] = useState<number | 'all'>('all');
  const [nameDraft, setNameDraft] = useState('');
  const [nameFilter, setNameFilter] = useState('');
  const [quickState, setQuickState] = useState<QuickState>(null);
  const [quickBinding, setQuickBinding] = useState<QuickBinding>(null);
  const [jumpDraft, setJumpDraft] = useState('');
  const [formOpen, setFormOpen] = useState(false);
  const [formAccountId, setFormAccountId] = useState<number>(0);
  const [editingToken, setEditingToken] = useState<UpstreamToken | null>(null);
  const [modelsToken, setModelsToken] = useState<UpstreamToken | null>(null);
  const [billingToken, setBillingToken] = useState<UpstreamToken | null>(null);
  const [secretToken, setSecretToken] = useState<UpstreamToken | null>(null);
  const [groupCreatorOpen, setGroupCreatorOpen] = useState(false);
  const [pickAccountOpen, setPickAccountOpen] = useState(false);
  const [pickAccountValue, setPickAccountValue] = useState<number | null>(null);

  // FR-UX-019: the table body is the only scroll container; its height is measured from
  // the flex box that owns the remaining vertical space.
  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const [tableBodyHeight, setTableBodyHeight] = useState(0);
  useEffect(() => {
    const container = tableScrollRef.current;
    if (!container || typeof ResizeObserver === 'undefined') return;
    const measure = () => {
      const header = container.querySelector('thead');
      const headerHeight = header instanceof HTMLElement ? header.getBoundingClientRect().height : 0;
      const available = container.clientHeight - headerHeight - 2;
      setTableBodyHeight(available > 0 ? Math.floor(available) : 0);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(container);
    return () => observer.disconnect();
  }, [tab]);

  const page = positiveInt(searchParams.get('page')) ?? 1;
  const pageSizeValue = Number(searchParams.get('pageSize'));
  const pageSize = (PAGE_SIZES as readonly number[]).includes(pageSizeValue) ? pageSizeValue : 20;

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

  const accountTokens =
    accountFilter === 'all' ? allTokens : allTokens.filter((token) => token.accountId === accountFilter);

  const filteredTokens = useMemo(() => {
    const needle = nameFilter.trim().toLowerCase();
    return accountTokens.filter((token) => {
      if (needle && !token.name.toLowerCase().includes(needle)) return false;
      if (quickState === 'enabled' && !token.enabled) return false;
      if (quickState === 'disabled' && token.enabled) return false;
      if (quickBinding === 'bound' && !tokenUpstreamBound(token)) return false;
      if (quickBinding === 'unbound' && tokenUpstreamBound(token)) return false;
      return true;
    });
  }, [accountTokens, nameFilter, quickState, quickBinding]);

  const hasActiveFilters =
    accountFilter !== 'all' || nameFilter.trim() !== '' || quickState !== null || quickBinding !== null;

  const updateParams = (mutate: (next: URLSearchParams) => void) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        mutate(next);
        return next;
      },
      { replace: true },
    );
  };

  const setTab = (next: TabKey) => {
    updateParams((params2) => {
      if (next === 'keys') params2.delete('tab');
      else params2.set('tab', next);
    });
  };

  const setPaging = (nextPage: number, nextPageSize: number) => {
    updateParams((params2) => {
      params2.set('page', String(nextPage));
      params2.set('pageSize', String(nextPageSize));
    });
  };

  // FR-UI-004: changing a filter returns to the first page.
  useEffect(() => {
    setJumpDraft('');
  }, [page, pageSize]);

  const resetPage = () => {
    if (page > 1) {
      updateParams((params2) => {
        params2.delete('page');
      });
    }
  };

  const clearFilters = () => {
    setAccountFilter('all');
    setNameFilter('');
    setNameDraft('');
    setQuickState(null);
    setQuickBinding(null);
    resetPage();
  };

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

  const busy =
    sitesQuery.isFetching ||
    accountsQuery.isFetching ||
    tokenQueries.some((query) => query.isFetching) ||
    syncMutation.isPending;

  const refresh = async () => {
    const results = await Promise.all([
      sitesQuery.refetch(),
      accountsQuery.refetch(),
      ...tokenQueries.map((query) => query.refetch()),
    ]);
    // FR-UX-004: a failed refresh is reported by the error banners; the toast only
    // confirms success so one event never shows on two feedback levels.
    if (!results.some((result) => result.error)) {
      message.success(t('common:message.refreshSuccess'));
    }
  };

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

  const timeCell = (value: string | null | undefined) => (
    <time className="mh-dp-time" dateTime={value ?? undefined}>
      {formatDateTime(value, locale, timeZone)}
    </time>
  );

  const columns: TableColumnsType<UpstreamToken> = [
    {
      title: t('common:field.name'),
      dataIndex: 'name',
      key: 'name',
      // FR-UX-013: free-text columns stay width-less and elide, with the full value on hover.
      ellipsis: true,
      render: (_value: string, token) => (
        <Space size={4}>
          <Tooltip title={token.name}>
            <span className="mh-dp-wrap">{token.name}</span>
          </Tooltip>
          {token.isDefault ? <Tag>{t('token.list.default')}</Tag> : null}
        </Space>
      ),
    },
    {
      title: t('sitePage.keys.account'),
      key: 'account',
      ellipsis: true,
      render: (_value, token) =>
        token.accountName ? (
          <Tooltip title={token.accountName}>
            <span className="mh-dp-secondary">{token.accountName}</span>
          </Tooltip>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      // FR-UX-013: the upstream id and its status belong together, so they share a column.
      title: t('token.table.upstreamStatus'),
      key: 'upstreamStatus',
      width: 132,
      render: (_, token) =>
        tokenUpstreamBound(token) ? (
          <span>
            <Typography.Text className="mh-dp-numeric" copyable={{ text: String(token.upstreamId ?? '') }}>
              #{formatNumber(token.upstreamId ?? null, locale)}
            </Typography.Text>
            {token.upstreamStatus ? (
              <span className="mh-dp-status">
                <i className={`mh-dp-dot is-${token.upstreamStatus === 'active' ? 'success' : 'default'}`} />
                {enumLabel('upstreamStatus', token.upstreamStatus)}
              </span>
            ) : null}
          </span>
        ) : (
          <span className="mh-dp-secondary">{t('token.table.unbound')}</span>
        ),
    },
    {
      title: t('token.table.quota'),
      key: 'quota',
      width: 150,
      align: 'right',
      render: (_, token) => <span className="mh-dp-numeric">{quotaText(token)}</span>,
    },
    {
      title: t('token.table.expiresAt'),
      key: 'expiresAt',
      width: 148,
      render: (_, token) => timeCell(token.upstreamExpiresAt),
    },
    {
      // FR-UX-013: the picker only appears above eight columns, and the creation time
      // is the one piece of key metadata the page did not show yet.
      title: t('common:field.createdAt'),
      key: 'createdAt',
      width: 148,
      render: (_, token) => timeCell(token.createdAt),
    },
    {
      title: t('token.table.group'),
      key: 'group',
      width: 140,
      ellipsis: true,
      render: (_, token) => {
        if (!token.groupName && (token.groupId === null || token.groupId === undefined)) {
          return <span className="mh-dp-secondary">{DASH}</span>;
        }
        return (
          <Tooltip title={token.groupName ?? undefined}>
            <span className="mh-dp-wrap">
              {token.groupName || `#${formatNumber(token.groupId ?? null, locale)}`}
              {token.groupRate !== null && token.groupRate !== undefined ? (
                <span className="mh-dp-secondary">
                  {t('token.table.groupRate', { rate: formatRate(token.groupRate, locale) })}
                </span>
              ) : null}
            </span>
          </Tooltip>
        );
      },
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 116,
      render: (_, token) => {
        const state = toggleBusinessState(token.enabled);
        const pending = toggleMutation.isPending && toggleMutation.variables?.id === token.id;
        return (
          <Space size="small" align="center">
            <span className="mh-dp-status">
              <i className={`mh-dp-dot is-${businessColor(state)}`} />
              {businessLabel(state)}
            </span>
            <Switch
              size="small"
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
      width: 190,
      render: (_, token) => (
        <Space size={4} align="center">
          {/* FR-UX-020: Button links keep a real focus target and a stable hit area. */}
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

  const tokenColumns = useColumnSettings<UpstreamToken>('upstream-site-keys', columns);

  const tableTheme = useMemo(
    () => ({
      components: {
        Table: {
          headerBg: tokens.bgSunken,
          headerColor: tokens.textTertiary,
          borderColor: tokens.borderSubtle,
          rowHoverBg: tokens.bgSunken,
          cellPaddingBlockSM: 5,
          cellPaddingInlineSM: 6,
          cellFontSizeSM: 11,
          headerSplitColor: tokens.borderSubtle,
          headerBorderRadius: 0,
        },
      },
    }),
    [tokens],
  );

  if (sitesQuery.isLoading) {
    return (
      <Flex vertical gap="middle" className="mh-dp-page">
        <div className="mh-dp-card">
          <Skeleton active paragraph={{ rows: 6 }} />
        </div>
      </Flex>
    );
  }

  if (!site) {
    return (
      <Flex vertical gap="middle" className="mh-dp-page">
        <div className="mh-dp-card">
          <Empty description={t('site.detail.notFound')}>
            <Button type="primary" onClick={() => navigate('/upstream')}>
              {t('sitePage.back')}
            </Button>
          </Empty>
        </div>
      </Flex>
    );
  }

  const siteState = toggleBusinessState(site.enabled);
  const accountOptions = accounts.map((account) => ({ value: account.id, label: account.name }));
  const groupAccountId = accountFilter === 'all' ? null : accountFilter;

  const total = filteredTokens.length;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;
  const pagedTokens = filteredTokens.slice((safePage - 1) * pageSize, safePage * pageSize);

  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    setPaging(Math.min(Math.max(1, parsed), pageCount), pageSize);
  };
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };

  const boundCount = accountTokens.filter((token) => tokenUpstreamBound(token)).length;
  const enabledCount = accountTokens.filter((token) => token.enabled).length;

  const keysEmpty =
    accounts.length === 0 ? (
      <Empty
        image={Empty.PRESENTED_IMAGE_SIMPLE}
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
        image={Empty.PRESENTED_IMAGE_SIMPLE}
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

  const filterTags: Array<{ key: string; label: string; onClose: () => void }> = [];
  if (accountFilter !== 'all') {
    filterTags.push({
      key: 'account',
      label: `${t('sitePage.filter.account')}: ${
        accounts.find((account) => account.id === accountFilter)?.name ?? DASH
      }`,
      onClose: () => {
        setAccountFilter('all');
        resetPage();
      },
    });
  }
  if (nameFilter.trim() !== '') {
    filterTags.push({
      key: 'name',
      label: `${t('common:field.name')}: ${nameFilter.trim()}`,
      onClose: () => {
        setNameFilter('');
        setNameDraft('');
        resetPage();
      },
    });
  }
  if (quickState) {
    filterTags.push({
      key: 'state',
      label: `${t('common:field.status')}: ${
        quickState === 'enabled' ? t('sitePage.quick.enabled') : t('sitePage.quick.disabled')
      }`,
      onClose: () => {
        setQuickState(null);
        resetPage();
      },
    });
  }
  if (quickBinding) {
    filterTags.push({
      key: 'binding',
      label: `${t('sitePage.quick.binding')}: ${
        quickBinding === 'bound' ? t('sitePage.quick.bound') : t('sitePage.quick.unbound')
      }`,
      onClose: () => {
        setQuickBinding(null);
        resetPage();
      },
    });
  }

  const statItems = [
    { key: 'accounts', label: t('sitePage.stats.accounts'), value: formatNumber(accounts.length, locale) },
    { key: 'keys', label: t('sitePage.stats.keys'), value: formatNumber(allTokens.length, locale) },
    { key: 'bound', label: t('sitePage.quick.bound'), value: formatNumber(boundCount, locale) },
    { key: 'balance', label: t('site.table.balance'), value: formatUsd(site.balance ?? null, locale) },
    { key: 'todayCost', label: t('site.table.todayCost'), value: formatUsd(site.todayCost ?? null, locale) },
  ];

  const quickGroups = [
    {
      key: 'state',
      label: t('common:field.status'),
      items: [
        {
          key: 'enabled',
          label: t('sitePage.quick.enabled'),
          count: enabledCount,
          active: quickState === 'enabled',
          onClick: () => {
            setQuickState(quickState === 'enabled' ? null : 'enabled');
            resetPage();
          },
        },
        {
          key: 'disabled',
          label: t('sitePage.quick.disabled'),
          count: accountTokens.length - enabledCount,
          active: quickState === 'disabled',
          onClick: () => {
            setQuickState(quickState === 'disabled' ? null : 'disabled');
            resetPage();
          },
        },
      ],
    },
    {
      key: 'binding',
      label: t('sitePage.quick.binding'),
      items: [
        {
          key: 'bound',
          label: t('sitePage.quick.bound'),
          count: boundCount,
          active: quickBinding === 'bound',
          onClick: () => {
            setQuickBinding(quickBinding === 'bound' ? null : 'bound');
            resetPage();
          },
        },
        {
          key: 'unbound',
          label: t('sitePage.quick.unbound'),
          count: accountTokens.length - boundCount,
          active: quickBinding === 'unbound',
          onClick: () => {
            setQuickBinding(quickBinding === 'unbound' ? null : 'unbound');
            resetPage();
          },
        },
      ],
    },
  ];

  return (
    <Flex vertical gap="middle" className="mh-dp-page" aria-label={t('page.title')}>
      {/* FR-UX-001: the shell breadcrumb already names the page, so the content area starts
          with the filters; the site state tag sits in the shell utility bar. */}
      <PageToolbar>
        <Tag>{site.platform}</Tag>
        <Tag color={businessColor(siteState)}>{businessLabel(siteState)}</Tag>
      </PageToolbar>

      <section className="mh-dp-filters">
        <Tabs
          size="small"
          activeKey={tab}
          onChange={(key) => setTab(key as TabKey)}
          items={[
            { key: 'keys', label: t('sitePage.tabs.keys') },
            { key: 'accounts', label: t('sitePage.tabs.accounts') },
            { key: 'sync', label: t('sitePage.tabs.sync') },
          ]}
        />
        {tab === 'keys' ? (
          <>
            <div className="mh-dp-toolbar">
              <Select<number | 'all'>
                size="small"
                className="w-44"
                value={accountFilter}
                onChange={(value) => {
                  setAccountFilter(value);
                  resetPage();
                }}
                aria-label={t('sitePage.filter.account')}
                options={[{ value: 'all', label: t('sitePage.filter.allAccounts') }, ...accountOptions]}
              />
              <Input.Search
                allowClear
                size="small"
                className="w-56"
                value={nameDraft}
                placeholder={t('sitePage.filter.namePlaceholder')}
                aria-label={t('common:field.name')}
                enterButton={t('common:action.search')}
                onChange={(event) => {
                  setNameDraft(event.target.value);
                  if (event.target.value === '') {
                    setNameFilter('');
                    resetPage();
                  }
                }}
                onSearch={(value) => {
                  setNameFilter(value.trim());
                  resetPage();
                }}
              />
              <Button size="small" icon={<SyncOutlined />} loading={syncMutation.isPending} onClick={() => syncMutation.mutate()}>
                {t('page.syncAll')}
              </Button>
              <Button
                size="small"
                type="primary"
                icon={<PlusOutlined />}
                onClick={openCreate}
                disabled={accounts.length === 0}
              >
                {t('token.list.createAction')}
              </Button>
              {site.platform === 'sub2api' ? (
                <Tooltip title={groupAccountId === null ? t('sitePage.keys.groupNeedsAccount') : undefined}>
                  <Button
                    size="small"
                    icon={<AppstoreAddOutlined />}
                    disabled={groupAccountId === null}
                    onClick={() => setGroupCreatorOpen(true)}
                  >
                    {t('token.list.createByGroup')}
                  </Button>
                </Tooltip>
              ) : null}
              <div className="mh-dp-toolbar-right">
                <span className="mh-dp-count-pill">
                  {t('sitePage.toolbar.count', { count: formatNumber(total, locale) })}
                </span>
                {tokenColumns.control}
                <Button
                  size="small"
                  icon={<ReloadOutlined />}
                  loading={busy}
                  disabled={busy}
                  onClick={() => void refresh()}
                >
                  {t('common:action.refresh')}
                </Button>
              </div>
            </div>

            {filterTags.length > 0 ? (
              <div className="mh-dp-chips">
                <div className="mh-dp-filter-tags">
                  {filterTags.map((tag) => (
                    <Tag key={tag.key} closable className="mh-dp-filter-tag" onClose={tag.onClose}>
                      {tag.label}
                    </Tag>
                  ))}
                </div>
                <Button
                  type="link"
                  size="small"
                  disabled={!hasActiveFilters || busy}
                  onClick={clearFilters}
                >
                  {t('common:action.clearFilters')}
                </Button>
              </div>
            ) : null}

            {(tokensError || accountsQuery.isError) ? (
              <Flex vertical gap="small" className="mh-dp-toolbar-errors">
                {accountsQuery.isError ? (
                  <ErrorAlert error={accountsQuery.error} onRetry={() => void accountsQuery.refetch()} />
                ) : null}
                {tokensError ? (
                  <ErrorAlert
                    error={tokensError}
                    onRetry={() => tokenQueries.forEach((query) => void query.refetch())}
                  />
                ) : null}
              </Flex>
            ) : null}
          </>
        ) : null}
      </section>

      {tab === 'keys' ? (
        <section className="mh-dp-panel">
          <div className={`mh-dp-statbar${tokensLoading && allTokens.length === 0 ? ' is-loading' : ''}`}>
            {statItems.map((stat) => (
              <span key={stat.key} className="mh-dp-stat">
                <span>{stat.label}</span>
                <b className="mh-dp-stat-value">{stat.value}</b>
              </span>
            ))}
            <span className="mh-dp-statbar-meta">
              <Typography.Text type="secondary" copyable={{ text: site.baseUrl }}>
                {site.baseUrl}
              </Typography.Text>
            </span>
          </div>

          <div className="mh-dp-quickfilters">
            {quickGroups.map((group) => (
              <div key={group.key} className="mh-dp-quickgroup">
                <span className="mh-dp-quicklabel">{group.label}</span>
                {group.items.map((item) => (
                  <button
                    key={item.key}
                    type="button"
                    className={`mh-dp-chip${item.active ? ' is-active' : ''}`}
                    aria-pressed={item.active}
                    disabled={busy}
                    onClick={item.onClick}
                  >
                    <span>{item.label}</span>
                    <span className="mh-dp-chip-count">{formatNumber(item.count, locale)}</span>
                  </button>
                ))}
              </div>
            ))}
          </div>

          <div className="mh-dp-table-scroll" ref={tableScrollRef}>
            <ConfigProvider theme={tableTheme}>
              <Table<UpstreamToken>
                className="mh-dp-table"
                rowKey="id"
                size="small"
                tableLayout="fixed"
                loading={tokensLoading}
                columns={tokenColumns.columns}
                dataSource={pagedTokens}
                scroll={{ x: 1240, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
                rowClassName={(token) =>
                  `mh-dp-row${
                    modelsToken?.id === token.id || billingToken?.id === token.id ? ' is-detail' : ''
                  }`
                }
                locale={{
                  emptyText: tokensLoading
                    ? t('common:state.loading')
                    : hasActiveFilters
                      ? t('common:state.noMatchTitle')
                      : keysEmpty,
                }}
                onRow={(token) => ({
                  tabIndex: 0,
                  role: 'button',
                  'aria-label': t('sitePage.row.label', { name: token.name }),
                  onClick: (event) => {
                    // FR-UX-020: the row shortcut never hijacks a control inside the row.
                    if (isInteractiveTarget(event.target)) return;
                    setModelsToken(token);
                  },
                  onKeyDown: (event) => {
                    if (event.target !== event.currentTarget) return;
                    if (event.key === 'Enter' || event.key === ' ') {
                      event.preventDefault();
                      setModelsToken(token);
                    }
                  },
                })}
                pagination={false}
              />
            </ConfigProvider>
          </div>

          <div className="mh-dp-table-footer">
            <span className="mh-dp-table-footer-summary">
              {total > 0
                ? t('sitePage.footer.summary', {
                    total: formatNumber(total, locale),
                    start: formatNumber(rangeStart, locale),
                    end: formatNumber(rangeEnd, locale),
                  })
                : t('sitePage.footer.empty', { total: formatNumber(0, locale) })}
            </span>
            <div className="mh-dp-table-footer-controls">
              <span className="mh-dp-page-size">
                <span>{t('sitePage.footer.pageSizePrefix')}</span>
                <Select<number>
                  size="small"
                  className="mh-dp-page-size-select"
                  value={pageSize}
                  aria-label={t('sitePage.footer.pageSizeAria')}
                  options={PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
                  onChange={(nextSize) => setPaging(1, nextSize)}
                />
                <span>{t('sitePage.footer.pageSizeSuffix')}</span>
              </span>
              <span className="mh-dp-page-jump-wrap">
                <span>{t('sitePage.footer.jumpPrefix')}</span>
                <InputNumber
                  size="small"
                  controls={false}
                  className="mh-dp-page-jump"
                  min={1}
                  max={pageCount}
                  value={jumpDraft === '' ? null : Number(jumpDraft)}
                  aria-label={t('sitePage.footer.jumpAria')}
                  onChange={(value) =>
                    setJumpDraft(value === null || value === undefined ? '' : String(value))
                  }
                  onPressEnter={submitJump}
                />
                <span>{t('sitePage.footer.jumpSuffix')}</span>
              </span>
              <Button
                size="small"
                disabled={safePage <= 1 || busy || total === 0}
                onClick={() => goToPage(safePage - 1)}
              >
                {t('sitePage.footer.prev')}
              </Button>
              <Button
                size="small"
                disabled={safePage >= pageCount || busy || total === 0}
                onClick={() => goToPage(safePage + 1)}
              >
                {t('sitePage.footer.next')}
              </Button>
              <span className="mh-dp-page-indicator">
                {t('sitePage.footer.pageIndicator', {
                  page: formatNumber(safePage, locale),
                  pages: formatNumber(pageCount, locale),
                })}
              </span>
            </div>
          </div>
        </section>
      ) : null}

      {tab === 'accounts' ? (
        <AccountsTab site={site} active flush showTokensAction={false} />
      ) : null}
      {tab === 'sync' ? <SyncTab site={site} active flush /> : null}

      <details className="mh-dp-notes">
        <summary>{t('sitePage.notes.title')}</summary>
        <ul>
          <li>{t('token.list.credentialNote')}</li>
          <li>{t('sitePage.notes.click')}</li>
          <li>{t('sitePage.notes.unknown')}</li>
          <li>{t('sitePage.notes.pagination')}</li>
        </ul>
      </details>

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
