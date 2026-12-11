// 观测页面（docs/probe-observability.md §5）：运行概况 / 运行记录 / 线路状态 / 检查额度
// 四个页签，加一个可从任意入口打开的选路过程抽屉。
//
// 面向普通运维：默认用 runtime-plain.ts 的通俗说法（线路、检查、额度、要不要处理），
// 打开「技术细节」后恢复契约里的原始说法与原始字段（探针、渠道、预算、HTTP、token）。
// 所有枚举都走中文映射，未知码回落中文；渠道状态走统一状态层（可用/未验证/受阻）。
import {useEffect,useMemo,useState} from 'react';
import {Alert,App,Button,Card,Descriptions,Drawer,Empty,Input,Popconfirm,Progress,Segmented,Select,Skeleton,Space,Table,Tag,Tooltip} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {observability,observabilityPost,protocolOptions,reasonText,type ObservabilityBudget,type ObservabilityChannel,type ObservabilityChannelTimeline,type ObservabilityEvent,type ObservabilityEventsPage,type ObservabilitySummary,type ObservabilityTrace} from '../../api';
import {observabilityStatus} from '../../status.ts';
import {refreshEvery,updatedLabel} from '../../refresh.ts';
import {
  formatProbeCountdown,localInputToRFC3339,observabilityAttemptStatusLabel,observabilityCapabilityLabel,observabilityEventsQuery,observabilityKindLabel,observabilityKindText,
  observabilityOutcomeColor,observabilityOutcomeLabel,observabilityOutcomeOptions,observabilityPercent,observabilityReasonLabel,
  observabilityTriggerLabel,observabilityTriggerText,observabilityWindowText,probeTimestamp,rfc3339ToLocalInput,
  type ProbeFlowQuery,type ProbeFlowTab,
} from '../../probeFlowText';
import {
  plainBudgetSentence,plainChannelReasonLabel,plainChannelState,plainEventSentence,plainGateReasonLabel,plainKindLabel,plainKindText,
  plainOutcomeColor,plainOutcomeLabel,plainTriggerLabel,type PlainTone,
} from '../../runtime-plain';

export type ObservabilityUpdate=(patch:Record<string,string|number|undefined>,tab?:ProbeFlowTab)=>void;
// details 由页面统一控制：整页一个「技术细节」开关，普通运维默认只看到通俗说法。
export type TabProps={query:ProbeFlowQuery;update:ObservabilityUpdate;active:boolean;details:boolean;onTrace:(requestId:string)=>void};

const protocolLabel=(value?:string)=>value?(protocolOptions.find(option=>option.value===value)?.label||'其他协议'):'—';
const keyLabel=(tokenId:number,names:Map<number,string>)=>tokenId?(names.get(tokenId)||`Key #${tokenId}`):'—';
const toneColor=(tone:PlainTone)=>tone==='ok'?'green':tone==='act'?'red':'orange';
const seconds=(ms?:number|null)=>ms==null?'—':`${(ms/1000).toFixed(1)} 秒`;
const useNow=(active:boolean)=>{
  const[now,setNow]=useState(()=>Date.now());
  useEffect(()=>{if(!active)return;const timer=window.setInterval(()=>setNow(Date.now()),1000);return()=>window.clearInterval(timer);},[active]);
  return now;
};

// 渠道状态：技术细节里走统一状态层给「状态（原因）」与配色；通俗模式只说正常 / 有失败
// 但还能用 / 故障 / 状态不明，原始码不直接上屏。
const StateTag=({state,details}:{state?:string|null;details:boolean})=>{
  if(details){const status=observabilityStatus(state);return <Tooltip title={status.hint}><Tag color={status.color}>{status.label}</Tag></Tooltip>;}
  const plain=plainChannelState(state);
  return <Tooltip title={plain.detail}><Tag color={toneColor(plain.tone)}>{plain.label}</Tag></Tooltip>;
};
const OutcomeTag=({kind,outcome,details}:{kind?:string|null;outcome?:string|null;details:boolean})=>
  details
    ?<Tag color={observabilityOutcomeColor(kind,outcome)}>{observabilityOutcomeLabel(kind,outcome)}</Tag>
    :<Tag color={plainOutcomeColor(kind,outcome)}>{plainOutcomeLabel(kind,outcome)}</Tag>;

// 每个视图都要有加载态与错误态；错误态给重试，避免只能刷新整页。
function QueryState({query,children}:{query:{isPending:boolean;error:Error|null;refetch:()=>void};children:React.ReactNode}){
  if(query.error)return <Alert type="error" showIcon title="读取观测数据失败" description={query.error.message} action={<Button size="small" onClick={()=>query.refetch()}>重试</Button>}/>;
  if(query.isPending)return <Card size="small"><Skeleton active paragraph={{rows:6}}/></Card>;
  return <>{children}</>;
}

