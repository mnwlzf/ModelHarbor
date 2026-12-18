import { useState } from 'react';
import {
  Alert,
  App,
  Button,
  Drawer,
  Empty,
  Flex,
  Input,
  Modal,
  Skeleton,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { AppstoreAddOutlined, CopyOutlined, PlusOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Account, Site, UpstreamToken } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatRate, formatUsdValue } from '@/lib/format';
import { businessColor, businessLabel, enumLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { KeyGroupCreatorModal } from './KeyGroupCreatorModal';
import { tokenUpstreamBound } from './management-display';
import { TokenBillingDrawer } from './TokenBillingDrawer';
import { TokenFormModal } from './TokenFormModal';
import { TokenModelsDrawer } from './TokenModelsDrawer';
import {
  ErrorAlert,
  errorToastText,
  invalidateUpstreamSurface,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

interface TokensDrawerProps {
  account: Account | null;
  site: Site;
  onClose: () => void;
}

// FR-UP-026/027: tokens never expose credentials in the list. The secret is
// fetched explicitly and shown once in a modal that resets on close. M4 adds the
// snapshot-derived read-only columns, quota/expiry write-back and per-group creation.
export function TokensDrawer({ account, site, onClose }: TokensDrawerProps) {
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
  const [groupCreatorOpen, setGroupCreatorOpen] = useState(false);

  const tokensQuery = useQuery({
    queryKey: upstreamQueryKeys.accountTokens(accountId),
    queryFn: () => api.listTokens(accountId),
    enabled: accountId > 0,
  });

  const toggleMutation = useMutation({
    mutationFn: (token: UpstreamToken) =>
      api.updateToken(token.id, { name: token.name, enabled: !token.enabled }),
    onSuccess: (result) => {
      invalidateUpstreamSurface(queryClient, accountId);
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
      invalidateUpstreamSurface(queryClient, accountId);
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
    setGroupCreatorOpen(false);
    secretMutation.reset();
    onClose();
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

  const groupText = (token: UpstreamToken) => {
    if (!token.groupName && (token.groupId === null || token.groupId === undefined)) {
      return <Typography.Text type="secondary">{DASH}</Typography.Text>;
    }
    return (
      <Space size={4} wrap>
        <Typography.Text>
          {token.groupName || `#${formatNumber(token.groupId ?? null, locale)}`}
        </Typography.Text>
        {token.groupRate !== null && token.groupRate !== undefined ? (
          <Tag>{t('token.table.groupRate', { rate: formatRate(token.groupRate, locale) })}</Tag>
        ) : null}
      </Space>
    );
  };

  const columns: TableColumnsType<UpstreamToken> = [
    {
      title: t('common:field.name'),
      dataIndex: 'name',
      key: 'name',
      ellipsis: true,
      render: (_value: string, token) => (
        <Space size={4} wrap>
          <Tooltip title={token.name}>
            <span className="mh-dp-wrap">{token.name}</span>
          </Tooltip>
          {token.isDefault ? <Tag>{t('token.list.default')}</Tag> : null}
        </Space>
      ),
    },
    {
      title: t('token.table.upstreamId'),
      key: 'upstreamId',
      width: 120,
      render: (_, token) =>
        tokenUpstreamBound(token) ? (
          <Typography.Text className="mh-dp-numeric" copyable={{ text: String(token.upstreamId ?? '') }}>
            #{formatNumber(token.upstreamId ?? null, locale)}
          </Typography.Text>
        ) : (
          <span className="mh-dp-secondary">{t('token.table.unbound')}</span>
        ),
    },
    {
      title: t('token.table.upstreamStatus'),
      key: 'upstreamStatus',
      width: 120,
      render: (_, token) =>
        token.upstreamStatus ? (
          <span className="mh-dp-status">
            <i className={`mh-dp-dot is-${token.upstreamStatus === 'active' ? 'success' : 'default'}`} />
            {enumLabel('upstreamStatus', token.upstreamStatus)}
          </span>
        ) : (
          <span className="mh-dp-secondary">{DASH}</span>
        ),
    },
    {
      title: t('token.table.quota'),
      key: 'quota',
      align: 'right',
      render: (_, token) => <span className="mh-dp-numeric">{quotaText(token)}</span>,
    },
    {
      title: t('token.table.expiresAt'),
      key: 'expiresAt',
      width: 148,
      render: (_, token) => (
        <time className="mh-dp-time" dateTime={token.upstreamExpiresAt ?? undefined}>
          {formatDateTime(token.upstreamExpiresAt, locale, timeZone)}
        </time>
      ),
    },
    {
      title: t('token.table.group'),
      key: 'group',
      ellipsis: true,
      render: (_, token) => groupText(token),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 116,
      render: (_, token) => {
        const state = toggleBusinessState(token.enabled);
        const pending = toggleMutation.isPending && toggleMutation.variables?.id === token.id;
        return (
          <Space size="small">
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
      width: 300,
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
      width={1180}
      title={t('token.list.title', { name: account?.name ?? '' })}
      onClose={handleClose}
    >
      {/* FR-FE-006: the drawer body must fill the drawer width; an inline-flex
          Space would shrink-wrap the alert and the table. */}
      <Flex vertical gap="middle">
        <Alert type="info" showIcon message={t('token.list.credentialNote')} />
        {tokensQuery.isError ? (
          <ErrorAlert error={tokensQuery.error} onRetry={() => tokensQuery.refetch()} />
        ) : null}
        <Space wrap>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t('token.list.createAction')}
          </Button>
          {site.platform === 'sub2api' ? (
            <Button icon={<AppstoreAddOutlined />} onClick={() => setGroupCreatorOpen(true)}>
              {t('token.list.createByGroup')}
            </Button>
          ) : null}
        </Space>
        {tokensQuery.isError && !tokensQuery.data ? null : (
          <Table<UpstreamToken>
            className="mh-dp-table"
            rowKey="id"
            size="small"
            tableLayout="fixed"
            columns={columns}
            dataSource={tokensQuery.data?.tokens ?? []}
            loading={tokensQuery.isFetching}
            pagination={false}
            scroll={{ x: 1320 }}
            locale={{ emptyText: tokensQuery.isLoading ? t('common:state.loading') : emptyText }}
          />
        )}
      </Flex>
      <TokenFormModal
        open={formOpen}
        accountId={accountId}
        platform={site.platform}
        token={editingToken}
        onClose={closeForm}
      />
      <TokenModelsDrawer token={modelsToken} onClose={() => setModelsToken(null)} />
      <TokenBillingDrawer token={billingToken} onClose={() => setBillingToken(null)} />
      <KeyGroupCreatorModal
        open={groupCreatorOpen}
        accountId={accountId}
        accountName={account?.name ?? ''}
        onClose={() => {
          setGroupCreatorOpen(false);
          invalidateUpstreamSurface(queryClient, accountId);
        }}
      />
      <Modal
        open={secretToken !== null}
        title={t('token.secret.title', { name: secretToken?.name ?? '' })}
        onCancel={closeSecret}
        width={680}
        maskClosable={false}
        destroyOnHidden
        footer={<Button onClick={closeSecret}>{t('common:action.close')}</Button>}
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
