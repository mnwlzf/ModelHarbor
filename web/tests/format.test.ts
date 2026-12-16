import test from 'node:test';
import assert from 'node:assert/strict';
import {
  addDays,
  DASH,
  formatDateTime,
  formatDayKey,
  formatDecimal,
  formatMicro,
  formatPercentFloor,
  formatRate,
  isoDateTimeInZone,
  todayInZone,
} from '../src/lib/format.ts';

test('unknown values stay unknown, never zero', () => {
  assert.equal(formatMicro(null, 'zh-CN'), DASH);
  assert.equal(formatMicro(undefined, 'en-US'), DASH);
  assert.equal(formatRate(null, 'zh-CN'), DASH);
  assert.equal(formatDecimal(null, 'zh-CN'), DASH);
  assert.equal(formatPercentFloor(1, 0, 'zh-CN'), DASH);
});

test('USD-like decimal strings keep precision and never go through Number', () => {
  assert.equal(formatDecimal('0.0002663967', 'en-US'), '0.0002663967');
  assert.equal(formatDecimal('0.0002663967', 'zh-CN'), '0.0002663967');
  assert.equal(formatDecimal('1234567.890123456789', 'en-US'), '1,234,567.890123456789');
  assert.equal(formatDecimal('0', 'en-US'), '0.00');
  assert.equal(formatDecimal('1.2300', 'en-US'), '1.23');
});

test('micro units are formatted as integer units without float arithmetic', () => {
  assert.equal(formatMicro(1234567, 'en-US'), '1.234567');
  assert.equal(formatMicro(1000000, 'en-US'), '1');
  assert.equal(formatMicro(0, 'en-US'), '0');
  assert.equal(formatMicro(-2500000, 'en-US'), '-2.5');
});

test('integer percentages truncate downward instead of rounding up', () => {
  assert.equal(formatPercentFloor(2, 3, 'en-US'), '66.6%');
  assert.equal(formatPercentFloor(1, 3, 'en-US'), '33.3%');
  assert.equal(formatPercentFloor(5, 5, 'en-US'), '100%');
  assert.equal(formatPercentFloor(0, 5, 'en-US'), '0%');
});

test('business dates follow the provided time zone, not the host zone', () => {
  assert.equal(todayInZone('Asia/Shanghai', new Date('2026-01-01T16:30:00Z')), '2026-01-02');
  assert.equal(todayInZone('UTC', new Date('2026-01-01T16:30:00Z')), '2026-01-01');
  assert.equal(addDays('2026-03-01', -1), '2026-02-28');
  // FR-UX-013: one fixed shape for every language, no zone suffix.
  assert.equal(formatDateTime('2026-01-01T16:30:00Z', 'en-US', 'Asia/Shanghai'), '2026/01/02 00:30:00');
  assert.equal(formatDateTime('2026-01-01T16:30:00Z', 'zh-CN', 'Asia/Shanghai'), '2026/01/02 00:30:00');
  assert.equal(formatDateTime('2026-01-01T16:30:00Z', 'en-US', 'UTC'), '2026/01/01 16:30:00');
  assert.equal(formatDayKey('2026-12-16'), '2026/12/16');
  assert.equal(isoDateTimeInZone('2026-01-02', '00:00', 'Asia/Shanghai'), '2026-01-02T00:00:00+08:00');
  assert.equal(isoDateTimeInZone('2026-01-02', '00:00:00', 'Asia/Shanghai'), '2026-01-02T00:00:00+08:00');
});
