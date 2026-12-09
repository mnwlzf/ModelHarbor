// 深链接示例：/probe-flow?tab=overview、/probe-flow?tab=matrix&siteId=3、
// /probe-flow?tab=timeline&tokenId=7&model=gpt-5.6&status=failed&from=...
import {useEffect,useMemo,useState} from 'react';
import {Link,useNavigate,useSearchParams} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Drawer,Empty,Input,Segmented,Select,Skeleton,Space,Table,type TableColumnsType,Tabs,Tag,Tooltip,Typography} from 'antd';
import {DownloadOutlined,InfoCircleOutlined,ReloadOutlined} from '@ant-design/icons';
import {useQuery,useQueryClient} from '@tanstack/react-query';
import {api,apiBlob,num,protocolOptions,reasonText,type ModelPoolProbe,type ModelPoolStatus,type ProbeFlowEvent,type ProbeFlowKeySummary,type ProbeFlowMatrix,type ProbeFlowMatrixCell,type ProbeFlowOverview,type ProbeFlowTimeline,type ProbeFlowTimelineItem,type Site} from '../api';
import {poolState} from '../pool-status';
import {
  localInputToRFC3339,matrixTone,matrixToneList,parseProbeFlowQuery,probeDecisionLabel,
  probeErrorLabel,probeFailureClassText,probeFailureLabel,probeFlowGroupOf,probeFlowGroups,probeFlowLink,probeFlowTabHints,probeFlowTabs,probeFlowTimelineQuery,probeNextAction,probeReasonLabel,probeRunState,probeStateHeadline,probeStateLabel,probeStatusLabel,
  probeStatusText,probeTierLabel,probeTimestamp,probeTimelineCounts,probeTimelineKindOf,rfc3339ToLocalInput,type ProbeFlowGroupKey,type ProbeFlowQuery,type ProbeFlowTab,type ProbeTimelineKind,
} from '../probeFlowText';
import {relativeTime} from '../time';
import {DecisionTraceDrawer,ObservabilityBudget,ObservabilityChannels,ObservabilityEvents,ObservabilityOverview,type TabProps as ObservabilityTabProps} from './Observability';

type UpdateFilter=(patch:Record<string,string|number|undefined>,tab?:ProbeFlowTab)=>void;

const tierColor=(tier:string)=>({bootstrap:'blue',revalidation:'green',discovery:'purple',recovery:'orange',manual:'gold'} as Record<string,string>)[tier]||'default';
const statusColor=(status:string)=>({passed:'green',failed:'red',retry:'gold',aborted:'default'} as Record<string,string>)[status]||'default';
const protocolLabel=(value?:string)=>value?protocolOptions.find(option=>option.value===value)?.label||'其他协议':'—';

const useNow=()=>{
 const[now,setNow]=useState(()=>Date.now());
 useEffect(()=>{const timer=window.setInterval(()=>setNow(Date.now()),1000);return()=>window.clearInterval(timer);},[]);
 return now;
};

export default function ProbeFlow(){
 const[params,setParams]=useSearchParams();const query=parseProbeFlowQuery(params);const[help,setHelp]=useState(false);const client=useQueryClient();
  const[guideOpen,setGuideOpen]=useState(true);
  // 决策链抽屉可以从事件流、渠道时间线或请求列表（?trace=）打开。
  const[traceRequestId,setTraceRequestId]=useState(query.trace);
  useEffect(()=>{setTraceRequestId(query.trace)},[query.trace]);
  const closeTrace=()=>{setTraceRequestId('');if(query.trace)update({trace:''});};
 const update:UpdateFilter=(patch,tab=query.tab)=>{
  const next=new URLSearchParams(params);next.set('tab',tab);
  for(const[key,value]of Object.entries(patch)){if(value===undefined||value==='')next.delete(key);else next.set(key,String(value));}
  setParams(next,{replace:true});
 };
 return <>
  <div className="page-heading"><div><div className="eyebrow">PROBE FLOW</div><h1>探测流程</h1><p>探测会定期给每把上游 Key 的每个模型发一次小额请求，确认它现在还能用；结果决定这个模型能不能参与转发。</p></div><Space wrap><Button icon={<InfoCircleOutlined/>} onClick={()=>setHelp(true)}>状态机说明</Button><Button icon={<ReloadOutlined/>} onClick={()=>client.invalidateQueries({queryKey:['probe-flow']})}>刷新</Button></Space></div>
  <ProbeGuide open={guideOpen} onToggle={()=>setGuideOpen(value=>!value)} onHelp={()=>setHelp(true)}/>
   <div className="pf-groups">
    <Segmented value={probeFlowGroupOf(query.tab)} onChange={value=>{const next=value as ProbeFlowGroupKey;if(next!==probeFlowGroupOf(query.tab))update({},probeFlowGroups.find(item=>item.key===next)!.tabs[0]);}} options={probeFlowGroups.map(item=>({value:item.key,label:item.label}))}/>
    <span className="pf-group-desc">{probeFlowGroups.find(item=>item.key===probeFlowGroupOf(query.tab))?.description}</span>
   </div>
  <Tabs className="pf-tabs" activeKey={query.tab} destroyOnHidden onChange={key=>update({},key as ProbeFlowTab)} items={probeFlowTabs.filter(tab=>probeFlowGroupOf(tab.key)===probeFlowGroupOf(query.tab)).map(tab=>({key:tab.key,label:tab.label,children:
   <><TabHint tab={tab.key}/>{tab.key==='overview'?<OverviewTab query={query} update={update} active={query.tab==='overview'}/>:tab.key==='matrix'?<MatrixTab query={query} update={update} active={query.tab==='matrix'}/>:tab.key==='timeline'?<TimelineTab query={query} update={update} active={query.tab==='timeline'}/>:<ObservabilityTab tab={tab.key} query={query} update={update} active={query.tab===tab.key} onTrace={setTraceRequestId}/>}</>
  }))}/>
  <StateMachineDrawer open={help} onClose={()=>setHelp(false)}/>
   <DecisionTraceDrawer requestId={traceRequestId} onClose={closeTrace}/>
 </>;
}

