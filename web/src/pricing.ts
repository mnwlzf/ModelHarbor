// 价格核查页的纯函数。单价与倍率都是后端算好的十进制字符串，这里只负责显示：
// 不做二次运算（除了把「现价 ÷ 基线」的比率换算成百分比），也不把缺失补成 0。
import type {PricingClass, PricingUpstream} from './api';

export type PriceTone = 'up' | 'down' | 'flat' | 'unknown';

// 单价：美元 / 百万 Token。保留 6 位以内的小数并去掉尾随 0，但至少两位，
// 让同一列的 $3.00、$0.15、$0.003 读起来是同一种单位；算不出单价时是「—」。
export function price(value: string | null | undefined): string {
  if (value == null || value.trim() === '') return '—';
  const amount = Number(value);
  if (!Number.isFinite(amount)) return '—';
  if (amount === 0) return '$0.00';
  const magnitude = Math.abs(amount);
  // 低于显示精度的真实单价是上界，不是一个「$0」。
  if (magnitude < 0.000001) return '<$0.000001';
  const text = magnitude >= 1e9 ? amount.toFixed(2) : trimZeros(amount.toFixed(6));
  return '$' + text;
}

function trimZeros(text: string): string {
  const [whole, fraction = ''] = text.split('.');
  const trimmed = fraction.replace(/0+$/, '');
  return whole + '.' + (trimmed.length >= 2 ? trimmed : (trimmed + '00').slice(0, 2));
}

// 倍率：×0.05；上游没给时是「—」，不能写成 ×1。
export function rateLabel(value: string | null | undefined): string {
  if (value == null || value.trim() === '') return '—';
  const text = value.trim().replace(/(\.\d*?)0+$/, '$1').replace(/\.$/, '');
  return '×' + text;
}

// 比率（现价 ÷ 基线、实测 ÷ 配置）换算成带符号的百分比。
// 变化不足 0.05% 视为持平：四舍五入出的「+0.00%」会被读成「没变」。
export function changeText(ratio: string | null | undefined): { text: string; tone: PriceTone } {
  if (ratio == null || ratio.trim() === '') return { text: '—', tone: 'unknown' };
  const value = Number(ratio);
  if (!Number.isFinite(value)) return { text: '—', tone: 'unknown' };
  const percent = (value - 1) * 100;
  if (Math.abs(percent) < 0.05) return { text: '持平', tone: 'flat' };
  const digits = Math.abs(percent) >= 100 ? 0 : Math.abs(percent) >= 10 ? 1 : 2;
  return { text: (percent > 0 ? '+' : '−') + Math.abs(percent).toFixed(digits) + '%', tone: percent > 0 ? 'up' : 'down' };
}

export const classLabels: Record<string, string> = {
  input: '输入',
  output: '输出',
  cacheRead: '缓存读',
  cacheCreation: '缓存写',
};

export const classOrder = ['input', 'output', 'cacheRead', 'cacheCreation'];

export const directionLabels: Record<string, [string, string]> = {
  flat: ['持平', 'default'],
  up: ['上涨', 'red'],
  down: ['下降', 'green'],
  tiered: ['并行档位', 'orange'],
  mixed: ['多价并存', 'orange'],
};

// 标记的文案与颜色。顺序与后端一致：先说涨跌，再说需要人工判断的状态。
export const flagLabels: Record<string, [string, string]> = {
  raised: ['涨价', 'red'],
  lowered: ['降价', 'green'],
  tiered: ['并行档位', 'orange'],
  mixed: ['多价并存', 'orange'],
  above_peers: ['高于同模型最低价', 'volcano'],
  above_configured: ['高于本地配置价', 'red'],
  rate_changed: ['倍率变动', 'purple'],
};

// 页面上的「只看…」筛选：只过滤展示，不改变任何口径。
export type FlagFilter = '' | 'raised' | 'lowered' | 'multi' | 'peers' | 'configured';

export const flagFilters: { value: FlagFilter; label: string }[] = [
  { value: '', label: '全部上游' },
  { value: 'raised', label: '只看涨价' },
  { value: 'peers', label: '只看高于同模型最低价' },
  { value: 'configured', label: '只看高于本地配置价' },
  { value: 'multi', label: '只看多档 / 多价并存' },
  { value: 'lowered', label: '只看降价' },
];

export function matchesFlag(upstream: PricingUpstream, filter: FlagFilter): boolean {
  const flags = upstream.flags || [];
  switch (filter) {
    case 'raised':
      return flags.includes('raised');
    case 'lowered':
      return flags.includes('lowered');
    case 'multi':
      return flags.includes('tiered') || flags.includes('mixed');
    case 'peers':
      return flags.includes('above_peers');
    case 'configured':
      return flags.includes('above_configured');
    default:
      return true;
  }
}

// 上游一行：站点 / 账号 / Key。名称缺失（已删除）时回落到编号，不留空。
export function upstreamLabel(upstream: Pick<PricingUpstream, 'siteId' | 'accountId' | 'tokenId' | 'siteName' | 'accountName' | 'tokenName'>): string {
  return [upstream.siteName || `站点 #${upstream.siteId}`, upstream.accountName || `账号 #${upstream.accountId}`, upstream.tokenName || `上游 Key #${upstream.tokenId}`].join(' / ');
}

// 该类是否值得在表格里展开：没有任何一行能算出单价时不占位置。
export function hasPrice(item: PricingClass | null | undefined): boolean {
  return !!item && item.rows > 0 && item.current != null;
}

// observedPrices parses the prices a series actually has. Number(null) is 0, so a
// day without a price must be dropped before parsing instead of becoming a zero.
export function observedPrices(values: (string | null | undefined)[]): number[] {
  return values.filter(value => value != null && String(value).trim() !== '').map(Number).filter(value => Number.isFinite(value));
}

// 趋势图用的纵轴范围。价格是一条线而不是柱子，所以不强制从 0 起：把最低价压到 0
// 会把 3.00 → 3.60 的变化画成一条几乎水平的线。范围退化时给一个很窄的窗口，
// 让「每天都是同一个价」看起来是平的。
export function priceDomain(values: (string | null | undefined)[]): { min: number; max: number } | null {
  const numbers = observedPrices(values);
  if (!numbers.length) return null;
  let min = Math.min(...numbers);
  let max = Math.max(...numbers);
  if (min === max) {
    const pad = Math.abs(min) * 0.05 || 0.0001;
    min -= pad;
    max += pad;
  }
  return { min, max };
}
