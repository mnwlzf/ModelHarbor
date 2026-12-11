import {useEffect,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,Button,Card,Descriptions,Drawer,Empty,Input,Select,Skeleton,Space,Switch,Table,type TableColumnsType,Tabs,Tag,Timeline,Tooltip,Typography} from 'antd';
import {ReloadOutlined} from '@ant-design/icons';
import {useQuery} from '@tanstack/react-query';
import {api,num,protocolOptions,reasonLabels,reasonText,type Account,type AccountToken,type GatewayCandidate,type GatewayDecision,type KeyPolicy,type ProxyAttempt,type ProxyRequest,type RequestDetail,type RequestPage,type RequestSummary,type Site,type SyncJob,type Usage} from '../../api';
import {attemptCandidate,billingFilterOptions,elapsed,lastAttemptCandidate,protocolName,protocolPath,rateBasis,rateBoundsRecorded,rateLimitState,rateLimitText,rateNumber,rateText,requestFilterQuery,requestQuery,shortNumber,speedOf,statusInfo,statusMeta,syncJobError,syncJobStatus,timePresets,timeRange,tokenText,usageOf,vendorOptions,type LogFilters,type RateBasis} from '../../log-view';
import {DecisionTable} from '../routing/RouteGateway';
import BillingPanel,{BillAmount,BillUsage,CostBreakdown} from './BillingPanel';
import RequestSummaryStrip from './RequestSummaryStrip';
import {EMPTY_TIME,businessZoneName,formatClock,formatDate,formatTime} from '../../time';
import {refreshEvery,updatedLabel} from '../../refresh';

const REFRESH_MS=refreshEvery.traffic;
// 筛选条件全部写在 URL 上，刷新和分享链接都能落回同一组条件。
const FILTER_KEYS=['time','from','to','keyId','status','model','vendor','siteId','accountId','tokenId','protocol','stream','billing','errorCode','q','switched'];
// 时间列第二行的日期同样按业务时区取：同年只写月-日，跨年才带年份（与第一行的时钟同一时区）。
const dayLabel=(value?:string)=>{
  const day=formatDate(value);
  if(day===EMPTY_TIME)return '';
  return day.slice(0,4)===formatDate(Date.now()).slice(0,4)?day.slice(5):day;
};
// 耗时已经按 ms / s 格式化过；只有换算后的写法与原始毫秒不同才补一行原值。
const msNote=(ms:number)=>{const raw=num(ms)+' ms';return elapsed(ms)===raw?null:<span className="muted"> · {raw}</span>};

function StatusTag({status}:{status:string}){const info=statusInfo(status);return <Tag color={info.color}>{info.label}</Tag>}

// 抽屉里的用量：明确区分“上游报告了 0”和“上游没有报告”。
function UsageView({usage}:{usage:Usage}){
  return <span>输入 {num(usage.input)} / 输出 {num(usage.output)} / 缓存读 {num(usage.cacheRead)} / 缓存写 {num(usage.cacheWrite)}
    <div className="muted">{usage.source==='upstream_reported'?'上游响应实报，未报告的项仍为未知':'上游没有在响应中报告用量'}</div>
  </span>;
}

// 速度 / 方式：第一行是响应方式，第二行是输出速度；两者不是同一个口径，分开写。
function LogSpeed({request}:{request:ProxyRequest}){
  const speed=speedOf(request);
  const tip=speed.rate==null
    ?'速度 = 输出 Token ÷ 总耗时（含首字等待），单位 tok/s。只在上游报告了输出 Token 且耗时大于 0 时计算，否则显示 —。'
    :'速度 = 输出 Token ÷ 总耗时（含首字等待），单位 tok/s。输出可能包含推理 Token；口径与 Sub2API 的用量统计一致。';
  return <Tooltip title={tip}><span className="log-numeric"><Tag className={`log-mode-tag${request.stream?' is-stream':''}`}>{request.stream?'流式':'非流式'}</Tag><span className={`log-secondary${request.stream?' log-stream':''}`}>{speed.rate==null?'—':speed.text+' tok/s'}</span></span></Tooltip>;
}

function LogUsage({request}:{request:ProxyRequest}){
  const {source,usage,cacheShare}=usageOf(request);
  const tip=`${source==='ledger'?'Sub2API 账单实报':'上游响应实报'}：普通输入 ${shortNumber(usage.input)}，输出 ${shortNumber(usage.output)}；缓存读取 ${shortNumber(usage.cacheRead)}，缓存写入 ${shortNumber(usage.cacheWrite)}。${cacheShare?`缓存命中率 ${cacheShare} = 缓存读取 ÷（普通输入 + 缓存读取 + 缓存写入）。`:''}— 表示上游没有报告该项，0 表示上游明确报告为零；普通输入不含缓存读写，不同协议的口径可能不同。`;
  return <Tooltip title={tip}><div className="log-usage">{source==='none'
    ?<span className="log-secondary">未报告</span>
    :<><span><b className="log-token-arrow">↑</b>{tokenText(usage.input)} <span className="log-token-separator">·</span> <b className="log-token-arrow">↓</b>{tokenText(usage.output)}</span><span className={`log-secondary${cacheShare?' log-good':''}`}>缓存 {tokenText(usage.cacheRead)}{cacheShare?` (${cacheShare})`:''}{usage.cacheWrite?` · 写 ${tokenText(usage.cacheWrite)}`:''}</span></>}</div></Tooltip>;
}

