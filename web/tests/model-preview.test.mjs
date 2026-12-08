import test from 'node:test';
import assert from 'node:assert/strict';
import {catalogNames, diffPreview, evaluateCatalog, evaluateNames, previewReasonText} from '../src/model-preview.ts';

// 目录快照：每个模型覆盖一种「不可见原因」，来源分属两个站点。
const source = (tokenId, accountId, siteId, overrides = {}) => ({tokenId, accountId, siteId, tokenName: 'k' + tokenId, accountName: 'a' + accountId, siteName: 's' + siteId, enabled: true, hasKey: true, modelEnabled: true, modelAvailable: true, billingValid: true, effectiveRate: null, streaming: true, ...overrides});
const catalog = {version: 7, builtAt: '2026-01-01T00:00:00Z', models: [
  {name: 'deepseek-v4-pro', routeId: 24, enabled: true, sources: [source(10, 4, 3), source(14, 8, 7, {streaming: false})]},
  {name: 'gpt-6', routeId: 0, enabled: false, sources: [source(10, 4, 3)]},
  {name: 'qwen-72', routeId: 30, enabled: true, sources: [source(10, 4, 3, {billingValid: false})]},
  {name: 'claude-x', routeId: 31, enabled: true, sources: []},
  {name: 'glm-5', routeId: 32, enabled: true, sources: [source(11, 5, 3, {enabled: false})]},
]};
const names = catalogNames(catalog);
const nothing = {siteIds: [], accountIds: [], tokenIds: []};
const reasons = preview => Object.fromEntries(preview.hidden.map(model => [model.name, model.reason]));

test('no restriction keeps every model whose sources are usable', () => {
  const preview = evaluateCatalog(catalog, nothing, null);
  assert.deepEqual(preview.visible.map(model => model.name), ['deepseek-v4-pro']);
  // 每条不可见原因都要落到固定的原因码上，且顺序与判定链一致：路由/模型启用优先于授权。
  assert.deepEqual(reasons(preview), {'gpt-6': 'model_disabled', 'qwen-72': 'billing_invalid', 'claude-x': 'model_unavailable', 'glm-5': 'no_enabled_source'});
  assert.deepEqual(preview.count, {visible: 1, hidden: 4, total: 5});
  assert.equal(preview.degraded, false);
  assert.deepEqual(preview.visible[0].tokens, [10, 14]);
  assert.equal(preview.visible[0].streaming, true);
});

test('the model rule is applied after the model-level switch', () => {
  const scoped = evaluateCatalog(catalog, nothing, {mode: 'allow', allow: ['gpt-*']});
  // gpt-6 本身停用，所以报「模型已停用」而不是「不在授权范围」。
  assert.deepEqual(reasons(scoped), {'gpt-6': 'model_disabled', 'qwen-72': 'model_disallowed', 'claude-x': 'model_disallowed', 'glm-5': 'model_disallowed', 'deepseek-v4-pro': 'model_disallowed'});
  assert.equal(scoped.count.visible, 0);
  const excluded = evaluateCatalog(catalog, nothing, {mode: 'all', exclude: ['deepseek-*']});
  assert.equal(reasons(excluded)['deepseek-v4-pro'], 'model_disallowed');
});

test('the source selection narrows tokens, streaming, and the visible list', () => {
  const byToken = evaluateCatalog(catalog, {siteIds: [], accountIds: [], tokenIds: [14]}, null);
  assert.deepEqual(byToken.visible.map(model => model.name), ['deepseek-v4-pro']);
  assert.deepEqual(byToken.visible[0].tokens, [14]);
  assert.equal(byToken.visible[0].streaming, false, 'only the non-streaming source is selected');
  // qwen-72 的唯一来源没被选中，与「来源都在但都不可用」是两种原因。
  assert.equal(reasons(byToken)['qwen-72'], 'no_enabled_source');
  const bySite = evaluateCatalog(catalog, {siteIds: [3], accountIds: [], tokenIds: []}, null);
  assert.deepEqual(bySite.visible[0].tokens, [10]);
  const byAccount = evaluateCatalog(catalog, {siteIds: [], accountIds: [8], tokenIds: []}, null);
  assert.deepEqual(byAccount.visible[0].tokens, [14]);
  // 选了一个没有任何模型的站点：全部隐藏，但仍然能看出原因。
  const nowhere = evaluateCatalog(catalog, {siteIds: [99], accountIds: [], tokenIds: []}, null);
  assert.deepEqual(nowhere.visible, []);
  assert.equal(reasons(nowhere)['deepseek-v4-pro'], 'no_enabled_source');
  // 三层取并集：站点 3 + 站点 7 下的账号 8 是两个独立分支，两边都生效。
  const crossed = evaluateCatalog(catalog, {siteIds: [3], accountIds: [8], tokenIds: []}, null);
  assert.deepEqual(crossed.visible.map(model => model.name), ['deepseek-v4-pro']);
  assert.deepEqual(crossed.visible[0].tokens, [10, 14]);
  const crossedToken = evaluateCatalog(catalog, {siteIds: [3], accountIds: [], tokenIds: [14]}, null);
  assert.deepEqual(crossedToken.visible[0].tokens, [10, 14]);
});

