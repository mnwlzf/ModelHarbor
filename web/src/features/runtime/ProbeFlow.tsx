// 深链接示例：/runtime?tab=overview、/runtime?tab=timeline&tokenId=7&model=gpt-5.6&status=failed&from=...
// 模型 × Key 的可达性矩阵只在分发页（/routing）维护，这一页不再有 matrix 页签；
// 旧链接 ?tab=matrix 由 parseProbeFlowQuery 回落到 overview。
//
// 这一页的读者是普通运维：默认只说「要不要人管、为什么、下一步做什么」，HTTP 状态码、
// 耗时、token、调度档位与调度决策都收在右上角的「技术细节」开关后面（runtime-plain.ts
// 负责通俗说法，probeFlowText.ts 继续负责契约枚举的中文映射）。
import {createContext,useContext,useEffect,useMemo,useState} from 'react';
import {Link,useNavigate,useSearchParams} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Drawer,Empty,Input,Segmented,Select,Space,Switch,Table,Tabs,Tag,Tooltip,Typography} from 'antd';
import {DownloadOutlined,InfoCircleOutlined,ReloadOutlined} from '@ant-design/icons';
import {useQuery,useQueryClient} from '@tanstack/react-query';
import {api,apiBlob,protocolOptions,reasonText,type ProbeFlowEvent,type ProbeFlowKeySummary,type ProbeFlowOverview,type ProbeFlowTimeline,type ProbeFlowTimelineItem,type Site} from '../../api';
import {refreshEvery,updatedLabel} from '../../refresh';
import {
  localInputToRFC3339,parseProbeFlowQuery,probeDecisionLabel,
  probeErrorLabel,probeFailureClassText,probeFailureLabel,probeFlowGroupOf,probeFlowGroups,probeFlowLink,probeFlowTabHints,probeFlowTabs,probeFlowTimelineQuery,probeNextAction,probeReasonLabel,probeStateHeadline,probeStateLabel,probeStatusLabel,
  probeStatusText,probeTierLabel,probeTimestamp,probeTimelineCounts,probeTimelineKindOf,rfc3339ToLocalInput,type ProbeFlowGroupKey,type ProbeFlowQuery,type ProbeFlowTab,type ProbeTimelineKind,
} from '../../probeFlowText';
import {plainFailureLabel,plainKeyState,plainNextCheck,plainOverviewSummary,plainProbeResultLabel,plainTierLabel,plainTimelineSentence,type PlainTone} from '../../runtime-plain';
import {relativeTime} from '../../time';
import {DecisionTraceDrawer,ObservabilityBudget,ObservabilityChannels,ObservabilityEvents,ObservabilityOverview,type TabProps as ObservabilityTabProps} from './Observability';

type UpdateFilter=(patch:Record<string,string|number|undefined>,tab?:ProbeFlowTab)=>void;

// 「技术细节」是整页共享的一个开关：默认关（普通运维只看到人话），打开后各页签
// 恢复 HTTP / 耗时 / token / 档位 / 调度决策等原始字段。偏好记在 localStorage。
const DetailsContext=createContext(false);
const useDetails=()=>useContext(DetailsContext);
const DETAILS_KEY='modelharbor.runtime.details';
const readDetails=()=>{try{return window.localStorage.getItem(DETAILS_KEY)==='1'}catch{return false}};

const tierColor=(tier:string)=>({bootstrap:'blue',revalidation:'green',discovery:'purple',recovery:'orange',manual:'gold'} as Record<string,string>)[tier]||'default';
const statusColor=(status:string)=>({passed:'green',failed:'red',retry:'gold',aborted:'default'} as Record<string,string>)[status]||'default';
const protocolLabel=(value?:string)=>value?protocolOptions.find(option=>option.value===value)?.label||'其他协议':'—';
const seconds=(ms?:number|null)=>ms==null?'—':`${(ms/1000).toFixed(1)} 秒`;

const useNow=()=>{
  const[now,setNow]=useState(()=>Date.now());
  useEffect(()=>{const timer=window.setInterval(()=>setNow(Date.now()),1000);return()=>window.clearInterval(timer);},[]);
  return now;
};

