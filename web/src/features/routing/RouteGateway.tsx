import {useEffect,useState} from 'react';
import {Alert,App,Button,Card,Form,Input,InputNumber,Select,Space,Table,Tag,Switch,Modal} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,money,protocolOptions,reasonText,strategies,type Route,type KeyPolicy,type GatewayDecision,type RouteGatewaySettings,type GatewayCandidate} from '../../api';
import {formatTime,inputTime,toApiTime} from '../../time';
export function DecisionTable({decision,selectedId}:{decision?:GatewayDecision;selectedId?:number}){
 const capabilityNames:Record<string,string>={basic:'基础对话',streaming:'流式',tools:'工具调用',tool_roundtrip:'工具闭环',streaming_tools:'流式工具',reasoning:'思考内容',streaming_reasoning:'流式思考',reasoning_tools:'思考工具闭环',continuation:'会话续接'};
 return <>{!!decision?.requiredCapabilities?.length&&<Space wrap style={{marginBottom:8}}><span className="muted">本次需要</span>{decision.requiredCapabilities.map(v=><Tag key={v}>{capabilityNames[v]||v}</Tag>)}</Space>}<Table<GatewayCandidate> rowKey={v=>v.channel.id!} rowClassName={v=>v.channel.id===selectedId?'route-predicted-row':''} size="small" pagination={false} dataSource={decision?.candidates||[]} scroll={{x:1100}} columns={[
 {title:'优先级 / 顺序',render:(_,v)=><>{v.channel.priority}<div className="muted">第 {(v.channel.position??0)+1} 位{v.pinned?' · 会话来源固定':v.channel.id===selectedId?' · 预计选择':''}</div></>},
 {title:'站点 / 账号 / Key',render:(_,v)=><>{v.channel.siteName} / {v.channel.accountName}<div className="muted">{v.channel.tokenName} · {v.channel.upstreamModel}</div></>},
 {title:'资格 / 原因',render:(_,v)=><><Tag color={v.eligible?'green':'default'}>{v.eligible?'可参与':'排除'}</Tag>{reasonText(v.reason)}</>},
 {title:'上游协议 / 权重',render:(_,v)=><>{v.upstreamProtocol||'—'} {v.upstreamProtocol&&<Tag color={v.conversion?'orange':'blue'}>{v.conversion?'兼容转换':'原生优先'}</Tag>}<div className="muted">权重 {v.settings.weight}</div></>},{title:'实际倍率',render:(_,v)=>v.tokenSettings.effectiveRate??'未知'},
 {title:'估算上限',render:(_,v)=>money(v.expectedMicro)},
 {title:'成功率 / 样本',render:(_,v)=><>{(v.successRate*100).toFixed(1)}% / {v.samples}<div className="muted">含冷启动先验</div></>},
 {title:'评分 / 负载',render:(_,v)=><>{v.score.toFixed(3)} / {v.inflight}<div className="muted">{v.cooldownUntil?formatTime(v.cooldownUntil):''}</div></>} ]}/></>;
}
export default function RouteGateway({route,onDirtyChange,showPreview=true}:{route:Route;onDirtyChange?:(dirty:boolean)=>void;showPreview?:boolean}){
 const[form]=Form.useForm();const[previewForm]=Form.useForm();const{message}=App.useApp();const client=useQueryClient();const[decision,setDecision]=useState<GatewayDecision>();const[selected,setSelected]=useState<GatewayCandidate|null>();const[dirty,setDirty]=useState(false);
 const[draftRoute,setDraftRoute]=useState(route);
 const q=useQuery({queryKey:['route-gateway',route.id],queryFn:()=>api<RouteGatewaySettings>('/routes/'+route.id+'/gateway')});
 const[conflict,setConflict]=useState(false);
 useEffect(()=>{onDirtyChange?.(dirty)},[dirty,onDirtyChange]);
 useEffect(()=>{if(!dirty)setDraftRoute(route)},[route,dirty]);
 const reload=()=>Modal.confirm({title:'载入最新配置并替换草稿？',content:'当前调度草稿将被最新保存版本替换。',onOk:async()=>{const result=await q.refetch();if(result.error){message.error(result.error.message);return}setDirty(false);setConflict(false);setDecision(undefined);client.invalidateQueries({queryKey:['routes']});}});
 const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<KeyPolicy[]>('/downstream-keys')});
 useEffect(()=>{if(q.data&&!dirty)form.setFieldsValue({...q.data,channels:q.data.channels.map(c=>({...c,protocols:c.protocols?.length?c.protocols:[c.protocol],inputPrice:c.inputPriceMicro==null?null:c.inputPriceMicro/1e6,outputPrice:c.outputPriceMicro==null?null:c.outputPriceMicro/1e6,cacheReadPrice:c.cacheReadPriceMicro==null?null:c.cacheReadPriceMicro/1e6,cacheWritePrice:c.cacheWritePriceMicro==null?null:c.cacheWritePriceMicro/1e6,priceValidUntil:inputTime(c.priceValidUntil)}))})},[q.data,form,dirty]);
 // 表单里显示的是人写的 `2027-01-01 00:00:00`，提交前统一转回 RFC3339；转换失败直接抛错，
 // 由 onError 弹出提示并阻止保存。
 const save=useMutation({mutationFn:(v:Omit<RouteGatewaySettings,"channels">&{channels:(Record<string,unknown>&{channelId:number})[]})=>{
 const channels=v.channels.map(c=>{const result:Record<string,unknown>={channelId:c.channelId,protocol:(c.protocols as string[])?.[0]||'chat',protocols:c.protocols,weight:c.weight,priceValidUntil:toApiTime(c.priceValidUntil as string|undefined),priceSource:'manual_final'};for(const name of ['input','output','cacheRead','cacheWrite'])result[name+'PriceMicro']=c[name+'Price']==null?null:Math.round(Number(c[name+'Price'])*1e6);return result});
 return api<RouteGatewaySettings>('/routes/'+route.id+'/gateway',{method:'PUT',body:JSON.stringify({...v,channels})});},onSuccess:v=>{setDirty(false);client.setQueryData(['route-gateway',route.id],v);client.invalidateQueries({queryKey:['routes']});client.invalidateQueries({queryKey:['decision']});setDecision(undefined);message.success('调度配置已保存');},onError:e=>{if(e.message.includes('其他页面'))setConflict(true);message.error(e.message)}});
 const preview=useMutation({mutationFn:(v:unknown)=>api<{decision:GatewayDecision;selected:GatewayCandidate|null}>('/routes/'+route.id+'/gateway-preview',{method:'POST',body:JSON.stringify(v)}),onSuccess:v=>{setDecision(v.decision);setSelected(v.selected)},onError:e=>message.error(e.message)});
 return <Space orientation="vertical" size={20} style={{width:'100%'}}>
 <Alert showIcon type="info" title="余额调度 · 协议适配" description="所有策略先按优先级分层，再在当前可用层调度。均衡与轮询按站点 → 账号 → Key 分配；原生协议优先。跨协议需有对应验证证据；状态会话始终绑定原站点、账号及Key。"/>
 {conflict&&<Alert type="warning" showIcon title="保存冲突，草稿已保留" action={<Button size="small" onClick={reload}>加载最新版本</Button>}/>}
 {dirty&&<Alert type="info" title="有未保存的修改；下方预演仍使用服务端已保存配置。"/>}
 {q.error&&<Alert type="error" title={q.error.message}/>}
 <Form form={form} disabled={save.isPending} layout="vertical" onValuesChange={()=>setDirty(true)} onFinish={v=>save.mutate(v)}><Form.Item name="version" hidden><InputNumber/></Form.Item><Space wrap><Form.Item name="allowConversion" label="允许已验证的跨协议转换" valuePropName="checked"><Switch/></Form.Item><Form.Item name="allowContinuation" label="允许 Responses 会话续接（仅原生来源）" valuePropName="checked"><Switch/></Form.Item></Space>
 <Form.Item name="maxContextTokens" label="会话续接上下文预算（Token）" extra="跨轮累计的保守估算；超过预算后明确拒绝，不切换到其他Key。"><InputNumber min={100000} max={20000000} step={100000} style={{width:'100%'}}/></Form.Item>
 <div className="form-two"><Form.Item label="默认调度策略" name="strategy" rules={[{required:true}]}><Select options={strategies}/></Form.Item><Form.Item label="最多尝试次数（含首次）" name="maxAttempts" rules={[{required:true}]}><InputNumber min={1} max={10}/></Form.Item></div>
 <Form.Item label="整个请求最长时间（秒）" name="timeoutSeconds" rules={[{required:true}]}><InputNumber min={10} max={1800}/></Form.Item>
 <Form.List name="channels">{fields=>fields.map(({key,name,...rest})=>{const id=form.getFieldValue(['channels',name,'channelId']);const c=draftRoute.channels.find(c=>c.id===id);return <Card key={key} size="small" style={{marginBottom:16}} title={c?c.siteName+' / '+c.accountName+' / '+c.tokenName:'候选 #'+id} extra={<Tag>{c?.upstreamModel}</Tag>}>
 <Form.Item {...rest} name={[name,'channelId']} hidden><InputNumber/></Form.Item>
 <div className="form-two"><Form.Item {...rest} name={[name,'protocols']} label="已验证支持的协议" rules={[{required:true,type:'array',min:1}]}><Select disabled={route.managed} mode="multiple" options={protocolOptions}/></Form.Item><Form.Item {...rest} name={[name,'weight']} label="均衡权重" rules={[{required:true}]}><InputNumber min={0.01} max={100}/></Form.Item></div>
 <div className="form-two">{[['input','普通输入'],['output','输出'],['cacheRead','缓存读'],['cacheWrite','缓存写']].map(([field,label])=><Form.Item {...rest} key={field} name={[name,field+'Price']} label={label+'最终价 / 百万 Token'}><InputNumber min={0} max={1000000000} precision={6} placeholder="留空表示未知"/></Form.Item>)}</div>
 <Form.Item {...rest} name={[name,'priceValidUntil']} label="价格有效期（未来 30 天内，含时区）"><Input placeholder={inputTime(Date.now()+86400000)}/></Form.Item></Card>})}</Form.List>
 <Alert type="warning" title="价格必须是统一记账单位的最终单价" description="已包含上游倍率和换算，不会再次相乘。未知费用不能用于额度保证或成本优先；估算只是本地保护，不代替上游账单。成本优先要求已知价格及平滑成功率至少 90%。"/>
 <Button type="primary" htmlType="submit" loading={save.isPending} disabled={conflict||!q.data} style={{marginTop:16}}>保存调度配置</Button></Form>
 {showPreview&&<Card title="按下游 Key 预演"><Form form={previewForm} layout="vertical" initialValues={{protocol:'chat',input:4096,output:4096}} onFinish={v=>preview.mutate(v)}><div className="form-two"><Form.Item label="分发 Key" name="keyId" rules={[{required:true}]}><Select options={keys.data?.filter(k=>k.enabled&&!k.revoked).map(k=>({value:k.id,label:k.name}))}/></Form.Item><Form.Item label="客户端协议" name="protocol" rules={[{required:true}]}><Select options={protocolOptions}/></Form.Item></div><Space wrap><Form.Item label="估计输入 Token" name="input"><InputNumber min={0} max={20000000}/></Form.Item><Form.Item label="最大输出 Token" name="output"><InputNumber min={1} max={1000000}/></Form.Item><Button htmlType="submit" loading={preview.isPending}>按已保存配置预演</Button></Space></Form>
 {decision&&<><Alert type={selected?'success':'warning'} title={selected?'预计选择：'+selected.channel.siteName+' / '+selected.channel.accountName+' / '+selected.channel.tokenName:'当前没有可选择候选'}/><DecisionTable decision={decision}/></>}</Card>}
 </Space>;
}
