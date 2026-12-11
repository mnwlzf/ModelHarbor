// 与 internal/domain/modelscope.go 同构的前端实现。
// 签发抽屉要在浏览器里实时算出「这个 Key 现在能看到哪些模型」。只要这里和 Go
// 的判定有一点差别，运营看到的预览就会和网关实际放行不一致，所以规则逐条对齐：
//   · 整串锚定（`deepseek` 只匹配 `deepseek`，绝不匹配 `deepseek-v4-pro`）
//   · 大小写不敏感
//   · `re:` 前缀走正则，其余按 glob（`*` → `.*`、`?` → `.`，其它字符转义）
//   · `re:` 的语法以服务端的 RE2 为准：浏览器能编译、RE2 拒绝的写法（先行/后行断言、
//     反向引用等）在这里同样判错，不等到「用服务端校验」才被 400 拦下
//   · exclude 优先于 allow
//   · mode:"all" 时忽略 allow；未知 mode 一律拒绝（安全侧）
//   · 允许/排除各 ≤200 条、每条 ≤200 字符
export type ModelScope = {mode: 'all' | 'allow'; allow?: string[]; exclude?: string[]};

export const SCOPE_MAX_PATTERNS = 200;
export const SCOPE_MAX_PATTERN_LENGTH = 200;
export const REGEX_PREFIX = 're:';

type Compiled = {re: RegExp} | {error: string};

// 同一条规则会被每个模型名反复用到，编译结果按规则串缓存（对应 Go 的 sync.Map）。
const compiledPatterns = new Map<string, Compiled>();

const escapeChar = (ch: string) => ch.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

// 与 Go 的 compilePattern 一一对应：只有 `re:` 缺表达式、编译失败或用了 RE2 没有的
// 语法才算错；空 glob 编译成 `^(?:)$`，那是合法规则（只匹配空名字），是否允许为空由
// normalizeScope 判定。
function buildPattern(pattern: string): Compiled {
  if (pattern.startsWith(REGEX_PREFIX)) {
    const body = pattern.slice(REGEX_PREFIX.length).trim();
    if (!body) return {error: `正则规则「${pattern}」缺少表达式`};
    const unsupported = unsupportedSyntax(body);
    if (unsupported) return {error: unsupportedMessage(pattern, body, unsupported)};
    try {
      return {re: new RegExp('^(?:' + body + ')$', 'i')};
    } catch (err) {
      return {error: `正则规则「${pattern}」无法编译：${(err as Error).message}`};
    }
  }
  let source = '';
  // for...of 按码点遍历，与 Go 的 range over string 一致。
  for (const ch of pattern) source += ch === '*' ? '.*' : ch === '?' ? '.' : escapeChar(ch);
  try {
    return {re: new RegExp('^(?:' + source + ')$', 'i')};
  } catch (err) {
    return {error: `规则「${pattern}」无法编译：${(err as Error).message}`};
  }
}

function compilePattern(pattern: string): Compiled {
  const cached = compiledPatterns.get(pattern);
  if (cached) return cached;
  const result = buildPattern(pattern);
  compiledPatterns.set(pattern, result);
  return result;
}

// —— RE2 语法预检 ——
// 服务端用 Go 的 regexp（RE2）编译 `re:` 规则，浏览器 RegExp 却照单全收先行断言、
// 反向引用这些 RE2 没有的写法。前端不拦的话，本地预览会把一条永远存不下来的规则
// 当成合法规则，直到点「用服务端校验」才被 400 拒绝。
// 只收录 Go 1.24 regexp 实测会拒绝的写法（清单与 Go 测试共用 internal/domain/
// testdata/regexp-syntax.json）：漏报还有服务端兜底，误报会把合法规则挡在门外。
const UNSUPPORTED_GROUP_STARTS = ['(?=', '(?!', '(?<=', '(?<!', '(?>', '(?(', '(?#', '(?P=', '(?P>', '(?|', '(?&', '(?+', '(?*', '(?{', '(?R'];
const UNSUPPORTED_ESCAPES = new Set(['\\1', '\\2', '\\3', '\\4', '\\5', '\\6', '\\7', '\\8', '\\9', '\\k', '\\g', '\\G', '\\Z', '\\K', '\\R', '\\X', '\\h', '\\H', '\\V', '\\e', '\\c', '\\u', '\\N', '\\o', '\\E']);
// JS 正则字面量 `/body/flags`：RE2 把斜杠和 flag 字母当普通字符，这种规则要么编译
// 失败，要么什么都匹配不到。与 Go 的 jsLiteral 同一个判断。
const JS_LITERAL = /^\/.*\/[dgimsuvy]*$/;