export default function ProbeFlow(){
  const[params,setParams]=useSearchParams();const query=parseProbeFlowQuery(params);const[help,setHelp]=useState(false);const client=useQueryClient();
  const[guideOpen,setGuideOpen]=useState(true);
  const[details,setDetails]=useState(readDetails);
  const toggleDetails=(value:boolean)=>{setDetails(value);try{window.localStorage.setItem(DETAILS_KEY,value?'1':'0')}catch{/* 隐私模式下写不进去就算了 */}};
  // Key 总览提到页面级：顶部结论横幅和「Key 状态」页签共用同一份数据，切页签不再重复拉。
  const overview=useQuery({queryKey:['probe-flow','overview'],queryFn:()=>api<ProbeFlowOverview>('/probe-flow/overview'),refetchInterval:refreshEvery.runtime});
  const keys=overview.data?.keys||[];
  const summary=useMemo(()=>plainOverviewSummary(keys),[keys]);
  // 决策链抽屉可以从事件流、渠道时间线或请求列表（?trace=）打开。
  const[traceRequestId,setTraceRequestId]=useState(query.trace);
  useEffect(()=>{setTraceRequestId(query.trace)},[query.trace]);
  const closeTrace=()=>{setTraceRequestId('');if(query.trace)update({trace:''});};
  const update:UpdateFilter=(patch,tab=query.tab)=>{
    const next=new URLSearchParams(params);next.set('tab',tab);
    for(const[key,value]of Object.entries(patch)){if(value===undefined||value==='')next.delete(key);else next.set(key,String(value));}
    setParams(next,{replace:true});
  };
  return <DetailsContext.Provider value={details}>
   <div className="page-heading"><div><div className="eyebrow">自动巡检 · 运行状态</div><h1>探测与观测</h1><p>系统会定期给每把上游 Key 的每个模型发一条很短的测试请求，确认它现在还能不能用，并把运行中的问题记下来。绝大多数情况不需要人工处理。</p></div><Space wrap><Tooltip title="打开后显示 HTTP 状态码、耗时、token、调度档位和系统调度记录"><span className="rt-details"><Switch size="small" checked={details} onChange={toggleDetails}/>技术细节</span></Tooltip><Button icon={<InfoCircleOutlined/>} onClick={()=>setHelp(true)}>怎么读这页</Button><Button icon={<ReloadOutlined/>} onClick={()=>client.invalidateQueries({queryKey:['probe-flow']})}>刷新</Button></Space></div>
   <RuntimeSummary summary={summary} loading={overview.isPending} updatedAt={overview.dataUpdatedAt}/>
   <ProbeGuide open={guideOpen} onToggle={()=>setGuideOpen(value=>!value)} onHelp={()=>setHelp(true)}/>
    <div className="pf-groups">
     <Segmented value={probeFlowGroupOf(query.tab)} onChange={value=>{const next=value as ProbeFlowGroupKey;if(next!==probeFlowGroupOf(query.tab))update({},probeFlowGroups.find(item=>item.key===next)!.tabs[0]);}} options={probeFlowGroups.map(item=>({value:item.key,label:item.label}))}/>
     <span className="pf-group-desc">{probeFlowGroups.find(item=>item.key===probeFlowGroupOf(query.tab))?.description}</span>
    </div>
   <Tabs className="pf-tabs" activeKey={query.tab} destroyOnHidden onChange={key=>update({},key as ProbeFlowTab)} items={probeFlowTabs.filter(tab=>probeFlowGroupOf(tab.key)===probeFlowGroupOf(query.tab)).map(tab=>({key:tab.key,label:tab.label,children:
    <><TabHint tab={tab.key}/>{tab.key==='overview'?<OverviewTab query={query} update={update} overview={overview}/>:tab.key==='timeline'?<TimelineTab query={query} update={update} active={query.tab==='timeline'}/>:<ObservabilityTab tab={tab.key} query={query} update={update} active={query.tab===tab.key} details={details} onTrace={setTraceRequestId}/>}</>
   }))}/>
   <HelpDrawer open={help} onClose={()=>setHelp(false)}/>
    <DecisionTraceDrawer requestId={traceRequestId} onClose={closeTrace}/>
  </DetailsContext.Provider>;
}

// 页面顶部的一句话结论：先说要不要人管，再把需要处理的 Key 直接列出来。
function RuntimeSummary({summary,loading,updatedAt}:{summary:ReturnType<typeof plainOverviewSummary>;loading:boolean;updatedAt:number}){
  if(loading)return <Card size="small" className="rt-summary" loading/>;
  const items=summary.act.slice(0,5);
  return <div className={`rt-summary is-${summary.tone}`}>
   <div className="rt-summary-main"><span className="rt-summary-dot"/><div><strong>{summary.headline}</strong><p>{summary.detail}{updatedAt?` · ${updatedLabel(updatedAt,refreshEvery.runtime)}`:''}</p></div></div>
   {items.length>0&&<ul className="rt-summary-list">{items.map(key=>{const state=plainKeyState(key);return <li key={key.tokenId}>
     <span className="rt-summary-key"><strong>{key.tokenName||'Key #'+key.tokenId}</strong><em>{key.siteName||'未知站点'} / {key.accountName||'未知账号'}</em></span>
     <span className="rt-summary-reason">{state.reason}</span>
     {state.actionTo&&<Link to={state.actionTo}>{state.actionLabel||'去处理'}</Link>}
   </li>})}{summary.act.length>items.length&&<li className="rt-summary-more">还有 {summary.act.length-items.length} 把，见下方「Key 状态」</li>}</ul>}
  </div>;
}

