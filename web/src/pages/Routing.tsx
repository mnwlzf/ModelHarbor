import {useState} from 'react';
import {Link} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Drawer,Empty,Input,Modal,Pagination,Popconfirm,Space,Switch,Tabs,Tag,Tooltip} from 'antd';
import {ApiOutlined,ApartmentOutlined,AppstoreOutlined,ArrowRightOutlined,BranchesOutlined,DeleteOutlined,KeyOutlined,ReloadOutlined,ThunderboltOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,strategies,type PoolOverview,type PoolSourceSummary,type Route} from '../api';
import {probeFlowLink} from '../probeFlowText';
import {poolTones} from '../pool-status';
import ManagedRouteChannels from './ManagedRouteChannels';
import ModelPoolCard from './ModelPoolCard';
import RouteGateway from './RouteGateway';
import RouteHealth from './RouteHealth';
import RouteRuntimePreview from './RouteRuntimePreview';

export default function Routing(){
 return <>
  <div className="page-heading"><div><div className="eyebrow">MODEL ROUTING</div><h1>模型池与路由</h1><p>路由只由上游模型发现与探测自动生成；此处维护候选优先级、启停、健康与分发调度。</p></div><Link to="/keys"><Button icon={<KeyOutlined/>}>分发 Key</Button></Link></div>
  <AutomaticPools/>
 </>;
}

