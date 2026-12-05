import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

const page=name=>readFileSync(new URL(`../src/pages/${name}`,import.meta.url),'utf8');

test('upstream key rows show status, expiry and quota, and quota zero explains itself',()=>{
 const sites=page('Sites.tsx');
 const order=['上游状态','有效期','额度'].map(name=>sites.indexOf(`title: '${name}'`));
 assert.ok(order.every(value=>value>0),'all three columns exist');
 assert.ok(order[1]>order[0]&&order[2]>order[1],'status, expiry and quota appear in that order');
 assert.match(sites,/上游额度 0 表示不限/, 'a zero quota is unlimited, not spent');
 assert.match(sites,/尚未同步上游额度/);
});

test('platform wording follows site.platform instead of a hardcoded Sub2API-only hint',()=>{
 const sites=page('Sites.tsx');const key=page('KeyEditor.tsx');
 assert.doesNotMatch(sites,/仅支持 ?Sub2API/);
 assert.doesNotMatch(key,/仅支持 ?Sub2API/);
 assert.match(key,/按站点平台执行/,'the key editor says the sync follows the site platform');
 assert.match(sites,/site\.platform === 'sub2api' \? 'Sub2API' : 'New API'/,'the site tag is derived from the platform');
});

test('a zero downstream budget never reads as unlimited',()=>{
 const keys=page('DownstreamKeys.tsx');
 assert.match(keys,/预算 0 表示不允许任何消费，与留空（不限）不同/);
 assert.match(keys,/0 · 不允许消费/);
 assert.match(keys,/title:'消费额度'/);
 assert.match(keys,/detail\.budgetMicro===0\?'0（拒绝任何消费）'/);
});

test('route health aligns recovery wording and never promises a manual bypass',()=>{
 const health=page('RouteHealth.tsx');
 assert.match(health,/冷却已结束，等待恢复探测/);
 assert.match(health,/不会跳过恢复复测/);
 assert.doesNotMatch(health,/可手动绕过|绕过复测/);
});

test('the gateway modal prefills the upstream key number every time it opens',()=>{
 const gateway=page('TokenGateway.tsx');
 assert.match(gateway,/useState<number\|null>\(token\.upstreamId>0\?token\.upstreamId:null\)/);
 assert.match(gateway,/useEffect\(\(\)=>\{setUpstreamId\(token\.upstreamId>0\?token\.upstreamId:null\)\},\[token\.id,token\.upstreamId\]\)/,'reopening another key must prefill that key');
});