// 三步读懂这页：原来是一整段深色提示，既没人读也读不完；改成可收起的三张短卡。
function ProbeGuide({open,onToggle,onHelp}:{open:boolean;onToggle:()=>void;onHelp:()=>void}){
  const steps=[
    {n:'01',title:'这页在做什么',text:'系统每隔一段时间自动检查每把 Key 上的模型还能不能用。每次检查会发一条很短的请求，会消耗少量额度。'},
    {n:'02',title:'什么情况要你管',text:'只有标成「需要处理」的才要人管：通常是没启用、没开开关或账号信息过期。「等待中」是到点自动继续，不用管。'},
    {n:'03',title:'怎么查问题',text:'先看顶部的结论，再点进某把 Key 的检查记录看原因。需要 HTTP 状态码、耗时这类原始数据时，打开右上角「技术细节」。'},
  ];
  return <div className={`pf-guide${open?'':' is-closed'}`}>
   <div className="pf-guide-head"><strong>三步读懂这页</strong><span><Button type="link" size="small" onClick={onHelp}>完整说明</Button><Button type="link" size="small" onClick={onToggle}>{open?'收起':'展开'}</Button></span></div>
   {open&&<div className="pf-guide-steps">{steps.map(step=><div className="pf-guide-step" key={step.n}><span className="pf-guide-num">{step.n}</span><div><strong>{step.title}</strong><p>{step.text}</p></div></div>)}</div>}
  </div>;
}

function TabHint({tab}:{tab:ProbeFlowTab}){
  return <div className="pf-hint"><InfoCircleOutlined/><span>{probeFlowTabHints[tab]}</span></div>;
}

// Key 状态：每把 Key 一张卡。默认按「要不要人管」分类（正常 / 等待中 / 需要处理），
// 正常空闲不再像故障；打开技术细节后恢复原来的调度口径（待办、档位、额度、速率）。
type OverviewQuery={data?:ProbeFlowOverview;isPending:boolean;error:Error|null;dataUpdatedAt:number};
function OverviewTab({query,update,overview}:{query:ProbeFlowQuery;update:UpdateFilter;overview:OverviewQuery}){
  const now=useNow();
  const[tone,setTone]=useState<''|PlainTone>('');
  const keys=overview.data?.keys||[];
  const totals=useMemo(()=>keys.reduce((sum,key)=>({queue:sum.queue+key.queueLen,overdue:sum.overdue+key.overdueCount,ok:sum.ok+key.okLastHour,failed:sum.failed+key.accountFailedLastHour+key.modelFailedLastHour}),{queue:0,overdue:0,ok:0,failed:0}),[keys]);
  const counts=useMemo(()=>{const out={ok:0,wait:0,act:0};for(const key of keys)out[plainKeyState(key).tone]++;return out;},[keys]);
  const visible=useMemo(()=>tone?keys.filter(key=>plainKeyState(key).tone===tone):keys,[keys,tone]);
  const selected=query.tokenId?visible.filter(key=>key.tokenId===query.tokenId):visible;
  return <>
   <div className="pool-compact-stats pf-stats">
    {[
     {label:'参与自动检查的 Key',value:keys.length,note:`正常 ${counts.ok} · 等待中 ${counts.wait} · 需要处理 ${counts.act}`,tip:'所有开启了自动维护的上游 Key，按现在要不要人管拆分'},
     {label:'排队等待检查的模型',value:totals.queue,note:totals.overdue?`${totals.overdue} 个已过计划时间`:'都在计划时间内',tip:'系统接下来要检查的模型数量。「已过计划时间」说明被额度或频率限制压住，条件满足后自动执行'},
     {label:'最近 1 小时检查结果',value:totals.ok,note:`成功 ${totals.ok} · 失败 ${totals.failed}`,tip:'最近一小时真实发出的检查请求，按结果拆分'},
    ].map(item=><Tooltip key={item.label} title={item.tip}><Card size="small" className="pool-stat"><div className="pool-stat-label">{item.label}</div><strong className="pool-stat-value">{overview.isPending?'—':item.value}</strong><span className="pool-stat-note">{item.note}</span></Card></Tooltip>)}
   </div>
   <div className="pf-toolbar">
    <Segmented value={tone} onChange={value=>setTone(value as ''|PlainTone)} options={[{value:'',label:`全部 ${keys.length}`},{value:'act',label:`需要处理 ${counts.act}`},{value:'wait',label:`等待中 ${counts.wait}`},{value:'ok',label:`正常 ${counts.ok}`}]}/>
    <Select allowClear showSearch optionFilterProp="label" style={{width:320,maxWidth:'100%'}} placeholder="全部 Key" value={query.tokenId} options={keys.map(key=>({value:key.tokenId,label:`${key.siteName||'未知站点'} / ${key.accountName||'未知账号'} / ${key.tokenName||'Key '+key.tokenId}`}))} onChange={value=>update({tokenId:value})}/>
    <span className="muted">共 {selected.length} 把 Key · 倒计时每秒更新 · {updatedLabel(overview.dataUpdatedAt,refreshEvery.runtime)}</span>
   </div>
   {overview.error&&<Alert type="error" showIcon title={overview.error.message}/>}
   {overview.isPending?<div className="pf-key-grid">{Array.from({length:4},(_,index)=><Card key={index} loading size="small"/>)}</div>:
    selected.length?<div className="pf-key-grid">{selected.map(key=><KeyCard key={key.tokenId} data={key} now={now}/>)}</div>:
    <Empty description={keys.length?'没有符合当前筛选的 Key':'还没有 Key 参与自动检查'}>
     {keys.length?<Button onClick={()=>{setTone('');update({tokenId:''});}}>清除筛选</Button>:<>
      <p className="muted" style={{maxWidth:460,margin:'0 auto 12px'}}>可能原因：站点、账号或 Key 已停用；没有开启自动维护或自动检查。先到「站点与账号 → 调用 Key 管理」开启。</p>
      <Link to="/upstream"><Button>前往站点与账号</Button></Link>
     </>}
    </Empty>}
  </>;
}