test('a missing catalog degrades to name-only evaluation and says so', () => {
  const degraded = evaluateNames(['deepseek-v4-pro', 'qwen-72'], {mode: 'allow', allow: ['deepseek-*']});
  assert.equal(degraded.degraded, true);
  assert.deepEqual(degraded.visible.map(model => model.name), ['deepseek-v4-pro']);
  assert.deepEqual(reasons(degraded), {'qwen-72': 'model_disallowed'});
  assert.deepEqual(degraded.count, {visible: 1, hidden: 1, total: 2});
  assert.deepEqual(evaluateCatalog(null, nothing, null).count, {visible: 0, hidden: 0, total: 0});
});

test('the server preview wins, and differences are spelled out', () => {
  const local = evaluateCatalog(catalog, nothing, null);
  assert.equal(diffPreview(local, null), null);
  const same = diffPreview(local, {version: 7, visible: [{name: 'deepseek-v4-pro', routeId: 24}], hidden: [{name: 'gpt-6', reason: 'model_disabled'}, {name: 'qwen-72', reason: 'billing_invalid'}, {name: 'claude-x', reason: 'model_unavailable'}, {name: 'glm-5', reason: 'no_enabled_source'}]});
  assert.equal(same.countMismatch, false);
  assert.equal(same.totalMismatch, false);
  assert.deepEqual(same.onlyLocal, []);
  assert.deepEqual(same.onlyServer, []);
  assert.deepEqual(same.reasonChanges, []);
  // 目录快照过期（服务端只认 4 个模型）只报 totalMismatch，不冒充可见数量不一致。
  const stale = diffPreview(local, {version: 8, visible: [{name: 'deepseek-v4-pro', routeId: 24}], hidden: [{name: 'gpt-6', reason: 'model_disabled'}, {name: 'qwen-72', reason: 'billing_invalid'}, {name: 'claude-x', reason: 'model_unavailable'}]});
  assert.equal(stale.countMismatch, false);
  assert.equal(stale.totalMismatch, true);
  const different = diffPreview(local, {version: 7, visible: [{name: 'deepseek-v4-pro', routeId: 24}, {name: 'glm-5', routeId: 32}], hidden: [{name: 'gpt-6', reason: 'model_disabled'}, {name: 'qwen-72', reason: 'rate_out_of_range'}, {name: 'claude-x', reason: 'model_unavailable'}]});
  assert.deepEqual(different.onlyServer, ['glm-5']);
  assert.deepEqual(different.reasonChanges, [{name: 'qwen-72', local: 'billing_invalid', server: 'rate_out_of_range'}]);
  assert.equal(different.localVisible, 1);
  assert.equal(different.serverVisible, 2);
});

test('preview reason codes all have Chinese copy', () => {
  for (const code of ['key_disabled', 'key_expired', 'route_disabled', 'model_disallowed', 'no_enabled_source', 'model_disabled', 'model_unavailable', 'billing_invalid', 'rate_out_of_range', 'protocol_unsupported']) {
    assert.notEqual(previewReasonText(code), code, code + ' must not fall through to the raw identifier');
  }
  assert.equal(previewReasonText('no_enabled_source'), '没有可用的上游来源');
  assert.equal(previewReasonText(''), '未知原因');
  assert.equal(previewReasonText('brand_new_code'), 'brand_new_code');
});

test('catalogNames stays in catalog order', () => {
  assert.deepEqual(names, ['deepseek-v4-pro', 'gpt-6', 'qwen-72', 'claude-x', 'glm-5']);
  assert.deepEqual(catalogNames(null), []);
});
