import {useEffect,useMemo,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,Button,Card,Descriptions,Empty,Input,Select,Space,Table,Tabs,Tag,Tooltip} from 'antd';
import {ArrowRightOutlined,ReloadOutlined} from '@ant-design/icons';
import {useQuery} from '@tanstack/react-query';
import {api,type Account,type BillingSyncAccount,type ConsumptionDay,type ConsumptionGroup,type ConsumptionRecord,type ConsumptionRecordPage,type ConsumptionReport,type Site} from '../../api';
import {businessToday,changeText,combinedTokens,compactTokens as tokens,coverage,dayCount,freshnessState,freshnessText,pauseSummary,presetRange,probeCallText,rateLabel,shiftDay,usd,usdPrecise} from '../../consumption';
import StatGrid,{type StatItem} from '../../components/StatGrid';
import {businessZoneName,formatTime} from '../../time';
import {refreshEvery,updatedLabel} from '../../refresh';

const count=(n:number)=>n.toLocaleString('zh-CN');
// 预设窗口按服务端配置的业务时区切日，标签同时写出时区名，避免“今日”被读成浏览器本地日。
const presets=()=>[{value:'today',label:'今日（'+businessZoneName()+'）'},{value:'yesterday',label:'昨日（'+businessZoneName()+'）'},{value:'7d',label:'近 7 天'},{value:'30d',label:'近 30 天'},{value:'custom',label:'自定义'}];
// 维度表签的顺序就是这里：URL 里的 costDim 只认这几个键，别的值回落模型维度。
const DIMENSION_KEYS=['models','sites','accounts','tokens','keys'];
const dayStates:Record<string,[string,string]>= {settled:['已结清','green'],partial:['有待补账','orange'],today:['今日进行中','blue'],empty:['无记录','default']};
const statusLabels:Record<string,[string,string]>={matched:['已对账','green'],pending:['待补账','blue'],expired:['超出回补期','orange'],unmatchable:['无法对账','orange'],detached:['已隔离','orange'],not_applicable:['无需对账','default']};

