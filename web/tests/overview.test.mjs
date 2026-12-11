import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {buildIssues,dayBars,keySummary,poolSummary,probeSummary,routeSummary,sourceSummary,trafficSummary} from '../src/overview.ts';
import {pageSource} from './page-paths.mjs';

const page=pageSource;
const reasonText=code=>code||'—';
const NOW=Date.parse('2026-12-09T12:00:00Z');
const DAY=86400000;
const at=offset=>new Date(NOW+offset*DAY).toISOString();

const key=(over={})=>({id:1,name:'key',enabled:true,revoked:false,expiresAt:'',budgetMicro:null,usedMicro:0,hasSecret:true,...over});
const site=(over={})=>({id:1,name:'site',enabled:true,accountCount:1,keyCount:1,balance:null,todayCost:null,todayCostPartial:false,...over});
const request=(status,errorCode='',id='req')=>({id,status,errorCode});
const poolSource=(over={})=>({tokenId:1,siteId:1,accountId:1,tokenName:'token',siteName:'site',accountName:'account',active:true,hasKey:true,enabled:true,autoProbe:true,billingReady:true,runtimeReason:'',modelCount:1,lastRefresh:'',lastError:'',...over});
const poolModel=(name,state)=>({name,routeId:1,routeVersion:1,strategy:'priority',routeEnabled:true,state,readySources:1,holderSources:1,sources:[]});
const tree=()=>({sites:[
  {id:1,name:'A',enabled:true,platform:'sub2api',accounts:[
    {id:11,name:'a1',enabled:true,tokens:[{id:111,name:'k1',enabled:true,hasKey:true},{id:112,name:'k2',enabled:false,hasKey:true}]},
    {id:12,name:'a2',enabled:false,tokens:[{id:121,name:'k3',enabled:true,hasKey:false}]},
    {id:13,name:'a3',enabled:true,tokens:[]},
  ]},
  {id:2,name:'B',enabled:false,platform:'new-api',accounts:[]},
]});
const route=(over={})=>({id:1,name:'model',version:1,strategy:'priority',enabled:true,channels:[{disabled:false}],...over});

test('the source tree counts disabled accounts, disabled keys and keys without a secret',()=>{
  const summary=sourceSummary(tree());
  assert.deepEqual(summary,{sites:2,accounts:3,tokens:3,disabledSites:1,disabledAccounts:1,disabledTokens:1,withoutKey:1,sitesWithoutAccount:1,accountsWithoutToken:1});
  // 未加载与空树都必须读成 0：接口还没返回时不能凭空算出"没有账号"。
  assert.equal(sourceSummary(undefined).accounts,0);
  assert.equal(sourceSummary({sites:[]}).tokens,0);
});

test('downstream key states separate expiry, revocation and budget without inventing faults',()=>{
  const keys=[
    key({id:1}),
    key({id:2,expiresAt:at(-1)}),
    key({id:3,expiresAt:at(3)}),
    key({id:4,expiresAt:at(8)}),
    key({id:5,expiresAt:'not-a-date'}),
    key({id:6,revoked:true,enabled:false}),
    key({id:7,budgetMicro:0,usedMicro:0}),
    key({id:8,budgetMicro:1000,usedMicro:1000}),
    key({id:9,budgetMicro:1000,usedMicro:999}),
    key({id:10,hasSecret:false}),
  ];
  const summary=keySummary(keys,NOW);
  assert.equal(summary.total,10);
  assert.equal(summary.expired,1,'only a real past deadline expires');
  assert.equal(summary.expiringSoon,1,'a deadline beyond 7 days is not "soon"');
  assert.equal(summary.revoked,1);
  assert.equal(summary.disabled,0,'a revoked key is not counted twice as disabled');
  assert.equal(summary.zeroBudget,1);
  assert.equal(summary.budgetExhausted,1,'budget 0 is a policy, not an exhausted budget');
  assert.equal(summary.noSecret,1);
  assert.equal(summary.active,7,'active excludes expired, revoked and budget-exhausted keys');
  assert.deepEqual(keySummary([],NOW),{total:0,active:0,disabled:0,revoked:0,expired:0,expiringSoon:0,budgetExhausted:0,zeroBudget:0,noSecret:0});
});

test('an enabled route without a usable channel is reported, a disabled one is not',()=>{
  const summary=routeSummary([
    route({id:1}),
    route({id:2,channels:[{disabled:true},{disabled:true}]}),
    route({id:3,channels:[]}),
    route({id:4,enabled:false,channels:[]}),
    route({id:5,managed:true}),
  ]);
  assert.deepEqual(summary,{total:5,enabled:4,disabled:1,managed:1,withoutChannel:2});
});

