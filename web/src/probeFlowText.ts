// 「探测流程」页面共用的一份文案与状态映射。
// 后端枚举（tier / status / failure_class / reason / decision）都是内部标识，
// 任何一处都不允许把英文 key 直接渲染到界面上；这里既做正常映射，也做兜底。
import {poolState} from './pool-status.ts';

export const probeStatusText: Record<string, string> = {
  passed: '通过',
  failed: '失败',
  retry: '待重试',
  aborted: '已中止',
};

// 探测状态（model_pool_probes.status，以及事件的 stateBefore/stateAfter）与路由
// 状态是两套枚举：poolState() 只认 ready / probe_required / blocked 这类路由状态。
// 拿它渲染 "pending → passed" 会让每条事件都显示「未验证（状态待确认）」，所以这里
// 单独给一份字典；未知码也必须落到中文兜底。
export const probeStateText: Record<string, string> = {
  pending: '待探测',
  passed: '通过',
  failed: '失败',
  retry: '待重试',
  aborted: '已中止',
};

export const probeFailureClassText: Record<string, string> = {
  account: '账号受限',
  model: '模型不可用',
  transport: '网络异常',
  none: '无失败',
};

export const probeTierText: Record<string, string> = {
  bootstrap: '首屏预热',
  revalidation: '定期复审',
  discovery: '新模型发现',
  recovery: '冷却复测',
  manual: '人工触发',
};

export const probeReasonText: Record<string, string> = {
  not_due: '未到复审时间',
  queue_empty: '暂无待办',
  budget_discovery: '今日新模型探测额度已用尽',
  budget_rate: '同站点速率上限，已排队',
  gate_cooldown: '站点冷却中',
  backoff: '该账号退避中',
  first_pending: '首检队列有未完成项',
  upstream_status: '上游状态过期，请同步账号',
  billing: '计费证据失效，请核验计费',
  // 冷却到期但恢复探测尚未通过：矩阵与模型卡都不能把它当成可用。
  upstream_recovery_pending: '冷却已结束，等待受限恢复探测',
  account_unavailable: '账号额度不足或被限流',
  disabled: '站点/账号/Key 已停用',
  // 总览现在会区分「池子关了」与「只是没开真实探测」，文案必须与后端一致，
  // 否则同一个阻塞在两个页面上各说各话。
  pool_disabled: '自动维护已关闭',
  probe_disabled: '真实探测未开启',
};

// 探测错误码的中文，与后端 probeFlowErrorText 同一份口径。网关侧的通用错误码
// 在 api.ts 的 reasonText 里，调用方传入它做二次兜底；两者都没有的码也要给出
// 中文，绝不能把英文标识符直接铺到界面上。
export const probeErrorText: Record<string, string> = {
  upstream_auth_rejected: '上游拒绝该凭证',
  upstream_rate_limited: '上游限流',
  upstream_request_rejected: '上游拒绝该模型请求',
  upstream_http_error: '上游返回错误状态',
  upstream_error_envelope: '上游返回错误报文',
  upstream_invalid_envelope: '上游响应结构无法解析',
  upstream_body_incomplete: '上游响应体不完整',
  request_deadline_exceeded: '探测超时',
  request_cancelled: '探测被取消',
  upstream_transport_unknown: '网络中断，结果未知',
  probe_feature_not_observed: '未观察到该能力',
  // 矩阵新增的运行时阻塞码也可能出现在事件/详情的 errorCode 里，必须给中文。
  // 后端 402 记录的码是 billing_required，属于账号级失败。
  billing_required: '计费证据失效，请核验计费',
  // relay / 探测层会写出的码，缺了它们时间线与事件详情只能显示英文标识符。
  upstream_invalid_json: '上游响应不是合法 JSON',
  upstream_invalid_tool_arguments: '上游工具调用参数无法解析',
  upstream_response_failed: '上游响应失败',
  upstream_not_sse: '上游未按 SSE 流式返回',
  upstream_stream_line_too_large: '上游流式单行超出长度上限',
  probe_response_context_expired: '探测上下文已过期，将重试',
  // 不是失败：PoolStatus 把绑定到已移除端点的行改判 probe_required 并打上这个码。
  endpoint_changed: '端点已变更，需重新探测',
  // 网关现在把上游 402 对外成 upstream_billing_unavailable（不再回显内部
  // billing_required 字面量），并把提示词级安全拦截记为 content_blocked。
  upstream_billing_unavailable: '上游账号余额不足，暂时无法完成请求',
  content_blocked: '内容被上游安全策略拦截',
};

