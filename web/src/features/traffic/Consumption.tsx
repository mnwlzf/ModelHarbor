import {useEffect,useMemo,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,Button,Card,Empty,Input,Select,Space,Table,Tabs,Tag,Tooltip} from 'antd';
import {ArrowRightOutlined,InfoCircleOutlined,ReloadOutlined} from '@ant-design/icons';
import {useQuery} from '@tanstack/react-query';
import {api,type Account,type BillingSyncAccount,type ConsumptionDay,type ConsumptionGroup,type ConsumptionRecord,type ConsumptionRecordPage,type ConsumptionReport,type ConsumptionTotals,type Site} from '../../api';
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

// 金额是十进制字符串：null 与空串都是「上游没有给这一项」，不是 0。只有真的能解析成
// 数字时才拿它画柱高、算占比；解析不出来就当缺失，绝不补一个 0 把缺口画平。
const amountOf=(value:string|null|undefined):number|null=>{
 if(value==null||value.trim()==='')return null;
 const amount=Number(value);
 return Number.isFinite(amount)?amount:null;
};
// 柱高、占比与排序统一看合计（业务 + 探测）：只画业务会把探测的那一天画矮。
// 这两个取值被柱状图、维度表与 Top 5 共用，避免各自写一份回退规则。
const dayTotal=(d:ConsumptionDay)=>d.combinedActualUsd??d.actualUsd;
const rowTotal=(row:ConsumptionGroup)=>row.combinedActualUsd??row.actualUsd;

// 分段费用四段：颜色只在业务口径里用，探测在上游只有实报总额，没有分段。
const COST_PARTS=[
 {key:'input',label:'输入',color:'#176a61',field:'inputCostUsd'},
 {key:'output',label:'输出',color:'#3aa48f',field:'outputCostUsd'},
 {key:'cacheRead',label:'缓存读',color:'#8acabb',field:'cacheReadCostUsd'},
 {key:'cacheCreation',label:'缓存写',color:'#e0913a',field:'cacheCreationCostUsd'},
] as const;
type CostPartValues={inputCostUsd?:string|null;outputCostUsd?:string|null;cacheReadCostUsd?:string|null;cacheCreationCostUsd?:string|null};

