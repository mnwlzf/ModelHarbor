import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

// 探测设置只留「频率」：是否探测由站点级每分钟/每小时门控决定，不再让操作员维护一个
// 每日额度；保存时显式写 0（不限），否则旧配置里的 48 会继续把探测锁在半天以内。
const source = (name) => readFileSync(new URL(`../src/${name}`, import.meta.url), 'utf8');

test('probe settings expose frequency, not a daily quota', () => {
  const page = source('features/upstream/ModelPool.tsx');
  assert.doesNotMatch(page, /name="probeDailyLimit"/, '不再提供每日探测额度输入');
  assert.match(page, /name="probeRatePerMinute"/, '必须能设置探测频率');
  assert.match(page, /每分钟/, '频率要写清单位');
  assert.match(page, /probeDailyLimit:0/, '保存时显式解除每日上限（0 = 不限）');
  assert.match(page, /今日探测.*\$\{cfg\.todayProbeRequests\} 次/s, '今日探测只报次数，不再显示分母');
});

test('the pool config contract carries the rate knob', () => {
  const api = source('api.ts');
  assert.match(api, /refreshMinutes:number;probeRatePerMinute:number;probeDailyLimit:number/);
});
