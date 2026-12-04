// Pure helpers for the consumption page. Provider USD amounts travel as decimal
// strings, so they are trimmed for display instead of being parsed as floats.
export type AmountTotals={matched:number;pending:number;unknown:number;notApplicable:number};

export function usd(value:string|null|undefined,max=6):string{
 if(value==null||value.trim()==='')return '—';
 const[whole,fraction='']=value.split('.');
 const trimmed=(fraction+'000000').slice(0,max).replace(/0+$/,'');
 if(trimmed)return '$'+whole+'.'+(trimmed.length===1?trimmed+'0':trimmed);
 // A real but sub-resolution amount is shown as a bound, never as a plain $0.00.
 if(/[1-9]/.test(fraction))return '<$0.'+'0'.repeat(Math.max(0,max-1))+'1';
 return '$'+whole+'.00';
}

// Coverage is the share of provider billable rows that carry a known amount.
// An unknown or pending row never counts as zero, so an empty scope stays '—'.
export function coverage(t?:AmountTotals|null):string{
 if(!t)return '—';
 const total=t.matched+t.pending+t.unknown;
 if(!total)return t.notApplicable?'无需对账':'—';
 return Math.round(t.matched/total*100)+'%';
}

export function compactTokens(n:number|null|undefined):string{
 if(n==null)return '—';
 if(n>=1e9)return(n/1e9).toFixed(2)+'B';
 if(n>=1e6)return(n/1e6).toFixed(2)+'M';
 if(n>=1e3)return(n/1e3).toFixed(1)+'K';
 return String(n);
}

export function utcToday(now:Date=new Date()):string{return now.toISOString().slice(0,10)}

export function shiftDay(day:string,offset:number):string{
 const d=new Date(day+'T00:00:00Z');
 d.setUTCDate(d.getUTCDate()+offset);
 return d.toISOString().slice(0,10);
}

// The ledger is bucketed by UTC day, matching the upstream usage query.
export function presetRange(preset:string,today:string):{start:string;end:string}|null{
 switch(preset){
  case 'today':return{start:today,end:today};
  case 'yesterday':return{start:shiftDay(today,-1),end:shiftDay(today,-1)};
  case '7d':return{start:shiftDay(today,-6),end:today};
  case '30d':return{start:shiftDay(today,-29),end:today};
  default:return null;
 }
}
