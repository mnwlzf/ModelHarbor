// 态势大盘：现在哪里坏了、影响多大、是不是多个站点同时坏。
//
// 三块：顶部指标、站点健康矩阵 + 需要处理、故障时间带。全部来自已有接口的聚合
// （见 runtime-board.ts），点任意一把 Key 进入它的诊断页。
import {useMemo} from 'react';
import {useQuery} from '@tanstack/react-query';
import {Alert, Empty, Skeleton, Tooltip} from 'antd';
import {api, type RequestSummary} from '../../api';
import {logRangeMs, logRangeText, type LogRange} from '../../probeFlowText';
import {attentionItems, boardKpis, failureRibbons, keyLabels, protocolShort, siteMatrix, type Ribbon} from '../../runtime-board';
import {coolingByToken} from '../../runtime-cooling';
import {formatClock} from '../../time';
import type {RuntimeData} from './useRuntimeData';

const bucketMsFor = (range: LogRange) => ({'1h': 5 * 60_000, '6h': 15 * 60_000, '24h': 30 * 60_000, '7d': 3 * 3_600_000})[range];

const level = (value: number, peak: number) => (value <= 0 || peak <= 0 ? 0 : Math.min(4, Math.max(1, Math.ceil(value / peak * 4))));

function RibbonRow({ribbon, from, bucketMs}: {ribbon: Ribbon; from: number; bucketMs: number}) {
  return <div className="rt-rb-row">
    <span className="rt-rb-label" title={ribbon.label}>{ribbon.label}</span>
    <div className="rt-rb-cells">
      {ribbon.buckets.map((value, index) => {
        const start = from + index * bucketMs;
        const title = `${formatClock(start)}–${formatClock(start + bucketMs)}　${ribbon.label}：${value}`;
        return <Tooltip key={index} title={title}><i className={`rt-rb-cell lv-${level(value, ribbon.peak)}`}/></Tooltip>;
      })}
    </div>
    <span className="rt-rb-total">{ribbon.total}</span>
  </div>;
}

