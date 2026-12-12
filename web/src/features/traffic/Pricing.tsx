import {useEffect,useMemo,useState} from 'react';
import {Link,useSearchParams} from 'react-router-dom';
import {Alert,Button,Card,Drawer,Empty,Input,Select,Space,Table,Tag,Tooltip} from 'antd';
import {ReloadOutlined} from '@ant-design/icons';
import {useQuery} from '@tanstack/react-query';
import {api,type Account,type PricingChange,type PricingClass,type PricingDay,type PricingLevel,type PricingModel,type PricingRecord,type PricingRecordPage,type PricingReport,type PricingSeries,type PricingUpstream,type Site} from '../../api';
import {businessToday,compactTokens,presetRange,shiftDay,usd,usdPrecise} from '../../consumption';
import {changeText,classLabels,classOrder,directionLabels,flagFilters,flagLabels,hasPrice,matchesFlag,observedPrices,price,priceDomain,rateLabel,upstreamLabel,type FlagFilter} from '../../pricing';
import StatGrid,{type StatItem} from '../../components/StatGrid';
import {businessZoneName,formatTime} from '../../time';
import {refreshEvery,updatedLabel} from '../../refresh';

const count=(n:number)=>n.toLocaleString('zh-CN');
// 预设窗口按服务端配置的业务时区切日，标签同时写出时区名，避免「今日」被读成浏览器本地日。
const presets=()=>[{value:'today',label:'今日（'+businessZoneName()+'）'},{value:'yesterday',label:'昨日（'+businessZoneName()+'）'},{value:'7d',label:'近 7 天'},{value:'30d',label:'近 30 天'},{value:'custom',label:'自定义'}];
const FLAG_VALUES:FlagFilter[]=['', 'raised','lowered','multi','peers','configured'];
// 一个上游行的身份：模型 + 站点 + 账号 + 上游 Key。价格变动与明细都按它回到同一行。
const upstreamKey=(v:{model:string;siteId:number;accountId:number;tokenId:number})=>[v.model,v.siteId,v.accountId,v.tokenId].join('|');
type Focus={model:string;siteId:number;accountId:number;tokenId:number;label:string};
type ChartPoint={x:number;y:number;amount:number};

