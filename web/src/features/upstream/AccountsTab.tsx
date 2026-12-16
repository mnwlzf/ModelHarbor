import { useState } from 'react';
import { Alert, App, Button, Empty, Flex, Space, Switch, Table, Tag, Typography } from 'antd';
import type { TableColumnsType } from 'antd';
import { PlusOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, Site } from '@/api/types';
import { formatDateTime, formatNumber } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { AccountFormModal } from './AccountFormModal';
import { AccountManagementDrawer } from './AccountManagementDrawer';
import { TokensDrawer } from './TokensDrawer';
import {
  ErrorAlert,
  errorToastText,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

interface AccountsTabProps {
  site: Site;
  active: boolean;
  // The site page already lists every key, so it hides the per-account key drawer.
  showTokensAction?: boolean;
}

// FR-UI-012 / FR-UP-009~011: accounts load on demand and key management lives
// one level deeper, per account; "Sync & settings" hosts the management loop.
export function AccountsTab({ site, active, showTokensAction = true }: AccountsTabProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const [formOpen, setFormOpen] = useState(false);
  const [editingAccount, setEditingAccount] = useState<Account | null>(null);
  const [tokensAccount, setTokensAccount] = useState<Account | null>(null);
  const [managementAccount, setManagementAccount] = useState<Account | null>(null);

  const accountsQuery = useQuery({
    queryKey: upstreamQueryKeys.siteAccounts(site.id),
    queryFn: () => api.listAccounts(site.id),
    enabled: active,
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
      render: (_value: string, account) => <Typography.Text strong>{account.name}</Typography.Text>,
    },
    {
      title: t('account.table.credential'),
      key: 'credential',
      render: (_, account) =>
        account.hasManagementCredential ? (
          <Tag color="success">{t('account.credentialConfigured')}</Tag>
        ) : (
          <Tag>{t('account.credentialMissing')}</Tag>
        ),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      render: (_, account) => {
        const state = toggleBusinessState(account.enabled);
        const pending = toggleMutation.isPending && toggleMutation.variables?.id === account.id;
        return (
          <Space size="small">
            <Tag color={businessColor(state)}>{businessLabel(state)}</Tag>
            <Switch
              checked={account.enabled}
              loading={pending}
              disabled={pending}
              onChange={() => toggleMutation.mutate(account)}
              aria-label={t('account.table.toggleAria', { name: account.name })}
            />
          </Space>
        );
      },
    },
    {
      title: t('account.table.epoch'),
      key: 'epoch',
      render: (_, account) =>
        account.managementEpoch ? `#${formatNumber(account.managementEpoch, locale)}` : '—',
    },
    {
      title: t('common:field.createdAt'),
      dataIndex: 'createdAt',
      key: 'createdAt',
      render: (value: string) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      render: (_, account) => (
        <Space wrap size="small">
          {showTokensAction ? (
            <Button type="link" size="small" onClick={() => setTokensAccount(account)}>
              {t('account.tokensAction')}
            </Button>
          ) : null}
          <Button type="link" size="small" onClick={() => setManagementAccount(account)}>
            {t('account.managementAction')}
          </Button>
          <Button type="link" size="small" onClick={() => openEdit(account)}>
            {t('common:action.edit')}
          </Button>
          <Button type="link" size="small" danger onClick={() => confirmDelete(account)}>
            {t('common:action.delete')}
          </Button>
        </Space>
      ),
    },
  ];

  const accounts = accountsQuery.data?.accounts ?? [];
  // Keep the open drawer bound to the freshest list row so epoch/credential tags update
  // after sync or credential rotation without reopening the drawer.
  const liveManagementAccount = managementAccount
    ? accounts.find((item) => item.id === managementAccount.id) ?? managementAccount
    : null;

  const emptyText = (
    <Empty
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

  // FR-FE-006: the tab body must fill the card width, so it uses the Flex layout
  // primitive; an inline-flex Space would shrink-wrap the alert and the table.
  return (
    <Flex vertical gap="middle">
      <Alert type="info" showIcon message={t('account.managementNote')} />
      {accountsQuery.isError ? (
        <ErrorAlert error={accountsQuery.error} onRetry={() => accountsQuery.refetch()} />
      ) : null}
      <Space wrap>
        <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
          {t('account.createAction')}
        </Button>
      </Space>
      {accountsQuery.isError && !accountsQuery.data ? null : (
        <Table<Account>
          rowKey="id"
          size="small"
          columns={columns}
          dataSource={accountsQuery.data?.accounts ?? []}
          loading={accountsQuery.isFetching}
          pagination={false}
          scroll={{ x: 1040 }}
          locale={{ emptyText: accountsQuery.isLoading ? t('common:state.loading') : emptyText }}
        />
      )}
      <AccountFormModal
        open={formOpen}
        site={site}
        account={editingAccount}
        onClose={closeForm}
      />
      <TokensDrawer
        account={tokensAccount}
        site={site}
        onClose={() => {
          setTokensAccount(null);
        }}
      />
      <AccountManagementDrawer
        account={liveManagementAccount}
        site={site}
        onClose={() => {
          setManagementAccount(null);
        }}
      />
    </Flex>
  );
}
