// 与 internal/domain/modelscope.go 同构的前端实现。
// 签发抽屉要在浏览器里实时算出「这个 Key 现在能看到哪些模型」。只要这里和 Go
// 的判定有一点差别，运营看到的预览就会和网关实际放行不一致，所以规则逐条对齐：
//   · 整串锚定（`deepseek` 只匹配 `deepseek`，绝不匹配 `deepseek-v4-pro`）
//   · 大小写不敏感
//   · `re:` 前缀走正则，其余按 glob（`*` → `.*`、`?` → `.`，其它字符转义）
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

// 与 Go 的 compilePattern 一一对应：只有 `re:` 缺表达式或编译失败才算错；
// 空 glob 编译成 `^(?:)$`，那是合法规则（只匹配空名字），是否允许为空由
// normalizeScope 判定。
function buildPattern(pattern: string): Compiled {
  if (pattern.startsWith(REGEX_PREFIX)) {
    const body = pattern.slice(REGEX_PREFIX.length).trim();
    if (!body) return {error: `正则规则「${pattern}」缺少表达式`};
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
