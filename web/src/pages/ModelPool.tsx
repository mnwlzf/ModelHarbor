import {useState} from 'react';
import {Alert,App,Button,Card,Descriptions,Form,InputNumber,Select,Space,Switch,Table,Tag} from 'antd';
import {useMutation,useQuery,useQueryClient} from '@tanstack/react-query';
import {api,num,protocolOptions,reasonText,strategies,type ModelPoolConfig,type ModelPoolProbe,type ModelPoolStatus} from '../api';

const states:Record<string,string>={ready:'已进入模型池',source_disabled:'站点 / 账号 / Key 已停用',pool_disabled:'自动维护已关闭',model_disabled:'模型已排除',model_missing:'上游已下架',probe_required:'等待探测 / 复测',protocol_disabled:'协议未选中',name_conflict:'与人工路由或归档名称冲突',route_disabled:'模型入口已停用'};
const stamp=(v:string)=>v?new Date(v).toLocaleString():'—';
export default function ModelPool({tokenId}:{tokenId:number}){
 const client=useQueryClient();const{message}=App.useApp();const[editing,setEditing]=useState(false);
 const key=['model-pool',tokenId];
 const q=useQuery({queryKey:key,queryFn:()=>api<ModelPoolStatus>(`/tokens/${tokenId}/model-pool`),refetchInterval:editing?false:15000});
 const save=useMutation({mutationFn:(v:ModelPoolConfig)=>api<ModelPoolStatus>(`/tokens/${tokenId}/model-pool`,{method:'PUT',body:JSON.stringify(v)}),onSuccess:data=>{client.setQueryData(key,data);setEditing(false);client.invalidateQueries({queryKey:['routes']});message.success('模型池配置已保存');},onError:e=>message.error(e.message)});
 const cfg=q.data?.config;
 return <Card title="自动模型池" style={{marginTop:20}} extra={<Button onClick={()=>q.refetch()} disabled={editing} loading={q.isFetching}>刷新状态</Button>}>
  <Alert type="info" showIcon title="每个 Key 独立发现模型，同名模型自动汇聚多个 Key" description="开启自动维护后定期读取此 Key 的模型列表；开启真实探测后，逐模型、逐协议发送小型文本请求，通过后进入同名模型通道池。人工禁用模型始终保留；目录失败保留旧状态，探测过期需要复测。"/>
  <Alert style={{marginTop:12}} type="warning" showIcon title="真实探测会消耗上游余额，默认关闭" description="仅余额类型且计费确认有效的 Key 可探测。每次输出上限 32 Token；同站点至少间隔约 1 分钟、每小时最多 30 次目录与探测请求，异常退避。每日次数按 UTC 日重置；次数限制并非金额上限。探测仅验证最小文本请求。"/>
  {q.error&&<Alert type="error" title={q.error.message}/>}
  {cfg&&<>
   <Descriptions style={{marginTop:16}} size="small" column={2} items={[
    {key:'enabled',label:'自动维护',children:<Tag color={cfg.enabled?'green':'default'}>{cfg.enabled?'已开启':'已关闭'}</Tag>},
    {key:'quota',label:'今日探测',children:`${cfg.todayProbeRequests} / ${cfg.probeDailyLimit}`},
    {key:'last',label:'最近目录刷新',children:stamp(cfg.lastRefresh)},
    {key:'next',label:'下次目录刷新',children:stamp(cfg.nextRefresh)},
    {key:'error',label:'最近异常',children:cfg.lastError?reasonText(cfg.lastError):'—'},
   ]}/>
   {!editing?<Button style={{margin:'12px 0'}} onClick={()=>setEditing(true)}>设置自动维护与探测</Button>:<Form key={cfg.version} layout="vertical" initialValues={cfg} onFinish={v=>save.mutate({...cfg,...v})} style={{marginTop:16}}>
    <Space wrap><Form.Item name="enabled" label="自动维护模型池" valuePropName="checked"><Switch/></Form.Item><Form.Item name="autoProbe" label="真实探测（消耗余额）" valuePropName="checked"><Switch/></Form.Item><Form.Item name="enableNew" label="新模型自动进入待探测队列" valuePropName="checked"><Switch/></Form.Item></Space>
    <Form.Item name="protocols" label="需要验证的协议" rules={[{required:true,type:'array',min:1}]}><Select mode="multiple" options={protocolOptions}/></Form.Item>
    <div className="form-two"><Form.Item name="refreshMinutes" label="目录刷新间隔（分钟）" rules={[{required:true}]}><InputNumber min={5} max={1440} precision={0}/></Form.Item><Form.Item name="probeDailyLimit" label="每日真实探测次数上限" rules={[{required:true}]}><InputNumber min={1} max={100} precision={0}/></Form.Item></div>
    <div className="form-two"><Form.Item name="probeValidityHours" label="通过结果有效期（小时）" rules={[{required:true}]}><InputNumber min={1} max={168} precision={0}/></Form.Item><Form.Item name="strategy" label="新模型池默认调度策略" rules={[{required:true}]}><Select options={strategies}/></Form.Item></div>
    <Space><Button type="primary" htmlType="submit" loading={save.isPending}>保存配置</Button><Button disabled={save.isPending} onClick={()=>setEditing(false)}>取消</Button></Space>
   </Form>}
   <Table<ModelPoolProbe> size="small" rowKey={v=>v.model+':'+v.protocol} style={{marginTop:16}} dataSource={q.data?.probes} scroll={{x:1100}} pagination={{pageSize:10,showSizeChanger:false}} columns={[
    {title:'模型',dataIndex:'model',width:200},
    {title:'协议',dataIndex:'protocol',render:v=>protocolOptions.find(p=>p.value===v)?.label||v},
    {title:'通道状态',dataIndex:'routeState',render:v=><Tag color={v==='ready'?'green':v==='name_conflict'?'red':'orange'}>{states[v]||v}</Tag>},
    {title:'最近探测',render:(_,v)=><>{v.status==='passed'?'通过':v.status==='failed'?'失败':v.status==='retry'?'暂时失败':'待探测'}<div className="muted">{stamp(v.testedAt)}</div></>},
    {title:'结果 / 用量',render:(_,v)=><>{v.httpStatus||'—'} · {v.durationMs} ms<div className="muted">输入 {num(v.input)} / 输出 {num(v.output)}</div>{v.errorCode&&<div>{reasonText(v.errorCode)}</div>}</>},
    {title:'有效至',dataIndex:'validUntil',render:stamp},
   ]} expandable={{expandedRowRender:v=><Descriptions size="small" column={1} items={[{key:'id',label:'上游请求 ID',children:v.upstreamRequestId||'—'},{key:'client',label:'上游关联 ID',children:v.upstreamClientRequestId||'—'},{key:'next',label:'计划复测',children:stamp(v.nextAt)}]}/>}}/>
  </>}
 </Card>;
}