// 倍率：主值是实际调用上游 Key 的分组倍率；颜色按"倍率是否落在请求当时的上下限内"。
// 倍率与上下限都取自请求落库的选路快照：之后改上游倍率或改这把 Key 的上下限，都不会
// 改写历史行。早于快照字段的旧记录没有上下限，显示「上下限未记录」且不上色。
function RateCell({candidate,decision,keyName,missing}:{candidate?:GatewayCandidate;decision?:GatewayDecision;keyName?:string;missing:string}){
  if(!candidate)return <span className="log-secondary">{missing}</span>;
  const settings=candidate.tokenSettings;
  // 网关把当时真正用来比较的倍率记在候选快照里（windowRate / windowRateSource）；旧记录
  // 没有这两个字段，才按同一口径从快照里的三种倍率重算，并写明按哪个值比较。
  const recordedBasis=candidate.windowRateSource?{rate:candidate.windowRate??null,source:(candidate.windowRateSource as RateBasis['source'])}:null;
  const basis=recordedBasis??rateBasis(settings);
  const compared=basis.rate;
  const sourceLabel=basis.source==='log'?'日志倍率':basis.source==='effective'?'实际倍率':basis.source==='snapshot'?'快照倍率':basis.source==='group'?'分组倍率':'倍率';
  const recorded=rateBoundsRecorded(decision);
  const min=recorded?decision?.rateBounds?.min??null:null;
  const max=recorded?decision?.rateBounds?.max??null:null;
  const state=recorded?rateLimitState(compared,min,max):null;
  const limit=rateLimitText(min,max);
  const tone=state==='within'?'is-within':state==='below'||state==='above'?'is-out':state==='unknown'?'is-unknown':'';
  const group=rateNumber(settings.groupRate);
  const differs=settings.effectiveRate!=null&&settings.groupRate!=null&&settings.effectiveRate!==settings.groupRate;
  const verdict=state==null?'上下限未记录'
    :state==='below'?`低于下限 ${rateText(min)}`
    :state==='above'?`高于上限 ${rateText(max)}`
    :state==='unknown'?'倍率未知'
    :limit;
  const keyLabel=keyName?`分发 Key「${keyName}」`:'分发 Key';
  return <Tooltip title={<>
    <div>分组倍率 {rateText(settings.groupRate)}{settings.groupId?`（上游分组 #${settings.groupId}）`:''}</div>
    <div>快照倍率 {rateText(settings.snapshotRate)}</div>
    <div>实际倍率 {rateText(settings.effectiveRate)}</div>
    <div>日志倍率 {rateText(settings.logRate)}{settings.logRateAt?`（上游调用于 ${formatTime(settings.logRateAt)}）`:''}</div>
    <div>判定依据：{sourceLabel} {rateText(compared)}{recordedBasis?'（网关当时记录）':'（按快照重算）'}</div>
    <div>{recorded?`${keyLabel}当时的上下限：${limit}`:'此请求早于上下限快照，未记录当时的上下限'}</div>
    <div>{state==null?'未记录上下限，不做比较':state==='within'?`${sourceLabel}在上下限内`:state==='below'?`${sourceLabel}低于下限`:state==='above'?`${sourceLabel}高于上限`:state==='unlimited'?'当时未设上下限，不做比较':'倍率未知，无法比较'}</div>
    <div>倍率与上下限都取自请求当时的选路快照，之后修改上游倍率或这把 Key 的上下限不会改写这一行。</div>
  </>}>
    <span className={`log-rate log-numeric ${tone}`}>
      <span>{group==null?'分组倍率未知':`×${group}`}</span>
      {differs&&<span className="log-secondary">实际 {rateText(settings.effectiveRate)}</span>}
      <span className="log-secondary">{verdict}</span>
    </span>
  </Tooltip>;
}

function Collection(){
  const jobs=useQuery({queryKey:['sync-jobs'],queryFn:()=>api<SyncJob[]>('/sync-jobs')});
  return <Space orientation="vertical" size={16} style={{width:'100%'}}>
    <Alert type="info" showIcon title="上游历史采集独立于本地转发日志" description="分页遍历、事务检查点、断点续采和去重已有测试。Sub2API 按请求补账走「账单补全」入口的独立任务；New API 与完整历史日志回填尚未接入。只有遍历到末页才会标记为「完整」，中途失败会保留检查点并标记「部分完成」。"/>
    <div className="log-toolbar"><span className="log-toolbar-meta">刷新本页只读取本地任务状态，不会触发上游采集</span><Button icon={<ReloadOutlined/>} loading={jobs.isFetching} onClick={()=>jobs.refetch()}>刷新采集任务</Button></div>
    {jobs.error&&<Alert type="error" showIcon title={jobs.error.message}/>}
    <Table<SyncJob> rowKey="id" loading={jobs.isPending} dataSource={jobs.data} scroll={{x:780}} locale={{emptyText:<Empty description="暂无采集任务；接入上游日志来源后会在这里显示进度"/>}} columns={[
      {title:'采集任务',dataIndex:'id'},
      {title:'范围',dataIndex:'scope'},
      {title:<Tooltip title="只有遍历到末页才算完整；中途失败保留检查点，可续采">完整性</Tooltip>,dataIndex:'status',render:v=>{const s=syncJobStatus(v);return <Tooltip title={s.hint}><Tag color={s.color}>{s.label}</Tag></Tooltip>}},
      {title:'已采页数',dataIndex:'pages'},
      {title:'读取',dataIndex:'read'},
      {title:'新增',dataIndex:'inserted'},
      {title:'异常',dataIndex:'errorCode',render:v=>syncJobError(v)||'—'},
    ]}/>
  </Space>;
}

