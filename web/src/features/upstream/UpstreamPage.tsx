import { useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import {
  Alert,
  App,
  Button,
  Col,
  ConfigProvider,
  Divider,
  Dropdown,
  Empty,
  Flex,
  Input,
  InputNumber,
  Row,
  Select,
  Skeleton,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { MoreOutlined, PlusOutlined, ReloadOutlined, SearchOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { api } from '@/api/endpoints';
import type { Site, SyncResponse } from '@/api/types';
import {
  DASH,
  formatDateTime,
  formatNumber,
  formatShortTime,
  formatUsd,
} from '@/lib/format';
import { businessColor, businessLabel, toggleBusinessState } from '@/lib/status';
import { useRuntime } from '@/app/runtime';
import { useTheme } from '@/app/theme';
import { PageToolbar } from '@/app/page-toolbar';
import { useColumnSettings } from '@/components/useColumnSettings';
import { MetricCard } from '../cost/report-parts';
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

// FR-FE-009: paging and sorting stay inside the page; the site list is small
// enough that the browser can do both without a server round trip.
const PAGE_SIZES = [10, 20, 50, 100] as const;
const DEFAULT_PAGE_SIZE = 10;

// FR-UX-019: the table body is the only scroll container of this page. Its height is
// measured from the flex box that owns the remaining vertical space, so the stat bar
// above and the pagination footer below never leave the viewport.
type SortState = { columnKey?: string; order?: 'ascend' | 'descend' };

// Ordering only: amounts stay decimal strings for display, and unknown values sort
// last instead of pretending to be the smallest amount (AGENTS §3.1).
function compareAmounts(left: string | null | undefined, right: string | null | undefined): number {
  const leftKnown = typeof left === 'string' && left !== '';
  const rightKnown = typeof right === 'string' && right !== '';
  if (!leftKnown || !rightKnown) return Number(rightKnown) - Number(leftKnown);
  return Number(left) - Number(right);
}

// FR-UX-022 / AGENTS §3.2: the amount is never re-parsed or rounded — only its emphasis
// is split, so the integer part reads first and the fraction stops competing with it.
// Unknown ("—") and bound values ("<$0.000001") keep their exact text.
// DEC-018: the two amount columns carry different inks (balance stays in the body ink,
// today's cost uses the accent), and a real zero drops to the muted ink so it stops
// competing with the values that need attention (DEC-013).
function MoneyAmount({ text, tone }: { text: string; tone: 'balance' | 'cost' }) {
  const parts = /^([^.]*)(\.\d+)$/.exec(text);
  if (!parts) return <span className="mh-dp-numeric">{text}</span>;
  const zero = !/[1-9]/.test(text);
  const integerClass = zero
    ? 'font-semibold text-muted'
    : tone === 'cost'
      ? 'font-semibold text-accent'
      : 'font-semibold';
  const fractionClass = zero ? 'text-muted' : tone === 'cost' ? 'text-accent' : 'text-muted';
  return (
    <span className="mh-dp-numeric">
      <span className={integerClass}>{parts[1]}</span>
      <span className={fractionClass}>{parts[2]}</span>
    </span>
  );
}

export default function UpstreamPage() {
  const { t, i18n } = useTranslation(['upstream', 'common']);
  const locale = upstreamLocale(i18n.resolvedLanguage ?? i18n.language);
  const { timeZone } = useRuntime();
  const { tokens } = useTheme();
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
  const [pageSize, setPageSize] = useState<number>(DEFAULT_PAGE_SIZE);
  const [jumpDraft, setJumpDraft] = useState('');
  // FR-FE-009: sorting is applied to the whole filtered list before paging, so a sort
  // never reorders only the rows of the current page.
  const [sort, setSort] = useState<SortState>({});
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
  }, []);

  const committedSearch = searchParams.get('siteSearch') ?? '';
  const siteParam = searchParams.get('site');
  const drawerSiteId = siteParam && /^\d+$/.test(siteParam) ? Number(siteParam) : null;
  // FR-UX-019: the quick filters are addressable too, next to the existing deep links.
  const platformFilter = searchParams.get('platform')?.trim() || undefined;
  const stateFilter =
    searchParams.get('state') === 'enabled' || searchParams.get('state') === 'disabled'
      ? searchParams.get('state')
      : undefined;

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
    const byKeyword = keyword
      ? sites.filter((site) =>
          [String(site.id), site.name, site.platform, site.baseUrl].some((value) =>
            value.toLowerCase().includes(keyword),
          ),
        )
      : sites;
    return byKeyword.filter((site) => {
      if (platformFilter && site.platform !== platformFilter) return false;
      if (stateFilter === 'enabled' && !site.enabled) return false;
      if (stateFilter === 'disabled' && site.enabled) return false;
      return true;
    });
  }, [sites, keyword, platformFilter, stateFilter]);

  const selectedSite = drawerSiteId !== null
    ? sites.find((site) => site.id === drawerSiteId)
    : undefined;

  // A new keyword or quick filter means a new result set, so paging restarts at page one.
  useEffect(() => {
    setPage(1);
  }, [keyword, platformFilter, stateFilter, pageSize]);

  useEffect(() => {
    setJumpDraft('');
  }, [page, pageSize]);

  const comparators: Record<string, (left: Site, right: Site) => number> = {
    name: (left, right) => left.name.localeCompare(right.name, locale),
    platform: (left, right) => left.platform.localeCompare(right.platform, locale),
    // FR-UX-013 / AGENTS §3.1: an absent account count is unknown, never zero,
    // so unknown rows sort last instead of pretending to be the smallest value.
    accounts: (left, right) => {
      const leftKnown = typeof left.accounts === 'number';
      const rightKnown = typeof right.accounts === 'number';
      if (!leftKnown || !rightKnown) return Number(rightKnown) - Number(leftKnown);
      return (left.accounts ?? 0) - (right.accounts ?? 0);
    },
    balance: (left, right) => compareAmounts(left.balance, right.balance),
    todayCost: (left, right) => compareAmounts(left.todayCost, right.todayCost),
    // DEC-018: an unknown snapshot time sorts last, like every other unknown value.
    snapshotSyncedAt: (left, right) => {
      const leftValue = left.snapshotSyncedAt;
      const rightValue = right.snapshotSyncedAt;
      const leftKnown = typeof leftValue === 'string' && leftValue !== '';
      const rightKnown = typeof rightValue === 'string' && rightValue !== '';
      if (!leftKnown || !rightKnown) return Number(rightKnown) - Number(leftKnown);
      return new Date(leftValue).getTime() - new Date(rightValue).getTime();
    },
    createdAt: (left, right) =>
      new Date(left.createdAt).getTime() - new Date(right.createdAt).getTime(),
  };

  const comparator = sort.columnKey ? comparators[sort.columnKey] : undefined;
  const sortedSites = (() => {
    if (!comparator || !sort.order) return filteredSites;
    const copy = [...filteredSites];
    copy.sort(comparator);
    if (sort.order === 'descend') copy.reverse();
    return copy;
  })();

  const total = filteredSites.length;
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, pageCount);
  const pageSites = sortedSites.slice((safePage - 1) * pageSize, safePage * pageSize);
  const rangeStart = total > 0 ? (safePage - 1) * pageSize + 1 : 0;
  const rangeEnd = total > 0 ? Math.min(safePage * pageSize, total) : 0;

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

  const applyFilters = (patch: Record<string, string | undefined>) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        for (const [key, value] of Object.entries(patch)) {
          if (value === undefined || value === '') next.delete(key);
          else next.set(key, value);
        }
        return next;
      },
      { replace: true },
    );
  };

  const clearSearch = () => {
    setSearchDraft('');
    applyFilters({ siteSearch: undefined });
  };

  const clearFilters = () => {
    setSearchDraft('');
    applyFilters({ siteSearch: undefined, platform: undefined, state: undefined });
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
  const busy = sitesQuery.isFetching || syncJobsQuery.isFetching;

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

  const refresh = async () => {
    const [sitesResult, jobsResult] = await Promise.all([
      sitesQuery.refetch(),
      syncJobsQuery.refetch(),
    ]);
    // FR-UX-004: a failed refresh is reported by the error banner below; the toast only
    // confirms success so one event never shows on two feedback levels.
    if (!sitesResult.error && !jobsResult.error) {
      message.success(t('common:message.refreshSuccess'));
    }
  };

  const sortOrderOf = (key: string) => (sort.columnKey === key ? sort.order ?? null : null);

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
      sorter: comparators.name,
      sortOrder: sortOrderOf('name'),
      render: (_, site) => (
        // FR-UX-013: the list shows the name only; the identifier stays reachable through
        // the site drawer (?site=<id>) instead of spending a second line on every row.
        // FR-UI-012: the name opens the site's key page (one click to the keys).
        <span className="mh-dp-wrap">
          <Tooltip title={site.name}>
            <Typography.Link onClick={() => navigate(`/upstream/sites/${site.id}`)}>
              {site.name}
            </Typography.Link>
          </Tooltip>
        </span>
      ),
    },
    {
      title: t('site.table.platform'),
      dataIndex: 'platform',
      key: 'platform',
      // FR-UX-013: fixed-format content gets a pixel width that fits it; a percentage
      // shrinks below the mark on a narrow window and clips it.
      width: 110,
      ellipsis: true,
      sorter: comparators.platform,
      sortOrder: sortOrderOf('platform'),
      render: (value: string) => (
        <span className="mh-dp-wrap" title={value}>
          <span className="mh-dp-mark" aria-hidden="true">
            {value.trim().slice(0, 1).toUpperCase()}
          </span>{' '}
          {value}
        </span>
      ),
    },
    {
      title: t('site.table.baseUrl'),
      dataIndex: 'baseUrl',
      key: 'baseUrl',
      // FR-FE-009: no declared width, so the fixed layout splits the remaining space
      // between the name and the base URL and the table still fills the panel.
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
      width: 80,
      align: 'right',
      sorter: comparators.accounts,
      sortOrder: sortOrderOf('accounts'),
      render: (value: number | undefined) => (
        // FR-UX-013 / AGENTS §3.1: an absent account count is unknown, never zero.
        <span className="mh-dp-numeric">{formatNumber(value, locale)}</span>
      ),
    },
    {
      // FR-UI-012: site-level upstream amounts; unknown is a dash, never 0.
      title: (
        <Tooltip title={t('site.table.balanceHint')}>
          <span>{t('site.table.balanceWithUnit')}</span>
        </Tooltip>
      ),
      dataIndex: 'balance',
      key: 'balance',
      width: 108,
      align: 'right',
      ellipsis: true,
      sorter: comparators.balance,
      sortOrder: sortOrderOf('balance'),
      render: (value: string | null | undefined) => (
        <MoneyAmount text={formatUsd(value, locale)} tone="balance" />
      ),
    },
    {
      title: (
        <Tooltip title={t('site.table.todayCostHint')}>
          <span>{t('site.table.todayCostWithUnit')}</span>
        </Tooltip>
      ),
      dataIndex: 'todayCost',
      key: 'todayCost',
      width: 116,
      align: 'right',
      ellipsis: true,
      sorter: comparators.todayCost,
      sortOrder: sortOrderOf('todayCost'),
      render: (value: string | null | undefined) => (
        <MoneyAmount text={formatUsd(value, locale)} tone="cost" />
      ),
    },
    {
      // DEC-018: balance and today's cost come from the same upstream management snapshot,
      // so the list shows when that snapshot was taken instead of leaving the reader to guess.
      title: (
        <Tooltip title={t('site.table.snapshotAtHint')}>
          <span>{t('site.table.snapshotAt')}</span>
        </Tooltip>
      ),
      dataIndex: 'snapshotSyncedAt',
      key: 'snapshotSyncedAt',
      width: 136,
      sorter: comparators.snapshotSyncedAt,
      sortOrder: sortOrderOf('snapshotSyncedAt'),
      render: (value: string | null | undefined) =>
        value ? (
          <time className="mh-dp-time" dateTime={value}>
            {formatDateTime(value, locale, timeZone)}
          </time>
        ) : (
          <span className="mh-dp-numeric">{DASH}</span>
        ),
    },
    {
      title: t('common:field.status'),
      key: 'status',
      width: 118,
      render: (_, site) => {
        const state = toggleBusinessState(site.enabled);
        const pending = toggleSiteMutation.isPending && toggleSiteMutation.variables?.id === site.id;
        return (
          <Space size="small" align="center">
            {/* FR-UX-019 / FR-PAL-012: the state word is always present, so the tag colour
                is never the only carrier of the state. */}
            <Tag color={businessColor(state)} className="m-0">
              {businessLabel(state)}
            </Tag>
            <Switch
              size="small"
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
      // fits it instead of a percentage that clips it. The full business-time-zone
      // shape is one line, so the cell never wraps into two lines.
      width: 136,
      sorter: comparators.createdAt,
      sortOrder: sortOrderOf('createdAt'),
      render: (value: string) => (
        <time className="mh-dp-time" dateTime={value}>
          {formatDateTime(value, locale, timeZone)}
        </time>
      ),
    },
    {
      title: t('common:field.actions'),
      key: 'actions',
      // FR-UX-013: the action group needs the full label plus both icon buttons; a
      // percentage width shrinks below "查看 Key" and clips it.
      width: 158,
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

  const siteColumns = useColumnSettings<Site>('upstream-sites', columns);

  const tableEmpty = sitesQuery.isLoading ? (
    <Skeleton active paragraph={{ rows: 3 }} />
  ) : sites.length === 0 ? (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Space direction="vertical" size={2} align="center">
          <Typography.Text strong>{t('page.empty.title')}</Typography.Text>
          <Typography.Text type="secondary">{t('page.empty.description')}</Typography.Text>
        </Space>
      }
    >
      <Button type="primary" size="small" icon={<PlusOutlined />} onClick={openCreate}>
        {t('page.empty.action')}
      </Button>
    </Empty>
  ) : (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <Space direction="vertical" size={2} align="center">
          <Typography.Text strong>{t('page.noMatch.title')}</Typography.Text>
          <Typography.Text type="secondary">{t('page.noMatch.description')}</Typography.Text>
        </Space>
      }
    >
      <Button size="small" onClick={clearFilters}>
        {t('common:action.clearFilters')}
      </Button>
    </Empty>
  );

  const enabledSites = sites.filter((site) => site.enabled).length;
  // Unknown is never zero (AGENTS §3.1): one site without an account count hides the sum.
  const accountsKnown = sites.every((site) => typeof site.accounts === 'number');
  const accountTotal = accountsKnown
    ? sites.reduce((total, site) => total + (site.accounts ?? 0), 0)
    : null;
  const statsReady = sitesQuery.data !== undefined;
  const pageState = sites.length === 0 ? null : enabledSites > 0 ? 'available' : 'disabled';
  const troubleshootAction: ReactNode = (
    <Button size="small" onClick={() => navigate('/runtime')}>
      {t('page.error.troubleshoot')}
    </Button>
  );

  const stats = [
    {
      key: 'total',
      label: t('page.summary.total'),
      hint: t('page.summary.totalHint'),
      value: statsReady ? formatNumber(sites.length, locale) : DASH,
      note: statsReady ? t('page.summary.totalNote') : undefined,
    },
    {
      key: 'enabled',
      label: t('page.summary.enabled'),
      hint: t('page.summary.enabledHint'),
      value: statsReady ? formatNumber(enabledSites, locale) : DASH,
      // FR-UX-010: "enabled" must never read as "available", so the card says so in place.
      note: statsReady
        ? t('page.summary.enabledNote', { count: formatNumber(sites.length - enabledSites, locale) })
        : undefined,
    },
    {
      key: 'accounts',
      label: t('page.summary.accounts'),
      hint: t('page.summary.accountsHint'),
      value: statsReady ? formatNumber(accountTotal, locale) : DASH,
      note: statsReady ? t('page.summary.accountsNote', { count: formatNumber(sites.length, locale) }) : undefined,
    },
    {
      key: 'syncFailed',
      label: t('page.summary.syncFailed'),
      hint: t('page.summary.syncFailedHint'),
      value: syncFailed === null ? DASH : formatNumber(syncFailed, locale),
      note: t('page.summary.syncFailedNote'),
    },
  ];

  const updated =
    sitesQuery.dataUpdatedAt > 0
      ? t('page.summary.updated', {
          time: formatShortTime(new Date(sitesQuery.dataUpdatedAt).toISOString(), locale, timeZone),
        })
      : undefined;

  const platformGroups = [...new Set(sites.map((site) => site.platform))]
    .filter((platform) => platform.trim() !== '')
    .sort((left, right) => left.localeCompare(right, locale));

  const quickGroups = [
    {
      key: 'platform',
      label: t('site.table.platform'),
      hint: t('page.quick.platformHint'),
      items: platformGroups.map((platform) => ({
        key: platform,
        label: platform,
        count: sites.filter((site) => site.platform === platform).length,
        active: platformFilter === platform,
        onClick: () =>
          applyFilters({ platform: platformFilter === platform ? undefined : platform }),
      })),
    },
    {
      key: 'state',
      label: t('common:field.status'),
      hint: t('page.quick.stateHint'),
      items: [
        {
          key: 'enabled',
          label: t('common:field.enabled'),
          count: enabledSites,
          active: stateFilter === 'enabled',
          onClick: () =>
            applyFilters({ state: stateFilter === 'enabled' ? undefined : 'enabled' }),
        },
        {
          key: 'disabled',
          label: t('common:field.disabled'),
          count: sites.length - enabledSites,
          active: stateFilter === 'disabled',
          onClick: () =>
            applyFilters({ state: stateFilter === 'disabled' ? undefined : 'disabled' }),
        },
      ],
    },
  ].filter((group) => group.items.length > 0);

  const filterTags: Array<{ key: string; label: string; onClose: () => void }> = [];
  if (committedSearch) {
    filterTags.push({
      key: 'siteSearch',
      label: `${t('page.searchLabel')}: ${committedSearch}`,
      onClose: clearSearch,
    });
  }
  if (platformFilter) {
    filterTags.push({
      key: 'platform',
      label: `${t('site.table.platform')}: ${platformFilter}`,
      onClose: () => applyFilters({ platform: undefined }),
    });
  }
  if (stateFilter) {
    filterTags.push({
      key: 'state',
      label: `${t('common:field.status')}: ${
        stateFilter === 'enabled' ? t('common:field.enabled') : t('common:field.disabled')
      }`,
      onClose: () => applyFilters({ state: undefined }),
    });
  }

  const resultCountLabel = statsReady
    ? t('page.toolbar.count', { count: formatNumber(total, locale) })
    : DASH;

  const goToPage = (target: number) => {
    const parsed = Number.isFinite(target) ? Math.trunc(target) : 1;
    setPage(Math.min(Math.max(1, parsed), pageCount));
  };
  const submitJump = () => {
    const parsed = Number.parseInt(jumpDraft, 10);
    if (Number.isFinite(parsed)) goToPage(parsed);
    else setJumpDraft('');
  };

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

  return (
    <Flex vertical gap="middle" className="mh-dp-page">
      {/* FR-UX-001: the shell breadcrumb already names the page, so the content area starts
          with the filters; the state tag sits in the shell utility bar and the column picker
          and refresh stay with the filters they act on (right end of the filter row). */}
      <PageToolbar>
        {pageState ? <Tag color={businessColor(pageState)}>{businessLabel(pageState)}</Tag> : null}
      </PageToolbar>

      {/* FR-UX-007: the conclusion area comes before the content area; every card reads the
          same query as the table and keeps its definition one hover away. DEC-013: one
          conclusion-card look for the whole console, with a real 0 or an unknown "—" kept
          as a number but pushed into the secondary ink. */}
      <Flex vertical gap={4}>
        <Flex justify="space-between" align="baseline" gap="small">
          <Typography.Text type="secondary">{t('page.summary.title')}</Typography.Text>
          {updated ? <Typography.Text type="secondary">{updated}</Typography.Text> : null}
        </Flex>
        <Row gutter={[8, 8]}>
          {stats.map((stat) => (
            <Col key={stat.key} xs={24} sm={12} lg={6}>
              <MetricCard
                label={stat.label}
                hint={stat.hint}
                value={stat.value}
                note={stat.note}
                loading={sitesQuery.isLoading}
              />
            </Col>
          ))}
        </Row>
      </Flex>

      <section className="mh-dp-filters">
        <div className="mh-dp-toolbar">
          {/* FR-UX-020: antd's unlayered input width beats a Tailwind utility on the input
              itself, so the search box takes the whole filter row and pushes the filters to
              a second line. Sizing a plain wrapper keeps the row to one line. */}
          <div className="w-64 max-w-full">
            <Input
              allowClear
              size="small"
              prefix={<SearchOutlined />}
              value={searchDraft}
              onChange={(event) => setSearchDraft(event.target.value)}
              placeholder={t('page.searchPlaceholder')}
              aria-label={t('page.searchLabel')}
            />
          </div>
          {/* FR-UX-012: the quick filters sit in the filter row they belong to, so the
              panel below is the table alone. */}
          {quickGroups.map((group) => (
            <div key={group.key} className="mh-dp-quickgroup">
              <Tooltip title={group.hint}>
                <span className="mh-dp-quicklabel">{group.label}</span>
              </Tooltip>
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
          <div className="mh-dp-toolbar-right">
            <Tooltip title={t('page.toolbar.countHint')}>
              <span className="mh-dp-count-pill">{resultCountLabel}</span>
            </Tooltip>
            {siteColumns.control}
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={busy}
              disabled={busy}
              onClick={() => void refresh()}
            >
              {t('common:action.refresh')}
            </Button>
            <Button
              size="small"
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
            <Button size="small" type="primary" icon={<PlusOutlined />} onClick={openCreate}>
              {t('page.createSite')}
            </Button>
          </div>
        </div>

        {filterTags.length > 0 && (
          <div className="mh-dp-chips">
            <div className="mh-dp-filter-tags">
              {filterTags.map((tag) => (
                <Tag key={tag.key} closable className="mh-dp-filter-tag" onClose={tag.onClose}>
                  {tag.label}
                </Tag>
              ))}
            </div>
            <Button type="link" size="small" onClick={clearFilters}>
              {t('common:action.clearFilters')}
            </Button>
          </div>
        )}

        {(sitesQuery.isError || lastSync || batchReport) && (
          <Flex vertical gap="small" className="mh-dp-toolbar-errors">
            {sitesQuery.isError ? (
              <ErrorAlert
                error={sitesQuery.error}
                onRetry={() => sitesQuery.refetch()}
                troubleshoot={troubleshootAction}
              />
            ) : null}
            {lastSync ? <SyncResultAlert result={lastSync} onClose={() => setLastSync(null)} /> : null}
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
          </Flex>
        )}
      </section>

      {selectedSites.length > 0 ? (
        <section className="mh-dp-card">
          <Flex justify="space-between" align="center" wrap gap="small">
            <Typography.Text strong>
              {t('page.batch.selected', { count: selectedSites.length })}
            </Typography.Text>
            <Space wrap>
              <Button size="small" loading={batchPending} onClick={() => void runBatch(true, selectedSites)}>
                {t('common:action.enable')}
              </Button>
              <Button size="small" danger loading={batchPending} onClick={confirmBatchDisable}>
                {t('common:action.disable')}
              </Button>
              <Button size="small" disabled={batchPending} onClick={() => setSelectedIds([])}>
                {t('page.batch.clear')}
              </Button>
            </Space>
          </Flex>
        </section>
      ) : null}

      <section className="mh-dp-panel">
        <div className="mh-dp-table-scroll" ref={tableScrollRef}>
          <ConfigProvider theme={tableTheme}>
            <Table<Site>
              className="mh-dp-table"
              rowKey="id"
              size="small"
              // FR-FE-009: a fixed layout makes the declared widths authoritative and
              // lets the table stretch to the full panel width instead of stopping at
              // the sum of its columns.
              // FR-UX-019: scroll.x is the floor under the fixed layout — below it the
              // width-less name and base URL columns collapse to 0px instead of the
              // table scrolling.
              tableLayout="fixed"
              scroll={{ x: 1200, y: tableBodyHeight > 0 ? tableBodyHeight : undefined }}
              columns={siteColumns.columns}
              dataSource={pageSites}
              loading={sitesQuery.isFetching && sitesQuery.data !== undefined}
              rowSelection={{
                selectedRowKeys: selectedIds,
                onChange: (keys) => setSelectedIds(keys.map((key) => Number(key))),
                getCheckboxProps: (site) => ({
                  title: t('page.batch.selectRow', { name: site.name }),
                }),
              }}
              rowClassName={(site) =>
                `mh-dp-row${selectedIds.includes(site.id) ? ' is-checked' : ''}${
                  drawerSiteId === site.id ? ' is-detail' : ''
                }`
              }
              locale={{ emptyText: tableEmpty }}
              onRow={(site) => ({
                tabIndex: 0,
                role: 'button',
                'aria-label': t('site.table.rowLabel', { name: site.name }),
                onClick: (event) => {
                  // FR-UX-020: the row shortcut never hijacks a click that belongs to an
                  // explicit control inside the row (link, switch, checkbox, menu).
                  const target = event.target;
                  if (
                    target instanceof HTMLElement &&
                    target !== event.currentTarget &&
                    target.closest('a,button,input,label,select,textarea')
                  ) {
                    return;
                  }
                  openSite(site.id);
                },
                onKeyDown: (event) => {
                  // FR-UX-020: the row shortcut is keyboard reachable without
                  // hijacking Enter/Space from an explicit control inside the row.
                  if (event.target !== event.currentTarget) return;
                  if (event.key === 'Enter' || event.key === ' ') {
                    event.preventDefault();
                    openSite(site.id);
                  }
                },
              })}
              onChange={(_, __, sorter) => {
                const single = Array.isArray(sorter) ? sorter[0] : sorter;
                setSort({
                  columnKey: single?.columnKey === undefined ? undefined : String(single.columnKey),
                  order: single?.order ?? undefined,
                });
              }}
              pagination={false}
            />
          </ConfigProvider>
          {/* FR-UX-008: an explicit end-of-list marker, so a short list reads as "this is all
              of it" instead of as a table that failed to load more rows. */}
          {pageSites.length > 0 && !sitesQuery.isLoading ? (
            <Divider plain>{t('page.table.endOfList', { count: formatNumber(total, locale) })}</Divider>
          ) : null}
        </div>

        <div className="mh-dp-table-footer">
          <span className="mh-dp-table-footer-summary">
            {total > 0
              ? t('page.footer.summary', {
                  total: formatNumber(total, locale),
                  start: formatNumber(rangeStart, locale),
                  end: formatNumber(rangeEnd, locale),
                })
              : t('page.footer.empty', { total: formatNumber(0, locale) })}
          </span>
          <div className="mh-dp-table-footer-controls">
            <span className="mh-dp-page-size">
              <span>{t('page.footer.pageSizePrefix')}</span>
              <Select<number>
                size="small"
                className="mh-dp-page-size-select"
                value={pageSize}
                aria-label={t('page.footer.pageSizeAria')}
                options={PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
                onChange={(nextSize) => setPageSize(nextSize)}
              />
              <span>{t('page.footer.pageSizeSuffix')}</span>
            </span>
            <span className="mh-dp-page-jump-wrap">
              <span>{t('page.footer.jumpPrefix')}</span>
              <InputNumber
                size="small"
                controls={false}
                className="mh-dp-page-jump"
                min={1}
                max={pageCount}
                value={jumpDraft === '' ? null : Number(jumpDraft)}
                aria-label={t('page.footer.jumpAria')}
                onChange={(value) =>
                  setJumpDraft(value === null || value === undefined ? '' : String(value))
                }
                onPressEnter={submitJump}
              />
              <span>{t('page.footer.jumpSuffix')}</span>
            </span>
            <Button
              size="small"
              disabled={safePage <= 1 || total === 0}
              onClick={() => goToPage(safePage - 1)}
            >
              {t('page.footer.prev')}
            </Button>
            <Button
              size="small"
              disabled={safePage >= pageCount || total === 0}
              onClick={() => goToPage(safePage + 1)}
            >
              {t('page.footer.next')}
            </Button>
            <span className="mh-dp-page-indicator">
              {t('page.footer.pageIndicator', {
                page: formatNumber(safePage, locale),
                pages: formatNumber(pageCount, locale),
              })}
            </span>
          </div>
        </div>
      </section>

      <details className="mh-dp-notes">
        <summary>{t('page.notes.title')}</summary>
        <ul>
          <li>{t('page.notes.click')}</li>
          <li>{t('page.notes.status')}</li>
          <li>{t('page.notes.amounts')}</li>
          <li>{t('page.notes.filters')}</li>
        </ul>
      </details>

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