// embedded：被别的页面嵌入时只藏页头（标题 + 新鲜度 + 刷新 + 账单补全入口），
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
 // 业务与探测的比例条：两段都取自上游实报金额，未知（null）时按「没给」处理，
 // 只有两边都未知才不画，绝不拿 0 顶替。
 const businessAmount=amountOf(data?.totals.actualUsd);
 const probeAmount=amountOf(probe?.actualUsd);
 const splitTotal=businessAmount==null&&probeAmount==null?null:(businessAmount??0)+(probeAmount??0);
 const listedAmount=amountOf(data?.totals.listedUsd);
 const summaryCards:StatItem[]=[
  {key:'spend',label:'实际消费 · USD',badge:'上游实报',value:usd(data?.totals.combinedActualUsd),loading:report.isPending,
   hint:'合计 = 下游业务已对账的实际计费 + 探测调用被上游扣掉的费用；待补账与无法对账不按 0 参与合计。增减是与上一等长周期相比的结果。',
   note:<>
    {splitTotal!=null&&splitTotal>0&&<span className="cost-split" aria-hidden><i className="cost-split-biz" style={{width:`${(businessAmount??0)/splitTotal*100}%`}}/><i className="cost-split-probe" style={{width:`${(probeAmount??0)/splitTotal*100}%`}}/></span>}
    <span>{`业务 ${usd(data?.totals.actualUsd)} · 探测 ${usd(probe?.actualUsd)}`}{(data?.totals.quotaDerived||0)>0?` · 其中 ${count(data!.totals.quotaDerived)} 条业务账单由额度换算`:''}
     {spendChange&&<Tooltip title={compareHint}><span className={spendChange.tone==='up'?'cost-red':'stat-down'}> · {spendChange.text}</span></Tooltip>}</span>
   </>},
  {key:'probe',label:'其中探测消耗 · USD',badge:'上游计费',value:probeCalls?usd(probe?.actualUsd):'—',loading:report.isPending,
   hint:'探测是真实的上游调用，账本里同样按 client:<id> 记一笔。金额只在探测命中账本后才有；未命中的探测只算 token，不按 0 计费。按分发 Key 过滤时探测不参与（探测没有下游 Key）。',
   note:probeNote},
  {key:'listed',label:'标准费用 · USD',badge:'倍率前',value:usd(data?.totals.combinedListedUsd),loading:report.isPending,hint:'上游原价合计（倍率之前），含探测，只作对照，不参与本地记账。',note:`业务 ${usd(data?.totals.listedUsd)} · 探测 ${usd(probe?.listedUsd)}`},
  {key:'requests',label:'下游请求',badge:'去重',value:count(data?.totals.requests||0),loading:report.isPending,hint:'按请求 ID 去重：一次请求即使换了多次上游候选，也只算一条。探测不是下游请求，不计入这里。',
   note:<>{`Token 合计 ${tokens(combinedTokenText)}（含探测）`}
    {requestChange&&<Tooltip title={compareHint}><span className="stat-down"> · {requestChange.text}</span></Tooltip>}</>},
  {key:'coverage',label:'数据覆盖',badge:'业务口径',value:coverage(data?.totals),loading:report.isPending,hint:'只统计下游业务账单：已匹配 = 上游日志里找到并精确对上的账单；待补账与无法对账算「应匹配」里还没拿到的部分。探测不进补账队列，故不参与这个比例。',note:`待补账 ${count(data?.totals.pending||0)} · 无法对账 ${count(data?.totals.unknown||0)} · 已对账 ${count(data?.totals.matched||0)} 条`},
 ];
 // 筛选条件各给一个可单独去掉的标签：去掉站点时一并清掉账号与上游 Key，
 // 否则会留下一个属于旧站点的条件，查出一片空结果。
 const filterTags:{key:string;text:string;patch:Record<string,string|undefined>}[]=[];
 if(siteId)filterTags.push({key:'site',text:'站点：'+(siteOptions.find(option=>option.value===siteId)?.label||'站点 #'+siteId),patch:{SiteId:undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined,Page:undefined}});
 if(accountId)filterTags.push({key:'account',text:'账号：'+(accountOptions.find(option=>option.value===accountId)?.label||'账号 #'+accountId),patch:{AccountId:undefined,AccountLabel:undefined,TokenId:undefined,Page:undefined}});
 if(model)filterTags.push({key:'model',text:'模型：'+model,patch:{Model:undefined,Page:undefined}});
 if(keyId)filterTags.push({key:'key',text:'分发 Key：'+(keyOptions.find(option=>option.value===keyId)?.label||'分发 Key #'+keyId),patch:{KeyId:undefined,KeyLabel:undefined,Page:undefined}});
 if(tokenId)filterTags.push({key:'token',text:'上游 Key #'+tokenId,patch:{TokenId:undefined,Page:undefined}});
 // 每日柱、日均与最高单日都只统计拿到了上游金额的那几天：缺口日期不进分母，
 // 否则日均会被没有金额的日期稀释成一个看不出问题的数。
 const dayStats=useMemo(()=>{
  const known=(data?.days||[]).flatMap(day=>{const amount=amountOf(dayTotal(day));return amount==null?[]:[{day,amount}]});
  const sum=known.reduce((running,item)=>running+item.amount,0);
  const peak=known.reduce<{day:ConsumptionDay;amount:number}|null>((best,item)=>!best||item.amount>best.amount?item:best,null);
  return {sum,known:known.length,missing:(data?.days||[]).length-known.length,average:known.length?sum/known.length:null,peak};
 },[data?.days]);
 // 花费 Top 5 只做「钱主要花在哪个模型」这一件事；点击即按该模型筛选，
 // 与维度表的「筛选」按钮落到同一个 URL 条件。
 const topSpenders=useMemo(()=>{
  const list=(data?.models||[]).flatMap(row=>{const amount=amountOf(rowTotal(row));return amount==null||amount<=0?[]:[{row,amount}]}).sort((a,b)=>b.amount-a.amount).slice(0,5);
  return {list,max:list.length?list[0].amount:0};
 },[data?.models]);
 const[notesOpen,setNotesOpen]=useState(false);
 const openNotes=()=>{setNotesOpen(true);document.getElementById('cost-notes')?.scrollIntoView({behavior:'smooth',block:'center'})};
 return <div className="cost-page">
 {!embedded&&<div className="page-heading"><div><div className="eyebrow">UPSTREAM LEDGER</div><h1>金额与消费</h1><p>上游日志级实际消费：按请求精确对账，业务与探测分列，未知金额不按 0 计。</p></div><Space wrap size={12}><span className="cost-updated"><span className="status-dot"/>{updatedLabel(report.dataUpdatedAt, refreshEvery.report)}</span><Button icon={<ReloadOutlined/>} loading={report.isFetching} onClick={()=>{setTick(Date.now());report.refetch();records.refetch();}}>刷新</Button><Link to="/requests?billing=pending"><Button type="primary" ghost icon={<ArrowRightOutlined/>}>账单补全</Button></Link></Space></div>}
 <div className="cost-lede"><InfoCircleOutlined/><p><b>金额只来自上游日志，不用本地估算补齐。</b>按账号 + X-Client-Request-ID + 模型精确关联上游 usage；待补账与无法对账单独计数，<b>不按 0 参与合计</b>。探测与业务共用同一份账本，所以「实际消费」是两者之和。</p><Button type="link" size="small" onClick={openNotes}>数据口径</Button></div>
 {report.error&&<Alert type="error" showIcon title={report.error.message}/>}
 <div className="cost-toolbar">
  <div className="cost-toolbar-head">
   <span className="cost-toolbar-title">查询范围</span>
   <span className="cost-window">{range.start} 至 {range.end} · {dayCount(range.start,range.end)} 天 · {businessZoneName()}</span>
   <span className="cost-toolbar-spacer"/>
   <span className="cost-toolbar-meta">{records.data?`账单 ${count(records.data.total)} 条`:'账单读取中…'}{report.isFetching&&records.data?' · 正在刷新':''}</span>
  </div>
  <div className="cost-filter-grid">
   <label className="cost-filter"><span>时间范围</span><Select value={range.preset} options={presets()} style={{width:'100%'}} onChange={pickPreset}/></label>
   {range.preset==='custom'&&<label className="cost-filter cost-filter-wide"><span>起止日期（{businessZoneName()}）</span><Space size={6} className="cost-filter-dates"><Input type="date" value={range.start} min={shiftDay(today,-30)} max={range.end>today?today:range.end} onChange={e=>pickStart(e.target.value)}/><span className="muted">至</span><Input type="date" value={range.end} min={range.start} max={today} onChange={e=>pickEnd(e.target.value)}/></Space></label>}
   <label className="cost-filter"><span>站点</span><Select allowClear placeholder="全部站点" style={{width:'100%'}} value={siteId} options={siteOptions} onChange={pickSite}/></label>
   <label className="cost-filter"><span>账号</span><Select allowClear showSearch optionFilterProp="label" placeholder="全部账号" style={{width:'100%'}} value={accountId} options={accountOptions} onChange={pickAccount}/></label>
   <label className="cost-filter"><span>模型（上游名称）</span><Select allowClear showSearch optionFilterProp="label" placeholder="全部模型" style={{width:'100%'}} value={model} options={modelOptions} onChange={v=>costSet({Model:v,Page:undefined})}/></label>
   <label className="cost-filter"><span>分发 Key</span><Select allowClear showSearch optionFilterProp="label" placeholder="全部分发 Key" style={{width:'100%'}} value={keyId} options={keyOptions} onChange={v=>costSet({KeyId:v?String(v):undefined,KeyLabel:keyOptions.find(option=>option.value===v)?.label,Page:undefined})}/></label>
  </div>
  <div className="cost-filter-foot">
   <span className="cost-filter-tags">{filterTags.length?filterTags.map(tag=><Tag key={tag.key} closable onClose={()=>costSet(tag.patch)}>{tag.text}</Tag>):<span className="cost-toolbar-meta">未设置筛选条件</span>}</span>
   {anyFilter&&<Button type="link" size="small" onClick={clearFilters}>清除筛选</Button>}
  </div>
 </div>
 <div className="cost-kpis"><StatGrid items={summaryCards}/></div>
 <div className="cost-main">
  <div className="cost-col">
   <Card className="cost-panel" title="每日实际消费" loading={report.isPending} extra={<Space size={10} wrap><span className="cost-legend"><span className="cost-legend-item"><i style={{background:'#176a61'}}/>业务</span><span className="cost-legend-item"><i style={{background:'#e0913a'}}/>探测</span><span className="cost-legend-item"><i className="is-missing"/>上游未给</span></span><Tag color="green">{businessZoneName()+' 日账'}</Tag></Space>}>
    <div className="cost-chart-summary">
     <div><span>本期合计</span><b className="cost-num">{usd(data?.totals.combinedActualUsd)}</b></div>
     <div><span>日均（有金额的 {dayStats.known} 天）</span><b className="cost-num">{dayStats.average==null?'—':usd(dayStats.average.toFixed(6),4)}</b></div>
     <div><span>最高单日</span><b className="cost-num">{dayStats.peak?usd(dayStats.peak.amount.toFixed(6),4):'—'}</b><em>{dayStats.peak?dayStats.peak.day.day.slice(5):''}</em></div>
     {dayStats.missing>0&&<div className="cost-summary-warn"><span>未取得金额</span><b>{dayStats.missing} 天</b></div>}
    </div>
    <p className="cost-hint">点击日期查看当天明细。未拿到上游金额的日期保留空缺（斜纹），不按 0 绘制。</p>
    <DailyTrend days={data?.days||[]} onPick={day=>costSet({Preset:'custom',Start:day,End:day,Page:undefined})}/>
   </Card>
   <Card className="cost-panel" title="费用构成 · 业务请求（USD）" loading={report.isPending} extra={<span className="muted">探测只有实报总额，没有分段</span>}>
    <div className={`cost-mix-bar${listedAmount!=null&&listedAmount>0?'':' is-empty'}`}>
     {listedAmount!=null&&listedAmount>0
      ?COST_PARTS.map(part=>{const amount=amountOf(data?.totals[part.field]);return amount==null||amount<=0?null:<span key={part.key} style={{width:`${amount/listedAmount*100}%`,background:part.color}} title={`${part.label} ${usdPrecise(data?.totals[part.field])}`}/>})
      :<span className="cost-mix-empty">上游未提供分段费用</span>}
    </div>
    <div className="cost-mix-tiles">
     {COST_PARTS.map(part=>{
      const amount=amountOf(data?.totals[part.field]);
      const share=amount!=null&&listedAmount?amount/listedAmount*100:null;
      return <div className="cost-mix-tile" key={part.key}>
       <span className="cost-mix-label"><i style={{background:part.color}}/>{part.label}</span>
       <b className="cost-num">{usdPrecise(data?.totals[part.field])}</b>
       <span className="cost-mix-share">{share==null?'占标准费用 —':`占标准费用 ${share.toFixed(share>=10?0:1)}%`}</span>
      </div>;
     })}
    </div>
    <p className="cost-eq">四段之和 = 业务标准费用 {usdPrecise(data?.totals.listedUsd)}，× 记录倍率 = 业务实际费用 {usdPrecise(data?.totals.actualUsd)}；合计实际消费 {usdPrecise(data?.totals.combinedActualUsd)} = 业务 + 探测 {usdPrecise(probe?.actualUsd)}。任一段为 — 表示上游没有提供，不按 0 补齐。</p>
   </Card>
  </div>
  <div className="cost-col">
   <Freshness data={data} reason={pauseText}/>
   <Card className="cost-panel" title="花费 Top 5 · 模型" loading={report.isPending} extra={<span className="muted">点击按模型筛选</span>}>
    {topSpenders.list.length
     ?<div className="cost-top">
      {topSpenders.list.map(({row,amount})=><button type="button" key={row.kind+':'+row.id+':'+row.name} className="cost-top-row" onClick={()=>filterBy('models',row)} title={`${row.name}：合计 ${usd(rowTotal(row))}（业务 ${usd(row.actualUsd)} · 探测 ${usd(row.probe?.actualUsd)}）`}>
       <span className="cost-top-main"><span className="cost-top-name">{row.name}</span><span className="cost-top-bar"><i style={{width:`${Math.max(2,amount/topSpenders.max*100)}%`}}/></span></span>
       <b className="cost-num">{usd(rowTotal(row))}</b>
      </button>)}
      <p className="cost-hint">按合计金额排序；探测只记在发生它的模型上。</p>
     </div>
     :<Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="所选范围没有已对账的金额记录"/>}
   </Card>
  </div>
 </div>
 <Card className="cost-panel" title="维度拆分" extra={<span className="muted">金额来自上游账单；条数为已对账的日志行</span>}>
  <Tabs activeKey={dimension} onChange={setDimension} items={dims.map(([key,label])=>({key,label,children:<DimensionTable rows={key===dimension?rows:[]} kind={key} totals={data?.totals} onFilter={row=>filterBy(key,row)}/>}))}/>
 </Card>
 <Card className="cost-panel" title="账单明细" extra={<span className="muted">共 {count(records.data?.total||0)} 条 · 读取只查本地账目</span>}>
  {records.error&&<Alert type="error" showIcon title={records.error.message}/>}
  <Table<ConsumptionRecord> className="request-log-table" size="small" rowKey={v=>v.requestId+':'+v.sequence} loading={records.isPending} dataSource={records.data?.items} scroll={{x:1278}} locale={{emptyText:<Empty description="所选范围暂无上游账单记录；后台每 5 分钟按账号补账一次"/>}} pagination={{current:page,pageSize:20,total:records.data?.total,showSizeChanger:false,showTotal:t=>'共 '+t+' 条',onChange:p=>setPage(p)}} columns={[
   {title:'时间',width:118,render:(_,v)=><div className="cost-cell"><span className="cost-num">{v.matchedAt?formatTime(v.matchedAt):<span className="muted">未入账</span>}</span><span className="muted">{v.day} · {businessZoneName()}</span></div>},
   {title:'模型',width:158,render:(_,v)=><span className="cost-wrap">{v.model}</span>},
   {title:'站点 / 账号 / 上游 Key',width:200,render:(_,v)=><div className="cost-cell"><span className="cost-wrap">{v.siteName||'站点 #'+v.siteId}</span><span className="muted cost-wrap">{v.accountName||'账号 #'+v.accountId} · {v.tokenName||'上游 Key #'+v.tokenId}</span><span className="muted cost-wrap">{v.keyName||'分发 Key #'+v.keyId}</span></div>},
   {title:'实际费用',width:132,align:'right',render:(_,v)=><Tooltip title={v.actualUsd==null?'上游未提供金额':v.actualUsd}><div className="cost-cell is-end"><b className="cost-num">{usd(v.actualUsd)}</b>{v.costSource==='quota_derived'&&<Tag>额度换算</Tag>}{v.costSource==='rate_derived'&&<Tag>按倍率派生</Tag>}</div></Tooltip>},
   {title:'标准费用',width:100,align:'right',render:(_,v)=><span className="cost-num">{usd(v.listedUsd)}</span>},
   {title:<Tooltip title="输入 / 输出 / 缓存读 / 缓存写：四段之和 = 该行标准费用，标准费用 × 倍率才是实际费用；— 表示上游没有提供">构成</Tooltip>,width:184,render:(_,v)=><CostParts values={v}/>},
   {title:<Tooltip title="这一行的计费倍率：标准费用 × 倍率 = 实际费用；— 表示上游没有给出">倍率</Tooltip>,width:60,align:'right',render:(_,v)=><span className="cost-num">{rateLabel(v.rateMultiplier)}</span>},
   {title:'用量 / 缓存',width:146,render:(_,v)=><div className="cost-cell is-end"><span className="cost-num">↑{tokens(v.input)} · ↓{tokens(v.output)}</span><span className="muted">读 {tokens(v.cacheRead)} · 写 {tokens(v.cacheCreation)}</span></div>},
   {title:'状态',width:84,render:(_,v)=><Tag color={statusLabels[v.status]?.[1]}>{statusLabels[v.status]?.[0]||v.status}</Tag>},
   {title:'关联',width:96,render:(_,v)=><Tooltip title={'在请求日志里查 '+v.requestId}><Link className="cost-wrap" to={'/requests?q='+encodeURIComponent(v.requestId)}>{v.requestId.slice(0,12)}…</Link></Tooltip>}
  ]}/>
 </Card>
 <details id="cost-notes" className="cost-notes" open={notesOpen} onToggle={event=>setNotesOpen(event.currentTarget.open)}><summary>数据口径与边界</summary><ul>
  <li>金额取自 Sub2API <code>/api/v1/usage</code> 的 <code>actual_cost</code>（实际计费）与 <code>total_cost</code>（标准费用）；<code>quota_derived</code> 表示该条由额度换算得出，页面会单独标注。</li>
  <li>分段成本取自同一条日志的 <code>input_cost</code> / <code>output_cost</code> / <code>cache_read_cost</code> / <code>cache_creation_cost</code>：四段之和等于标准费用，标准费用 × 该行 <code>rate_multiplier</code> 才是实际计费。上游没给的分段显示为 <b>—</b>，不按 0 补齐，也不据此推算合计；构成或倍率与上游金额对不上时，日志页会用橙色标签标出，页面不会自动改正上游的数字。</li>
  <li>待补账指本地已有请求、上游日志尚未入账；超出 7 天回补期或缺少关联 ID 的记录归入无法对账。两者都不参与金额合计，也不会显示为 0。</li>
  <li><b>探测消耗并入合计</b>：模型池探测是真实的上游调用，账本里同样按 <code>client:&lt;id&gt;</code> 记一笔，所以「实际消费」= 下游业务 + 探测。探测只取账本实报金额（按账号 + request id 匹配，不看模型大小写），未命中的探测只计 token 并标为「金额待对账」，不按 0 计费。探测没有下游 Key，因此按分发 Key 过滤时它不参与；「下游请求」「数据覆盖」「待补账」仍是业务口径。</li>
  <li>一次下游请求可能产生多次上游尝试，账单条数按每次尝试计；下游请求按请求 ID 去重。</li>
  <li>采集每 5 分钟一轮，页间至少间隔 1 分钟并带抖动，受账号/同源小时预算与上游限流约束，因此极端情况下延迟会超过 5 分钟，页面以“最近补账时间”与“最久待补账”如实展示。</li>
  <li>本页只读取本地已对账账目，打开页面不会调用上游；美元金额不冲抵本地记账单位的预占与额度。</li>
 </ul></details>
 </div>;
}