function KeyCard({data,now}:{data:ProbeFlowKeySummary;now:number}){
  const navigate=useNavigate();
  const details=useDetails();
  const plain=plainKeyState(data);
  const failed=data.accountFailedLastHour+data.modelFailedLastHour;
  const next=plainNextCheck(data.nextActionAt,now,data.overdueCount);
  const technical=probeStateHeadline(data);
  return <Card size="small" className={`pf-key is-${plain.tone}`}>
   <div className="pf-key-head">
    <div className="pf-key-title"><strong>{data.tokenName||'Key #'+data.tokenId}</strong><span className="muted">{data.siteName||'未知站点'} / {data.accountName||'未知账号'}</span></div>
    {details
     ?<Tooltip title="档位：这把 Key 最近一次被调度时所处的优先级"><Tag color={tierColor(data.tier)}>{probeTierLabel(data.tier)}</Tag></Tooltip>
     :data.tier&&<span className="pf-key-tier">最近一次：{plainTierLabel(data.tier)}</span>}
   </div>
   <div className={`pf-key-state is-${plain.tone}`}>
    <span className="pf-state-dot"/>
    <div><strong>{plain.title}</strong><p>{plain.reason}</p>{plain.action&&<p className="pf-key-advice">{plain.action}</p>}</div>
   </div>
   {details?<div className="pf-key-metrics">
     <div><span>待办</span><b className={data.overdueCount?'is-overdue':''}>{data.queueLen}</b>{data.overdueCount>0&&<em>{data.overdueCount} 个已过计划时间</em>}</div>
     <div><span>下次动作</span><b>{probeNextAction(data.nextActionAt,now,data.overdueCount).text}</b></div>
     <div><span>今日新模型发现</span><b>{data.discoveryUsed} / {data.discoveryLimit}</b><em>冷启动补测 {data.revalidationToday} 次，不占此额度</em></div>
     <div><span>同站点速率</span><b>{data.rateUsedLastMinute} / {data.ratePerMinute}</b><em>次 / 分钟，到上限就排队</em></div>
     <div className="pf-key-tech"><span>调度口径</span><b>{technical.title}</b>{technical.advice&&<em>{technical.advice}</em>}</div>
    </div>:<div className="pf-key-metrics">
     <div><span>排队等待检查</span><b className={data.overdueCount?'is-overdue':''}>{data.queueLen} 个模型</b>{data.overdueCount>0&&<em>{data.overdueCount} 个已过计划时间</em>}</div>
     <div><span>下次检查</span><b>{next}</b></div>
     <div><span>今天检查新模型的额度</span><b>{data.discoveryUsed} / {data.discoveryLimit}</b><em>用完后明天自动恢复</em></div>
     <div><span>最近 1 小时</span><b className={failed?'is-overdue':''}>成功 {data.okLastHour} · 失败 {failed}</b>{failed>0&&<em>账号问题 {data.accountFailedLastHour} · 模型问题 {data.modelFailedLastHour}</em>}</div>
    </div>}
   <div className="pf-key-foot">
    <span>最近一次检查 {data.lastEventAt?relativeTime(data.lastEventAt,now):'还没有'}</span>
   </div>
   <div className="pf-key-actions">
    <Button type="link" size="small" onClick={()=>navigate(probeFlowLink({tab:'timeline',tokenId:data.tokenId}))}>查看检查记录</Button>
    {plain.actionTo&&<Link to={plain.actionTo}><Button type="link" size="small">{plain.actionLabel||'去处理'}</Button></Link>}
    {/* 模型 × Key 的可达性矩阵只在分发页维护（docs/console-ia.md §3「同一矩阵只画一次」），
        这一页不再画第二份，只把用户送过去。 */}
    <Link to="/routing" title="模型 × Key 的可达性矩阵只在分发页维护，这里不重复"><Button type="link" size="small">看它能用哪些模型</Button></Link>
   </div>
  </Card>;
}

// 这里原来是「模型状态」页签（MatrixTab / ModelKeyCards / MatrixCellDrawer）：
// 同一张「模型 × 每把 Key × 每个协议」矩阵的第二份实现，只是数据源换成探测页自己的
// 矩阵接口。按 docs/console-ia.md §3「同一矩阵只画一次」，矩阵只保留分发页
// （/routing 的 ModelPoolMatrix + ModelPoolDetail）那一份，这里整块删除；Key 卡片上的
// 「看它能用哪些模型」把用户送过去。

