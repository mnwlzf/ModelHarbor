// Pure helpers for the consumption page. Provider USD amounts travel as decimal
// strings, so they are trimmed for display instead of being parsed as floats.
import { todayKey } from './time.ts';
import type {ConsumptionProbeSpend} from './api';

export type AmountTotals={matched:number;pending:number;unknown:number;notApplicable:number};

// 探测是上游真实计费，但不对应任何下游请求：凡是「合计」都要拆开写清业务与探测两段，
// 只给一个总数会让读者以为全部是下游流量花的。
export function probeTokens(p?:ConsumptionProbeSpend|null):number{
 if(!p)return 0;
 return p.input+p.output+p.cacheRead+p.cacheCreation;
}

export function combinedTokens(business:number,probe?:ConsumptionProbeSpend|null):number{
 return business+probeTokens(probe);
}

// 探测条数文案。未对上账单的探测仍然消耗了 token，所以既要报条数，也要报「金额待对账」，
// 而不是把它们的费用算成 0。
export function probeCallText(p?:ConsumptionProbeSpend|null):string{
 if(!p||!p.calls)return '本期没有探测调用';
 if(!p.unpriced)return `${p.calls} 次探测 · 全部已对上账单`;
 return `${p.calls} 次探测 · 其中 ${p.unpriced} 次金额待对账`;
}

// The truncation itself is string work: no float rounding can move a digit.
function truncate(fraction:string,max:number):string{
 return (fraction+'000000').slice(0,max);
}

// The bound is the truncated amount with its last shown digit raised by one, so
// the displayed digits keep the requested precision (0000 -> 0001).
function upperBound(digits:string):string{
 const out=(digits||'0').split('');
 for(let i=out.length-1;i>=0;i--){
  if(out[i]!=='9'){out[i]=String(Number(out[i])+1);return out.join('');}
  out[i]='0';
 }
 return '1'+out.join('');
}

export function usd(value:string|null|undefined,max=6):string{
 if(value==null||value.trim()==='')return '—';
 const[whole,fraction='']=value.split('.');
 const digits=truncate(fraction,max);
 const trimmed=digits.replace(/0+$/,'');
 if(trimmed)return '$'+whole+'.'+(trimmed.length===1?trimmed+'0':trimmed);
 // A real but sub-resolution amount is shown as an upper bound, never as a
 // plain $0.00 — and the bound keeps the integer part: 12.00005 -> <$12.0001.
 // Only digits below the shown precision can make the tail non-zero here.
 if(/[1-9]/.test(fraction.slice(max)))return '<$'+whole+'.'+upperBound(digits);
 return '$'+whole+'.00';
}

// 成本分量动辄是 0.0000318 这一量级，usd() 的 6 位小数会把它们整列压成 $0.000000。
// 这里按有效数字输出并去掉尾随 0：既保住分量之间的差别，也不伪造上游没有的精度；
// null / 空串仍然是缺失（上游没给），绝不按 0 显示。
const trimMantissa=(text:string)=>{
 const[mantissa,exponent]=text.split('e');
 const trimmed=mantissa.includes('.')?mantissa.replace(/0+$/,'').replace(/\.$/,''):mantissa;
 return exponent?trimmed+'e'+exponent:trimmed;
};
// 再补齐到两位小数：整美元与其它金额列写法一致（$12.00），不会因为去掉尾随 0
// 变成 $12 而在同一张表里显得像另一种单位。极小值本身位数更多，不受影响。
const padCents=(text:string)=>{
 const[mantissa,exponent]=text.split('e');
 // 指数形式本身就是极小值，补齐小数位只会更长更难看。
 if(exponent)return text;
 const[whole,fraction='']=mantissa.split('.');
 return fraction.length>=2?mantissa:whole+'.'+(fraction+'00').slice(0,2);
};
export function usdPrecise(value:string|null|undefined):string{
 if(value==null||value.trim()==='')return '—';
 const amount=Number(value);
 if(!Number.isFinite(amount))return '—';
 if(amount===0)return '$0.00';
 // 8 位有效数字足够区分输入/输出/缓存各自的分量；只有 ≥1e8 才退化成指数形式，
 // 金额栏里出现科学计数法看起来像渲染错误。
 const text=Math.abs(amount)>=1e8?amount.toFixed(2):padCents(trimMantissa(amount.toPrecision(8)));
 return '$'+text;
}

