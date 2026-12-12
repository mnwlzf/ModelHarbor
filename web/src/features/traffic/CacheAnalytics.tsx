import {useEffect,useMemo,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,Button,Card,Empty,Input,Select,Space,Table,Tabs,Tag,Tooltip} from 'antd';
import {ReloadOutlined} from '@ant-design/icons';
import {useQuery} from '@tanstack/react-query';
import {api,type Account,type CacheDay,type CacheGroup,type CacheReport,type CacheStats,type Site} from '../../api';
import {businessToday,compactTokens as tokens,coverage,presetRange,shiftDay,usdPrecise} from '../../consumption';
import {cacheHitRate,cacheMissRate,cacheWriteRate,decimalShare,directions,factorLabel,percent,promptSegments,ratioLabel,reuseFactor,unitPrice,unitRatio,usdSigned,type CacheDirection} from '../../cache';
import StatGrid,{type StatItem} from '../../components/StatGrid';
import {businessZoneName} from '../../time';
import {refreshEvery,updatedLabel} from '../../refresh';

const count=(n:number)=>n.toLocaleString('zh-CN');
const presets=()=>[{value:'today',label:'今日（'+businessZoneName()+'）'},{value:'yesterday',label:'昨日（'+businessZoneName()+'）'},{value:'7d',label:'近 7 天'},{value:'30d',label:'近 30 天'},{value:'custom',label:'自定义'}];
// URL 里的 cacheDim 只认这几个键，别的值回落「按站点」：站点是这张表最常用的切法。
const DIMENSION_KEYS=['sites','accounts','tokens','keys','models'];
const dayStates:Record<string,[string,string]>={settled:['已结清','green'],partial:['有待补账','orange'],today:['今日进行中','blue'],empty:['无记录','default']};

// 空报表的占位：所有 helper 都按真实的「未知」语义处理这个对象（成本为 null、
// prompt 为 0），页面因此不用在每处写 data?，也不会把加载中显示成 0%。
const EMPTY:CacheStats={matched:0,unpriced:0,pending:0,unknown:0,notApplicable:0,unreported:0,input:0,cacheRead:0,cacheCreation:0,output:0,prompt:0,inputCostUsd:null,outputCostUsd:null,cacheReadCostUsd:null,cacheCreationCostUsd:null,cacheCostUsd:null,listedCostUsd:null,grossSavedUsd:null,writePremiumUsd:null,netSavedUsd:null,savingsRows:0};