// 调度决策不是契约 §6 的枚举，但同样会出现在时间线上，必须给中文。
export const probeDecisionText: Record<string, string> = {
  reserved_catalog: '已预留（新模型发现）',
  reserved_probe: '已预留（探测）',
  reserved_recovery: '已预留（冷却复测）',
  skipped: '已跳过',
};

// 单表覆盖契约 §6 全部 key，供测试与兜底查询。
export const probeFlowText: Record<string, string> = {
  ...probeStatusText,
  ...probeFailureClassText,
  ...probeTierText,
  ...probeReasonText,
  ...probeDecisionText,
};

export const hasChinese = (value: string) => /[\u4e00-\u9fa5]/.test(value);

const lookup = (map: Record<string, string>, value?: string | null, empty = '—', unknown = '待确认') => {
  if (!value) return empty;
  return Object.prototype.hasOwnProperty.call(map, value) ? map[value] : unknown;
};

export const probeStatusLabel = (value?: string | null) => lookup(probeStatusText, value);
export const probeFailureLabel = (value?: string | null) => lookup(probeFailureClassText, value);
export const probeTierLabel = (value?: string | null) => lookup(probeTierText, value);
export const probeDecisionLabel = (value?: string | null) => lookup(probeDecisionText, value);
// 未知探测状态给中文兜底，而不是回落到路由状态的 "probe_required" 文案。
export const probeStateLabel = (value?: string | null) => lookup(probeStateText, value, '—', '状态待确认');

// translate 是调用方提供的第二兜底（页面传 api.ts 的 reasonText）。两者都没有的
// 码也包一层中文，保证界面上永远不会出现裸英文标识符。
export const probeErrorLabel = (code?: string | null, translate?: (value: string) => string) => {
  if (!code) return '—';
  if (hasOwn(probeErrorText, code)) return probeErrorText[code];
  // 后端的两种输入都要兼容：既可能返回英文码，也可能已经返回中文文案（后端
  // probeFlowErrorText 命中时）。中文输入原样展示，不能包成「未知错误（中文）」。
  if (hasChinese(code)) return code;
  const external = translate?.(code)?.trim();
  if (external && external !== code) return external;
  return `未知错误（${code}）`;
};

// 后端已经给出 reasonText / blockedByText 时优先使用，否则用本地映射兜底。
export const probeReasonLabel = (reason?: string | null, reasonText?: string | null) => {
  const provided = reasonText?.trim();
  if (provided) return provided;
  if (!reason) return '—';
  return hasOwn(probeReasonText, reason) ? probeReasonText[reason] : '原因待确认';
};

export const probeBlockedLabel = (blockedBy?: string | null, blockedByText?: string | null) => {
  const provided = blockedByText?.trim();
  if (provided) return provided;
  if (!blockedBy) return '无';
  return hasOwn(probeReasonText, blockedBy) ? probeReasonText[blockedBy] : '阻塞原因待确认';
};

export type ProbeFlowTab = 'overview' | 'matrix' | 'timeline';

export const probeFlowTabs: { key: ProbeFlowTab; label: string }[] = [
  { key: 'overview', label: '总览' },
  { key: 'matrix', label: '模型 × 账号矩阵' },
  { key: 'timeline', label: '时间线' },
];

export const probeFlowTab = (value?: string | null): ProbeFlowTab =>
  value === 'matrix' || value === 'timeline' ? value : 'overview';

export type ProbeFlowQuery = {
  tab: ProbeFlowTab;
  tokenId?: number;
  accountId?: number;
  siteId?: number;
  model: string;
  status: string;
  failureClass: string;
  from: string;
  to: string;
  limit?: number;
};

const hasOwn = (map: Record<string, string>, value?: string | null) => !!value && Object.prototype.hasOwnProperty.call(map, value);

const positiveInt = (value?: string | null) => {
  if (!value) return undefined;
  const parsed = Number(value);
  return Number.isInteger(parsed) && parsed > 0 ? parsed : undefined;
};