// 三步读懂这页：原来是一整段深色提示，既没人读也读不完；改成可收起的三张短卡。
function ProbeGuide({open,onToggle,onHelp}:{open:boolean;onToggle:()=>void;onHelp:()=>void}){
  const steps=[
    {n:'01',title:'在做什么',text:'每一轮按优先级挑活：人工触发 → 冷却复测 → 到期复审 → 新模型发现 → 首屏预热。高优先级没有活才轮到下一档。'},
    {n:'02',title:'为什么没在跑',text:'「已停用」要人去启用或打开开关；「等待中」是额度、速率、冷却或退避，到点自动继续；「空闲」是正常状态。'},
    {n:'03',title:'失败了算谁的',text:'账号受限只影响这个账号；模型不可用只影响这个模型；网络异常只影响这个站点。三者互不拖累。'},
  ];
  return <div className={`pf-guide${open?'':' is-closed'}`}>
   <div className="pf-guide-head"><strong>三步读懂这页</strong><span><Button type="link" size="small" onClick={onHelp}>完整状态机说明</Button><Button type="link" size="small" onClick={onToggle}>{open?'收起':'展开'}</Button></span></div>
   {open&&<div className="pf-guide-steps">{steps.map(step=><div className="pf-guide-step" key={step.n}><span className="pf-guide-num">{step.n}</span><div><strong>{step.title}</strong><p>{step.text}</p></div></div>)}</div>}
  </div>;
}

function TabHint({tab}:{tab:ProbeFlowTab}){
  return <div className="pf-hint"><InfoCircleOutlined/><span>{probeFlowTabHints[tab]}</span></div>;
}

// 总览：每把 Key 一张卡。原来把「当前阻塞」一律涂成警示色，连「暂无待办」都像故障，
// 「下次动作」还会把长期有效的协议显示成几十年的倒计时；现在先给状态和该做什么。
function OverviewTab({query,update,active}:{query:ProbeFlowQuery;update:UpdateFilter;active:boolean}){
  const overview=useQuery({queryKey:['probe-flow','overview'],queryFn:()=>api<ProbeFlowOverview>('/probe-flow/overview'),refetchInterval:15000,enabled:active});
  const now=useNow();
  const[state,setState]=useState('');
  const keys=overview.data?.keys||[];
  const totals=useMemo(()=>keys.reduce((sum,key)=>({queue:sum.queue+key.queueLen,overdue:sum.overdue+key.overdueCount,ok:sum.ok+key.okLastHour,account:sum.account+key.accountFailedLastHour,model:sum.model+key.modelFailedLastHour}),{queue:0,overdue:0,ok:0,account:0,model:0}),[keys]);
  const counts=useMemo(()=>{const out={stopped:0,waiting:0,working:0,idle:0};for(const key of keys)out[probeRunState(key.blockedBy,key.queueLen)]++;return out;},[keys]);
  const visible=useMemo(()=>state?keys.filter(key=>probeRunState(key.blockedBy,key.queueLen)===state):keys,[keys,state]);
  const selected=query.tokenId?visible.filter(key=>key.tokenId===query.tokenId):visible;
  return <>
   <div className="pool-compact-stats pf-stats">
    {[
     {label:'探测 Key',value:keys.length,note:`已停用 ${counts.stopped} · 等待中 ${counts.waiting} · 有待办 ${counts.working} · 空闲 ${counts.idle}`,tip:'参与自动探测的上游 Key 总数，按当前状态拆分'},
     {label:'待办队列',value:totals.queue,note:totals.overdue?`${totals.overdue} 个已过计划时间`:'全部在计划时间内',tip:'调度器下一轮会挑的探测任务数。「已过计划时间」说明有任务被额度、速率或冷却压住'},
     {label:'近 1 小时结果',value:totals.ok,note:`通过 ${totals.ok} · 账号受限 ${totals.account} · 模型不可用 ${totals.model}`,tip:'最近一小时真实发出的探测请求按结果拆分'},
    ].map(item=><Tooltip key={item.label} title={item.tip}><Card size="small" className="pool-stat"><div className="pool-stat-label">{item.label}</div><strong className="pool-stat-value">{overview.isPending?'—':item.value}</strong><span className="pool-stat-note">{item.note}</span></Card></Tooltip>)}
   </div>
   <div className="pf-toolbar">
    <Segmented value={state} onChange={value=>setState(String(value))} options={[{value:'',label:`全部 ${keys.length}`},{value:'stopped',label:`已停用 ${counts.stopped}`},{value:'waiting',label:`等待中 ${counts.waiting}`},{value:'working',label:`有待办 ${counts.working}`},{value:'idle',label:`空闲 ${counts.idle}`}]}/>
    <Select allowClear showSearch optionFilterProp="label" style={{width:320,maxWidth:'100%'}} placeholder="全部 Key" value={query.tokenId} options={keys.map(key=>({value:key.tokenId,label:`${key.siteName||'未知站点'} / ${key.accountName||'未知账号'} / ${key.tokenName||'Key '+key.tokenId}`}))} onChange={value=>update({tokenId:value})}/>
    <span className="muted">共 {selected.length} 把 Key；倒计时每秒更新，数据每 15 秒自动刷新。</span>
   </div>
   {overview.error&&<Alert type="error" showIcon title={overview.error.message}/>}
   {overview.isPending?<div className="pf-key-grid">{Array.from({length:4},(_,index)=><Card key={index} loading size="small"/>)}</div>:
    selected.length?<div className="pf-key-grid">{selected.map(key=><KeyCard key={key.tokenId} data={key} now={now}/>)}</div>:
    <Empty description={keys.length?'没有符合当前筛选的 Key':'还没有可展示的探测 Key'}>
     {keys.length?<Button onClick={()=>{setState('');update({tokenId:''});}}>清除筛选</Button>:<>
      <p className="muted" style={{maxWidth:460,margin:'0 auto 12px'}}>可能原因：站点/账号/Key 已停用；自动维护或真实探测未开启；后端探测流程尚未返回数据。先到「站点与账号 → 调用 Key 管理」开启自动维护与真实探测。</p>
      <Link to="/sites"><Button>前往站点与账号</Button></Link>
     </>}
    </Empty>}
  </>;
}

