import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';
import {requestFilterQuery,requestQuery} from '../src/log-view.ts';
import {latencyHint,latencyText,modelChips,percentText,reasonChips,statusBuckets,summaryCounts,successRate,switchedHint,tokenTotal,usageHint} from '../src/request-summary.ts';

// 概览条的数必须和表格同口径：这里钉住分类规则，页面只做渲染。
const summary={
 total:10,switched:2,
 byStatus:[{name:'succeeded',count:6},{name:'upstream_error',count:2},{name:'running',count:1},{name:'cancelled',count:1}],
 reasons:[{name:'upstream_http_error',count:2},{name:'no_eligible_upstream',count:1}],
 models:[{name:'model-a',count:7},{name:'',count:1}],
 durationMs:{p50:800,p95:4200,max:9000,sampled:8},
 usage:{input:1200,output:300,cacheRead:0,cacheCreation:0,reported:7},
};

test('a running request is counted but never averaged into the success rate',()=>{
 const counts=summaryCounts(summary.byStatus);
 assert.deepEqual(counts,{ok:6,failed:2,cancelled:1,running:1,finished:8});
 assert.equal(successRate(counts),0.75,'成功率的分母是成功 + 失败');
 assert.equal(percentText(successRate(counts)),'75.0%');
 assert.equal(successRate(summaryCounts([{name:'running',count:3}])),null,'没有结论时是未知，不是 0%');
 assert.equal(percentText(null),'—');
 assert.equal(percentText(1),'100%','满值不写成 100.0%');
});

test('cancel and interrupt read as different things',()=>{
 const counts=summaryCounts([{name:'cancelled',count:2},{name:'interrupted',count:1}]);
 assert.equal(counts.cancelled,2,'客户端取消不算服务失败');
 assert.equal(counts.failed,1,'进程中断仍是失败：请求没有拿到可判定的结果');
});

test('the status chips are ordered by count and stable on ties',()=>{
 assert.deepEqual(statusBuckets(summary).map(b=>b.name),['succeeded','upstream_error','cancelled','running']);
 assert.deepEqual(statusBuckets(undefined),[]);
});

test('reason chips speak Chinese and skip empty models',()=>{
 assert.deepEqual(reasonChips(summary),[
  {code:'upstream_http_error',label:'上游 HTTP 错误',count:2},
  {code:'no_eligible_upstream',label:'没有符合条件的候选',count:1},
 ]);
 assert.deepEqual(modelChips(summary),[{model:'model-a',count:7}],'a missing model name is not a chip');
});

test('unknown reason codes keep their raw identifier instead of an empty label',()=>{
 assert.deepEqual(reasonChips({reasons:[{name:'brand_new_code',count:1}]}),[{code:'brand_new_code',label:'brand_new_code',count:1}]);
});

test('tooltips state what was sampled and what was never reported',()=>{
 assert.match(latencyHint(summary),/8 条已结束请求/);
 assert.match(latencyHint(summary),/P95 是最接近 95% 位置的那条/);
 assert.match(latencyHint({durationMs:{p50:0,p95:0,max:0,sampled:0}}),/没有已结束的请求/);
 assert.match(usageHint(summary),/7 条请求报告了用量，另有 3 条上游没有报告/,'未报告的用量保持未知，不按 0 计入');
 assert.match(usageHint({...summary,usage:{...summary.usage,reported:10}}),/全部 10 条请求都报告了用量/);
 assert.match(switchedHint(summary),/有 2 条请求换过上游候选，占全部请求的 20\.0%/);
 assert.equal(tokenTotal(summary),1500,'概览只给输入 + 输出总量');
 assert.equal(tokenTotal({...summary,usage:{...summary.usage,reported:0}}),null,'一条都没实报时不给合计');
 assert.equal(latencyText(800),'800 ms','耗时沿用日志页的写法');
});

test('the filter query and the paged query cannot drift apart',()=>{
 const filters={model:'model-a',status:'succeeded',from:new Date('2026-12-01T00:00:00Z'),to:new Date('2026-12-02T00:00:00Z')};
 const filterOnly=requestFilterQuery(filters);
 assert.ok(!filterOnly.includes('page='),'概览条不需要页码');
 const paged=requestQuery(filters,2,50);
 assert.ok(paged.startsWith('page=2&pageSize=50'));
 for (const pair of new URLSearchParams(filterOnly)) {
  assert.equal(new URLSearchParams(paged).get(pair[0]),pair[1],`${pair[0]} must survive paging`);
 }
});

test('the requests tab renders the summary above the table and links back from a row',()=>{
 const logs=readFileSync(new URL('../src/features/traffic/Logs.tsx',import.meta.url),'utf8');
 assert.match(logs,/api<RequestSummary>\('\/requests\/summary\?'\+filterQuery\)/,'the strip reads the summary endpoint');
 assert.match(logs,/const filterQuery=requestFilterQuery\(filters\)/,'the strip narrows with the same query as the table');
 assert.match(logs,/<RequestSummaryStrip summary=\{summary\.data\}/);
 assert.match(logs,/onStatus=\{v=>setFilter\(\{status:v\}\)\}/,'a status chip must become a filter');
 assert.match(logs,/onReason=\{v=>setFilter\(\{errorCode:v\}\)\}/,'a reason chip must become a filter');
 assert.match(logs,/onModel=\{v=>setFilter\(\{model:v\}\)\}/,'a model chip must become a filter');
 // 页码写进 URL：分享现场时不退回第一页。
 assert.match(logs,/const page=Math\.max\(1,Number\(get\('page'\)\)\|\|1\)/);
 assert.match(logs,/const setPaging=\(nextPage:number,nextSize:number\)=>/);
 assert.match(logs,/next\.delete\('page'\)/,'changing a filter must return to the first page');
 assert.match(logs,/只看该 Key/,'the drawer must drill down to the same key');
 assert.match(logs,/只看该模型/);
});

test('the summary strip reuses the shared stat card component',()=>{
 const strip=readFileSync(new URL('../src/features/traffic/RequestSummaryStrip.tsx',import.meta.url),'utf8');
 assert.match(strip,/import StatGrid,{type StatItem} from '\.\.\/\.\.\/components\/StatGrid'/,'卡片外观只在 StatGrid 里定义');
 assert.match(strip,/<StatGrid items=\{cards\}\/>/);
 assert.doesNotMatch(strip,/className="traffic-summary/,'不要在页面里另写一套卡片样式');
 const grid=readFileSync(new URL('../src/components/StatGrid.tsx',import.meta.url),'utf8');
 assert.match(grid,/onClick=\{item\.onClick\}/,'clickable cards are a StatGrid concern');
 assert.match(grid,/<Tooltip title=\{item\.hint\}>/,'口径说明走悬浮提示，不占版面');
});
