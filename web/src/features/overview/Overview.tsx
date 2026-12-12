import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Alert, Button, Card, Empty, Segmented, Skeleton, Space, Table, Tag, Tooltip, type TableColumnsType } from 'antd';
import {
  ApiOutlined, ApartmentOutlined, ArrowRightOutlined, CheckCircleOutlined, CheckOutlined, ClockCircleOutlined,
  CloseCircleOutlined, ExclamationCircleOutlined, InfoCircleOutlined, LineChartOutlined, ReloadOutlined,
  ThunderboltOutlined, WarningOutlined,
} from '@ant-design/icons';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import {
  api, money, reasonText,
  type BillingSyncAccount, type ConsumptionReport, type DownstreamKey, type KeySources,
  type PoolOverview, type ProbeFlowOverview, type ProxyRequest, type RequestPage, type RequestSummary,
  type Route, type Site, type Status,
} from '../../api';
import {
  buildIssues, dayBars, keySummary, poolSummary, routeSummary, trafficSummary, trafficTone,
  TRAFFIC_WINDOW_MS, type DayBar, type IssueTone, type KpiTone, type Tone,
} from '../../overview';
import { businessToday, coverage, freshnessState, freshnessText, presetRange, usd } from '../../consumption';
import { NOT_OK_STATUSES, percentText } from '../../request-summary';
// 刷新节律只有一个出处：refresh.ts。页面里不再出现 10000/15000/30000 这类魔法数字。
import { refreshEvery, updatedLabel } from '../../refresh';
import { elapsed, protocolName, statusInfo } from '../../log-view';
import { formatTime, relativeTime } from '../../time';

const REFRESH_MS = refreshEvery.overview;
const RECENT_CALLS = 8;
const MAX_ISSUES = 8;
// KPI 的金额标签与费用面板标题是同一个词：源码里只写一次，两处共用。
const COST_LABEL = '近 7 天费用';
// 「最近失败」= 失败 + 结果未知。逗号后不带空格：后端按逗号拆分后逐个校验，带空格的值会被拒绝。
const NOT_OK = NOT_OK_STATUSES.join(',');

// 错开相位：每个查询在同一个 30 秒周期里占自己的时刻，重查询不会同一瞬间一起发出去。
const nextTick = (phaseMs: number) => REFRESH_MS - ((Date.now() + phaseMs) % REFRESH_MS);

const count = (value: number) => value.toLocaleString('zh-CN');
const sum = (list: Site[], pick: (site: Site) => number) => list.reduce((total, site) => total + pick(site), 0);

// 状态不只靠颜色：KPI 与「需要关注」的每一条都带文字。
const KPI_STATUS: Record<KpiTone, string> = { ok: '正常', warn: '注意', bad: '严重', info: '说明', neutral: '读取中' };
const KPI_STATUS_ICON: Record<KpiTone, ReactNode> = {
  ok: <CheckCircleOutlined />, warn: <ExclamationCircleOutlined />, bad: <CloseCircleOutlined />,
  info: <InfoCircleOutlined />, neutral: <ClockCircleOutlined />,
};
const ISSUE_LEVEL: Record<IssueTone, string> = { bad: '严重', warn: '注意', info: '说明' };
const DAY_STATE: Record<string, string> = { settled: '已结清', partial: '有待补账', today: '今日进行中', empty: '无记录' };
const dayStateText = (state: string) => DAY_STATE[state] || state || '状态未知';

type Kpi = {
  key: string; label: string; value: string; note: string; sub: string;
  tone: KpiTone; failed: boolean; to: string; icon: ReactNode;
};
type CallMode = 'failed' | 'all';
type QuerySlot = { dataUpdatedAt: number; isFetching: boolean; refetch: () => unknown };

const kpiStatus = (kpi: Kpi) => (kpi.tone === 'neutral' ? (kpi.failed ? '读取失败' : '读取中') : KPI_STATUS[kpi.tone]);
const kpiStatusIcon = (kpi: Kpi) =>
  (kpi.tone === 'neutral' ? (kpi.failed ? <WarningOutlined /> : <ClockCircleOutlined />) : KPI_STATUS_ICON[kpi.tone]);

// 上游没给金额的一天：留空，不按 0 画；图上、提示里与读屏标签都写明原因。
const barAmount = (bar: DayBar) => (bar.value == null ? '上游金额未取得' : bar.text);
const barText = (bar: DayBar) =>
  `${bar.day}：${barAmount(bar)} · 请求 ${count(bar.requests)} 次 · 待补账 ${count(bar.pending)} 条 · ${dayStateText(bar.state)}`;

