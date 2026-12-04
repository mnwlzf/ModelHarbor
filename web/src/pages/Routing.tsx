import { useState } from 'react';
import { App, Alert, Button, Card, Empty, Modal, Drawer, Input, Space, Switch, Tag } from 'antd';
import { ArrowRightOutlined, BranchesOutlined, CheckCircleFilled, CloseCircleFilled, PlusOutlined, PlayCircleOutlined, EditOutlined, DeleteOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, strategies, protocolOptions, type Route, type Decision } from '../api';
import RouteEditor from './RouteEditor';
import RouteRuntimePreview from './RouteRuntimePreview';
import RouteHealth from './RouteHealth';

import RouteGateway from './RouteGateway';

export default function Routing() {
  const routes = useQuery({ queryKey: ['routes'], queryFn: () => api<Route[]>('/routes'), refetchInterval: 15000 });
  const [gatewayOpen, setGatewayOpen] = useState(false);
  const [gatewayRoute,setGatewayRoute]=useState<Route>();
  const [gatewayDirty,setGatewayDirty]=useState(false);
  const [selected, setSelected] = useState<number | null>(null);
  const [open, setOpen] = useState(false);
  const [editing,setEditing]=useState<Route>();
  const [search,setSearch]=useState('');
  const [healthRevision,setHealthRevision]=useState(0);
  const { message } = App.useApp();
  const client = useQueryClient();
  const active = routes.data?.find(v => v.id === selected) || routes.data?.[0];
  const decision = useQuery({ queryKey: ['decision', active?.id, active?.version], queryFn: () => api<Decision>('/routes/' + active!.id + '/preview', { method: 'POST' }), enabled: !!active });
  const refresh=()=>{for(const key of ['routes','decision','route-gateway','downstream-keys'])client.invalidateQueries({queryKey:[key]});};
  const change=useMutation({mutationFn:({route,enabled}:{route:Route;enabled:boolean})=>api('/routes/'+route.id,{method:'PATCH',body:JSON.stringify({version:route.version,enabled})}),onSuccess:()=>{refresh();message.success('路由状态已更新');},onError:e=>{message.error(e.message);refresh()}});
  const candidateState=useMutation({mutationFn:({route,tokenId,model,enabled}:{route:Route;tokenId:number;model:string;enabled:boolean})=>api('/routes/'+route.id,{method:'PUT',body:JSON.stringify({version:route.version,name:route.name,strategy:route.strategy,enabled:route.enabled,channels:route.channels.map(c=>({tokenId:c.tokenId,upstreamModel:c.upstreamModel,priority:c.priority,disabled:c.tokenId===tokenId&&c.upstreamModel===model?!enabled:c.disabled}))})}),onSuccess:()=>{refresh();message.success('候选状态已保存');},onError:e=>{message.error(e.message);refresh()}});
  const remove=()=>active&&Modal.confirm({title:'删除路由 '+active.name+'？',content:'删除后停止接受此入口的新请求，已有下游授权不会自动转给其他路由。历史日志与账单保留，已用模型名保留以防误授权。',okText:'删除路由',okButtonProps:{danger:true},onOk:async()=>{try{await api('/routes/'+active.id,{method:'DELETE',body:JSON.stringify({version:active.version})});setSelected(null);refresh();message.success('路由已删除，历史记录保留');}catch(e){message.error(e instanceof Error?e.message:'删除失败');refresh();throw e;}}});
  const strategyLabel=(value:string)=>strategies.find(s=>s.value===value)?.label||value;
  const closeGateway=()=>{if(gatewayDirty){Modal.confirm({title:'放弃未保存的调度草稿？',content:'关闭后本次协议、价格和调度修改将被丢弃。',onOk:()=>{setGatewayDirty(false);setGatewayOpen(false)}})}else setGatewayOpen(false)};
  const err = routes.error || decision.error;
  return <>
    <div className="page-heading"><div><div className="eyebrow">ROUTING WORKSPACE</div><h1>路由工作台</h1><p>自动模型池按模型汇聚多个上游 Key；候选明确显示站点、账号、Key 和已验证协议。</p></div><Button type="primary" icon={<PlusOutlined />} onClick={() => {setEditing(undefined);setOpen(true)}}>新建模型路由</Button></div>
    {err && <Alert type="error" showIcon title={err.message} />}
    <div className="routing-workspace">
      <aside className="route-rail"><Input.Search placeholder="搜索模型路由" allowClear value={search} onChange={e=>setSearch(e.target.value)} style={{marginBottom:14}}/><div className="rail-heading"><span>模型路由</span><Tag>{routes.data?.length || 0}</Tag></div>
        {routes.isPending ? <Card loading /> : routes.data?.length ? routes.data.filter(r=>r.name.toLowerCase().includes(search.toLowerCase())).map(route => <button className={'route-select ' + (route.id === active?.id ? 'active' : '')} key={route.id} onClick={() => setSelected(route.id)}><BranchesOutlined /><div><strong>{route.name}</strong><span>{route.managed?'自动池 · ':'人工路由 · '}{route.channels.length} 个 Key 候选 · {strategyLabel(route.strategy)}</span></div><span className={'status-dot ' + (route.enabled ? '' : 'off')} /></button>) : <div className="rail-empty">尚未配置路由<br />先创建一个模型入口</div>}
      </aside>
      <section className="route-canvas">{active ? <>
        <div className="route-canvas-head"><div><Tag color="green">{active.managed?'自动模型池':'人工模型入口'}</Tag><h2>{active.name}</h2><p>候选身份显示到具体账号和 Key，停用状态按层级解释。</p></div><Space wrap><Switch checked={active.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={change.isPending} onChange={enabled=>change.mutate({route:active,enabled})}/><Button disabled={active.managed} icon={<EditOutlined/>} onClick={()=>{setEditing(active);setOpen(true)}}>编辑候选</Button><Button onClick={() => {setGatewayRoute(active);setGatewayDirty(false);setGatewayOpen(true)}}>调度、协议与价格</Button><Button icon={<PlayCircleOutlined />} loading={decision.isFetching} onClick={() => decision.refetch()}>重新预演</Button><Button disabled={active.managed} danger icon={<DeleteOutlined/>} onClick={remove}>删除</Button></Space></div>
        {active.managed&&<Alert type="info" showIcon title="候选由探测结果自动维护" description="新增模型通过探测后自动建立入口；同名模型的多个 Key 汇入此处。请在上游 Key 的模型页面排除来源。此处可停用整个入口或修改调度与价格；协议由探测结果决定。"/>}<div className="entry-node"><span className="entry-icon"><BranchesOutlined /></span><div><strong>{active.name}</strong><span>{strategyLabel(active.strategy)} · v{active.version}</span></div><Tag>{active.enabled ? '启用' : '停用'}</Tag></div>
        <div className="connector"><span /></div><div className="candidate-heading"><span>账号 Key 候选</span><span>按优先级升序排列</span></div>
        <div className="candidate-list">{decision.data?.candidates.map((candidate, i) => <div key={candidate.tokenId + ':' + candidate.upstreamModel} className={'candidate-node ' + (candidate.eligible ? '' : 'disabled')}>
          <span className="candidate-rank">{String(i + 1).padStart(2, '0')}</span><span className={'platform-avatar ' + (candidate.platform === 'sub2api' ? 'purple' : '')}>{candidate.platform === 'sub2api' ? 'S' : 'N'}</span>
          <div className="candidate-main"><strong>{candidate.siteName} / {candidate.accountName}</strong><span>{candidate.tokenName} · {candidate.upstreamModel}</span><Space size={4} wrap>{active.channels.find(c=>c.tokenId===candidate.tokenId&&c.upstreamModel===candidate.upstreamModel)?.verifiedProtocols?.map(p=><Tag key={p} color="blue">{protocolOptions.find(v=>v.value===p)?.label||p}</Tag>)}</Space></div><Tag color={candidate.eligible ? 'green' : 'default'}>{candidate.eligible ? '配置合格' : '已排除'}</Tag><span className="candidate-priority">优先级 {candidate.priority}</span><Switch disabled={active.managed} size="small" aria-label={'候选 '+candidate.tokenName+' '+candidate.upstreamModel} checked={!active.channels.find(c=>c.tokenId===candidate.tokenId&&c.upstreamModel===candidate.upstreamModel)?.disabled} loading={candidateState.isPending} onChange={enabled=>candidateState.mutate({route:active,tokenId:candidate.tokenId,model:candidate.upstreamModel,enabled})}/>
        </div>)}</div>
      </> : <div className="canvas-empty"><BranchesOutlined /><h2>从一个模型入口开始</h2><p>选择每个上游账号下具有相应模型权限的调用 Key。</p><Button type="primary" onClick={() => {setEditing(undefined);setOpen(true)}}>创建模型路由 <ArrowRightOutlined /></Button></div>}</section>
      <aside className="decision-panel"><div className="rail-heading">选路解释</div>{active ? <>
        <div className="decision-summary"><span className="eyebrow">CURRENT STRATEGY</span><h3>{strategyLabel(active.strategy)}</h3><p>路由绑定具体账号 Key；站点、账号和 Key 的启停状态分别参与候选检查。</p></div>
        <div className="decision-reasons">{decision.data?.candidates.map(c => <div key={c.tokenId + ':' + c.upstreamModel}><span className={c.eligible ? 'reason-ok' : 'reason-off'}>{c.eligible ? <CheckCircleFilled /> : <CloseCircleFilled />}</span><div><strong>{c.siteName} / {c.accountName} / {c.tokenName}</strong><p>{c.reason}</p></div></div>)}</div>
        <Alert type="info" showIcon title="配置检查与实际选路" description="此处显示配置层面的启停。下方“实际选路预演”会按分发 Key 和协议检查倍率、预算、健康与来源限制，并可模拟排除候选，检查后续去向。" />
      </> : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="选择路由后查看账号 Key 候选" />}</aside>
    </div>
    {active&&<RouteRuntimePreview key={active.id} route={active} healthRevision={healthRevision}/>}
    {active&&<RouteHealth key={'health-'+active.id} route={active} onReset={()=>setHealthRevision(v=>v+1)}/>}
    <Drawer title={(gatewayRoute?.name || '') + ' · 运行时调度'} width={1100} open={gatewayOpen} onClose={closeGateway} destroyOnHidden>{gatewayRoute && <RouteGateway key={gatewayRoute.id} route={routes.data?.find(r=>r.id===gatewayRoute.id)||gatewayRoute} onDirtyChange={setGatewayDirty}/>}</Drawer>
    {open&&<RouteEditor route={editing} onClose={()=>setOpen(false)} onSaved={id=>{setSelected(id);setOpen(false)}}/>}
  </>;
}
