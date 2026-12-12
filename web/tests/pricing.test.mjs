import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {changeText,classLabels,flagLabels,hasPrice,matchesFlag,price,priceDomain,rateLabel,upstreamLabel} from '../src/pricing.ts';

test('a unit price keeps its magnitude and never becomes a rounded zero',()=>{
  assert.equal(price('3'),'$3.00');
  assert.equal(price('3.6'),'$3.60');
  assert.equal(price('0.15'),'$0.15');
  assert.equal(price('0.003'),'$0.003');
  assert.equal(price('0.0075'),'$0.0075');
  assert.equal(price('1.2345678'),'$1.234568');
  assert.equal(price('0'),'$0.00','an exact zero is a real price');
  assert.equal(price('0.0000001'),'<$0.000001','a price below the shown precision is a bound, not a fake zero');
});

test('a price that cannot be derived renders as a dash instead of zero',()=>{
  assert.equal(price(null),'—');
  assert.equal(price(undefined),'—');
  assert.equal(price(''),'—','an empty string is missing data, not a known zero');
  assert.equal(price('not-a-number'),'—');
});

test('the rate multiplier is shown as given and never defaults to one',()=>{
  assert.equal(rateLabel('0.05'),'×0.05');
  assert.equal(rateLabel('0.050'),'×0.05','trailing zeros are the provider\'s formatting');
  assert.equal(rateLabel('1'),'×1');
  assert.equal(rateLabel(null),'—');
  assert.equal(rateLabel(''),'—');
});

test('a ratio becomes a signed percentage, and rounding noise reads as flat',()=>{
  assert.deepEqual(changeText('1.2'),{text:'+20.0%',tone:'up'});
  assert.deepEqual(changeText('0.8'),{text:'−20.0%',tone:'down'});
  assert.deepEqual(changeText('1.005'),{text:'+0.50%',tone:'up'});
  assert.deepEqual(changeText('1.25'),{text:'+25.0%',tone:'up'});
  assert.deepEqual(changeText('1'),{text:'持平',tone:'flat'});
  assert.deepEqual(changeText('1.0002'),{text:'持平',tone:'flat'},'a change below 0.05% must not read as a move');
  assert.deepEqual(changeText(null),{text:'—',tone:'unknown'});
});

test('the flag filter only hides rows and never changes what a row says',()=>{
  const row={flags:['raised','above_peers']};
  assert.equal(matchesFlag(row,''),true);
  assert.equal(matchesFlag(row,'raised'),true);
  assert.equal(matchesFlag(row,'peers'),true);
  assert.equal(matchesFlag(row,'lowered'),false);
  assert.equal(matchesFlag(row,'multi'),false);
  assert.equal(matchesFlag({flags:['tiered']},'multi'),true);
  assert.equal(matchesFlag({flags:['mixed']},'multi'),true);
  assert.equal(matchesFlag({flags:[]},'configured'),false);
});

test('a class without any priced row is not shown as a price',()=>{
  assert.equal(hasPrice(null),false);
  assert.equal(hasPrice({rows:0,current:null}),false);
  assert.equal(hasPrice({rows:3,current:null}),false);
  assert.equal(hasPrice({rows:3,current:'3'}),true);
});

test('the chart domain does not start at zero, and a flat series stays flat',()=>{
  assert.deepEqual(priceDomain(['3','3.6']),{min:3,max:3.6});
  assert.deepEqual(priceDomain(['3','3','3']),{min:2.85,max:3.15},'a single price gets a narrow window instead of a division by zero');
  assert.equal(priceDomain([null,null]),null);
  assert.equal(priceDomain([]),null);
});

test('upstream labels fall back to ids so a deleted account never renders blank',()=>{
  assert.equal(upstreamLabel({siteId:1,accountId:2,tokenId:3,siteName:'sub',accountName:'acct',tokenName:'key'}),'sub / acct / key');
  assert.equal(upstreamLabel({siteId:1,accountId:2,tokenId:3,siteName:'',accountName:'',tokenName:''}),'站点 #1 / 账号 #2 / 上游 Key #3');
});

test('every flag and class the API can send has a Chinese label',()=>{
  for(const flag of ['raised','lowered','tiered','mixed','above_peers','above_configured','rate_changed'])
    assert.ok(flagLabels[flag]?.[0],`${flag} must carry a label`);
  for(const name of ['input','output','cacheRead','cacheCreation'])
    assert.ok(classLabels[name],`${name} must carry a label`);
});

test('the page reads only local pricing endpoints and states the formula',()=>{
  const page=readFileSync(new URL('../src/features/traffic/Pricing.tsx',import.meta.url),'utf8');
  assert.match(page,/价格核查/);
  assert.match(page,/api<PricingReport>\('\/pricing\?'\+query\)/);
  assert.match(page,/api<PricingRecordPage>\('\/pricing\/records\?'\+query/);
  assert.match(page,/api<PricingSeries>\('\/pricing\/series\?'\+query\)/);
  assert.match(page,/refetchInterval:refreshEvery\.audit/,'the page is read on demand; the cadence comes from refresh.ts, not a literal');
  assert.match(page,/updatedLabel\(report\.dataUpdatedAt, refreshEvery\.audit\)/,'the header states when the ledger was read');
  // The formula is the provider's own: cost ÷ tokens × 1,000,000, before the multiplier.
  assert.match(page,/费用 ÷ 该类 Token × 1,000,000/);
  assert.match(page,/实付单价 = 单价 × 倍率/);
  assert.match(page,/不按 0 补齐/);
  const paths=[...page.matchAll(/api<[^>]*>\('([^'?]+)/g)].map(match=>match[1]);
  assert.deepEqual([...new Set(paths)].sort(),['/pricing','/pricing/records','/pricing/series','/sites','/sites/'],'the page may only read local admin endpoints');
});

test('the page never invents a price for a row that has none',()=>{
  const page=readFileSync(new URL('../src/features/traffic/Pricing.tsx',import.meta.url),'utf8');
  assert.doesNotMatch(page,/\|\|\s*['"]0['"]\s*;/,'a missing price must not fall back to a zero literal');
  assert.doesNotMatch(page,/Number\([^)]*[Pp]rice[^)]*\)\s*\|\|\s*0/);
  // The series is always scoped to one model: a line across models would compare unrelated prices.
  assert.match(page,/new URLSearchParams\(\{start,end,model:focus\.model\}\)/);
  // Trend charts keep a gap for a day without a price instead of drawing a zero.
  assert.match(page,/if\(point\)\{current\.push\(point\);continue\}/);
});
