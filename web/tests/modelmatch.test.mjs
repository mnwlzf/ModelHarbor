import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {checkPattern, explainMatch, matchCount, normalizeScope, patternKind, policyAllowsModel, regexGlobHint, scopeAllows, summarizeScope, zeroHitHint} from '../src/modelmatch.ts';

// 与 Go 测试共用的一份清单：服务端 RE2 拒绝的写法，前端必须同样判错。
const syntax = JSON.parse(readFileSync(new URL('../../internal/domain/testdata/regexp-syntax.json', import.meta.url), 'utf8'));

test('exact names and globs are anchored at both ends, so a bare name never widens to a prefix', () => {
  const scope = {mode: 'allow', allow: ['deepseek']};
  assert.equal(scopeAllows(scope, 'deepseek'), true);
  assert.equal(scopeAllows(scope, 'deepseek-v4-pro'), false, '`deepseek` must not authorize `deepseek-v4-pro`');
  assert.equal(scopeAllows({mode: 'allow', allow: ['deepseek-v4-pro']}, 'deepseek'), false);
  // 锚定同样作用于排除规则：排除 `gpt-6` 不会顺手排掉 `gpt-6-mini`。
  assert.equal(scopeAllows({mode: 'all', exclude: ['gpt-6']}, 'gpt-6-mini'), true);
  assert.equal(scopeAllows({mode: 'all', exclude: ['gpt-6']}, 'gpt-6'), false);
});

test('matching is case-insensitive in both glob and regex form', () => {
  assert.equal(scopeAllows({mode: 'allow', allow: ['DeepSeek-*']}, 'deepseek-v4-pro'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['deepseek-*']}, 'DEEPSEEK-V4-PRO'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:^Qwen-\\d+$']}, 'qwen-72'), true);
});

test('glob `*` matches any run and `?` matches exactly one character', () => {
  const star = {mode: 'allow', allow: ['deepseek-*']};
  assert.equal(scopeAllows(star, 'deepseek-v4-pro'), true);
  assert.equal(scopeAllows(star, 'deepseek-'), true);
  assert.equal(scopeAllows(star, 'qwen-72'), false);
  const question = {mode: 'allow', allow: ['gpt-?']};
  assert.equal(scopeAllows(question, 'gpt-6'), true);
  assert.equal(scopeAllows(question, 'gpt-66'), false, '`?` is exactly one character');
  assert.equal(scopeAllows(question, 'gpt-'), false);
  // 其它字符按字面量转义：`.` 不能当通配符用。
  assert.equal(scopeAllows({mode: 'allow', allow: ['deepseek.v4']}, 'deepseekxv4'), false);
  assert.equal(scopeAllows({mode: 'allow', allow: ['deepseek.v4']}, 'deepseek.v4'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['a+b']}, 'a+b'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['a+b']}, 'aab'), false);
});

test('`re:` prefix switches the rule to a regular expression that searches', () => {
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:deepseek-(v4|v4-pro)']}, 'deepseek-v4'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:deepseek-(v4|v4-pro)']}, 'deepseek-v5'), false);
  // 正则按正则本来的意思搜索：`re:deepseek` 命中 `deepseek-v4-pro`，与 Go 的 MatchString 一致。
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:deepseek']}, 'deepseek-v4-pro'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:^qwen-[0-9]{2}$']}, 'qwen-72'), true);
  // 要整串自己写 `^…$`：写死了锚点，后缀就进不来。
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:^qwen-[0-9]{2}$']}, 'qwen-72-preview'), false);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:gpt-']}, 'openai-gpt-6'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:gpt-']}, 'qwen-72'), false);
});

test('a `/…/flags` literal is unwrapped instead of refused', () => {
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:/^gpt-\\d+$/i']}, 'GPT-6'), true);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:/^gpt-\\d+$/i']}, 'gpt-6-mini'), false);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:/gpt-6/']}, 'openai-gpt-6-astra'), true);
  assert.equal(checkPattern('re:/^gpt-\\d+$/imsu'), undefined, 'flags 只保留 i/m/s，其余忽略');
  assert.match(checkPattern('re:/gpt/x') ?? '', /flags/);
  assert.match(checkPattern('re://') ?? '', /缺少表达式/);
  // 行内标志是 PCRE 的正常写法：Go 认，浏览器不认，前端把它挪进构造参数。
  assert.equal(checkPattern('re:(?i)gpt-'), undefined);
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:(?i)^gpt-']}, 'GPT-6'), true);
  assert.match(checkPattern('re:(?i)') ?? '', /缺少表达式/);
});

