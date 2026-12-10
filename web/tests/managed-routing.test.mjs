import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync,existsSync} from 'node:fs';
import {managedRouteDraft,managedRouteUpdate} from '../src/managed-routing.ts';

const route={id:3,managed:true,version:8,name:'model',strategy:'priority',enabled:true,channels:[{id:11,position:1,priority:10,disabled:false,tokenId:2,upstreamModel:'model'},{id:12,position:0,priority:0,disabled:true,tokenId:4,upstreamModel:'model'}]};
test('automatic candidate drafts preserve IDs and server position',()=>{
 assert.deepEqual(managedRouteDraft(route),[{channelId:12,priority:0,disabled:true},{channelId:11,priority:10,disabled:false}]);
});
test('updates send only management fields, preserving explicit order and version',()=>{
 const channels=managedRouteDraft(route).reverse();channels[0].disabled=true;channels[0].priority=4;
 assert.deepEqual(managedRouteUpdate(route,channels),{version:8,strategy:'priority',enabled:true,channels:[{channelId:11,priority:4,disabled:true},{channelId:12,priority:0,disabled:true}]});
});
test('candidate replacement, deletion, duplication and invalid priorities are rejected',()=>{
 const channels=managedRouteDraft(route);
 for(const invalid of [channels.slice(1),[channels[0],channels[0]],[channels[0],{...channels[1],channelId:99}],[channels[0],{...channels[1],priority:-1}],[channels[0],{...channels[1],priority:1.2}],[channels[0],{...channels[1],priority:10001}]])assert.throws(()=>managedRouteUpdate(route,invalid));
 assert.throws(()=>managedRouteUpdate({...route,managed:false},channels));
});
test('empty automatic pools remain maintainable',()=>assert.deepEqual(managedRouteUpdate({...route,channels:[]},[]).channels,[]));
test('model pool key count only counts keys that carry the model',()=>{
  const matrix=readFileSync(new URL('../src/features/routing/ModelPoolMatrix.tsx',import.meta.url),'utf8');
  const detail=readFileSync(new URL('../src/features/routing/ModelPoolDetail.tsx',import.meta.url),'utf8');
  // "N / M Key 可用" must divide by the keys that hold the model, never by every
  // source row the model ever had.
  assert.match(matrix,/const reach\s*=\s*modelReach\(model\)/);
  assert.match(matrix,/<em>\/ \{reach\.holders\}<\/em>/);
  assert.doesNotMatch(matrix,/readySources\/model\.sources\.length/);
  assert.match(detail,/is-excluded/);
  const api=readFileSync(new URL('../src/api.ts',import.meta.url),'utf8');
  assert.match(api,/holderSources:number/);
  assert.match(api,/holds:boolean/);
});
test('routing exposes automatic maintenance only, deletion is versioned, health reset remains',()=>{
 const source=readFileSync(new URL('../src/features/routing/Routing.tsx',import.meta.url),'utf8');
 assert.doesNotMatch(source,/ManualRouting|人工路由|key:'manual'/);
 assert.match(source,/method:'DELETE',body:JSON.stringify\(\{version:route.version\}\)/);
 assert.match(source,/<ManagedRouteChannels/);assert.match(source,/<RouteHealth/);
 assert.match(source,/destroyOnHidden items/);
 assert.equal(existsSync(new URL('../src/pages/ManualRouting.tsx',import.meta.url)),false);
 assert.equal(existsSync(new URL('../src/pages/RouteEditor.tsx',import.meta.url)),false);
 const gateway=readFileSync(new URL('../src/features/routing/RouteGateway.tsx',import.meta.url),'utf8');
 assert.match(gateway,/disabled=\{route.managed\}/);
});
