import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  STREAM_MS_FLOOR,
  formatCompactTokens,
  formatDurationCompact,
  formatTokensPerSecond,
  groupRateStatus,
  requestGroupRate,
  speedTone,
  tokensPerSecond,
  toneClass,
  ttftTone,
} from '../src/features/requests/metrics.ts';

test('group rate uses the last sent attempt, without filling missing values', () => {
  const attempts = [
    { sequence: 1, data: { upstreamSent: true, groupRate: 1.5 } },
    { sequence: 3, data: { upstreamSent: false, groupRate: 9 } },
    { sequence: 2, data: { upstreamSent: true, groupRate: 0 } },
  ];
  assert.equal(requestGroupRate(attempts), 0);
  assert.equal(requestGroupRate([...attempts, { sequence: 4, data: { upstreamSent: true } }]), null);
  assert.equal(requestGroupRate([]), null);
});

test('group rate compares with the inclusive request-time limits', () => {
  const bounds = { minRate: 0.5, maxRate: 1 };
  assert.equal(groupRateStatus(0.4, bounds), 'below');
  assert.equal(groupRateStatus(0.5, bounds), 'within');
  assert.equal(groupRateStatus(1, bounds), 'within');
  assert.equal(groupRateStatus(1.1, bounds), 'above');
  assert.equal(groupRateStatus(0, { maxRate: 0 }), 'within');
  assert.equal(groupRateStatus(1, {}), 'unlimited');
  assert.equal(groupRateStatus(1), 'unknown');
});

// FR-UI-015 / FR-BILL-035: request log metric tones and reconciled upstream actual cost.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function traffic(language: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, 'traffic.json'), 'utf8'));
}

test('first-token latency tone follows the 2s / 5s / 10s thresholds', () => {
  assert.equal(ttftTone(800), 'good');
  assert.equal(ttftTone(1999), 'good');
  assert.equal(ttftTone(2000), 'info');
  assert.equal(ttftTone(4999), 'info');
  assert.equal(ttftTone(5000), 'warn');
  assert.equal(ttftTone(9999), 'warn');
  assert.equal(ttftTone(10_000), 'bad');
  assert.equal(ttftTone(0), '');
  assert.equal(ttftTone(-1), '');
  assert.equal(ttftTone(null), '');
  assert.equal(ttftTone(undefined), '');
  assert.equal(ttftTone(Number.NaN), '');
});

test('speed tone follows the 60 / 30 / 15 tok/s thresholds', () => {
  assert.equal(speedTone(138), 'good');
  assert.equal(speedTone(60), 'good');
  assert.equal(speedTone(59.9), 'info');
  assert.equal(speedTone(30), 'info');
  assert.equal(speedTone(29.9), 'warn');
  assert.equal(speedTone(15), 'warn');
  assert.equal(speedTone(14.9), 'bad');
  assert.equal(speedTone(null), '');
  assert.equal(speedTone(Number.NaN), '');
  assert.equal(toneClass('good'), ' is-tone-good');
  assert.equal(toneClass(''), '');
});

test('tokens per second uses the streaming segment only when it is long enough', () => {
  // Streaming: 1000 tokens over (8000 - 2000) ms = 166.7 tok/s.
  const streaming = tokensPerSecond({ completionTokens: 1000, durationMs: 8000, ttftMs: 2000 });
  assert.ok(streaming !== null && Math.abs(streaming - 166.666) < 0.01, String(streaming));
  // Segment shorter than half of the total: fall back to the total duration.
  const total = tokensPerSecond({ completionTokens: 1000, durationMs: 8000, ttftMs: 6000 });
  assert.ok(total !== null && Math.abs(total - 125) < 0.01, String(total));
  // Segment below the floor: total duration as well.
  const floor = tokensPerSecond({ completionTokens: 100, durationMs: 800, ttftMs: 800 - STREAM_MS_FLOOR + 1 });
  assert.ok(floor !== null && Math.abs(floor - 125) < 0.01, String(floor));
  // Unknown or zero inputs stay unknown instead of becoming 0.
  assert.equal(tokensPerSecond({ completionTokens: 0, durationMs: 8000, ttftMs: 2000 }), null);
  assert.equal(tokensPerSecond({ completionTokens: 100, durationMs: 0, ttftMs: 0 }), null);
  assert.equal(tokensPerSecond({}), null);
  assert.equal(tokensPerSecond({ completionTokens: null, durationMs: null, ttftMs: null }), null);
});

test('speed text rounds to an integer from 100 tok/s and keeps one decimal below', () => {
  assert.equal(formatTokensPerSecond(138.4), '138');
  assert.equal(formatTokensPerSecond(100), '100');
  assert.equal(formatTokensPerSecond(99.94), '99.9');
  assert.equal(formatTokensPerSecond(12.34), '12.3');
  assert.equal(formatTokensPerSecond(null), '');
});