// 补账与采集：一张卡回答「账现在新不新、卡在哪」。暂停原因直接从账单同步里取，
// 只有真的报了暂停才读那份额外状态（见页面顶部的 pausedNow）。
function Freshness({data,reason}:{data?:ConsumptionReport;reason?:string}){
 // 首屏还在读报表时保留同一张卡（骨架），避免右栏在加载完成的瞬间跳一次位置。
 if(!data)return <Card className="cost-panel cost-fresh" title="补账与采集" loading/>;
 const f=data.freshness;
 const pendingFor=f.oldestPendingAt?Math.max(0,Math.round((Date.now()-new Date(f.oldestPendingAt).getTime())/60000)):null;
 const state=freshnessState(f);
 const tone=state==='ok'?'green':state==='paused'?'red':'orange';
 return <Card className="cost-panel cost-fresh" title={<Space size={8}><span>补账与采集</span><Tag color={tone}>{freshnessText(state)}</Tag></Space>} extra={<Link to="/requests?billing=pending" className="muted">采集状态 ↗</Link>}>
  {f.pausedAccounts>0&&<Alert type="error" showIcon title={`已暂停账号 ${f.pausedAccounts}`} description={reason||'站点级暂停会停用该站点全部账号，采集恢复后自动补账。'} style={{marginBottom:12}}/>}
  <div className="cost-fresh-rows">
   <div><span>最近补账</span><b className="cost-num">{formatTime(f.lastMatchedAt)}</b></div>
   <div><span>采集心跳</span><b className="cost-num">{formatTime(f.lastCollectionAt)}</b></div>
   <div><span>最久待补账</span><b className={pendingFor!=null&&pendingFor>5?'cost-red':'cost-num'}>{pendingFor==null?'—':pendingFor+' 分钟'}</b></div>
   <div><span>下次查询</span><b className="cost-num">{formatTime(f.nextAttemptAt)}</b></div>
   <div><span>目标延迟</span><b>≤ {Math.round(f.targetSeconds/60)} 分钟</b></div>
   <div><span>待补账行</span><b className="cost-num">{count(f.pending)}</b></div>
  </div>
  <p className="cost-hint">采集每 5 分钟一轮，受账号 / 同源小时预算与上游限流约束，高峰期会更久；这里只读本地账目，不会触发上游调用。</p>
 </Card>;
}