export default function BoardView({data, range, onOpenKey}: {data: RuntimeData; range: LogRange; onOpenKey: (tokenId: number) => void}) {
  const cooling = useMemo(() => coolingByToken(data.gate), [data.gate]);
  const input = useMemo(() => ({keys: data.keys, lines: data.lines, cooling, transitions: data.transitions, probeItems: data.probeItems, budgetEvents: data.budgetEvents, gate: data.gate}), [data.keys, data.lines, cooling, data.transitions, data.probeItems, data.budgetEvents, data.gate]);
  const matrix = useMemo(() => siteMatrix(input), [input]);
  const attention = useMemo(() => attentionItems(input), [input]);
  const labels = useMemo(() => keyLabels(data.keys), [data.keys]);
  const bucketMs = bucketMsFor(range);
  const ribbons = useMemo(() => failureRibbons({...input, from: data.fromMs, to: data.toMs, bucketMs}), [input, data.fromMs, data.toMs, bucketMs]);
  const requests = useQuery({queryKey: ['requests', 'summary', data.from, data.to], queryFn: () => api<RequestSummary>(`/requests/summary?from=${encodeURIComponent(data.from)}&to=${encodeURIComponent(data.to)}`), refetchInterval: 30000});
  const budgetItems = data.budget.data?.items || [];
  const kpis = useMemo(() => boardKpis({
    requests: requests.data, gate: data.gate, probeItems: data.probeItems, lines: data.lines,
    budget: data.budget.data ? {used: budgetItems.reduce((sum, item) => sum + item.used, 0), rejected: budgetItems.reduce((sum, item) => sum + item.rejected, 0)} : undefined,
    gateTruncated: data.gateTruncated, probesTruncated: data.probesTruncated, gatePending: data.pending.gate, probesPending: data.pending.probes,
  }), [requests.data, data.gate, data.probeItems, data.lines, data.budget.data, data.gateTruncated, data.probesTruncated, data.pending.gate, data.pending.probes]);

  if (data.loading) return <div className="rt-log is-loading">{Array.from({length: 5}, (_, index) => <Skeleton key={index} active title={false} paragraph={{rows: 2}}/>)}</div>;
  const eventsPending = data.pending.gate || data.pending.transitions;
  const truncated = data.gateTruncated || data.transitionsTruncated || data.probesTruncated;
  return <>
    {truncated && <Alert type="warning" showIcon title="这段时间的记录太多，统计不完整" description="选路、线路状态或探测记录超过了单次能取回的上限，下面只统计了最近的一部分。把时间范围调小即可看到完整结果。"/>}
    <section className="rt-bd-kpis">
      {kpis.map(kpi => <div key={kpi.key} className={`rt-bd-kpi is-${kpi.tone}`}>
        <span className="rt-bd-kpi-label">{kpi.label}</span>
        <strong>{kpi.value}</strong>
        <span className="rt-bd-kpi-sub">{kpi.sub}</span>
      </div>)}
    </section>
    <div className="rt-bd-cols">
      <section className="rt-bd-panel">
        <header><h3>站点健康矩阵</h3><span className="muted">每把 Key 一个格子；C / M / R 是 Chat / Messages / Responses 线路的当前状态</span></header>
        {matrix.length === 0
          ? <Empty description="还没有 Key 参与自动检查"/>
          : matrix.map(site => <div className="rt-bd-site" key={site.siteId}>
            <div className="rt-bd-site-head">
              <strong>{site.siteName}</strong>
              <span className="muted">{site.keys.length} 把 Key{site.failedLines ? ` · ${site.failedLines} 条线路故障` : ''}{site.coolingEvents ? ` · 被判故障 ${site.coolingEvents} 次` : ''}</span>
            </div>
            <div className="rt-bd-cells">
              {site.keys.map(item => <button type="button" key={item.key.tokenId} className={`rt-bd-cell is-${item.state.tone}`} onClick={() => onOpenKey(item.key.tokenId)} title={item.state.reason}>
                <span className="rt-bd-cell-name">{item.key.tokenName || `Key #${item.key.tokenId}`}</span>
                <span className="rt-bd-pills">
                  {item.lines.map(line => <i key={line.protocol} className={`rt-pill is-${line.tone}`} title={`${protocolShort[line.protocol] || line.protocol}：${line.label}${line.reason ? `（${line.reason}）` : ''}`}>{line.letter}</i>)}
                </span>
                <span className="rt-bd-cell-meta">
                  {item.cooling && item.cooling.events > 0 && <em className="is-act">被判故障 {item.cooling.events} 次</em>}
                  {item.probeAuthRejected > 0 && <em>探测 403 × {item.probeAuthRejected}</em>}
                  {item.flaps >= 4 && <em>抖动 {item.flaps} 次</em>}
                  {item.key.queueLen > 0 && <em>排队 {item.key.queueLen}{item.key.overdueCount ? `（逾期 ${item.key.overdueCount}）` : ''}</em>}
                  {item.pausedAt && item.probesAfterPause > 0 && <em className="is-wait">标记暂停但仍在探测</em>}
                </span>
              </button>)}
            </div>
          </div>)}
      </section>
      <section className="rt-bd-panel rt-bd-attention">
        <header><h3>需要处理</h3><span className="muted">按影响排序，同一类合并成一条</span></header>
        {eventsPending
          ? <Skeleton active title={false} paragraph={{rows: 6}}/>
          : attention.length === 0
            ? <Empty description="现在没有需要处理的事"/>
            : attention.map(item => <article key={item.key} className={`rt-bd-att is-${item.tone}`}>
            <strong>{item.title}</strong>
            <p>{item.detail}</p>
            <p className="muted">影响：{item.impact}{item.sinceAt ? ` · 最早自 ${formatClock(item.sinceAt)} 起` : ''}</p>
            <div className="rt-bd-att-keys">
              {item.tokenIds.slice(0, 6).map(tokenId => <button type="button" key={tokenId} className="rt-link" onClick={() => onOpenKey(tokenId)}>{labels.get(tokenId) || `Key #${tokenId}`}</button>)}
              {item.tokenIds.length > 6 && <span className="muted">等 {item.tokenIds.length} 把</span>}
            </div>
          </article>)}
      </section>
    </div>
    <section className="rt-bd-panel">
      <header><h3>故障时间带（{logRangeText[range]}）</h3><span className="muted">每格 {bucketMs >= 3_600_000 ? `${bucketMs / 3_600_000} 小时` : `${bucketMs / 60_000} 分钟`}；颜色越深，这一格处于故障状态的线路越多。同一列多个站点一起变深，是站点或上游的问题</span></header>
      {eventsPending
        ? <Skeleton active title={false} paragraph={{rows: 4}}/>
        : ribbons.sites.length === 0 && ribbons.requests.total === 0
          ? <Empty description="这段时间没有线路故障，也没有请求异常"/>
          : <div className="rt-rb">
            {ribbons.sites.map(ribbon => <RibbonRow key={ribbon.key} ribbon={ribbon} from={data.fromMs} bucketMs={bucketMs}/>)}
            <RibbonRow ribbon={ribbons.requests} from={data.fromMs} bucketMs={bucketMs}/>
            <div className="rt-rb-axis"><span>{formatClock(data.fromMs)}</span><span>{formatClock(data.fromMs + logRangeMs[range] / 2)}</span><span>{formatClock(data.toMs)}</span></div>
          </div>}
    </section>
  </>;
}