function KeyCard({data,now}:{data:ProbeFlowKeySummary;now:number}){
  const navigate=useNavigate();
  const headline=probeStateHeadline(data);const state=headline.state;
  const advice=headline.advice;
  const next=probeNextAction(data.nextActionAt,now,data.overdueCount);
  const failed=data.accountFailedLastHour+data.modelFailedLastHour;
  return <Card size="small" className={`pf-key is-${state}`}>
   <div className="pf-key-head">
    <div className="pf-key-title"><strong>{data.tokenName||'Key #'+data.tokenId}</strong><span className="muted">{data.siteName||'未知站点'} / {data.accountName||'未知账号'}</span></div>
    <Tooltip title="档位：这把 Key 最近一次被调度时所处的优先级"><Tag color={tierColor(data.tier)}>{probeTierLabel(data.tier)}</Tag></Tooltip>
   </div>
   <div className={`pf-key-state is-${state}`}>
    <span className="pf-state-dot"/>
    <div><strong>{headline.title}</strong>{advice&&<p>{advice}</p>}</div>
   </div>
   <div className="pf-key-metrics">
    <div><span>待办</span><b className={data.overdueCount?'is-overdue':''}>{data.queueLen}</b>{data.overdueCount>0&&<em>{data.overdueCount} 个已过计划时间</em>}</div>
    <div><span>下次动作</span><b>{next.text}</b>{next.at&&!next.permanent&&<em>{probeTimestamp(next.at)}</em>}</div>
    <div><span>今日新模型发现</span><b>{data.discoveryUsed} / {data.discoveryLimit}</b><em>到期复审 {data.revalidationToday} 次，不占此额度</em></div>
    <div><span>同站点速率</span><b>{data.rateUsedLastMinute} / {data.ratePerMinute}</b><em>次 / 分钟，到上限就排队</em></div>
   </div>
   <div className="pf-key-foot">
    <span className={failed?'is-failed':''}>近 1 小时：通过 {data.okLastHour} · 账号受限 {data.accountFailedLastHour} · 模型不可用 {data.modelFailedLastHour}</span>
    <Tooltip title={data.lastEventAt?probeTimestamp(data.lastEventAt):'这把 Key 还没有探测事件'}><span>最近事件 {data.lastEventAt?relativeTime(data.lastEventAt,now):'—'}</span></Tooltip>
   </div>
   <div className="pf-key-actions">
    <Button type="link" size="small" onClick={()=>navigate(probeFlowLink({tab:'timeline',tokenId:data.tokenId}))}>看时间线</Button>
    <Button type="link" size="small" onClick={()=>navigate(probeFlowLink({tab:'matrix',siteId:data.siteId}))}>看模型状态</Button>
   </div>
  </Card>;
}

// 模型列表：行 = 模型，展开看这个模型在每把 Key 上的状态。
// 之前按「模型 × 账号」铺成矩阵，模型一多就没人能读；列表一次只展开一个模型，
// 展开后每把 Key 一行，状态、原因、验证时间与各协议探测都能直接看到。
const groupedTone=(cell:ProbeFlowMatrixCell)=>{const key=matrixTone(cell.state,cell.failureClass).key;return key==='ok'?'ok':key==='pending'?'pending':key==='retry'?'retry':key==='manual'?'manual':'blocked';};
const groupedTones:{key:string;label:string}[]=[{key:'',label:'全部'},{key:'ok',label:'可用'},{key:'pending',label:'待验证'},{key:'retry',label:'待重试'},{key:'manual',label:'人工触发中'},{key:'blocked',label:'受阻'}];