const dateOrEmpty = (value?: string | null) => {
  if (!value) return '';
  return Number.isNaN(Date.parse(value)) ? '' : value;
};

// 深链接（含刷新、分享、浏览器前进后退）全部走这一个解析入口。
export const parseProbeFlowQuery = (search: string | URLSearchParams): ProbeFlowQuery => {
  const params = typeof search === 'string' ? new URLSearchParams(search.startsWith('?') ? search.slice(1) : search) : search;
  const status = params.get('status') || '';
  const failureClass = params.get('failureClass') || '';
  return {
    tab: probeFlowTab(params.get('tab')),
    tokenId: positiveInt(params.get('tokenId')),
    accountId: positiveInt(params.get('accountId')),
    siteId: positiveInt(params.get('siteId')),
    model: (params.get('model') || '').trim(),
    status: hasOwn(probeStatusText, status) ? status : '',
    failureClass: hasOwn(probeFailureClassText, failureClass) ? failureClass : '',
    from: dateOrEmpty(params.get('from')),
    to: dateOrEmpty(params.get('to')),
    limit: positiveInt(params.get('limit')),
  };
};

// timeline / export 共用的查询串；空筛选不写入，避免同一个页面出现两种链接。
export const probeFlowTimelineQuery = (query: ProbeFlowQuery) => {
  const params = new URLSearchParams();
  if (query.siteId) params.set('siteId', String(query.siteId));
  if (query.accountId) params.set('accountId', String(query.accountId));
  if (query.tokenId) params.set('tokenId', String(query.tokenId));
  if (query.model) params.set('model', query.model);
  if (query.status) params.set('status', query.status);
  if (query.failureClass) params.set('failureClass', query.failureClass);
  if (query.from) params.set('from', query.from);
  if (query.to) params.set('to', query.to);
  if (query.limit) params.set('limit', String(query.limit));
  return params.toString();
};

// 反向入口统一生成链接，避免各页面手拼参数导致深链接失效。
export const probeFlowLink = (input: {
  tab: ProbeFlowTab;
  tokenId?: number;
  accountId?: number;
  siteId?: number;
  model?: string;
  status?: string;
  failureClass?: string;
}) => {
  const params = new URLSearchParams();
  params.set('tab', input.tab);
  if (input.siteId) params.set('siteId', String(input.siteId));
  if (input.accountId) params.set('accountId', String(input.accountId));
  if (input.tokenId) params.set('tokenId', String(input.tokenId));
  if (input.model) params.set('model', input.model);
  if (input.status) params.set('status', input.status);
  if (input.failureClass) params.set('failureClass', input.failureClass);
  return '/probe-flow?' + params.toString();
};

export type MatrixToneKey = 'ok' | 'account' | 'model' | 'transport' | 'retry' | 'pending' | 'manual' | 'blocked';

// 矩阵单元格状态的中文口径。probe_retry 与 probe_required 必须分开：前者是
// 429/402/5xx/超时后的退避重试，后者是压根没有当前证据。
export const probeMatrixStateText: Record<string, string> = {
  ready: '可用',
  probe_required: '待验证',
  probe_retry: '待重试',
  blocked: '受阻',
  manual: '人工触发中',
};

export type MatrixTone = {
  key: MatrixToneKey;
  label: string;
  color: string;
  className: string;
  background: string;
  border: string;
  text: string;
};

const matrixTones: Record<MatrixToneKey, MatrixTone> = {
  ok: { key: 'ok', label: '通过', color: 'green', className: 'probe-cell-ok', background: '#f6ffed', border: '#b7eb8f', text: '#135200' },
  account: { key: 'account', label: '账号受限', color: 'gold', className: 'probe-cell-account', background: '#fffbe6', border: '#ffe58f', text: '#874d00' },
  model: { key: 'model', label: '模型不可用', color: 'red', className: 'probe-cell-model', background: '#fff2f0', border: '#ffccc7', text: '#a8071a' },
  transport: { key: 'transport', label: '网络异常', color: 'orange', className: 'probe-cell-transport', background: '#fff7e6', border: '#ffd591', text: '#ad4e00' },
  retry: { key: 'retry', label: '待重试', color: 'purple', className: 'probe-cell-retry', background: '#f9f0ff', border: '#d3adf7', text: '#531dab' },
  pending: { key: 'pending', label: '待验证', color: 'default', className: 'probe-cell-pending', background: '#fafafa', border: '#d9d9d9', text: '#595959' },
  manual: { key: 'manual', label: '人工触发中', color: 'blue', className: 'probe-cell-manual', background: '#e6f4ff', border: '#91caff', text: '#003eb3' },
  blocked: { key: 'blocked', label: '受阻', color: 'red', className: 'probe-cell-blocked', background: '#fff2f0', border: '#ffccc7', text: '#a8071a' },
};