export default function Pricing(){
  // today 只算一次会停在打开页面那天：按分钟推进一个 tick，跨业务时区零点后预设必须跟着换日期。
  const[tick,setTick]=useState(()=>Date.now());
  useEffect(()=>{const timer=setInterval(()=>setTick(Date.now()),60000);return()=>clearInterval(timer)},[]);
  const today=useMemo(()=>businessToday(new Date(tick)),[tick]);
  // 全部筛选写在 URL 上并加 price 前缀：与金额页、请求页共用同一套参数名会互相覆盖；
  // 分享链接也能把「哪个站点、哪几天、哪个模型、只看什么」一起带过去。
  const[params,setParams]=useSearchParams();
  const priceGet=(key:string)=>params.get('price'+key)||'';
  const priceSet=(patch:Record<string,string|undefined>)=>{const next=new URLSearchParams(params);for(const[key,value]of Object.entries(patch)){if(value)next.set('price'+key,value);else next.delete('price'+key)}setParams(next,{replace:true})};
  const positiveInt=(raw:string)=>{const value=Number(raw);return Number.isInteger(value)&&value>0?value:undefined};
  const storedPreset=priceGet('Preset');
  const preset=presets().some(option=>option.value===storedPreset)?storedPreset:(priceGet('Start')&&priceGet('End')?'custom':'7d');
  const range=useMemo(()=>{
    if(preset!=='custom'){const next=presetRange(preset,today);if(next)return{preset,start:next.start,end:next.end}}
    const start=priceGet('Start')||today;const end=priceGet('End')||today;
    return{preset:'custom',start:start>end?end:start,end:start>end?start:end};
  },[preset,today,params]);
  const siteId=positiveInt(priceGet('SiteId'));
  const accountId=positiveInt(priceGet('AccountId'));
  const accountLabel=priceGet('AccountLabel');
  const tokenId=positiveInt(priceGet('TokenId'));
  const tokenLabel=priceGet('TokenLabel');
  const model=priceGet('Model')||undefined;
  const page=Math.max(1,Number(priceGet('Page'))||1);
  const flag=(FLAG_VALUES.includes(priceGet('Flag') as FlagFilter)?priceGet('Flag'):'') as FlagFilter;
  const setPage=(value:number)=>priceSet({Page:value>1?String(value):undefined});
  const setFlag=(value:FlagFilter)=>priceSet({Flag:value||undefined});
  const ledgerQuery=(start:string,end:string)=>{
    const q=new URLSearchParams({start,end});
    if(siteId)q.set('siteId',String(siteId));
    if(accountId)q.set('accountId',String(accountId));
    if(tokenId)q.set('tokenId',String(tokenId));
    if(model)q.set('model',model);
    return q.toString();
  };
  const query=ledgerQuery(range.start,range.end);
  const report=useQuery({queryKey:['pricing',query],queryFn:()=>api<PricingReport>('/pricing?'+query),refetchInterval:refreshEvery.audit});
  const records=useQuery({queryKey:['pricing-records',query,page],queryFn:()=>api<PricingRecordPage>('/pricing/records?'+query+'&page='+page+'&pageSize=20')});
  const sites=useQuery({queryKey:['sites'],queryFn:()=>api<Site[]>('/sites')});
  // 账本里仍有的站点可能已被删除：站点级账号列表会 404，那时账号选项回落到报表自身。
  const siteExists=!!siteId&&(sites.data||[]).some(site=>site.id===siteId);
  const accounts=useQuery({queryKey:['site-accounts',siteId],queryFn:()=>api<Account[]>('/sites/'+siteId+'/accounts'),enabled:siteExists});
  const data=report.data;
  const totals=data?.totals;
  // 下拉选项取自报表本身（它是唯一还认识已删除对象的数据源），并在本次会话内只增不减：
  // 选中某个模型或 Key 之后报表就只剩它了，选项若跟着收缩，换一个对象就得先清除再选。
  const[knownModels,setKnownModels]=useState<string[]>([]);
  const[knownTokens,setKnownTokens]=useState<{value:number;label:string}[]>([]);
  useEffect(()=>{
    const rows=data?.upstreams||[];
    setKnownModels(previous=>[...new Set([...previous,...rows.map(u=>u.model)])].sort());
    const tokens=rows.filter(u=>u.tokenId>0).map(u=>({value:u.tokenId,label:(u.accountName||'账号 #'+u.accountId)+' · '+(u.tokenName||'上游 Key #'+u.tokenId)}));
    setKnownTokens(previous=>[...new Map([...previous,...tokens].map(option=>[option.value,option])).values()].sort((a,b)=>a.label.localeCompare(b.label,'zh-CN')));
  },[data?.upstreams]);
  const modelOptions=useMemo(()=>knownModels.map(name=>({value:name,label:name})),[knownModels]);
  const tokenOptions=useMemo(()=>{
    const list=knownTokens;
    return tokenId&&!list.some(option=>option.value===tokenId)?[{value:tokenId,label:tokenLabel||'上游 Key #'+tokenId},...list]:list;
  },[knownTokens,tokenId,tokenLabel]);
  const accountOptions=useMemo(()=>{
    const list=siteExists?(accounts.data||[]).map(a=>({value:a.id,label:a.name})):(data?.upstreams||[]).map(u=>({value:u.accountId,label:u.accountName||'账号 #'+u.accountId}));
    const unique=[...new Map(list.map(option=>[option.value,option])).values()];
    return accountId&&!unique.some(option=>option.value===accountId)?[{value:accountId,label:accountLabel||'账号 #'+accountId},...unique]:unique;
  },[siteExists,accounts.data,data?.upstreams,accountId,accountLabel]);
  const siteOptions=useMemo(()=>{
    const list=(sites.data||[]).map(site=>({value:site.id,label:site.name}));
    return siteId&&!list.some(option=>option.value===siteId)?[{value:siteId,label:'站点 #'+siteId+'（已删除）'},...list]:list;
  },[sites.data,siteId]);
  const anyFilter=!!(siteId||accountId||tokenId||model);
  const pickPreset=(value:string)=>value==='custom'?priceSet({Preset:'custom',Start:range.start,End:range.end,Page:undefined}):priceSet({Preset:value,Start:undefined,End:undefined,Page:undefined});
  // 换站点或换账号必须一并清掉上游 Key：Key 属于原站点，留着会在新范围内做越权筛选。
  const pickSite=(value:number|undefined)=>priceSet({SiteId:value?String(value):undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined,TokenLabel:undefined,Page:undefined});
  const pickAccount=(value:number|undefined)=>priceSet({AccountId:value?String(value):undefined,AccountLabel:value?accountOptions.find(option=>option.value===value)?.label:undefined,TokenId:undefined,TokenLabel:undefined,Page:undefined});
  const pickToken=(value:number|undefined)=>priceSet({TokenId:value?String(value):undefined,TokenLabel:value?tokenOptions.find(option=>option.value===value)?.label:undefined,Page:undefined});
  const clearFilters=()=>priceSet({SiteId:undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined,TokenLabel:undefined,Model:undefined,Flag:undefined,Page:undefined});
  const focusOn=(v:PricingUpstream)=>setFocus({model:v.model,siteId:v.siteId,accountId:v.accountId,tokenId:v.tokenId,label:upstreamLabel(v)});
  const[focus,setFocus]=useState<Focus|null>(null);
  // 只看某类标记是展示过滤：不改变报表口径，也不需要重新请求。
  const upstreams=useMemo(()=>(data?.upstreams||[]).filter(u=>matchesFlag(u,flag)),[data?.upstreams,flag]);
  const changes=useMemo(()=>{
    const list=data?.changes||[];
    if(!flag)return list;
    const visible=new Set(upstreams.map(upstreamKey));
    return list.filter(c=>visible.has(upstreamKey(c)));
  },[data?.changes,upstreams,flag]);
  const toggleFlag=(value:FlagFilter)=>setFlag(flag===value?'':value);
  const cards:StatItem[]=[
    {key:'rows',label:'上游日志行',badge:'已对账',value:count(totals?.matched||0),loading:report.isPending,
     hint:'只统计本地已与上游 usage 日志按账号 + X-Client-Request-ID + 模型精确对上的行。待补账与无法对账的行没有金额，也就没有单价，不按 0 计入。',
     note:`可算单价 ${count(totals?.priced||0)} · 算不出 ${count(totals?.unpriced||0)} · 待补账 ${count(totals?.pending||0)} · 无法对账 ${count(totals?.unknown||0)}`},
    {key:'raises',label:'涨价',badge:'窗口内',value:count(totals?.raises||0),loading:report.isPending,onClick:()=>toggleFlag('raised'),active:flag==='raised',
     hint:'同一上游、同一模型、同一类 Token 在窗口内出现了新的单价：旧单价在新单价首次出现之后基本不再使用（残留不超过旧价行数的 5%），且新单价更高（差异超过 0.1%）。新价那一档被上游标记为长上下文计费时不算涨价。按「上游 × Token 类别」计数。',
     note:'点一下只看这些上游'},
    {key:'peers',label:'高于同模型最低价',badge:'跨上游',value:count(totals?.abovePeers||0),loading:report.isPending,onClick:()=>toggleFlag('peers'),active:flag==='peers',
     hint:'同一模型下，这个上游的现价高于最便宜的那个上游。不同上游可以合法地卖不同的价，所以这是对比而不是结论；页面同时给出最便宜的是谁。',
     note:'点一下只看这些上游'},
    {key:'configured',label:'高于本地配置价',badge:'最终价',value:count(totals?.aboveConfigured||0),loading:report.isPending,onClick:()=>toggleFlag('configured'),active:flag==='configured',
     hint:'实测最终单价（单价 × 倍率）高于你在「模型池与路由 → 调度策略与价格」里为这个上游 Key 填的最终价。只有填过价格的 Key 才会有这一项；填了多个互相冲突的价格时页面不给出结论。',
     note:'点一下只看这些上游'},
    {key:'lowers',label:'降价',badge:'窗口内',value:count(totals?.lowers||0),loading:report.isPending,onClick:()=>toggleFlag('lowered'),active:flag==='lowered',
     hint:'与涨价同一判定，方向相反：旧单价停用之后出现的新单价更低。',
     note:'点一下只看这些上游'},
    {key:'multi',label:'多档 / 多价并存',badge:'需人工判断',value:count(totals?.multiLevel||0),loading:report.isPending,onClick:()=>toggleFlag('multi'),active:flag==='multi',
     hint:'同一上游同一模型同时有多个单价在用：Token 区间互不重叠是档位（例如长上下文），区间相同是峰谷时段或服务档位。页面不把它们算成涨价，但会把每一档的行数、Token 区间和时间段列出来。',
     note:`倍率变动 ${count(totals?.rateChanges||0)} 个上游`},
  ];
  return <Space orientation="vertical" size={16} style={{width:'100%'}}>
   <div className="page-heading"><div><div className="eyebrow">PRICING AUDIT</div><h1>价格核查</h1><p>从上游日志还原每个模型的输入 / 输出单价，定位哪些上游悄悄改了定价。</p></div><Space><span className="muted">{updatedLabel(report.dataUpdatedAt, refreshEvery.audit)}</span><Button icon={<ReloadOutlined/>} loading={report.isFetching} onClick={()=>{setTick(Date.now());report.refetch();records.refetch();}}>刷新</Button></Space></div>
   <Alert type="info" showIcon title="单价只来自上游日志，算法与 Sub2API「使用记录」的输入 / 输出单价一致" description="单价 = 该类费用 ÷ 该类 Token × 1,000,000（美元 / 百万 Token）。输入、输出按文本 Token 计（扣除图片 Token），缓存读、缓存写按各自 Token。单价是倍率之前的模型价；倍率单独列出，实付单价 = 单价 × 倍率。算不出单价的行显示为 —，不按 0 补齐，也不用本地价格表推算。要判断是不是「悄悄」涨过价，请把窗口拉到近 30 天：只有窗口里同时包含旧价与新价，才会被标成涨价。"/>
   {report.error&&<Alert type="error" showIcon title={report.error.message}/>}
   <Space wrap size={12} className="consumption-filters">
    <Select value={range.preset} options={presets()} style={{width:150}} onChange={pickPreset}/>
    {range.preset==='custom'&&<Space size={6}><Input type="date" value={range.start} min={shiftDay(today,-30)} max={range.end>today?today:range.end} onChange={e=>e.target.value?priceSet({Preset:'custom',Start:e.target.value,Page:undefined}):priceSet({Preset:'7d',Start:undefined,End:undefined,Page:undefined})}/><span className="muted">至</span><Input type="date" value={range.end} min={range.start} max={today} onChange={e=>priceSet({Preset:'custom',End:e.target.value,Page:undefined})}/></Space>}
    <Select allowClear placeholder="全部站点" style={{width:160}} value={siteId} options={siteOptions} onChange={pickSite}/>
    <Select allowClear showSearch optionFilterProp="label" placeholder="全部账号" style={{width:170}} value={accountId} options={accountOptions} onChange={pickAccount}/>
    <Select allowClear showSearch optionFilterProp="label" placeholder="全部模型（上游名称）" style={{width:210}} value={model} options={modelOptions} onChange={v=>priceSet({Model:v,Page:undefined})}/>
    <Select allowClear showSearch optionFilterProp="label" placeholder="全部上游 Key" style={{width:210}} value={tokenId} options={tokenOptions} onChange={pickToken}/>
    <Select style={{width:200}} value={flag} options={flagFilters} onChange={v=>setFlag(v as FlagFilter)}/>
    {anyFilter&&<Button type="link" onClick={clearFilters}>清除筛选</Button>}
   </Space>
   <StatGrid items={cards}/>
   <Card title="价格变动" extra={<span className="muted">涨价在前，按幅度排序 · 共 {count(changes.length)} 项</span>}>
    <p className="muted" style={{margin:'0 0 12px'}}>只列「旧价停用后出现新价」的变化。多个单价同时在用的上游不在这里：它们在下方表格里标为「并行档位」或「多价并存」，点「趋势」可以看到每一档的 Token 区间与时间段。</p>
    <Table<PricingChange> className="request-log-table" size="small" rowKey={v=>upstreamKey(v)+'|'+v.class} dataSource={changes} pagination={changes.length>20?{pageSize:20}:false} scroll={{x:1200}} locale={{emptyText:<Empty description="所选范围内没有单价被替换的记录"/>}} columns={[
     {title:'模型',width:170,render:(_,v)=><span className="log-wrap">{v.model}</span>},
     {title:'上游（站点 / 账号 / Key）',width:230,render:(_,v)=><span className="log-wrap">{v.siteName||'站点 #'+v.siteId}<div className="muted">{v.accountName||'账号 #'+v.accountId} · {v.tokenName||'上游 Key #'+v.tokenId}</div></span>},
     {title:'类别',width:76,render:(_,v)=><Tag color={v.direction==='up'?'red':'green'}>{classLabels[v.class]||v.class} {v.direction==='up'?'上涨':'下降'}</Tag>},
     {title:'原价 → 现价（$/百万 Token）',width:200,render:(_,v)=><span className="log-numeric">{price(v.from)} → <b>{price(v.to)}</b></span>},
     {title:'幅度',width:96,render:(_,v)=>{const c=changeText(v.ratio);return <span className={'log-numeric '+(c.tone==='up'?'cost-red':c.tone==='down'?'stat-down':'')}>{c.text}</span>}},
     {title:'旧价最后出现 → 新价首次出现',width:250,render:(_,v)=><span className="log-numeric">{formatTime(v.fromAt)}<div className="muted">{formatTime(v.toAt)}</div></span>},
     {title:'行数（旧 / 新）',width:150,render:(_,v)=><span className="log-numeric">{count(v.rowsBefore)} / {count(v.rowsAfter)}<div className="muted">{compactTokens(v.tokensAfter)} Token{v.longContextAfter?` · 长上下文 ${count(v.longContextAfter)} 条`:''}</div></span>},
     {title:'',width:76,render:(_,v)=><Button size="small" type="link" onClick={()=>setFocus({model:v.model,siteId:v.siteId,accountId:v.accountId,tokenId:v.tokenId,label:upstreamLabel(v)})}>趋势</Button>},
    ]}/>
   </Card>
   <Card title="上游单价" extra={<span className="muted">{count(upstreams.length)} 个「模型 × 上游」· 单价均为倍率前 · 美元 / 百万 Token</span>}>
    <Table<PricingUpstream> className="request-log-table" size="small" rowKey={upstreamKey} loading={report.isPending} dataSource={upstreams} pagination={upstreams.length>20?{pageSize:20}:false} scroll={{x:1800}} locale={{emptyText:<Empty description="所选范围内没有能算出单价的已对账日志"/>}} columns={[
     {title:'模型',width:170,render:(_,v)=><span className="log-wrap">{v.model}</span>},
     {title:'上游（站点 / 账号 / Key）',width:220,render:(_,v)=><span className="log-wrap">{v.siteName||'站点 #'+v.siteId}<div className="muted">{v.accountName||'账号 #'+v.accountId} · {v.tokenName||'上游 Key #'+v.tokenId}</div></span>},
     {title:<Tooltip title="现价 = 窗口结束时仍在用的那一档单价；基线 = 窗口内最早出现的那一档。两者之间是变化幅度。">输入单价（现价 / 基线）</Tooltip>,width:190,render:(_,v)=><ClassCell item={v.input}/>},
     {title:<Tooltip title="现价 = 窗口结束时仍在用的那一档单价；基线 = 窗口内最早出现的那一档。两者之间是变化幅度。">输出单价（现价 / 基线）</Tooltip>,width:190,render:(_,v)=><ClassCell item={v.output}/>},
     {title:'缓存读 / 缓存写',width:150,render:(_,v)=><span className="log-numeric">{price(v.cacheRead.current)}<div className="muted">{price(v.cacheCreation.current)}</div></span>},
     {title:<Tooltip title="上游分组倍率。实付单价 = 单价 × 倍率；倍率本身变动也会改变最终花费，但它不是模型定价。">倍率 / 实付输入单价</Tooltip>,width:150,render:(_,v)=><span className="log-numeric">{rateLabel(v.rate.current)}{v.rate.changed&&<Tag color="purple" style={{marginLeft:4}}>变动</Tag>}<div className="muted">实付 {price(v.input.currentEffective)}</div></span>},
     {title:<Tooltip title="同一模型下最便宜的那个上游的现价，以及本上游相对它的幅度（输入 / 输出各一行）。不同上游可以合法地卖不同的价。">同模型最低价（输入 / 输出）</Tooltip>,width:180,render:(_,v)=>v.peerInput||v.peerOutput?<Tooltip title={[v.peerInput?'输入最低价来自：'+v.peerInput.lowestUpstream:'',v.peerOutput?'输出最低价来自：'+v.peerOutput.lowestUpstream:''].filter(Boolean).join('；')}><span className="log-numeric"><div className={v.peerInput?.above?'cost-red':''}>输入 {v.peerInput?`${price(v.peerInput.lowest)} · ${changeText(v.peerInput.ratio).text}`:'—'}</div><div className={v.peerOutput?.above?'cost-red':'muted'}>输出 {v.peerOutput?`${price(v.peerOutput.lowest)} · ${changeText(v.peerOutput.ratio).text}`:'—'}</div></span></Tooltip>:<span className="muted">只有这一个上游</span>},
     {title:<Tooltip title="你在「模型池与路由 → 调度策略与价格」里为这个 Key 填的最终价（含倍率），与实付单价比较（输入 / 输出各一行）。">本地配置价（输入 / 输出）</Tooltip>,width:180,render:(_,v)=>v.configured?<span className="log-numeric">{v.configured.conflict?<Tooltip title="多个路由通道给同一个 Key × 模型填了不同的价格，页面不给出结论"><Tag color="orange">配置冲突</Tag></Tooltip>:<><div className={v.configured.inputRatio&&changeText(v.configured.inputRatio).tone==='up'?'cost-red':''}>输入 {v.configured.input?`${price(v.configured.input)} · ${changeText(v.configured.inputRatio).text}`:'—'}</div><div className={v.configured.outputRatio&&changeText(v.configured.outputRatio).tone==='up'?'cost-red':''}>输出 {v.configured.output?`${price(v.configured.output)} · ${changeText(v.configured.outputRatio).text}`:'—'}</div></>}{v.configured.expired&&<Tag color="default">已过期</Tag>}</span>:<span className="muted">未填写</span>},
     {title:'行数',width:96,render:(_,v)=><span className="log-numeric">{count(v.rows)}<div className="muted">{formatTime(v.lastAt).slice(5,16)}</div></span>},
     {title:'标记',width:170,render:(_,v)=>v.flags.length?<Space wrap size={4}>{v.flags.map(f=><Tag key={f} color={flagLabels[f]?.[1]||'default'}>{flagLabels[f]?.[0]||f}</Tag>)}</Space>:<span className="muted">—</span>},
     {title:'',width:76,render:(_,v)=><Button size="small" type="link" onClick={()=>focusOn(v)}>趋势</Button>},
    ]}/>
   </Card>
   <Card title="模型对比" extra={<span className="muted">同一模型在不同上游之间的价差</span>}>
    <Table<PricingModel> className="request-log-table" size="small" rowKey="model" dataSource={data?.models||[]} pagination={(data?.models||[]).length>20?{pageSize:20}:false} scroll={{x:1100}} locale={{emptyText:<Empty description="所选范围内没有可对比的模型"/>}} columns={[
     {title:'模型',render:(_,v)=><span className="log-wrap">{v.model}</span>},
     {title:'上游数',width:90,render:(_,v)=>count(v.upstreams)},
     {title:'行数',width:100,render:(_,v)=>count(v.rows)},
     {title:'输入单价（最低 ~ 最高）',width:230,render:(_,v)=><span className="log-numeric">{price(v.inputLowest)} ~ {price(v.inputHighest)}{v.upstreams>1&&<div className={v.inputSpread&&changeText(v.inputSpread).tone==='up'?'cost-red':'muted'}>价差 {changeText(v.inputSpread).text}</div>}</span>},
     {title:'输出单价（最低 ~ 最高）',width:230,render:(_,v)=><span className="log-numeric">{price(v.outputLowest)} ~ {price(v.outputHighest)}{v.upstreams>1&&<div className={v.outputSpread&&changeText(v.outputSpread).tone==='up'?'cost-red':'muted'}>价差 {changeText(v.outputSpread).text}</div>}</span>},
     {title:'涨价项',width:90,render:(_,v)=>v.raises?<span className="cost-red">{count(v.raises)}</span>:<span className="muted">0</span>},
     {title:'',width:76,render:(_,v)=><Button size="small" type="link" onClick={()=>priceSet({Model:model===v.model?undefined:v.model,Page:undefined})}>筛选</Button>},
    ]}/>
   </Card>
   <Card title="日志明细" extra={<span className="muted">共 {count(records.data?.total||0)} 条已对账记录 · 读取只查本地账目</span>}>
    {records.error&&<Alert type="error" showIcon title={records.error.message}/>}
    <Table<PricingRecord> className="request-log-table" size="small" rowKey={v=>v.requestId+':'+v.sequence} loading={records.isPending} dataSource={records.data?.items} scroll={{x:1900}} locale={{emptyText:<Empty description="所选范围暂无已对账的上游日志"/>}} pagination={{current:page,pageSize:20,total:records.data?.total,showSizeChanger:false,showTotal:t=>'共 '+t+' 条',onChange:p=>setPage(p)}} columns={[
     {title:'上游调用时间',width:150,render:(_,v)=><span className="log-numeric">{formatTime(v.occurredAt)}<div className="muted">{v.day} · {businessZoneName()}</div></span>},
     {title:'模型',width:160,render:(_,v)=><span className="log-wrap">{v.model}</span>},
     {title:'上游',width:210,render:(_,v)=><span className="log-wrap">{v.siteName||'站点 #'+v.siteId}<div className="muted">{v.accountName||'账号 #'+v.accountId} · {v.tokenName||'上游 Key #'+v.tokenId}</div></span>},
     {title:<Tooltip title="费用 ÷ 文本 Token × 1,000,000。输入、输出按文本 Token 计（扣除图片 Token）。">输入：费用 / Token / 单价</Tooltip>,width:200,render:(_,v)=><span className="log-numeric">{usdPrecise(v.inputCostUsd)} · {compactTokens(v.input)}<div><b>{price(v.inputPrice)}</b>{v.imageInput?<span className="muted"> · 含图片 {compactTokens(v.imageInput)}</span>:null}</div></span>},
     {title:'输出：费用 / Token / 单价',width:200,render:(_,v)=><span className="log-numeric">{usdPrecise(v.outputCostUsd)} · {compactTokens(v.output)}<div><b>{price(v.outputPrice)}</b>{v.imageOutput?<span className="muted"> · 含图片 {compactTokens(v.imageOutput)}</span>:null}</div></span>},
     {title:'缓存读 / 写：单价',width:150,render:(_,v)=><span className="log-numeric">{price(v.cacheReadPrice)}<div className="muted">{price(v.cacheCreationPrice)}</div></span>},
     {title:<Tooltip title="实付单价 = 单价 × 这一行的倍率。">倍率 / 实付（输入 · 输出）</Tooltip>,width:180,render:(_,v)=><span className="log-numeric">{rateLabel(v.rateMultiplier)}<div className="muted">{price(v.inputEffective)} · {price(v.outputEffective)}</div></span>},
     {title:'实际费用',width:120,render:(_,v)=><Tooltip title={v.actualUsd==null?'上游未提供金额':v.actualUsd}><span className="log-numeric">{usd(v.actualUsd)}{v.costSource==='quota_derived'&&<Tag>额度换算</Tag>}{v.costSource==='rate_derived'&&<Tag>按倍率派生</Tag>}</span></Tooltip>},
     {title:'计费标记',width:150,render:(_,v)=><Space wrap size={4}>{v.longContext&&<Tag color="orange">长上下文</Tag>}{v.serviceTier&&<Tag>{v.serviceTier}</Tag>}{v.billingMode&&v.billingMode!=='token'&&<Tag>{v.billingMode}</Tag>}{v.costCheck==='components_mismatch'&&<Tooltip title="上游给的分段费用之和与标准费用对不上"><Tag color="red">分段不符</Tag></Tooltip>}{v.costCheck==='rate_mismatch'&&<Tooltip title="标准费用 × 倍率与实际费用对不上"><Tag color="red">倍率不符</Tag></Tooltip>}{!v.longContext&&!v.serviceTier&&(!v.billingMode||v.billingMode==='token')&&v.costCheck!=='components_mismatch'&&v.costCheck!=='rate_mismatch'&&<span className="muted">—</span>}</Space>},
     {title:'关联',width:150,render:(_,v)=><Tooltip title={'在请求列表里查 '+v.requestId}><Link className="log-wrap" to={'/requests?q='+encodeURIComponent(v.requestId)}>{v.requestId.slice(0,12)}…</Link></Tooltip>},
    ]}/>
   </Card>
   <details className="consumption-notes"><summary>数据口径与边界</summary><ul>
    <li><b>单价</b>取自 Sub2API <code>/api/v1/usage</code> 每条日志的 <code>input_cost</code> / <code>output_cost</code> / <code>cache_read_cost</code> / <code>cache_creation_cost</code> 与对应 Token：<code>费用 ÷ Token × 1,000,000</code>，与上游「使用记录」页的输入单价、输出单价同一算法。输入、输出扣除图片 Token（上游把图片 Token 单独计价），所以分母是文本 Token。</li>
    <li><b>单价是倍率之前的模型价。</b>上游分组倍率（<code>rate_multiplier</code>）单独列出；实付单价 = 单价 × 倍率。倍率变动会改变最终花费，但它不是模型定价，页面把它标为「倍率变动」而不是涨价。</li>
    <li><b>涨价</b>的判定：同一上游、同一模型、同一类 Token 出现新的单价，旧单价在新单价首次出现之后基本不再使用（残留不超过旧价行数的 5%，用来容忍调价瞬间的残留行），且新单价更高，差异超过 0.1%（上游把费用写到固定小数位，单行单价会有远小于任何真实调价的舍入残差）。新价那一档被上游标记为长上下文计费时判为档位而不是涨价。<b>并行档位</b>（Token 区间互不重叠，或上游标记的长上下文）与<b>多价并存</b>（区间相同，例如峰谷时段、服务档位）不计入涨价，但每一档的行数、Token 区间与时间段都会列出。峰谷时段在窗口很短（只覆盖一个峰段和一个谷段）时会看起来像一次调价：打开「趋势」看每日单价，每天交替时每日单价基本不变。</li>
    <li><b>高于同模型最低价</b>是跨上游对比，不是结论：不同上游可以合法地卖不同的价。页面同时给出最便宜的是哪个上游。</li>
    <li><b>高于本地配置价</b>只在该上游 Key 填过调度价格时有值。配置价是含倍率的最终价，所以只与实付单价比较；多个路由通道填了互相冲突的价格时页面不给出结论，只标「配置冲突」。</li>
    <li>只统计<b>已对账</b>的行。待补账、无法对账、已隔离的行没有金额，也就没有单价，不按 0 计入；已对账但上游没给分段费用或 Token 的行计入「算不出单价」。探测调用在账本里只有实报总额，没有分段成本，因此不在本页。</li>
    <li>窗口按业务时区的自然日划分，最长 31 天，与金额页一致。打开页面只读本地账目，不调用上游；历史长度取决于本地账目的保留。</li>
   </ul></details>
   <Drawer title={focus?`价格趋势 · ${focus.model}`:'价格趋势'} size="min(1100px, 100vw)" open={!!focus} onClose={()=>setFocus(null)} destroyOnHidden>
    {focus&&<SeriesView focus={focus} start={range.start} end={range.end}/>}
   </Drawer>
  </Space>;
}