function MatrixTab({query,update,active}:{query:ProbeFlowQuery;update:UpdateFilter;active:boolean}){
  const navigate=useNavigate();
  const sites=useQuery({queryKey:['sites'],queryFn:()=>api<Site[]>('/sites'),enabled:active});
  const matrix=useQuery({queryKey:['probe-flow','matrix',query.siteId],queryFn:()=>api<ProbeFlowMatrix>('/probe-flow/matrix'+(query.siteId?'?siteId='+query.siteId:'')),refetchInterval:15000,enabled:active});
  const overview=useQuery({queryKey:['probe-flow','overview'],queryFn:()=>api<ProbeFlowOverview>('/probe-flow/overview'),enabled:active});
  const[keyword,setKeyword]=useState('');const[tone,setTone]=useState('');const[detail,setDetail]=useState<ProbeFlowMatrixCell|null>(null);
  const data=matrix.data;
  const keyInfo=useMemo(()=>new Map((overview.data?.keys||[]).map(key=>[key.tokenId,key])),[overview.data]);
  const cellsByModel=useMemo(()=>{const map=new Map<string,ProbeFlowMatrixCell[]>();for(const cell of data?.cells||[]){const list=map.get(cell.model);if(list)list.push(cell);else map.set(cell.model,[cell]);}return map;},[data]);
  const keyCount=(data?.accounts||[]).reduce((sum,account)=>sum+account.tokenIds.length,0);
  const toneCounts=useMemo(()=>{const counts:Record<string,number>={};for(const cell of data?.cells||[]){const key=groupedTone(cell);counts[key]=(counts[key]||0)+1;}return counts;},[data]);
  const rows=useMemo(()=>{
    const models=(data?.models||[]).filter(model=>!keyword||model.toLowerCase().includes(keyword.toLowerCase()));
    const matched=tone?models.filter(model=>(cellsByModel.get(model)||[]).some(cell=>groupedTone(cell)===tone)):models;
    return matched.map(model=>({model}));
  },[data,cellsByModel,keyword,tone]);
  const columns:TableColumnsType<{model:string}>=[
    {title:'模型',dataIndex:'model',width:320,render:(value:string,row)=>{
      const cells=cellsByModel.get(row.model)||[];const ok=cells.filter(cell=>groupedTone(cell)==='ok').length;
      return <div className="probe-model-name"><strong title={value}>{value}</strong><span className="probe-model-count" title="可用 Key / 持有该模型的 Key"><b>{ok}</b> / {cells.length} 把 Key 可用</span></div>;
    }},
    {title:'各 Key 状态',key:'tones',render:(_,row)=>{
      const cells=cellsByModel.get(row.model)||[];
      const counts=new Map<string,number>();for(const cell of cells){const key=matrixTone(cell.state,cell.failureClass).key;counts.set(key,(counts.get(key)||0)+1);}
      const pills=matrixToneList.filter(item=>counts.get(item.key)).map(item=><span key={item.key} className={'probe-matrix-cell '+item.className}><i className="probe-matrix-dot" style={{background:item.text}}/>{item.label} {counts.get(item.key)}</span>);
      return pills.length?<Space wrap size={6}>{pills}</Space>:<span className="muted">没有任何 Key 持有这个模型</span>;
    }},
    {title:'最近验证',key:'verified',width:170,render:(_,row)=>{
      const latest=(cellsByModel.get(row.model)||[]).map(cell=>cell.verifiedAt).filter(Boolean).sort().pop();
      return probeTimestamp(latest);
    }},
    {title:'操作',key:'ops',width:100,render:(_,row)=><Button type="link" size="small" onClick={()=>navigate(probeFlowLink({tab:'timeline',model:row.model,siteId:query.siteId}))}>时间线</Button>},
  ];
  return <>
   <div className="probe-matrix-toolbar">
    <Space wrap>
     <Select allowClear showSearch optionFilterProp="label" style={{width:220}} placeholder="全部站点" value={query.siteId} options={sites.data?.map(site=>({value:site.id,label:site.name}))} onChange={value=>update({siteId:value})}/>
     <Input.Search placeholder="搜索模型名称" allowClear style={{width:220}} value={keyword} onChange={event=>setKeyword(event.target.value)}/>
     <span className="muted">{rows.length} 个模型 · {keyCount} 把 Key；展开一行看这个模型在每把 Key 上的情况。</span>
    </Space>
    <Segmented value={tone} onChange={value=>setTone(String(value))} options={groupedTones.map(item=>({value:item.key,label:item.key?`${item.label} ${toneCounts[item.key]||0}`:`${item.label} ${data?.models.length||0}`}))}/>
   </div>
   <div className="probe-matrix pf-legend"><span className="muted">状态含义</span>{matrixToneList.map(tone=><span key={tone.key} className={'probe-matrix-cell '+tone.className} title={tone.hint}><i className="probe-matrix-dot" style={{background:tone.text}}/>{tone.label}</span>)}</div>
   {matrix.error&&<Alert type="error" showIcon title={matrix.error.message}/>}
   {matrix.isPending?<Card loading/>:data?.models.length?
    <Card size="small" className="probe-matrix" styles={{body:{padding:0}}}><Table<{model:string}> size="small" rowKey="model" pagination={{pageSize:50,showSizeChanger:false,showTotal:total=>`共 ${total} 个模型`}} dataSource={rows} columns={columns}
     expandable={{expandedRowRender:row=><ModelKeyCards model={row.model} cells={cellsByModel.get(row.model)||[]} keyInfo={keyInfo} siteId={query.siteId} onDetail={setDetail}/>}}
     locale={{emptyText:<Empty description="没有匹配的模型"><Button onClick={()=>{setKeyword('');setTone('')}}>清除筛选</Button></Empty>}}/></Card>:
    <Empty description={query.siteId?'该站点下还没有模型':'还没有模型'}>
     <p className="muted" style={{maxWidth:460,margin:'0 auto 12px'}}>可能原因：站点尚未开启自动维护与真实探测；上游目录还没有返回模型；或该站点下没有启用的账号/Key。先在「站点与账号」完成连接与探测配置。</p>
     <Link to="/sites"><Button>前往站点与账号</Button></Link>
    </Empty>}
   <MatrixCellDrawer cell={detail} keyInfo={detail?keyInfo.get(detail.tokenId):undefined} onClose={()=>setDetail(null)}/>
  </>;
}

