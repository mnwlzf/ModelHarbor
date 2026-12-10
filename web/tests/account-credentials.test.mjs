import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

const page=name=>readFileSync(new URL(`../src/pages/${name}`,import.meta.url),'utf8');
const src=name=>readFileSync(new URL(`../src/${name}`,import.meta.url),'utf8');

// 上游签发的是一整套凭证：同步与设置页必须一次提交 Access Token 与 Refresh Token，
// 并把接口回报的 Refresh Token 去向说给操作员听，而不是只换一个 Access Token。
test('the sync settings page updates the whole credential set in one submit',()=>{
  const management=page('AccountManagement.tsx');
  assert.match(management,/refreshToken:v\.refreshToken\?\.trim\(\)\|\|undefined/,'the refresh token is submitted together with the access token');
  assert.match(management,/name="refreshToken"/,'the form asks for the refresh token next to the access token');
  assert.match(management,/result\.refreshToken==='stored'/,'the wording follows what the server did');
  assert.match(management,/旧 Refresh Token 已清除/,'dropping the old refresh token is reported, never silent');
  assert.match(management,/Access Token \+ Refresh Token/,'the page says the credential is a set');
  assert.match(management,/const dropsRenewal=sub2api&&!!newAccess\.trim\(\)&&!newRefresh\.trim\(\)/,'submitting the access token alone is detected');
  assert.match(management,/<Popconfirm title="只更新 Access Token？"/,'dropping the old refresh token asks first');
});

// 如何获取 Refresh Token 的小字说明只有一份，四处入口共用，任何一处都不能漏。
test('every place that asks for a refresh token says how to obtain it',()=>{
  assert.match(src('credential-help.tsx'),/localStorage\.getItem\('refresh_token'\)/);
  for(const name of ['AccountManagement.tsx','SessionSettings.tsx','Sub2APIAccountEditor.tsx','BillingPanel.tsx']){
    const source=page(name);
    assert.match(source,/refreshTokenHelp/,`${name} must use the shared help text`);
    assert.doesNotMatch(source,/localStorage\.getItem/,`${name} must not keep its own copy`);
  }
  assert.match(src('style.css'),/\.account-credential-form \.ant-form-item-extra\{font-size:12px/,'the help text stays small');
});

// 页面顺序：概况与同步入口在最上面，凭证与续期其次，只读快照放最后；同步不可用要说明原因。
test('the page leads with the sync entry and explains a disabled one',()=>{
  const management=page('AccountManagement.tsx');
  const order=['account-sync-head','title="管理凭证 · 整套更新"','title="本地同步设置"','title="上游用户与消费快照（只读）"'].map(mark=>management.indexOf(mark));
  assert.ok(order.every(mark=>mark>0),'every section exists');
  assert.deepEqual(order,[...order].sort((a,b)=>a-b),'sections appear top to bottom');
  assert.match(management,/const syncBlocked=/);
  assert.match(management,/disabled=\{!!syncBlocked\}/);
  assert.match(management,/title=\{syncBlocked\|\|/);
});