test('explainMatch and zeroHitHint answer "what does this rule recognize"', () => {
  const scope = {mode: 'allow', allow: ['gpt-*'], exclude: ['*-image']};
  assert.deepEqual(explainMatch(scope, 'GPT-6-Astra'), {allowed: true, allowHits: ['gpt-*'], excludeHits: []});
  assert.deepEqual(explainMatch(scope, 'gpt-6-image'), {allowed: false, allowHits: ['gpt-*'], excludeHits: ['*-image']});
  assert.equal(explainMatch({mode: 'all'}, 'anything').allowed, true);
  assert.equal(explainMatch({mode: 'weird'}, 'anything').allowed, false);
  assert.equal(explainMatch(null, 'anything').allowed, true, '没有 scope 表示不限制，与 scopeAllows 一致');
  assert.equal(patternKind('deepseek-*'), 'glob');
  assert.equal(patternKind('re:^gpt'), 'regex');
  assert.equal(patternKind('gpt-6'), 'exact');
  // 写空的规则要给出下一步，不只是标红。
  assert.match(zeroHitHint('re:gpt-*') ?? '', /通配/);
  assert.equal(zeroHitHint('gpt-*'), undefined);
  // 把 `*` 当通配写进 `re:`：不管命不命中都要提示，因为搜索匹配下它可能碰巧命中。
  assert.match(regexGlobHint('re:gpt-*') ?? '', /通配/);
  assert.equal(regexGlobHint('re:gpt-.*'), undefined);
  assert.equal(regexGlobHint('gpt-*'), undefined);
});

test('exclusions win over allowances in both modes', () => {
  assert.equal(scopeAllows({mode: 'allow', allow: ['deepseek-*'], exclude: ['*-preview']}, 'deepseek-preview'), false);
  assert.equal(scopeAllows({mode: 'allow', allow: ['deepseek-*'], exclude: ['*-preview']}, 'deepseek-v4'), true);
  assert.equal(scopeAllows({mode: 'all', exclude: ['gpt-*']}, 'gpt-6'), false);
  assert.equal(scopeAllows({mode: 'all', exclude: ['gpt-*']}, 'qwen-72'), true);
});

test('mode all authorizes everything except exclusions and ignores allow', () => {
  assert.equal(scopeAllows({mode: 'all'}, 'anything'), true);
  assert.equal(scopeAllows({mode: 'all', allow: ['nothing-matches']}, 'anything'), true, 'allow is dead weight in all mode');
  assert.equal(scopeAllows({mode: 'all', allow: [], exclude: []}, 'deepseek-v4-pro'), true);
});

test('an unknown or missing mode authorizes nothing', () => {
  assert.equal(scopeAllows({mode: 'some'}, 'deepseek'), false);
  assert.equal(scopeAllows({mode: ''}, 'deepseek'), false);
  // 空 scope 表示不限制（老策略没有 scope 时的语义）。
  assert.equal(scopeAllows(null, 'deepseek'), true);
  assert.equal(scopeAllows(undefined, 'deepseek'), true);
});

