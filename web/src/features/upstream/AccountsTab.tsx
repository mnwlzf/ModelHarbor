import { useEffect, useRef, useState } from 'react';
import { Alert, App, Button, ConfigProvider, Empty, Space, Table, Tooltip, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, Site } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatUsd } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { useTheme } from '@/app/theme';
import { AccountFormModal } from './AccountFormModal';
import { AccountManagementDrawer } from './AccountManagementDrawer';
import {
  ErrorAlert,
  errorToastText,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

interface AccountsTabProps {
  site: Site;
  active: boolean;
  // FR-UX-019: the site page renders this tab as a full-height data panel whose table
  // body is the only scroll container; inside a drawer the tab keeps its natural height.
  flush?: boolean;
  // FR-UI-012: the site page owns the "add account" button in its heading, so the tab
  // takes the open state from the page when it is given one.
  createOpen?: boolean;
  onCreateOpenChange?: (open: boolean) => void;
  // FR-UI-012: "view keys" switches the site page to the key tab filtered by account.
  onViewKeys?: (accountId: number) => void;
}

// FR-UI-012 / FR-UP-009~011: accounts load on demand; "Sync & settings" hosts the
// management loop and the key list lives on the site page's key tab.
export function AccountsTab({
  site,
  active,
  flush = false,
  createOpen,
  onCreateOpenChange,
  onViewKeys,
}: AccountsTabProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { tokens } = useTheme();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const [internalFormOpen, setInternalFormOpen] = useState(false);
  const [editingAccount, setEditingAccount] = useState<Account | null>(null);
  const [managementAccount, setManagementAccount] = useState<Account | null>(null);

  const formOpen = createOpen ?? internalFormOpen;
  const setFormOpen = (open: boolean) => {
    onCreateOpenChange?.(open);
    if (createOpen === undefined) setInternalFormOpen(open);
  };

  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const [tableBodyHeight, setTableBodyHeight] = useState(0);
  useEffect(() => {
    if (!flush) return;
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
  }, [flush]);

  const accountsQuery = useQuery({
    queryKey: upstreamQueryKeys.siteAccounts(site.id),
    queryFn: () => api.listAccounts(site.id),
    enabled: active,
  });
  const accounts = accountsQuery.data?.accounts ?? [];

  // The account list carries no key count, so it is read from the same per-account
  // token queries the key tab uses; an unknown count stays a dash, never 0.
  const tokenQueries = useQueries({
    queries: accounts.map((account) => ({
      queryKey: upstreamQueryKeys.accountTokens(account.id),
      queryFn: () => api.listTokens(account.id),
      enabled: active,
    })),
  });

  const toggleMutation = useMutation({
    mutationFn: (account: Account) =>
      api.updateAccount(account.id, { name: account.name, enabled: !account.enabled }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.siteAccounts(site.id) });
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (accountId: number) => api.deleteAccount(accountId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.siteAccounts(site.id) });
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
      queryClient.invalidateQueries({ queryKey: ['account-tokens'] });
      queryClient.invalidateQueries({ queryKey: ['token-models'] });
      queryClient.invalidateQueries({ queryKey: ['token-gateway'] });
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.syncJobs });
      message.success(t('common:message.deleted'));
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const openCreate = () => {
    setEditingAccount(null);
    setFormOpen(true);
  };

  const openEdit = (account: Account) => {
    setEditingAccount(account);
    setFormOpen(true);
  };

  const closeForm = () => {
    setFormOpen(false);
    setEditingAccount(null);
  };

  const confirmDelete = (account: Account) => {
    modal.confirm({
      title: t('account.delete.title'),
      content: t('account.delete.content', { name: account.name }),
      okText: t('common:action.delete'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: async () => {
        try {
          await deleteMutation.mutateAsync(account.id);
        } catch {
          // Reported through the mutation's onError toast, not as raw text.
        }
      },
    });
  };

  const columns: TableColumnsType<Account> = [
    {
      title: t('common:field.name'),
      dataIndex: 'name',
      key: 'name',
      ellipsis: true,
      render: (_value: string, account) => (
        <Tooltip title={account.name}>
          <span className="mh-dp-wrap">{account.name}</span>
        </Tooltip>
      ),
    },
    {
      title: t('account.table.credential'),
      key: 'credential',
      width: 140,
      render: (_, account) => (
        <span className="mh-dp-status">
          <i className={`mh-dp-dot is-${account.hasManagementCredential ? 'success' : 'default'}`} />
          {account.hasManagementCredential
            ? t('account.credentialConfigured')
            : t('account.credentialMissing')}
        </span>
      ),
    },
    {
      // AGENTS §3.1: an absent amount is unknown and shows a dash; a real 0 shows 0.
      title: t('account.table.balanceCost'),
      key: 'balanceCost',
      width: 200,
      align: 'right',
      render: (_, account) => (
        <div>
          <div className="mh-dp-numeric">
            <span>{formatUsd(account.balance ?? null, locale)}</span>
            <span className="mh-dp-secondary">
              {formatUsd(account.todayCost ?? null, locale)}
            </span>
          </div>
          <div className="mh-dp-secondary">
            {account.costSyncedAt
              ? t('account.table.costSyncedAt', {
                  time: formatDateTime(account.costSyncedAt, locale, timeZone),
                })
              : t('account.table.costUnknown')}
          </div>
        </div>
      ),
    },
    {
      title: t('account.table.keyCount'),
      key: 'keyCount',
      width: 96,
      align: 'right',
      render: (_, account) => {
        const index = accounts.findIndex((item) => item.id === account.id);
        const query = index >= 0 ? tokenQueries[index] : undefined;
        const count = query?.data?.tokens.length;
        return <span className="mh-dp-numeric">{formatNumber(count ?? null, locale)}</span>;
      },
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 116,
      render: (_, account) => {
        const state = toggleBusinessState(account.enabled);
        return (
          <span className="mh-dp-status">
            <i className={`mh-dp-dot is-${businessColor(state)}`} />
            {businessLabel(state)}
          </span>
        );
      },
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      width: 320,
      render: (_, account) => {
        const pending = toggleMutation.isPending && toggleMutation.variables?.id === account.id;
        return (
          <Space wrap size={4}>
            {onViewKeys ? (
              <Button type="link" size="small" onClick={() => onViewKeys(account.id)}>
                {t('account.viewKeysAction')}
              </Button>
            ) : null}
            <Button type="link" size="small" onClick={() => setManagementAccount(account)}>
              {t('account.managementAction')}
            </Button>
            <Button type="link" size="small" onClick={() => openEdit(account)}>
              {t('common:action.edit')}
            </Button>
            <Button
              type="link"
              size="small"
              danger={account.enabled}
              loading={pending}
              disabled={pending}
              aria-label={t('account.table.toggleAria', { name: account.name })}
              onClick={() => toggleMutation.mutate(account)}
            >
              {account.enabled ? t('common:action.disable') : t('common:action.enable')}
            </Button>
            <Button type="link" size="small" danger onClick={() => confirmDelete(account)}>
              {t('common:action.delete')}
            </Button>
          </Space>
        );
      },
    },
  ];

  // Keep the open drawer bound to the freshest list row so credential tags update
  // after sync or credential rotation without reopening the drawer.
  const liveManagementAccount = managementAccount
    ? accounts.find((item) => item.id === managementAccount.id) ?? managementAccount
    : null;

  const emptyText = (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Space direction="vertical" size={2} align="center">
          <Typography.Text strong>{t('account.empty.title')}</Typography.Text>
          <Typography.Text type="secondary">{t('account.empty.description')}</Typography.Text>
        </Space>
      }
    >
      <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
        {t('account.createAction')}
      </Button>
    </Empty>
  );

  const tableTheme = {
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
  };

  // FR-FE-006: the tab body fills the card width; the panel owns the remaining height.
  return (
    // FR-UX-019: the panel must stay a direct child of the data page so it can own the
    // remaining height; a wrapper would be flattened by the page's `> * { flex: none }`.
    <>
      {flush ? null : <Alert type="info" showIcon message={t('account.managementNote')} />}
      {accountsQuery.isError ? (
        <ErrorAlert error={accountsQuery.error} onRetry={() => accountsQuery.refetch()} />
      ) : null}
      <section className="mh-dp-panel">
        <div className="mh-dp-toolbar flex-none px-3 py-2">
          <div className="mh-dp-toolbar-right">
            <span className="mh-dp-count-pill">
              {t('sitePage.toolbar.count', { count: formatNumber(accounts.length, locale) })}
            </span>
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={accountsQuery.isFetching}
              disabled={accountsQuery.isFetching}
              onClick={() => void accountsQuery.refetch()}
            >
              {t('common:action.refresh')}
            </Button>
          </div>
        </div>
        <div className="mh-dp-table-scroll" ref={tableScrollRef}>
          <ConfigProvider theme={tableTheme}>
            <Table<Account>
              className="mh-dp-table"
              rowKey="id"
              size="small"
              tableLayout="fixed"
              columns={columns}
              dataSource={accounts}
              loading={accountsQuery.isFetching}
              pagination={false}
              scroll={{ x: 1000, y: flush && tableBodyHeight > 0 ? tableBodyHeight : undefined }}
              rowClassName={(account) =>
                `mh-dp-row${managementAccount?.id === account.id ? ' is-detail' : ''}`
              }
              locale={{ emptyText: accountsQuery.isLoading ? t('common:state.loading') : emptyText }}
            />
          </ConfigProvider>
        </div>
      </section>
      <AccountFormModal
        open={formOpen}
        site={site}
        account={editingAccount}
        onClose={closeForm}
      />
      <AccountManagementDrawer
        account={liveManagementAccount}
        site={site}
        onClose={() => {
          setManagementAccount(null);
        }}
      />
    </>
  );
}