// 返回 RE2 不接受的写法（用于文案），没有则返回 undefined。扫描时跳过转义字符和
// 字符类内部：`[(?!]`、`\(?!` 里的 `(?` 是字面量，不是断言。
function unsupportedSyntax(body: string): string | undefined {
  for (let i = 0; i < body.length; i++) {
    const ch = body[i];
    if (ch === '\\') {
      const pair = body.slice(i, i + 2);
      if (pair.length < 2) return undefined; // 末尾孤立反斜杠：RegExp 自己会报语法错
      if (pair === '\\Q') {
        // `\Q…\E` 是 RE2 的字面量引用：中间的内容（包括 `\E`）都不是转义，整段跳过。
        const close = body.indexOf('\\E', i + 2);
        i = close === -1 ? body.length : close + 1;
        continue;
      }
      if (UNSUPPORTED_ESCAPES.has(pair)) return pair;
      i++; // 被转义的字符按字面量处理
      continue;
    }
    if (ch === '[') {
      let end = i + 1;
      if (body[end] === '^') end++;
      if (body[end] === ']') end++; // 紧跟 `[` 的 `]` 是字面量
      while (end < body.length && body[end] !== ']') end += body[end] === '\\' ? 2 : 1;
      i = end;
      continue;
    }
    if (ch === '(' && body[i + 1] === '?') {
      for (const start of UNSUPPORTED_GROUP_STARTS) if (body.startsWith(start, i)) return start;
      // `(?1)` 这类子例程调用：括号后直接跟数字。
      if (/^\(\?[0-9]/.test(body.slice(i, i + 3))) return body.slice(i, i + 3);
    }
  }
  return undefined;
}

// 与 Go 的 explainRegexpError 同一套措辞（前端没有「原始报错」那一段）。
function unsupportedMessage(pattern: string, body: string, token: string): string {
  const literal = JS_LITERAL.test(body) ? '`re:` 后面直接写表达式，不要带 `/…/i` 这种 JS 字面量写法（规则本身大小写不敏感）；' : '';
  return `正则规则「${pattern}」无法编译：${literal}RE2 正则不支持 \`${token}\` 这类语法（没有先行/后行断言、反向引用、原子组等）；要表达「除了…之外」请改用排除规则，例如允许 \`gpt-*\` 并排除 \`*image*\``;
}

// 非法规则不抛错、不匹配任何模型：与 Go 的 patternMatches 一致。
function patternMatches(pattern: string, name: string): boolean {
  const result = compilePattern(pattern);
  return 're' in result ? result.re.test(name) : false;
}

// 单条规则的语法检查：空规则、超长、非法正则都给出中文原因，供编辑器即时提示。
export function checkPattern(pattern: string): string | undefined {
  const trimmed = pattern.trim();
  if (!trimmed) return '模型规则不能为空';
  if (trimmed.length > SCOPE_MAX_PATTERN_LENGTH) return `模型规则「${trimmed.slice(0, 16)}…」超过 ${SCOPE_MAX_PATTERN_LENGTH} 个字符`;
  const result = compilePattern(trimmed);
  return 'error' in result ? result.error : undefined;
}

// 与 Go 的 (*ModelScope).Allows 同构。scope 为空表示「不限制模型」（老策略只有
// models 精确列表时由 policyAllowsModel 处理）。
export function scopeAllows(scope: ModelScope | null | undefined, name: string): boolean {
  if (!scope) return true;
  for (const pattern of scope.exclude ?? []) {
    if (patternMatches(pattern, name)) return false;
  }
  if (scope.mode === 'all') return true;
  if (scope.mode !== 'allow') return false;
  for (const pattern of scope.allow ?? []) {
    if (patternMatches(pattern, name)) return true;
  }
  return false;
}

type NormalizedPatterns = {patterns: string[]; error?: string};

// 与 Go 的 normalizePatterns 同构：去空白、去重（保持顺序）、拒绝空规则和超量。
function normalizePatterns(input: unknown): NormalizedPatterns {
  if (input == null) return {patterns: []};
  if (!Array.isArray(input)) return {patterns: [], error: '模型规则必须是字符串数组'};
  if (input.length > SCOPE_MAX_PATTERNS) return {patterns: [], error: `模型规则最多 ${SCOPE_MAX_PATTERNS} 条`};
  const patterns: string[] = [];
  const seen = new Set<string>();
  for (const raw of input) {
    if (typeof raw !== 'string') return {patterns: [], error: '模型规则必须是字符串数组'};
    const pattern = raw.trim();
    if (!pattern) return {patterns: [], error: '模型规则不能为空'};
    if (pattern.length > SCOPE_MAX_PATTERN_LENGTH) return {patterns: [], error: `模型规则「${pattern.slice(0, 16)}…」超过 ${SCOPE_MAX_PATTERN_LENGTH} 个字符`};
    if (seen.has(pattern)) continue;
    const problem = checkPattern(pattern);
    if (problem) return {patterns: [], error: problem};
    seen.add(pattern);
    patterns.push(pattern);
  }
  return {patterns};
}

// 与 Go 的 (*ModelScope).Normalize 同构。结构性问题返回 scope:null + error，
// 调用方必须据此拦下保存；错误文案沿用 Go 的措辞，便于两端对照排查。
export function normalizeScope(input: unknown): {scope: ModelScope | null; error?: string} {
  if (input == null) return {scope: {mode: 'all', allow: [], exclude: []}};
  if (typeof input !== 'object') return {scope: null, error: '模型范围格式无效：需要 {mode, allow, exclude}'};
  const raw = input as {mode?: unknown; allow?: unknown; exclude?: unknown};
  const mode = typeof raw.mode === 'string' ? raw.mode.trim() : '';
  if (!mode) return {scope: null, error: '模型范围缺少 mode（all 或 allow）'};
  if (mode !== 'all' && mode !== 'allow') return {scope: null, error: `模型范围 mode「${mode}」无效，只支持 all 或 allow`};
  const allow = normalizePatterns(raw.allow);
  if (allow.error) return {scope: null, error: allow.error};
  const exclude = normalizePatterns(raw.exclude);
  if (exclude.error) return {scope: null, error: exclude.error};
  // all 模式下 allow 是死规则，丢掉才能让存下来的策略和实际授权一致。
  return {scope: {mode, allow: mode === 'all' ? [] : allow.patterns, exclude: exclude.patterns}};
}

// 与 Go 的 KeyPolicy.AllowsModel 同构：有 scope 时 scope 说了算，否则回落到
// 旧版精确列表（空列表仍然表示不限制）。
export function policyAllowsModel(policy: {scope?: ModelScope | null; models?: string[]} | null | undefined, name: string): boolean {
  if (!policy) return true;
  if (policy.scope) return scopeAllows(policy.scope, name);
  const legacy = policy.models ?? [];
  return legacy.length === 0 || legacy.includes(name);
}

// 列表和详情里的模型范围文案。旧 Key 只有 models 精确列表，也要说清楚。
export function summarizeScope(scope: ModelScope | null | undefined, legacyModels?: string[]): string {
  const legacy = (legacyModels ?? []).map(v => v.trim()).filter(Boolean);
  if (!scope) return legacy.length ? `旧版精确模型 ${legacy.length} 个：${clip(legacy)}` : '全部模型';
  const allow = scope.allow ?? [];
  const exclude = scope.exclude ?? [];
  const suffix = exclude.length ? ` · 排除 ${exclude.length} 条` : '';
  if (scope.mode === 'allow') {
    const head = allow.length ? `仅 ${allow.length} 条规则：${clip(allow)}` : '仅指定（没有规则，任何模型都不可见）';
    return head + suffix;
  }
  if (scope.mode === 'all') return `全部模型${suffix}`;
  return `未知范围（${String(scope.mode)}）`;
}

// 只展示前三条规则，再多会把表格列撑开。
function clip(list: string[]): string {
  const head = list.slice(0, 3).map(v => (v.length > 40 ? v.slice(0, 40) + '…' : v));
  return list.length > 3 ? head.join('、') + ` 等 ${list.length} 条` : head.join('、');
}

export function matchCount(scope: ModelScope | null | undefined, names: string[]): number {
  let total = 0;
  for (const name of names) if (scopeAllows(scope, name)) total++;
  return total;
}