// embedded：被「流量与金额」页签嵌入时只藏页头（标题 + 新鲜度 + 刷新 + 账单补全入口），
// 其余查询、筛选、表格与口径说明一行不动；独立访问时表现不变。
export default function Consumption({embedded=false}:{embedded?:boolean}){
 // today 只算一次会停在打开页面那天：按分钟推进一个 tick，跨业务时区零点后"今日/近 7 天"
 // 必须跟着换日期，否则页面会静默查询旧的一天。
 const[tick,setTick]=useState(()=>Date.now());
 useEffect(()=>{const timer=setInterval(()=>setTick(Date.now()),60000);return()=>clearInterval(timer)},[]);
 const today=useMemo(()=>businessToday(new Date(tick)),[tick]);
 // 全部筛选写在 URL 上，并加 cost 前缀：它与「请求」页签共用同一屏，不加前缀两组条件
 // 会互相覆盖；分享链接也能把「哪个站点、哪几天、哪一页」一起带过去。
 const[params,setParams]=useSearchParams();
 const costGet=(key:string)=>params.get('cost'+key)||'';
 const costSet=(patch:Record<string,string|undefined>)=>{const next=new URLSearchParams(params);for(const[key,value]of Object.entries(patch)){if(value)next.set('cost'+key,value);else next.delete('cost'+key)}setParams(next,{replace:true})};
 const positiveInt=(raw:string)=>{const value=Number(raw);return Number.isInteger(value)&&value>0?value:undefined};
 // 预设窗口不存起止日期，每次按今天的业务日重算：跨零点后自动滚到新的 7 天，
 // 而不是继续查昨天打开页面时那一段。
 const storedPreset=costGet('Preset');
 const preset=presets().some(option=>option.value===storedPreset)?storedPreset:(costGet('Start')&&costGet('End')?'custom':'7d');
 const range=useMemo(()=>{
  if(preset!=='custom'){const next=presetRange(preset,today);if(next)return{preset,start:next.start,end:next.end}}
  const start=costGet('Start')||today;const end=costGet('End')||today;
  return{preset:'custom',start:start>end?end:start,end:start>end?start:end};
 },[preset,today,params]);
 const siteId=positiveInt(costGet('SiteId'));
 const accountId=positiveInt(costGet('AccountId'));
 const accountLabel=costGet('AccountLabel');
 const tokenId=positiveInt(costGet('TokenId'));
 const keyId=positiveInt(costGet('KeyId'));
 const keyLabel=costGet('KeyLabel');
 const model=costGet('Model')||undefined;
 const page=Math.max(1,Number(costGet('Page'))||1);
 const dimension=DIMENSION_KEYS.includes(costGet('Dim'))?costGet('Dim'):'models';
 const setPage=(value:number)=>costSet({Page:value>1?String(value):undefined});
 const setDimension=(key:string)=>costSet({Dim:key==='models'?undefined:key});
 // 报表与明细共用同一段窗口与筛选，只有明细多一个页码。
 const ledgerQuery=(start:string,end:string)=>{
  const q=new URLSearchParams({start,end});
  if(siteId)q.set('siteId',String(siteId));
  if(accountId)q.set('accountId',String(accountId));
  if(tokenId)q.set('tokenId',String(tokenId));
  if(model)q.set('model',model);
  if(keyId)q.set('keyId',String(keyId));
  return q.toString();
 };
 const query=ledgerQuery(range.start,range.end);
 // 与当前窗口等长的上一周期，只用于回答「变好还是变坏」：上一周期必须落在后端
 // 可用的 31 天窗口内，否则宁可不显示对比，也不拿一段残缺区间冒充「上期」。
 const previous=useMemo(()=>{
  const days=dayCount(range.start,range.end);
  const start=shiftDay(range.start,-days);
  return start>=shiftDay(today,-30)?{start,end:shiftDay(range.start,-1)}:null;
 },[range.start,range.end,today]);
 const previousQuery=previous?ledgerQuery(previous.start,previous.end):'';
 const report=useQuery({queryKey:['consumption',query],queryFn:()=>api<ConsumptionReport>('/consumption?'+query),refetchInterval:refreshEvery.report});
 const previousReport=useQuery({queryKey:['consumption',previousQuery],queryFn:()=>api<ConsumptionReport>('/consumption?'+previousQuery),enabled:!!previousQuery,staleTime:120000});
 const records=useQuery({queryKey:['consumption-records',query,page],queryFn:()=>api<ConsumptionRecordPage>('/consumption/records?'+query+'&page='+page+'&pageSize=20')});
 const sites=useQuery({queryKey:['sites'],queryFn:()=>api<Site[]>('/sites')});
 // A ledger group can still point at a site that was deleted afterwards. Its
 // accounts no longer exist, so the site-scoped admin list would answer 404 and
 // blank the whole drill-down; those rows fall back to the ledger's own groups.
 const siteExists=!!siteId&&(sites.data||[]).some(site=>site.id===siteId);
 const accounts=useQuery({queryKey:['site-accounts',siteId],queryFn:()=>api<Account[]>('/sites/'+siteId+'/accounts'),enabled:siteExists});
 const data=report.data;
 // A paused gate has no dedicated reason in the report, so only while a pause is
 // actually reported read the local billing status for the concrete error codes
 // (origin-scoped 403/WAF/invalid payload pauses stop every account on a site).
 const pausedNow=(data?.freshness.pausedAccounts||0)>0;
 const billing=useQuery({queryKey:['billing-sync'],queryFn:()=>api<BillingSyncAccount[]>('/billing-sync'),enabled:pausedNow,staleTime:30000});
 const pauseText=pauseSummary((billing.data||[]).filter(item=>item.paused).map(item=>item.lastError));
 // Deleted entities must not render as a dangling " / " or an empty label.
 const groupLabel=(detail:string|undefined,name:string|undefined,fallback:string)=>[detail,name].filter(Boolean).join(' / ')||fallback;
 // Filter options come from the report itself: it is the only source that still
 // knows keys and models already deleted upstream but present in the ledger.
 const modelOptions=useMemo(()=>[...new Set((data?.models||[]).map(g=>g.name))].sort().map(name=>({value:name,label:name})),[data?.models]);
 const keyOptions=useMemo(()=>{
  const list=(data?.keys||[]).map(g=>({value:g.keyId,label:g.name}));
  return keyId&&!list.some(option=>option.value===keyId)?[{value:keyId,label:keyLabel||'分发 Key #'+keyId},...list]:list;
 },[data?.keys,keyId,keyLabel]);
 // The account drill-down must stay usable without picking a site first. Options
 // still follow the page's data sources: the site-scoped admin list while that
 // site exists, otherwise the ledger's own account groups.
 const accountOptions=useMemo(()=>{
  const list=siteExists?(accounts.data||[]).map(a=>({value:a.id,label:a.name})):(data?.accounts||[]).map(g=>({value:g.accountId,label:groupLabel(g.detail,g.name,'账号 #'+g.accountId)}));
  return accountId&&!list.some(option=>option.value===accountId)?[{value:accountId,label:accountLabel||'账号 #'+accountId},...list]:list;
 },[siteExists,accounts.data,data?.accounts,accountId,accountLabel]);
 // 站点选项只来自 /sites：siteId 指向已删除站点时要补一个兜底项，
 // 否则 Select 只显示裸数字 ID，看起来像查询出错。
 const siteOptions=useMemo(()=>{
  const list=(sites.data||[]).map(site=>({value:site.id,label:site.name}));
  return siteId&&!list.some(option=>option.value===siteId)?[{value:siteId,label:'站点 #'+siteId+'（已删除）'},...list]:list;
 },[sites.data,siteId]);
 const anyFilter=!!(siteId||accountId||tokenId||model||keyId);
 // 预设只写「预设名」，起止日期交给 range 每次按今天重算；自定义才写具体日期。
 const pickPreset=(value:string)=>value==='custom'?costSet({Preset:'custom',Start:range.start,End:range.end,Page:undefined}):costSet({Preset:value,Start:undefined,End:undefined,Page:undefined});
 // 换站点或换账号必须一并清掉 tokenId（同 filterBy）：上游 Key 属于原站点，
 // 留着就会在新站点范围内做越权筛选，还常常查出空结果。
 const pickSite=(value:number|undefined)=>costSet({SiteId:value?String(value):undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined,Page:undefined});
 const pickAccount=(value:number|undefined)=>costSet({AccountId:value?String(value):undefined,AccountLabel:value?accountOptions.find(option=>option.value===value)?.label:undefined,TokenId:undefined,Page:undefined});
 // 起始日最多回看 30 天（后端可用窗口 ConsumptionWindowDays=31，含今天），
 // 清空时回退到默认近 7 天，不能把 start='' 发给后端（会得到 invalid start day）。
 const pickStart=(value:string)=>value?costSet({Preset:'custom',Start:value,Page:undefined}):costSet({Preset:'7d',Start:undefined,End:undefined,Page:undefined});
 const pickEnd=(value:string)=>costSet({Preset:'custom',End:value,Page:undefined});
 const clearFilters=()=>costSet({SiteId:undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined,Model:undefined,KeyId:undefined,KeyLabel:undefined,Page:undefined});
 const filterBy=(kind:string,row:ConsumptionGroup)=>{
  if(kind==='sites')costSet({SiteId:row.siteId?String(row.siteId):undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined,Page:undefined});
  else if(kind==='accounts')costSet({SiteId:String(row.siteId||siteId),AccountId:row.accountId?String(row.accountId):undefined,AccountLabel:row.name,TokenId:undefined,Page:undefined});
  else if(kind==='tokens')costSet({TokenId:row.tokenId?String(row.tokenId):undefined,Page:undefined});
  else if(kind==='keys')costSet({KeyId:row.keyId?String(row.keyId):undefined,KeyLabel:row.name,Page:undefined});
  else costSet({Model:row.name,Page:undefined});
 };
 const dims:[string,string,ConsumptionGroup[]][]=[['models','按模型',data?.models||[]],['sites','按站点',data?.sites||[]],['accounts','按账号',data?.accounts||[]],['tokens','按上游 Key',data?.tokens||[]],['keys','按分发 Key',data?.keys||[]]];
 const rows=dims.find(([key])=>key===dimension)?.[2]||[];
 // 与上一周期对比只回答「变好还是变坏」，不改变本页任何合计口径；取不到完整
 // 上一周期（超出 31 天可用窗口）时宁可不显示，也不拿残缺区间冒充「上期」。
 // 对比用合计（业务 + 探测），否则探测多起来时「比上期少了」会是一句假话。
 const spendChange=changeText(data?.totals.combinedActualUsd==null?null:Number(data.totals.combinedActualUsd),previousReport.data?.totals.combinedActualUsd==null?null:Number(previousReport.data.totals.combinedActualUsd));
 const requestChange=changeText(data?.totals.requests,previousReport.data?.totals.requests);
 const compareHint=previous&&previousReport.data?`对比窗口：${previous.start} 至 ${previous.end}，长度与当前窗口相同`:'当前窗口没有可对照的完整上一周期（后端可用范围 31 天），因此不显示增减';
 // 探测消耗是上游真实计费，但不对应任何下游请求：合计里要有它，卡片上也必须单列，
 // 否则「实际消费」既解释不了账单、又会被误读成全是下游流量花的。
 const probe=data?.totals.probe;
 const probeCalls=probe?.calls||0;
 const probeNote=data?probeCallText(probe):'读取中';
 const combinedTokenText=combinedTokens((data?.totals.input||0)+(data?.totals.output||0)+(data?.totals.cacheRead||0)+(data?.totals.cacheCreation||0),probe);
 const summaryCards:StatItem[]=[
  {key:'spend',label:'实际消费 · USD',badge:'上游实报',value:usd(data?.totals.combinedActualUsd),loading:report.isPending,
   hint:'合计 = 下游业务已对账的实际计费 + 探测调用被上游扣掉的费用；待补账与无法对账不按 0 参与合计。增减是与上一等长周期相比的结果。',
   note:<>{`业务 ${usd(data?.totals.actualUsd)} · 探测 ${usd(probe?.actualUsd)}`}{(data?.totals.quotaDerived||0)>0?` · 其中 ${count(data!.totals.quotaDerived)} 条业务账单由额度换算`:''}
     {spendChange&&<Tooltip title={compareHint}><span className={spendChange.tone==='up'?'cost-red':'stat-down'}> · {spendChange.text}</span></Tooltip>}</>},
  {key:'probe',label:'其中探测消耗 · USD',badge:'上游计费',value:probeCalls?usd(probe?.actualUsd):'—',loading:report.isPending,
   hint:'探测是真实的上游调用，账本里同样按 client:<id> 记一笔。金额只在探测命中账本后才有；未命中的探测只算 token，不按 0 计费。按分发 Key 过滤时探测不参与（探测没有下游 Key）。',
   note:probeNote},
  {key:'listed',label:'标准费用 · USD',badge:'倍率前',value:usd(data?.totals.combinedListedUsd),loading:report.isPending,hint:'上游原价合计（倍率之前），含探测，只作对照，不参与本地记账。',note:`业务 ${usd(data?.totals.listedUsd)} · 探测 ${usd(probe?.listedUsd)}`},
  {key:'requests',label:'下游请求',badge:'去重',value:count(data?.totals.requests||0),loading:report.isPending,hint:'按请求 ID 去重：一次请求即使换了多次上游候选，也只算一条。探测不是下游请求，不计入这里。',
   note:<>{`Token 合计 ${tokens(combinedTokenText)}（含探测）`}
     {requestChange&&<Tooltip title={compareHint}><span className="stat-down"> · {requestChange.text}</span></Tooltip>}</>},
  {key:'coverage',label:'数据覆盖',badge:'业务口径',value:coverage(data?.totals),loading:report.isPending,hint:'只统计下游业务账单：已匹配 = 上游日志里找到并精确对上的账单；待补账与无法对账算「应匹配」里还没拿到的部分。探测不进补账队列，故不参与这个比例。',note:`待补账 ${count(data?.totals.pending||0)} · 无法对账 ${count(data?.totals.unknown||0)} · 已对账 ${count(data?.totals.matched||0)} 条`},
 ];
 return <Space orientation="vertical" size={16} style={{width:'100%'}}>
 {!embedded&&<div className="page-heading"><div><div className="eyebrow">UPSTREAM LEDGER</div><h1>金额数据</h1><p>Sub2API 上游日志级实际消费，按请求精确对账，最多延迟约 5 分钟。</p></div><Space><span className="muted">{updatedLabel(report.dataUpdatedAt, refreshEvery.report)}</span><Button icon={<ReloadOutlined/>} loading={report.isFetching} onClick={()=>{setTick(Date.now());report.refetch();records.refetch();}}>刷新</Button><Link to="/traffic?tab=billing"><Button type="primary" ghost icon={<ArrowRightOutlined/>}>账单补全</Button></Link></Space></div>}
 <Alert type="info" showIcon title="金额只来自上游日志，不用本地估算补齐" description="按账号 + X-Client-Request-ID + 模型精确关联上游 usage 记录；待补账、无法对账单独计数，不按 0 参与合计。探测与业务共用同一份上游账本，所以实际消费是两者之和，卡片会分别标出。美元账单与本地记账单位额度分开展示，互不冲抵。日账按业务时区划分，与上游查询时带的时区一致。"/>
 {report.error&&<Alert type="error" showIcon title={report.error.message}/>}
 <Space wrap size={12} className="consumption-filters">
  <Select value={range.preset} options={presets()} style={{width:150}} onChange={pickPreset}/>
  {range.preset==='custom'&&<Space size={6}><Input type="date" value={range.start} min={shiftDay(today,-30)} max={range.end>today?today:range.end} onChange={e=>pickStart(e.target.value)}/><span className="muted">至</span><Input type="date" value={range.end} min={range.start} max={today} onChange={e=>pickEnd(e.target.value)}/></Space>}
  <Select allowClear placeholder="全部站点" style={{width:160}} value={siteId} options={siteOptions} onChange={pickSite}/>
  <Select allowClear showSearch optionFilterProp="label" placeholder="全部账号" style={{width:170}} value={accountId} options={accountOptions} onChange={pickAccount}/>
  <Select allowClear showSearch optionFilterProp="label" placeholder="全部模型（上游名称）" style={{width:210}} value={model} options={modelOptions} onChange={v=>costSet({Model:v,Page:undefined})}/>
  <Select allowClear showSearch optionFilterProp="label" placeholder="全部分发 Key" style={{width:190}} value={keyId} options={keyOptions} onChange={v=>costSet({KeyId:v?String(v):undefined,KeyLabel:keyOptions.find(option=>option.value===v)?.label,Page:undefined})}/>
  {tokenId&&<Tag closable onClose={()=>costSet({TokenId:undefined,Page:undefined})}>上游 Key #{tokenId}</Tag>}
  {anyFilter&&<Button type="link" onClick={clearFilters}>清除筛选</Button>}
 </Space>
 <StatGrid items={summaryCards}/>
 <Card size="small" title="费用构成 · 业务请求（USD）" extra={<span className="muted">探测只有实报总额，没有分段</span>} loading={report.isPending}>
  <Descriptions size="small" column={{xs:2,sm:2,md:4}} items={[
   {key:'inputCost',label:'输入',children:<b className="log-numeric">{usdPrecise(data?.totals.inputCostUsd)}</b>},
   {key:'outputCost',label:'输出',children:<b className="log-numeric">{usdPrecise(data?.totals.outputCostUsd)}</b>},
   {key:'cacheReadCost',label:'缓存读',children:<b className="log-numeric">{usdPrecise(data?.totals.cacheReadCostUsd)}</b>},
   {key:'cacheCreationCost',label:'缓存写',children:<b className="log-numeric">{usdPrecise(data?.totals.cacheCreationCostUsd)}</b>},
  ]}/>
  <p className="muted" style={{margin:'10px 0 0'}}>四段之和 = 业务标准费用 {usdPrecise(data?.totals.listedUsd)}，业务标准费用 × 记录倍率 = 业务实际费用 {usdPrecise(data?.totals.actualUsd)}；合计实际消费 {usdPrecise(data?.totals.combinedActualUsd)} = 业务 + 探测 {usdPrecise(probe?.actualUsd)}。任一段为 — 表示上游没有提供，不按 0 补齐。</p>
 </Card>
 <Freshness data={data} reason={pauseText}/>
 <Card title="每日实际消费" extra={<Tag color="green">{businessZoneName()+' 日账'}</Tag>}>
  <p className="muted" style={{margin:'0 0 12px'}}>点击日期查看当天明细。未拿到上游金额的日期保留空缺，不按 0 绘制。</p>
  <DailyTrend days={data?.days||[]} onPick={day=>costSet({Preset:'custom',Start:day,End:day,Page:undefined})}/>
 </Card>
 <Card title="维度拆分" extra={<span className="muted">金额来自上游账单；条数为已对账的日志行</span>}>
  <Tabs activeKey={dimension} onChange={setDimension} items={dims.map(([key,label])=>({key,label,children:<DimensionTable rows={key===dimension?rows:[]} kind={key} onFilter={row=>filterBy(key,row)}/>}))}/>
 </Card>
 <Card title="账单明细" extra={<span className="muted">共 {count(records.data?.total||0)} 条 · 读取只查本地账目</span>}>
  {records.error&&<Alert type="error" showIcon title={records.error.message}/>}
  <Table<ConsumptionRecord> className="request-log-table" size="small" rowKey={v=>v.requestId+':'+v.sequence} loading={records.isPending} dataSource={records.data?.items} scroll={{x:1500}} locale={{emptyText:<Empty description="所选范围暂无上游账单记录；后台每 5 分钟按账号补账一次"/>}} pagination={{current:page,pageSize:20,total:records.data?.total,showSizeChanger:false,showTotal:t=>'共 '+t+' 条',onChange:p=>setPage(p)}} columns={[
   {title:'时间',width:132,render:(_,v)=><>{v.matchedAt?formatTime(v.matchedAt):<span className="muted">未入账</span>}<div className="muted">{v.day} · {businessZoneName()}</div></>},
   {title:'模型',width:170,render:(_,v)=><span className="log-wrap">{v.model}</span>},
   {title:'站点 / 账号 / Key',width:220,render:(_,v)=><span className="log-wrap">{v.siteName||'站点 #'+v.siteId}<div className="muted">{v.accountName||'账号 #'+v.accountId} · {v.tokenName||'上游 Key #'+v.tokenId}</div><div className="muted">{v.keyName||'分发 Key #'+v.keyId}</div></span>},
   {title:'实际费用',width:120,render:(_,v)=><Tooltip title={v.actualUsd==null?'上游未提供金额':v.actualUsd}><span className="log-numeric">{usd(v.actualUsd)}{v.costSource==='quota_derived'&&<Tag>额度换算</Tag>}{v.costSource==='rate_derived'&&<Tag>按倍率派生</Tag>}</span></Tooltip>},
   {title:'标准费用',width:110,render:(_,v)=><span className="log-numeric">{usd(v.listedUsd)}</span>},
   {title:'输入费用',width:96,render:(_,v)=><span className="log-numeric">{usdPrecise(v.inputCostUsd)}</span>},
   {title:'输出费用',width:96,render:(_,v)=><span className="log-numeric">{usdPrecise(v.outputCostUsd)}</span>},
   {title:'缓存读费用',width:104,render:(_,v)=><span className="log-numeric">{usdPrecise(v.cacheReadCostUsd)}</span>},
   {title:'缓存写费用',width:104,render:(_,v)=><span className="log-numeric">{usdPrecise(v.cacheCreationCostUsd)}</span>},
   {title:<Tooltip title="这一行的计费倍率：标准费用 × 倍率 = 实际费用；— 表示上游没有给出">倍率</Tooltip>,width:76,render:(_,v)=><span className="log-numeric">{rateLabel(v.rateMultiplier)}</span>},
   {title:'用量 / 缓存',width:180,render:(_,v)=><span className="log-numeric">↑{tokens(v.input)} · ↓{tokens(v.output)}<div className="muted">读 {tokens(v.cacheRead)} · 写 {tokens(v.cacheCreation)}</div></span>},
   {title:'状态',width:96,render:(_,v)=><Tag color={statusLabels[v.status]?.[1]}>{statusLabels[v.status]?.[0]||v.status}</Tag>},
   {title:'关联',width:170,render:(_,v)=><Tooltip title={'在请求列表里查 '+v.requestId}><Link className="log-wrap" to={'/traffic?tab=requests&q='+encodeURIComponent(v.requestId)}>{v.requestId.slice(0,12)}…</Link></Tooltip>}
  ]}/>
 </Card>
 <details className="consumption-notes"><summary>数据口径与边界</summary><ul>
  <li>金额取自 Sub2API <code>/api/v1/usage</code> 的 <code>actual_cost</code>（实际计费）与 <code>total_cost</code>（标准费用）；<code>quota_derived</code> 表示该条由额度换算得出，页面会单独标注。</li>
  <li>分段成本取自同一条日志的 <code>input_cost</code> / <code>output_cost</code> / <code>cache_read_cost</code> / <code>cache_creation_cost</code>：四段之和等于标准费用，标准费用 × 该行 <code>rate_multiplier</code> 才是实际计费。上游没给的分段显示为 <b>—</b>，不按 0 补齐，也不据此推算合计；构成或倍率与上游金额对不上时，日志页会用橙色标签标出，页面不会自动改正上游的数字。</li>
  <li>待补账指本地已有请求、上游日志尚未入账；超出 7 天回补期或缺少关联 ID 的记录归入无法对账。两者都不参与金额合计，也不会显示为 0。</li>
  <li><b>探测消耗并入合计</b>：模型池探测是真实的上游调用，账本里同样按 <code>client:&lt;id&gt;</code> 记一笔，所以「实际消费」= 下游业务 + 探测。探测只取账本实报金额（按账号 + request id 匹配，不看模型大小写），未命中的探测只计 token 并标为「金额待对账」，不按 0 计费。探测没有下游 Key，因此按分发 Key 过滤时它不参与；「下游请求」「数据覆盖」「待补账」仍是业务口径。</li>
  <li>一次下游请求可能产生多次上游尝试，账单条数按每次尝试计；下游请求按请求 ID 去重。</li>
  <li>采集每 5 分钟一轮，页间至少间隔 1 分钟并带抖动，受账号/同源小时预算与上游限流约束，因此极端情况下延迟会超过 5 分钟，页面以“最近补账时间”与“最久待补账”如实展示。</li>
  <li>本页只读取本地已对账账目，打开页面不会调用上游；美元金额不冲抵本地记账单位的预占与额度。</li>
 </ul></details>
 </Space>;
}

function Freshness({data,reason}:{data?:ConsumptionReport;reason?:string}){
 if(!data)return null;
 const f=data.freshness;
 const pendingFor=f.oldestPendingAt?Math.max(0,Math.round((Date.now()-new Date(f.oldestPendingAt).getTime())/60000)):null;
 const state=freshnessState(f);
 const tone=state==='ok'?'green':state==='paused'?'red':'orange';
 return <Card size="small" className="consumption-freshness">
  <Space wrap size={[26,10]}>
   <Tag color={tone}>{freshnessText(state)}</Tag>
   <span>最近补账 <b>{formatTime(f.lastMatchedAt)}</b></span>
   <span>采集心跳 <b>{formatTime(f.lastCollectionAt)}</b></span>
   <span>最久待补账 <b>{pendingFor==null?'—':pendingFor+' 分钟'}</b></span>
   <span>下次查询 <b>{formatTime(f.nextAttemptAt)}</b></span>
   <span>目标延迟 <b>≤ {Math.round(f.targetSeconds/60)} 分钟</b></span>
   {f.pausedAccounts>0&&<span className="cost-red">已暂停账号 {f.pausedAccounts}{reason?` · ${reason}`:' · 站点级暂停会停用该站点全部账号'}</span>}
   <Link to="/traffic?tab=billing" className="muted">查看采集状态 ↗</Link>
  </Space>
 </Card>;
}

function DailyTrend({days,onPick}:{days:ConsumptionDay[];onPick:(day:string)=>void}){
 if(!days.length)return <Empty description="所选日期暂无趋势数据"/>;
 // 柱高按合计（业务 + 探测）画：账单里那笔钱确实发生了，只画业务会把这一天画矮。
 const totalOf=(d:ConsumptionDay)=>d.combinedActualUsd??d.actualUsd;
 const maximum=Math.max(0.000001,...days.map(d=>Number(totalOf(d)||0)));
 return <div className="consumption-chart" style={{gridTemplateColumns:`repeat(${days.length},minmax(46px,1fr))`}}>{days.map(d=><button type="button" key={d.day} className="consumption-day" onClick={()=>onPick(d.day)} title={`${d.day} 合计 ${usd(totalOf(d))}（业务 ${usd(d.actualUsd)} · 探测 ${usd(d.probe?.actualUsd)}，${probeCallText(d.probe)}） · 标准 ${usd(d.combinedListedUsd??d.listedUsd)} · 输入 ${usdPrecise(d.inputCostUsd)} / 输出 ${usdPrecise(d.outputCostUsd)} / 缓存读 ${usdPrecise(d.cacheReadCostUsd)} / 缓存写 ${usdPrecise(d.cacheCreationCostUsd)}`}>
  <span className="consumption-day-value">{usd(totalOf(d),4)}</span>
  <span className={`consumption-day-track${totalOf(d)==null?' is-missing':''}`}>{totalOf(d)!=null&&<span style={{height:Number(totalOf(d))===0?2:`${Math.max(3,Number(totalOf(d))/maximum*100)}%`}}/>}</span>
  <span className="consumption-day-label">{d.day.slice(5)}</span>
  <span className={`consumption-day-state is-${d.state}`}>{dayStates[d.state]?.[0]||d.state}</span>
 </button>)}</div>;
}

function DimensionTable({rows,kind,onFilter}:{rows:ConsumptionGroup[];kind:string;onFilter:(row:ConsumptionGroup)=>void}){
 // 排序、占比与柱宽都看合计：探测只发生在某些站点/账号时，那张表仍然按真实花费排序。
 const totalOf=(row:ConsumptionGroup)=>row.combinedActualUsd??row.actualUsd;
 const maximum=Math.max(0.000001,...rows.map(r=>Number(totalOf(r)||0)));
 return <Table<ConsumptionGroup> className="request-log-table" size="small" rowKey={v=>v.kind+':'+v.id+':'+v.name} dataSource={rows} pagination={rows.length>20?{pageSize:20}:false} scroll={{x:1400}} locale={{emptyText:<Empty description="所选范围没有已对账的账单记录"/>}} columns={[
  {title:kind==='models'?'模型':kind==='sites'?'站点':kind==='accounts'?'账号':kind==='tokens'?'上游 Key':'分发 Key',render:(_,v)=><span className="log-wrap">{v.name}{v.detail&&<div className="muted">{v.detail}</div>}</span>},
  {title:'实际费用',width:150,render:(_,v)=><Tooltip title={`合计 ${v.combinedActualUsd??v.actualUsd??'上游未提供金额'}（业务 ${v.actualUsd??'未取得'} · 探测 ${v.probe?.actualUsd??'—'}）`}><span className="log-numeric">{usd(totalOf(v))}{(v.quotaDerived||0)>0&&<div className="muted">{v.quotaDerived} 条额度换算</div>}{(v.probe?.calls||0)>0&&<div className="muted">含探测 {v.probe!.calls} 次 {usd(v.probe!.actualUsd)}</div>}</span></Tooltip>},
  {title:'标准费用',width:120,render:(_,v)=><span className="log-numeric">{usd(v.combinedListedUsd??v.listedUsd)}</span>},
  {title:'输入费用',width:96,render:(_,v)=><span className="log-numeric">{usdPrecise(v.inputCostUsd)}</span>},
  {title:'输出费用',width:96,render:(_,v)=><span className="log-numeric">{usdPrecise(v.outputCostUsd)}</span>},
  {title:'缓存读费用',width:104,render:(_,v)=><span className="log-numeric">{usdPrecise(v.cacheReadCostUsd)}</span>},
  {title:'缓存写费用',width:104,render:(_,v)=><span className="log-numeric">{usdPrecise(v.cacheCreationCostUsd)}</span>},
  {title:'账单条数',width:96,render:(_,v)=><>{v.matched}{(v.probe?.calls||0)>0&&<div className="muted">+{v.probe!.calls} 探测</div>}</>},
  {title:'待补账 / 无法对账',width:132,render:(_,v)=><>{v.pending} / {v.unknown}{v.notApplicable>0&&<div className="muted">无需对账 {v.notApplicable}</div>}</>},
  {title:'Token（输入 / 输出 / 缓存读 / 写）',width:250,render:(_,v)=><span className="log-numeric">{tokens(v.input+ (v.probe?.input||0))} / {tokens(v.output+(v.probe?.output||0))}<div className="muted">{tokens(v.cacheRead+(v.probe?.cacheRead||0))} / {tokens(v.cacheCreation+(v.probe?.cacheCreation||0))}</div></span>},
  {title:'占比',width:130,render:(_,v)=><span className="consumption-share"><span style={{width:`${totalOf(v)==null?0:Math.max(2,Number(totalOf(v))/maximum*100)}%`}}/></span>},
  {title:'',width:76,render:(_,v)=><Button size="small" type="link" disabled={!v.id&&kind!=='models'} onClick={()=>onFilter(v)}>筛选</Button>}
 ]}/>;
}
