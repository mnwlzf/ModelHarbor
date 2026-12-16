// FR-UI-011: runtime overview conclusion cards, recent anomalies and task summary.
// FR-UX-015: first-use checklist stays visible until complete or explicitly dismissed.
// FR-UX-008: loading, error, empty and partial states are represented truthfully.
// FR-I18N-012: the business time zone, not the browser zone, decides "today".

import { useEffect, useState, type ReactNode } from 'react';
import {
  Alert,
  Button,
  Card,
  Chip,
  Separator,
  Skeleton,
  Spinner,
} from '@heroui/react';
import {
  ApiOutlined,
  ArrowRightOutlined,
  CheckCircleOutlined,
  ClockCircleOutlined,
  CloudServerOutlined,
  CloseOutlined,
  DatabaseOutlined,
  DollarOutlined,
  FileTextOutlined,
  PartitionOutlined,
  ReloadOutlined,
  SendOutlined,
  SyncOutlined,
  UserOutlined,
  WarningOutlined,
} from '@ant-design/icons';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { useNavigate } from 'react-router-dom';
import { api } from '@/api/endpoints';
import { useRuntime } from '@/app/runtime';
import { errorText } from '@/lib/errors';
import {
  addDays,
  DASH,
  formatDateTime,
  formatNumber,
  formatPercentFloor,
  formatShortTime,
  formatUsd,
  isoDateTimeInZone,
  todayInZone,
} from '@/lib/format';
import { businessLabel, enumLabel, toggleBusinessState, type BusinessState } from '@/lib/status';

const CHECKLIST_STORAGE_KEY = 'mh.overview.checklist.dismissed';

type StepState = 'done' | 'todo' | 'unknown';

interface ChecklistStep {
  key: string;
  title: string;
  description: string;
  action: string;
  path: string;
  icon: ReactNode;
  state: StepState;
}

interface OverviewCardProps {
  icon: ReactNode;
  title: string;
  description?: string;
  headerAction?: ReactNode;
  footer?: ReactNode;
  children: ReactNode;
}

const BUSINESS_CHIP_COLOR: Record<BusinessState, 'success' | 'warning' | 'danger' | 'default'> = {
  available: 'success',
  pending: 'warning',
  blocked: 'danger',
  disabled: 'default',
};

function BusinessChip({ state }: { state: BusinessState }) {
  return (
    <Chip color={BUSINESS_CHIP_COLOR[state]} variant="soft" size="sm">
      <Chip.Label>{businessLabel(state)}</Chip.Label>
    </Chip>
  );
}

function StepStateChip({
  state,
  labels,
}: {
  state: StepState;
  labels: Record<StepState, string>;
}) {
  const color: 'success' | 'warning' | 'default' =
    state === 'done' ? 'success' : state === 'unknown' ? 'warning' : 'default';
  return (
    <Chip color={color} variant="soft" size="sm">
      <Chip.Label>{labels[state]}</Chip.Label>
    </Chip>
  );
}

function StatRow({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="flex flex-col gap-1">
      {/* FR-UX-019: one line per metric keeps the four overview cards the same height. */}
      <div className="flex items-baseline justify-between gap-3">
        <dt className="text-sm text-muted">{label}</dt>
        <dd className="text-base font-semibold text-foreground">{value}</dd>
      </div>
      {hint ? <span className="text-xs text-muted">{hint}</span> : null}
    </div>
  );
}

function MetricTile({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex flex-col gap-2 border border-border bg-surface-secondary p-4">
      <dt className="text-xs text-muted">{label}</dt>
      <dd className="text-xl font-semibold tracking-tight text-foreground">{value}</dd>
    </div>
  );
}

function StateRow({ label, state }: { label: string; state: BusinessState }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <dt className="text-sm text-muted">{label}</dt>
      <dd>
        <BusinessChip state={state} />
      </dd>
    </div>
  );
}

function LoadingLines({ lines = 3 }: { lines?: number }) {
  return (
    <div className="flex flex-col gap-3" aria-busy="true">
      <Skeleton className="h-8 w-24 rounded-lg" />
      {Array.from({ length: lines }).map((_, index) => (
        <Skeleton key={index} className="h-3 w-full rounded" />
      ))}
    </div>
  );
}

