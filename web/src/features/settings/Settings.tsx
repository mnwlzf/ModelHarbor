import {useEffect,useState} from 'react';
import {useSearchParams} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Empty,Radio,Select,Skeleton,Space,Table,type TableColumnsType,Tabs,Tag} from 'antd';
import {ReloadOutlined} from '@ant-design/icons';
import {useQuery,useQueryClient} from '@tanstack/react-query';
import {api,type GatewaySettings,type SchedulerStatus,type SchedulerTask} from '../../api';
import {formatDuration,formatTime} from '../../time';
import {refreshEvery,updatedLabel} from '../../refresh';

// 全局设置：只放「改了会影响全站」的开关。页签状态放 ?tab= 里，
// 因为运维会把链接直接发给同事（和 ProbeFlow/Logs 的约定一致），刷新不能丢。
const tabOf=(raw:string|null)=>raw==='scheduler'?'scheduler':'gate';

// 软熔断的五档。后端存的是 Go duration（"1h0m0s"），界面只给这五档；
// 手工改过配置的其它值原样回显，绝不悄悄改成最近的一档——那等于改配置。
const ttlOptions=[
 {value:'15m',label:'15 分钟',seconds:900,go:'15m0s'},
 {value:'30m',label:'30 分钟',seconds:1800,go:'30m0s'},
 {value:'1h',label:'1 小时',seconds:3600,go:'1h0m0s'},
 {value:'6h',label:'6 小时',seconds:21600,go:'6h0m0s'},
 {value:'24h',label:'24 小时',seconds:86400,go:'24h0m0s'},
];
const ttlSeconds=(raw:string)=>{
 const match=/^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+(?:\.\d+)?)s)?$/.exec((raw||'').trim());
 if(!match||(!match[1]&&!match[2]&&!match[3]))return null;
 return Number(match[1]||0)*3600+Number(match[2]||0)*60+Math.round(Number(match[3]||0));
};
const ttlCode=(raw:string)=>ttlOptions.find(option=>option.seconds===ttlSeconds(raw))?.value||'';
// 保存前转回 Go duration：PUT 收的是 time.ParseDuration 的格式，"1h" 也能解析，
// 但统一写成 "1h0m0s" 与 GET 的返回形状一致，免得读回来两副样子。
const goTtl=(code:string)=>ttlOptions.find(option=>option.value===code)?.go||code;

const policyOptions=[
 {value:'balanced',label:'balanced（默认，证据不足也可放行）'},
 {value:'strict',label:'strict（必须先有通过的证据）'},
];

// 后台任务名与错误分类都是英文稳定码，页面必须翻译；未知的码原样显示，
// 不猜成「未知错误」——运维拿着原文还能去日志里搜。
const taskNames:Record<string,string>={'billing.reconcile':'账单对账','pool.maintain':'模型池维护','pool.first':'首批发现','credential.refresh':'凭证续期','management.sync':'管理端同步'};
const errorLabels:Record<string,string>={cancelled:'已取消',deadline_exceeded:'超过时限',tls_error:'TLS 握手失败',dns_error:'域名解析失败',timeout:'超时',connection_refused:'连接被拒绝',connection_reset:'连接被重置',unexpected_eof:'连接意外中断',storage_error:'数据库读写失败',operation_failed:'执行失败'};

// everySeconds → 「每 N 秒 / 每 N 分钟」：大于一分钟的节拍按分钟说，13 秒不会被说成 0 分钟。
const cadence=(seconds:number)=>seconds>=60?`每 ${Math.round(seconds/60)} 分钟`:`每 ${seconds} 秒`;

