// 刷新节律的唯一出处。
//
// 之前每个页面各自写 10000 / 15000 / 30000，页面上还手写「15 秒自动更新」，
// 换一个入口就是另一个数，用户无法建立「我看到的是几秒前」这件事。
// 约定：
//   1. 页面只用这里的常量，不再出现魔法数字；
//   2. 页头统一显示「更新于 HH:mm:ss · 每 N 秒」，由 updatedLabel 生成；
//   3. 0 表示不自动刷新（只能手动点）。
import { formatClock } from './time.ts';

export const refreshEvery = {
  // 总览：只需要「有没有事」，30 秒够用，也避免五个请求同时压过来。
  overview: 30000,
  // 上游资产：站点/账号/Key 的启停与快照，变化不快。
  upstream: 30000,
  // 调用 Key 管理：日志倍率来自对账（每 10 秒一拍），操作员要能看着它跟上最新一次匹配，
  // 所以默认 5 秒刷新一次。
  keys: 5000,
  // 分发：可达性与策略，是操作中最常看的一页。
  routing: 15000,
  // 流量：请求列表按 10 秒，详情页在运行中更快（见 Logs 的详情查询）。
  traffic: 10000,
  // 报表：金额/消费聚合要扫的区间大，30 秒一次即可。
  report: 30000,
  // 价格核查：按需读取。窗口最长 31 天，查询要按「模型 × 上游」分组并保留每行单价，
  // 自动刷新只会反复压同一个单连接数据库；账单每 5 分钟才补一轮，30 秒的节拍也带不来新结论。
  audit: 0,
  // 运行：探测与观测同源事件流，15 秒。
  runtime: 15000,
  // 设置：没有后台变化，只有保存后失效。
  settings: 0,
} as const;

export type RefreshScope = keyof typeof refreshEvery;

// 「每 N 秒」/「手动刷新」。小于 1 秒的节拍按 1 秒显示，避免出现「每 0 秒」。
export const everyLabel = (ms: number): string => (ms > 0 ? `每 ${Math.max(1, Math.round(ms / 1000))} 秒` : '手动刷新');

// 页头的新鲜度说明：数据更新时刻 + 节拍。dataUpdatedAt 来自 react-query。
export const updatedLabel = (dataUpdatedAt?: number, ms: number = 0): string => {
  const stamp = dataUpdatedAt ? formatClock(dataUpdatedAt) : '—';
  return `更新于 ${stamp} · ${everyLabel(ms)}`;
};
