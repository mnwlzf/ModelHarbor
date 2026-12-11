// 「探测与观测」：一条按时间倒序的运行日志。
//
// 这一页只回答两个问题：现在有没有问题、问题出在哪一步。所以没有页签、没有卡片墙：
//   左边   选一把 Key（需要处理的排在最上面）；
//   右上   这把 Key 现在是什么情况、为什么、影响什么、要不要人管；
//   下方   这把 Key 的完整日志：检查结果、系统每一轮的调度决定、线路状态变化、
//          请求选线路、换线路重试、额度拦截，按时间倒序，逐条可展开看细节与原始数据。
// 日志的级别与普通日志一致：问题 / 注意 / 信息 / 调试。默认全部显示（调试行压暗），
// 只想看异常时切到「只看异常」或「只看问题」。深链接见 probeFlowText.ts 的 parseProbeFlowQuery。
import {useEffect,useMemo,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,App,Button,Descriptions,Drawer,Empty,Input,Popconfirm,Segmented,Select,Skeleton,Space,Switch,Tag,Tooltip,Typography} from 'antd';
import {DownloadOutlined,InfoCircleOutlined,ReloadOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {
  api,apiBlob,observability,observabilityPost,reasonText,
  type ObservabilityBudget,type ObservabilityChannel,type ObservabilityEvent,type ObservabilityEventsPage,type ObservabilityTrace,
  type ProbeFlowEvent,type ProbeFlowKeySummary,type ProbeFlowOverview,type ProbeFlowTimeline,type ProbeFlowTimelineItem,
} from '../../api';
import {refreshEvery,updatedLabel} from '../../refresh';
import {
  logRangeMs,logRangeText,observabilityAttemptStatusLabel,observabilityCapabilityLabel,observabilityEventsQuery,parseProbeFlowQuery,
  probeFlowTimelineQuery,probeTimestamp,type LogRange,
} from '../../probeFlowText';
import {plainChannelState,plainFailureLabel,plainGateReasonLabel,plainKeyState,plainNextCheck,plainOutcomeLabel,plainProbeResultLabel} from '../../runtime-plain';
import {
  dropDuplicateProbes,filterLog,logCounts,logLevelText,logMeta,mergeLog,observabilityEntry,plainKeyDiagnosis,problemSummary,probeEntry,protocolName,
  type LogCategory,type LogEntry,
} from '../../runtime-log';

// 调试细节：默认关。打开后每行多出 HTTP、耗时、token、档位、请求号等原始字段。
const DETAILS_KEY='modelharbor.runtime.details';
const readDetails=()=>{try{return window.localStorage.getItem(DETAILS_KEY)==='1'}catch{return false}};
// 旧页面的参数：仍然接受（不会报错），但新页面不再使用，写回地址栏时顺手清掉。
const LEGACY_PARAMS=['tab','accountId','siteId','from','to','limit','window','kind','outcome','hours','channelView','trace'];
const TIMELINE_STEP=300;
const TIMELINE_MAX=1000;
const EVENTS_PAGE=200;

type LevelFilter='all'|'abnormal'|'problem';
const seconds=(ms?:number|null)=>ms==null?'—':`${(ms/1000).toFixed(1)} 秒`;
const keyPanelLink=(key:ProbeFlowKeySummary)=>`/upstream?siteId=${key.siteId}&segment=keys&modelKey=${key.tokenId}&keyTab=pool`;

export default function Runtime(){
  const[params,setParams]=useSearchParams();
  const query=parseProbeFlowQuery(params);
  const client=useQueryClient();const{message}=App.useApp();
  const[details,setDetails]=useState(readDetails);
  const toggleDetails=(value:boolean)=>{setDetails(value);try{window.localStorage.setItem(DETAILS_KEY,value?'1':'0')}catch{/* 隐私模式下写不进去就算了 */}};
  const[level,setLevel]=useState<LevelFilter>('all');
  const[category,setCategory]=useState<LogCategory|''>('');
  const[search,setSearch]=useState('');
  const[step,setStep]=useState(1);
  const[exporting,setExporting]=useState(false);
  // 时间范围的终点只在切换范围或手动刷新时移动，否则查询串每渲染都变，查询会被反复重发。
  const[anchor,setAnchor]=useState(()=>Date.now());
  useEffect(()=>{setAnchor(Date.now())},[query.range]);
  useEffect(()=>{setStep(1)},[query.tokenId,query.range,query.model,query.status,query.failureClass,query.requestId]);
  const from=useMemo(()=>new Date(anchor-logRangeMs[query.range]).toISOString(),[anchor,query.range]);
  const to=useMemo(()=>new Date(anchor).toISOString(),[anchor]);

  const update=(patch:Record<string,string|number|undefined>)=>{
    const next=new URLSearchParams(params);
    for(const key of LEGACY_PARAMS)next.delete(key);
    for(const[key,value]of Object.entries(patch)){if(value===undefined||value==='')next.delete(key);else next.set(key,String(value));}
    setParams(next,{replace:true});
  };
  // 换 Key 时清掉上一把 Key 的筛选，否则「某个模型的记录」会被带到另一把 Key 上。
  const selectKey=(tokenId?:number)=>update({tokenId,model:'',status:'',failureClass:'',requestId:''});
  const refresh=()=>{setAnchor(Date.now());client.invalidateQueries({queryKey:['probe-flow']});client.invalidateQueries({queryKey:['observability']});};

  const overview=useQuery({queryKey:['probe-flow','overview'],queryFn:()=>api<ProbeFlowOverview>('/probe-flow/overview'),refetchInterval:refreshEvery.runtime});
  const channels=useQuery({queryKey:['observability','channels'],queryFn:()=>observability<{items:ObservabilityChannel[]}>('/observability/channels'),refetchInterval:refreshEvery.runtime});
  const budget=useQuery({queryKey:['observability','budget'],queryFn:()=>observability<ObservabilityBudget>('/observability/budget?day=today'),refetchInterval:refreshEvery.runtime,enabled:!!query.tokenId});
  const timelineFilters={tokenId:query.tokenId,model:query.model||undefined,status:query.status||undefined,failureClass:query.failureClass||undefined,from,to,limit:Math.min(TIMELINE_MAX,TIMELINE_STEP*step)};
  const timeline=useQuery({queryKey:['probe-flow','timeline',timelineFilters],queryFn:()=>api<ProbeFlowTimeline>('/probe-flow/timeline?'+probeFlowTimelineQuery(timelineFilters)),refetchInterval:refreshEvery.runtime});
  // 观测事件按游标往回翻（后端按插入顺序倒序），一次取 step 页；合并时再按时间重排。
  const eventsFilters={tokenId:query.tokenId,requestId:query.requestId||undefined,from,to,limit:EVENTS_PAGE};
  const events=useQuery({queryKey:['observability','events',eventsFilters,step],queryFn:async()=>{
    const items:ObservabilityEvent[]=[];let cursor='';let exhausted=false;
    for(let page=0;page<step;page++){
      const data=await observability<ObservabilityEventsPage>('/observability/events?'+observabilityEventsQuery({...eventsFilters,cursor:cursor||undefined}));
      items.push(...data.items);cursor=data.nextCursor;
      if(!cursor){exhausted=true;break;}
    }
    return {items,exhausted};
  },refetchInterval:refreshEvery.runtime});

  const keys=overview.data?.keys||[];
  const names=useMemo(()=>new Map(keys.map(key=>[key.tokenId,key.tokenName])),[keys]);
  const selected=query.tokenId?keys.find(key=>key.tokenId===query.tokenId):undefined;
  const lines=useMemo(()=>(channels.data?.items||[]).filter(line=>line.tokenId===query.tokenId),[channels.data,query.tokenId]);
  const budgetItem=useMemo(()=>(budget.data?.items||[]).find(item=>item.tokenId===query.tokenId),[budget.data,query.tokenId]);
  const diagnosis=useMemo(()=>selected?plainKeyDiagnosis({key:selected,lines}):undefined,[selected,lines]);

  const probeEntries=useMemo(()=>(timeline.data?.items||[]).map(item=>probeEntry(item,reasonText)),[timeline.data]);
  const obsEntries=useMemo(()=>dropDuplicateProbes(probeEntries,(events.data?.items||[]).map(event=>observabilityEntry(event,reasonText))),[events.data,probeEntries]);
  const entries=useMemo(()=>mergeLog(probeEntries,obsEntries),[probeEntries,obsEntries]);
  // 状态与失败分类是探测事件独有的字段：带着这些筛选时只看探测事件。
  const scoped=useMemo(()=>{
    let list=filterLog(entries,{tokenId:query.tokenId,model:query.model||undefined,requestId:query.requestId||undefined,text:search});
    if(query.status||query.failureClass){
      list=list.filter(entry=>{
        if(entry.source!=='probe')return false;
        const raw=entry.raw as ProbeFlowTimelineItem;
        return(!query.status||raw.status===query.status)&&(!query.failureClass||raw.failureClass===query.failureClass);
      });
    }
    return list;
  },[entries,query.tokenId,query.model,query.requestId,query.status,query.failureClass,search]);
  const counts=useMemo(()=>logCounts(scoped),[scoped]);
  const summary=useMemo(()=>problemSummary(scoped),[scoped]);
  const visible=useMemo(()=>filterLog(scoped,{levels:level==='all'?undefined:level==='problem'?['problem']:['problem','warn'],category}),[scoped,level,category]);
  const canLoadMore=!events.data?.exhausted||timelineFilters.limit<TIMELINE_MAX;
  const loading=timeline.isPending||events.isPending;
  const updatedAt=Math.max(timeline.dataUpdatedAt||0,events.dataUpdatedAt||0);

  const resetBudget=useMutation({
    mutationFn:(tokenId:number)=>observabilityPost<{ok:boolean;day:string;tokenId:number;reset:number}>('/observability/budget/reset?tokenId='+tokenId),
    onSuccess:data=>{client.invalidateQueries({queryKey:['observability']});message.success(`已重置这把 Key 今天的检查额度（清掉 ${data.reset} 条计数）`);},
    onError:error=>message.error(error.message),
  });
  const exportCSV=async()=>{
    setExporting(true);
    try{
      const blob=await apiBlob('/probe-flow/export?'+probeFlowTimelineQuery(timelineFilters));const url=URL.createObjectURL(blob);const link=document.createElement('a');
      link.href=url;link.download=`运行日志-${new Date().toISOString().slice(0,10)}.csv`;document.body.appendChild(link);link.click();link.remove();URL.revokeObjectURL(url);
      message.success('已导出当前筛选条件下的检查记录');
    }catch(error){message.error((error as Error).message);}finally{setExporting(false);}
  };

  const keyStates=useMemo(()=>keys.map(key=>({key,state:plainKeyState(key)})),[keys]);
  const act=keyStates.filter(item=>item.state.tone==='act');
  const wait=keyStates.filter(item=>item.state.tone==='wait').length;
  const rest=keyStates.filter(item=>item.state.tone!=='act');
  const lineCounts=useMemo(()=>{const out={ok:0,wait:0,act:0};for(const line of channels.data?.items||[])out[plainChannelState(line.state).tone]++;return out;},[channels.data]);
  const help=params.get('help')==='1';

  return <>
    <div className="page-heading">
      <div><div className="eyebrow">自动巡检 · 运行日志</div><h1>探测与观测</h1><p>系统自动检查每把上游 Key 上的模型还能不能用，并记下运行中发生的每一件事。先看左边哪把 Key 要处理，再看它卡在哪一步。</p></div>
      <Space wrap>
        <Tooltip title="打开后每行多出 HTTP 状态码、耗时、token、档位、请求号"><span className="rt-details"><Switch size="small" checked={details} onChange={toggleDetails}/>调试细节</span></Tooltip>
        <Button icon={<InfoCircleOutlined/>} onClick={()=>update({help:'1'})}>怎么读这页</Button>
        <Button icon={<ReloadOutlined/>} onClick={refresh}>刷新</Button>
      </Space>
    </div>
    <div className="rt-layout">
      <aside className="rt-keys" aria-label="选择 Key">
        <button type="button" className={`rt-key is-all${query.tokenId?'':' is-selected'}`} onClick={()=>selectKey(undefined)}>
          <span className="rt-key-main"><strong>全部 Key</strong><em>{keys.length} 把 · 正常 {keys.length-act.length-wait} · 等待中 {wait} · 需要处理 {act.length}</em></span>
        </button>
        {act.length>0&&<div className="rt-keys-group">需要处理（{act.length}）</div>}
        {act.map(item=><KeyRow key={item.key.tokenId} data={item.key} selected={item.key.tokenId===query.tokenId} onSelect={selectKey}/>)}
        {rest.length>0&&<div className="rt-keys-group">其他 Key（{rest.length}）</div>}
        {rest.map(item=><KeyRow key={item.key.tokenId} data={item.key} selected={item.key.tokenId===query.tokenId} onSelect={selectKey}/>)}
        {!keys.length&&!overview.isPending&&<p className="rt-keys-empty">还没有 Key 参与自动检查。<Link to="/upstream">去「站点与账号」</Link>开启。</p>}
      </aside>
      <section className="rt-main">
        {overview.error&&<Alert type="error" showIcon title="读取 Key 状态失败" description={overview.error.message} action={<Button size="small" onClick={()=>overview.refetch()}>重试</Button>}/>}
        {channels.error&&<Alert type="error" showIcon title="读取线路状态失败" description={channels.error.message} action={<Button size="small" onClick={()=>channels.refetch()}>重试</Button>}/>}
        {selected&&diagnosis
          ?<KeyStatus key={selected.tokenId} data={selected} diagnosis={diagnosis} budgetItem={budgetItem} onReset={()=>resetBudget.mutate(selected.tokenId)} resetting={resetBudget.isPending}/>
          :<div className="rt-overall">
            <strong>全部 Key · {keys.length} 把</strong>
            <span>需要处理 {act.length} · 等待中 {wait} · 正常 {keys.length-act.length-wait}</span>
            <span>线路 {lineCounts.ok+lineCounts.wait+lineCounts.act} 条：正常 {lineCounts.ok} · 有失败但还能用 {lineCounts.wait} · 故障 {lineCounts.act}</span>
            <span className="muted">左边选一把 Key，可以看它现在的情况和完整日志。</span>
          </div>}
        <div className="rt-logbar">
          <Select value={query.range} style={{width:130}} options={(Object.keys(logRangeText)as LogRange[]).map(value=>({value,label:logRangeText[value]}))} onChange={value=>update({range:value})}/>
          <Input allowClear placeholder="搜索模型、请求号或原因" style={{width:240}} value={search} onChange={event=>setSearch(event.target.value)}/>
          <Segmented value={level} onChange={value=>setLevel(value as LevelFilter)} options={[
            {value:'all',label:`全部 ${scoped.length}`},
            {value:'abnormal',label:`只看异常 ${counts.problem+counts.warn}`},
            {value:'problem',label:`只看问题 ${counts.problem}`},
          ]}/>
          <span className="rt-logbar-end">
            <span className="muted">{updatedLabel(updatedAt||undefined,refreshEvery.runtime)}</span>
            <Button size="small" icon={<DownloadOutlined/>} loading={exporting} onClick={exportCSV}>导出</Button>
          </span>
        </div>
        {(query.model||query.status||query.failureClass||query.requestId)&&<div className="rt-filters">
          <span className="muted">已按以下条件筛选：</span>
          {query.model&&<Tag closable onClose={()=>update({model:''})}>模型：{query.model}</Tag>}
          {query.status&&<Tag closable onClose={()=>update({status:''})}>结果：{plainProbeResultLabel(query.status)}</Tag>}
          {query.failureClass&&<Tag closable onClose={()=>update({failureClass:''})}>问题出在哪：{plainFailureLabel(query.failureClass)}</Tag>}
          {query.requestId&&<Tag closable onClose={()=>update({requestId:''})}>请求号：{query.requestId}</Tag>}
        </div>}
        {summary.length>0&&<div className="rt-problems">
          <span>异常集中在：</span>
          {summary.map(item=><button key={item.category} type="button" className={`rt-chip${category===item.category?' is-active':''}`} aria-pressed={category===item.category} onClick={()=>setCategory(category===item.category?'':item.category)}>{item.label} {item.count}</button>)}
          {category&&<button type="button" className="rt-chip is-clear" onClick={()=>setCategory('')}>清除</button>}
        </div>}
        {timeline.error&&<Alert type="error" showIcon title="读取检查记录失败" description={timeline.error.message} action={<Button size="small" onClick={()=>timeline.refetch()}>重试</Button>} style={{marginBottom:12}}/>}
        {events.error&&<Alert type="error" showIcon title="读取运行记录失败" description={events.error.message} action={<Button size="small" onClick={()=>events.refetch()}>重试</Button>} style={{marginBottom:12}}/>}
        {loading
          ?<div className="rt-log is-loading">{Array.from({length:6},(_,index)=><Skeleton key={index} active title={false} paragraph={{rows:1}}/>)}</div>
          :visible.length
            ?<>
              <ol className="rt-log">{visible.map(entry=><LogRow key={entry.key} entry={entry} details={details} names={names} showKey={!query.tokenId} defaultOpen={!!query.requestId&&entry.requestId===query.requestId}/>)}</ol>
              <div className="rt-log-foot">
                <span className="muted">已显示 {visible.length} 条{scoped.length>visible.length?`（共 ${scoped.length} 条，被当前筛选隐藏 ${scoped.length-visible.length} 条）`:''}</span>
                {canLoadMore&&<Button size="small" onClick={()=>setStep(value=>value+1)} loading={timeline.isFetching||events.isFetching}>加载更早的记录</Button>}
              </div>
            </>
            :<Empty description={scoped.length?'当前筛选下没有记录':'这段时间没有记录'}>
              <p className="muted" style={{maxWidth:460,margin:'0 auto 12px'}}>{scoped.length?'切回「全部」或清除筛选条件即可看到其他记录。':'可以换一个时间范围，或者稍后再看。'}</p>
              {scoped.length?<Button onClick={()=>{setLevel('all');setCategory('');setSearch('');update({model:'',status:'',failureClass:'',requestId:''});}}>清除筛选</Button>:query.range!=='7d'?<Button onClick={()=>update({range:'7d'})}>看近 7 天</Button>:null}
            </Empty>}
      </section>
    </div>
    <HelpDrawer open={help} onClose={()=>update({help:''})}/>
  </>;
}

// 左边的 Key 行：状态点 + 名字 + 一句话状态。
function KeyRow({data,selected,onSelect}:{data:ProbeFlowKeySummary;selected:boolean;onSelect:(tokenId:number)=>void}){
  const state=plainKeyState(data);
  return <button type="button" className={`rt-key is-${state.tone}${selected?' is-selected':''}`} onClick={()=>onSelect(data.tokenId)}>
    <span className="rt-dot"/>
    <span className="rt-key-main"><strong>{data.tokenName||'Key #'+data.tokenId}</strong><em>{data.siteName||'未知站点'} / {data.accountName||'未知账号'}</em></span>
    <span className="rt-key-state">{state.title}</span>
  </button>;
}

// 当前状态卡：现在是什么情况、为什么、影响什么、要不要人管，外加额度和每条线路。
function KeyStatus({data,diagnosis,budgetItem,onReset,resetting}:{data:ProbeFlowKeySummary;diagnosis:ReturnType<typeof plainKeyDiagnosis>;budgetItem?:ObservabilityBudget['items'][number];onReset:()=>void;resetting:boolean}){
  const next=plainNextCheck(data.nextActionAt,Date.now(),data.overdueCount);
  const exhausted=!!budgetItem&&budgetItem.limit>0&&budgetItem.used>=budgetItem.limit;
  return <section className={`rt-status is-${diagnosis.tone}`}>
    <header>
      <div><strong>{data.tokenName||'Key #'+data.tokenId}</strong><span className="muted">{data.siteName||'未知站点'} / {data.accountName||'未知账号'}</span></div>
      <Space size={8} wrap>
        {diagnosis.actionTo&&<Link to={diagnosis.actionTo}><Button size="small" type="primary">{diagnosis.actionLabel||'去处理'}</Button></Link>}
        <Link to={keyPanelLink(data)}><Button size="small">维护面板</Button></Link>
        {exhausted&&<Popconfirm title="重置这把 Key 今天的检查额度？" description="只清掉这把 Key 今天的检查计数，已有的检查记录保留。" okText="重置" cancelText="取消" onConfirm={onReset}><Button size="small" danger loading={resetting}>重置今日额度</Button></Popconfirm>}
      </Space>
    </header>
    <div className="rt-status-headline"><span className="rt-dot"/><strong>{diagnosis.headline}</strong></div>
    <dl className="rt-status-grid">
      <div><dt>为什么</dt><dd>{diagnosis.cause}</dd></div>
      <div><dt>影响</dt><dd>{diagnosis.impact}</dd></div>
      <div><dt>要你做什么</dt><dd>{diagnosis.action||'不用处理'}</dd></div>
      <div><dt>额度与排队</dt><dd>今天检查新模型 {data.discoveryUsed} / {data.discoveryLimit} · 本分钟 {data.rateUsedLastMinute} / {data.ratePerMinute} · 排队 {data.queueLen} 个模型{data.overdueCount?`（${data.overdueCount} 个已过计划时间）`:''} · 下次检查 {next}{budgetItem?` · 今日检查 ${budgetItem.used} / ${budgetItem.limit}`:''}</dd></div>
      {diagnosis.lines.length>0&&<div><dt>线路</dt><dd className="rt-status-lines">{diagnosis.lines.map(line=><Tooltip key={line.protocol} title={line.detail}><span className={`rt-chip is-${line.tone}`}>{protocolName(line.protocol)} {line.label}</span></Tooltip>)}</dd></div>}
    </dl>
  </section>;
}

// 一条日志：时间、级别、发生了什么、为什么；问题级直接写「怎么办」。点开看细节与原始数据。
function LogRow({entry,details,names,showKey,defaultOpen}:{entry:LogEntry;details:boolean;names:Map<number,string>;showKey:boolean;defaultOpen:boolean}){
  const[open,setOpen]=useState(defaultOpen);
  useEffect(()=>{setOpen(defaultOpen)},[defaultOpen]);
  const meta=details?logMeta(entry):[];
  return <li className={`rt-row is-${entry.level}`}>
    <button type="button" className="rt-row-head" aria-expanded={open} onClick={()=>setOpen(value=>!value)}>
      <time dateTime={entry.at}>{probeTimestamp(entry.at).slice(5)}</time>
      <span className="rt-level">{logLevelText[entry.level]}</span>
      <span className="rt-row-main"><strong>{entry.title}</strong>{entry.reason&&<span className="rt-row-reason">{entry.reason}</span>}</span>
      {showKey&&entry.tokenId&&<span className="rt-row-key">{names.get(entry.tokenId)||'Key #'+entry.tokenId}</span>}
    </button>
    {entry.action&&<p className="rt-row-action">怎么办：{entry.action}</p>}
    {meta.length>0&&<div className="rt-row-meta">{meta.join(' · ')}</div>}
    {open&&<div className="rt-row-detail"><LogDetail entry={entry} names={names}/></div>}
  </li>;
}

function LogDetail({entry,names}:{entry:LogEntry;names:Map<number,string>}){
  const fields=entry.source==='decision'?entry.raw:(entry.raw as ObservabilityEvent).fields;
  return <div className="rt-detail">
    <dl className="rt-detail-context">
      {entry.tokenId&&<div><dt>Key</dt><dd>{names.get(entry.tokenId)||'Key'}（#{entry.tokenId}）</dd></div>}
      {entry.model&&<div><dt>模型</dt><dd>{entry.model}</dd></div>}
      {entry.protocol&&<div><dt>线路</dt><dd>{protocolName(entry.protocol)}</dd></div>}
      {entry.requestId&&<div><dt>请求号</dt><dd>{entry.requestId}</dd></div>}
      <div><dt>时间</dt><dd>{probeTimestamp(entry.at)}</dd></div>
    </dl>
    {entry.source==='probe'&&entry.rawId&&<ProbeDetail id={entry.rawId}/>}
    {entry.requestId&&<RequestDetail requestId={entry.requestId}/>}
    {entry.source!=='probe'&&<RawData label="原始数据" value={fields}/>}
  </div>;
}

// 一次检查的完整细节：开始、结束、用时、HTTP、协议、状态变化、原始详情。
function ProbeDetail({id}:{id:number}){
  const detail=useQuery({queryKey:['probe-flow','event',id],queryFn:()=>api<ProbeFlowEvent>('/probe-flow/events/'+id)});
  if(detail.isPending)return <Skeleton active title={false} paragraph={{rows:3}}/>;
  if(detail.error)return <Alert type="error" showIcon title="读取这次检查的详情失败" description={detail.error.message}/>;
  const event=detail.data;if(!event)return null;
  let raw=event.detail||'';try{raw=JSON.stringify(JSON.parse(raw),null,2)}catch{/* 保留后端原文 */}
  return <>
    <dl className="rt-detail-context">
      <div><dt>开始</dt><dd>{probeTimestamp(event.startedAt)}</dd></div>
      <div><dt>结束</dt><dd>{probeTimestamp(event.finishedAt)}</dd></div>
      <div><dt>用时</dt><dd>{seconds(event.durationMs)}</dd></div>
      <div><dt>HTTP</dt><dd>{event.httpStatus||'—'}</dd></div>
      <div><dt>协议</dt><dd>{protocolName(event.upstreamProtocol)} → {protocolName(event.clientProtocol)}</dd></div>
      <div><dt>状态变化</dt><dd>{plainProbeResultLabel(event.stateBefore)} → {plainProbeResultLabel(event.stateAfter)}</dd></div>
      <div><dt>问题出在哪</dt><dd>{plainFailureLabel(event.failureClass)}</dd></div>
      <div><dt>请求 / 响应字节</dt><dd>{event.requestBytes??'—'} / {event.responseBytes??'—'}</dd></div>
    </dl>
    <RawData label="原始数据" value={raw}/>
  </>;
}

// 一次请求的选路过程：每条线路为什么能用 / 不能用、实际尝试了什么、有没有换线路重试。
function RequestDetail({requestId}:{requestId:string}){
  const trace=useQuery({queryKey:['observability','trace',requestId],queryFn:()=>observability<ObservabilityTrace>('/observability/requests/'+encodeURIComponent(requestId)+'/trace'),retry:false});
  if(trace.isPending)return <Skeleton active title={false} paragraph={{rows:4}}/>;
  if(trace.error)return <p className="muted">这次请求没有留下选路记录。</p>;
  const data=trace.data;if(!data)return null;
  const eligible=data.candidates.filter(item=>item.eligible).length;
  return <div className="rt-trace">
    <p className="rt-trace-head">结果：{plainOutcomeLabel('gate.decision',data.outcome)} · 共有 {data.candidates.length} 条线路，{eligible} 条可以选用 · 实际尝试 {data.attempts.length} 次</p>
    {data.candidates.length>0&&<><h5>每条线路为什么能用 / 不能用</h5><ul>{data.candidates.map(item=>{
      const state=plainChannelState(item.state);
      return <li key={`${item.channelId}:${item.tokenId}`}><span className={`rt-chip is-${state.tone}`}>{state.label}</span>线路 #{item.channelId} · Key #{item.tokenId} — {item.eligible?'可以选用':`被排除：${plainGateReasonLabel(item.reason)}`}{item.cooldownUntil?` · 暂停到 ${probeTimestamp(item.cooldownUntil)}`:''}</li>;
    })}</ul></>}
    {data.attempts.length>0&&<><h5>实际尝试</h5><ul>{data.attempts.map(item=><li key={item.sequence}>第 {item.sequence} 次 · 线路 #{item.channelId} · {observabilityAttemptStatusLabel(item.status)} · HTTP {item.httpStatus||'—'} · {seconds(item.durationMs)}</li>)}</ul></>}
    {data.degradations.length>0&&<><h5>自动换线路重试</h5><ul>{data.degradations.map((item,position)=><li key={position}>第 {item.attempt} 次尝试 · {observabilityCapabilityLabel(item.capability)} · 去掉了 {item.dropped.join('、')||'无'} · {plainOutcomeLabel('degrade.retry',item.outcome)}</li>)}</ul></>}
  </div>;
}

function RawData({label,value}:{label:string;value:unknown}){
  const text=typeof value==='string'?value:JSON.stringify(value,null,2);
  if(!text||text==='{}'||text==='无')return null;
  return <details className="rt-raw"><summary>{label}</summary><pre>{text}</pre></details>;
}

// 帮助：四个级别怎么读、一条日志怎么读、常见情况；调度规则与名词折叠在最后。
function HelpDrawer({open,onClose}:{open:boolean;onClose:()=>void}){
  return <Drawer title="怎么读这页" size={640} open={open} onClose={onClose} destroyOnHidden>
    <Space orientation="vertical" size={22} style={{width:'100%'}}>
      <section>
        <Typography.Title level={5}>这页在做什么</Typography.Title>
        <ul style={{paddingLeft:20,lineHeight:1.9,margin:0}}>
          {[
            '系统会定期给每把上游 Key 上的每个模型发一条很短的测试请求，确认它现在还能不能用；检查会消耗少量额度。',
            '每一次检查、每一轮调度决定、每一次线路状态变化和请求选线路，都会在这页留下一条记录，按时间倒序。',
            '左边选一把 Key：上面是它现在的情况，下面是它的完整日志。默认显示全部记录，调试行是灰色的。',
          ].map(line=><li key={line}>{line}</li>)}
        </ul>
      </section>
      <section>
        <Typography.Title level={5}>四个级别</Typography.Title>
        <Descriptions size="small" column={1} bordered items={[
          {key:'problem',label:'问题',children:'需要人看：检查失败、线路故障、请求没有可用线路。行里会直接写「怎么办」。'},
          {key:'warn',label:'注意',children:'有异常但系统会自己处理：暂时失败、线路有失败但还能用、换线路重试失败、额度用尽暂停。'},
          {key:'info',label:'信息',children:'正常结果：检查通过、线路恢复、请求选中线路、重试成功。'},
          {key:'debug',label:'调试',children:'系统内部步骤：每一轮的调度决定、被额度拦下的检查、正常请求选了哪条线路。排查时才有用的细节。'},
        ]}/>
      </section>
      <section>
        <Typography.Title level={5}>一条日志怎么读</Typography.Title>
        <Descriptions size="small" column={1} bordered items={[
          {key:'time',label:'时间',children:'事情发生的时刻，精确到秒。'},
          {key:'title',label:'发生了什么',children:'谁对哪个模型做了什么、结果如何。'},
          {key:'reason',label:'为什么',children:'上游返回的原因或系统当时的状态。'},
          {key:'action',label:'怎么办',children:'只有问题级才有：要不要人管、该去哪里处理。'},
          {key:'detail',label:'点开一行',children:'看这次检查的起止时间、HTTP 状态、协议与原始数据；请求类记录还能看到每条线路为什么被排除。'},
        ]}/>
      </section>
      <section>
        <Typography.Title level={5}>常见情况</Typography.Title>
        <Descriptions size="small" column={1} bordered items={[
          {key:'q1',label:'为什么一直等待中？',children:'多数是额度或频率限制：每个站点每分钟、每天能检查的次数有上限，到点自动继续，不会丢任务。'},
          {key:'q2',label:'检查失败会影响正常转发吗？',children:'不一定。检查失败只说明这把 Key 的这个模型暂时不可用，系统会换别的 Key 或线路继续转发；真实请求失败才会计入线路故障。'},
          {key:'q3',label:'「没有可用线路」是什么意思？',children:'这次请求需要的模型，在所有 Key 上都暂时不可用（暂停中、没权限、上游目录里没有）。点开这条记录能看到每条线路被排除的原因。'},
          {key:'q4',label:'检查额度用完了会怎样？',children:'只暂停自动检查，不影响正常转发；第二天自动恢复，也可以在这把 Key 的状态卡里手动重置今日额度。'},
        ]}/>
      </section>
      <details className="rt-deep">
        <summary>深入排查：调度规则与名词（给需要定位问题的人）</summary>
        <Space orientation="vertical" size={22} style={{width:'100%',marginTop:12}}>
          <section>
            <Typography.Title level={5}>调度优先级（P0 → P4）</Typography.Title>
            <Typography.Paragraph type="secondary">每一轮从最高优先级开始，高优先级为空才轮到下一档；每把 Key 一轮只取 1 件工作，避免紧急的恢复探测被新模型发现挤掉。</Typography.Paragraph>
            <Descriptions size="small" column={1} bordered items={[
              {key:'p0',label:'P0 手动触发',children:'操作员点「重新探测」后 10 分钟内最优先：跳过预算与 pacing，也不占发现配额'},
              {key:'p1',label:'P1 恢复探测',children:'线路被熔断且冷却已到期 → 一次通过即恢复参与选路'},
              {key:'p2',label:'P2 冷启动补测',children:'证据超过 24 小时且这 24 小时没有真实流量才补测'},
              {key:'p3',label:'P3 首次发现',children:'从未验证过的模型 → 受每日发现配额限制（默认 12）'},
              {key:'p4',label:'P4 首批引导',children:'新 Key 的首次目录读取与首批探测 → 走独立车道，24 小时内有效'},
            ]}/>
          </section>
          <section>
            <Typography.Title level={5}>失败三分类与影响范围</Typography.Title>
            <Descriptions size="small" column={1} bordered items={[
              // 与后端 persistence.ClassifyProbeFailure 同一口径：401/402/429 只影响账号，
              // 403 是「这把 Key 不能用这个模型/路由」，属于模型级失败。
              {key:'account',label:'账号受限',children:'401 凭证 / 402 余额 / 429 限流 → 只影响该账号：账号退避，不写站点 gate，不占其他账号额度'},
              {key:'model',label:'模型不可用',children:'403 权限 / 400 不支持 / 404 模型不存在 / 目录无此模型 → 按 (Key, 模型) 退避，其他账号仍各自验证一次'},
              {key:'transport',label:'网络异常',children:'超时 / 连接重置 / DNS → 站点级短退避（指数），不影响其他站点'},
            ]}/>
          </section>
          <section>
            <Typography.Title level={5}>名词</Typography.Title>
            <Descriptions size="small" column={1} bordered items={[
              {key:'tier',label:'档位',children:'这一轮探测被挑中的原因：人工触发 / 恢复探测 / 冷启动补测 / 首次发现 / 首批引导'},
              {key:'queue',label:'排队',children:'调度器下一轮会挑的探测任务数'},
              {key:'line',label:'线路（渠道）',children:'「上游 Key × 协议」这一条链路'},
              {key:'budget',label:'检查额度（预算）',children:'每日发现额度 + 每分钟站点速率；用完只暂停自动检查'},
            ]}/>
          </section>
        </Space>
      </details>
    </Space>
  </Drawer>;
}