test('pool health uses the shared three tones and only counts blocked runtime reasons',()=>{
  const pool={
    total:5,managedModels:3,page:1,pageSize:50,
    models:[poolModel('a','ready'),poolModel('b','pending'),poolModel('c','blocked'),poolModel('d','failed')],
    sources:[
      poolSource({tokenId:1}),
      poolSource({tokenId:2,hasKey:false}),
      poolSource({tokenId:3,autoProbe:false}),
      poolSource({tokenId:4,lastError:'catalog_unavailable'}),
      poolSource({tokenId:5,runtimeReason:'upstream_key_expired'}),
      poolSource({tokenId:6,runtimeReason:'upstream_status_unverified'}),
      poolSource({tokenId:7,active:false,runtimeReason:'upstream_cooldown'}),
    ],
  };
  const summary=poolSummary(pool);
  assert.equal(summary.ready,1);
  assert.equal(summary.unverified,1);
  assert.equal(summary.blocked,2,'failed and blocked both read as blocked');
  assert.equal(summary.partial,true,'4 models on a page of 5 total must be flagged as partial');
  assert.equal(summary.withoutKey,1);
  assert.equal(summary.autoMaintainOff,1);
  assert.equal(summary.discoveryErrors,1);
  assert.deepEqual(summary.blockedSources,[{reason:'upstream_key_expired',count:1}],'unverified reasons and inactive keys are not blockers');
  assert.equal(poolSummary(undefined).total,0);
});

test('the success rate only counts requests whose outcome is known',()=>{
  const page={total:120,page:1,pageSize:50,items:[
    request('succeeded'),request('succeeded'),request('succeeded'),
    request('upstream_error','upstream_http_error'),request('upstream_error','upstream_http_error'),
    request('rejected','no_eligible_upstream'),
    request('outcome_unknown','upstream_transport_unknown'),
    request('running'),request('cancelled'),
  ]};
  const summary=trafficSummary(page);
  assert.equal(summary.succeeded,3);
  assert.equal(summary.failed,3);
  assert.equal(summary.unknown,1);
  assert.equal(summary.running,1);
  assert.equal(summary.cancelled,1);
  assert.equal(summary.successRate,0.5,'unknown, running and cancelled requests stay out of the denominator');
  assert.equal(summary.partial,true);
  assert.deepEqual(summary.failures,[{code:'upstream_http_error',count:2},{code:'no_eligible_upstream',count:1}]);
  assert.equal(trafficSummary({total:0,page:1,pageSize:50,items:[]}).successRate,null);
});

test('probe queue totals keep the distinct blocking reasons',()=>{
  const summary=probeSummary([
    {queueLen:3,overdueCount:1,blockedBy:'rate_limited',blockedByText:'上游限流'},
    {queueLen:2,overdueCount:0,blockedBy:'rate_limited',blockedByText:'上游限流'},
    {queueLen:1,overdueCount:2,blockedBy:'',blockedByText:''},
  ]);
  assert.deepEqual(summary,{keys:3,blocked:2,overdue:3,queue:6,reasons:['上游限流']});
});

test('a day without an upstream amount stays empty instead of being drawn as zero',()=>{
  const bars=dayBars([
    {day:'2026-12-07',actualUsd:'1.50',requests:3,pending:0,state:'settled'},
    {day:'2026-12-08',actualUsd:null,requests:1,pending:1,state:'partial'},
    {day:'2026-12-09',actualUsd:'',requests:0,pending:0,state:'empty'},
    {day:'2026-12-06',actualUsd:'-2',requests:0,pending:0,state:'empty'},
    {day:'2026-12-05',actualUsd:'3.00',requests:5,pending:0,state:'settled'},
  ]);
  assert.deepEqual(bars.map(bar=>bar.value),[1.5,null,null,null,3]);
  assert.deepEqual(bars.map(bar=>bar.ratio),[0.5,0,0,0,1]);
  assert.equal(bars[1].text,'—');
  assert.equal(bars[0].label,'12-07');
  assert.deepEqual(dayBars([]),[]);
  // 探测同样被上游计费：有合计金额时，概览柱子与金额页必须画同一个高度。
  const billed=dayBars([{day:'2026-12-08',actualUsd:'1.00',combinedActualUsd:'1.25',requests:1,pending:0,state:'settled'}]);
  assert.equal(billed[0].value,1.25);
  assert.match(billed[0].text,/1\.25/);
});

test('nothing loaded produces no issues, and nothing configured produces none either',()=>{
  assert.deepEqual(buildIssues({now:NOW,reasonText}),[]);
  assert.deepEqual(buildIssues({now:NOW,reasonText,database:'ready',sites:[],sources:{sites:[]},routes:[],keys:[],pool:{total:0,managedModels:0,models:[],sources:[]},probe:[],traffic:{total:0,items:[]},consumption:{freshness:{pausedAccounts:0,pending:0}}}),[]);
});

