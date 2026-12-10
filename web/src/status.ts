// 统一状态层：全站只有三个状态词 —— 可用 / 未验证 / 受阻。
//
// 为什么要有这个文件：模型池、探测流程、运行观测三个页面各自维护过一套状态词汇
// （3 值 / 8 个单元格色 / 5 个渠道状态），同一把上游 Key 在三页有三种说法。
// 这里把「状态」和「原因」拆开：
//   - 状态只有三个词，颜色只有三种，决定一眼能不能用；
//   - 原因（冷却中、待重试、账号受限、预算暂停……）是附加说明，不再造第四种颜色。
//
// 约定：
//   1. 标签格式固定为「状态（原因）」，原因里**不能出现括号**，否则读起来像两个状态；
//   2. 后端码（routeState / runtimeReason / 渠道 state）必须先过这里的映射，页面不得自造文案；
//   3. 本文件只放纯函数与常量，不依赖 React，便于单测。
export type PoolTone = 'ready' | 'unverified' | 'blocked';

export type PoolToneMeta = { label: string; color: string; hint: string };

export const poolTones: Record<PoolTone, PoolToneMeta> = {
  ready: { label: '可用', color: 'green', hint: '至少一个协议已通过探测，可以参与选路' },
  unverified: { label: '未验证', color: 'processing', hint: '还没有当前凭证上的有效探测证据' },
  blocked: { label: '受阻', color: 'red', hint: '有明确原因阻止参与选路，具体原因见来源或协议详情' },
};

// 一次状态的完整说法：状态词 + 原因 + 颜色 + 悬浮说明。
export type UnifiedStatus = {
  tone: PoolTone;
  toneLabel: string;
  label: string;
  detail: string;
  color: string;
  hint: string;
  // 原始后端码，供需要精确定位/上报的地方使用，不直接上屏。
  code?: string;
};

const describe = (tone: PoolTone, detail: string, code?: string): UnifiedStatus => {
  const meta = poolTones[tone];
  return { tone, toneLabel: meta.label, label: `${meta.label}（${detail}）`, detail, color: meta.color, hint: meta.hint, code };
};

// 探测矩阵的 8 个单元格色 → 三个状态词。
// 颜色仍由矩阵自己决定（信息更细），但图例、筛选、详情一律用这里的说法。
const probeCellReasons: Record<string, { tone: PoolTone; detail: string }> = {
  ok: { tone: 'ready', detail: '已通过探测' },
  account: { tone: 'blocked', detail: '账号受限，401 凭证 / 402 余额 / 429 限流' },
  model: { tone: 'blocked', detail: '模型不可用，403 权限 / 404 不存在 / 400 不支持' },
  transport: { tone: 'blocked', detail: '网络异常，超时或连接失败' },
  retry: { tone: 'unverified', detail: '刚失败过，正在退避' },
  pending: { tone: 'unverified', detail: '尚无当前凭证上的证据' },
  manual: { tone: 'unverified', detail: '人工触发中，等待执行' },
  blocked: { tone: 'blocked', detail: '有明确原因阻止参与' },
};

export const probeCellStatus = (key?: string | null): UnifiedStatus => {
  const reason = key ? probeCellReasons[key] : undefined;
  return reason ? describe(reason.tone, reason.detail, key ?? undefined) : describe('unverified', '状态待确认');
};

export const probeCellToneKeys = Object.keys(probeCellReasons);

// 运行观测的渠道状态 → 三个状态词。渠道「降级」表示有失败但仍在用，属未验证；
// 「已暂停」是探测预算停了，渠道本身没坏，但对探测而言确实停摆，按受阻处理并写明原因。
const observabilityReasons: Record<string, { tone: PoolTone; detail: string }> = {
  healthy: { tone: 'ready', detail: '渠道健康' },
  degraded: { tone: 'unverified', detail: '有失败但仍在用' },
  failed: { tone: 'blocked', detail: '渠道故障' },
  unknown: { tone: 'unverified', detail: '尚无证据' },
  paused: { tone: 'blocked', detail: '探测预算已暂停' },
};

export const observabilityStatus = (state?: string | null): UnifiedStatus => {
  const reason = state ? observabilityReasons[state] : undefined;
  return reason ? describe(reason.tone, reason.detail, state ?? undefined) : describe('unverified', '状态待确认');
};

export const observabilityStateKeys = Object.keys(observabilityReasons);

// 状态词到 Ant Design 的 Tag 颜色；只在这里定义一次。
export const toneTagColor = (tone: PoolTone): string => poolTones[tone].color;
