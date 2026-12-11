import test from 'node:test';
import assert from 'node:assert/strict';
import {existsSync,readFileSync} from 'node:fs';
import {billingUnmatchableText,billingZeroUsage,combinedTokens,compactTokens,coverage,freshnessState,freshnessText,pauseReason,pauseSummary,presetRange,probeCallText,probeTokens,shiftDay,usd,businessToday} from '../src/consumption.ts';

test('provider USD keeps its decimals and never becomes a rounded float',()=>{
 assert.equal(usd('0.0002663967'),'$0.000266');
 assert.equal(usd('0.0002663967',10),'$0.0002663967');
 assert.equal(usd('0.0000000001'),'<$0.000001','a sub-micro amount is a bound, not a fake zero');
 assert.equal(usd('0.0000000001',10),'$0.0000000001');
 assert.equal(usd('1.25'),'$1.25');
 assert.equal(usd('12'),'$12.00');
 assert.equal(usd('0'),'$0.00');
 assert.equal(usd('1.100000'),'$1.10');
});

test('a sub-resolution amount keeps its integer part in the upper bound',()=>{
 // The bound must never swallow the whole-dollar digits: 12.00005 is not <$0.0001.
 assert.equal(usd('0.00005',4),'<$0.0001','a truncated amount below the shown precision is a bound, not a zero');
 assert.equal(usd('12.00005',4),'<$12.0001','the integer part survives the bound');
 assert.equal(usd('5.0000001',6),'<$5.000001','the bound keeps the requested precision');
 assert.equal(usd('0'),'$0.00','an exact zero is not a bound');
});

test('unknown amounts render as a dash instead of zero',()=>{
 assert.equal(usd(null),'—');
 assert.equal(usd(undefined),'—');
 assert.equal(usd(''),'—','an empty string is missing data, not a known zero');
});

test('coverage counts pending and unknown rows as uncovered',()=>{
 assert.equal(coverage(undefined),'—');
 assert.equal(coverage({matched:0,pending:0,unknown:0,notApplicable:0}),'—');
 assert.equal(coverage({matched:0,pending:0,unknown:0,notApplicable:2}),'无需对账');
 assert.equal(coverage({matched:3,pending:0,unknown:0,notApplicable:1}),'100%');
 assert.equal(coverage({matched:1,pending:2,unknown:1,notApplicable:0}),'25%');
 // Truncating, not rounding: a single uncovered row must never be painted over
 // as full coverage (999/1000 is 99%, otherwise the page contradicts itself).
 assert.equal(coverage({matched:999,pending:1,unknown:0,notApplicable:0}),'99%');
 assert.equal(coverage({matched:2,pending:1,unknown:0,notApplicable:0}),'66%');
});

test('token counts stay compact',()=>{
 assert.equal(compactTokens(null),'—');
 assert.equal(compactTokens(0),'0');
 assert.equal(compactTokens(999),'999');
 assert.equal(compactTokens(1315),'1.3K');
 assert.equal(compactTokens(2500000),'2.50M');
});

test('date presets follow the configured business day',()=>{
 assert.equal(businessToday(new Date('2026-12-04T19:13:00+08:00')),'2026-12-04');
 assert.equal(businessToday(new Date('2026-12-04T02:00:00+08:00')),'2026-12-04','early morning is still the same business day');
 assert.equal(businessToday(new Date('2026-12-04T16:30:00Z')),'2026-12-05','the day rolls over at UTC+8 midnight, not UTC midnight');
 assert.equal(shiftDay('2026-03-01',-1),'2026-02-28');
 assert.deepEqual(presetRange('today','2026-12-04'),{start:'2026-12-04',end:'2026-12-04'});
 assert.deepEqual(presetRange('yesterday','2026-12-04'),{start:'2026-12-03',end:'2026-12-03'});
 assert.deepEqual(presetRange('7d','2026-12-04'),{start:'2026-11-28',end:'2026-12-04'});
 assert.deepEqual(presetRange('30d','2026-12-04'),{start:'2026-11-05',end:'2026-12-04'});
 assert.equal(presetRange('custom','2026-12-04'),null);
});

