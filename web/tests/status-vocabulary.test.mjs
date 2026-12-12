import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  observabilityStateKeys,
  observabilityStatus,
  poolTones,
  probeCellStatus,
  probeCellToneKeys,
} from '../src/status.ts';
import { everyLabel, refreshEvery, updatedLabel } from '../src/refresh.ts';
import {pageSource} from './page-paths.mjs';

// 统一状态层的守门员：三个状态词、两种来源映射、标签格式，以及刷新节律的唯一出处。
// 这些断言故意写得很死——一旦有人在页面里自造第四种状态，或改回手写「15 秒」，
// 这里必须红。
const tones = new Set(['ready', 'unverified', 'blocked']);
const labelShape = /^(可用|未验证|受阻)（[^）]+）$/;

test('the three shared state words are fixed', () => {
  assert.deepEqual(Object.keys(poolTones).sort(), ['blocked', 'ready', 'unverified']);
  assert.equal(poolTones.ready.label, '可用');
  assert.equal(poolTones.unverified.label, '未验证');
  assert.equal(poolTones.blocked.label, '受阻');
  assert.equal(poolTones.ready.color, 'green');
  assert.equal(poolTones.unverified.color, 'processing');
  assert.equal(poolTones.blocked.color, 'red');
});

test('every probe matrix cell maps onto one of the three words', () => {
  assert.equal(probeCellToneKeys.length, 8, 'the matrix has eight cell tones');
  for (const key of probeCellToneKeys) {
    const status = probeCellStatus(key);
    assert.ok(tones.has(status.tone), `${key} must use one of the three tones`);
    assert.equal(status.color, poolTones[status.tone].color, `${key} shares its tone colour`);
    assert.match(status.label, labelShape, `${key} reads as a tone plus a Chinese reason`);
    assert.ok(!status.label.includes(key), `${key} must never leak as a raw English key`);
    assert.ok(!status.detail.includes('（') && !status.detail.includes('）'), `${key} reason must not nest parentheses`);
  }
  assert.equal(probeCellStatus('ok').tone, 'ready');
  for (const key of ['account', 'model', 'transport', 'blocked']) {
    assert.equal(probeCellStatus(key).tone, 'blocked', `${key} is blocked, not merely unverified`);
  }
  for (const key of ['retry', 'pending', 'manual']) {
    assert.equal(probeCellStatus(key).tone, 'unverified', `${key} has no usable evidence yet`);
  }
});

test('every observability channel state maps onto one of the three words', () => {
  assert.equal(observabilityStateKeys.length, 5);
  for (const key of observabilityStateKeys) {
    const status = observabilityStatus(key);
    assert.ok(tones.has(status.tone), `${key} must use one of the three tones`);
    assert.equal(status.color, poolTones[status.tone].color, `${key} shares its tone colour`);
    assert.match(status.label, labelShape, `${key} reads as a tone plus a Chinese reason`);
    assert.ok(!status.label.includes(key), `${key} must never leak as a raw English key`);
  }
  assert.equal(observabilityStatus('healthy').tone, 'ready');
  assert.equal(observabilityStatus('degraded').tone, 'unverified', 'a degraded channel is still serving');
  assert.equal(observabilityStatus('failed').tone, 'blocked');
  assert.equal(observabilityStatus('paused').tone, 'blocked', 'a paused probe budget is a concrete stop');
});

test('an unknown or missing state is unverified, never raw English', () => {
  for (const status of [probeCellStatus('mystery'), probeCellStatus(undefined), observabilityStatus(null)]) {
    assert.equal(status.tone, 'unverified');
    assert.equal(status.label, '未验证（状态待确认）');
  }
});

test('the refresh cadence has exactly one source', () => {
  assert.deepEqual(Object.keys(refreshEvery).sort(), [
    'audit',
    'keys',
    'overview',
    'report',
    'routing',
    'runtime',
    'settings',
    'traffic',
    'upstream',
  ]);
  assert.equal(refreshEvery.traffic, 10000);
  assert.equal(refreshEvery.routing, 15000);
  assert.equal(refreshEvery.overview, 30000);
  assert.equal(refreshEvery.keys, 5000, 'the key list follows the latest matched ledger rate');
  assert.equal(refreshEvery.settings, 0, 'settings never polls');
  assert.equal(refreshEvery.audit, 0, 'the pricing audit is read on demand: a 31-day grouped scan must not repeat every 30 seconds');
  assert.equal(everyLabel(refreshEvery.routing), '每 15 秒');
  assert.equal(everyLabel(refreshEvery.settings), '手动刷新');
  assert.equal(everyLabel(500), '每 1 秒', 'a sub-second cadence still reads as one second');
});

test('the header says when the data was read, not just how often', () => {
  assert.match(updatedLabel(undefined, refreshEvery.traffic), /^更新于 — · 每 10 秒$/);
  const stamp = updatedLabel(Date.parse('2026-12-10T06:32:05Z'), refreshEvery.runtime);
  assert.match(stamp, /^更新于 \d{2}:\d{2}:\d{2} · 每 15 秒$/, 'UTC+8 wall clock, no date');
});

const page=pageSource;
const source = (name) => readFileSync(new URL(`../src/${name}`, import.meta.url), 'utf8');

test('pages read the shared vocabulary instead of inventing their own', () => {
  const runtime = page('Runtime.tsx');
  // 运行页只说「正常 / 等待中 / 需要处理」（runtime-plain.ts）与线路的通俗状态，
  // 不再自建第四套状态词，也不直接引用统一状态层。
  assert.doesNotMatch(runtime, /from '\.\.\/\.\.\/status(\.ts)?'/, '运行页不使用 status.ts，除非确有需要');
  assert.doesNotMatch(runtime, /groupedTones|groupedTone\(/, '旧的五档映射必须消失');
  assert.doesNotMatch(runtime, /probeCellStatus|probeCellToneKeys|poolTones|matrixTone/, '运行页不得再自建状态词');

  const text = source('probeFlowText.ts');
  assert.doesNotMatch(text, /export const observabilityStateLabel/, '旧的状态文案不得再导出');
  assert.doesNotMatch(text, /export const observabilityStateColor/, '旧的状态配色不得再导出');
  // 矩阵专用的配色表与归并函数已随矩阵一起删除；probeCellStatus 只留在 status.ts
  // 供分发页与单测使用，运行页不再为了保留它而硬造用法。
  for (const gone of ['matrixTone', 'matrixToneList', 'MatrixTone', 'probeMatrixStateText', 'probeToneParam']) {
    assert.doesNotMatch(text, new RegExp(`export (const|type) ${gone}\\b`), `${gone} 必须已删除`);
  }
});

test('pages take their cadence from refresh.ts, not from a literal', () => {
  for (const [name, scope] of [
    ['Overview.tsx', 'overview'],
    ['Logs.tsx', 'traffic'],
    ['Routing.tsx', 'routing'],
    ['Consumption.tsx', 'report'],
    ['Runtime.tsx', 'runtime'],
  ]) {
    const text = page(name);
    assert.match(text, /from '\.\.\/\.\.\/refresh(\.ts)?'/, `${name} must import refresh.ts`);
    assert.ok(text.includes(`refreshEvery.${scope}`), `${name} must use refreshEvery.${scope}`);
    assert.match(text, /updatedLabel\(/, `${name} must state when the data was read`);
  }
});
