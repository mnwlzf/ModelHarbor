// 「探测与观测」：四个视图共用一份数据，点进一把 Key 看它的诊断。
//
//   态势大盘   现在哪里坏了、影响多大、是不是多个站点同时坏（站点健康矩阵 + 需要处理 + 故障时间带）。
//   Key 列表   每把 Key 一行写明现在的情况、为什么、线路与最近成败；可按状态 / 站点 / 账号筛选与分组。
//   请求可用性 我的请求为什么失败：漏斗、按小时的选路结果、路由可用性、失败请求与单条请求的决策链。
//   调度与额度 探测在做什么、钱花在哪、为什么被拦。
//   Key 诊断   选中某把 Key 后：当前状态卡、事故卡片、每条线路的状态条，以及从早到晚的故事线。
//
// 记录先归一成统一日志（runtime-log.ts），再还原成故事（runtime-story.ts）；总览的筛选、
// 分组与计数在 runtime-overview.ts。四个视图共用的聚合在 runtime-board.ts /
// runtime-requests.ts / runtime-schedule.ts / runtime-incidents.ts / runtime-cooling.ts，
// 都是纯函数，测试见 web/tests/。
// 深链接见 probeFlowText.ts 的 parseProbeFlowQuery；视图由 ?view= 决定。
import {useEffect,useMemo,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,App,Button,Descriptions,Drawer,Empty,Input,Popconfirm,Segmented,Select,Skeleton,Space,Switch,Tabs,Tag,Tooltip,Typography} from 'antd';
import {DownloadOutlined,InfoCircleOutlined,LeftOutlined,ReloadOutlined,RightOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {
  api,apiBlob,observability,observabilityPost,reasonText,
  type ObservabilityBudget,type ObservabilityChannel,type ObservabilityEvent,type ObservabilityEventsPage,type ObservabilityTrace,
  type ProbeFlowEvent,type ProbeFlowKeySummary,type ProbeFlowTimeline,type ProbeFlowTimelineItem,
} from '../../api';
import {refreshEvery,updatedLabel} from '../../refresh';
// 文件名里的日期也要按业务时区：用 toISOString 会给出 UTC 日期，北京时间凌晨导出会差一天。
import {formatDate} from '../../time';
import {
  logRangeMs,logRangeText,observabilityEventsQuery,parseProbeFlowQuery,probeFlowTimelineQuery,probeTimestamp,type LogRange,
} from '../../probeFlowText';
import {plainChannelReasonLabel,plainChannelState,plainFailureLabel,plainKeyState,plainNextCheck,plainProbeResultLabel} from '../../runtime-plain';
import {
  dropDuplicateProbes,filterLog,logMeta,mergeLog,observabilityEntry,plainKeyDiagnosis,probeEntry,protocolName,type LogEntry,
} from '../../runtime-log';
import {isRoutine,lineSegments,requestStory,toStories,type Story} from '../../runtime-story';
import {filterKeys,groupKeys,keyOptions,overviewCounts,toneText,type KeyFilter,type KeyGroupBy} from '../../runtime-overview';
import {coolingByToken} from '../../runtime-cooling';
import {keyIncidents} from '../../runtime-incidents';
import {windowCounts} from '../../runtime-board';
import {useRuntimeData} from './useRuntimeData';
import BoardView from './BoardView';
import RequestsView from './RequestsView';
import SchedulerView from './SchedulerView';
import KeyIncidents from './KeyIncidents';

type RuntimeView = 'board' | 'keys' | 'requests' | 'scheduler';
const VIEWS: {value: RuntimeView; label: string}[] = [
  {value: 'board', label: '态势大盘'},
  {value: 'keys', label: 'Key 列表'},
  {value: 'requests', label: '请求可用性'},
  {value: 'scheduler', label: '调度与额度'},
];
const parseView = (value: string | null): RuntimeView => (VIEWS.some(view => view.value === value) ? value as RuntimeView : 'board');

// 调试细节：默认关。打开后每张卡多出 HTTP、耗时、token、档位、请求号等原始字段。
const DETAILS_KEY='modelharbor.runtime.details';
const readDetails=()=>{try{return window.localStorage.getItem(DETAILS_KEY)==='1'}catch{return false}};
// 旧页面的参数：仍然接受（不会报错），但新页面不再使用，写回地址栏时顺手清掉。
const LEGACY_PARAMS=['tab','from','to','limit','window','kind','outcome','hours','channelView','trace'];
const TIMELINE_STEP=300;
const TIMELINE_MAX=1000;
const EVENTS_PAGE=200;

const seconds=(ms?:number|null)=>ms==null?'—':`${(ms/1000).toFixed(1)} 秒`;
const clock=(value?:string|number|null)=>probeTimestamp(typeof value==='number'?new Date(value).toISOString():value).slice(11);
const keyPanelLink=(key:ProbeFlowKeySummary)=>`/upstream?siteId=${key.siteId}&segment=keys&modelKey=${key.tokenId}&keyTab=pool`;
const rangeOptions=(Object.keys(logRangeText)as LogRange[]).map(value=>({value,label:logRangeText[value]}));

export default function Runtime(){
  const[params,setParams]=useSearchParams();
  const query=parseProbeFlowQuery(params);
  const client=useQueryClient();const{message}=App.useApp();
  const[details,setDetails]=useState(readDetails);
  const toggleDetails=(value:boolean)=>{setDetails(value);try{window.localStorage.setItem(DETAILS_KEY,value?'1':'0')}catch{/* 隐私模式下写不进去算了 */}};
  const[onlyProblems,setOnlyProblems]=useState(false);
  const[showRoutine,setShowRoutine]=useState(false);
  const[search,setSearch]=useState('');
  const[step,setStep]=useState(1);
  const[exporting,setExporting]=useState(false);
  // 总览的筛选：状态在本地，站点与账号写进地址栏（可以分享「某个站点现在怎么样」）。
  const[tone,setTone]=useState<KeyFilter['tone']>('all');
  const[text,setText]=useState('');
  const[groupBy,setGroupBy]=useState<KeyGroupBy>('site');
  const[collapsed,setCollapsed]=useState<Record<string,boolean>>({});
  // 时间范围的终点只在切换范围或手动刷新时移动，否则查询串每渲染都变，查询会被反复重发。
  const[anchor,setAnchor]=useState(()=>Date.now());
  useEffect(()=>{setAnchor(Date.now())},[query.range]);
  useEffect(()=>{setStep(1)},[query.tokenId,query.range,query.model,query.status,query.failureClass,query.requestId]);
  const from=useMemo(()=>new Date(anchor-logRangeMs[query.range]).toISOString(),[anchor,query.range]);
  const to=useMemo(()=>new Date(anchor).toISOString(),[anchor]);
  const fromMs=useMemo(()=>Date.parse(from),[from]);
  const toMs=useMemo(()=>Date.parse(to),[to]);

  const update=(patch:Record<string,string|number|undefined>)=>{
    const next=new URLSearchParams(params);
    for(const key of LEGACY_PARAMS)next.delete(key);
    for(const[key,value]of Object.entries(patch)){if(value===undefined||value==='')next.delete(key);else next.set(key,String(value));}
    setParams(next,{replace:true});
  };
  // 换 Key 时清掉上一把 Key 的筛选，否则「某个模型的记录」会被带到另一把 Key 上。
  const selectKey=(tokenId?:number)=>update({tokenId,model:'',status:'',failureClass:'',requestId:''});
  const refresh=()=>{setAnchor(Date.now());client.invalidateQueries({queryKey:['probe-flow']});client.invalidateQueries({queryKey:['observability']});};

  // 四个视图共用的数据（总览、线路、额度、汇总、选路 / 状态 / 额度事件、探测与调度）。
  const data=useRuntimeData(query.range,anchor);
  // 流量页的「查看决策链」只带请求号进来：直接落到请求可用性并弹出这条请求的决策链。
  const view=query.requestId&&!query.tokenId?'requests':parseView(params.get('view'));
  const timelineFilters={tokenId:query.tokenId,model:query.model||undefined,status:query.status||undefined,failureClass:query.failureClass||undefined,from,to,limit:Math.min(TIMELINE_MAX,TIMELINE_STEP*step)};
  // 故事线只在选中某把 Key 时才需要：没选中时不拉，省掉两次大查询。
  const timeline=useQuery({queryKey:['probe-flow','timeline',timelineFilters],queryFn:()=>api<ProbeFlowTimeline>('/probe-flow/timeline?'+probeFlowTimelineQuery(timelineFilters)),refetchInterval:refreshEvery.runtime,enabled:!!query.tokenId});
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
  },refetchInterval:refreshEvery.runtime,enabled:!!query.tokenId});

  const keys=data.keys;
  const names=useMemo(()=>new Map(keys.map(key=>[key.tokenId,key.tokenName])),[keys]);
  const allLines=data.lines;
  const selected=query.tokenId?keys.find(key=>key.tokenId===query.tokenId):undefined;
  const lines=useMemo(()=>allLines.filter(line=>line.tokenId===query.tokenId),[allLines,query.tokenId]);
  const budgetItem=useMemo(()=>(data.budget.data?.items||[]).find(item=>item.tokenId===query.tokenId),[data.budget.data,query.tokenId]);
  const diagnosis=useMemo(()=>selected?plainKeyDiagnosis({key:selected,lines}):undefined,[selected,lines]);
  const incidents=useMemo(()=>selected?keyIncidents({key:selected,lines,cooling:coolingByToken(data.gate).get(selected.tokenId),transitions:data.transitions,probeItems:data.probeItems,budgetEvents:data.budgetEvents}):[],[selected,lines,data.gate,data.transitions,data.probeItems,data.budgetEvents]);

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
  const stories=useMemo(()=>toStories(scoped,{showRoutine}),[scoped,showRoutine]);
  // 故事线从早到晚：最早的事在最上面，最后落到「现在」。
  const visible=useMemo(()=>{const list=onlyProblems?stories.filter(story=>story.tone!=='ok'):stories;return [...list].reverse();},[stories,onlyProblems]);
  const problemCount=useMemo(()=>stories.filter(story=>story.tone!=='ok').length,[stories]);
  const hiddenRoutine=useMemo(()=>scoped.filter(isRoutine).length,[scoped]);
  const canLoadMore=!events.data?.exhausted||timelineFilters.limit<TIMELINE_MAX;
  const loading=timeline.isPending||events.isPending;
  const updatedAt=Math.max(timeline.dataUpdatedAt||0,events.dataUpdatedAt||0,data.updatedAt);

  const resetBudget=useMutation({
    mutationFn:(tokenId:number)=>observabilityPost<{ok:boolean;day:string;tokenId:number;reset:number}>('/observability/budget/reset?tokenId='+tokenId),
    onSuccess:data=>{client.invalidateQueries({queryKey:['observability']});message.success(`已重置这把 Key 今天的检查额度（清掉 ${data.reset} 条计数）`);},
    onError:error=>message.error(error.message),
  });
  const exportCSV=async()=>{
    setExporting(true);
    try{
      const blob=await apiBlob('/probe-flow/export?'+probeFlowTimelineQuery(timelineFilters));const url=URL.createObjectURL(blob);const link=document.createElement('a');
      link.href=url;link.download=`运行记录-${formatDate(Date.now())}.csv`;document.body.appendChild(link);link.click();link.remove();URL.revokeObjectURL(url);
      message.success('已导出当前筛选条件下的检查记录');
    }catch(error){message.error((error as Error).message);}finally{setExporting(false);}
  };

  const filter:KeyFilter={tone,siteId:query.siteId,accountId:query.accountId,text};
  const filtered=useMemo(()=>filterKeys(keys,filter),[keys,tone,query.siteId,query.accountId,text]);
  const groups=useMemo(()=>groupKeys(filtered,groupBy),[filtered,groupBy]);
  const options=useMemo(()=>keyOptions(keys),[keys]);
  // Key 列表顶部那句话：没选中 Key 时故事线没有数据，改用四个视图共用的聚合来数。
  const counts=useMemo(()=>selected?overviewCounts(stories,allLines):windowCounts({probeItems:data.probeItems,gate:data.gate,lines:allLines}),[selected,stories,allLines,data.probeItems,data.gate]);
  const keyStates=useMemo(()=>keys.map(key=>({key,state:plainKeyState(key)})),[keys]);
  const act=keyStates.filter(item=>item.state.tone==='act').length;
  const wait=keyStates.filter(item=>item.state.tone==='wait').length;
  const position=selected?filtered.findIndex(key=>key.tokenId===selected.tokenId):-1;
  const help=params.get('help')==='1';
  const viewLabel=VIEWS.find(item=>item.value===view)?.label||'态势大盘';

  return <>
    <div className="page-heading">
      <div><div className="eyebrow">自动巡检 · 态势与诊断</div><h1>探测与观测</h1><p>系统自动检查每把上游 Key 上的模型还能不能用。先看大盘知道哪里坏了、影响多大，再点进一把 Key 看它从开始到结束发生了什么。</p></div>
      <Space wrap>
        <Select value={query.range} style={{width:130}} options={rangeOptions} onChange={value=>update({range:value})}/>
        <Tooltip title="打开后每张卡多出 HTTP 状态码、耗时、token、档位、请求号"><span className="rt-details"><Switch size="small" checked={details} onChange={toggleDetails}/>调试细节</span></Tooltip>
        <Button icon={<InfoCircleOutlined/>} onClick={()=>update({help:'1'})}>怎么读这页</Button>
        <Button icon={<ReloadOutlined/>} onClick={refresh}>刷新</Button>
      </Space>
    </div>
    <div className="rt-main">
      {data.error&&<Alert type="error" showIcon title="读取运行数据失败" description={data.error.message} action={<Button size="small" onClick={refresh}>重试</Button>}/>}
      {selected&&diagnosis
        ?<>
          <div className="rt-detail-bar">
            <button type="button" className="rt-link" onClick={()=>selectKey(undefined)}><LeftOutlined/> 返回{viewLabel}</button>
            {position>=0&&<span className="muted">当前筛选下第 {position+1} / {filtered.length} 把</span>}
            <span className="rt-detail-bar-end">
              <Button size="small" icon={<LeftOutlined/>} disabled={position<=0} onClick={()=>selectKey(filtered[position-1]?.tokenId)}>上一把</Button>
              <Button size="small" icon={<RightOutlined/>} iconPlacement="end" disabled={position<0||position>=filtered.length-1} onClick={()=>selectKey(filtered[position+1]?.tokenId)}>下一把</Button>
            </span>
          </div>
          <KeyStatus key={selected.tokenId} data={selected} diagnosis={diagnosis} budgetItem={budgetItem} onReset={()=>resetBudget.mutate(selected.tokenId)} resetting={resetBudget.isPending}/>
          <KeyIncidents incidents={incidents} pending={data.pending.gate||data.pending.transitions||data.pending.probes}/>
          {lines.length>0&&<LineStrips lines={lines} entries={entries} from={fromMs} to={toMs}/>}
          <div className="rt-logbar">
            <Input allowClear placeholder="搜索模型或请求号" style={{width:220}} value={search} onChange={event=>setSearch(event.target.value)}/>
            <Segmented value={onlyProblems?'problems':'all'} onChange={value=>setOnlyProblems(value==='problems')} options={[{value:'all',label:`全部 ${stories.length}`},{value:'problems',label:`只看有问题的 ${problemCount}`}]}/>
            <Tooltip title="正常请求（选中了线路、成功转发）每一条都有记录，但它们没有故事可讲"><span className="rt-details"><Switch size="small" checked={showRoutine} onChange={setShowRoutine}/>显示正常请求{!showRoutine&&hiddenRoutine>0?`（已隐藏 ${hiddenRoutine} 条）`:''}</span></Tooltip>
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
          {timeline.error&&<Alert type="error" showIcon title="读取检查记录失败" description={timeline.error.message} action={<Button size="small" onClick={()=>timeline.refetch()}>重试</Button>}/>}
          {events.error&&<Alert type="error" showIcon title="读取运行记录失败" description={events.error.message} action={<Button size="small" onClick={()=>events.refetch()}>重试</Button>}/>}
          {loading
            ?<div className="rt-log is-loading">{Array.from({length:4},(_,index)=><Skeleton key={index} active title={false} paragraph={{rows:2}}/>)}</div>
            :visible.length
              ?<>
                {canLoadMore&&<div className="rt-log-foot"><Button size="small" onClick={()=>setStep(value=>value+1)} loading={timeline.isFetching||events.isFetching}>加载更早发生的事</Button></div>}
                <ol className="rt-tl">
                  {visible.map(story=><StoryItem key={story.key} story={story} details={details} names={names} showKey={false} defaultOpen={!!query.requestId&&story.entry.requestId===query.requestId}/>)}
                  <li className={`rt-tl-item is-now is-${diagnosis.tone}`}>
                    <time>现在</time>
                    <div className="rt-tl-card">
                      <header><span className={`rt-badge is-${diagnosis.tone}`}>现在</span><strong>{diagnosis.headline}</strong></header>
                      <p className="rt-tl-detail">接下来：{diagnosis.action||'不用处理'}</p>
                    </div>
                  </li>
                </ol>
              </>
              :<Empty description={stories.length?'没有有问题的记录':'这段时间没有发生任何事'}>
                <p className="muted" style={{maxWidth:460,margin:'0 auto 12px'}}>{stories.length?'切回「全部」即可看到其他事情。':'可以换一个时间范围，或者稍后再看。'}</p>
                {stories.length?<Button onClick={()=>setOnlyProblems(false)}>看全部</Button>:query.range!=='7d'?<Button onClick={()=>update({range:'7d'})}>看近 7 天</Button>:null}
              </Empty>}
        </>
        :<>
          <Tabs className="rt-tabs" activeKey={view} onChange={value=>update({view:value==='board'?'':value})} items={VIEWS.map(item=>({key:item.value,label:item.label}))}/>
          {view==='board'&&<BoardView data={data} range={query.range} onOpenKey={selectKey}/>}
          {view==='keys'&&<Overview keys={keys} loading={data.loading} groups={groups} options={options} counts={counts} act={act} wait={wait} lines={allLines}
            tone={tone} onTone={setTone} text={text} onText={setText} groupBy={groupBy} onGroupBy={setGroupBy}
            siteId={query.siteId} accountId={query.accountId} onScope={patch=>update(patch)}
            collapsed={collapsed} onToggle={key=>setCollapsed(prev=>({...prev,[key]:!prev[key]}))}
            range={query.range} onRange={value=>update({range:value})} onOpen={selectKey} onReset={()=>{setTone('all');setText('');update({siteId:'',accountId:''});}}/>}
          {view==='requests'&&<RequestsView data={data} range={query.range} requestId={query.requestId} onClearRequest={()=>update({requestId:''})}/>}
          {view==='scheduler'&&<SchedulerView data={data} range={query.range} onOpenKey={selectKey}/>}
          <div className="rt-foot"><span className="muted">{updatedLabel(data.updatedAt||undefined,refreshEvery.runtime)}</span></div>
        </>}
    </div>
    <HelpDrawer open={help} onClose={()=>update({help:''})}/>
  </>;
}

