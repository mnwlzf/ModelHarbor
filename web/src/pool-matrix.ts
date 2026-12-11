// Explicit .ts extensions: this module is pure and is loaded directly by
// `node --test` (web/tests/pool-matrix.test.mjs), which resolves ESM literally.
import { protocolOptions, type ModelPoolProbe, type PoolModelSummary, type PoolSourceModel, type PoolSourceSummary } from './api.ts';
import { poolState, poolTones, type PoolTone } from './pool-status.ts';

/**
 * Model × Key reachability, derived once and reused by every cell, tooltip and
 * summary on the routing page.
 *
 * The three pool tones (可用 / 未验证 / 受阻) stay exactly the ones pool-status
 * defines, so the matrix can never disagree with the per-Key pool table. One
 * fourth tone, 不含, says "this key does not offer the model at all": it is not
 * a health verdict, so it must not be painted as one.
 */
export type MatrixTone = PoolTone | 'absent';

export type MatrixToneMeta = { label: string; hint: string };

export const matrixTones: Record<MatrixTone, MatrixToneMeta> = {
  ready: { label: poolTones.ready.label, hint: poolTones.ready.hint },
  unverified: { label: poolTones.unverified.label, hint: poolTones.unverified.hint },
  blocked: { label: poolTones.blocked.label, hint: poolTones.blocked.hint },
  absent: { label: '不含', hint: '这把 Key 的目录不提供此模型，或来源已停用' },
};

export const protocolName = (protocol: string) => protocolOptions.find(v => v.value === protocol)?.label || protocol;

export type KeyCell = {
  tone: MatrixTone;
  /** Short text inside the cell: the tone, plus the reason when the key is out. */
  label: string;
  /** Everything the tooltip needs, already in operator wording. */
  detail: string;
  holds: boolean;
  /** Protocols this key can serve right now. */
  ready: string[];
};

/** Why a key that cannot serve the model is not even a candidate. */
const absentReason = (source: PoolSourceModel, info?: PoolSourceSummary) => {
  if (info && (!info.active || !info.hasKey)) return '来源停用';
  if (!source.available) return '上游未列出';
  if (!source.enabled) return '已排除';
  return '不含此模型';
};

const describeProtocol = (probe: ModelPoolProbe) => `${protocolName(probe.protocol)}：${poolState(probe.routeState).detail}`;

/**
 * One key's verdict for one model.
 *
 * A key that carries the model is 可用 as soon as one protocol is ready; it is
 * 未验证 while every protocol is merely missing evidence; anything else is 受阻
 * with the concrete reason. A key that does not carry the model never counts as
 * a health problem, so it reads as 不含 with the reason why.
 */
export const keyCell = (source?: PoolSourceModel, info?: PoolSourceSummary): KeyCell => {
  if (!source) return { tone: 'absent', label: matrixTones.absent.label, detail: '这把 Key 的目录没有此模型', holds: false, ready: [] };
  if (!source.holds) {
    const reason = absentReason(source, info);
    return { tone: 'absent', label: `${matrixTones.absent.label} · ${reason}`, detail: `${reason}，不计入可用 Key`, holds: false, ready: [] };
  }
  const ready = source.protocols.filter(p => p.routeState === 'ready').map(p => p.protocol);
  if (ready.length) {
    return {
      tone: 'ready', label: matrixTones.ready.label, holds: true, ready,
      detail: `可用协议：${ready.map(protocolName).join('、')}`,
    };
  }
  const counted = source.protocols.filter(p => p.routeState !== 'protocol_disabled');
  const rows = counted.length ? counted : source.protocols;
  // Mixed rows read as the more hopeful state: a pending probe can still make
  // this key usable, while a blocked one alone never will.
  const tone: PoolTone = counted.length === 0 ? 'blocked' : rows.some(p => poolState(p.routeState).tone === 'unverified') ? 'unverified' : 'blocked';
  const detail = rows.length ? rows.map(describeProtocol).join('；') : '尚未探测';
  return { tone, label: matrixTones[tone].label, detail, holds: true, ready: [] };
};

export type ModelReach = { reachable: boolean; ready: number; holders: number; percent: number };

/**
 * "N / M Key 可用" — M counts the keys that actually carry the model, never the
 * rows that merely explain why a key lost it.
 */
export const modelReach = (model: PoolModelSummary): ModelReach => {
  const holders = model.holderSources;
  return { reachable: model.readySources > 0, ready: model.readySources, holders, percent: holders ? Math.round(model.readySources / holders * 100) : 0 };
};