// 展开行：这个模型的每把 Key 一张卡片。状态、失败分类、原因与验证时间都在卡面，
// 协议级探测在抽屉里，卡片宽度不够时自动换行，不挤成一张横向长表。
function ModelKeyCards({model,cells,keyInfo,siteId,onDetail}:{model:string;cells:ProbeFlowMatrixCell[];keyInfo:Map<number,ProbeFlowKeySummary>;siteId?:number;onDetail:(cell:ProbeFlowMatrixCell)=>void}){
  const navigate=useNavigate();
  if(!cells.length)return <Empty description="没有任何 Key 持有这个模型" image={Empty.PRESENTED_IMAGE_SIMPLE}/>;
  const sorted=[...cells].sort((left,right)=>matrixRank(right)-matrixRank(left));
  return <div className="probe-key-cards">{sorted.map(cell=>{
    const info=keyInfo.get(cell.tokenId);const tone=matrixTone(cell.state,cell.failureClass);
    const reason=cell.errorText||(cell.lastError?probeErrorLabel(cell.lastError,reasonText):'');
    return <Card key={`${cell.model}:${cell.tokenId}`} size="small" className="probe-key-card"
      title={<span className="probe-key-card-title"><strong>{info?.tokenName||`Key #${cell.tokenId}`}</strong><span className="muted">{info?.siteName||'未知站点'} / {info?.accountName||'未知账号'}</span></span>}
      extra={<span className={'probe-matrix-cell '+tone.className}><i className="probe-matrix-dot" style={{background:tone.text}}/>{tone.label}</span>}>
      <div className="probe-key-card-body">
        <div><span className="muted">失败分类</span><span>{probeFailureLabel(cell.failureClass)}</span></div>
        <div><span className="muted">原因</span><span>{reason||<span className="muted">—</span>}</span></div>
        <div><span className="muted">最近验证</span><span>{probeTimestamp(cell.verifiedAt)}</span></div>
        <div><span className="muted">计划复审</span><span>{probeTimestamp(cell.dueAt)}</span></div>
      </div>
      <Space size={4}>
        <Button type="link" size="small" onClick={()=>onDetail(cell)}>各协议探测</Button>
        <Button type="link" size="small" onClick={()=>navigate(probeFlowLink({tab:'timeline',tokenId:cell.tokenId,model,siteId}))}>时间线</Button>
      </Space>
    </Card>;
  })}</div>;
}

// 聚合到一行时需要「最需要关注的那把 Key」排在前面：人工触发 > 明确受阻 > 失败分类 > 待重试 > 待验证 > 通过。
const matrixRank=(cell:ProbeFlowMatrixCell)=>{
  const rank:Record<string,number>={manual:7,blocked:6,model:5,account:4,transport:3,retry:2,pending:2,ok:1};
  return rank[matrixTone(cell.state,cell.failureClass).key]||0;
};

