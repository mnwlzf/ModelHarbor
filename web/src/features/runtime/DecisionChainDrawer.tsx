// 单条请求的决策链：每一次选路有哪些候选、每个候选为什么被排除、最后卡在哪一步。
//
// 选路事件（/observability/events）给契约原因，请求存档（/requests/{id}）给内部原因、
// 评分与近期表现；两者按渠道号合并，合并不到就只显示契约原因，不猜。
import {useMemo} from 'react';
import {useQuery} from '@tanstack/react-query';
import {Alert, Drawer, Skeleton, Tag} from 'antd';
import {api, observability, reasonText, strategies, type ObservabilityTrace, type RequestDetail} from '../../api';
import {plainGateReasonLabel} from '../../runtime-plain';
import {decisionChain, type ChainCandidate} from '../../runtime-requests';
import type {GateEvent} from '../../runtime-cooling';
import {formatClock} from '../../time';

const stateLabel: Record<string, string> = {healthy: '正常', degraded: '有失败但还能用', failed: '被判故障', unknown: '状态不明'};

function CandidateRow({candidate}: {candidate: ChainCandidate}) {
  const rate = candidate.effectiveRate == null ? '未知' : String(candidate.effectiveRate);
  return <tr className={candidate.eligible ? 'is-ok' : 'is-out'}>
    <td>{candidate.siteName || '未知站点'} / {candidate.tokenName || `Key #${candidate.tokenId}`}<span className="muted"> 渠道 #{candidate.channelId}{candidate.upstreamModel ? ` · ${candidate.upstreamModel}` : ''}</span></td>
    <td>{candidate.eligible ? <Tag color="green">放行</Tag> : <Tag color="red">排除</Tag>}</td>
    <td>{candidate.state ? stateLabel[candidate.state] || candidate.state : '—'}</td>
    <td>{plainGateReasonLabel(candidate.reason)}{candidate.internalReason && candidate.internalReason !== candidate.reason ? <span className="muted">（内部：{reasonText(candidate.internalReason)}）</span> : null}</td>
    <td className="num">{candidate.score == null ? '—' : candidate.score.toFixed(3)}</td>
    <td className="num">{candidate.successRate == null ? '—' : `${(candidate.successRate * 100).toFixed(1)}%`}{candidate.samples != null ? <span className="muted">（{candidate.samples} 次）</span> : null}</td>
    <td className="num">{candidate.averageTtftMs ? `${(candidate.averageTtftMs / 1000).toFixed(1)} 秒` : '—'}</td>
    <td className="num">{rate}</td>
  </tr>;
}

export default function DecisionChainDrawer({requestId, gate, onClose}: {requestId?: string; gate: GateEvent[]; onClose: () => void}) {
  const detail = useQuery({queryKey: ['requests', 'detail', requestId], queryFn: () => api<RequestDetail>('/requests/' + encodeURIComponent(requestId || '')), enabled: !!requestId});
  const trace = useQuery({queryKey: ['observability', 'trace', requestId], queryFn: () => observability<ObservabilityTrace>('/observability/requests/' + encodeURIComponent(requestId || '') + '/trace'), enabled: !!requestId, retry: false});
  const chain = useMemo(() => (detail.data ? decisionChain({request: detail.data.request, attempts: detail.data.attempts, gate: gate.filter(event => event.requestId === requestId), trace: trace.data}) : undefined), [detail.data, trace.data, gate, requestId]);
  const request = detail.data?.request;
  return <Drawer open={!!requestId} onClose={onClose} size={880} title={requestId ? `请求决策链 · ${requestId}` : '请求决策链'} destroyOnHidden>
    {detail.isPending && <Skeleton active paragraph={{rows: 6}}/>}
    {detail.error && <Alert type="error" showIcon title="读取请求详情失败" description={detail.error.message}/>}
    {request && chain && <>
      <div className="rt-chain-head">
        <span><strong>{request.keyName || `Key #${request.keyId}`}</strong> · {request.model} · {request.protocol}</span>
        <span className="muted">路由 #{request.routeId} 版本 {request.decision?.routeVersion ?? '—'} · {strategies.find(item => item.value === request.decision?.strategy)?.label || '策略待确认'} · 开始 {formatClock(request.startedAt)}</span>
      </div>
      <ol className="rt-chain">
        {chain.steps.map(step => <li key={step.key} className={`is-${step.tone}`}>
          <time>{formatClock(step.at)}</time>
          <div className="rt-chain-card">
            <strong>{step.title}</strong>
            {step.detail && <p>{step.detail}</p>}
            {step.candidates && step.candidates.length > 0 && <table className="rt-chain-table">
              <thead><tr><th>候选</th><th>结果</th><th>当时状态</th><th>原因</th><th>评分</th><th>近期成功率</th><th>平均首字</th><th>有效倍率</th></tr></thead>
              <tbody>{step.candidates.map(candidate => <CandidateRow key={`${step.key}-${candidate.channelId}`} candidate={candidate}/>)}</tbody>
            </table>}
          </div>
        </li>)}
      </ol>
      {!chain.internalReasons && <p className="muted">这条请求的最终决策没有存档（或与选路事件的渠道对不上），所以只显示契约原因，没有评分与近期表现。</p>}
      {chain.fixes.length > 0 && <section className="rt-chain-fixes">
        <h3>怎么修</h3>
        {chain.fixes.map(fix => <div key={fix.title} className="rt-chain-fix"><strong>{fix.title}</strong><p>{fix.detail}</p></div>)}
      </section>}
    </>}
  </Drawer>;
}