export type ReachReason = { code: string; label: string; tone: MatrixTone; count: number };

/**
 * Why no key can reach a model, as a short ranked list. Each reason counts the
 * keys it applies to, so "3 把 Key 探测失败 · 1 把冷却中" is readable without
 * opening anything.
 */
export const unreachableReasons = (model: PoolModelSummary, sources: Map<number, PoolSourceSummary>): ReachReason[] => {
  const byCode = new Map<string, ReachReason & { tokens: Set<number> }>();
  const add = (code: string, label: string, tone: MatrixTone, tokenId: number) => {
    const found = byCode.get(code) ?? { code, label, tone, count: 0, tokens: new Set<number>() };
    found.tokens.add(tokenId);
    found.count = found.tokens.size;
    byCode.set(code, found);
  };
  for (const source of model.sources) {
    if (!source.holds) {
      const info = sources.get(source.tokenId);
      const code = info && (!info.active || !info.hasKey) ? 'source_disabled' : !source.available ? 'model_missing' : 'model_disabled';
      add(code, absentReason(source, info), 'absent', source.tokenId);
      continue;
    }
    const counted = source.protocols.filter(p => p.routeState !== 'protocol_disabled');
    const rows = counted.length ? counted : source.protocols;
    for (const probe of rows) {
      const state = poolState(probe.routeState);
      add(probe.routeState, state.detail, state.tone, source.tokenId);
    }
  }
  return [...byCode.values()]
    .map(({ tokens: _tokens, ...reason }) => reason)
    .sort((a, b) => b.count - a.count || a.label.localeCompare(b.label, 'zh-Hans-CN'));
};

export type SiteKeyGroup = { siteId: number; siteName: string; keys: PoolSourceSummary[] };

/** Key columns keep the API's order (site, account, key) and are grouped by site. */
export const siteKeyGroups = (sources: PoolSourceSummary[]): SiteKeyGroup[] => {
  const groups: SiteKeyGroup[] = [];
  for (const key of sources) {
    const last = groups[groups.length - 1];
    if (last && last.siteId === key.siteId) last.keys.push(key);
    else groups.push({ siteId: key.siteId, siteName: key.siteName || `站点 #${key.siteId}`, keys: [key] });
  }
  return groups;
};

/** A key that can never serve anything is still shown, but never silently. */
export const keyUsable = (key: PoolSourceSummary) => key.active && key.hasKey;

export const keyTitle = (key: { tokenId: number; tokenName?: string }) => key.tokenName || `Key #${key.tokenId}`;

/**
 * Above this many keys the matrix stops opening every key column by default:
 * forty keys as forty columns is a scroll bar, not an overview. Sites then read
 * as one summary cell each and open into their keys on demand.
 */
export const KEY_COLUMN_LIMIT = 12;

export type SiteReach = Record<MatrixTone, number> & {
  /** 提供该模型、且没被停用的 Key 数：站点汇总格的分母只能数这些。 */
  total: number;
  holders: number;
  /** 该站点的全部 Key（含不含此模型、已停用的），只在提示里说明差额。 */
  keys: number;
};

/**
 * One site's keys for one model, counted by verdict. This is what a collapsed
 * site column shows.
 *
 * 分母是「提供这个模型且没被停用」的 Key（backend 的 `holds`：available &&
 * enabled && active && hasKey），不是站点全部 Key——把跟这个模型无关的 Key 算进来，
 * 会把「3 把里 1 把可用」错读成「14 把里 1 把可用」。不含此模型/已停用的 Key 仍然
 * 计数在 absent 里，只用于提示里的差额说明。
 */
export const siteReach = (model: PoolModelSummary, keys: PoolSourceSummary[]): SiteReach => {
  const out: SiteReach = { ready: 0, unverified: 0, blocked: 0, absent: 0, total: 0, holders: 0, keys: keys.length };
  const byToken = new Map(model.sources.map(s => [s.tokenId, s]));
  for (const key of keys) {
    const cell = keyCell(byToken.get(key.tokenId), key);
    out[cell.tone]++;
    if (cell.holds) {
      out.holders++;
      out.total++;
    }
  }
  return out;
};

export const siteReachText = (siteName: string, reach: SiteReach) => {
  const extra = reach.keys > reach.holders ? ` · 另有 ${reach.keys - reach.holders} 把 Key 不含此模型或已停用` : '';
  return `${siteName}：${reach.ready} 可用 · ${reach.unverified} 未验证 · ${reach.blocked} 受阻（共 ${reach.holders} 把 Key 提供该模型${extra}）`;
};
