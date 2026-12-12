import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {buildIssues,dayBars,keySummary,poolSummary,probeSummary,routeSummary,trafficSummary,trafficTone} from '../src/overview.ts';
import {pageSource} from './page-paths.mjs';

const page=pageSource;
const reasonText=code=>code||'—';
const NOW=Date.parse('2026-12-09T12:00:00Z');
const DAY=86400000;
const at=offset=>new Date(NOW+offset*DAY).toISOString();

const key=(over={})=>({id:1,name:'key',enabled:true,revoked:false,expiresAt:'',budgetMicro:null,usedMicro:0,hasSecret:true,...over});
const site=(over={})=>({id:1,name:'site',enabled:true,accountCount:1,keyCount:1,balance:null,todayCost:null,todayCostPartial:false,...over});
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
// 与 GET /requests/summary 同形：后端只给原始计数，分类在 request-summary.ts。
const requestSummary=(over={})=>({
 total:0,switched:0,byStatus:[],reasons:[],models:[],
 durationMs:{p50:0,p95:0,max:0,sampled:0},
 usage:{input:0,output:0,cacheRead:0,cacheCreation:0,reported:0},
 ...over,
});
const byStatus=(...pairs)=>pairs.map(([name,count])=>({name,count}));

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

test('server state counts make the three pool buckets exact even when the list is one page',()=>{
 const pool={
  total:120,managedModels:100,page:1,pageSize:50,
  // 与 total 同一份结果集：分页之前的状态计数。
  stateCounts:{ready:80,pending:20,blocked:12,failed:5,conflict:1,retired:2},
  models:[poolModel('a','ready'),poolModel('b','blocked')],
  sources:[],
 };
 const summary=poolSummary(pool);
 assert.equal(summary.ready,80);
 assert.equal(summary.unverified,22,'pending and retired both read as unverified');
 assert.equal(summary.blocked,18,'blocked, failed and conflict all read as blocked');
 assert.equal(summary.ready+summary.unverified+summary.blocked,120,'the three buckets cover the whole result, not the page');
 assert.equal(summary.partial,true,'partial still means "the name list is only the first page"');
 // 旧后端没有 stateCounts：退回按当前页数，行为与以前一致。
 const legacy=poolSummary({...pool,stateCounts:undefined});
 assert.deepEqual([legacy.ready,legacy.unverified,legacy.blocked],[1,0,1]);
 assert.equal(poolSummary({...pool,stateCounts:{}}).ready,0,'an empty state count object is still the server\'s answer');
 // 未收录的模型状态按 pool-status.ts 的兜底算「未验证」，不能凭空算成可用。
 assert.equal(poolSummary({total:3,managedModels:0,models:[],sources:[],stateCounts:{brand_new_state:3}}).unverified,3);

 const issues=buildIssues({now:NOW,reasonText,pool});
 const byKey=new Map(issues.map(issue=>[issue.key,issue]));
 assert.equal(byKey.get('pool-model-blocked').tone,'warn');
 assert.match(byKey.get('pool-model-blocked').title,/^18 个模型受阻（名单只含前 2 个模型）$/,'计数是全量，只有名单受分页影响');
 assert.match(byKey.get('pool-model-blocked').detail,/^b：详见来源原因$/);
 assert.equal(byKey.get('pool-model-unverified').tone,'info');
 assert.match(byKey.get('pool-model-unverified').title,/^22 个模型尚未验证$/,'全量计数不再标注「按前 N 个统计」');
});