function TimelineTab({query,update,active}:{query:ProbeFlowQuery;update:UpdateFilter;active:boolean}){
  const{message}=App.useApp();const navigate=useNavigate();
  const details=useDetails();
  const[modelDraft,setModelDraft]=useState(query.model);const[exporting,setExporting]=useState(false);
  useEffect(()=>{setModelDraft(query.model)},[query.model]);
  const timelineQuery=probeFlowTimelineQuery(query);
  const timeline=useQuery({queryKey:['probe-flow','timeline',timelineQuery],queryFn:()=>api<ProbeFlowTimeline>('/probe-flow/timeline?'+timelineQuery),refetchInterval:refreshEvery.runtime,enabled:active});
  const overview=useQuery({queryKey:['probe-flow','overview'],queryFn:()=>api<ProbeFlowOverview>('/probe-flow/overview'),enabled:active});
  const sites=useQuery({queryKey:['sites'],queryFn:()=>api<Site[]>('/sites'),enabled:active});
  const keys=overview.data?.keys||[];
  const accounts=useMemo(()=>{const map=new Map<number,string>();for(const key of keys)map.set(key.accountId,key.accountName);return[...map.entries()].map(([value,label])=>({value,label}));},[keys]);
  const reset=()=>{const next=new URLSearchParams();next.set('tab','timeline');navigate('/runtime?'+next.toString(),{replace:true});};
  // 调度决策每一轮都写一条，远多于真实探测：默认只给普通运维看真实检查，技术细节里
  // 才允许切换到「全部 / 决策」，并把「已跳过」压暗。
  const[kind,setKind]=useState<ProbeTimelineKind>('all');
  const shownKind:ProbeTimelineKind=details?kind:'event';
  const items=timeline.data?.items||[];
  const counts=probeTimelineCounts(items);
  const rows=shownKind==='all'?items:items.filter(item=>probeTimelineKindOf(item)===shownKind);
  const exportCSV=async()=>{
  setExporting(true);
  try{
   const blob=await apiBlob('/probe-flow/export?'+timelineQuery);const url=URL.createObjectURL(blob);const link=document.createElement('a');
   link.href=url;link.download=`检查记录-${new Date().toISOString().slice(0,10)}.csv`;document.body.appendChild(link);link.click();link.remove();URL.revokeObjectURL(url);
   message.success('已导出当前筛选条件下的 CSV');
  }catch(error){message.error((error as Error).message);}finally{setExporting(false);}
  };
  const plainColumns=[
   {title:'时间',dataIndex:'at',width:160,render:(value:string)=><time dateTime={value}>{probeTimestamp(value)}</time>},
   {title:'Key',dataIndex:'tokenName',width:150,render:(value:string,item:ProbeFlowTimelineItem)=><span>{value||'Key '+item.tokenId}</span>},
   {title:'模型',dataIndex:'model',width:200,render:(value:string)=>value||'—'},
   {title:'结果',key:'result',width:170,render:(_:unknown,item:ProbeFlowTimelineItem)=><Tag color={statusColor(item.status)}>{plainProbeResultLabel(item.status)}</Tag>},
   {title:'原因',key:'reason',width:260,render:(_:unknown,item:ProbeFlowTimelineItem)=><span>{probeErrorLabel(item.errorCode,reasonText)}</span>},
  ];
  const technicalColumns=[
   {title:'时间',dataIndex:'at',width:160,render:(value:string)=><time dateTime={value}>{probeTimestamp(value)}</time>},
   {title:'类型',dataIndex:'kind',width:80,render:(value:string)=><Tag color={value==='decision'?'purple':'blue'}>{value==='decision'?'决策':'事件'}</Tag>},
   {title:'Key',dataIndex:'tokenName',width:130,render:(value:string,item:ProbeFlowTimelineItem)=><span>{value||'Key '+item.tokenId}</span>},
   {title:'模型',dataIndex:'model',width:180,render:(value:string)=>value||'—'},
   {title:'档位',dataIndex:'tier',width:110,render:(value:string)=><Tag color={tierColor(value)}>{probeTierLabel(value)}</Tag>},
   {title:'结果',key:'result',width:150,render:(_:unknown,item:ProbeFlowTimelineItem)=>item.kind==='decision'?<Tag color={item.decision==='skipped'?'gold':'green'}>{probeDecisionLabel(item.decision)}</Tag>:<Tag color={statusColor(item.status)}>{probeStatusLabel(item.status)}</Tag>},
   {title:'失败分类',dataIndex:'failureClass',width:110,render:(value:string)=>probeFailureLabel(value)},
   {title:'原因',key:'reason',width:230,render:(_:unknown,item:ProbeFlowTimelineItem)=>item.kind==='decision'?<span>{probeReasonLabel(item.reason,item.reasonText)}</span>:<span className="muted">{probeErrorLabel(item.errorCode,reasonText)}</span>},
   {title:'HTTP / 耗时',key:'http',width:130,render:(_:unknown,item:ProbeFlowTimelineItem)=>item.kind==='event'?`${item.httpStatus||'—'} · ${item.durationMs||0} ms`:'—'},
   {title:'队列',dataIndex:'queueLen',width:70,render:(value:number,item:ProbeFlowTimelineItem)=>item.kind==='decision'?value:'—'},
  ];
  return <>
   <div style={{display:'flex',gap:8,flexWrap:'wrap',alignItems:'center',marginBottom:12}}>
    <Select allowClear showSearch optionFilterProp="label" style={{width:180}} placeholder="全部站点" value={query.siteId} options={sites.data?.map(site=>({value:site.id,label:site.name}))} onChange={value=>update({siteId:value})}/>
    <Select allowClear showSearch optionFilterProp="label" style={{width:180}} placeholder="全部账号" value={query.accountId} options={accounts} onChange={value=>update({accountId:value})}/>
    <Select allowClear showSearch optionFilterProp="label" style={{width:200}} placeholder="全部 Key" value={query.tokenId} options={keys.map(key=>({value:key.tokenId,label:key.tokenName||'Key '+key.tokenId}))} onChange={value=>update({tokenId:value})}/>
    <Input.Search placeholder="精确模型名称" allowClear style={{width:220}} value={modelDraft} onChange={event=>{setModelDraft(event.target.value);if(!event.target.value)update({model:''});}} onSearch={value=>update({model:value.trim()})}/>
    <Select allowClear placeholder="全部结果" style={{width:140}} value={query.status||undefined} options={Object.entries(probeStatusText).map(([value,label])=>({value,label}))} onChange={value=>update({status:value})}/>
    {details&&<Select allowClear placeholder="全部失败分类" style={{width:160}} value={query.failureClass||undefined} options={Object.entries(probeFailureClassText).map(([value,label])=>({value,label}))} onChange={value=>update({failureClass:value})}/>}
   </div>
   <div style={{display:'flex',gap:8,flexWrap:'wrap',alignItems:'center',marginBottom:16}}>
    <span className="muted">时间段</span>
    <Input type="datetime-local" style={{width:210}} value={rfc3339ToLocalInput(query.from)} onChange={event=>update({from:localInputToRFC3339(event.target.value)})}/>
    <span className="muted">至</span>
    <Input type="datetime-local" style={{width:210}} value={rfc3339ToLocalInput(query.to)} onChange={event=>update({to:localInputToRFC3339(event.target.value)})}/>
    <Button onClick={reset}>清除筛选</Button>
    <span style={{flex:1}}/>
    <Button type="primary" icon={<DownloadOutlined/>} loading={exporting} onClick={exportCSV}>导出 CSV</Button>
   </div>
   {timeline.error&&<Alert type="error" showIcon title={timeline.error.message}/>}
    <div className="pf-timeline-bar">
     {details&&<Segmented value={kind} onChange={value=>setKind(value as ProbeTimelineKind)} options={[{value:'all',label:`全部 ${counts.all}`},{value:'event',label:`探测事件 ${counts.event}`},{value:'decision',label:`调度决策 ${counts.decision}`}]}/>}
     <span className="muted">{details?`本页 ${counts.all} 条：真实探测 ${counts.event} 条，调度决策 ${counts.decision} 条（其中 ${counts.skipped} 条是「已跳过」）。${kind==='all'?'决策是调度器每一轮的判断，通常远多于探测事件。':'当前只显示本页里的这一类记录，翻页后仍按同一筛选取数。'}`:`只显示真实检查记录（本页 ${counts.event} 条）；系统每一轮的调度判断共 ${counts.decision} 条，需要时打开右上角「技术细节」查看。`} · {updatedLabel(timeline.dataUpdatedAt,refreshEvery.runtime)}</span>
    </div>
    <Table<ProbeFlowTimelineItem> size="small" rowKey={item=>item.kind+'-'+item.id} dataSource={rows} rowClassName={item=>item.kind==='decision'&&item.decision==='skipped'?'pf-row-muted':''} loading={timeline.isPending} scroll={{x:details?1180:760}} pagination={{pageSize:50,showSizeChanger:false,showTotal:total=>`共 ${total} 条`}} expandable={{rowExpandable:item=>item.kind==='event',expandedRowRender:item=><EventDetail id={item.id}/>}} locale={{emptyText:<Empty description="该筛选条件下暂无记录"><p className="muted" style={{maxWidth:440,margin:'0 auto 12px'}}>可能原因：该时间段没有产生检查记录；筛选条件过窄；历史记录已按保留策略清理。可以清除筛选后重试。</p><Button onClick={reset}>清除筛选</Button></Empty>}} columns={details?technicalColumns:plainColumns}/>
  </>;
}

