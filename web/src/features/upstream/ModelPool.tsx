import {useState} from 'react';
import {Link} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Form,InputNumber,Select,Space,Switch,Table,Tag} from 'antd';
import {RadarChartOutlined} from '@ant-design/icons';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,num,protocolOptions,reasonText,strategies,type ModelPoolConfig,type ModelPoolProbe,type ModelPoolStatus} from '../../api';
import ProtocolCapabilities from '../../components/ProtocolCapabilities';
import {poolState} from '../../pool-status';
import {probeFlowLink} from '../../probeFlowText';
import {formatTime} from '../../time';

// Same three-state taxonomy as the model cards: 可用 / 未验证 / 受阻. The mapping
// lives in pool-status so the wording cannot drift between pages again, and an
// unknown backend key must never surface raw English.
export default function ModelPool({tokenId,onDirtyChange}:{tokenId:number;onDirtyChange?:(dirty:boolean)=>void}){
 const client=useQueryClient();const{message,modal}=App.useApp();const[editing,setEditing]=useState(false);
 const key=['model-pool',tokenId];
 const q=useQuery({queryKey:key,queryFn:()=>api<ModelPoolStatus>(`/tokens/${tokenId}/model-pool`),refetchInterval:editing?false:15000});
 const setEdit=(value:boolean)=>{setEditing(value);onDirtyChange?.(value)};
 // A manual reset spends real probe budget, so it asks first, and it only reports
 // the priority window when probing is actually on for this key: a disabled key is
 // skipped outright and an autoProbe=false key only refreshes its catalog.
 const resetProbes=useMutation({mutationFn:()=>api<{reset:number}>(`/tokens/${tokenId}/probe-reset`,{method:'POST'}),onSuccess:r=>{client.invalidateQueries({queryKey:key});client.invalidateQueries({queryKey:['model-pools']});client.invalidateQueries({queryKey:['routes']});const probing=q.data?.config.enabled&&q.data?.config.autoProbe;if(!r.reset)message.warning('没有可重置的探测记录：此 Key 尚未发现模型或未开启自动探测');else if(probing)message.success(`已重置 ${r.reset} 个探测，10 分钟内优先执行`);else message.warning(`已重置 ${r.reset} 个探测记录，但此 Key 未开启自动探测，不会执行探测`);},onError:e=>message.error(e.message)});
 const askReset=()=>modal.confirm({title:'重新探测此 Key 的全部模型？',content:'会立即消耗真实探测预算：常规复测与恢复探测共用同源分钟间隔与每小时 30 次上限；每日次数上限已取消，频率才是约束。',okText:'开始重新探测',cancelText:'取消',onOk:()=>resetProbes.mutate()});
const save=useMutation({mutationFn:(v:ModelPoolConfig)=>api<ModelPoolStatus>(`/tokens/${tokenId}/model-pool`,{method:'PUT',body:JSON.stringify(v)}),onSuccess:data=>{client.setQueryData(key,data);setEdit(false);client.invalidateQueries({queryKey:['routes']});client.invalidateQueries({queryKey:['model-pools']});message.success('模型池配置已保存');},onError:e=>message.error(e.message)});
 const cfg=q.data?.config;
 // 旧版能力验证（编程工具 / 思考 / 会话续接 / 客户端协议转换）已按新方案停用：
 // 表单不再提供开关，保存时把这些字段写回默认值，正在启用的 Key 会给出提示。
 const legacyVerification=!!cfg&&(cfg.probeProfile==='coding'||cfg.probeReasoning||cfg.probeContinuation||!!cfg.probeClientProtocols?.length);
 // A reset on a source the gateway will never route (site/account/key disabled, or
 // no credential) only clears valid evidence and produces nothing. The backend
 // reports that state so the button can be disabled instead of lying.
 // 关闭真实探测时重置只会清空已有有效路由与证据，不会产生任何探测，所以和关闭
 // 自动维护一样直接禁用按钮，而不是让操作员点完才发现没有执行。
 const resetBlocked=!cfg?'加载中':!cfg.enabled?'未开启自动维护':!q.data?.active?'站点、账号或 Key 已停用，无法探测':!cfg.autoProbe?'真实探测未开启':'';
// 反向入口：/probe-flow?tab=overview&tokenId={token.id}
 return <Card title="此 Key 的自动维护与探测" size="small" extra={<Space><Link to={probeFlowLink({tab:'overview',tokenId})}><Button size="small" icon={<RadarChartOutlined/>}>查看探测流程</Button></Link><Button size="small" loading={resetProbes.isPending} disabled={editing||!!resetBlocked} onClick={askReset} title={resetBlocked||undefined}>重新探测</Button><Button size="small" onClick={()=>q.refetch()} disabled={editing} loading={q.isFetching}>刷新状态</Button></Space>}>
  <Alert type="warning" showIcon title="首次探测逐协议确认；通过后永久有效，不再周期复测" description="每个模型首次接触时，会按选中协议各发一条随机算术的流式请求：答对即为该协议永久可用；端点不存在（404/405）记为“上游未提供”，30 天后自动重试一次。真实请求失败时，网关会记录该协议不可用并自动换其它协议继续本次请求，不额外消耗探测次数。恢复探测仍会消耗余额。"/>
  <Alert type="info" showIcon title="新发现模型默认启用" description="目录刷新保留手动禁用名单；新模型无需额外启用开关。只有开启自动维护与真实探测，才会按所选协议、目录刷新间隔与探测频率执行付费探测；不再设置每日额度，频率就是约束。默认策略下没有探测证据的渠道也会放行，探测结果只影响渠道健康与排序。"/>
  {q.error&&<Alert type="error" title={q.error.message}/>}
  {cfg&&<>
   <Descriptions style={{marginTop:16}} size="small" column={2} items={[
    {key:'enabled',label:'自动维护',children:<Tag color={cfg.enabled?'green':'default'}>{cfg.enabled?'已开启':'已关闭'}</Tag>},
    {key:'quota',label:'今日探测',children:`${cfg.todayProbeRequests} 次`},
    {key:'last',label:'最近目录刷新',children:formatTime(cfg.lastRefresh)},
    {key:'next',label:'下次目录刷新',children:formatTime(cfg.nextRefresh)},
    {key:'error',label:'最近异常',children:cfg.lastError?reasonText(cfg.lastError):'—'},
   ]}/>
   {!editing?<Button style={{margin:'12px 0'}} onClick={()=>setEdit(true)}>设置自动维护与探测</Button>:<Form key={cfg.version} layout="vertical" initialValues={cfg} onFinish={v=>save.mutate({...cfg,...v,probeDailyLimit:0,probeProfile:'basic',probeReasoning:false,probeContinuation:false,probeClientProtocols:[]})} style={{marginTop:16}}>
    <Space wrap><Form.Item name="enabled" label="自动维护模型池" valuePropName="checked"><Switch/></Form.Item><Form.Item name="autoProbe" label="真实探测（消耗余额）" valuePropName="checked"><Switch/></Form.Item></Space>
    <Form.Item name="protocols" label="允许自动发现的协议" extra="首次接触时逐协议探测一次：通过的协议永久有效，未提供的协议 30 天后重试一次。取消勾选可停止探测该协议。" rules={[{required:true,type:'array',min:1}]}><Select mode="multiple" options={protocolOptions}/></Form.Item>
    {legacyVerification&&<Alert style={{marginBottom:16}} type="warning" showIcon title="此 Key 仍在使用旧版能力验证" description="保存后会被关闭：编程工具、思考、会话续接与客户端协议转换不再逐项探测，只保留渠道健康探测；已经产生的证据保留，用于展示与排序。"/>}
     <div className="form-two"><Form.Item name="refreshMinutes" label="目录刷新间隔（分钟）" rules={[{required:true}]}><InputNumber min={5} max={1440} precision={0}/></Form.Item><Form.Item name="probeRatePerMinute" label="探测频率（每分钟，站点级）" extra="0 = 不限（默认）。探测默认没有任何额度上限；只有在这里写正数，才会按每分钟的次数约束"><InputNumber min={0} max={60} precision={0}/></Form.Item></div>
    <div className="form-two"><Form.Item name="probeValidityHours" label="临时失败结果有效期（小时）" extra="只约束暂时失败/重试行的复审节奏；已通过的协议永久有效。" rules={[{required:true}]}><InputNumber min={1} max={168} precision={0}/></Form.Item><Form.Item name="strategy" label="新模型池默认调度策略" rules={[{required:true}]}><Select options={strategies}/></Form.Item></div>
    <Form.Item name="trafficFreshMinutes" label="真实流量新鲜窗口（分钟）" extra="最近这么多分钟内有成功的真实请求，就跳过这次主动探测：真实请求比合成探针更准确，只推迟、流量停了自动恢复。0 = 默认 10 分钟；负数 = 关闭（回到每次都探）；上限 120。"><InputNumber min={-1} max={120} precision={0}/></Form.Item>
    <Space><Button type="primary" htmlType="submit" loading={save.isPending}>保存配置</Button><Button disabled={save.isPending} onClick={()=>setEdit(false)}>取消</Button></Space>
   </Form>}
   <Table<ModelPoolProbe> size="small" rowKey={v=>v.model+':'+v.protocol} style={{marginTop:16}} dataSource={q.data?.probes} scroll={{x:1100}} pagination={{pageSize:10,showSizeChanger:false}} columns={[
    {title:'模型',dataIndex:'model',width:200},
    {title:'协议',dataIndex:'protocol',render:v=>protocolOptions.find(p=>p.value===v)?.label||v},
    {title:'能力证据',width:290,render:(_,v)=><ProtocolCapabilities probe={v} compact/>},
    {title:'通道状态',dataIndex:'routeState',render:v=>{const state=poolState(v);return <Tag color={state.color} title={state.detail}>{state.label}</Tag>;}},
    {title:'最近探测',render:(_,v)=><>{v.status==='passed'?'通过':v.status==='failed'?'失败':v.status==='retry'?'暂时失败':'待探测'}<div className="muted">{formatTime(v.testedAt)}</div></>},
    {title:'结果 / 用量',render:(_,v)=><>{v.httpStatus||'—'} · {v.durationMs} ms<div className="muted">输入 {num(v.input)} / 输出 {num(v.output)}</div>{v.errorCode&&<div>{reasonText(v.errorCode)}</div>}</>},
    {title:'有效至',dataIndex:'validUntil',render:(v:string,row:ModelPoolProbe)=>row.supportStatus==='supported'?'永久（失败即切换）':formatTime(v)},
   ]} expandable={{expandedRowRender:v=><><ProtocolCapabilities probe={v}/><Descriptions size="small" column={1} items={[{key:'id',label:'上游请求 ID',children:v.upstreamRequestId||'—'},{key:'client',label:'上游关联 ID',children:v.upstreamClientRequestId||'—'},{key:'next',label:'基础对话计划复测',children:formatTime(v.nextAt)}]}/></>}}/>
  </>}
 </Card>;
}
