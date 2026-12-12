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
 const keys = source('features/routing/DownstreamKeys.tsx');
 // 旧护栏保留：分发 Key 不能回到「绑定 routeIds」或「授权自动模型池」的老设计。
 for (const text of [keys, source('features/routing/RouteRuntimePreview.tsx'), source('api.ts')]) {
  assert.doesNotMatch(text, /routeIds|followModelPool/);
 }
 // 模型候选来自 /model-catalog；该接口未上线时用已启用路由名做降级清单，读 /routes 不是路由绑定。
 assert.match(keys, /api<ModelCatalog>\('\/model-catalog'\)/);
 assert.match(keys, /api<Route\[\]>\('\/routes'\)/);
 assert.match(keys, /filter\(r=>r\.enabled\)\.map\(r=>r\.name\)/);
 assert.match(keys, /请求时动态选择上游 Key/);
 assert.match(keys, /来源三级之间取并集/);
 // 模型范围从「精确名多选」升级成模式化规则：all/allow 二选一 + allow/exclude + 本地实时预览。
 const editor = source('components/ModelScopeEditor.tsx');
 assert.match(editor, /全部模型/);
 assert.match(editor, /仅指定/);
 assert.match(editor, /排除（优先于允许）/);
 assert.match(editor, /命中/);
 assert.match(editor, /本地实时预览/);
 assert.match(editor, /用服务端校验/);
 assert.match(editor, /以服务端为准/);
 // 规则语法写在控件旁边，并能当场试算——运营不用猜 `re:` 到底认什么。
 assert.match(editor, /看看支持哪些写法/);
 assert.match(editor, /试算：输入一个模型名/);
 assert.match(editor, /explainMatch/);
 assert.match(editor, /PATTERN_SYNTAX_HINT/);
 assert.match(editor, /zeroHitHint/);
 assert.match(keys, /<ModelScopeEditor/);
 assert.match(keys, /本地预览看到/);
 // 来源选择是三级树：勾父级只落库父级 ID，且能展开成显式 Key 列表。
 const picker = source('components/SourceTreePicker.tsx');
 assert.match(picker, /勾站点 = 该站点下所有账号（含以后新增）/);
 assert.match(picker, /checkedToSelection/);
 assert.match(picker, /展开为显式列表/);
 assert.match(keys, /<SourceTreePicker/);
 // 契约：KeyPolicy 仍带 models:string[]（兼容旧后端），并新增 scope 与 version；
 // 签发请求同时带上 models（字面量规则的兼容副本）和 scope。
 assert.match(source('api.ts'), /export type KeyPolicy = \{[^}]*models:string\[\]/);
 assert.match(source('api.ts'), /scope\?:ModelScope\|null/);
 assert.match(keys, /models:legacyModels\(finalScope\)/);
 assert.match(keys, /scope:finalScope/);
});

test('the local model preview follows the draft rate window and explains one-sided differences', () => {
  const keys = source('features/routing/DownstreamKeys.tsx');
  const editor = source('components/ModelScopeEditor.tsx');
  // 倍率窗口是表单字段：必须订阅后传给本地求值，否则本地会多算「倍率未确认 / 超范围」的模型。
  assert.match(keys, /Form\.useWatch\('minRate',form\)/);
  assert.match(keys, /Form\.useWatch\('maxRate',form\)/);
  assert.match(keys, /minRate=\{minRate\} maxRate=\{maxRate\}/);
  assert.match(editor, /evaluateCatalog\(catalog,selection,scope,\{minRate,maxRate\}\)/);
  // 差异明细带上另一边的原因；目录总数不一致的提醒不能再被「数量不一致」盖住。
  assert.match(editor, /side\(diff\.onlyLocalReasons,'服务端','服务端目录里没有这个模型'\)/);
  assert.doesNotMatch(editor, /!diff\.countMismatch && diff\.totalMismatch/);
});

test('all editable RPM and concurrency controls accept integer zero and explain it', () => {
 for (const [file, names] of [
  ['features/routing/DownstreamKeys.tsx', ['maxRpm', 'maxInflight']],
  ['features/upstream/TokenGateway.tsx', ['maxAccountInflight', 'maxKeyInflight']],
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

test('a newly issued key starts with no RPM or concurrency limit', () => {
  const keys = source('features/routing/DownstreamKeys.tsx');
  // 默认不限：0 在后端就是「不限制」，下游工具的用量事先估不准，限额由运营显式填写。
  assert.match(keys, /maxRpm:0,maxInflight:0/);
  assert.doesNotMatch(keys, /maxRpm:60|maxInflight:4/);
});

test('downstream and upstream snapshots use the shared explicit limit labels', () => {
 const keys = source('features/routing/DownstreamKeys.tsx');
 for (const field of ['v.maxRpm', 'v.maxInflight', 'detail.maxRpm', 'detail.maxInflight']) {
  assert.ok(keys.includes(`limitText(${field})`));
 }
 const account = source('features/upstream/AccountManagement.tsx');
 for (const field of ['s.profile.concurrency', 's.profile.rpmLimit', 'g.rpmLimit']) {
  assert.ok(account.includes(`limitText(${field})`));
 }
 assert.match(source('features/upstream/TokenGateway.tsx'), /最小正数，0 不增加限制，全部为 0 时账号无限制/);
});

test('newly discovered models are enabled by default without obsolete opt-in controls', () => {
 const models = source('features/upstream/TokenModels.tsx');
 const pool = source('features/upstream/ModelPool.tsx');
 assert.doesNotMatch(models, /allowNew|setAllowNew|\bCheckbox\b|默认新模型待启用/);
 assert.doesNotMatch(pool, /name="enableNew"/);
 assert.match(models, /新发现模型默认启用/);
 assert.match(models, /手动禁用是本 Key 的持久化排除策略，刷新不会重新启用/);
 assert.match(pool, /新发现模型默认启用/);
 assert.match(pool, /只有开启自动维护与真实探测/);
 assert.match(pool, /JSON.stringify\(v\)/);
});