function EventDetail({id}:{id:number}){
  const details=useDetails();
  const detail=useQuery({queryKey:['probe-flow','event',id],queryFn:()=>api<ProbeFlowEvent>('/probe-flow/events/'+id)});
  if(detail.isPending)return <Card size="small" loading/>;
  if(detail.error)return <Alert type="error" showIcon title={detail.error.message}/>;
  const event=detail.data;if(!event)return null;
  let raw=event.detail||'';try{raw=JSON.stringify(JSON.parse(raw),null,2)}catch{/* 保留后端原文 */}
  return <Space orientation="vertical" size={12} style={{width:'100%'}}>
   <div className="pf-event-plain">{plainTimelineSentence(event,reasonText)}</div>
   <Descriptions size="small" column={3} items={[
    {key:'source',label:'Key',children:`${event.tokenName||'—'}（#${event.tokenId}）`},
    {key:'model',label:'模型',children:event.model||'—'},
    {key:'duration',label:'用时',children:seconds(event.durationMs)},
    {key:'started',label:'开始时间',children:probeTimestamp(event.startedAt)},
    {key:'finished',label:'结束时间',children:probeTimestamp(event.finishedAt)},
    {key:'failure',label:'问题出在哪',children:plainFailureLabel(event.failureClass)},
   ]}/>
   {details&&<>
    <Descriptions size="small" column={3} items={[
     {key:'protocol',label:'上游 / 客户端协议',children:`${protocolLabel(event.upstreamProtocol)} / ${protocolLabel(event.clientProtocol)}`},
     {key:'tier',label:'档位',children:probeTierLabel(event.tier)},
     {key:'status',label:'结果',children:<Tag color={statusColor(event.status)}>{probeStatusLabel(event.status)}</Tag>},
     {key:'class',label:'失败分类',children:probeFailureLabel(event.failureClass)},
     {key:'http',label:'HTTP / 耗时',children:`${event.httpStatus||'—'} · ${event.durationMs||0} ms`},
     {key:'bytes',label:'请求 / 响应字节',children:`${event.requestBytes??'—'} / ${event.responseBytes??'—'}`},
     {key:'state',label:'状态变化',children:`${probeStateLabel(event.stateBefore)} → ${probeStateLabel(event.stateAfter)}`},
     {key:'error',label:'上游错误',children:probeErrorLabel(event.errorCode,reasonText)},
    ]}/>
    <div><div className="muted" style={{marginBottom:6}}>原始详情</div><pre style={{margin:0,padding:12,background:'#f8fafb',border:'1px solid #eef1f4',borderRadius:8,fontSize:12,lineHeight:1.7,whiteSpace:'pre-wrap',wordBreak:'break-all',maxHeight:320,overflow:'auto'}}>{raw||'无'}</pre></div>
   </>}
  </Space>;
}

