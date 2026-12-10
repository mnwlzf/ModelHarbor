import {useState,type KeyboardEvent} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,App,Button,ConfigProvider,Descriptions,Drawer,Empty,Input,Modal,Pagination,Popconfirm,Select,Switch,Tabs,Tag,Tooltip} from 'antd';
import {ApiOutlined,AppstoreOutlined,ArrowRightOutlined,BranchesOutlined,DeleteOutlined,KeyOutlined,ReloadOutlined,ThunderboltOutlined,WarningOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,strategies,type PoolOverview,type Route} from '../../api';
import {probeFlowLink} from '../../probeFlowText';
import {refreshEvery,updatedLabel} from '../../refresh';
import ManagedRouteChannels from './ManagedRouteChannels';
import ModelPoolMatrix,{matrixLegend} from './ModelPoolMatrix';
import RouteGateway from './RouteGateway';
import RouteHealth from './RouteHealth';
import RouteRuntimePreview from './RouteRuntimePreview';
import DownstreamKeys from './DownstreamKeys';

type Reach='ready'|'unreachable';

// The page's accent is its own: the rest of the console is teal, but here every
// interactive affordance uses the same indigo as the status palette in pool.css,
// so the page reads as one system instead of a teal shell around mixed colours.
const poolTheme={token:{colorPrimary:'#3b5bdb',colorInfo:'#3b5bdb',borderRadius:9}};

export default function Routing(){
  const[params,setParams]=useSearchParams();
  // 页签放 URL：/routing?tab=keys 是「分发 Key」的固定入口（旧 /keys 重定向到这里），
  // 其余任何值一律视为「模型与路由」——非法值不能让页面变成空白。
  const tab=params.get('tab')==='keys'?'keys':'models';
  // 只改 tab，其它查询参数原样保留；replace 是为了不在后退键里堆一串页签切换。
  const pickTab=(key:string)=>setParams(next=>{const query=new URLSearchParams(next);if(key==='keys')query.set('tab','keys');else query.delete('tab');return query},{replace:true});
  return <ConfigProvider theme={poolTheme}>
  <div className="page-heading pool-heading"><div><div className="eyebrow">MODEL ROUTING</div><h1>模型池与路由</h1><p>路由只由上游模型发现与探测自动生成；此处维护候选优先级、启停、健康与分发调度。</p></div><Button icon={<KeyOutlined/>} onClick={()=>pickTab('keys')}>分发 Key</Button></div>
  {/* 分发 Key 并进本页做页签，不再是一次跳转：模型与路由、分发 Key 是同一个模型池的两面。 */}
  <Tabs className="routing-tabs" activeKey={tab} onChange={pickTab} items={[
    {key:'models',label:'模型与路由',children:<AutomaticPools/>},
    {key:'keys',label:'分发 Key',children:<DownstreamKeys embedded/>},
  ]}/>
  </ConfigProvider>;
}

