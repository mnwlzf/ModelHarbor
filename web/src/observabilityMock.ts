// 观测页面的离线夹具：后端读接口（docs/probe-observability.md §4）合并之前，
// 用 ?mock=1 让页面按同一份契约形状跑通。只在 api.ts 的 observability() 里被
// 调用，生产路径不会读到这里的任何数据。
import type {ObservabilityBudget,ObservabilityChannel,ObservabilityChannelTimeline,ObservabilityEvent,ObservabilitySummary,ObservabilityTrace} from './api.ts';

const now=Date.now();
const at=(minutesAgo:number)=>new Date(now-minutesAgo*60000).toISOString();
const ahead=(minutes:number)=>new Date(now+minutes*60000).toISOString();

const candidates=[
  {channelId:16,tokenId:8,eligible:true,reason:'unknown_allowed',state:'unknown'},
  {channelId:17,tokenId:10,eligible:false,reason:'cooldown_active',state:'failed',cooldownUntil:ahead(11)},
  {channelId:18,tokenId:13,eligible:false,reason:'key_not_allowed',state:'healthy'},
];

// id 倒序（新的在前），nextCursor 取本页最后一条的 id。
const events:ObservabilityEvent[]=[
  {id:1012,at:at(2),kind:'probe.result',tokenId:8,protocol:'chat',model:'deepseek-v4-pro',outcome:'healthy',trigger:'cold_warm',httpStatus:200,durationMs:812,tokensIn:72,tokensOut:3,fields:{challenge:'12 - 7',answer:'5'}},
  {id:1011,at:at(5),kind:'gate.decision',tokenId:8,protocol:'chat',model:'deepseek-v4-pro',requestId:'req_demo_chosen',outcome:'chosen',reason:'unknown_allowed',fields:{routeId:3,routeVersion:512,strategy:'balanced',chosen:{channelId:16,tokenId:8},candidates}},
  {id:1010,at:at(9),kind:'degrade.retry',tokenId:13,protocol:'chat',model:'gemini-4-neon',requestId:'req_demo_degraded',outcome:'success',reason:'upstream_request_rejected',fields:{attempt:1,capability:'web_search',dropped:['web_search_options']}},
  {id:1009,at:at(9),kind:'capability.block',tokenId:13,protocol:'chat',model:'gemini-4-neon',requestId:'req_demo_degraded',outcome:'blocked',reason:'upstream_request_rejected',fields:{capability:'web_search',softTtlMinutes:60}},
  {id:1008,at:at(12),kind:'budget.reject',tokenId:10,protocol:'chat',model:'deepseek-v4-pro',outcome:'rejected',reason:'daily',trigger:'recovery',fields:{used:48,limit:48}},
  {id:1007,at:at(13),kind:'budget.pause',tokenId:0,protocol:'',model:'',outcome:'paused',reason:'daily_exhausted',fields:{}},
  {id:1006,at:at(18),kind:'channel.state',tokenId:10,protocol:'chat',model:'deepseek-v4-pro',outcome:'failed',reason:'auth_rejected',fields:{from:'healthy',to:'failed',cooldownUntil:ahead(11)}},
  {id:1005,at:at(21),kind:'probe.result',tokenId:10,protocol:'chat',model:'deepseek-v4-pro',outcome:'error',reason:'upstream_auth_rejected',trigger:'recovery',httpStatus:401,durationMs:320,tokensIn:0,tokensOut:0,fields:{}},
  {id:1004,at:at(34),kind:'gate.decision',tokenId:10,protocol:'chat',model:'deepseek-v4-pro',requestId:'req_demo_fallback',outcome:'degraded_fallback',reason:'all_cooling_fallback',fields:{routeId:3,routeVersion:512,strategy:'balanced',chosen:{channelId:17,tokenId:10},candidates}},
  {id:1003,at:at(41),kind:'probe.result',tokenId:8,protocol:'messages',model:'claude-sonnet-4-5',outcome:'degraded',trigger:'first_use',httpStatus:200,durationMs:6420,tokensIn:68,tokensOut:4,fields:{ttfbMs:6100}},
  {id:1002,at:at(55),kind:'channel.state',tokenId:8,protocol:'chat',model:'deepseek-v4-pro',outcome:'healthy',reason:'recovered_probe',fields:{from:'failed',to:'healthy'}},
  {id:1001,at:at(56),kind:'probe.result',tokenId:8,protocol:'chat',model:'deepseek-v4-pro',outcome:'healthy',trigger:'recovery',httpStatus:200,durationMs:790,tokensIn:70,tokensOut:2,fields:{}},
  {id:1000,at:at(80),kind:'gate.decision',tokenId:0,protocol:'responses',model:'gpt-6.1-sol',requestId:'req_demo_none',outcome:'no_candidate',reason:'no_model',fields:{routeId:5,routeVersion:7,strategy:'balanced',candidates:[{channelId:21,tokenId:13,eligible:false,reason:'no_model',state:'unknown'}]}},
];

