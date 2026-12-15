import { useEffect, useState } from 'react';
import type { Key } from 'react';
import {
  Alert,
  App,
  Button,
  Empty,
  Input,
  Modal,
  Space,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableColumnsType, TableProps } from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { BulkCreateKeysResult, KeyGroupInfo } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatRate } from '@/lib/format';
import { codeText } from '@/lib/errors';
import { enumLabel } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import {
  buildBulkCreatePayload,
  bulkCreateResultView,
  groupPrefixValid,
  missingKeyGroups,
  normalizeGroupSelection,
  selectableGroupIds,
  type BulkCreatePayload,
} from './management-display';
import { ErrorAlert, upstreamLocale, upstreamQueryKeys, invalidateUpstreamSurface } from './shared';

interface KeyGroupCreatorModalProps {
  open: boolean;
  accountId: number;
  accountName: string;
  onClose: () => void;
}

// FR-UP-026: one upstream key per group. GET /accounts/{id}/key-groups reports which
// groups already have a key; POST /accounts/{id}/keys/bulk creates the missing ones and
// reports created / failed / skipped / enabledLocal / syncWarning without hiding failures.
export function KeyGroupCreatorModal({
  open,
  accountId,
  accountName,
  onClose,
}: KeyGroupCreatorModalProps) {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [selected, setSelected] = useState<number[]>([]);
  const [prefix, setPrefix] = useState('');
  const [result, setResult] = useState<BulkCreateKeysResult | null>(null);

  const groupsQuery = useQuery({
    queryKey: upstreamQueryKeys.accountKeyGroups(accountId),
    queryFn: () => api.accountKeyGroups(accountId),
    enabled: open && accountId > 0,
  });

  const groups = groupsQuery.data?.groups ?? [];
  const missing = missingKeyGroups(groups);

  const createMutation = useMutation({
    mutationFn: (payload: BulkCreatePayload) => api.bulkCreateAccountKeys(accountId, payload),
    onSuccess: (response) => {
      setResult(response);
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.accountKeyGroups(accountId) });
      invalidateUpstreamSurface(queryClient, accountId);
    },
  });

  useEffect(() => {
    if (!open) return;
    setSelected([]);
    setPrefix('');
    setResult(null);
    createMutation.reset();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, accountId]);

  const busy = createMutation.isPending || groupsQuery.isFetching;
  const creatingMissing = createMutation.isPending && createMutation.variables?.createMissing === true;

  const runCreate = (mode: 'missing' | 'selected') => {
    if (busy) return;
    if (!groupPrefixValid(prefix)) {
      message.warning(t('token.groups.prefixTooLong'));
      return;
    }
    const payload = buildBulkCreatePayload({ mode, groups, selected, prefix });
    if (!payload) {
      if (mode === 'selected') message.warning(t('token.groups.selectFirst'));
      return;
    }
    setResult(null);
    createMutation.mutate(payload);
  };

  const rowSelection: TableProps<KeyGroupInfo>['rowSelection'] = {
    selectedRowKeys: selected,
    onChange: (keys: Key[]) =>
      setSelected(normalizeGroupSelection(groups, keys.map((key) => Number(key)))),
    getCheckboxProps: (group) => ({ disabled: group.keyCount > 0 }),
  };

  const columns: TableColumnsType<KeyGroupInfo> = [
    {
      title: t('token.groups.column.group'),
      key: 'group',
      render: (_, group) => (
        <Space size={4} wrap>
          <Typography.Text strong>{group.name}</Typography.Text>
          {group.platform ? <Tag>{group.platform}</Tag> : null}
          {group.rate !== null && group.rate !== undefined ? (
            <Tag color="blue">{t('token.table.groupRate', { rate: formatRate(group.rate, locale) })}</Tag>
          ) : null}
        </Space>
      ),
    },
    {
      title: t('token.groups.column.status'),
      key: 'status',
      width: 110,
      render: (_, group) => (
        <Tag color={group.status === 'active' ? 'success' : 'default'}>
          {enumLabel('groupStatus', group.status)}
        </Tag>
      ),
    },
    {
      title: t('token.groups.column.billing'),
      key: 'billing',
      width: 110,
      render: (_, group) =>
        group.subscriptionType ? (
          enumLabel('subscriptionType', group.subscriptionType)
        ) : (
          <Typography.Text type="secondary">{DASH}</Typography.Text>
        ),
    },
    {
      title: t('token.groups.column.coverage'),
      key: 'coverage',
      width: 140,
      render: (_, group) =>
        group.keyCount > 0 ? (
          <Tag color="success">{t('token.groups.coverage.has', { count: group.keyCount })}</Tag>
        ) : (
          <Tag color="error">{t('token.groups.coverage.missing')}</Tag>
        ),
    },
    {
      title: t('token.groups.column.note'),
      key: 'note',
      width: 180,
      render: (_, group) => (
        <Typography.Text type="secondary">
          {group.keyCount > 0 ? t('token.groups.note.exists') : t('token.groups.note.create')}
        </Typography.Text>
      ),
    },
  ];

  const resultAlert = result
    ? (() => {
        const view = bulkCreateResultView(result);
        const warning = (result.syncWarning ?? '').trim();
        const warningKey = `errors:${warning}`;
        const warningText = warning
          ? i18n.exists(warningKey)
            ? i18n.t(warningKey)
            : t('token.groups.syncWarning')
          : '';
        return (
          <Alert
            type={view.hasFailure || view.hasWarning ? 'warning' : 'success'}
            showIcon
            message={
              view.hasFailure ? t('token.groups.resultPartial') : t('token.groups.resultSuccess')
            }
            description={
              <Space direction="vertical" size={2}>
                <Typography.Text>
                  {t('token.groups.summary', {
                    created: view.created.length,
                    enabledLocal: view.enabledLocal,
                    skipped: view.skipped.length,
                    failed: view.failed.length,
                  })}
                </Typography.Text>
                {view.created.map((item) => (
                  <Typography.Text key={`created-${item.groupId}`}>
                    {t('token.groups.createdItem', {
                      group: item.groupName,
                      id: formatNumber(item.upstreamId, locale),
                    })}
                  </Typography.Text>
                ))}
                {view.skipped.map((name, index) => (
                  <Typography.Text key={`skipped-${name}-${index}`} type="secondary">
                    {t('token.groups.skippedItem', { group: name })}
                  </Typography.Text>
                ))}
                {view.failed.map((item, index) => (
                  <Typography.Text key={`failed-${item.groupName}-${index}`}>
                    {t('token.groups.failedItem', {
                      group: item.groupName,
                      reason: codeText(item.reason),
                    })}
                  </Typography.Text>
                ))}
                {warningText ? (
                  <Typography.Text type="warning">{warningText}</Typography.Text>
                ) : null}
              </Space>
            }
          />
        );
      })()
    : null;

  return (
    <Modal
      open={open}
      width={920}
      title={t('token.groups.title', { name: accountName })}
      onCancel={() => {
        if (createMutation.isPending) return;
        onClose();
      }}
      maskClosable={!createMutation.isPending}
      closable={!createMutation.isPending}
      footer={
        <Space wrap>
          <Button onClick={onClose} disabled={createMutation.isPending}>
            {t('common:action.close')}
          </Button>
          <Button
            onClick={() => runCreate('missing')}
            loading={creatingMissing}
            disabled={busy || missing.length === 0}
          >
            {t('token.groups.createMissing', { count: missing.length })}
          </Button>
          <Button
            type="primary"
            onClick={() => runCreate('selected')}
            loading={createMutation.isPending && !creatingMissing}
            disabled={busy || selected.length === 0}
          >
            {t('token.groups.createSelected', { count: selected.length })}
          </Button>
        </Space>
      }
    >
      <Space direction="vertical" size="middle">
        <Alert type="info" showIcon message={t('token.groups.notice')} />
        {groupsQuery.data?.requiresSync ? (
          <Alert type="warning" showIcon message={t('token.groups.requiresSync')} />
        ) : null}
        {groupsQuery.isError ? (
          <ErrorAlert error={groupsQuery.error} onRetry={() => groupsQuery.refetch()} />
        ) : null}
        {createMutation.error ? (
          <ErrorAlert error={createMutation.error} title={t('token.groups.failedTitle')} />
        ) : null}
        {resultAlert}
        <Space wrap>
          <Input
            addonBefore={t('token.groups.prefixLabel')}
            allowClear
            maxLength={60}
            placeholder={t('token.groups.prefixPlaceholder')}
            value={prefix}
            onChange={(event) => setPrefix(event.target.value)}
            disabled={createMutation.isPending}
          />
          <Button
            size="small"
            onClick={() => setSelected(selectableGroupIds(groups))}
            disabled={missing.length === 0 || createMutation.isPending}
          >
            {t('token.groups.selectMissing')}
          </Button>
          <Button
            size="small"
            onClick={() => setSelected([])}
            disabled={selected.length === 0 || createMutation.isPending}
          >
            {t('token.groups.clearSelection')}
          </Button>
          {groupsQuery.data?.syncedAt ? (
            <Typography.Text type="secondary">
              {t('token.groups.syncedAt', {
                value: formatDateTime(groupsQuery.data.syncedAt, locale, timeZone),
              })}
            </Typography.Text>
          ) : null}
        </Space>
        <Table<KeyGroupInfo>
          rowKey="groupId"
          size="small"
          loading={groupsQuery.isPending}
          columns={columns}
          dataSource={groups}
          pagination={false}
          scroll={{ x: 760 }}
          rowSelection={rowSelection}
          locale={{
            emptyText: groupsQuery.isLoading ? (
              <Typography.Text type="secondary">{t('common:state.loading')}</Typography.Text>
            ) : (
              <Empty
                description={
                  groupsQuery.data?.requiresSync
                    ? t('token.groups.emptySync')
                    : t('token.groups.emptyGroups')
                }
              />
            ),
          }}
        />
        <Typography.Text type="secondary">{t('token.groups.enabledNote')}</Typography.Text>
      </Space>
    </Modal>
  );
}
