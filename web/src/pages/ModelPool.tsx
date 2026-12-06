import {useState} from 'react';
import {Link} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Form,InputNumber,Select,Space,Switch,Table,Tag} from 'antd';
import {RadarChartOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,num,protocolOptions,reasonText,strategies,type ModelPoolConfig,type ModelPoolProbe,type ModelPoolStatus} from '../api';
import ProtocolCapabilities from '../components/ProtocolCapabilities';
import {poolState} from '../pool-status';
import {probeFlowLink} from '../probeFlowText';

// Same three-state taxonomy as the model cards: 可用 / 未验证 / 受阻. The mapping
// lives in pool-status so the wording cannot drift between pages again, and an
// unknown backend key must never surface raw English.
const stamp=(v:string)=>v?new Date(v).toLocaleString():'—';
export default function ModelPool({tokenId,onDirtyChange}:{tokenId:number;onDirtyChange?:(dirty:boolean)=>void}){
 const client=useQueryClient();const{message,modal}=App.useApp();const[editing,setEditing]=useState(false);
 const key=['model-pool',tokenId];
 const q=useQuery({queryKey:key,queryFn:()=>api<ModelPoolStatus>(`/tokens/${tokenId}/model-pool`),refetchInterval:editing?false:15000});
 const setEdit=(value:boolean)=>{setEditing(value);onDirtyChange?.(value)};
 // A manual reset spends real probe budget, so it asks first, and it only reports
 // the priority window when probing is actually on for this key: a disabled key is
 // skipped outright and an autoProbe=false key only refreshes its catalog.
 const resetProbes=useMutation({mutationFn:()=>api<{reset:number}>(`/tokens/${tokenId}/probe-reset`,{method:'POST'}),onSuccess:r=>{client.invalidateQueries({queryKey:key});client.invalidateQueries({queryKey:['model-pools']});client.invalidateQueries({queryKey:['routes']});const probing=q.data?.config.enabled&&q.data?.config.autoProbe;if(!r.reset)message.warning('没有可重置的探测记录：此 Key 尚未发现模型或未开启自动探测');else if(probing)message.success(`已重置 ${r.reset} 个探测，10 分钟内优先执行`);else message.warning(`已重置 ${r.reset} 个探测记录，但此 Key 未开启自动探测，不会执行探测`);},onError:e=>message.error(e.message)});
 const askReset=()=>modal.confirm({title:'重新探测此 Key 的全部模型？',content:'会立即消耗真实探测预算：常规复测、恢复与高级验证共用同源分钟间隔、每小时 30 次及每日次数上限。',okText:'开始重新探测',cancelText:'取消',onOk:()=>resetProbes.mutate()});
const save=useMutation({mutationFn:(v:ModelPoolConfig)=>api<ModelPoolStatus>(`/tokens/${tokenId}/model-pool`,{method:'PUT',body:JSON.stringify(v)}),onSuccess:data=>{client.setQueryData(key,data);setEdit(false);client.invalidateQueries({queryKey:['routes']});client.invalidateQueries({queryKey:['model-pools']});message.success('模型池配置已保存');},onError:e=>message.error(e.message)});
 const cfg=q.data?.config;
 // A reset on a source the gateway will never route (site/account/key disabled, or
 // no credential) only clears valid evidence and produces nothing. The backend
 // reports that state so the button can be disabled instead of lying.
 // 关闭真实探测时重置只会清空已有有效路由与证据，不会产生任何探测，所以和关闭
 // 自动维护一样直接禁用按钮，而不是让操作员点完才发现没有执行。
 const resetBlocked=!cfg?'加载中':!cfg.enabled?'未开启自动维护':!q.data?.active?'站点、账号或 Key 已停用，无法探测':!cfg.autoProbe?'真实探测未开启':'';
// 反向入口：/probe-flow?tab=overview&tokenId={token.id}
 return <Card title="此 Key 的自动维护与探测" size="small" extra={<Space><Link to={probeFlowLink({tab:'overview',tokenId})}><Button size="small" icon={<RadarChartOutlined/>}>查看探测流程</Button></Link><Button size="small" loading={resetProbes.isPending} disabled={editing||!!resetBlocked} onClick={askReset} title={resetBlocked||undefined}>重新探测</Button><Button size="small" onClick={()=>q.refetch()} disabled={editing} loading={q.isFetching}>刷新状态</Button></Space>}>
  <Alert type="warning" showIcon title="基础对话通过不代表编程工具或完整客户端兼容；真实验证会消耗余额" description="开启真实探测后也会在冷却结束后执行受限恢复验证，成功后才重新参与路由。基础探测最多输出 32 Token；编程验证每项最多输出 256 Token，工具调用与回传分次执行。常规复测、恢复和高级验证共用同源分钟间隔、每小时30次及每日次数上限；新导入Key的首次探测使用独立一次性队列。"/>
  <Alert type="info" showIcon title="新发现模型默认启用" description="目录刷新保留手动禁用名单；新模型无需额外启用开关。只有开启自动维护与真实探测，才会按所选协议、间隔和次数上限执行付费探测；进入模型池仍需满足有效探测等条件。"/>
  {q.error&&<Alert type="error" title={q.error.message}/>}
  {cfg&&<>
   <Descriptions style={{marginTop:16}} size="small" column={2} items={[
    {key:'enabled',label:'自动维护',children:<Tag color={cfg.enabled?'green':'default'}>{cfg.enabled?'已开启':'已关闭'}</Tag>},
    {key:'quota',label:'今日探测',children:`${cfg.todayProbeRequests} / ${cfg.probeDailyLimit}`},
    {key:'last',label:'最近目录刷新',children:stamp(cfg.lastRefresh)},
    {key:'next',label:'下次目录刷新',children:stamp(cfg.nextRefresh)},
    {key:'error',label:'最近异常',children:cfg.lastError?reasonText(cfg.lastError):'—'},
   ]}/>
   {!editing?<Button style={{margin:'12px 0'}} onClick={()=>setEdit(true)}>设置自动维护与探测</Button>:<Form key={cfg.version} layout="vertical" initialValues={{...cfg,probeProfile:cfg.probeProfile||'basic',probeClientProtocols:cfg.probeClientProtocols||[]}} onFinish={v=>save.mutate({...cfg,...v})} style={{marginTop:16}}>
    <Space wrap><Form.Item name="enabled" label="自动维护模型池" valuePropName="checked"><Switch/></Form.Item><Form.Item name="autoProbe" label="真实探测（消耗余额）" valuePropName="checked"><Switch/></Form.Item></Space>
    <Form.Item name="protocols" label="需要验证的协议" rules={[{required:true,type:'array',min:1}]}><Select mode="multiple" options={protocolOptions}/></Form.Item>
    <Form.Item name="probeProfile" label="验证范围" extra="编程验证逐项验证流式、工具调用、工具回传和流式工具；不会一次并发发送。"><Select options={[{value:'basic',label:'基础对话（保留现有低成本探测）'},{value:'coding',label:'编程工具验证（增加付费请求）'}]}/></Form.Item>
    <Form.Item name="probeReasoning" label="额外验证可见思考、流式思考与思考工具闭环（增加付费请求）" valuePropName="checked" extra="仅编程验证生效。每条非Gemini协议链额外四次请求，含工具生成与回传两次独立访问；实际返回明文思考并完成闭环才通过。仅固定测试上下文加密暂存30分钟，成功即清理，不保存业务思考正文。"><Switch/></Form.Item>
    <Form.Item name="probeContinuation" label="额外验证 Responses 会话续接（增加付费请求）" valuePropName="checked" extra="仅编程验证、原生 Responses 生效。分两次访问验证记忆与续接，计入同源限速和每日次数；通过后仍须在模型入口开启会话续接。"><Switch/></Form.Item>
    <Form.Item name="probeClientProtocols" label="额外验证的客户端协议" extra="仅编程验证使用。留空只验证原生链路；选择后增加客户端→上游→客户端的转换链验证，按所选上游协议逐项消耗次数。"><Select mode="multiple" allowClear options={protocolOptions}/></Form.Item>
    <div className="form-two"><Form.Item name="refreshMinutes" label="目录刷新间隔（分钟）" rules={[{required:true}]}><InputNumber min={5} max={1440} precision={0}/></Form.Item><Form.Item name="probeDailyLimit" label="每日真实探测次数上限" rules={[{required:true}]}><InputNumber min={1} max={100} precision={0}/></Form.Item></div>
    <div className="form-two"><Form.Item name="probeValidityHours" label="通过结果有效期（小时）" rules={[{required:true}]}><InputNumber min={1} max={168} precision={0}/></Form.Item><Form.Item name="strategy" label="新模型池默认调度策略" rules={[{required:true}]}><Select options={strategies}/></Form.Item></div>
    <Space><Button type="primary" htmlType="submit" loading={save.isPending}>保存配置</Button><Button disabled={save.isPending} onClick={()=>setEdit(false)}>取消</Button></Space>
   </Form>}
   <Table<ModelPoolProbe> size="small" rowKey={v=>v.model+':'+v.protocol} style={{marginTop:16}} dataSource={q.data?.probes} scroll={{x:1100}} pagination={{pageSize:10,showSizeChanger:false}} columns={[
    {title:'模型',dataIndex:'model',width:200},
    {title:'协议',dataIndex:'protocol',render:v=>protocolOptions.find(p=>p.value===v)?.label||v},
    {title:'能力验证',width:290,render:(_,v)=><ProtocolCapabilities probe={v} compact/>},
    {title:'通道状态',dataIndex:'routeState',render:v=>{const state=poolState(v);return <Tag color={state.color} title={state.detail}>{state.label}</Tag>;}},
    {title:'最近探测',render:(_,v)=><>{v.status==='passed'?'通过':v.status==='failed'?'失败':v.status==='retry'?'暂时失败':'待探测'}<div className="muted">{stamp(v.testedAt)}</div></>},
    {title:'结果 / 用量',render:(_,v)=><>{v.httpStatus||'—'} · {v.durationMs} ms<div className="muted">输入 {num(v.input)} / 输出 {num(v.output)}</div>{v.errorCode&&<div>{reasonText(v.errorCode)}</div>}</>},
    {title:'有效至',dataIndex:'validUntil',render:stamp},
   ]} expandable={{expandedRowRender:v=><><ProtocolCapabilities probe={v}/><Descriptions size="small" column={1} items={[{key:'id',label:'上游请求 ID',children:v.upstreamRequestId||'—'},{key:'client',label:'上游关联 ID',children:v.upstreamClientRequestId||'—'},{key:'next',label:'基础对话计划复测',children:stamp(v.nextAt)}]}/></>}}/>
  </>}
 </Card>;
}