function InlineValue({ loading, value }: { loading: boolean; value: string }) {
  if (loading) return <Skeleton className="h-4 w-16 rounded" />;
  return <span className="text-sm font-medium text-foreground">{value}</span>;
}

function OverviewCard({
  icon,
  title,
  description,
  headerAction,
  footer,
  children,
}: OverviewCardProps) {
  return (
    <Card className="flex h-full flex-col">
      <Card.Header>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 flex-col gap-1">
            <div className="flex items-center gap-2">
              <span className="shrink-0 text-muted" aria-hidden="true">
                {icon}
              </span>
              <Card.Title>{title}</Card.Title>
            </div>
            {description ? <Card.Description>{description}</Card.Description> : null}
          </div>
          {headerAction ? <div className="shrink-0">{headerAction}</div> : null}
        </div>
      </Card.Header>
      <Card.Content className="flex flex-1 flex-col gap-3">{children}</Card.Content>
      {footer ? <Card.Footer>{footer}</Card.Footer> : null}
    </Card>
  );
}

function countStep(loaded: boolean, count: number | null): StepState {
  if (!loaded || count === null) return 'unknown';
  return count > 0 ? 'done' : 'todo';
}

function databaseBusinessState(database: string | undefined): BusinessState | null {
  if (!database) return null;
  if (database === 'ready') return 'available';
  if (database === 'unavailable') return 'blocked';
  return 'pending';
}

function topReasonOf(reasons: Record<string, number>): { reason: string; count: number } | null {
  let best: { reason: string; count: number } | null = null;
  for (const [reason, count] of Object.entries(reasons)) {
    if (!Number.isFinite(count) || count <= 0) continue;
    if (!best || count > best.count) best = { reason, count };
  }
  return best;
}

