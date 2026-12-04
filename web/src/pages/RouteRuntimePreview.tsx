import {useEffect,useState} from 'react';
import {Alert,Button,Card,Descriptions,Form,InputNumber,Select,Space,Tag,Switch} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {Link} from 'react-router-dom';
import {api,money,protocolOptions,strategies,type GatewayCandidate,type GatewayDecision,type KeyPolicy,type Route} from '../api';
import {DecisionTable} from './RouteGateway';

type Preview={decision:GatewayDecision;selected:GatewayCandidate|null};
export default function RouteRuntimePreview({route,healthRevision=0}:{route:Route;healthRevision?:number}){
 const[form]=Form.useForm();const[result,setResult]=useState<Preview>();const client=useQueryClient();
 const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<KeyPolicy[]>('/downstream-keys')});
 const run=useMutation({mutationFn:(v:unknown)=>api<Preview>('/routes/'+route.id+'/gateway-preview',{method:'POST',body:JSON.stringify(v)}),onSuccess:setResult});
 useEffect(()=>{setResult(undefined);run.reset();const old:number[]=form.getFieldValue('excludedChannelIds')||[];form.setFieldValue('excludedChannelIds',old.filter(id=>route.channels.some(c=>c.id===id)))},[route.id,route.version,healthRevision]);
 const visible=result?.decision.routeVersion===route.version?result:undefined;
 const candidate=visible?.selected;const d=visible?.decision;
 const activeTier=candidate?.channel.priority;
 return <Card className="route-runtime-preview" title={<Space wrap><span>实际选路预演</span><Tag>配置 v{route.version}</Tag></Space>} extra={<Link to="/keys">管理分发 Key</Link>}>
  <p className="muted">先按原生 / 安全转换分级，再检查来源、倍率、预算、冷却与并发。预演可检查所选能力的证据，不调用模型；真实请求中的额外字段仍需在执行时校验。</p>
  <Form form={form} layout="vertical" initialValues={{protocol:'chat',input:4096,output:4096,excludedChannelIds:[]}} onFinish={v=>run.mutate(v)}>
 <div className="route-preview-fields"><Form.Item name="keyId" label="分发 Key" rules={[{required:true,message:'请选择用于验证权限的分发 Key'}]}><Select showSearch optionFilterProp="label" loading={keys.isPending} placeholder="选择项目或工具使用的 Key" options={keys.data?.map(k=>({value:k.id,label:k.name+(k.revoked?'（已吊销）':!k.enabled?'（已停用）':k.expiresAt&&new Date(k.expiresAt)<=new Date()?'（已过期）':'')+(!(k.routeIds.includes(route.id)||k.followModelPool&&route.managed)?' · 未授权此路由':'')}))}/></Form.Item>
   <Form.Item name="protocol" label="客户端协议" rules={[{required:true}]}><Select options={protocolOptions}/></Form.Item>
   <Form.Item name="input" label="预计输入 Token" rules={[{required:true}]}><InputNumber min={0} max={20000000}/></Form.Item><Form.Item name="output" label="最大输出 Token" rules={[{required:true}]}><InputNumber min={1} max={1000000}/></Form.Item></div>
   <Form.Item name="excludedChannelIds" label="模拟已尝试或不可用的候选（可选）"><Select mode="multiple" allowClear placeholder="检查原候选不可用时会切向哪里" options={route.channels.map(c=>({value:c.id,label:c.siteName+' / '+c.accountName+' / '+c.tokenName+' · '+c.upstreamModel}))}/></Form.Item>
   <Space wrap><Form.Item name="stream" label="需要流式" valuePropName="checked"><Switch/></Form.Item><Form.Item name="tools" label="需要函数工具闭环" valuePropName="checked"><Switch/></Form.Item><Form.Item name="reasoning" label="请求含可见思考" valuePropName="checked"><Switch/></Form.Item></Space>
   <Space wrap><Button type="primary" htmlType="submit" loading={run.isPending}>运行选路预演</Button><span className="muted">原生优先，其次兼容转换；同级内数字越小优先级越高。</span></Space>
  </Form>
  {(keys.error||run.error)&&<Alert style={{marginTop:16}} type="error" showIcon title={(keys.error||run.error)?.message}/>}
  {result&&result.decision.routeVersion!==route.version&&<Alert style={{marginTop:16}} type="warning" title="配置版本已变化，请刷新路由后重新预演" action={<Button onClick={()=>client.invalidateQueries({queryKey:['routes']})}>刷新路由</Button>}/>}
  {keys.data?.length===0&&<Alert style={{marginTop:16}} type="info" title="先在分发 Key 页面创建项目凭证，再验证权限和选路。"/>}
  {d&&<Space orientation="vertical" size={14} style={{width:'100%',marginTop:20}}>
   <Alert showIcon type={candidate?'success':'warning'} title={candidate?'预计选择：'+candidate.channel.siteName+' / '+candidate.channel.accountName+' / '+candidate.channel.tokenName:'没有满足条件的候选'} description={candidate?'实际模型 '+candidate.channel.upstreamModel+'；优先级层 '+activeTier+'。模拟选择不保证未来请求的即时健康与容量。':'请查看下表每条候选的排除原因。备用候选也不能突破 Key 的来源、倍率或预算限制。'}/>
   <Descriptions size="small" column={{xs:1,sm:2,lg:4}} items={[{key:'strategy',label:'实际策略',children:strategies.find(v=>v.value===d.strategy)?.label||d.strategy},{key:'version',label:'配置版本',children:'v'+d.routeVersion},{key:'eligible',label:'合格候选',children:d.candidates.filter(c=>c.eligible).length+' / '+d.candidates.length},{key:'cost',label:'预计费用上限',children:candidate?money(candidate.expectedMicro):'—'}]}/>
   <DecisionTable decision={d} selectedId={candidate?.channel.id}/>
   <span className="muted">预演时间：{new Date(d.capturedAt).toLocaleString()}。修改路由后结果会清除，需要重新预演。</span>
  </Space>}
 </Card>;
}
