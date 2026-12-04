import {useState} from 'react';
import {Alert,App,Button,Form,Input,InputNumber,Modal,Select,Space,Switch,Tag} from 'antd';
import {ArrowDownOutlined,ArrowUpOutlined,MinusCircleOutlined,PlusOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,strategies,type Account,type AccountToken,type Route,type Site,type TokenModelCatalog} from '../api';

export type RouteSource={site:Site;account:Account;token:AccountToken};
export async function routeSources():Promise<RouteSource[]>{
 const sites=await api<Site[]>('/sites');
 const nested=await Promise.all(sites.map(async site=>Promise.all((await api<Account[]>('/sites/'+site.id+'/accounts')).map(async account=>(await api<AccountToken[]>('/accounts/'+account.id+'/tokens')).map(token=>({site,account,token}))))));
 return nested.flat(2);
}
function ModelSelect({tokenId,value,onChange}:{tokenId?:number;value?:string;onChange?:(v:string)=>void}){
 const q=useQuery({queryKey:['token-models',tokenId],queryFn:()=>api<TokenModelCatalog>('/tokens/'+tokenId+'/models'),enabled:!!tokenId});
 const names=q.data?.models??[];
 return <Select showSearch value={value} onChange={onChange} disabled={!tokenId||!!q.error} loading={q.isFetching} placeholder={q.error?q.error.message:'选择此Key已启用的模型'} options={[...(value&&!names.includes(value)?[{value,label:value+'（当前绑定，保留）'}]:[]),...names.map(name=>({value:name,label:name}))]} notFoundContent="请先在Key模型目录刷新并启用模型"/>;
}
type Draft={name:string;strategy:string;enabled:boolean;channels:{tokenId:number;upstreamModel:string;priority:number;disabled:boolean}[]};