const channels:ObservabilityChannel[]=[
  {tokenId:8,tokenName:'服务器密钥',protocol:'chat',state:'healthy',cooldownUntil:'',reason:'',lastProbeAt:at(2),lastSuccessAt:at(1),lastFailureAt:at(55),probes:{total:3,failed:0},requests:{total:210,failed:4,successRate:0.981},budget:{used:3,limit:48}},
  {tokenId:10,tokenName:'ds',protocol:'chat',state:'failed',cooldownUntil:ahead(11),reason:'auth_rejected',lastProbeAt:at(21),lastSuccessAt:at(40),lastFailureAt:at(18),probes:{total:5,failed:4},requests:{total:96,failed:31,successRate:0.677},budget:{used:48,limit:48}},
  {tokenId:8,tokenName:'服务器密钥',protocol:'messages',state:'degraded',cooldownUntil:'',reason:'timeout',lastProbeAt:at(41),lastSuccessAt:at(12),lastFailureAt:'',probes:{total:1,failed:0},requests:{total:54,failed:2,successRate:0.963},budget:{used:3,limit:48}},
  {tokenId:13,tokenName:'Gemini Antigravity反重力',protocol:'chat',state:'unknown',cooldownUntil:'',reason:'',lastProbeAt:'',lastSuccessAt:'',lastFailureAt:'',probes:{total:0,failed:0},requests:{total:0,failed:0,successRate:0},budget:{used:0,limit:48}},
];

const timelines:Record<string,ObservabilityChannelTimeline>={
  '8:chat':{transitions:[{at:at(55),from:'failed',to:'healthy',reason:'recovered_probe'},{at:at(120),from:'healthy',to:'failed',reason:'rate_limited',cooldownUntil:at(119)}],probes:events.filter(e=>e.kind==='probe.result'&&e.tokenId===8&&e.protocol==='chat'),degradations:[]},
  '10:chat':{transitions:[{at:at(18),from:'healthy',to:'failed',reason:'auth_rejected',cooldownUntil:ahead(11)}],probes:events.filter(e=>e.kind==='probe.result'&&e.tokenId===10),degradations:[]},
  '8:messages':{transitions:[{at:at(41),from:'unknown',to:'degraded',reason:'timeout'}],probes:events.filter(e=>e.kind==='probe.result'&&e.tokenId===8&&e.protocol==='messages'),degradations:[]},
  '13:chat':{transitions:[],probes:[],degradations:events.filter(e=>e.kind==='degrade.retry'&&e.tokenId===13)},
};

const summary=(window:string,scale:number):ObservabilitySummary=>({
  window,
  probes:{total:Math.round(12*scale),healthy:Math.round(10*scale),failed:Math.round(2*scale),byTrigger:{cold_warm:Math.round(3*scale),recovery:Math.round(9*scale)},tokens:Math.round(1240*scale),avgDurationMs:830,droppedEvents:0},
  gate:{requests:Math.round(4210*scale),noCandidate:0,degradedFallback:Math.round(3*scale),rejectedReasons:{cooldown_active:Math.round(12*scale),key_not_allowed:Math.round(4*scale)}},
  channels:{total:4,healthy:1,degraded:1,failed:1,unknown:1},
  budget:{used:51,limit:144,rejected:1,paused:true},
  degrade:{retries:Math.round(7*scale),success:Math.round(6*scale),blockedCapabilities:1},
});