function AttemptCard({attempt,switched,keyName}:{attempt:ProxyAttempt;switched:boolean;keyName?:string}){
  const converted=!!attempt.upstreamProtocol&&attempt.upstreamProtocol!==attempt.protocol;
  return <Card size="small" className="log-attempt-card" title={<Space wrap size={8}><span className="log-attempt-index">第 {attempt.sequence} 次</span><strong>{attempt.siteName||'未知站点'} / {attempt.accountName||'未知账号'} / {attempt.tokenName||'未知 Key'}</strong><StatusTag status={attempt.status}/>{switched&&<Tag color="orange">由上一候选切换</Tag>}</Space>}
    extra={<span className="muted log-numeric">{attempt.status==='running'?'进行中':elapsed(attempt.durationMs)} · HTTP {attempt.httpStatus||'未收到响应'}</span>}>
    <Descriptions size="small" column={{xs:1,sm:2,md:3}} items={[
      {key:'model',label:'实际模型',children:attempt.upstreamModel||'—'},
      {key:'protocol',label:'协议链路',children:<>{protocolName(attempt.protocol)} → {protocolName(attempt.upstreamProtocol||attempt.protocol)}{converted&&<Tag color="orange">兼容转换</Tag>}</>},
      {key:'reason',label:'结束原因',children:reasonText(attempt.reason)},
      {key:'duration',label:'耗时',children:<span className="log-numeric">{elapsed(attempt.durationMs)}{msNote(attempt.durationMs)}</span>},
      {key:'ttft',label:'首字',children:attempt.ttftMs==null?'未知':<span className="log-numeric">{elapsed(attempt.ttftMs)}{msNote(attempt.ttftMs)}</span>},
      {key:'bytes',label:'已转发',children:num(attempt.responseBytes)+' 字节'},
      {key:'rate',label:'倍率',children:<RateCell candidate={attemptCandidate(attempt)} decision={attempt.decision} keyName={keyName} missing="选路快照未记录"/>},
    {key:'bill',label:'上游账单用量',children:<BillUsage billing={attempt.upstreamBilling}/>,span:'filled'},
      {key:'amount',label:'实际费用（USD）',children:<BillAmount billing={attempt.upstreamBilling}/>,span:'filled'},
      {key:'costParts',label:'费用构成',children:<CostBreakdown billing={attempt.upstreamBilling}/>,span:'filled'},
      {key:'usage',label:'原响应 Token',children:<UsageView usage={attempt.usage}/>,span:'filled'},
      {key:'billingId',label:<Tooltip title="与上游 usage 记录精确关联所用的 ID">账单关联 ID</Tooltip>,children:attempt.upstreamBilling.requestId||<span className="muted">缺少精确关联依据</span>},
      {key:'upstream',label:<Tooltip title="上游响应头返回的请求标识">上游 X-Request-ID</Tooltip>,children:attempt.upstreamRequestId||<span className="muted">未提供</span>},
      {key:'clientId',label:<Tooltip title="Sub2API 用它把本地请求与上游 usage 记录对应起来">对账 X-Client-Request-ID</Tooltip>,children:attempt.upstreamClientRequestId||<span className="muted">历史未采集或上游未提供</span>},
    ]}/>
    <details className="log-notes"><summary>当时的候选与排除原因（{attempt.decision.candidates.length} 个候选 · {attempt.decision.routeVersion?'路由 v'+attempt.decision.routeVersion:'历史版本未知'}）</summary><DecisionTable decision={attempt.decision}/></details>
  </Card>;
}

