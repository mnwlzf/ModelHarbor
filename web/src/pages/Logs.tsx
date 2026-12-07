import {useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,Button,Card,Descriptions,Drawer,Empty,Input,Select,Space,Switch,Table,Tabs,Tag,Timeline,Tooltip,Typography} from 'antd';
import {ReloadOutlined} from '@ant-design/icons';
import {useQuery} from '@tanstack/react-query';
import {api,money,num,reasonText,type KeyPolicy,type RequestPage,type RequestDetail,type ProxyRequest,type SyncJob,type Usage} from '../api';
import {DecisionTable} from './RouteGateway';
import BillingPanel,{BillAmount,BillUsage} from './BillingPanel';
const statuses:Record<string,[string,string]>={running:['进行中','blue'],succeeded:['成功','green'],upstream_error:['上游拒绝','red'],outcome_unknown:['结果未知','orange'],stream_interrupted:['流中断','red'],cancelled:['已取消','default'],no_candidate:['无候选','orange'],rejected:['已拒绝','red'],interrupted:['进程中断','orange']};
const statusTag=(v:string)=><Tag color={statuses[v]?.[1]}>{statuses[v]?.[0]||v}</Tag>;
function UsageView({usage}:{usage:Usage}){return <span>输入 {num(usage.input)} / 输出 {num(usage.output)} / 缓存读 {num(usage.cacheRead)} / 写 {num(usage.cacheWrite)}<div className="muted">{usage.source==='upstream_reported'?'上游实报（缺项仍未知）':'上游未报告'}</div></span>}
const protocolNames:Record<string,string>={chat:'Chat',messages:'Messages',responses:'Responses',gemini:'Gemini'};
const shortNumber=(value:number|null|undefined)=>value==null?'—':num(value);
const elapsed=(ms:number)=>{const n=Math.max(0,Math.round(ms));if(n<1000)return n+' ms';if(n<10000)return (n/1000).toFixed(2)+' s';if(n<60000)return (n/1000).toFixed(1)+' s';const seconds=Math.floor(n/1000);return Math.floor(seconds/60)+'m '+seconds%60+'s'};
function LogSpeed({request}:{request:ProxyRequest}){
 const a=request.lastAttempt;const matched=a?.upstreamBilling.status==='matched';const output=matched?a?.upstreamBilling.output:a?.usage.output;const duration=a?.durationMs??0;
 const first=a?.ttftMs??null;const streamMs=first!=null&&first>0&&first<duration?duration-first:0;const streaming=request.stream&&streamMs>=500&&streamMs*2>=duration;const elapsedMs=streaming?streamMs:duration;
 const valid=request.status==='succeeded'&&output!=null&&output>0&&elapsedMs>0;
 const rate=valid?output!/(elapsedMs/1000):null;
 const speed=rate==null?'—':rate>=100?String(Math.round(rate)):rate.toFixed(1);
 return <Tooltip title={'输出 Token ÷ '+(streaming?'流式生成时长（总耗时减首响）':'总耗时')+'；'+(streaming?'满足流式段至少500ms且不少于总耗时一半。':'首响过晚或流式时段过短时，回退到总耗时。')}><span className="log-numeric">{speed}<span className="log-secondary">{speed==='—'?'':`tok/s${streaming?' · 流式':' · 平均'}`}</span></span></Tooltip>;
}
function LogUsage({request}:{request:ProxyRequest}){
 const a=request.lastAttempt;const bill=a?.upstreamBilling;const ledger=bill?.status==='matched';
 const usage=ledger?{input:bill.input,output:bill.output,cacheRead:bill.cacheRead,cacheWrite:bill.cacheCreation}:a?.usage??request.usage;
 const input=usage.input;const read=usage.cacheRead;const write=usage.cacheWrite;const cacheRate=input!=null&&input>0&&read!=null&&read>0?(read/input*100).toFixed(1)+'%':'';
 const hasUsage=usage.input!=null||usage.output!=null||usage.cacheRead!=null||usage.cacheWrite!=null;
 return <Tooltip title={(ledger?'Sub2API账单实报':'上游响应实报')+'：输入 '+shortNumber(input)+' / 输出 '+shortNumber(usage.output)+'；缓存读取 '+shortNumber(read)+(cacheRate?' / 读取占普通输入比例 '+cacheRate:'')+' / 写入 '+shortNumber(write)+'。— 表示未知，0 表示明确实报为零；普通输入与缓存读取在不同协议中的口径可能不同。'}><div className="log-usage">{hasUsage?<><span><b className="log-token-arrow">↑</b>{shortNumber(input)} <span className="log-token-separator">·</span> <b className="log-token-arrow">↓</b>{shortNumber(usage.output)}</span><span className="log-secondary">读 {shortNumber(read)}{cacheRate?` (${cacheRate})`:''} · 写 {shortNumber(write)}</span></>:<span className="log-secondary">—</span>}</div></Tooltip>;
}
function Collection(){
 const jobs=useQuery({queryKey:['sync-jobs'],queryFn:()=>api<SyncJob[]>('/sync-jobs')});
 const labels:Record<string,[string,string]>={complete:['完整','green'],partial:['部分完成','orange'],running:['采集中','blue'],pending:['待采集','default']};
 return <><Alert type="info" showIcon title="上游采集独立于本地转发日志" description="分页遍历、事务检查点、断点续采和去重已有测试；Sub2API 按请求补账已接入独立任务；New API 与完整历史日志回填仍待完成。只有遍历所有分页才能标记完整。"/><Button style={{margin:'16px 0'}} onClick={()=>jobs.refetch()}>刷新采集任务</Button>{jobs.error&&<Alert type="error" title={jobs.error.message}/>}<Table<SyncJob> rowKey="id" loading={jobs.isPending} dataSource={jobs.data} scroll={{x:780}} columns={[{title:'采集任务',dataIndex:'id'},{title:'范围',dataIndex:'scope'},{title:'完整性',dataIndex:'status',render:v=><Tag color={labels[v]?.[1]}>{labels[v]?.[0]||v}</Tag>},{title:'已采页数',dataIndex:'pages'},{title:'读取',dataIndex:'read'},{title:'新增',dataIndex:'inserted'},{title:'异常',dataIndex:'errorCode'}]}/></>;
}
export default function Logs(){
 const[model,setModel]=useState('');const[switched,setSwitched]=useState(false);const[page,setPage]=useState(1);const[pageSize,setPageSize]=useState(20);const[keyId,setKeyId]=useState<number>();const[status,setStatus]=useState<string>();const[selected,setSelected]=useState<string>();
 const[params,setParams]=useSearchParams();const tab=params.get('tab')||'requests';
 const changeTab=(key:string)=>{const next=new URLSearchParams(params);next.set('tab',key);setParams(next,{replace:true});};
 const logs=useQuery({queryKey:['requests',page,pageSize,keyId,status,model,switched],queryFn:()=>api<RequestPage>('/requests?page='+page+'&pageSize='+pageSize+(keyId?'&keyId='+keyId:'')+(status?'&status='+status:'')+(model?'&model='+encodeURIComponent(model):'')+(switched?'&switched=true':'')),refetchInterval:10000});
 const keys=useQuery({queryKey:['downstream-keys'],queryFn:()=>api<KeyPolicy[]>('/downstream-keys')});
 const detail=useQuery({queryKey:['request-detail',selected],queryFn:()=>api<RequestDetail>('/requests/'+selected),enabled:!!selected,refetchInterval:q=>q.state.data?.request.status==='running'?3000:q.state.data?.request.upstreamBilling.status==='pending'?15000:false});
 return <><div className="page-heading"><div><div className="eyebrow">REQUEST ROUTING TRACE</div><h1>调用日志</h1><p>从入口到每一次尝试，查看具体账号、Key、切换原因与关键数据。</p></div><Button icon={<ReloadOutlined/>} loading={logs.isFetching} onClick={()=>logs.refetch()}>刷新</Button></div>
 <Tabs activeKey={tab} onChange={changeTab} items={[{key:'requests',label:'转发请求',children:<>
 <Alert type="info" showIcon title="一条请求，多次尝试" description="点开请求查看完整账号切换时间线和每一步候选排除原因。模型响应用量立即记录；Sub2API 实际费用与缓存明细通过低频分页按请求 ID 补全。上游美元账单与本地额度估算分开展示。"/>
 <Space wrap style={{margin:'16px 0'}}><Select allowClear placeholder="全部分发 Key" style={{width:220}} value={keyId} options={keys.data?.map(k=>({value:k.id,label:k.name}))} onChange={v=>{setKeyId(v);setPage(1)}}/><Select allowClear placeholder="全部状态" style={{width:170}} value={status} options={Object.entries(statuses).map(([value,[label]])=>({value,label}))} onChange={v=>{setStatus(v);setPage(1)}}/><Input.Search placeholder="精确模型名称" allowClear style={{width:220}} onSearch={v=>{setModel(v.trim());setPage(1)}}/><Space><Switch checked={switched} onChange={v=>{setSwitched(v);setPage(1)}}/>仅看已切换</Space></Space>
 {logs.error&&<Alert type="error" title={logs.error.message}/>}
 <Table<ProxyRequest> className="request-log-table" size="small" tableLayout="fixed" rowKey="id" dataSource={logs.data?.items} loading={logs.isPending} scroll={{x:1088}} locale={{emptyText:<Empty description="暂无转发请求；先配置上游计费与路由，再签发分发 Key"/>}} pagination={{current:page,pageSize,total:logs.data?.total,showSizeChanger:true,showTotal:t=>'共 '+t+' 条',onChange:(p,s)=>{setPage(s!==pageSize?1:p);setPageSize(s)}}} columns={[
 {title:'时间',key:'time',width:103,render:(_,v)=><Tooltip title={v.id}><time className="log-time" dateTime={v.startedAt}>{new Date(v.startedAt).toLocaleDateString('zh-CN',{year:'numeric',month:'2-digit',day:'2-digit'})}<span className="log-secondary">{new Date(v.startedAt).toLocaleTimeString('zh-CN',{hour12:false})}</span></time></Tooltip>},
 {title:'状态',key:'status',width:66,render:(_,v)=><Tooltip title={v.errorCode?reasonText(v.errorCode):undefined}><span>{statusTag(v.status)}{v.attemptCount>1&&<span className="log-secondary log-switched">{v.attemptCount} 次尝试</span>}</span></Tooltip>},
 {title:<Tooltip title="请求使用的下游分发 Key">来源</Tooltip>,key:'source',width:90,render:(_,v)=><span className="log-wrap" title={v.keyName}>{v.keyName||'—'}</span>},
 {title:'提供商/账号',key:'provider',width:120,render:(_,v)=>v.lastAttempt?<Tooltip title={<><div>站点：{v.lastAttempt.siteName||'未知'}</div><div>账号：{v.lastAttempt.accountName||'未知'}</div><div>上游 Key：{v.lastAttempt.tokenName||'未知'}</div></>}><span className="log-provider-account"><span className="log-provider-name">{v.lastAttempt.siteName||'未知站点'}</span><span className="log-account-name">{v.lastAttempt.accountName||'未知账号'}</span></span></Tooltip>:<span className="log-secondary">未发起上游</span>},
 {title:'模型',key:'model',width:155,render:(_,v)=><span className="log-wrap log-model">{v.model}{v.lastAttempt?.upstreamModel&&v.lastAttempt.upstreamModel!==v.model&&<span className="log-secondary">→ {v.lastAttempt.upstreamModel}</span>}</span>},
 {title:'协议',key:'protocol',width:80,render:(_,v)=><span className="log-wrap">{protocolNames[v.protocol]||v.protocol}{v.lastAttempt?.upstreamProtocol&&v.lastAttempt.upstreamProtocol!==v.protocol&&<span className="log-secondary">→ {protocolNames[v.lastAttempt.upstreamProtocol]||v.lastAttempt.upstreamProtocol}</span>}<span className="log-secondary">{v.stream?'流式':'非流式'}</span></span>},
 {title:'用时',key:'duration',width:60,render:(_,v)=><Tooltip title={'总耗时 '+num(v.durationMs)+' ms'+(v.lastAttempt?.ttftMs!=null?'；最后一次首响 '+num(v.lastAttempt.ttftMs)+' ms':'')}><span className="log-numeric">{v.status==='running'?'进行中':elapsed(v.durationMs)}{v.lastAttempt?.ttftMs!=null&&<span className="log-secondary">首响 {elapsed(v.lastAttempt.ttftMs)}</span>}</span></Tooltip>},
 {title:'速度',key:'speed',width:70,render:(_,v)=><LogSpeed request={v}/>},
 {title:'用量/缓存',key:'usage',width:150,render:(_,v)=><LogUsage request={v}/>},
 {title:'花费',key:'cost',width:110,render:(_,v)=><div className="log-cost"><BillAmount billing={v.upstreamBilling}/><Tooltip title={'本地估算单位与上游 USD 独立；未知费用保留预占 '+money(v.reservedMicro)}><span className="log-secondary">本地 {money(v.costMicro)}</span></Tooltip></div>},
 {title:'详情',key:'detail',fixed:'right',width:84,render:(_,v)=><Button size="small" onClick={()=>setSelected(v.id)}>查看链路</Button>}
 ]}/></>},{key:'billing',label:'账单补全',children:<BillingPanel/>},{key:'collection',label:'历史采集内核',children:<Collection/>}]}/>
 <Drawer title="请求链路与账号切换" width={1200} open={!!selected} onClose={()=>setSelected(undefined)} destroyOnHidden>
 {detail.error&&<Alert type="error" title={detail.error.message}/>}
 {detail.isPending?<Card loading/>:detail.data&&<Space orientation="vertical" size={24} style={{width:'100%'}}>
  <Link to={'/probe-flow?tab=obs-events&trace='+encodeURIComponent(detail.data.request.id)}><Button size="small">查看决策链</Button></Link>
 <Descriptions bordered size="small" column={3} items={[
 {key:'id',label:'请求编号',children:<Typography.Text copyable>{detail.data.request.id}</Typography.Text>,span:3},
 {key:'key',label:'分发 Key',children:detail.data.request.keyName},{key:'model',label:'模型 / 协议',children:detail.data.request.model+' / '+detail.data.request.protocol},{key:'status',label:'结果',children:statusTag(detail.data.request.status)},
 {key:'routeVersion',label:'路由配置版本',children:detail.data.request.routeSnapshot?.version?'v'+detail.data.request.routeSnapshot?.version:'历史未记录',span:3},
 {key:'time',label:'开始时间',children:new Date(detail.data.request.startedAt).toLocaleString()},{key:'duration',label:'总耗时',children:detail.data.request.durationMs+' ms'},{key:'attempts',label:'尝试次数',children:detail.data.request.attemptCount},
 {key:'bill',label:'上游实际账单',children:<BillAmount billing={detail.data.request.upstreamBilling}/>,span:3},{key:'usage',label:'最终尝试响应 Token',children:<UsageView usage={detail.data.request.usage}/>,span:3},
 {key:'cost',label:'所有尝试费用',children:money(detail.data.request.costMicro)},{key:'reserve',label:'未知费用保留预占',children:money(detail.data.request.reservedMicro)},{key:'error',label:'原因',children:reasonText(detail.data.request.errorCode)}
 ]}/>
 <Timeline items={detail.data.attempts.map((a,i)=>({color:a.status==='succeeded'?'green':a.status==='running'?'blue':'red',content:<Card title={<Space wrap><Tag>尝试 {a.sequence}</Tag><strong>{a.siteName} / {a.accountName} / {a.tokenName}</strong>{statusTag(a.status)}{i>0&&<Tag color="orange">由上一候选切换</Tag>}</Space>}>
 <Descriptions size="small" column={3} items={[
 {key:'target',label:'实际模型',children:a.upstreamModel},{key:'http',label:'HTTP 状态',children:a.httpStatus||'未收到响应'},{key:'reason',label:'结束原因',children:reasonText(a.reason)},
 {key:'duration',label:'耗时',children:a.durationMs+' ms'},{key:'ttft',label:'首响应 / 首数据',children:a.ttftMs==null?'未知':a.ttftMs+' ms'},{key:'bytes',label:'已转发',children:a.responseBytes+' 字节'},
 {key:'path',label:'协议链路',children:a.protocol+' → '+(a.upstreamProtocol||a.protocol),span:3},{key:'bill',label:'上游账单用量',children:<BillUsage billing={a.upstreamBilling}/>,span:3},{key:'amount',label:'实际费用（USD）',children:<BillAmount billing={a.upstreamBilling}/>,span:3},{key:'usage',label:'原响应 Token',children:<UsageView usage={a.usage}/>,span:3},
 {key:'cost',label:'本次费用',children:money(a.costMicro)},{key:'source',label:'费用来源',children:a.costSource},{key:'upstream',label:'上游响应 X-Request-ID',children:a.upstreamRequestId||'未提供'},{key:'clientId',label:'Sub2API X-Client-Request-ID',children:a.upstreamClientRequestId||'历史未采集或上游未提供',span:3},{key:'billingId',label:'账单关联 ID',children:a.upstreamBilling.requestId||'缺少精确关联依据',span:3}]}/>
 <details style={{marginTop:16}}><summary>查看当时的候选与排除原因（{a.decision.candidates.length} 个 · {a.decision.routeVersion?'v'+a.decision.routeVersion:'历史版本未知'}）</summary><DecisionTable decision={a.decision}/></details>
 </Card>}))}/>
 {detail.data.attempts.length===0&&<Alert type="warning" title="此请求未发起上游尝试" description={reasonText(detail.data.request.errorCode)}/>}
 <details><summary>最后一次选路快照</summary><DecisionTable decision={detail.data.request.decision}/></details>
 </Space>}
 </Drawer></>;
}
