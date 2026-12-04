import {useState} from 'react';
import {Link} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Drawer,Empty,Input,Modal,Pagination,Space,Switch,Tabs,Tag,Tooltip} from 'antd';
import {ApiOutlined,ArrowRightOutlined,BranchesOutlined,KeyOutlined,ReloadOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,strategies,type PoolOverview,type PoolSourceSummary,type Route} from '../api';
import ManualRouting from './ManualRouting';
import ModelPoolCard from './ModelPoolCard';
import RouteGateway from './RouteGateway';
import RouteHealth from './RouteHealth';
import RouteRuntimePreview from './RouteRuntimePreview';

export default function Routing(){
 const[tab,setTab]=useState('automatic');
 return <>
  <div className="page-heading"><div><div className="eyebrow">MODEL ROUTING</div><h1>模型池与路由</h1><p>模型池由上游 Key 管理；此处查看聚合结果与分发调度。</p></div><Link to="/keys"><Button icon={<KeyOutlined/>}>分发 Key</Button></Link></div>
  <Tabs activeKey={tab} onChange={setTab} destroyOnHidden items={[{key:'automatic',label:<Space><BranchesOutlined/>自动模型池</Space>,children:<AutomaticPools/>},{key:'manual',label:<span className="pool-optional-tab">人工路由 <small>可选</small></span>,children:<ManualRouting/>}]}/>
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
 const closeRoute=()=>{if(routeDirty)Modal.confirm({title:'放弃未保存的调度设置？',onOk:()=>{setRouteDirty(false);setRouteID(undefined)}});else setRouteID(undefined)};
 return <div className="pool-workspace">
  <div className="pool-overview-strip"><div><Tag color="green">自动生成</Tag><span>目录与探测在“站点与账号 → 调用 Key 管理”配置；本页只聚合查看与调度。</span></div><Link to="/sites"><Button size="small" icon={<ApiOutlined/>}>打开上游 Key 管理</Button></Link></div>
  {overview.error&&<Alert type="error" showIcon title={overview.error.message}/>}
  <div className="pool-compact-stats">{[
   ['来源 Key',data?sources.length:'—',`${sources.filter(v=>v.active&&v.hasKey).length} 个启用`],
   ['自动维护',data?sources.filter(v=>v.enabled).length:'—',`${sources.filter(v=>v.enabled&&v.autoProbe).length} 个开启探测`],
   [search?'搜索结果':'已发现模型',data?data.total:'—','包含待探测与已排除'],
   ['自动入口',data?data.managedModels:'—','按模型名聚合'],
  ].map(([label,value,note])=><Card key={String(label)} size="small"><div>{label}</div><strong>{value}</strong><span>{note}</span></Card>)}</div>
  <Card className="pool-model-card" title={<Space><BranchesOutlined/>模型与通道<Tag>{data?.total??0}</Tag></Space>} extra={<Space><Tooltip title="只刷新本地聚合状态，不请求任何上游"><Button size="small" icon={<ReloadOutlined/>} loading={overview.isFetching} onClick={()=>overview.refetch()}>刷新</Button></Tooltip><Tag>15 秒自动更新</Tag></Space>}>
   <div className="pool-toolbar"><Input.Search placeholder="搜索模型名称" value={query} onChange={e=>setQuery(e.target.value)} onSearch={v=>{setSearch(v.trim());setPage(1);setExpanded(undefined)}} allowClear style={{width:300,maxWidth:'100%'}}/><span className="muted">点击模型卡片，在弹窗中查看来源与协议详情</span></div>
   {overview.isPending?<div className="model-pool-card-grid">{Array.from({length:6},(_,i)=><Card loading key={i} className="model-pool-loading"/>)}</div>:data?.models.length?<div className="model-pool-card-grid">{data.models.map((model,index)=><ModelPoolCard key={model.name} id={'pool-'+page+'-'+index} model={model} sources={byToken} expanded={expanded===model.name} onToggle={()=>setExpanded(old=>old===model.name?undefined:model.name)} onSchedule={()=>{setRouteDirty(false);setRouteTab('preview');setRouteID(model.routeId)}}/>)}</div>:<Empty description={search?'没有匹配的模型':'尚无上游模型目录'}>{!search&&<Link to="/sites"><Button>前往上游 Key 管理</Button></Link>}</Empty>}
   <Pagination className="model-pool-pagination" current={page} pageSize={20} total={data?.total||0} showSizeChanger={false} onChange={value=>{setPage(value);setExpanded(undefined)}} showTotal={total=>`共 ${total} 个模型`}/>
  </Card>
  <div className="pool-footer-note">通道有效不代表每个分发 Key 都能调用；来源、倍率、预算、协议和实时健康仍参与筛选。<Link to="/keys">管理分发 Key <ArrowRightOutlined/></Link></div>
  <Drawer title={route?`${route.name} · 调度与分发`:'模型调度'} width={1180} open={!!routeID} onClose={closeRoute} destroyOnHidden>{routes.error&&<Alert type="error" title={routes.error.message}/>} {route?<><Descriptions size="small" column={3} items={[{key:'model',label:'模型',children:route.name},{key:'sources',label:'当前通道',children:route.channels.length},{key:'strategy',label:'调度策略',children:strategies.find(v=>v.value===route.strategy)?.label||route.strategy}]}/><Space style={{margin:'14px 0'}}><span>入口状态</span><Switch checked={route.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={state.isPending} onChange={enabled=>state.mutate({route,enabled})}/><Tag>v{route.version}</Tag></Space><Tabs activeKey={routeTab} onChange={setRouteTab} items={[
   {key:'preview',label:'分发预演',children:<RouteRuntimePreview route={route} healthRevision={healthRevision}/>},
   {key:'health',label:'通道健康',children:<RouteHealth route={route} onReset={()=>setHealthRevision(v=>v+1)}/>},
   {key:'settings',label:'策略与价格',children:<RouteGateway route={route} showPreview={false} onDirtyChange={setRouteDirty}/>},
  ]}/></>:routes.isPending?<Card loading/>:<Empty description="入口已变化，请刷新模型列表"/>}</Drawer>
 </div>;
}
