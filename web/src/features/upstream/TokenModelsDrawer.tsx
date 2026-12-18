import { useState } from 'react';
import type { Key } from 'react';
import {
  Alert,
  App,
  Button,
  Drawer,
  Empty,
  Flex,
  Space,
  Table,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { TokenModel, UpstreamToken } from '@/api/types';
import { formatDateTime } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import {
  ErrorAlert,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

interface TokenModelsDrawerProps {
  token: UpstreamToken | null;
  onClose: () => void;
}

// FR-UP-028/029: opening the drawer reads the local catalog only. Refreshing is
// the only networked action and must leave the previous catalog intact on failure.
export function TokenModelsDrawer({ token, onClose }: TokenModelsDrawerProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [selectedRowKeys, setSelectedRowKeys] = useState<Key[]>([]);
  const tokenId = token?.id ?? 0;

  const modelsQuery = useQuery({
    queryKey: upstreamQueryKeys.tokenModels(tokenId),
    queryFn: () => api.tokenModels(tokenId),
    enabled: tokenId > 0,
  });

  const refreshMutation = useMutation({
    mutationFn: () => api.refreshTokenModels(tokenId),
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.tokenModels(tokenId) });
      setSelectedRowKeys([]);
      message.success(t('token.models.refreshed', { count: data.total }));
    },
  });

  const bulkMutation = useMutation({
    mutationFn: (input: { names: string[]; enabled: boolean }) =>
      api.patchTokenModels(tokenId, input),
    onSuccess: (_data, input) => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.tokenModels(tokenId) });
      setSelectedRowKeys([]);
      message.success(t('token.models.updated', { count: input.names.length }));
    },
  });

  const busy = refreshMutation.isPending || bulkMutation.isPending;

  const handleClose = () => {
    if (busy) return;
    setSelectedRowKeys([]);
    refreshMutation.reset();
    bulkMutation.reset();
    onClose();
  };

  const applyBulk = (enabled: boolean) => {
    const names = selectedRowKeys.map(String);
    if (names.length === 0) return;
    bulkMutation.mutate({ names, enabled });
  };

  const columns: TableColumnsType<TokenModel> = [
    {
      title: t('common:field.model'),
      dataIndex: 'name',
      key: 'name',
      render: (value: string) => <Typography.Text code>{value}</Typography.Text>,
    },
    {
      title: t('common:field.enabled'),
      key: 'enabled',
      width: 110,
      render: (_, model) => {
        const state = toggleBusinessState(model.enabled);
        return (
          <span className="mh-dp-status">
            <i className={`mh-dp-dot is-${businessColor(state)}`} />
            {businessLabel(state)}
          </span>
        );
      },
    },
    {
      title: t('token.models.availableColumn'),
      key: 'available',
      width: 130,
      render: (_, model) => (
        <span className="mh-dp-status">
          <i className={`mh-dp-dot is-${model.available ? 'success' : 'default'}`} />
          {model.available ? t('token.models.availableYes') : t('token.models.availableNo')}
        </span>
      ),
    },
    {
      title: t('common:field.updatedAt'),
      dataIndex: 'updatedAt',
      key: 'updatedAt',
      width: 148,
      render: (value: string) => (
        <time className="mh-dp-time" dateTime={value}>
          {formatDateTime(value, locale, timeZone)}
        </time>
      ),
    },
  ];

  return (
    <Drawer
      open={token !== null}
      width={900}
      title={t('token.models.title', { name: token?.name ?? '' })}
      onClose={handleClose}
      closable={!busy}
      maskClosable={!busy}
      keyboard={!busy}
    >
      {/* FR-FE-006: the drawer body must fill the drawer width; an inline-flex
          Space would shrink-wrap the alert and the table. */}
      <Flex vertical gap="middle">
        <Alert type="info" showIcon message={t('token.models.enableNote')} />
        <Space wrap>
          <Button
            icon={<ReloadOutlined />}
            loading={refreshMutation.isPending}
            disabled={busy || tokenId === 0}
            onClick={() => refreshMutation.mutate()}
          >
            {t('token.models.refreshAction')}
          </Button>
          <Typography.Text type="secondary">
            {t('common:table.selected', { count: selectedRowKeys.length })}
          </Typography.Text>
          <Button
            loading={bulkMutation.isPending && bulkMutation.variables?.enabled === true}
            disabled={busy || selectedRowKeys.length === 0}
            onClick={() => applyBulk(true)}
          >
            {t('common:action.enable')}
          </Button>
          <Button
            loading={bulkMutation.isPending && bulkMutation.variables?.enabled === false}
            disabled={busy || selectedRowKeys.length === 0}
            onClick={() => applyBulk(false)}
          >
            {t('common:action.disable')}
          </Button>
        </Space>
        {refreshMutation.error ? (
          <ErrorAlert
            error={refreshMutation.error}
            title={t('token.models.refreshFailedTitle')}
            onRetry={() => refreshMutation.mutate()}
          />
        ) : null}
        {bulkMutation.error ? (
          <ErrorAlert error={bulkMutation.error} title={t('token.models.bulkFailedTitle')} />
        ) : null}
        {modelsQuery.isError ? (
          <ErrorAlert error={modelsQuery.error} onRetry={() => modelsQuery.refetch()} />
        ) : null}
        {modelsQuery.isError && !modelsQuery.data ? null : (
          <Table<TokenModel>
            className="mh-dp-table"
            rowKey="name"
            size="small"
            tableLayout="fixed"
            columns={columns}
            dataSource={modelsQuery.data?.models ?? []}
            loading={modelsQuery.isFetching}
            pagination={false}
            scroll={{ x: 760 }}
            rowSelection={{
              selectedRowKeys,
              onChange: (keys) => setSelectedRowKeys(keys),
            }}
            locale={{
              emptyText: modelsQuery.isLoading ? (
                <Typography.Text type="secondary">{t('common:state.loading')}</Typography.Text>
              ) : (
                <Empty description={t('token.models.empty')}>
                  <Button
                    icon={<ReloadOutlined />}
                    loading={refreshMutation.isPending}
                    disabled={busy}
                    onClick={() => refreshMutation.mutate()}
                  >
                    {t('token.models.refreshAction')}
                  </Button>
                </Empty>
              ),
            }}
          />
        )}
      </Flex>
    </Drawer>
  );
}