// 总览：顶部一句话结论 + 筛选与分组 + 每把 Key 一行。
function Overview({keys,loading,groups,options,counts,act,wait,lines,tone,onTone,text,onText,groupBy,onGroupBy,siteId,accountId,onScope,collapsed,onToggle,range,onRange,onOpen,onReset}:{
  keys:ProbeFlowKeySummary[];loading:boolean;groups:ReturnType<typeof groupKeys>;options:ReturnType<typeof keyOptions>;counts:ReturnType<typeof overviewCounts>;act:number;wait:number;lines:ObservabilityChannel[];
  tone:KeyFilter['tone'];onTone:(value:KeyFilter['tone'])=>void;text:string;onText:(value:string)=>void;groupBy:KeyGroupBy;onGroupBy:(value:KeyGroupBy)=>void;
  siteId?:number;accountId?:number;onScope:(patch:Record<string,string|number|undefined>)=>void;collapsed:Record<string,boolean>;onToggle:(key:string)=>void;
  range:LogRange;onRange:(value:LogRange)=>void;onOpen:(tokenId:number)=>void;onReset:()=>void;
}){
  const headlineTone=act?'act':wait?'wait':'ok';
  const headline=!keys.length?'还没有 Key 参与自动检查':act?`有 ${act} 把 Key 需要处理`:wait?`${wait} 把 Key 在等待，系统会自动继续`:`全部 ${keys.length} 把 Key 正常`;
  const summary=[
    counts.checks?`检查 ${counts.checks} 次${counts.checksFailed?`（${counts.checksFailed} 次没通过）`:''}`:'',
    counts.linesFailed?`${counts.linesFailed} 条线路故障`:'',
    counts.linesDegraded?`${counts.linesDegraded} 条线路有失败但还能用`:'',
    counts.noCandidate?`${counts.noCandidate} 次请求没找到可用线路`:'',
    counts.fallbacks?`${counts.fallbacks} 次临时放行`:'',
    counts.retries?`${counts.retries} 次自动换线路重试`:'',
  ].filter(Boolean).join(' · ');
  const filtered=tone!=='all'||!!siteId||!!accountId||!!text;
  if(loading)return <div className="rt-log is-loading">{Array.from({length:5},(_,index)=><Skeleton key={index} active title={false} paragraph={{rows:2}}/>)}</div>;
  return <>
    <section className={`rt-ov-headline is-${headlineTone}`}>
      <div className="rt-status-headline"><span className="rt-dot"/><strong>{headline}</strong></div>
      {summary&&<p>{logRangeText[range]}：{summary}</p>}
      <p className="muted">点一把 Key 可以看它现在的情况和完整的故事线。</p>
    </section>
    <div className="rt-ov-bar">
      <Segmented value={tone} onChange={value=>onTone(value as KeyFilter['tone'])} options={[
        {value:'all',label:`全部 ${keys.length}`},{value:'act',label:`需要处理 ${act}`},{value:'wait',label:`等待中 ${wait}`},{value:'ok',label:`正常 ${keys.length-act-wait}`},
      ]}/>
      <Select allowClear placeholder="全部站点" style={{width:170}} value={siteId} options={options.sites} onChange={value=>onScope({siteId:value})}/>
      <Select allowClear placeholder="全部账号" style={{width:220}} value={accountId} options={options.accounts} onChange={value=>onScope({accountId:value})}/>
      <Input allowClear placeholder="搜索 Key、站点或账号" style={{width:220}} value={text} onChange={event=>onText(event.target.value)}/>
      <Select style={{width:130}} value={groupBy} options={[{value:'site',label:'按站点分组'},{value:'account',label:'按账号分组'},{value:'state',label:'按状态分组'},{value:'none',label:'不分组'}]} onChange={value=>onGroupBy(value as KeyGroupBy)}/>
      <span className="rt-logbar-end"><Select value={range} style={{width:130}} options={rangeOptions} onChange={value=>onRange(value as LogRange)}/></span>
    </div>
    {filtered&&<div className="rt-filters"><span className="muted">当前筛选下 {groups.reduce((sum,group)=>sum+group.keys.length,0)} 把 Key</span><button type="button" className="rt-link" onClick={onReset}>清除筛选</button></div>}
    {!groups.length
      ?<Empty description={keys.length?'没有符合筛选条件的 Key':'还没有 Key 参与自动检查'}>
        <p className="muted" style={{maxWidth:460,margin:'0 auto 12px'}}>{keys.length?'换一个筛选条件试试。':'先到「站点与账号」开启自动维护与自动检查。'}</p>
        {keys.length?<Button onClick={onReset}>清除筛选</Button>:<Link to="/upstream"><Button>前往站点与账号</Button></Link>}
      </Empty>
      :groups.map(group=><section className="rt-group" key={group.key}>
        <header>
          <button type="button" className="rt-group-toggle" aria-expanded={!collapsed[group.key]} onClick={()=>onToggle(group.key)}>{collapsed[group.key]?'▸':'▾'} {group.label}</button>
          <span className="muted">{group.keys.length} 把{group.act?` · 需要处理 ${group.act}`:''}{group.wait?` · 等待中 ${group.wait}`:''}</span>
        </header>
        {!collapsed[group.key]&&<ul className="rt-ov-list">{group.keys.map(key=><KeyRow key={key.tokenId} data={key} lines={lines.filter(line=>line.tokenId===key.tokenId)} onOpen={onOpen}/>)}</ul>}
      </section>)}
  </>;
}

