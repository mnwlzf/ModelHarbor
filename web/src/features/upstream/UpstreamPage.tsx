import { useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Dropdown,
  Empty,
  Flex,
  Input,
  Row,
  Skeleton,
  Space,
  Statistic,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { MoreOutlined, PlusOutlined, SearchOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Site, SyncResponse } from '@/api/types';
import { DASH, formatDateTime, formatNumber, formatUsd } from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { SiteDeleteModal } from './SiteDeleteModal';
import { SiteDetailDrawer } from './SiteDetailDrawer';
import { SiteFormModal } from './SiteFormModal';
import { SyncResultAlert } from './SyncResultAlert';
import {
  ErrorAlert,
  errorToastText,
  upstreamLocale,
  upstreamQueryKeys,
} from './shared';

// FR-UI-012 / FR-UP-001~011: the M0 upstream surface is site → account → key.
// Search and the open site drawer are both addressable through the URL.
interface BatchReport {
  enabled: boolean;
  succeeded: number;
  failed: { name: string; reason: string }[];
}

// FR-FE-009: paging and sorting stay inside the Table; the site list is small
// enough that the browser can do both without a server round trip.
const PAGE_SIZE = 10;

function platformTagColor(platform: string): string {
  if (platform === 'sub2api') return 'blue';
  if (platform === 'new-api') return 'purple';
  return 'default';
}

// Ordering only: amounts stay decimal strings for display, and unknown values sort
// last instead of pretending to be the smallest amount (AGENTS §3.1).
function compareAmounts(left: string | null | undefined, right: string | null | undefined): number {
  const leftKnown = typeof left === 'string' && left !== '';
  const rightKnown = typeof right === 'string' && right !== '';
  if (!leftKnown || !rightKnown) return Number(rightKnown) - Number(leftKnown);
  return Number(left) - Number(right);
}

export default function UpstreamPage() {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();

  const [searchDraft, setSearchDraft] = useState(searchParams.get('siteSearch') ?? '');
  const [formOpen, setFormOpen] = useState(false);
  const [editingSite, setEditingSite] = useState<Site | null>(null);
  const [deletingSite, setDeletingSite] = useState<Site | null>(null);
  const [lastSync, setLastSync] = useState<SyncResponse | null>(null);
  // FR-UX-011: selection drives the batch bar; the report is the single feedback level.
  const [selectedIds, setSelectedIds] = useState<number[]>([]);
  const [batchPending, setBatchPending] = useState(false);
  const [batchReport, setBatchReport] = useState<BatchReport | null>(null);
  const [page, setPage] = useState(1);

  const committedSearch = searchParams.get('siteSearch') ?? '';
  const siteParam = searchParams.get('site');
  const drawerSiteId = siteParam && /^\d+$/.test(siteParam) ? Number(siteParam) : null;

  const sitesQuery = useQuery({
    queryKey: upstreamQueryKeys.sites,
    queryFn: api.listSites,
  });
  const sites = sitesQuery.data?.sites ?? [];

  // FR-UX-007: the anomaly card reads the same sync-job snapshot the sync tab uses;
  // it is never derived from the site rows.
  const syncJobsQuery = useQuery({
    queryKey: upstreamQueryKeys.syncJobs,
    queryFn: api.syncJobs,
  });
  const syncFailed = syncJobsQuery.data
    ? syncJobsQuery.data.jobs.filter((job) => Boolean(job.lastError)).length
    : null;

  // Selection can outlive a refetch (a site may disappear); keep only live ids.
  useEffect(() => {
    setSelectedIds((previous) => {
      const live = previous.filter((id) => sites.some((site) => site.id === id));
      return live.length === previous.length ? previous : live;
    });
  }, [sites]);

  useEffect(() => {
    setSearchDraft(committedSearch);
  }, [committedSearch]);

  useEffect(() => {
    if (searchDraft === committedSearch) return;
    const timer = window.setTimeout(() => {
      setSearchParams(
        (previous) => {
          const next = new URLSearchParams(previous);
          if (searchDraft) next.set('siteSearch', searchDraft);
          else next.delete('siteSearch');
          return next;
        },
        { replace: true },
      );
    }, 300);
    return () => window.clearTimeout(timer);
  }, [searchDraft, committedSearch, setSearchParams]);

  const keyword = committedSearch.trim().toLowerCase();
  const filteredSites = useMemo(() => {
    if (!keyword) return sites;
    return sites.filter((site) =>
      [String(site.id), site.name, site.platform, site.baseUrl].some((value) =>
        value.toLowerCase().includes(keyword),
      ),
    );
  }, [sites, keyword]);

  const selectedSite = drawerSiteId !== null
    ? sites.find((site) => site.id === drawerSiteId)
    : undefined;

  // A new keyword means a new result set, so paging restarts at the first page.
  useEffect(() => {
    setPage(1);
  }, [keyword]);

  const pageCount = Math.max(1, Math.ceil(filteredSites.length / PAGE_SIZE));
  const safePage = Math.min(page, pageCount);

  const toggleSiteMutation = useMutation({
    mutationFn: (site: Site) =>
      api.updateSite(site.id, {
        name: site.name,
        platform: site.platform,
        baseUrl: site.baseUrl,
        enabled: !site.enabled,
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  // FR-UX-005: disabling one site removes every account and upstream key below it
  // from routing, so it gets the same consequence-first confirmation as batch disable.
  const toggleSite = (site: Site) => {
    if (!site.enabled) {
      toggleSiteMutation.mutate(site);
      return;
    }
    modal.confirm({
      title: t('site.disable.title', { name: site.name }),
      content: t('site.disable.content', {
        accounts: site.accounts === undefined ? DASH : formatNumber(site.accounts, locale),
      }),
      okText: t('common:action.disable'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: () => toggleSiteMutation.mutateAsync(site),
    });
  };

  const invalidateAfterSync = () => {
    queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.syncJobs });
    queryClient.invalidateQueries({ queryKey: ['token-models'] });
    queryClient.invalidateQueries({ queryKey: ['account-tokens'] });
  };

  const syncAllMutation = useMutation({
    mutationFn: () => api.syncAll(),
    onSuccess: (result) => {
      setLastSync(result);
      invalidateAfterSync();
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const siteSyncMutation = useMutation({
    mutationFn: (siteId: number) => api.syncSite(siteId),
    onSuccess: (result) => {
      setLastSync(result);
      invalidateAfterSync();
    },
    onError: (error) => {
      message.error(errorToastText(error));
    },
  });

  const openSite = (siteId: number) => {
    setSearchParams((previous) => {
      const next = new URLSearchParams(previous);
      next.set('site', String(siteId));
      return next;
    });
  };

  const closeSite = () => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        next.delete('site');
        return next;
      },
      { replace: true },
    );
  };

  const clearSearch = () => {
    setSearchDraft('');
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        next.delete('siteSearch');
        return next;
      },
      { replace: true },
    );
  };

  const openCreate = () => {
    setEditingSite(null);
    setFormOpen(true);
  };

  const openEdit = (site: Site) => {
    setEditingSite(site);
    setFormOpen(true);
  };

  const closeForm = () => {
    setFormOpen(false);
    setEditingSite(null);
  };

  const syncPending = syncAllMutation.isPending || siteSyncMutation.isPending;

  const selectedSites = sites.filter((site) => selectedIds.includes(site.id));

  // FR-UX-011: batch writes reuse the single-site endpoint one by one, so every
  // item reports its own outcome; nothing is aggregated on the server.
  const runBatch = async (enabled: boolean, targets: Site[]) => {
    if (targets.length === 0 || batchPending) return;
    setBatchPending(true);
    setBatchReport(null);
    const failed: { name: string; reason: string }[] = [];
    let succeeded = 0;
    for (const site of targets) {
      try {
        await api.updateSite(site.id, {
          name: site.name,
          platform: site.platform,
          baseUrl: site.baseUrl,
          enabled,
        });
        succeeded += 1;
      } catch (error) {
        failed.push({ name: site.name, reason: errorToastText(error) });
      }
    }
    await queryClient.invalidateQueries({ queryKey: upstreamQueryKeys.sites });
    setBatchReport({ enabled, succeeded, failed });
    setSelectedIds([]);
    setBatchPending(false);
  };

  const confirmBatchDisable = () => {
    if (selectedSites.length === 0) return;
    modal.confirm({
      title: t('page.batch.disableTitle', { count: selectedSites.length }),
      content: t('page.batch.disableContent', { count: selectedSites.length }),
      okText: t('common:action.disable'),
      cancelText: t('common:action.cancel'),
      okButtonProps: { danger: true },
      onOk: () => runBatch(false, selectedSites),
    });
  };

  const columns: TableColumnsType<Site> = [
    {
      title: t('common:field.name'),
      key: 'name',
      // FR-UX-013: columns whose content has a fixed size (tag, counter, amount,
      // timestamp, action group) declare a pixel width; the name and the base URL stay
      // width-less and share what is left, eliding with the full value on hover.
      // FR-UX-019: `scroll.x` on the table keeps that leftover above zero on narrow
      // windows — without it a fixed layout collapses these two columns to 0px.
      ellipsis: true,
      sorter: (left, right) => left.name.localeCompare(right.name, locale),
      render: (_, site) => (
        // The cell truncates long names; the tooltip keeps the full name reachable.
        // FR-UI-012: the name opens the site's key page (one click to the keys).
        <Tooltip title={site.name}>
          <Typography.Link onClick={() => navigate(`/upstream/sites/${site.id}`)}>
            {site.name}
          </Typography.Link>
        </Tooltip>
      ),
    },
    {
      title: t('site.table.platform'),
      dataIndex: 'platform',
      key: 'platform',
      // FR-UX-013: fixed-format content gets a pixel width that fits it; a percentage
      // shrinks below the tag on a narrow window and clips it.
      width: 94,
      ellipsis: true,
      sorter: (left, right) => left.platform.localeCompare(right.platform, locale),
      render: (value: string) => <Tag color={platformTagColor(value)}>{value}</Tag>,
    },
    {
      title: t('site.table.baseUrl'),
      dataIndex: 'baseUrl',
      key: 'baseUrl',
      // FR-FE-009: no declared width, so the fixed layout splits the remaining space
      // between the name and the base URL and the table still fills the card.
      // FR-UX-013: the text itself elides with the full value on hover and one-click
      // copy, so the cell must not clip the copy button the way a cell-level ellipsis would.
      render: (value: string) => (
        // FR-UX-013: long text is elided with the full value on hover and one-click copy.
        <Typography.Text
          ellipsis={{ tooltip: value }}
          copyable={{
            text: value,
            tooltips: [t('common:action.copy'), t('common:action.copied')],
          }}
        >
          {value}
        </Typography.Text>
      ),
    },
    {
      title: t('site.table.accounts'),
      dataIndex: 'accounts',
      key: 'accounts',
      width: 84,
      align: 'right',
      // FR-UX-013 / AGENTS §3.1: an absent account count is unknown, never zero,
      // so unknown rows sort last instead of pretending to be the smallest value.
      sorter: (left, right) => {
        const leftKnown = typeof left.accounts === 'number';
        const rightKnown = typeof right.accounts === 'number';
        if (!leftKnown || !rightKnown) return Number(rightKnown) - Number(leftKnown);
        return (left.accounts ?? 0) - (right.accounts ?? 0);
      },
      render: (value: number | undefined) => formatNumber(value, locale),
    },
    {
      // FR-UI-012: site-level upstream amounts; unknown is a dash, never 0.
      title: (
        <Tooltip title={t('site.table.balanceHint')}>
          <Typography.Text type="secondary">{t('site.table.balance')}</Typography.Text>
        </Tooltip>
      ),
      dataIndex: 'balance',
      key: 'balance',
      width: 96,
      align: 'right',
      ellipsis: true,
      sorter: (left, right) => compareAmounts(left.balance, right.balance),
      render: (value: string | null | undefined) => formatUsd(value, locale),
    },
    {
      title: (
        <Tooltip title={t('site.table.todayCostHint')}>
          <Typography.Text type="secondary">{t('site.table.todayCost')}</Typography.Text>
        </Tooltip>
      ),
      dataIndex: 'todayCost',
      key: 'todayCost',
      width: 96,
      align: 'right',
      ellipsis: true,
      sorter: (left, right) => compareAmounts(left.todayCost, right.todayCost),
      render: (value: string | null | undefined) => formatUsd(value, locale),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 116,
      render: (_, site) => {
        const state = toggleBusinessState(site.enabled);
        const pending = toggleSiteMutation.isPending && toggleSiteMutation.variables?.id === site.id;
        return (
          <Space size="small" align="center">
            <Tag color={businessColor(state)}>{businessLabel(state)}</Tag>
            <Switch
              checked={site.enabled}
              loading={pending}
              disabled={pending}
              onChange={() => toggleSite(site)}
              aria-label={t('site.table.toggleAria', { name: site.name })}
            />
          </Space>
        );
      },
    },
    {
      title: t('common:field.createdAt'),
      dataIndex: 'createdAt',
      key: 'createdAt',
      // FR-UX-013: a timestamp is fixed-format text, so it gets a pixel width that
      // fits "YYYY/MM/DD HH:mm:ss" instead of a percentage that clips it.
      width: 144,
      sorter: (left, right) =>
        new Date(left.createdAt).getTime() - new Date(right.createdAt).getTime(),
      // FR-UX-013: one row per record, so a timestamp never wraps into two lines.
      render: (value: string) => {
        const text = formatDateTime(value, locale, timeZone);
        return <Typography.Text ellipsis={{ tooltip: text }}>{text}</Typography.Text>;
      },
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      // FR-UX-013: the action group needs the full label plus both icon buttons; a
      // percentage width shrinks below "查看 Key" and clips it.
      width: 172,
      // The action labels must never break mid-word into two lines.
      ellipsis: true,
      // FR-UX-011: the two frequent actions stay visible; edit and the destructive
      // delete move into one overflow menu so the column no longer wraps.
      render: (_, site) => {
        const syncing = siteSyncMutation.isPending && siteSyncMutation.variables === site.id;
        return (
          <Space size={4} align="center">
            {/* FR-UI-012: the key list is the site's main content and lives on its own
                page, so the primary action opens that page instead of a drawer stack.
                FR-UX-020: a link button keeps a real focus target and a stable hit area. */}
            <Button
              type="link"
              size="small"
              onClick={() => navigate(`/upstream/sites/${site.id}`)}
            >
              {t('sitePage.viewKeys')}
            </Button>
            {/* Icon-only buttons keep the column narrow; the label stays reachable
                through the tooltip and the aria-label. */}
            <Tooltip title={t('common:action.sync')}>
              <Button
                type="text"
                size="small"
                icon={<SyncOutlined />}
                loading={syncing}
                disabled={syncPending}
                aria-label={t('common:action.sync')}
                onClick={() => {
                  setLastSync(null);
                  siteSyncMutation.mutate(site.id);
                }}
              />
            </Tooltip>
            <Dropdown
              trigger={['click']}
              menu={{
                items: [
                  {
                    key: 'details',
                    label: t('common:action.details'),
                    onClick: () => openSite(site.id),
                  },
                  {
                    key: 'edit',
                    label: t('common:action.edit'),
                    onClick: () => openEdit(site),
                  },
                  {
                    key: 'delete',
                    label: t('common:action.delete'),
                    danger: true,
                    onClick: () => setDeletingSite(site),
                  },
                ],
              }}
            >
              <Button
                type="text"
                size="small"
                icon={<MoreOutlined />}
                aria-label={t('site.table.moreActions', { name: site.name })}
              />
            </Dropdown>
          </Space>
        );
      },
    },
  ];

  const tableEmpty = sitesQuery.isLoading ? (
    <Skeleton active paragraph={{ rows: 3 }} />
  ) : sites.length === 0 ? (
    <Empty
      description={
        <Space direction="vertical" size={2} align="center">
          <Typography.Text strong>{t('page.empty.title')}</Typography.Text>
          <Typography.Text type="secondary">{t('page.empty.description')}</Typography.Text>
        </Space>
      }
    >
      <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
        {t('page.empty.action')}
      </Button>
    </Empty>
  ) : (
    <Empty
      description={
        <Space direction="vertical" size={2} align="center">
          <Typography.Text strong>{t('page.noMatch.title')}</Typography.Text>
          <Typography.Text type="secondary">{t('page.noMatch.description')}</Typography.Text>
        </Space>
      }
    >
      <Button onClick={clearSearch}>{t('common:action.clearFilters')}</Button>
    </Empty>
  );

  const enabledSites = sites.filter((site) => site.enabled).length;
  // Unknown is never zero (AGENTS §3.1): one site without an account count hides the sum.
  const accountsKnown = sites.every((site) => typeof site.accounts === 'number');
  const accountTotal = accountsKnown
    ? sites.reduce((total, site) => total + (site.accounts ?? 0), 0)
    : null;
  const loadFailed = sitesQuery.isError && !sitesQuery.data;
  const statsReady = sitesQuery.data !== undefined;
  const pageState = sites.length === 0 ? null : enabledSites > 0 ? 'available' : 'disabled';
  const troubleshootAction: ReactNode = (
    <Button size="small" onClick={() => navigate('/runtime')}>
      {t('page.error.troubleshoot')}
    </Button>
  );

  const summaryCards = [
    {
      key: 'total',
      label: t('page.summary.total'),
      hint: t('page.summary.totalHint'),
      value: statsReady ? formatNumber(sites.length, locale) : DASH,
      loading: sitesQuery.isLoading,
    },
    {
      key: 'enabled',
      label: t('page.summary.enabled'),
      hint: t('page.summary.enabledHint'),
      value: statsReady ? formatNumber(enabledSites, locale) : DASH,
      loading: sitesQuery.isLoading,
    },
    {
      key: 'accounts',
      label: t('page.summary.accounts'),
      hint: t('page.summary.accountsHint'),
      value: statsReady ? formatNumber(accountTotal, locale) : DASH,
      loading: sitesQuery.isLoading,
    },
    {
      key: 'syncFailed',
      label: t('page.summary.syncFailed'),
      hint: t('page.summary.syncFailedHint'),
      value: syncFailed === null ? DASH : formatNumber(syncFailed, locale),
      loading: syncJobsQuery.isLoading,
    },
  ];

  return (
    <Flex vertical gap="middle">
      <Flex justify="space-between" align="flex-start" wrap gap="middle">
        <Space direction="vertical" size={0}>
          <Space size="small" align="center">
            <Typography.Title level={2}>{t('page.title')}</Typography.Title>
            {/* FR-UX-001: the header carries the page-level state next to the title. */}
            {pageState ? (
              <Tag color={businessColor(pageState)}>{businessLabel(pageState)}</Tag>
            ) : null}
          </Space>
          <Typography.Text type="secondary">{t('page.subtitle')}</Typography.Text>
        </Space>
        <Space wrap>
          <Button
            icon={<SyncOutlined />}
            loading={syncAllMutation.isPending}
            disabled={syncPending}
            onClick={() => {
              setLastSync(null);
              syncAllMutation.mutate();
            }}
          >
            {t('page.syncAll')}
          </Button>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t('page.createSite')}
          </Button>
        </Space>
      </Flex>

      <Row gutter={[12, 12]}>
        {summaryCards.map((card) => (
          <Col key={card.key} xs={12} md={6}>
            <Card size="small">
              <Statistic
                title={
                  <Tooltip title={card.hint}>
                    <Typography.Text type="secondary">{card.label}</Typography.Text>
                  </Tooltip>
                }
                value={card.value}
                loading={card.loading}
              />
            </Card>
          </Col>
        ))}
      </Row>

      {lastSync ? <SyncResultAlert result={lastSync} onClose={() => setLastSync(null)} /> : null}
      {sitesQuery.isError && !loadFailed ? (
        <ErrorAlert
          error={sitesQuery.error}
          onRetry={() => sitesQuery.refetch()}
          troubleshoot={troubleshootAction}
        />
      ) : null}

      {loadFailed ? (
        <ErrorAlert
          error={sitesQuery.error}
          onRetry={() => sitesQuery.refetch()}
          troubleshoot={troubleshootAction}
        />
      ) : (
        <Card>
          {/* FR-FE-006: Flex (block-level) instead of Space (inline-flex) so the table
              stretches to the full card width instead of shrinking to its content. */}
          <Flex vertical gap="middle">
            <Row gutter={[12, 12]} align="middle">
              <Col xs={24} md={16}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  value={searchDraft}
                  onChange={(event) => setSearchDraft(event.target.value)}
                  placeholder={t('page.searchPlaceholder')}
                  aria-label={t('page.searchLabel')}
                />
              </Col>
              <Col xs={24} md={8}>
                <Flex justify="flex-end">
                  {committedSearch ? (
                    <Button onClick={clearSearch}>{t('common:action.clearFilters')}</Button>
                  ) : null}
                </Flex>
              </Col>
            </Row>

            {selectedSites.length > 0 ? (
              <Card size="small">
                <Flex justify="space-between" align="center" wrap gap="small">
                  <Typography.Text strong>
                    {t('page.batch.selected', { count: selectedSites.length })}
                  </Typography.Text>
                  <Space wrap>
                    <Button
                      loading={batchPending}
                      onClick={() => void runBatch(true, selectedSites)}
                    >
                      {t('common:action.enable')}
                    </Button>
                    <Button danger loading={batchPending} onClick={confirmBatchDisable}>
                      {t('common:action.disable')}
                    </Button>
                    <Button disabled={batchPending} onClick={() => setSelectedIds([])}>
                      {t('page.batch.clear')}
                    </Button>
                  </Space>
                </Flex>
              </Card>
            ) : null}

            {batchReport ? (
              <Alert
                type={batchReport.failed.length > 0 ? 'warning' : 'success'}
                showIcon
                closable
                onClose={() => setBatchReport(null)}
                message={t('page.batch.resultTitle')}
                description={
                  <Space direction="vertical" size={2}>
                    <Typography.Text>
                      {t('page.batch.resultSummary', {
                        succeeded: batchReport.succeeded,
                        failed: batchReport.failed.length,
                      })}
                    </Typography.Text>
                    {batchReport.failed.map((item, index) => (
                      <Typography.Text key={`${item.name}-${index}`}>
                        {t('page.batch.resultItem', { name: item.name, reason: item.reason })}
                      </Typography.Text>
                    ))}
                  </Space>
                }
              />
            ) : null}

            <Table<Site>
              rowKey="id"
              size="middle"
              // FR-FE-009: a fixed layout makes the declared widths authoritative and
              // lets the table stretch to the full card width instead of stopping at
              // the sum of its columns.
              // FR-UX-019: scroll.x is the floor under the fixed layout — the declared
              // widths plus the selection column sum to 826px, and below that the
              // width-less name and base URL columns collapse to 0px instead of the
              // table scrolling. It stays under the 1110px the card has at 1440, so a
              // wide window keeps the full table without a scrollbar.
              tableLayout="fixed"
              scroll={{ x: 1040 }}
              columns={columns}
              dataSource={filteredSites}
              loading={sitesQuery.isFetching && sitesQuery.data !== undefined}
              sticky
              rowSelection={{
                selectedRowKeys: selectedIds,
                onChange: (keys) => setSelectedIds(keys.map((key) => Number(key))),
                getCheckboxProps: (site) => ({
                  title: t('page.batch.selectRow', { name: site.name }),
                }),
              }}
              pagination={
                filteredSites.length > 0
                  ? {
                      current: safePage,
                      pageSize: PAGE_SIZE,
                      total: filteredSites.length,
                      showSizeChanger: false,
                      showTotal: (total) => t('common:table.total', { total }),
                      onChange: (next) => setPage(next),
                    }
                  : false
              }
              locale={{ emptyText: tableEmpty }}
            />
          </Flex>
        </Card>
      )}

      <SiteFormModal open={formOpen} site={editingSite} onClose={closeForm} />
      <SiteDeleteModal
        open={deletingSite !== null}
        site={deletingSite}
        onClose={() => setDeletingSite(null)}
        onDeleted={(siteId) => {
          if (drawerSiteId === siteId) closeSite();
        }}
      />
      <SiteDetailDrawer
        open={drawerSiteId !== null}
        site={selectedSite}
        loading={sitesQuery.isLoading}
        loadError={sitesQuery.isError && !sitesQuery.data ? sitesQuery.error : undefined}
        onRetry={() => sitesQuery.refetch()}
        onClose={closeSite}
      />
    </Flex>
  );
}