// 格子详情：矩阵只给「能不能用」，这里给出这把 Key 上该模型每个协议的探测结果。
function MatrixCellDrawer({cell,keyInfo,onClose}:{cell:ProbeFlowMatrixCell|null;keyInfo?:ProbeFlowKeySummary;onClose:()=>void}){
  const navigate=useNavigate();
  const pool=useQuery({queryKey:['model-pool',cell?.tokenId],queryFn:()=>api<ModelPoolStatus>(`/tokens/${cell!.tokenId}/model-pool`),enabled:!!cell});
  const probes=(pool.data?.probes||[]).filter(probe=>probe.model===cell?.model);
  const tone=cell?matrixTone(cell.state,cell.failureClass):null;
  const keyLabel=keyInfo?.tokenName||(cell?`Key #${cell.tokenId}`:'');
  return <Drawer title={cell?`${cell.model} · ${keyLabel}`:'模型详情'} size="min(920px, 100vw)" open={!!cell} onClose={onClose} destroyOnHidden>
   {cell&&tone&&<Space orientation="vertical" size={18} style={{width:'100%'}}>
    <Descriptions size="small" column={{xs:1,sm:2}} items={[
     {key:'key',label:'站点 / 账号 / Key',children:`${keyInfo?.siteName||'未知站点'} / ${keyInfo?.accountName||'未知账号'} / ${keyLabel}`,span:2},
     {key:'state',label:'当前状态',children:<span className={'probe-matrix-cell '+tone.className}><i className="probe-matrix-dot" style={{background:tone.text}}/>{tone.label}</span>},
     {key:'failure',label:'失败分类',children:probeFailureLabel(cell.failureClass)},
     {key:'reason',label:'原因',children:cell.errorText||(cell.lastError?probeErrorLabel(cell.lastError,reasonText):'—'),span:2},
     {key:'verified',label:'最近验证',children:probeTimestamp(cell.verifiedAt)},
     {key:'due',label:'计划复审',children:probeTimestamp(cell.dueAt)},
    ]}/>
    <section>
     <h4 className="obs-section-title">各协议探测（{probes.length}）</h4>
     {pool.error?<Alert type="error" showIcon title="读取探测记录失败" description={pool.error.message} action={<Button size="small" onClick={()=>pool.refetch()}>重试</Button>}/>:
      pool.isPending?<Skeleton active paragraph={{rows:4}}/>:
      probes.length?<Table<ModelPoolProbe> size="small" rowKey={probe=>probe.model+':'+probe.protocol} pagination={false} dataSource={probes} scroll={{x:720}} columns={[
       {title:'协议',dataIndex:'protocol',width:150,render:(value:string)=>protocolLabel(value)},
       {title:'通道状态',dataIndex:'routeState',width:170,render:(value:string)=>{const state=poolState(value);return <Tag color={state.color} title={state.detail}>{state.label}</Tag>;}},
       {title:'最近探测',key:'probe',width:150,render:(_,probe)=><>{probeStatusLabel(probe.status)}<div className="muted">{probeTimestamp(probe.testedAt)}</div></>},
       {title:'结果 / 用量',key:'result',width:150,render:(_,probe)=><>{probe.httpStatus||'—'} · {probe.durationMs||0} ms<div className="muted">输入 {num(probe.input)} / 输出 {num(probe.output)}</div></>},
       {title:'有效至',dataIndex:'validUntil',width:150,render:(value:string,probe:ModelPoolProbe)=>probe.supportStatus==='supported'?'永久（失败即切换）':probeTimestamp(value)},
       {title:'下次复测',dataIndex:'nextAt',width:150,render:(value:string,probe:ModelPoolProbe)=>probe.supportStatus==='supported'?'不自动复测':probeTimestamp(value)},
       {title:'错误',dataIndex:'errorCode',render:(value:string)=>value?probeErrorLabel(value,reasonText):'—'},
      ]}/>:<Empty description="这把 Key 还没有该模型的探测记录" image={Empty.PRESENTED_IMAGE_SIMPLE}/>}
    </section>
    <Space wrap>
     <Button type="primary" onClick={()=>navigate(probeFlowLink({tab:'timeline',tokenId:cell.tokenId,model:cell.model,siteId:keyInfo?.siteId}))}>查看时间线</Button>
     {keyInfo&&<Button onClick={()=>navigate(`/sites?siteId=${keyInfo.siteId}&segment=keys&modelKey=${cell.tokenId}&keyTab=pool`)}>该 Key 的探测配置</Button>}
    </Space>
   </Space>}
  </Drawer>;
}