// 倍率同样是十进制字符串；0.080 与 0.08 是同一个倍率，尾随 0 只是上游的写法。
export function rateText(value:string|null|undefined):string{
 if(value==null||value.trim()==='')return '—';
 return value.trim().replace(/(\.\d*?)0+$/,'$1').replace(/\.$/,'');
}
// 表格里统一写成 ×0.08；未知保持 —，不能伪装成 1 倍。
export function rateLabel(value:string|null|undefined):string{
 const text=rateText(value);
 return text==='—'?'—':'×'+text;
}

// Coverage is the share of provider billable rows that carry a known amount.
// An unknown or pending row never counts as zero, so an empty scope stays '—'.
export function coverage(t?:AmountTotals|null):string{
 if(!t)return '—';
 const total=t.matched+t.pending+t.unknown;
 if(!total)return t.notApplicable?'无需对账':'—';
 // 向下取整：999/1000 显示 100% 会与"pending/unknown 算未覆盖"自相矛盾，也会让
 // 最后一批待补账在页面上完全消失。
 return Math.floor(t.matched/total*100)+'%';
}

export function compactTokens(n:number|null|undefined):string{
 if(n==null)return '—';
 if(n>=1e9)return(n/1e9).toFixed(2)+'B';
 if(n>=1e6)return(n/1e6).toFixed(2)+'M';
 if(n>=1e3)return(n/1e3).toFixed(1)+'K';
 return String(n);
}

// Provider billing pauses stop a whole origin (403/WAF, defense pages, invalid
// payloads), not just one account. The page must name the reason instead of a
// bare count, otherwise a site-wide pause looks like an unexplained outage.
export function pauseReason(code?:string|null):string{
 switch((code||'').trim()){
  case 'upstream_forbidden':return '上游 403（风控/WAF）';
  case 'upstream_defense_or_invalid_response':return '上游风控或无效响应';
  case 'upstream_invalid_usage_payload':
  case 'upstream_invalid_usage_record':return '上游账单格式异常';
  case 'upstream_ignored_date_filter':return '上游忽略日期过滤';
  case 'upstream_invalid_cost':return '上游金额字段无效';
  case 'upstream_unauthorized':return '管理凭证失效（401）';
  case 'management_credential_required':return '缺少账号管理凭证';
  case 'invalid_site':return '站点地址无效';
  case 'upstream_unavailable':return '上游暂不可用';
  case 'upstream_rate_limited':return '上游限流';
  default:return '';
 }
}

// Distinct reasons across paused accounts, in first-seen order.
export function pauseSummary(codes:(string|null|undefined)[]):string{
 const seen=new Set<string>();
 for(const code of codes){const text=pauseReason(code);if(text)seen.add(text)}
 return [...seen].join('、');
}

export type FreshnessState='ok'|'paused'|'pending';

// A pause outranks "nothing pending": the page must not stay green while the
// collector is stopped, whether the gate is account- or origin-scoped.
export function freshnessState(f?:{pending:number;pausedAccounts:number}|null):FreshnessState{
 if(!f)return 'ok';
 if(f.pausedAccounts>0)return 'paused';
 if(f.pending>0)return 'pending';
 return 'ok';
}

export function freshnessText(state:FreshnessState):string{
 if(state==='paused')return '采集暂停';
 if(state==='pending')return '存在待补账';
 return '补账正常';
}

