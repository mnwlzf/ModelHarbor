import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

// 站点列表的「总余额」必须带来源说明：余额是同步快照的聚合，只给数字会让一个停滞的
// 账号看起来仍然健康。这一组断言锁住「数字 + 获取时间 + 来源账号数」三件事。
const source = (name) => readFileSync(new URL(`../src/${name}`, import.meta.url), 'utf8');

test('the sites table shows the total balance together with when it was fetched', () => {
  const sites = source('features/upstream/Sites.tsx');
  assert.match(sites, /title: '总余额'/, '站点列表必须有总余额列');
  assert.match(sites, /balanceSyncedAt/, '必须显示余额的获取时间');
  assert.match(sites, /同步于/, '时间要以「同步于 …」的形式展示');
  assert.match(sites, /formatTime\(s\.balanceSyncedAt\)/);
  assert.match(sites, /balanceAccounts/, '必须说明合计来自多少个账号');
  assert.match(sites, /个账号已同步上游余额/, '悬浮说明要写清口径');
  // 账号行也要说明余额的获取时间，否则用户在详情里又看不到来源。
  assert.match(sites, /同步于 \$\{formatTime\(a\.costSyncedAt\)\}/, '账号行必须显示同步时间');
  // 没同步过的站点不能显示 0，必须留「—」。
  assert.match(sites, /s\.balance == null[\s\S]{0,120}?—/, '未同步的余额必须显示 —');
});

test('the api contract carries the balance provenance', () => {
  const api = source('api.ts');
  assert.match(api, /balanceSyncedAt:string;balanceAccounts:number/);
});
