import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Alert, App, Button, Empty, Flex, Select, Skeleton, Table, Tooltip } from 'antd';
import type { TableColumnsType } from 'antd';
import { api } from '@/api/endpoints';
import type { BillingScope, ConsumptionFreshness } from '@/api/types';
import { useRuntime } from '@/app/runtime';
import { errorText } from '@/lib/errors';
import { DASH, formatDate, formatDateTime, formatDayKey, formatNumber, formatShortTime } from '@/lib/format';
import { ReportError } from './report-parts';
import { codeLabel } from './report-labels';
import type { ReportFilterController } from './use-report-filters';
import { useColumnSettings } from '@/components/useColumnSettings';

const BILLING_PAGE_SIZES = [20, 50, 100] as const;
const SCOPES_PAGE_SIZE = 10;

interface CostFreshProps {
  freshness: ConsumptionFreshness | undefined;
  controller: ReportFilterController;
}

interface DetailMetric {
  key: string;
  label: string;
  value: string;
  note?: string;
}

// FR-BILL-018 / FR-BILL-008 / FR-BILL-011 / FR-BILL-012: reconciliation freshness and
// collection state from /consumption, /billing-sync, /accounts/{id}/billing-scopes,
// plus the only two operator writes: resume (clears paused only) and page size.
// FR-UX-019: compact cards with a detail grid; statuses are dots, not tag stacks.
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
  const [scopePage, setScopePage] = useState(1);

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
  const pageSizeInvalid =
    pageSizeDraft !== undefined && !(BILLING_PAGE_SIZES as readonly number[]).includes(pageSizeDraft);

  const scopePageCount = Math.max(1, Math.ceil(scopes.length / SCOPES_PAGE_SIZE));
  const safeScopePage = Math.min(scopePage, scopePageCount);
  const visibleScopes = scopes.slice((safeScopePage - 1) * SCOPES_PAGE_SIZE, safeScopePage * SCOPES_PAGE_SIZE);

  const timeCell = (value: string | null) => (
    <Tooltip title={formatDateTime(value, locale, timeZone)}>
      <time className="mh-dp-time" dateTime={value ?? undefined}>
        {formatShortTime(value, locale, timeZone)}
        <span className="mh-dp-time-date">{formatDate(value, locale, timeZone)}</span>
      </time>
    </Tooltip>
  );

  const scopeColumns: TableColumnsType<BillingScope> = [
    {
      title: t('fresh.scope.account'),
      key: 'account',
      width: 200,
      render: (_, scope) => {
        const site = scope.siteName || t('common:filter.siteFallback', { id: scope.siteId });
        const account = scope.accountName || t('common:filter.accountFallback', { id: scope.accountId });
        const text = `${site} / ${account}`;
        return (
          <Tooltip title={text}>
            <span className="mh-dp-wrap">{text}</span>
          </Tooltip>
        );
      },
    },
    {
      title: t('fresh.scope.model'),
      dataIndex: 'model',
      width: 160,
      render: (value: string) => (value ? <span className="mh-dp-wrap">{value}</span> : DASH),
    },
    {
      title: t('fresh.scope.day'),
      dataIndex: 'day',
      width: 96,
      render: (value: string) => (
        <time className="mh-dp-time" dateTime={value}>
          {formatDayKey(value)}
        </time>
      ),
    },
    {
      title: t('fresh.scope.page'),
      key: 'page',
      width: 110,
      align: 'right',
      render: (_, scope) => (
        <span className="mh-dp-numeric">
          {t('fresh.scope.pageValue', {
            page: formatNumber(scope.page, locale),
            total: scope.total >= 0 ? formatNumber(scope.total, locale) : DASH,
          })}
        </span>
      ),
    },
    {
      title: t('fresh.scope.scanCount'),
      dataIndex: 'scanCount',
      width: 90,
      align: 'right',
      render: (value: number) => <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>,
    },
    {
      title: t('fresh.scope.nextAt'),
      dataIndex: 'nextAt',
      width: 100,
      render: (value: string | null) => timeCell(value),
    },
    {
      title: t('fresh.scope.lastAt'),
      dataIndex: 'lastAt',
      width: 100,
      render: (value: string | null) => timeCell(value),
    },
    {
      title: t('fresh.scope.lastError'),
      dataIndex: 'lastError',
      width: 180,
      render: (value: string) => <span className="mh-dp-secondary">{codeLabel(value)}</span>,
    },
    {
      title: t('fresh.scope.paused'),
      key: 'paused',
      width: 150,
      render: (_, scope) => (
        <span>
          <span className="mh-dp-status">
            <i className={`mh-dp-dot is-${scope.paused ? 'error' : 'success'}`} />
            {scope.paused ? t('fresh.scope.pausedYes') : t('fresh.scope.pausedNo')}
          </span>
          {scope.paused && scope.pausedReason ? (
            <span className="mh-dp-secondary">{codeLabel(scope.pausedReason)}</span>
          ) : null}
        </span>
      ),
    },
    {
      title: t('fresh.scope.cooldown'),
      dataIndex: 'cooldownUntil',
      width: 100,
      render: (value: string | null) => timeCell(value),
    },
  ];

  // FR-UX-013: more than eight columns, so visibility is configurable.
  const scopedColumns = useColumnSettings<BillingScope>('cost-fresh-scopes', scopeColumns);

  const syncMetrics: DetailMetric[] = [
    {
      key: 'enabled',
      label: t('fresh.enabled'),
      value: enabledKnown
        ? billingQuery.data?.enabled
          ? t('fresh.enabledYes')
          : t('fresh.enabledNo')
        : DASH,
    },
    {
      key: 'paused',
      label: t('fresh.paused'),
      value: sync ? (sync.paused ? t('fresh.pausedYes') : t('fresh.pausedNo')) : DASH,
    },
    { key: 'pauseReasons', label: t('fresh.pauseReasons'), value: pauseText },
    {
      key: 'lastMatchedAt',
      label: t('fresh.lastMatchedAt'),
      value: formatDateTime(sync?.lastMatchedAt, locale, timeZone),
    },
    {
      key: 'lastHeartbeatAt',
      label: t('fresh.lastHeartbeatAt'),
      value: formatDateTime(sync?.lastHeartbeatAt, locale, timeZone),
    },
    {
      key: 'oldestPendingMinutes',
      label: t('fresh.oldestPendingMinutes'),
      value:
        sync?.oldestPendingMinutes === null || sync?.oldestPendingMinutes === undefined
          ? DASH
          : t('fresh.minutesValue', { minutes: formatNumber(sync.oldestPendingMinutes, locale) }),
    },
    {
      key: 'nextQueryAt',
      label: t('fresh.nextQueryAt'),
      value: formatDateTime(sync?.nextQueryAt, locale, timeZone),
    },
    {
      key: 'pendingRows',
      label: t('fresh.pendingRows'),
      value: sync ? formatNumber(sync.pendingRows, locale) : DASH,
    },
    {
      key: 'targetDelay',
      label: t('fresh.targetDelay'),
      value: sync
        ? t('fresh.targetDelayValue', { seconds: formatNumber(sync.targetDelaySeconds, locale) })
        : DASH,
    },
  ];

  const accountMetrics: DetailMetric[] = accountData
    ? [
        {
          key: 'accountPaused',
          label: t('fresh.accountPaused'),
          value: accountData.paused ? t('fresh.pausedYes') : t('fresh.pausedNo'),
          note:
            accountData.paused && accountData.pausedReason ? codeLabel(accountData.pausedReason) : undefined,
        },
        {
          key: 'cooldownUntil',
          label: t('fresh.cooldownUntil'),
          value: formatDateTime(accountData.cooldownUntil, locale, timeZone),
        },
        { key: 'pageSize', label: t('fresh.pageSize'), value: String(accountData.options.pageSize) },
      ]
    : [];

  return (
    <Flex vertical gap="middle">
      <section className="mh-dp-card">
        <Flex vertical gap="middle">
          <h3 className="mh-dp-section-title">{t('fresh.title')}</h3>
          <span className="mh-dp-secondary">{t('fresh.description')}</span>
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
            <div className="mh-dp-detail-summary">
              {syncMetrics.map((metric) => (
                <div key={metric.key} className="mh-dp-detail-metric">
                  <span className="mh-dp-detail-label">{metric.label}</span>
                  <span className="mh-dp-detail-value">{metric.value}</span>
                  {metric.note ? <span className="mh-dp-detail-note">{metric.note}</span> : null}
                </div>
              ))}
            </div>
          )}
        </Flex>
      </section>

      <section className="mh-dp-card">
        <Flex vertical gap="small">
          <h3 className="mh-dp-section-title">{t('fresh.scopesTitle')}</h3>
          {scopes.length === 0 && billingQuery.isSuccess ? (
            <span className="mh-dp-secondary">{t('fresh.emptyDescription')}</span>
          ) : null}
          <Table<BillingScope>
            className="mh-dp-table"
            rowKey={(scope) => `${scope.accountId}:${scope.siteId}:${scope.model}:${scope.day}`}
            size="small"
            tableLayout="fixed"
            loading={billingQuery.isFetching}
            columns={scopedColumns.columns}
            dataSource={visibleScopes}
            pagination={false}
            scroll={{ x: 1386 }}
            locale={{
              emptyText: (
                <Empty
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                  description={billingQuery.isLoading ? t('common:state.loading') : t('fresh.scopesEmpty')}
                />
              ),
            }}
          />
          <div className="mh-dp-table-footer">
            <span className="mh-dp-table-footer-summary">
              {t('common:table.total', { total: formatNumber(scopes.length, locale) })}
            </span>
            <div className="mh-dp-table-footer-controls">
              {/* FR-UX-013: more than eight columns, so visibility is configurable. */}
              {scopedColumns.control}
              <Button
                size="small"
                disabled={safeScopePage <= 1}
                onClick={() => setScopePage(Math.max(1, safeScopePage - 1))}
              >
                {t('footer.prev')}
              </Button>
              <Button
                size="small"
                disabled={safeScopePage >= scopePageCount}
                onClick={() => setScopePage(Math.min(scopePageCount, safeScopePage + 1))}
              >
                {t('footer.next')}
              </Button>
              <span className="mh-dp-page-indicator">
                {t('footer.pageIndicator', {
                  page: formatNumber(safeScopePage, locale),
                  pages: formatNumber(scopePageCount, locale),
                })}
              </span>
            </div>
          </div>
        </Flex>
      </section>

      <section className="mh-dp-card">
        <Flex vertical gap="middle">
          <h3 className="mh-dp-section-title">{t('fresh.accountTitle')}</h3>
          <span className="mh-dp-secondary">{t('fresh.accountSelectHint')}</span>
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
            <span className="mh-dp-secondary">{t('fresh.accountSelectEmpty')}</span>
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
              <div className="mh-dp-detail-summary">
                {accountMetrics.map((metric) => (
                  <div key={metric.key} className="mh-dp-detail-metric">
                    <span className="mh-dp-detail-label">{metric.label}</span>
                    <span className="mh-dp-detail-value">{metric.value}</span>
                    {metric.note ? <span className="mh-dp-detail-note">{metric.note}</span> : null}
                  </div>
                ))}
              </div>
              <Flex vertical gap={4}>
                <span className="mh-dp-secondary">{t('fresh.pageSize')}</span>
                <Select<number>
                  size="small"
                  value={pageSizeDraft}
                  status={pageSizeInvalid ? 'error' : undefined}
                  aria-label={t('fresh.pageSize')}
                  options={BILLING_PAGE_SIZES.map((value) => ({ value, label: String(value) }))}
                  onChange={(value: number) => setPageSizeDraft(value)}
                />
              </Flex>
              <span className="mh-dp-secondary">{t('fresh.pageSizeHint')}</span>
              <span className="mh-dp-secondary">{t('fresh.resumeHint')}</span>
              <Flex wrap gap="small">
                <Button
                  size="small"
                  type="primary"
                  loading={savingPageSize}
                  disabled={
                    savingPageSize || resuming || pageSizeUnchanged || pageSizeInvalid || pageSizeDraft === undefined
                  }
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
              </Flex>
            </>
          ) : null}
        </Flex>
      </section>
    </Flex>
  );
}
