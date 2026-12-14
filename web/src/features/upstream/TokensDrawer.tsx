import { useState } from 'react';
import {
  Alert,
  App,
  Button,
  Drawer,
  Empty,
  Input,
  Modal,
  Skeleton,
  Space,
  Switch,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { CopyOutlined, PlusOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, UpstreamToken } from '@/api/types';
import { DASH, formatDateTime } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { TokenBillingDrawer } from './TokenBillingDrawer';
import { TokenFormModal } from './TokenFormModal';
import { TokenModelsDrawer } from './TokenModelsDrawer';
import {
  ErrorAlert,
  errorToastText,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

interface TokensDrawerProps {
  account: Account | null;
  onClose: () => void;
}

// FR-UP-026/027: tokens never expose credentials in the list. The secret is
// fetched explicitly and shown once in a modal that resets on close.
export function TokensDrawer({ account, onClose }: TokensDrawerProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const accountId = account?.id ?? 0;
  const [formOpen, setFormOpen] = useState(false);
  const [editingToken, setEditingToken] = useState<UpstreamToken | null>(null);
  const [modelsToken, setModelsToken] = useState<UpstreamToken | null>(null);
  const [billingToken, setBillingToken] = useState<UpstreamToken | null>(null);
  const [secretToken, setSecretToken] = useState<UpstreamToken | null>(null);

  const tokensQuery = useQuery({
    queryKey: upstreamQueryKeys.accountTokens(accountId),
    queryFn: () => api.listTokens(accountId),
    enabled: accountId > 0,
  });

  const toggleMutation = useMutation({
    mutationFn: (token: UpstreamToken) =>
      api.updateToken(token.id, { name: token.name, enabled: !token.enabled }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.accountTokens(accountId) });
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (tokenId: number) => api.deleteToken(tokenId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.accountTokens(accountId) });
      queryClient.invalidateQueries({ queryKey: ['token-models'] });
      queryClient.invalidateQueries({ queryKey: ['token-gateway'] });
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.syncJobs });
      message.success(t('common:message.deleted'));
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const secretMutation = useMutation({
    mutationFn: (tokenId: number) => api.tokenSecret(tokenId),
  });

  const revealSecret = (token: UpstreamToken) => {
    secretMutation.mutate(token.id, {
      onSuccess: () => setSecretToken(token),
      onError: (error) => message.error(errorToastText(error)),
    });
  };

  const closeSecret = () => {
    setSecretToken(null);
    secretMutation.reset();
  };

  const copySecret = async () => {
    const secret = secretMutation.data?.secret;
    if (!secret) return;
    try {
      await navigator.clipboard.writeText(secret);
      message.success(t('common:message.copied'));
    } catch {
      message.error(t('token.secret.copyFailed'));
    }
  };

  const openCreate = () => {
    setEditingToken(null);
    setFormOpen(true);
  };

  const openEdit = (token: UpstreamToken) => {
    setEditingToken(token);
    setFormOpen(true);
  };

  const closeForm = () => {
    setFormOpen(false);
    setEditingToken(null);
  };

  const confirmDelete = (token: UpstreamToken) => {
    modal.confirm({
      title: t('token.delete.title'),
      content: t('token.delete.content', { name: token.name }),
      okText: t('common:action.delete'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: async () => {
        try {
          await deleteMutation.mutateAsync(token.id);
        } catch {
          // Reported through the mutation's onError toast.
        }
      },
    });
  };

  const handleClose = () => {
    setFormOpen(false);
    setEditingToken(null);
    setModelsToken(null);
    setBillingToken(null);
    setSecretToken(null);
    secretMutation.reset();
    onClose();
  };

  const columns: TableColumnsType<UpstreamToken> = [
    {
      title: t('common:field.name'),
      dataIndex: 'name',
      key: 'name',
      render: (_value: string, token) => <Typography.Text strong>{token.name}</Typography.Text>,
    },
    {
      title: t('common:field.status'),
      key: 'status',
      render: (_, token) => {
        const state = toggleBusinessState(token.enabled);
        const pending = toggleMutation.isPending && toggleMutation.variables?.id === token.id;
        return (
          <Space size="small">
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
      title: t('token.list.default'),
      key: 'isDefault',
      render: (_, token) =>
        token.isDefault ? <Tag>{t('token.list.default')}</Tag> : <Typography.Text type="secondary">{DASH}</Typography.Text>,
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
      render: (_, token) => (
        <Space wrap size="small">
          <Button type="link" size="small" onClick={() => setModelsToken(token)}>
            {t('token.actions.models')}
          </Button>
          <Button type="link" size="small" onClick={() => setBillingToken(token)}>
            {t('token.actions.billing')}
          </Button>
          <Button
            type="link"
            size="small"
            loading={secretMutation.isPending && secretMutation.variables === token.id}
            disabled={secretMutation.isPending}
            onClick={() => revealSecret(token)}
          >
            {t('token.actions.reveal')}
          </Button>
          <Button type="link" size="small" onClick={() => openEdit(token)}>
            {t('common:action.edit')}
          </Button>
          <Button type="link" size="small" danger onClick={() => confirmDelete(token)}>
            {t('common:action.delete')}
          </Button>
        </Space>
      ),
    },
  ];

  const emptyText = (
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
    <Drawer
      open={account !== null}
      width={1040}
      title={t('token.list.title', { name: account?.name ?? '' })}
      onClose={handleClose}
    >
      <Space direction="vertical" size="middle">
        <Alert type="info" showIcon message={t('token.list.credentialNote')} />
        {tokensQuery.isError ? (
          <ErrorAlert error={tokensQuery.error} onRetry={() => tokensQuery.refetch()} />
        ) : null}
        <Space wrap>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t('token.list.createAction')}
          </Button>
        </Space>
        {tokensQuery.isError && !tokensQuery.data ? null : (
          <Table<UpstreamToken>
            rowKey="id"
            size="small"
            columns={columns}
            dataSource={tokensQuery.data?.tokens ?? []}
            loading={tokensQuery.isFetching}
            pagination={false}
            scroll={{ x: 1040 }}
            locale={{ emptyText: tokensQuery.isLoading ? t('common:state.loading') : emptyText }}
          />
        )}
      </Space>
      <TokenFormModal
        open={formOpen}
        accountId={accountId}
        token={editingToken}
        onClose={closeForm}
      />
      <TokenModelsDrawer token={modelsToken} onClose={() => setModelsToken(null)} />
      <TokenBillingDrawer token={billingToken} onClose={() => setBillingToken(null)} />
      <Modal
        open={secretToken !== null}
        title={t('token.secret.title', { name: secretToken?.name ?? '' })}
        onCancel={closeSecret}
        width={680}
        maskClosable={false}
        destroyOnHidden
        footer={
          <Button onClick={closeSecret}>{t('common:action.close')}</Button>
        }
      >
        <Space direction="vertical" size="middle">
          <Alert type="warning" showIcon message={t('token.secret.once')} />
          {secretMutation.data?.secret ? (
            <>
              <Input.TextArea
                readOnly
                autoSize={{ minRows: 1, maxRows: 6 }}
                value={secretMutation.data.secret}
                aria-label={t('token.secret.label')}
              />
              <Button icon={<CopyOutlined />} onClick={copySecret}>
                {t('common:action.copy')}
              </Button>
            </>
          ) : (
            <Skeleton active />
          )}
        </Space>
      </Modal>
    </Drawer>
  );
}
