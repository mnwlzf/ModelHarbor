import test from 'node:test';
import assert from 'node:assert/strict';
import {keyCell,matrixTones,modelReach,siteKeyGroups,siteReach,siteReachText,unreachableReasons,KEY_COLUMN_LIMIT} from '../src/pool-matrix.ts';
import {poolTones} from '../src/pool-status.ts';

const probe=(protocol,routeState)=>({protocol,routeState,status:'pending',testedAt:'',validUntil:'',nextAt:'',errorCode:'',input:null,output:null,httpStatus:0,durationMs:0,trafficAt:'',trafficHttpStatus:0,trafficStatus:'',trafficDurationMs:0,trafficErrorCode:'',upstreamRequestId:'',upstreamClientRequestId:''});
const source=(tokenId,holds,protocols,extra={})=>({tokenId,holds,enabled:true,available:true,protocols,...extra});
const key=(tokenId,extra={})=>({tokenId,siteId:1,accountId:1,tokenName:'key-'+tokenId,siteName:'site',accountName:'account',active:true,hasKey:true,enabled:true,autoProbe:true,billingReady:true,modelCount:1,lastRefresh:'',lastError:'',...extra});
const model=(name,sources,extra={})=>({name,routeId:0,routeVersion:0,strategy:'',routeEnabled:false,state:'pending',readySources:0,holderSources:sources.filter(s=>s.holds).length,sources,...extra});

test('the matrix speaks the same three words as the rest of the pool, plus 不含',()=>{
  assert.equal(matrixTones.ready.label,poolTones.ready.label);
  assert.equal(matrixTones.unverified.label,poolTones.unverified.label);
  assert.equal(matrixTones.blocked.label,poolTones.blocked.label);
  assert.equal(matrixTones.absent.label,'不含');
});

test('a key is 可用 as soon as one protocol is ready',()=>{
  const cell=keyCell(source(1,true,[probe('chat','ready'),probe('messages','probe_failed')]),key(1));
  assert.equal(cell.tone,'ready');
  assert.equal(cell.label,'可用');
  assert.deepEqual(cell.ready,['chat']);
  assert.match(cell.detail,/Chat Completions/);
});

test('a key without evidence is 未验证 and a key with a concrete obstacle is 受阻',()=>{
  const pending=keyCell(source(1,true,[probe('chat','probe_required')]),key(1));
  assert.equal(pending.tone,'unverified');
  assert.match(pending.detail,/尚无有效探测证据/);
  const blocked=keyCell(source(1,true,[probe('chat','upstream_cooldown')]),key(1));
  assert.equal(blocked.tone,'blocked');
  assert.match(blocked.detail,/冷却/);
  // A blocked key must never fall back to the "no evidence yet" wording.
  assert.doesNotMatch(blocked.detail,/尚无有效探测证据/);
});

test('one pending protocol keeps a mixed key hopeful instead of calling it blocked',()=>{
  const cell=keyCell(source(1,true,[probe('chat','probe_failed'),probe('messages','probe_required')]),key(1));
  assert.equal(cell.tone,'unverified');
});

test('a protocol the operator did not select is not an obstacle',()=>{
  const cell=keyCell(source(1,true,[probe('chat','protocol_disabled'),probe('messages','ready')]),key(1));
  assert.equal(cell.tone,'ready');
  const only=keyCell(source(1,true,[probe('chat','protocol_disabled')]),key(1));
  assert.equal(only.tone,'blocked');
  assert.match(only.detail,/协议未选中/);
});

test('a key that does not carry the model is 不含, never a health verdict',()=>{
  const missing=keyCell(source(1,false,[],{available:false}),key(1));
  assert.equal(missing.tone,'absent');
  assert.match(missing.label,/上游未列出/);
  const excluded=keyCell(source(1,false,[],{enabled:false}),key(1));
  assert.equal(excluded.tone,'absent');
  assert.match(excluded.label,/已排除/);
  const off=keyCell(source(1,false,[]),key(1,{active:false}));
  assert.equal(off.tone,'absent');
  assert.match(off.label,/来源停用/);
  const unknown=keyCell(undefined,key(1));
  assert.equal(unknown.tone,'absent');
  assert.equal(unknown.holds,false);
});

test('"N / M Key 可用" divides by the keys that carry the model',()=>{
  const m=model('m',[source(1,true,[probe('chat','ready')]),source(2,false,[])],{readySources:1,holderSources:1});
  assert.deepEqual(modelReach(m),{reachable:true,ready:1,holders:1,percent:100});
  const none=model('n',[source(1,true,[probe('chat','probe_failed')])]);
  assert.deepEqual(modelReach(none),{reachable:false,ready:0,holders:1,percent:0});
  const orphan=model('o',[source(1,false,[])]);
  assert.equal(modelReach(orphan).holders,0);
  assert.equal(modelReach(orphan).reachable,false);
});

test('the unreachable tab explains itself per key and never double counts one key',()=>{
  const sources=new Map([[1,key(1)],[2,key(2)],[3,key(3,{active:false})]]);
  const m=model('m',[
    source(1,true,[probe('chat','probe_failed'),probe('messages','probe_failed')]),
    source(2,true,[probe('chat','probe_failed')]),
    source(3,false,[]),
  ]);
  const reasons=unreachableReasons(m,sources);
  assert.deepEqual(reasons.map(r=>[r.code,r.count]),[['probe_failed',2],['source_disabled',1]]);
  assert.equal(reasons[0].tone,'blocked');
  assert.equal(reasons[1].tone,'absent');
  assert.match(reasons[0].label,/探测失败/);
});

test('key columns keep the API order and group by site',()=>{
  const groups=siteKeyGroups([key(1,{siteId:10,siteName:'A'}),key(2,{siteId:10,siteName:'A'}),key(3,{siteId:20,siteName:'B'})]);
  assert.equal(groups.length,2);
  assert.deepEqual(groups.map(g=>g.keys.map(k=>k.tokenId)),[[1,2],[3]]);
  assert.deepEqual(groups.map(g=>g.siteName),['A','B']);
});

test('a collapsed site column divides by the keys that carry the model',()=>{
  const m=model('m',[
    source(1,true,[probe('chat','ready')]),
    source(2,true,[probe('chat','probe_required')]),
    source(3,true,[probe('chat','upstream_cooldown')]),
    source(4,false,[]),
  ],{readySources:1,holderSources:3});
  const reach=siteReach(m,[key(1),key(2),key(3),key(4)]);
  assert.deepEqual(reach,{ready:1,unverified:1,blocked:1,absent:1,total:3,holders:3,keys:4});
  assert.equal(reach.ready+reach.unverified+reach.blocked,reach.total,'分母只数提供该模型的 Key');
  assert.match(siteReachText('主力站 A',reach),/主力站 A：1 可用 · 1 未验证 · 1 受阻（共 3 把 Key 提供该模型 · 另有 1 把 Key 不含此模型或已停用）/);
  // A key the model has no row for is 不含, never silently dropped from the count.
  const missing=siteReach(m,[key(9)]);
  assert.deepEqual(missing,{ready:0,unverified:0,blocked:0,absent:1,total:0,holders:0,keys:1});
});

test('the per-key columns open by default only while the key count stays readable',()=>{
  assert.equal(KEY_COLUMN_LIMIT,12);
});
