import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {limitText} from '../src/limits.ts';

const source = name => readFileSync(new URL(`../src/${name}`, import.meta.url), 'utf8');

test('limit labels distinguish unrestricted, configured, and absent upstream limits', () => {
 assert.equal(limitText(0), '无限制');
 assert.equal(limitText(60), '60');
 assert.equal(limitText(4), '4');
 assert.equal(limitText(null), '未提供');
 assert.equal(limitText(undefined), '未提供');
});

test('downstream credentials scope models without re-binding routes or authorizing the model pool', () => {
 const keys = source('pages/DownstreamKeys.tsx');
 // 旧护栏保留：分发 Key 不能回到「绑定 routeIds」或「授权自动模型池」的老设计。
 for (const text of [keys, source('pages/RouteRuntimePreview.tsx'), source('api.ts')]) {
  assert.doesNotMatch(text, /routeIds|followModelPool/);
 }
 // 「允许的模型」只把已启用路由的名称当作可选模型（路由名即模型名）；读 /routes 不是路由绑定。
 assert.match(keys, /api<Route\[\]>\('\/routes'\)/);
 assert.match(keys, /filter\(r=>r\.enabled\)\.map\(r=>r\.name\)/);
 assert.match(keys, /请求时动态选择上游 Key/);
 assert.match(keys, /所有限制取交集/);
 assert.match(keys, /模型范围留空表示不限模型/);
 // 签发抽屉：models 多选，默认空数组（空数组 = 不限制模型）。
 const control = keys.match(/<Form\.Item[^>]*name="models"[^>]*>.*?<\/Form\.Item>/)?.[0];
 assert.ok(control, 'models form control exists');
 assert.match(control, /<Select mode="multiple"/);
 assert.match(control, /placeholder="留空表示不限制模型"/);
 assert.match(keys, /models:\[\]/);
 // 详情抽屉：有值给 Tag 列表，空值明确说「未限制模型」。
 assert.match(keys, /未限制模型/);
 // 契约：KeyPolicy 带 models:string[]，创建请求原样透传该字段。
 assert.match(source('api.ts'), /export type KeyPolicy = \{[^}]*models:string\[\]/);
});

test('all editable RPM and concurrency controls accept integer zero and explain it', () => {
 for (const [file, names] of [
  ['pages/DownstreamKeys.tsx', ['maxRpm', 'maxInflight']],
  ['pages/TokenGateway.tsx', ['maxAccountInflight', 'maxKeyInflight']],
 ]) {
  const text = source(file);
  for (const name of names) {
   const control = text.match(new RegExp(`<Form.Item[^>]*name="${name}"[^>]*>.*?</Form.Item>`))?.[0];
   assert.ok(control, `${name} form control exists`);
   assert.match(control, /extra="0 表示无限制"/);
   assert.match(control, /<InputNumber min=\{0\}[^>]*precision=\{0\}/);
  }
 }
});

test('downstream and upstream snapshots use the shared explicit limit labels', () => {
 const keys = source('pages/DownstreamKeys.tsx');
 for (const field of ['v.maxRpm', 'v.maxInflight', 'detail.maxRpm', 'detail.maxInflight']) {
  assert.ok(keys.includes(`limitText(${field})`));
 }
 const account = source('pages/AccountManagement.tsx');
 for (const field of ['s.profile.concurrency', 's.profile.rpmLimit', 'g.rpmLimit']) {
  assert.ok(account.includes(`limitText(${field})`));
 }
 assert.match(source('pages/TokenGateway.tsx'), /最小正数，0 不增加限制，全部为 0 时账号无限制/);
});

test('newly discovered models are enabled by default without obsolete opt-in controls', () => {
 const models = source('pages/TokenModels.tsx');
 const pool = source('pages/ModelPool.tsx');
 assert.doesNotMatch(models, /allowNew|setAllowNew|\bCheckbox\b|默认新模型待启用/);
 assert.doesNotMatch(pool, /name="enableNew"/);
 assert.match(models, /新发现模型默认启用/);
 assert.match(models, /手动禁用是本 Key 的持久化排除策略，刷新不会重新启用/);
 assert.match(pool, /新发现模型默认启用/);
 assert.match(pool, /只有开启自动维护与真实探测/);
 assert.match(pool, /JSON.stringify\(v\)/);
});
