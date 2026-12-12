import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {cacheHitRate,cacheMissRate,cacheWriteRate,decimalShare,directions,factorLabel,percent,promptSegments,ratioLabel,reuseFactor,share,unitPrice,unitRatio,usdSigned} from '../src/cache.ts';

// 一行的形状：提示侧 1000 未命中 + 3000 命中 + 1000 写入，输出 500。
const stats=(over={})=>({matched:1,unpriced:0,pending:0,unknown:0,notApplicable:0,unreported:0,input:1000,cacheRead:3000,cacheCreation:1000,output:500,prompt:5000,inputCostUsd:'0.003',outputCostUsd:'0.0075',cacheReadCostUsd:'0.0009',cacheCreationCostUsd:'0.00375',cacheCostUsd:'0.00465',listedCostUsd:'0.01515',grossSavedUsd:'0.0081',writePremiumUsd:'0.00075',netSavedUsd:'0.00735',savingsRows:1,...over});

test('the hit rate is cache reads over the prompt side, not over all tokens',()=>{
  assert.equal(cacheHitRate(stats()),3000/5000);
  assert.equal(cacheHitRate(stats({input:0,cacheRead:0,cacheCreation:0,prompt:0})),null,'没有提示侧 token 时是未知，不是 0%');
  assert.equal(cacheWriteRate(stats()),1000/5000);
  assert.equal(cacheMissRate(stats()),1000/5000);
  // 三段互斥：三个比例相加恰好是 1。
  assert.equal(cacheHitRate(stats())+cacheWriteRate(stats())+cacheMissRate(stats()),1);
  assert.equal(share(0,0),null);
  assert.equal(share(1,4),0.25);
});

test('reads per write exposes writes that were never reused',()=>{
  assert.equal(reuseFactor(stats()),3);
  assert.equal(reuseFactor(stats({cacheRead:0})),0,'写了但一次都没命中是真实的 0');
  assert.equal(reuseFactor(stats({cacheCreation:0,cacheRead:0})),null,'没有写入时比值未知，不是 0');
  assert.equal(factorLabel(3),'3.00');
  assert.equal(factorLabel(null),'—');
});

test('percent treats "no denominator" as unknown and never rounds up to a full hit',()=>{
  assert.equal(percent(0.6),'60.0%');
  assert.equal(percent(0.9996),'99.9%','99.96% 不能显示成 100%');
  assert.equal(percent(1),'100.0%');
  assert.equal(percent(0),'0.0%','真实的 0 命中率要显示成 0.0%，而不是未知');
  assert.equal(percent(null),'—');
  assert.equal(percent(undefined),'—');
  assert.equal(percent(Number.NaN),'—');
  assert.equal(percent(0.5714,0),'57%');
});

test('the four directions are mutually exclusive and add up to prompt plus output',()=>{
  const rows=directions(stats());
  assert.deepEqual(rows.map(row=>row.key),['read','write','miss','output']);
  assert.equal(rows.reduce((sum,row)=>sum+row.tokens,0),5500,'命中+写+未命中+输出 = 提示侧 + 输出');
  assert.equal(rows[0].share,0.6);
  assert.equal(rows[1].share,0.2);
  assert.equal(rows[2].share,0.2);
  assert.equal(rows[3].share,null,'输出永远不在缓存分母里');
  assert.equal(rows[0].costUsd,'0.0009');
  assert.equal(rows[3].label,'输出');
  // 没有数据时不出现 NaN 占比。
  assert.equal(directions(stats({input:0,cacheRead:0,cacheCreation:0,prompt:0,output:0}))[0].share,null);
});

test('the prompt-side segments sum to the denominator',()=>{
  const segments=promptSegments(stats());
  assert.equal(segments.reduce((sum,segment)=>sum+segment.tokens,0),5000);
  assert.deepEqual(segments.map(segment=>segment.key),['read','write','miss']);
  assert.equal(segments.reduce((sum,segment)=>sum+(segment.share||0),0),1);
});

test('unit prices are derived from the same row and stay unknown when a side is missing',()=>{
  // 0.0009 USD / 3000 token = 0.3 USD per MTok。
  assert.equal(unitPrice('0.0009',3000),'$0.30');
  assert.equal(unitPrice('0.003',1000),'$3.00');
  assert.equal(unitPrice('0',1000),'$0.00');
  assert.equal(unitPrice(null,1000),'—','上游没报费用时不是 0 元');
  assert.equal(unitPrice('0.0009',0),'—','没有 token 时单价无定义');
  assert.equal(unitPrice('0.0000000001',1000000),'<$0.0001');
  // 命中单价只有输入的十分之一（浮点除法只用于展示，比较时给一个容差）。
  const ratio=unitRatio('0.0009',3000,'0.003',1000);
  assert.ok(ratio!=null&&Math.abs(ratio-0.1)<1e-12,'命中单价应为输入的十分之一');
  assert.equal(ratioLabel(ratio),'×0.10');
  assert.equal(unitRatio('0.0009',3000,null,1000),null);
  assert.equal(unitRatio('0.0009',3000,'0.003',0),null);
});