// 一类 Token 的单价格：现价在上，基线与变化在下；没有单价时是「—」。
function ClassCell({item}:{item:PricingClass}){
  if(!hasPrice(item))return <span className="muted">—</span>;
  const change=changeText(item.change);
  const [label,color]=directionLabels[item.direction]||['—','default'];
  const tip=[`现价 ${price(item.current)}（${item.currentAt?formatTime(item.currentAt):'—'}）`,`基线 ${price(item.baseline)}（${item.baselineAt?formatTime(item.baselineAt):'—'}）`,`窗口内 ${item.levels} 档 · 最低 ${price(item.min)} · 最高 ${price(item.max)}`].join('；');
  return <Tooltip title={tip}><span className="log-numeric"><b>{price(item.current)}</b>{item.levels>1&&<Tag color={color} style={{marginLeft:4}}>{label}</Tag>}<div className={change.tone==='up'?'cost-red':change.tone==='down'?'stat-down':'muted'}>基线 {price(item.baseline)} · {change.text}</div></span></Tooltip>;
}

function SeriesView({focus,start,end}:{focus:Focus;start:string;end:string}){
  const query=useMemo(()=>{
    const q=new URLSearchParams({start,end,model:focus.model});
    if(focus.siteId)q.set('siteId',String(focus.siteId));
    if(focus.accountId)q.set('accountId',String(focus.accountId));
    if(focus.tokenId)q.set('tokenId',String(focus.tokenId));
    return q.toString();
  },[focus,start,end]);
  const series=useQuery({queryKey:['pricing-series',query],queryFn:()=>api<PricingSeries>('/pricing/series?'+query)});
  if(series.error)return <Alert type="error" showIcon title={series.error.message}/>;
  const data=series.data;
  const days=data?.days||[];
  const levelRows=(name:string)=>data?.levels.filter(l=>l.class===name)||[];
  return <Space orientation="vertical" size={16} style={{width:'100%'}}>
   <div className="muted">{focus.label} · {start} 至 {end}（{businessZoneName()}） · 共 {count(data?.rows||0)} 条已对账记录</div>
   {!series.isPending&&!days.length&&<Empty description="所选范围内这个上游没有已对账的日志"/>}
   {classOrder.map(name=>{
    const values=days.map(d=>classOfDay(d,name).price);
    if(!values.some(v=>v!=null))return null;
    return <Card key={name} size="small" title={`${classLabels[name]}单价 · 每日`} extra={<span className="muted">美元 / 百万 Token · 倍率前</span>}>
     <PriceChart days={days} values={values}/>
     <Table<PricingDay> className="request-log-table" size="small" rowKey="day" pagination={false} dataSource={days} scroll={{x:760}} columns={[
      {title:'日期',width:110,render:(_,v)=>v.day},
      {title:'行数',width:80,render:(_,v)=>count(v.rows)},
      {title:'单价',width:130,render:(_,v)=><b className="log-numeric">{price(classOfDay(v,name).price)}</b>},
      {title:'最低 ~ 最高',width:170,render:(_,v)=><span className="log-numeric">{price(classOfDay(v,name).min)} ~ {price(classOfDay(v,name).max)}</span>},
      {title:'Token',width:110,render:(_,v)=>compactTokens(classOfDay(v,name).tokens)},
      {title:'费用',width:120,render:(_,v)=><span className="log-numeric">{usdPrecise(classOfDay(v,name).costUsd)}</span>},
      {title:'倍率',width:120,render:(_,v)=><span className="log-numeric">{v.rateMin===v.rateMax?rateLabel(v.rateMin):`${rateLabel(v.rateMin)} ~ ${rateLabel(v.rateMax)}`}</span>},
      {title:'长上下文',width:90,render:(_,v)=>v.longContext?count(v.longContext):<span className="muted">—</span>},
     ]}/>
    </Card>;
   })}
   <Card size="small" title="价格档位" extra={<span className="muted">同一上游同一模型同时在用的每一个单价</span>}>
    <Table<PricingLevel> className="request-log-table" size="small" rowKey={v=>v.class+'|'+v.firstAt+'|'+v.price} pagination={false} dataSource={data?.levels||[]} scroll={{x:980}} locale={{emptyText:<Empty description="没有可列出的单价"/>}} columns={[
     {title:'类别',width:76,render:(_,v)=>classLabels[v.class]||v.class},
     {title:'单价',width:120,render:(_,v)=><b className="log-numeric">{price(v.price)}</b>},
     {title:'区间',width:170,render:(_,v)=><span className="log-numeric">{price(v.min)} ~ {price(v.max)}</span>},
     {title:'行数',width:80,render:(_,v)=>count(v.rows)},
     {title:'Token 区间',width:170,render:(_,v)=><span className="log-numeric">{compactTokens(v.minTokens)} ~ {compactTokens(v.maxTokens)}</span>},
     {title:'首次 ~ 最后',width:230,render:(_,v)=><span className="log-numeric">{formatTime(v.firstAt)}<div className="muted">{formatTime(v.lastAt)}</div></span>},
     {title:'长上下文',width:90,render:(_,v)=>v.longContext?count(v.longContext):<span className="muted">—</span>},
     {title:'实付单价',width:110,render:(_,v)=><span className="log-numeric">{price(v.effective)}</span>},
    ]}/>
    <p className="muted" style={{margin:'10px 0 0'}}>档位按单行单价聚类（差异超过 0.1% 视为不同档），表中的单价是这一档的加权值（费用合计 ÷ Token 合计）。Token 区间互不重叠的两档通常是按上下文长度分档；区间相同的两档通常是峰谷时段或服务档位。</p>
   </Card>
   {classOrder.some(name=>levelRows(name).length>1)&&<Alert type="warning" showIcon title="这个上游在这个模型上有多个单价同时在用" description="对照上表的 Token 区间与时间段：区间不重叠是按上下文长度分档；区间相同则可能是峰谷时段或服务档位。只有旧价基本停用、新价随后出现，页面才会把它算成涨价。"/>}
  </Space>;
}