// 总览里的一行：现在的情况、为什么、线路、最近成败。
function KeyRow({data,lines,onOpen}:{data:ProbeFlowKeySummary;lines:ObservabilityChannel[];onOpen:(tokenId:number)=>void}){
  const diagnosis=plainKeyDiagnosis({key:data,lines});
  const failed=data.accountFailedLastHour+data.modelFailedLastHour;
  const next=plainNextCheck(data.nextActionAt,Date.now(),data.overdueCount);
  return <li>
    <button type="button" className={`rt-ov-row is-${diagnosis.tone}`} onClick={()=>onOpen(data.tokenId)}>
      <span className="rt-dot"/>
      <span className="rt-ov-main">
        <span className="rt-ov-title"><strong>{data.tokenName||'Key #'+data.tokenId}</strong><span className={`rt-badge is-${diagnosis.tone}`}>{diagnosis.headline}</span><em>{data.siteName||'未知站点'} / {data.accountName||'未知账号'}</em></span>
        <span className="rt-ov-why">为什么：{diagnosis.cause}</span>
        <span className="rt-ov-meta">
          {diagnosis.lines.map(line=><span key={line.protocol} className={`rt-badge is-${line.tone}`}>{protocolName(line.protocol)} {line.label}</span>)}
          <span>排队 {data.queueLen} 个模型</span>
          <span>最近 1 小时 成功 {data.okLastHour} / 失败 {failed}</span>
          <span>下次检查 {next}</span>
        </span>
      </span>
      <span className="rt-ov-go">看故事线 <RightOutlined/></span>
    </button>
  </li>;
}