export default function RouteEditor({route,onClose,onSaved}:{route?:Route;onClose:()=>void;onSaved:(id:number)=>void}){
 const[form]=Form.useForm<Draft>();const{message}=App.useApp();const client=useQueryClient();
 const[changed,setChanged]=useState(false);const[conflict,setConflict]=useState(false);
 const[base,setBase]=useState(route);const sources=useQuery({queryKey:['key-options'],queryFn:routeSources});
 const values=(r?:Route)=>r?{name:r.name,strategy:r.strategy,enabled:r.enabled,channels:r.channels.map(c=>({tokenId:c.tokenId,upstreamModel:c.upstreamModel,priority:c.priority,disabled:c.disabled??false}))}:{name:'',strategy:'priority',enabled:true,channels:[{priority:10,disabled:false}]};
 const invalidate=()=>{for(const key of ['routes','decision','route-gateway','downstream-keys'])client.invalidateQueries({queryKey:[key]});};
 const save=useMutation({mutationFn:(v:Draft)=>api<{id:number;version:number}>(base?'/routes/'+base.id:'/routes',{method:base?'PUT':'POST',body:JSON.stringify(base?{...v,version:base.version}:{name:v.name,strategy:v.strategy,channels:v.channels})}),onSuccess:r=>{invalidate();setChanged(false);message.success('路由已保存，配置更改对新请求生效');onSaved(r.id);},onError:e=>{if(e instanceof Error&&e.message.includes('其他页面'))setConflict(true);message.error(e.message)}});
 const close=()=>{if(!changed){onClose();return}Modal.confirm({title:'放弃未保存的路由草稿？',content:'关闭后本次修改将被丢弃，服务端配置不会变化。',onOk:onClose});};
 const reload=()=>Modal.confirm({title:'载入最新配置并替换草稿？',content:'当前草稿将被最新保存版本替换。',onOk:async()=>{const latest=(await api<Route[]>('/routes')).find(r=>r.id===base?.id);if(!latest){message.error('路由已删除，当前草稿仍保留');return}setBase(latest);form.setFieldsValue(values(latest) as Draft);setChanged(false);setConflict(false);}});
 const candidateCount=Form.useWatch('channels',form)?.length??base?.channels.length??1;
 const draft=Form.useWatch(v=>v,form) as Partial<Draft>|undefined;
 const identity=(c:{tokenId:number;upstreamModel:string})=>c.tokenId+':'+c.upstreamModel;
 const before=base?.channels??[];const after=draft?.channels??[];
 const added=after.filter(c=>!before.some(b=>identity(b)===identity(c))).length;
 const removed=before.filter(c=>!after.some(a=>identity(a)===identity(c))).length;
 return <Modal open title={base?'编辑路由 · '+base.name:'新建模型路由'} width={940} onCancel={close} footer={<Space><Button disabled={save.isPending} onClick={close}>取消</Button><Button type="primary" loading={save.isPending} disabled={conflict} onClick={()=>form.submit()}>保存路由</Button></Space>} maskClosable={false} destroyOnHidden>
  {conflict&&<Alert type="warning" showIcon title="保存冲突，草稿已保留" description="其他页面已修改此路由或调度配置，请核对最新配置后重试。" action={<Button size="small" onClick={reload}>加载最新版本</Button>}/>}
  {sources.error&&<Alert type="error" title={sources.error.message}/>}
  <Alert type="info" showIcon title="候选顺序与优先级" description="数字越小优先级越高；同优先级按列表顺序选择（顺序优先），其他策略在最优可用层调度。移动按钮只调整同优先级顺序；更换Key或模型会建立新候选，价格与协议需另行确认。"/>
  <Form form={form} disabled={save.isPending} layout="vertical" initialValues={values(base)} onValuesChange={()=>setChanged(true)} onFinish={v=>save.mutate(v)}>
   <div className="form-two"><Form.Item name="name" label="对外模型名称" rules={[{required:true},{pattern:/^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,199}$/,message:'模型名称格式无效'}]}><Input maxLength={200}/></Form.Item><Form.Item name="strategy" label="默认调度策略" rules={[{required:true}]}><Select options={strategies}/></Form.Item></div>
   {base&&<Form.Item name="enabled" label="路由启用" valuePropName="checked"><Switch/></Form.Item>}
   <Form.List name="channels" rules={[{validator:async(_,v)=>{if(!v?.length||v.length>100)throw new Error('至少1个且最多100个候选');const keys=v.map((c:{tokenId:number;upstreamModel:string})=>c.tokenId+':'+c.upstreamModel);if(new Set(keys).size!==keys.length)throw new Error('同一Key与模型不能重复')}}]}>{(fields,{add,remove,move},{errors})=><>
    <div className="route-edit-heading">账号Key候选 <Tag>{candidateCount}/100</Tag></div>
    {fields.map(({key,name,...rest},index)=><div className="route-edit-candidate" key={key}>
     <div className="route-edit-identity"><Form.Item {...rest} name={[name,'tokenId']} label={'候选 '+(index+1)+' · 站点 / 账号 / Key'} rules={[{required:true,message:'请选择Key'}]}><Select showSearch optionFilterProp="label" loading={sources.isPending} options={sources.data?.map(({site,account,token})=>({value:token.id,label:site.name+' / '+account.name+' / '+token.name+(!site.enabled||!account.enabled||!token.enabled?'（上级或Key停用）':'')}))} onChange={()=>form.setFieldValue(['channels',name,'upstreamModel'],undefined)}/></Form.Item>
     <Form.Item noStyle shouldUpdate={(a,b)=>a.channels?.[name]?.tokenId!==b.channels?.[name]?.tokenId}>{({getFieldValue})=><Form.Item {...rest} name={[name,'upstreamModel']} label="上游模型" rules={[{required:true,message:'请选择模型'}]}><ModelSelect tokenId={getFieldValue(['channels',name,'tokenId'])}/></Form.Item>}</Form.Item></div>
     <div className="route-edit-controls"><Form.Item {...rest} name={[name,'priority']} label="优先级" rules={[{required:true}]}><InputNumber min={0} max={10000}/></Form.Item><Form.Item {...rest} name={[name,'disabled']} label="停用候选" valuePropName="checked"><Switch/></Form.Item><Space><Button aria-label={'上移候选'+(index+1)} icon={<ArrowUpOutlined/>} disabled={index===0} onClick={()=>{move(index,index-1);setChanged(true)}}/><Button aria-label={'下移候选'+(index+1)} icon={<ArrowDownOutlined/>} disabled={index===fields.length-1} onClick={()=>{move(index,index+1);setChanged(true)}}/><Button aria-label={'移除候选'+(index+1)} danger icon={<MinusCircleOutlined/>} disabled={fields.length===1} onClick={()=>{remove(name);setChanged(true)}}/></Space></div>
    </div>)}
    <Form.ErrorList errors={errors}/><Button block type="dashed" icon={<PlusOutlined/>} disabled={fields.length>=100} onClick={()=>{add({priority:10,disabled:false});setChanged(true)}}>添加候选</Button>
   </>}</Form.List>
   {changed&&<Alert type="info" title="待保存变更" description={'候选新增 '+added+' 个、移除 '+removed+' 个；顺序、优先级和启停以当前列表为准。'+(base&&draft?.name!==base.name?' 模型入口改名：'+base.name+' → '+draft?.name+'。':'')+(base&&draft?.strategy!==base.strategy?' 默认策略已修改。':'')+(base&&draft?.enabled!==base.enabled?' 路由启停状态已修改。':'')}/ >}
   <div className="muted">已有候选保留通道身份、协议和价格；关闭草稿不会修改配置。{base?' 当前版本 v'+base.version:''}</div>
  </Form>
 </Modal>;
}