function TimelineTab({query,update,active}:{query:ProbeFlowQuery;update:UpdateFilter;active:boolean}){
 const{message}=App.useApp();const navigate=useNavigate();
 const[modelDraft,setModelDraft]=useState(query.model);const[exporting,setExporting]=useState(false);
 useEffect(()=>{setModelDraft(query.model)},[query.model]);
 const timelineQuery=probeFlowTimelineQuery(query);
 const timeline=useQuery({queryKey:['probe-flow','timeline',timelineQuery],queryFn:()=>api<ProbeFlowTimeline>('/probe-flow/timeline?'+timelineQuery),refetchInterval:15000,enabled:active});
 const overview=useQuery({queryKey:['probe-flow','overview'],queryFn:()=>api<ProbeFlowOverview>('/probe-flow/overview'),enabled:active});
 const sites=useQuery({queryKey:['sites'],queryFn:()=>api<Site[]>('/sites'),enabled:active});
 const keys=overview.data?.keys||[];
 const accounts=useMemo(()=>{const map=new Map<number,string>();for(const key of keys)map.set(key.accountId,key.accountName);return[...map.entries()].map(([value,label])=>({value,label}));},[keys]);
 const reset=()=>{const next=new URLSearchParams();next.set('tab','timeline');navigate('/probe-flow?'+next.toString(),{replace:true});};
  // 调度决策每一轮都写一条，远多于真实探测；默认全显示但把「已跳过」压暗，并允许只看一类。
  const[kind,setKind]=useState<ProbeTimelineKind>('all');
  const items=timeline.data?.items||[];
  const counts=probeTimelineCounts(items);
  const rows=kind==='all'?items:items.filter(item=>probeTimelineKindOf(item)===kind);
  const exportCSV=async()=>{
  setExporting(true);
  try{
   const blob=await apiBlob('/probe-flow/export?'+timelineQuery);const url=URL.createObjectURL(blob);const link=document.createElement('a');
   link.href=url;link.download=`探测流程-${new Date().toISOString().slice(0,10)}.csv`;document.body.appendChild(link);link.click();link.remove();URL.revokeObjectURL(url);
   message.success('已导出当前筛选条件下的 CSV');
  }catch(error){message.error((error as Error).message);}finally{setExporting(false);}
 };
 return <>
  <div style={{display:'flex',gap:8,flexWrap:'wrap',alignItems:'center',marginBottom:12}}>
   <Select allowClear showSearch optionFilterProp="label" style={{width:180}} placeholder="全部站点" value={query.siteId} options={sites.data?.map(site=>({value:site.id,label:site.name}))} onChange={value=>update({siteId:value})}/>
   <Select allowClear showSearch optionFilterProp="label" style={{width:180}} placeholder="全部账号" value={query.accountId} options={accounts} onChange={value=>update({accountId:value})}/>
   <Select allowClear showSearch optionFilterProp="label" style={{width:200}} placeholder="全部 Key" value={query.tokenId} options={keys.map(key=>({value:key.tokenId,label:key.tokenName||'Key '+key.tokenId}))} onChange={value=>update({tokenId:value})}/>
   <Input.Search placeholder="精确模型名称" allowClear style={{width:220}} value={modelDraft} onChange={event=>{setModelDraft(event.target.value);if(!event.target.value)update({model:''});}} onSearch={value=>update({model:value.trim()})}/>
   <Select allowClear placeholder="全部状态" style={{width:140}} value={query.status||undefined} options={Object.entries(probeStatusText).map(([value,label])=>({value,label}))} onChange={value=>update({status:value})}/>
   <Select allowClear placeholder="全部失败分类" style={{width:160}} value={query.failureClass||undefined} options={Object.entries(probeFailureClassText).map(([value,label])=>({value,label}))} onChange={value=>update({failureClass:value})}/>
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
    <Segmented value={kind} onChange={value=>setKind(value as ProbeTimelineKind)} options={[{value:'all',label:`全部 ${counts.all}`},{value:'event',label:`探测事件 ${counts.event}`},{value:'decision',label:`调度决策 ${counts.decision}`}]}/>
    <span className="muted">本页 {counts.all} 条：真实探测 {counts.event} 条，调度决策 {counts.decision} 条（其中 {counts.skipped} 条是「已跳过」）。{kind==='all'?'决策是调度器每一轮的判断，通常远多于探测事件。':'当前只显示本页里的这一类记录，翻页后仍按同一筛选取数。'}</span>
   </div>
   <Table<ProbeFlowTimelineItem> size="small" rowKey={item=>item.kind+'-'+item.id} dataSource={rows} rowClassName={item=>item.kind==='decision'&&item.decision==='skipped'?'pf-row-muted':''} loading={timeline.isPending} scroll={{x:1180}} pagination={{pageSize:50,showSizeChanger:false,showTotal:total=>`共 ${total} 条`}} expandable={{rowExpandable:item=>item.kind==='event',expandedRowRender:item=><EventDetail id={item.id}/>}} locale={{emptyText:<Empty description="该筛选条件下暂无记录"><p className="muted" style={{maxWidth:440,margin:'0 auto 12px'}}>可能原因：该时间段没有产生探测或调度决策；筛选条件过窄；历史记录已按保留策略清理。可以清除筛选后重试。</p><Button onClick={reset}>清除筛选</Button></Empty>}} columns={[
    {title:'时间',dataIndex:'at',width:160,render:(value:string)=><time dateTime={value}>{probeTimestamp(value)}</time>},
   {title:'类型',dataIndex:'kind',width:80,render:(value:string)=><Tag color={value==='decision'?'purple':'blue'}>{value==='decision'?'决策':'事件'}</Tag>},
   {title:'Key',dataIndex:'tokenName',width:130,render:(value:string,item)=><span>{value||'Key '+item.tokenId}</span>},
   {title:'模型',dataIndex:'model',width:180,render:(value:string)=>value||'—'},
   {title:'档位',dataIndex:'tier',width:110,render:(value:string)=><Tag color={tierColor(value)}>{probeTierLabel(value)}</Tag>},
   {title:'结果',key:'result',width:150,render:(_,item)=>item.kind==='decision'?<Tag color={item.decision==='skipped'?'gold':'green'}>{probeDecisionLabel(item.decision)}</Tag>:<Tag color={statusColor(item.status)}>{probeStatusLabel(item.status)}</Tag>},
   {title:'失败分类',dataIndex:'failureClass',width:110,render:(value:string)=>probeFailureLabel(value)},
   {title:'原因',key:'reason',width:230,render:(_,item)=>item.kind==='decision'?<span>{probeReasonLabel(item.reason,item.reasonText)}</span>:<span className="muted">{probeErrorLabel(item.errorCode,reasonText)}</span>},
   {title:'HTTP / 耗时',key:'http',width:130,render:(_,item)=>item.kind==='event'?`${item.httpStatus||'—'} · ${item.durationMs||0} ms`:'—'},
   {title:'队列',dataIndex:'queueLen',width:70,render:(value:number,item)=>item.kind==='decision'?value:'—'},
  ]}/>
 </>;
}