function RequestDetailView({detail,keyName}:{detail:RequestDetail;keyName?:string}){
  const r=detail.request;
  const info=statusInfo(r.status);
  return <Space orientation="vertical" size={20} style={{width:'100%'}}>
    <div className="log-detail-summary">
      <div className="log-detail-metric"><span className="log-detail-label">结果</span><span className="log-detail-value"><StatusTag status={r.status}/></span><span className="log-detail-note">{r.errorCode?reasonText(r.errorCode):info.hint}</span></div>
      <div className="log-detail-metric"><span className="log-detail-label">总耗时</span><span className="log-detail-value log-numeric">{r.status==='running'?'进行中':elapsed(r.durationMs)}</span>{elapsed(r.durationMs)!==num(r.durationMs)+' ms'&&<span className="log-detail-note">{num(r.durationMs)} ms</span>}</div>
      <div className="log-detail-metric"><span className="log-detail-label">上游尝试</span><span className="log-detail-value log-numeric">{r.attemptCount} 次</span><span className="log-detail-note">{r.attemptCount===0?'未发起上游尝试':r.attemptCount>1?'发生过候选切换':'单次尝试'}</span></div>
      <div className="log-detail-metric"><span className="log-detail-label">上游账单</span><span className="log-detail-value"><BillAmount billing={r.upstreamBilling}/></span>{r.upstreamBilling.actualCostUsd!=null&&<span className="log-detail-note">美元，实际计费</span>}</div>
      <div className="log-detail-metric"><span className="log-detail-label">路由配置版本</span><span className="log-detail-value log-numeric">{r.routeSnapshot?.version?'v'+r.routeSnapshot.version:'—'}</span><span className="log-detail-note">{r.routeSnapshot?.version?'请求进入时生效的版本':'历史未记录'}</span></div>
    </div>
    <Card size="small" title="请求概况">
      <Descriptions size="small" column={{xs:1,sm:2,md:3}} items={[
        {key:'id',label:'请求编号',children:<Typography.Text copyable>{r.id}</Typography.Text>,span:'filled'},
        {key:'key',label:'分发 Key',children:r.keyName||'—'},
        {key:'model',label:'模型 / 协议',children:<>{r.model} / {protocolName(r.protocol)} · {r.stream?'流式':'非流式'}</>},
        {key:'status',label:'结果',children:<Tooltip title={info.hint}><span><StatusTag status={r.status}/></span></Tooltip>},
        {key:'started',label:'开始时间',children:formatTime(r.startedAt)},
        {key:'finished',label:'结束时间',children:r.finishedAt?formatTime(r.finishedAt):<span className="muted">进行中</span>},
        {key:'reason',label:'原因',children:r.errorCode?reasonText(r.errorCode):<span className="muted">无</span>},
      ]}/>
    </Card>
    <Card size="small" title="用量与账单">
      <Descriptions size="small" column={{xs:1,sm:2,md:3}} items={[
        {key:'bill',label:'上游实际账单',children:<BillAmount billing={r.upstreamBilling}/>,span:'filled'},
        {key:'costParts',label:'费用构成',children:<CostBreakdown billing={r.upstreamBilling}/>,span:'filled'},
        {key:'usage',label:'最终尝试响应 Token',children:<UsageView usage={r.usage}/>,span:'filled'},
      ]}/>
    </Card>
    <section>
      <h3 className="log-section-title">上游尝试（{detail.attempts.length} 次）</h3>
      {detail.attempts.length===0
        ?<Alert type="warning" showIcon title="此请求没有发起任何上游尝试" description={r.errorCode?reasonText(r.errorCode):'请求在进入上游之前就已结束。'}/>
        :<Timeline items={detail.attempts.map((a,i)=>({color:statusInfo(a.status).timeline,content:<AttemptCard attempt={a} switched={i>0} keyName={keyName}/>}))}/>}
    </section>
    <details className="log-notes"><summary>最后一次选路快照（{r.decision?.candidates?.length||0} 个候选 · {r.decision?.routeVersion?'路由 v'+r.decision.routeVersion:'历史版本未知'}）</summary><DecisionTable decision={r.decision}/></details>
  </Space>;
}

