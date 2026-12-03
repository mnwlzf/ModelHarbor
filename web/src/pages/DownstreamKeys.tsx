import {useState} from 'react';
import {Alert,App,Button,Drawer,Form,Input,InputNumber,Modal,Select,Space,Switch,Table,Tag,Typography} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,strategies,money,type Site,type Account,type AccountToken,type Route,type KeyPolicy} from '../api';
type Source={site:Site;account:Account;token:AccountToken};
export default function DownstreamKeys(){
 const[open,setOpen]=useState(false);const[secret,setSecret]=useState('');const[form]=Form.useForm();const{message}=App.useApp();const client=useQueryClient();
 const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<KeyPolicy[]>('/downstream-keys')});
 const routes=useQuery({queryKey:['routes'],queryFn:()=>api<Route[]>('/routes')});
 const sources=useQuery({queryKey:['key-options'],queryFn:async()=>{const result:Source[]=[];for(const site of await api<Site[]>('/sites'))for(const account of await api<Account[]>('/sites/'+site.id+'/accounts'))for(const token of await api<AccountToken[]>('/accounts/'+account.id+'/tokens'))result.push({site,account,token});return result;}});
 const create=useMutation({mutationFn:(v:Record<string,unknown>)=>api<{secret:string}>('/downstream-keys',{method:'POST',body:JSON.stringify({...v,budgetMicro:v.budget==null?null:Math.round(Number(v.budget)*1e6),maxRequestMicro:v.requestBudget==null?null:Math.round(Number(v.requestBudget)*1e6),budget:undefined,requestBudget:undefined})}),onSuccess:r=>{setSecret(r.secret);setOpen(false);form.resetFields();client.invalidateQueries({queryKey:['downstream-keys']});},onError:e=>message.error(e.message)});
 const state=useMutation({mutationFn:({id,...v}:{id:number;enabled?:boolean;revoke?:boolean})=>api('/downstream-keys/'+id,{method:'PATCH',body:JSON.stringify(v)}),onSuccess:()=>client.invalidateQueries({queryKey:['downstream-keys']}),onError:e=>message.error(e.message)});
 const options=(kind:'site'|'account')=>[...new Map(sources.data?.map(s=>[s[kind].id,{value:s[kind].id,label:kind==='site'?s.site.name:s.site.name+' / '+s.account.name}])).values()];
 return <><div className="page-heading"><div><div className="eyebrow">CLIENT ACCESS</div><h1>分发 Key</h1><p>为工具或项目签发独立入口，限制可用模型、来源、实际倍率及消费。</p></div><Button type="primary" onClick={()=>setOpen(true)}>签发 Key</Button></div>
 <Alert type="info" showIcon title="权限取交集" description="模型路由必须显式选择；站点、账号、上游 Key 留空表示继承已授权路由中的来源。额度采用统一记账单位；配置的最终 Token 价格决定本地估算与预占，并非上游账单。"/>
 {(keys.error||sources.error||routes.error)&&<Alert type="error" title={(keys.error||sources.error||routes.error)?.message}/>}
 <Table<KeyPolicy> rowKey="id" loading={keys.isPending} dataSource={keys.data} scroll={{x:1050}} columns={[
 {title:'名称 / 前缀',render:(_,v)=><><strong>{v.name}</strong><div className="muted">{v.prefix}…</div></>},
 {title:'模型路由',render:(_,v)=><Space wrap>{v.routeIds.map(id=><Tag key={id}>{routes.data?.find(r=>r.id===id)?.name||id}</Tag>)}</Space>},
 {title:'调度',render:(_,v)=>strategies.find(s=>s.value===v.strategy)?.label||'跟随路由'},
 {title:'限制',render:(_,v)=><>{v.maxRpm} RPM / {v.maxInflight} 并发<div className="muted">倍率 {v.minRate??'不限'} ～ {v.maxRate??'不限'}</div></>},
 {title:'终身额度 / 单请求',render:(_,v)=><>{v.budgetMicro==null?'不限':money(v.budgetMicro)} / {v.maxRequestMicro==null?'不限':money(v.maxRequestMicro)}</>},
 {title:'到期',render:(_,v)=>v.expiresAt?new Date(v.expiresAt).toLocaleString():'无到期'},
 {title:'状态',render:(_,v)=>v.revoked?<Tag>已吊销</Tag>:<Switch checked={v.enabled} loading={state.isPending} onChange={enabled=>state.mutate({id:v.id,enabled})}/>},
 {title:'操作',render:(_,v)=><Button danger type="link" disabled={v.revoked} onClick={()=>Modal.confirm({title:'吊销 '+v.name+'？',content:'此 Key 永久失效。新请求及尚未开始的下一次切换会被拒绝。',onOk:()=>state.mutateAsync({id:v.id,revoke:true})})}>吊销</Button>}]}/>
 <Drawer title="签发下游 Key" open={open} onClose={()=>setOpen(false)} width={680} destroyOnHidden><Form form={form} layout="vertical" initialValues={{maxRpm:60,maxInflight:4,routeIds:[],siteIds:[],accountIds:[],tokenIds:[],strategy:''}} onFinish={v=>create.mutate(v)}>
 <Form.Item label="项目 / 工具名称" name="name" rules={[{required:true},{max:200}]}><Input placeholder="例如 Claude Code 工作项目"/></Form.Item>
 <Form.Item label="允许的模型路由（必选）" name="routeIds" rules={[{required:true,type:'array',min:1}]}><Select mode="multiple" options={routes.data?.map(r=>({value:r.id,label:r.name}))}/></Form.Item>
 <Form.Item label="允许的站点" name="siteIds"><Select mode="multiple" allowClear options={options('site')}/></Form.Item>
 <Form.Item label="允许的账号" name="accountIds"><Select mode="multiple" allowClear options={options('account')}/></Form.Item>
 <Form.Item label="允许的上游 Key" name="tokenIds"><Select mode="multiple" allowClear options={sources.data?.map(s=>({value:s.token.id,label:s.site.name+' / '+s.account.name+' / '+s.token.name}))}/></Form.Item>
 <Form.Item label="调度策略" name="strategy"><Select options={[{value:'',label:'跟随路由'},...strategies]}/></Form.Item>
 <div className="form-two"><Form.Item label="实际倍率下限" name="minRate"><InputNumber min={0} max={100000}/></Form.Item><Form.Item label="实际倍率上限" name="maxRate"><InputNumber min={0} max={100000}/></Form.Item></div>
 <div className="form-two"><Form.Item label="每分钟请求上限" name="maxRpm" rules={[{required:true}]}><InputNumber min={1} max={100000}/></Form.Item><Form.Item label="最大并发" name="maxInflight" rules={[{required:true}]}><InputNumber min={1} max={1000}/></Form.Item></div>
 <div className="form-two"><Form.Item label="终身消费额度（记账单位）" name="budget"><InputNumber min={0} max={1000000000} precision={6} placeholder="留空不限"/></Form.Item><Form.Item label="单请求费用上限（含尝试）" name="requestBudget"><InputNumber min={0} max={1000000000} precision={6} placeholder="留空不限"/></Form.Item></div>
 <Form.Item label="到期时间（含时区，选填）" name="expiresAt"><Input placeholder="2027-01-01T00:00:00+08:00"/></Form.Item>
 <Alert type="warning" title="费用未知时保留预占" description="启用额度限制后，候选必须配置有效最终价格；首版支持文本和函数工具，不支持图片、音频、文件及内建付费工具。未知结果保留预占，需后续对账。"/>
 <Button block type="primary" htmlType="submit" loading={create.isPending} style={{marginTop:20}}>签发并显示一次密钥</Button></Form></Drawer>
 <Modal title="Key 已签发，请立即保存" open={!!secret} onCancel={()=>setSecret('')} onOk={()=>setSecret('')} okText="已保存" cancelButtonProps={{style:{display:'none'}}}><Alert type="warning" title="关闭后无法再次查看完整密钥"/><Typography.Paragraph copyable={{text:secret}} style={{overflowWrap:'anywhere',marginTop:16}}>{secret}</Typography.Paragraph><Typography.Paragraph>调用地址：{window.location.origin}/v1</Typography.Paragraph></Modal></>;
}
