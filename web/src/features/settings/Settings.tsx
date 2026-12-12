import {useEffect,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,App,Button,Card,Descriptions,Empty,Flex,Radio,Select,Skeleton,Space,Table,type TableColumnsType,Tabs,Tag} from 'antd';
import {DatabaseOutlined,ReloadOutlined} from '@ant-design/icons';
import {useQuery,useQueryClient} from '@tanstack/react-query';
import {api,type GatewaySettings,type SchedulerStatus,type SchedulerTask,type Status} from '../../api';
import {formatDuration,formatTime} from '../../time';
import {refreshEvery,updatedLabel} from '../../refresh';
import {taskDoc} from './task-catalog';
import EndpointPaths from '../upstream/EndpointPaths';

// 全局设置：只放「改了会影响全站」的开关，以及一处只读的接入信息（接入与系统）。
// 页签状态放 ?tab= 里，因为运维会把链接直接发给同事（和 ProbeFlow/Logs 的约定一致），刷新不能丢。
const tabOf=(raw:string|null)=>raw==='scheduler'?'scheduler':raw==='about'?'about':'gate';

// 平台适配：后端只给稳定码（sub2api / new-api / one-api），页面必须翻译成名字；
// 以后新增平台时未知码原样回显，不猜成「One API」。
const platformName=(platform:string)=>platform==='sub2api'?'Sub2API':platform==='new-api'?'New API':platform==='one-api'?'One API':platform;
const platformLetter=(platform:string)=>platform==='sub2api'?'S':platform==='new-api'?'N':platform==='one-api'?'O':(platform[0]||'?').toUpperCase();
// offsetMinutes → UTC+08:00 / UTC-03:30：半小时时区与负偏移都要读得出来，
// 否则「当前偏移」只能看到一个数字，和日志里的 +08:00 对不上。
const offsetLabel=(minutes:number)=>{
 if(!Number.isFinite(minutes))return '';
 const total=Math.abs(Math.round(minutes));
 return `UTC${minutes<0?'-':'+'}${String(Math.floor(total/60)).padStart(2,'0')}:${String(total%60).padStart(2,'0')}`;
};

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
// 不猜成「未知错误」——运维拿着原文还能去日志里搜。任务的中文名、职责与影响面
// 放在 task-catalog.ts，那里是「说明书」，这里只做展示。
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
 // 系统状态原先挂在概览页，但那不是「今天有没有事」：它是只读的接入信息，搬到这里。
 // 同样只在页签可见时请求；设置页不轮询的约定不变（refreshEvery.settings=0）。
 const about=useQuery({queryKey:['status'],queryFn:()=>api<Status>('/status'),refetchInterval:refreshEvery.settings,enabled:tab==='about'});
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
 const failedTasks=tasks.filter(task=>task.lastError).length;
 const reload=()=>{if(tab==='gate')gate.refetch();else if(tab==='scheduler')scheduler.refetch();else about.refetch();};
 const refreshing=tab==='gate'?gate.isFetching:tab==='scheduler'?scheduler.isFetching:about.isFetching;
 // 表格只回答「跑没跑、跑成没有」；职责、产出、失败后与影响面放进展开行，
 // 否则一行塞不下，也会把状态列挤得没法扫。
 const columns:TableColumnsType<SchedulerTask>=[
  {title:'任务',dataIndex:'name',width:210,render:(name:string)=><Space size={6}><span>{taskDoc(name).label}</span><span className="muted">{name}</span></Space>},
  {title:'节拍',dataIndex:'everySeconds',width:100,render:(seconds:number)=>cadence(seconds)},
  {title:'上次运行',dataIndex:'lastRunAt',width:170,render:(value:string)=>value?formatTime(value):<span className="muted">从未运行</span>},
  {title:'耗时',dataIndex:'lastDurationMs',width:90,render:(ms:number)=>formatDuration(ms)},
  {title:'累计',dataIndex:'runs',width:90,render:(runs:number)=>runs.toLocaleString('zh-CN')},
  {title:'上次结果',dataIndex:'lastError',width:160,render:(code:string,row:SchedulerTask)=>code
    ?<Tag color="red">{errorLabels[code]||code}</Tag>
    :row.lastRunAt?<Tag color="green">正常</Tag>:<Tag>尚未运行</Tag>},
  {title:'下次',dataIndex:'nextRunAt',width:170,render:(value:string)=>value?formatTime(value):'—'},
 ];
 // 展开行就是这张「任务卡」：它做什么、服务于谁、每次产出什么、停掉会怎样。
 const TaskCard=({task}:{task:SchedulerTask})=>{
  const doc=taskDoc(task.name);
  return <Descriptions size="small" column={1} bordered items={[
   {key:'duty',label:'做什么',children:doc.duty},
   {key:'due',label:'到期判定',children:doc.due},
   {key:'serves',label:'服务于',children:doc.serves.length
     ?<Space orientation="vertical" size={2}>{doc.serves.map(item=><span key={item.to}><Link to={item.to}>{item.label}</Link><span className="muted"> · {item.hint}</span></span>)}</Space>
     :'—'},
   {key:'result',label:'每次产出',children:doc.result},
   {key:'failure',label:'失败后',children:doc.failure},
   {key:'impact',label:'停掉会怎样',children:doc.impact},
  ]}/>;
 };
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
  :tasks.length?<>
    <p className="muted" style={{margin:'0 0 10px'}}>共 {tasks.length} 个循环 · {failedTasks?`${failedTasks} 个上次失败`:'全部正常'}。展开一行看它做什么、每次产出什么、结果去哪看、停掉会怎样。</p>
    <Table<SchedulerTask> size="small" rowKey={task=>task.name} dataSource={tasks} columns={columns} pagination={false} scroll={{x:990}}
      expandable={{expandedRowRender:task=><TaskCard task={task}/>}}/>
   </>
  :<Empty description="没有注册的后台任务"><p className="muted" style={{maxWidth:460,margin:'0 auto'}}>进程启动时每个循环会自己注册一条记录。一条都没有通常说明 MODELHARBOR_DISABLE_WORKERS 把后台任务关了。</p></Empty>;
 // 接入与系统：原概览页的「系统状态」与底部的接口路径搬到这里。它们是只读的接入信息，
 // 回答的是「这个网关是什么、能接什么」，与「今天有没有事」无关，放在首屏只会稀释概览。
 const statusData=about.data;
 const aboutBody=about.error
  ?<Alert type="error" showIcon title="读取系统状态失败" description={about.error.message} action={<Button size="small" onClick={()=>about.refetch()}>重试</Button>}/>
  :about.isPending||!statusData?<Skeleton active paragraph={{rows:6}}/>
  :<Space orientation="vertical" size={16} style={{width:'100%'}}>
   <Card size="small" title="系统状态" extra={<span className="muted">只读 · 来自 GET /status</span>}>
    <Descriptions size="small" column={1} bordered items={[
     {key:'version',label:'版本',children:statusData.version||'—'},
     // database 是后端真实探测的结果（ready / unavailable），不是写死的常量：
     // 探测失败时其它管理接口也会失败，页面必须如实显示「不可用」，不能继续说「就绪」。
     {key:'database',label:'存储',children:statusData.database==='ready'
       ?<Space size={6}><DatabaseOutlined/><span>就绪 · SQLite 本地持久化</span></Space>
       :<Tag color="red">不可用</Tag>},
     {key:'zone',label:'业务时区',children:statusData.timeZone
       ?`${statusData.timeZone.name} · ${offsetLabel(statusData.timeZone.offsetMinutes)} · 今日 ${statusData.timeZone.today}`
       :'—'},
     {key:'platforms',label:'平台适配',children:<Flex vertical gap={8}>
      {statusData.capabilities.map(capability=><Flex key={capability.platform} align="center" justify="space-between" gap={12}>
       <Space size={12}>
        <span className={`platform-avatar ${capability.platform==='sub2api'?'purple':''}`}>{platformLetter(capability.platform)}</span>
        <div><strong>{platformName(capability.platform)}</strong><div className="muted">{capability.reserved?'已预留适配边界':'站点 / 多账号 / 多 Key'}</div></div>
       </Space>
       <Tag color={capability.reserved?'default':'green'}>{capability.reserved?'待开发':'已接入'}</Tag>
      </Flex>)}
     </Flex>},
    ]}/>
   </Card>
   {/* 这段说明搬自概览页：它是代码行为（探测默认怎么跑），不是运行时数据，所以不来自接口。
       数字按当前后端默认值校正：defaultPoolConfig 与 originHourlyProbeLimit 都是 0（不限），
       原概览页写的旧额度数字已随每日额度取消而过时。 */}
   <Alert type="info" showIcon title="探测默认行为" description="上游探测默认开启：新建或同步导入的 Key 会自动拉取模型目录并按所选协议探测；探测默认不设任何额度上限（每日次数、发现配额、每分钟频率与同源每小时都是 0，即不限），只有操作员在调用 Key 的自动维护里写了正数频率才会受限。站点也可以在设置里关闭自动探测。画图、语音、嵌入等非文本模型，以及操作员手动关闭的 Key 不会被探测。"/>
   <EndpointPaths/>
  </Space>;
 return <Space orientation="vertical" size={16} style={{width:'100%'}}>
  <div className="page-heading"><div><div className="eyebrow">GLOBAL SETTINGS</div><h1>全局设置</h1><p>只放「改了会影响全站」的开关：网关准入与能力熔断、后台任务状态；「接入与系统」是只读的接入信息。单站点、单 Key 的配置留在各自页面。</p></div><Space><span className="muted">{updatedLabel(tab==='gate'?gate.dataUpdatedAt:tab==='scheduler'?scheduler.dataUpdatedAt:about.dataUpdatedAt,tab==='gate'||tab==='about'?refreshEvery.settings:refreshEvery.runtime)}</span><Button icon={<ReloadOutlined/>} loading={refreshing} onClick={reload}>刷新</Button></Space></div>
  <Tabs activeKey={tab} destroyOnHidden onChange={pickTab} items={[
   {key:'gate',label:'准入与熔断',children:gateBody},
   {key:'scheduler',label:'后台任务',children:<>
    <Alert type="info" showIcon title="这是进程内循环的状态，不是队列" description="每个后台循环各自 time.NewTicker 跑：表格报「上次什么时候跑、跑成没有、下次什么时候跑」，展开一行看它的职责、每次产出、失败后怎么走与停掉的影响。关闭 MODELHARBOR_DISABLE_WORKERS 时它们不会运行，这里仍显示停用前的结果。" style={{marginBottom:16}}/>
    {schedulerBody}
   </>},
   {key:'about',label:'接入与系统',children:aboutBody},
  ]}/>
 </Space>;
}
