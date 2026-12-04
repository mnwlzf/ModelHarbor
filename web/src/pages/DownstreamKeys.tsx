import {useState} from 'react';
import {Alert,App,Button,Descriptions,Drawer,Form,Input,InputNumber,Modal,Popconfirm,Select,Space,Switch,Table,Tag,Typography} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,strategies,money,type Site,type Account,type AccountToken,type Route,type KeyPolicy} from '../api';
type Source={site:Site;account:Account;token:AccountToken};

export default function DownstreamKeys(){
 const[open,setOpen]=useState(false);const[secret,setSecret]=useState('');const[detail,setDetail]=useState<KeyPolicy|null>(null);
 const[form]=Form.useForm();const{message}=App.useApp();const client=useQueryClient();
 const followPool=Form.useWatch('followModelPool',form);
 const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<KeyPolicy[]>('/downstream-keys')});
 const routes=useQuery({queryKey:['routes'],queryFn:()=>api<Route[]>('/routes')});
 const sources=useQuery({queryKey:['key-options'],queryFn:async()=>{const result:Source[]=[];for(const site of await api<Site[]>('/sites'))for(const account of await api<Account[]>('/sites/'+site.id+'/accounts'))for(const token of await api<AccountToken[]>('/accounts/'+account.id+'/tokens'))result.push({site,account,token});return result;}});
 const create=useMutation({mutationFn:(v:Record<string,unknown>)=>api<{secret:string}>('/downstream-keys',{method:'POST',body:JSON.stringify({...v,budgetMicro:v.budget==null?null:Math.round(Number(v.budget)*1e6),maxRequestMicro:v.requestBudget==null?null:Math.round(Number(v.requestBudget)*1e6),budget:undefined,requestBudget:undefined})}),onSuccess:r=>{setSecret(r.secret);setOpen(false);form.resetFields();client.invalidateQueries({queryKey:['downstream-keys']});},onError:e=>message.error(e.message)});
 const state=useMutation({mutationFn:({id,...v}:{id:number;enabled?:boolean;revoke?:boolean})=>api('/downstream-keys/'+id,{method:'PATCH',body:JSON.stringify(v)}),onSuccess:()=>client.invalidateQueries({queryKey:['downstream-keys']}),onError:e=>message.error(e.message)});
 const remove=useMutation({mutationFn:(id:number)=>api('/downstream-keys/'+id,{method:'DELETE'}),onSuccess:()=>{client.invalidateQueries({queryKey:['downstream-keys']});setDetail(null);message.success('分发 Key 已删除，历史请求记录保留');},onError:e=>message.error(e.message)});
 const options=(kind:'site'|'account')=>[...new Map(sources.data?.map(s=>[s[kind].id,{value:s[kind].id,label:kind==='site'?s.site.name:s.site.name+' / '+s.account.name}])).values()];
 const routeName=(id:number)=>routes.data?.find(r=>r.id===id)?.name||('#'+id);
 const sourceLabel=(kind:'site'|'account'|'token',id:number)=>{
  const found = sources.data?.find(s=>kind==='site'?s.site.id===id:kind==='account'?s.account.id===id:s.token.id===id);
  if(!found) return '#'+id;
  return kind==='site'?found.site.name:kind==='account'?found.site.name+' / '+found.account.name:found.site.name+' / '+found.account.name+' / '+found.token.name;
 };
 const scopeCount=(p:KeyPolicy)=>p.siteIds.length+p.accountIds.length+p.tokenIds.length;
 return <><div className="page-heading"><div><div className="eyebrow">CLIENT ACCESS</div><h1>分发 Key</h1><p>为工具或项目签发独立入口，限制可用模型、来源、实际倍率及消费。</p></div><Button type="primary" onClick={()=>setOpen(true)}>签发 Key</Button></div>
 <Alert type="info" showIcon title="权限取交集" description="可固定授权模型路由，或跟随自动模型池获得当前与未来通过探测的模型；跟随模式不会自动授权人工路由。站点、账号、上游 Key、倍率和额度限制始终生效。"/>
 {(keys.error||sources.error||routes.error)&&<Alert type="error" title={(keys.error||sources.error||routes.error)?.message}/>}
 <Table<KeyPolicy> rowKey="id" loading={keys.isPending} dataSource={keys.data} pagination={false} scroll={{x:820}} columns={[
  {title:'名称',render:(_,v)=><><strong>{v.name}</strong><div className="muted token-secret-hint">{v.prefix}…</div></>},
  {title:'模型路由',width:180,render:(_,v)=><Space size={4} wrap><Tag color="geekblue">{v.followModelPool?'跟随自动池':`${v.routeIds.length} 条`}</Tag>{v.routeIds.length>0&&<span className="muted">{routeName(v.routeIds[0])}{v.routeIds.length>1?' 等':''}</span>}</Space>},
  {title:'状态',width:110,render:(_,v)=>v.revoked?<Tag>已吊销</Tag>:<Switch checked={v.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={state.isPending} onChange={enabled=>state.mutate({id:v.id,enabled})}/>},
  {title:'限流',width:150,render:(_,v)=><span className="muted">{v.maxRpm} RPM · {v.maxInflight} 并发</span>},
  {title:'操作',key:'ops',fixed:'right',width:150,className:'table-action-cell',render:(_,v)=><Space size={10} wrap={false}><Button type="link" onClick={()=>setDetail(v)}>详情</Button><Popconfirm title={'删除 '+v.name+'？'} description="删除后不可恢复，该 Key 立即失效；历史请求记录会保留。" okText="删除" cancelText="取消" onConfirm={()=>remove.mutate(v.id)}><Button type="link" danger disabled={remove.isPending}>删除</Button></Popconfirm></Space>},
 ]}/>
 <Drawer title={detail?detail.name+' · 详情':'分发 Key 详情'} open={!!detail} onClose={()=>setDetail(null)} width={640} destroyOnHidden>
  {detail&&<>
   <Descriptions size="small" column={2} bordered items={[
    {key:'prefix',label:'前缀',children:<span className="token-secret-hint">{detail.prefix}…</span>},
    {key:'status',label:'状态',children:detail.revoked?<Tag>已吊销</Tag>:<Tag color={detail.enabled?'green':'default'}>{detail.enabled?'已启用':'已停用'}</Tag>},
    {key:'created',label:'创建时间',children:new Date(detail.createdAt).toLocaleString()},
    {key:'expires',label:'到期时间',children:detail.expiresAt?new Date(detail.expiresAt).toLocaleString():'无到期'},
    {key:'strategy',label:'调度策略',children:strategies.find(s=>s.value===detail.strategy)?.label||'跟随路由'},
    {key:'rate',label:'实际倍率范围',children:`${detail.minRate??'不限'} ～ ${detail.maxRate??'不限'}`},
    {key:'rpm',label:'每分钟请求上限',children:detail.maxRpm},
    {key:'inflight',label:'最大并发',children:detail.maxInflight},
    {key:'budget',label:'终身消费额度',children:detail.budgetMicro==null?'不限':money(detail.budgetMicro)},
    {key:'request',label:'单请求费用上限',children:detail.maxRequestMicro==null?'不限':money(detail.maxRequestMicro)},
   ]}/>
   <div style={{marginTop:16}}><strong>允许的模型路由</strong><div className="model-tags" style={{marginTop:8}}>{detail.followModelPool&&<Tag color="green">跟随自动模型池（包含未来通过探测的模型）</Tag>}{detail.routeIds.map(id=><Tag key={id}>{routeName(id)}</Tag>)}</div></div>
   <div style={{marginTop:16}}><strong>来源范围（{scopeCount(detail)} 项，留空表示继承路由）</strong>
    <div className="model-tags" style={{marginTop:8}}>{detail.siteIds.map(id=><Tag key={'s'+id} color="cyan">站点 {sourceLabel('site',id)}</Tag>)}{detail.accountIds.map(id=><Tag key={'a'+id} color="purple">账号 {sourceLabel('account',id)}</Tag>)}{detail.tokenIds.map(id=><Tag key={'t'+id} color="blue">Key {sourceLabel('token',id)}</Tag>)}{scopeCount(detail)===0&&<span className="muted">未限制来源</span>}</div>
   </div>
   <Alert style={{marginTop:16}} type="info" title="说明" description="分发 Key 的启用/停用与删除只影响本系统；删除采用保留历史的软删除，完整密钥只在签发时显示一次。"/>
  </>}
 </Drawer>
 <Drawer title="签发下游 Key" open={open} onClose={()=>setOpen(false)} width={680} destroyOnHidden><Form form={form} layout="vertical" initialValues={{maxRpm:60,maxInflight:4,routeIds:[],siteIds:[],accountIds:[],tokenIds:[],strategy:''}} onFinish={v=>create.mutate(v)}>
 <Form.Item label="项目 / 工具名称" name="name" rules={[{required:true},{max:200}]}><Input placeholder="例如 Claude Code 工作项目"/></Form.Item>
 <Form.Item label="跟随自动模型池" name="followModelPool" valuePropName="checked" extra="开启后自动允许当前与未来的自动模型池；来源、倍率、预算等限制仍取交集。"><Switch/></Form.Item>
 <Form.Item label={followPool?'额外固定授权的路由（可选）':'允许的模型路由（必选）'} name="routeIds" rules={followPool?[]:[{required:true,type:'array',min:1}]}><Select mode="multiple" options={routes.data?.map(r=>({value:r.id,label:r.name+(r.managed?' · 自动池':' · 人工路由')}))}/></Form.Item>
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
