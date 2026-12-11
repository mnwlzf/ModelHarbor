// 请求可用性：我的请求为什么失败、卡在哪一步。
//
// 四块：请求漏斗、按小时的选路结果、路由可用性（这段时间里真正被放行的渠道）、
// 最近失败的请求（点开看决策链）。
import {useEffect, useMemo, useState} from 'react';
import {useQuery} from '@tanstack/react-query';
import {Alert, Button, Empty, Skeleton, Table, Tag, Tooltip} from 'antd';
import {api, type ProxyRequest, type RequestPage, type RequestSummary, type Route} from '../../api';
import {logRangeText, type LogRange} from '../../probeFlowText';
import {fallbackOutcomes, type GateEvent} from '../../runtime-cooling';
import {routeAvailability} from '../../runtime-board';
import {plainGateReasonLabel} from '../../runtime-plain';
import {gateFunnel, groupGateByRequest, hourlyGate, requestPath} from '../../runtime-requests';
import {formatClock} from '../../time';
import type {RuntimeData} from './useRuntimeData';
import DecisionChainDrawer from './DecisionChainDrawer';

const failedStatuses = ['no_candidate', 'upstream_error', 'stream_interrupted', 'interrupted'];
const statusLabel: Record<string, string> = {
  succeeded: '成功', no_candidate: '没有可用线路', upstream_error: '上游报错', stream_interrupted: '流中断', interrupted: '中断',
  outcome_unknown: '结果未知', cancelled: '已取消', rejected: '被拒绝', running: '进行中',
};
const shortId = (id: string) => (id.length > 14 ? `${id.slice(0, 8)}…${id.slice(-4)}` : id);