function AutomaticPools(){
  const client=useQueryClient();const{message}=App.useApp();
  // The main tab lists only models at least one key can reach; everything else
  // lives in the unreachable tab, so the main list never contains a model the
  // gateway cannot serve.
  const[reach,setReach]=useState<Reach>('ready');
  const[page,setPage]=useState(1);const[pageSize,setPageSize]=useState(50);const[siteId,setSiteId]=useState<number>();
  const[search,setSearch]=useState('');const[query,setQuery]=useState('');const[routeID,setRouteID]=useState<number>();const[routeDirty,setRouteDirty]=useState(false);const[healthRevision,setHealthRevision]=useState(0);const[routeTab,setRouteTab]=useState('preview');
  const params=new URLSearchParams({page:String(page),pageSize:String(pageSize),search,reach});if(siteId)params.set('siteId',String(siteId));
  const overview=useQuery({queryKey:['model-pools',reach,page,pageSize,search,siteId],queryFn:()=>api<PoolOverview>('/model-pools?'+params.toString()),refetchInterval:refreshEvery.routing});
  const routes=useQuery({queryKey:['routes'],queryFn:()=>api<Route[]>('/routes'),enabled:!!routeID,refetchInterval:routeID&&!routeDirty?refreshEvery.routing:false});
  const data=overview.data;const sources=data?.sources||[];const route=routes.data?.find(r=>r.id===routeID&&r.managed);
  const sites=[...new Map(sources.map(s=>[s.siteId,s.siteName||`站点 #${s.siteId}`])).entries()].map(([value,label])=>({value,label}));
  const sync=()=>{client.invalidateQueries({queryKey:['model-pools']});client.invalidateQueries({queryKey:['routes']});client.invalidateQueries({queryKey:['route-gateway']});};
  const state=useMutation({mutationFn:({route,enabled}:{route:Route;enabled:boolean})=>api(`/routes/${route.id}`,{method:'PATCH',body:JSON.stringify({version:route.version,enabled})}),onSuccess:()=>{sync();message.success('模型入口状态已更新')},onError:e=>{sync();message.error(e.message)}});
  const remove=useMutation({mutationFn:(route:Route)=>api(`/routes/${route.id}`,{method:'DELETE',body:JSON.stringify({version:route.version})}),onSuccess:()=>{setRouteDirty(false);setRouteID(undefined);sync();client.invalidateQueries({queryKey:['downstream-keys']});message.success('路由已删除，不会由自动发现重新创建；历史记录保留')},onError:e=>{sync();message.error(e.message)}});
  const changeTab=(next:string)=>{if(routeDirty)Modal.confirm({title:'放弃未保存的调度设置？',onOk:()=>{setRouteDirty(false);setRouteTab(next)}});else setRouteTab(next)};
  const closeRoute=()=>{if(routeDirty)Modal.confirm({title:'放弃未保存的调度设置？',onOk:()=>{setRouteDirty(false);setRouteID(undefined)}});else setRouteID(undefined)};
  const resetFilters=(next:Partial<{reach:Reach;search:string;siteId:number|undefined;pageSize:number}>)=>{setPage(1);if(next.reach)setReach(next.reach);if(next.search!==undefined)setSearch(next.search);if('siteId' in next)setSiteId(next.siteId);if(next.pageSize)setPageSize(next.pageSize)};
  const empty=reach==='ready'
    ?<Empty description={search||siteId?'没有匹配的模型':'目前没有可达的模型'}>{search||siteId?<Button onClick={()=>resetFilters({search:'',siteId:undefined})}>清除筛选</Button>:<Button onClick={()=>setReach('unreachable')}>查看不可达模型</Button>}</Empty>
    :<Empty description={search||siteId?'没有匹配的模型':'没有不可达模型：每个模型都至少有一把 Key 可用'}/>;
  return <div className="pool-workspace">
   <div className="pool-overview-strip"><div className="pool-overview-main"><span className="pool-overview-icon"><BranchesOutlined/></span><div><span className="pool-chip is-accent">自动生成</span><span>目录与探测在“站点与账号 → 调用 Key 管理”配置；本页只聚合查看与调度。</span></div></div><Link to="/upstream"><Button size="small" icon={<ApiOutlined/>}>打开上游 Key 管理</Button></Link></div>
   {overview.error&&<Alert type="error" showIcon title={overview.error.message}/>}
   <div className="pool-compact-stats">{[
    {label:'来源 Key',value:data?sources.length:'—',note:`${sources.filter(v=>v.active&&v.hasKey).length} 个启用`,icon:<KeyOutlined/>,tone:'neutral'},
    {label:'自动维护',value:data?sources.filter(v=>v.enabled).length:'—',note:`${sources.filter(v=>v.enabled&&v.autoProbe).length} 个开启探测`,icon:<ThunderboltOutlined/>,tone:'neutral'},
    {label:'可达模型',value:data?data.reachable:'—',note:'至少一把 Key 可以到达',icon:<AppstoreOutlined/>,tone:'ready',reach:'ready' as Reach},
    {label:'不可达模型',value:data?data.unreachable:'—',note:'没有任何一把 Key 可以到达',icon:<WarningOutlined/>,tone:data&&data.unreachable?'blocked':'neutral',reach:'unreachable' as Reach},
   ].map(s=>{
    // The two model counters are the tabs: clicking one shows exactly those models.
    const open=s.reach&&s.reach!==reach?()=>resetFilters({reach:s.reach}):undefined;
    return <div key={s.label} className={`pool-stat tone-${s.tone}${open?' is-link':''}`} {...(open?{role:'button',tabIndex:0,onClick:open,onKeyDown:(e:KeyboardEvent<HTMLDivElement>)=>{if(e.key==='Enter'||e.key===' '){e.preventDefault();open();}}}:{})}><div className="pool-stat-label">{s.label}<span>{s.icon}</span></div><strong className="pool-stat-value">{s.value}</strong><span className="pool-stat-note">{s.note}</span></div>;
   })}</div>
   <section className="pool-panel">
    <Tabs className="pool-tabs" activeKey={reach} onChange={key=>resetFilters({reach:key as Reach})} items={[
     {key:'ready',label:<span className="pool-tab-label">可达模型<span className="pool-tab-count">{data?.reachable??'—'}</span></span>},
     {key:'unreachable',label:<span className="pool-tab-label">不可达模型<span className="pool-tab-count">{data?.unreachable??'—'}</span></span>},
    ]}/>
    <div className="pool-toolbar">
     <Input.Search placeholder="搜索模型名称" value={query} onChange={e=>setQuery(e.target.value)} onSearch={v=>resetFilters({search:v.trim()})} allowClear style={{width:280,maxWidth:'100%'}}/>
     <Select className="pool-site-select" placeholder="全部站点" allowClear value={siteId} options={sites} onChange={v=>resetFilters({siteId:v})}/>
     <Select className="pool-size-select" value={pageSize} options={[{value:20,label:'每页 20'},{value:50,label:'每页 50'}]} onChange={v=>resetFilters({pageSize:v})}/>
     <span className="pool-tone-legend">{matrixLegend.map(tone=><Tooltip key={tone.tone} title={tone.hint}><span className={`pool-chip tone-${tone.tone}`}>{tone.label}</span></Tooltip>)}</span>
     <span className="pool-live"><i/>{updatedLabel(overview.dataUpdatedAt, refreshEvery.routing)}</span>
     <Tooltip title="只刷新本地聚合状态，不请求任何上游"><Button size="small" icon={<ReloadOutlined/>} loading={overview.isFetching} onClick={()=>overview.refetch()}>刷新</Button></Tooltip>
    </div>
    {data&&data.models.length===0&&!overview.isPending?empty:<ModelPoolMatrix models={data?.models||[]} sources={sources} siteId={siteId} loading={overview.isPending} showReasons={reach==='unreachable'} onSchedule={model=>{setRouteDirty(false);setRouteTab('preview');setRouteID(model.routeId)}}/>}
    <Pagination className="pool-pagination" current={page} pageSize={pageSize} total={data?.total||0} showSizeChanger={false} onChange={setPage} showTotal={total=>`共 ${total} 个模型`}/>
   </section>
   <div className="pool-footer-note">通道有效不代表每个分发 Key 都能调用；来源、倍率、预算、协议和实时健康仍参与筛选。<Link to="/routing?tab=keys">管理分发 Key <ArrowRightOutlined/></Link></div>
   {/* 反向入口：/probe-flow?tab=timeline&model={name} */}
   <Drawer title={route?`${route.name} · 调度与分发`:'模型调度'} width={1180} open={!!routeID} onClose={closeRoute} destroyOnHidden>{routes.error&&<Alert type="error" title={routes.error.message}/>} {route?<>{route.channels.length===0&&<Alert type="warning" showIcon title="当前没有自动候选" description="来源恢复并探测通过后会自动汇入；也可以先查看这个模型的探测记录，确认卡在哪一步。" action={<Link to={probeFlowLink({tab:'timeline',model:route.name})}><Button size="small">查看探测</Button></Link>}/>}<div className="route-drawer-head"><Descriptions size="small" column={3} items={[{key:'model',label:'模型',children:route.name},{key:'sources',label:'当前通道',children:route.channels.length},{key:'strategy',label:'调度策略',children:strategies.find(v=>v.value===route.strategy)?.label||route.strategy}]}/><div className="route-drawer-controls"><span>入口状态</span><Switch checked={route.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={state.isPending} disabled={routeDirty||remove.isPending} onChange={enabled=>state.mutate({route,enabled})}/><Tag>v{route.version}</Tag><span className="route-drawer-spacer"/><Popconfirm title={'删除路由 '+route.name+'？'} description="删除后停止接受新请求，保留历史与名称墓碑，自动发现不会重新创建此路由。" okText="删除路由" cancelText="取消" okButtonProps={{danger:true}} onConfirm={()=>remove.mutateAsync(route)}><Button danger icon={<DeleteOutlined/>} disabled={routeDirty||state.isPending} loading={remove.isPending}>删除路由</Button></Popconfirm></div></div><Tabs className="route-drawer-tabs" activeKey={routeTab} onChange={changeTab} destroyOnHidden items={[
    {key:'preview',label:'分发预演',children:<RouteRuntimePreview route={route} healthRevision={healthRevision}/>},
    {key:'health',label:'通道健康',children:<RouteHealth route={route} onReset={()=>setHealthRevision(v=>v+1)}/>},
    {key:'settings',label:'策略与价格',children:<RouteGateway route={route} showPreview={false} onDirtyChange={setRouteDirty}/>},
     {key:'channels',label:'自动候选',children:<ManagedRouteChannels route={route} onDirtyChange={setRouteDirty}/>},
   ]}/></>:routes.isPending?<div className="pool-drawer-loading">加载中…</div>:<Empty description="入口已变化，请刷新模型列表"/>}</Drawer>
  </div>;
}