// 每日柱：柱高按合计（业务 + 探测）画，柱内按同一比例拆成两段；
// 缺口日期画斜纹、数值留空，不画成 0 高度。点击某天把范围切到当天。
// 窗口超过两周时列变窄：数值与状态文字会互相挤，改为只留日期 + 状态点（金额在悬浮里）。
function DailyTrend({days,onPick}:{days:ConsumptionDay[];onPick:(day:string)=>void}){
 if(!days.length)return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="所选日期暂无趋势数据"/>;
 const dense=days.length>14;
 const unit=dense?34:44;
 const maximum=Math.max(0.000001,...days.map(d=>amountOf(dayTotal(d))??0));
 return <div className="cost-chart" style={{gridTemplateColumns:`repeat(${days.length},minmax(${unit}px,1fr))`}}>
  {days.map(d=>{
   const totalText=dayTotal(d);
   const total=amountOf(totalText);
   const business=amountOf(d.actualUsd);
   const probeSpend=amountOf(d.probe?.actualUsd);
   const sum=(business??0)+(probeSpend??0);
   const businessShare=sum>0?(business??0)/sum*100:100;
   return <Tooltip key={d.day} title={<div className="cost-tip">
    <b>{d.day}</b>
    <span>合计 {usd(totalText,4)}</span>
    <span>业务 {usd(d.actualUsd)} · 探测 {usd(d.probe?.actualUsd)}</span>
    <span>标准 {usd(d.combinedListedUsd??d.listedUsd)}</span>
    <span>输入 {usdPrecise(d.inputCostUsd)} · 输出 {usdPrecise(d.outputCostUsd)}</span>
    <span>缓存读 {usdPrecise(d.cacheReadCostUsd)} · 缓存写 {usdPrecise(d.cacheCreationCostUsd)}</span>
    <span>{count(d.requests)} 次请求 · {probeCallText(d.probe)}</span>
   </div>}>
    <button type="button" className={`cost-day${total==null?' is-missing':''}`} onClick={()=>onPick(d.day)} aria-label={`${d.day} 合计 ${usd(totalText)}`}>
     {!dense&&<span className="cost-day-value">{usd(totalText,4)}</span>}
     <span className="cost-day-track">
      {total!=null&&<span className="cost-day-bar" style={{height:total===0?2:`${Math.max(3,total/maximum*100)}%`}}>
       {probeSpend!=null&&probeSpend>0&&<span className="cost-day-probe" style={{height:`${100-businessShare}%`}}/>}
       <span className="cost-day-business" style={{height:`${businessShare}%`}}/>
      </span>}
     </span>
     <span className="cost-day-label">{d.day.slice(5)}</span>
     {dense
      ?<span className={`cost-day-dot is-${d.state}`} title={dayStates[d.state]?.[0]||d.state}/>
      :<span className={`cost-day-state is-${d.state}`}>{dayStates[d.state]?.[0]||d.state}</span>}
    </button>
   </Tooltip>;
  })}
 </div>;
}