export default function RequestsView({data, range, requestId, onClearRequest}: {data: RuntimeData; range: LogRange; requestId?: string; onClearRequest: () => void}) {
  const [selected, setSelected] = useState<string|undefined>(requestId);
  useEffect(() => { setSelected(requestId); }, [requestId]);
  const summary = useQuery({queryKey: ['requests', 'summary', data.from, data.to], queryFn: () => api<RequestSummary>(`/requests/summary?from=${encodeURIComponent(data.from)}&to=${encodeURIComponent(data.to)}`), refetchInterval: 30000});
  const routes = useQuery({queryKey: ['routes'], queryFn: () => api<Route[]>('/routes'), staleTime: 60000});
  const failed = useQuery({
    queryKey: ['requests', 'failed', data.from, data.to],
    queryFn: async () => {
      const pages = await Promise.all(failedStatuses.map(status => api<RequestPage>(`/requests?status=${status}&from=${encodeURIComponent(data.from)}&to=${encodeURIComponent(data.to)}&page=1&pageSize=50`)));
      const items = pages.flatMap(page => page.items);
      items.sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt));
      return {items, total: pages.reduce((sum, page) => sum + page.total, 0)};
    },
    refetchInterval: 30000,
  });
  const funnel = useMemo(() => gateFunnel(data.gate), [data.gate]);
  const outcomes = useMemo(() => fallbackOutcomes(data.gate), [data.gate]);
  const hours = useMemo(() => hourlyGate(data.gate, data.fromMs, data.toMs), [data.gate, data.fromMs, data.toMs]);
  const byRequest = useMemo(() => groupGateByRequest(data.gate as GateEvent[]), [data.gate]);
  const availability = useMemo(() => routeAvailability(data.gate as GateEvent[]), [data.gate]);
  const routeName = useMemo(() => new Map((routes.data || []).map(route => [route.id, route])), [routes.data]);

  if (data.loading) return <div className="rt-log is-loading">{Array.from({length: 4}, (_, index) => <Skeleton key={index} active title={false} paragraph={{rows: 3}}/>)}</div>;
  const gatePending = data.pending.gate;
  const byStatus = summary.data?.byStatus || [];
  const total = summary.data?.total || 0;
  const succeeded = byStatus.find(bucket => bucket.name === 'succeeded')?.count || 0;
  const maxChosen = hours.reduce((peak, bucket) => Math.max(peak, bucket.chosen), 1);
  const maxAbnormal = hours.reduce((peak, bucket) => Math.max(peak, bucket.fallback + bucket.noCandidate), 1);
  const failedItems = failed.data?.items || [];

  return <>
    {data.gateTruncated && <Alert type="warning" showIcon title="选路记录太多，统计不完整" description="只统计了最近的一部分选路记录；把时间范围调小即可看到完整结果。"/>}
    <section className="rt-bd-panel">
      <header><h3>请求漏斗（{logRangeText[range]}）</h3><span className="muted">请求数来自请求表；选路次数来自选路事件，两者口径不同，分开展示</span></header>
      {gatePending ? <Skeleton active title={false} paragraph={{rows: 3}}/> : <>
      <div className="rt-rq-funnel">
        <div className="rt-rq-step"><span>请求</span><strong>{total.toLocaleString('zh-CN')}</strong><em>{total ? `成功率 ${(succeeded / total * 100).toFixed(1)}%` : '—'}</em></div>
        <div className="rt-rq-step is-ok"><span>成功</span><strong>{succeeded.toLocaleString('zh-CN')}</strong><em>正常选中 {funnel.chosen.toLocaleString('zh-CN')} 次</em></div>
        <div className="rt-rq-step is-wait"><span>兜底放行</span><strong>{funnel.fallbacks}</strong><em>所有线路都不可用时临时放行</em></div>
        <div className="rt-rq-step is-act"><span>没有可用线路</span><strong>{funnel.noCandidate}</strong><em>这些请求返回 503</em></div>
      </div>
      <div className="rt-rq-sub">
        {byStatus.filter(bucket => bucket.name !== 'succeeded').map(bucket => <Tag key={bucket.name} color={bucket.name === 'no_candidate' ? 'red' : 'orange'}>{statusLabel[bucket.name] || bucket.name} {bucket.count}</Tag>)}
        <span className="muted">兜底放行的去向：{outcomes.rescued} 次救回，{outcomes.abandoned} 次仍然没有可用线路（按请求号配对，没有请求号的选路不参与）</span>
      </div>
      {summary.data && <p className="muted">耗时分位：p50 {summary.data.durationMs.p50} ms · p95 {summary.data.durationMs.p95} ms · 最大 {summary.data.durationMs.max} ms（采样 {summary.data.durationMs.sampled} 次）</p>}
      </>}
    </section>

    <section className="rt-bd-panel">
      <header><h3>按小时的选路结果</h3><span className="muted">灰色是正常选中的次数（按自己的最大值缩放），彩色是异常：兜底放行与没有可用线路</span></header>
      {gatePending ? <Skeleton active title={false} paragraph={{rows: 4}}/> : hours.length === 0 ? <Empty description="这段时间没有选路记录"/> : <>
        <div className="rt-rq-hours">
          {hours.map(bucket => {
            const abnormal = bucket.fallback + bucket.noCandidate;
            const title = `${formatClock(bucket.start)}　正常选中 ${bucket.chosen} · 兜底放行 ${bucket.fallback} · 没有可用线路 ${bucket.noCandidate}`;
            return <Tooltip key={bucket.start} title={title}><div className="rt-rq-hour">
              <div className="rt-rq-hour-bar" style={{height: `${Math.max(4, bucket.chosen / maxChosen * 100)}%`}}>
                {abnormal > 0 && <div className="rt-rq-hour-abn" style={{height: `${Math.max(8, abnormal / maxAbnormal * 100)}%`}}>
                  <i className="is-act" style={{flexGrow: bucket.noCandidate || 0}}/>
                  <i className="is-wait" style={{flexGrow: bucket.fallback || 0}}/>
                </div>}
              </div>
              <span>{formatClock(bucket.start).slice(0, 2)}</span>
            </div></Tooltip>;
          })}
        </div>
        <div className="rt-rb-axis"><span>{formatClock(data.fromMs)}</span><span>{formatClock(data.toMs)}</span></div>
      </>}
    </section>

    <section className="rt-bd-panel">
      <header><h3>路由可用性</h3><span className="muted">「配置渠道」是路由上挂的渠道数，「实际放行」是这段时间里真正被放行过的渠道数；两者差得多，说明替补用不上</span></header>
      <Table size="small" pagination={false} rowKey="routeId" loading={gatePending} dataSource={availability} columns={[
        {title: '路由', render: (_, row) => <span><strong>{routeName.get(row.routeId)?.name || `路由 #${row.routeId}`}</strong> <span className="muted">#{row.routeId}</span></span>},
        {title: '选路次数', dataIndex: 'decisions', align: 'right'},
        {title: '配置渠道', align: 'right', render: (_, row) => routeName.get(row.routeId)?.channels.length ?? row.channels},
        {title: '实际放行', dataIndex: 'eligibleChannels', align: 'right'},
        {title: '没有可用线路', dataIndex: 'noCandidate', align: 'right', render: value => (value ? <span className="rt-num-act">{value}</span> : value)},
        {title: '兜底放行', dataIndex: 'fallbacks', align: 'right'},
        {title: '主要排除原因', render: (_, row) => Object.entries(row.excluded).sort((a, b) => b[1] - a[1]).slice(0, 2).map(([reason, count]) => <Tag key={reason}>{plainGateReasonLabel(reason)} {count}</Tag>)},
        {title: '单点', render: (_, row) => (row.single ? <Tag color="red">只有一条渠道被放行过</Tag> : null)},
      ]}/>
    </section>

    <section className="rt-bd-panel">
      <header><h3>最近失败的请求</h3><span className="muted">{failed.data ? `共 ${failed.data.total} 次失败，这里列出最近 ${failedItems.length} 条` : '读取中'}</span></header>
      {failed.error && <Alert type="error" showIcon title="读取失败请求失败" description={failed.error.message}/>}
      <Table size="small" rowKey="id" pagination={{pageSize: 20, hideOnSinglePage: true}} loading={failed.isPending} dataSource={failedItems} columns={[
        {title: '时间', dataIndex: 'startedAt', width: 96, render: value => formatClock(value)},
        {title: '请求号', dataIndex: 'id', width: 150, render: value => <span className="mono" title={value}>{shortId(value)}</span>},
        {title: '下游 Key', dataIndex: 'keyName', render: (value, row) => value || `Key #${row.keyId}`},
        {title: '模型', dataIndex: 'model'},
        {title: '结果', dataIndex: 'status', width: 130, render: (value, row) => <Tag color={value === 'no_candidate' ? 'red' : 'orange'}>{statusLabel[value] || value}{row.httpStatus ? ` · ${row.httpStatus}` : ''}</Tag>},
        {title: '卡在哪一步', render: (_, row) => requestPath(byRequest.get(row.id) || []) || '没有选路记录'},
        {title: '', width: 96, render: (_, row: ProxyRequest) => <Button size="small" onClick={() => setSelected(row.id)}>看决策链</Button>},
      ]}/>
    </section>
    <DecisionChainDrawer requestId={selected} gate={data.gate as GateEvent[]} onClose={() => { setSelected(undefined); onClearRequest(); }}/>
  </>;
}
