// 「探测与观测」总览的纯逻辑：筛选、分组与整体计数。
//
// 总览要回答的是「现在整体怎么样、哪几把 Key 要紧」，所以先把 Key 列表按条件筛掉、
// 再按站点 / 账号 / 状态分组，每组给出需要处理与等待中的数量；整体计数则把故事线
// 与线路状态汇总成一句话。页面只负责渲染，这里不依赖 React。
import type {ObservabilityChannel, ProbeFlowKeySummary} from './api.ts';
import {plainKeyState} from './runtime-plain.ts';
import type {Story} from './runtime-story.ts';

export type KeyTone = 'act' | 'wait' | 'ok';

export type KeyFilter = {
  tone: 'all' | KeyTone;
  siteId?: number;
  accountId?: number;
  text?: string;
};

export type KeyGroupBy = 'site' | 'account' | 'state' | 'none';

export const keyTone = (key: Pick<ProbeFlowKeySummary, 'tokenId' | 'blockedBy' | 'queueLen'>): KeyTone => plainKeyState(key).tone;

export const toneText: Record<KeyTone, string> = { act: '需要处理', wait: '等待中', ok: '正常' };

export const filterKeys = (keys: ProbeFlowKeySummary[], filter: KeyFilter) => {
  const text = filter.text?.trim().toLowerCase();
  return keys.filter(key => {
    if (filter.tone !== 'all' && keyTone(key) !== filter.tone) return false;
    if (filter.siteId && key.siteId !== filter.siteId) return false;
    if (filter.accountId && key.accountId !== filter.accountId) return false;
    if (text) {
      const haystack = [key.tokenName, key.siteName, key.accountName].join(' ').toLowerCase();
      if (!haystack.includes(text)) return false;
    }
    return true;
  });
};

export type KeyGroup = {
  key: string;
  label: string;
  keys: ProbeFlowKeySummary[];
  act: number;
  wait: number;
};

// 分组顺序固定：需要处理的一组永远排最前面，其余按名字；不分组时只有一组。
export const groupKeys = (keys: ProbeFlowKeySummary[], groupBy: KeyGroupBy): KeyGroup[] => {
  const groups = new Map<string, KeyGroup>();
  for (const key of keys) {
    const tone = keyTone(key);
    const id = groupBy === 'site' ? `site-${key.siteId}` : groupBy === 'account' ? `account-${key.accountId}` : groupBy === 'state' ? `state-${tone}` : 'all';
    const label = groupBy === 'site'
      ? key.siteName || '未知站点'
      : groupBy === 'account'
        ? `${key.siteName || '未知站点'} / ${key.accountName || '未知账号'}`
        : groupBy === 'state'
          ? toneText[tone]
          : '全部 Key';
    const group = groups.get(id) || { key: id, label, keys: [], act: 0, wait: 0 };
    group.keys.push(key);
    if (tone === 'act') group.act++;
    if (tone === 'wait') group.wait++;
    groups.set(id, group);
  }
  const list = [...groups.values()];
  if (groupBy === 'state') return list.sort((a, b) => b.act - a.act || b.wait - a.wait || a.label.localeCompare(b.label, 'zh-CN'));
  return list.sort((a, b) => b.act - a.act || a.label.localeCompare(b.label, 'zh-CN'));
};

// 下拉用的站点与账号清单（去重，按名字排序）。
export const keyOptions = (keys: ProbeFlowKeySummary[]) => {
  const sites = new Map<number, string>();
  const accounts = new Map<number, string>();
  for (const key of keys) {
    sites.set(key.siteId, key.siteName || '未知站点');
    accounts.set(key.accountId, `${key.siteName || '未知站点'} / ${key.accountName || '未知账号'}`);
  }
  const byLabel = (a: [number, string], b: [number, string]) => a[1].localeCompare(b[1], 'zh-CN');
  return {
    sites: [...sites.entries()].sort(byLabel).map(([value, label]) => ({ value, label })),
    accounts: [...accounts.entries()].sort(byLabel).map(([value, label]) => ({ value, label })),
  };
};

export type OverviewCounts = {
  checks: number;
  checksFailed: number;
  linesFailed: number;
  linesDegraded: number;
  noCandidate: number;
  fallbacks: number;
  retries: number;
  problems: number;
};

// 把这段时间的故事线与当前线路状态汇总成几个数：总览顶部那句话就由它们拼出来。
export const overviewCounts = (stories: Story[], lines: Pick<ObservabilityChannel, 'state'>[]): OverviewCounts => {
  const counts: OverviewCounts = { checks: 0, checksFailed: 0, linesFailed: 0, linesDegraded: 0, noCandidate: 0, fallbacks: 0, retries: 0, problems: 0 };
  for (const story of stories) {
    if (story.tone !== 'ok') counts.problems++;
    if (story.kind === 'check') {
      counts.checks++;
      if (story.tone === 'act') counts.checksFailed++;
    } else if (story.kind === 'request') {
      if (story.tone === 'act') counts.noCandidate++;
      if (story.tone === 'wait') counts.fallbacks++;
    } else if (story.kind === 'retry') {
      counts.retries++;
    }
  }
  for (const line of lines) {
    if (line.state === 'failed') counts.linesFailed++;
    if (line.state === 'degraded') counts.linesDegraded++;
  }
  return counts;
};
