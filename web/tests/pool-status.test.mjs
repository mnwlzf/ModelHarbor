import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {poolModelState,poolState,poolStateCodes,poolTones} from '../src/pool-status.ts';

const tones=new Set(['ready','unverified','blocked']);
const page=name=>readFileSync(new URL(`../src/pages/${name}`,import.meta.url),'utf8');

test('every backend source state maps to one of the three shared states',()=>{
 assert.ok(poolStateCodes.length>=20,'the mapping must cover every backend routeState');
 for(const code of poolStateCodes){
  const state=poolState(code);
  assert.ok(tones.has(state.tone),`${code} must use one of the three tones`);
  assert.equal(state.color,poolTones[state.tone].color,`${code} shares its tone colour`);
  assert.match(state.label,/^(可用|未验证|受阻)（[^）]+）$/,`${code} reads as a tone plus a Chinese reason`);
  assert.ok(!state.label.includes(code),`${code} must never leak as a raw English key`);
 }
});

test('billing, cooldown, recovery and expiry keys carry a specific Chinese reason',()=>{
 for(const [code,tone,text] of [
  ['billing_required','unverified','余额计费'],
  ['upstream_cooldown','blocked','冷却'],
  ['upstream_recovery_pending','unverified','冷却已结束'],
  ['upstream_status_expired','unverified','快照已过期'],
  ['source_disabled','blocked','已停用'],
  ['model_missing','blocked','未列出'],
 ]){
  const state=poolState(code);
  assert.equal(state.tone,tone,`${code} tone`);
  assert.ok(state.label.includes(text),`${code} -> ${state.label}`);
 }
});

test('an unknown or missing state is unverified, never raw English',()=>{
 assert.equal(poolState('mystery_state').label,'未验证（状态待确认）');
 assert.equal(poolState(undefined).label,'未验证（状态待确认）');
 assert.equal(poolState(null).toneLabel,'未验证');
});

test('model summaries use the same three words',()=>{
 assert.equal(poolModelState('ready').toneLabel,'可用');
 assert.equal(poolModelState('pending').toneLabel,'未验证');
 assert.equal(poolModelState('blocked').toneLabel,'受阻');
 assert.equal(poolModelState('retired').toneLabel,'未验证','a model without sources has no evidence, not a healthy state');
 assert.equal(poolModelState('conflict').tone,'blocked');
 assert.equal(poolModelState('failed').tone,'blocked');
 assert.equal(poolModelState('unknown_model_state').toneLabel,'未验证');
});

test('subscription and unverified billing modes are blocked, not merely unverified',()=>{
 // Both codes mean "we know why this key cannot take traffic"; rendering them as
 // unverified would hide the reason behind a vague "状态待确认".
 for(const [code,text] of [['subscription_not_supported','订阅 Key 暂不参与'],['billing_mode_unverified','计费类型未核验']]){
  const state=poolState(code);
  assert.equal(state.tone,'blocked',`${code} is blocked`);
  assert.ok(state.label.includes(text),`${code} -> ${state.label}`);
 }
 // One cause, one wording: api.ts already ships these two labels.
 const api=readFileSync(new URL('../src/api.ts',import.meta.url),'utf8');
 assert.match(api,/subscription_not_supported:'订阅 Key 暂不参与'/);
 assert.match(api,/billing_mode_unverified:'计费类型未核验'/);
});

test('a blocked key never falls back to the probe-required wording',()=>{
  // The matrix cell and the detail table must both render the concrete reason;
  // pool-matrix.test.mjs covers the behaviour, this guards the wiring.
  const detail=page('ModelPoolDetail.tsx');
  assert.match(detail,/poolState\(probe\.routeState\)/,'protocol state must go through the shared taxonomy');
  assert.doesNotMatch(detail,/reasonText\(probe\.routeState\)/);
});

test('the pool pages read the shared taxonomy and keep no private wording',()=>{
  const detail=page('ModelPoolDetail.tsx');const matrix=page('ModelPoolMatrix.tsx');const pool=page('ModelPool.tsx');const routing=page('Routing.tsx');
  for(const [name,text] of [['ModelPoolDetail',detail],['ModelPoolMatrix',matrix],['ModelPool',pool]]){
   assert.match(text,/from '\.\.\/pool-status(\.ts)?'/,`${name} imports the shared taxonomy`);
  }
  assert.doesNotMatch(matrix,/sourceStates|blockedStates|probeTagColor|有可用通道|待验证|无来源/);
  assert.doesNotMatch(pool,/const states:Record<string,string>/,'the private label map must be gone');
  assert.doesNotMatch(pool,/states\[v\]\|\|reasonText\(v\)/,'an unknown state must not fall back to the raw key');
  assert.match(routing,/matrixLegend/,'the routing legend comes from the matrix taxonomy');
});
