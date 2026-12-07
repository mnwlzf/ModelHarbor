import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {dateLabel,elapsed,protocolName,protocolPath,requestQuery,speedOf,statusInfo,statusMeta,syncJobError,syncJobStatus,timeRange,tokenText,usageOf} from '../src/log-view.ts';

const page=()=>readFileSync(new URL('../src/pages/Logs.tsx',import.meta.url),'utf8');

const billing=(status,extra={})=>({status,source:'sub2api_usage_log',requestId:'',matchedAt:'',input:null,output:null,cacheRead:null,cacheCreation:null,actualCostUsd:null,listedCostUsd:null,quotaUnits:null,costSource:'',reconcileError:'',nextAttemptAt:'',...extra});
const usage=(v={})=>({input:null,output:null,cacheRead:null,cacheWrite:null,source:'upstream_reported',...v});
const request=(over={})=>({
  id:'req-1',keyId:1,keyName:'key',routeId:1,model:'model',protocol:'chat',stream:false,status:'succeeded',httpStatus:200,errorCode:'',
  startedAt:'2026-12-06T10:00:00Z',finishedAt:'2026-12-06T10:00:02Z',durationMs:2000,attemptCount:1,
  usage:usage(),upstreamBilling:billing('pending'),costMicro:0,costSource:'configured_token_prices',reservedMicro:0,decision:{candidates:[]},
  ...over,
});
const attempt=(over={})=>({siteName:'site',accountName:'account',tokenName:'token',upstreamModel:'model',upstreamProtocol:'chat',durationMs:2000,ttftMs:null,usage:usage(),upstreamBilling:billing('pending'),...over});

// Every status the backend can filter on must have a Chinese label and an
// explanation; a raw identifier in the cell or tooltip is what this guards.
test('request statuses carry a Chinese label, colour, dot and explanation',()=>{
  for(const status of ['running','succeeded','upstream_error','outcome_unknown','stream_interrupted','cancelled','no_candidate','rejected','interrupted']){
    const info=statusInfo(status);
    assert.ok(statusMeta[status],`${status} is documented`);
    assert.match(info.label,/^[\u4e00-\u9fa5]+$/);
    assert.ok(info.hint.length>6,`${status} explains itself`);
    assert.ok(info.timeline);
    assert.match(info.dot,/^#[0-9a-f]{6}$/);
  }
  assert.equal(statusInfo('brand_new_code').label,'brand_new_code');
  assert.equal(statusInfo('').label,'—');
});

test('durations stay readable across ms, seconds and minutes',()=>{
  assert.equal(elapsed(-5),'0 ms');
  assert.equal(elapsed(999),'999 ms');
  assert.equal(elapsed(1500),'1.50 s');
  assert.equal(elapsed(12345),'12.3 s');
  assert.equal(elapsed(125000),'2m 5s');
});

test('speed is output over total duration, including the first-token wait',()=>{
  // 1000 output tokens over 2 s: first-token time must not be deducted.
  assert.equal(speedOf(request({stream:true,lastAttempt:attempt({ttftMs:200,usage:usage({output:1000})})})).text,'500.0');
  assert.equal(speedOf(request({lastAttempt:attempt({ttftMs:1700,usage:usage({output:1000})})})).text,'500.0');
  // A matched upstream bill is the authoritative output count.
  const ledger=speedOf(request({lastAttempt:attempt({usage:usage({output:10}),upstreamBilling:billing('matched',{output:1000})})}));
  assert.equal(ledger.text,'500.0');
  // Partial output on an interrupted stream still has a rate.
  assert.equal(speedOf(request({status:'stream_interrupted',lastAttempt:attempt({durationMs:6120,usage:usage({output:120})})})).text,'19.6');
});

test('speed stays unknown without reported output or duration',()=>{
  assert.equal(speedOf(request({lastAttempt:attempt({usage:usage({output:0})})})).text,'—');
  assert.equal(speedOf(request({lastAttempt:attempt({usage:usage()})})).text,'—');
  assert.equal(speedOf(request({lastAttempt:attempt({durationMs:0,usage:usage({output:1000})})})).text,'—');
  assert.equal(speedOf(request({})).text,'—');
});

test('usage prefers the matched upstream bill and never turns unknown into zero',()=>{
  const ledger=usageOf(request({lastAttempt:attempt({usage:usage({input:10,output:20}),upstreamBilling:billing('matched',{input:100,output:200,cacheRead:50,cacheCreation:5})})}));
  assert.equal(ledger.source,'ledger');
  assert.deepEqual([ledger.usage.input,ledger.usage.output,ledger.usage.cacheRead,ledger.usage.cacheWrite],[100,200,50,5]);
  // 50 / (100 + 50 + 5), the Sub2API cache hit rate; it can never exceed 100%.
  assert.equal(ledger.cacheShare,'32.3%');
  const response=usageOf(request({lastAttempt:attempt({usage:usage({input:116700,output:9133,cacheRead:107000})})}));
  assert.equal(response.source,'response');
  assert.equal(response.usage.cacheWrite,null);
  assert.equal(response.cacheShare,'47.8%');
  assert.equal(usageOf(request({lastAttempt:attempt({usage:usage({input:100,output:20,cacheRead:0})})})).cacheShare,'');
  assert.equal(usageOf(request({lastAttempt:attempt({usage:usage()})})).source,'none');
  assert.equal(usageOf(request({})).source,'none');
});

test('token counts stay exact below ten thousand and compact above',()=>{
  assert.equal(tokenText(null),'—');
  assert.equal(tokenText(0),'0');
  assert.equal(tokenText(9133),'9,133');
  assert.equal(tokenText(116700),'116.7K');
  assert.equal(tokenText(2540000),'2.54M');
  assert.equal(tokenText(3100000000),'3.10B');
});

test('the date line drops the year for the current year only',()=>{
  const now=new Date(2026,11,6);
  assert.equal(dateLabel(new Date(2026,11,6,23,25,17),now),'12-06');
  assert.equal(dateLabel(new Date(2025,0,9,8,0,0),now),'2025-01-09');
});

test('internal identifiers never reach the page as raw English',()=>{
  assert.equal(protocolName('messages'),'Messages');
  assert.equal(protocolName('gemini'),'Gemini');
  assert.equal(protocolPath('chat'),'/v1/chat/completions');
  assert.equal(protocolPath('gemini'),'/v1beta/models');
  assert.equal(syncJobStatus('partial').label,'部分完成');
  assert.equal(syncJobError('cursor_cycle'),'分页游标重复，已停止以避免死循环');
  assert.equal(syncJobError(''),'');
  const source=page();
  assert.doesNotMatch(source,/a\.protocol\+' → '/,'protocol chain must use display names');
  assert.doesNotMatch(source,/children:a\.costSource\}/,'attempt cost source is not shown');
});