function AutomaticPools(){
 const client=useQueryClient();const{message}=App.useApp();
 const[page,setPage]=useState(1);const[search,setSearch]=useState('');const[query,setQuery]=useState('');const[routeID,setRouteID]=useState<number>();const[routeDirty,setRouteDirty]=useState(false);const[healthRevision,setHealthRevision]=useState(0);const[routeTab,setRouteTab]=useState('preview');const[expanded,setExpanded]=useState<string>();
 const overview=useQuery({queryKey:['model-pools',page,search],queryFn:()=>api<PoolOverview>(`/model-pools?page=${page}&pageSize=20&search=${encodeURIComponent(search)}`),refetchInterval:15000});
 const routes=useQuery({queryKey:['routes'],queryFn:()=>api<Route[]>('/routes'),enabled:!!routeID,refetchInterval:routeID&&!routeDirty?15000:false});
 const data=overview.data;const sources=data?.sources||[];const byToken=new Map<number,PoolSourceSummary>(sources.map(s=>[s.tokenId,s]));const route=routes.data?.find(r=>r.id===routeID&&r.managed);
 const sync=()=>{client.invalidateQueries({queryKey:['model-pools']});client.invalidateQueries({queryKey:['routes']});client.invalidateQueries({queryKey:['route-gateway']});};
 const state=useMutation({mutationFn:({route,enabled}:{route:Route;enabled:boolean})=>api(`/routes/${route.id}`,{method:'PATCH',body:JSON.stringify({version:route.version,enabled})}),onSuccess:()=>{sync();message.success('模型入口状态已更新')},onError:e=>{sync();message.error(e.message)}});
 const remove=useMutation({mutationFn:(route:Route)=>api(`/routes/${route.id}`,{method:'DELETE',body:JSON.stringify({version:route.version})}),onSuccess:()=>{setRouteDirty(false);setRouteID(undefined);sync();client.invalidateQueries({queryKey:['downstream-keys']});message.success('路由已删除，不会由自动发现重新创建；历史记录保留')},onError:e=>{sync();message.error(e.message)}});
 const changeTab=(next:string)=>{if(routeDirty)Modal.confirm({title:'放弃未保存的调度设置？',onOk:()=>{setRouteDirty(false);setRouteTab(next)}});else setRouteTab(next)};
 const closeRoute=()=>{if(routeDirty)Modal.confirm({title:'放弃未保存的调度设置？',onOk:()=>{setRouteDirty(false);setRouteID(undefined)}});else setRouteID(undefined)};
 return <div className="pool-workspace">
  <div className="pool-overview-strip"><div className="pool-overview-main"><span className="pool-overview-icon"><BranchesOutlined/></span><div><Tag color="green">自动生成</Tag><span>目录与探测在“站点与账号 → 调用 Key 管理”配置；本页只聚合查看与调度。</span></div></div><Link to="/sites"><Button size="small" icon={<ApiOutlined/>}>打开上游 Key 管理</Button></Link></div>
  {overview.error&&<Alert type="error" showIcon title={overview.error.message}/>}
  <div className="pool-compact-stats">{[
   {label:'来源 Key',value:data?sources.length:'—',note:`${sources.filter(v=>v.active&&v.hasKey).length} 个启用`,icon:<KeyOutlined/>},
   {label:'自动维护',value:data?sources.filter(v=>v.enabled).length:'—',note:`${sources.filter(v=>v.enabled&&v.autoProbe).length} 个开启探测`,icon:<ThunderboltOutlined/>},
   {label:search?'搜索结果':'已发现模型',value:data?data.total:'—',note:'包含待探测与已排除',icon:<AppstoreOutlined/>},
   {label:'自动入口',value:data?data.managedModels:'—',note:'按模型名聚合',icon:<ApartmentOutlined/>},
  ].map(s=><Card key={s.label} size="small" className="pool-stat"><div className="pool-stat-label">{s.label}<span>{s.icon}</span></div><strong className="pool-stat-value">{s.value}</strong><span className="pool-stat-note">{s.note}</span></Card>)}</div>
  <Card className="pool-model-card" title={<span className="pool-card-title"><BranchesOutlined/>模型与通道<span className="pool-count">{data?.total??0}</span></span>} extra={<Space size={12}><span className="pool-live"><i/>15 秒自动更新</span><Tooltip title="只刷新本地聚合状态，不请求任何上游"><Button size="small" icon={<ReloadOutlined/>} loading={overview.isFetching} onClick={()=>overview.refetch()}>刷新</Button></Tooltip></Space>}>
   <div className="pool-toolbar"><Input.Search placeholder="搜索模型名称" value={query} onChange={e=>setQuery(e.target.value)} onSearch={v=>{setSearch(v.trim());setPage(1);setExpanded(undefined)}} allowClear style={{width:320,maxWidth:'100%'}}/><span className="pool-toolbar-hint">点击模型卡片，在弹窗中查看来源与协议详情</span><span className="pool-tone-legend">{(['ready','unverified','blocked'] as const).map(tone=><Tooltip key={tone} title={poolTones[tone].hint}><Tag color={poolTones[tone].color}>{poolTones[tone].label}</Tag></Tooltip>)}</span></div>
   {overview.isPending?<div className="model-pool-card-grid">{Array.from({length:6},(_,i)=><Card loading key={i} className="model-pool-loading"/>)}</div>:data?.models.length?<div className="model-pool-card-grid">{data.models.map((model,index)=><ModelPoolCard key={model.name} id={'pool-'+page+'-'+index} model={model} sources={byToken} expanded={expanded===model.name} onToggle={()=>setExpanded(old=>old===model.name?undefined:model.name)} onSchedule={()=>{setRouteDirty(false);setRouteTab('preview');setRouteID(model.routeId)}}/>)}</div>:<Empty description={search?'没有匹配的模型':'尚无上游模型目录'}>{!search&&<Link to="/sites"><Button>前往上游 Key 管理</Button></Link>}</Empty>}
   <Pagination className="model-pool-pagination" current={page} pageSize={20} total={data?.total||0} showSizeChanger={false} onChange={value=>{setPage(value);setExpanded(undefined)}} showTotal={total=>`共 ${total} 个模型`}/>
  </Card>
  <div className="pool-footer-note">通道有效不代表每个分发 Key 都能调用；来源、倍率、预算、协议和实时健康仍参与筛选。<Link to="/keys">管理分发 Key <ArrowRightOutlined/></Link></div>
  {/* 反向入口：/probe-flow?tab=timeline&model={name} */}
  <Drawer title={route?`${route.name} · 调度与分发`:'模型调度'} width={1180} open={!!routeID} onClose={closeRoute} destroyOnHidden>{routes.error&&<Alert type="error" title={routes.error.message}/>} {route?<>{route.channels.length===0&&<Alert type="warning" showIcon title="当前没有自动候选" description="来源恢复并探测通过后会自动汇入；也可以先查看这个模型的探测记录，确认卡在哪一步。" action={<Link to={probeFlowLink({tab:'timeline',model:route.name})}><Button size="small">查看探测</Button></Link>}/>}<div className="route-drawer-head"><Descriptions size="small" column={3} items={[{key:'model',label:'模型',children:route.name},{key:'sources',label:'当前通道',children:route.channels.length},{key:'strategy',label:'调度策略',children:strategies.find(v=>v.value===route.strategy)?.label||route.strategy}]}/><div className="route-drawer-controls"><span>入口状态</span><Switch checked={route.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={state.isPending} disabled={routeDirty||remove.isPending} onChange={enabled=>state.mutate({route,enabled})}/><Tag>v{route.version}</Tag><span className="route-drawer-spacer"/><Popconfirm title={'删除路由 '+route.name+'？'} description="删除后停止接受新请求，保留历史与名称墓碑，自动发现不会重新创建此路由。" okText="删除路由" cancelText="取消" okButtonProps={{danger:true}} onConfirm={()=>remove.mutateAsync(route)}><Button danger icon={<DeleteOutlined/>} disabled={routeDirty||state.isPending} loading={remove.isPending}>删除路由</Button></Popconfirm></div></div><Tabs className="route-drawer-tabs" activeKey={routeTab} onChange={changeTab} destroyOnHidden items={[
   {key:'preview',label:'分发预演',children:<RouteRuntimePreview route={route} healthRevision={healthRevision}/>},
   {key:'health',label:'通道健康',children:<RouteHealth route={route} onReset={()=>setHealthRevision(v=>v+1)}/>},
   {key:'settings',label:'策略与价格',children:<RouteGateway route={route} showPreview={false} onDirtyChange={setRouteDirty}/>},
    {key:'channels',label:'自动候选',children:<ManagedRouteChannels route={route} onDirtyChange={setRouteDirty}/>},
  ]}/></>:routes.isPending?<Card loading/>:<Empty description="入口已变化，请刷新模型列表"/>}</Drawer>
 </div>;
}
