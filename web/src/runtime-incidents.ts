// 「探测与观测 · 单 Key 诊断」的事故卡片：把 24 小时讲成几件事，每件事固定四栏
// —— 发生了什么 / 影响 / 证据 / 建议。证据必须是可核对的（事件号、请求号、时间段），
// 推断出来的结论不写进证据栏。
import type {ObservabilityChannel, ObservabilityEvent, ProbeFlowKeySummary, ProbeFlowTimelineItem} from './api.ts';
import {protocolShort} from './runtime-board.ts';
import type {TokenCooling} from './runtime-cooling.ts';
import {plainChannelReasonLabel, type PlainTone} from './runtime-plain.ts';
import {formatTime} from './time.ts';

export type Incident = {
  key: string;
  tone: PlainTone;
  at: string;
  from?: string;
  to?: string;
  title: string;
  what: string;
  impact: string;
  evidence: string[];
  advice: string;
};

export type IncidentInput = {
  key: ProbeFlowKeySummary;
  lines: ObservabilityChannel[];
  cooling?: TokenCooling;
  transitions: ObservabilityEvent[];
  probeItems: ProbeFlowTimelineItem[];
  budgetEvents: ObservabilityEvent[];
};

const isAuthRejected = (item: ProbeFlowTimelineItem) => item.httpStatus === 403 || item.errorCode === 'upstream_auth_rejected';