// 颜色优先级：人工触发（蓝）> 通过（绿）> 退避重试（紫）> 账号受限（黄）> 模型不可用（红）
// > 网络异常（橙）> 明确受阻（红）> 其余待验证（灰）。retry 排在 failureClass 之前，
// 否则 429/超时产生的待重试格子会按分类被涂成黄/橙，和「待重试」对不上。
export const matrixTone = (state?: string | null, failureClass?: string | null): MatrixTone => {
  if (state === 'manual') return matrixTones.manual;
  if (state === 'ready' || state === 'passed') return matrixTones.ok;
  if (state === 'probe_retry') return matrixTones.retry;
  if (failureClass === 'account') return matrixTones.account;
  if (failureClass === 'model') return matrixTones.model;
  if (failureClass === 'transport') return matrixTones.transport;
  if (state === 'blocked') return matrixTones.blocked;
  return matrixTones.pending;
};

export const matrixToneList = Object.values(matrixTones);

// 0 表示该 Key 的站点/账号/Key 本身已停用，而不是探测失败。
export const probeKeyDisabled = (blockedBy?: string | null) => blockedBy === 'disabled';

export type BlockedProbeSource = {
  tokenId: number;
  protocols: { protocol: string; routeState: string }[];
};

export type BlockedProbe = {
  tokenId: number;
  protocol: string;
  state: string;
  // 只有探测失败才带 status=failed。计费/冷却/停用类阻塞没有 failed 事件，带上
  // 它会让筛选后的时间线永远是空的——这正是「为什么不可用」点进去落空的原因。
  status?: 'failed';
};

// 「为什么不可用」必须指向真正受阻的那把 Key 与协议。旧实现写死 holders[0] 和
// status=failed：多 Key 时可能选中一把正常的 Key，计费/冷却类阻塞又根本没有
// failed 事件。没有受阻项时返回 undefined，页面据此不渲染该入口。
export const firstBlockedProbe = (sources: BlockedProbeSource[]): BlockedProbe | undefined => {
  for (const source of sources) {
    const blocked = source.protocols.find(protocol => poolState(protocol.routeState).tone === 'blocked');
    if (!blocked) continue;
    return {
      tokenId: source.tokenId,
      protocol: blocked.protocol,
      state: blocked.routeState,
      status: blocked.routeState === 'probe_failed' ? 'failed' : undefined,
    };
  }
  return undefined;
};

const pad = (value: number) => String(value).padStart(2, '0');

const clock = (date: Date) => `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;

// 总览卡片的倒计时；不引入额外依赖，纯函数便于测试。
export const formatProbeCountdown = (nextActionAt?: string | null, now = Date.now()) => {
  if (!nextActionAt) return '—';
  const target = Date.parse(nextActionAt);
  if (Number.isNaN(target)) return '时间待确认';
  const diff = target - now;
  if (diff <= 0) return '已到时间';
  const seconds = Math.floor(diff / 1000);
  if (seconds < 60) return `${seconds} 秒后`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} 分 ${seconds % 60} 秒后`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} 小时 ${minutes % 60} 分后`;
  return `${Math.floor(hours / 24)} 天 ${hours % 24} 小时后`;
};

export const probeTimestamp = (value?: string | null) => {
  if (!value) return '—';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '时间待确认';
  return `${date.toLocaleDateString('zh-CN')} ${clock(date)}`;
};

// <input type="datetime-local"> 与 RFC3339 之间的转换；只用于时间段筛选。
export const rfc3339ToLocalInput = (value?: string | null) => {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
};

export const localInputToRFC3339 = (value?: string | null) => {
  if (!value) return '';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? '' : date.toISOString();
};