test('duration text is compact: ms, seconds, then minutes and seconds', () => {
  assert.equal(formatDurationCompact(734), '734ms');
  assert.equal(formatDurationCompact(999), '999ms');
  assert.equal(formatDurationCompact(1580), '1.58s');
  assert.equal(formatDurationCompact(9990), '9.99s');
  assert.equal(formatDurationCompact(12_340), '12.3s');
  assert.equal(formatDurationCompact(60_000), '1m 0s');
  assert.equal(formatDurationCompact(125_000), '2m 5s');
  assert.equal(formatDurationCompact(0), '');
  assert.equal(formatDurationCompact(-5), '');
  assert.equal(formatDurationCompact(null), '');
  assert.equal(formatDurationCompact(undefined), '');
});

test('token text stays grouped below 10,000 and turns compact above', () => {
  assert.equal(formatCompactTokens(1256, 'zh-CN'), '1,256');
  assert.equal(formatCompactTokens(9999, 'en-US'), '9,999');
  assert.equal(formatCompactTokens(183_181, 'zh-CN'), '18.3万');
  assert.equal(formatCompactTokens(183_181, 'en-US'), '183.2K');
  assert.equal(formatCompactTokens(0, 'zh-CN'), '0');
  assert.equal(formatCompactTokens(null, 'zh-CN'), '');
  assert.equal(formatCompactTokens(undefined, 'en-US'), '');
});

test('request log renders toned metrics and the speed/mode column', () => {
  const source = readFileSync(join(srcRoot, 'features/requests/RequestsPage.tsx'), 'utf8');
  for (const token of [
    "key: 'speed'",
    'className="mh-log-speed"',
    'mh-log-mode-tag',
    'mh-log-metric is-sub',
    'toneClass(ttftTone(ttft))',
    'toneClass(speedTone(rate))',
    'tokensPerSecond({',
    "record.status === 'succeeded'",
    "t('requests.table.speed')",
    "t('requests.table.speedHint')",
    "t('requests.table.speedLabel'",
    "t('requests.table.durationHint')",
    "t('requests.table.duration')",
    'formatDurationCompact(',
    'formatCompactTokens(',
    "t('requests.detail.streamTrue')",
    "t('requests.detail.streamFalse')",
    'scroll={{ x: 1260',
    "key: 'groupRate'",
  ]) {
    assert.ok(source.includes(token), `request log missing ${token}`);
  }
});

test('request log displays reconciled upstream actual cost and preserves local quota as secondary info', () => {
  const source = readFileSync(join(srcRoot, 'features/requests/RequestsPage.tsx'), 'utf8');
  assert.ok(source.includes('formatUsd(record.upstreamActualCostUsd, locale)'));
  assert.ok(source.includes("t('requests.table.localQuotaShort'"));
  for (const language of ['zh-CN', 'en-US']) {
    const requests = traffic(language).requests;
    assert.equal(typeof requests.table.localQuotaHint, 'string');
    assert.equal(typeof requests.table.localQuotaShort, 'string');
  }
});

test('metric tone styles only use semantic status tokens', () => {
  const css = readFileSync(join(srcRoot, 'styles.css'), 'utf8');
  for (const selector of [
    '.mh-log-metric',
    '.mh-log-metric.is-sub',
    '.mh-log-metric.is-dim',
    '.mh-log-metric.is-tone-good',
    '.mh-log-metric.is-tone-info',
    '.mh-log-metric.is-tone-warn',
    '.mh-log-metric.is-tone-bad',
    '.mh-log-speed',
    '.mh-log-mode-tag',
    '.mh-log-mode-tag.is-stream',
  ]) {
    assert.ok(css.includes(selector), `styles missing ${selector}`);
  }
  const block = css.slice(css.indexOf('.mh-log-metric {'), css.indexOf('.mh-log-notes'));
  for (const variable of [
    'var(--mh-status-success)',
    'var(--mh-status-info)',
    'var(--mh-status-warning)',
    'var(--mh-status-error)',
    'var(--mh-text-tertiary)',
  ]) {
    assert.ok(block.includes(variable), `metric styles missing ${variable}`);
  }
  assert.equal(/#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\(/.test(block), false, 'metric styles use a color literal');
});

test('speed and duration hints exist in both languages', () => {
  for (const language of ['zh-CN', 'en-US']) {
    const table = traffic(language).requests.table;
    for (const key of ['duration', 'durationHint', 'speed', 'speedLabel', 'speedHint']) {
      assert.equal(typeof table[key], 'string', `${language}: missing table.${key}`);
      assert.ok(table[key].trim().length > 0, `${language}: empty table.${key}`);
    }
    assert.ok(table.speedHint.includes('tok/s'), `${language}: speed hint must explain the unit`);
  }
  assert.equal(traffic('zh-CN').requests.table.speed, '速度/方式');
  assert.equal(traffic('en-US').requests.table.speed, 'Speed / mode');
});