// 缓存报表：回答「命中了多少、缓存本身花了多少、相比按输入价付费省了多少」。
// 数据与金额页同源（billing_pending 已对账行），窗口与筛选也完全一致，页面只读本地账目。
export default function CacheAnalytics(){
 const[tick,setTick]=useState(()=>Date.now());
 useEffect(()=>{const timer=setInterval(()=>setTick(Date.now()),60000);return()=>clearInterval(timer)},[]);
 const today=useMemo(()=>businessToday(new Date(tick)),[tick]);
 // 筛选全部写进 URL，并加 cache 前缀：与金额页、请求页的筛选互不覆盖，分享链接能整段复用。
 const[params,setParams]=useSearchParams();
 const get=(key:string)=>params.get('cache'+key)||'';
 const set=(patch:Record<string,string|undefined>)=>{const next=new URLSearchParams(params);for(const[key,value]of Object.entries(patch)){if(value)next.set('cache'+key,value);else next.delete('cache'+key)}setParams(next,{replace:true})};
 const positiveInt=(raw:string)=>{const value=Number(raw);return Number.isInteger(value)&&value>0?value:undefined};
 const storedPreset=get('Preset');
 const preset=presets().some(option=>option.value===storedPreset)?storedPreset:(get('Start')&&get('End')?'custom':'7d');
 const range=useMemo(()=>{
  if(preset!=='custom'){const next=presetRange(preset,today);if(next)return{preset,start:next.start,end:next.end}}
  const start=get('Start')||today;const end=get('End')||today;
  return{preset:'custom',start:start>end?end:start,end:start>end?start:end};
 },[preset,today,params]);
 const siteId=positiveInt(get('SiteId'));
 const accountId=positiveInt(get('AccountId'));
 const accountLabel=get('AccountLabel');
 const tokenId=positiveInt(get('TokenId'));
 const keyId=positiveInt(get('KeyId'));
 const keyLabel=get('KeyLabel');
 const model=get('Model')||undefined;
 const dimension=DIMENSION_KEYS.includes(get('Dim'))?get('Dim'):'sites';
 const setDimension=(key:string)=>set({Dim:key==='sites'?undefined:key});
 const query=(()=>{const q=new URLSearchParams({start:range.start,end:range.end});if(siteId)q.set('siteId',String(siteId));if(accountId)q.set('accountId',String(accountId));if(tokenId)q.set('tokenId',String(tokenId));if(keyId)q.set('keyId',String(keyId));if(model)q.set('model',model);return q.toString()})();
 const report=useQuery({queryKey:['cache-report',query],queryFn:()=>api<CacheReport>('/cache?'+query),refetchInterval:refreshEvery.report});
 const sites=useQuery({queryKey:['sites'],queryFn:()=>api<Site[]>('/sites')});
 // 与金额页同一套降级：报表里的站点可能已被删除，站点作用域的账号列表会 404，
  // 此时账号下拉回落到报表自己的账号维度，而不是把整块筛选弄空。
 const siteExists=!!siteId&&(sites.data||[]).some(site=>site.id===siteId);
 const accounts=useQuery({queryKey:['site-accounts',siteId],queryFn:()=>api<Account[]>('/sites/'+siteId+'/accounts'),enabled:siteExists});
 const data=report.data;
 const totals=data?.totals||EMPTY;
 const hit=cacheHitRate(totals);
 const cacheCostShare=decimalShare(totals.cacheCostUsd,totals.listedCostUsd);
 const groupLabel=(detail:string|undefined,name:string|undefined,fallback:string)=>[detail,name].filter(Boolean).join(' / ')||fallback;
 const modelOptions=useMemo(()=>[...new Set((data?.models||[]).map(g=>g.name))].sort().map(name=>({value:name,label:name})),[data?.models]);
 const keyOptions=useMemo(()=>{
  const list=(data?.keys||[]).map(g=>({value:g.keyId,label:g.name}));
  return keyId&&!list.some(option=>option.value===keyId)?[{value:keyId,label:keyLabel||'分发 Key #'+keyId},...list]:list;
 },[data?.keys,keyId,keyLabel]);
 const accountOptions=useMemo(()=>{
  const list=siteExists?(accounts.data||[]).map(a=>({value:a.id,label:a.name})):(data?.accounts||[]).map(g=>({value:g.accountId,label:groupLabel(g.detail,g.name,'账号 #'+g.accountId)}));
  return accountId&&!list.some(option=>option.value===accountId)?[{value:accountId,label:accountLabel||'账号 #'+accountId},...list]:list;
 },[siteExists,accounts.data,data?.accounts,accountId,accountLabel]);
 const siteOptions=useMemo(()=>{
  const list=(sites.data||[]).map(site=>({value:site.id,label:site.name}));
  return siteId&&!list.some(option=>option.value===siteId)?[{value:siteId,label:'站点 #'+siteId+'（已删除）'},...list]:list;
 },[sites.data,siteId]);
 const pickPreset=(value:string)=>value==='custom'?set({Preset:'custom',Start:range.start,End:range.end}):set({Preset:value,Start:undefined,End:undefined});
 const pickSite=(value:number|undefined)=>set({SiteId:value?String(value):undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined});
 // 换站点/账号必须一并清掉上游 Key：上游 Key 属于原作用域，留着就是在新区间里越权筛选。
 const pickAccount=(value:number|undefined)=>set({AccountId:value?String(value):undefined,AccountLabel:value?accountOptions.find(option=>option.value===value)?.label:undefined,TokenId:undefined});
 const pickStart=(value:string)=>value?set({Preset:'custom',Start:value}):set({Preset:'7d',Start:undefined,End:undefined});
 const pickEnd=(value:string)=>value?set({Preset:'custom',End:value}):set({Preset:'7d',Start:undefined,End:undefined});
 const clearFilters=()=>set({SiteId:undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined,Model:undefined,KeyId:undefined,KeyLabel:undefined});
 const filterBy=(kind:string,row:CacheGroup)=>{
  if(kind==='sites')set({SiteId:row.siteId?String(row.siteId):undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined});
  else if(kind==='accounts')set({SiteId:row.siteId?String(row.siteId):undefined,AccountId:row.accountId?String(row.accountId):undefined,AccountLabel:row.name,TokenId:undefined});
  else if(kind==='tokens')set({TokenId:row.tokenId?String(row.tokenId):undefined});
  else if(kind==='keys')set({KeyId:row.keyId?String(row.keyId):undefined,KeyLabel:row.name});
  else set({Model:row.name});
 };
 const anyFilter=!!(siteId||accountId||tokenId||model||keyId);
 const savingsNote=totals.savingsRows?`按 ${count(totals.savingsRows)} 条账单的本行输入单价折算 · 未计入 ${count(Math.max(0,totals.matched+totals.unpriced-totals.savingsRows))} 条`:'本期没有可折算的账单';
 const cards:StatItem[]=[
  {key:'hit',label:'缓存命中率',badge:'上游账单口径',value:percent(hit),loading:report.isPending,
   hint:'命中率 = 缓存读 ÷（未命中输入 + 缓存写 + 缓存读）。分母只含提示侧三段 token，输出永远不会被缓存，计入分母会把命中率压低；分母为 0 时显示 —，不写 0%。与 Sub2API 渠道监控的 cache rate 同一条公式。',
   note:<>{`命中 ${tokens(totals.cacheRead)} / 提示侧 ${tokens(totals.prompt)}`}{totals.unreported>0?` · ${count(totals.unreported)} 条账单未完整上报`:''}</>},
  {key:'prompt',label:'提示侧 token',badge:'命中 + 写 + 未命中',value:tokens(totals.prompt),loading:report.isPending,
   hint:'提示侧 = 未命中输入 + 缓存写 + 缓存读，三段互斥。输出另计，不参与缓存口径。',
   note:`未命中 ${tokens(totals.input)} · 写 ${tokens(totals.cacheCreation)} · 读 ${tokens(totals.cacheRead)} · 输出 ${tokens(totals.output)}`},
  {key:'net',label:'缓存净收益 · USD',badge:'标准费用',value:usdSigned(totals.netSavedUsd),loading:report.isPending,
   hint:'净收益 = 命中省下（命中 token × 本行输入单价 − 命中实付）− 写入溢价（写入实付 − 写入 token × 本行输入单价）。按每条账单自己的输入单价折算，不套本地价目表；标准费用（倍率前）口径。负值表示写入代价超过命中节省，是真实结果，不会被归零。',
   note:<>{`命中省下 ${usdSigned(totals.grossSavedUsd)} · 写入溢价 ${usdSigned(totals.writePremiumUsd)}`}<div className="muted">{savingsNote}</div></>},
  {key:'cost',label:'缓存花费 · USD',badge:'读 + 写',value:usdPrecise(totals.cacheCostUsd),loading:report.isPending,
   hint:'缓存读与缓存写两段费用之和，同样来自上游账单；占标准费用的比例回答「为了复用，账单里有多少钱花在缓存上」。任一段上游没报时显示 —，不补 0。',
   note:`读 ${usdPrecise(totals.cacheReadCostUsd)} · 写 ${usdPrecise(totals.cacheCreationCostUsd)} · 占标准费用 ${percent(cacheCostShare)}`},
  {key:'coverage',label:'数据覆盖',badge:'已对账占比',value:coverage({matched:totals.matched,pending:totals.pending,unknown:totals.unknown+totals.unpriced,notApplicable:totals.notApplicable}),loading:report.isPending,
   hint:'只有已对账且有金额的账单才算覆盖；已对账但上游没给金额的行仍贡献 token，但金额是未知，计入未覆盖并单独标为「无金额」。待补账与无法对账既没有 token 也没有金额，不计入任何比例，所以覆盖度要与命中率一起读。',
   note:`已对账 ${count(totals.matched)}${totals.unpriced?` · 无金额 ${count(totals.unpriced)}`:''} · 待补账 ${count(totals.pending)} · 无法对账 ${count(totals.unknown)}`},
 ];
 const dims:[string,string,CacheGroup[]][]=[['sites','按站点',data?.sites||[]],['accounts','按账号',data?.accounts||[]],['tokens','按上游 Key',data?.tokens||[]],['keys','按分发 Key',data?.keys||[]],['models','按模型',data?.models||[]]];
 const rows=dims.find(([key])=>key===dimension)?.[2]||[];
 return <Space orientation="vertical" size={16} style={{width:'100%'}}>
  <div className="page-heading"><div><div className="eyebrow">CACHE LEDGER</div><h1>缓存与复用</h1><p>上游账单里的缓存命中、写入与净收益，按站点 / 账号 / Key 拆开；只读本地账目。</p></div><Space><span className="muted">{updatedLabel(report.dataUpdatedAt,refreshEvery.report)}</span><Link to={`/cost?costStart=${range.start}&costEnd=${range.end}`}><Button ghost>对照金额</Button></Link><Button icon={<ReloadOutlined/>} loading={report.isFetching} onClick={()=>{setTick(Date.now());report.refetch();sites.refetch();}}>刷新</Button></Space></div>
  <Alert type="info" showIcon title="命中率按上游账单算，分母只是提示侧三段 token" description="命中率 = 缓存读 ÷（未命中输入 + 缓存写 + 缓存读），输出不进分母；分母为 0 显示 —，不写 0%。净收益按每条账单自己的输入单价折算，是标准费用（倍率前）口径；上游没报的字段保持未知，不补 0。窗口与筛选与金额页完全一致，两页可以逐行对照。"/>
  {report.error&&<Alert type="error" showIcon title={report.error.message}/>}
  <Space wrap size={12} className="consumption-filters">
   <Select value={range.preset} options={presets()} style={{width:150}} onChange={pickPreset}/>
   {range.preset==='custom'&&<Space size={6}><Input type="date" value={range.start} min={shiftDay(today,-30)} max={range.end>today?today:range.end} onChange={e=>pickStart(e.target.value)}/><span className="muted">至</span><Input type="date" value={range.end} min={range.start} max={today} onChange={e=>pickEnd(e.target.value)}/></Space>}
   <Select allowClear placeholder="全部站点" style={{width:160}} value={siteId} options={siteOptions} onChange={pickSite}/>
   <Select allowClear showSearch optionFilterProp="label" placeholder="全部账号" style={{width:170}} value={accountId} options={accountOptions} onChange={pickAccount}/>
   <Select allowClear showSearch optionFilterProp="label" placeholder="全部模型（上游名称）" style={{width:210}} value={model} options={modelOptions} onChange={v=>set({Model:v})}/>
   <Select allowClear showSearch optionFilterProp="label" placeholder="全部分发 Key" style={{width:190}} value={keyId} options={keyOptions} onChange={v=>set({KeyId:v?String(v):undefined,KeyLabel:keyOptions.find(option=>option.value===v)?.label})}/>
   {tokenId&&<Tag closable onClose={()=>set({TokenId:undefined})}>上游 Key #{tokenId}</Tag>}
   {anyFilter&&<Button type="link" onClick={clearFilters}>清除筛选</Button>}
  </Space>
  <StatGrid items={cards}/>
  <Card title="缓存方向构成" extra={<Tag color="green">{businessZoneName()+' 日账'}</Tag>} loading={report.isPending}>
   <p className="muted" style={{margin:'0 0 10px'}}>提示侧三段 token 互斥：命中、写入、未命中；条宽即各自占提示侧的比例。输出单列，永远不在缓存分母里。</p>
   <CacheStack stats={totals}/>
   <Table<CacheDirection> className="request-log-table" size="small" rowKey={v=>v.key} dataSource={directions(totals)} pagination={false} columns={[
    {title:'方向',render:(_,v)=><span>{v.label}<div className="muted">{v.note}</div></span>},
    {title:'Token',width:120,render:(_,v)=><span className="log-numeric">{tokens(v.tokens)}</span>},
    {title:<Tooltip title="混合单价 = 该方向费用 ÷ 该方向 token，按百万 token 折算；多个模型混在一起时是加权值">混合单价 / 1M</Tooltip>,width:130,render:(_,v)=><span className="log-numeric">{unitPrice(v.costUsd,v.tokens)}</span>},
    {title:<Tooltip title="相对本页的未命中输入单价：0.10 表示一个命中 token 只要输入 token 的十分之一">相对输入单价</Tooltip>,width:120,render:(_,v)=>v.key==='output'?'—':<span className="log-numeric">{v.key==='miss'?(totals.input>0?'×1.00':'—'):ratioLabel(unitRatio(v.costUsd,v.tokens,totals.inputCostUsd,totals.input))}</span>},
    {title:'费用',width:120,render:(_,v)=><span className="log-numeric">{usdPrecise(v.costUsd)}</span>},
    {title:'占提示侧',width:110,render:(_,v)=>v.key==='output'?<span className="muted">不计入</span>:<span className="log-numeric">{percent(v.share)}</span>}
   ]}/>
  </Card>
  <Card title="每日缓存趋势" extra={<span className="muted">点某天把窗口切到当天</span>}>
   <p className="muted" style={{margin:'0 0 12px'}}>顶部数字是当日命中率；柱高是提示侧 token，自下而上为命中 / 写入 / 未命中（同一比例尺）。没有已对账账单的日期留空，不按 0 画。</p>
   <CacheTrend days={data?.days||[]} onPick={day=>set({Preset:'custom',Start:day,End:day})}/>
  </Card>
  <Card title="维度拆分" extra={<span className="muted">命中率与收益都按同一份已对账账单；Token 排序，提示侧大的在前</span>}>
   <Tabs activeKey={dimension} onChange={setDimension} items={dims.map(([key,label])=>({key,label,children:<DimensionTable rows={key===dimension?rows:[]} kind={key} onFilter={row=>filterBy(key,row)}/>}))}/>
  </Card>
  <details className="consumption-notes"><summary>数据口径与边界</summary><ul>
   <li>数据来自 <code>billing_pending</code> 的已对账行，与金额页同一份上游账本、同一段窗口与同一组筛选；打开页面只读本地账目，不会调用上游。</li>
   <li><b>命中率</b> = 缓存读 ÷（未命中输入 + 缓存写 + 缓存读）。三段 token 互斥，输出不计入；分母为 0 时显示 <b>—</b>，不写 0%。这条公式与 Sub2API 渠道监控的 cache rate 一致（分子 = 缓存读，分母 = 输入 + 缓存写 + 缓存读）。</li>
   <li><b>净收益</b> = 命中省下 − 写入溢价。命中省下 = 命中 token × 本行输入单价 − 命中实付；写入溢价 = 写入实付 − 写入 token × 本行输入单价。每一条账单用自己的 <code>input_cost ÷ input_tokens</code> 作为输入单价，因此不同模型、不同价目的账单合在一起也不会被平均掉。金额是标准费用（倍率前）口径；只有同时报出输入单价与两段缓存费用的账单参与，卡片写出参与条数。</li>
   <li>上游没报的字段不算 0：命中 / 写 / 未命中任一段缺失的已对账行会计入「未完整上报」，其已知 token 仍参与合计；金额段缺失显示 <b>—</b>。</li>
   <li>待补账与无法对账的行没有 token 与金额，不计入命中率与费用，页面用「数据覆盖」如实标出；补账按账号逐页读取，目标延迟约 5 分钟，高峰期可能更长。</li>
   <li>探测调用不进本页：探测多为首次请求、几乎没有可复用的前缀，混进来会把命中率压成噪声；探测的费用仍在金额页的探测口径里单独列出。</li>
   <li>上游账本的缓存写入 TTL 档位（5m / 30m / 1h / 12h）目前没有导入，本页只能给「缓存写」一个方向；需要按档位拆分时先补采集与存列，页面不会用估算替代。</li>
  </ul></details>
 </Space>;
}

function CacheStack({stats}:{stats:CacheStats}){
 const segments=promptSegments(stats);
 return <div className={`cache-stack${stats.prompt?'':' is-empty'}`} role="img" aria-label={`提示侧 ${tokens(stats.prompt)}：命中 ${tokens(stats.cacheRead)} / 写入 ${tokens(stats.cacheCreation)} / 未命中 ${tokens(stats.input)}`}>
  {segments.map(segment=><span key={segment.key} className={'seg-'+segment.key} style={{width:`${(segment.share||0)*100}%`}} title={`${segment.key==='read'?'命中':segment.key==='write'?'写入':'未命中'} ${tokens(segment.tokens)} · ${percent(segment.share)}`}/>)}
 </div>;
}

function CacheTrend({days,onPick}:{days:CacheDay[];onPick:(day:string)=>void}){
 if(!days.length)return <Empty description="所选日期暂无缓存数据"/>;
 const maximum=Math.max(1,...days.map(day=>day.prompt));
 return <div className="consumption-chart cache-trend" style={{gridTemplateColumns:`repeat(${days.length},minmax(46px,1fr))`}}>{days.map(day=>{
  const rate=cacheHitRate(day);
  const segments=promptSegments(day);
  return <button type="button" key={day.day} className="consumption-day" onClick={()=>onPick(day.day)} title={`${day.day} 命中率 ${percent(rate)}（${tokens(day.cacheRead)} / ${tokens(day.prompt)}） · 写入 ${tokens(day.cacheCreation)} · 未命中 ${tokens(day.input)} · 输出 ${tokens(day.output)} · 净收益 ${usdSigned(day.netSavedUsd)}`}>
   <span className="consumption-day-value">{percent(rate,0)}</span>
   <span className={`consumption-day-track${day.prompt?'':' is-missing'}`}>{segments.map(segment=><span key={segment.key} className={'seg-'+segment.key} style={{height:segment.tokens>0?`${Math.max(1,segment.tokens/maximum*100)}%`:'0%'}}/>)}</span>
   <span className="consumption-day-label">{day.day.slice(5)}</span>
   <span className={`consumption-day-state is-${day.state}`}>{dayStates[day.state]?.[0]||day.state}</span>
  </button>;
 })}</div>;
}

function DimensionTable({rows,kind,onFilter}:{rows:CacheGroup[];kind:string;onFilter:(row:CacheGroup)=>void}){
 return <Table<CacheGroup> className="request-log-table" size="small" rowKey={v=>v.kind+':'+v.id+':'+v.name} dataSource={rows} pagination={rows.length>20?{pageSize:20}:false} scroll={{x:1400}} locale={{emptyText:<Empty description="所选范围没有已对账的缓存账单"/>}} columns={[
  {title:kind==='sites'?'站点':kind==='accounts'?'账号':kind==='tokens'?'上游 Key':kind==='keys'?'分发 Key':'模型',render:(_,v)=><span className="log-wrap">{v.name}{v.detail&&<div className="muted">{v.detail}</div>}</span>},
  {title:<Tooltip title="缓存读 ÷ 提示侧；分母为 0 时显示 —">命中率</Tooltip>,width:96,render:(_,v)=><span className="log-numeric">{percent(cacheHitRate(v))}<div className="muted">{tokens(v.cacheRead)} / {tokens(v.prompt)}</div></span>},
  {title:'提示侧 token',width:130,render:(_,v)=><span className="log-numeric">{tokens(v.prompt)}<div className="muted">未命中 {tokens(v.input)}</div></span>},
  {title:'缓存读 / 写',width:130,render:(_,v)=><span className="log-numeric">{tokens(v.cacheRead)} / {tokens(v.cacheCreation)}<div className="muted">读/写 {factorLabel(reuseFactor(v))}</div></span>},
  {title:'方向占比',width:150,render:(_,v)=>{const hitRate=cacheHitRate(v);return <span className="consumption-share" title={`命中 ${percent(hitRate)} · 写入 ${percent(cacheWriteRate(v))} · 未命中 ${percent(cacheMissRate(v))}`}><span style={{width:`${hitRate?Math.max(2,hitRate*100):0}%`}}/></span>;}},
  {title:'缓存费用',width:150,render:(_,v)=><span className="log-numeric">{usdPrecise(v.cacheCostUsd)}<div className="muted">读 {usdPrecise(v.cacheReadCostUsd)} · 写 {usdPrecise(v.cacheCreationCostUsd)}</div></span>},
  {title:<Tooltip title="命中省下 − 写入溢价；负值表示写入代价超过命中节省">净收益</Tooltip>,width:120,render:(_,v)=><span className="log-numeric">{usdSigned(v.netSavedUsd)}{v.savingsRows>0&&<div className="muted">{count(v.savingsRows)} 条参与</div>}</span>},
  {title:'账单',width:130,render:(_,v)=><>{count(v.matched)}{v.unpriced>0&&<div className="muted">无金额 {count(v.unpriced)}</div>}{v.pending>0&&<div className="muted">待补账 {count(v.pending)}</div>}{v.unknown>0&&<div className="muted">无法对账 {count(v.unknown)}</div>}{v.unreported>0&&<div className="muted">未完整上报 {count(v.unreported)}</div>}</>},
  {title:'',width:76,render:(_,v)=><Button size="small" type="link" disabled={!v.id&&kind!=='models'} onClick={()=>onFilter(v)}>筛选</Button>}
 ]}/>;
}
