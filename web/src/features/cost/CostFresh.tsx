import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  App,
  Button,
  Card,
  Descriptions,
  Empty,
  Flex,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { api } from '@/api/endpoints';
import type { BillingScope, ConsumptionFreshness } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { errorText } from '@/lib/errors';
import { DASH, formatDateTime, formatDayKey, formatNumber } from '@/lib/format';
import { ReportError } from './report-parts';
import { codeLabel } from './report-labels';
import type { ReportFilterController } from './use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

const BILLING_PAGE_SIZES = [20, 50, 100] as const;

interface CostFreshProps {
  freshness: ConsumptionFreshness | undefined;
  controller: ReportFilterController;
}

// FR-BILL-018 / FR-BILL-008 / FR-BILL-011 / FR-BILL-012: reconciliation freshness and
// collection state from /consumption, /billing-sync, /accounts/{id}/billing-scopes,
// plus the only two operator writes: resume (clears paused only) and page size.
export default function CostFresh({ freshness, controller }: CostFreshProps) {
  const { t, i18n } = useTranslation(['cost', 'common']);
  const locale = i18n.resolvedLanguage?.startsWith('en') ? 'en-US' : 'zh-CN';
  const { timeZone } = useRuntime();
  const { message } = App.useApp();
  const queryClient = useQueryClient();

  const [selectedAccountId, setSelectedAccountId] = useState<number | undefined>(controller.filters.accountId);
  const [pageSizeDraft, setPageSizeDraft] = useState<number | undefined>(undefined);
  const [resuming, setResuming] = useState(false);
  const [savingPageSize, setSavingPageSize] = useState(false);

  useEffect(() => {
    setSelectedAccountId(controller.filters.accountId);
  }, [controller.filters.accountId]);

  const billingQuery = useQuery({
    queryKey: ['billing-sync'],
    queryFn: api.billingSync,
    refetchInterval: 30_000,
  });
  const sourcesQuery = useQuery({ queryKey: ['key-sources'], queryFn: api.keySources });
  const accountQuery = useQuery({
    queryKey: ['account-billing-scopes', selectedAccountId],
    queryFn: () => api.accountBillingScopes(selectedAccountId as number),
    enabled: selectedAccountId !== undefined,
    refetchInterval: 30_000,
  });

  useEffect(() => {
    if (accountQuery.data) setPageSizeDraft(accountQuery.data.options.pageSize);
  }, [accountQuery.data]);

  const allAccounts = useMemo(
    () =>
      (sourcesQuery.data?.sites ?? []).flatMap((site) =>
        site.accounts.map((account) => ({ site, account })),
      ),
    [sourcesQuery.data],
  );

  const accountOptions = useMemo(() => {
    const options: Array<{ value: number; label: string }> = allAccounts.map(({ site, account }) => ({
      value: account.id,
      label:
        [site.name, account.name].filter(Boolean).join(' / ') ||
        t('common:filter.accountFallback', { id: account.id }),
    }));
    if (selectedAccountId !== undefined && !options.some((option) => option.value === selectedAccountId)) {
      const found = allAccounts.find(({ account }) => account.id === selectedAccountId);
      options.unshift({
        value: selectedAccountId,
        label: found
          ? [found.site.name, found.account.name].filter(Boolean).join(' / ')
          : t('common:filter.accountFallback', { id: selectedAccountId }),
      });
    }
    return options;
  }, [allAccounts, selectedAccountId, t, i18n.resolvedLanguage]);

  const refreshBilling = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['billing-sync'] }),
      queryClient.invalidateQueries({ queryKey: ['account-billing-scopes'] }),
      queryClient.invalidateQueries({ queryKey: ['consumption'] }),
    ]);
  };

  const resume = async (accountId: number) => {
    setResuming(true);
    try {
      await api.resumeAccountBilling(accountId);
      message.success(t('fresh.resumed'));
      await refreshBilling();
    } catch (error) {
      message.error(errorText(error));
    } finally {
      setResuming(false);
    }
  };

  const savePageSize = async (accountId: number, pageSize: number) => {
    setSavingPageSize(true);
    try {
      await api.updateAccountBillingOptions(accountId, pageSize);
      message.success(t('fresh.savedPageSize'));
      await refreshBilling();
    } catch (error) {
      message.error(errorText(error));
    } finally {
      setSavingPageSize(false);
    }
  };

  const sync = billingQuery.data?.freshness ?? freshness;
  const scopes = billingQuery.data?.scopes ?? [];
  const enabledKnown = billingQuery.data !== undefined;
  const pauseText = sync?.paused
    ? sync.pauseReasons.length > 0
      ? sync.pauseReasons.map((reason) => codeLabel(reason)).join(', ')
      : t('fresh.pauseReasonsUnknown')
    : DASH;

  const accountData = accountQuery.data;
  const pageSizeUnchanged =
    accountData !== undefined && (pageSizeDraft === undefined || pageSizeDraft === accountData.options.pageSize);
  const pageSizeInvalid = pageSizeDraft !== undefined && !(BILLING_PAGE_SIZES as readonly number[]).includes(pageSizeDraft);

  const scopeColumns: TableColumnsType<BillingScope> = [
    {
      title: t('fresh.scope.account'),
      key: 'account',
      width: 210,
      render: (_, scope) => {
        const site = scope.siteName || t('common:filter.siteFallback', { id: scope.siteId });
        const account = scope.accountName || t('common:filter.accountFallback', { id: scope.accountId });
        return `${site} / ${account}`;
      },
    },
    {
      title: t('fresh.scope.model'),
      dataIndex: 'model',
      width: 170,
      ellipsis: true,
      render: (value: string) => value || DASH,
    },
    {
      title: t('fresh.scope.day'),
      dataIndex: 'day',
      width: 110,
      render: (value: string) => formatDayKey(value),
    },
    {
      title: t('fresh.scope.page'),
      key: 'page',
      width: 110,
      align: 'right',
      render: (_, scope) =>
        t('fresh.scope.pageValue', {
          page: formatNumber(scope.page, locale),
          total: scope.total >= 0 ? formatNumber(scope.total, locale) : DASH,
        }),
    },
    {
      title: t('fresh.scope.scanCount'),
      dataIndex: 'scanCount',
      width: 90,
      align: 'right',
      render: (value: number) => formatNumber(value, locale),
    },
    {
      title: t('fresh.scope.nextAt'),
      dataIndex: 'nextAt',
      width: 190,
      render: (value: string | null) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('fresh.scope.lastAt'),
      dataIndex: 'lastAt',
      width: 190,
      render: (value: string | null) => formatDateTime(value, locale, timeZone),
    },
    {
      title: t('fresh.scope.lastError'),
      dataIndex: 'lastError',
      width: 200,
      render: (value: string) => codeLabel(value),
    },
    {
      title: t('fresh.scope.paused'),
      key: 'paused',
      width: 170,
      render: (_, scope) => (
        <Flex vertical gap={2}>
          <Tag color={scope.paused ? 'red' : 'green'}>
            {scope.paused ? t('fresh.scope.pausedYes') : t('fresh.scope.pausedNo')}
          </Tag>
          {scope.paused && scope.pausedReason ? (
            <Typography.Text type="secondary">
              {codeLabel(scope.pausedReason)}
            </Typography.Text>
          ) : null}
        </Flex>
      ),
    },
    {
      title: t('fresh.scope.cooldown'),
      dataIndex: 'cooldownUntil',
      width: 190,
      render: (value: string | null) => formatDateTime(value, locale, timeZone),
    },
  ];

  // FR-UX-013: more than eight columns, so visibility is configurable.
  const scopedColumns = useColumnSettings<BillingScope>('cost-fresh-scopes', scopeColumns);

  return (
    <Flex vertical gap="middle">
      <Card size="small" title={t('fresh.title')}>
        <Flex vertical gap="middle">
          <Typography.Text type="secondary">{t('fresh.description')}</Typography.Text>
          {sync?.paused ? (
            <Alert
              type="error"
              showIcon
              message={t('fresh.pausedTitle')}
              description={t('fresh.pausedDescription', { reasons: pauseText })}
            />
          ) : null}
          {billingQuery.data && !billingQuery.data.enabled ? (
            <Alert type="warning" showIcon message={t('fresh.workersDisabledHint')} />
          ) : null}
          {billingQuery.isError ? (
            <ReportError
              title={t('fresh.scopesError')}
              error={billingQuery.error}
              onRetry={() => {
                void billingQuery.refetch();
              }}
              retrying={billingQuery.isFetching}
            />
          ) : null}
          {!sync && billingQuery.isLoading ? (
            <Skeleton active paragraph={{ rows: 3 }} />
          ) : (
            <Descriptions
              size="small"
              bordered
              column={{ xs: 1, sm: 2, md: 3 }}
              items={[
                {
                  key: 'enabled',
                  label: t('fresh.enabled'),
                  children: enabledKnown ? (
                    <Tag color={billingQuery.data?.enabled ? 'green' : 'orange'}>
                      {billingQuery.data?.enabled ? t('fresh.enabledYes') : t('fresh.enabledNo')}
                    </Tag>
                  ) : (
                    DASH
                  ),
                },
                {
                  key: 'paused',
                  label: t('fresh.paused'),
                  children: sync ? (
                    <Tag color={sync.paused ? 'red' : 'green'}>
                      {sync.paused ? t('fresh.pausedYes') : t('fresh.pausedNo')}
                    </Tag>
                  ) : (
                    DASH
                  ),
                },
                { key: 'pauseReasons', label: t('fresh.pauseReasons'), children: pauseText },
                {
                  key: 'lastMatchedAt',
                  label: t('fresh.lastMatchedAt'),
                  children: formatDateTime(sync?.lastMatchedAt, locale, timeZone),
                },
                {
                  key: 'lastHeartbeatAt',
                  label: t('fresh.lastHeartbeatAt'),
                  children: formatDateTime(sync?.lastHeartbeatAt, locale, timeZone),
                },
                {
                  key: 'oldestPendingMinutes',
                  label: t('fresh.oldestPendingMinutes'),
                  children:
                    sync?.oldestPendingMinutes === null || sync?.oldestPendingMinutes === undefined
                      ? DASH
                      : t('fresh.minutesValue', { minutes: formatNumber(sync.oldestPendingMinutes, locale) }),
                },
                {
                  key: 'nextQueryAt',
                  label: t('fresh.nextQueryAt'),
                  children: formatDateTime(sync?.nextQueryAt, locale, timeZone),
                },
                {
                  key: 'pendingRows',
                  label: t('fresh.pendingRows'),
                  children: sync ? formatNumber(sync.pendingRows, locale) : DASH,
                },
                {
                  key: 'targetDelay',
                  label: t('fresh.targetDelay'),
                  children: sync
                    ? t('fresh.targetDelayValue', { seconds: formatNumber(sync.targetDelaySeconds, locale) })
                    : DASH,
                },
              ]}
            />
          )}
        </Flex>
      </Card>

      <Card size="small" title={t('fresh.scopesTitle')}>
        <Flex vertical gap="small">
          {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
          {scopedColumns.control ? <Flex justify="end">{scopedColumns.control}</Flex> : null}
          {scopes.length === 0 && billingQuery.isSuccess ? (
            <Typography.Text type="secondary">{t('fresh.emptyDescription')}</Typography.Text>
          ) : null}
          <Table<BillingScope>
            rowKey={(scope) => `${scope.accountId}:${scope.siteId}:${scope.model}:${scope.day}`}
            size="small"
            loading={billingQuery.isFetching}
            columns={scopedColumns.columns}
            dataSource={scopes}
            sticky
            scroll={{ x: 1550 }}
            pagination={{ pageSize: 10, showSizeChanger: false, hideOnSinglePage: true, size: 'small' }}
            locale={{
              emptyText: (
                <Empty
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                  description={billingQuery.isLoading ? t('common:state.loading') : t('fresh.scopesEmpty')}
                />
              ),
            }}
          />
        </Flex>
      </Card>

      <Card size="small" title={t('fresh.accountTitle')}>
        <Flex vertical gap="middle">
          <Typography.Text type="secondary">{t('fresh.accountSelectHint')}</Typography.Text>
          <Select<number>
            size="small"
            allowClear
            showSearch
            optionFilterProp="label"
            value={selectedAccountId}
            loading={sourcesQuery.isLoading}
            placeholder={t('fresh.accountSelect')}
            aria-label={t('fresh.accountSelect')}
            options={accountOptions}
            onChange={(value?: number) => setSelectedAccountId(value)}
          />
          {selectedAccountId === undefined ? (
            <Typography.Text type="secondary">{t('fresh.accountSelectEmpty')}</Typography.Text>
          ) : accountQuery.isLoading ? (
            <Skeleton active paragraph={{ rows: 2 }} />
          ) : accountQuery.isError ? (
            <ReportError
              title={t('fresh.accountScopesError')}
              error={accountQuery.error}
              onRetry={() => {
                void accountQuery.refetch();
              }}
              retrying={accountQuery.isFetching}
            />
          ) : accountData ? (
            <>
              <Descriptions
                size="small"
                bordered
                column={{ xs: 1, sm: 2, md: 3 }}
                items={[
                  {
                    key: 'accountPaused',
                    label: t('fresh.accountPaused'),
                    children: (
                      <Flex vertical gap={2}>
                        <Tag color={accountData.paused ? 'red' : 'green'}>
                          {accountData.paused ? t('fresh.pausedYes') : t('fresh.pausedNo')}
                        </Tag>
                        {accountData.paused && accountData.pausedReason ? (
                          <Typography.Text type="secondary">
                            {codeLabel(accountData.pausedReason)}
                          </Typography.Text>
                        ) : null}
                      </Flex>
                    ),
                  },
                  {
                    key: 'cooldownUntil',
                    label: t('fresh.cooldownUntil'),
                    children: formatDateTime(accountData.cooldownUntil, locale, timeZone),
                  },
                  {
                    key: 'pageSize',
                    label: t('fresh.pageSize'),
                    children: (
                      <Select<number>
                        size="small"
                        value={pageSizeDraft}
                        status={pageSizeInvalid ? 'error' : undefined}
                        aria-label={t('fresh.pageSize')}
                        options={BILLING_PAGE_SIZES.map((value) => ({ value, label: String(value) }))}
                        onChange={(value: number) => setPageSizeDraft(value)}
                      />
                    ),
                  },
                ]}
              />
              <Typography.Text type="secondary">{t('fresh.pageSizeHint')}</Typography.Text>
              <Typography.Text type="secondary">{t('fresh.resumeHint')}</Typography.Text>
              <Space wrap>
                <Button
                  size="small"
                  type="primary"
                  loading={savingPageSize}
                  disabled={savingPageSize || resuming || pageSizeUnchanged || pageSizeInvalid || pageSizeDraft === undefined}
                  onClick={() => {
                    if (pageSizeDraft !== undefined) void savePageSize(accountData.accountId, pageSizeDraft);
                  }}
                >
                  {t('fresh.savePageSize')}
                </Button>
                {accountData.paused ? (
                  <Button
                    size="small"
                    loading={resuming}
                    disabled={resuming || savingPageSize}
                    onClick={() => void resume(accountData.accountId)}
                  >
                    {t('fresh.resume')}
                  </Button>
                ) : null}
              </Space>
            </>
          ) : null}
        </Flex>
      </Card>
    </Flex>
  );
}