test('issues are ordered by severity and each one names its cause',()=>{
  const issues=buildIssues({
    now:NOW,reasonText,
    database:'ready',
    sites:[site({id:1,name:'live'}),site({id:2,name:'off',enabled:false})],
    sources:tree(),
    routes:[route({id:1,name:'empty',channels:[]}),route({id:2,name:'off',enabled:false})],
    keys:[key({id:1,name:'revoked',revoked:true}),key({id:2,name:'soon',expiresAt:at(2)})],
    pool:{total:2,managedModels:1,models:[poolModel('a','ready'),poolModel('b','failed')],sources:[poolSource({tokenId:5,runtimeReason:'upstream_key_expired'})]},
    probe:[{queueLen:1,overdueCount:4,blockedBy:'rate_limited',blockedByText:'上游限流'}],
    billing:[{siteId:1,siteName:'live',accountId:11,accountName:'a1',paused:true,lastError:'upstream_forbidden'}],
    traffic:{total:5,items:[request('succeeded'),request('succeeded'),request('succeeded'),request('succeeded'),request('upstream_error','upstream_http_error')]},
    consumption:{freshness:{pausedAccounts:1,pending:7}},
  });
  const tones=issues.map(issue=>issue.tone);
  assert.deepEqual(tones,[...tones].sort((a,b)=>({bad:0,warn:1,info:2})[a]-({bad:0,warn:1,info:2})[b]),'bad first, then warn, then info');
  assert.equal(tones[0],'bad');
  assert.equal(tones[tones.length-1],'info');
  const byKey=new Map(issues.map(issue=>[issue.key,issue]));
  assert.equal(byKey.get('token-no-key').tone,'bad');
  assert.equal(byKey.get('pool-blocked-source').tone,'bad');
  assert.match(byKey.get('pool-blocked-source').detail,/upstream_key_expired/);
  assert.equal(byKey.get('route-empty').tone,'bad');
  assert.equal(byKey.get('key-revoked').tone,'bad');
  assert.equal(byKey.get('billing-paused').tone,'bad');
  assert.match(byKey.get('billing-paused').detail,/上游 403/);
  assert.equal(byKey.get('site-disabled').tone,'warn');
  assert.equal(byKey.get('key-expiring').tone,'warn');
  assert.equal(byKey.get('probe-overdue').tone,'warn');
  assert.equal(byKey.get('traffic-failed').tone,'warn');
  assert.equal(byKey.get('billing-pending').tone,'info');
  for(const issue of issues){
    assert.ok(issue.title.length>0);
    assert.ok(!/undefined|NaN|\[object/.test(issue.title+issue.detail),`${issue.key} must not leak placeholder text`);
  }
});

test('a half-failed success rate escalates the traffic issue to bad',()=>{
  const issues=buildIssues({now:NOW,reasonText,traffic:{total:4,items:[request('succeeded'),request('upstream_error','a'),request('upstream_error','b'),request('upstream_error','c')]}});
  const failed=issues.find(issue=>issue.key==='traffic-failed');
  assert.equal(failed.tone,'bad');
  assert.match(failed.title,/近 24 小时 4 次调用中有 3 次失败/);
});

test('discovery errors and blocked sources are explained in words, never as raw codes',()=>{
  const issues=buildIssues({
    now:NOW,
    reasonText:code=>({upstream_http_error:'上游 HTTP 错误',upstream_key_expired:'上游 Key 已到期'})[code]||code,
    pool:{total:0,managedModels:0,models:[],sources:[poolSource({tokenId:1,lastError:'upstream_http_error'}),poolSource({tokenId:2,runtimeReason:'upstream_key_expired'})]},
  });
  const byKey=new Map(issues.map(issue=>[issue.key,issue]));
  assert.match(byKey.get('pool-discovery').detail,/上游 HTTP 错误/);
  assert.match(byKey.get('pool-blocked-source').detail,/上游 Key 已到期/);
  assert.doesNotMatch(byKey.get('pool-discovery').detail+byKey.get('pool-blocked-source').detail,/upstream_/);
});

test('the overview page keeps the texts the acceptance cases click and wait for',()=>{
  const overview=page('Overview.tsx');
  assert.match(overview,/<h1>运行概览<\/h1>/);
  assert.equal(overview.split('已连接站点').length-1,1,'the site KPI label appears once');
  assert.equal(overview.split('查看自动模型池').length-1,1,'the guide row appears once, so a text click is unambiguous');
  assert.match(overview,/<span>需要关注<\/span>/);
  // 数据没回来或读取失败时不能说"一切正常"：两种情况都必须先挡住这句话。
  assert.match(overview,/issuePending \? <Skeleton/);
  assert.match(overview,/!issueFailed\.length && <div className="ov-ok"/);
  const app=readFileSync(new URL('../src/App.tsx',import.meta.url),'utf8');
  assert.match(app,/import Overview from '\.\/features\/overview\/Overview'/);
  assert.doesNotMatch(app,/function Overview/);
});