test('an unparsable regexp never matches, and normalizeScope reports it', () => {
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:(unclosed']}, 'deepseek'), false);
  const bad = normalizeScope({mode: 'allow', allow: ['re:(unclosed']});
  assert.equal(bad.scope, null);
  assert.match(bad.error ?? '', /无法编译/);
  // 编译失败只影响那一条，其它规则照常判定。
  assert.equal(scopeAllows({mode: 'allow', allow: ['re:(unclosed', 'deepseek-*']}, 'deepseek-v4'), true);
  assert.equal(checkPattern('re:'), '正则规则「re:」缺少表达式');
  assert.equal(checkPattern('deepseek-*'), undefined);
});

test('a rule the browser accepts but RE2 refuses is rejected locally, not only by the server', () => {
  for (const {pattern, token} of syntax.unsupported) {
    const problem = checkPattern(pattern);
    assert.ok(problem, `${pattern} must be rejected locally`);
    assert.match(problem, /无法编译/);
    assert.match(problem, /RE2 正则不支持/);
    assert.match(problem, /排除规则/);
    assert.ok(problem.includes('`' + token + '`'), `${pattern} must name ${token}: ${problem}`);
    assert.equal(scopeAllows({mode: 'allow', allow: [pattern]}, 'gpt-4o'), false);
  }
  // 清单里「服务端接受」的写法一个都不能误报，否则会把能保存的规则挡在门外。
  for (const pattern of syntax.supported) assert.equal(checkPattern(pattern), undefined, `${pattern} must stay valid`);
  // 运营实际撞到的那条：JS 字面量外壳现在是合法写法，出问题的只有里面的先行断言。
  const reported = checkPattern('re:/^gpt-(?!.*image)/i');
  assert.match(reported, /`\(\?!`/);
  assert.doesNotMatch(reported, /JS 字面量/, '字面量外壳已被接受，不该再报它');
  // 去掉字面量外壳后只剩语法问题。
  const bare = checkPattern('re:^gpt-(?!.*image)$');
  assert.doesNotMatch(bare, /JS 字面量/);
  assert.match(bare, /`\(\?!`/);
  // 保存前校验同样拦下，并给出同一条原因。
  const bad = normalizeScope({mode: 'allow', allow: ['re:/^gpt-(?!.*image)/i']});
  assert.equal(bad.scope, null);
  assert.match(bad.error ?? '', /RE2 正则不支持/);
});

test('scope normalization trims, de-duplicates, and rejects oversized input', () => {
  const ok = normalizeScope({mode: ' allow ', allow: [' deepseek-* ', 'deepseek-*', 'qwen-*'], exclude: []});
  assert.deepEqual(ok.scope, {mode: 'allow', allow: ['deepseek-*', 'qwen-*'], exclude: []});
  assert.equal(ok.error, undefined);
  // all 模式下丢弃 allow，存下来的策略要跟实际授权一致。
  assert.deepEqual(normalizeScope({mode: 'all', allow: ['deepseek-*'], exclude: ['gpt-*']}).scope, {mode: 'all', allow: [], exclude: ['gpt-*']});
  // 空 scope 等价于全部模型。
  assert.deepEqual(normalizeScope(null).scope, {mode: 'all', allow: [], exclude: []});
  // 未知 mode / 缺 mode。
  assert.match(normalizeScope({mode: 'everything'}).error ?? '', /无效/);
  assert.match(normalizeScope({}).error ?? '', /缺少 mode/);
  // 空规则。
  assert.match(normalizeScope({mode: 'allow', allow: ['  ']}).error ?? '', /不能为空/);
  // 超过 200 条。
  const many = Array.from({length: 201}, (_, i) => 'model-' + i);
  assert.match(normalizeScope({mode: 'allow', allow: many}).error ?? '', /最多 200 条/);
  assert.equal(normalizeScope({mode: 'allow', allow: many.slice(0, 200)}).error, undefined);
  // 单条超过 200 字符。
  const long = 're:' + 'a'.repeat(200);
  assert.match(normalizeScope({mode: 'allow', allow: [long]}).error ?? '', /超过 200 个字符/);
  assert.equal(normalizeScope({mode: 'allow', allow: ['a'.repeat(200)]}).error, undefined);
  // 非数组。
  assert.match(normalizeScope({mode: 'allow', allow: 'deepseek'}).error ?? '', /字符串数组/);
});

test('summarizeScope describes the range in operator language', () => {
  assert.equal(summarizeScope(null), '全部模型');
  assert.equal(summarizeScope(null, ['deepseek-chat']), '旧版精确模型 1 个：deepseek-chat');
  assert.equal(summarizeScope({mode: 'all'}), '全部模型');
  assert.equal(summarizeScope({mode: 'all', exclude: ['gpt-*']}), '全部模型 · 排除 1 条');
  assert.equal(summarizeScope({mode: 'allow', allow: ['deepseek-*']}), '仅 1 条规则：deepseek-*');
  assert.equal(summarizeScope({mode: 'allow', allow: ['a', 'b', 'c', 'd']}), '仅 4 条规则：a、b、c 等 4 条');
  assert.equal(summarizeScope({mode: 'allow', allow: ['a'], exclude: ['b']}), '仅 1 条规则：a · 排除 1 条');
  assert.equal(summarizeScope({mode: 'allow', allow: []}), '仅指定（没有规则，任何模型都不可见）');
  assert.equal(summarizeScope({mode: 'weird'}), '未知范围（weird）');
});

test('matchCount counts the visible names of a scope', () => {
  const names = ['deepseek-v4-pro', 'deepseek-v4-flash', 'qwen-72', 'gpt-6'];
  assert.equal(matchCount({mode: 'allow', allow: ['deepseek-*']}, names), 2);
  assert.equal(matchCount({mode: 'all', exclude: ['deepseek-*']}, names), 2);
  assert.equal(matchCount(null, names), 4);
  assert.equal(matchCount({mode: 'allow', allow: ['nothing']}, names), 0);
});

test('legacy exact-name lists stay readable when no scope was stored', () => {
  assert.equal(policyAllowsModel({models: []}, 'anything'), true);
  assert.equal(policyAllowsModel({models: ['deepseek-chat']}, 'deepseek-chat'), true);
  assert.equal(policyAllowsModel({models: ['deepseek-chat']}, 'deepseek-v4-pro'), false);
  // scope 一旦存在就压过旧列表（与 Go 的 KeyPolicy.AllowsModel 一致）。
  assert.equal(policyAllowsModel({models: ['stale'], scope: {mode: 'allow', allow: ['deepseek-*']}}, 'deepseek-v4-pro'), true);
  assert.equal(policyAllowsModel({models: ['stale'], scope: {mode: 'allow', allow: ['deepseek-*']}}, 'stale'), false);
});
