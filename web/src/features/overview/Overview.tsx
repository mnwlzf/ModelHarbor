import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Alert, Button, Card, Empty, Skeleton, Space, Table, Tag, Tooltip, type TableColumnsType } from 'antd';
import { ApiOutlined, ApartmentOutlined, ArrowRightOutlined, CheckCircleOutlined, DatabaseOutlined, InfoCircleOutlined, LineChartOutlined, RadarChartOutlined, ReloadOutlined, SafetyCertificateOutlined, ThunderboltOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import {
  api, money, reasonText,
  type BillingSyncAccount, type ConsumptionReport, type DownstreamKey, type KeySources,
  type PoolOverview, type ProbeFlowOverview, type RequestPage, type Route, type Site, type Status,
} from '../../api';
import {
  buildIssues, dayBars, keySummary, poolSummary, probeSummary, routeSummary, trafficSummary,
  TRAFFIC_WINDOW_MS, type Tone,
} from '../../overview';
import { businessToday, coverage, freshnessState, freshnessText, presetRange, usd } from '../../consumption';
// 刷新节律只有一个出处：refresh.ts。页面里不再出现 10000/15000/30000 这类魔法数字。
import { refreshEvery, updatedLabel } from '../../refresh';
import { elapsed, protocolName, statusInfo } from '../../log-view';
import { formatTime, relativeTime } from '../../time';
import EndpointPaths from '../upstream/EndpointPaths';

const REFRESH_MS = refreshEvery.overview;
const RECENT_CALLS = 8;
const MAX_ISSUES = 8;

const count = (value: number) => value.toLocaleString('zh-CN');
const sum = (list: Site[], pick: (site: Site) => number) => list.reduce((total, site) => total + pick(site), 0);

const guides = [
  { n: '01', title: '连接上游站点', text: '添加站点，在账号下配置多个调用 Key。', to: '/upstream' },
  { n: '02', title: '查看自动模型池', text: '按 Key 发现模型、逐协议探测，通过后自动聚合路由。', to: '/routing' },
  { n: '03', title: '签发下游 Key', text: '无需绑定路由，请求时按模型、来源、倍率和预算动态选择上游 Key。', to: '/routing?tab=keys' },
];

type Kpi = { key: string; label: string; value: string; note: string; tone: Tone; to: string; icon: ReactNode };

export default function Overview() {
  // 页面会长时间开着：按分钟推进一个 tick，跨业务时区零点后"近 7 天"必须跟着换日期，
  // 否则会静默查询旧的一天；分发 Key 的到期判断也按当前时刻重算。
  const [tick, setTick] = useState(() => Date.now());
  useEffect(() => { const timer = setInterval(() => setTick(Date.now()), 60000); return () => clearInterval(timer); }, []);
  const today = useMemo(() => businessToday(new Date(tick)), [tick]);
  const range = useMemo(() => presetRange('7d', today) ?? { start: today, end: today }, [today]);
  // 24 小时窗口的起点按分钟取整：查询键不会每次渲染都变，刷新间隔内复用同一份结果。
  const from = useMemo(() => new Date(Math.floor(tick / 60000) * 60000 - TRAFFIC_WINDOW_MS).toISOString(), [tick]);

  const status = useQuery({ queryKey: ['status'], queryFn: () => api<Status>('/status') });
  const sites = useQuery({ queryKey: ['sites'], queryFn: () => api<Site[]>('/sites') });
  const sources = useQuery({ queryKey: ['key-sources'], queryFn: () => api<KeySources>('/key-sources'), staleTime: 60000 });
  const routes = useQuery({ queryKey: ['routes'], queryFn: () => api<Route[]>('/routes') });
  const keys = useQuery({ queryKey: ['downstream-keys'], queryFn: () => api<DownstreamKey[]>('/downstream-keys') });
  const pool = useQuery({ queryKey: ['model-pools', 1, ''], queryFn: () => api<PoolOverview>('/model-pools?page=1&pageSize=50'), refetchInterval: REFRESH_MS });
  const probe = useQuery({ queryKey: ['probe-flow', 'overview'], queryFn: () => api<ProbeFlowOverview>('/probe-flow/overview'), refetchInterval: REFRESH_MS });
  const traffic = useQuery({ queryKey: ['requests', 'overview', from], queryFn: () => api<RequestPage>(`/requests?page=1&pageSize=50&from=${encodeURIComponent(from)}`), refetchInterval: REFRESH_MS });
  const consumption = useQuery({ queryKey: ['consumption', 'overview', range.start, range.end], queryFn: () => api<ConsumptionReport>(`/consumption?start=${range.start}&end=${range.end}`), refetchInterval: REFRESH_MS });
  // 暂停原因只在真的停了时才去读：平时这个接口对概览没有增量信息。
  const pausedNow = (consumption.data?.freshness.pausedAccounts || 0) > 0;
  const billing = useQuery({ queryKey: ['billing-sync'], queryFn: () => api<BillingSyncAccount[]>('/billing-sync'), enabled: pausedNow, staleTime: 30000 });

  const queries = [status, sites, sources, routes, keys, pool, probe, traffic, consumption, billing];
  const fetching = queries.some(query => query.isFetching);
  const refresh = () => { for (const query of queries) query.refetch(); };
  const updatedAt = Math.max(0, ...queries.map(query => query.dataUpdatedAt));

  const siteList = sites.data ?? [];
  const routeStats = routeSummary(routes.data);
  const keyStats = keySummary(keys.data, tick);
  const poolStats = poolSummary(pool.data);
  const trafficStats = trafficSummary(traffic.data);
  const probeStats = probeSummary(probe.data?.keys);
  const report = consumption.data;
  const costBars = useMemo(() => dayBars(report?.days ?? []), [report?.days]);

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
    traffic: traffic.data,
    consumption: consumption.data,
    reasonText,
  }), [tick, status.data, sites.data, sources.data, routes.data, keys.data, pool.data, probe.data, billing.data, traffic.data, consumption.data]);

  // "需要关注"只有在所有面板都加载完成、且没有任何一个读取失败时，才能说"一切正常"。
  const issuePanels = [
    { label: '系统状态', query: status }, { label: '站点', query: sites }, { label: '上游账号与 Key', query: sources },
    { label: '模型入口', query: routes }, { label: '分发 Key', query: keys }, { label: '模型池', query: pool },
    { label: '探测流程', query: probe }, { label: '调用日志', query: traffic }, { label: '金额数据', query: consumption },
  ];
  const issuePending = issuePanels.some(panel => panel.query.isPending);
  const issueFailed = issuePanels.filter(panel => panel.query.isError).map(panel => panel.label);

  const kpis: Kpi[] = [
    {
      key: 'sites', label: '已连接站点', icon: <ApiOutlined />, to: '/upstream',
      value: sites.isPending || sites.isError ? '—' : count(siteList.length),
      note: sites.isError ? '读取失败' : sites.isPending ? '读取中…'
        : `启用 ${count(siteList.filter(site => site.enabled).length)} · 账号 ${count(sum(siteList, site => site.accountCount))} · 上游 Key ${count(sum(siteList, site => site.keyCount))}`,
      tone: siteList.some(site => !site.enabled) ? 'warn' : 'ok',
    },
    {
      key: 'models', label: '模型入口', icon: <ApartmentOutlined />, to: '/routing',
      value: routes.isPending || routes.isError ? '—' : count(routeStats.total),
      note: routes.isError ? '读取失败' : routes.isPending ? '读取中…'
        : pool.isPending || pool.isError
          ? `启用 ${count(routeStats.enabled)} · 自动管理 ${count(routeStats.managed)}`
          : `可用 ${count(poolStats.ready)} · 未验证 ${count(poolStats.unverified)} · 受阻 ${count(poolStats.blocked)}${poolStats.partial ? '（前 50 个）' : ''}`,
      tone: poolStats.blocked || routeStats.disabled || routeStats.withoutChannel ? 'warn' : 'ok',
    },
    {
      key: 'keys', label: '分发 Key', icon: <SafetyCertificateOutlined />, to: '/routing?tab=keys',
      value: keys.isPending || keys.isError ? '—' : count(keyStats.active),
      note: keys.isError ? '读取失败' : keys.isPending ? '读取中…'
        : `共 ${count(keyStats.total)} 把 · 停用 ${count(keyStats.disabled)} · 吊销 ${count(keyStats.revoked)}${keyStats.expired ? ` · 过期 ${count(keyStats.expired)}` : ''}${keyStats.budgetExhausted ? ` · 额度用尽 ${count(keyStats.budgetExhausted)}` : ''}`,
      tone: keyStats.revoked || keyStats.expired || keyStats.budgetExhausted ? 'warn' : 'ok',
    },
    {
      key: 'traffic', label: '近 24 小时调用', icon: <ThunderboltOutlined />, to: '/traffic?tab=requests',
      value: traffic.isPending || traffic.isError ? '—' : count(trafficStats.total),
      note: traffic.isError ? '读取失败' : traffic.isPending ? '读取中…'
        : trafficStats.sampled
          ? `成功 ${count(trafficStats.succeeded)} · 失败 ${count(trafficStats.failed)} · 未知 ${count(trafficStats.unknown)}${trafficStats.partial ? `（最近 ${trafficStats.sampled} 条）` : ''}`
          : '暂无调用记录',
      tone: trafficStats.failed || trafficStats.unknown ? 'warn' : 'ok',
    },
    {
      key: 'cost', label: '近 7 天费用', icon: <LineChartOutlined />, to: '/traffic?tab=cost',
      value: consumption.isError ? '—' : usd(report?.totals.combinedActualUsd),
      note: consumption.isError ? '读取失败' : consumption.isPending ? '读取中…'
        : `对账覆盖 ${coverage(report?.totals)} · 待补账 ${count(report?.freshness.pending || 0)}${report?.freshness.pausedAccounts ? ` · 暂停账号 ${count(report.freshness.pausedAccounts)}` : ''}`,
      tone: report?.freshness.pausedAccounts ? 'bad' : (report?.freshness.pending || 0) > 0 ? 'warn' : 'ok',
    },
    {
      key: 'probe', label: '探测队列', icon: <RadarChartOutlined />, to: '/runtime',
      value: probe.isPending || probe.isError ? '—' : count(probeStats.queue),
      note: probe.isError ? '读取失败' : probe.isPending ? '读取中…'
        : `${count(probeStats.keys)} 把 Key · 阻塞 ${count(probeStats.blocked)} · 逾期 ${count(probeStats.overdue)}`,
      tone: probeStats.blocked || probeStats.overdue ? 'warn' : 'ok',
    },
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

  const recentCalls = (traffic.data?.items ?? []).slice(0, RECENT_CALLS);
  const freshness = report ? freshnessState(report.freshness) : 'ok';

  return <>
    <div className="page-heading">
      <div>
        <div className="eyebrow">YOUR MODEL OPERATIONS</div>
        <h1>运行概览</h1>
        <p>从站点连接到模型分发，一处掌握当前配置与运行状态。</p>
      </div>
      <Space wrap size={12}>
        <span className="ov-updated"><span className="status-dot" />{updatedLabel(updatedAt, refreshEvery.overview)}</span>
        <Button icon={<ReloadOutlined />} loading={fetching} onClick={refresh}>刷新</Button>
        <Link to="/upstream"><Button type="primary" icon={<ApiOutlined />}>连接上游站点</Button></Link>
      </Space>
    </div>

    <div className="ov-kpis">
      {kpis.map(kpi => (
        <Link to={kpi.to} className={`ov-kpi is-${kpi.tone}`} key={kpi.key}>
          <div className="ov-kpi-head"><span>{kpi.label}</span><span className="ov-kpi-icon">{kpi.icon}</span></div>
          <div className="ov-kpi-value">{kpi.value}</div>
          <div className="ov-kpi-note">{kpi.note}</div>
        </Link>
      ))}
    </div>

    <div className="ov-main">
      <div className="ov-col">
        <Card size="small" className="ov-panel" title={<Space size={8}><span>需要关注</span>{!issuePending && !issueFailed.length && <Tag color={issues.length ? (issues[0].tone === 'bad' ? 'red' : 'orange') : 'green'}>{issues.length}</Tag>}</Space>} extra={<span className="muted">按严重程度排序</span>}>
          {issuePending ? <Skeleton active paragraph={{ rows: 4 }} />
            : <>
              {!!issueFailed.length && <Alert type="warning" showIcon title={`部分数据读取失败，结论不完整：${issueFailed.join('、')}`} style={{ marginBottom: 12 }} />}
              {issues.length
                ? <>
                  <ul className="ov-issues">
                    {issues.slice(0, MAX_ISSUES).map(issue => (
                      <li className={`ov-issue is-${issue.tone}`} key={issue.key}>
                        <span className="ov-issue-dot" />
                        <div className="ov-issue-body">
                          <strong>{issue.title}</strong>
                          {issue.detail && <p>{issue.detail}</p>}
                        </div>
                        {issue.to && <Link to={issue.to} className="ov-issue-link">{issue.action || '查看'}<ArrowRightOutlined /></Link>}
                      </li>
                    ))}
                  </ul>
                  {issues.length > MAX_ISSUES && <p className="ov-more-note">另有 {issues.length - MAX_ISSUES} 项未展示，按上面的入口逐项查看。</p>}
                </>
                : !issueFailed.length && <div className="ov-ok"><CheckCircleOutlined />当前没有需要处理的异常</div>}
            </>}
        </Card>

        <Card size="small" className="ov-panel" title="站点与上游" extra={<Link to="/upstream" className="ov-more">管理站点 <ArrowRightOutlined /></Link>}>
          {sites.error && <Alert type="error" showIcon title={sites.error.message} style={{ marginBottom: 12 }} />}
          <Table<Site> size="small" rowKey="id" loading={sites.isPending} dataSource={siteList} columns={siteColumns} scroll={{ x: 560 }}
            pagination={siteList.length > 8 ? { pageSize: 8, size: 'small', showSizeChanger: false } : false}
            locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="还没有连接任何上游站点"><Link to="/upstream"><Button>前往站点与账号</Button></Link></Empty> }} />
        </Card>

        <Card size="small" className="ov-panel" title="最近调用" extra={<Link to="/traffic?tab=requests" className="ov-more">全部日志 <ArrowRightOutlined /></Link>}>
          {traffic.error ? <Alert type="error" showIcon title={traffic.error.message} />
            : traffic.isPending ? <Skeleton active paragraph={{ rows: 5 }} />
              : recentCalls.length
                ? <div className="ov-calls">
                  {recentCalls.map(request => {
                    const info = statusInfo(request.status);
                    const failed = request.status !== 'succeeded' && request.status !== 'running' && request.status !== 'cancelled';
                    return (
                      <Link to={`/traffic?tab=requests&q=${encodeURIComponent(request.id)}`} className="ov-call" key={request.id}>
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
                  })}
                </div>
                : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="近 24 小时没有调用记录" />}
        </Card>
      </div>

      <div className="ov-col">
        <Card size="small" className="ov-panel" title="近 7 天费用" extra={<Link to="/traffic?tab=cost" className="ov-more">金额明细 <ArrowRightOutlined /></Link>}>
          {consumption.error ? <Alert type="error" showIcon title={consumption.error.message} />
            : consumption.isPending ? <Skeleton active paragraph={{ rows: 5 }} />
              : <>
                <div className="ov-cost-head">
                  <strong>{usd(report?.totals.combinedActualUsd)}</strong>
                  <span className="muted">实际消费 · USD · 业务日账 · 含探测</span>
                </div>
                {costBars.length
                  ? <div className="consumption-chart ov-chart" style={{ gridTemplateColumns: `repeat(${costBars.length},minmax(0,1fr))` }}>
                    {costBars.map(bar => (
                      <div className="consumption-day" key={bar.day} title={`${bar.day}：${bar.value == null ? '上游金额未取得' : bar.text} · 请求 ${count(bar.requests)} 次${bar.pending ? ` · 待补账 ${count(bar.pending)}` : ''}`}>
                        <span className={`consumption-day-track${bar.value == null ? ' is-missing' : ''}`}>
                          {bar.value != null && <span style={{ height: bar.value === 0 ? 2 : `${Math.max(3, bar.ratio * 100)}%` }} />}
                        </span>
                        <span className="consumption-day-label">{bar.label}</span>
                      </div>
                    ))}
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

        <Card size="small" className="ov-panel" title="开始配置你的网关" extra={<Tag>配置向导</Tag>}>
          <div className="steps-list">
            {guides.map(guide => (
              <Link to={guide.to} className="guide-row" key={guide.n}>
                <span className="guide-number">{guide.n}</span>
                <div><h3>{guide.title}</h3><p>{guide.text}</p></div>
                <ArrowRightOutlined />
              </Link>
            ))}
          </div>
        </Card>

        <Card size="small" className="ov-panel" title="系统状态">
          <div className="ov-sys">
            <div><span>版本</span><b>{status.data?.version || '—'}</b></div>
            <div><span>存储</span><b><DatabaseOutlined /> {status.data?.database === 'ready' ? '就绪 · SQLite 本地持久化' : '—'}</b></div>
          </div>
          <div className="platform-list">
            {status.data?.capabilities.map(capability => (
              <div className="platform-row" key={capability.platform}>
                <span className={`platform-avatar ${capability.platform === 'sub2api' ? 'purple' : ''}`}>{capability.platform === 'sub2api' ? 'S' : capability.platform === 'new-api' ? 'N' : 'O'}</span>
                <div>
                  <strong>{capability.platform === 'sub2api' ? 'Sub2API' : capability.platform === 'new-api' ? 'New API' : 'One API'}</strong>
                  <p>{capability.reserved ? '已预留适配边界' : '站点 / 多账号 / 多 Key'}</p>
                </div>
                <Tag color={capability.reserved ? 'default' : 'green'}>{capability.reserved ? '待开发' : '已接入'}</Tag>
              </div>
            ))}
          </div>
          <div className="ov-note"><InfoCircleOutlined /><p>上游探测默认开启：新建或同步导入的 Key 会自动拉取模型目录并按每日限额探测（默认每 Key 每天 48 次、同源每小时 30 次，可在调用 Key 的自动维护里调整）；站点也可以在设置里关闭自动探测。画图、语音、嵌入等非文本模型，以及操作员手动关闭的 Key 不会被探测。</p></div>
        </Card>
      </div>
    </div>

    <EndpointPaths />
  </>;
}
