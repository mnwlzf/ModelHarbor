// 观测页面（docs/probe-observability.md §5）：观测总览 / 事件流 / 渠道健康 / 预算
// 四个页签，加一个可从任意入口打开的决策链抽屉。所有枚举都走 probeFlowText 的
// observabilityText，未知码回落中文；后端未就绪时用 ?mock=1 走夹具。
import {useEffect,useMemo,useState} from 'react';
import {Alert,App,Button,Card,Descriptions,Drawer,Empty,Input,Popconfirm,Progress,Select,Skeleton,Space,Table,Tag,Tooltip} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {observability,observabilityMockEnabled,observabilityPost,protocolOptions,reasonText,type ObservabilityBudget,type ObservabilityChannel,type ObservabilityChannelTimeline,type ObservabilityEvent,type ObservabilityEventsPage,type ObservabilitySummary,type ObservabilityTrace} from '../api';
import {
  formatProbeCountdown,localInputToRFC3339,observabilityAttemptStatusLabel,observabilityCapabilityLabel,observabilityEventsQuery,observabilityKindLabel,observabilityKindText,
  observabilityOutcomeColor,observabilityOutcomeLabel,observabilityOutcomeOptions,observabilityPercent,observabilityReasonLabel,observabilityStateColor,
  observabilityStateLabel,observabilityTriggerLabel,observabilityTriggerText,observabilityWindowLabel,observabilityWindowText,probeTimestamp,rfc3339ToLocalInput,
  type ProbeFlowQuery,type ProbeFlowTab,
} from '../probeFlowText';

export type ObservabilityUpdate=(patch:Record<string,string|number|undefined>,tab?:ProbeFlowTab)=>void;
export type TabProps={query:ProbeFlowQuery;update:ObservabilityUpdate;active:boolean;onTrace:(requestId:string)=>void};

const protocolLabel=(value?:string)=>value?(protocolOptions.find(option=>option.value===value)?.label||'其他协议'):'—';
const keyLabel=(tokenId:number,names:Map<number,string>)=>tokenId?(names.get(tokenId)||`Key #${tokenId}`):'—';
const useNow=(active:boolean)=>{
  const[now,setNow]=useState(()=>Date.now());
  useEffect(()=>{if(!active)return;const timer=window.setInterval(()=>setNow(Date.now()),1000);return()=>window.clearInterval(timer);},[active]);
  return now;
};

const StateTag=({state}:{state?:string|null})=><Tag color={observabilityStateColor(state)}>{observabilityStateLabel(state)}</Tag>;
const OutcomeTag=({kind,outcome}:{kind?:string|null;outcome?:string|null})=><Tag color={observabilityOutcomeColor(kind,outcome)}>{observabilityOutcomeLabel(kind,outcome)}</Tag>;
const MockBanner=()=>observabilityMockEnabled()?<Alert type="warning" showIcon title="当前显示的是离线夹具数据（?mock=1）" description="后端观测接口合并后，去掉地址栏的 mock=1 即可切换到真实数据。" style={{marginBottom:16}}/>:null;

// 每个视图都要有加载态与错误态；错误态给重试，避免只能刷新整页。
function QueryState({query,children}:{query:{isPending:boolean;error:Error|null;refetch:()=>void};children:React.ReactNode}){
  if(query.error)return <Alert type="error" showIcon title="读取观测数据失败" description={query.error.message} action={<Button size="small" onClick={()=>query.refetch()}>重试</Button>}/>;
  if(query.isPending)return <Card size="small"><Skeleton active paragraph={{rows:6}}/></Card>;
  return <>{children}</>;
}

