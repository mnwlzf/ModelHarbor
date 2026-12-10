import {useEffect,useState} from 'react';
import {Alert,App,Button,Empty,InputNumber,Modal,Space,Switch,Table,Tag} from 'antd';
import {ArrowDownOutlined,ArrowUpOutlined} from '@ant-design/icons';
import {useMutation,useQueryClient} from '@tanstack/react-query';
import {api,type Route} from '../../api';
import {managedRouteDraft,managedRouteUpdate,type ManagedChannelDraft} from '../../managed-routing';

export default function ManagedRouteChannels({route,onDirtyChange}:{route:Route;onDirtyChange:(dirty:boolean)=>void}){
 const[base,setBase]=useState(route);const[channels,setChannels]=useState(()=>managedRouteDraft(route));const[dirty,setDirty]=useState(false);const[conflict,setConflict]=useState(false);const{message}=App.useApp();const client=useQueryClient();
 useEffect(()=>{onDirtyChange(dirty)},[dirty,onDirtyChange]);
 useEffect(()=>{if(!dirty){setBase(route);setChannels(managedRouteDraft(route))}},[route,dirty]);
 const refresh=()=>{for(const key of ['routes','model-pools','route-gateway','route-health','decision'])client.invalidateQueries({queryKey:[key]})};
 const save=useMutation({mutationFn:()=>api('/routes/'+base.id,{method:'PUT',body:JSON.stringify(managedRouteUpdate(base,channels))}),onSuccess:async()=>{await client.invalidateQueries({queryKey:['routes']});setDirty(false);setConflict(false);refresh();message.success('候选优先级、顺序与启停已保存')},onError:e=>{setConflict(true);message.error(e.message)}});
 const reload=()=>Modal.confirm({title:'载入最新候选并替换草稿？',content:'自动发现可能已改变候选集合；当前未保存修改将被丢弃。',onOk:async()=>{const latest=(await api<Route[]>('/routes')).find(r=>r.id===route.id);if(!latest){message.error('路由已删除，请关闭并刷新模型列表');return}setBase(latest);setChannels(managedRouteDraft(latest));setDirty(false);setConflict(false);refresh()}});
 const update=(index:number,patch:Partial<ManagedChannelDraft>)=>{setChannels(v=>v.map((c,i)=>i===index?{...c,...patch}:c));setDirty(true)};
 const move=(from:number,to:number)=>{setChannels(old=>{const next=[...old];const[item]=next.splice(from,1);next.splice(to,0,item);return next});setDirty(true)};
 return <Space orientation="vertical" size={16} style={{width:'100%'}}>
  <Alert showIcon type="info" title="候选由模型发现与探测自动维护" description="这里只调整现有候选的优先级、顺序和启停，不新增、删除或替换来源，也不修改已验证协议。数字越小优先级越高；同优先级的顺序优先策略按列表顺序选择。停用候选不影响上游 Key 的其他模型。"/>
  {conflict&&<Alert showIcon type="warning" title="保存未完成，草稿已保留" description="请载入最新版本并核对候选后重试。" action={<Button onClick={reload}>载入最新版本</Button>}/>}
  {dirty&&<Alert type="info" title="有未保存的候选修改；预演与通道健康仍使用服务端已保存配置。"/>}
  <Table<ManagedChannelDraft> rowKey="channelId" size="small" pagination={false} scroll={{x:850}} dataSource={channels} locale={{emptyText:<Empty description="当前没有自动候选；来源恢复并探测通过后自动汇入"/>}} columns={[
   {title:'顺序',render:(_,__,index)=>index+1},
   {title:'站点 / 账号 / Key',render:(_,v)=>{const c=base.channels.find(c=>c.id===v.channelId);return <>{c?.siteName} / {c?.accountName} / {c?.tokenName}<div className="muted">{c?.upstreamModel}</div><Space wrap>{c?.verifiedProtocols?.map(p=><Tag key={p}>{p}</Tag>)}</Space></>}},
   {title:'优先级',render:(_,v,index)=><InputNumber aria-label={'候选 '+v.channelId+' 优先级'} min={0} max={10000} precision={0} value={v.priority} disabled={save.isPending} onChange={value=>{if(value!=null)update(index,{priority:value})}}/>},
   {title:'启用',render:(_,v,index)=><Switch aria-label={'候选 '+v.channelId+' 启用'} checked={!v.disabled} disabled={save.isPending} onChange={enabled=>update(index,{disabled:!enabled})}/>},
   {title:'调整顺序',render:(_,v,index)=><Space><Button aria-label={'上移候选 '+v.channelId} icon={<ArrowUpOutlined/>} disabled={save.isPending||index===0} onClick={()=>move(index,index-1)}/><Button aria-label={'下移候选 '+v.channelId} icon={<ArrowDownOutlined/>} disabled={save.isPending||index===channels.length-1} onClick={()=>move(index,index+1)}/></Space>},
  ]}/>
  <Space><Button type="primary" loading={save.isPending} disabled={!dirty||conflict} onClick={()=>save.mutate()}>保存候选设置</Button><Button disabled={save.isPending} onClick={reload}>载入最新版本</Button><span className="muted">草稿版本 v{base.version}</span></Space>
 </Space>;
}
