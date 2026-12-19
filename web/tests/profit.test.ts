import test from 'node:test';
import assert from 'node:assert/strict';
import { parseProfitIds, parseProfitUserExclusions } from '../src/features/profit/profit-utils.ts';
import { DASH, formatExactUsd } from '../src/lib/format.ts';

test('profit scopes preserve signed bigint IDs and deduplicate equivalent entries', () => {
  assert.deepEqual(parseProfitIds('7，0007, 9007199254740993\r\n9223372036854775807,'), [
    '7', '9007199254740993', '9223372036854775807',
  ]);
  assert.deepEqual(parseProfitIds(''), []);
  assert.throws(() => parseProfitIds('9223372036854775808'));
  assert.throws(() => parseProfitIds('7,0'));
});

test('a user exclusion preserves its group and does not exclude the same user globally', () => {
  assert.deepEqual(parseProfitUserExclusions('7:9007199254740993\r\n8 : 9007199254740993\n007:9007199254740993'), [
    { groupId: '7', userId: '9007199254740993' },
    { groupId: '8', userId: '9007199254740993' },
  ]);
  assert.throws(() => parseProfitUserExclusions('7:8:9'));
  assert.throws(() => parseProfitUserExclusions('7:0'));
});

test('profit formatting distinguishes unknown, zero, and tiny negative amounts without losing precision', () => {
  assert.equal(formatExactUsd(null, 'en-US'), DASH);
  assert.equal(formatExactUsd('0', 'zh-CN'), '$0.00');
  assert.equal(formatExactUsd('-0.000000000012345678901', 'en-US'), '-$0.000000000012345678901');
  assert.equal(formatExactUsd('9007199254740993.12345678901', 'en-US'), '$9,007,199,254,740,993.12345678901');
});