export default function Overview() {
  // 页面会长时间开着：按分钟推进一个 tick，跨业务时区零点后"近 7 天"必须跟着换日期，
  // 否则会静默查询旧的一天；分发 Key 的到期判断也按当前时刻重算。
  const [tick, setTick] = useState(() => Date.now());
  useEffect(() => { const timer = setInterval(() => setTick(Date.now()), 60000); return () => clearInterval(timer); }, []);
  const today = useMemo(() => businessToday(new Date(tick)), [tick]);
  const range = useMemo(() => presetRange('7d', today) ?? { start: today, end: today }, [today]);
  // 24 小时窗口的起点按分钟取整：查询键不会每次渲染都变，刷新间隔内复用同一份结果。
  const from = useMemo(() => new Date(Math.floor(tick / 60000) * 60000 - TRAFFIC_WINDOW_MS).toISOString(), [tick]);
  const fromQuery = encodeURIComponent(from);

  // 每个查询都带 signal（卸载 / 换键时中止在途请求）、都按 refreshEvery.overview 自动刷新，
  // 相位各不相同。查询键会变的四个查询用 keepPreviousData：换键期间继续显示上一份数据，
  // 页面不会每分钟闪一次骨架屏。
  const status = useQuery({ queryKey: ['status'], queryFn: ({ signal }) => api<Status>('/status', { signal }), refetchInterval: () => nextTick(0) });
  const sites = useQuery({ queryKey: ['sites'], queryFn: ({ signal }) => api<Site[]>('/sites', { signal }), refetchInterval: () => nextTick(2500) });
  const sources = useQuery({ queryKey: ['key-sources'], queryFn: ({ signal }) => api<KeySources>('/key-sources', { signal }), refetchInterval: () => nextTick(5000) });
  const routes = useQuery({ queryKey: ['routes'], queryFn: ({ signal }) => api<Route[]>('/routes', { signal }), refetchInterval: () => nextTick(7500) });
  const keys = useQuery({ queryKey: ['downstream-keys'], queryFn: ({ signal }) => api<DownstreamKey[]>('/downstream-keys', { signal }), refetchInterval: () => nextTick(10000) });
  const pool = useQuery({ queryKey: ['model-pools', 1, ''], queryFn: ({ signal }) => api<PoolOverview>('/model-pools?page=1&pageSize=50', { signal }), refetchInterval: () => nextTick(12500) });
  const probe = useQuery({ queryKey: ['probe-flow', 'overview'], queryFn: ({ signal }) => api<ProbeFlowOverview>('/probe-flow/overview', { signal }), refetchInterval: () => nextTick(15000) });
  // 24 小时统计来自全量精确的 summary，不再从最近 50 条样本里数。
  const summary = useQuery({ queryKey: ['request-summary', 'overview', from], queryFn: ({ signal }) => api<RequestSummary>(`/requests/summary?from=${fromQuery}`, { signal }), refetchInterval: () => nextTick(17500), placeholderData: keepPreviousData });
  const recentAll = useQuery({ queryKey: ['requests', 'overview', 'all', from], queryFn: ({ signal }) => api<RequestPage>(`/requests?page=1&pageSize=${RECENT_CALLS}&from=${fromQuery}`, { signal }), refetchInterval: () => nextTick(20000), placeholderData: keepPreviousData });
  const recentFailed = useQuery({ queryKey: ['requests', 'overview', 'not-ok', from], queryFn: ({ signal }) => api<RequestPage>(`/requests?page=1&pageSize=${RECENT_CALLS}&from=${fromQuery}&status=${NOT_OK}`, { signal }), refetchInterval: () => nextTick(22500), placeholderData: keepPreviousData });
  const consumption = useQuery({ queryKey: ['consumption', 'overview', range.start, range.end], queryFn: ({ signal }) => api<ConsumptionReport>(`/consumption?start=${range.start}&end=${range.end}`, { signal }), refetchInterval: () => nextTick(25000), placeholderData: keepPreviousData });
  // 暂停原因只在真的停了时才去读：平时这个接口对概览没有增量信息。
  const pausedNow = (consumption.data?.freshness.pausedAccounts || 0) > 0;
  const billing = useQuery({ queryKey: ['billing-sync'], queryFn: ({ signal }) => api<BillingSyncAccount[]>('/billing-sync', { signal }), enabled: pausedNow, refetchInterval: () => nextTick(27500) });

  const slots: [string, QuerySlot][] = [
    ['status', status], ['sites', sites], ['sources', sources], ['routes', routes], ['keys', keys], ['pool', pool],
    ['probe', probe], ['summary', summary], ['recentAll', recentAll], ['recentFailed', recentFailed],
    ['consumption', consumption], ['billing', billing],
  ];
  const fetching = slots.some(([, query]) => query.isFetching);
  const refresh = () => { for (const [, query] of slots) query.refetch(); };
  // 页头报「最旧一份数据」的读取时刻。查询键每分钟换一次时，新键还没有 dataUpdatedAt，
  // 屏幕上显示的仍是上一份数据（keepPreviousData），所以按名字记住最近一次真实读取时刻。
  const lastRead = useRef<Record<string, number>>({});
  const stamps = slots.map(([name, query]) => {
    if (query.dataUpdatedAt > 0) lastRead.current[name] = query.dataUpdatedAt;
    return query.dataUpdatedAt > 0 ? query.dataUpdatedAt : lastRead.current[name] ?? 0;
  }).filter(stamp => stamp > 0);
  const updatedAt = stamps.length ? Math.min(...stamps) : 0;

  const siteList = sites.data ?? [];
  const routeStats = routeSummary(routes.data);
  const keyStats = keySummary(keys.data, tick);
  const poolStats = poolSummary(pool.data);
  const trafficStats = trafficSummary(summary.data);
  const report = consumption.data;
  const costBars = useMemo(() => dayBars(report?.days ?? []), [report?.days]);
  const maxBar = costBars.reduce<DayBar | null>((best, bar) =>
    (bar.value != null && bar.value > 0 && (!best || bar.value > (best.value ?? 0)) ? bar : best), null);

  const issues = useMemo(() => buildIssues({
    now: tick,
    database: status.data?.database,
    sites: sites.data,
    sources: sources.data,
    routes: routes.data,
    keys: keys.data,
    pool: pool.data,
    probe: probe.data?.keys,
    billing: billing.data,
    traffic: summary.data,
    consumption: consumption.data,
    reasonText,
  }), [tick, status.data, sites.data, sources.data, routes.data, keys.data, pool.data, probe.data, billing.data, summary.data, consumption.data]);

  // "需要关注"是渐进渲染的：已加载的面板先出结论。只有所有面板都加载完成、且没有任何一个
  // 读取失败、且一条 issue 都没有时，才能说"一切正常"。
  const issuePanels = [
    { label: '服务状态', query: status }, { label: '站点', query: sites }, { label: '上游账号与 Key', query: sources },
    { label: '模型入口', query: routes }, { label: '分发 Key', query: keys }, { label: '模型池', query: pool },
    { label: '探测流程', query: probe }, { label: '调用统计', query: summary }, { label: '金额数据', query: consumption },
  ];
  const issuePending = issuePanels.filter(panel => panel.query.isPending).map(panel => panel.label);
  const issueFailed = issuePanels.filter(panel => panel.query.isError).map(panel => panel.label);
  const issueSettled = !issuePending.length && !issueFailed.length;

  // —— 三个 KPI（docs/console-ia.md §3）——
  // 读取中 / 读取失败都不是健康状态：tone 为 neutral，值与说明都不给结论，绝不能是绿色。
  const reachTone: Tone = routeStats.withoutChannel > 0 ? 'bad' : poolStats.blocked > 0 ? 'warn' : poolStats.unverified > 0 ? 'info' : 'ok';
  const reachWaiting = pool.isPending || pool.isError || routes.isPending || routes.isError;
  const kpis: Kpi[] = [
    {
      key: 'reach', label: '可达模型', icon: <ApartmentOutlined />, to: '/routing', sub: '模型池与路由',
      value: reachWaiting ? '—' : count(poolStats.ready),
      note: reachWaiting ? (pool.isError || routes.isError ? '读取失败' : '读取中…')
        : `共 ${count(poolStats.total)} 个 · 未验证 ${count(poolStats.unverified)} · 受阻 ${count(poolStats.blocked)}`,
      tone: reachWaiting ? 'neutral' : reachTone, failed: pool.isError || routes.isError,
    },
    {
      key: 'success', label: '近 24 小时成功率', icon: <ThunderboltOutlined />, to: '/requests', sub: '滚动 24 小时',
      value: summary.isPending || summary.isError ? '—' : percentText(trafficStats.successRate),
      note: summary.isError ? '读取失败' : summary.isPending ? '读取中…'
        : `成功 ${count(trafficStats.succeeded)} · 失败 ${count(trafficStats.failed)} · 结果未知 ${count(trafficStats.unknown)}${trafficStats.p95 != null ? ` · P95 ${elapsed(trafficStats.p95)}` : ''}`,
      tone: summary.isPending || summary.isError ? 'neutral' : trafficTone(trafficStats), failed: summary.isError,
    },
    {
      key: 'cost', label: COST_LABEL, icon: <LineChartOutlined />, to: '/cost', sub: '业务日账 · 近 7 天',
      value: consumption.isPending || consumption.isError ? '—' : usd(report?.totals.combinedActualUsd),
      note: consumption.isError ? '读取失败' : consumption.isPending ? '读取中…'
        : `对账覆盖 ${coverage(report?.totals)} · 待补账 ${count(report?.freshness.pending || 0)}${report?.freshness.pausedAccounts ? ` · 暂停账号 ${count(report.freshness.pausedAccounts)}` : ''}`,
      tone: consumption.isPending || consumption.isError ? 'neutral'
        : report?.freshness.pausedAccounts ? 'bad' : (report?.freshness.pending || 0) > 0 ? 'warn' : 'ok',
      failed: consumption.isError,
    },
  ];

  // —— 配置向导：只在还缺东西时出现 ——
  const upstreamKeys = sum(siteList, site => site.keyCount);
  const guideNeeded = sites.isSuccess && (!siteList.length || upstreamKeys === 0 || (keys.isSuccess && keyStats.total === 0));
  const guides = [
    { n: '01', title: '连接上游站点', text: '添加站点，在账号下配置多个调用 Key。', to: '/upstream', done: siteList.length > 0 && upstreamKeys > 0 },
    { n: '02', title: '查看自动模型池', text: '按 Key 发现模型、逐协议探测，通过后自动聚合路由。', to: '/routing', done: poolStats.ready > 0 },
    { n: '03', title: '签发下游 Key', text: '无需绑定路由，请求时按模型、来源、倍率和预算动态选择上游 Key。', to: '/routing?tab=keys', done: keyStats.total > 0 },
  ];

  const siteColumns: TableColumnsType<Site> = [
    {
      title: '站点', render: (_, site) => (
        <div className="site-cell">
          <span className={'platform-avatar ' + (site.platform === 'sub2api' ? 'purple' : '')}>{site.platform === 'sub2api' ? 'S' : 'N'}</span>
          <div>
            <Link to={`/upstream?siteId=${site.id}`}>{site.name}</Link>
            <div className="muted">{site.baseUrl}</div>
          </div>
        </div>
      ),
    },
    { title: '账号 / Key', width: 104, render: (_, site) => <span className="ov-num">{site.accountCount} / {site.keyCount}</span> },
    {
      title: '余额', width: 96, render: (_, site) => site.balance == null
        ? <span className="muted">—</span>
        : <span className={site.balance <= 0 ? 'cost-red' : 'ov-num'}>${site.balance.toFixed(2)}</span>,
    },
    {
      title: '今日消耗', width: 104, render: (_, site) => site.todayCost == null
        ? <span className="muted">—</span>
        : <Tooltip title={site.todayCostPartial ? '部分账号尚未同步，合计不含未同步账号' : '本站点所有账号今日消耗合计'}><span className="cost-red">${site.todayCost.toFixed(2)}</span>{site.todayCostPartial && <span className="cost-partial">*</span>}</Tooltip>,
    },
    { title: '状态', width: 78, render: (_, site) => (site.enabled ? <Tag color="green">启用</Tag> : <Tag>已停用</Tag>) },
  ];

  // —— 最近调用：默认看失败 ——
  const [callMode, setCallMode] = useState<CallMode>('failed');
  const calls = callMode === 'failed' ? recentFailed : recentAll;
  const callRows = calls.data?.items ?? [];
  const renderCall = (request: ProxyRequest) => {
    const info = statusInfo(request.status);
    const failed = request.status !== 'succeeded' && request.status !== 'running' && request.status !== 'cancelled';
    return (
      <Link to={`/requests?q=${encodeURIComponent(request.id)}`} className="ov-call" key={request.id}>
        <span className="ov-call-dot" style={{ background: info.dot }} />
        <div className="ov-call-main">
          <div className="ov-call-title">
            <strong>{request.model}</strong>
            <Tag color={info.color}>{info.label}</Tag>
            {request.attemptCount > 1 && <span className="muted">重试 {request.attemptCount - 1} 次</span>}
          </div>
          <div className="ov-call-meta">
            {request.keyName || 'Key #' + request.keyId} · {protocolName(request.protocol)} · {relativeTime(request.startedAt)}
            {failed && request.errorCode ? ` · ${reasonText(request.errorCode)}` : ''}
          </div>
        </div>
        <div className="ov-call-side">
          <span>{request.status === 'running' ? '进行中' : elapsed(request.durationMs)}</span>
          <span className="muted">{request.costMicro == null ? '费用未知' : '$' + money(request.costMicro)}</span>
        </div>
      </Link>
    );
  };
  const freshness = report ? freshnessState(report.freshness) : 'ok';

  return <>
    <div className="page-heading">
      <div>
        <div className="eyebrow">模型网关运营</div>
        <h1>运行概览</h1>
        <p>从站点连接到模型分发，一处掌握当前配置与运行状态。</p>
      </div>
      <Space wrap size={12}>
        <Tooltip title="这是页面上最旧的一份数据的读取时刻；各面板按同一个节拍错开刷新。">
          <span className="ov-updated"><span className="status-dot" />{updatedLabel(updatedAt, refreshEvery.overview)}</span>
        </Tooltip>
        <Button icon={<ReloadOutlined />} loading={fetching} onClick={refresh}>刷新</Button>
        <Link to="/upstream"><Button type="primary" icon={<ApiOutlined />}>连接上游站点</Button></Link>
      </Space>
    </div>

    <div className="ov-kpis">
      {kpis.map(kpi => (
        <Link to={kpi.to} className={`ov-kpi is-${kpi.tone}`} key={kpi.key}
          aria-label={`${kpi.label}：${kpiStatus(kpi)}，${kpi.value}，${kpi.note}`}>
          <div className="ov-kpi-head"><span>{kpi.label}</span><span className="ov-kpi-icon">{kpi.icon}</span></div>
          <div className="ov-kpi-value">{kpi.value}</div>
          <div className="ov-kpi-note">{kpi.note}</div>
          <div className="ov-kpi-foot">
            <span className={`ov-kpi-state is-${kpi.tone}`}>{kpiStatusIcon(kpi)}{kpiStatus(kpi)}</span>
            <span className="ov-kpi-sub">{kpi.sub}</span>
          </div>
        </Link>
      ))}
    </div>

    <div className="ov-main">
      <div className="ov-col">
        <Card size="small" className="ov-panel" title={<Space size={8}><span>需要关注</span>{issueSettled && <Tag color={issues.length ? (issues[0].tone === 'bad' ? 'red' : 'orange') : 'green'}>{issues.length}</Tag>}</Space>} extra={<span className="muted">按严重程度排序</span>}>
          {!!issueFailed.length && <Alert type="warning" showIcon title={`部分数据读取失败，结论不完整：${issueFailed.join('、')}`} style={{ marginBottom: 12 }} />}
          {!!issues.length && <>
            <ul className="ov-issues">
              {issues.slice(0, MAX_ISSUES).map(issue => (
                <li className={`ov-issue is-${issue.tone}`} key={issue.key}>
                  <span className="ov-issue-dot" aria-hidden="true" />
                  <div className="ov-issue-body">
                    <strong>{issue.title}<span className={`ov-issue-level is-${issue.tone}`}>{ISSUE_LEVEL[issue.tone]}</span></strong>
                    {issue.detail && <p>{issue.detail}</p>}
                  </div>
                  {issue.to && <Link to={issue.to} className="ov-issue-link">{issue.action || '查看'}<ArrowRightOutlined /></Link>}
                </li>
              ))}
            </ul>
            {issues.length > MAX_ISSUES && <p className="ov-more-note">另有 {issues.length - MAX_ISSUES} 项未展示，按上面的入口逐项查看。</p>}
          </>}
          {!!issuePending.length && <p className="ov-more-note">仍在读取：{issuePending.join('、')}</p>}
          {issueSettled && issues.length === 0 && <div className="ov-ok"><CheckCircleOutlined />当前没有需要处理的异常</div>}
        </Card>

        <Card size="small" className="ov-panel" title="站点与上游" extra={<Link to="/upstream" className="ov-more">管理站点 <ArrowRightOutlined /></Link>}>
          {sites.error && <Alert type="error" showIcon title={sites.error.message} style={{ marginBottom: 12 }} />}
          <Table<Site> size="small" rowKey="id" loading={sites.isPending} dataSource={siteList} columns={siteColumns} scroll={{ x: 560 }}
            pagination={siteList.length > 8 ? { pageSize: 8, size: 'small', showSizeChanger: false } : false}
            locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="还没有连接任何上游站点"><Link to="/upstream"><Button>前往站点与账号</Button></Link></Empty> }} />
        </Card>

        <Card size="small" className="ov-panel"
          title={<Space size={8} wrap><span>最近调用</span><Segmented size="small" value={callMode} onChange={value => setCallMode(value as CallMode)} options={[{ label: '最近失败', value: 'failed' }, { label: '全部调用', value: 'all' }]} /></Space>}
          extra={<Link to="/requests" className="ov-more">全部日志 <ArrowRightOutlined /></Link>}>
          {calls.error ? <Alert type="error" showIcon title={calls.error.message} />
            : calls.isPending ? <Skeleton active paragraph={{ rows: 5 }} />
              : callRows.length
                ? <div className="ov-calls">{callRows.map(renderCall)}</div>
                : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={callMode === 'failed' ? '近 24 小时没有失败或结果未知的调用' : '近 24 小时没有调用记录'} />}
        </Card>
      </div>

      <div className="ov-col">
        <Card size="small" className="ov-panel" title={COST_LABEL} extra={<Link to="/cost" className="ov-more">金额明细 <ArrowRightOutlined /></Link>}>
          {consumption.error ? <Alert type="error" showIcon title={consumption.error.message} />
            : consumption.isPending ? <Skeleton active paragraph={{ rows: 5 }} />
              : <>
                {/* 金额合计只出现在 KPI 里，这里只留口径说明，避免同一个数字在同一页出现两次。 */}
                <div className="ov-cost-head"><span className="muted">实际消费 · USD · 业务日账 · 含探测</span></div>
                {costBars.length
                  ? <div className="ov-chart">
                    {maxBar && <div className="ov-chart-scale" aria-hidden="true"><span>最高 {maxBar.text}（{maxBar.label}）</span><i /></div>}
                    <div className="consumption-chart" style={{ gridTemplateColumns: `repeat(${costBars.length},minmax(0,1fr))` }}>
                      {costBars.map(bar => (
                        <Tooltip key={bar.day} title={barText(bar)}>
                          <div className="consumption-day" tabIndex={0} role="img" aria-label={barText(bar)}>
                            <span className={`consumption-day-track${bar.value == null ? ' is-missing' : ''}`}>
                              {bar.value != null && <span style={{ height: bar.value === 0 ? 2 : `${Math.max(3, bar.ratio * 100)}%` }} />}
                            </span>
                            <span className="consumption-day-label">{bar.label}</span>
                            <span className={`consumption-day-state is-${bar.state}${bar.value == null ? ' is-missing' : ''}`}>{bar.value == null ? '金额未取得' : dayStateText(bar.state)}</span>
                          </div>
                        </Tooltip>
                      ))}
                    </div>
                  </div>
                  : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="近 7 天没有账单记录" />}
                <div className="ov-cost-meta">
                  <span>请求 <b>{count(report?.totals.requests || 0)}</b></span>
                  <span>对账覆盖 <b>{coverage(report?.totals)}</b></span>
                  <span>待补账 <b>{count(report?.totals.pending || 0)}</b></span>
                </div>
                <div className="ov-cost-state">
                  <Tag color={freshness === 'paused' ? 'red' : freshness === 'pending' ? 'orange' : 'green'}>{freshnessText(freshness)}</Tag>
                  <span className="muted">最近补账 {formatTime(report?.freshness.lastMatchedAt)}</span>
                </div>
              </>}
        </Card>

        {guideNeeded && (
          <Card size="small" className="ov-panel" title="开始配置你的网关" extra={<Tag>配置向导</Tag>}>
            <div className="steps-list">
              {guides.map(guide => (
                <Link to={guide.to} className={`guide-row${guide.done ? ' is-done' : ''}`} key={guide.n}>
                  <span className="guide-number" aria-hidden="true">{guide.done ? <CheckOutlined /> : guide.n}</span>
                  <div>
                    <h3>{guide.title}{guide.done && <span className="ov-sr-only">（已完成）</span>}</h3>
                    <p>{guide.text}</p>
                  </div>
                  <ArrowRightOutlined />
                </Link>
              ))}
            </div>
          </Card>
        )}
      </div>
    </div>
  </>;
}