// The ledger is bucketed by the configured business day (the same boundary the
// server queries the upstream with), so "today" is derived from the business
// zone's wall clock rather than from the browser's date.
export function businessToday(now:Date=new Date()):string{return todayKey(now)}

export function shiftDay(day:string,offset:number):string{
 const d=new Date(day+'T00:00:00Z');
 d.setUTCDate(d.getUTCDate()+offset);
 return d.toISOString().slice(0,10);
}

// Day arithmetic stays on plain YYYY-MM-DD keys: the keys are already in the
// business zone, so shifting them must not consult the browser's zone again.
export function presetRange(preset:string,today:string):{start:string;end:string}|null{
 switch(preset){
  case 'today':return{start:today,end:today};
  case 'yesterday':return{start:shiftDay(today,-1),end:shiftDay(today,-1)};
  case '7d':return{start:shiftDay(today,-6),end:today};
  case '30d':return{start:shiftDay(today,-29),end:today};
  default:return null;
 }
}

// 上游会为「客户端提前断开」的调用留下一条 0 用量、0 费用的记录。那不是缺账单，也不是免费：
// 不加说明时一条 $0 看起来像补账失败，账面合计也会显得偏少。
export type ZeroUsageBilling={status?:string|null;input?:number|null;output?:number|null;cacheRead?:number|null;cacheCreation?:number|null;actualCostUsd?:string|null;listedCostUsd?:string|null};

export function billingZeroUsage(b?:ZeroUsageBilling|null):string{
 if(!b||b.status!=='matched')return '';
 const tokens=(b.input??0)+(b.output??0)+(b.cacheRead??0)+(b.cacheCreation??0);
 if(tokens>0)return '';
 const cost=b.actualCostUsd??b.listedCostUsd??null;
 if(cost!=null&&cost.trim()!==''&&Number(cost)>0)return '';
 return '上游把这次调用记为 0 用量、0 费用，通常是客户端提前断开；不是账单缺失';
}

// unmatchable 是同一个状态，但原因有两种：没有拿到上游响应，或响应缺关联头。
// 只按状态取名会把「超时没响应」显示成「缺少关联 ID」，把人引向错误方向。
export function billingUnmatchableText(reason?:string|null):string{
 return reason==='upstream_response_missing'?'未收到上游响应':'缺少关联 ID';
}

// 窗口天数：两个业务日键之间的闭区间天数，纯日期算术，不经过浏览器时区。
export function dayCount(start:string,end:string):number{
 const from=Date.parse(start+'T00:00:00Z');
 const to=Date.parse(end+'T00:00:00Z');
 if(!Number.isFinite(from)||!Number.isFinite(to))return 0;
 return Math.round((to-from)/86400000)+1;
}

// 与当前窗口等长、紧邻其前的上一周期。它只用来回答「变好还是变坏」，
// 不参与任何合计口径：两段窗口各算各的，绝不合并。
export function previousRange(start:string,end:string):{start:string;end:string}{
 const days=dayCount(start,end);
 return{start:shiftDay(start,-days),end:shiftDay(start,-1)};
}

export type Change={text:string;tone:'up'|'down'|'flat'};

// 增减文案：上一周期为 0 时只有「同为 0」说得清，其余情况不硬编 +100%；
// 变化不足 0.05% 视为持平，免得四舍五入出的「+0%」被读成没变。
export function changeText(current:number|null|undefined,previous:number|null|undefined):Change|null{
 if(current==null||previous==null)return null;
 if(previous===0)return current===0?{text:'与上期同为 0',tone:'flat'}:null;
 const ratio=(current-previous)/previous;
 if(Math.abs(ratio)<0.0005)return{text:'与上期持平',tone:'flat'};
 const percent=Math.abs(ratio)*100;
 return{text:`较上期 ${ratio>0?'+':'−'}${percent.toFixed(percent>=10?0:1)}%`,tone:ratio>0?'up':'down'};
}