// 当前状态卡：现在是什么情况、为什么、影响什么、要不要人管，外加额度和排队。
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
      <div><dt>额度与排队</dt><dd>今天检查新模型 {data.discoveryUsed}{data.discoveryLimit>0?` / ${data.discoveryLimit}`:'（不限）'} · 本分钟 {data.rateUsedLastMinute}{data.ratePerMinute>0?` / ${data.ratePerMinute}`:'（不限）'} · 排队 {data.queueLen} 个模型{data.overdueCount?`（${data.overdueCount} 个已过计划时间）`:''} · 下次检查 {next}{budgetItem?` · 今日检查 ${budgetItem.used} 次${budgetItem.limit>0?` / ${budgetItem.limit}`:'（不限）'}`:''}</dd></div>
    </dl>
  </section>;
}

// 线路状态条：每条线路在这段时间里依次处于什么状态，鼠标放上去看变化原因。
function LineStrips({lines,entries,from,to}:{lines:ObservabilityChannel[];entries:LogEntry[];from:number;to:number}){
  return <section className="rt-lines">
    <h3>线路状态变化</h3>
    {lines.map(line=>{
      const state=plainChannelState(line.state);
      const segments=lineSegments(line,entries,from,to);
      return <div className="rt-line" key={line.protocol}>
        <div className="rt-line-head">
          <strong>{protocolName(line.protocol)}</strong>
          <span className={`rt-badge is-${state.tone}`}>{state.label}</span>
          {line.reason&&<span className="muted">{plainChannelReasonLabel(line.reason)}</span>}
        </div>
        <div className="rt-strip">
          {segments.map((segment,position)=><Tooltip key={position} title={`${clock(segment.start)} – ${clock(segment.end)}　${segment.label}${segment.reason?` · ${segment.reason}`:''}`}><i className={`is-${segment.tone}`} style={{flexGrow:Math.max(1,Math.round((segment.end-segment.start)/60000))}}/></Tooltip>)}
        </div>
        <div className="rt-strip-axis"><span>{clock(from)}</span><span>现在</span></div>
      </div>;
    })}
  </section>;
}