function classOfDay(day:PricingDay,name:string){
  switch(name){
    case 'input':return day.input;
    case 'output':return day.output;
    case 'cacheRead':return day.cacheRead;
    default:return day.cacheCreation;
  }
}

// 价格是一条线而不是柱子：纵轴按这一类单价的最低 ~ 最高取值，不强制从 0 起
// （从 0 起会把 3.00 → 3.60 画成一条几乎水平的线）。缺单价的日子留空，不补 0。
function PriceChart({days,values}:{days:PricingDay[];values:(string|null)[]}){
  const domain=priceDomain(values);
  if(!domain)return null;
  const observed=observedPrices(values);
  const width=Math.max(320,days.length*64);
  const height=140;
  const padX=14,padY=16;
  const span=domain.max-domain.min||1;
  const points=values.map((value,index)=>{
    const amount=Number(value);
    if(value==null||value.trim()===''||!Number.isFinite(amount))return null;
    const x=days.length===1?width/2:padX+index*(width-2*padX)/(days.length-1);
    const y=height-padY-((amount-domain.min)/span)*(height-2*padY);
    return {x,y,amount};
  });
  const segments:ChartPoint[][]=[];
  let current:ChartPoint[]=[];
  for(const point of points){
    if(point){current.push(point);continue}
    if(current.length){segments.push(current);current=[]}
  }
  if(current.length)segments.push(current);
  return <div className="pricing-chart">
   <svg viewBox={`0 0 ${width} ${height}`} role="img" aria-label="每日单价走势" preserveAspectRatio="none">
    <line x1={padX} x2={width-padX} y1={height-padY} y2={height-padY} className="pricing-chart-axis"/>
    {segments.map((segment,index)=><polyline key={index} fill="none" className="pricing-chart-line" points={segment.map(p=>`${p.x},${p.y}`).join(' ')}/>)}
    {points.map((point,index)=>point&&<circle key={index} cx={point.x} cy={point.y} r={3} className="pricing-chart-dot"><title>{`${days[index].day}：${price(values[index])}`}</title></circle>)}
   </svg>
   <div className="pricing-chart-foot"><span>{days[0]?.day}</span><span>最低 {price(String(Math.min(...observed)))} · 最高 {price(String(Math.max(...observed)))}</span><span>{days[days.length-1]?.day}</span></div>
  </div>;
}