test('locally estimated cost is not displayed anywhere on the page',()=>{
  const source=page();
  assert.doesNotMatch(source,/costMicro|reservedMicro|money\(/,'no local estimate amounts');
  assert.doesNotMatch(source,/本地费用|本地估算/,'no local-estimate wording on amounts');
  assert.match(source,/<BillAmount billing=\{v\.upstreamBilling\}\/>/,'the cost column shows the upstream bill');
});

test('time presets are recomputed from now and custom bounds stay local',()=>{
  const now=new Date(2026,11,6,23,30,0);
  assert.deepEqual(timeRange('',now),{});
  assert.equal(timeRange('1h',now).from?.getTime(),now.getTime()-3600000);
  assert.equal(timeRange('6h',now).from?.getTime(),now.getTime()-6*3600000);
  assert.equal(timeRange('7d',now).from?.getTime(),now.getTime()-7*86400000);
  assert.equal(timeRange('today',now).from?.getHours(),0,'today starts at local midnight');
  assert.equal(timeRange('today',now).to,undefined);
  const custom=timeRange('custom',now,'2026-12-06T10:00','2026-12-06T12:00');
  assert.equal(custom.from?.getHours(),10);
  assert.equal(custom.to?.getHours(),12);
  const empty=timeRange('custom',now,'','');
  assert.equal(empty.from,undefined);
  assert.equal(empty.to,undefined,'empty custom bounds mean unbounded');
  const broken=timeRange('custom',now,'not-a-date');
  assert.equal(broken.from,undefined,'a mistyped bound is ignored, not NaN');
});

test('the request query carries only the filters that are set',()=>{
  assert.equal(requestQuery({},2,50),'page=2&pageSize=50');
  const q=new URLSearchParams(requestQuery({keyId:3,status:'succeeded',model:'gpt-5',siteId:1,accountId:2,tokenId:4,protocol:'chat',stream:'false',billing:'pending',errorCode:'upstream_http_error',q:'up-22',switched:true,from:new Date('2026-12-06T10:00:00Z'),to:new Date('2026-12-06T12:00:00Z')},1,20));
  assert.equal(q.get('page'),'1');
  assert.equal(q.get('pageSize'),'20');
  assert.equal(q.get('keyId'),'3');
  assert.equal(q.get('status'),'succeeded');
  assert.equal(q.get('model'),'gpt-5');
  assert.equal(q.get('siteId'),'1');
  assert.equal(q.get('accountId'),'2');
  assert.equal(q.get('tokenId'),'4');
  assert.equal(q.get('protocol'),'chat');
  assert.equal(q.get('stream'),'false');
  assert.equal(q.get('billing'),'pending');
  assert.equal(q.get('errorCode'),'upstream_http_error');
  assert.equal(q.get('q'),'up-22');
  assert.equal(q.get('switched'),'true');
  assert.equal(q.get('from'),'2026-12-06T10:00:00.000Z');
  assert.equal(q.get('to'),'2026-12-06T12:00:00.000Z');
  // A false switch and an explicit non-stream are different: one is unset, one is a value.
  assert.equal(new URLSearchParams(requestQuery({switched:false,stream:'false'},1,20)).has('switched'),false);
});

test('the log page keeps filters, row drill-down, the trace column and a responsive drawer',()=>{
  const source=page();
  assert.match(source,/清除筛选/);
  assert.match(source,/没有符合筛选条件的请求/);
  assert.match(source,/查看链路/,'the trace column must stay');
  assert.match(source,/onRow=\{v=>\(\{onClick:\(\)=>setSelected\(v\.id\)\}\)\}/,'rows open the trace drawer');
  assert.match(source,/size="min\(1200px, 100vw\)"/,'drawer must not overflow narrow screens');
  assert.doesNotMatch(source,/width=\{1200\}/);
  assert.match(source,/log-rows-clickable/,'clickable affordance is scoped to this table');
});

test('every filter dimension is addressable in the URL and cascades upstream',()=>{
  const source=page();
  for(const key of ['time','from','to','keyId','status','model','siteId','accountId','tokenId','protocol','stream','billing','errorCode','q','switched'])
    assert.ok(source.includes(`'${key}'`),`${key} is a URL parameter`);
  // Clearing a site must not leave an account or key filter pointing at a deleted parent.
  assert.match(source,/setFilter\(\{siteId:v\?String\(v\):undefined,accountId:undefined,tokenId:undefined\}\)/);
  assert.match(source,/setFilter\(\{accountId:v\?String\(v\):undefined,tokenId:undefined\}\)/);
  assert.match(source,/queryKey:\['requests',query\]/,'the query key is the whole filter set');
});