// 一件事：请求类记录要把实际尝试补进步骤里，所以先取一次选路过程再渲染。
function StoryItem({story,details,names,showKey,defaultOpen}:{story:Story;details:boolean;names:Map<number,string>;showKey:boolean;defaultOpen:boolean}){
  const requestId=story.kind==='request'?story.entry.requestId:undefined;
  const trace=useQuery({queryKey:['observability','trace',requestId],queryFn:()=>observability<ObservabilityTrace>('/observability/requests/'+encodeURIComponent(requestId||'')+'/trace'),enabled:!!requestId,retry:false});
  const resolved=requestId&&trace.data?requestStory(story.entry,trace.data):story;
  return <StoryCard story={resolved} details={details} names={names} showKey={showKey} defaultOpen={defaultOpen}/>;
}

// 一张故事卡：结论 + 步骤（节点）+ 怎么办；点「查看细节」看原始数据。
function StoryCard({story,details,names,showKey,defaultOpen}:{story:Story;details:boolean;names:Map<number,string>;showKey:boolean;defaultOpen:boolean}){
  const[open,setOpen]=useState(defaultOpen);
  useEffect(()=>{setOpen(defaultOpen)},[defaultOpen]);
  const meta=details?logMeta(story.entry):[];
  return <li className={`rt-tl-item is-${story.tone} is-${story.kind}`}>
    <time dateTime={story.at}>{clock(story.at)}</time>
    <div className="rt-tl-card">
      <header>
        <span className={`rt-badge is-${story.tone}`}>{story.badge}</span>
        <strong>{story.title}</strong>
        {showKey&&story.entry.tokenId&&<span className="rt-tl-key">{names.get(story.entry.tokenId)||'Key #'+story.entry.tokenId}</span>}
        {story.meta&&<span className="rt-tl-meta">{story.meta}</span>}
      </header>
      {story.nodes.length>0&&<ol className="rt-steps">{story.nodes.map(node=><li key={node.key} className={`rt-step is-${node.tone}`}>
        <span className="rt-step-name">{node.name}</span>
        <b>{node.value}</b>
        <em>{node.state}</em>
        {node.detail&&<small>{node.detail}</small>}
      </li>)}</ol>}
      {story.detail&&<p className="rt-tl-detail">{story.detail}</p>}
      {story.action&&<p className="rt-tl-action">怎么办：{story.action}</p>}
      {meta.length>0&&<div className="rt-row-meta">{meta.join(' · ')}</div>}
      <div className="rt-tl-foot"><button type="button" className="rt-link" aria-expanded={open} onClick={()=>setOpen(value=>!value)}>{open?'收起细节':'查看细节'}</button></div>
      {open&&<div className="rt-tl-more"><LogDetail entry={story.entry} names={names}/></div>}
    </div>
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
    {entry.source!=='probe'&&<RawData label="原始数据" value={fields}/>}
  </div>;
}