test('freshness treats a site-level pause as unhealthy instead of green',()=>{
 // A paused origin stops every account on that site; "pending=0" alone must not
 // paint the page as healthy while collection is stopped.
 assert.equal(freshnessState({pending:0,pausedAccounts:0}),'ok');
 assert.equal(freshnessState({pending:3,pausedAccounts:0}),'pending');
 assert.equal(freshnessState({pending:0,pausedAccounts:2}),'paused');
 assert.equal(freshnessState({pending:3,pausedAccounts:2}),'paused','a pause outranks a pending bill');
 assert.equal(freshnessState(undefined),'ok');
 assert.equal(freshnessText('paused'),'采集暂停');
 assert.equal(freshnessText('pending'),'存在待补账');
 assert.equal(freshnessText('ok'),'补账正常');
 assert.notEqual(freshnessText('paused'),'补账正常','a paused report must never render as green health');
});

test('paused accounts name their concrete reason instead of a bare count',()=>{
 assert.equal(pauseReason('upstream_forbidden'),'上游 403（风控/WAF）');
 assert.equal(pauseReason('upstream_invalid_usage_payload'),'上游账单格式异常');
 assert.equal(pauseReason('upstream_invalid_usage_record'),'上游账单格式异常');
 assert.equal(pauseReason('upstream_unauthorized'),'管理凭证失效（401）');
 assert.equal(pauseReason(''),'');
 assert.equal(pauseReason(null),'');
 assert.equal(pauseReason('some_new_code'),'','unknown codes are not shown as English keys');
 assert.equal(pauseSummary(['upstream_forbidden','upstream_forbidden','upstream_invalid_cost']),'上游 403（风控/WAF）、上游金额字段无效');
 assert.equal(pauseSummary(['','some_new_code']),'');
});