// embedded：被「流量与金额」页签嵌入时只藏页头。页面自己的查询、筛选与页签逻辑一行不动，
// 独立页面（导航「请求日志」就是它，旧 /logs 与 /traffic 的请求页签都重定向到这里）行为完全一致。
export default function Logs({embedded=false}:{embedded?:boolean}){
  const[params,setParams]=useSearchParams();
  const get=(k:string)=>params.get(k)||'';
  const id=(k:string)=>{const v=Number(get(k));return Number.isInteger(v)&&v>0?v:undefined};
  const tab=get('tab')||'requests';
  // 页码与每页条数也写进 URL：分享「第 3 页、每页 50 条」的现场不会退回第一页。
  const pageSizeOptions=[10,20,50,100];
  const page=Math.max(1,Number(get('page'))||1);
  const pageSize=pageSizeOptions.includes(Number(get('pageSize')))?Number(get('pageSize')):20;
  const setPaging=(nextPage:number,nextSize:number)=>{const next=new URLSearchParams(params);next.set('page',String(nextPage));next.set('pageSize',String(nextSize));setParams(next,{replace:true})};
  const[selected,setSelected]=useState<string>();
  // 窄屏上十三个条件会把表格挤到首屏之外，默认折叠；桌面默认展开。
  const[filtersOpen,setFiltersOpen]=useState(()=>typeof window==='undefined'||window.innerWidth>700);
  // 相对时间预设按分钟推进：页面停留跨过整点后，「今天 / 近 1 小时」要跟着走。
  const[tick,setTick]=useState(()=>Date.now());
  useEffect(()=>{const timer=setInterval(()=>setTick(Date.now()),60000);return()=>clearInterval(timer)},[]);
  // 模型和 ID 输入框在回车前只是草稿；URL 里的值才是已生效的条件。
  const[modelDraft,setModelDraft]=useState(get('model'));const[queryDraft,setQueryDraft]=useState(get('q'));
  useEffect(()=>{setModelDraft(get('model'));setQueryDraft(get('q'))},[params]);
  const setFilter=(patch:Record<string,string|undefined>)=>{const next=new URLSearchParams(params);for(const [k,v] of Object.entries(patch)){if(v)next.set(k,v);else next.delete(k)}next.delete('page');setParams(next,{replace:true})};
  const changeTab=(key:string)=>{const next=new URLSearchParams(params);next.set('tab',key);setParams(next,{replace:true});};
  const clearFilters=()=>{const next=new URLSearchParams(params);for(const k of FILTER_KEYS)next.delete(k);next.delete('page');setParams(next,{replace:true})};
  const filters:LogFilters={keyId:id('keyId'),status:get('status')||undefined,model:get('model')||undefined,vendor:get('vendor')||undefined,siteId:id('siteId'),accountId:id('accountId'),tokenId:id('tokenId'),protocol:get('protocol')||undefined,stream:get('stream')||undefined,billing:get('billing')||undefined,errorCode:get('errorCode')||undefined,q:get('q')||undefined,switched:get('switched')==='true',...timeRange(get('time'),new Date(tick),get('from')||undefined,get('to')||undefined)};
  const query=requestQuery(filters,page,pageSize);
  const logs=useQuery({queryKey:['requests',query],queryFn:()=>api<RequestPage>('/requests?'+query),refetchInterval:REFRESH_MS});
  // 概览条与表格读同一份筛选串（只是不带页码），所以页头的数字必然描述表里的行。
  const filterQuery=requestFilterQuery(filters);
  const summary=useQuery({queryKey:['request-summary',filterQuery],queryFn:()=>api<RequestSummary>('/requests/summary?'+filterQuery),refetchInterval:REFRESH_MS});
  const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<KeyPolicy[]>('/downstream-keys')});
  const sites=useQuery({queryKey:['sites'],queryFn:()=>api<Site[]>('/sites')});
  const accounts=useQuery({queryKey:['site-accounts',filters.siteId],queryFn:()=>api<Account[]>('/sites/'+filters.siteId+'/accounts'),enabled:!!filters.siteId});
  const tokens=useQuery({queryKey:['account-tokens',filters.accountId],queryFn:()=>api<AccountToken[]>('/accounts/'+filters.accountId+'/tokens'),enabled:!!filters.accountId});
  // 进行中的请求 3 秒轮询；账单仍在等待上游入账时 15 秒轮询，其余情况不自动刷新详情。
  const detail=useQuery({queryKey:['request-detail',selected],queryFn:()=>api<RequestDetail>('/requests/'+selected),enabled:!!selected,refetchInterval:q=>q.state.data?.request.status==='running'?3000:q.state.data?.request.upstreamBilling.status==='pending'?15000:false});
  // 链接里可能带着已删除的站点 / 账号 / Key：补一个兜底项，避免下拉框只显示裸数字。
  const options=(items:{id:number;name:string}[]|undefined,value:number|undefined,fallback:string)=>{const list=(items||[]).map(v=>({value:v.id,label:v.name}));return value&&!list.some(o=>o.value===value)?[{value,label:fallback+' #'+value+'（已删除）'},...list]:list};
  const nameOf=(items:{id:number;name:string}[]|undefined,value:number,fallback:string)=>items?.find(v=>v.id===value)?.name||fallback+' #'+value;
  // 每个生效条件给一个可单独去掉的标签；上游维度去掉上级时一并清掉下级。
  const tags:{key:string;text:string;patch:Record<string,string|undefined>}[]=[];
  if(get('time'))tags.push({key:'time',text:'时间：'+timePresets.find(p=>p.value===get('time'))?.label+(get('time')==='custom'?`（${get('from')||'不限'} 至 ${get('to')||'现在'}）`:''),patch:{time:undefined,from:undefined,to:undefined}});
  if(filters.keyId)tags.push({key:'keyId',text:'分发 Key：'+nameOf(keys.data,filters.keyId,'分发 Key'),patch:{keyId:undefined}});
  if(filters.status)tags.push({key:'status',text:'状态：'+statusInfo(filters.status).label,patch:{status:undefined}});
  if(filters.model)tags.push({key:'model',text:'模型：'+filters.model,patch:{model:undefined}});
  if(filters.vendor)tags.push({key:'vendor',text:'平台：'+(vendorOptions.find(o=>o.value===filters.vendor)?.label||filters.vendor),patch:{vendor:undefined}});
  if(filters.siteId)tags.push({key:'siteId',text:'站点：'+nameOf(sites.data,filters.siteId,'站点'),patch:{siteId:undefined,accountId:undefined,tokenId:undefined}});
  if(filters.accountId)tags.push({key:'accountId',text:'账号：'+nameOf(accounts.data,filters.accountId,'账号'),patch:{accountId:undefined,tokenId:undefined}});
  if(filters.tokenId)tags.push({key:'tokenId',text:'上游 Key：'+nameOf(tokens.data,filters.tokenId,'上游 Key'),patch:{tokenId:undefined}});
  if(filters.protocol)tags.push({key:'protocol',text:'协议：'+protocolName(filters.protocol),patch:{protocol:undefined}});
  if(filters.stream)tags.push({key:'stream',text:'方式：'+(filters.stream==='true'?'流式':'非流式'),patch:{stream:undefined}});
  if(filters.billing)tags.push({key:'billing',text:'尝试账单：'+(billingFilterOptions.find(o=>o.value===filters.billing)?.label||filters.billing),patch:{billing:undefined}});
  if(filters.errorCode)tags.push({key:'errorCode',text:'原因：'+reasonText(filters.errorCode),patch:{errorCode:undefined}});
  if(filters.q)tags.push({key:'q',text:'ID：'+filters.q,patch:{q:undefined}});
  if(filters.switched)tags.push({key:'switched',text:'仅看已切换',patch:{switched:undefined}});
  const filtered=tags.length>0;
  // 列结构参考同类网关的调用日志：数值列右对齐，每格只放“主值 + 一行补充”。
  const columns:TableColumnsType<ProxyRequest>=[
    {title:'时间',key:'time',width:84,render:(_,v)=><Tooltip title={<><div>{formatTime(v.startedAt)}</div><div>请求编号 {v.id}</div></>}><time className="log-time" dateTime={v.startedAt}>{formatClock(v.startedAt)}<span className="log-secondary">{dayLabel(v.startedAt)}</span></time></Tooltip>},
    {title:'状态',key:'status',width:84,render:(_,v)=>{const info=statusInfo(v.status);return <Tooltip title={<><div>{info.hint}</div>{v.errorCode&&<div>原因：{reasonText(v.errorCode)}</div>}{v.httpStatus>0&&<div>HTTP {v.httpStatus}</div>}</>}><span><span className="log-status"><i className="log-dot" style={{background:info.dot}}/>{info.label}</span>{v.attemptCount>1?<span className="log-secondary log-switched">切换 {v.attemptCount} 次</span>:v.httpStatus>0?<span className="log-secondary">HTTP {v.httpStatus}</span>:null}</span></Tooltip>}},
    {title:<Tooltip title="调用方使用的下游分发 Key">来源</Tooltip>,key:'source',width:90,render:(_,v)=><span className="log-wrap" title={v.keyName||undefined}>{v.keyName||<span className="log-secondary">未记录</span>}</span>},
    {title:'提供商 / 账号',key:'provider',width:132,render:(_,v)=>v.lastAttempt
      ?<Tooltip title={'上游 Key：'+(v.lastAttempt.tokenName||'未知')}><span className="log-provider-account"><span className="log-provider-name">{v.lastAttempt.siteName||'未知站点'}</span><span className="log-account-name">{v.lastAttempt.accountName||'未知账号'}</span></span></Tooltip>
      :<span className="log-secondary">未发起上游尝试</span>},
    {title:'模型',key:'model',width:132,render:(_,v)=>{const a=v.lastAttempt;return <span className="log-wrap log-model">{v.model}{a?.upstreamModel&&a.upstreamModel!==v.model&&<span className="log-secondary">→ {a.upstreamModel}</span>}</span>}},
    {title:'协议',key:'protocol',width:132,render:(_,v)=>{const a=v.lastAttempt;return <span className="log-wrap log-protocol">{protocolPath(v.protocol)}{a?.upstreamProtocol&&a.upstreamProtocol!==v.protocol&&<span className="log-secondary">→ {protocolPath(a.upstreamProtocol)}</span>}</span>}},
    {title:<Tooltip title="请求从进入到结束的总耗时；首字是最后一次尝试收到第一个响应数据的耗时">耗时</Tooltip>,key:'duration',width:72,align:'right',render:(_,v)=><Tooltip title={'总耗时 '+num(v.durationMs)+' ms'+(v.lastAttempt?.ttftMs!=null?'；最后一次尝试首字 '+num(v.lastAttempt.ttftMs)+' ms':'')}><span className="log-numeric">{v.status==='running'?<span className="log-running">进行中</span>:elapsed(v.durationMs)}{v.lastAttempt?.ttftMs!=null&&<span className="log-secondary log-good">首字 {elapsed(v.lastAttempt.ttftMs)}</span>}</span></Tooltip>},
    {title:<Tooltip title="输出速度与响应方式">速度 / 方式</Tooltip>,key:'speed',width:84,align:'right',render:(_,v)=><LogSpeed request={v}/>},
    {title:'用量 / 缓存',key:'usage',width:140,align:'right',render:(_,v)=><LogUsage request={v}/>},
    {title:<Tooltip title="实际调用上游 Key 的分组倍率，以及请求当时这把分发 Key 的上下限：倍率在范围内为绿色，超出为红色，当时没设上下限时不做比较">倍率</Tooltip>,key:'rate',width:104,align:'right',render:(_,v)=><RateCell candidate={lastAttemptCandidate(v)} decision={v.decision} keyName={v.keyName} missing={v.lastAttempt?'选路快照未记录':'未发起上游尝试'}/>},
    {title:<Tooltip title="只显示上游美元账单；上游未入账时显示补账状态">花费</Tooltip>,key:'cost',width:94,align:'right',render:(_,v)=><div className="log-cost"><BillAmount billing={v.upstreamBilling}/></div>},
    {title:'详情',key:'detail',fixed:'right',width:72,render:(_,v)=><Button size="small" type="link" onClick={e=>{e.stopPropagation();setSelected(v.id)}}>查看链路</Button>},
  ];
  return <>
    {/* 嵌入时只隐藏这一块：标题与刷新按钮由外层页头统一给，避免一屏两个「刷新」。 */}
    {!embedded&&<div className="page-heading"><div><div className="eyebrow">REQUEST LOG</div><h1>请求日志</h1><p>从入口到每一次尝试，查看具体账号、Key、切换原因与关键数据。</p></div><Button icon={<ReloadOutlined/>} loading={logs.isFetching} onClick={()=>logs.refetch()}>刷新</Button></div>}
    <Tabs activeKey={tab} onChange={changeTab} items={[
      {key:'requests',label:'转发请求',children:<>
        <details className="log-notes"><summary>读表说明：一条请求可能对应多次上游尝试</summary>
          <ul>
            <li>点击任意一行或「查看链路」，查看完整切换时间线，以及每一步的候选与排除原因。</li>
            <li>模型响应用量在请求结束时立即记录；Sub2API 的实际费用与缓存明细由后台低频分页按请求 ID 补全，通常延迟数分钟。</li>
            <li>「花费」只显示上游美元账单：上游未入账时显示补账状态，不用估算值补齐。</li>
            <li>「速度」= 输出 Token ÷ 总耗时（含首字等待），口径与 Sub2API 用量统计一致。</li>
            <li>「用量 / 缓存」里的 — 表示上游没有报告该项，0 表示上游明确报告为零；括号里是缓存命中率 = 缓存读取 ÷（普通输入 + 缓存读取 + 缓存写入）。</li>
            <li>「费用构成」= 输入 + 输出 + 缓存读 + 缓存写：四段之和是上游标准费用，标准费用 × 倍率才是实际计费。任一段为 — 表示上游没有提供，不会按 0 补齐，也不给出假的合计；对不上时用橙色标签标出，页面不会自动改正上游金额。</li>
            <li>「倍率」是实际调用上游 Key 的分组倍率；颜色按实际倍率（未知时按分组倍率）与请求当时的上下限比较，在范围内为绿色，超出为红色，当时没设上下限时不做比较。倍率与上下限都取自请求落库的选路快照，之后修改上游倍率或这把 Key 的上下限不会改写历史行；早于该快照的旧记录显示「上下限未记录」。</li>
          </ul>
        </details>
        <div className="log-filters">
          <div className="log-filters-head"><span className="log-filters-title">筛选条件{tags.length>0&&<Tag color="blue">{tags.length}</Tag>}</span><Button type="link" size="small" onClick={()=>setFiltersOpen(v=>!v)}>{filtersOpen?'收起':'展开'}</Button></div>
          {filtersOpen&&<div className="log-filter-grid">
            <label className="log-filter"><span>时间</span><Select value={get('time')} options={timePresets} onChange={v=>setFilter({time:v||undefined,from:undefined,to:undefined})}/></label>
            {get('time')==='custom'&&<label className="log-filter log-filter-wide"><span>起止时间（{businessZoneName()}）</span><Space size={6}><Input type="datetime-local" value={get('from')} onChange={e=>setFilter({from:e.target.value||undefined})}/><span className="muted">至</span><Input type="datetime-local" value={get('to')} onChange={e=>setFilter({to:e.target.value||undefined})}/></Space></label>}
            <label className="log-filter"><span>分发 Key</span><Select allowClear showSearch optionFilterProp="label" placeholder="全部" value={filters.keyId} options={options(keys.data,filters.keyId,'分发 Key')} onChange={v=>setFilter({keyId:v?String(v):undefined})}/></label>
            <label className="log-filter"><span>状态</span><Select allowClear placeholder="全部" value={filters.status} options={Object.entries(statusMeta).map(([value,meta])=>({value,label:meta.label}))} onChange={v=>setFilter({status:v})}/></label>
            <label className="log-filter"><span>模型（精确）</span><Input.Search placeholder="回车应用" allowClear value={modelDraft} onChange={e=>setModelDraft(e.target.value)} onSearch={v=>setFilter({model:v.trim()||undefined})}/></label>
            <label className="log-filter"><span>平台类型</span><Select allowClear placeholder="全部" value={filters.vendor} options={vendorOptions} onChange={v=>setFilter({vendor:v})}/></label>
            <label className="log-filter"><span>站点</span><Select allowClear showSearch optionFilterProp="label" placeholder="全部" value={filters.siteId} options={options(sites.data,filters.siteId,'站点')} onChange={v=>setFilter({siteId:v?String(v):undefined,accountId:undefined,tokenId:undefined})}/></label>
            <label className="log-filter"><span>账号</span><Select allowClear showSearch optionFilterProp="label" placeholder={filters.siteId?'全部':'先选站点'} disabled={!filters.siteId} value={filters.accountId} options={options(accounts.data,filters.accountId,'账号')} onChange={v=>setFilter({accountId:v?String(v):undefined,tokenId:undefined})}/></label>
            <label className="log-filter"><span>上游 Key</span><Select allowClear showSearch optionFilterProp="label" placeholder={filters.accountId?'全部':'先选账号'} disabled={!filters.accountId} value={filters.tokenId} options={options(tokens.data,filters.tokenId,'上游 Key')} onChange={v=>setFilter({tokenId:v?String(v):undefined})}/></label>
            <label className="log-filter"><span>协议</span><Select allowClear placeholder="全部" value={filters.protocol} options={protocolOptions} onChange={v=>setFilter({protocol:v})}/></label>
            <label className="log-filter"><span>响应方式</span><Select allowClear placeholder="全部" value={filters.stream} options={[{value:'true',label:'流式'},{value:'false',label:'非流式'}]} onChange={v=>setFilter({stream:v})}/></label>
            <label className="log-filter"><span>尝试账单</span><Select allowClear placeholder="全部" value={filters.billing} options={billingFilterOptions} onChange={v=>setFilter({billing:v})}/></label>
            <label className="log-filter"><span>原因码</span><Select allowClear showSearch optionFilterProp="label" placeholder="全部" value={filters.errorCode} options={Object.entries(reasonLabels).map(([value,label])=>({value,label}))} onChange={v=>setFilter({errorCode:v})}/></label>
            <label className="log-filter"><span>请求 / 上游 ID</span><Input.Search placeholder="粘贴编号片段，回车应用" allowClear value={queryDraft} onChange={e=>setQueryDraft(e.target.value)} onSearch={v=>setFilter({q:v.trim()||undefined})}/></label>
            <label className="log-filter"><span>候选切换</span><span className="log-filter-switch"><Switch checked={!!filters.switched} onChange={v=>setFilter({switched:v?'true':undefined})}/>仅看已切换</span></label>
          </div>}
          <div className="log-filter-foot">
            <span className="log-filter-tags">{tags.length?tags.map(t=><Tag key={t.key} closable onClose={()=>setFilter(t.patch)}>{t.text}</Tag>):<span className="log-toolbar-meta">未设置筛选条件</span>}</span>
            <Space size={12}>
              {filtered&&<Button type="link" onClick={clearFilters}>清除筛选</Button>}
              <span className="log-toolbar-meta">{logs.data?'共 '+num(logs.data.total)+' 条 · ':''}{updatedLabel(logs.dataUpdatedAt, REFRESH_MS)}</span>
            </Space>
          </div>
        </div>
        {logs.error&&<Alert type="error" showIcon title={logs.error.message}/>}
        {summary.error&&<Alert type="error" showIcon title={'读取流量概览失败：'+summary.error.message}/>}
        <RequestSummaryStrip summary={summary.data} loading={summary.isPending} status={filters.status} errorCode={filters.errorCode} model={filters.model}
          onStatus={v=>setFilter({status:v})} onReason={v=>setFilter({errorCode:v})} onModel={v=>setFilter({model:v})}/>
        <Table<ProxyRequest> className="request-log-table log-rows-clickable log-align-middle" size="small" tableLayout="fixed" rowKey="id" dataSource={logs.data?.items} loading={logs.isPending} scroll={{x:1212}} onRow={v=>({onClick:()=>setSelected(v.id)})} rowClassName={v=>v.id===selected?'log-row-selected':''} locale={{emptyText:filtered
          ?<Empty description="没有符合筛选条件的请求"><Button onClick={clearFilters}>清除筛选</Button></Empty>
          :<Empty description="暂无转发请求；先配置上游站点与路由，再签发分发 Key"/>}} pagination={{current:page,pageSize,total:logs.data?.total,showSizeChanger:true,pageSizeOptions:pageSizeOptions.map(String),showTotal:t=>'共 '+num(t)+' 条',onChange:(p,s)=>setPaging(s!==pageSize?1:p,s)}} columns={columns}/>
      </>},
      {key:'billing',label:'账单补全',children:<BillingPanel/>},
      {key:'collection',label:'历史采集内核',children:<Collection/>},
    ]}/>
    <Drawer title="请求链路与账号切换" size="min(1200px, 100vw)" open={!!selected} onClose={()=>setSelected(undefined)} destroyOnHidden extra={detail.data?<Space size={8}>
      {/* 从一行证据回到同类样本：看这条请求是不是孤例，不用重新设一遍筛选。 */}
      <Button size="small" onClick={()=>{setFilter({keyId:String(detail.data.request.keyId)});setSelected(undefined)}}>只看该 Key</Button>
      <Button size="small" onClick={()=>{setFilter({model:detail.data.request.model});setSelected(undefined)}}>只看该模型</Button>
      <Link to={'/runtime?requestId='+encodeURIComponent(detail.data.request.id)}><Button size="small">查看决策链</Button></Link>
    </Space>:undefined}>
      {detail.error&&<Alert type="error" showIcon title="读取请求链路失败" description={detail.error.message} action={<Button size="small" onClick={()=>detail.refetch()}>重试</Button>} style={{marginBottom:16}}/>}
      {detail.isPending?<Skeleton active paragraph={{rows:10}}/>:detail.data&&<RequestDetailView detail={detail.data} keyName={detail.data.request.keyName}/>}
    </Drawer>
  </>;
}
