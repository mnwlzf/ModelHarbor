import test from 'node:test';
import assert from 'node:assert/strict';
import {businessZoneName, formatClock, formatDate, formatDuration, formatTime, relativeTime, setBusinessZone, toApiTime, todayKey} from '../src/time.ts';

// Every assertion uses an absolute instant, so the suite passes in any browser
// or CI zone: the point of the module is that the render never depends on it.

test('timestamps render as YYYY-MM-DD HH:mm:ss in UTC+8, with no T separator', () => {
  assert.equal(formatTime('2026-12-08T03:24:11.535511Z'), '2026-12-08 11:24:11');
  assert.equal(formatTime('2026-12-08T11:24:11+08:00'), '2026-12-08 11:24:11');
  assert.equal(formatTime('2026-12-08T23:30:00Z'), '2026-12-09 07:30:00', 'the date rolls over at UTC+8 midnight');
  assert.equal(formatTime('2026-01-01T00:00:00+09:00'), '2025-12-31 23:00:00', 'a foreign zone is converted, not relabelled');
  assert.ok(!formatTime('2026-12-08T03:24:11Z').includes('T'));
});

test('empty or unparseable input renders an em dash instead of NaN', () => {
  for (const value of [null, undefined, '', 'not a time']) {
    assert.equal(formatTime(value), '—');
  }
});

test('date and clock helpers derive from the same UTC+8 wall clock', () => {
  assert.equal(formatDate('2026-12-08T16:00:00Z'), '2026-12-09');
  assert.equal(formatClock('2026-12-08T16:00:00Z'), '00:00:00');
});

test('relative labels fall back to the absolute stamp beyond a week', () => {
  const now = Date.parse('2026-12-08T12:00:00Z');
  assert.equal(relativeTime('2026-12-08T11:59:30Z', now), '刚刚');
  assert.equal(relativeTime('2026-12-08T11:30:00Z', now), '30 分钟前');
  assert.equal(relativeTime('2026-12-08T09:00:00Z', now), '3 小时前');
  assert.equal(relativeTime('2026-12-06T12:00:00Z', now), '2 天前');
  assert.equal(relativeTime('2026-11-01T00:00:00Z', now), '2026-11-01 08:00:00');
});

test('durations stay readable', () => {
  assert.equal(formatDuration(820), '820ms');
  assert.equal(formatDuration(3200), '3.2s');
  assert.equal(formatDuration(125000), '2m05s');
  assert.equal(formatDuration(null), '—');
});

test('operator input is converted to a canonical +08:00 instant', () => {
  assert.equal(toApiTime('2027-01-01 00:00:00'), '2027-01-01T00:00:00+08:00');
  assert.equal(toApiTime('2027-01-01 09:30'), '2027-01-01T09:30:00+08:00');
  assert.equal(toApiTime('2027-01-01'), '2027-01-01T00:00:00+08:00');
  assert.equal(toApiTime('  2027-01-01 09:30  '), '2027-01-01T09:30:00+08:00');
  assert.equal(toApiTime(''), '');
  // An explicit zone is respected: 00:00Z is 08:00 in UTC+8, not 00:00.
  assert.equal(toApiTime('2027-01-01T00:00:00Z'), '2027-01-01T08:00:00+08:00');
  assert.equal(toApiTime('2027-01-01T00:00:00+08:00'), '2027-01-01T00:00:00+08:00');
});

test('impossible dates and free text are rejected rather than silently shifted', () => {
  assert.throws(() => toApiTime('2027-13-01'));
  assert.throws(() => toApiTime('2027-02-30 10:00'));
  assert.throws(() => toApiTime('tomorrow'));
});

// The zone is a server setting, not a constant: /status hands it to the console
// and every helper must follow it. These tests own the module state, so they run
// last and restore the default afterwards.
test('the business zone from the server drives rendering, day keys and input', () => {
  try {
    assert.equal(businessZoneName(), 'Asia/Shanghai');
    setBusinessZone(-300, 'America/New_York');
    assert.equal(businessZoneName(), 'America/New_York');
    // 2026-12-09T02:30Z is 21:30 on the 8th in New York.
    assert.equal(formatTime('2026-12-09T02:30:00Z'), '2026-12-08 21:30:00');
    assert.equal(todayKey(new Date('2026-12-09T02:30:00Z')), '2026-12-08');
    assert.equal(toApiTime('2027-01-01 00:00:00'), '2027-01-01T00:00:00-05:00');
    assert.equal(formatClock('2026-12-09T02:30:00Z'), '21:30:00');
  } finally {
    setBusinessZone(480, 'Asia/Shanghai');
  }
  assert.equal(formatTime('2026-12-09T02:30:00Z'), '2026-12-09 10:30:00', 'restoring the zone restores the render');
});