// 一次探测的消耗：token 来自上游响应，金额来自上游账本。没有账本证据时说「待对账」，
// 不显示 0——0 会被读成「这次没花钱」。
function probeCostText(event:ProbeFlowEvent){
  const tokens=[];
  if(event.inputTokens||event.outputTokens)tokens.push(`输入 ${event.inputTokens.toLocaleString('zh-CN')} / 输出 ${event.outputTokens.toLocaleString('zh-CN')} token`);
  if(event.cacheReadTokens)tokens.push(`缓存读 ${event.cacheReadTokens.toLocaleString('zh-CN')}`);
  if(event.cacheWriteTokens)tokens.push(`缓存写 ${event.cacheWriteTokens.toLocaleString('zh-CN')}`);
  const usage=tokens.length?tokens.join(' · '):'token 未记录';
  if(event.costSource==='actual'&&event.costUsd){
    const rate=event.rateMultiplier?`，倍率 ×${event.rateMultiplier}`:'';
    return `${usage} · 账本实报 $${event.costUsd}${rate}`;
  }
  return `${usage} · 金额待对账`;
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
      {/* 探测是真实计费调用：token 一直有，金额要等上游账本对回来（costSource=actual）。 */}
      <div><dt>这次消耗</dt><dd>{probeCostText(event)}</dd></div>
    </dl>
    <RawData label="原始数据" value={raw}/>
  </>;
}