export function ObservabilityOverview({query,update,active}:TabProps){
  const summary=useQuery({queryKey:['observability','summary',query.window],queryFn:()=>observability<ObservabilitySummary>('/observability/summary?window='+query.window),refetchInterval:15000,enabled:active});
  const data=summary.data;
  const cards=data?[
    {key:'probes',label:'探测次数',value:data.probes.total,note:`成功率 ${data.probes.total?observabilityPercent(data.probes.healthy/data.probes.total):'—'} · ${data.probes.tokens} token · 平均 ${data.probes.avgDurationMs} ms`,go:()=>update({kind:'probe.result',outcome:'',requestId:''},'obs-events')},
    {key:'gate',label:'无候选（503）',value:data.gate.noCandidate,note:`请求 ${data.gate.requests} · 兜底放行 ${data.gate.degradedFallback}`,go:()=>update({kind:'gate.decision',outcome:'no_candidate',requestId:''},'obs-events')},
    {key:'channels',label:'故障 / 降级渠道',value:`${data.channels.failed} / ${data.channels.degraded}`,note:`共 ${data.channels.total} 条 · 未知 ${data.channels.unknown}`,go:()=>update({},'obs-channels')},
    {key:'budget',label:'预算余量',value:Math.max(0,data.budget.limit-data.budget.used),note:`已用 ${data.budget.used}/${data.budget.limit} · 拦截 ${data.budget.rejected}${data.budget.paused?' · 已暂停探测':''}`,go:()=>update({},'obs-budget')},
    {key:'degrade',label:'降级重试',value:data.degrade.retries,note:`成功 ${data.degrade.success} · 能力熔断 ${data.degrade.blockedCapabilities}`,go:()=>update({kind:'degrade.retry',outcome:'',requestId:''},'obs-events')},
  ]:[];
  const triggers=data?Object.entries(data.probes.byTrigger):[];
  const rejects=data?Object.entries(data.gate.rejectedReasons):[];
  return <>
    <MockBanner/>
    <Space wrap style={{marginBottom:16}}>
      <Select style={{width:150}} value={query.window} options={Object.entries(observabilityWindowText).map(([value,label])=>({value,label}))} onChange={value=>update({window:value})}/>
      <span className="muted">点击卡片下钻到对应页签；数据每 15 秒自动刷新。</span>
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
          <Card size="small" title="探测触发分布">
            {triggers.length?<Space wrap size={[8,8]}>{triggers.map(([trigger,count])=><Tag key={trigger}>{observabilityTriggerLabel(trigger)} {count}</Tag>)}</Space>:<Empty description="窗口内没有探测" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
            {data.probes.droppedEvents>0&&<Alert style={{marginTop:12}} type="warning" showIcon title={`有 ${data.probes.droppedEvents} 条事件因写入队列已满被丢弃`}/>}
          </Card>
          <Card size="small" title="候选排除原因">
            {rejects.length?<Space wrap size={[8,8]}>{rejects.map(([reason,count])=><Tag key={reason}>{observabilityReasonLabel('gate.decision',reason)} {count}</Tag>)}</Space>:<Empty description="窗口内没有被排除的候选" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
          </Card>
        </div>
      </>}
    </QueryState>
  </>;
}

export function ObservabilityEvents({query,update,active,onTrace}:TabProps){
  const[cursors,setCursors]=useState<string[]>(['']);const[index,setIndex]=useState(0);
  const[requestDraft,setRequestDraft]=useState(query.requestId);
  useEffect(()=>{setRequestDraft(query.requestId)},[query.requestId]);
  // 筛选条件一变就回到第一页，否则旧游标会指向不存在的页。
  useEffect(()=>{setCursors(['']);setIndex(0)},[query.kind,query.tokenId,query.requestId,query.outcome,query.from,query.to]);
  const eventsQuery=observabilityEventsQuery({kind:query.kind,tokenId:query.tokenId,requestId:query.requestId,outcome:query.outcome,from:query.from,to:query.to,cursor:cursors[index],limit:20});
  const events=useQuery({queryKey:['observability','events',eventsQuery],queryFn:()=>observability<ObservabilityEventsPage>('/observability/events?'+eventsQuery),refetchInterval:15000,enabled:active});
  const channels=useQuery({queryKey:['observability','channels'],queryFn:()=>observability<{items:ObservabilityChannel[]}>('/observability/channels'),enabled:active});
  const names=useMemo(()=>new Map((channels.data?.items||[]).map(item=>[item.tokenId,item.tokenName])),[channels.data]);
  const clear=()=>update({kind:'',tokenId:'',requestId:'',outcome:'',from:'',to:''});
  const nextCursor=events.data?.nextCursor||'';
  const goNext=()=>{if(!nextCursor)return;setCursors(list=>[...list.slice(0,index+1),nextCursor]);setIndex(index+1)};
  const goPrev=()=>{if(index>0)setIndex(index-1)};
  return <>
    <MockBanner/>
    <div className="obs-filters">
      <Select allowClear placeholder="全部事件类型" style={{width:170}} value={query.kind||undefined} options={Object.entries(observabilityKindText).map(([value,label])=>({value,label}))} onChange={value=>update({kind:value,outcome:''})}/>
      <Select allowClear showSearch optionFilterProp="label" placeholder="全部渠道" style={{width:200}} value={query.tokenId} options={(channels.data?.items||[]).map(item=>({value:item.tokenId,label:`${item.tokenName||'Key #'+item.tokenId} · ${protocolLabel(item.protocol)}`}))} onChange={value=>update({tokenId:value})}/>
      <Select allowClear placeholder="全部结果" style={{width:160}} value={query.outcome||undefined} options={observabilityOutcomeOptions(query.kind)} onChange={value=>update({outcome:value})}/>
      <Input.Search placeholder="请求编号" allowClear style={{width:220}} value={requestDraft} onChange={event=>setRequestDraft(event.target.value)} onSearch={value=>update({requestId:value.trim()})}/>
      <Input type="datetime-local" style={{width:200}} value={rfc3339ToLocalInput(query.from)} onChange={event=>update({from:localInputToRFC3339(event.target.value)})}/>
      <span className="muted">至</span>
      <Input type="datetime-local" style={{width:200}} value={rfc3339ToLocalInput(query.to)} onChange={event=>update({to:localInputToRFC3339(event.target.value)})}/>
      <Button onClick={clear}>清除筛选</Button>
    </div>
    {events.error&&<Alert type="error" showIcon title="读取事件流失败" description={events.error.message} action={<Button size="small" onClick={()=>events.refetch()}>重试</Button>} style={{marginBottom:12}}/>}
    <Table<ObservabilityEvent> size="small" rowKey="id" loading={events.isPending} dataSource={events.data?.items} scroll={{x:1180}} pagination={false}
      expandable={{rowExpandable:item=>Object.keys(item.fields||{}).length>0,expandedRowRender:item=><pre className="obs-fields">{JSON.stringify(item.fields,null,2)}</pre>}}
      locale={{emptyText:<Empty description="该筛选条件下暂无事件"><p className="muted" style={{maxWidth:440,margin:'0 auto 12px'}}>可能原因：该时间段没有产生事件；筛选条件过窄；记录已按保留期（默认 7 天）清理。</p><Button onClick={clear}>清除筛选</Button></Empty>}}
      columns={[
        {title:'时间',dataIndex:'at',width:160,render:(value:string)=><time dateTime={value}>{probeTimestamp(value)}</time>},
        {title:'类型',dataIndex:'kind',width:120,render:(value:string)=><Tag color="blue">{observabilityKindLabel(value)}</Tag>},
        {title:'渠道',dataIndex:'tokenId',width:150,render:(value:number)=>keyLabel(value,names)},
        {title:'模型 / 协议',key:'model',width:200,render:(_,item)=><span>{item.model||'—'}<div className="muted">{protocolLabel(item.protocol)}</div></span>},
        {title:'结果',key:'outcome',width:130,render:(_,item)=><OutcomeTag kind={item.kind} outcome={item.outcome}/>},
        {title:'原因',key:'reason',width:230,render:(_,item)=>observabilityReasonLabel(item.kind,item.reason,reasonText)},
        {title:'触发',dataIndex:'trigger',width:120,render:(value?:string)=>value?observabilityTriggerLabel(value):'—'},
        {title:'HTTP / 耗时',key:'http',width:130,render:(_,item)=>item.httpStatus||item.durationMs?`${item.httpStatus||'—'} · ${item.durationMs||0} ms`:'—'},
        {title:'token',key:'tokens',width:110,render:(_,item)=>item.tokensIn!=null||item.tokensOut!=null?`${item.tokensIn??0} / ${item.tokensOut??0}`:'—'},
        {title:'操作',key:'ops',width:90,fixed:'right',render:(_,item)=>item.requestId?<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>决策链</Button>:<span className="muted">—</span>},
      ]}/>
    <div className="obs-pager">
      <Button disabled={index===0} onClick={goPrev}>上一页</Button>
      <span className="muted">第 {index+1} 页 · 本页 {events.data?.items.length??0} 条</span>
      <Button disabled={!nextCursor} onClick={goNext}>下一页</Button>
    </div>
  </>;
}

function ChannelTimeline({tokenId,protocol,hours,active,onTrace}:{tokenId:number;protocol:string;hours:number;active:boolean;onTrace:(requestId:string)=>void}){
  const timeline=useQuery({queryKey:['observability','timeline',tokenId,protocol,hours],queryFn:()=>observability<ObservabilityChannelTimeline>(`/observability/channels/${tokenId}/${encodeURIComponent(protocol)}/timeline?hours=${hours}`),enabled:active});
  const data=timeline.data;
  return <QueryState query={timeline}>
    {data&&<div className="obs-timeline">
      <section>
        <h4>状态迁移（{data.transitions.length}）</h4>
        {data.transitions.length?<ul className="obs-transitions">{data.transitions.map((item,position)=><li key={position}>
          <time dateTime={item.at}>{probeTimestamp(item.at)}</time>
          <StateTag state={item.from}/><span className="muted">→</span><StateTag state={item.to}/>
          <span>{observabilityReasonLabel('channel.state',item.reason,reasonText)}</span>
          {item.cooldownUntil&&<span className="muted">冷却至 {probeTimestamp(item.cooldownUntil)}</span>}
        </li>)}</ul>:<Empty description="窗口内没有状态迁移" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
      <section>
        <h4>探针（{data.probes.length}）</h4>
        {data.probes.length?<Table<ObservabilityEvent> size="small" rowKey="id" pagination={false} dataSource={data.probes} columns={[
          {title:'时间',dataIndex:'at',width:160,render:(value:string)=>probeTimestamp(value)},
          {title:'结果',key:'outcome',width:120,render:(_,item)=><OutcomeTag kind={item.kind} outcome={item.outcome}/>},
          {title:'触发',dataIndex:'trigger',width:120,render:(value?:string)=>observabilityTriggerLabel(value)},
          {title:'原因',key:'reason',render:(_,item)=>observabilityReasonLabel(item.kind,item.reason,reasonText)},
          {title:'HTTP / 耗时',key:'http',width:130,render:(_,item)=>`${item.httpStatus||'—'} · ${item.durationMs||0} ms`},
          {title:'token',key:'tokens',width:100,render:(_,item)=>`${item.tokensIn??0} / ${item.tokensOut??0}`},
          {title:'操作',key:'ops',width:90,render:(_,item)=>item.requestId?<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>决策链</Button>:<span className="muted">—</span>},
        ]}/>:<Empty description="窗口内没有探针" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
      <section>
        <h4>降级与能力熔断（{data.degradations.length}）</h4>
        {data.degradations.length?<ul className="obs-transitions">{data.degradations.map(item=><li key={item.id}>
          <time dateTime={item.at}>{probeTimestamp(item.at)}</time>
          <Tag color="orange">{observabilityKindLabel(item.kind)}</Tag>
          <OutcomeTag kind={item.kind} outcome={item.outcome}/>
          <span>{observabilityReasonLabel(item.kind,item.reason,reasonText)}</span>
          {Array.isArray(item.fields?.dropped)&&<span className="muted">丢弃参数：{(item.fields.dropped as string[]).join('、')}</span>}
          {item.requestId&&<Button type="link" size="small" onClick={()=>onTrace(item.requestId!)}>决策链</Button>}
        </li>)}</ul>:<Empty description="窗口内没有降级重试" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
    </div>}
  </QueryState>;
}

export function ObservabilityChannels({query,update,active,onTrace}:TabProps){
  const channels=useQuery({queryKey:['observability','channels'],queryFn:()=>observability<{items:ObservabilityChannel[]}>('/observability/channels'),refetchInterval:15000,enabled:active});
  const now=useNow(active);
  return <>
    <MockBanner/>
    <Space wrap style={{marginBottom:12}}>
      <span className="muted">时间线范围</span>
      <Select style={{width:130}} value={query.hours} options={[6,24,72].map(value=>({value,label:`近 ${value} 小时`}))} onChange={value=>update({hours:value})}/>
      <span className="muted">点击行展开状态迁移、探针与降级记录；冷却倒计时每秒更新。</span>
    </Space>
    {channels.error&&<Alert type="error" showIcon title="读取渠道健康失败" description={channels.error.message} action={<Button size="small" onClick={()=>channels.refetch()}>重试</Button>} style={{marginBottom:12}}/>}
    <Table<ObservabilityChannel> size="small" rowKey={item=>`${item.tokenId}:${item.protocol}`} loading={channels.isPending} dataSource={channels.data?.items} scroll={{x:1120}} pagination={false}
      expandable={{expandedRowRender:item=><ChannelTimeline tokenId={item.tokenId} protocol={item.protocol} hours={query.hours} active={active} onTrace={onTrace}/>}}
      locale={{emptyText:<Empty description="还没有渠道健康记录"><p className="muted" style={{maxWidth:440,margin:'0 auto 12px'}}>渠道要至少被选路或探测过一次才会出现在这里。</p></Empty>}}
      columns={[
        {title:'渠道',key:'channel',width:220,render:(_,item)=><span><strong>{item.tokenName||`Key #${item.tokenId}`}</strong><div className="muted">{protocolLabel(item.protocol)} · Key #{item.tokenId}</div></span>},
        {title:'状态',dataIndex:'state',width:110,render:(value:string,item)=><Tooltip title={item.reason?observabilityReasonLabel('channel.state',item.reason,reasonText):'当前状态'}><span><StateTag state={value}/></span></Tooltip>},
        {title:'冷却',key:'cooldown',width:150,render:(_,item)=>item.cooldownUntil?<span><strong>{formatProbeCountdown(item.cooldownUntil,now)}</strong><div className="muted">{probeTimestamp(item.cooldownUntil)}</div></span>:<span className="muted">未冷却</span>},
        {title:'最近探针',dataIndex:'lastProbeAt',width:150,render:(value:string)=>probeTimestamp(value)},
        {title:'最近成功',dataIndex:'lastSuccessAt',width:150,render:(value:string)=>probeTimestamp(value)},
        {title:'最近失败',dataIndex:'lastFailureAt',width:150,render:(value:string)=>probeTimestamp(value)},
        {title:'24h 成功率',key:'rate',width:150,render:(_,item)=>item.requests.total?<span>{observabilityPercent(item.requests.successRate)}<div className="muted">{item.requests.total} 次请求 · 失败 {item.requests.failed}</div></span>:<span className="muted">无流量</span>},
        {title:'探针',key:'probes',width:110,render:(_,item)=>`${item.probes.total} 次 · 失败 ${item.probes.failed}`},
        {title:'预算',key:'budget',width:120,render:(_,item)=>`${item.budget.used} / ${item.budget.limit}`},
      ]}/>
  </>;
}

export function ObservabilityBudget({active}:TabProps){
  const client=useQueryClient();const{message}=App.useApp();
  const budget=useQuery({queryKey:['observability','budget'],queryFn:()=>observability<ObservabilityBudget>('/observability/budget?day=today'),refetchInterval:15000,enabled:active});
  const reset=useMutation({mutationFn:()=>observabilityPost<ObservabilityBudget>('/observability/budget/reset'),onSuccess:data=>{client.setQueryData(['observability','budget'],data);client.invalidateQueries({queryKey:['observability','summary']});message.success('今日预算已重置，探测恢复');},onError:error=>message.error(error.message)});
  const data=budget.data;
  return <>
    <MockBanner/>
    {data?.paused&&<Alert type="warning" showIcon title="今日探测预算已用尽，主动探测已暂停" description={`业务请求不受影响；UTC 零点自动恢复（${probeTimestamp(data.resetAt)}）。确认故障已修复后可以手动重置。`} action={<Popconfirm title="重置今日预算？" description="重置后立即恢复主动探测；已发生的探测记录保留。" okText="重置" cancelText="取消" onConfirm={()=>reset.mutate()}><Button danger loading={reset.isPending}>重置今日预算</Button></Popconfirm>} style={{marginBottom:16}}/>}
    <QueryState query={budget}>
      {data&&<>
        <Space wrap style={{marginBottom:12}}><span className="muted">账本日：{data.day}（UTC）</span><span className="muted">下次自动重置：{probeTimestamp(data.resetAt)}</span></Space>
        <Table<ObservabilityBudget['items'][number]> size="small" rowKey="tokenId" dataSource={data.items} pagination={false} scroll={{x:820}}
          locale={{emptyText:<Empty description="今天还没有任何探测额度记录"/>}}
          columns={[
            {title:'Key',dataIndex:'tokenId',width:120,render:(value:number)=>`Key #${value}`},
            {title:'已用 / 上限',key:'used',width:260,render:(_,item)=><span className="obs-budget"><Progress percent={item.limit?Math.min(100,Math.round(item.used/item.limit*100)):0} size="small" strokeColor={item.used>=item.limit?'#d4380d':undefined}/><span className="muted">{item.used} / {item.limit} 次</span></span>},
            {title:'按触发类别',key:'trigger',render:(_,item)=>{const entries=Object.entries(item.byTrigger);return entries.length?<Space wrap size={[6,6]}>{entries.map(([trigger,count])=><Tag key={trigger}>{observabilityTriggerLabel(trigger)} {count}</Tag>)}</Space>:<span className="muted">—</span>}},
            {title:'token',dataIndex:'tokens',width:110},
            {title:'被预算拦截',dataIndex:'rejected',width:120,render:(value:number)=>value>0?<Tag color="red">{value} 次</Tag>:<span className="muted">0</span>},
          ]}/>
      </>}
    </QueryState>
  </>;
}

// 决策链抽屉：一次请求有哪些候选、每个为什么被选中或排除、实际尝试与降级。
export function DecisionTraceDrawer({requestId,onClose}:{requestId:string;onClose:()=>void}){
  const trace=useQuery({queryKey:['observability','trace',requestId],queryFn:()=>observability<ObservabilityTrace>('/observability/requests/'+encodeURIComponent(requestId)+'/trace'),enabled:!!requestId,retry:false});
  const data=trace.data;
  return <Drawer title="请求决策链" size="min(960px, 100vw)" open={!!requestId} onClose={onClose} destroyOnHidden>
    {trace.error&&<Alert type="error" showIcon title="读取决策链失败" description={trace.error.message} action={<Button size="small" onClick={()=>trace.refetch()}>重试</Button>}/>}
    {trace.isPending&&<Skeleton active paragraph={{rows:8}}/>}
    {data&&<Space orientation="vertical" size={20} style={{width:'100%'}}>
      <Descriptions size="small" column={{xs:1,sm:2}} items={[
        {key:'id',label:'请求编号',children:<span className="token-secret-hint">{data.requestId}</span>,span:2},
        {key:'route',label:'路由',children:`#${data.routeId}`},
        {key:'outcome',label:'结果',children:<OutcomeTag kind="gate.decision" outcome={data.outcome}/>},
        {key:'model',label:'模型 / 协议',children:`${data.model||'—'} / ${protocolLabel(data.protocol)}`,span:2},
      ]}/>
      <section>
        <h4 className="obs-section-title">候选与排除原因（{data.candidates.length}）</h4>
        <Table size="small" rowKey={item=>`${item.channelId}:${item.tokenId}`} pagination={false} dataSource={data.candidates}
          locale={{emptyText:<Empty description="这次请求没有记录候选" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}}
          columns={[
            {title:'渠道',key:'channel',width:150,render:(_,item)=>`#${item.channelId} · Key #${item.tokenId}`},
            {title:'状态',dataIndex:'state',width:100,render:(value:string)=><StateTag state={value}/>},
            {title:'结论',dataIndex:'eligible',width:100,render:(value:boolean)=>value?<Tag color="green">可选</Tag>:<Tag>排除</Tag>},
            {title:'原因',dataIndex:'reason',render:(value:string)=>observabilityReasonLabel('gate.decision',value,reasonText)},
            {title:'冷却至',dataIndex:'cooldownUntil',width:160,render:(value?:string)=>value?probeTimestamp(value):'—'},
          ]}/>
      </section>
      <section>
        <h4 className="obs-section-title">实际尝试（{data.attempts.length}）</h4>
        <Table size="small" rowKey="sequence" pagination={false} dataSource={data.attempts}
          locale={{emptyText:<Empty description="没有发起上游尝试" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}}
          columns={[
            {title:'序号',dataIndex:'sequence',width:70},
            {title:'渠道',key:'channel',width:150,render:(_,item)=>`#${item.channelId} · Key #${item.tokenId}`},
            {title:'状态',dataIndex:'status',width:130,render:(value:string)=>observabilityAttemptStatusLabel(value)},
            {title:'HTTP',dataIndex:'httpStatus',width:80,render:(value:number)=>value||'—'},
            {title:'耗时',dataIndex:'durationMs',width:90,render:(value:number)=>`${value} ms`},
            {title:'上游请求',dataIndex:'upstreamId',render:(value:string)=>value||<span className="muted">未提供</span>},
          ]}/>
      </section>
      <section>
        <h4 className="obs-section-title">降级重试（{data.degradations.length}）</h4>
        {data.degradations.length?<ul className="obs-transitions">{data.degradations.map((item,position)=><li key={position}>
          <span>第 {item.attempt} 次尝试</span>
          <Tag color="orange">{observabilityCapabilityLabel(item.capability)}</Tag>
          <span className="muted">丢弃参数：{item.dropped.join('、')||'无'}</span>
          <OutcomeTag kind="degrade.retry" outcome={item.outcome}/>
        </li>)}</ul>:<Empty description="这次请求没有发生降级重试" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
      </section>
    </Space>}
  </Drawer>;
}

// 触发类别下拉用到的全集，供页面与测试共用。
export const observabilityTriggerOptions=Object.entries(observabilityTriggerText).map(([value,label])=>({value,label}));
