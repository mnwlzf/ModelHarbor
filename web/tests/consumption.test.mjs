import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {compactTokens,coverage,presetRange,shiftDay,usd,utcToday} from '../src/consumption.ts';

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
});

test('token counts stay compact',()=>{
 assert.equal(compactTokens(null),'—');
 assert.equal(compactTokens(0),'0');
 assert.equal(compactTokens(999),'999');
 assert.equal(compactTokens(1315),'1.3K');
 assert.equal(compactTokens(2500000),'2.50M');
});

test('date presets follow UTC days',()=>{
 assert.equal(utcToday(new Date('2026-12-04T19:13:00+08:00')),'2026-12-04');
 assert.equal(utcToday(new Date('2026-12-04T02:00:00+08:00')),'2026-12-03','local morning is the previous UTC day');
 assert.equal(shiftDay('2026-03-01',-1),'2026-02-28');
 assert.deepEqual(presetRange('today','2026-12-04'),{start:'2026-12-04',end:'2026-12-04'});
 assert.deepEqual(presetRange('yesterday','2026-12-04'),{start:'2026-12-03',end:'2026-12-03'});
 assert.deepEqual(presetRange('7d','2026-12-04'),{start:'2026-11-28',end:'2026-12-04'});
 assert.deepEqual(presetRange('30d','2026-12-04'),{start:'2026-11-05',end:'2026-12-04'});
 assert.equal(presetRange('custom','2026-12-04'),null);
});

test('the page reads only the local ledger and labels unknown amounts',()=>{
 const page=readFileSync(new URL('../src/pages/Consumption.tsx',import.meta.url),'utf8');
 assert.match(page,/金额数据/);
 assert.match(page,/api<ConsumptionReport>\('\/consumption\?'\+params\)/);
 assert.match(page,/api<ConsumptionRecordPage>\('\/consumption\/records\?'\+params/);
 assert.match(page,/refetchInterval:30000/);
 assert.match(page,/不按 0 参与合计/);
 assert.match(page,/const\[range,setRange\]=useState\(\(\)=>\{const next=presetRange\('7d'/,'the page opens on a window that usually has data');
 assert.doesNotMatch(page,/\|\|\s*['"]0['"]\s*;/,'missing amounts must not fall back to a zero literal');
 assert.doesNotMatch(page,/Number\([^)]*actualUsd[^)]*\)\s*\|\|\s*0/);
 const paths=[...page.matchAll(/api<[^>]*>\('([^'?]+)/g)].map(match=>match[1]);
 assert.deepEqual([...new Set(paths)].sort(),['/consumption','/consumption/records','/sites','/sites/'],'the page may only read local admin endpoints');
 assert.match(page,/const modelOptions=useMemo\(\(\)=>\[\.\.\.new Set\(\(data\?\.models\|\|\[\]\)/,'model options must come from the ledger report');
 assert.match(page,/const keyOptions=useMemo/,'key options must include deleted keys, which the admin key list no longer returns');
});

test('navigation and routing expose the consumption page',()=>{
 const app=readFileSync(new URL('../src/App.tsx',import.meta.url),'utf8');
 assert.match(app,/key:'\/consumption'/);
 assert.match(app,/path="\/consumption" element=\{<Consumption\/>\}/);
 assert.match(app,/import Consumption from '\.\/pages\/Consumption'/);
 const logs=readFileSync(new URL('../src/pages/Logs.tsx',import.meta.url),'utf8');
 assert.match(logs,/useSearchParams/);
 assert.match(logs,/activeKey=\{tab\}/);
});
