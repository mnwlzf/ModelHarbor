// The automatic model pool has exactly three outcomes, and every page must say
// them the same way:
//   可用   — at least one protocol is ready on a current credential.
//   未验证 — no probe evidence yet, so nothing may be claimed either way.
//   受阻   — a concrete fact (cooldown, billing, disabled, name conflict) stops it.
// Backend keys are internal identifiers; they must never reach the screen raw.
export type PoolTone = 'ready' | 'unverified' | 'blocked';

export type PoolToneMeta = { label: string; color: string; hint: string };

export const poolTones: Record<PoolTone, PoolToneMeta> = {
  ready: { label: '可用', color: 'green', hint: '至少一个协议已通过基础探测，可以参与选路' },
  unverified: { label: '未验证', color: 'processing', hint: '还没有当前凭证上的有效探测证据' },
  blocked: { label: '受阻', color: 'red', hint: '有明确原因阻止参与选路，具体原因见来源或协议详情' },
};

type PoolReason = { tone: PoolTone; detail: string };

// Protocol / source level states (routeState, runtimeReason).
const reasons: Record<string, PoolReason> = {
  ready: { tone: 'ready', detail: '已通过基础探测并入池' },
  probe_required: { tone: 'unverified', detail: '尚无有效探测证据' },
  awaiting_join: { tone: 'unverified', detail: '模型入口尚未同步' },
  billing_required: { tone: 'unverified', detail: '余额计费尚未确认' },
  upstream_status_unverified: { tone: 'unverified', detail: '上游状态尚未核验' },
  upstream_status_expired: { tone: 'unverified', detail: '上游状态快照已过期' },
  upstream_key_identity_unverified: { tone: 'unverified', detail: '上游 Key 身份待核验' },
  request_capability_unverified: { tone: 'unverified', detail: '所需能力尚未验证' },
  upstream_recovery_pending: { tone: 'unverified', detail: '冷却已结束，等待恢复探测' },
  upstream_cooldown: { tone: 'blocked', detail: '上游冷却中' },
  probe_failed: { tone: 'blocked', detail: '探测失败' },
  // 括号里不能再套一层括号：标签的格式是「状态（原因）」，原因里的括号会让它读起来像两个状态。
  protocol_unsupported: { tone: 'blocked', detail: '上游未提供此协议，30 天后自动重试一次' },
  name_conflict: { tone: 'blocked', detail: '与已删除路由名称冲突' },
  route_disabled: { tone: 'blocked', detail: '模型入口已停用' },
  source_disabled: { tone: 'blocked', detail: '站点、账号或 Key 已停用' },
  model_disabled: { tone: 'blocked', detail: '模型已排除' },
  model_missing: { tone: 'blocked', detail: '上游目录未列出' },
  pool_disabled: { tone: 'blocked', detail: '自动维护已关闭' },
  protocol_disabled: { tone: 'blocked', detail: '协议未选中' },
  upstream_account_unavailable: { tone: 'blocked', detail: '上游账号不可用' },
  upstream_balance_exhausted: { tone: 'blocked', detail: '上游余额不足' },
  upstream_key_unavailable: { tone: 'blocked', detail: '上游 Key 已停用' },
  upstream_key_expired: { tone: 'blocked', detail: '上游 Key 已到期' },
  upstream_quota_exhausted: { tone: 'blocked', detail: '上游 Key 配额已耗尽' },
  upstream_group_unavailable: { tone: 'blocked', detail: '上游分组不可用' },
  // 订阅 Key 与未知计费模式都算不出余额，属"有明确原因阻止选路"而不是"还没有证据"，
  // 所以落在 blocked；否则模型卡会写"未验证（状态待确认）"掩盖真实原因。
  subscription_not_supported: { tone: 'blocked', detail: '订阅 Key 暂不参与' },
  billing_mode_unverified: { tone: 'blocked', detail: '计费类型未核验' },
  upstream_key_missing: { tone: 'blocked', detail: '上游 Key 已不存在' },
  request_capability_failed: { tone: 'blocked', detail: '该能力曾失败' },
};

// Model level summary states.
const modelReasons: Record<string, PoolReason> = {
  ready: { tone: 'ready', detail: '已通过基础探测' },
  pending: { tone: 'unverified', detail: '尚无有效探测证据' },
  blocked: { tone: 'blocked', detail: '详见来源原因' },
  conflict: { tone: 'blocked', detail: '与已删除路由名称冲突' },
  failed: { tone: 'blocked', detail: '探测失败' },
  retired: { tone: 'unverified', detail: '暂无来源 Key' },
};

export type PoolStateLabel = {
  tone: PoolTone;
  toneLabel: string;
  label: string;
  detail: string;
  color: string;
  hint: string;
};

const describe = (reason: PoolReason | undefined): PoolStateLabel => {
  const tone = reason?.tone ?? 'unverified';
  const detail = reason?.detail ?? '状态待确认';
  const meta = poolTones[tone];
  return { tone, toneLabel: meta.label, label: `${meta.label}（${detail}）`, detail, color: meta.color, hint: meta.hint };
};

export const poolState = (code?: string | null): PoolStateLabel => describe(code ? reasons[code] : undefined);

export const poolModelState = (code?: string | null): PoolStateLabel => describe(code ? modelReasons[code] : undefined);

export const poolStateCodes: string[] = Object.keys(reasons);
export const poolModelStateCodes: string[] = Object.keys(modelReasons);