// 帮助抽屉：前半部分给普通运维（这页在做什么、三种状态、常见情况怎么办），
// 后半部分把原来的状态机说明收进一个默认折叠的「深入排查」块。
function HelpDrawer({open,onClose}:{open:boolean;onClose:()=>void}){
  return <Drawer title="怎么读这页" size={640} open={open} onClose={onClose} destroyOnHidden>
   <Space orientation="vertical" size={22} style={{width:'100%'}}>
    <section>
     <Typography.Title level={5}>这页在做什么</Typography.Title>
     <ul style={{paddingLeft:20,lineHeight:1.9,margin:0}}>
      {[
       '系统会定期给每把上游 Key 上的每个模型发一条很短的测试请求，确认它现在还能不能用；检查会消耗少量额度。',
       '检查结果决定这个模型能不能被转发出去。真实请求成功或失败，也会顺带更新状态。',
       '这一页只负责「看」和「查」；要改开关、启用账号，去「站点与账号」。',
      ].map(line=><li key={line}>{line}</li>)}
     </ul>
    </section>
    <section>
     <Typography.Title level={5}>三种状态</Typography.Title>
     <Descriptions size="small" column={1} bordered items={[
      {key:'ok',label:'正常',children:'系统自己在跑，不用管。可能是正在排队检查，也可能暂时没有要检查的模型。'},
      {key:'wait',label:'等待中',children:'被额度、频率、冷却或重试间隔挡了一下，到点自动继续，不用管。'},
      {key:'act',label:'需要处理',children:'系统自己解决不了：通常是没启用、没开开关、账号信息过期或余额不足。卡片上会写清楚去哪处理。'},
     ]}/>
    </section>
    <section>
     <Typography.Title level={5}>常见情况</Typography.Title>
     <Descriptions size="small" column={1} bordered items={[
      {key:'q1',label:'为什么一直显示等待中？',children:'多数是额度或频率限制：每个站点每分钟、每天能检查的次数有上限，到点自动继续，不会丢任务。'},
      {key:'q2',label:'检查失败会影响正常转发吗？',children:'不一定。检查失败只说明这把 Key 的这个模型暂时不可用，系统会换别的 Key 或线路继续转发；真实请求失败才会计入线路故障。'},
      {key:'q3',label:'「没有可用线路」是什么意思？',children:'这次请求需要的模型，在所有 Key 上都暂时不可用（冷却、没权限、上游目录里没有）。到「运行情况 → 线路状态」可以看每条线路的原因。'},
      {key:'q4',label:'检查额度用完了会怎样？',children:'只暂停自动检查，不影响正常转发；第二天自动恢复，确认故障已排除也可以在「检查额度」里手动重置。'},
      {key:'q5',label:'想看更细的数据？',children:'打开右上角「技术细节」：会多出 HTTP 状态码、耗时、token、调度档位，以及系统每一轮的调度记录。'},
     ]}/>
    </section>
    <details className="rt-deep">
     <summary>深入排查：调度规则与名词（给需要定位问题的人）</summary>
     <Space orientation="vertical" size={22} style={{width:'100%',marginTop:12}}>
      <section>
       <Typography.Title level={5}>调度优先级（P0 → P4）</Typography.Title>
       <Typography.Paragraph type="secondary">每一轮从最高优先级开始，高优先级为空才轮到下一档；每把 Key 一轮只取 1 件工作，避免紧急的恢复探测被新模型发现挤掉。</Typography.Paragraph>
       <Descriptions size="small" column={1} bordered items={[
        // 与 docs/scheduled-tasks.md §3.1（优先级表）与 §2.2（首批引导车道）同一口径。
        // 通过即长期有效（valid_until 直接写 2100 年），只有失败恢复与冷启动会再测，
        // 所以这里不再出现「到期复审」——那是会被误读成"每 24 小时全量重测"的旧语义。
        {key:'p0',label:'P0 手动触发',children:'操作员点「重新探测」后 10 分钟内最优先（manualProbeWindow = 10 分钟）：跳过预算与 pacing，也不占发现配额'},
        {key:'p1',label:'P1 恢复探测',children:'通道被熔断且冷却已到期 → 一次通过即恢复参与选路；豁免 pacing，但受每日硬顶'},
        {key:'p2',label:'P2 冷启动补测',children:'证据超过 24 小时且这 24 小时没有真实流量才补测；有流量证明的通道由流量负责，不再计划复审'},
        {key:'p3',label:'P3 首次发现',children:'从未验证过的模型（tested_at=0）→ 受每日发现配额限制（默认 12）'},
        {key:'p4',label:'P4 首批引导',children:'新 Key 的首次目录读取与首批探测 → 走独立车道（1 秒一拍、一次一个），24 小时内有效'},
       ]}/>
      </section>
      <section>
       <Typography.Title level={5}>失败三分类与影响范围</Typography.Title>
       <Descriptions size="small" column={1} bordered items={[
        // 与后端 persistence.ClassifyProbeFailure 同一口径：401/402/429 只影响账号，
        // 403 是「这把 Key 不能用这个模型/路由」，属于模型级失败。把 403 写在账号受限
        // 下会让运营停掉整把 Key，而实际只需要换模型。
        {key:'account',label:'账号受限',children:'401 凭证 / 402 余额 / 429 限流 → 只影响该账号：账号退避，不写站点 gate，不占其他账号额度'},
        {key:'model',label:'模型不可用',children:'403 权限 / 400 不支持 / 404 模型不存在 / 目录无此模型 → 按 (Key, 模型) 退避，其他账号仍各自验证一次'},
        {key:'transport',label:'网络异常',children:'超时 / 连接重置 / DNS → 站点级短退避（指数），不影响其他站点'},
       ]}/>
      </section>
      <section>
       <Typography.Title level={5}>为什么“没跑”</Typography.Title>
       <ul style={{paddingLeft:20,lineHeight:1.9,margin:0}}>
        {[
         '未到补测时间 → 通过后不再计划复审，只有失败恢复与冷启动（24 小时无流量）才会再测',
         '暂无待办 → 当前队列为空',
         '今日新模型探测额度已用尽 → 冷启动补测与人工触发仍会执行',
         '同站点速率上限，已排队 → 不会丢弃，下一分钟继续',
         '站点冷却中 → 上游临时故障的站点级退避',
         '该账号退避中 → 账号受限只影响它自己',
         '首检队列有未完成项 → 只挡首次发现与首批引导，不挡冷启动补测',
         '上游状态过期，请同步账号 → 先同步账号快照',
         '计费证据失效，请核验计费 → 先补账或核验计费',
         '账号额度不足或被限流 → 只影响该账号，其他账号照常',
         '站点 / 账号 / Key 已停用 → 检查启停状态与自动维护开关',
        ].map(line=><li key={line}>{line}</li>)}
       </ul>
      </section>
      <section>
       <Typography.Title level={5}>名词</Typography.Title>
        <Descriptions size="small" column={1} bordered items={[
         {key:'tier',label:'档位',children:'这一轮探测被挑中的原因：人工触发 / 恢复探测 / 冷启动补测 / 首次发现 / 首批引导；卡片上的档位标签沿用旧名（定期复审、首屏预热），指的是同一档'},
         {key:'queue',label:'待办',children:'调度器下一轮会挑的探测任务数'},
         {key:'overdue',label:'已过计划时间',children:'任务在队列里，但已经过了计划执行时间；通常是被额度、速率或冷却压住'},
         {key:'discovery',label:'今日新模型发现额度',children:'每天（UTC）允许为「上游新出现的模型」发起的探测次数；冷启动补测与人工触发不占它'},
         {key:'rate',label:'同站点速率',children:'同一个站点每分钟最多发起的探测次数；到上限就排队，不丢弃'},
         {key:'first',label:'首检',children:'新 Key 第一次把模型逐个验证一遍（独立车道，24 小时内有效）；首检没跑完时只挡首次发现与首批引导'},
         {key:'channel',label:'线路（渠道）',children:'「上游 Key × 协议」这一条链路；观测页原来叫渠道'},
         {key:'budget',label:'预算（检查额度）',children:'每日发现额度 + 每分钟站点速率'},
        ]}/>
       </section>
      {/* 原来这里还有一张 8 档单元格配色表；那套颜色只服务于已删除的矩阵，
          状态说法现在统一走 status.ts（图例见「分发 → 模型池与路由」）。 */}
     </Space>
    </details>
   </Space>
  </Drawer>;
}

// 观测四个页签共用一组 props；按页签挑选具体视图。
function ObservabilityTab({tab,...props}:ObservabilityTabProps&{tab:ProbeFlowTab}){
  if(tab==='obs-overview')return <ObservabilityOverview {...props}/>;
  if(tab==='obs-events')return <ObservabilityEvents {...props}/>;
  if(tab==='obs-channels')return <ObservabilityChannels {...props}/>;
  return <ObservabilityBudget {...props}/>;
}