export function ObservabilityOverview({query,update,active,details}:TabProps){
  const summary=useQuery({queryKey:['observability','summary',query.window],queryFn:()=>observability<ObservabilitySummary>('/observability/summary?window='+query.window),refetchInterval:refreshEvery.runtime,enabled:active});
  const data=summary.data;
  // 通俗卡片只回答「有没有问题、要不要处理」；技术卡片保留原来的口径与字段。
  const plainCards=data?[
    {key:'probes',label:'检查成功率',value:data.probes.total?observabilityPercent(data.probes.healthy/data.probes.total):'—',note:`共 ${data.probes.total} 次检查 · 未通过 ${data.probes.failed}`,go:()=>update({kind:'probe.result',outcome:'',requestId:''},'obs-events')},
    {key:'gate',label:'找不到可用线路的请求',value:data.gate.noCandidate,note:`共 ${data.gate.requests} 次请求 · ${data.gate.degradedFallback} 次临时放行`,go:()=>update({kind:'gate.decision',outcome:'no_candidate',requestId:''},'obs-events')},
    {key:'channels',label:'故障线路',value:data.channels.failed,note:`共 ${data.channels.total} 条 · 有失败但还能用 ${data.channels.degraded} · 状态不明 ${data.channels.unknown}`,go:()=>update({channelView:'all'},'obs-channels')},
    {key:'budget',label:'今天还能检查',value:Math.max(0,data.budget.limit-data.budget.used),note:`已用 ${data.budget.used} / ${data.budget.limit}${data.budget.rejected?` · 被额度拦下 ${data.budget.rejected} 次`:''}${data.budget.paused?' · 自动检查已暂停':''}`,go:()=>update({},'obs-budget')},
    {key:'degrade',label:'自动换线路重试',value:data.degrade.retries,note:`成功 ${data.degrade.success} · 某项功能暂时停用 ${data.degrade.blockedCapabilities}`,go:()=>update({kind:'degrade.retry',outcome:'',requestId:''},'obs-events')},
  ]:[];
  const technicalCards=data?[
    {key:'probes',label:'探测次数',value:data.probes.total,note:`成功率 ${data.probes.total?observabilityPercent(data.probes.healthy/data.probes.total):'—'} · ${data.probes.tokens} token · 平均 ${data.probes.avgDurationMs} ms`,go:()=>update({kind:'probe.result',outcome:'',requestId:''},'obs-events')},
    {key:'gate',label:'无候选（503）',value:data.gate.noCandidate,note:`请求 ${data.gate.requests} · 兜底放行 ${data.gate.degradedFallback}`,go:()=>update({kind:'gate.decision',outcome:'no_candidate',requestId:''},'obs-events')},
    {key:'channels',label:'故障 / 降级渠道',value:`${data.channels.failed} / ${data.channels.degraded}`,note:`共 ${data.channels.total} 条 · 未知 ${data.channels.unknown}`,go:()=>update({channelView:'all'},'obs-channels')},
    {key:'budget',label:'预算余量',value:Math.max(0,data.budget.limit-data.budget.used),note:`已用 ${data.budget.used}/${data.budget.limit} · 拦截 ${data.budget.rejected}${data.budget.paused?' · 已暂停探测':''}`,go:()=>update({},'obs-budget')},
    {key:'degrade',label:'降级重试',value:data.degrade.retries,note:`成功 ${data.degrade.success} · 能力熔断 ${data.degrade.blockedCapabilities}`,go:()=>update({kind:'degrade.retry',outcome:'',requestId:''},'obs-events')},
  ]:[];
  const cards=details?technicalCards:plainCards;
  const triggers=data?Object.entries(data.probes.byTrigger):[];
  const rejects=data?Object.entries(data.gate.rejectedReasons):[];
  return <>
    <Space wrap style={{marginBottom:16}}>
      <Select style={{width:150}} value={query.window} options={Object.entries(observabilityWindowText).map(([value,label])=>({value,label}))} onChange={value=>update({window:value})}/>
      <span className="muted">点击卡片可以看对应的明细；{updatedLabel(summary.dataUpdatedAt, refreshEvery.runtime)}。</span>
    </Space>
    <QueryState query={summary}>
      {data&&<>
        <div className="obs-cards">
          {cards.map(card=><Card key={card.key} size="small" hoverable className="obs-card" onClick={card.go}>
            <div className="obs-card-label">{card.label}</div>
            <div className="obs-card-value">{card.value}</div>
            <div className="obs-card-note">{card.note}</div>
          </Card>)}
        </div>
        <div className="obs-breakdowns">
          <Card size="small" title={details?'探测触发分布':'检查原因分布'}>
            {triggers.length?<Space wrap size={[8,8]}>{triggers.map(([trigger,count])=><Tag key={trigger}>{details?observabilityTriggerLabel(trigger):plainTriggerLabel(trigger)} {count}</Tag>)}</Space>:<Empty description="这段时间没有检查" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
            {data.probes.droppedEvents>0&&<Alert style={{marginTop:12}} type="warning" showIcon title={`有 ${data.probes.droppedEvents} 条记录因为写入队列已满被丢弃`}/>}
          </Card>
          <Card size="small" title={details?'候选排除原因':'为什么没选到线路'}>
            {rejects.length?<Space wrap size={[8,8]}>{rejects.map(([reason,count])=><Tag key={reason}>{details?observabilityReasonLabel('gate.decision',reason):plainGateReasonLabel(reason)} {count}</Tag>)}</Space>:<Empty description="这段时间没有线路被排除" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
          </Card>
        </div>
      </>}
    </QueryState>
  </>;
}

export function ObservabilityEvents({query,update,active,details,onTrace}:TabProps){
  const[cursors,setCursors]=useState<string[]>(['']);const[index,setIndex]=useState(0);
  const[requestDraft,setRequestDraft]=useState(query.requestId);
  useEffect(()=>{setRequestDraft(query.requestId)},[query.requestId]);
  // 筛选条件一变就回到第一页，否则旧游标会指向不存在的页。
  useEffect(()=>{setCursors(['']);setIndex(0)},[query.kind,query.tokenId,query.requestId,query.outcome,query.from,query.to]);
  const eventsQuery=observabilityEventsQuery({kind:query.kind,tokenId:query.tokenId,requestId:query.requestId,outcome:query.outcome,from:query.from,to:query.to,cursor:cursors[index],limit:20});
  const events=useQuery({queryKey:['observability','events',eventsQuery],queryFn:()=>observability<ObservabilityEventsPage>('/observability/events?'+eventsQuery),refetchInterval:refreshEvery.runtime,enabled:active});
  const channels=useQuery({queryKey:['observability','channels'],queryFn:()=>observability<{items:ObservabilityChannel[]}>('/observability/channels'),enabled:active});
  const names=useMemo(()=>new Map((channels.data?.items||[]).map(item=>[item.tokenId,item.tokenName])),[channels.data]);
  const clear=()=>update({kind:'',tokenId:'',requestId:'',outcome:'',from:'',to:''});
  const nextCursor=events.data?.nextCursor||'';
  const goNext=()=>{if(!nextCursor)return;setCursors(list=>[...list.slice(0,index+1),nextCursor]);setIndex(index+1)};
  const goPrev=()=>{if(index>0)setIndex(index-1)};
  const plainColumns=[
    {title:'时间',dataIndex:'at',width:160,render:(value:string)=><time dateTime={value}>{probeTimestamp(value)}</time>},
    {title:'发生了什么',key:'what',width:340,render:(_:unknown,item:ObservabilityEvent)=><span>{plainEventSentence(item,reasonText)}</span>},
    {title:'线路',dataIndex:'tokenId',width:150,render:(value:number)=>keyLabel(value,names)},
    {title:'模型',dataIndex:'model',width:200,render:(value:string)=>value||'—'},
    {title:'操作',key:'ops',width:120,fixed:'right' as const,render:(_:unknown,item:ObservabilityEvent)=>item.requestId?<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>查看选路过程</Button>:<span className="muted">—</span>},
  ];
  const technicalColumns=[
    {title:'时间',dataIndex:'at',width:160,render:(value:string)=><time dateTime={value}>{probeTimestamp(value)}</time>},
    {title:'类型',dataIndex:'kind',width:120,render:(value:string)=><Tag color="blue">{observabilityKindLabel(value)}</Tag>},
    {title:'渠道',dataIndex:'tokenId',width:150,render:(value:number)=>keyLabel(value,names)},
    {title:'模型 / 协议',key:'model',width:200,render:(_:unknown,item:ObservabilityEvent)=><span>{item.model||'—'}<div className="muted">{protocolLabel(item.protocol)}</div></span>},
    {title:'结果',key:'outcome',width:130,render:(_:unknown,item:ObservabilityEvent)=><OutcomeTag kind={item.kind} outcome={item.outcome} details/>},
    {title:'原因',key:'reason',width:230,render:(_:unknown,item:ObservabilityEvent)=>observabilityReasonLabel(item.kind,item.reason,reasonText)},
    {title:'触发',dataIndex:'trigger',width:120,render:(value?:string)=>value?observabilityTriggerLabel(value):'—'},
    {title:'HTTP / 耗时',key:'http',width:130,render:(_:unknown,item:ObservabilityEvent)=>item.httpStatus||item.durationMs?`${item.httpStatus||'—'} · ${item.durationMs||0} ms`:'—'},
    {title:'token',key:'tokens',width:110,render:(_:unknown,item:ObservabilityEvent)=>item.tokensIn!=null||item.tokensOut!=null?`${item.tokensIn??0} / ${item.tokensOut??0}`:'—'},
    {title:'操作',key:'ops',width:90,fixed:'right' as const,render:(_:unknown,item:ObservabilityEvent)=>item.requestId?<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>决策链</Button>:<span className="muted">—</span>},
  ];
  return <>
    <div className="obs-filters">
      <Select allowClear placeholder="全部事件类型" style={{width:170}} value={query.kind||undefined} options={Object.entries(details?observabilityKindText:plainKindText).map(([value,label])=>({value,label}))} onChange={value=>update({kind:value,outcome:''})}/>
      <Select allowClear showSearch optionFilterProp="label" placeholder="全部线路" style={{width:200}} value={query.tokenId} options={(channels.data?.items||[]).map(item=>({value:item.tokenId,label:`${item.tokenName||'Key #'+item.tokenId} · ${protocolLabel(item.protocol)}`}))} onChange={value=>update({tokenId:value})}/>
      <Select allowClear placeholder="全部结果" style={{width:160}} value={query.outcome||undefined} options={observabilityOutcomeOptions(query.kind).map(option=>({value:option.value,label:details?option.label:plainOutcomeLabel(query.kind||undefined,option.value)}))} onChange={value=>update({outcome:value})}/>
      <Input.Search placeholder="请求编号" allowClear style={{width:220}} value={requestDraft} onChange={event=>setRequestDraft(event.target.value)} onSearch={value=>update({requestId:value.trim()})}/>
      <Input type="datetime-local" style={{width:200}} value={rfc3339ToLocalInput(query.from)} onChange={event=>update({from:localInputToRFC3339(event.target.value)})}/>
      <span className="muted">至</span>
      <Input type="datetime-local" style={{width:200}} value={rfc3339ToLocalInput(query.to)} onChange={event=>update({to:localInputToRFC3339(event.target.value)})}/>
      <Button onClick={clear}>清除筛选</Button>
    </div>
    {events.error&&<Alert type="error" showIcon title="读取事件流失败" description={events.error.message} action={<Button size="small" onClick={()=>events.refetch()}>重试</Button>} style={{marginBottom:12}}/>}
    <Table<ObservabilityEvent> size="small" rowKey="id" loading={events.isPending} dataSource={events.data?.items} scroll={{x:details?1180:1000}} pagination={false}
      expandable={details?{rowExpandable:item=>Object.keys(item.fields||{}).length>0,expandedRowRender:item=><pre className="obs-fields">{JSON.stringify(item.fields,null,2)}</pre>}:undefined}
      locale={{emptyText:<Empty description="该筛选条件下暂无事件"><p className="muted" style={{maxWidth:440,margin:'0 auto 12px'}}>可能原因：该时间段没有产生记录；筛选条件过窄；记录已按保留期（默认 7 天）清理。</p><Button onClick={clear}>清除筛选</Button></Empty>}}
      columns={details?technicalColumns:plainColumns}/>
    <div className="obs-pager">
      <Button disabled={index===0} onClick={goPrev}>上一页</Button>
      <span className="muted">第 {index+1} 页 · 本页 {events.data?.items.length??0} 条</span>
      <Button disabled={!nextCursor} onClick={goNext}>下一页</Button>
    </div>
  </>;
}

function ChannelTimeline({tokenId,protocol,hours,active,details,onTrace}:{tokenId:number;protocol:string;hours:number;active:boolean;details:boolean;onTrace:(requestId:string)=>void}){
  const timeline=useQuery({queryKey:['observability','timeline',tokenId,protocol,hours],queryFn:()=>observability<ObservabilityChannelTimeline>(`/observability/channels/${tokenId}/${encodeURIComponent(protocol)}/timeline?hours=${hours}`),enabled:active});
  const data=timeline.data;
  return <QueryState query={timeline}>
    {data&&<div className="obs-timeline">
      <section>
        <h4>状态变化（{data.transitions.length}）</h4>
        {data.transitions.length?<ul className="obs-transitions">{data.transitions.map((item,position)=><li key={position}>
          <time dateTime={item.at}>{probeTimestamp(item.at)}</time>
          <StateTag state={item.from} details={details}/><span className="muted">→</span><StateTag state={item.to} details={details}/>
          <span>{details?observabilityReasonLabel('channel.state',item.reason,reasonText):plainChannelReasonLabel(item.reason)}</span>
          {item.cooldownUntil&&<span className="muted">{details?'冷却至':'暂停到'} {probeTimestamp(item.cooldownUntil)}</span>}
        </li>)}</ul>:<Empty description="这段时间没有状态变化" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
      <section>
        <h4>{details?'探针':'检查记录'}（{data.probes.length}）</h4>
        {data.probes.length?<Table<ObservabilityEvent> size="small" rowKey="id" pagination={false} dataSource={data.probes} columns={details?[
          {title:'时间',dataIndex:'at',width:160,render:(value:string)=>probeTimestamp(value)},
          {title:'结果',key:'outcome',width:120,render:(_:unknown,item:ObservabilityEvent)=><OutcomeTag kind={item.kind} outcome={item.outcome} details/>},
          {title:'触发',dataIndex:'trigger',width:120,render:(value?:string)=>observabilityTriggerLabel(value)},
          {title:'原因',key:'reason',render:(_:unknown,item:ObservabilityEvent)=>observabilityReasonLabel(item.kind,item.reason,reasonText)},
          {title:'HTTP / 耗时',key:'http',width:130,render:(_:unknown,item:ObservabilityEvent)=>`${item.httpStatus||'—'} · ${item.durationMs||0} ms`},
          {title:'token',key:'tokens',width:100,render:(_:unknown,item:ObservabilityEvent)=>`${item.tokensIn??0} / ${item.tokensOut??0}`},
          {title:'操作',key:'ops',width:90,render:(_:unknown,item:ObservabilityEvent)=>item.requestId?<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>决策链</Button>:<span className="muted">—</span>},
        ]:[
          {title:'时间',dataIndex:'at',width:160,render:(value:string)=>probeTimestamp(value)},
          {title:'结果',key:'outcome',width:120,render:(_:unknown,item:ObservabilityEvent)=><OutcomeTag kind={item.kind} outcome={item.outcome} details={false}/>},
          {title:'原因',key:'reason',render:(_:unknown,item:ObservabilityEvent)=>observabilityReasonLabel(item.kind,item.reason,reasonText)},
          {title:'用时',key:'http',width:100,render:(_:unknown,item:ObservabilityEvent)=>seconds(item.durationMs)},
          {title:'操作',key:'ops',width:120,render:(_:unknown,item:ObservabilityEvent)=>item.requestId?<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>查看选路过程</Button>:<span className="muted">—</span>},
        ]}/>:<Empty description="这段时间没有检查记录" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
      <section>
        <h4>{details?'降级与能力熔断':'自动换线路重试'}（{data.degradations.length}）</h4>
        {data.degradations.length?<ul className="obs-transitions">{data.degradations.map(item=><li key={item.id}>
          <time dateTime={item.at}>{probeTimestamp(item.at)}</time>
          {details&&<Tag color="orange">{observabilityKindLabel(item.kind)}</Tag>}
          <OutcomeTag kind={item.kind} outcome={item.outcome} details={details}/>
          <span>{observabilityReasonLabel(item.kind,item.reason,reasonText)}</span>
          {Array.isArray(item.fields?.dropped)&&<span className="muted">去掉了：{(item.fields.dropped as string[]).join('、')}</span>}
          {item.requestId&&<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>{details?'决策链':'查看选路过程'}</Button>}
        </li>)}</ul>:<Empty description="这段时间没有自动换线路重试" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
    </div>}
  </QueryState>;
}

export function ObservabilityChannels({query,update,active,details,onTrace}:TabProps){
  const channels=useQuery({queryKey:['observability','channels'],queryFn:()=>observability<{items:ObservabilityChannel[]}>('/observability/channels'),refetchInterval:refreshEvery.runtime,enabled:active});
  const now=useNow(active);
  // 默认只看可用的线路：普通运维打开这一页先看到「现在能用的有哪些」，
  // 故障与状态不明的线路在「全部」里（?channelView=all，可深链接）。
  const view=query.channelView==='all'?'all':'usable';
  const all=channels.data?.items||[];
  const usable=all.filter(item=>plainChannelState(item.state).tone==='ok');
  const rows=view==='all'?all:usable;
  const plainColumns=[
    {title:'线路',key:'channel',width:220,render:(_:unknown,item:ObservabilityChannel)=><span><strong>{item.tokenName||`Key #${item.tokenId}`}</strong><div className="muted">{protocolLabel(item.protocol)} · Key #{item.tokenId}</div></span>},
    {title:'状态',dataIndex:'state',width:150,render:(value:string,item:ObservabilityChannel)=><Tooltip title={item.reason?(details?observabilityReasonLabel('channel.state',item.reason,reasonText):plainChannelReasonLabel(item.reason)):'当前状态'}><span><StateTag state={value} details={false}/></span></Tooltip>},
    {title:'还要暂停多久',key:'cooldown',width:170,render:(_:unknown,item:ObservabilityChannel)=>item.cooldownUntil?<span><strong>{formatProbeCountdown(item.cooldownUntil,now).replace(/后$/,'')}</strong><div className="muted">到 {probeTimestamp(item.cooldownUntil)}</div></span>:<span className="muted">没有暂停</span>},
    {title:'最近成功',dataIndex:'lastSuccessAt',width:150,render:(value:string)=>probeTimestamp(value)},
    {title:'最近失败',dataIndex:'lastFailureAt',width:150,render:(value:string)=>probeTimestamp(value)},
    {title:'近 24 小时成功率',key:'rate',width:160,render:(_:unknown,item:ObservabilityChannel)=>item.requests.total?<span>{observabilityPercent(item.requests.successRate)}<div className="muted">{item.requests.total} 次请求 · 失败 {item.requests.failed}</div></span>:<span className="muted">还没有流量</span>},
  ];
  const technicalColumns=[
    {title:'渠道',key:'channel',width:220,render:(_:unknown,item:ObservabilityChannel)=><span><strong>{item.tokenName||`Key #${item.tokenId}`}</strong><div className="muted">{protocolLabel(item.protocol)} · Key #{item.tokenId}</div></span>},
    {title:'状态',dataIndex:'state',width:110,render:(value:string,item:ObservabilityChannel)=><Tooltip title={item.reason?observabilityReasonLabel('channel.state',item.reason,reasonText):'当前状态'}><span><StateTag state={value} details/></span></Tooltip>},
    {title:'冷却',key:'cooldown',width:150,render:(_:unknown,item:ObservabilityChannel)=>item.cooldownUntil?<span><strong>{formatProbeCountdown(item.cooldownUntil,now)}</strong><div className="muted">{probeTimestamp(item.cooldownUntil)}</div></span>:<span className="muted">未冷却</span>},
    {title:'最近探针',dataIndex:'lastProbeAt',width:150,render:(value:string)=>probeTimestamp(value)},
    {title:'最近成功',dataIndex:'lastSuccessAt',width:150,render:(value:string)=>probeTimestamp(value)},
    {title:'最近失败',dataIndex:'lastFailureAt',width:150,render:(value:string)=>probeTimestamp(value)},
    {title:'24h 成功率',key:'rate',width:150,render:(_:unknown,item:ObservabilityChannel)=>item.requests.total?<span>{observabilityPercent(item.requests.successRate)}<div className="muted">{item.requests.total} 次请求 · 失败 {item.requests.failed}</div></span>:<span className="muted">无流量</span>},
    {title:'探针',key:'probes',width:110,render:(_:unknown,item:ObservabilityChannel)=>`${item.probes.total} 次 · 失败 ${item.probes.failed}`},
    {title:'预算',key:'budget',width:120,render:(_:unknown,item:ObservabilityChannel)=>`${item.budget.used} / ${item.budget.limit}`},
  ];
  return <>
    <Space wrap style={{marginBottom:12}}>
      <Segmented value={view} onChange={value=>update({channelView:value==='all'?'all':''})} options={[{value:'usable',label:`可用 ${usable.length}`},{value:'all',label:`全部 ${all.length}`}]}/>
      <span className="muted">{details?'时间线范围':'查看范围'}</span>
      <Select style={{width:130}} value={query.hours} options={[6,24,72].map(value=>({value,label:`近 ${value} 小时`}))} onChange={value=>update({hours:value})}/>
      <span className="muted">{view==='usable'?'默认只看可用的线路；故障和状态不明的在「全部」里。':''}点一行可以看这条线路的状态变化、检查记录和自动换线路重试；倒计时每秒更新。</span>
    </Space>
    {channels.error&&<Alert type="error" showIcon title="读取渠道健康失败" description={channels.error.message} action={<Button size="small" onClick={()=>channels.refetch()}>重试</Button>} style={{marginBottom:12}}/>}
    <Table<ObservabilityChannel> size="small" rowKey={item=>`${item.tokenId}:${item.protocol}`} loading={channels.isPending} dataSource={rows} scroll={{x:details?1120:1000}} pagination={false}
      expandable={{expandedRowRender:item=><ChannelTimeline tokenId={item.tokenId} protocol={item.protocol} hours={query.hours} active={active} details={details} onTrace={onTrace}/>}}
      locale={{emptyText:view==='usable'&&all.length
        ?<Empty description="现在没有可用的线路"><p className="muted" style={{maxWidth:440,margin:'0 auto 12px'}}>其余 {all.length} 条线路是故障、状态不明或检查已暂停。</p><Button onClick={()=>update({channelView:'all'})}>查看全部线路</Button></Empty>
        :<Empty description="还没有线路记录"><p className="muted" style={{maxWidth:440,margin:'0 auto 12px'}}>线路要至少被选中过一次或检查过一次才会出现在这里。</p></Empty>}}
      columns={details?technicalColumns:plainColumns}/>
  </>;
}

export function ObservabilityBudget({active,details}:TabProps){
  const client=useQueryClient();const{message}=App.useApp();
  const budget=useQuery({queryKey:['observability','budget'],queryFn:()=>observability<ObservabilityBudget>('/observability/budget?day=today'),refetchInterval:refreshEvery.runtime,enabled:active});
  // 额度表只给 Key 编号；把线路表里的名字借过来，普通运维才认得出是哪把 Key。
  const channels=useQuery({queryKey:['observability','channels'],queryFn:()=>observability<{items:ObservabilityChannel[]}>('/observability/channels'),enabled:active});
  const names=useMemo(()=>new Map((channels.data?.items||[]).map(item=>[item.tokenId,item.tokenName])),[channels.data]);
  const reset=useMutation({mutationFn:()=>observabilityPost<ObservabilityBudget>('/observability/budget/reset'),onSuccess:data=>{client.setQueryData(['observability','budget'],data);client.invalidateQueries({queryKey:['observability','summary']});message.success('今日预算已重置，探测恢复');},onError:error=>message.error(error.message)});
  const data=budget.data;
  const plainColumns=[
    {title:'Key',dataIndex:'tokenId',width:180,render:(value:number)=>names.get(value)||`Key #${value}`},
    {title:'今天的检查额度',key:'used',width:320,render:(_:unknown,item:ObservabilityBudget['items'][number])=><span className="obs-budget"><Progress percent={item.limit?Math.min(100,Math.round(item.used/item.limit*100)):0} size="small" strokeColor={item.used>=item.limit?'#d4380d':undefined}/><span className="muted">{plainBudgetSentence(item.used,item.limit)}</span></span>},
    {title:'被额度拦下',dataIndex:'rejected',width:130,render:(value:number)=>value>0?<Tag color="red">{value} 次</Tag>:<span className="muted">0</span>},
  ];
  const technicalColumns=[
    {title:'Key',dataIndex:'tokenId',width:120,render:(value:number)=>`Key #${value}`},
    {title:'已用 / 上限',key:'used',width:260,render:(_:unknown,item:ObservabilityBudget['items'][number])=><span className="obs-budget"><Progress percent={item.limit?Math.min(100,Math.round(item.used/item.limit*100)):0} size="small" strokeColor={item.used>=item.limit?'#d4380d':undefined}/><span className="muted">{item.used} / {item.limit} 次</span></span>},
    {title:'按触发类别',key:'trigger',render:(_:unknown,item:ObservabilityBudget['items'][number])=>{const entries=Object.entries(item.byTrigger);return entries.length?<Space wrap size={[6,6]}>{entries.map(([trigger,count])=><Tag key={trigger}>{observabilityTriggerLabel(trigger)} {count}</Tag>)}</Space>:<span className="muted">—</span>}},
    {title:'token',dataIndex:'tokens',width:110},
    {title:'被预算拦截',dataIndex:'rejected',width:120,render:(value:number)=>value>0?<Tag color="red">{value} 次</Tag>:<span className="muted">0</span>},
  ];
  return <>
    {data?.paused&&<Alert type="warning" showIcon title="今天的检查额度用完了，自动检查已暂停" description={`业务请求不受影响；明天自动恢复（${probeTimestamp(data.resetAt)}）。确认故障已修复后可以手动重置。`} action={<Popconfirm title="重置今日预算？" description="重置后立即恢复主动探测；已发生的探测记录保留。" okText="重置" cancelText="取消" onConfirm={()=>reset.mutate()}><Button danger loading={reset.isPending}>重置今日预算</Button></Popconfirm>} style={{marginBottom:16}}/>}
    <QueryState query={budget}>
      {data&&<>
        <Space wrap style={{marginBottom:12}}><span className="muted">账本日：{data.day}（UTC）</span><span className="muted">下次自动重置：{probeTimestamp(data.resetAt)}</span>{!details&&<span className="muted">额度只限制自动检查，不影响正常转发。</span>}</Space>
        <Table<ObservabilityBudget['items'][number]> size="small" rowKey="tokenId" dataSource={data.items} pagination={false} scroll={{x:details?820:640}}
          locale={{emptyText:<Empty description="今天还没有任何探测额度记录"/>}}
          columns={details?technicalColumns:plainColumns}/>
      </>}
    </QueryState>
  </>;
}

// 选路过程抽屉：一次请求有哪些线路可选、每条为什么被选中或排除、实际尝试与自动换线路。
export function DecisionTraceDrawer({requestId,onClose}:{requestId:string;onClose:()=>void}){
  const trace=useQuery({queryKey:['observability','trace',requestId],queryFn:()=>observability<ObservabilityTrace>('/observability/requests/'+encodeURIComponent(requestId)+'/trace'),enabled:!!requestId,retry:false});
  const data=trace.data;
  const eligible=data?.candidates.filter(item=>item.eligible).length??0;
  return <Drawer title="这次请求是怎么选线路的" size="min(960px, 100vw)" open={!!requestId} onClose={onClose} destroyOnHidden>
    {trace.error&&<Alert type="error" showIcon title="读取决策链失败" description={trace.error.message} action={<Button size="small" onClick={()=>trace.refetch()}>重试</Button>}/>}
    {trace.isPending&&<Skeleton active paragraph={{rows:8}}/>}
    {data&&<Space orientation="vertical" size={20} style={{width:'100%'}}>
      <div className="rt-trace-summary">
        <strong>结果：{plainOutcomeLabel('gate.decision',data.outcome)}</strong>
        <p>模型 {data.model||'—'} · 共有 {data.candidates.length} 条线路，其中 {eligible} 条可以选用、{data.candidates.length-eligible} 条被排除 · 实际尝试 {data.attempts.length} 次{data.degradations.length?` · 自动换线路重试 ${data.degradations.length} 次`:''}。</p>
      </div>
      <section>
        <h4 className="obs-section-title">每条线路为什么能用 / 不能用（{data.candidates.length}）</h4>
        <Table size="small" rowKey={item=>`${item.channelId}:${item.tokenId}`} pagination={false} dataSource={data.candidates}
          locale={{emptyText:<Empty description="这次请求没有记录线路" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}}
          columns={[
            {title:'线路',key:'channel',width:150,render:(_,item)=>`#${item.channelId} · Key #${item.tokenId}`},
            {title:'状态',dataIndex:'state',width:150,render:(value:string)=><StateTag state={value} details={false}/>},
            {title:'结论',dataIndex:'eligible',width:100,render:(value:boolean)=>value?<Tag color="green">可以选用</Tag>:<Tag>被排除</Tag>},
            {title:'原因',dataIndex:'reason',render:(value:string)=>plainGateReasonLabel(value)},
            {title:'暂停到',dataIndex:'cooldownUntil',width:160,render:(value?:string)=>value?probeTimestamp(value):'—'},
          ]}/>
      </section>
      <section>
        <h4 className="obs-section-title">实际尝试（{data.attempts.length}）</h4>
        <Table size="small" rowKey="sequence" pagination={false} dataSource={data.attempts}
          locale={{emptyText:<Empty description="没有发起上游尝试" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}}
          columns={[
            {title:'第几次',dataIndex:'sequence',width:70},
            {title:'线路',key:'channel',width:150,render:(_,item)=>`#${item.channelId} · Key #${item.tokenId}`},
            {title:'结果',dataIndex:'status',width:130,render:(value:string)=>observabilityAttemptStatusLabel(value)},
            {title:'用时',dataIndex:'durationMs',width:90,render:(value:number)=>seconds(value)},
            {title:'HTTP',dataIndex:'httpStatus',width:80,render:(value:number)=>value||'—'},
            {title:'上游请求',dataIndex:'upstreamId',render:(value:string)=>value||<span className="muted">未提供</span>},
          ]}/>
      </section>
      <section>
        <h4 className="obs-section-title">自动换线路重试（{data.degradations.length}）</h4>
        {data.degradations.length?<ul className="obs-transitions">{data.degradations.map((item,position)=><li key={position}>
          <span>第 {item.attempt} 次尝试</span>
          <Tag color="orange">{observabilityCapabilityLabel(item.capability)}</Tag>
          <span className="muted">去掉了：{item.dropped.join('、')||'无'}</span>
          <OutcomeTag kind="degrade.retry" outcome={item.outcome} details={false}/>
        </li>)}</ul>:<Empty description="这次请求没有发生自动换线路重试" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
    </Space>}
  </Drawer>;
}

// 触发类别下拉用到的全集，供页面与测试共用。
export const observabilityTriggerOptions=Object.entries(observabilityTriggerText).map(([value,label])=>({value,label}));
