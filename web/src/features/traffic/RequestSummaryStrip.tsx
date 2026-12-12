import {Space,Tag,Tooltip,Typography} from 'antd';
import type {RequestSummary} from '../../api';
import StatGrid,{type StatItem} from '../../components/StatGrid';
import {statusMeta} from '../../log-view';
import {latencyHint,latencyText,modelChips,percentText,reasonChips,statusBuckets,statusLabel,summaryCounts,successRate,switchedHint,tokenTextOf,tokenTotal,usageHint} from '../../request-summary';

// 概览条回答「这段流量怎么了」，所以只放会被追着问的数：多少、成不成、慢不慢、
// 有没有换线路、花了多少 Token。每个数都能点成筛选条件，从结论直接下钻到证据。
type Props = {
  summary?: RequestSummary;
  loading: boolean;
  status?: string;
  errorCode?: string;
  model?: string;
  onStatus: (value: string | undefined) => void;
  onReason: (value: string | undefined) => void;
  onModel: (value: string | undefined) => void;
};

// 点已选中的标签等于取消该条件，避免「点一次进得去、出不来」。
const toggle = (current: string | undefined, next: string) => (current === next ? undefined : next);

export default function RequestSummaryStrip({summary,loading,status,errorCode,model,onStatus,onReason,onModel}:Props){
  const counts=summaryCounts(summary?.byStatus);
  const rate=successRate(counts);
  const durations=summary?.durationMs;
  const tokens=tokenTotal(summary);
  const switchedShare=summary&&summary.total?`${((summary.switched/summary.total)*100).toFixed(1)}% 的请求换过线路`:'—';
  const cards:StatItem[]=[
    {key:'total',label:'请求总数',value:summary?summary.total.toLocaleString():'—',loading,hint:'当前筛选条件下的全部请求，包含进行中与已取消的。',note:summary?`成功 ${counts.ok} · 失败 ${counts.failed}${counts.unknown?` · 结果未知 ${counts.unknown}`:''}${counts.cancelled?` · 取消 ${counts.cancelled}`:''}${counts.running?` · 进行中 ${counts.running}`:''}`:'读取中'},
    {key:'rate',label:'成功率',value:percentText(rate),loading,hint:'成功率 = 成功 ÷（成功 + 失败 + 结果未知）。进行中还没有结论，客户端取消不算服务失败，两者都不进分母；结果未知与进程中断没有给调用方可用响应，计入分母，但在请求总数里单独列出。',note:counts.finished===0?'还没有已结束的请求':'成功 ÷（成功 + 失败 + 结果未知）'},
    {key:'p50',label:'耗时 P50',value:durations&&durations.sampled?latencyText(durations.p50):'—',loading,hint:latencyHint(summary),note:durations&&durations.sampled?`P95 ${latencyText(durations.p95)} · 最慢 ${latencyText(durations.max)}`:'没有已结束的请求'},
    {key:'switched',label:'候选切换',value:summary?summary.switched.toLocaleString():'—',loading,hint:switchedHint(summary),note:switchedShare},
    {key:'tokens',label:'Token 合计',value:tokenTextOf(tokens),loading,hint:usageHint(summary),note:summary?`输入 + 输出，${summary.usage.reported} 条实报`:'只计上游实报'},
  ];
  const statuses=statusBuckets(summary);
  const reasons=reasonChips(summary);
  const models=modelChips(summary);
  const empty=!summary||summary.total===0;
  return <>
    <StatGrid items={cards}/>
    {empty
      ? <Space wrap size={6} className="stat-chips"><Typography.Text type="secondary">当前筛选下没有请求，没有可下钻的状态、原因或模型</Typography.Text></Space>
      : <>
        <Space wrap size={[6,6]} className="stat-chips">
          <Tooltip title="点一下只看这个状态，再点一下取消"><Typography.Text type="secondary">状态</Typography.Text></Tooltip>
          {statuses.map(bucket=><Tag key={bucket.name} color={status===bucket.name?'blue':statusMeta[bucket.name]?.color||'default'} onClick={()=>onStatus(toggle(status,bucket.name))}>
            {statusLabel(bucket.name)} {bucket.count}
          </Tag>)}
        </Space>
        {reasons.length>0&&<Space wrap size={[6,6]} className="stat-chips">
          <Tooltip title="点一下只看这个原因码，再点一下取消"><Typography.Text type="secondary">失败原因</Typography.Text></Tooltip>
          {reasons.map(chip=><Tag key={chip.code} color={errorCode===chip.code?'red':'default'} onClick={()=>onReason(toggle(errorCode,chip.code))}>
            {chip.label} {chip.count}
          </Tag>)}
        </Space>}
        {models.length>0&&<Space wrap size={[6,6]} className="stat-chips">
          <Tooltip title="点一下只看这个模型，再点一下取消"><Typography.Text type="secondary">模型</Typography.Text></Tooltip>
          {models.map(chip=><Tag key={chip.model} color={model===chip.model?'blue':'default'} onClick={()=>onModel(toggle(model,chip.model))}>
            {chip.model} {chip.count}
          </Tag>)}
        </Space>}
      </>}
  </>;
}