function RawData({label,value}:{label:string;value:unknown}){
  const text=typeof value==='string'?value:JSON.stringify(value,null,2);
  if(!text||text==='{}'||text==='无')return null;
  return <details className="rt-raw"><summary>{label}</summary><pre>{text}</pre></details>;
}

// 帮助：三种颜色、怎么读一张故事卡、常见情况；调度规则与名词折叠在最后。
function HelpDrawer({open,onClose}:{open:boolean;onClose:()=>void}){
  return <Drawer title="怎么读这页" size={640} open={open} onClose={onClose} destroyOnHidden>
    <Space orientation="vertical" size={22} style={{width:'100%'}}>
      <section>
        <Typography.Title level={5}>这页在做什么</Typography.Title>
        <ul style={{paddingLeft:20,lineHeight:1.9,margin:0}}>
          {[
            '系统会定期给每把上游 Key 上的每个模型发一条很短的测试请求，确认它现在还能不能用；检查会消耗少量额度。',
            '总览先告诉你整体怎么样、哪几把 Key 要紧，可以按状态、站点、账号筛选，或按站点、账号、状态分组。',
            '点一把 Key 进去：最上面是它现在的情况，中间是每条线路这段时间的状态变化，下面按时间顺序讲每件事的来龙去脉，最后落到「现在」。',
          ].map(line=><li key={line}>{line}</li>)}
        </ul>
      </section>
      <section>
        <Typography.Title level={5}>三种颜色</Typography.Title>
        <Descriptions size="small" column={1} bordered items={[
          {key:'ok',label:'正常',children:'这一步按预期发生：检查通过、请求已转发、线路恢复正常。'},
          {key:'wait',label:'注意',children:'有点情况但系统会自己处理：稍后重试、线路有失败但还能用、额度用完暂停检查。'},
          {key:'act',label:'失败',children:'出了问题：上游拒绝、线路故障、请求没有可用线路。卡片上会写「怎么办」。'},
        ]}/>
      </section>
      <section>
        <Typography.Title level={5}>一张故事卡怎么读</Typography.Title>
        <Descriptions size="small" column={1} bordered items={[
          {key:'check',label:'检查',children:'五个节点：为什么检查 → 发出检查 → 上游响应 → 判定 → 结果。每个节点写明发生了什么、当时是什么状态。'},
          {key:'request',label:'请求',children:'收到请求 → 挑线路（几条可用、几条被排除、为什么）→ 每次实际尝试 → 换线路重试 → 结果。'},
          {key:'line',label:'线路状态',children:'一条线路从什么状态变到什么状态、因为什么、暂停到什么时候。'},
          {key:'decision',label:'调度',children:'系统这一轮为什么没安排检查（例如次数到上限），以及还排着多少个。'},
          {key:'detail',label:'查看细节',children:'点开看这次检查的起止时间、协议、字节数与原始数据。'},
        ]}/>
      </section>
      <section>
        <Typography.Title level={5}>常见情况</Typography.Title>
        <Descriptions size="small" column={1} bordered items={[
          {key:'q1',label:'为什么一直等待中？',children:'多数是额度或频率限制：每个站点每分钟、每天能检查的次数有上限，到点自动继续，不会丢任务。'},
          {key:'q2',label:'检查失败会影响正常转发吗？',children:'不一定。检查失败只说明这把 Key 的这个模型暂时不可用，系统会换别的 Key 或线路继续转发；真实请求失败才会计入线路故障。'},
          {key:'q3',label:'「没有可用线路」是什么意思？',children:'这次请求需要的模型，在所有 Key 上都暂时不可用（暂停中、没权限、上游目录里没有）。卡片上会列出每条线路被排除的原因。'},
          {key:'q4',label:'检查额度用完了会怎样？',children:'只暂停自动检查，不影响正常转发；第二天自动恢复，也可以在这把 Key 的状态卡里手动重置今日额度。'},
          {key:'q5',label:'正常请求在哪？',children:'选中了线路、成功转发的请求默认不显示；打开「显示正常请求」即可看到。'},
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