export const keyIncidents = (input: IncidentInput): Incident[] => {
  const incidents: Incident[] = [];
  const {key} = input;
  const name = key.tokenName || `Key #${key.tokenId}`;

  // 1. 被选路判为故障的每一段。
  for (const window of input.cooling?.windows || []) {
    const minutes = Math.max(1, Math.round((window.to - window.from) / 60_000));
    const evidence = [`选路事件 #${window.firstId}–#${window.lastId}，共 ${window.events} 次`];
    if (window.sampleRequestId) evidence.push(`示例请求 ${window.sampleRequestId}`);
    if (window.models.length) evidence.push(`涉及模型 ${window.models.slice(0, 3).join('、')}${window.models.length > 3 ? ` 等 ${window.models.length} 个` : ''}`);
    if (window.routes.length) evidence.push(`路由 #${window.routes.join('、#')}`);
    incidents.push({
      key: `cooling-${window.firstId}`,
      tone: window.noCandidate ? 'act' : 'wait',
      at: new Date(window.to).toISOString(),
      from: new Date(window.from).toISOString(),
      to: new Date(window.to).toISOString(),
      title: `被选路判为故障 ${minutes} 分钟`,
      what: `这段时间里 ${window.events} 次选路把 ${name} 的线路当成不可用。线上没有独立的冷却事件，这是从选路事件的候选快照反推的。`,
      impact: window.noCandidate
        ? `其中 ${window.noCandidate} 次请求没有可用线路（返回 503）${window.fallbacks ? `，另有 ${window.fallbacks} 次兜底放行` : ''}`
        : window.fallbacks ? `${window.fallbacks} 次请求走了兜底放行` : '期间请求改走其它渠道，没有 503',
      evidence,
      advice: window.noCandidate
        ? '给这条路由加一条这把下游 Key 也能用的替补渠道；冷却期内改成隔一段时间放一个真实请求试探，线路其实可用时能立刻恢复。'
        : '线路恢复后自动解除；如果反复出现，查上游是不是在限流。',
    });
  }

  // 2. 现在还故障着的线路，按原因合并。
  const failed = input.lines.filter(line => line.state === 'failed');
  const byReason = new Map<string, ObservabilityChannel[]>();
  for (const line of failed) {
    const reason = line.reason || 'unknown';
    byReason.set(reason, [...(byReason.get(reason) || []), line]);
  }
  for (const [reason, group] of byReason) {
    const protocols = group.map(line => protocolShort[line.protocol] || line.protocol).join('、');
    const latest = group.map(line => line.lastFailureAt).filter(Boolean).sort().pop();
    incidents.push({
      key: `line-${reason}`,
      tone: 'act',
      at: latest || new Date().toISOString(),
      title: `${group.length} 条线路故障（${protocols}）`,
      what: `${plainChannelReasonLabel(reason === 'unknown' ? '' : reason)}。`,
      impact: '这些线路上的模型暂时不能通过这把 Key 转发；系统会用其它 Key 或线路继续转发。',
      evidence: group.map(line => `${protocolShort[line.protocol] || line.protocol}：最近失败 ${line.lastFailureAt ? formatTime(line.lastFailureAt) : '未记录'}，最近成功 ${line.lastSuccessAt ? formatTime(line.lastSuccessAt) : '未记录'}`),
      advice: reason === 'auth_rejected' ? '去上游核验这把 Key 的凭证；同一 Key 同一协议一起 403 时按 Key 级故障处理，不要逐条线路复查。' : '恢复后自动重新启用；想立刻确认可以到维护面板点「重新探测」。',
    });
  }

  // 3. 探测大面积 403。
  const probes = input.probeItems.filter(item => item.kind === 'event' && item.tokenId === key.tokenId);
  const auth = probes.filter(isAuthRejected);
  if (auth.length >= 3 && auth.length * 2 > probes.length) {
    const models = new Set(auth.map(item => item.model));
    const passed = probes.filter(item => item.status === 'passed').length;
    incidents.push({
      key: 'probe-auth',
      tone: passed ? 'wait' : 'act',
      at: auth.map(item => item.at).sort().pop() || new Date().toISOString(),
      title: `探测 ${probes.length} 次，403 占 ${auth.length} 次`,
      what: `上游拒绝这把 Key 的凭证，涉及 ${models.size} 个不同模型。调度器把每条线路当成独立故障分别复查。`,
      impact: passed ? `期间只有 ${passed} 次通过` : '没有任何一次通过，继续探测只是消耗额度',
      evidence: [`403 探测 ${auth.length} 次，涉及模型 ${[...models].slice(0, 4).join('、')}${models.size > 4 ? ' 等' : ''}`],
      advice: '先去上游核验凭证；同一 Key 同一协议连续 403 时按 Key 级故障处理——一次复查代替逐条线路复查。',
    });
  }

  // 4. 假暂停。
  const pauses = input.budgetEvents.filter(event => event.kind === 'budget.pause' && event.tokenId === key.tokenId).sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  const lastPause = pauses[pauses.length - 1];
  if (lastPause) {
    const pausedMs = Date.parse(lastPause.at);
    const after = probes.filter(item => Date.parse(item.at) > pausedMs).length;
    const resumed = input.budgetEvents.some(event => event.kind === 'budget.resume' && event.tokenId === key.tokenId && Date.parse(event.at) > pausedMs);
    if (after > 0 || !resumed) {
      incidents.push({
        key: 'pause',
        tone: 'wait',
        at: lastPause.at,
        title: after > 0 ? '「额度耗尽暂停」标记与实际不符' : '额度耗尽，自动检查已暂停',
        what: after > 0 ? `最近一次暂停之后又探测了 ${after} 次：标记没有随额度变化清除。` : '今天的探测额度用完了。',
        impact: '只影响自动探测，不影响正常转发。',
        evidence: [`暂停事件 #${lastPause.id}（${lastPause.at}）`, resumed ? '之后有恢复事件' : '之后没有恢复事件'],
        advice: after > 0 ? '页面要把「标记」和「实际是否在探测」分开显示；后端在限额改成不限时应清掉暂停标记。' : '明天自动恢复，也可以手动重置今日额度。',
      });
    }
  }

  // 5. 抖动。
  const own = input.transitions.filter(event => event.tokenId === key.tokenId);
  if (own.length >= 10) {
    const failedCount = own.filter(event => event.outcome === 'failed').length;
    incidents.push({
      key: 'flapping',
      tone: 'wait',
      at: own.map(event => event.at).sort().pop() || new Date().toISOString(),
      title: `线路状态来回变化 ${own.length} 次`,
      what: `其中 ${failedCount} 次变成故障、${own.length - failedCount} 次恢复。`,
      impact: '反复好坏期间，这把 Key 会频繁进出选路。',
      evidence: own.slice(-3).map(event => `事件 #${event.id}：${event.protocol} → ${event.outcome}（${event.reason || '未记录原因'}）`),
      advice: '查上游是不是在限流或间歇性拒绝；连续失败时按 Key 级退避，别让每条线路各自重试。',
    });
  }

  return incidents.sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
};