test('the traffic summary reuses the shared request classification',()=>{
 const summary=trafficSummary(requestSummary({
  total:9,switched:2,
  byStatus:byStatus(['succeeded',3],['upstream_error',2],['rejected',1],['outcome_unknown',1],['running',1],['cancelled',1]),
  reasons:[{name:'no_eligible_upstream',count:1},{name:'upstream_http_error',count:2},{name:'upstream_transport_unknown',count:1},{name:'zzz',count:1}],
  durationMs:{p50:800,p95:4200,max:9000,sampled:7},
 }));
 assert.equal(summary.total,9);
 assert.equal(summary.succeeded,3);
 assert.equal(summary.failed,3);
 assert.equal(summary.unknown,1);
 assert.equal(summary.running,1);
 assert.equal(summary.cancelled,1);
 assert.equal(summary.successRate,3/7,'结果未知留在分母里：同一时间窗只有一个成功率');
 assert.deepEqual(summary.failures,[{code:'upstream_http_error',count:2},{code:'no_eligible_upstream',count:1},{code:'upstream_transport_unknown',count:1}],'前 3 个原因');
 assert.equal(summary.p50,800);
 assert.equal(summary.p95,4200);
 assert.equal(summary.switched,2);
 // 未加载与空窗口都必须读成「没有结论」，不能读成 0%。
 for(const empty of [trafficSummary(undefined),trafficSummary(requestSummary())]){
  assert.equal(empty.total,0);
  assert.equal(empty.successRate,null);
  assert.equal(empty.p50,null,'没有样本就不给分位数');
  assert.equal(empty.p95,null);
  assert.equal(empty.switched,0);
  assert.deepEqual(empty.failures,[]);
 }
 // 没有已结束请求时不给耗时结论，即使分位数字段带着 0。
 assert.equal(trafficSummary(requestSummary({total:2,byStatus:byStatus(['running',2]),durationMs:{p50:0,p95:0,max:0,sampled:0}})).p95,null);
 // 后端新加的、字典里没有的终态按失败算，绝不能算成成功。
 const novel=trafficSummary(requestSummary({total:2,byStatus:byStatus(['succeeded',1],['brand_new_status',1])}));
 assert.equal(novel.failed,1);
 assert.equal(novel.successRate,0.5);
});

test('traffic tone needs a real sample before it calls a window severe',()=>{
 assert.equal(trafficTone({succeeded:0,failed:0,unknown:0,successRate:null}),'ok');
 assert.equal(trafficTone({succeeded:1,failed:1,unknown:0,successRate:0.5}),'warn','2 条里 1 条失败不是严重');
 assert.equal(trafficTone({succeeded:4,failed:1,unknown:0,successRate:0.8}),'warn','不足 5 条已结束请求');
 assert.equal(trafficTone({succeeded:1,failed:4,unknown:0,successRate:0.2}),'bad','5 条以上且成功率低于 80%');
 assert.equal(trafficTone({succeeded:19,failed:1,unknown:0,successRate:0.95}),'ok');
 assert.equal(trafficTone({succeeded:18,failed:2,unknown:0,successRate:0.9}),'warn');
 assert.equal(trafficTone({succeeded:19,failed:0,unknown:1,successRate:0.95}),'warn','结果未知单独提醒');
 assert.equal(trafficTone(trafficSummary(requestSummary({total:6,byStatus:byStatus(['succeeded',2],['upstream_error',4])}))),'bad','直接吃 trafficSummary 的结果');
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
 assert.deepEqual(buildIssues({now:NOW,reasonText,database:'ready',sites:[],sources:{sites:[]},routes:[],keys:[],pool:{total:0,managedModels:0,models:[],sources:[]},probe:[],traffic:requestSummary(),consumption:{freshness:{pausedAccounts:0,pending:0}}}),[]);
});