function EventDetail({id}:{id:number}){
 const detail=useQuery({queryKey:['probe-flow','event',id],queryFn:()=>api<ProbeFlowEvent>('/probe-flow/events/'+id)});
 if(detail.isPending)return <Card size="small" loading/>;
 if(detail.error)return <Alert type="error" showIcon title={detail.error.message}/>;
 const event=detail.data;if(!event)return null;
 let raw=event.detail||'';try{raw=JSON.stringify(JSON.parse(raw),null,2)}catch{/* 保留后端原文 */}
 return <Space orientation="vertical" size={12} style={{width:'100%'}}>
  <Descriptions size="small" column={3} items={[
   {key:'source',label:'站点 / 账号 / Key',children:`${event.tokenName||'—'} · Key ${event.tokenId}`},
   {key:'model',label:'模型',children:event.model||'—'},
   {key:'protocol',label:'上游 / 客户端协议',children:`${protocolLabel(event.upstreamProtocol)} / ${protocolLabel(event.clientProtocol)}`},
   {key:'tier',label:'档位',children:probeTierLabel(event.tier)},
   {key:'status',label:'结果',children:<Tag color={statusColor(event.status)}>{probeStatusLabel(event.status)}</Tag>},
   {key:'failure',label:'失败分类',children:probeFailureLabel(event.failureClass)},
   {key:'http',label:'HTTP / 耗时',children:`${event.httpStatus||'—'} · ${event.durationMs||0} ms`},
   {key:'bytes',label:'请求 / 响应字节',children:`${event.requestBytes??'—'} / ${event.responseBytes??'—'}`},
   {key:'state',label:'状态变化',children:`${probeStateLabel(event.stateBefore)} → ${probeStateLabel(event.stateAfter)}`},
   {key:'started',label:'开始时间',children:probeTimestamp(event.startedAt)},
   {key:'finished',label:'结束时间',children:probeTimestamp(event.finishedAt)},
   {key:'error',label:'上游错误',children:probeErrorLabel(event.errorCode,reasonText)},
  ]}/>
  <div><div className="muted" style={{marginBottom:6}}>原始详情</div><pre style={{margin:0,padding:12,background:'#f8fafb',border:'1px solid #eef1f4',borderRadius:8,fontSize:12,lineHeight:1.7,whiteSpace:'pre-wrap',wordBreak:'break-all',maxHeight:320,overflow:'auto'}}>{raw||'无'}</pre></div>
 </Space>;
}

function StateMachineDrawer({open,onClose}:{open:boolean;onClose:()=>void}){
 return <Drawer title="探测流程状态机" size={640} open={open} onClose={onClose} destroyOnHidden>
  <Space orientation="vertical" size={22} style={{width:'100%'}}>
   <section>
    <Typography.Title level={5}>调度优先级（P0 → P4）</Typography.Title>
    <Typography.Paragraph type="secondary">每一轮从最高优先级开始；高优先级为空才继续向下，避免到期复审被新模型发现挤掉。</Typography.Paragraph>
    <Descriptions size="small" column={1} bordered items={[
     {key:'p0',label:'P0 人工触发',children:'重新探测 / 同步后立即探测 → 最优先执行，不受发现配额限制'},
     {key:'p1',label:'P1 冷却复测',children:'账号或 Key 冷却到期 → 立即复测，成功后才恢复参与路由'},
     {key:'p2',label:'P2 到期复审',children:'已有证据临近有效期 2/3 → 到期或逾期复审，不受发现配额限制'},
     {key:'p3',label:'P3 新模型发现',children:'上游目录出现本地未验证的模型 → 受每日发现额度限制'},
     {key:'p4',label:'P4 首屏预热',children:'新建站点 / 账号 / Key 后模型数从 0 跃升 → 受站点速率限制，不受发现配额限制'},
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
      '未到复审时间 → 已有有效证据，等到期后自动进入 P2',
      '暂无待办 → 当前队列为空',
      '今日新模型探测额度已用尽 → 复审与人工触发仍会执行',
      '同站点速率上限，已排队 → 不会丢弃，下一分钟继续',
      '站点冷却中 → 上游临时故障的站点级退避',
      '该账号退避中 → 账号受限只影响它自己',
      '首检队列有未完成项 → 只挡新模型发现与首屏预热，不挡复审',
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
      {key:'tier',label:'档位',children:'这一轮探测被挑中的原因：人工触发 / 冷却复测 / 到期复审 / 新模型发现 / 首屏预热'},
      {key:'queue',label:'待办',children:'调度器下一轮会挑的探测任务数'},
      {key:'overdue',label:'已过计划时间',children:'任务在队列里，但已经过了计划执行时间；通常是被额度、速率或冷却压住'},
      {key:'discovery',label:'今日新模型发现额度',children:'每天（UTC）允许为「上游新出现的模型」发起的探测次数；到期复审与人工触发不占它'},
      {key:'rate',label:'同站点速率',children:'同一个站点每分钟最多发起的探测次数；到上限就排队，不丢弃'},
      {key:'first',label:'首检',children:'新 Key 第一次把模型逐个验证一遍；首检没跑完时只挡新模型发现与首屏预热'},
      {key:'channel',label:'渠道',children:'观测里的说法，指「上游 Key × 协议」这一条链路'},
      {key:'budget',label:'预算',children:'观测里的探测预算：每日发现额度 + 每分钟站点速率'},
     ]}/>
    </section>
    <section>
     <Typography.Title level={5}>颜色</Typography.Title>
     <Space wrap size={12}>{matrixToneList.map(tone=><span key={tone.key} title={tone.hint} style={{display:'inline-flex',alignItems:'center',gap:6}}><i style={{width:10,height:10,borderRadius:2,background:tone.background,border:'1px solid '+tone.border,display:'inline-block'}}/>{tone.label}</span>)}</Space>
    </section>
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
