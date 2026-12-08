import {useState} from 'react';
import {Alert,App,Button,Descriptions,Drawer,Form,Input,InputNumber,Modal,Popconfirm,Select,Skeleton,Space,Switch,Table,Tag,Tooltip,Typography} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {limitText} from '../limits';
import {api,strategies,money,type Site,type Account,type AccountToken,type DownstreamKey,type KeyPolicy,type Route} from '../api';
type Source={site:Site;account:Account;token:AccountToken};

// 额度占用：预算为空表示不限；预算 0 表示拒绝任何消费，两者不能混为一谈。
function UsageCell({value}:{value:DownstreamKey}){
  const used=money(value.usedMicro);
  const requests=<span className="muted">{value.requestCount} 次请求</span>;
  if(value.budgetMicro==null)return <span className="key-usage"><span>{used} <span className="muted">/ 不限</span></span>{requests}</span>;
  if(value.budgetMicro===0)return <Tooltip title="预算 0 表示不允许任何消费，与留空（不限）不同"><span className="key-usage"><span className="cost-red">额度 0 · 不允许消费</span>{requests}</span></Tooltip>;
  const percent=Math.min(100,Math.round(value.usedMicro/value.budgetMicro*100));
  return <span className="key-usage"><span>{used} <span className="muted">/ {money(value.budgetMicro)}</span></span><span className="key-usage-bar"><span style={{width:percent+'%'}}/></span><span className="muted">{value.requestCount} 次请求 · 已用 {percent}%</span></span>;
}

// 密钥面板：签发、轮换和再次查看共用同一处，调用地址一并给出，方便直接发给下游。
function SecretPanel({secret}:{secret:string}){
  return <>
    <Typography.Paragraph copyable={{text:secret}} style={{overflowWrap:'anywhere',fontFamily:'Consolas,monospace',marginBottom:12}}>{secret}</Typography.Paragraph>
    <Descriptions size="small" column={1} items={[
      {key:'base',label:'调用地址',children:<Typography.Text copyable={{text:window.location.origin+'/v1'}}>{window.location.origin}/v1</Typography.Text>},
      {key:'auth',label:'鉴权方式',children:'Authorization: Bearer <上面的密钥>'},
    ]}/>
    <Alert style={{marginTop:12}} type="info" showIcon title="可以随时再次查看" description="完整密钥保存在本机（主密钥加密），在列表的「密钥」或详情里都能再次复制。"/>
  </>;
}