test('a negative net saving keeps its sign outside the dollar sign',()=>{
  assert.equal(usdSigned('0.00735'),'$0.00735');
  assert.equal(usdSigned('-0.5'),'-$0.50','负收益不能显示成 $-0.50');
  assert.equal(usdSigned('-0.0000000001'),'-$1e-10');
  assert.equal(usdSigned(null),'—');
  assert.equal(usdSigned(''),'—');
});

test('cost shares keep a missing total unknown instead of zero',()=>{
  assert.equal(decimalShare('0.00465','0.01515'),0.00465/0.01515);
  assert.equal(decimalShare('0.00465',null),null);
  assert.equal(decimalShare(null,'0.01515'),null);
  assert.equal(decimalShare('0','0'),null,'总数为 0 时占比无定义');
  assert.equal(decimalShare('0','1'),0);
});

test('the page reads only the local cache ledger and labels every rate',()=>{
  const page=readFileSync(new URL('../src/features/traffic/CacheAnalytics.tsx',import.meta.url),'utf8');
  assert.match(page,/<h1>缓存与复用<\/h1>/);
  assert.match(page,/api<CacheReport>\('\/cache\?'\+query\)/);
  assert.match(page,/refetchInterval:refreshEvery\.report/,'节拍只能来自 refresh.ts');
  assert.match(page,/updatedLabel\(report\.dataUpdatedAt,refreshEvery\.report\)/);
  assert.match(page,/命中率 = 缓存读 ÷（未命中输入 \+ 缓存写 \+ 缓存读）/,'页面必须把公式写出来');
  assert.match(page,/输出不进分母/);
  assert.match(page,/分母为 0 显示 —/,'缺失不能被写成 0%');
  assert.match(page,/按每条账单自己的输入单价折算/,'净收益只能按本行价格折算，不套本地价目表');
  assert.match(page,/负值表示写入代价超过命中节省/,'负收益是真实结果');
  assert.match(page,/未完整上报/);
  assert.match(page,/5m \/ 30m \/ 1h \/ 12h/,'TTL 档位未导入这件事必须写明');
  assert.match(page,/探测调用不进本页/);
  const paths=[...page.matchAll(/api<[^>]*>\('([^'?]+)/g)].map(match=>match[1]);
  assert.deepEqual([...new Set(paths)].sort(),['/cache','/sites','/sites/'],'页面只能读本地管理接口');
  assert.doesNotMatch(page,/\bfetch\(|XMLHttpRequest/,'页面不自行发起其它请求（refetch 不算）');
});

test('cache filters are namespaced in the URL and survive a shared link',()=>{
  const page=readFileSync(new URL('../src/features/traffic/CacheAnalytics.tsx',import.meta.url),'utf8');
  assert.match(page,/useSearchParams/);
  assert.match(page,/params\.get\('cache'\+key\)/);
  assert.match(page,/next\.set\('cache'\+key,value\)/);
  assert.match(page,/const dimension=DIMENSION_KEYS\.includes\(get\('Dim'\)\)\?get\('Dim'\):'sites'/,'未知维度回落，不渲染空表');
  assert.match(page,/const pickSite=\(value:number\|undefined\)=>set\(\{SiteId:value\?String\(value\):undefined,AccountId:undefined,AccountLabel:undefined,TokenId:undefined/,'换站点必须清掉原站点的账号与上游 Key');
  assert.match(page,/const pickAccount=.*TokenId:undefined/,'换账号同样清掉上游 Key');
  assert.match(page,/站点 #'\+siteId\+'（已删除）/,'已删除站点不能只显示数字 ID');
  assert.match(page,/useMemo\(\(\)=>businessToday\(new Date\(tick\)\),\[tick\]\)/,'今日按业务时区滚动');
  assert.match(page,/min=\{shiftDay\(today,-30\)\}/,'起始日不能超出后端 31 天窗口');
  // 两页同一份账本：带上同一段窗口跳过去，才是真的「对照金额」。
  assert.match(page,/to=\{`\/cost\?costStart=\$\{range\.start\}&costEnd=\$\{range\.end\}`\}/,'跳到金额页时必须带上同一段窗口');
});

test('the cache page is a top-level entry next to the money page',()=>{
  const app=readFileSync(new URL('../src/App.tsx',import.meta.url),'utf8');
  assert.match(app,/import CacheAnalytics from '\.\/features\/traffic\/CacheAnalytics'/);
  assert.match(app,/<PageRoute path="\/cache" element=\{<CacheAnalytics\/>\}\/>/);
  assert.ok(app.includes(`{key:'/cache',icon:<ThunderboltOutlined/>,label:'缓存与复用'}`),'菜单入口与页面同名');
  // 三页各管一件事：请求日志 / 金额 / 缓存复用，不合并成一个带页签的页面。
  assert.match(app,/<PageRoute path="\/cost" element=\{<Consumption\/>\}\/>/);
  assert.match(app,/<PageRoute path="\/requests" element=\{<Logs\/>\}\/>/);
});