export default function Settings(){
 const[params,setParams]=useSearchParams();
 const tab=tabOf(params.get('tab'));
 const pickTab=(key:string)=>setParams(next=>{const query=new URLSearchParams(next);query.set('tab',key);return query},{replace:true});
 const client=useQueryClient();const{message}=App.useApp();
 // 设置页不轮询（refreshEvery.settings=0）：这里的值只有保存才会变，自动刷新只会让人以为别人改过。
 const gate=useQuery({queryKey:['gateway-settings'],queryFn:()=>api<GatewaySettings>('/settings/gateway'),refetchInterval:refreshEvery.settings,enabled:tab==='gate'});
 // 后台任务是真的在跑，按运行节拍刷新；只在页签可见时请求，切走就停。
 const scheduler=useQuery({queryKey:['scheduler'],queryFn:()=>api<SchedulerStatus>('/scheduler'),refetchInterval:refreshEvery.runtime,enabled:tab==='scheduler'});
 const[policy,setPolicy]=useState('balanced');
 const[ttl,setTtl]=useState('1h');
 const[saving,setSaving]=useState(false);
 // 表单跟着服务端返回走：保存后 PUT 的返回体直接回填，失败时也不会留下「以为存上了」的假值。
 useEffect(()=>{
  if(!gate.data)return;
  setPolicy(gate.data.gatePolicy||'balanced');
  setTtl(ttlCode(gate.data.capabilitySoftTtl)||gate.data.capabilitySoftTtl);
 },[gate.data]);
 const save=async()=>{
  setSaving(true);
  try{
   // 只提交两个可写字段：保留期与 workersDisabled 来自环境变量，提交回去也会被后端忽略。
   const next=await api<GatewaySettings>('/settings/gateway',{method:'PUT',body:JSON.stringify({gatePolicy:policy,capabilitySoftTtl:goTtl(ttl)})});
   client.setQueryData(['gateway-settings'],next);
   message.success('已保存，新的准入与熔断策略立即生效');
  }catch(error){message.error((error as Error).message);}
  finally{setSaving(false)}
 };
 const data=gate.data;
 // 五档之外的当前值补一个选项，否则 Select 会显示空白，看起来像读失败。
 const ttlChoices=!ttl||ttlOptions.some(option=>option.value===ttl)?ttlOptions:[{value:ttl,label:`${ttl}（当前值，不在五档内）`},...ttlOptions];
 const tasks=scheduler.data?.tasks||[];
 const reload=()=>{if(tab==='gate')gate.refetch();else scheduler.refetch();};
 const refreshing=tab==='gate'?gate.isFetching:scheduler.isFetching;
 const columns:TableColumnsType<SchedulerTask>=[
  {title:'任务',dataIndex:'name',render:(name:string)=><Space size={6}><span>{taskNames[name]||name}</span>{taskNames[name]&&<span className="muted">{name}</span>}</Space>},
  {title:'节拍',dataIndex:'everySeconds',width:110,render:(seconds:number)=>cadence(seconds)},
  {title:'上次运行',dataIndex:'lastRunAt',width:180,render:(value:string)=>value?formatTime(value):<span className="muted">从未运行</span>},
  {title:'耗时',dataIndex:'lastDurationMs',width:100,render:(ms:number)=>formatDuration(ms)},
  {title:'结果',dataIndex:'lastError',width:160,render:(code:string)=>code?<Tag color="red">{errorLabels[code]||code}</Tag>:<Tag color="green">正常</Tag>},
  {title:'下次',dataIndex:'nextRunAt',width:180,render:(value:string)=>value?formatTime(value):'—'},
 ];
 const gateBody=gate.error
  ?<Alert type="error" showIcon title="读取全局设置失败" description={gate.error.message} action={<Button size="small" onClick={()=>gate.refetch()}>重试</Button>}/>
  :gate.isPending||!data?<Skeleton active paragraph={{rows:6}}/>
  :<Space orientation="vertical" size={16} style={{width:'100%'}}>
   <Card size="small" title="准入与熔断" extra={<Space><span className="muted">保存后立即生效，不需要重启</span><Button type="primary" loading={saving} onClick={save}>保存</Button></Space>}>
    <Descriptions size="small" column={1} bordered items={[
     {key:'policy',label:'准入策略',children:<Space orientation="vertical" size={4}><Radio.Group value={policy} onChange={event=>setPolicy(event.target.value)} options={policyOptions}/><span className="muted">balanced：没有证据也先放行，失败再熔断；strict：必须先有通过的探测证据才送请求。</span></Space>},
     {key:'ttl',label:'能力软熔断',children:<Space orientation="vertical" size={4}><Select value={ttl} style={{width:280}} options={ttlChoices} onChange={setTtl}/><span className="muted">某条通道对某项能力失败后，在这段时间内不再尝试它；到期自动恢复验证。</span></Space>},
    ]}/>
   </Card>
   <Card size="small" title="只读信息" extra={<span className="muted">来自环境变量，改这些需要重启进程</span>}>
    <Descriptions size="small" column={{xs:1,sm:2,md:3}} items={[
     {key:'events',label:'探测事件保留',children:`${data.probeEventRetentionHours} 小时`},
     {key:'decisions',label:'探测决策保留',children:`${data.probeDecisionRetentionHours} 小时`},
     {key:'prune',label:'清理节拍',children:`每 ${data.probePruneIntervalMinutes} 分钟`},
     {key:'observability',label:'观测记录保留',children:`${data.observabilityRetentionHours} 小时`},
     {key:'workers',label:'后台任务',children:data.workersDisabled?<Tag color="red">已停用</Tag>:<Tag color="green">运行中</Tag>},
    ]}/>
    <p className="muted" style={{margin:'10px 0 0'}}>后台任务由环境变量 MODELHARBOR_DISABLE_WORKERS 控制；停用时页面仍显示上一次的结果，不会清零。</p>
   </Card>
  </Space>;
 const schedulerBody=scheduler.error
  ?<Alert type="error" showIcon title="读取后台任务失败" description={scheduler.error.message} action={<Button size="small" onClick={()=>scheduler.refetch()}>重试</Button>}/>
  :scheduler.isPending?<Skeleton active paragraph={{rows:6}}/>
  :tasks.length?<Table<SchedulerTask> size="small" rowKey={task=>task.name} dataSource={tasks} columns={columns} pagination={false} scroll={{x:860}}/>
  :<Empty description="没有注册的后台任务"><p className="muted" style={{maxWidth:460,margin:'0 auto'}}>进程启动时每个循环会自己注册一条记录。一条都没有通常说明 MODELHARBOR_DISABLE_WORKERS 把后台任务关了。</p></Empty>;
 return <Space orientation="vertical" size={16} style={{width:'100%'}}>
  <div className="page-heading"><div><div className="eyebrow">GLOBAL SETTINGS</div><h1>全局设置</h1><p>只放「改了会影响全站」的开关：网关准入与能力熔断、后台任务状态。单站点、单 Key 的配置留在各自页面。</p></div><Space><span className="muted">{updatedLabel(tab==='gate'?gate.dataUpdatedAt:scheduler.dataUpdatedAt,tab==='gate'?refreshEvery.settings:refreshEvery.runtime)}</span><Button icon={<ReloadOutlined/>} loading={refreshing} onClick={reload}>刷新</Button></Space></div>
  <Tabs activeKey={tab} destroyOnHidden onChange={pickTab} items={[
   {key:'gate',label:'准入与熔断',children:gateBody},
   {key:'scheduler',label:'后台任务',children:<>
    <Alert type="info" showIcon title="这是进程内循环的状态，不是队列" description="每个后台循环各自 time.NewTicker 跑，页面只报「上次什么时候跑、跑成没有、下次什么时候跑」。关闭 MODELHARBOR_DISABLE_WORKERS 时它们不会运行，这里仍显示停用前的结果。" style={{marginBottom:16}}/>
    {schedulerBody}
   </>},
  ]}/>
 </Space>;
}