export default function OverviewPage() {
  const { t, i18n } = useTranslation(['overview', 'common']);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { status, statusLoading, statusError, timeZone } = useRuntime();
  const [refreshing, setRefreshing] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const [checklistCollapsed, setChecklistCollapsed] = useState(false);
  const [checklistDismissed, setChecklistDismissed] = useState<boolean>(() => {
    if (typeof window === 'undefined') return false;
    try {
      return window.localStorage.getItem(CHECKLIST_STORAGE_KEY) === '1';
    } catch {
      return false;
    }
  });

  const locale = i18n.language === 'en-US' ? 'en-US' : 'zh-CN';
  // FR-UI-005: a page left open across business midnight rolls "today" forward.
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, []);
  const today = todayInZone(timeZone, new Date(now));
  const from = isoDateTimeInZone(today, '00:00:00', timeZone);
  const to = isoDateTimeInZone(addDays(today, 1), '00:00:00', timeZone);

  const keySourcesQuery = useQuery({
    queryKey: ['key-sources'],
    queryFn: api.keySources,
  });
  const poolsQuery = useQuery({
    queryKey: ['model-pools', { page: 1, pageSize: 50 }],
    queryFn: () => api.listPools({ page: 1, pageSize: 50 }),
  });
  const routesQuery = useQuery({
    queryKey: ['routes'],
    queryFn: api.listRoutes,
  });
  const keysQuery = useQuery({
    queryKey: ['downstream-keys'],
    queryFn: api.listKeys,
  });
  const schedulerQuery = useQuery({
    queryKey: ['scheduler'],
    queryFn: api.scheduler,
  });
  const requestsTotalQuery = useQuery({
    queryKey: ['requests', 'list', { page: 1, pageSize: 1 }],
    queryFn: () => api.listRequests({ page: 1, pageSize: 1 }),
  });
  const summaryQuery = useQuery({
    queryKey: ['requests', 'summary', { from, to }],
    queryFn: () => api.requestSummary({ from, to }),
  });
  // FR-UI-011: today's amount uses the same combinedActualUsd as /cost. This query is
  // deliberately outside overviewQueries: a billing failure degrades only this card and
  // never blocks the rest of the overview.
  const consumptionQuery = useQuery({
    queryKey: ['consumption', 'overview', { start: today, end: today }],
    queryFn: () => api.consumption({ start: today, end: today }),
    retry: false,
  });

  const refresh = async () => {
    setRefreshing(true);
    try {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['status'] }),
        queryClient.invalidateQueries({ queryKey: ['key-sources'] }),
        queryClient.invalidateQueries({ queryKey: ['model-pools'] }),
        queryClient.invalidateQueries({ queryKey: ['routes'] }),
        queryClient.invalidateQueries({ queryKey: ['downstream-keys'] }),
        queryClient.invalidateQueries({ queryKey: ['requests'] }),
        queryClient.invalidateQueries({ queryKey: ['scheduler'] }),
        queryClient.invalidateQueries({ queryKey: ['consumption', 'overview'] }),
      ]);
    } finally {
      setRefreshing(false);
    }
  };

  const handleRefresh = () => {
    void refresh();
  };

  const dismissChecklist = () => {
    setChecklistDismissed(true);
    try {
      window.localStorage.setItem(CHECKLIST_STORAGE_KEY, '1');
    } catch {
      // Storage may be unavailable; dismissal still applies to this session.
    }
  };

  const sources = keySourcesQuery.data;
  const siteCount = sources ? sources.sites.length : null;
  const enabledSiteCount = sources ? sources.sites.filter((site) => site.enabled).length : null;
  const accounts = sources ? sources.sites.flatMap((site) => site.accounts) : null;
  const accountCount = accounts ? accounts.length : null;
  const enabledAccountCount = accounts ? accounts.filter((account) => account.enabled).length : null;
  const tokens = accounts ? accounts.flatMap((account) => account.tokens) : null;
  const tokenCount = tokens ? tokens.length : null;
  const enabledTokenCount = tokens ? tokens.filter((token) => token.enabled).length : null;
  const syncedModelCount = tokens
    ? tokens.reduce((count, token) => count + token.modelCount, 0)
    : null;

  const pools = poolsQuery.data;
  const poolsTotal = pools ? pools.total : null;
  const poolsReachable = pools ? pools.reachable : null;
  const poolsUnreachable = pools ? pools.unreachable : null;
  const poolsLoadedCount = pools ? pools.models.length : null;
  // FR-UI-011: the pool endpoint caps pageSize at 50; never claim the page is the full set.
  const poolsTruncated = pools ? pools.total > pools.models.length : false;

  const routesData = routesQuery.data;
  const routesTotal = routesData ? routesData.total : null;
  const coolingChannels = routesData
    ? routesData.routes.reduce((count, route) => count + (route.health?.coolingChannels ?? 0), 0)
    : null;

  const keyCount = keysQuery.data ? keysQuery.data.length : null;
  const requestsTotal = requestsTotalQuery.data ? requestsTotalQuery.data.total : null;

  const summary = summaryQuery.data;
  const todayTotal = summary ? summary.total : null;
  const failedCount = summary ? summary.byStatus.failed ?? 0 : null;
  const successRate =
    summary && summary.total > 0
      ? formatPercentFloor(summary.byStatus.succeeded ?? 0, summary.total, locale)
      : DASH;
  const successHint =
    summary && summary.total > 0
      ? t('requests.successRateHint', {
          succeeded: formatNumber(summary.byStatus.succeeded ?? 0, locale),
          total: formatNumber(summary.total, locale),
        })
      : undefined;
  const tokenTotal =
    summary && summary.usageKnown > 0 ? summary.inputTokens + summary.outputTokens : null;
  const tokensValue = formatNumber(tokenTotal, locale);
  const tokensHint =
    summary && summary.total > 0
      ? summary.usageKnown > 0
        ? t('requests.tokensKnown', {
            known: formatNumber(summary.usageKnown, locale),
            total: formatNumber(summary.total, locale),
          })
        : t('requests.tokensUnknown')
      : undefined;
  const durationValue =
    summary && summary.total > 0
      ? t('requests.durationValue', { value: formatNumber(summary.durationMs, locale) })
      : DASH;
  const topReason = summary ? topReasonOf(summary.reasons) : null;

  const statusHealth = databaseBusinessState(status?.database);

  const overviewQueries = [
    keySourcesQuery,
    poolsQuery,
    routesQuery,
    keysQuery,
    schedulerQuery,
    requestsTotalQuery,
    summaryQuery,
  ];
  const failedQueries = overviewQueries.filter((query) => query.isError);
  const hasError = Boolean(statusError) || failedQueries.length > 0;
  const firstError = statusError ?? failedQueries[0]?.error ?? null;
  const allOverviewFailed = failedQueries.length === overviewQueries.length;

  const updatedAt = Math.max(0, ...overviewQueries.map((query) => query.dataUpdatedAt));
  const hasAnyData = overviewQueries.some((query) => query.data !== undefined);
  const updatedLabel =
    hasAnyData && updatedAt > 0
      ? t('header.updatedAt', {
          time: formatShortTime(new Date(updatedAt).toISOString(), locale, timeZone),
        })
      : null;

  const siteState = countStep(keySourcesQuery.isSuccess, siteCount);
  const accountState = countStep(keySourcesQuery.isSuccess, accountCount);
  const modelsDone =
    (keySourcesQuery.isSuccess && syncedModelCount !== null && syncedModelCount > 0) ||
    (poolsQuery.isSuccess && poolsTotal !== null && poolsTotal > 0);
  const syncState: StepState =
    tokenCount !== null && tokenCount > 0 && modelsDone
      ? 'done'
      : keySourcesQuery.isSuccess && poolsQuery.isSuccess
        ? 'todo'
        : 'unknown';
  const routeState = countStep(routesQuery.isSuccess, routesTotal);
  const keyState = countStep(keysQuery.isSuccess, keyCount);
  const callState = countStep(requestsTotalQuery.isSuccess, requestsTotal);

  const checklistSteps: ChecklistStep[] = [
    {
      key: 'site',
      title: t('checklist.steps.site.title'),
      description: t('checklist.steps.site.description'),
      action: t('checklist.steps.site.action'),
      path: '/upstream',
      icon: <CloudServerOutlined />,
      state: siteState,
    },
    {
      key: 'account',
      title: t('checklist.steps.account.title'),
      description: t('checklist.steps.account.description'),
      action: t('checklist.steps.account.action'),
      path: siteCount && sources?.sites[0] ? `/upstream?site=${sources.sites[0].id}` : '/upstream',
      icon: <UserOutlined />,
      state: accountState,
    },
    {
      key: 'sync',
      title: t('checklist.steps.sync.title'),
      description: t('checklist.steps.sync.description'),
      action: t('checklist.steps.sync.action'),
      path: siteCount && sources?.sites[0] ? `/upstream?site=${sources.sites[0].id}` : '/upstream',
      icon: <SyncOutlined />,
      state: syncState,
    },
    {
      key: 'route',
      title: t('checklist.steps.route.title'),
      description: t('checklist.steps.route.description'),
      action: t('checklist.steps.route.action'),
      path: '/runtime',
      icon: <PartitionOutlined />,
      state: routeState,
    },
    {
      key: 'key',
      title: t('checklist.steps.key.title'),
      description: t('checklist.steps.key.description'),
      action: t('checklist.steps.key.action'),
      path: '/keys',
      icon: <ApiOutlined />,
      state: keyState,
    },
    {
      key: 'call',
      title: t('checklist.steps.call.title'),
      description: t('checklist.steps.call.description'),
      action: t('checklist.steps.call.action'),
      path: '/requests',
      icon: <SendOutlined />,
      state: callState,
    },
  ];
  const completedCount = checklistSteps.filter((step) => step.state === 'done').length;
  const allComplete = checklistSteps.every((step) => step.state === 'done');
  const nextStep = checklistSteps.find((step) => step.state !== 'done') ?? null;
  const checklistLoading =
    keySourcesQuery.isLoading ||
    poolsQuery.isLoading ||
    routesQuery.isLoading ||
    keysQuery.isLoading ||
    requestsTotalQuery.isLoading;
  const stepLabels: Record<StepState, string> = {
    done: t('checklist.status.done'),
    todo: t('checklist.status.todo'),
    unknown: t('checklist.status.unknown'),
  };

  const schedulerData = schedulerQuery.data;
  const hasUnavailableTasks = schedulerData
    ? schedulerData.tasks.some((task) => !task.available)
    : false;

  const noAnomalies =
    poolsQuery.isSuccess &&
    summaryQuery.isSuccess &&
    (poolsUnreachable ?? 0) === 0 &&
    failedCount === 0;

  const healthChip = statusHealth ? (
    <Chip color={BUSINESS_CHIP_COLOR[statusHealth]} variant="soft" size="sm">
      <Chip.Label>{t('header.overall', { state: businessLabel(statusHealth) })}</Chip.Label>
    </Chip>
  ) : statusLoading ? (
    <Skeleton className="h-6 w-28 rounded-full" />
  ) : (
    <Chip color="default" variant="soft" size="sm">
      <Chip.Label>{t('status.unknown')}</Chip.Label>
    </Chip>
  );

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-col gap-4 md:flex-row md:items-start md:justify-between">
        <div className="flex flex-col gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <h1 className="text-2xl font-semibold tracking-tight text-foreground">
              {t('common:nav.overview')}
            </h1>
            {healthChip}
            <Chip variant="soft" size="sm">
              <Chip.Label>{t('common:timezone.current', { timeZone })}</Chip.Label>
            </Chip>
          </div>
          <p className="max-w-2xl text-sm text-muted">{t('header.subtitle')}</p>
          {updatedLabel ? <p className="text-xs text-muted">{updatedLabel}</p> : null}
        </div>
        <Button isPending={refreshing} isDisabled={refreshing} onPress={handleRefresh}>
          {({ isPending }) => (
            <>
              {isPending ? (
                <Spinner color="current" size="sm" />
              ) : (
                <ReloadOutlined aria-hidden="true" />
              )}
              {t('common:action.refresh')}
            </>
          )}
        </Button>
      </header>

      {hasError ? (
        <Alert status={allOverviewFailed ? 'danger' : 'warning'}>
          <Alert.Indicator />
          <Alert.Content>
            <Alert.Title>
              {allOverviewFailed ? t('common:state.errorTitle') : t('error.partialTitle')}
            </Alert.Title>
            <Alert.Description>
              {allOverviewFailed
                ? t('error.fullDescription', { message: errorText(firstError) })
                : t('error.partialDescription', { message: errorText(firstError) })}
            </Alert.Description>
            <Button
              className="mt-2"
              size="sm"
              variant={allOverviewFailed ? 'danger' : 'secondary'}
              isPending={refreshing}
              isDisabled={refreshing}
              onPress={handleRefresh}
            >
              {({ isPending }) => (
                <>
                  {isPending ? (
                    <Spinner color="current" size="sm" />
                  ) : (
                    <ReloadOutlined aria-hidden="true" />
                  )}
                  {t('common:action.retry')}
                </>
              )}
            </Button>
          </Alert.Content>
        </Alert>
      ) : null}

      <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-4">
        <OverviewCard
          icon={<DatabaseOutlined />}
          title={t('health.title')}
          description={t('health.description')}
          footer={
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="secondary" onPress={() => navigate('/runtime')}>
                {t('health.openRuntime')}
              </Button>
            </div>
          }
        >
          {statusLoading && !status ? (
            <LoadingLines lines={3} />
          ) : !status ? (
            <p className="text-sm text-muted">{t('card.unavailable')}</p>
          ) : (
            <dl className="flex flex-col gap-3">
              {statusHealth ? (
                <StateRow label={t('health.database')} state={statusHealth} />
              ) : null}
              <StateRow
                label={t('health.gateway')}
                state={toggleBusinessState(status.capabilities.gateway)}
              />
              <StateRow
                label={t('health.workers')}
                state={toggleBusinessState(status.capabilities.workers)}
              />
            </dl>
          )}
        </OverviewCard>

        <OverviewCard
          icon={<CloudServerOutlined />}
          title={t('sources.title')}
          description={t('sources.description')}
          footer={
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="secondary" onPress={() => navigate('/upstream')}>
                {t('sources.openUpstream')}
              </Button>
              <Button size="sm" variant="secondary" onPress={() => navigate('/keys')}>
                {t('sources.openKeys')}
              </Button>
            </div>
          }
        >
          {keySourcesQuery.isLoading ? (
            <LoadingLines lines={3} />
          ) : keySourcesQuery.isError && !keySourcesQuery.data ? (
            <p className="text-sm text-muted">{t('card.unavailable')}</p>
          ) : (
            <dl className="flex flex-col gap-3">
              <StatRow
                label={t('sources.sites')}
                value={formatNumber(siteCount, locale)}
                hint={
                  enabledSiteCount !== null
                    ? t('sources.enabledHint', {
                        count: formatNumber(enabledSiteCount, locale),
                      })
                    : undefined
                }
              />
              <StatRow
                label={t('sources.accounts')}
                value={formatNumber(accountCount, locale)}
                hint={
                  enabledAccountCount !== null
                    ? t('sources.enabledHint', {
                        count: formatNumber(enabledAccountCount, locale),
                      })
                    : undefined
                }
              />
              <StatRow
                label={t('sources.tokens')}
                value={formatNumber(tokenCount, locale)}
                hint={
                  enabledTokenCount !== null
                    ? t('sources.enabledHint', {
                        count: formatNumber(enabledTokenCount, locale),
                      })
                    : undefined
                }
              />
            </dl>
          )}
        </OverviewCard>

        <OverviewCard
          icon={<PartitionOutlined />}
          title={t('routing.title')}
          description={t('routing.description')}
          footer={
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="secondary" onPress={() => navigate('/routing')}>
                {t('routing.openRouting')}
              </Button>
            </div>
          }
        >
          {poolsQuery.isLoading || routesQuery.isLoading ? (
            <LoadingLines lines={4} />
          ) : (poolsQuery.isError && !poolsQuery.data) &&
            (routesQuery.isError && !routesQuery.data) ? (
            <p className="text-sm text-muted">{t('card.unavailable')}</p>
          ) : (
            <>
              <dl className="flex flex-col gap-3">
                <StatRow
                  label={t('routing.poolsTotal')}
                  value={formatNumber(poolsTotal, locale)}
                  hint={
                    poolsTruncated
                      ? t('routing.poolsLoaded', {
                          loaded: formatNumber(poolsLoadedCount, locale),
                          total: formatNumber(poolsTotal, locale),
                        })
                      : undefined
                  }
                />
                <StatRow
                  label={t('routing.poolsReachable')}
                  value={formatNumber(poolsReachable, locale)}
                />
                <StatRow
                  label={t('routing.poolsUnreachable')}
                  value={formatNumber(poolsUnreachable, locale)}
                />
              </dl>
              <Separator />
              <dl className="flex flex-col gap-3">
                <StatRow label={t('routing.routesTotal')} value={formatNumber(routesTotal, locale)} />
                <StatRow
                  label={t('routing.routesCooling')}
                  value={formatNumber(coolingChannels, locale)}
                />
              </dl>
            </>
          )}
        </OverviewCard>

        <OverviewCard
          icon={<FileTextOutlined />}
          title={t('requests.title')}
          description={t('requests.description', { date: today, timeZone })}
          footer={
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="secondary" onPress={() => navigate('/requests')}>
                {t('requests.openRequests')}
              </Button>
            </div>
          }
        >
          {summaryQuery.isLoading ? (
            <LoadingLines lines={4} />
          ) : summaryQuery.isError && !summaryQuery.data ? (
            <p className="text-sm text-muted">{t('card.unavailable')}</p>
          ) : (
            <dl className="flex flex-col gap-3">
              <StatRow label={t('requests.total')} value={formatNumber(todayTotal, locale)} />
              <StatRow
                label={t('requests.successRate')}
                value={successRate}
                hint={successHint}
              />
              <StatRow label={t('requests.failed')} value={formatNumber(failedCount, locale)} />
              <StatRow label={t('requests.tokens')} value={tokensValue} hint={tokensHint} />
              <StatRow
                label={t('requests.averageDuration')}
                value={durationValue}
              />
            </dl>
          )}
        </OverviewCard>
      </div>

      {/* FR-UI-011: today's upstream bill uses the same combinedActualUsd as /cost. A
          billing failure only degrades this card; unknown values show "—", never 0. */}
      <OverviewCard
        icon={<DollarOutlined />}
        title={t('billing.title')}
        description={t('billing.description', { date: today, timeZone })}
        footer={
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="secondary" onPress={() => navigate('/cost')}>
              {t('billing.openCost')}
            </Button>
          </div>
        }
      >
        {consumptionQuery.isLoading ? (
          <LoadingLines lines={4} />
        ) : consumptionQuery.isError && !consumptionQuery.data ? (
          <p className="text-sm text-muted">{t('card.unavailable')}</p>
        ) : (
          <dl className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
            <MetricTile
              label={t('billing.actual')}
              value={formatUsd(consumptionQuery.data?.totals.combinedActualUsd, locale)}
            />
            <MetricTile
              label={t('billing.business')}
              value={formatUsd(consumptionQuery.data?.totals.actualUsd, locale)}
            />
            <MetricTile
              label={t('billing.probe')}
              value={formatUsd(consumptionQuery.data?.totals.probe.actualUsd, locale)}
            />
            <MetricTile
              label={t('billing.pending')}
              value={formatNumber(consumptionQuery.data?.totals.pending, locale)}
            />
          </dl>
        )}
      </OverviewCard>

      {!checklistDismissed ? (
        checklistLoading ? (
          <OverviewCard
            icon={<CheckCircleOutlined />}
            title={t('checklist.title')}
            description={t('checklist.description')}
          >
            <LoadingLines lines={5} />
          </OverviewCard>
        ) : !allComplete ? (
          <OverviewCard
            icon={<CheckCircleOutlined />}
            title={t('checklist.title')}
            description={t('checklist.description')}
            headerAction={
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  size="sm"
                  variant="ghost"
                  onPress={() => setChecklistCollapsed((current) => !current)}
                >
                  {checklistCollapsed ? t('checklist.expand') : t('checklist.collapse')}
                </Button>
                <Button size="sm" variant="ghost" onPress={dismissChecklist}>
                  <CloseOutlined aria-hidden="true" />
                  {t('checklist.dismiss')}
                </Button>
              </div>
            }
            footer={
              nextStep ? (
                <Button size="sm" onPress={() => navigate(nextStep.path)}>
                  {t('checklist.next', { step: nextStep.title })}
                  <ArrowRightOutlined aria-hidden="true" />
                </Button>
              ) : undefined
            }
          >
            <p className="text-sm text-muted">
              {t('checklist.progress', {
                done: completedCount,
                total: checklistSteps.length,
              })}
            </p>
            {checklistCollapsed ? null : (
              <ol className="flex flex-col gap-3">
                {checklistSteps.map((step) => (
                  <li
                    key={step.key}
                    className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between"
                  >
                    <div className="flex items-start gap-3">
                      <span className="mt-0.5 shrink-0 text-muted" aria-hidden="true">
                        {step.icon}
                      </span>
                      <div className="flex flex-col gap-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-sm font-medium text-foreground">{step.title}</span>
                          <StepStateChip state={step.state} labels={stepLabels} />
                        </div>
                        <span className="text-xs text-muted">{step.description}</span>
                      </div>
                    </div>
                    <Button size="sm" variant="secondary" onPress={() => navigate(step.path)}>
                      {step.action}
                      <ArrowRightOutlined aria-hidden="true" />
                    </Button>
                  </li>
                ))}
              </ol>
            )}
          </OverviewCard>
        ) : null
      ) : null}

      <div className="grid gap-4 lg:grid-cols-2">
        <OverviewCard
          icon={<WarningOutlined />}
          title={t('anomalies.title')}
          description={t('anomalies.description')}
          footer={
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="secondary" onPress={() => navigate('/routing')}>
                {t('anomalies.openRouting')}
              </Button>
              <Button size="sm" variant="secondary" onPress={() => navigate('/requests')}>
                {t('anomalies.openRequests')}
              </Button>
              <Button size="sm" variant="secondary" onPress={() => navigate('/runtime')}>
                {t('anomalies.openRuntime')}
              </Button>
            </div>
          }
        >
          <dl className="flex flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <dt className="text-sm text-muted">{t('anomalies.unreachable')}</dt>
              <dd>
                <InlineValue
                  loading={poolsQuery.isLoading}
                  value={formatNumber(poolsUnreachable, locale)}
                />
              </dd>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <dt className="text-sm text-muted">{t('anomalies.failed')}</dt>
              <dd>
                <InlineValue
                  loading={summaryQuery.isLoading}
                  value={formatNumber(failedCount, locale)}
                />
              </dd>
            </div>
            <div className="flex flex-col gap-1">
              <dt className="text-sm text-muted">{t('anomalies.topReason')}</dt>
              <dd className="flex flex-wrap items-center gap-2">
                {summaryQuery.isLoading ? (
                  <Skeleton className="h-4 w-32 rounded" />
                ) : topReason ? (
                  <>
                    <span className="text-sm font-medium text-foreground">
                      {enumLabel('reason', topReason.reason)}
                    </span>
                    <span className="text-xs text-muted">
                      {t('anomalies.reasonCount', {
                        count: formatNumber(topReason.count, locale),
                      })}
                    </span>
                  </>
                ) : (
                  <span className="text-sm text-muted">
                    {summaryQuery.isError ? DASH : t('anomalies.noReason')}
                  </span>
                )}
              </dd>
            </div>
          </dl>
          {noAnomalies ? <p className="text-sm text-muted">{t('anomalies.none')}</p> : null}
        </OverviewCard>

        <OverviewCard
          icon={<ClockCircleOutlined />}
          title={t('scheduler.title')}
          description={t('scheduler.description')}
        >
          {schedulerQuery.isLoading ? (
            <LoadingLines lines={4} />
          ) : schedulerQuery.isError && !schedulerData ? (
            <p className="text-sm text-muted">{t('scheduler.loadFailed')}</p>
          ) : schedulerData ? (
            <div className="flex flex-col gap-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-sm text-muted">{t('health.workers')}</span>
                <BusinessChip state={toggleBusinessState(schedulerData.workersEnabled)} />
              </div>
              {hasUnavailableTasks ? (
                <Alert status="warning">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>{t('scheduler.staticTitle')}</Alert.Title>
                    <Alert.Description>{t('scheduler.staticDescription')}</Alert.Description>
                  </Alert.Content>
                </Alert>
              ) : null}
              {schedulerData.tasks.length === 0 ? (
                <p className="text-sm text-muted">{t('scheduler.empty')}</p>
              ) : (
                <ul className="flex flex-col gap-3">
                  {schedulerData.tasks.map((task) => (
                    <li key={task.name} className="flex flex-col gap-1">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="text-sm font-medium text-foreground">
                          {enumLabel('schedulerTask', task.name)}
                        </span>
                        <Chip
                          color={task.available ? 'success' : 'default'}
                          variant="soft"
                          size="sm"
                        >
                          <Chip.Label>
                            {task.available
                              ? t('scheduler.available')
                              : t('scheduler.unavailable')}
                          </Chip.Label>
                        </Chip>
                      </div>
                      {task.available ? (
                        <span className="text-xs text-muted">
                          {t('scheduler.taskDetail', {
                            runs: formatNumber(task.runs, locale),
                            at: formatDateTime(task.lastRunAt, locale, timeZone),
                          })}
                        </span>
                      ) : null}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          ) : (
            <p className="text-sm text-muted">{t('card.unavailable')}</p>
          )}
        </OverviewCard>
      </div>
    </div>
  );
}