const traces:Record<string,ObservabilityTrace>={
  req_demo_chosen:{requestId:'req_demo_chosen',routeId:3,model:'deepseek-v4-pro',protocol:'chat',outcome:'chosen',candidates,attempts:[{sequence:1,channelId:16,tokenId:8,status:'succeeded',httpStatus:200,durationMs:900,upstreamId:'up-9001'}],degradations:[]},
  req_demo_fallback:{requestId:'req_demo_fallback',routeId:3,model:'deepseek-v4-pro',protocol:'chat',outcome:'degraded_fallback',candidates,attempts:[{sequence:1,channelId:17,tokenId:10,status:'upstream_error',httpStatus:401,durationMs:320,upstreamId:'up-9002'}],degradations:[]},
  req_demo_degraded:{requestId:'req_demo_degraded',routeId:4,model:'gemini-4-neon',protocol:'chat',outcome:'chosen',candidates:[{channelId:21,tokenId:13,eligible:true,reason:'eligible',state:'healthy'}],attempts:[{sequence:1,channelId:21,tokenId:13,status:'succeeded',httpStatus:200,durationMs:1840,upstreamId:'up-9003'}],degradations:[{attempt:1,capability:'web_search',dropped:['web_search_options'],outcome:'success'}]},
  req_demo_none:{requestId:'req_demo_none',routeId:5,model:'gpt-6.1-sol',protocol:'responses',outcome:'no_candidate',candidates:[{channelId:21,tokenId:13,eligible:false,reason:'no_model',state:'unknown'}],attempts:[],degradations:[]},
};

// 预算在 mock 里可重置，方便验证「暂停 → 重置」这条路径。
let budget:ObservabilityBudget={
  day:new Date(now).toISOString().slice(0,10),
  items:[
    {tokenId:8,used:3,limit:48,byTrigger:{cold_warm:2,recovery:1},tokens:310,rejected:0},
    {tokenId:10,used:48,limit:48,byTrigger:{cold_warm:1,recovery:47},tokens:930,rejected:1},
    {tokenId:13,used:0,limit:48,byTrigger:{},tokens:0,rejected:0},
  ],
  paused:true,
  pausedAt:at(13),
  resetAt:new Date(now+86400000).toISOString().replace(/\.\d+Z$/,'Z'),
};

export const observabilityFixtures={events,channels,timelines,traces,summary,budget:()=>budget};

export function observabilityMock(path:string):unknown {
  const url=new URL(path,'http://observability.mock');
  const p=url.pathname.replace(/^\/observability/,'');
  if(p==='/summary')return summary(url.searchParams.get('window')||'24h',url.searchParams.get('window')==='1h'?0.2:url.searchParams.get('window')==='7d'?4:1);
  if(p==='/events'){
    const kind=url.searchParams.get('kind')||'';const tokenId=Number(url.searchParams.get('tokenId')||0);const requestId=url.searchParams.get('requestId')||'';const outcome=url.searchParams.get('outcome')||'';
    const from=url.searchParams.get('from')||'';const to=url.searchParams.get('to')||'';const limit=Math.min(100,Math.max(1,Number(url.searchParams.get('limit')||20)));
    const cursor=Number(url.searchParams.get('cursor')||0);
    const filtered=events.filter(e=>(!kind||e.kind===kind)&&(!tokenId||e.tokenId===tokenId)&&(!requestId||e.requestId===requestId)&&(!outcome||e.outcome===outcome)&&(!from||e.at>=new Date(from).toISOString())&&(!to||e.at<new Date(to).toISOString())).filter(e=>!cursor||e.id<cursor);
    const page=filtered.slice(0,limit);
    return {items:page,nextCursor:filtered.length>limit?String(page[page.length-1].id):''};
  }
  if(p==='/channels')return {items:channels};
  const timeline=p.match(/^\/channels\/(\d+)\/([^/]+)\/timeline$/);
  if(timeline)return timelines[`${timeline[1]}:${timeline[2]}`]||{transitions:[],probes:[],degradations:[]};
  if(p==='/budget')return budget;
  if(p==='/budget/reset'){budget={...budget,paused:false,pausedAt:'',items:budget.items.map(item=>({...item,used:0,byTrigger:{},tokens:0,rejected:0}))};return budget;}
  const trace=p.match(/^\/requests\/([^/]+)\/trace$/);
  if(trace){
    const found=traces[decodeURIComponent(trace[1])];
    if(!found)throw new Error('请求不存在或观测记录已按保留期清理');
    return found;
  }
  throw new Error('观测接口不存在：'+p);
}
