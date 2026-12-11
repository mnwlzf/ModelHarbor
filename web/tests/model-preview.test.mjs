import test from 'node:test';
import assert from 'node:assert/strict';
import {catalogNames, diffPreview, evaluateCatalog, evaluateNames, previewReasonText} from '../src/model-preview.ts';

// 目录快照：每个模型覆盖一种「不可见原因」，来源分属两个站点。
const source = (tokenId, accountId, siteId, overrides = {}) => ({tokenId, accountId, siteId, tokenName: 'k' + tokenId, accountName: 'a' + accountId, siteName: 's' + siteId, enabled: true, hasKey: true, modelEnabled: true, modelAvailable: true, billingValid: true, effectiveRate: null, protocols: ['chat'], streaming: true, ...overrides});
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

test('the draft rate window hides sources whose rate is unconfirmed or outside it, exactly like the server', () => {
  const rates = {version: 7, models: [
    {name: 'confirmed', routeId: 1, enabled: true, sources: [source(10, 4, 3, {effectiveRate: 0.14})]},
    {name: 'unconfirmed', routeId: 2, enabled: true, sources: [source(11, 5, 3)]},
    {name: 'too-cheap', routeId: 3, enabled: true, sources: [source(12, 6, 3, {effectiveRate: 0.05})]},
  ]};
  // 不设窗口时倍率未确认的来源照样可用（后端 rateWithin 同样只在设了窗口时才要求确认）。
  assert.deepEqual(evaluateCatalog(rates, nothing, null).visible.map(model => model.name), ['confirmed', 'unconfirmed', 'too-cheap']);
  const windowed = evaluateCatalog(rates, nothing, null, {minRate: 0.1, maxRate: 0.2});
  assert.deepEqual(windowed.visible.map(model => model.name), ['confirmed']);
  assert.equal(reasons(windowed)['unconfirmed'], 'rate_out_of_range', '倍率未确认不等于在范围内');
  assert.equal(reasons(windowed)['too-cheap'], 'rate_out_of_range');
  // 边界含等号：后端只有严格小于下限、严格大于上限才算超范围。
  assert.equal(evaluateCatalog(rates, nothing, null, {minRate: 0.14}).count.visible, 1);
  assert.equal(evaluateCatalog(rates, nothing, null, {maxRate: 0.14}).count.visible, 2);
});

test('a source that declares no protocol the gateway can carry is not usable', () => {
  const mixed = {version: 7, models: [
    {name: 'chat-only', routeId: 1, enabled: true, sources: [source(10, 4, 3, {protocols: ['chat']})]},
    {name: 'gemini-only', routeId: 2, enabled: true, sources: [source(11, 5, 3, {protocols: ['gemini']})]},
    {name: 'no-settings', routeId: 3, enabled: true, sources: [source(12, 6, 3, {protocols: []})]},
    {name: 'foreign-protocol', routeId: 4, enabled: true, sources: [source(13, 7, 3, {protocols: ['grpc']})]},
    {name: 'mixed', routeId: 5, enabled: true, sources: [source(14, 8, 3, {protocols: ['grpc', 'responses']})]},
  ]};
  const preview = evaluateCatalog(mixed, nothing, null);
  assert.deepEqual(preview.visible.map(model => model.name), ['chat-only', 'gemini-only', 'mixed']);
  assert.equal(reasons(preview)['no-settings'], 'protocol_unsupported');
  assert.equal(reasons(preview)['foreign-protocol'], 'protocol_unsupported');
});

test('the hidden reason names the furthest check any source reached', () => {
  const models = {version: 7, models: [
    {name: 'rate-and-billing', routeId: 1, enabled: true, sources: [source(10, 4, 3, {billingValid: false}), source(11, 5, 3, {effectiveRate: 5})]},
    {name: 'disabled-and-missing', routeId: 2, enabled: true, sources: [source(12, 6, 3, {enabled: false}), source(13, 7, 3, {modelAvailable: false})]},
  ]};
  const preview = evaluateCatalog(models, nothing, null, {minRate: 6});
  // 一条卡在计费、一条卡在倍率：报走得最远的那一步，而不是笼统的「没有可用来源」。
  assert.equal(reasons(preview)['rate-and-billing'], 'rate_out_of_range');
  assert.equal(reasons(preview)['disabled-and-missing'], 'model_unavailable');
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
  // 只有一边认为可见时带上另一边的原因：服务端为什么藏了本地认为可见的模型。
  const oneSided = diffPreview(local, {version: 7, visible: [], hidden: [{name: 'deepseek-v4-pro', reason: 'rate_out_of_range'}, {name: 'gpt-6', reason: 'model_disabled'}, {name: 'qwen-72', reason: 'billing_invalid'}, {name: 'claude-x', reason: 'model_unavailable'}, {name: 'glm-5', reason: 'no_enabled_source'}]});
  assert.deepEqual(oneSided.onlyLocal, ['deepseek-v4-pro']);
  assert.deepEqual(oneSided.onlyLocalReasons, [{name: 'deepseek-v4-pro', reason: 'rate_out_of_range'}]);
  assert.deepEqual(different.onlyServerReasons, [{name: 'glm-5', reason: 'no_enabled_source'}]);
  assert.equal(oneSided.localTotal, 5);
  assert.equal(oneSided.serverTotal, 5);
  // 服务端目录里根本没有这个模型（路由没有可用渠道）时原因缺省，由 totalMismatch 说明。
  const gone = diffPreview(local, {version: 8, visible: [], hidden: [{name: 'gpt-6', reason: 'model_disabled'}, {name: 'qwen-72', reason: 'billing_invalid'}, {name: 'claude-x', reason: 'model_unavailable'}, {name: 'glm-5', reason: 'no_enabled_source'}]});
  assert.deepEqual(gone.onlyLocalReasons, [{name: 'deepseek-v4-pro', reason: undefined}]);
  assert.equal(gone.countMismatch, true);
  assert.equal(gone.totalMismatch, true);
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