export default function DownstreamKeys(){
  const[open,setOpen]=useState(false);const[issued,setIssued]=useState('');const[detail,setDetail]=useState<DownstreamKey|null>(null);const[secretKey,setSecretKey]=useState<DownstreamKey|null>(null);
  const[form]=Form.useForm();const{message}=App.useApp();const client=useQueryClient();
  const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<DownstreamKey[]>('/downstream-keys')});
  const sources=useQuery({queryKey:['key-options'],queryFn:async()=>{const result:Source[]=[];for(const site of await api<Site[]>('/sites'))for(const account of await api<Account[]>('/sites/'+site.id+'/accounts'))for(const token of await api<AccountToken[]>('/accounts/'+account.id+'/tokens'))result.push({site,account,token});return result;}});
  // 可选模型来自已启用的路由：路由名即模型名，停用路由不可授权。这里只读既有 /routes，不新增后端接口。
  const routes=useQuery({queryKey:['routes'],queryFn:()=>api<Route[]>('/routes')});
  const create=useMutation({mutationFn:(v:Record<string,unknown>)=>api<{key:KeyPolicy;secret:string}>('/downstream-keys',{method:'POST',body:JSON.stringify({...v,budgetMicro:v.budget==null?null:Math.round(Number(v.budget)*1e6),maxRequestMicro:v.requestBudget==null?null:Math.round(Number(v.requestBudget)*1e6),budget:undefined,requestBudget:undefined})}),onSuccess:r=>{setOpen(false);form.resetFields();client.invalidateQueries({queryKey:['downstream-keys']});openSecret({...r.key,hasSecret:true,requestCount:0,usedMicro:0},r.secret);},onError:e=>message.error(e.message)});
  const state=useMutation({mutationFn:({id,...v}:{id:number;enabled?:boolean;revoke?:boolean})=>api('/downstream-keys/'+id,{method:'PATCH',body:JSON.stringify(v)}),onSuccess:()=>client.invalidateQueries({queryKey:['downstream-keys']}),onError:e=>message.error(e.message)});
  const remove=useMutation({mutationFn:(id:number)=>api('/downstream-keys/'+id,{method:'DELETE'}),onSuccess:()=>{client.invalidateQueries({queryKey:['downstream-keys']});setDetail(null);message.success('分发 Key 已删除，历史请求记录保留');},onError:e=>message.error(e.message)});
  const rotate=useMutation({mutationFn:(id:number)=>api<{key:KeyPolicy;secret:string}>('/downstream-keys/'+id+'/rotate',{method:'POST',body:'{}'}),onSuccess:(r,id)=>{client.invalidateQueries({queryKey:['downstream-keys']});const fresh:DownstreamKey={...r.key,hasSecret:true,requestCount:detail?.id===id?detail.requestCount:0,usedMicro:detail?.id===id?detail.usedMicro:0};setDetail(d=>d&&d.id===id?fresh:d);openSecret(fresh,r.secret);message.success('已轮换，旧密钥立即失效，请把新密钥发给下游');},onError:e=>message.error(e.message)});
  // 密钥按需读取且不缓存：关闭弹窗后内存里不留明文。旧版 Key 没有保存密钥，直接给轮换入口。
  const reveal=useQuery({queryKey:['downstream-secret',secretKey?.id],queryFn:()=>api<{secret:string}>('/downstream-keys/'+secretKey!.id+'/secret'),enabled:!!secretKey&&!issued&&secretKey.hasSecret,retry:false,gcTime:0,staleTime:0});
  const openSecret=(key:DownstreamKey,secret='')=>{setIssued(secret);setSecretKey(key)};
  const closeSecret=()=>{setSecretKey(null);setIssued('')};
  const unavailable=!!secretKey&&!issued&&!secretKey.hasSecret;
  const options=(kind:'site'|'account')=>[...new Map(sources.data?.map(s=>[s[kind].id,{value:s[kind].id,label:kind==='site'?s.site.name:s.site.name+' / '+s.account.name}])).values()];
  const sourceLabel=(kind:'site'|'account'|'token',id:number)=>{
   const found = sources.data?.find(s=>kind==='site'?s.site.id===id:kind==='account'?s.account.id===id:s.token.id===id);
   if(!found) return '#'+id;
   return kind==='site'?found.site.name:kind==='account'?found.site.name+' / '+found.account.name:found.site.name+' / '+found.account.name+' / '+found.token.name;
  };
  const scopeCount=(p:KeyPolicy)=>p.siteIds.length+p.accountIds.length+p.tokenIds.length;
  // 后端尚未返回 models 时按「不限模型」处理，避免详情抽屉整块崩掉。
  const models=(p:KeyPolicy)=>p.models??[];
  const modelOptions=[...new Set((routes.data??[]).filter(r=>r.enabled).map(r=>r.name))].sort((a,b)=>a.localeCompare(b)).map(name=>({value:name,label:name}));
  return <><div className="page-heading"><div><div className="eyebrow">CLIENT ACCESS</div><h1>分发 Key</h1><p>为工具或项目签发独立入口，按请求模型动态选择上游 Key，限制来源、实际倍率及消费。</p></div><Button type="primary" onClick={()=>setOpen(true)}>签发 Key</Button></div>
  <Alert type="info" showIcon title="请求时动态选择上游 Key" description="分发 Key 不绑定模型路由，也无需授权自动模型池。每次请求按模型匹配可用候选，再按站点、账号、上游 Key、实际倍率、预算、冷却和并发等限制动态选择；所有限制取交集。模型范围同样与来源范围取交集；模型范围留空表示不限模型。"/>
  {(keys.error||sources.error)&&<Alert type="error" title={(keys.error||sources.error)?.message}/>}
  <Table<DownstreamKey> rowKey="id" loading={keys.isPending} dataSource={keys.data} pagination={false} scroll={{x:920}} columns={[
   {title:'名称',render:(_,v)=><><strong>{v.name}</strong><div className="muted token-secret-hint">{v.prefix}…{!v.hasSecret&&<Tag style={{marginLeft:8}}>旧版密钥不可查看</Tag>}</div></>},
   {title:'状态',width:110,render:(_,v)=>v.revoked?<Tag>已吊销</Tag>:<Switch checked={v.enabled} checkedChildren="启用" unCheckedChildren="停用" loading={state.isPending} onChange={enabled=>state.mutate({id:v.id,enabled})}/>},
   {title:'限流',width:230,render:(_,v)=><span className="muted">RPM：{limitText(v.maxRpm)} · 并发：{limitText(v.maxInflight)}</span>},
   {title:'已用 / 额度',width:220,render:(_,v)=><UsageCell value={v}/>},
   {title:'操作',key:'ops',fixed:'right',width:190,className:'table-action-cell',render:(_,v)=><Space size={10} wrap={false}><Button type="link" onClick={()=>openSecret(v)}>密钥</Button><Button type="link" onClick={()=>setDetail(v)}>详情</Button><Popconfirm title={'删除 '+v.name+'？'} description="删除后不可恢复，该 Key 立即失效；历史请求记录会保留。" okText="删除" cancelText="取消" onConfirm={()=>remove.mutate(v.id)}><Button type="link" danger disabled={remove.isPending}>删除</Button></Popconfirm></Space>},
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
     {key:'rpm',label:'每分钟请求上限',children:limitText(detail.maxRpm)},
     {key:'inflight',label:'最大并发',children:limitText(detail.maxInflight)},
     {key:'budget',label:'终身消费额度',children:detail.budgetMicro==null?'不限':detail.budgetMicro===0?'0（拒绝任何消费）':money(detail.budgetMicro)},
     {key:'request',label:'单请求费用上限',children:detail.maxRequestMicro==null?'不限':money(detail.maxRequestMicro)},
     {key:'used',label:'已用 / 请求数',children:<span>{money(detail.usedMicro)} · {detail.requestCount} 次请求</span>,span:2},
    ]}/>
    <div style={{marginTop:16}}><strong>来源范围（{scopeCount(detail)} 项，留空表示不限制来源）</strong>
     <div className="model-tags" style={{marginTop:8}}>{detail.siteIds.map(id=><Tag key={'s'+id} color="cyan">站点 {sourceLabel('site',id)}</Tag>)}{detail.accountIds.map(id=><Tag key={'a'+id} color="purple">账号 {sourceLabel('account',id)}</Tag>)}{detail.tokenIds.map(id=><Tag key={'t'+id} color="blue">Key {sourceLabel('token',id)}</Tag>)}{scopeCount(detail)===0&&<span className="muted">未限制来源</span>}</div>
    </div>
    <div style={{marginTop:16}}><strong>模型范围（{models(detail).length} 项，留空表示不限制模型）</strong>
     <div className="model-tags" style={{marginTop:8}}>{models(detail).map(name=><Tag key={'m'+name} color="geekblue">{name}</Tag>)}{models(detail).length===0&&<span className="muted">未限制模型</span>}</div>
     <div className="muted" style={{marginTop:6}}>与来源范围取交集：请求模型必须在此范围内，且所选来源要能提供该模型。</div>
    </div>
    <Space style={{marginTop:16}} wrap>
     <Button type="primary" onClick={()=>openSecret(detail)}>查看密钥</Button>
     <Popconfirm title={'轮换 '+detail.name+' 的密钥？'} description="旧密钥立即失效，限额、来源范围和历史记录不变；下游需要换成新密钥。" okText="轮换" cancelText="取消" onConfirm={()=>rotate.mutate(detail.id)}><Button danger loading={rotate.isPending}>轮换密钥</Button></Popconfirm>
    </Space>
    <Alert style={{marginTop:16}} type="info" title="说明" description="启用/停用与删除只影响本系统；删除采用保留历史的软删除。完整密钥保存在本机并加密，可随时再次查看；轮换后旧密钥立即失效。"/>
   </>}
  </Drawer>
  <Drawer title="签发下游 Key" open={open} onClose={()=>setOpen(false)} width={680} destroyOnHidden><Form form={form} layout="vertical" initialValues={{maxRpm:60,maxInflight:4,siteIds:[],accountIds:[],tokenIds:[],models:[],strategy:''}} onFinish={v=>create.mutate(v)}>
  <Form.Item label="项目 / 工具名称" name="name" rules={[{required:true},{max:200}]}><Input placeholder="例如 Claude Code 工作项目"/></Form.Item>
  <Form.Item label="允许的站点" name="siteIds"><Select mode="multiple" allowClear options={options('site')}/></Form.Item>
  <Form.Item label="允许的账号" name="accountIds"><Select mode="multiple" allowClear options={options('account')}/></Form.Item>
  <Form.Item label="允许的上游 Key" name="tokenIds"><Select mode="multiple" allowClear options={sources.data?.map(s=>({value:s.token.id,label:s.site.name+' / '+s.account.name+' / '+s.token.name}))}/></Form.Item>
  <Form.Item label="允许的模型" name="models" extra={routes.error?'模型列表加载失败（'+routes.error.message+'），留空表示不限制模型':'留空表示不限制模型；与来源范围取交集'}><Select mode="multiple" allowClear loading={routes.isPending} options={modelOptions} placeholder="留空表示不限制模型"/></Form.Item>
  <Form.Item label="调度策略" name="strategy"><Select options={[{value:'',label:'跟随路由'},...strategies]}/></Form.Item>
  <div className="form-two"><Form.Item label="实际倍率下限" name="minRate"><InputNumber min={0} max={100000}/></Form.Item><Form.Item label="实际倍率上限" name="maxRate"><InputNumber min={0} max={100000}/></Form.Item></div>
  <div className="form-two"><Form.Item label="每分钟请求上限（RPM）" name="maxRpm" extra="0 表示无限制" rules={[{required:true}]}><InputNumber min={0} max={100000} precision={0}/></Form.Item><Form.Item label="最大并发" name="maxInflight" extra="0 表示无限制" rules={[{required:true}]}><InputNumber min={0} max={1000} precision={0}/></Form.Item></div>
  <div className="form-two"><Form.Item label="终身消费额度（记账单位）" name="budget" extra="预算 0 表示拒绝任何消费，不是不限；留空才是不限"><InputNumber min={0} max={1000000000} precision={6} placeholder="留空不限"/></Form.Item><Form.Item label="单请求费用上限（含尝试）" name="requestBudget" extra="填 0 会让每个请求都超限被拒；留空才是不限"><InputNumber min={0} max={1000000000} precision={6} placeholder="留空不限"/></Form.Item></div>
  <Form.Item label="到期时间（含时区，选填）" name="expiresAt"><Input placeholder="2027-01-01T00:00:00+08:00"/></Form.Item>
  <Alert type="warning" title="费用以上游实报为准" description="图片、音频、文件等输入媒体会原样转发给上游，是否支持由上游决定；要求图片或音频输出的请求暂不支持，付费服务端工具需要单独开启。费用在补账后按上游实报结算。"/>
  <Button block type="primary" htmlType="submit" loading={create.isPending} style={{marginTop:20}}>签发 Key</Button></Form></Drawer>
  <Modal title={(secretKey?secretKey.name+' · ':'')+'密钥'} open={!!secretKey} onCancel={closeSecret} footer={<Button type="primary" onClick={closeSecret}>完成</Button>} destroyOnHidden width={560}>
   {issued?<SecretPanel secret={issued}/>
    :reveal.isPending?<Skeleton active paragraph={{rows:3}}/>
    :unavailable
     ?<Alert type="warning" showIcon title="这个 Key 的密钥找不回来了" description="它签发时还没有保存密钥。轮换会生成一个新密钥（旧密钥立即失效），限额、来源范围和历史记录都不变。" action={<Button danger loading={rotate.isPending} onClick={()=>secretKey&&rotate.mutate(secretKey.id)}>轮换密钥</Button>}/>
     :reveal.data?<SecretPanel secret={reveal.data.secret}/>
     :<Alert type="error" showIcon title="读取密钥失败" description={reveal.error?.message}/>}
  </Modal></>;
}