// 维度行：金额、占比与柱宽都看合计；四段构成收成一格，避免一张表横向滚出十列。
// 表尾给一行合计：维度各行的和与窗口合计一致（后端保证），写出来才能当场核对。
function DimensionTable({rows,kind,totals,onFilter}:{rows:ConsumptionGroup[];kind:string;totals?:ConsumptionTotals;onFilter:(row:ConsumptionGroup)=>void}){
 const maximum=Math.max(0.000001,...rows.map(row=>amountOf(rowTotal(row))??0));
 const nameLabel=kind==='models'?'模型':kind==='sites'?'站点':kind==='accounts'?'账号':kind==='tokens'?'上游 Key':'分发 Key';
 return <Table<ConsumptionGroup> className="request-log-table cost-dim-table" size="small" rowKey={v=>v.kind+':'+v.id+':'+v.name} dataSource={rows} pagination={rows.length>20?{pageSize:20}:false} scroll={{x:1180}} locale={{emptyText:<Empty description="所选范围没有已对账的账单记录"/>}} summary={totals?()=><Table.Summary.Row>
  <Table.Summary.Cell index={0}>合计</Table.Summary.Cell>
  <Table.Summary.Cell index={1} align="right"><span className="cost-num">{usd(totals.combinedActualUsd??totals.actualUsd)}</span></Table.Summary.Cell>
  <Table.Summary.Cell index={2} align="right"><span className="cost-num">{usd(totals.combinedListedUsd??totals.listedUsd)}</span></Table.Summary.Cell>
  <Table.Summary.Cell index={3}><CostParts values={totals}/></Table.Summary.Cell>
  <Table.Summary.Cell index={4} align="right"><span className="cost-num">{totals.matched}</span>{(totals.probe?.calls||0)>0&&<span className="muted">+{totals.probe!.calls} 探测</span>}</Table.Summary.Cell>
  <Table.Summary.Cell index={5} align="right"><span className="cost-num">{totals.pending} / {totals.unknown}</span></Table.Summary.Cell>
  <Table.Summary.Cell index={6} align="right"><div className="cost-cell is-end"><span className="cost-num">{tokens(totals.input+(totals.probe?.input||0))} / {tokens(totals.output+(totals.probe?.output||0))}</span><span className="muted">{tokens(totals.cacheRead+(totals.probe?.cacheRead||0))} / {tokens(totals.cacheCreation+(totals.probe?.cacheCreation||0))}</span></div></Table.Summary.Cell>
  <Table.Summary.Cell index={7}/>
 </Table.Summary.Row>:undefined} columns={[
  {title:nameLabel,render:(_,v)=><div className="cost-cell"><span className="cost-wrap">{v.name}</span>{v.detail&&<span className="muted cost-wrap">{v.detail}</span>}</div>},
  {title:'实际费用',width:196,align:'right',render:(_,v)=>{
   const amount=amountOf(rowTotal(v));
   return <Tooltip title={`合计 ${rowTotal(v)??'上游未提供金额'}（业务 ${v.actualUsd??'未取得'} · 探测 ${v.probe?.actualUsd??'—'}）`}>
    <div className="cost-cell is-end">
     <b className="cost-num">{usd(rowTotal(v))}</b>
     <span className="cost-share"><i style={{width:`${amount==null?0:Math.max(2,amount/maximum*100)}%`}}/></span>
     {(v.quotaDerived||0)>0&&<span className="muted">{v.quotaDerived} 条额度换算</span>}
     {(v.probe?.calls||0)>0&&<span className="muted">含探测 {v.probe!.calls} 次 {usd(v.probe!.actualUsd)}</span>}
    </div>
   </Tooltip>;
  }},
  {title:'标准费用',width:112,align:'right',render:(_,v)=><span className="cost-num">{usd(v.combinedListedUsd??v.listedUsd)}</span>},
  {title:<Tooltip title="输入 / 输出 / 缓存读 / 缓存写：四段之和 = 标准费用；— 表示上游没有提供">构成</Tooltip>,width:196,render:(_,v)=><CostParts values={v}/>},
  {title:'账单条数',width:104,align:'right',render:(_,v)=><div className="cost-cell is-end"><span className="cost-num">{v.matched}</span>{(v.probe?.calls||0)>0&&<span className="muted">+{v.probe!.calls} 探测</span>}</div>},
  {title:'待补账 / 无法对账',width:126,align:'right',render:(_,v)=><div className="cost-cell is-end"><span className="cost-num">{v.pending} / {v.unknown}</span>{v.notApplicable>0&&<span className="muted">无需对账 {v.notApplicable}</span>}</div>},
  {title:'Token（输入 / 输出 / 缓存读 / 写）',width:210,align:'right',render:(_,v)=><div className="cost-cell is-end"><span className="cost-num">{tokens(v.input+(v.probe?.input||0))} / {tokens(v.output+(v.probe?.output||0))}</span><span className="muted">{tokens(v.cacheRead+(v.probe?.cacheRead||0))} / {tokens(v.cacheCreation+(v.probe?.cacheCreation||0))}</span></div>},
  {title:'',width:72,render:(_,v)=><Button size="small" type="link" disabled={!v.id&&kind!=='models'} onClick={()=>onFilter(v)}>筛选</Button>}
 ]}/>;
}

// 四段构成：两列小格，每格「段名 + 精确金额」，缺项照实显示 —。
function CostParts({values}:{values:CostPartValues}){
 return <span className="cost-parts">{COST_PARTS.map(part=><span className="cost-part" key={part.key}><span className="cost-part-label"><i style={{background:part.color}}/>{part.label}</span><b className="cost-num">{usdPrecise(values[part.field])}</b></span>)}</span>;
}