test('the page reads only the local ledger and labels unknown amounts',()=>{
 const page=readFileSync(new URL('../src/features/traffic/Consumption.tsx',import.meta.url),'utf8');
 assert.match(page,/金额与消费/);
 assert.match(page,/api<ConsumptionReport>\('\/consumption\?'\+query\)/);
 assert.match(page,/api<ConsumptionRecordPage>\('\/consumption\/records\?'\+query/);
 assert.match(page,/refetchInterval:refreshEvery\.report/,'the cadence comes from refresh.ts, not a literal');
 assert.match(page,/updatedLabel\(report\.dataUpdatedAt, refreshEvery\.report\)/,'the header states when the ledger was read');
 assert.match(page,/不按 0 参与合计/);
 assert.match(page,/if\(preset!=='custom'\)\{const next=presetRange\(preset,today\)/,'a named preset is recomputed from today on every render');
 assert.match(page,/const preset=presets\(\)\.some\(option=>option\.value===storedPreset\)\?storedPreset:\(costGet\('Start'\)&&costGet\('End'\)\?'custom':'7d'\)/,'an unknown or missing preset falls back to the last seven business days');
 assert.doesNotMatch(page,/\|\|\s*['"]0['"]\s*;/,'missing amounts must not fall back to a zero literal');
 assert.doesNotMatch(page,/Number\([^)]*actualUsd[^)]*\)\s*\|\|\s*0/);
 const paths=[...page.matchAll(/api<[^>]*>\('([^'?]+)/g)].map(match=>match[1]);
 assert.deepEqual([...new Set(paths)].sort(),['/billing-sync','/consumption','/consumption/records','/sites','/sites/'],'the page may only read local admin endpoints');
 assert.match(page,/const state=freshnessState\(f\)/,'health must come from the shared pause-aware helper');
 assert.match(page,/freshnessText\(state\)/);
 assert.match(page,/pauseSummary\(\(billing\.data\|\|\[\]\)/,'paused accounts must explain their gate reason');
 assert.match(page,/enabled:pausedNow/,'billing reasons are only read while a pause is reported');
 assert.match(page,/const modelOptions=useMemo\(\(\)=>\[\.\.\.new Set\(\(data\?\.models\|\|\[\]\)/,'model options must come from the ledger report');
 assert.match(page,/const keyOptions=useMemo/,'key options must include deleted keys, which the admin key list no longer returns');
});

test('billing reason codes never leak as English keys on the logs page',()=>{
 const panel=readFileSync(new URL('../src/features/traffic/BillingPanel.tsx',import.meta.url),'utf8');
 for(const code of ['amount_missing','platform_ledger_not_supported','invalid_site','upstream_invalid_usage_payload','upstream_invalid_usage_record','upstream_ignored_date_filter','upstream_invalid_cost'])
  assert.match(panel,new RegExp(code+":'[^']+'"),`${code} must carry a Chinese label`);
 // BillAmount is reused by Logs.tsx, so these must reuse the pauseReason wording
 // instead of inventing a second name for the same cause.
 assert.match(panel,/upstream_invalid_usage_payload:'上游账单格式异常'/);
 assert.match(panel,/upstream_invalid_cost:'上游金额字段无效'/);
 assert.match(panel,/invalid_site:'站点地址无效'/);
});

test('filters never keep a stale key, a bare deleted-site id or an empty start day',()=>{
 const page=readFileSync(new URL('../src/features/traffic/Consumption.tsx',import.meta.url),'utf8');
 assert.match(page,/const pickSite=\(value:number\|undefined\)=>costSet\(\{SiteId:value\?String\(value\):undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined/,'switching site must drop the upstream key of the old site');
 assert.match(page,/const pickAccount=.*TokenId:undefined/,'switching account must drop the upstream key too');
 assert.equal((page.match(/optionFilterProp="label"/g)||[]).length,3,'Chinese search only matches when the filter prop is the label');
 assert.match(page,/min=\{shiftDay\(today,-30\)\}/,'the start day cannot leave the 31-day backend window');
 assert.match(page,/const pickStart=\(value:string\)=>value\?costSet\(\{Preset:'custom',Start:value,Page:undefined\}\):costSet\(\{Preset:'7d'/,'clearing the start day falls back to the default range instead of an empty string');
 assert.match(page,/站点 #'\+siteId\+'（已删除）/,'a deleted site must not render as a bare numeric id');
 assert.match(page,/useMemo\(\(\)=>businessToday\(new Date\(tick\)\),\[tick\]\)/,'today must roll over the business-zone boundary');
 assert.match(page,/presets=\(\)=>\[\{value:'today'/,'the preset labels must read the server zone instead of a hard coded UTC');
});

test('no page keeps claiming its days are UTC',()=>{
 // The ledger day is the configured business day now; a stray "UTC 日账" or a
 // "{day} · UTC" suffix makes the operator read the numbers in the wrong zone.
 for (const file of ['../src/features/traffic/Consumption.tsx','../src/features/traffic/BillingScopes.tsx','../src/features/overview/Overview.tsx']) {
  const source=readFileSync(new URL(file,import.meta.url),'utf8');
  assert.doesNotMatch(source,/UTC\s*日账|UTC日期|·\s*UTC/,`${file} still labels the ledger as UTC`);
 }
 const consumption=readFileSync(new URL('../src/features/traffic/Consumption.tsx',import.meta.url),'utf8');
 assert.match(consumption,/businessZoneName\(\)\+' 日账'/,'the daily-cost tag must name the server zone');
 assert.match(consumption,/\{v\.day\} · \{businessZoneName\(\)\}/,'each ledger row states which zone its day key is in');
});

test('the ledger filters live in the URL under a cost prefix',()=>{
 const page=readFileSync(new URL('../src/features/traffic/Consumption.tsx',import.meta.url),'utf8');
 // 与「请求」页签共用同一屏：不加前缀，两组筛选会互相覆盖。
 assert.match(page,/const\[params,setParams\]=useSearchParams\(\)/,'filters must survive a refresh and a shared link');
 assert.match(page,/params\.get\('cost'\+key\)/,'cost filters are namespaced so the request tab keeps its own');
 assert.match(page,/next\.set\('cost'\+key,value\)/);
 assert.match(page,/const page=Math\.max\(1,Number\(costGet\('Page'\)\)\|\|1\)/,'the page number is part of the shared state');
 assert.match(page,/const dimension=DIMENSION_KEYS\.includes\(costGet\('Dim'\)\)\?costGet\('Dim'\):'models'/,'an unknown dimension falls back instead of rendering an empty table');
});

test('the headline numbers compare against the previous equal-length window',()=>{
 const page=readFileSync(new URL('../src/features/traffic/Consumption.tsx',import.meta.url),'utf8');
 assert.match(page,/const previous=useMemo\(\(\)=>\{/,'the comparison window is derived, never stored');
 assert.match(page,/return start>=shiftDay\(today,-30\)\?\{start,end:shiftDay\(range\.start,-1\)\}:null/,'no comparison when the previous window leaves the 31-day range');
 assert.match(page,/enabled:!!previousQuery/,'the comparison is only fetched when it is meaningful');
 assert.match(page,/changeText\(data\?\.totals\.combinedActualUsd/);
 assert.match(page,/changeText\(data\?\.totals\.requests/);
 assert.match(page,/对比窗口：\$\{previous\.start\} 至 \$\{previous\.end\}/,'the tooltip names the window it compared');
});

test('the bill rows link back to the request list',()=>{
 const page=readFileSync(new URL('../src/features/traffic/Consumption.tsx',import.meta.url),'utf8');
 assert.match(page,/\/requests\?q=/,'a bill must reach the request that produced it');
 assert.match(page,/encodeURIComponent\(v\.requestId\)/);
});

test('probe spend is a slice of the bill, never a zero',()=>{
 assert.equal(probeTokens({input:10,output:5,cacheRead:2,cacheCreation:1}),18,'探测 token 四段都算，与业务口径一致');
 assert.equal(probeTokens(null),0);
 assert.equal(combinedTokens(100,{input:10,output:5,cacheRead:2,cacheCreation:1}),118);
 assert.equal(probeCallText(undefined),'本期没有探测调用');
 assert.equal(probeCallText({calls:0,unpriced:0}),'本期没有探测调用');
 assert.equal(probeCallText({calls:4,unpriced:0}),'4 次探测 · 全部已对上账单');
 // 未命中的探测只算 token：既不消失，也不冒充 0 元费用。
 assert.equal(probeCallText({calls:4,unpriced:2}),'4 次探测 · 其中 2 次金额待对账');
});

test('the page adds probe spend to the headline and keeps the split visible',()=>{
 const page=readFileSync(new URL('../src/features/traffic/Consumption.tsx',import.meta.url),'utf8');
 assert.match(page,/value:usd\(data\?\.totals\.combinedActualUsd\)/,'headline = business + probe');
 assert.match(page,/其中探测消耗 · USD/,'the probe slice gets its own card');
 assert.match(page,/业务 \$\{usd\(data\?\.totals\.actualUsd\)\} · 探测 \$\{usd\(probe\?\.actualUsd\)\}/,'the split is spelled out, not implied');
 assert.match(page,/按分发 Key 过滤时探测不参与/,'probe has no downstream key and must say so');
 assert.match(page,/费用构成 · 业务请求（USD）/,'the four cost classes stay business-only');
 assert.match(page,/合计实际消费 \{usdPrecise\(data\?\.totals\.combinedActualUsd\)\} = 业务 \+ 探测/,'the equation must close');
 assert.match(page,/d\.combinedActualUsd\?\?d\.actualUsd/,'the daily bar is drawn on the combined amount');
 assert.match(page,/row\.combinedActualUsd\?\?row\.actualUsd/,'the dimension tables sort and draw on the combined amount');
 assert.match(page,/探测消耗并入合计/,'the fine print states the inclusion rule');
});


test('the CSV filename follows the business day, not the UTC one',()=>{
 const runtime=readFileSync(new URL('../src/features/runtime/Runtime.tsx',import.meta.url),'utf8');
 assert.match(runtime,/link\.download=`运行记录-\$\{formatDate\(Date\.now\(\)\)\}\.csv`/,'export filenames are dated in the business zone');
 assert.doesNotMatch(runtime,/toISOString\(\)\.slice\(0,10\)/,'toISOString would stamp the UTC date');
});

test('navigation and routing expose the log and cost pages separately',()=>{
 const app=readFileSync(new URL('../src/App.tsx',import.meta.url),'utf8');
 assert.match(app,/<PageRoute path="\/requests" element=\{<Logs\/>\}\/>/,'请求日志是独立页面');
 assert.match(app,/<PageRoute path="\/cost" element=\{<Consumption\/>\}\/>/,'金额是独立页面');
 assert.match(app,/<PageRoute path="\/traffic" element=\{<LegacyTraffic\/>\}\/>/,'旧 /traffic 只保留重定向');
 assert.ok(app.includes('<Legacy to="/cost"/>'),'/consumption 落到金额页');
 assert.match(app,/<PageRoute path="\/logs" element=\{<Legacy to="\/requests"\/>\}\/>/,'/logs 落到日志页');
 assert.ok(!existsSync(new URL('../src/features/traffic/Traffic.tsx',import.meta.url)),'不再有 Traffic 汇总页');
 const logs=readFileSync(new URL('../src/features/traffic/Logs.tsx',import.meta.url),'utf8');
 assert.match(logs,/useSearchParams/);
 assert.match(logs,/vendorOptions/,'日志页必须能按平台类型筛选');
});

test('未收到响应与缺少关联头分开说，0 用量单独标注',()=>{
 // 同一个 unmatchable 状态有两种原因；只按状态取名会把人引向"上游不支持关联头"。
 assert.equal(billingUnmatchableText('upstream_response_missing'),'未收到上游响应');
 assert.equal(billingUnmatchableText('upstream_client_request_id_missing'),'缺少关联 ID');
 assert.equal(billingUnmatchableText(''),'缺少关联 ID');
 assert.equal(billingUnmatchableText(null),'缺少关联 ID');
 const zero=billingZeroUsage({status:'matched',input:0,output:0,cacheRead:0,cacheCreation:0,actualCostUsd:'0',listedCostUsd:'0'});
 assert.match(zero,/不是账单缺失/);
 assert.equal(billingZeroUsage({status:'matched',input:31,output:16,cacheRead:0,cacheCreation:0,actualCostUsd:'0.0000152'}),'','a real charge is never a zero record');
 assert.equal(billingZeroUsage({status:'matched',input:0,output:0,actualCostUsd:'0.0001'}),'','a zero-token row that still cost money is not a zero record');
 assert.equal(billingZeroUsage({status:'pending',input:0,output:0,actualCostUsd:null}),'','only a matched row can be a zero record');
 assert.equal(billingZeroUsage(null),'');
 const panel=readFileSync(new URL('../src/features/traffic/BillingPanel.tsx',import.meta.url),'utf8');
 assert.match(panel,/upstream_response_missing:'[^']+'/,'the new code needs a Chinese label');
 assert.match(panel,/billingUnmatchableText/,'the panel must name the real unmatchable cause');
 assert.match(panel,/billingZeroUsage/);
 assert.match(panel,/上游记 0/,'a zero bill must carry a visible note');
});