test('issues are ordered by severity and each one names its cause',()=>{
 const issues=buildIssues({
  now:NOW,reasonText,
  database:'ready',
  sites:[site({id:1,name:'live'}),site({id:2,name:'off',enabled:false})],
  sources:tree(),
  routes:[route({id:1,name:'empty',channels:[]}),route({id:2,name:'off',enabled:false})],
  keys:[key({id:1,name:'revoked',revoked:true}),key({id:2,name:'soon',expiresAt:at(2)}),key({id:3,name:'off',enabled:false})],
  pool:{total:2,managedModels:1,models:[poolModel('a','ready'),poolModel('b','failed')],sources:[poolSource({tokenId:5,runtimeReason:'upstream_key_expired'})]},
  probe:[{queueLen:1,overdueCount:4,blockedBy:'rate_limited',blockedByText:'上游限流'}],
  billing:[{siteId:1,siteName:'live',accountId:11,accountName:'a1',paused:true,lastError:'upstream_forbidden'}],
  traffic:requestSummary({total:5,byStatus:byStatus(['succeeded',4],['upstream_error',1]),reasons:[{name:'upstream_http_error',count:1}]}),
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
 assert.equal(byKey.get('billing-paused').tone,'bad');
 assert.match(byKey.get('billing-paused').detail,/上游 403/);
 assert.equal(byKey.get('key-expiring').tone,'warn');
 assert.equal(byKey.get('probe-overdue').tone,'warn');
 assert.equal(byKey.get('traffic-failed').tone,'warn','4 成 1 失败：成功率 80%，不到严重');
 // 有意的配置状态是 info：停用、吊销是操作员自己做的决定，不是故障。
 assert.equal(byKey.get('site-disabled').tone,'info');
 assert.equal(byKey.get('account-disabled').tone,'info');
 assert.equal(byKey.get('token-disabled').tone,'info');
 assert.equal(byKey.get('route-disabled').tone,'info');
 assert.equal(byKey.get('key-revoked').tone,'info');
 assert.equal(byKey.get('key-disabled').tone,'info');
 assert.equal(byKey.get('billing-pending').tone,'info');
 for(const issue of issues){
  assert.ok(issue.title.length>0);
  assert.ok(!/undefined|NaN|\[object/.test(issue.title+issue.detail),`${issue.key} must not leak placeholder text`);
 }
});

test('a failing window is severe only once enough requests have finished',()=>{
 const severe=buildIssues({now:NOW,reasonText,traffic:requestSummary({total:6,byStatus:byStatus(['succeeded',2],['upstream_error',4]),reasons:[{name:'a',count:2},{name:'b',count:1},{name:'c',count:1}]})});
 const failed=severe.find(issue=>issue.key==='traffic-failed');
 assert.equal(failed.tone,'bad');
 assert.match(failed.title,/近 24 小时 6 次调用中有 4 次失败/);
 assert.equal(failed.detail,'a ×2、b ×1、c ×1');
 const small=buildIssues({now:NOW,reasonText,traffic:requestSummary({total:2,byStatus:byStatus(['succeeded',1],['upstream_error',1]),reasons:[{name:'a',count:1}]})});
 assert.equal(small.find(issue=>issue.key==='traffic-failed').tone,'warn','2 条里 1 条失败不该报严重');
 // 结果未知同样留在分母里：成功率被它拉低，告警却仍然单独成条。
 const unknown=buildIssues({now:NOW,reasonText,traffic:requestSummary({total:6,byStatus:byStatus(['succeeded',5],['outcome_unknown',1]),reasons:[{name:'upstream_transport_unknown',count:1}]})});
 assert.equal(unknown.find(issue=>issue.key==='traffic-failed'),undefined);
 assert.equal(unknown.find(issue=>issue.key==='traffic-unknown').tone,'warn');
});

test('every issue links straight to the filtered evidence its target page really reads',()=>{
 const issues=buildIssues({
  now:NOW,reasonText,
  sites:[site({id:1,name:'live'}),site({id:2,name:'off',enabled:false}),site({id:3,name:'empty',accountCount:0})],
  sources:tree(),
  routes:[route({id:1,name:'empty',channels:[]}),route({id:2,name:'off',enabled:false})],
  keys:[key({id:5,name:'revoked',revoked:true}),key({id:6,name:'gone',expiresAt:at(-1)}),key({id:7,name:'spent',budgetMicro:10,usedMicro:10})],
  pool:{total:1,managedModels:1,models:[poolModel('a','failed')],sources:[
   poolSource({tokenId:1,lastError:'catalog_unavailable'}),
   poolSource({tokenId:2,siteId:7,autoProbe:false}),
   poolSource({tokenId:3,runtimeReason:'upstream_key_expired'}),
  ]},
  probe:[
   {tokenId:11,queueLen:1,overdueCount:4,blockedBy:'rate_limited',blockedByText:'上游限流'},
   {tokenId:12,queueLen:0,overdueCount:2,blockedBy:'',blockedByText:''},
  ],
  billing:[{siteId:9,siteName:'live',accountId:11,accountName:'a1',paused:true,lastError:'upstream_forbidden'}],
  traffic:requestSummary({total:6,byStatus:byStatus(['succeeded',4],['upstream_error',1],['outcome_unknown',1]),reasons:[{name:'upstream_http_error',count:1}]}),
  consumption:{freshness:{pausedAccounts:1,pending:7}},
 });
 const to=new Map(issues.map(issue=>[issue.key,issue.to]));
 // /upstream 读 siteId（选中站点）与 segment=keys（调用 Key 管理）。
 assert.equal(to.get('site-disabled'),'/upstream?siteId=2');
 assert.equal(to.get('site-no-account'),'/upstream?siteId=3');
 assert.equal(to.get('account-disabled'),'/upstream?siteId=1');
 assert.equal(to.get('token-no-key'),'/upstream?siteId=1&segment=keys');
 assert.equal(to.get('token-disabled'),'/upstream?siteId=1&segment=keys');
 assert.equal(to.get('pool-maintain-off'),'/upstream?siteId=7&segment=keys');
 // /routing 不读任何筛选（tab=keys 只是跳转到 /keys）：保留根链接。
 assert.equal(to.get('pool-discovery'),'/routing');
 assert.equal(to.get('pool-blocked-source'),'/routing');
 assert.equal(to.get('pool-model-blocked'),'/routing');
 assert.equal(to.get('route-empty'),'/routing');
 assert.equal(to.get('route-disabled'),'/routing');
 // /keys 没有查询参数：保留原来的跳转链接。
 for(const name of ['key-revoked','key-expired','key-budget']) assert.equal(to.get(name),'/routing?tab=keys');
 // /runtime 读 tokenId。
 assert.equal(to.get('probe-blocked'),'/runtime?tokenId=11');
 assert.equal(to.get('probe-overdue'),'/runtime?tokenId=11','第一把有逾期任务的 Key');
 // /cost 的查询参数都带 cost 前缀。
 assert.equal(to.get('billing-paused'),'/cost?costSiteId=9');
 assert.equal(to.get('billing-pending'),'/cost','金额页没有「待补账」筛选');
 assert.equal(to.get('database'),undefined,'存储未就绪没有可看的列表');
 // /requests 读 time / from / status；它没有「近 24 小时」预设，用自定义起点还原同一段窗口。
 const failed=new URL(to.get('traffic-failed'),'http://console.test');
 assert.equal(failed.pathname,'/requests');
 assert.equal(failed.searchParams.get('time'),'custom');
 assert.equal(failed.searchParams.get('status'),'upstream_error');
 assert.equal(Date.parse(failed.searchParams.get('from')+'+08:00'),NOW-DAY,'起点是 24 小时前（业务时区墙上时钟）');
 assert.deepEqual([...failed.searchParams.keys()].sort(),['from','status','time']);
 const unknown=new URL(to.get('traffic-unknown'),'http://console.test');
 assert.equal(unknown.searchParams.get('status'),'outcome_unknown');
 assert.equal(unknown.searchParams.get('from'),failed.searchParams.get('from'));
});

test('the requests link narrows to the most frequent status of the group',()=>{
 const issues=buildIssues({now:NOW,reasonText,traffic:requestSummary({
  total:12,
  byStatus:byStatus(['succeeded',5],['rejected',3],['upstream_error',1],['interrupted',2],['outcome_unknown',1]),
  reasons:[{name:'no_eligible_upstream',count:3}],
 })});
 const to=new Map(issues.map(issue=>[issue.key,issue.to]));
 assert.match(to.get('traffic-failed'),/[?&]status=rejected$/,'3 次已拒绝压过 1 次上游错误');
 assert.match(to.get('traffic-unknown'),/[?&]status=interrupted$/,'2 次进程中断压过 1 次结果未知');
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
 // 三个 KPI 标签各只写一次：验收用例按文字点击「可达模型」，页面里不能有第二个同样的词。
 for(const label of ['可达模型','近 24 小时成功率','近 7 天费用'])
  assert.equal(overview.split(label).length-1,1,`the KPI label ${label} appears once`);
 assert.match(overview,/<span>需要关注<\/span>/);
 // 数据没回来或读取失败时不能说"一切正常"：两种情况都必须先挡住这句话。
 assert.match(overview,/const issueSettled = !issuePending\.length && !issueFailed\.length;/);
 assert.match(overview,/issueSettled && issues\.length === 0 && <div className="ov-ok"/);
 // 换键期间沿用上一份数据：每分钟不会闪一次骨架屏。查询键会变的四个查询都要挂上。
 assert.match(overview,/import \{ keepPreviousData, useQuery \} from '@tanstack\/react-query'/);
 assert.equal((overview.match(/placeholderData: keepPreviousData/g)||[]).length,4);
 // 配置向导只在还缺东西时出现。
 assert.match(overview,/const guideNeeded = sites\.isSuccess && \(!siteList\.length \|\| upstreamKeys === 0 \|\| \(keys\.isSuccess && keyStats\.total === 0\)\);/);
 assert.match(overview,/\{guideNeeded && \(/);
 // 24 小时统计来自全量精确的 summary，不再从最近 50 条样本里数。
 assert.match(overview,/api<RequestSummary>\(`\/requests\/summary\?from=\$\{fromQuery\}`/);
 // 接口路径文档已移到「全局设置」，概览不再引用它。
 assert.doesNotMatch(overview,/EndpointPaths/);
 const app=readFileSync(new URL('../src/App.tsx',import.meta.url),'utf8');
 assert.match(app,/import Overview from '\.\/features\/overview\/Overview'/);
 assert.doesNotMatch(app,/function Overview/);
});
